// Copyright (c) 2025 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package catch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/yeetrun/yeet/pkg/db"
)

// Media is always copied into the machine. An ejected image can be
// reattached from its import, without mutating the installed disk.
func (e *ttyExecer) changeVMMedia(name string) error {
	return e.withLockedServiceMutation(func() error {
		ctx := e.vmProvisionContext()
		return e.s.withMachineMutation(ctx, func() error {
			return e.setStoppedMedia(name)
		})
	})
}

// Request a guest shutdown independently of host shutdown. Never ask
// systemd to tear down an unresponsive guest without explicit force.
func (e *ttyExecer) requestQEMUStop(ctx context.Context) error {
	if e.s == nil {
		return nil
	}
	row, err := e.s.serviceView(e.sn)
	if err != nil {
		return err
	}
	m := row.AsStruct().VM
	if m == nil || m.QEMU == nil {
		return nil
	}
	running, err := e.s.IsServiceRunning(e.sn)
	if err != nil || !running {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	if err := powerDownQEMU(ctx, qemuMonitor(m.UUID), m.QEMU.UID); err != nil {
		return fmt.Errorf("guest powerdown: %w (use yeet stop %s --force to power off)", err, e.sn)
	}
	return e.waitForPowerOff(ctx)
}

func (e *ttyExecer) setStoppedMedia(name string) error {
	row, err := e.s.serviceView(e.sn)
	if err != nil {
		return err
	}
	svc := row.AsStruct()
	if svc.VM == nil || svc.VM.QEMU == nil {
		return errors.New("installer media requires QEMU")
	}
	if running, err := e.s.IsServiceRunning(e.sn); err != nil {
		return err
	} else if running {
		return fmt.Errorf("stop %s before changing installation media", e.sn)
	}
	// A direct systemd start runs in another process.
	lock, err := lockQEMUMachine(svc.VM.UUID)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()
	return e.publishMedia(name, svc)
}

func (e *ttyExecer) publishMedia(name string, svc *db.Service) error {
	q := svc.VM.QEMU
	old := q.Installer
	var next *db.VMMediaConfig
	data := serviceDataDirForRoot(e.s.serviceRootFromService(svc))
	if name != "" {
		var err error
		next, err = e.installMedia(name, data, q)
		if err != nil {
			return err
		}
	}
	_, _, err := e.s.cfg.DB.MutateService(e.sn, func(_ *db.Data, current *db.Service) error {
		if current.VM == nil || current.VM.UUID != svc.VM.UUID || current.VM.QEMU == nil {
			return errors.New("VM changed during media update")
		}
		current.VM.QEMU.Installer = next
		current.VM.QEMU.BootInstaller = next != nil
		return nil
	})
	if err != nil {
		return err
	}
	if err := removePreviousMedia(old, next, data); err != nil {
		return err
	}
	return syncVMRuntimeDirectory(data)
}

func (e *ttyExecer) installMedia(name, data string, q *db.VMQEMUConfig) (*db.VMMediaConfig, error) {
	image, err := loadFullImage(e.s.cfg.RootDir, strings.TrimPrefix(name, "vm://"))
	if err != nil {
		return nil, err
	}
	if image.Installer == nil || !q.Display || image.Firmware != q.Firmware {
		return nil, errors.New("attach a compatible installer ISO to a VM with a display")
	}
	next := image.Installer.Clone()
	next.Path = filepath.Join(data, "install-"+next.SHA256+".iso")
	if err := copyOrVerifyMedia(image.Installer, next); err != nil {
		return nil, err
	}
	if err := os.Remove(next.Path + ".booted"); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return next, nil
}

func copyOrVerifyMedia(src, next *db.VMMediaConfig) error {
	if _, err := os.Lstat(next.Path); errors.Is(err, os.ErrNotExist) {
		if err := copyFullDisk(src.Path, next.Path, next.SHA256, 0); err != nil {
			return err
		}
	} else if err != nil {
		return err
	} else if err := verifyVMHostArtifact(next.Path, next.SHA256); err != nil {
		return err
	}
	return nil
}

func (e *ttyExecer) waitForPowerOff(ctx context.Context) error {
	poll := time.NewTicker(400 * time.Millisecond)
	defer poll.Stop()
	for {
		select {
		case <-ctx.Done():
			return fmt.Errorf("guest did not power down, use yeet stop %s --force", e.sn)
		case <-poll.C:
			active, err := e.s.IsServiceRunning(e.sn)
			if err != nil || !active {
				return err
			}
		}
	}
}

func removePreviousMedia(old, next *db.VMMediaConfig, data string) error {
	if old != nil && (next == nil || next.Path != old.Path) && filepath.Dir(old.Path) == data {
		if err := os.Remove(old.Path); err != nil && !os.IsNotExist(err) {
			return err
		}
		_ = os.Remove(old.Path + ".booted")
	}
	return nil
}
