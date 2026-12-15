// Copyright (c) 2025 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package catch

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/yeetrun/yeet/pkg/cli"
	"github.com/yeetrun/yeet/pkg/db"
	"github.com/yeetrun/yeet/pkg/registry"
	"tailscale.com/client/tailscale/apitype"
	"tailscale.com/tailcfg"
)

func TestPrivateInstallerDisplay(t *testing.T) {
	dir := os.Getenv("YEET_TEST_INSTALLER")
	if dir == "" {
		t.Skip("requires installer NixOS test")
	}
	if _, err := os.Stat("/run/yeet-disposable"); err != nil {
		t.Fatal(err)
	}
	root := "/srv/desktop"
	services := filepath.Join(root, "services")
	if err := os.MkdirAll(services, 0755); err != nil {
		t.Fatal(err)
	}
	reg := filepath.Join(root, "registry")
	storage, err := registry.NewFilesystemStorage(reg)
	if err != nil {
		t.Fatal(err)
	}
	s := NewUnstartedServer(&Config{RootDir: root, DB: db.NewStore(filepath.Join(root, "db.json"), services), DefaultUser: "root", InstallUser: "root", ServicesRoot: services, MountsRoot: filepath.Join(root, "mounts"), RegistryRoot: reg, RegistryStorage: storage, InternalRegistryAddr: "127.0.0.1:0", AuthorizeFunc: func(context.Context, string) error { return nil }, WhoIsFunc: func(context.Context, string) (*apitype.WhoIsResponse, error) {
		return &apitype.WhoIsResponse{Node: &tailcfg.Node{StableID: "browser"}}, nil
	}})
	media, err := os.ReadFile(filepath.Join(dir, "installer.iso"))
	if err != nil {
		t.Fatal(err)
	}
	if err := writeFullImage(t.Context(), root, "lab/test", cli.VMImagesFlags{DiskFormat: "iso", Size: int64(len(media)), SHA256: fmt.Sprintf("%x", sha256.Sum256(media))}, bytes.NewReader(media)); err != nil {
		t.Fatal(err)
	}
	runTestGuest(t, s, "desktop", "lab/test", "", cli.RunFlags{CPUs: 2, Memory: "1g", Disk: "2g", Net: "lan", Restart: true})
	done := make(chan string, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /dashboard/machines", s.dashboardMachines)
	for _, method := range []string{"GET", "POST"} {
		mux.HandleFunc(method+" /dashboard/display/{name}", s.dashboardDisplay)
	}
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) { http.ServeFile(w, r, filepath.Join(dir, "index.html")) })
	mux.HandleFunc("GET /novnc.js", func(w http.ResponseWriter, r *http.Request) { http.ServeFile(w, r, filepath.Join(dir, "novnc.js")) })
	mux.HandleFunc("POST /result", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(io.LimitReader(r.Body, 1024))
		select {
		case done <- string(b):
		default:
		}
	})
	server := httptest.NewTLSServer(mux)
	defer server.Close()
	hash := sha256.Sum256(server.Certificate().RawSubjectPublicKeyInfo)
	if err := os.WriteFile("/tmp/dashboard-test", []byte(server.URL+" "+base64.StdEncoding.EncodeToString(hash[:])+"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	select {
	case result := <-done:
		if result != "installed" {
			t.Fatal(result)
		}
	case <-time.After(150 * time.Second):
		t.Fatal("browser did not finish installation")
	}
}

func TestDashboardMachineAccess(t *testing.T) {
	for _, p := range []permissionSet{newPermissionSet(permissionRead), newPermissionSet(permissionManage), newPermissionSet(permissionSSH)} {
		s := newAuthzTestServer(t, p)
		s.cfg.WhoIsFunc = func(context.Context, string) (*apitype.WhoIsResponse, error) {
			return &apitype.WhoIsResponse{CapMap: capMapForAuthzTest(p), Node: &tailcfg.Node{StableID: "browser"}}, nil
		}
		for _, origin := range []string{"https://foreign.example", "https://host.example"} {
			r := httptest.NewRequest("POST", "https://host.example/dashboard/machines", nil)
			r.Header.Set("Origin", origin)
			r.Header.Set("X-Yeet-Dashboard", "1")
			r.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			s.dashboardMachines(w, r)
			if w.Code != 403 {
				t.Fatalf("unexpected machine access %d", w.Code)
			}
		}
	}
}
