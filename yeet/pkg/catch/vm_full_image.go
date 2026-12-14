// Copyright (c) 2025 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package catch

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/yeetrun/yeet/pkg/cli"
	"github.com/yeetrun/yeet/pkg/db"
)

const maxFullDiskBytes = 256 << 30

var fullImageName = regexp.MustCompile("^[a-z0-9][a-z0-9_-]{0,62}/[a-z0-9][a-z0-9_.-]{0,95}$")

type fullImage struct {
	Name      string
	Firmware  string
	Disk      *db.VMMediaConfig
	Data      []*db.VMMediaConfig
	Installer *db.VMMediaConfig
	Seed      *db.VMMediaConfig
	Managed   bool
	Revision  string
	UUID      string
	MAC       string
	Machine   string
	Serials   []string
}

func fullImageDir(root, name string) (string, error) {
	if !fullImageName.MatchString(name) || strings.HasPrefix(name, "ubuntu/") || strings.HasPrefix(name, "nixos/") {
		return "", fmt.Errorf("use a local VM image name such as lab/server")
	}
	return filepath.Join(root, "vm-disks", name), nil
}

func loadFullImage(root, name string) (fullImage, error) {
	dir, err := fullImageDir(root, name)
	if err != nil {
		return fullImage{}, err
	}
	b, err := os.ReadFile(filepath.Join(dir, "image.json"))
	if err != nil {
		return fullImage{}, err
	}
	var image fullImage
	if err := json.Unmarshal(b, &image); err != nil {
		return fullImage{}, err
	}
	if image.Name != name || image.Managed || (image.Disk == nil) == (image.Installer == nil) {
		return fullImage{}, errors.New("invalid local image")
	}
	return image, nil
}

func validateQCOW2Header(r io.Reader) (int64, error) {
	var head [104]byte
	if _, err := io.ReadFull(r, head[:]); err != nil {
		return 0, err
	}
	u32, u64 := binary.BigEndian.Uint32, binary.BigEndian.Uint64
	version := u32(head[4:])
	size := u64(head[24:])
	if string(head[:4]) != "QFI\xfb" || (version != 2 && version != 3) || size == 0 || size > maxFullDiskBytes || size%512 != 0 {
		return 0, errors.New("invalid or oversized QCOW2 disk")
	}
	if err := checkQCOW2Features(head, version); err != nil {
		return 0, err
	}
	return int64(size), nil
}

// Only the staging directory is writable. No host data, network, KVM, or
// service paths enter the converter's namespace.
func convertFullDisk(ctx context.Context, h vmHostRuntime, dir string) (int64, error) {
	source := filepath.Join(dir, "source")
	f, err := os.Open(source)
	if err != nil {
		return 0, err
	}
	size, err := validateQCOW2Header(f)
	_ = f.Close()
	if err != nil {
		return 0, err
	}
	if err := convertQCOW2(ctx, h, dir, source); err != nil {
		return 0, err
	}
	target := filepath.Join(dir, "disk.raw")
	st, err := os.Lstat(target)
	if err != nil || !st.Mode().IsRegular() || st.Size() != size {
		return 0, errors.New("unexpected converted disk")
	}
	if err := os.Chown(target, 0, 0); err != nil {
		return 0, err
	}
	return size, os.Remove(source)
}

func writeFullImage(ctx context.Context, root, name string, flags cli.VMImagesFlags, r io.Reader) error {
	h, err := verifiedMachineRuntime()
	if err != nil {
		return err
	}
	dir, err := fullImageDir(root, name)
	if err != nil {
		return err
	}
	if err := normalizeDiskImport(&flags); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0700); err != nil {
		return err
	}
	stage, err := os.MkdirTemp(filepath.Dir(dir), ".partial-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(stage) }()
	image := fullImage{Name: name, Firmware: flags.Firmware, Revision: flags.SHA256}
	media, filename, err := image.importSource(flags)
	if err != nil {
		return err
	}
	if err := receiveDisk(filepath.Join(stage, filename), flags, r); err != nil {
		return err
	}
	return image.publish(ctx, h, root, stage, dir, filename, media, flags.DiskFormat)
}

func fullDiskHash(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	sum := sha256.New()
	if _, err := io.Copy(sum, f); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sum.Sum(nil)), nil
}

func checkQCOW2Features(head [104]byte, version uint32) error {
	u32, u64 := binary.BigEndian.Uint32, binary.BigEndian.Uint64
	if u64(head[8:]) != 0 || u32(head[16:]) != 0 || u32(head[32:]) != 0 || u32(head[60:]) != 0 || u64(head[64:]) != 0 ||
		(version == 3 && u64(head[72:]) != 0) {
		return errors.New("QCOW2 must be a standalone, clean disk without backing files, external data, encryption, snapshots or extended features")
	}
	return nil
}

func convertQCOW2(ctx context.Context, h vmHostRuntime, dir, source string) error {
	const uid = qemuUIDBase - 1
	if err := os.Chown(dir, uid, uid); err != nil {
		return err
	}
	if err := os.Chmod(source, 0444); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	args := append(h.sandbox(dir, uid, false), h.QEMU.Image, "convert", "-f", "qcow2", "-O", "raw", "source", "disk.raw")
	cmd := exec.CommandContext(ctx, h.QEMU.Sandbox, args...)
	cmd.Env = []string{"HOME=/vm", "LANG=C"}
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("convert VM disk: %w: %.512s", err, out)
	}
	if err := os.Chown(dir, 0, 0); err != nil {
		return err
	}
	return nil
}

func normalizeDiskImport(flags *cli.VMImagesFlags) error {
	if flags.Size <= 0 || flags.Size > maxFullDiskBytes || !vmRuntimeSHA256Pattern.MatchString(flags.SHA256) {
		return errors.New("invalid image size or digest")
	}
	if flags.Firmware == "" {
		flags.Firmware = "uefi"
	}
	if flags.Firmware != "uefi" && flags.Firmware != "bios" {
		return errors.New("invalid firmware")
	}
	return nil
}

func (image *fullImage) importSource(flags cli.VMImagesFlags) (*db.VMMediaConfig, string, error) {
	media := &db.VMMediaConfig{Bytes: flags.Size, SHA256: flags.SHA256}
	filename := "disk.raw"
	switch flags.DiskFormat {
	case "iso":
		image.Installer = media
		filename = "installer.iso"
	case "qcow2":
		image.Disk = media
		filename = "source"
	case "raw":
		image.Disk = media
		if flags.Size%512 != 0 {
			return nil, "", errors.New("raw disk must contain whole sectors")
		}
	default:
		return nil, "", errors.New("expected raw, qcow2 or iso")
	}
	return media, filename, nil
}

func receiveDisk(path string, flags cli.VMImagesFlags, r io.Reader) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	hash := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(file, hash), io.LimitReader(r, flags.Size+1))
	if err := errors.Join(copyErr, file.Sync(), file.Close()); err != nil {
		return err
	}
	if n != flags.Size || fmt.Sprintf("%x", hash.Sum(nil)) != flags.SHA256 {
		return errors.New("image size or SHA-256 mismatch")
	}
	return nil
}

func (image fullImage) publish(ctx context.Context, h vmHostRuntime, root, stage, dir, filename string, media *db.VMMediaConfig, format string) error {
	var err error
	if format == "qcow2" {
		media.Bytes, err = convertFullDisk(ctx, h, stage)
		if err != nil {
			return err
		}
		filename = "disk.raw"
		media.SHA256, err = fullDiskHash(filepath.Join(stage, filename))
		if err != nil {
			return err
		}
	}
	media.Path = filepath.Join(dir, filename)
	if err := os.Chmod(filepath.Join(stage, filename), 0400); err != nil {
		return err
	}
	raw, err := json.Marshal(image)
	if err != nil {
		return err
	}
	if err := writeVMFileAtomic(filepath.Join(stage, "image.json"), raw, 0600); err != nil {
		return err
	}
	return image.publishDir(root, stage, dir)
}

func (image fullImage) publishDir(root, stage, dir string) error {
	name := image.Name
	if err := os.Rename(stage, dir); err != nil {
		existing, readErr := loadFullImage(root, name)
		if readErr == nil && existing.Revision == image.Revision && existing.Firmware == image.Firmware && (existing.Disk == nil) == (image.Disk == nil) {
			return nil
		}
		return fmt.Errorf("publish image %q (use a new name for a different image): %w", name, err)
	}
	return syncVMRuntimeDirectory(filepath.Dir(dir))
}
