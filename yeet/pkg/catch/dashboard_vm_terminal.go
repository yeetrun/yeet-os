// Copyright (c) 2026 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style license in the LICENSE file.

package catch

import (
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

// Only the browser may create a waiting terminal. The Mac must present its
// single-use ticket from the same tailnet node, naming the same service.
type vmTerminalPairs struct {
	mu      sync.Mutex
	waiting map[string]*vmTerminalPair
}
type vmTerminalPair struct {
	node, service string
	client        chan *websocket.Conn
	done          chan struct{}
}

func (p *vmTerminalPairs) add(pair *vmTerminalPair) (string, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.waiting) >= 128 {
		return "", false
	}
	if p.waiting == nil {
		p.waiting = make(map[string]*vmTerminalPair)
	}
	ticket := rand.Text()
	p.waiting[ticket] = pair
	return ticket, true
}
func (p *vmTerminalPairs) forget(ticket string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.waiting, ticket)
}
func (p *vmTerminalPairs) claim(ticket, node, service string) *vmTerminalPair {
	p.mu.Lock()
	defer p.mu.Unlock()
	pair := p.waiting[ticket]
	if pair == nil || pair.node != node || pair.service != service {
		return nil
	}
	delete(p.waiting, ticket)
	return pair
}
func (s *Server) terminalNode(r *http.Request) (string, error) {
	if err := s.authorizeCaller(r.Context(), r.RemoteAddr, permissionManage, permissionSSH); err != nil {
		return "", err
	}
	who, err := s.whoIs(r.Context(), r.RemoteAddr)
	if err != nil {
		return "", err
	}
	if who == nil || who.Node == nil || who.Node.StableID == "" {
		return "", errors.New("missing tailnet node identity")
	}
	return string(who.Node.StableID), nil
}
func (s *Server) vmBrowserTerminal(w http.ResponseWriter, r *http.Request, service string) error {
	node, err := s.terminalNode(r)
	if err != nil {
		return err
	}
	conn, ok := upgradeRPCWebSocket(w, r)
	if !ok {
		return nil
	}
	defer closeWebSocketConn(conn, "VM browser")
	pair := &vmTerminalPair{node: node, service: service, client: make(chan *websocket.Conn), done: make(chan struct{})}
	defer close(pair.done)
	ticket, ok := s.vmTerminals.add(pair)
	if !ok {
		writeExecExit(conn, 1, "Too many pending connections")
		return nil
	}
	defer s.vmTerminals.forget(ticket)
	if err := conn.WriteJSON(map[string]string{"type": "pair", "ticket": ticket}); err != nil {
		return nil
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	input := terminalFrames(ctx, conn)
	select {
	case client := <-pair.client:
		if err := conn.WriteJSON(map[string]string{"type": "ready"}); err == nil {
			relayVMTerminal(ctx, conn, client, input)
		}
	case <-time.After(90 * time.Second):
		writeExecExit(conn, 1, "Connection request expired")
	case <-input: // Closed or sent input before the local operator connected.
	case <-ctx.Done():
	}
	return nil
}
func (s *Server) vmClientTerminal(w http.ResponseWriter, r *http.Request) {
	// Browsers cannot redeem tickets. Origin is supplied on every browser WS.
	if r.Header.Get("Origin") != "" || !websocket.IsWebSocketUpgrade(r) {
		http.Error(w, "Local client required", http.StatusForbidden)
		return
	}
	node, err := s.terminalNode(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	ticket, bearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !bearer {
		http.Error(w, "Missing connection ticket", http.StatusForbidden)
		return
	}
	pair := s.vmTerminals.claim(ticket, node, r.PathValue("name"))
	if pair == nil {
		http.Error(w, "Connection request expired or belongs to another device", http.StatusForbidden)
		return
	}
	conn, ok := upgradeRPCWebSocket(w, r)
	if !ok {
		return
	}
	defer closeWebSocketConn(conn, "VM client")
	select {
	case pair.client <- conn:
		<-pair.done
	case <-pair.done:
	case <-r.Context().Done():
	}
}

type terminalFrame struct {
	kind int
	data []byte
}

func terminalFrames(ctx context.Context, c *websocket.Conn) <-chan terminalFrame {
	out := make(chan terminalFrame)
	c.SetReadLimit(256 << 10)
	go func() {
		defer close(out)
		for {
			kind, data, err := c.ReadMessage()
			if err != nil {
				return
			}
			select {
			case out <- terminalFrame{kind, data}:
			case <-ctx.Done():
				return
			}
		}
	}()
	return out
}
func relayVMTerminal(ctx context.Context, browser, client *websocket.Conn, input <-chan terminalFrame) {
	output := terminalFrames(ctx, client)
	for {
		select {
		case frame, ok := <-input:
			if !ok || !frame.forward(client) {
				return
			}
		case frame, ok := <-output:
			if !ok || !frame.forward(browser) {
				return
			}
		case <-ctx.Done():
			return
		}
	}
}
func (f terminalFrame) forward(c *websocket.Conn) bool {
	_ = c.SetWriteDeadline(time.Now().Add(10 * time.Second))
	return c.WriteMessage(f.kind, f.data) == nil
}
