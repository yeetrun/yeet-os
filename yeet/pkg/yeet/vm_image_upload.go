// Copyright (c) 2025 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package yeet

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/yeetrun/yeet/pkg/catchrpc"
	"github.com/yeetrun/yeet/pkg/cli"
	"github.com/yeetrun/yeet/pkg/vm"
)

var fullGuestHost = queryVMHost

func queryVMHost(ctx context.Context) (vm.Capabilities, error) {
	resp, err := newRPCClient(Host()).VMDefaults(ctx, catchrpc.VMDefaultsRequest{CapabilitiesOnly: true})
	if err != nil {
		return vm.Capabilities{}, fmt.Errorf("query VM host: %w", err)
	}
	if resp.VMProtocol != 1 || resp.Capabilities == nil || len(resp.Capabilities.Engines) == 0 {
		return vm.Capabilities{}, errors.New("this host needs a Yeet OS update and KVM to run VMs")
	}
	return *resp.Capabilities, nil
}

func uploadFullImage(ctx context.Context, flags cli.VMImagesFlags, name, path string) (string, error) {
	format := flags.DiskFormat
	if format == "" {
		switch strings.ToLower(filepath.Ext(path)) {
		case ".raw":
			format = "raw"
		case ".qcow2":
			format = "qcow2"
		case ".iso":
			format = "iso"
		default:
			return "", errors.New("VM image bundle path must be a directory. For a disk, specify --disk-format=raw, qcow2, iso or machine")
		}
	}
	if _, err := fullGuestHost(ctx); err != nil {
		return "", err
	}
	part := vm.ImportFile{File: filepath.Base(path), SHA256: flags.SHA256}
	f, err := openMachineFile(path, &part)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	digest := part.SHA256
	if name == "" {
		name = "media/" + digest
	}
	args := []string{"vm", "images", "import", name, "--stdin", "--disk-format=" + format, "--size=" + strconv.FormatInt(part.Bytes, 10), "--sha256=" + digest}
	if flags.Firmware != "" {
		args = append(args, "--firmware="+flags.Firmware)
	}
	return "vm://" + name, withRemoteExecTTYDisabled(func() error {
		return execRemoteFn(ctx, systemServiceName, args, io.NewSectionReader(f, 0, part.Bytes), false)
	})
}

func prepareGuestRequest(ctx context.Context, payload string, args []string) (string, []string, error) {
	flags, _, err := cli.ParseRun(args)
	if err != nil {
		return "", nil, err
	}
	if flags.VM == (vm.Options{}) && flags.ISO == "" {
		return payload, args, nil
	}
	host, err := fullGuestHost(ctx)
	if err != nil {
		return "", nil, err
	}
	if flags.MacvlanParent != "" {
		host.LAN = true
	}
	image, managed := vm.ManagedImage(payload)
	if !managed {
		image = vm.Image{Default: vm.QEMU, Engines: []vm.Engine{vm.QEMU}, Installer: flags.ISO != ""}
	}
	_, err = vm.Resolve(vm.Request{Options: flags.VM, Image: image, Networks: strings.Split(flags.Net, ","), MemoryMin: flags.MemoryMin, Balloon: flags.Balloon}, host)
	if err != nil {
		return "", nil, err
	}
	if flags.ISO != "" {
		if payload != "vm://installer" {
			return "", nil, errors.New("--iso supplies the VM payload")
		}
		payload, err = uploadFullImage(ctx, cli.VMImagesFlags{DiskFormat: "iso", Firmware: flags.VM.Firmware}, "", flags.ISO)
		args = removeRunFlags(args, map[string]bool{"--iso": true})
	}
	return payload, args, err
}
