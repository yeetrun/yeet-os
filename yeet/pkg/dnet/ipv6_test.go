// Copyright (c) 2026 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package dnet

import (
	"errors"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"testing"

	"github.com/yeetrun/yeet/pkg/db"
)

func TestDualStackNetwork(t *testing.T) {
	var syncs []capturedPortForwardSync
	p := newTestPlugin(t, &db.Data{}, &syncs)
	rr := postJSON(t, p.CreateNetwork, map[string]any{
		"NetworkID": "dual",
		"Options":   map[string]any{"com.docker.network.generic": map[string]string{"dev.catchit.netns": "/var/run/netns/yeet-dual-ns"}},
		"IPv4Data":  []map[string]string{{"Pool": "172.21.0.0/16", "Gateway": "172.21.0.1/16"}},
		"IPv6Data":  []map[string]string{{"Pool": "fd12:3456::/64", "Gateway": "fd12:3456::7/128"}},
	})
	if rr.Code != http.StatusOK {
		t.Fatal(rr.Body.String())
	}
	_, _, err := p.createEndpointState("dual", "abcd", netip.MustParsePrefix("172.21.0.2/16"), nil)
	if err != nil {
		t.Fatal(err)
	}
	join, _, err := p.joinNetworkState("dual", "abcd", nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if join.gateway6.String() != "fd12:3456::7/64" || join.gateway.String() != "172.21.0.1" {
		t.Fatalf("unexpected gateways: %+v", join)
	}
	state, err := p.inspectDeleteNetwork("dual")
	if err == nil {
		t.Fatalf("allowed deletion with an active endpoint: %+v", state)
	}
}

func TestIPv6IPAM(t *testing.T) {
	valid := ipv6IPAM{Pool: netip.MustParsePrefix("fd12::/64"), Gateway: netip.MustParsePrefix("fd12::1/64")}
	for _, tc := range []struct {
		name  string
		mode  string
		pools []ipv6IPAM
		ok    bool
	}{
		{"IPv4 only", "", nil, true},
		{"dual stack", "", []ipv6IPAM{valid}, true},
		{"iso", dockerNetworkModeISO, []ipv6IPAM{valid}, false},
		{"multiple pools", "", []ipv6IPAM{valid, valid}, false},
		{"missing gateway", "", []ipv6IPAM{{Pool: valid.Pool}}, false},
		{"outside pool", "", []ipv6IPAM{{Pool: valid.Pool, Gateway: netip.MustParsePrefix("fd13::1/64")}}, false},
		{"public prefix", "", []ipv6IPAM{{Pool: netip.MustParsePrefix("2001:db8::/64"), Gateway: netip.MustParsePrefix("2001:db8::1/64")}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := createNetworkRequest{IPv6Data: tc.pools}
			req.Options.Generic.Mode = tc.mode
			if err := req.validateIPv6(); (err == nil) != tc.ok {
				t.Fatalf("validateIPv6() = %v", err)
			}
		})
	}
}

func TestLANIPv6Forwarding(t *testing.T) {
	gw := netip.MustParsePrefix("fd12::1/64")
	var calls []recordedCommand
	run := recordingRunner(&calls, nil)
	if err := setLANIPv6(run, gw, "ymv-test", true); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 3 || calls[0].name != "nft" || calls[1].name != "ip" || calls[2].name != "sysctl" {
		t.Fatalf("unexpected setup: %v", calls)
	}
	rules := calls[0].args[0]
	for _, want := range []string{"policy drop", "ct state established,related accept", `iifname "br0" oifname "ymv-*" ip6 saddr fd12::/64 masquerade`} {
		if !strings.Contains(rules, want) {
			t.Errorf("missing %q in %s", want, rules)
		}
	}
	calls = nil
	if err := setLANIPv6(run, gw, "ymv-test", false); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 3 || calls[0].name != "sysctl" || calls[1].args[0] != destroyIPv6Table || calls[2].name != "ip" {
		t.Fatalf("unexpected teardown: %v", calls)
	}
	count := 0
	fail := func(string, ...string) error { count++; return errors.New("nft failed") }
	if err := setLANIPv6(fail, gw, "ymv-test", true); err == nil || count != 1 {
		t.Fatal("continued after firewall failure")
	}
}

func TestIPv6NeedsLAN(t *testing.T) {
	gw := netip.MustParsePrefix("fd12::1/64")
	var calls []recordedCommand
	run := recordingRunner(&calls, nil)
	ifaces := []net.Interface{{Name: "yts-test"}, {Name: "br0"}}
	if err := configureIPv6Interfaces(run, gw, true, ifaces); err == nil {
		t.Fatal("accepted a tailnet as the LAN")
	}
	if err := configureIPv6Interfaces(run, gw, false, nil); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 0 {
		t.Fatalf("mutated an ineligible namespace: %v", calls)
	}
	ifaces = append(ifaces, net.Interface{Name: "ymv-test"})
	if err := configureIPv6Interfaces(run, gw, true, ifaces); err != nil {
		t.Fatal(err)
	}
	if err := configureIPv6Interfaces(run, gw, false, ifaces); err != nil {
		t.Fatal(err)
	}
}
