// Copyright (c) 2026 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package dnet

import (
	"context"
	"errors"
	"fmt"
	"hash/crc32"
	"log"
	"maps"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/yeetrun/yeet/pkg/db"
	"tailscale.com/syncs"
)

// All accesses to a namespace's leases run under the existing dnet namespace
// semaphore, including plugin callbacks and startup reconciliation.
type leaseSet map[uint16]*udpLease

var liveLeases syncs.Map[string, leaseSet]

func leaseLAN() (netip.Addr, error) {
	interfaces, err := net.Interfaces()
	if err != nil {
		return netip.Addr{}, err
	}
	for _, iface := range interfaces {
		if !strings.HasPrefix(iface.Name, "ymv-") || iface.Flags&net.FlagUp == 0 {
			continue
		}
		return privateAddress(iface)
	}
	return netip.Addr{}, fmt.Errorf("missing LAN interface")
}

func privateAddress(iface net.Interface) (netip.Addr, error) {
	addrs, err := iface.Addrs()
	if err != nil {
		return netip.Addr{}, err
	}
	return chooseLAN(addrs)
}

func chooseLAN(addrs []net.Addr) (netip.Addr, error) {
	for _, a := range addrs {
		ip, err := netip.ParsePrefix(a.String())
		if err == nil && ip.Addr().Is4() && ip.Addr().IsPrivate() {
			return ip.Addr(), nil
		}
	}
	return netip.Addr{}, fmt.Errorf("no private LAN")
}

func reservedByListener(proc string, port uint16) bool {
	// /proc/net is relative to the process leader. The network plugin moves
	// only this locked OS thread to the service namespace.
	for _, name := range []string{"udp", "udp6"} {
		b, err := os.ReadFile(proc + "/" + name)
		if errors.Is(err, os.ErrNotExist) && name == "udp6" {
			continue
		}
		if err != nil || strings.Contains(string(b), fmt.Sprintf(":%04X ", port)) {
			return true
		}
	}
	return false
}

func (set leaseSet) prune(d *db.Data, now time.Time) {
	for port, l := range set {
		if !l.expires.After(now) || !l.allowed(d) {
			delete(set, port)
		}
	}
}

func (set leaseSet) acquire(l *udpLease, first bool, now time.Time) error {
	port := l.local.Port()
	if first {
		if set[port] != nil || len(set) >= 32 {
			return fmt.Errorf("UDP lease unavailable")
		}
		set[port] = l
	} else if set[port] != l {
		return fmt.Errorf("UDP lease revoked")
	}
	l.expires = now.Add(45 * time.Second)
	return nil
}

func (p *plugin) renewLease(l *udpLease, first bool) (netip.AddrPort, error) {
	var result netip.AddrPort
	err := p.inNetNS(l.namespace, func() error {
		dv, err := p.db.Get()
		if err != nil {
			return err
		}
		d := dv.AsStruct()
		lan, err := leaseLAN()
		if err != nil {
			return err
		}
		if !l.allowed(d) || reservedByListener("/proc/thread-self/net", l.local.Port()) {
			return fmt.Errorf("UDP lease conflict")
		}
		result = netip.AddrPortFrom(lan, l.local.Port())
		return updateLease(l, d, lan, first)
	})
	return result, err
}

func updateLease(l *udpLease, d *db.Data, lan netip.Addr, first bool) error {
	set, _ := liveLeases.LoadOrInit(l.namespace, func() leaseSet { return make(leaseSet) })
	now := time.Now()
	set.prune(d, now)
	if err := set.acquire(l, first, now); err != nil {
		return err
	}
	return applyLeases(set, lan, now)
}

func (p *plugin) revokeLease(l *udpLease) {
	err := p.inNetNS(l.namespace, func() error {
		set, ok := liveLeases.Load(l.namespace)
		if !ok || set[l.local.Port()] != l {
			return nil
		}
		delete(set, l.local.Port())
		return syncLeases(l.namespace, set)
	})
	if err != nil {
		log.Printf("remove UDP lease: %v", err)
	}
}

func syncLeases(ns string, set leaseSet) error {
	lan, err := leaseLAN()
	if err != nil {
		clear(set)
	}
	if len(set) == 0 {
		liveLeases.Delete(ns)
	}
	return applyLeases(set, lan, time.Now())
}

// Reconcile prior to forwarding changes so that a recycled address cannot
// inherit another container's lease. Static port publications take precedence.
func reconcileLeases(ns string, d *db.Data) error {
	set, ok := liveLeases.Load(ns)
	if !ok {
		return nil
	}
	set.prune(d, time.Now())
	return syncLeases(ns, set)
}

func applyLeases(set leaseSet, lan netip.Addr, now time.Time) error {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "nft", "-f", "-")
	cmd.Stdin = strings.NewReader(leaseRules(set, lan, now))
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("UDP lease rules: %w: %s", err, out)
	}
	return nil
}

// nft replaces our table atomically. Kernel timeouts fail closed if catch
// exits unexpectedly. Refreshing one socket cannot extend any other lease.
func leaseRules(set leaseSet, lan netip.Addr, now time.Time) string {
	var b strings.Builder
	b.WriteString("destroy table ip yeet_udp_lease\n")
	b.WriteString("add table ip yeet_udp_lease\n")
	// NAT only sees the first datagram. Keep this forward guard even after
	// the last lease closes to block already-tracked inbound paths.
	b.WriteString("add chain ip yeet_udp_lease guard { type filter hook forward priority -5; policy accept; }\n")
	const deferRule = "add rule ip yeet_udp_lease guard iifname \"ymv-*\" oifname \"br0\" ip protocol udp ct status dnat ct direction original ct mark & 0xfff00000 == 0x79500000 drop\n"
	if len(set) == 0 || !lan.Is4() || !lan.IsPrivate() {
		b.WriteString(deferRule)
		return b.String()
	}
	b.WriteString("add set ip yeet_udp_lease ports { type inet_service; flags timeout; }\n")
	b.WriteString("add chain ip yeet_udp_lease inbound { type nat hook prerouting priority -105; policy accept; }\n")
	b.WriteString("add chain ip yeet_udp_lease outbound { type nat hook postrouting priority 95; policy accept; }\n")
	for _, port := range slices.Sorted(maps.Keys(set)) {
		l := set[port]
		seconds := int(l.expires.Sub(now) / time.Second)
		if seconds < 1 {
			continue
		}
		mark := 0x79500000 | (crc32.ChecksumIEEE([]byte(l.endpoint)) & 0xfffff)
		fmt.Fprintf(&b, "add element ip yeet_udp_lease ports { %d timeout %ds }\n", port, seconds)
		fmt.Fprintf(&b, "add rule ip yeet_udp_lease inbound iifname \"ymv-*\" ip saddr { 10.0.0.0/8, 172.16.0.0/12, 192.168.0.0/16 } ip daddr %s udp dport @ports udp dport %d ct mark 0 ct mark set 0x%x dnat to %s\n", lan, port, mark, l.local)
		fmt.Fprintf(&b, "add rule ip yeet_udp_lease guard ct mark 0x%x ct original ip daddr %s ip daddr %s udp dport @ports udp dport %d return\n", mark, lan, l.local.Addr(), port)
		fmt.Fprintf(&b, "add rule ip yeet_udp_lease outbound iifname \"br0\" oifname \"ymv-*\" ip saddr %s udp sport @ports udp sport %d masquerade to :%d\n", l.local.Addr(), port, port)
	}
	b.WriteString(deferRule)
	return b.String()
}
