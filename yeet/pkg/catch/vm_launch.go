// Copyright (c) 2025 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package catch

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"

	"github.com/yeetrun/yeet/pkg/db"
	"github.com/yeetrun/yeet/pkg/vm"
)

// BootVM runs in the service unit. It must not depend on the Catch daemon
// (including during host boot and while the daemon itself is upgraded).
func BootVM(ctx context.Context, dataDir, servicesRoot, name string) error {
	h, err := bootRuntime(dataDir, name)
	if err != nil {
		return err
	}
	cfg := Config{RootDir: dataDir, ServicesRoot: servicesRoot, DB: db.NewStore(filepath.Join(dataDir, "db.json"), servicesRoot)}
	dv, err := cfg.DB.Get()
	if err != nil {
		return err
	}
	return launchCommittedVM(ctx, cfg, h, dv, name)
}

// Reserve all committed machines, including stopped machines. This makes
// simultaneous start and boot independent of the systemd job order.
func checkVMCommitments(data *db.Data) error {
	host := localVMHostProfile(0, false, 0)
	policy, err := committedMemoryPolicy(data)
	if err != nil {
		return err
	}
	ids := map[string]string{}
	uids := map[uint32]string{}
	macs := map[string]string{}
	for name, svc := range data.Services {
		if svc == nil || svc.VM == nil || svc.VM.SetupState != "ready" {
			continue
		}
		m := svc.VM
		if err := reserveIdentity(m, name, ids, macs); err != nil {
			return err
		}
		if m.Engine == vm.QEMU {
			if err := reserveQEMUID(m, name, uids); err != nil {
				return err
			}
			host.RunningVMMinBytes += m.MemoryBytes + qemuOverhead
			host.RunningVMBytes += m.MemoryBytes + qemuOverhead
			continue
		}
		balloon, err := effectiveExistingVMBalloonConfig(m.MemoryBytes, m.Balloon)
		if err != nil {
			return err
		}
		host.RunningVMBytes += m.MemoryBytes
		host.RunningVMMinBytes += balloon.MinBytes
	}
	return admitVMMemory(host, 0, 0, policy)
}

func launchMachine(ctx context.Context, cfg Config, h vmHostRuntime, root string, s *db.Service) error {
	m, name, dataDir, servicesRoot := s.VM, s.Name, cfg.RootDir, cfg.ServicesRoot
	switch m.Engine {
	case vm.Firecracker:
		return bootFirecracker(ctx, cfg, h, root, s)
	case vm.QEMU:
		return runQEMU(ctx, h, m, func() error {
			if err := checkVMJournals(dataDir); err != nil {
				return err
			}
			current, err := db.NewStore(filepath.Join(dataDir, "db.json"), servicesRoot).Get()
			if err != nil {
				return err
			}
			row, ok := current.Services().GetOk(name)
			if !ok || !reflect.DeepEqual(row.AsStruct().VM, m) {
				return fmt.Errorf("VM changed during boot")
			}
			return nil
		})
	default:
		return fmt.Errorf("unsupported VM engine %q", m.Engine)
	}
}

func bootFirecracker(ctx context.Context, cfg Config, h vmHostRuntime, root string, s *db.Service) error {
	m, name, dataDir, servicesRoot := s.VM, s.Name, cfg.RootDir, cfg.ServicesRoot
	for _, socket := range []string{m.Console.SocketPath, m.Sockets.APISocketPath, m.Sockets.VsockSocketPath} {
		if socket != "" {
			if err := os.Remove(socket); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
	}
	return RunVMConsoleProxy(ctx, VMConsoleProxyConfig{
		Service: name, ServiceRoot: root, DiskPath: m.Disk.Path, RuntimeDataRoot: dataDir, ServicesRoot: servicesRoot,
		Firecracker: h.Firecracker.Binary, Jailer: h.Firecracker.Jailer, JailerBase: vmJailerBaseForDataRoot(dataDir),
		APISocket: m.Sockets.APISocketPath, ConfigFile: filepath.Join(serviceRunDirForRoot(root), "firecracker.json"),
		ConsoleSocket: m.Console.SocketPath, OnGuestReboot: AutoSyncVMGuestKernelOnReboot,
	})
}

func reserveIdentity(m *db.VMConfig, name string, ids, macs map[string]string) error {
	if m.UUID != "" {
		if other := ids[m.UUID]; other != "" {
			return fmt.Errorf("VM UUID already used by %s", other)
		}
		ids[m.UUID] = name
	}
	for _, nic := range m.Networks {
		if nic.MAC == "" {
			continue
		}
		key := strings.ToLower(nic.MAC)
		if other := macs[key]; other != "" {
			return fmt.Errorf("VM MAC already used by %s", other)
		}
		macs[key] = name
	}
	return nil
}

func reserveQEMUID(m *db.VMConfig, name string, uids map[uint32]string) error {
	if m.QEMU == nil {
		return fmt.Errorf("missing QEMU hardware for %s", name)
	}
	if other := uids[m.QEMU.UID]; other != "" {
		return fmt.Errorf("VM UID already used by %s", other)
	}
	uids[m.QEMU.UID] = name
	return nil
}

func bootRuntime(dataDir, name string) (vmHostRuntime, error) {
	if err := checkVMJournals(dataDir); err != nil {
		return vmHostRuntime{}, err
	}
	h, err := pinnedVMHostRuntime(name)
	if err != nil {
		return vmHostRuntime{}, err
	}
	if err := h.verify(); err != nil {
		return vmHostRuntime{}, err
	}
	return h, nil
}

func committedMemoryPolicy(data *db.Data) (vmMemoryPolicy, error) {
	policyName := ""
	if data.VMHost != nil {
		policyName = data.VMHost.MemoryPolicy
	}
	return normalizeVMHostMemoryPolicy(policyName)
}

func launchCommittedVM(ctx context.Context, cfg Config, h vmHostRuntime, dv db.DataView, name string) error {
	sv, ok := dv.Services().GetOk(name)
	if !ok || sv.ServiceType() != db.ServiceTypeVM || !sv.VM().Valid() || sv.Name() != name {
		return fmt.Errorf("unknown VM %q", name)
	}
	s := sv.AsStruct()
	m := s.VM
	root := serviceRootFromConfig(cfg, *s)
	if m.SetupState != "ready" {
		return fmt.Errorf("incomplete VM %q", name)
	}
	if err := checkVMCommitments(dv.AsStruct()); err != nil {
		return err
	}
	if err := verifyVMRoot(ctx, s.ServiceRootZFS, root); err != nil {
		return err
	}
	return launchMachine(ctx, cfg, h, root, s)
}
