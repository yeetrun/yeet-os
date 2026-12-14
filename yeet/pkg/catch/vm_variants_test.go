// Copyright (c) 2025 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package catch

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yeetrun/yeet/pkg/cli"
	"github.com/yeetrun/yeet/pkg/db"
)

func TestGuestVariantIntegrity(t *testing.T) {
	h := fixtureHost(t)
	s := newTestServer(t)
	e := &ttyExecer{s: s, ctx: t.Context()}
	dir := t.TempDir()
	old := http.DefaultTransport
	http.DefaultTransport = catalogFixture(dir)
	t.Cleanup(func() { http.DefaultTransport = old })
	write := func(name string, b []byte) {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	const family = "ubuntu/26.04"
	const id = "qemu-ubuntu-26.04-amd64-v1"
	disk := bytes.Repeat([]byte("x"), 512)
	digest := vmRuntimeSHA256Bytes(disk)
	manifest := fullManifest{Schema: 1, ID: id, Engine: "qemu", Firmware: "uefi", Metadata: "nocloud", Format: "qcow2", Architecture: "amd64", SHA256: digest, Bytes: 512, VirtualBytes: 512}
	raw, _ := json.Marshal(manifest)
	ref := guestVariant{id, vmRuntimeSHA256Bytes(raw)}
	catalog, _ := json.Marshal(guestCatalog{3, map[string]guestFamily{family: {"firecracker", map[string]guestVariant{"amd64/qemu": ref}}}})
	write("v3/catalog.json", catalog)
	write(id+"/disk-manifest.json", raw)
	write(id+"/disk.qcow2", disk)
	if _, err := e.managedFullImage(family); err == nil || !strings.Contains(err.Error(), "QCOW2") {
		t.Fatalf("accepted invalid disk: %v", err)
	}
	cache := filepath.Join(s.cfg.RootDir, "managed")
	if err := writeFullImage(t.Context(), cache, "official/"+digest, cli.VMImagesFlags{DiskFormat: "raw", Size: 512, SHA256: digest}, bytes.NewReader(disk)); err != nil {
		t.Fatal(err)
	}
	image, err := e.managedFullImage(family)
	if err != nil || !image.Managed || image.Revision != id {
		t.Fatalf("managed disk: %+v, %v", image, err)
	}
	write(id+"/disk-manifest.json", append(raw, ' '))
	if _, err := e.managedFullImage(family); err == nil || !strings.Contains(err.Error(), "digest") {
		t.Fatalf("unverified revision: %v", err)
	}
	images := vmImageTestCatalog()
	stubVMImageCatalogFetch(t, images)
	if _, err := resolveVMProvisionArtifactsDefault(e, t.Context(), cli.RunFlags{}, testUbuntuVMPayload, nil, resolvedServiceRoot{}); err == nil || !strings.Contains(err.Error(), "firecracker") {
		t.Fatalf("engine fallback: %v", err)
	}
	if _, err := e.resolveOfficialGuest(t.Context(), resolvedServiceRoot{}, images.Images[0], vmImageUpdateTestComponentCatalogs(), guestVariant{"guest-nixos-26.11-amd64-v1", strings.Repeat("a", 64)}); err == nil {
		t.Fatal("accepted mismatched guest family")
	}

	stage := t.TempDir()
	copy(disk, []byte("QFI\xfb"))
	clear(disk[4:104])
	binary.BigEndian.PutUint32(disk[4:], 3)
	binary.BigEndian.PutUint64(disk[24:], 512)
	if err := os.WriteFile(filepath.Join(stage, "source"), disk, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := convertFullDisk(t.Context(), h, stage); err == nil {
		t.Fatal("published disk without sandbox")
	}
}

func TestNoCloudGuestIdentity(t *testing.T) {
	h := fixtureHost(t)
	root := t.TempDir()
	data := serviceDataDirForRoot(root)
	if err := os.MkdirAll(data, 0700); err != nil {
		t.Fatal(err)
	}
	seed := &db.VMMediaConfig{Path: filepath.Join(data, "seed.iso")}
	p := vmProvisionPlan{Service: "desk", UUID: "unique-instance", ServiceRoot: resolvedServiceRoot{Root: root}, QEMU: &db.VMQEMUConfig{Seed: seed}}
	p.Network.Interfaces = []vmNetworkInterfacePlan{{Mode: "svc", MAC: "52:54:00:01:02:03"}, {Mode: "lan", MAC: "52:54:00:04:05:06"}}
	p.Metadata.Networks = []vmGuestNetwork{{Mode: "svc", Address: "192.0.2.3/24", Gateway: "192.0.2.1"}, {Mode: "lan", DHCP: true}}
	if makeNoCloud(t.Context(), h, p) == nil {
		t.Fatal("missing SSH key")
	}
	p.Metadata.SSHKey = "ssh-ed25519 example"
	h.QEMU.Seed = filepath.Join(root, "capture")
	if err := os.WriteFile(h.QEMU.Seed, []byte("#!/bin/sh\ncat \"$9/meta-data\" \"$9/user-data\" \"$9/network-config\" > \"$8\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := makeNoCloud(t.Context(), h, p); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(seed.Path)
	if err != nil || vmRuntimeSHA256Bytes(b) != seed.SHA256 || int64(len(b)) != seed.Bytes {
		t.Fatal("seed integrity")
	}
	for _, want := range []string{p.Metadata.SSHKey, p.UUID, "192.0.2.3/24", "52:54:00:04:05:06", "yeet1"} {
		if !bytes.Contains(b, []byte(want)) {
			t.Errorf("missing %s", want)
		}
	}
	if bytes.Contains(b, []byte("0.0.0.0/0")) {
		t.Fatal("svc stole LAN default route")
	}
}
