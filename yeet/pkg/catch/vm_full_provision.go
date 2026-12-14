// Copyright (c) 2025 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package catch

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/yeetrun/yeet/pkg/cli"
	"github.com/yeetrun/yeet/pkg/db"
	"github.com/yeetrun/yeet/pkg/vm"
)

var vmProvisionCapabilities = vmCapabilities

func (e *ttyExecer) planGuest(flags cli.RunFlags, payload string) (vm.Options, *fullImage, error) {
	caps := vmProvisionCapabilities()
	if len(caps.Engines) == 0 {
		return vm.Options{}, nil, errors.New("VM hosting requires Yeet OS with KVM and TUN")
	}
	if flags.MacvlanParent != "" {
		caps.LAN = vmLANParentIsBridge(flags.MacvlanParent)
	}
	image, managed := vm.ManagedImage(payload)
	name := strings.TrimPrefix(payload, "vm://")
	var full *fullImage
	if !managed {
		image = vm.Image{Default: vm.Firecracker, Engines: []vm.Engine{vm.Firecracker}}
		if _, err := fullImageDir(e.s.cfg.RootDir, name); err == nil {
			source, err := loadFullImage(e.s.cfg.RootDir, name)
			if errors.Is(err, os.ErrNotExist) {
				// Imported direct-boot bundles have a separate manifest.
				image.Managed = false
			} else if err != nil {
				return vm.Options{}, nil, err
			} else {
				full = &source
				if err := source.selectBoard(&flags.VM); err != nil {
					return vm.Options{}, nil, err
				}
				image = vm.Image{Default: vm.QEMU, Engines: []vm.Engine{vm.QEMU}, Installer: source.Installer != nil, Firmware: source.Firmware}
			}
		}
	}
	selected, err := vm.Resolve(vm.Request{Options: flags.VM, Image: image, Networks: vmNetworkModes(vmRequestedNetworkModes(flags.Net)), MemoryMin: flags.MemoryMin, Balloon: flags.Balloon}, caps)
	if err != nil {
		return vm.Options{}, nil, err
	}
	return selected, full, nil
}

func (e *ttyExecer) resolveGuest(flags cli.RunFlags, payload string) (vm.Options, *fullImage, error) {
	selected, full, err := e.planGuest(flags, payload)
	if err != nil {
		return vm.Options{}, nil, err
	}
	if selected.Engine == vm.QEMU && full == nil {
		source, err := e.managedFullImage(strings.TrimPrefix(payload, "vm://"))
		if err != nil {
			return vm.Options{}, nil, err
		}
		full = &source
	}
	return selected, full, nil
}

func (e *ttyExecer) fullPlan(flags cli.RunFlags, root resolvedServiceRoot, shape vmShape, image *fullImage, net vmNetworkPlan, svcNet *db.SvcNetwork, sshKey string) (vmProvisionPlan, error) {
	host, err := verifiedMachineRuntime()
	if err != nil {
		return vmProvisionPlan{}, err
	}
	id := image.UUID
	if id == "" {
		id = uuid.NewString()
	}
	q := &db.VMQEMUConfig{Machine: flags.VM.Machine, Firmware: flags.VM.Firmware, NestedKVM: flags.VM.NestedKVM, Display: flags.VM.Display, Managed: image.Managed}
	data := serviceDataDirForRoot(root.Root)
	run := serviceRunDirForRoot(root.Root)
	image.planMedia(data, q, host)
	disk, err := image.planDisks(root, shape, q)
	if err != nil {
		return vmProvisionPlan{}, err
	}
	unit, err := renderMachineUnit(e.s.cfg, e.sn, e.s.catchRunnerPath(), root.Root, true)
	if err != nil {
		return vmProvisionPlan{}, err
	}
	unitName := vmSystemdUnitName(e.sn)
	if image.Managed {
		for i := range net.Interfaces {
			net.Interfaces[i].GuestName = fmt.Sprintf("yeet%d", i)
		}
	}
	metadata := vmMetadataConfig{Hostname: e.sn, SSHKey: sshKey, Networks: net.MetadataNetworks()}
	if image.Managed {
		metadata.User = "ubuntu"
		metadata.MetadataDriver = "nocloud"
	}
	return vmProvisionPlan{
		Service: e.sn, ServiceRoot: root, Shape: shape, UUID: id, QEMU: q, Source: image, RootDisk: disk,
		Balloon:  db.VMBalloonConfig{Mode: vmBalloonModeOff, MinBytes: shape.MemoryBytes},
		Image:    vmImageAsset{Manifest: vmImageManifest{Name: image.Name, Version: image.Revision}},
		DiskPath: disk.Path, Network: net, SvcNetwork: svcNet, Metadata: metadata,
		SystemdUnitStagePath:   filepath.Join(serviceBinDirForRoot(root.Root), unitName),
		SystemdUnitInstallPath: filepath.Join(vmProvisionSystemdDirectory(), unitName), SystemdUnitContent: unit,
		SerialSocket: filepath.Join(run, "serial.sock"), SerialLog: filepath.Join(run, "serial.log"), APISocket: qemuMonitor(id),
	}, nil
}

func prepareFullDisks(ctx context.Context, p vmProvisionPlan) error {
	q := p.QEMU
	h, err := verifiedMachineRuntime()
	if err != nil {
		return err
	}
	if err := prepareMachineMedia(ctx, h, p); err != nil {
		return err
	}
	sources := append([]*db.VMMediaConfig{p.Source.Disk}, p.Source.Data...)
	for i, d := range append([]db.VMDiskConfig{p.RootDisk}, q.DataDisks...) {
		if err := createMachineVolume(ctx, d); err != nil {
			return err
		}
		src := ""
		if sources[i] != nil {
			src = sources[i].Path
		}
		if err := copyFullDisk(src, d.Path, d.SourceSHA256, d.Bytes); err != nil {
			return err
		}
	}
	return nil
}

func copyFullDisk(source, target, digest string, size int64) error {
	block := strings.HasPrefix(target, "/dev/zvol/")
	flags := os.O_WRONLY
	if !block {
		flags |= os.O_CREATE | os.O_EXCL
	}
	dst, err := os.OpenFile(target, flags, 0600)
	if err != nil {
		return err
	}
	defer func() { _ = dst.Close() }()
	if source != "" {
		f, err := os.Open(source)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		h := sha256.New()
		reader := io.TeeReader(f, h)
		written, err := writeSparseDisk(dst, reader, size)
		if err != nil {
			return err
		}
		if fmt.Sprintf("%x", h.Sum(nil)) != digest {
			return fmt.Errorf("digest mismatch for %s", source)
		}
		if size == 0 {
			size = written
		}
	}
	if !block {
		if err := dst.Truncate(size); err != nil {
			return err
		}
	}
	return dst.Sync()
}

func waitQEMU(ctx context.Context, path string, uid uint32) error {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	for {
		s, err := connectQMP(ctx, path, uid)
		if err == nil {
			var status struct{ Running bool }
			err = s.command("query-status", &status)
			_ = s.Close()
			if err == nil && status.Running {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("QEMU did not reach running state: %w", ctx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func (source fullImage) selectBoard(options *vm.Options) error {
	if source.Machine != "" {
		if options.Machine != "" && options.Machine != source.Machine {
			return errors.New("machine type differs from import")
		}
		options.Machine = source.Machine
	}
	return nil
}

func (image *fullImage) planMedia(data string, q *db.VMQEMUConfig, host vmHostRuntime) {
	if q.Firmware == "uefi" {
		q.Variables = filepath.Join(data, "vars.fd")
		q.FirmwareSHA256 = host.Digests[host.QEMU.UEFI]
	}
	if image.Installer != nil {
		q.Installer = image.Installer.Clone()
		q.Installer.Path = filepath.Join(data, "install.iso")
		q.BootInstaller = true
	}
	if image.Seed != nil {
		q.Seed = image.Seed.Clone()
		q.Seed.Path = filepath.Join(data, "seed.iso")
	}
	if image.Managed {
		q.Seed = &db.VMMediaConfig{Path: filepath.Join(data, "seed.iso")}
	}
}

func (image *fullImage) planDisks(root resolvedServiceRoot, shape vmShape, q *db.VMQEMUConfig) (db.VMDiskConfig, error) {
	data := serviceDataDirForRoot(root.Root)
	if image.Disk != nil && shape.DiskBytes < image.Disk.Bytes {
		return db.VMDiskConfig{}, fmt.Errorf("disk must be at least %s", formatBytesInt(image.Disk.Bytes))
	}
	diskFor := func(name string, size int64, source *db.VMMediaConfig) db.VMDiskConfig {
		d := db.VMDiskConfig{Backend: shape.DiskBackend, Bytes: size, Path: filepath.Join(data, name+".raw")}
		if root.ZFS {
			d.Path = "/dev/zvol/" + root.Dataset + "/" + name
		}
		if source != nil {
			d.SourceSHA256 = source.SHA256
		}
		return d
	}
	disk := diskFor("root", shape.DiskBytes, image.Disk)
	for i, src := range image.Data {
		q.DataDisks = append(q.DataDisks, diskFor(fmt.Sprintf("data%d", i), src.Bytes, src))
	}
	if len(image.Serials) > 0 {
		if len(image.Serials) != 1+len(q.DataDisks) {
			return db.VMDiskConfig{}, errors.New("incomplete disk layout")
		}
		disk.Serial = image.Serials[0]
		for i := range q.DataDisks {
			q.DataDisks[i].Serial = image.Serials[i+1]
		}
	}
	return disk, nil
}

func prepareMachineMedia(ctx context.Context, h vmHostRuntime, p vmProvisionPlan) error {
	q := p.QEMU
	if q.Variables != "" {
		if err := copyFullDisk(h.QEMU.Variables, q.Variables, h.Digests[h.QEMU.Variables], 0); err != nil {
			return err
		}
	}
	if q.Installer != nil {
		if err := copyFullDisk(p.Source.Installer.Path, q.Installer.Path, q.Installer.SHA256, 0); err != nil {
			return err
		}
	}
	if p.Source.Seed != nil {
		if err := copyFullDisk(p.Source.Seed.Path, q.Seed.Path, q.Seed.SHA256, 0); err != nil {
			return err
		}
	} else if q.Managed {
		if err := makeNoCloud(ctx, h, p); err != nil {
			return err
		}
	}
	return nil
}

func createMachineVolume(ctx context.Context, d db.VMDiskConfig) error {
	if d.Backend == vmDiskBackendZVOL {
		dataset := strings.TrimPrefix(d.Path, "/dev/zvol/")
		if out, err := exec.CommandContext(ctx, "zfs", "create", "-s", "-V", fmt.Sprint(d.Bytes), dataset).CombinedOutput(); err != nil {
			return fmt.Errorf("create %s: %w: %s", dataset, err, out)
		}
		if err := exec.CommandContext(ctx, "udevadm", "settle", "--timeout=15").Run(); err != nil {
			return err
		}
	}
	return nil
}

func writeSparseDisk(dst *os.File, reader io.Reader, size int64) (int64, error) {
	buf := make([]byte, 1<<20)
	zero := make([]byte, len(buf))
	var written int64
	for {
		n, err := reader.Read(buf)
		if n > 0 {
			written += int64(n)
			if size > 0 && written > size {
				return 0, errors.New("disk image exceeds volume size")
			}
			if bytes.Equal(buf[:n], zero[:n]) {
				if _, err := dst.Seek(int64(n), io.SeekCurrent); err != nil {
					return 0, err
				}
			} else if _, err := dst.Write(buf[:n]); err != nil {
				return 0, err
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return 0, err
		}
	}
	return written, nil
}
