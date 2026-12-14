// Copyright (c) 2025 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package vm resolves guest boot requirements independently of host resources.
package vm

import (
	"fmt"
	"slices"
	"strings"
)

type Engine string

const (
	Firecracker Engine = "firecracker"
	QEMU        Engine = "qemu"
)

// Options are portable creation preferences. A committed VM always has a
// concrete engine. Firmware and machine are meaningful only for QEMU.
type Options struct {
	Engine    Engine `json:"engine,omitempty" toml:"engine,omitempty"`
	Firmware  string `json:"firmware,omitempty" toml:"firmware,omitempty"`
	Machine   string `json:"machine,omitempty" toml:"machine,omitempty"`
	NestedKVM bool   `json:"nestedKvm,omitempty" toml:"nested_kvm,omitempty"`
	Display   bool   `json:"display,omitempty" toml:"display,omitempty"`
}

// Image describes the boot contracts available for a single payload.
type Image struct {
	Default   Engine
	Engines   []Engine
	Firmware  string
	Installer bool
	Managed   bool
}

type Capabilities struct {
	Engines   []Engine `json:"engines"`
	Machines  []string `json:"machines,omitempty"`
	NestedKVM bool     `json:"nestedKvm,omitempty"`
	LAN       bool     `json:"lan"`
}

type Request struct {
	Options
	Image     Image
	Networks  []string
	MemoryMin string
	Balloon   string
}

// Resolve is side effect free. The host must validate again under the
// allocation lock before persisting a result or preparing any resources.
func Resolve(req Request, host Capabilities) (Options, error) {
	o, err := resolveEngine(req, host)
	if err != nil || o.Engine == Firecracker {
		return o, err
	}
	if err := validateFull(req, host); err != nil {
		return Options{}, err
	}
	return resolveBoard(o, req.Image, host)
}

func (o Options) RequiresQEMU() bool {
	return o.NestedKVM || o.Display || o.Firmware != "" || o.Machine != ""
}

// ManagedImage describes the boot profiles supported by both request paths.
// The catalog supplies the signed-off revision for a supported variant.
func ManagedImage(payload string) (Image, bool) {
	image := Image{Default: Firecracker, Engines: []Engine{Firecracker}, Managed: true}
	switch payload {
	case "vm://ubuntu/26.04":
		image.Engines = append(image.Engines, QEMU)
		image.Firmware = "uefi"
	case "vm://nixos/26.11":
	default:
		return Image{}, false
	}
	return image, true
}

func resolveEngine(req Request, host Capabilities) (Options, error) {
	o := req.Options
	full := o.RequiresQEMU() || req.Image.Installer
	o.Engine = chooseEngine(o.Engine, req.Image.Default, full)
	if !o.Engine.Valid() {
		return Options{}, fmt.Errorf("unknown VM engine %q", o.Engine)
	}
	if full && o.Engine != QEMU {
		return Options{}, fmt.Errorf("requested VM hardware requires --engine=qemu")
	}
	if !slices.Contains(req.Image.Engines, o.Engine) {
		return Options{}, fmt.Errorf("image has no %s variant", o.Engine)
	}
	if !slices.Contains(host.Engines, o.Engine) {
		return Options{}, fmt.Errorf("host cannot run %s VMs", o.Engine)
	}
	if slices.Contains(req.Networks, "lan") && !host.LAN {
		return Options{}, fmt.Errorf("LAN networking requires a host bridge")
	}
	return o, nil
}

func validateFull(req Request, host Capabilities) error {
	o := req.Options
	if req.MemoryMin != "" || (req.Balloon != "" && req.Balloon != "off") {
		return fmt.Errorf("QEMU reserves full RAM and does not support ballooning")
	}
	if o.NestedKVM && !host.NestedKVM {
		return fmt.Errorf("nested KVM is unavailable on this host")
	}
	if !req.Image.Managed && !slices.Equal(req.Networks, []string{"lan"}) {
		return fmt.Errorf("unmanaged disks and installers require explicit --net=lan")
	}
	return nil
}
func resolveBoard(o Options, image Image, host Capabilities) (Options, error) {
	if err := o.selectFirmware(image); err != nil {
		return Options{}, err
	}
	if o.Machine == "" && len(host.Machines) > 0 {
		o.Machine = host.Machines[0]
	}
	if !strings.HasPrefix(o.Machine, "pc-q35-") || !slices.Contains(host.Machines, o.Machine) {
		return Options{}, fmt.Errorf("unsupported Q35 machine %q", o.Machine)
	}
	o.Display = o.Display || image.Installer
	return o, nil
}

func chooseEngine(engine, fallback Engine, full bool) Engine {
	if engine == "" {
		engine = fallback
		if full {
			engine = QEMU
		}
	}
	return engine
}

func (o *Options) selectFirmware(image Image) error {
	if o.Firmware == "" {
		o.Firmware = image.Firmware
		if o.Firmware == "" {
			o.Firmware = "uefi"
		}
	}
	if o.Firmware != "bios" && o.Firmware != "uefi" {
		return fmt.Errorf("unsupported firmware %q", o.Firmware)
	}
	if image.Firmware != "" && o.Firmware != image.Firmware {
		return fmt.Errorf("image requires %s firmware", image.Firmware)
	}
	return nil
}

func (e Engine) Valid() bool { return e == Firecracker || e == QEMU }
