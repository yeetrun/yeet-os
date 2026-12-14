// Copyright (c) 2026 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Command yeet-dashboard serves the host dashboard over an operator-only Unix socket.
package main

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/boldsoftware/sqlite"
	"github.com/yeetrun/yeet/pkg/catchrpc"
	"github.com/yeetrun/yeet/pkg/serviceid"
	webassets "github.com/yeetrun/yeet/pkg/yeet/web_run_assets"
	_ "modernc.org/sqlite"
)

//go:embed web/*
var assets embed.FS

type service struct {
	Schedule *jobSchedule         `json:"schedule,omitempty"`
	Name     string               `json:"name"`
	Type     string               `json:"type"`
	Info     catchrpc.ServiceInfo `json:"info"`
	Storage  *int64               `json:"storage"`
	URL      string               `json:"url,omitempty"`
}
type dashboard struct {
	db            *sqlite.DB
	rpc           *catchrpc.Client
	mu            sync.RWMutex
	services      []service
	hosts         []dashboardPeer
	storage       storageInventory
	inventoryTime int64
	events        []catchrpc.Event
	refresh       chan struct{}
	hostname      string
	hardware      hostHardware
	installedRAM  int64
	icons         iconLibrary
	chat          *chatServer
}

type limitedOutput struct {
	data []byte
	max  int
}

func (b *limitedOutput) Write(p []byte) (int, error) {
	keep := min(len(p), b.max-len(b.data))
	b.data = append(b.data, p[:keep]...)
	return len(p), nil
}
func command(ctx context.Context, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	out := limitedOutput{max: 2 << 20}
	diag := limitedOutput{max: 8192}
	cmd.Stdout = &out
	cmd.Stderr = &diag
	cmd.WaitDelay = time.Second
	if err := cmd.Run(); err != nil {
		return string(out.data), fmt.Errorf("%s: %w %s", name, err, strings.TrimSpace(string(diag.data)))
	}
	return string(out.data), nil
}

type endpoint func(*http.Request) (any, error)

func respond(f endpoint) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		v, err := f(r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
}
func (d *dashboard) service(r *http.Request) (service, error) {
	name := r.URL.Query().Get("name")
	if err := serviceid.Validate(name); err != nil {
		return service{}, err
	}
	d.mu.RLock()
	defer d.mu.RUnlock()
	for _, s := range d.services {
		if s.Name == name {
			return s, nil
		}
	}
	return service{}, fmt.Errorf("unknown service %q", name)
}
func (d *dashboard) action(action string) endpoint {
	return func(r *http.Request) (any, error) {
		s, err := d.service(r)
		if err != nil {
			return nil, err
		}
		args := []string{"--host=localhost", "--no-tty"}
		switch action {
		case "logs":
			args = append(args, "logs", "--lines", "120", s.Name)
		case "images":
			if s.Type != "docker-compose" {
				return nil, errors.New("image checks require a Compose service")
			}
			args = append(args, "docker", "outdated", s.Name, "--format=json")
		case "restart":
			args = append(args, "restart", s.Name)
		default:
			return nil, errors.New("unknown action")
		}
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
		defer cancel()
		result, err := command(ctx, "yeet", args...)
		if err == nil && action == "restart" {
			d.refreshSoon()
		}
		return result, err
	}
}
func (d *dashboard) refreshSoon() {
	select {
	case d.refresh <- struct{}{}:
	default:
	}
}
func (d *dashboard) peerSources() string {
	d.mu.RLock()
	defer d.mu.RUnlock()
	var sources strings.Builder
	for _, peer := range d.hosts {
		if peer.Origin != "" {
			sources.WriteString(" " + peer.Origin + "/dashboard/")
			sources.WriteString(" wss://" + strings.TrimPrefix(peer.Origin, "https://") + "/dashboard/ssh/")
		}
	}
	return sources.String()
}

func (d *dashboard) handler() http.Handler {
	mux := http.NewServeMux()
	for _, file := range []string{"novnc.js", "novnc-license.txt"} {
		mux.HandleFunc("GET /dashboard/"+file, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Content-Type-Options", "nosniff")
			http.ServeFileFS(w, r, assets, "web/"+file)
		})
	}
	for _, file := range []string{"ghostty-web.js", "ghostty-vt.wasm"} {
		mux.HandleFunc("GET /dashboard/"+file, func(w http.ResponseWriter, r *http.Request) { http.ServeFileFS(w, r, webassets.Ghostty, file) })
	}
	for route, file := range map[string]string{"/{$}": "index.html", "/dashboard/style.css": "style.css", "/dashboard/app.js": "app.js", "/dashboard/controls.js": "controls.js", "/dashboard/shell.js": "shell.js", "/dashboard/mark.svg": "mark.svg"} {
		mux.HandleFunc("GET "+route, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self' 'wasm-unsafe-eval'; style-src 'self' 'unsafe-inline'; connect-src 'self'"+d.peerSources()+"; object-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'none'")
			w.Header().Set("Referrer-Policy", "no-referrer")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("Cache-Control", "no-cache")
			http.ServeFileFS(w, r, assets, "web/"+file)
		})
	}
	mux.HandleFunc("GET /dashboard/yeet-connect-macos.tar.gz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Disposition", `attachment; filename="yeet-connect-macos.tar.gz"`)
		w.Header().Set("Content-Type", "application/gzip")
		w.Header().Set("Cache-Control", "no-cache")
		http.ServeFileFS(w, r, assets, "web/yeet-connect-macos.tar.gz")
	})
	mux.HandleFunc("GET /dashboard/icons/{name}", d.icons.serve)
	mux.HandleFunc("GET /dashboard/inventory", respond(func(r *http.Request) (any, error) {
		d.mu.RLock()
		defer d.mu.RUnlock()
		return map[string]any{"hosts": d.hosts, "hostname": d.hostname, "installedRAM": d.installedRAM, "hardware": d.hardware, "at": d.inventoryTime, "services": d.services, "storage": d.storage}, nil
	}))
	mux.HandleFunc("GET /dashboard/events", respond(func(r *http.Request) (any, error) {
		d.mu.RLock()
		defer d.mu.RUnlock()
		return append([]catchrpc.Event{}, d.events...), nil
	}))
	mux.HandleFunc("GET /dashboard/service", respond(func(r *http.Request) (any, error) { return d.service(r) }))
	mux.HandleFunc("GET /dashboard/history", respond(d.history))
	mux.HandleFunc("GET /dashboard/sample", respond(d.sample))
	for _, action := range []string{"logs", "images"} {
		mux.HandleFunc("GET /dashboard/"+action, respond(d.action(action)))
	}
	mux.HandleFunc("POST /dashboard/restart", respond(d.action("restart")))
	mux.HandleFunc("GET /dashboard/chat/stream", d.chat.stream)
	mux.HandleFunc("POST /dashboard/chat", respond(d.chat.handle))
	return mux
}
func (d *dashboard) listenEvents(ctx context.Context) {
	for ctx.Err() == nil {
		_ = d.rpc.Events(ctx, catchrpc.EventsRequest{All: true}, func(e catchrpc.Event) {
			if e.Type == "Heartbeat" {
				return
			}
			d.recordActivity(e)
			d.refreshSoon()
		})
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}
}

const schema = `CREATE TABLE IF NOT EXISTS samples (name TEXT, at INTEGER, cpu REAL, memory INTEGER, details TEXT, PRIMARY KEY(name,at)) WITHOUT ROWID;
 CREATE INDEX IF NOT EXISTS samples_at ON samples(at);
 CREATE TABLE IF NOT EXISTS chats (id TEXT PRIMARY KEY, owner TEXT NOT NULL, title TEXT NOT NULL, archived INTEGER NOT NULL DEFAULT 0, updated INTEGER NOT NULL);
 CREATE TABLE IF NOT EXISTS chat_pins (thread TEXT PRIMARY KEY) WITHOUT ROWID;
 CREATE TRIGGER IF NOT EXISTS archive_chat_pin AFTER UPDATE OF archived ON chats WHEN NEW.archived=1 BEGIN DELETE FROM chat_pins WHERE thread=NEW.id; END;
 CREATE TRIGGER IF NOT EXISTS delete_chat_pin AFTER DELETE ON chats BEGIN DELETE FROM chat_pins WHERE thread=OLD.id; END;
 CREATE TABLE IF NOT EXISTS chat_modes (owner TEXT NOT NULL, thread TEXT NOT NULL, mode TEXT NOT NULL CHECK(mode IN ('ask','auto','full')), PRIMARY KEY(owner,thread)) WITHOUT ROWID;
 CREATE TABLE IF NOT EXISTS chat_models (owner TEXT NOT NULL, thread TEXT NOT NULL, model TEXT NOT NULL, effort TEXT NOT NULL, PRIMARY KEY(owner,thread)) WITHOUT ROWID;
 CREATE TRIGGER IF NOT EXISTS delete_chat_model AFTER DELETE ON chats BEGIN DELETE FROM chat_models WHERE owner=OLD.owner AND thread=OLD.id; END;
 CREATE TABLE IF NOT EXISTS chat_titles (thread TEXT PRIMARY KEY, title TEXT, retry INTEGER NOT NULL DEFAULT 0);
 CREATE TRIGGER IF NOT EXISTS delete_chat_title AFTER DELETE ON chats BEGIN DELETE FROM chat_titles WHERE thread=OLD.id; END;
 CREATE TRIGGER IF NOT EXISTS delete_chat_mode AFTER DELETE ON chats BEGIN DELETE FROM chat_modes WHERE owner=OLD.owner AND thread=OLD.id; END;`

func run(parent context.Context, rpc *catchrpc.Client) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	state := os.Getenv("STATE_DIRECTORY")
	runtimeDir := os.Getenv("RUNTIME_DIRECTORY")
	if state == "" || runtimeDir == "" {
		return errors.New("STATE_DIRECTORY and RUNTIME_DIRECTORY are required")
	}
	db, err := sqlite.New(filepath.Join(state, "dashboard.sqlite"), 4)
	if err != nil {
		return err
	}
	defer closeResource(db)
	if err = db.Exec(ctx, schema); err != nil {
		return err
	}
	host, _ := os.Hostname()
	d := dashboard{db: db, rpc: rpc, refresh: make(chan struct{}, 1), hostname: host, installedRAM: installedMemory(ctx), hardware: readHostHardware("/")}
	// The first document needs the peer origins in its CSP even if the
	// inventory worker is still collecting slow service details.
	discovery, stop := context.WithTimeout(ctx, 3*time.Second)
	_, d.hosts = peerNames(discovery)
	stop()
	d.icons.dir = filepath.Join(state, "icons")
	if err := os.MkdirAll(d.icons.dir, 0700); err != nil {
		return err
	}
	d.icons.source = iconSource
	d.icons.client = &http.Client{Timeout: 6 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	d.chat = newChatServer(ctx, db)
	sock := filepath.Join(runtimeDir, "http.sock")
	if err = os.Remove(sock); err != nil && !os.IsNotExist(err) {
		return err
	}
	l, err := net.Listen("unix", sock)
	if err != nil {
		return err
	}

	var workers sync.WaitGroup
	inventoryReady := make(chan struct{})
	workers.Go(func() { d.inventoryLoop(ctx, inventoryReady) })
	workers.Go(func() { d.telemetry(ctx, inventoryReady) })
	workers.Go(func() { d.listenEvents(ctx) })
	workers.Go(func() { d.chat.titleLoop(ctx) })
	defer func() { cancel(); workers.Wait() }()
	srv := http.Server{Handler: d.handler(), ReadHeaderTimeout: 5 * time.Second, IdleTimeout: time.Minute}
	go func() { <-ctx.Done(); _ = srv.Close() }()
	err = srv.Serve(l)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
func closeResource(c io.Closer) {
	if err := c.Close(); err != nil {
		log.Printf("close: %v", err)
	}
}

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := run(ctx, catchrpc.NewUnixClient(catchrpc.LocalSocket)); err != nil {
		log.Fatal(err)
	}
}
