// Copyright (c) 2025 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package catch

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/yeetrun/yeet/pkg/cli"
	"github.com/yeetrun/yeet/pkg/db"
	"github.com/yeetrun/yeet/pkg/vm"
)

func importMachine(ctx context.Context, root, name string, input io.Reader) error {
	target, err := fullImageDir(root, name)
	if err != nil {
		return err
	}
	r, m, raw, err := readImport(input)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
		return err
	}
	stage, err := os.MkdirTemp(filepath.Dir(target), ".machine-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(stage) }()
	image := fullImage{Name: name, UUID: m.UUID, MAC: m.MAC, Machine: m.Machine, Firmware: m.Firmware, Revision: vmRuntimeSHA256Bytes(raw)}
	if err := image.receiveParts(ctx, r, &m, stage, target); err != nil {
		return err
	}
	data, err := json.Marshal(image)
	if err != nil {
		return err
	}
	if err := writeVMFileAtomic(filepath.Join(stage, "image.json"), data, 0600); err != nil {
		return err
	}
	if err := os.Rename(stage, target); err != nil {
		return fmt.Errorf("publish machine under an unused image name: %w", err)
	}
	return syncVMRuntimeDirectory(filepath.Dir(target))
}

func listFullImages(root string) ([]fullImage, error) {
	base := filepath.Join(root, "vm-disks")
	dirs, err := os.ReadDir(base)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var images []fullImage
	for _, ns := range dirs {
		if !ns.IsDir() || strings.HasPrefix(ns.Name(), ".") {
			continue
		}
		entries, err := listImageNamespace(root, base, ns.Name())
		if err != nil {
			return nil, err
		}
		images = append(images, entries...)
	}
	return images, nil
}

func (s *Server) removeFullImage(name string) (bool, error) {
	root := s.cfg.RootDir
	dir, err := fullImageDir(root, name)
	if err != nil {
		return false, nil
	}
	if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	image, err := loadFullImage(root, name)
	if err != nil {
		return true, err
	}
	if err := s.checkImageUnused(image); err != nil {
		return true, err
	}
	if real, err := filepath.EvalSymlinks(dir); err != nil || real != dir {
		return true, errors.New("invalid image directory")
	}
	return true, os.RemoveAll(dir)
}
func sameMedia(a, b *db.VMMediaConfig) bool { return a != nil && b != nil && a.SHA256 == b.SHA256 }

func readImport(input io.Reader) (*bufio.Reader, vm.Import, []byte, error) {
	r := bufio.NewReaderSize(input, vm.ImportHeaderLimit+1)
	raw, err := r.ReadSlice('\n')
	if err != nil {
		return nil, vm.Import{}, nil, fmt.Errorf("read machine header: %w", err)
	}
	m, err := vm.DecodeImport(raw[:len(raw)-1], true)
	if err != nil {
		return nil, vm.Import{}, nil, err
	}
	if !slices.Contains(vmProvisionCapabilities().Machines, m.Machine) {
		return nil, vm.Import{}, nil, fmt.Errorf("unsupported machine %s", m.Machine)
	}
	return r, m, raw, nil
}

func (image *fullImage) receiveParts(ctx context.Context, r *bufio.Reader, m *vm.Import, stage, target string) error {
	for i, part := range m.Files() {
		key := fmt.Sprintf("part/%d", i)
		flags := cli.VMImagesFlags{DiskFormat: part.Format, SHA256: part.SHA256, Size: part.Bytes, Firmware: m.Firmware}
		if err := writeFullImage(ctx, stage, key, flags, io.LimitReader(r, part.Bytes)); err != nil {
			return fmt.Errorf("%s: %w", part.File, err)
		}
		member, err := loadFullImage(stage, key)
		if err != nil {
			return err
		}
		file := member.Disk
		if part == m.Seed {
			file = member.Installer
			image.Seed = file
		} else {
			image.Serials = append(image.Serials, part.Serial)
			if i == 0 {
				image.Disk = file
			} else {
				image.Data = append(image.Data, file)
			}
		}
		rel, err := filepath.Rel(stage, file.Path)
		if err != nil || !filepath.IsLocal(rel) {
			return errors.New("invalid import staging path")
		}
		file.Path = filepath.Join(target, rel)
	}
	if _, err := r.ReadByte(); err != io.EOF {
		return errors.New("unexpected data after last VM disk")
	}
	return nil
}

func listImageNamespace(root, base, namespace string) ([]fullImage, error) {
	var images []fullImage
	entries, err := os.ReadDir(filepath.Join(base, namespace))
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		image, err := loadFullImage(root, namespace+"/"+entry.Name())
		if err != nil {
			return nil, err
		}
		images = append(images, image)
	}
	return images, nil
}

func (s *Server) checkImageUnused(image fullImage) error {
	dv, err := s.getDB()
	if err != nil {
		return err
	}
	for service, row := range dv.AsStruct().Services {
		if row.VM == nil || row.VM.QEMU == nil {
			continue
		}
		if row.VM.Image.Payload == "vm://"+image.Name || sameMedia(image.Installer, row.VM.QEMU.Installer) {
			return fmt.Errorf("image is in use by %s", service)
		}
	}
	return nil
}
