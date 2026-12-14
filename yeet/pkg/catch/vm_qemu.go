// Copyright (c) 2025 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package catch

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/yeetrun/yeet/pkg/db"
	"github.com/yeetrun/yeet/pkg/vm"
	"golang.org/x/sys/unix"
)

const (
	qemuOverhead = 256 << 20
	qemuUIDBase  = 2000000000
	qemuUIDLimit = qemuUIDBase + 65536
)

var qemuRunRoot = "/run/yeet-qemu"

func qemuDir(id string) string     { return filepath.Join(qemuRunRoot, id) }
func qemuMonitor(id string) string { return filepath.Join(qemuDir(id), "qmp") }
func qemuDisplay(id string) string { return filepath.Join(qemuDir(id), "vnc") }

func nestedKVMAvailable() bool {
	for _, mod := range []string{"kvm_intel", "kvm_amd"} {
		b, err := os.ReadFile("/sys/module/" + mod + "/parameters/nested")
		if err == nil && slices.Contains([]string{"Y", "1"}, strings.TrimSpace(string(b))) {
			return true
		}
	}
	return false
}

// The namespace contains the immutable Nix store, private /proc and /dev,
// and one private working directory. Disk and network access use open FDs.
func (h vmHostRuntime) sandbox(work string, uid uint32, kvm bool) []string {
	id := strconv.FormatUint(uint64(uid), 10)
	args := []string{"--die-with-parent", "--unshare-pid", "--unshare-ipc", "--unshare-uts", "--unshare-net",
		"--ro-bind", "/nix/store", "/nix/store", "--chmod", "0755", "/", "--chmod", "0755", "/nix",
		"--proc", "/proc", "--dev", "/dev", "--bind", work, "/vm", "--chdir", "/vm"}
	if kvm {
		args = append(args, "--dev-bind", "/dev/kvm", "/dev/kvm")
	}
	return append(args, "--", h.QEMU.Setpriv, "--reuid", id, "--regid", id, "--clear-groups", "--no-new-privs", "--")
}

type qemuCommand struct {
	args  []string
	files []*os.File
}

func (c *qemuCommand) close() {
	for _, f := range c.files {
		_ = f.Close()
	}
	c.files = nil
}

func (c *qemuCommand) inherit(f *os.File) int {
	c.files = append(c.files, f)
	return len(c.files) + 2
}

func (c *qemuCommand) drive(path, spec string, ro bool) error {
	flags := os.O_RDWR
	if ro {
		flags = os.O_RDONLY
		spec += ",readonly=on"
	}
	f, err := os.OpenFile(path, flags, 0)
	if err != nil {
		return err
	}
	fd := c.inherit(f)
	// The block layer first probes read-only, then reopens writable disks.
	// QEMU selects a matching descriptor from the same set for each access.
	if !ro {
		probe, err := os.Open(path)
		if err != nil {
			return err
		}
		c.args = append(c.args, "-add-fd", fmt.Sprintf("fd=%d,set=%d", c.inherit(probe), fd))
	}
	// QEMU cannot infer the protocol from /dev/fdset. Select it from the
	// descriptor we actually opened, including ZVOLs behind symlinks.
	info, err := f.Stat()
	if err != nil {
		return err
	}
	driver := "file"
	if info.Mode()&os.ModeType == os.ModeDevice {
		driver = "host_device"
	} else if !info.Mode().IsRegular() {
		return fmt.Errorf("expected a regular file or block device: %s", path)
	}
	drive := fmt.Sprintf("file.driver=%s,file.filename=/dev/fdset/%d,format=raw,%s", driver, fd, spec)
	c.args = append(c.args, "-add-fd", fmt.Sprintf("fd=%d,set=%d", fd, fd), "-drive", drive)
	return nil
}

func (c *qemuCommand) hardware(h vmHostRuntime, m *db.VMConfig, serial *os.File) error {
	q := m.QEMU
	serialFD := c.inherit(serial)
	cpu := "host,vmx=off,svm=off"
	if q.NestedKVM {
		if !nestedKVMAvailable() {
			return errors.New("nested KVM unavailable")
		}
		cpu = "host"
	}
	c.args = append(c.args, h.QEMU.Binary, "-nodefaults", "-no-user-config", "-display", "none",
		"-machine", q.Machine+",accel=kvm", "-cpu", cpu, "-m", strconv.FormatInt(m.MemoryBytes>>20, 10),
		"-smp", strconv.Itoa(m.CPUs), "-uuid", m.UUID,
		"-S", "-qmp", "unix:qmp,server=on,wait=off", "-sandbox", "on,obsolete=deny,elevateprivileges=deny,spawn=deny,resourcecontrol=deny",
		"-chardev", fmt.Sprintf("socket,id=serial,fd=%d", serialFD), "-serial", "chardev:serial")
	if q.Display {
		c.args = append(c.args, "-vnc", "unix:vnc", "-device", "VGA")
	}
	if err := c.firmware(h, q); err != nil {
		return err
	}
	if err := c.attachDisks(m); err != nil {
		return err
	}
	if err := c.attachMedia(q); err != nil {
		return err
	}
	return c.attachNICs(m)
}

func runQEMU(ctx context.Context, h vmHostRuntime, m *db.VMConfig, validate func() error) error {
	q := m.QEMU
	if q == nil || !slices.Contains(h.QEMU.Machines, q.Machine) || q.UID < qemuUIDBase || q.UID >= qemuUIDLimit {
		return errors.New("invalid QEMU hardware or identity")
	}
	if id, err := uuid.Parse(m.UUID); err != nil || id.String() != m.UUID || m.Sockets.APISocketPath != qemuMonitor(m.UUID) {
		return errors.New("invalid QEMU machine identity")
	}
	lock, err := lockQEMUMachine(m.UUID)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()
	if err := validate(); err != nil {
		return err
	}
	return runLockedQEMU(ctx, h, m)
}

func lockQEMUMachine(id string) (*os.File, error) {
	if parsed, err := uuid.Parse(id); err != nil || parsed.String() != id {
		return nil, errors.New("invalid QEMU UUID")
	}
	dir := qemuDir(id)
	if err := os.MkdirAll(filepath.Dir(dir), 0700); err != nil {
		return nil, err
	}
	// Only the supervisor owns this lock. A stale socket directory after
	// a killed unit must never cause another live machine to be displaced.
	lock, err := os.OpenFile(dir+".lock", os.O_CREATE|os.O_RDWR|unix.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = lock.Close()
		return nil, fmt.Errorf("VM is already starting or running: %w", err)
	}
	return lock, nil
}

func runLockedQEMU(ctx context.Context, h vmHostRuntime, m *db.VMConfig) error {
	dir, q := qemuDir(m.UUID), m.QEMU
	if err := prepareQEMUDirectory(dir, m.Sockets.APISocketPath); err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	if err := os.Chown(dir, int(q.UID), int(q.UID)); err != nil {
		return err
	}
	listener, err := listenVMConsoleSocket(m.Console.SocketPath)
	if err != nil {
		return err
	}
	defer func() { _ = listener.Close() }()
	pair, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err != nil {
		return err
	}
	console := os.NewFile(uintptr(pair[0]), "serial-host")
	defer func() { _ = console.Close() }()
	child := os.NewFile(uintptr(pair[1]), "serial-guest")
	c := qemuCommand{args: h.sandbox(dir, q.UID, true)}
	defer c.close()
	if err := c.hardware(h, m, child); err != nil {
		return err
	}
	return c.startQEMU(ctx, h, m, listener, console)
}
func superviseQEMU(ctx context.Context, m *db.VMConfig, done <-chan error, kill func()) error {
	q := m.QEMU
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		if err := powerDownQEMU(context.Background(), m.Sockets.APISocketPath, q.UID); err != nil {
			fmt.Fprintln(os.Stderr, err)
		}
		select {
		case <-done:
			return nil
		case <-time.After(45 * time.Second):
			kill()
			return errors.New("QEMU forced off after shutdown timeout")
		}
	}
}

func (c *qemuCommand) attachDisks(m *db.VMConfig) error {
	q := m.QEMU
	if len(q.DataDisks) > 7 {
		return errors.New("too many data disks")
	}
	for i, disk := range append([]db.VMDiskConfig{m.Disk}, q.DataDisks...) {
		id := fmt.Sprintf("disk%d", i)
		if err := c.drive(disk.Path, "if=none,id="+id, false); err != nil {
			return err
		}
		device := "virtio-blk-pci,drive=" + id
		if disk.Serial != "" {
			if !vm.DiskSerial.MatchString(disk.Serial) {
				return errors.New("invalid disk serial")
			}
			device += ",serial=" + disk.Serial
		}
		c.args = append(c.args, "-device", device)
	}
	return nil
}

func (c *qemuCommand) attachMedia(q *db.VMQEMUConfig) error {
	for i, media := range []*db.VMMediaConfig{q.Installer, q.Seed} {
		if media == nil {
			continue
		}
		if err := verifyVMHostArtifact(media.Path, media.SHA256); err != nil {
			return err
		}
		id := fmt.Sprintf("cd%d", i)
		if err := c.drive(media.Path, "if=none,media=cdrom,id="+id, true); err != nil {
			return err
		}
		c.args = append(c.args, "-device", fmt.Sprintf("ide-cd,bus=ide.%d,drive=%s", i, id))
	}
	boot := "order=c"
	if q.BootInstaller && q.Installer != nil {
		if _, err := os.Stat(q.Installer.Path + ".booted"); errors.Is(err, os.ErrNotExist) {
			boot += ",once=d"
		} else if err != nil {
			return err
		}
	}
	c.args = append(c.args, "-boot", boot)
	return nil
}

func (c *qemuCommand) firmware(h vmHostRuntime, q *db.VMQEMUConfig) error {
	switch q.Firmware {
	case "uefi":
		if q.FirmwareSHA256 != h.Digests[h.QEMU.UEFI] {
			return errors.New("incompatible UEFI firmware")
		}
		c.args = append(c.args, "-drive", "if=pflash,format=raw,unit=0,readonly=on,file="+h.QEMU.UEFI)
		if err := c.drive(q.Variables, "if=pflash,unit=1", false); err != nil {
			return err
		}
	case "bios":
		c.args = append(c.args, "-bios", h.QEMU.BIOS)
	default:
		return errors.New("unsupported VM firmware")
	}
	return nil
}

func prepareQEMUDirectory(dir, monitor string) error {
	if _, err := os.Lstat(dir); err == nil {
		if conn, err := net.DialTimeout("unix", monitor, time.Second); err == nil {
			_ = conn.Close()
			return errors.New("QEMU monitor already active")
		}
		if err := os.RemoveAll(dir); err != nil {
			return err
		}
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		return err
	}
	return nil
}

func resumeQEMU(ctx context.Context, m *db.VMConfig, done <-chan error, kill func()) error {
	q := m.QEMU
	start, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	for {
		mon, err := connectQMP(start, m.Sockets.APISocketPath, q.UID)
		if err == nil {
			err = mon.resume()
			_ = mon.Close()
			if err != nil {
				kill()
				return err
			}
			break
		}
		select {
		case err := <-done:
			return fmt.Errorf("QEMU exited during startup: %v", err)
		case <-start.Done():
			kill()
			return fmt.Errorf("QMP unavailable: %w", err)
		case <-time.After(50 * time.Millisecond):
		}
	}
	if q.BootInstaller && q.Installer != nil {
		if err := writeVMFileAtomic(q.Installer.Path+".booted", []byte(m.UUID), 0600); err != nil {
			kill()
			return err
		}
	}
	return nil
}

func (c *qemuCommand) attachNICs(m *db.VMConfig) error {
	for i, nic := range m.Networks {
		mac, err := net.ParseMAC(nic.MAC)
		if err != nil || len(mac) != 6 {
			return fmt.Errorf("invalid MAC for NIC %d", i)
		}
		tap, err := openQEMUTap(nic.Tap)
		if err != nil {
			return err
		}
		c.args = append(c.args, "-netdev", fmt.Sprintf("tap,id=net%d,fd=%d", i, c.inherit(tap)),
			"-device", fmt.Sprintf("virtio-net-pci,netdev=net%d,mac=%s", i, mac))
	}
	return nil
}

func (c *qemuCommand) startQEMU(ctx context.Context, h vmHostRuntime, m *db.VMConfig, listener net.Listener, console *os.File) error {
	cmd := exec.Command(h.QEMU.Sandbox, c.args...)
	cmd.Env = []string{"HOME=/vm", "LANG=C"}
	cmd.ExtraFiles = c.files
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	if err := cmd.Start(); err != nil {
		return err
	}
	c.close()
	broker := newVMConsoleBroker(console, os.Stdout, make(chan vmGuestStopKind, 1))
	go broker.accept(listener)
	go broker.copyOutput()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	kill := func() { _ = cmd.Process.Kill(); <-done }
	if err := resumeQEMU(ctx, m, done, kill); err != nil {
		return err
	}
	if err := notifyQEMUReady(); err != nil {
		kill()
		return err
	}
	return superviseQEMU(ctx, m, done, kill)
}

// Only the supervisor can mark the unit ready. resumeQEMU has verified both
// KVM and running state via QMP. Standalone test launches have no socket.
func notifyQEMUReady() error {
	path := os.Getenv("NOTIFY_SOCKET")
	if path == "" {
		return nil
	}
	conn, err := net.DialTimeout("unixgram", path, time.Second)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	if err := conn.SetWriteDeadline(time.Now().Add(time.Second)); err != nil {
		return err
	}
	_, err = conn.Write([]byte("READY=1"))
	return err
}
