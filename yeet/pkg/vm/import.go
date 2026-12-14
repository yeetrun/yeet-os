// Copyright (c) 2025 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package vm

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/google/uuid"
)

// Import is the on-disk and wire description of a stopped virtio machine.
// No host paths or arbitrary device arguments are accepted. Bytes and SHA256
// can be omitted on disk. The uploader fills and checks both before transfer.
type Import struct {
	Schema   int          `json:"schema"`
	UUID     string       `json:"uuid"`
	MAC      string       `json:"mac"`
	Machine  string       `json:"machine"`
	Firmware string       `json:"firmware"`
	Disks    []ImportFile `json:"disks"`
	Seed     *ImportFile  `json:"seed,omitempty"`
}

type ImportFile struct {
	File   string `json:"file"`
	Format string `json:"format"`
	Serial string `json:"serial,omitempty"`
	Bytes  int64  `json:"bytes,omitempty"`
	SHA256 string `json:"sha256,omitempty"`
}

const ImportHeaderLimit = 16 << 10

var DiskSerial = regexp.MustCompile("^[a-zA-Z0-9._-]{1,20}$")
var importDigest = regexp.MustCompile("^[a-f0-9]{64}$")
var importMachine = regexp.MustCompile("^pc-q35-[0-9]+[.][0-9]+([.][0-9]+)?$")

func (m *Import) Files() []*ImportFile {
	out := make([]*ImportFile, 0, len(m.Disks)+1)
	for i := range m.Disks {
		out = append(out, &m.Disks[i])
	}
	if m.Seed != nil {
		out = append(out, m.Seed)
	}
	return out
}

func DecodeImport(raw []byte, wire bool) (Import, error) {
	var m Import
	if len(raw) > ImportHeaderLimit || !json.Valid(raw) {
		return m, fmt.Errorf("invalid machine description")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&m); err != nil {
		return m, err
	}
	if err := m.validateHardware(); err != nil {
		return m, err
	}
	seen := map[string]bool{}
	for _, file := range m.Files() {
		if err := file.validate(file == m.Seed, wire, seen); err != nil {
			return m, err
		}
	}
	return m, nil
}

func (m *Import) validateHardware() error {
	if m.Schema != 1 || !importMachine.MatchString(m.Machine) || (m.Firmware != "bios" && m.Firmware != "uefi") || len(m.Disks) < 1 || len(m.Disks) > 8 {
		return fmt.Errorf("expected a versioned Q35 machine with BIOS or UEFI and 1–8 virtio disks")
	}
	if id, err := uuid.Parse(m.UUID); err != nil || id == uuid.Nil || id.String() != m.UUID {
		return fmt.Errorf("provide the canonical machine UUID")
	}
	return m.normalizeMAC()
}

func (file *ImportFile) validate(seed, wire bool, seen map[string]bool) error {
	if file.File == "" || filepath.Base(file.File) != file.File || strings.HasPrefix(file.File, ".") || seen[file.File] {
		return fmt.Errorf("use a distinct plain filename for each disk and seed")
	}
	seen[file.File] = true
	if err := file.validateFormat(seed); err != nil {
		return err
	}
	if wire && !file.validTransfer() {
		return fmt.Errorf("invalid size or digest for %q", file.File)
	}
	return nil
}

func (file *ImportFile) validTransfer() bool {
	return file.Bytes > 0 && file.Bytes <= 256<<30 && importDigest.MatchString(file.SHA256)
}

func (m *Import) normalizeMAC() error {
	mac, err := net.ParseMAC(m.MAC)
	if err != nil || len(mac) != 6 || mac[0]&1 != 0 || mac.String() == "00:00:00:00:00:00" {
		return fmt.Errorf("invalid machine MAC")
	}
	m.MAC = mac.String()
	return nil
}

func (file *ImportFile) validateFormat(seed bool) error {
	if seed {
		if file.Format != "iso" || file.Serial != "" {
			return fmt.Errorf("expected ISO seed")
		}
	} else if (file.Format != "raw" && file.Format != "qcow2") || file.Serial != "" && !DiskSerial.MatchString(file.Serial) {
		return fmt.Errorf("invalid format or serial for %q", file.File)
	}
	return nil
}
