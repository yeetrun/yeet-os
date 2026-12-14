// Copyright (c) 2025 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package vm

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestMachineImportBoundaries(t *testing.T) {
	valid := Import{Schema: 1, Machine: "pc-q35-10.2", UUID: "9139a566-c66d-4689-aba9-b21148786ff1", Firmware: "bios", MAC: "52:54:00:00:00:01", Disks: []ImportFile{{File: "system.raw", Format: "raw", Bytes: 512, SHA256: strings.Repeat("d", 64)}, {File: "data.qcow2", Format: "qcow2", Serial: "SCRATCH", Bytes: 2048, SHA256: strings.Repeat("c", 64)}}, Seed: &ImportFile{File: "seed.iso", Format: "iso", Bytes: 32, SHA256: strings.Repeat("a", 64)}}
	b, _ := json.Marshal(valid)
	if m, err := DecodeImport(b, true); err != nil || len(m.Files()) != 3 {
		t.Fatal(err)
	}
	for _, mutate := range []func(*Import){
		func(m *Import) { m.Machine = "q35" }, func(m *Import) { m.Firmware = "other" }, func(m *Import) { m.UUID = "" }, func(m *Import) { m.MAC = "01:00:00:00:00:01" },
		func(m *Import) { m.Disks[0].File = "../outside" }, func(m *Import) { m.Seed.File = "data.qcow2" }, func(m *Import) { m.Seed.Format = "raw" },
		func(m *Import) { m.Disks[0].Serial = "disk,unsafe" }, func(m *Import) { m.Disks[0].Bytes = 0 }, func(m *Import) { m.Disks[0].SHA256 = "" }} {
		m, _ := DecodeImport(b, false)
		mutate(&m)
		raw, _ := json.Marshal(m)
		if _, err := DecodeImport(raw, true); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
}
func FuzzMachineImport(f *testing.F) {
	f.Add([]byte("{}"))
	f.Add([]byte("{\"schema\":1}"))
	f.Fuzz(func(t *testing.T, b []byte) {
		if m, err := DecodeImport(b, true); err == nil {
			raw, _ := json.Marshal(m)
			if _, err := DecodeImport(raw, true); err != nil {
				t.Fatal(err)
			}
		}
	})
}
