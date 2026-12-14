// Copyright (c) 2026 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package catch

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"os"
	"strings"
	"time"

	"tailscale.com/client/tailscale/apitype"
)

// HTTPSMux serves the registry and dashboard on the Catch tailnet TLS listener.
func (s *Server) HTTPSMux() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/v2/", s.RegistryHandler())
	s.registerDashboard(mux)
	return mux
}

func (s *Server) dashboardReadOnly() bool {
	policy := os.Getenv("YEET_DASHBOARD_READ_ONLY")
	return policy == "1" || (s.cfg.Standalone && policy != "0")
}

// The private listener runs as the same operator as a Yeet OS host login.
// Register exact endpoints so new operator actions need an explicit grant.
func (s *Server) registerDashboard(mux *http.ServeMux) {
	socket := os.Getenv("YEET_DASHBOARD_SOCKET")
	if socket == "" {
		return
	}
	readOnly := s.dashboardReadOnly()
	origins := strings.Fields(os.Getenv("YEET_DASHBOARD_ORIGINS") + " " + os.Getenv("YEET_DASHBOARD_SERVICE_ORIGINS"))
	dialer := net.Dialer{Timeout: 3 * time.Second}
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return dialer.DialContext(ctx, "unix", socket)
	}, IdleConnTimeout: time.Minute}
	register := func(pattern string, chat bool, perms ...yeetPermission) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			// The browser connects to this Catch directly. An allowed origin never
			// substitutes for the calling device's own Tailscale read grant.
			if !allowDashboardOrigin(w, r, origins) {
				http.Error(w, "Dashboard origin or request not allowed", http.StatusForbidden)
				return
			}
			if err := s.authorizeCaller(r.Context(), r.RemoteAddr, perms...); err != nil {
				http.Error(w, err.Error(), http.StatusForbidden)
				return
			}
			owner, err := s.chatOwner(r, chat)
			if err != nil {
				http.Error(w, err.Error(), http.StatusForbidden)
				return
			}
			if r.URL.Path == "/dashboard/inventory" {
				s.inventoryHeaders(w, r, readOnly)
			}
			proxy := httputil.ReverseProxy{Transport: transport, Rewrite: func(p *httputil.ProxyRequest) {
				p.Out.URL.Scheme = "http"
				p.Out.URL.Host = "dashboard"
				p.Out.Host = "dashboard"
				p.Out.Header = make(http.Header)
				p.Out.Header.Set("X-Yeet-Owner", owner)
				if r.Method == "POST" {
					p.Out.Header.Set("Content-Type", "application/json")
				}
			}}
			proxy.ServeHTTP(w, r)
		})
	}
	for _, path := range []string{"/{$}", "/dashboard/style.css", "/dashboard/app.js", "/dashboard/controls.js", "/dashboard/shell.js", "/dashboard/yeet-connect-macos.tar.gz", "/dashboard/ghostty-web.js", "/dashboard/ghostty-vt.wasm", "/dashboard/mark.svg", "/dashboard/icons/{name}", "/dashboard/inventory", "/dashboard/history", "/dashboard/sample", "/dashboard/service", "/dashboard/events"} {
		register("GET "+path, false, permissionRead)
	}
	if readOnly {
		return
	}
	registerDashboardPreflights(mux)
	mux.HandleFunc("GET /dashboard/ssh/{name}", s.dashboardTerminal)
	if s.cfg.Standalone {
		// Execute as the visiting device, never via the metrics collector.
		mux.HandleFunc("GET /dashboard/logs", s.standaloneServiceCommand("logs", "--lines", "120"))
		mux.HandleFunc("GET /dashboard/images", s.standaloneServiceCommand("docker", "outdated", "--format=json"))
		mux.HandleFunc("POST /dashboard/restart", s.standaloneServiceCommand("restart"))
		mux.HandleFunc("POST /dashboard/chat", func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "Chat unavailable", http.StatusForbidden)
		})
		return
	}
	register("GET /dashboard/logs", false, permissionRead)
	register("GET /dashboard/novnc.js", false, permissionRead)
	register("GET /dashboard/novnc-license.txt", false, permissionRead)
	mux.HandleFunc("POST /dashboard/display/{name}", s.dashboardDisplay)
	mux.HandleFunc("POST /dashboard/machines", s.dashboardMachines)
	mux.HandleFunc("GET /dashboard/display/{name}", s.dashboardDisplay)
	register("GET /dashboard/images", false, permissionRead)
	mux.HandleFunc("GET /dashboard/cron/{name}", s.dashboardCron)
	mux.HandleFunc("POST /dashboard/cron/{name}", s.dashboardCron)
	mux.HandleFunc("GET /dashboard/cron/{name}/{run}", s.dashboardCron)
	mux.HandleFunc("GET /dashboard/connect/{name}", s.vmClientTerminal)
	register("POST /dashboard/restart", false, permissionManage)
	register("GET /dashboard/chat/stream", true, permissionManage, permissionSSH)
	register("POST /dashboard/chat", true, permissionManage, permissionSSH)
}

// Metrics-only pairings do not opt into service operations.
func allowDashboardOrigin(w http.ResponseWriter, r *http.Request, origins []string) bool {
	switch r.URL.Path {
	case "/dashboard/logs", "/dashboard/images", "/dashboard/restart":
		return allowServiceOrigin(w, r)
	case "/dashboard/inventory", "/dashboard/history", "/dashboard/sample", "/dashboard/events":
	default:
		return validDashboardRequest(r)
	}
	w.Header().Add("Vary", "Origin")
	origin := r.Header.Get("Origin")
	if len(r.Header.Values("Origin")) > 1 {
		return false
	}
	if origin == "" || origin == "https://"+r.Host {
		return true
	}
	if r.Method != http.MethodGet || !trustedDashboardOrigin(origin, origins) {
		return false
	}
	w.Header().Set("Access-Control-Allow-Origin", origin)
	return true
}

func (s *Server) inventoryHeaders(w http.ResponseWriter, r *http.Request, readOnly bool) {
	if readOnly {
		w.Header().Set("X-Yeet-Read-Only", "1")
		return
	}
	ssh := s.authorizeCaller(r.Context(), r.RemoteAddr, permissionSSH) == nil
	manage := s.authorizeCaller(r.Context(), r.RemoteAddr, permissionManage) == nil
	s.serviceActionHeaders(w, r, ssh, manage)
	if s.cfg.Standalone {
		return
	}
	if origin := r.Header.Get("Origin"); origin != "" && origin != "https://"+r.Host {
		return
	}
	if ssh {
		w.Header().Set("X-Yeet-Can-SSH", "1")
	}
	if viewer, _ := s.chatOwner(r, true); viewer != "" {
		w.Header().Set("X-Yeet-Viewer", viewer)
	}
	if manage {
		w.Header().Set("X-Yeet-Can-Manage", "1")
	}
}

func validDashboardRequest(r *http.Request) bool {
	if r.Method != "POST" {
		return true
	}
	origin := r.Header.Get("Origin")
	return dashboardJSON(r) && len(r.Header.Values("Origin")) <= 1 && (origin == "" || origin == "https://"+r.Host)
}
func dashboardOwner(who *apitype.WhoIsResponse) string {
	if who == nil || who.Node == nil {
		return ""
	}
	if len(who.Node.Tags) > 0 {
		if who.Node.StableID == "" {
			return ""
		}
		return "node/" + string(who.Node.StableID)
	}
	if who.UserProfile == nil || who.UserProfile.ID == 0 {
		return ""
	}
	return fmt.Sprintf("user/%d", who.UserProfile.ID)
}

func (s *Server) chatOwner(r *http.Request, required bool) (string, error) {
	if !required {
		return "", nil
	}
	who, err := s.whoIs(r.Context(), r.RemoteAddr)
	if err != nil {
		return "", err
	}
	owner := dashboardOwner(who)
	if owner == "" {
		return "", fmt.Errorf("missing tailnet identity")
	}
	return owner, nil
}
