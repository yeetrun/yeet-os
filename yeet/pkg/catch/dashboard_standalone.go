// Copyright (c) 2026 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style license in the LICENSE file.

package catch

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/yeetrun/yeet/pkg/catchrpc"
	"github.com/yeetrun/yeet/pkg/db"
	"github.com/yeetrun/yeet/pkg/serviceid"
)

type dashboardOutput struct {
	mu   sync.Mutex
	data bytes.Buffer
}

func (b *dashboardOutput) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.data.Write(p[:min(len(p), (2<<20)-b.data.Len())])
	return len(p), nil
}

// Standalone dashboards have no local admin socket. Use only the fixed service operations registered by Catch,
// with the CLI permission classifier and the visiting tailnet device's identity.
func (s *Server) standaloneServiceCommand(args ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if !allowServiceOrigin(w, r) {
			http.Error(w, "Dashboard origin or request not allowed", http.StatusForbidden)
			return
		}
		name := r.URL.Query().Get("name")
		req := catchrpc.ExecRequest{Target: catchrpc.ExecTargetServiceCommand, Service: name, Args: args}
		if err := s.authorizeExecRequest(r.Context(), r.RemoteAddr, req); err != nil {
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}
		if serviceid.Validate(name) != nil || name == SystemService {
			http.Error(w, "Invalid service", http.StatusBadRequest)
			return
		}
		kind, err := s.serviceType(name)
		if err != nil {
			http.Error(w, "Service not found", http.StatusNotFound)
			return
		}
		if args[0] == "docker" && kind != db.ServiceTypeDockerCompose {
			http.Error(w, "Compose service required", http.StatusBadRequest)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
		defer cancel()
		var out dashboardOutput
		e := ttyExecer{s: s, ctx: ctx, sn: name, target: req.Target, args: append([]string(nil), args...), rawRW: readWriter{Reader: strings.NewReader(""), Writer: &out}}
		if err := e.run(); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(out.data.String())
	}
}
