// Copyright (c) 2026 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style license in the LICENSE file.

package catch

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/yeetrun/yeet/pkg/db"
	"tailscale.com/client/tailscale/apitype"
	"tailscale.com/tailcfg"
)

func TestDashboardTerminalAuthorization(t *testing.T) {
	t.Setenv("YEET_DASHBOARD_SERVICE_ORIGINS", "https://console.example")
	for _, tc := range []struct {
		name, origin, service string
		kind                  db.ServiceType
		perms                 permissionSet
		want                  int
	}{
		{"foreign origin", "https://other.example", "editor", db.ServiceTypeSystemd, newPermissionSet(permissionSSH), 403},
		{"no origin", "", "editor", db.ServiceTypeSystemd, newPermissionSet(permissionSSH), 403},
		{"read only", "https://host.example", "editor", db.ServiceTypeSystemd, newPermissionSet(permissionRead), 403},
		{"invalid service", "https://host.example", "-arg", db.ServiceTypeSystemd, newPermissionSet(permissionSSH), 400},
		{"unknown service", "https://host.example", "missing", db.ServiceTypeSystemd, newPermissionSet(permissionSSH), 404},
		{"VM SSH only", "https://host.example", "editor", db.ServiceTypeVM, newPermissionSet(permissionSSH), 403},
		{"VM manage only", "https://host.example", "editor", db.ServiceTypeVM, newPermissionSet(permissionManage), 403},
		// VM pairing additionally requires a verified tailnet node.
		{"VM operator", "https://host.example", "editor", db.ServiceTypeVM, newPermissionSet(permissionSSH, permissionManage), 403},
		{"native shell", "https://host.example", "editor", db.ServiceTypeSystemd, newPermissionSet(permissionSSH), 400},
		{"paired shell reaches upgrade", "https://console.example", "editor", db.ServiceTypeDockerCompose, newPermissionSet(permissionSSH), 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newAuthzTestServer(t, tc.perms)
			seedRemovePromptService(t, s, "editor", tc.kind)
			r := httptest.NewRequest("GET", "https://host.example/dashboard/ssh/"+tc.service, nil)
			r.SetPathValue("name", tc.service)
			r.Header.Set("Origin", tc.origin)
			w := httptest.NewRecorder()
			s.dashboardTerminal(w, r)
			if w.Code != tc.want {
				t.Fatalf("got %d: %s", w.Code, w.Body.String())
			}
		})
	}
}

func TestTerminalDimensions(t *testing.T) {
	for _, n := range []int{0, -1, 65536, 120} {
		want := 80
		if n == 120 {
			want = n
		}
		if got := terminalDimension(strconv.Itoa(n), 80); got != want {
			t.Errorf("%d: got %d", n, got)
		}
	}
}

func TestVMTerminalHandoff(t *testing.T) {
	s := newAuthzTestServer(t, newPermissionSet(permissionManage, permissionSSH))
	who := s.cfg.WhoIsFunc
	s.cfg.WhoIsFunc = func(ctx context.Context, addr string) (*apitype.WhoIsResponse, error) {
		result, err := who(ctx, addr)
		if err == nil {
			result.Node = &tailcfg.Node{StableID: "workstation"}
		}
		return result, err
	}
	seedRemovePromptService(t, s, "editor", db.ServiceTypeVM)
	t.Setenv("YEET_DASHBOARD_SOCKET", "/unused")
	host := httptest.NewServer(s.HTTPSMux())
	defer host.Close()
	ws := "ws" + strings.TrimPrefix(host.URL, "http")
	origin := "https" + strings.TrimPrefix(host.URL, "http")
	browser, _, err := websocket.DefaultDialer.Dial(ws+"/dashboard/ssh/editor", http.Header{"Origin": {origin}})
	if err != nil {
		t.Fatal(err)
	}
	defer browser.Close()
	_ = browser.SetReadDeadline(time.Now().Add(5 * time.Second))
	var msg struct{ Type, Ticket string }
	if err := browser.ReadJSON(&msg); err != nil || msg.Type != "pair" || msg.Ticket == "" {
		t.Fatalf("pair: %v (%s)", err, msg.Type)
	}
	ticket := msg.Ticket
	rejected := func(name string, h http.Header) {
		t.Helper()
		c, res, err := websocket.DefaultDialer.Dial(ws+"/dashboard/connect/"+name, h)
		if c != nil {
			_ = c.Close()
		}
		if res != nil {
			defer res.Body.Close()
		}
		if err == nil || res == nil || res.StatusCode != http.StatusForbidden {
			t.Fatalf("unexpected ticket acceptance or status: %v, %v", res, err)
		}
	}
	header := http.Header{"Authorization": {"Bearer " + ticket}}
	rejected("editor", nil)
	rejected("other", header)
	rejected("editor", http.Header{"Origin": {origin}, "Authorization": {"Bearer " + ticket}})
	if s.vmTerminals.claim(ticket, "different-workstation", "editor") != nil {
		t.Fatal("ticket claimed by a different workstation")
	}
	client, _, err := websocket.DefaultDialer.Dial(ws+"/dashboard/connect/editor", header)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	_ = client.SetReadDeadline(time.Now().Add(5 * time.Second))
	if err := browser.ReadJSON(&msg); err != nil || msg.Type != "ready" {
		t.Fatalf("ready: %v (%s)", err, msg.Type)
	}
	rejected("editor", header)
	for _, direction := range []struct {
		from, to *websocket.Conn
		kind     int
		payload  string
	}{
		{browser, client, websocket.BinaryMessage, "hostname\r"},
		{client, browser, websocket.BinaryMessage, "editor\r\n"},
		{client, browser, websocket.TextMessage, `{"type":"exit","code":0}`},
	} {
		if err := direction.from.WriteMessage(direction.kind, []byte(direction.payload)); err != nil {
			t.Fatal(err)
		}
		kind, data, err := direction.to.ReadMessage()
		if err != nil || kind != direction.kind || string(data) != direction.payload {
			t.Fatalf("relay: %q, %v", data, err)
		}
	}
}
