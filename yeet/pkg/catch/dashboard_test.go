// Copyright (c) 2026 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package catch

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"tailscale.com/client/tailscale/apitype"
	"tailscale.com/tailcfg"
)

func TestDashboardRouteGrants(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "u")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	backend := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, r.Header.Get("X-Yeet-Owner")) })}
	go func() { _ = backend.Serve(ln) }()
	t.Cleanup(func() { _ = backend.Close() })
	t.Setenv("YEET_DASHBOARD_SOCKET", socket)
	for _, test := range []struct {
		method, path string
		perms        permissionSet
		code         int
		owner        string
	}{
		{"GET", "/dashboard/yeet-connect-macos.tar.gz", newPermissionSet(permissionRead), 200, ""},
		{"GET", "/dashboard/yeet-connect-macos.tar.gz", newPermissionSet(), 403, ""},
		{"GET", "/dashboard/history", newPermissionSet(permissionRead), 200, ""},
		{"GET", "/dashboard/cron/sample", newPermissionSet(permissionRead), 403, ""},
		{"POST", "/dashboard/cron/sample", newPermissionSet(permissionRead), 403, ""},
		{"GET", "/dashboard/cron/sample/run", newPermissionSet(permissionRead), 403, ""},
		{"POST", "/dashboard/restart", newPermissionSet(permissionRead), 403, ""},
		{"POST", "/dashboard/restart", newPermissionSet(permissionManage), 200, ""},
		{"POST", "/dashboard/chat", newPermissionSet(permissionSSH), 403, ""},
		{"POST", "/dashboard/chat", newPermissionSet(permissionManage), 403, ""},
		{"POST", "/dashboard/chat", newPermissionSet(permissionManage, permissionSSH), 200, "user/17"},
		{"GET", "/dashboard/chat/stream", newPermissionSet(permissionManage), 403, ""},
		{"GET", "/dashboard/chat/stream", newPermissionSet(permissionManage, permissionSSH), 200, "user/17"},
		{"POST", "/dashboard/other", newPermissionSet(permissionManage, permissionSSH), 404, ""},
	} {
		s := newAuthzTestServer(t, test.perms)
		original := s.cfg.WhoIsFunc
		s.cfg.WhoIsFunc = func(ctx context.Context, addr string) (*apitype.WhoIsResponse, error) {
			v, e := original(ctx, addr)
			v.Node = &tailcfg.Node{}
			v.UserProfile = &tailcfg.UserProfile{ID: 17}
			return v, e
		}
		w := httptest.NewRecorder()
		r := httptest.NewRequest(test.method, test.path, nil)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Yeet-Dashboard", "1")
		r.Header.Set("X-Yeet-Owner", "unverified")
		s.HTTPSMux().ServeHTTP(w, r)
		if w.Code != test.code || w.Code == 200 && w.Body.String() != test.owner {
			t.Errorf("%s %s: %d %q", test.method, test.path, w.Code, w.Body.String())
		}
	}
}
func FuzzDashboardOrigin(f *testing.F) {
	f.Add("https://dashboard.example", "1", "application/json")
	f.Add("https://foreign.example", "1", "application/json")
	f.Add("https://peer.example", "1", "application/json")
	f.Add("", "", "text/plain")
	f.Fuzz(func(t *testing.T, origin, marker, content string) {
		r := httptest.NewRequest("POST", "https://dashboard.example/dashboard/chat", nil)
		r.Header.Set("Origin", origin)
		r.Header.Set("X-Yeet-Dashboard", marker)
		r.Header.Set("Content-Type", content)
		want := (origin == "" || origin == "https://dashboard.example") && marker == "1" && content == "application/json"
		if validDashboardRequest(r) != want {
			t.Fatal("unexpected request boundary")
		}
		const peer = "https://peer.example"
		r.Method = http.MethodGet
		r.URL.Path = "/dashboard/sample"
		w := httptest.NewRecorder()
		allowed := allowDashboardOrigin(w, r, []string{peer})
		if allowed != (origin == "" || origin == "https://dashboard.example" || origin == peer) || (w.Header().Get("Access-Control-Allow-Origin") == peer) != (origin == peer) {
			t.Fatal("unexpected dashboard peer access")
		}
	})
}

func TestDashboardPeerReads(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "u")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	backend := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })}
	go func() { _ = backend.Serve(ln) }()
	t.Cleanup(func() { _ = backend.Close() })
	t.Setenv("YEET_DASHBOARD_SOCKET", socket)
	const origin = "https://console.example"
	t.Setenv("YEET_DASHBOARD_ORIGINS", origin)
	t.Setenv("YEET_DASHBOARD_READ_ONLY", "1")
	for _, tc := range []struct {
		path, from string
		read       bool
		code       int
		cors       string
	}{
		{"inventory", origin, true, 204, origin},
		{"history", origin, false, 403, origin},
		{"sample", origin + ".invalid", true, 403, ""},
		{"inventory", "", true, 204, ""},
		{"events", origin, true, 204, origin},
		{"logs", origin, true, 404, ""},
		{"ssh/demo", origin, true, 404, ""},
	} {
		perms := newPermissionSet()
		if tc.read {
			perms = newPermissionSet(permissionRead)
		}
		r := httptest.NewRequest("GET", "https://node.example/dashboard/"+tc.path, nil)
		r.Header.Set("Origin", tc.from)
		w := httptest.NewRecorder()
		newAuthzTestServer(t, perms).HTTPSMux().ServeHTTP(w, r)
		if w.Code != tc.code || w.Header().Get("Access-Control-Allow-Origin") != tc.cors || w.Header().Get("X-Yeet-Can-Manage") != "" {
			t.Errorf("%+v: %d %v", tc, w.Code, w.Header())
		}
	}
}
