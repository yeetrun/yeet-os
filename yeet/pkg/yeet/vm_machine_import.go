// Copyright (c) 2025 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package yeet

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"

	"github.com/yeetrun/yeet/pkg/vm"
)

func uploadMachine(ctx context.Context, name, path string) error {
	caps, err := fullGuestHost(ctx)
	if err != nil {
		return err
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	raw, err := io.ReadAll(io.LimitReader(f, vm.ImportHeaderLimit+1))
	_ = f.Close()
	if err != nil {
		return err
	}
	m, err := vm.DecodeImport(raw, false)
	if err != nil {
		return err
	}
	if !slices.Contains(caps.Machines, m.Machine) {
		return fmt.Errorf("host lacks %s", m.Machine)
	}
	var streams []io.Reader
	for _, part := range m.Files() {
		path := filepath.Join(filepath.Dir(path), part.File)
		disk, err := openMachineFile(path, part)
		if err != nil {
			return err
		}
		defer func() { _ = disk.Close() }()
		streams = append(streams, io.NewSectionReader(disk, 0, part.Bytes))
	}
	header, err := json.Marshal(m)
	if err != nil {
		return err
	}
	if _, err := vm.DecodeImport(header, true); err != nil {
		return err
	}
	input := io.MultiReader(bytes.NewReader(append(header, '\n')), io.MultiReader(streams...))
	args := []string{"vm", "images", "import", name, "--stdin", "--disk-format=machine"}
	return withRemoteExecTTYDisabled(func() error { return execRemoteFn(ctx, systemServiceName, args, input, false) })
}

func openMachineFile(path string, part *vm.ImportFile) (*os.File, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > 256<<30 {
		return nil, fmt.Errorf("invalid VM image %s", path)
	}
	disk, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	if err := checkMachineFile(disk, info, part); err != nil {
		_ = disk.Close()
		return nil, err
	}
	return disk, nil
}
func checkMachineFile(disk *os.File, info os.FileInfo, part *vm.ImportFile) error {
	opened, err := disk.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return fmt.Errorf("input changed while opening %s", disk.Name())
	}
	hash := sha256.New()
	if _, err := io.CopyN(hash, disk, info.Size()); err != nil {
		return err
	}
	digest := fmt.Sprintf("%x", hash.Sum(nil))
	if (part.SHA256 != "" && part.SHA256 != digest) || (part.Bytes != 0 && part.Bytes != info.Size()) {
		return fmt.Errorf("size or checksum mismatch for %s", part.File)
	}
	part.SHA256 = digest
	part.Bytes = info.Size()
	return nil
}
