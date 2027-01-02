// Copyright (c) 2025 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package catch

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/yeetrun/yeet/pkg/cli"
)

const vmCatalogV3 = "https://raw.githubusercontent.com/yeetrun/yeet-vm-images/main/v3/catalog.json"
const vmImageReleases = "https://github.com/yeetrun/yeet-vm-images/releases/download/"

type guestVariant struct {
	ID             string
	ManifestSHA256 string `json:"manifest_sha256"`
}
type guestFamily struct {
	Default  string
	Variants map[string]guestVariant
}
type guestCatalog struct {
	Schema   int
	Families map[string]guestFamily
}
type fullManifest struct {
	Schema                                                       int
	ID, Engine, Architecture, Firmware, Metadata, Format, SHA256 string
	Bytes                                                        int64
	VirtualBytes                                                 int64 `json:"virtual_bytes"`
}

var fullReleaseID = regexp.MustCompile("^qemu-ubuntu-26[.]04-amd64-v[1-9][0-9]*$")

func (e *ttyExecer) guestVariant(name, engine string) (guestVariant, error) {
	cache := e.vmImageCache()
	data, err := fetchVMComponentCatalogRaw(e.vmProvisionContext(), cache.httpClient(), vmCatalogV3, "guest variants", true)
	if err != nil {
		return guestVariant{}, err
	}
	var catalog guestCatalog
	if err := json.Unmarshal(data, &catalog); err != nil {
		return guestVariant{}, err
	}
	family := catalog.Families[name]
	ref := family.Variants["amd64/"+engine]
	if catalog.Schema != 3 || family.Default != "firecracker" || !vmRuntimeSHA256Pattern.MatchString(ref.ManifestSHA256) {
		return guestVariant{}, fmt.Errorf("no verified %s variant for %s", engine, name)
	}
	return ref, nil
}

func checkFullManifest(ref guestVariant, data []byte) (fullManifest, error) {
	var m fullManifest
	if fmt.Sprintf("%x", sha256.Sum256(data)) != ref.ManifestSHA256 {
		return m, errors.New("VM disk manifest digest mismatch")
	}
	if err := json.Unmarshal(data, &m); err != nil {
		return m, err
	}
	if m.ID != ref.ID || !m.supported() || !m.validDisk() {
		return m, errors.New("incompatible managed VM disk")
	}
	return m, nil
}

func (e *ttyExecer) managedFullImage(name string) (fullImage, error) {
	ref, err := e.guestVariant(name, "qemu")
	if err != nil {
		return fullImage{}, err
	}
	if !fullReleaseID.MatchString(ref.ID) {
		return fullImage{}, errors.New("unsupported QEMU image release")
	}
	cache := e.vmImageCache()
	ctx := e.vmProvisionContext()
	base := vmImageReleases + ref.ID + "/"
	data, err := fetchVMComponentCatalogRaw(ctx, cache.httpClient(), base+"disk-manifest.json", "VM disk", true)
	if err != nil {
		return fullImage{}, err
	}
	m, err := checkFullManifest(ref, data)
	if err != nil {
		return fullImage{}, err
	}
	image, err := e.cachedManagedDisk(ctx, cache, m, base)
	if err != nil {
		return fullImage{}, err
	}
	if image.Revision != m.SHA256 || image.Disk == nil || image.Disk.Bytes != m.VirtualBytes {
		return fullImage{}, errors.New("wrong cached disk for " + m.ID)
	}
	image.Managed = true
	image.Revision = m.ID
	image.Name = name
	return image, nil
}

func makeNoCloud(ctx context.Context, h vmHostRuntime, p vmProvisionPlan) error {
	dir, err := os.MkdirTemp(serviceDataDirForRoot(p.ServiceRoot.Root), ".seed-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	if strings.TrimSpace(p.Metadata.SSHKey) == "" {
		return errors.New("managed VM requires an SSH key")
	}
	devices := noCloudDevices(p)
	// Cloud-init accepts JSON as YAML. The SSH key and hostname are data.
	entries := map[string]any{
		"meta-data": map[string]any{"instance-id": p.UUID, "local-hostname": p.Service},
		"user-data": map[string]any{
			"ssh_authorized_keys": []string{p.Metadata.SSHKey}, "ssh_pwauth": false, "ssh_deletekeys": true,
			"resize_rootfs": true, "growpart": map[string]any{"mode": "auto", "devices": []string{"/"}},
			"write_files": []map[string]string{{"path": "/usr/local/sbin/yeet-ready", "permissions": "0755", "content": vmGuestReadyScript}},
			// Defer the first-boot signal until cloud-final has exited. Running
			// cloud-init status synchronously in runcmd would wait on itself.
			"runcmd": [][]string{{"systemd-run", "--no-block", "--unit=yeet-ready", "--property=After=cloud-final.service", "/bin/sh", "-c", "cloud-init status --wait && exec /usr/local/sbin/yeet-ready"}},
		},
		"network-config": map[string]any{"version": 2, "ethernets": devices},
	}
	for name, item := range entries {
		raw, err := json.Marshal(item)
		if err != nil {
			return err
		}
		if name == "user-data" {
			raw = append([]byte("#cloud-config\n"), raw...)
		}
		if err := os.WriteFile(filepath.Join(dir, name), raw, 0600); err != nil {
			return err
		}
	}
	seed := p.QEMU.Seed
	if out, err := exec.CommandContext(ctx, h.QEMU.Seed, "-as", "mkisofs", "-V", "cidata", "-J", "-r", "-o", seed.Path, dir).CombinedOutput(); err != nil {
		return fmt.Errorf("build NoCloud seed: %w: %s", err, out)
	}
	if err := os.Chmod(seed.Path, 0600); err != nil {
		return err
	}
	st, err := os.Stat(seed.Path)
	if err != nil {
		return err
	}
	seed.Bytes = st.Size()
	seed.SHA256, err = fullDiskHash(seed.Path)
	return err
}

func noCloudDevices(p vmProvisionPlan) map[string]any {
	devices := map[string]any{}
	for i, iface := range p.Network.Interfaces {
		n := p.Metadata.Networks[i]
		cfg := map[string]any{"match": map[string]string{"macaddress": iface.MAC}, "dhcp4": n.DHCP, "dhcp6": false, "accept-ra": false}
		if n.Mode == "lan" {
			cfg["accept-ra"] = n.IPv6
			if !n.IPv6 {
				cfg["link-local"] = []string{}
			}
		}
		cfg["set-name"] = fmt.Sprintf("yeet%d", i)
		if !n.DHCP {
			cfg["addresses"] = []string{n.Address}
			cfg["nameservers"] = map[string]any{"addresses": vmGuestNetworkNameservers(n), "search": vmGuestNetworkSearchDomains(n)}
			if n.Gateway != "" && (n.Mode != "svc" || !p.Network.hasNetworkMode("lan")) {
				cfg["routes"] = []map[string]any{{"to": "0.0.0.0/0", "via": n.Gateway, "on-link": true}}
			}
		}
		devices[fmt.Sprintf("nic%d", i)] = cfg
	}
	return devices
}

func (m fullManifest) supported() bool {
	return m.Schema == 1 && fullReleaseID.MatchString(m.ID) && m.Engine == "qemu" && m.Architecture == "amd64" && m.Firmware == "uefi" && m.Metadata == "nocloud" && m.Format == "qcow2"
}
func (m fullManifest) validDisk() bool {
	return vmRuntimeSHA256Pattern.MatchString(m.SHA256) && m.Bytes > 0 && m.Bytes <= maxFullDiskBytes && m.VirtualBytes > 0 && m.VirtualBytes <= maxFullDiskBytes
}

func (e *ttyExecer) cachedManagedDisk(ctx context.Context, cache vmImageCache, m fullManifest, base string) (fullImage, error) {
	key := "official/" + m.SHA256
	root := filepath.Join(e.s.cfg.RootDir, "managed")
	image, err := loadFullImage(root, key)
	if errors.Is(err, os.ErrNotExist) {
		resp, downloadErr := cache.downloadArtifactResponse(ctx, base+"disk.qcow2")
		if downloadErr != nil {
			return fullImage{}, downloadErr
		}
		defer func() { _ = resp.Body.Close() }()
		if err := writeFullImage(ctx, root, key, cli.VMImagesFlags{DiskFormat: "qcow2", Firmware: "uefi", SHA256: m.SHA256, Size: m.Bytes}, resp.Body); err != nil {
			return fullImage{}, err
		}
		image, err = loadFullImage(root, key)
	}
	if err != nil {
		return fullImage{}, err
	}
	return image, nil
}
