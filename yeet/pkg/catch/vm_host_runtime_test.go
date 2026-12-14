// Copyright (c) 2025 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package catch

import (
	"fmt"
	"testing"
)

func TestVMGenerationCompatibility(t *testing.T) {
	h := vmHostRuntime{}
	h.QEMU.Machines = []string{"pc-q35-10.2"}
	h.QEMU.UEFI = "/firmware"
	h.Digests = map[string]string{"/firmware": "reviewed"}
	for _, tc := range []struct {
		name, machine, digest string
		ok                    bool
	}{
		{"compatible", "pc-q35-10.2", "reviewed", true},
		{"missing machine", "pc-q35-8.0", "reviewed", false},
		{"new firmware", "pc-q35-10.2", "other", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := fmt.Sprintf(`{"DataVersion":16,"Services":{"docker":{},"micro":{"VM":{"Engine":"firecracker"}},"lab":{"VM":{"Engine":"qemu","QEMU":{"Machine":%q,"Firmware":"uefi","FirmwareSHA256":%q}}}}}`, tc.machine, tc.digest)
			if err := h.checkMachines([]byte(data)); (err == nil) != tc.ok {
				t.Fatalf("compatibility error = %v", err)
			}
		})
	}
}
