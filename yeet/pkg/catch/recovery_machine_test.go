// Copyright (c) 2025 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package catch

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
	"github.com/yeetrun/yeet/pkg/cli"
	"github.com/yeetrun/yeet/pkg/db"
	"github.com/yeetrun/yeet/pkg/vm"
)

// The Nix test owns this encrypted pool and the entire guest.
func TestMachineZFSRecovery(t *testing.T) {
	if os.Getenv("YEET_TEST_POOL") != "disposable" {
		t.Skip("requires disposable ZFS host")
	}
	if _, err := os.Stat("/run/yeet-disposable"); err != nil {
		t.Fatal(err)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	ctx := t.Context()
	data, services, root := "/srv/control", "/srv/guests", "/srv/guests/demo"
	must(os.MkdirAll(data, 0700))
	must(os.MkdirAll(machineData(root, ""), 0700))
	cfg := Config{RootDir: data, ServicesRoot: services, DB: db.NewStore(filepath.Join(data, "db.json"), services)}
	s := &Server{cfg: cfg}
	dataset := "disposable/demo"
	disk := func(name string) db.VMDiskConfig {
		return db.VMDiskConfig{Backend: vmDiskBackendZVOL, Bytes: 16 << 20, Path: zvolDevicePath(dataset + "/" + name)}
	}
	vars := filepath.Join(machineData(root, ""), "vars.fd")
	q := &db.VMQEMUConfig{Firmware: "uefi", Variables: vars, Machine: "pc-q35-10.2", DataDisks: []db.VMDiskConfig{disk("data0")}}
	svc := &db.Service{Name: "demo", ServiceType: db.ServiceTypeVM, ServiceRoot: root, ServiceRootZFS: dataset,
		SnapshotPolicy: &db.SnapshotPolicy{Enabled: boolPointer(true)}, VM: &db.VMConfig{Engine: vm.QEMU, UUID: uuid.NewString(), Disk: disk("root"), QEMU: q, SetupState: "ready"}}
	_, err := cfg.DB.MutateData(func(d *db.Data) error {
		if d.Services == nil {
			d.Services = map[string]*db.Service{}
		}
		d.Services["demo"] = svc
		return nil
	})
	must(err)
	svc, err = s.recoveryService("demo")
	must(err)
	old := vmSnapshotIsRunning
	defer func() { vmSnapshotIsRunning = old }()
	running := true
	vmSnapshotIsRunning = func(*Server, string) (bool, error) { return running, nil }
	var buf bytes.Buffer
	create := func() error { return s.createRecoveryPoint(ctx, "demo", cli.SnapshotsCreateFlags{}, &buf) }
	if create() == nil {
		t.Fatal("snapshotted running VM")
	}
	running = false
	paths := []string{svc.VM.Disk.Path, q.DataDisks[0].Path, vars}
	write := func(v byte) {
		for i, path := range paths {
			f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY, 0600)
			must(err)
			_, err = f.Write(bytes.Repeat([]byte{v + byte(i)}, 4096))
			must(err)
			must(f.Sync())
			must(f.Close())
		}
	}
	check := func(v byte) {
		t.Helper()
		for i, path := range paths {
			f, err := os.Open(path)
			must(err)
			var b [4096]byte
			_, err = f.ReadAt(b[:], 0)
			must(err)
			must(f.Close())
			if !bytes.Equal(b[:], bytes.Repeat([]byte{v + byte(i)}, 4096)) {
				t.Fatalf("wrong contents on %s, got %d", path, b[0])
			}
		}
	}
	write(10)
	must(create())
	points, err := s.listRecoveryPointsForService(ctx, svc, true)
	must(err)
	if len(points) != 1 {
		t.Fatalf("missing point: %s", buf.String())
	}
	target := points[0]
	write(20)
	restore := func() error {
		return s.restoreRecoveryPoint(ctx, "demo", target.Name, cli.SnapshotsRestoreFlags{Yes: true}, &buf)
	}
	copyDisk := vmRestoreCopyRunner
	defer func() { vmRestoreCopyRunner = copyDisk }()
	interrupted := errors.New("power loss")
	vmRestoreCopyRunner = func(ctx context.Context, src, dst string) error {
		if dst == paths[1] {
			return interrupted
		}
		return copyDisk(ctx, src, dst)
	}
	if err := restore(); !errors.Is(err, interrupted) {
		t.Fatalf("expected interruption, got %v: %s", err, buf.String())
	}
	if checkVMJournals(data) == nil {
		t.Fatal("boot not fenced")
	}
	vmRestoreCopyRunner = copyDisk
	must(ResumeVMRestore(ctx, data, services))
	must(checkVMJournals(data))
	check(10)
	points, err = s.listRecoveryPointsForService(ctx, svc, true)
	must(err)
	if len(points) != 2 || (!points[0].Protected && !points[1].Protected) {
		t.Fatalf("rollback missing: %+v", points)
	}
	must(s.setRecoveryPointProtected(ctx, "demo", target.Name, true, &buf))
	if s.removeRecoveryPoint(ctx, "demo", target.Name, true, &buf) == nil {
		t.Fatal("protected snapshot removed")
	}
	must(s.setRecoveryPointProtected(ctx, "demo", target.Name, false, &buf))
	write(30)
	must(destroySnapshot(ctx, nil, dataset+"/data0@"+target.ShortName))
	if restore() == nil {
		t.Fatal("restored incomplete set")
	}
	check(30)
	must(checkVMJournals(data))
	t.Log(buf.String())
}
