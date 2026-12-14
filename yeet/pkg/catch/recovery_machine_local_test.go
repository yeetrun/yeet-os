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
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/yeetrun/yeet/pkg/cli"
	"github.com/yeetrun/yeet/pkg/db"
	"github.com/yeetrun/yeet/pkg/vm"
)

// Keep disk I/O behind the ZFS boundary. The DB, restore journal, file
// integrity checks and installer boot marker are real, even on macOS.
func TestMachineRestoreFencesPartialWrite(t *testing.T) {
	fixtureHost(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	ctx := t.Context()
	cfg := Config{RootDir: t.TempDir(), ServicesRoot: t.TempDir()}
	cfg.DB = db.NewStore(filepath.Join(cfg.RootDir, "db.json"), cfg.ServicesRoot)
	root := filepath.Join(cfg.ServicesRoot, "demo")
	live := machineData(root, "")
	must(os.MkdirAll(live, 0700))
	disk := func(name string) db.VMDiskConfig {
		return db.VMDiskConfig{Backend: vmDiskBackendZVOL, Bytes: 4096, Path: zvolDevicePath("pool/demo/" + name)}
	}
	iso := filepath.Join(live, "install.iso")
	vars := filepath.Join(live, "vars.fd")
	id := uuid.NewString()
	q := &db.VMQEMUConfig{Firmware: "uefi", Variables: vars, Machine: testQ35, DataDisks: []db.VMDiskConfig{disk("data0")}, Installer: &db.VMMediaConfig{Path: iso, SHA256: vmRuntimeSHA256Bytes([]byte("media")), Bytes: 5}}
	svc := &db.Service{Name: "demo", ServiceType: db.ServiceTypeVM, ServiceRoot: root, ServiceRootZFS: "pool/demo", SnapshotPolicy: &db.SnapshotPolicy{Enabled: boolPointer(true)}, VM: &db.VMConfig{Engine: vm.QEMU, UUID: id, Disk: disk("root"), QEMU: q, SetupState: "ready"}}
	_, err := cfg.DB.MutateData(func(d *db.Data) error { d.Services = map[string]*db.Service{"demo": svc}; return nil })
	must(err)
	var points, props, copies []string
	badTXG := false
	s := &Server{cfg: cfg}
	s.zfsRunner = func(_ context.Context, args ...string) (string, string, error) {
		last := args[len(args)-1]
		switch {
		case args[0] == "snapshot":
			points = append(points, last)
			dst := machineData(root, vmSnapshotShortName(last))
			must(os.CopyFS(dst, os.DirFS(live)))
		case args[0] == "get" && args[4] == "mountpoint":
			return root, "", nil
		case args[0] == "get" && args[4] == "volsize":
			return "4096", "", nil
		case args[0] == "get" && args[4] == "com.yeetrun:protected":
			return "false\ntrue\nfalse", "", nil
		case args[0] == "set":
			props = append(props, last)
		case args[0] == "list" && args[1] == "-Hpr":
			return "pool/demo\t11\t-\tyes\npool/demo/root\t12\t4096\t-\npool/demo/data0\t13\t4096\t-", "", nil
		case args[0] == "list" && args[1] == "-Hp":
			var rows []string
			for i, p := range args[6:] {
				txg := "1"
				if i == 2 && badTXG {
					txg = "2"
				}
				rows = append(rows, p+"\t"+txg+"\tmachine-v1\tdemo\tcatch")
			}
			return strings.Join(rows, "\n"), "", nil
		case isRecoverySnapshotList(args):
			var out string
			for _, p := range points {
				out += vmRecoverySnapshotLine(p, "demo", recoveryModeMachine)
			}
			return out, "", nil
		case args[0] == "clone" || args[0] == "destroy" && strings.Contains(last, "-restore-"):
		default:
			t.Fatalf("unexpected zfs %q", args)
		}
		return "", "", nil
	}
	running, waiter, copyDisk := vmSnapshotIsRunning, vmRestoreZVOLDeviceWaiter, vmRestoreCopyRunner
	t.Cleanup(func() {
		vmSnapshotIsRunning, vmRestoreZVOLDeviceWaiter, vmRestoreCopyRunner = running, waiter, copyDisk
	})
	vmSnapshotIsRunning = func(*Server, string) (bool, error) { return false, nil }
	vmRestoreZVOLDeviceWaiter = func(context.Context, ...string) error { return nil }
	failure := errors.New("second write interrupted")
	vmRestoreCopyRunner = func(_ context.Context, src, dst string) error {
		copies = append(copies, dst)
		if len(copies) == 2 {
			return failure
		}
		return nil
	}
	must(os.WriteFile(iso, []byte("media"), 0600))
	must(os.WriteFile(iso+".booted", []byte(id), 0600))
	must(os.WriteFile(vars, []byte("original"), 0600))
	var out bytes.Buffer
	must(s.createRecoveryPoint(ctx, "demo", cli.SnapshotsCreateFlags{}, &out))
	svc, err = s.recoveryService("demo")
	must(err)
	point := points[0]
	must(s.protectPoint(ctx, svc, point, true))
	if len(props) != 3 || s.destroyPoint(ctx, svc, point) == nil {
		t.Fatal("protected child was not respected")
	}
	badTXG = true
	if _, err := s.validateMachinePoint(ctx, svc, point, true); err == nil {
		t.Fatal("accepted mixed transaction groups")
	}
	badTXG = false
	must(os.WriteFile(vars, []byte("changed"), 0600))
	must(os.Remove(iso + ".booted"))
	restore := func() error {
		return s.restoreRecoveryPoint(ctx, "demo", point, cli.SnapshotsRestoreFlags{Yes: true}, &out)
	}
	if err := restore(); !errors.Is(err, failure) {
		t.Fatalf("restore: %v, %s", err, out.String())
	}
	if checkVMJournals(cfg.RootDir) == nil {
		t.Fatal("partial restore allowed boot")
	}
	if err := s.resumeMachineRestore(ctx, svc, points[1]); err == nil {
		t.Fatal("switched restore point during recovery")
	}
	must(restore())
	must(checkVMJournals(cfg.RootDir))
	if len(points) != 2 || len(copies) != 4 || copies[0] != svc.VM.Disk.Path || copies[1] != q.DataDisks[0].Path || copies[0] != copies[2] || copies[1] != copies[3] {
		t.Fatalf("points %q, copies %q", points, copies)
	}
	for p, want := range map[string]string{vars: "original", iso + ".booted": id} {
		b, err := os.ReadFile(p)
		must(err)
		if string(b) != want {
			t.Errorf("restored %s = %q", p, b)
		}
	}
}
