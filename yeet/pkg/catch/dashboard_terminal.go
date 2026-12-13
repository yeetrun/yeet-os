// Copyright (c) 2026 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style license in the LICENSE file.

package catch

import (
	"net/http"
	"strconv"

	"github.com/yeetrun/yeet/pkg/catchrpc"
	"github.com/yeetrun/yeet/pkg/db"
	"github.com/yeetrun/yeet/pkg/serviceid"
)

// The browser supplies only the service identifier and terminal dimensions.
// Catch resolves the target and applies the grants before accepting any input.
func (s *Server) dashboardTerminal(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Origin") == "" || !allowServiceOrigin(w, r) {
		http.Error(w, "Dashboard origin not allowed", http.StatusForbidden)
		return
	}
	if err := s.authorizeCaller(r.Context(), r.RemoteAddr, permissionSSH); err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	name := r.PathValue("name")
	if err := serviceid.Validate(name); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	kind, err := s.serviceType(name)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	if kind == db.ServiceTypeVM {
		if s.cfg.Standalone {
			http.Error(w, "VM terminals require Yeet OS", http.StatusNotImplemented)
			return
		}
		if err := s.vmBrowserTerminal(w, r, name); err != nil {
			http.Error(w, err.Error(), http.StatusForbidden)
		}
		return
	}
	conn, ok := upgradeRPCWebSocket(w, r)
	if !ok {
		return
	}
	defer closeWebSocketConn(conn, "dashboard ssh")
	conn.SetReadLimit(256 << 10)
	req := catchrpc.ExecRequest{Service: name, Target: catchrpc.ExecTargetServiceShell, TTY: true, Term: "xterm-256color",
		Cols: terminalDimension(r.URL.Query().Get("cols"), 80), Rows: terminalDimension(r.URL.Query().Get("rows"), 24)}
	s.streamExec(r.Context(), conn, req)
}

func terminalDimension(value string, fallback int) int {
	n, err := strconv.ParseUint(value, 10, 16)
	if err != nil || n == 0 {
		return fallback
	}
	return int(n)
}
