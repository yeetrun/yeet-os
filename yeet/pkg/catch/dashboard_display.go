// Copyright (c) 2025 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package catch

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/yeetrun/yeet/pkg/db"
	"github.com/yeetrun/yeet/pkg/serviceid"
)

type displayTarget struct {
	node, host, service, instance string
	uid                           uint32
}
type displayTicket struct {
	target  displayTarget
	socket  os.FileInfo
	expires time.Time
}
type displayTickets struct {
	mu      sync.Mutex
	pending map[string]displayTicket
}

func (t *displayTickets) issue(target displayTarget, socket os.FileInfo, now time.Time) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.pending == nil {
		t.pending = map[string]displayTicket{}
	}
	for id, v := range t.pending {
		if !now.Before(v.expires) {
			delete(t.pending, id)
		}
	}
	if len(t.pending) >= 128 {
		return ""
	}
	id := rand.Text()
	t.pending[id] = displayTicket{target, socket, now.Add(20 * time.Second)}
	return id
}

func (t *displayTickets) claim(id string, target displayTarget, socket os.FileInfo, now time.Time) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	ticket, ok := t.pending[id]
	delete(t.pending, id)
	return ok && now.Before(ticket.expires) && ticket.target == target && os.SameFile(socket, ticket.socket)
}

func (s *Server) displayTarget(r *http.Request) (displayTarget, os.FileInfo, error) {
	var target displayTarget
	if len(r.Header.Values("Origin")) != 1 || r.Header.Get("Origin") != "https://"+r.Host || !validDashboardRequest(r) {
		return target, nil, errors.New("invalid display origin")
	}
	node, err := s.terminalNode(r)
	if err != nil {
		return target, nil, err
	}
	name := r.PathValue("name")
	if err := serviceid.Validate(name); err != nil {
		return target, nil, err
	}
	row, err := s.serviceView(name)
	if err != nil {
		return target, nil, err
	}
	m := row.AsStruct().VM
	if err := checkDisplay(m); err != nil {
		return target, nil, err
	}
	info, err := os.Lstat(qemuDisplay(m.UUID))
	if err != nil || info.Mode()&os.ModeSocket == 0 {
		return target, nil, errors.New("display unavailable")
	}
	return displayTarget{node, r.Host, name, m.UUID, m.QEMU.UID}, info, nil
}

func (s *Server) dashboardDisplay(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	target, info, err := s.displayTarget(r)
	if err != nil {
		http.Error(w, "VM display unavailable", http.StatusForbidden)
		return
	}
	if r.Method == http.MethodPost {
		ticket := s.displays.issue(target, info, time.Now())
		if ticket == "" {
			http.Error(w, "too many pending sessions", http.StatusTooManyRequests)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"ticket": ticket})
		return
	}
	if !s.displays.claim(r.URL.Query().Get("ticket"), target, info, time.Now()) {
		http.Error(w, "invalid display ticket", http.StatusForbidden)
		return
	}
	dialer := net.Dialer{Timeout: 3 * time.Second}
	session, err := dialer.DialContext(r.Context(), "unix", qemuDisplay(target.instance))
	if err != nil {
		http.Error(w, "display offline", http.StatusServiceUnavailable)
		return
	}
	defer func() { _ = session.Close() }()
	if !qemuPeer(session, target.uid) {
		http.Error(w, "invalid display peer", http.StatusForbidden)
		return
	}
	ws, ok := upgradeRPCWebSocket(w, r)
	if !ok {
		return
	}
	defer func() { _ = ws.Close() }()
	s.bridgeDisplay(r, target, info, session, ws)
}

func checkDisplay(m *db.VMConfig) error {
	if m == nil || m.Engine != "qemu" || m.QEMU == nil || !m.QEMU.Display || m.QEMU.UID < qemuUIDBase || m.QEMU.UID >= qemuUIDLimit {
		return errors.New("display disabled")
	}
	if id, err := uuid.Parse(m.UUID); err != nil || id.String() != m.UUID {
		return errors.New("invalid machine")
	}
	return nil
}

func (s *Server) bridgeDisplay(r *http.Request, target displayTarget, info os.FileInfo, session net.Conn, ws *websocket.Conn) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Hour)
	defer cancel()
	relayDisplay(ws, session, cancel)
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			next, current, err := s.displayTarget(r.WithContext(ctx))
			if err != nil || target != next || !os.SameFile(info, current) {
				return
			}
		}
	}
}

func relayDisplay(ws *websocket.Conn, session net.Conn, cancel context.CancelFunc) {
	ws.SetReadLimit(1 << 20)
	go func() {
		defer cancel()
		for {
			kind, reader, err := ws.NextReader()
			if err != nil || kind != websocket.BinaryMessage {
				return
			}
			if err := session.SetWriteDeadline(time.Now().Add(15 * time.Second)); err != nil {
				return
			}
			if _, err = io.Copy(session, reader); err != nil {
				return
			}
		}
	}()
	go func() {
		defer cancel()
		sendFrames(ws, session)
	}()
}

func sendFrames(ws *websocket.Conn, session net.Conn) {
	buf := make([]byte, 32<<10)
	for {
		n, err := session.Read(buf)
		if n > 0 {
			if err := ws.SetWriteDeadline(time.Now().Add(15 * time.Second)); err != nil {
				return
			}
			if ws.WriteMessage(websocket.BinaryMessage, buf[:n]) != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}
