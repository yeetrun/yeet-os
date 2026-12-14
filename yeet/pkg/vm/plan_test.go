// Copyright (c) 2025 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package vm

import "testing"

func TestResolve(t *testing.T) {
	const machine = "pc-q35-10.2"
	host := Capabilities{Engines: []Engine{Firecracker, QEMU}, Machines: []string{machine}, NestedKVM: true, LAN: true}
	ubuntu := Image{Default: Firecracker, Engines: host.Engines, Managed: true}
	installer := Image{Default: QEMU, Engines: []Engine{QEMU}, Installer: true}
	for _, tc := range []struct {
		name string
		req  Request
		want Options
	}{
		{"existing default", Request{Image: ubuntu}, Options{Engine: Firecracker}},
		{"nested selects QEMU", Request{Image: ubuntu, Options: Options{NestedKVM: true}}, Options{Engine: QEMU, Firmware: "uefi", Machine: machine, NestedKVM: true}},
		{"installer display", Request{Image: installer, Networks: []string{"lan"}}, Options{Engine: QEMU, Firmware: "uefi", Machine: machine, Display: true}},
		{"incompatible override", Request{Image: ubuntu, Options: Options{Engine: Firecracker, Display: true}}, Options{}},
		{"no implicit LAN", Request{Image: installer}, Options{}},
		{"no balloon on QEMU", Request{Image: ubuntu, Options: Options{Engine: QEMU}, MemoryMin: "1g"}, Options{}},
		{"unavailable machine", Request{Image: ubuntu, Options: Options{Machine: "pc-q35-5.0"}}, Options{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Resolve(tc.req, host)
			if (err != nil) != (tc.want.Engine == "") || got != tc.want {
				t.Fatalf("Resolve = %+v, %v, want %+v", got, err, tc.want)
			}
		})
	}
	host.Engines = []Engine{QEMU}
	if _, err := Resolve(Request{Image: ubuntu}, host); err == nil {
		t.Fatal("silently substituted QEMU for the requested default")
	}
}
