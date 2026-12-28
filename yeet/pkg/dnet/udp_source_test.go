// Copyright (c) 2025 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package dnet

import (
	"errors"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/yeetrun/yeet/pkg/db"
)

func TestUDPSourcePolicyFollowsPublishedEndpoint(t *testing.T) {
	backend := &fakeNatRuleBackend{}
	p := &plugin{
		db:             newTestStore(t, nil),
		runInNetNSFunc: func(_ string, f func() error) error { return f() },
		natBackendFunc: func() natRuleBackend { return backend },
	}
	ns := t.TempDir()
	opts := map[string]string{"dev.catchit.netns": ns, "dev.catchit.preserve-udp-ports": "9000, 9001,9000"}
	rr := postJSON(t, p.CreateNetwork, map[string]any{
		"NetworkID": "lan", "Options": map[string]any{"com.docker.network.generic": opts},
		"IPv4Data": []map[string]string{{"Gateway": "172.20.0.1/16", "Pool": "172.20.0.0/16"}},
	})
	if rr.Code != http.StatusOK {
		t.Fatal(rr.Body.String())
	}
	ports := map[db.ProtoPort]*db.EndpointPort{
		{Proto: 17, Port: 9000}: {EndpointID: "demo", Port: 9000},
		{Proto: 17, Port: 9001}: {EndpointID: "demo", Port: 8001},
		{Proto: 17, Port: 9002}: {EndpointID: "demo", Port: 9002},
		{Proto: 6, Port: 9000}:  {EndpointID: "demo", Port: 9000},
	}
	for _, ip := range []string{"172.20.0.2", "172.20.0.4"} {
		if _, _, err := p.createEndpointState("lan", "demo", netip.MustParsePrefix(ip+"/16"), ports); err != nil {
			t.Fatal(err)
		}
		if err := p.syncCurrentPortForwards(ns); err != nil {
			t.Fatal(err)
		}
		if len(backend.udpSources) != 1 || backend.udpSources[0].TargetIP != ip || backend.udpSources[0].HostPort != 9000 {
			t.Fatalf("wrong preserved source: %+v", backend.udpSources)
		}
	}
	rr = postJSON(t, p.DeleteEndpoint, map[string]string{"NetworkID": "lan", "EndpointID": "demo"})
	if rr.Code != http.StatusOK || len(backend.udpSources) != 0 {
		t.Fatalf("delete: %s, sources: %+v", rr.Body.String(), backend.udpSources)
	}
}

func TestUDPSourceReconcileOnUpgrade(t *testing.T) {
	// Older network records only describe inbound mappings. A second socket
	// can still use their source port, so never force it on upgrade.
	const ns = "test"
	network := &db.DockerNetwork{
		NetNS:     ns,
		Endpoints: map[string]*db.DockerEndpoint{"owner": {IPv4: netip.MustParsePrefix("172.20.0.2/16")}},
		PortMap:   map[string]*db.EndpointPort{"17/9000": {EndpointID: "owner", Port: 9000}},
	}
	data := &db.Data{DockerNetworks: map[string]*db.DockerNetwork{"lan": network}}
	log := installFakeIptables(t, "exit 0")
	restore := filepath.Join(filepath.Dir(log), "iptables-restore")
	if err := os.WriteFile(restore, []byte("#!/bin/sh\nset -eu\n[ \"$*\" = '--wait --noflush' ]\ncat > \"$IPTABLES_LOG.restore\"\n"), 0755); err != nil {
		t.Fatal(err)
	}
	sync := func() {
		t.Helper()
		if err := (iptablesBackend{}).SyncUDPSources(desiredPortForwardsForNetNS(data, ns)); err != nil {
			t.Fatal(err)
		}
	}
	sync()
	if _, err := os.Stat(log + ".restore"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected NAT restore on upgrade: %v", err)
	}
	network.PreserveUDPPorts = []uint16{9000}
	sync()
	raw, err := os.ReadFile(log + ".restore")
	if err != nil {
		t.Fatal(err)
	}
	script := string(raw)
	if !strings.Contains(script, "-I YEET_POSTROUTING -o ymv-+ -j YEET_UDP_SOURCE\n") ||
		!strings.Contains(script, "-A YEET_UDP_SOURCE -s 172.20.0.2/32 -p udp -m udp --sport 9000 -j MASQUERADE --to-ports 9000\n") {
		t.Fatalf("unexpected source policy: %s", script)
	}
}

func TestUDPSourceAmbiguity(t *testing.T) {
	owner := portForwardRule{Proto: "udp", HostPort: 9000, TargetIP: "172.20.0.2", TargetPort: 9000, PreserveUDP: true}
	for _, peer := range []portForwardRule{
		owner,
		{Proto: "udp", HostPort: 9000, TargetIP: "172.20.0.3", TargetPort: 9000},
		{Proto: "udp", HostPort: 9001, TargetIP: owner.TargetIP, TargetPort: 9000},
	} {
		rules := []portForwardRule{owner, peer}
		filterUDPSourceOwners(rules)
		if rules[0].PreserveUDP || rules[1].PreserveUDP {
			t.Fatalf("ambiguous source preserved: %+v", rules)
		}
	}
}

func TestUDPSourceFailureStillCleansUpInboundForwards(t *testing.T) {
	backend := &fakeNatRuleBackend{udpErr: errors.New("iptables-restore failed"), prerouting: []string{"stale"}, yeetOutput: []string{"stale"}}
	err := syncNetNSPortForwards("service", nil, backend)
	if !errors.Is(err, backend.udpErr) || slices.Contains(backend.prerouting, "stale") || len(backend.yeetOutput) != 0 {
		t.Fatalf("cleanup error %v, inbound rules %+v", err, backend)
	}
}

func TestOrphanedUDPSourceCleanupRetries(t *testing.T) {
	ns := t.TempDir()
	backend := &fakeNatRuleBackend{udpSources: []portForwardRule{{PreserveUDP: true}}}
	p := &plugin{
		db:             newTestStore(t, &db.Data{DockerNetworks: map[string]*db.DockerNetwork{"old": {NetNS: ns, PreserveUDPPorts: []uint16{9000}}}}),
		natBackendFunc: func() natRuleBackend { return backend },
		runInNetNSFunc: func(_ string, f func() error) error { return errors.New("unavailable") },
	}
	if _, err := p.pruneMissingDockerNetworks(nil); err == nil {
		t.Fatal("cleanup failure lost")
	}
	p.runInNetNSFunc = func(_ string, f func() error) error { return f() }
	if n, err := p.pruneMissingDockerNetworks(nil); err != nil || n != 1 || len(backend.udpSources) != 0 {
		t.Fatalf("cleanup retry pruned %d with %v, remaining sources: %v", n, err, backend.udpSources)
	}
}

func TestUDPSourceRestoreOwnsOnlyItsJumpAndChain(t *testing.T) {
	if got := udpSourceRestore(nil, nil); got != "" {
		t.Fatalf("default network rewrote NAT: %s", got)
	}
	jump := "-A " + udpSourceJump
	current := []string{"-N " + udpSourceChain, "-A YEET_POSTROUTING -j MASQUERADE", jump, jump}
	got := udpSourceRestore(current, nil)
	if strings.Count(got, "-D "+udpSourceJump+"\n") != 2 || strings.Contains(got, "-F YEET_POSTROUTING") || !strings.Contains(got, "-X "+udpSourceChain+"\nCOMMIT\n") {
		t.Fatalf("unsafe cleanup: %s", got)
	}
}

func FuzzUDPSourcePorts(f *testing.F) {
	for _, seed := range []string{"", "9000, 9002,9000", "1,65535", "1,0", "65536", "-2", "1,,3"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		if raw != "" {
			if _, err := parseUDPSourcePorts(raw, dockerNetworkModeISO); err == nil {
				t.Fatal("iso accepted UDP source policy")
			}
		}
		ports, err := parseUDPSourcePorts(raw, "")
		if err == nil && (!slices.IsSorted(ports) || slices.Contains(ports, 0) || len(slices.Compact(ports)) != len(ports)) {
			t.Fatalf("invalid port set for %q", raw)
		}
	})
}
