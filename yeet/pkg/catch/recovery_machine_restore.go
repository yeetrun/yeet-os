// Copyright (c) 2025 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package catch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"

	"github.com/google/uuid"
	"github.com/yeetrun/yeet/pkg/cli"
	"github.com/yeetrun/yeet/pkg/cmdutil"
	"github.com/yeetrun/yeet/pkg/db"
)

// The data root is separate from machine snapshots. The journal is the boot
// fence. Copying a complete immutable source again is safe after any crash.
type machineRestore struct {
	Version                                 int
	Service, UUID, Point, Before, Operation string
}

func (s *Server) restoreMachine(ctx context.Context, svc *db.Service, selector string, flags cli.SnapshotsRestoreFlags, rw io.ReadWriter) error {
	if flags.Stop || flags.Start || flags.Generation != "" {
		return errors.New("stop the QEMU machine explicitly, restore it, then start it separately")
	}
	point, _, err := s.resolveRecoveryPoint(ctx, svc.Name, selector)
	if err != nil {
		return err
	}
	if !flags.Yes {
		ok, err := cmdutil.Confirm(rw, rw, fmt.Sprintf("Restore all disks, firmware state and media for %s from %s?", svc.Name, point.ShortName))
		if err != nil || !ok {
			return err
		}
	}
	return s.withRestoreMutation(ctx, func() error {
		return s.restoreStoppedMachine(ctx, svc, point, rw)
	})
}

func readMachineRestore(root string) (machineRestore, error) {
	var j machineRestore
	path := filepath.Join(root, "vm-restore.pending")
	info, err := os.Lstat(path)
	if err != nil {
		return j, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return j, errors.New("unsafe recovery journal")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return j, err
	}
	if err := decodeStrictVMRuntimeJSON(raw, &j, "machine restore"); err != nil {
		return j, err
	}
	return j, j.validate()
}

// ResumeVMRestore is run once at host boot before any VM or DB writer.
func ResumeVMRestore(ctx context.Context, dataDir, services string) error {
	if err := mountVMRoots(ctx, dataDir); err != nil {
		return err
	}
	j, err := readMachineRestore(dataDir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	cfg := Config{RootDir: dataDir, ServicesRoot: services, DB: db.NewStore(filepath.Join(dataDir, "db.json"), services)}
	s := &Server{cfg: cfg}
	return s.withStartupRestore(ctx, func() error {
		svc, err := s.recoveryService(j.Service)
		if err != nil {
			return err
		}
		if !isFullMachine(svc) {
			return errors.New("missing restore target")
		}
		lock, err := lockQEMUMachine(svc.VM.UUID)
		if err != nil {
			return err
		}
		defer func() { _ = lock.Close() }()
		return s.resumeMachineRestore(ctx, svc, j.Point)
	})
}

func (s *Server) resumeMachineRestore(ctx context.Context, svc *db.Service, point string) error {
	j, err := readMachineRestore(s.cfg.RootDir)
	if err != nil {
		return err
	}
	if j.Service != svc.Name || j.UUID != svc.VM.UUID || j.Point != point {
		return fmt.Errorf("finish pending restore for %s from %s first", j.Service, j.Point)
	}
	if _, err := s.validateMachinePoint(ctx, svc, j.Before, true); err != nil {
		return fmt.Errorf("invalid rollback point: %w", err)
	}
	return s.applyMachineRestore(ctx, svc, j)
}

func (s *Server) applyMachineRestore(ctx context.Context, svc *db.Service, j machineRestore) error {
	m, err := s.validateMachinePoint(ctx, svc, j.Point, true)
	if err != nil {
		return err
	}
	names, _ := machineDatasets(svc)
	short := vmSnapshotShortName(j.Point)
	clones, err := s.cloneMachineVolumes(ctx, j, names, short)
	if err != nil {
		return err
	}
	root := s.serviceRootFromService(svc)
	if err := m.restoreContents(ctx, root, short, clones, names); err != nil {
		return err
	}

	_, _, err = s.cfg.DB.MutateService(svc.Name, func(_ *db.Data, row *db.Service) error {
		if !isFullMachine(row) || row.VM.UUID != j.UUID || !reflect.DeepEqual(row.VM, svc.VM) {
			return errors.New("machine changed during restore")
		}
		row.VM.QEMU.Installer = m.Hardware.Installer
		row.VM.QEMU.BootInstaller = m.Hardware.BootInstaller
		return nil
	})
	if err != nil {
		return err
	}
	if err := s.finishMachineRestore(ctx, clones); err != nil {
		return err
	}
	return syncVMRuntimeDirectory(s.cfg.RootDir)
}

func (s *Server) restoreStoppedMachine(ctx context.Context, svc *db.Service, point recoveryPoint, rw io.ReadWriter) error {
	current, err := s.recoveryService(svc.Name)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(svc, current) {
		return errors.New("machine changed during restore confirmation")
	}
	lock, err := s.lockStoppedMachine(svc)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()
	journal := filepath.Join(s.cfg.RootDir, "vm-restore.pending")
	if _, err := os.Lstat(journal); err == nil {
		return s.resumeMachineRestore(ctx, svc, point.Name)
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := s.beginMachineRestore(ctx, svc, point, rw, journal); err != nil {
		return err
	}
	writef(rw, "Restored machine: %s\n", point.Name)
	return nil
}

func (s *Server) beginMachineRestore(ctx context.Context, svc *db.Service, point recoveryPoint, rw io.ReadWriter, journal string) error {
	if err := checkVMJournals(s.cfg.RootDir); err != nil {
		return err
	}
	if _, err := s.validateMachinePoint(ctx, svc, point.Name, true); err != nil {
		return err
	}
	before, err := s.snapshotLockedMachine(ctx, svc, "vm-pre-restore", "pre-restore before "+point.ShortName, true)
	if err != nil {
		return err
	}
	writef(rw, "Protected pre-restore point: %s\n", before)
	j := machineRestore{Version: 1, Service: svc.Name, UUID: svc.VM.UUID, Point: point.Name, Before: before, Operation: uuid.NewString()}
	raw, err := json.Marshal(j)
	if err != nil {
		return err
	}
	if err := writeVMFileAtomic(journal, raw, 0600); err != nil {
		return err
	}
	if err := s.applyMachineRestore(ctx, svc, j); err != nil {
		return fmt.Errorf("boot fenced, repeat restore of %s to resume: %w", point.Name, err)
	}
	return nil
}

func (j machineRestore) validate() error {
	id, err := uuid.Parse(j.Operation)
	if err != nil || id.String() != j.Operation || j.Version != 1 || j.Point == j.Before || j.Service == "" {
		return errors.New("invalid restore transaction")
	}
	return nil
}

func (s *Server) cloneMachineVolumes(ctx context.Context, j machineRestore, names []string, short string) ([]string, error) {
	// Sibling clones keep the active dataset tree and its retention inventory
	// unchanged. Only reuse a private, read-only clone of this exact snapshot.
	clones := make([]string, 0, len(names)-1)
	for i, dataset := range names[1:] {
		clone := fmt.Sprintf("%s-restore-%s-%d", names[0], j.Operation, i)
		snapshot := dataset + "@" + short
		if _, err := s.machineZFS(ctx, "clone", "-o", "readonly=on", snapshot, clone); err != nil {
			origin, readErr := s.machineZFS(ctx, "list", "-H", "-o", "origin,readonly", clone)
			if readErr != nil || origin != snapshot+"\ton" {
				return nil, err
			}
		}
		if err := s.validateVMRestoreZVOLSizes(ctx, clone, dataset); err != nil {
			return nil, err
		}
		if err := currentVMRestoreZVOLDeviceWaiter()(ctx, zvolDevicePath(clone), zvolDevicePath(dataset)); err != nil {
			return nil, err
		}
		clones = append(clones, clone)
	}
	return clones, nil
}

func (m machineManifest) publishRestoredFiles(root, stage string, files []db.VMMediaConfig) error {
	for _, file := range files {
		if err := os.Rename(filepath.Join(stage, filepath.Base(file.Path)), file.Path); err != nil {
			return err
		}
	}
	if iso := m.Hardware.Installer; iso != nil {
		marker := iso.Path + ".booted"
		if m.Booted {
			if err := writeVMFileAtomic(marker, []byte(m.UUID), 0600); err != nil {
				return err
			}
		} else if err := os.Remove(marker); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	if err := syncVMRuntimeDirectory(machineData(root, "")); err != nil {
		return err
	}
	if _, err := m.files(root, "", true); err != nil {
		return err
	}
	return nil
}

func (m machineManifest) restoreContents(ctx context.Context, root, short string, clones, names []string) error {
	data := machineData(root, "")
	files, err := m.files(root, short, false)
	if err != nil {
		return err
	}
	stage, err := os.MkdirTemp(data, ".restore-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(stage) }()
	for _, file := range files {
		base := filepath.Base(file.Path)
		if err := copyFullDisk(filepath.Join(machineData(root, short), base), filepath.Join(stage, base), file.SHA256, 0); err != nil {
			return err
		}
	}
	for i, clone := range clones {
		if err := currentVMRestoreCopyRunner()(ctx, zvolDevicePath(clone), zvolDevicePath(names[i+1])); err != nil {
			return err
		}
	}
	return m.publishRestoredFiles(root, stage, files)
}

func (s *Server) finishMachineRestore(ctx context.Context, clones []string) error {
	for _, clone := range clones {
		if err := zfsDestroyDatasetNonRecursive(ctx, s.zfsRunner, clone); err != nil {
			return err
		}
	}
	if err := os.Remove(filepath.Join(s.cfg.RootDir, "vm-restore.pending")); err != nil {
		return err
	}
	return nil
}
