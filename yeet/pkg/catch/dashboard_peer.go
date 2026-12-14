// Copyright (c) 2026 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style license in the LICENSE file.

package catch

import (
	"net/http"
	"os"
	"slices"
	"strings"
)

// A trusted dashboard can act as the visiting device. Never infer this trust
// from metrics pairing, DNS suffixes, or the server hosting the dashboard.
func trustedDashboardOrigin(origin string, allowed []string) bool {
	return strings.HasPrefix(origin, "https://") && slices.Contains(allowed, origin)
}

func pairedServiceOrigin(r *http.Request) bool {
	return len(r.Header.Values("Origin")) == 1 && trustedDashboardOrigin(r.Header.Get("Origin"),
		strings.Fields(os.Getenv("YEET_DASHBOARD_SERVICE_ORIGINS")))
}

func dashboardJSON(r *http.Request) bool {
	return r.Header.Get("X-Yeet-Dashboard") == "1" && r.Header.Get("Content-Type") == "application/json"
}

func allowServiceOrigin(w http.ResponseWriter, r *http.Request) bool {
	w.Header().Add("Vary", "Origin")
	if len(r.Header.Values("Origin")) > 1 || (r.Method == http.MethodPost && !dashboardJSON(r)) {
		return false
	}
	origin := r.Header.Get("Origin")
	if origin == "" || origin == "https://"+r.Host {
		return true
	}
	if !pairedServiceOrigin(r) {
		return false
	}
	w.Header().Set("Access-Control-Allow-Origin", origin)
	return true
}

// Preflights never execute an operation. The POST handlers check the origin,
// JSON marker and target host's manage grant on every request.
func registerDashboardPreflights(mux *http.ServeMux) {
	for _, path := range []string{"/dashboard/restart", "/dashboard/cron/{name}"} {
		mux.HandleFunc("OPTIONS "+path, func(w http.ResponseWriter, r *http.Request) {
			if !pairedServiceOrigin(r) || r.Header.Get("Access-Control-Request-Method") != http.MethodPost {
				http.Error(w, "Dashboard preflight not allowed", http.StatusForbidden)
				return
			}
			w.Header().Set("Vary", "Origin, Access-Control-Request-Method")
			w.Header().Set("Access-Control-Allow-Origin", r.Header.Get("Origin"))
			w.Header().Set("Access-Control-Allow-Methods", "POST")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type, X-Yeet-Dashboard")
			w.WriteHeader(http.StatusNoContent)
		})
	}
}

// Advertise only supported actions. Never expose the local chat viewer ID.
func (s *Server) serviceActionHeaders(w http.ResponseWriter, r *http.Request, ssh, manage bool) {
	if origin := r.Header.Get("Origin"); origin != "" && origin != "https://"+r.Host {
		if !pairedServiceOrigin(r) {
			return
		}
		w.Header().Set("Access-Control-Expose-Headers", "X-Yeet-Service-Actions")
	}
	actions := []string{"logs", "images"}
	if ssh {
		actions = append(actions, "ssh")
	}
	if manage {
		actions = append(actions, "restart")
		if !s.cfg.Standalone {
			actions = append(actions, "cron")
		}
	}
	if !s.cfg.Standalone && canOperateVM(ssh, manage) {
		actions = append(actions, "vm-ssh")
		if offersLocalMachines(r) {
			actions = append(actions, "machines")
		}
	}
	w.Header().Set("X-Yeet-Service-Actions", strings.Join(actions, " "))
}

func offersLocalMachines(r *http.Request) bool {
	return !pairedServiceOrigin(r) && len(vmCapabilities().Engines) > 0
}

func canOperateVM(ssh, manage bool) bool { return ssh && manage }
