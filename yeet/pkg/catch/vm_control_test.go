// Copyright (c) 2025 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package catch

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/yeetrun/yeet/pkg/db"
	"github.com/yeetrun/yeet/pkg/vm"
	"tailscale.com/client/tailscale/apitype"
	"tailscale.com/tailcfg"
)

func TestDashboardShutdownRequiresBothGrants(t *testing.T) {
	for _, perms := range []permissionSet{newPermissionSet(permissionManage), newPermissionSet(permissionSSH)} {
		s := newAuthzTestServer(t, perms)
		s.cfg.WhoIsFunc = func(context.Context, string) (*apitype.WhoIsResponse, error) {
			return &apitype.WhoIsResponse{Node: &tailcfg.Node{StableID: "client"}, CapMap: capMapForAuthzTest(perms)}, nil
		}
		if w := dashboardStopGuest(s, "micro"); w.Code != http.StatusForbidden {
			t.Fatalf("single grant allowed stop: %d %s", w.Code, w.Body)
		}
	}
}

func dashboardStopGuest(s *Server, name string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "https://host.example/dashboard/machines", strings.NewReader(`{"action":"stop","name":"`+name+`"}`))
	r.Header.Set("Origin", "https://host.example")
	r.Header.Set("X-Yeet-Dashboard", "1")
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.dashboardMachines(w, r)
	return w
}

func TestDashboardFirecrackerShutdown(t *testing.T) {
	fixtureHost(t)
	perms := newPermissionSet(permissionSSH, permissionManage)
	s := newAuthzTestServer(t, perms)
	s.cfg.WhoIsFunc = func(context.Context, string) (*apitype.WhoIsResponse, error) {
		return &apitype.WhoIsResponse{Node: &tailcfg.Node{StableID: "client"}, CapMap: capMapForAuthzTest(perms)}, nil
	}
	const ack = `{"protocol":1,"type":"poweroff","request_id":"test"}`
	for _, tc := range []struct {
		name, response, state string
		want                  int
	}{
		{"clean halt", ack, "inactive", 200},
		{"unexpected reboot", ack, "activating", 400},
		{"agent refused", `{"protocol":1,"type":"poweroff","request_id":"test","error":{"code":"unknown_request"}}`, "active", 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			socket, requests := startFakeVsockAgentWithRequests(t, tc.response)
			guest := &db.VMConfig{Engine: vm.Firecracker}
			guest.Sockets.VsockSocketPath = socket
			_, err := s.cfg.DB.MutateData(func(d *db.Data) error {
				d.Services = map[string]*db.Service{"micro": {Name: "micro", ServiceType: db.ServiceTypeVM, VM: guest}}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			t.Setenv("PATH", dir)
			t.Setenv("STATE_DIR", dir)
			t.Setenv("NEXT_STATE", tc.state)
			script := `#!/bin/sh
if [ "$1" != show ]; then
  echo "$@" >> "$STATE_DIR/mutation"
  exit 1
fi
if [ -f "$STATE_DIR/seen" ]; then echo "$NEXT_STATE"; else echo active; fi
echo yes > "$STATE_DIR/seen"
`
			if err := os.WriteFile(filepath.Join(dir, "systemctl"), []byte(script), 0755); err != nil {
				t.Fatal(err)
			}
			w := dashboardStopGuest(s, "micro")
			if w.Code != tc.want {
				t.Fatalf("status %d: %s", w.Code, w.Body)
			}
			select {
			case req := <-requests:
				if req.Type != "poweroff" {
					t.Fatalf("request: %+v", req)
				}
			default:
				t.Fatal("no poweroff request")
			}
			if _, err := os.Stat(filepath.Join(dir, "mutation")); !os.IsNotExist(err) {
				t.Fatal("forced systemd action on graceful stop")
			}
		})
	}
}

func TestDashboardMachinesOnlyControlsExistingGuests(t *testing.T) {
	fixtureHost(t)
	p := newPermissionSet(permissionSSH, permissionManage)
	s := newAuthzTestServer(t, p)
	s.cfg.WhoIsFunc = func(context.Context, string) (*apitype.WhoIsResponse, error) {
		return &apitype.WhoIsResponse{Node: &tailcfg.Node{StableID: "client"}, CapMap: capMapForAuthzTest(p)}, nil
	}
	_, err := s.cfg.DB.MutateData(func(d *db.Data) error {
		d.Services = map[string]*db.Service{"desk": {Name: "desk", ServiceType: db.ServiceTypeVM, VM: &db.VMConfig{Engine: vm.QEMU, QEMU: &db.VMQEMUConfig{Display: true}}}}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		body string
		want int
	}{
		{`{"action":"installers","name":"desk"}`, http.StatusOK},
		{`{"action":"installers","name":"missing"}`, http.StatusBadRequest},
		{`{"action":"options"}`, http.StatusBadRequest},
		{`{"action":"plan","name":"desk"}`, http.StatusBadRequest},
		{`{"action":"create","name":"desk"}`, http.StatusBadRequest},
		{`{"action":"create","name":"new","image":"ubuntu/26.04","network":"svc","cpus":2,"memory":"2g","disk":"16g"}`, http.StatusBadRequest},
		{`{"action":"start","name":"new"}`, http.StatusBadRequest},
	} {
		r := httptest.NewRequest("POST", "https://host.example/dashboard/machines", strings.NewReader(tc.body))
		r.Header.Set("Origin", "https://host.example")
		r.Header.Set("X-Yeet-Dashboard", "1")
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.dashboardMachines(w, r)
		if w.Code != tc.want {
			t.Errorf("%s: got %d, want %d: %s", tc.body, w.Code, tc.want, w.Body)
		}
	}
}

func TestDashboardDisplayRejectsForeignPeer(t *testing.T) {
	fixtureHost(t)
	t.Chdir(t.TempDir())
	qemuRunRoot = "run"
	id := uuid.NewString()
	if err := os.MkdirAll(qemuDir(id), 0700); err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("unix", qemuDisplay(id))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	p := newPermissionSet(permissionSSH, permissionManage)
	s := newAuthzTestServer(t, p)
	s.cfg.WhoIsFunc = func(context.Context, string) (*apitype.WhoIsResponse, error) {
		return &apitype.WhoIsResponse{Node: &tailcfg.Node{StableID: "client"}, CapMap: capMapForAuthzTest(p)}, nil
	}
	_, err = s.cfg.DB.MutateData(func(d *db.Data) error {
		d.Services = map[string]*db.Service{"desk": {Name: "desk", ServiceType: db.ServiceTypeVM, VM: &db.VMConfig{Engine: vm.QEMU, UUID: id, QEMU: &db.VMQEMUConfig{Display: true, UID: qemuUIDBase}}}}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	request := func(method, origin, query string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "https://host.example/dashboard/display/desk"+query, nil)
		r.SetPathValue("name", "desk")
		r.Header.Set("X-Yeet-Dashboard", "1")
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", origin)
		w := httptest.NewRecorder()
		s.dashboardDisplay(w, r)
		return w
	}
	const origin = "https://host.example"
	if request("POST", "https://other.example", "").Code != 403 {
		t.Fatal("allowed foreign origin")
	}
	w := request("POST", origin, "")
	var ticket struct{ Ticket string }
	if err := json.Unmarshal(w.Body.Bytes(), &ticket); err != nil || ticket.Ticket == "" {
		t.Fatalf("ticket: %s", w.Body)
	}
	url := "?ticket=" + ticket.Ticket
	if w = request("GET", origin, url); w.Code != 403 || !strings.Contains(w.Body.String(), "peer") {
		t.Fatalf("foreign display socket: %s", w.Body)
	}
	if w = request("GET", origin, url); w.Code != 403 || !strings.Contains(w.Body.String(), "ticket") {
		t.Fatalf("replayed ticket: %s", w.Body)
	}
}

func TestDashboardDisplayBinaryOnly(t *testing.T) {
	a, b := net.Pipe()
	defer b.Close()
	done := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(done)
		defer a.Close()
		upgrader := websocket.Upgrader{}
		ws, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer ws.Close()
		new(Server).bridgeDisplay(r, displayTarget{}, nil, a, ws)
	}))
	defer server.Close()
	ws, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()
	deadline := time.Now().Add(3 * time.Second)
	_ = b.SetDeadline(deadline)
	_ = ws.SetReadDeadline(deadline)
	if _, err := b.Write([]byte("RFB")); err != nil {
		t.Fatal(err)
	}
	kind, buf, err := ws.ReadMessage()
	if err != nil || kind != websocket.BinaryMessage || string(buf) != "RFB" {
		t.Fatalf("display greeting: %q %v", buf, err)
	}
	if err := ws.WriteMessage(websocket.TextMessage, []byte("keyboard")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("forwarded text frame")
	}
}

func TestQEMUBootIdentityAndExit(t *testing.T) {
	h := fixtureHost(t)
	h.Schema = 1
	h.Architecture = "amd64"
	h.Firecracker.Release = "pinned"
	h.QEMU.Version = "pinned"
	h.Firecracker.Binary = filepath.Join(qemuRunRoot, "untrusted")
	raw, err := json.Marshal(h)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(qemuRunRoot, "manifest.json")
	if err := os.WriteFile(p, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if err := CheckVMGeneration(t.TempDir(), p); err == nil || !strings.Contains(err.Error(), "artifact path") {
		t.Fatalf("accepted mutable path: %v", err)
	}
	ctx := t.Context()
	m := &db.VMConfig{Engine: vm.QEMU, UUID: uuid.NewString(), QEMU: &db.VMQEMUConfig{Machine: testQ35, UID: qemuUIDBase}}
	m.Sockets.APISocketPath = qemuMonitor(m.UUID)
	data := t.TempDir()
	cfg := Config{RootDir: data, ServicesRoot: t.TempDir()}
	s := &db.Service{Name: "desk", ServiceType: db.ServiceTypeVM, VM: m}
	if err := launchMachine(ctx, cfg, h, "", s); err == nil || !strings.Contains(err.Error(), "changed") {
		t.Fatalf("booted deleted service: %v", err)
	}
	cfg.DB = db.NewStore(filepath.Join(data, "db.json"), cfg.ServicesRoot)
	dv, err := cfg.DB.MutateData(func(d *db.Data) error { d.Services = map[string]*db.Service{s.Name: s}; return nil })
	if err != nil {
		t.Fatal(err)
	}
	if err := launchCommittedVM(ctx, cfg, h, dv.View(), s.Name); err == nil || !strings.Contains(err.Error(), "incomplete") {
		t.Fatalf("started unfinished machine: %v", err)
	}
	t.Chdir(t.TempDir())
	qemuRunRoot = "run"
	m.Sockets.APISocketPath = qemuMonitor(m.UUID)
	if err := os.MkdirAll(qemuDir(m.UUID), 0700); err != nil {
		t.Fatal(err)
	}
	monitor, err := net.Listen("unix", m.Sockets.APISocketPath)
	if err != nil {
		t.Fatal(err)
	}
	defer monitor.Close()
	if err := runLockedQEMU(ctx, h, m); err == nil || !strings.Contains(err.Error(), "already active") {
		t.Fatalf("displaced active VMM: %v", err)
	}
	if err := monitor.Close(); err != nil {
		t.Fatal(err)
	}
	// A stale socket directory from an interrupted boot must be removed
	// if the next launch fails before a VMM takes ownership.
	m.Console.SocketPath = filepath.Join(qemuDir(m.UUID), "missing", "serial")
	if err := runLockedQEMU(ctx, h, m); err == nil {
		t.Fatal("booted with incomplete hardware")
	}
	if _, err := os.Stat(qemuDir(m.UUID)); !os.IsNotExist(err) {
		t.Fatal("failed boot left a control directory behind")
	}
	done := make(chan error, 1)
	exit := errors.New("process exited")
	done <- exit
	kill := func() { t.Fatal("killed a completed process") }
	if err := resumeQEMU(ctx, m, done, kill); err == nil || !strings.Contains(err.Error(), exit.Error()) {
		t.Fatalf("missed early exit: %v", err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	killed := false
	if err := resumeQEMU(cancelled, m, done, func() { killed = true }); err == nil || !killed {
		t.Fatal("orphaned process after cancellation")
	}
	done <- exit
	if err := superviseQEMU(ctx, m, done, kill); !errors.Is(err, exit) {
		t.Fatal(err)
	}
}
