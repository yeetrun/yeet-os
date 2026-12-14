// Copyright (c) 2025 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package catch

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yeetrun/yeet/pkg/db"
	"github.com/yeetrun/yeet/pkg/registry"
	"github.com/yeetrun/yeet/pkg/vm"
)

// Only the HTTP transport is substituted. The Nix test pins the same public
// catalog, manifests and artifacts as the checked release, with no runtime
// catalog or network access.
type catalogFixture string

func (dir catalogFixture) RoundTrip(req *http.Request) (*http.Response, error) {
	url := req.URL.String()
	for _, prefix := range []string{vmImageReleases, "https://raw.githubusercontent.com/yeetrun/yeet-vm-images/main/"} {
		rel, ok := strings.CutPrefix(url, prefix)
		if !ok || !filepath.IsLocal(rel) {
			continue
		}
		f, err := os.Open(filepath.Join(string(dir), rel))
		if err != nil {
			return nil, err
		}
		info, err := f.Stat()
		if err != nil {
			f.Close()
			return nil, err
		}
		return &http.Response{StatusCode: 200, Status: "200 OK", Body: f, ContentLength: info.Size(), Header: http.Header{}, Request: req}, nil
	}
	return nil, fmt.Errorf("unexpected request %s", url)
}

func TestPublishedMachineCatalog(t *testing.T) {
	dir := os.Getenv("YEET_TEST_CATALOG")
	if dir == "" {
		t.Skip("requires catalog NixOS test")
	}
	if _, err := os.Stat("/run/yeet-disposable"); err != nil {
		t.Fatal(err)
	}
	old := http.DefaultTransport
	http.DefaultTransport = catalogFixture(dir)
	defer func() { http.DefaultTransport = old }()
	root, services, reg := "/srv/catalog", "/srv/catalog/services", "/srv/catalog/registry"
	if err := os.MkdirAll(services, 0755); err != nil {
		t.Fatal(err)
	}
	storage, err := registry.NewFilesystemStorage(reg)
	if err != nil {
		t.Fatal(err)
	}
	s := NewUnstartedServer(&Config{RootDir: root, DB: db.NewStore(filepath.Join(root, "db.json"), services), DefaultUser: "root", InstallUser: "root", ServicesRoot: services, MountsRoot: filepath.Join(root, "mounts"), RegistryRoot: reg, RegistryStorage: storage, InternalRegistryAddr: "127.0.0.1:0", AuthorizeFunc: func(context.Context, string) error { return nil }})
	key, err := os.ReadFile("/tmp/guest.pub")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, image string
		engine      vm.Engine
	}{{"micro", "ubuntu/26.04", vm.Firecracker}, {"snow", "nixos/26.11", vm.Firecracker}, {"full", "ubuntu/26.04", vm.QEMU}} {
		req := machineRequest{Name: tc.name, Image: tc.image, Network: "svc", CPUs: 2, Memory: "1280m", Disk: "6g", PublicKey: string(key), Action: "plan"}
		if tc.engine == vm.QEMU {
			req.Options.Display = true
		}
		if _, err := s.applyMachineRequest(t.Context(), req); err != nil {
			t.Fatalf("plan %s: %v", tc.name, err)
		}
		if _, err := os.Stat(filepath.Join(services, tc.name)); !os.IsNotExist(err) {
			t.Fatal("plan created service root")
		}
		req.Action = "create"
		if _, err := s.applyMachineRequest(t.Context(), req); err != nil {
			t.Fatalf("create %s: %v", tc.name, err)
		}
		row, err := s.serviceView(tc.name)
		if err != nil {
			t.Fatal(err)
		}
		svc := row.AsStruct()
		if svc.VM.Engine != tc.engine || svc.VM.UUID == "" {
			t.Fatalf("wrong engine or identity for %s", tc.name)
		}
		t.Log(tc.name, svc.VM.Engine, svc.VM.Image.Version, svc.SvcNetwork.IPv4)
		if err := os.WriteFile("/tmp/"+tc.name, []byte(svc.SvcNetwork.IPv4.String()), 0600); err != nil {
			t.Fatal(err)
		}
	}
}
