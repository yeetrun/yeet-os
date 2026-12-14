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
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/yeetrun/yeet/pkg/cli"
	"github.com/yeetrun/yeet/pkg/db"
	"github.com/yeetrun/yeet/pkg/vm"
)

const recoveryStorageMachine = "vm-machine"
const recoveryModeMachine = "machine-v1"

// The generic defaults include app deploys. QEMU can only checkpoint a
// stopped machine. Preserve explicit overrides and reject impossible ones.
func configureMachineSnapshots(svc *db.Service, defaults *db.SnapshotPolicy) error {
	setMachineSnapshotDefaults(svc, defaults)
	p := svc.SnapshotPolicy
	policy, err := effectiveSnapshotPolicy(defaults, p)
	if err != nil {
		return err
	}
	if policy.Enabled && policy.Required && (svc.ServiceRootZFS == "" || policy.Allows(snapshotEventRun)) {
		return errors.New("mandatory QEMU snapshots require ZFS and stopped operations")
	}
	return nil
}

// Only durable state belongs here. Never restore a socket path, process
// identity, unit, host executable or guest credentials from this file.
type machineManifest struct {
	Version         int
	UUID            string
	Engine          vm.Engine
	CPUs            int
	MemoryBytes     int64
	Networks        []db.VMNetworkConfig
	Root            db.VMDiskConfig
	Hardware        db.VMQEMUConfig
	GUIDs           map[string]string
	VariablesSHA256 string
	Booted          bool
}

func isFullMachine(s *db.Service) bool {
	return s != nil && s.VM != nil && (s.VM.QEMU != nil || s.VM.Engine == vm.QEMU)
}

func machineDatasets(svc *db.Service) ([]string, error) {
	root := svc.ServiceRootZFS
	if err := checkMachineRoot(root, svc.VM); err != nil {
		return nil, err
	}
	m := svc.VM
	datasets := []string{root}
	for i, disk := range append([]db.VMDiskConfig{m.Disk}, m.QEMU.DataDisks...) {
		name := root + "/root"
		if i > 0 {
			name = fmt.Sprintf("%s/data%d", root, i-1)
		}
		if disk.Backend != vmDiskBackendZVOL || disk.Path != zvolDevicePath(name) || disk.Bytes <= 0 {
			return nil, fmt.Errorf("expected machine volume %s", name)
		}
		datasets = append(datasets, name)
	}
	return datasets, nil
}

func (s *Server) machineZFS(ctx context.Context, args ...string) (string, error) {
	run := s.zfsRunner
	if run == nil {
		run = runZFSCommand
	}
	out, stderr, err := run(ctx, args...)
	if err != nil {
		return "", formatZFSCommandError("zfs "+strings.Join(args, " "), stderr, err)
	}
	return strings.TrimSpace(out), nil
}

// Refuse recursive operations when there are unrelated descendants.
func (s *Server) machineLayout(ctx context.Context, svc *db.Service) (machineManifest, error) {
	var manifest machineManifest
	names, err := machineDatasets(svc)
	if err != nil {
		return manifest, err
	}
	root := s.serviceRootFromService(svc)
	mount, err := zfsDatasetMountpoint(ctx, s.zfsRunner, names[0])
	if err != nil {
		return manifest, err
	}
	if mount != root {
		return manifest, fmt.Errorf("wrong machine mountpoint %s", mount)
	}
	out, err := s.machineZFS(ctx, "list", "-Hpr", "-t", "filesystem,volume", "-o", "name,guid,volsize,mounted", names[0])
	if err != nil {
		return manifest, err
	}
	m := svc.VM
	guids, err := machineGUIDs(names, out, m)
	if err != nil {
		return manifest, err
	}
	q := m.QEMU.Clone()
	q.UID = 0 // allocated by this host
	return machineManifest{Version: 1, UUID: m.UUID, Engine: m.Engine, CPUs: m.CPUs, MemoryBytes: m.MemoryBytes, Networks: m.Networks, Root: m.Disk, Hardware: *q, GUIDs: guids}, nil
}

func machineData(root, short string) string {
	if short != "" {
		root = filepath.Join(root, ".zfs", "snapshot", short)
	}
	return serviceDataDirForRoot(root)
}

// Never admit paths supplied by a snapshot outside the private data directory.
func (m *machineManifest) files(root, short string, verify bool) ([]db.VMMediaConfig, error) {
	q := m.Hardware
	live, data := machineData(root, ""), machineData(root, short)
	files, err := m.firmwareFiles(live, short)
	if err != nil {
		return nil, err
	}
	if q.Seed != nil {
		if q.Seed.Path != filepath.Join(live, "seed.iso") {
			return nil, errors.New("invalid seed path")
		}
		files = append(files, *q.Seed)
	}
	if q.Installer != nil {
		if err := m.checkInstaller(live, data, short); err != nil {
			return nil, err
		}
		files = append(files, *q.Installer)
	}
	for _, file := range files {
		if err := verifyMachineFile(data, file, verify); err != nil {
			return nil, err
		}
	}
	return files, nil
}

func (s *Server) validateMachinePoint(ctx context.Context, svc *db.Service, name string, verify bool) (machineManifest, error) {
	var saved machineManifest
	parent, short, ok := strings.Cut(name, "@")
	if !ok || parent != svc.ServiceRootZFS || !strings.HasPrefix(short, "yeet-") || snapshotNameCleaner.MatchString(short) {
		return saved, errors.New("invalid machine point")
	}
	root := s.serviceRootFromService(svc)
	raw, err := os.ReadFile(filepath.Join(machineData(root, short), "machine.json"))
	if err != nil {
		return saved, err
	}
	if err := decodeStrictVMRuntimeJSON(raw, &saved, "machine recovery manifest"); err != nil {
		return saved, err
	}
	current, err := s.machineLayout(ctx, svc)
	if err != nil {
		return saved, err
	}
	// Media can be ejected or attached after a point. Restore its original
	// contents and boot order without changing hardware or network identity.
	current.Hardware.Installer = saved.Hardware.Installer
	current.Hardware.BootInstaller = saved.Hardware.BootInstaller
	current.VariablesSHA256 = saved.VariablesSHA256
	current.Booted = saved.Booted
	if !reflect.DeepEqual(current, saved) {
		return saved, errors.New("machine identity, layout or dataset GUIDs changed")
	}
	if err := s.verifySnapshotMembers(ctx, svc, short); err != nil {
		return saved, err
	}
	_, err = saved.files(root, short, verify)
	return saved, err
}

func (s *Server) lockStoppedMachine(svc *db.Service) (*os.File, error) {
	running, err := currentVMSnapshotRunning(s, svc.Name)
	if err != nil {
		return nil, err
	}
	if running {
		return nil, fmt.Errorf("stop %s before whole-machine recovery", svc.Name)
	}
	return lockQEMUMachine(svc.VM.UUID)
}

func (s *Server) createMachinePoint(ctx context.Context, svc *db.Service, flags cli.SnapshotsCreateFlags, w io.Writer) error {
	return s.withMachineMutation(ctx, func() error {
		current, err := s.recoveryService(svc.Name)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(svc, current) {
			return errors.New("machine changed before snapshot")
		}
		policy, err := s.serviceSnapshotPolicy(svc)
		if err != nil {
			return err
		}
		if !policy.Enabled {
			return errors.New("enable machine snapshots first")
		}
		name, err := s.snapshotMachine(ctx, svc, snapshotEventVMManual, flags.Comment, false)
		if err != nil {
			return err
		}
		writef(w, "Recovery point: %s\n", name)
		if _, err := s.pruneServiceSnapshotsForDataset(ctx, svc.ServiceRootZFS, svc, policy, time.Now(), name); err != nil {
			writeSnapshotWarning(w, "warning: machine retention failed: %v\n", err)
		}
		return nil
	})
}

func (s *Server) snapshotMachine(ctx context.Context, svc *db.Service, event snapshotEvent, comment string, protected bool) (string, error) {
	lock, err := s.lockStoppedMachine(svc)
	if err != nil {
		return "", err
	}
	defer func() { _ = lock.Close() }()
	if err := checkVMJournals(s.cfg.RootDir); err != nil {
		return "", err
	}
	return s.snapshotLockedMachine(ctx, svc, event, comment, protected)
}

func (s *Server) snapshotLockedMachine(ctx context.Context, svc *db.Service, event snapshotEvent, comment string, protected bool) (string, error) {
	manifest, err := s.machineLayout(ctx, svc)
	if err != nil {
		return "", err
	}
	root := s.serviceRootFromService(svc)
	if _, err := manifest.files(root, "", true); err != nil {
		return "", err
	}
	raw, err := json.Marshal(manifest)
	if err != nil {
		return "", err
	}
	if err := writeVMFileAtomic(filepath.Join(machineData(root, ""), "machine.json"), raw, 0600); err != nil {
		return "", err
	}
	name, err := createServiceSnapshot(ctx, s.zfsRunner, snapshotCreateRequest{Service: svc.Name, Dataset: svc.ServiceRootZFS, Generation: intPointer(svc.Generation), Event: event, Checkpoint: recoveryModeMachine, Now: time.Now(), Comment: comment, Protected: protected})
	if err != nil {
		return "", err
	}
	_, err = s.validateMachinePoint(ctx, svc, name, true)
	return name, err
}

func (s *Server) protectPoint(ctx context.Context, svc *db.Service, name string, protect bool) error {
	set := func(point string) error {
		return setSnapshotProperty(ctx, s.zfsRunner, point, "com.yeetrun:protected", strconv.FormatBool(protect))
	}
	if !isFullMachine(svc) {
		return set(name)
	}
	return s.withMachineMutation(ctx, func() error {
		if _, err := s.validateMachinePoint(ctx, svc, name, false); err != nil {
			return err
		}
		names, _ := machineDatasets(svc)
		if !protect {
			slices.Reverse(names)
		}
		for _, dataset := range names {
			if err := set(dataset + "@" + vmSnapshotShortName(name)); err != nil {
				return err
			}
		}
		return nil
	})
}
func (s *Server) destroyPoint(ctx context.Context, svc *db.Service, name string) error {
	if !isFullMachine(svc) {
		return destroySnapshot(ctx, s.zfsRunner, name)
	}
	if err := checkVMJournals(s.cfg.RootDir); err != nil {
		return err
	}
	if _, err := s.validateMachinePoint(ctx, svc, name, false); err != nil {
		return err
	}
	names, _ := machineDatasets(svc)
	args := []string{"get", "-Hp", "-o", "value", "com.yeetrun:protected"}
	for _, dataset := range names {
		args = append(args, dataset+"@"+vmSnapshotShortName(name))
	}
	properties, err := s.machineZFS(ctx, args...)
	if err != nil {
		return err
	}
	for _, value := range strings.Fields(properties) {
		if value != "-" && value != "false" {
			return errors.New("protected machine member")
		}
	}
	_, err = s.machineZFS(ctx, "destroy", "-r", name)
	return err
}

func setMachineSnapshotDefaults(svc *db.Service, defaults *db.SnapshotPolicy) {
	if svc.SnapshotPolicy == nil {
		svc.SnapshotPolicy = &db.SnapshotPolicy{}
	}
	p := svc.SnapshotPolicy
	if len(p.Events) == 0 && (defaults == nil || len(defaults.Events) == 0) {
		p.Events = []string{string(snapshotEventServiceRootMigration)}
	}
	if svc.ServiceRootZFS == "" && p.Enabled == nil && (defaults == nil || defaults.Enabled == nil) {
		p.Enabled = boolPointer(false)
	}
}

func checkMachineRoot(root string, m *db.VMConfig) error {
	if root == "" || !strings.Contains(root, "/") || validateZFSName("machine", root, true) != nil {
		return errors.New("whole-machine recovery requires a dedicated ZFS service root")
	}

	if m == nil || m.QEMU == nil || m.Engine != vm.QEMU || m.UUID == "" {
		return errors.New("missing QEMU machine identity")
	}
	return nil
}

func machineGUIDs(names []string, out string, m *db.VMConfig) (map[string]string, error) {
	guids := make(map[string]string, len(names))
	disks := append([]db.VMDiskConfig{m.Disk}, m.QEMU.DataDisks...)
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Split(line, "\t")
		i := slices.Index(names, fields[0])
		if !validVolumeFields(fields, i, disks) {
			return nil, fmt.Errorf("unexpected machine dataset or size: %s", line)
		}
		guids[fields[0]] = fields[1]
	}
	if len(guids) != len(names) {
		return nil, errors.New("incomplete machine datasets")
	}
	return guids, nil
}

func validVolumeFields(fields []string, i int, disks []db.VMDiskConfig) bool {
	if len(fields) != 4 || i < 0 || fields[1] == "" || fields[1] == "-" || (i == 0 && fields[3] != "yes") || (i > 0 && fields[2] != strconv.FormatInt(disks[i-1].Bytes, 10)) {
		return false
	}
	return true
}

func (m *machineManifest) firmwareFiles(live, short string) ([]db.VMMediaConfig, error) {
	q := m.Hardware
	var files []db.VMMediaConfig
	if q.Firmware == "uefi" {
		if q.Variables != filepath.Join(live, "vars.fd") {
			return nil, errors.New("invalid UEFI variables path")
		}
		if short == "" && m.VariablesSHA256 == "" {
			hash, err := fullDiskHash(q.Variables)
			if err != nil {
				return nil, err
			}
			m.VariablesSHA256 = hash
		}
		files = append(files, db.VMMediaConfig{Path: q.Variables, SHA256: m.VariablesSHA256})
	} else if q.Variables != "" {
		return nil, errors.New("unexpected firmware variables")
	}
	return files, nil
}

func (m *machineManifest) checkInstaller(live, data, short string) error {
	q := m.Hardware
	p := q.Installer.Path
	if p != filepath.Join(live, "install.iso") && p != filepath.Join(live, "install-"+q.Installer.SHA256+".iso") {
		return errors.New("invalid installer path")
	}

	marker, err := os.ReadFile(filepath.Join(data, filepath.Base(p)+".booted"))
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if err == nil && string(marker) != m.UUID {
		return errors.New("installer marker UUID mismatch")
	}
	if short != "" && m.Booted != (err == nil) {
		return errors.New("installer boot order changed")
	}
	m.Booted = err == nil
	return nil
}

func verifyMachineFile(data string, file db.VMMediaConfig, verify bool) error {
	p := filepath.Join(data, filepath.Base(file.Path))
	info, err := os.Lstat(p)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() == 0 || file.Bytes != 0 && info.Size() != file.Bytes || !isLowerSHA256(file.SHA256) {
		return fmt.Errorf("invalid recovery member %s", p)
	}
	if verify {
		if err := verifyVMHostArtifact(p, file.SHA256); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) verifySnapshotMembers(ctx context.Context, svc *db.Service, short string) error {
	names, _ := machineDatasets(svc)
	args := []string{"list", "-Hp", "-t", "snapshot", "-o", "name,createtxg,com.yeetrun:checkpoint,com.yeetrun:service,com.yeetrun:created-by"}
	for _, dataset := range names {
		args = append(args, dataset+"@"+short)
	}
	out, err := s.machineZFS(ctx, args...)
	if err != nil {
		return err
	}
	txg := ""
	seen := map[string]bool{}
	for _, line := range strings.Split(out, "\n") {
		f := strings.Split(line, "\t")
		if !validMachineSnapshot(f, args[6:], txg, svc.Name) {
			return errors.New("inconsistent machine snapshot members")
		}
		seen[f[0]] = true
		txg = f[1]
	}
	if len(seen) != len(names) {
		return errors.New("incomplete machine snapshot")
	}
	return nil
}

func validMachineSnapshot(f, names []string, txg, name string) bool {
	if len(f) != 5 || !slices.Contains(names, f[0]) || f[1] == "" || txg != "" && txg != f[1] || f[2] != recoveryModeMachine || f[3] != name || f[4] != "catch" {
		return false
	}
	return true
}
