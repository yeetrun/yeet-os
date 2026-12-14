// Copyright (c) 2025 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package catch

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"golang.org/x/sys/unix"
)

type vmRuntimeAdoptionClassification string

const (
	vmRuntimeAdoptionAlreadyAdopted vmRuntimeAdoptionClassification = "already-adopted"
	vmRuntimeAdoptionOfficialLegacy vmRuntimeAdoptionClassification = "official-legacy"
	vmRuntimeAdoptionLocalLegacy    vmRuntimeAdoptionClassification = "local-legacy"
	vmRuntimeAdoptionCustomLegacy   vmRuntimeAdoptionClassification = "custom-legacy"
	vmRuntimeAdoptionBlocked        vmRuntimeAdoptionClassification = "adoption-blocked"
)

const (
	vmLegacyCompositionSchema        = "yeet.vm.legacy-composition"
	vmLegacyCompositionSchemaVersion = 1
	vmLegacyProvenanceDirName        = "vm-component-provenance"
	vmLegacyProvenanceDigestDirName  = "sha256"
	vmLegacyProvenanceMaxRecordBytes = 64 << 10
	vmRuntimeAdoptionMaxFileBytes    = 1 << 40
)

type vmLegacyCompositionRecord struct {
	Schema        string                    `json:"schema"`
	SchemaVersion int                       `json:"schemaVersion"`
	Architecture  string                    `json:"architecture"`
	GuestBase     vmLegacyGuestBaseIdentity `json:"guestBase"`
	Kernel        vmLegacyKernelIdentity    `json:"kernel"`
	Runtime       vmLegacyRuntimeIdentity   `json:"runtime"`
}

type vmLegacyGuestBaseIdentity struct {
	Name         string `json:"name"`
	Version      string `json:"version"`
	RootFSSHA256 string `json:"rootfsSHA256"`
}

type vmLegacyKernelIdentity struct {
	Version      string `json:"version"`
	KernelSHA256 string `json:"kernelSHA256"`
	ConfigSHA256 string `json:"configSHA256"`
	InitrdSHA256 string `json:"initrdSHA256"`
}

type vmLegacyRuntimeIdentity struct {
	Version           string `json:"version"`
	FirecrackerSHA256 string `json:"firecrackerSHA256"`
	JailerSHA256      string `json:"jailerSHA256"`
}

func normalizeVMLegacyIDSegment(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	var normalized strings.Builder
	normalized.Grow(len(value))
	separator := false
	for i := 0; i < len(value); i++ {
		c := value[i]
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' {
			if separator && normalized.Len() > 0 {
				normalized.WriteByte('-')
			}
			normalized.WriteByte(c)
			separator = false
			continue
		}
		separator = true
	}
	return normalized.String()
}

func canonicalVMLegacyComposition(record vmLegacyCompositionRecord) ([]byte, string, error) {
	if err := validateVMLegacyCompositionRecord(record); err != nil {
		return nil, "", err
	}
	raw, err := json.Marshal(record)
	if err != nil {
		return nil, "", fmt.Errorf("encode legacy VM composition: %w", err)
	}
	if len(raw) > vmLegacyProvenanceMaxRecordBytes {
		return nil, "", fmt.Errorf("legacy VM composition exceeds %d bytes", vmLegacyProvenanceMaxRecordBytes)
	}
	return raw, vmLegacySHA256Bytes(raw), nil
}

func validateVMLegacyCompositionRecord(record vmLegacyCompositionRecord) error {
	if record.Schema != vmLegacyCompositionSchema || record.SchemaVersion != vmLegacyCompositionSchemaVersion {
		return fmt.Errorf("unsupported legacy VM composition schema")
	}
	if record.Architecture != "amd64" {
		return fmt.Errorf("legacy VM composition architecture must be amd64")
	}
	if err := validateVMLegacyCompositionSegments(record); err != nil {
		return err
	}
	return validateVMLegacyCompositionDigests(record)
}

func validateVMLegacyCompositionSegments(record vmLegacyCompositionRecord) error {
	for _, segment := range []struct {
		label string
		value string
	}{
		{label: "guest name", value: record.GuestBase.Name},
		{label: "guest version", value: record.GuestBase.Version},
		{label: "kernel version", value: record.Kernel.Version},
		{label: "Firecracker version", value: record.Runtime.Version},
	} {
		if segment.value == "" || normalizeVMLegacyIDSegment(segment.value) != segment.value {
			return fmt.Errorf("legacy VM composition %s is not normalized", segment.label)
		}
	}
	return nil
}

func validateVMLegacyCompositionDigests(record vmLegacyCompositionRecord) error {
	for _, digest := range []struct {
		label    string
		value    string
		required bool
	}{
		{label: "rootfs", value: record.GuestBase.RootFSSHA256, required: true},
		{label: "kernel", value: record.Kernel.KernelSHA256, required: true},
		{label: "kernel config", value: record.Kernel.ConfigSHA256},
		{label: "initrd", value: record.Kernel.InitrdSHA256},
		{label: "Firecracker", value: record.Runtime.FirecrackerSHA256, required: true},
		{label: "jailer", value: record.Runtime.JailerSHA256, required: true},
	} {
		if digest.value == "" && !digest.required {
			continue
		}
		if !isLowerSHA256(digest.value) {
			return fmt.Errorf("legacy VM composition %s must be an exact lowercase SHA-256", digest.label)
		}
	}
	return nil
}

func vmLegacyCompositionIDs(record vmLegacyCompositionRecord, provenanceSHA string) (string, string, string, error) {
	_, wantProvenanceSHA, err := canonicalVMLegacyComposition(record)
	if err != nil {
		return "", "", "", err
	}
	if provenanceSHA != wantProvenanceSHA {
		return "", "", "", fmt.Errorf("legacy VM provenance SHA-256 does not match canonical composition")
	}
	// Component IDs are durable keys, so they retain full component digests.
	// The full-composition digest remains a separate synthetic manifest binding;
	// changing one component must not rename either of the other components.
	guestID := "legacy-guest-" + record.GuestBase.Name + "-" + record.GuestBase.Version + "-" + record.GuestBase.RootFSSHA256
	kernelID := "legacy-kernel-" + record.Kernel.Version + "-" + record.Kernel.KernelSHA256
	runtimeID := "legacy-firecracker-" + record.Runtime.Version + "-" + record.Runtime.FirecrackerSHA256 + "-jailer-" + record.Runtime.JailerSHA256
	return guestID, kernelID, runtimeID, nil
}

func vmLegacySHA256Bytes(raw []byte) string {
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:])
}

func readVMLegacyCompositionEntry(dir *os.File, name string, uid uint32) ([]byte, error) {
	fd, err := unix.Openat(int(dir.Fd()), name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("open existing legacy VM composition without following symbolic links: %w", err)
	}
	file := os.NewFile(uintptr(fd), name)
	if file == nil {
		_ = unix.Close(fd)
		return nil, fmt.Errorf("bind existing legacy VM composition descriptor")
	}
	return readOpenVMLegacyCompositionEntry(dir, file, name, uid)
}

func readOpenVMLegacyCompositionEntry(dir, file *os.File, name string, uid uint32) ([]byte, error) {
	identity, stat, err := vmJailerFileIdentityForFile(file)
	if err != nil {
		return nil, closeVMJailerFileOnError(file, err)
	}
	if err := validateExistingVMLegacyCompositionMetadata(stat, uid); err != nil {
		return nil, closeVMJailerFileOnError(file, err)
	}
	raw, readErr := io.ReadAll(io.LimitReader(file, vmLegacyProvenanceMaxRecordBytes+1))
	closeErr := file.Close()
	if readErr != nil || closeErr != nil {
		return nil, errors.Join(readErr, closeErr)
	}
	if len(raw) > vmLegacyProvenanceMaxRecordBytes || int64(len(raw)) != stat.Size {
		return nil, fmt.Errorf("existing legacy VM composition has an invalid or changing size")
	}
	if err := revalidateVMLegacyCompositionEntry(dir, name, identity, stat); err != nil {
		return nil, err
	}
	return raw, nil
}

func validateExistingVMLegacyCompositionMetadata(stat unix.Stat_t, uid uint32) error {
	if uint32(stat.Mode)&unix.S_IFMT != unix.S_IFREG || stat.Uid != uid || uint32(stat.Mode)&0o7777 != 0o600 || stat.Size < 0 || stat.Size > vmLegacyProvenanceMaxRecordBytes {
		return fmt.Errorf("existing legacy VM composition must be a UID %d regular file with permissions 0600 and bounded size", uid)
	}
	return nil
}

func revalidateVMLegacyCompositionEntry(dir *os.File, name string, identity vmJailerFileIdentity, stat unix.Stat_t) error {
	got, gotStat, err := vmJailerNameIdentityAt(dir, name)
	if err != nil {
		return fmt.Errorf("revalidate existing legacy VM composition: %w", err)
	}
	if got != identity || uint32(gotStat.Mode) != uint32(stat.Mode) || gotStat.Uid != stat.Uid || gotStat.Gid != stat.Gid || gotStat.Size != stat.Size {
		return fmt.Errorf("existing legacy VM composition changed while reading")
	}
	return nil
}
