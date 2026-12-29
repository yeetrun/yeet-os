// Copyright (c) 2026 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package dnet

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/yeetrun/yeet/pkg/db"
)

// UDPLeaseDir is mounted read-only only by services explicitly opting in.
const UDPLeaseDir = "/run/yeet/udp"
const leaseHeartbeat = 15 * time.Second

type udpLease struct {
	namespace, network, endpoint string
	local                        netip.AddrPort
	expires                      time.Time
}

func readLeasePort(r io.Reader) (uint16, error) {
	var request [10]byte // MAP 65535\n
	n, err := io.ReadFull(r, request[:9])
	for err == nil && request[n-1] != '\n' && n < len(request) {
		_, err = io.ReadFull(r, request[n:n+1])
		n++
	}
	if err != nil {
		return 0, err
	}
	port, err := strconv.ParseUint(string(request[4:n-1]), 10, 16)
	if err != nil || port < 1024 || string(request[:n]) != fmt.Sprintf("MAP %d\n", port) {
		return 0, fmt.Errorf("invalid UDP lease request")
	}
	return uint16(port), nil
}

func serveLeaseStream(c net.Conn, refresh func() (netip.AddrPort, error), period time.Duration) {
	closed := make(chan struct{})
	go func() {
		// The client sends no further data. EOF or extra input revokes access.
		var b [1]byte
		_, _ = c.Read(b[:])
		close(closed)
	}()
	ticker := time.NewTicker(period)
	defer ticker.Stop()
	for {
		addr, err := refresh()
		if err != nil || c.SetWriteDeadline(time.Now().Add(2*time.Second)) != nil {
			return
		}
		if _, err := fmt.Fprintf(c, "OK %s\n", addr); err != nil {
			return
		}
		select {
		case <-closed:
			return
		case <-ticker.C:
		}
	}
}

func containerID(cgroup string) string {
	path, ok := strings.CutPrefix(strings.TrimSpace(cgroup), "0::/")
	if !ok {
		return ""
	}
	// Docker on systemd and cgroupfs. The ID is subsequently verified against
	// the engine and the caller's actual network namespace.
	for _, elem := range strings.Split(path, "/") {
		id := strings.TrimSuffix(strings.TrimPrefix(elem, "docker-"), ".scope")
		if len(id) == 64 && strings.Trim(id, "0123456789abcdef") == "" {
			return id
		}
	}
	return ""
}

const leaseInspect = "{{.State.Pid}} {{index .Config.Labels \"com.docker.compose.project\"}} " +
	"{{range .Mounts}}{{if and (eq .Source \"" + UDPLeaseDir + "\") (eq .Destination \"" + UDPLeaseDir + "\") (not .RW)}}ro{{end}}{{end}} " +
	"{{range .NetworkSettings.Networks}}{{.NetworkID}} {{.EndpointID}} {{.IPAddress}} {{end}}"

func inspectPeer(pid int) ([]byte, error) {
	group, err := os.ReadFile(fmt.Sprintf("/proc/%d/cgroup", pid))
	if err != nil {
		return nil, err
	}
	id := containerID(string(group))
	if id == "" {
		return nil, fmt.Errorf("not a Docker process")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "docker", "container", "inspect", "--format", leaseInspect, id).Output()
	return out, err
}

func lookupLease(pid int, port uint16, d *db.Store) (*udpLease, error) {
	out, err := inspectPeer(pid)
	if err != nil {
		return nil, err
	}
	dv, err := d.Get()
	if err != nil {
		return nil, err
	}
	return matchLease(string(out), port, dv.AsStruct(), func(init int) bool {
		peerNS, e := os.Stat(fmt.Sprintf("/proc/%d/ns/net", pid))
		initNS, f := os.Stat(fmt.Sprintf("/proc/%d/ns/net", init))
		return e == nil && f == nil && os.SameFile(peerNS, initNS)
	})
}

func matchLease(line string, port uint16, d *db.Data, sameNS func(int) bool) (*udpLease, error) {
	row := strings.Fields(line)
	if len(row) != 6 || row[2] != "ro" {
		return nil, fmt.Errorf("expected one network and read-only lease directory")
	}
	pid, err := strconv.Atoi(row[0])
	if err != nil || pid <= 0 || !sameNS(pid) {
		return nil, fmt.Errorf("mismatched namespace")
	}
	return parseLease(row, port, d)
}

func parseLease(row []string, port uint16, d *db.Data) (*udpLease, error) {
	service, ok := strings.CutPrefix(row[1], "catch-")
	ip, e := netip.ParseAddr(row[5])
	if !ok || service == "" || strings.Contains(service, "/") || e != nil || !ip.Is4() {
		return nil, fmt.Errorf("invalid network owner")
	}
	l := &udpLease{namespace: "/var/run/netns/yeet-" + service + "-ns", network: row[3], endpoint: row[4], local: netip.AddrPortFrom(ip, port)}
	if !l.allowed(d) {
		return nil, fmt.Errorf("unavailable service port")
	}
	return l, nil
}

func (l *udpLease) allowed(d *db.Data) bool {
	network := d.DockerNetworks[l.network]
	if network == nil || network.Mode != "" || network.NetNS != l.namespace || l.local.Port() < 1024 {
		return false
	}
	ep := network.Endpoints[l.endpoint]
	if ep == nil || ep.IPv4.Addr() != l.local.Addr() {
		return false
	}
	for _, r := range desiredPortForwardsForNetNS(d, l.namespace) {
		if l.conflictsWith(r) {
			return false
		}
	}
	return true
}

func (l *udpLease) conflictsWith(r portForwardRule) bool {
	return r.Proto == "udp" && (r.HostPort == l.local.Port() || (r.TargetIP == l.local.Addr().String() && r.TargetPort == l.local.Port()))
}

// The UDP socket must be unconnected, uniquely bound on the endpoint or
// wildcard, and actually held by the process that opened the control stream.
func ownedSocket(r io.Reader, addr netip.AddrPort) string {
	port := fmt.Sprintf(":%04X", addr.Port())
	b := addr.Addr().As4()
	local := fmt.Sprintf("%02X%02X%02X%02X", b[3], b[2], b[1], b[0])
	var inode string
	scan := bufio.NewScanner(r)
	for scan.Scan() {
		fields := strings.Fields(scan.Text())
		if len(fields) < 10 || !strings.HasSuffix(fields[1], port) {
			continue
		}
		if inode != "" || fields[3] != "07" || (fields[1] != "00000000"+port && fields[1] != local+port) {
			return ""
		}
		inode = fields[9]
	}
	if scan.Err() != nil {
		return ""
	}
	return inode
}

func socketInode(proc string, addr netip.AddrPort) string {
	f, err := os.Open(filepath.Join(proc, "net/udp"))
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	inode := ownedSocket(f, addr)
	if inode == "" {
		return ""
	}
	dir := filepath.Join(proc, "fd")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	for _, fd := range entries {
		if to, e := os.Readlink(filepath.Join(dir, fd.Name())); e == nil && to == "socket:["+inode+"]" {
			return inode
		}
	}
	return ""
}
