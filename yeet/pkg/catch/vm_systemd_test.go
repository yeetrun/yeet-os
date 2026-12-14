// Copyright (c) 2025 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package catch

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/yeetrun/yeet/pkg/db"
)

func TestSystemdVMExecArgumentEscapesNativeSyntax(t *testing.T) {
	for _, tt := range []struct{ input, want string }{
		{input: "/simple/path", want: "/simple/path"},
		{input: "/path with space", want: `"/path with space"`},
		{input: "/percent%path", want: "/percent%%path"},
		{input: "/dollar$path", want: "/dollar$$path"},
		{input: `/quote"path`, want: `"/quote\"path"`},
		{input: `/slash\path`, want: `"/slash\\path"`},
		{input: "/line\nbreak", want: `"/line\nbreak"`},
		{input: "/alarm\abell", want: `"/alarm\abell"`},
		{input: "/back\bspace", want: `"/back\bspace"`},
	} {
		t.Run(tt.input, func(t *testing.T) {
			if got := systemdVMExecArgument(tt.input); got != tt.want {
				t.Fatalf("systemdVMExecArgument(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}

func TestSystemdVMWorkingDirectoryEscapesNativeSyntaxWithoutExecExpansion(t *testing.T) {
	for _, tt := range []struct{ input, want string }{
		{input: "/simple/$path", want: "/simple/$path"},
		{input: "/percent%path", want: "/percent%%path"},
		{input: "/alarm\abell", want: `"/alarm\abell"`},
		{input: "/back\bspace", want: `"/back\bspace"`},
	} {
		t.Run(tt.input, func(t *testing.T) {
			if got := systemdVMWorkingDirectory(tt.input); got != tt.want {
				t.Fatalf("systemdVMWorkingDirectory(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}

func TestRegenerateHostStorageVMSystemdUnitUsesCurrentRoots(t *testing.T) {
	systemdDir := t.TempDir()
	oldDir := vmSystemdSystemDir
	vmSystemdSystemDir = systemdDir
	t.Cleanup(func() { vmSystemdSystemDir = oldDir })
	oldSystemctl := vmProvisionSystemctlFunc
	var calls [][]string
	vmProvisionSystemctlFunc = func(args ...string) error {
		calls = append(calls, append([]string(nil), args...))
		return nil
	}
	t.Cleanup(func() { vmProvisionSystemctlFunc = oldSystemctl })

	serviceRoot := filepath.Join(t.TempDir(), "services", "devbox")
	service := &db.Service{
		Name:        "devbox",
		ServiceType: db.ServiceTypeVM,
		ServiceRoot: serviceRoot,
		VM: &db.VMConfig{
			Image: db.VMImageConfig{
				RootFS: "/flash/yeet/data/vm-images/ubuntu/rootfs.ext4",
			},
			Disk: db.VMDiskConfig{
				Path: filepath.Join(serviceRoot, "data", "rootfs.raw"),
			},
		},
	}
	cfg := Config{RootDir: "/flash/yeet/data", ServicesRoot: "/flash/yeet/services"}
	if err := os.MkdirAll(serviceRunDirForRoot(service.ServiceRoot), 0o755); err != nil {
		t.Fatalf("create VM run directory: %v", err)
	}
	if err := os.WriteFile(filepath.Join(serviceRunDirForRoot(service.ServiceRoot), "vmm-isolation"), []byte("dynamic\n"), 0o600); err != nil {
		t.Fatalf("write invalid VM jailer readiness marker: %v", err)
	}

	units, err := regenerateHostStorageVMSystemdUnit(context.Background(), cfg, service, "/flash/yeet/services/catch/run/catch")
	if err != nil {
		t.Fatalf("regenerateHostStorageVMSystemdUnit error: %v", err)
	}
	if !slices.Equal(units, []string{vmSystemdUnitName("devbox")}) {
		t.Fatalf("regenerateHostStorageVMSystemdUnit units = %#v, want VM unit", units)
	}
	raw, err := os.ReadFile(filepath.Join(systemdDir, vmSystemdUnitName("devbox")))
	if err != nil {
		t.Fatal(err)
	}
	unit := string(raw)
	for _, want := range []string{
		"/flash/yeet/data",
		"-services-root /flash/yeet/services",
		"/flash/yeet/services/catch/run/catch",
		serviceRoot,
		"vm-boot devbox",
	} {
		if !strings.Contains(unit, want) {
			t.Fatalf("unit missing %s:\n%s", want, unit)
		}
	}
	assertTextOrder(t, unit, "ExecStart=", "-data-dir", "-services-root", "vm-boot devbox --prepare-network")
	if strings.Contains(unit, "/root/data") {
		t.Fatalf("unit contains old root:\n%s", unit)
	}
	if len(calls) != 0 {
		t.Fatalf("systemctl calls = %#v, want none before batched reload", calls)
	}
}

func assertTextOrder(t *testing.T, text string, wants ...string) {
	t.Helper()
	offset := 0
	for _, want := range wants {
		idx := strings.Index(text[offset:], want)
		if idx < 0 {
			t.Fatalf("text missing %q after offset %d:\n%s", want, offset, text)
		}
		offset += idx + len(want)
	}
}
