// Copyright (c) 2025 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package catch

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yeetrun/yeet/pkg/catchrpc"
	"github.com/yeetrun/yeet/pkg/cli"
	"github.com/yeetrun/yeet/pkg/db"
	"github.com/yeetrun/yeet/pkg/registry"
	"github.com/yeetrun/yeet/pkg/vm"
)

// This test creates systemd units. It runs only on the disposable NixOS machine.
func TestManagedQEMUBoot(t *testing.T) {
	dir := os.Getenv("YEET_TEST_DISK")
	if dir == "" {
		t.Skip("needs the managed-disk NixOS test")
	}
	if _, err := os.Stat("/run/yeet-disposable"); err != nil {
		t.Fatal(err)
	}
	root := "/srv/cloud"
	services := filepath.Join(root, "services")
	reg := filepath.Join(root, "registry")
	if err := os.MkdirAll(services, 0755); err != nil {
		t.Fatal(err)
	}
	storage, err := registry.NewFilesystemStorage(reg)
	if err != nil {
		t.Fatal(err)
	}
	server := NewUnstartedServer(&Config{RootDir: root, DB: db.NewStore(filepath.Join(root, "db.json"), services), DefaultUser: "root", InstallUser: "root", ServicesRoot: services, MountsRoot: filepath.Join(root, "mounts"), RegistryRoot: reg, RegistryStorage: storage, InternalRegistryAddr: "127.0.0.1:0", AuthorizeFunc: func(context.Context, string) error { return nil }})
	ctx := t.Context()
	key, err := os.ReadFile("/tmp/guest.pub")
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	e := &ttyExecer{ctx: ctx, s: server, sn: "cloud", user: "root", vmSSHAuthorizedKey: strings.TrimSpace(string(key)), progress: catchrpc.ProgressQuiet, rawRW: &buf, rw: &buf}
	raw, err := os.ReadFile(filepath.Join(dir, "disk-manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m fullManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(filepath.Join(dir, "disk.qcow2"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err := writeFullImage(ctx, root, "lab/cloud", cli.VMImagesFlags{DiskFormat: "qcow2", Size: m.Bytes, SHA256: m.SHA256}, file); err != nil {
		t.Fatal(err)
	}
	image, err := loadFullImage(root, "lab/cloud")
	if err != nil {
		t.Fatal(err)
	}
	if image.Disk.Bytes != m.VirtualBytes {
		t.Fatal("wrong virtual size")
	}
	image.Managed = true
	image.Revision = m.ID
	opts, err := vm.Resolve(vm.Request{Image: vm.Image{Default: vm.QEMU, Engines: []vm.Engine{vm.QEMU}, Managed: true}, Options: vm.Options{NestedKVM: true, Display: true}, Networks: []string{"svc"}}, vmCapabilities())
	if err != nil {
		t.Fatal(err)
	}
	flags := cli.RunFlags{ServiceRoot: "disposable/guests/cloud", ZFS: true, VM: opts, Balloon: "off", CPUs: 2, Memory: "1536m", Disk: "6g", Net: "svc", Restart: true}
	if err := e.provisionMachine(flags, "vm://ubuntu/26.04", &image); err != nil {
		t.Fatalf("create cloud VM: %v\n%s", err, buf.String())
	}
	sv, err := server.serviceView("cloud")
	if err != nil {
		t.Fatal(err)
	}
	fmt.Println("Provisioned", sv.VM().UUID(), sv.AsStruct().SvcNetwork.IPv4)
	if err := os.WriteFile("/tmp/address", []byte(sv.AsStruct().SvcNetwork.IPv4.String()), 0600); err != nil {
		t.Fatal(err)
	}
}
