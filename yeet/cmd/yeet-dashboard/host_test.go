// Copyright (c) 2026 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/yeetrun/yeet/pkg/catchrpc"
)

func writeFile(t *testing.T, path, text string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), mode); err != nil {
		t.Fatal(err)
	}
}
func TestCPUAndWorkingSet(t *testing.T) {
	root := t.TempDir()
	for p, v := range map[string]string{"proc/stat": "cpu 20 0 0 80 0 0 0 0\ncpu0 1", "proc/meminfo": "MemTotal: 100 kB\nMemAvailable: 75 kB", "proc/net/route": "eth0 00000000 0 1", "proc/net/dev": "eth0: 1000 0 0 0 0 0 0 0 1000 0 0 0 0 0 0 0\ntun0: 50 0 0 0 0 0 0 0 400 0 0 0 0 0 0 0", "sys/class/net/eth0/ifindex": "2", "sys/class/net/tun0/ifindex": "4", "group/cpu.stat": "usage_usec 200000", "group/memory.current": "1000", "group/memory.stat": "inactive_file 200"} {
		writeFile(t, filepath.Join(root, p), v, 0600)
	}
	dir := filepath.Join(root, "group")
	prev := counters{cpu: [10]int64{10, 0, 0, 40}, links: map[string]netCount{"eth0/2": {400, 600}, "tun0/3": {1, 1}}, when: time.Now(), groups: map[string]int64{dir: 100000}}
	cur := counters{when: prev.when.Add(time.Second), groups: map[string]int64{}}
	host, err := hostReading(root, &prev, &cur)
	if err != nil {
		t.Fatal(err)
	}
	if *host.Memory != 25600 || *host.CPU < 19.99 || *host.CPU > 20.01 || *host.Details.(hostDetails).Network != 1000 {
		t.Fatal(host)
	}
	d := host.Details.(hostDetails)
	if len(d.Interfaces) != 2 || d.Interfaces["tun0"][0] != nil || *d.Receive != 600 || *d.Send != 400 || d.CPUTime["user"] != 20 {
		t.Fatal(d)
	}
	part := groupReading(dir, &prev, &cur)
	if *part.Memory != 800 || *part.CPU != 10 {
		t.Fatal(part)
	}
}
func TestDashboardLifecycle(t *testing.T) {
	// Exercise a fresh empty state directory and an actual HTTP listener. The
	// operator commands and Catch endpoint are isolated from the machine running CI.
	dir := t.TempDir()
	t.Setenv("STATE_DIRECTORY", dir)
	t.Setenv("RUNTIME_DIRECTORY", dir)
	t.Setenv("PATH", dir)
	for name, script := range map[string]string{"zpool": "echo 'pool\t512\t2048\tONLINE'", "lsblk": `echo '{"blockdevices":[{"name":"sda","size":4096,"type":"disk","model":"Test"}]}'`, "findmnt": `echo '{"filesystems":[{"source":"/dev/sda1","target":"/","size":1024,"used":256,"avail":768}]}'`, "zfs": "echo 'pool/app\t123\t2048\t/pool/app'", "tailscale": "echo '{}'", "systemctl": "echo 'Id=app.service';echo 'ControlGroup=/system.slice/app.service'", "docker": `if [ "$1" = ps ]; then echo id; else echo '1 catch-app part'; fi`, "yeet": `echo "$*"`} {
		writeFile(t, filepath.Join(dir, name), "#!/bin/sh\n"+script+"\n", 0700)
	}
	rpcServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/rpc" {
			http.NotFound(w, r)
			return
		}
		var q struct{ Method string }
		_ = json.NewDecoder(r.Body).Decode(&q)
		var result any = []object{{"name": "app", "type": "systemd"}}
		if q.Method == "catch.ServiceInfo" {
			result = object{"found": true, "info": object{"name": "app", "paths": object{"serviceRootZfs": "pool/app"}}}
		}
		_ = json.NewEncoder(w).Encode(object{"jsonrpc": "2.0", "result": result})
	}))
	defer rpcServer.Close()
	rpc := catchrpc.NewClient("127.0.0.1", rpcServer.Listener.Addr().(*net.TCPAddr).Port)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- run(ctx, rpc) }()
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", filepath.Join(dir, "http.sock"))
	}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: time.Second}
	get := func(path string) (string, int) {
		resp, err := client.Get("http://local" + path)
		if err != nil {
			return "", 0
		}
		defer closeResource(resp.Body)
		b, _ := io.ReadAll(resp.Body)
		return string(b), resp.StatusCode
	}
	var inventory string
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		inventory, _ = get("/dashboard/inventory")
		if strings.Contains(inventory, `"storage":123`) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !strings.Contains(inventory, `"storage":123`) {
		t.Fatalf("missing service: %s", inventory)
	}
	if logs, code := get("/dashboard/logs?name=app"); code != 200 || !strings.Contains(logs, "logs --lines 120 app") {
		t.Fatal(code, logs)
	}
	if _, code := get("/dashboard/images?name=app"); code != 400 {
		t.Fatal(code)
	}
	for _, path := range []string{"/", "/dashboard/app.js", "/dashboard/style.css", "/dashboard/service?name=app", "/dashboard/events", "/dashboard/history?range=1h", "/dashboard/sample"} {
		if _, code := get(path); code != 200 {
			t.Fatal(path, code)
		}
	}
	groups := activeGroups(ctx, []service{{Name: "app", Type: "systemd"}})
	if len(groups) == 0 || groups[0].service != "app" {
		t.Fatal(groups)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("shutdown timed out")
	}
}

func TestAppDiscovery(t *testing.T) {
	status := http.StatusOK
	peer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "HEAD" {
			t.Errorf("method %s", r.Method)
		}
		w.WriteHeader(status)
	}))
	defer peer.Close()
	name := strings.TrimPrefix(peer.URL, "https://")
	if got := discoverApp(t.Context(), peer.Client(), name); got != peer.URL {
		t.Fatalf("URL %q", got)
	}
	status = http.StatusNotFound
	if got := discoverApp(t.Context(), peer.Client(), name); got != "" {
		t.Fatalf("unexpected URL %q", got)
	}
}

func TestHostMetricAccounting(t *testing.T) {
	before := [10]int64{100, 100, 100, 100, 100, 100, 100, 100, 50, 50}
	after := [10]int64{130, 105, 110, 140, 110, 102, 101, 102, 60, 53}
	busy, parts := cpuUsage(before, after)
	if busy == nil || *busy != 50 || parts["guest"] != 13 || parts["user"] != 22 || parts["wait"] != 10 || parts["idle"] != 40 {
		t.Fatal(busy, parts)
	}
	ram := memoryUsage(map[string]int64{"MemTotal": 1000, "MemFree": 200, "Buffers": 50, "Cached": 250, "Shmem": 100}, "size  4  102400\n")
	if ram == nil || *ram != (ramUsage{Other: 500 * 1024, Cache: 200 * 1024, ARC: 100 * 1024, Free: 200 * 1024}) {
		t.Fatal(ram)
	}
	if loadAverage("NaN 0 0") != nil {
		t.Fatal("invalid load average")
	}
}

func TestTemperaturePinsSurviveHwmonRenumbering(t *testing.T) {
	root := t.TempDir()
	dev := filepath.Join(root, "sys/devices/pci0/0000:01:00.0/nvme/nvme1")
	if err := os.MkdirAll(dev, 0755); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "sys/class/hwmon/hwmon3")
	writeFile(t, filepath.Join(dir, "name"), "nvme", 0600)
	writeFile(t, filepath.Join(dir, "temp1_input"), "42100", 0600)
	writeFile(t, filepath.Join(dir, "temp1_label"), "Composite", 0600)
	if err := os.Symlink(dev, filepath.Join(dir, "device")); err != nil {
		t.Fatal(err)
	}
	sensors := temperatures(root)
	if len(sensors) != 1 || sensors[0].Celsius != 42.1 || sensors[0].Label != "Composite" {
		t.Fatal(sensors)
	}
	if err := os.Rename(dir, filepath.Join(filepath.Dir(dir), "hwmon5")); err != nil {
		t.Fatal(err)
	}
	if got := temperatures(root); len(got) != 1 || got[0].ID != sensors[0].ID {
		t.Fatal(got)
	}
}
func FuzzHostMemoryAndLoad(f *testing.F) {
	f.Add("size 4 1048576\n", "1.25 2.53 0.15")
	f.Fuzz(func(t *testing.T, stats, load string) {
		ram := memoryUsage(map[string]int64{"MemTotal": 4096, "MemFree": 1024, "Cached": 512}, stats)
		if ram.Other+ram.Cache+ram.Free+ram.ARC != 4096*1024 {
			t.Fatal(ram)
		}
		_ = loadAverage(load)
	})
}

func TestGuestNetworkTotals(t *testing.T) {
	root := t.TempDir()
	vm := &catchrpc.ServiceVM{Networks: []catchrpc.ServiceVMNetwork{{HostTap: "tap0"}, {HostTap: "tap1"}}}
	for i, n := range vm.Networks {
		dir := filepath.Join(root, n.HostTap)
		writeFile(t, filepath.Join(dir, "ifindex"), strconv.Itoa(i+10), 0600)
		writeFile(t, filepath.Join(dir, "statistics/tx_bytes"), "100", 0600)
		writeFile(t, filepath.Join(dir, "statistics/rx_bytes"), "25", 0600)
	}
	n, key := vmTraffic(root, vm, "boot")
	if n == nil || *n != (netCount{200, 50}) || key != "boot/10/11" {
		t.Fatal(n, key)
	}
	vm.Networks[1].HostTap = "missing"
	if n, _ = vmTraffic(root, vm, "boot"); n != nil {
		t.Fatal("partial VM totals", n)
	}
}

func TestModuleCapacity(t *testing.T) {
	props := "MEMORY_ARRAY_MAX_CAPACITY=128000\nMEMORY_DEVICE_0_SIZE=16000\nMEMORY_DEVICE_0_VOLATILE_SIZE=16000\nMEMORY_DEVICE_1_SIZE=8000\nMEMORY_DEVICE_2_SIZE=0"
	if got := moduleCapacity(props); got != 24000 {
		t.Fatalf("mixed memory modules: got %d", got)
	}
	if got := moduleCapacity(props + "\nMEMORY_DEVICE_3_SIZE=unknown"); got != 0 {
		t.Fatalf("incomplete firmware inventory: got %d", got)
	}
}

func TestHostHardware(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "sys/firmware/devicetree/base/model"), "Example board\x00", 0600)
	if got := readHostHardware(root); got.Product != "Example board" || got.Cores != 0 || got.UsableRAM != 0 {
		t.Fatalf("sparse hardware: %+v", got)
	}
	for path, value := range map[string]string{
		"sys/class/dmi/id/product_name": "Desktop",
		"proc/cpuinfo":                  "model name : Example CPU",
		"proc/stat":                     "cpu 0 0 0 0 0 0 0 0\ncpu0 0\ncpu1 0\ncpu2 0",
		"proc/meminfo":                  "MemTotal: 8192 kB",
		"sys/devices/system/cpu/cpu0/topology/core_cpus_list": "0-1",
		"sys/devices/system/cpu/cpu1/topology/core_cpus_list": "0-1",
		"sys/devices/system/cpu/cpu2/topology/core_cpus_list": "2",
	} {
		writeFile(t, filepath.Join(root, path), value, 0600)
	}
	h := readHostHardware(root)
	if h.Product != "Desktop" || h.Processor != "Example CPU" || h.Cores != 2 || h.LogicalCPUs != 3 || h.UsableRAM != 8<<20 {
		t.Fatalf("unexpected hardware: %+v", h)
	}
}

func TestWorkspaceDashboardPeers(t *testing.T) {
	peers := workspacePeers([]string{"localhost", "node", "node.example.test.", "100.64.0.2", "offline", "https://outside.example", "invalid"}, map[string]tailnetPeer{
		"a": {DNSName: "node.example.test.", TailscaleIPs: []string{"100.64.0.2"}},
		"b": {DNSName: "unlisted.example.test."},
		"c": {DNSName: "invalid.example; script-src *"},
	})
	if len(peers) != 4 || peers[0].Name != "node" || peers[1].Name != "offline" || peers[1].Origin != "" {
		t.Fatalf("hosts: %+v", peers)
	}
	d := dashboard{hosts: peers}
	if got := d.peerSources(); got != " https://node.example.test/dashboard/ wss://node.example.test/dashboard/ssh/" {
		t.Fatalf("sources: %q", got)
	}
}

func FuzzDashboardPeerSources(f *testing.F) {
	f.Add("node", "node.example.test.")
	f.Add("node", "node.example; script-src *")
	f.Fuzz(func(t *testing.T, host, dns string) {
		peers := workspacePeers([]string{host}, map[string]tailnetPeer{"id": {DNSName: dns}})
		d := dashboard{hosts: peers}
		sources := d.peerSources()
		if sources == "" {
			return
		}
		name := strings.TrimSuffix(strings.ToLower(dns), ".")
		want := " https://" + name + "/dashboard/ wss://" + name + "/dashboard/ssh/"
		if sources != want || strings.ContainsAny(sources, ";*?#@") || len(strings.Fields(sources)) != 2 {
			t.Fatalf("unexpected connection policy %q", sources)
		}
	})
}
