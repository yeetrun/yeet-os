// Copyright (c) 2025 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package catch

import (
	"bytes"
	"io"
	"strings"
	"testing"

	"github.com/yeetrun/yeet/pkg/cli"
	"github.com/yeetrun/yeet/pkg/db"
)

func TestLANIPv6Install(t *testing.T) {
	for _, value := range []string{"", "off", "on"} {
		flags := cli.RunFlags{Net: "lan", IPv6: value}
		e := &ttyExecer{sn: "demo"}
		cfg := e.fileInstaller(netFlagsFromRun(flags), nil)
		desired, err := desiredNetworkConfigFromOpts(cfg.Network)
		if err != nil {
			t.Fatal(err)
		}
		want := value == "on"
		fi := FileInstaller{cfg: cfg, macvlan: &db.MacvlanNetwork{Interface: "ymv-test", Parent: "br0"}}
		env := fi.netNSServiceEnv()
		if desired.IPv6 != want || env.IPv6 != want || networkOptsFromDesired(desired, "").IPv6 != want {
			t.Fatalf("IPv6 %q lost during install", value)
		}
		raw, err := renderDockerComposeNetwork(env, nil)
		if err != nil || !strings.Contains(raw, "enable_ipv6: "+map[bool]string{true: "true", false: "false"}[want]) {
			t.Fatalf("overlay %q: %v", raw, err)
		}
	}
}

func TestLANIPv6ServicePatch(t *testing.T) {
	current := db.ServiceNetworkConfig{Modes: []string{"lan", "ts"}, TSTags: []string{"tag:app"}}
	for _, tc := range []struct {
		args []string
		want bool
	}{
		{[]string{"--ipv6=on"}, true},
		{[]string{"--ts-ver=1.2.3"}, true},
		{[]string{"--ipv6=off"}, false},
		{[]string{"--ipv6=on"}, true},
		{[]string{"--net=svc"}, false},
	} {
		flags, _, err := cli.ParseServiceSet(tc.args)
		if err != nil {
			t.Fatal(err)
		}
		current, err = applyServiceNetworkPatch(current, flags)
		if err != nil || current.IPv6 != tc.want {
			t.Fatalf("patch %v: %+v, %v", tc.args, current, err)
		}
	}
	if _, err := applyServiceNetworkPatch(current, cli.ServiceSetFlags{IPv6: "on"}); err == nil {
		t.Fatal("accepted IPv6 without LAN")
	}
}

func TestVMIPv6LAN(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		plan := newVMNetworkPlan("demo", []string{"svc", "lan"}, vmNetworkInputs{LANIPv6: enabled, LANParent: "br0", LANParentIsBridge: true, ServiceIP: "192.168.100.2"})
		networks := plan.DBNetworks()
		if networks[0].IPv6 || networks[1].IPv6 != enabled {
			t.Fatalf("networks: %+v", networks)
		}
		if vmNetworkPlanFromDB("demo", networks).Interfaces[1].IPv6 != enabled || cloneVMRecoveryNetworks("copy", networks)[1].IPv6 != enabled {
			t.Fatal("lost LAN policy during recovery")
		}
		md := plan.MetadataNetworks()
		if strings.Contains(renderVMNetworkdUnit(md[1]), "IPv6AcceptRA=yes") != enabled || strings.Contains(renderVMNetworkYAML(md), "accept-ra: true") != enabled {
			t.Fatalf("unexpected Firecracker metadata for IPv6 %t", enabled)
		}
		devices := noCloudDevices(vmProvisionPlan{Network: plan, Metadata: vmMetadataConfig{Networks: md}})
		if devices["nic1"].(map[string]any)["accept-ra"] != enabled || devices["nic0"].(map[string]any)["accept-ra"] != false {
			t.Fatalf("unexpected QEMU metadata: %v", devices)
		}
		checkVMIPv6Filters(t, plan, enabled)
	}
}

func checkVMIPv6Filters(t *testing.T, plan vmNetworkPlan, enabled bool) {
	t.Helper()
	var filters int
	for _, cmd := range plan.SetupCommands() {
		if cmd[0] == "tc" && cmd[1] == "filter" {
			if cmd[4] != plan.Interfaces[1].Tap || !strings.Contains(strings.Join(cmd, " "), "protocol ipv6") {
				t.Fatalf("unexpected filter: %v", cmd)
			}
			filters++
		}
	}
	if enabled && filters != 0 || !enabled && filters != 2 {
		t.Fatalf("IPv6=%t, filters=%d", enabled, filters)
	}
}

func TestCronLANIPv6(t *testing.T) {
	var cfg FileInstallerCfg
	execer := &ttyExecer{
		s: newTestServer(t), sn: "cron-probe",
		rawRW: bytes.NewBufferString("payload"), rw: &bytes.Buffer{},
		installFunc: func(_ string, _ io.Reader, got FileInstallerCfg) error {
			cfg = got
			return nil
		},
	}
	if err := execer.dispatch([]string{"run", "--cron=0 3 * * *", "--net=lan", "--ipv6=on"}); err != nil {
		t.Fatal(err)
	}
	if cfg.Timer == nil || !cfg.Network.IPv6 || cfg.Network.Interfaces != "lan" {
		t.Fatal("scheduled payload lost its LAN settings")
	}
}
