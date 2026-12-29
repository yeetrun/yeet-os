// Copyright (c) 2026 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package dnet

import (
	"bufio"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yeetrun/yeet/pkg/db"
)

func TestProcessMustHoldUniqueLeaseSocket(t *testing.T) {
	root := t.TempDir()
	for _, dir := range []string{"net", "fd"} {
		if err := os.Mkdir(filepath.Join(root, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	netdir := filepath.Join(root, "net")
	addr := netip.MustParseAddrPort("172.18.0.2:12345")
	if err := os.WriteFile(filepath.Join(netdir, "udp"), []byte(" 15: 00000000:3039 00000000:0000 07 0:0 00:0 0 10001 0 44523 2\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if !reservedByListener(netdir, 12345) || reservedByListener(netdir, 12346) {
		t.Fatal("listener collision detection failed")
	}
	if socketInode(root, addr) != "" {
		t.Fatal("other process granted UDP socket")
	}
	if err := os.Symlink("socket:[44523]", filepath.Join(root, "fd", "5")); err != nil {
		t.Fatal(err)
	}
	if socketInode(root, addr) != "44523" {
		t.Fatal("owner denied")
	}
}

func TestOnlyPrivateIPv4ServiceLAN(t *testing.T) {
	addrs := []net.Addr{&net.IPNet{IP: net.ParseIP("203.0.113.3"), Mask: net.CIDRMask(24, 32)}, &net.IPNet{IP: net.ParseIP("fc00::1"), Mask: net.CIDRMask(64, 128)}}
	if _, err := chooseLAN(addrs); err == nil {
		t.Fatal("selected public or IPv6 address")
	}
	addr, err := chooseLAN(append(addrs, &net.IPNet{IP: net.ParseIP("192.168.22.17"), Mask: net.CIDRMask(24, 32)}))
	if err != nil || addr.String() != "192.168.22.17" {
		t.Fatal(addr, err)
	}
}

func TestLeaseListenerPreservesActiveSocketAndFiles(t *testing.T) {
	dir, err := os.MkdirTemp("", "lease-")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	ln, err := listenLeases(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = listenLeases(dir); err == nil {
		t.Fatal("replaced active socket")
	}
	if err = ln.Close(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "lease.sock")
	if err = os.WriteFile(path, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = listenLeases(dir); err == nil {
		t.Fatal("replaced non-socket")
	}
}

func TestLeaseRequest(t *testing.T) {
	for _, tc := range []struct {
		s    string
		want uint16
	}{
		{"MAP 1024\n", 1024}, {"MAP 65535\n", 65535}, {"MAP 01234\n", 0}, {"MAP 53\n", 0},
		{"MAP 65536\n", 0}, {"MAP 9999", 0}, {"MAP abcde\n", 0}, {"MAP 9999 ", 0}, {"MAP 20000 ", 0},
		{"MAP 0.0.0.0:9000\n", 0}, {"UDP 20000\n", 0},
	} {
		got, err := readLeasePort(strings.NewReader(tc.s))
		if got != tc.want || (err == nil) != (tc.want != 0) {
			t.Errorf("parse %q: %d, %v", tc.s, got, err)
		}
	}
}

func TestLeaseStreamReturnsNewAddressAndWithdraws(t *testing.T) {
	srv, client := net.Pipe()
	defer func() { _ = client.Close() }()
	_ = client.SetReadDeadline(time.Now().Add(time.Second))
	next := 0
	go func() {
		defer func() { _ = srv.Close() }()
		serveLeaseStream(srv, func() (netip.AddrPort, error) {
			next++
			if next > 2 {
				return netip.AddrPort{}, errors.New("gone")
			}
			return netip.MustParseAddrPort(fmt.Sprintf("10.1.1.%d:12345", next)), nil
		}, 3*time.Millisecond)
	}()
	scan := bufio.NewScanner(client)
	for _, want := range []string{"OK 10.1.1.1:12345", "OK 10.1.1.2:12345"} {
		if !scan.Scan() || scan.Text() != want {
			t.Fatalf("got %q %v, wanted %q", scan.Text(), scan.Err(), want)
		}
	}
	if scan.Scan() || scan.Err() != nil {
		t.Fatalf("lease still active or timeout: %v", scan.Err())
	}
}

func TestOwnerChecks(t *testing.T) {
	id := strings.Repeat("a", 64)
	for _, v := range []string{"0::/system.slice/docker-" + id + ".scope\n", "0::/docker/" + id} {
		if containerID(v) != id {
			t.Errorf("id mismatch for %s", v)
		}
	}
	for _, v := range []string{"0::/bad", "0::/" + strings.Repeat("z", 64), "1::/" + id} {
		if containerID(v) != "" {
			t.Errorf("unexpected id %s", v)
		}
	}
	ap := netip.MustParseAddrPort("172.18.0.2:12345")
	good := "  15: 00000000:3039 00000000:0000 07 0:0 00:0 0 10001 0 44523 2\n"
	if got := ownedSocket(strings.NewReader(good), ap); got != "44523" {
		t.Fatal(got)
	}
	if got := ownedSocket(strings.NewReader(strings.Replace(good, "00000000:3039", "020012AC:3039", 1)), ap); got != "44523" {
		t.Fatal(got)
	}
	for _, v := range []string{"", good + good, strings.Replace(good, "07", "01", 1), strings.Replace(good, "00000000:3039", "0100007F:3039", 1)} {
		if ownedSocket(strings.NewReader(v), ap) != "" {
			t.Errorf("accepted %s", v)
		}
	}
}

func TestLeaseOwnershipAndReconciliation(t *testing.T) {
	network := &db.DockerNetwork{NetNS: "/var/run/netns/yeet-game-ns", Endpoints: map[string]*db.DockerEndpoint{
		"end": {IPv4: netip.MustParsePrefix("172.18.0.2/24")},
	}}
	data := &db.Data{DockerNetworks: map[string]*db.DockerNetwork{"net": network}}
	same := func(pid int) bool { return pid == 121 }
	row := "121 catch-game ro net end 172.18.0.2"
	for _, v := range []string{"", row + " second net ip", "121 catch-game rw net end 172.18.0.2", "121 catch-other ro net end 172.18.0.2", "121 catch-game ro net end 172.18.0.5", "111 catch-game ro net end 172.18.0.2", "121 catch-game ro net fake 172.18.0.2"} {
		if _, err := matchLease(v, 12345, data, same); err == nil {
			t.Errorf("admitted %q", v)
		}
	}
	network.Mode = dockerNetworkModeISO
	if _, err := matchLease(row, 12345, data, same); err == nil {
		t.Fatal("iso allowed")
	}
	network.Mode = ""
	lease, err := matchLease(row, 12345, data, same)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	set := make(leaseSet)
	if set.acquire(lease, true, now) != nil || set.acquire(lease, true, now) == nil {
		t.Fatal("acquire/duplicate")
	}
	other := *lease
	if set.acquire(&other, false, now) == nil {
		t.Fatal("renewed another session")
	}
	if set.acquire(lease, false, now.Add(12*time.Second)) != nil {
		t.Fatal("renew")
	}
	set.prune(data, now.Add(46*time.Second))
	if len(set) != 1 {
		t.Fatal("renewal lost")
	}
	set.prune(data, now.Add(58*time.Second))
	if len(set) != 0 {
		t.Fatal("lease failed to expire")
	}
	if set.acquire(lease, true, now) != nil {
		t.Fatal("acquire")
	}
	network.PortMap = map[string]*db.EndpointPort{"17/12345": {EndpointID: "end", Port: 22222}}
	set.prune(data, now)
	if len(set) != 0 {
		t.Fatal("conflict did not revoke")
	}
	network.PortMap = nil
	if set.acquire(lease, true, now) != nil {
		t.Fatal("acquire")
	}
	delete(network.Endpoints, "end")
	set.prune(data, now)
	if len(set) != 0 {
		t.Fatal("retained stale endpoint")
	}
}

func TestLeaseFirewall(t *testing.T) {
	now := time.Now()
	set := leaseSet{12345: {local: netip.MustParseAddrPort("172.18.0.2:12345"), expires: now.Add(11 * time.Second)}, 23456: {local: netip.MustParseAddrPort("172.18.0.3:23456"), expires: now.Add(-time.Second)}}
	rules := leaseRules(set, netip.MustParseAddr("10.0.0.5"), now)
	for _, want := range []string{"12345 timeout 11s", "iifname \"ymv-*\" ip saddr { 10.0.0.0/8, 172.16.0.0/12, 192.168.0.0/16 } ip daddr 10.0.0.5 udp dport @ports", "dnat to 172.18.0.2:12345", "iifname \"br0\" oifname \"ymv-*\" ip saddr 172.18.0.2 udp sport @ports", "masquerade to :12345"} {
		if !strings.Contains(rules, want) {
			t.Errorf("missing %q from %s", want, rules)
		}
	}
	if strings.Contains(rules, "23456") {
		t.Fatal("included expired lease")
	}
	for _, rules := range []string{leaseRules(nil, netip.MustParseAddr("10.0.0.5"), now), leaseRules(set, netip.MustParseAddr("203.0.113.9"), now)} {
		if strings.Contains(rules, "dnat to") || strings.Contains(rules, "masquerade") || !strings.Contains(rules, "ct direction original ct mark & 0xfff00000 == 0x79500000 drop") {
			t.Fatal(rules)
		}
	}
}
