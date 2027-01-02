// Copyright (c) 2026 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package dnet

import (
	"fmt"
	"net"
	"net/netip"
	"strings"
)

type ipv6IPAM struct {
	Pool    netip.Prefix
	Gateway netip.Prefix
}

func (req createNetworkRequest) validateIPv6() error {
	if len(req.IPv6Data) == 0 {
		return nil
	}
	if req.Options.Generic.Mode == dockerNetworkModeISO {
		return fmt.Errorf("iso does not support IPv6")
	}
	if len(req.IPv6Data) != 1 {
		return fmt.Errorf("expected one IPv6 pool")
	}
	v6 := req.IPv6Data[0]
	ula := netip.MustParsePrefix("fc00::/7")
	if !ula.Contains(v6.Pool.Addr()) || v6.Pool.Bits() < ula.Bits() || v6.Pool.Bits() > 126 {
		return fmt.Errorf("expected a private IPv6 ULA pool")
	}
	if !v6.Pool.Contains(v6.Gateway.Addr()) || v6.Gateway.Addr() == v6.Pool.Masked().Addr() {
		return fmt.Errorf("expected an IPv6 ULA pool with a usable gateway in the pool")
	}
	return nil
}

// Only a Yeet LAN attachment is an eligible uplink. Never fall back to the
// namespace default route, which might belong to a tailnet or service network.
func configureLANIPv6(run commandRunner, gateway netip.Prefix, enable bool) error {
	ifaces, err := net.Interfaces()
	if err != nil {
		return err
	}
	return configureIPv6Interfaces(run, gateway, enable, ifaces)
}

func configureIPv6Interfaces(run commandRunner, gateway netip.Prefix, enable bool, ifaces []net.Interface) error {
	var lan string
	var bridge bool
	for _, iface := range ifaces {
		if strings.HasPrefix(iface.Name, "ymv-") {
			lan = iface.Name
		}
		if iface.Name == "br0" {
			bridge = true
		}
	}
	// Docker can delete a network without ever joining an endpoint.
	if !enable && (!bridge || lan == "") {
		return nil
	}
	if lan == "" {
		return fmt.Errorf("a dual-stack Docker network requires a LAN interface")
	}
	return setLANIPv6(run, gateway, lan, enable)
}

const destroyIPv6Table = "destroy table ip6 yeet_lan6"

// The service namespace owns one Docker bridge. Install its forwarding guard
// atomically before allowing packets to cross either interface. Interface
// force_forwarding preserves router advertisements on the LAN.
func setLANIPv6(run commandRunner, gateway netip.Prefix, lan string, enable bool) error {
	brForward := "net.ipv6.conf.br0.force_forwarding="
	lanForward := "net.ipv6.conf." + lan + ".force_forwarding="
	if !enable {
		if err := run("sysctl", "-w", brForward+"0", lanForward+"0"); err != nil {
			return err
		}
		if err := run("nft", destroyIPv6Table); err != nil {
			return err
		}
		return run("ip", "-6", "addr", "flush", "dev", "br0", "to", gateway.Addr().String()+"/128")
	}
	rules := fmt.Sprintf(`%s
add table ip6 yeet_lan6
add chain ip6 yeet_lan6 forward { type filter hook forward priority filter; policy drop; }
add rule ip6 yeet_lan6 forward iifname "br0" oifname "ymv-*" ip6 saddr %[2]s accept
add rule ip6 yeet_lan6 forward iifname "ymv-*" oifname "br0" ip6 daddr %[2]s ct state established,related accept
add chain ip6 yeet_lan6 post { type nat hook postrouting priority srcnat; }
add rule ip6 yeet_lan6 post iifname "br0" oifname "ymv-*" ip6 saddr %[2]s masquerade
`, destroyIPv6Table, gateway.Masked())
	if err := run("nft", rules); err != nil {
		return err
	}
	if err := run("ip", "-6", "addr", "replace", gateway.String(), "dev", "br0", "nodad"); err != nil {
		return err
	}
	return run("sysctl", "-w", brForward+"1", lanForward+"1")
}
