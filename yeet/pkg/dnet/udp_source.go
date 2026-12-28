// Copyright (c) 2025 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package dnet

import (
	"fmt"
	"net/netip"
	"os/exec"
	"slices"
	"strconv"
	"strings"

	"github.com/yeetrun/yeet/pkg/db"
)

const (
	udpSourceChain = "YEET_UDP_SOURCE"
	// Match only the service LAN interface. Bridge and overlay traffic keep
	// their existing NAT policies, including the br0 forwarding guard.
	udpSourceJump = postroutingChainName + " -o ymv-+ -j " + udpSourceChain
)

func parseUDPSourcePorts(raw, mode string) ([]uint16, error) {
	if raw == "" {
		return nil, nil
	}
	if mode == dockerNetworkModeISO {
		return nil, errISOPortMaps
	}
	var ports []uint16
	for part := range strings.SplitSeq(raw, ",") {
		port, err := strconv.ParseUint(strings.TrimSpace(part), 10, 16)
		if err != nil || port == 0 {
			return nil, fmt.Errorf("dev.catchit.preserve-udp-ports expects comma-separated ports from 1 to 65535")
		}
		ports = append(ports, uint16(port))
	}
	slices.Sort(ports)
	return slices.Compact(ports), nil
}

// Publishing an inbound port does not reserve it for outbound use. A forced
// collision drops packets, so require an explicit network option in Compose
// (the existing manage operation) even for a unique 1:1 mapping.
func (r portForwardRule) dedicatedUDPSource() bool {
	addr, _ := netip.ParseAddr(r.TargetIP)
	return r.PreserveUDP && r.Proto == "udp" && r.HostPort != 0 && r.HostPort == r.TargetPort &&
		addr.Is4() && addr.IsGlobalUnicast()
}

// Count before deduplication. Another network in this namespace can claim
// the same published port or give one socket multiple external identities.
func filterUDPSourceOwners(rules []portForwardRule) {
	published := make(map[uint16]int)
	sockets := make(map[netip.AddrPort]int)
	for _, r := range rules {
		if r.Proto == "udp" {
			published[r.HostPort]++
			addr, _ := netip.ParseAddr(r.TargetIP)
			sockets[netip.AddrPortFrom(addr, r.TargetPort)]++
		}
	}
	for i, r := range rules {
		addr, _ := netip.ParseAddr(r.TargetIP)
		rules[i].PreserveUDP = r.dedicatedUDPSource() && published[r.HostPort] == 1 &&
			sockets[netip.AddrPortFrom(addr, r.TargetPort)] == 1
	}
}

func orphanedUDPNamespaces(networks map[string]*db.DockerNetwork, liveIDs map[string]struct{}) map[string]bool {
	orphaned := map[string]bool{}
	for id, network := range networks {
		if network == nil || network.NetNS == "" || network.Mode != "" {
			continue
		}
		if _, live := liveIDs[id]; live {
			orphaned[network.NetNS] = false
		} else if _, seen := orphaned[network.NetNS]; !seen && len(network.PreserveUDPPorts) != 0 {
			orphaned[network.NetNS] = true
		}
	}
	return orphaned
}

// The normal reconciliation pass visits namespaces with live networks. Clean
// up the last stale owner first, retaining its DB record if cleanup fails.
func (p *plugin) clearOrphanedUDPSources(networks map[string]*db.DockerNetwork, liveIDs map[string]struct{}) error {
	for ns, last := range orphanedUDPNamespaces(networks, liveIDs) {
		if !last {
			continue
		}
		exists, err := netnsPathExists(ns)
		if err != nil {
			return err
		}
		if exists {
			if err := p.inNetNS(ns, func() error { return p.natBackend().SyncUDPSources(nil) }); err != nil {
				return fmt.Errorf("remove orphaned UDP source rules in %q: %w", ns, err)
			}
		}
	}
	return nil
}

func (iptablesBackend) SyncUDPSources(desired []portForwardRule) error {
	var sources []string
	for _, r := range desired {
		if r.PreserveUDP {
			sources = append(sources, fmt.Sprintf("-A %s -s %s/32 -p udp -m udp --sport %d -j MASQUERADE --to-ports %d",
				udpSourceChain, r.TargetIP, r.TargetPort, r.HostPort))
		}
	}
	if len(sources) > 0 {
		// Reconciliation can run before Join or after a firewall reload.
		if err := ensurePostroutingChainWithRunner(runCmd); err != nil {
			return err
		}
	}
	current, err := exec.Command("iptables", "-w", "-t", "nat", "-S").Output()
	if err != nil {
		return fmt.Errorf("inspect nat rules: %w", err)
	}
	script := udpSourceRestore(splitNonEmptyLines(string(current)), sources)
	if script == "" {
		return nil
	}
	cmd := exec.Command("iptables-restore", "--wait", "--noflush")
	cmd.Stdin = strings.NewReader(script)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("restore UDP source rules: %w: %s", err, out)
	}
	return nil
}

// Replace only the owned chain and its exact jump in one nat table commit.
// Never replay arbitrary lines from iptables -S or flush the parent chain.
func udpSourceRestore(current, sources []string) string {
	exists := slices.Contains(current, "-N "+udpSourceChain)
	if !exists && len(sources) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("*nat\n")
	for _, line := range current {
		if line == "-A "+udpSourceJump {
			fmt.Fprintf(&b, "-D %s\n", udpSourceJump)
		}
	}
	if exists {
		fmt.Fprintf(&b, "-F %s\n", udpSourceChain)
	}
	if len(sources) == 0 {
		fmt.Fprintf(&b, "-X %s\n", udpSourceChain)
	} else {
		if !exists {
			fmt.Fprintf(&b, "-N %s\n", udpSourceChain)
		}
		fmt.Fprintf(&b, "-I %s\n", udpSourceJump)
		for _, line := range sources {
			b.WriteString(line + "\n")
		}
	}
	b.WriteString("COMMIT\n")
	return b.String()
}
