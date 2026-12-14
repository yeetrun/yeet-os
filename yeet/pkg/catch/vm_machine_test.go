// Copyright (c) 2025 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package catch

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/yeetrun/yeet/pkg/cli"
	"github.com/yeetrun/yeet/pkg/db"
	status "github.com/yeetrun/yeet/pkg/svc"
	"github.com/yeetrun/yeet/pkg/vm"
)

const testQ35 = "pc-q35-10.2"

func fixtureHost(t *testing.T) vmHostRuntime {
	t.Helper()
	old, dir, caps := verifiedMachineRuntime, qemuRunRoot, vmProvisionCapabilities
	t.Cleanup(func() { verifiedMachineRuntime, qemuRunRoot, vmProvisionCapabilities = old, dir, caps })
	qemuRunRoot = t.TempDir()
	var h vmHostRuntime
	h.QEMU.Machines = []string{testQ35}
	h.QEMU.Variables = filepath.Join(qemuRunRoot, "template")
	if err := os.WriteFile(h.QEMU.Variables, []byte("vars"), 0600); err != nil {
		t.Fatal(err)
	}
	h.Digests = map[string]string{h.QEMU.Variables: vmRuntimeSHA256Bytes([]byte("vars"))}
	verifiedMachineRuntime = func() (vmHostRuntime, error) { return h, nil }
	vmProvisionCapabilities = func() vm.Capabilities {
		return vm.Capabilities{Engines: []vm.Engine{vm.Firecracker, vm.QEMU}, Machines: h.QEMU.Machines, LAN: true}
	}
	return h
}

func TestMachineImportToPrivateDisks(t *testing.T) {
	s := newTestServer(t)
	e, root, _, _ := newVMProvisionTestExecer(t, s, "worker")
	h := fixtureHost(t)
	vmProvisionHostProfileFunc = func(_ *ttyExecer, root resolvedServiceRoot, _ int64) (vmHostProfile, error) {
		if root.Root != s.cfg.ServicesRoot {
			t.Fatal("plan must check the parent without creating a guest")
		}
		return vmHostProfile{Arch: "x86_64", HasKVM: true, LogicalCPUs: 8, MemoryBytes: 16 << 30, StorageBytes: 128 << 30}, nil
	}
	ctx := t.Context()
	m := vm.Import{Schema: 1, Machine: testQ35, UUID: uuid.NewString(), MAC: "52:54:00:00:00:01", Firmware: "bios", Disks: []vm.ImportFile{{File: "root", Format: "raw"}, {File: "scratch", Format: "raw", Serial: "scratch"}}, Seed: &vm.ImportFile{File: "seed", Format: "iso"}}
	var body []byte
	for i, p := range m.Files() {
		data := bytes.Repeat([]byte{byte(i + 1)}, 512)
		p.Bytes = int64(len(data))
		p.SHA256 = vmRuntimeSHA256Bytes(data)
		body = append(body, data...)
	}
	head, _ := json.Marshal(m)
	wire := append(append(head, '\n'), body...)
	upload := func(b []byte) error { return importMachine(ctx, s.cfg.RootDir, "lab/runner", bytes.NewReader(b)) }
	if upload(wire[:len(wire)-1]) == nil {
		t.Fatal("accepted truncated seed")
	}
	if upload(append(wire, 0)) == nil {
		t.Fatal("accepted trailing bytes")
	}
	if err := upload(wire); err != nil {
		t.Fatal(err)
	}
	req := machineRequest{Action: "plan", Name: "worker", Image: "lab/runner", CPUs: 2, Disk: "8g", Memory: "2g", Network: "lan"}
	if _, err := s.applyMachineRequest(ctx, req); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatal("plan touched service")
	}
	flags, err := req.creationFlags(e)
	if err != nil {
		t.Fatal(err)
	}
	flags.VM, _, err = e.planGuest(flags, "vm://lab/runner")
	if err != nil {
		t.Fatal(err)
	}
	flags.Balloon = "off"
	image, err := loadFullImage(s.cfg.RootDir, "lab/runner")
	if err != nil {
		t.Fatal(err)
	}
	if err := ensureDirsForRoot(root, ""); err != nil {
		t.Fatal(err)
	}
	plan, err := e.fullPlan(flags, resolvedServiceRoot{Root: root}, vmShape{CPUs: 2, MemoryBytes: 2 << 30, DiskBytes: 1 << 20}, &image, vmNetworkPlan{}, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := prepareFullDisks(ctx, plan); err != nil {
		t.Fatal(err)
	}
	q := plan.QEMU
	if plan.UUID != m.UUID || q.Firmware != "bios" || q.DataDisks[0].Serial != "scratch" {
		t.Fatal("wrong machine identity")
	}
	for i, path := range []string{plan.RootDisk.Path, q.DataDisks[0].Path, q.Seed.Path} {
		b, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(b[:512], body[512*i:512*(i+1)]) {
			t.Fatalf("wrong member %s", path)
		}
	}
	q.UID = qemuUIDBase
	machine := &db.VMConfig{Engine: vm.QEMU, UUID: m.UUID, Disk: plan.RootDisk, QEMU: q, MemoryBytes: 2 << 30, CPUs: 2, SetupState: "ready", Sockets: db.VMSocketConfig{APISocketPath: qemuMonitor(m.UUID)}}
	var assigned db.VMConfig
	occupied := &db.Data{Services: map[string]*db.Service{"prior": {VM: machine}}}
	if err := plan.assignQEMU(occupied, &assigned); err != nil || assigned.QEMU.UID != qemuUIDBase+1 || assigned.Image.Digest != image.Disk.SHA256 || assigned.Sockets.VsockGuestCID != 0 {
		t.Fatalf("failed to allocate isolated machine: %+v %v", assigned, err)
	}
	var cmd qemuCommand
	defer cmd.close()
	serial, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.hardware(h, machine, serial); err != nil {
		t.Fatal(err)
	}
	args := strings.Join(cmd.args, " ")
	if !strings.Contains(args, "vmx=off,svm=off") || strings.Contains(args, root) || !strings.Contains(args, "serial=scratch") {
		t.Fatal(args)
	}
	fence := errors.New("stale service")
	if err := runQEMU(ctx, h, machine, func() error { return fence }); !errors.Is(err, fence) {
		t.Fatal(err)
	}
	lock, err := lockQEMUMachine(m.UUID)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if _, err := lockQEMUMachine(m.UUID); err == nil {
		t.Fatal("two writers acquired same identity")
	}
	data := &db.Data{Services: map[string]*db.Service{"worker": {VM: machine}, "copy": {VM: machine.Clone()}}}
	if err := checkVMCommitments(data); err == nil {
		t.Fatal("accepted duplicate UUID")
	}
	data.Services["copy"].VM.UUID = uuid.NewString()
	if err := checkVMCommitments(data); err == nil {
		t.Fatal("accepted duplicate UID")
	}
	if ok, err := s.removeFullImage("lab/runner"); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if _, err := os.Stat(plan.RootDisk.Path); err != nil {
		t.Fatal("removing image removed private disk")
	}
}

func TestMachineInstallerMediaAndPolicy(t *testing.T) {
	s := newTestServer(t)
	e, root, _, _ := newVMProvisionTestExecer(t, s, "desk")
	h := fixtureHost(t)
	vmProvisionHostProfileFunc = func(_ *ttyExecer, root resolvedServiceRoot, _ int64) (vmHostProfile, error) {
		if root.Root != s.cfg.ServicesRoot {
			t.Fatal("plan must check the parent without creating a guest")
		}
		return vmHostProfile{Arch: "x86_64", HasKVM: true, LogicalCPUs: 8, MemoryBytes: 16 << 30, StorageBytes: 128 << 30}, nil
	}
	ctx := t.Context()
	b := []byte("installer")
	flags := cli.VMImagesFlags{DiskFormat: "iso", Size: int64(len(b)), SHA256: vmRuntimeSHA256Bytes(b)}
	if err := writeFullImage(ctx, s.cfg.RootDir, "lab/iso", flags, bytes.NewReader(b)); err != nil {
		t.Fatal(err)
	}
	if err := ensureDirsForRoot(root, ""); err != nil {
		t.Fatal(err)
	}
	svc := &db.Service{Name: "desk", ServiceRoot: root, ServiceType: db.ServiceTypeVM, VM: &db.VMConfig{Engine: vm.QEMU, UUID: uuid.NewString(), QEMU: &db.VMQEMUConfig{Display: true, Firmware: "uefi"}}}
	if err := configureMachineSnapshots(svc, nil); err != nil {
		t.Fatal(err)
	}
	_, err := s.cfg.DB.MutateData(func(d *db.Data) error {
		if d.Services == nil {
			d.Services = map[string]*db.Service{}
		}
		d.Services[svc.Name] = svc
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	images, err := listFullImages(s.cfg.RootDir)
	if err != nil || len(images) != 1 || images[0].Name != "lab/iso" {
		t.Fatalf("installer inventory %v: %v", images, err)
	}
	withVMRecoveryStatus(t, status.StatusRunning)
	attach := machineRequest{Action: "attach", Image: "lab/iso"}
	if err := attach.operate(e); err == nil || !strings.Contains(err.Error(), "stop desk") {
		t.Fatalf("attach running: %v", err)
	}
	if err := e.requestQEMUStop(ctx); err == nil || !strings.Contains(err.Error(), "--force") {
		t.Fatalf("unreachable monitor: %v", err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if e.waitForPowerOff(cancelled) == nil {
		t.Fatal("reported poweroff without exit")
	}
	withVMRecoveryStatus(t, status.StatusStopped)
	if err := attach.operate(e); err != nil {
		t.Fatal(err)
	}
	row, err := s.serviceView("desk")
	if err != nil {
		t.Fatal(err)
	}
	updated := row.AsStruct()
	q := updated.VM.QEMU
	iso := q.Installer.Path
	if ok, err := s.removeFullImage("lab/iso"); !ok || err == nil {
		t.Fatal("removed mounted ISO")
	}
	if err := os.WriteFile(iso+".booted", []byte(svc.VM.UUID), 0600); err != nil {
		t.Fatal(err)
	}
	var c qemuCommand
	defer c.close()
	q.Variables = h.QEMU.Variables
	if err := c.firmware(h, q); err != nil {
		t.Fatal(err)
	}
	if err := c.attachMedia(q); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.Join(c.args, " "), "once=d") {
		t.Fatal("armed already-booted installer")
	}
	if err := (machineRequest{Action: "eject"}).operate(e); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(iso); !os.IsNotExist(err) {
		t.Fatal("eject left live media")
	}
	if _, err := loadFullImage(s.cfg.RootDir, "lab/iso"); err != nil {
		t.Fatal("eject removed import")
	}
}
func TestQCOWAndMachineCatalogIntegrity(t *testing.T) {
	head := make([]byte, 104)
	copy(head, "QFI\xfb")
	binary.BigEndian.PutUint32(head[4:], 3)
	binary.BigEndian.PutUint64(head[24:], 4096)
	if _, err := validateQCOW2Header(bytes.NewReader(head)); err != nil {
		t.Fatal(err)
	}
	for _, n := range []int{0, 8, 16, 32, 60, 64, 72} {
		b := bytes.Clone(head)
		b[n]++
		if _, err := validateQCOW2Header(bytes.NewReader(b)); err == nil {
			t.Errorf("accepted invalid header offset %d", n)
		}
	}
	manifest := fullManifest{ID: "qemu-ubuntu-26.04-amd64-v1", Schema: 1, Engine: "qemu", Architecture: "amd64", Firmware: "uefi", Metadata: "nocloud", Format: "qcow2", SHA256: strings.Repeat("d", 64), Bytes: 512, VirtualBytes: 4096}
	raw, _ := json.Marshal(manifest)
	ref := guestVariant{ID: manifest.ID, ManifestSHA256: vmRuntimeSHA256Bytes(raw)}
	if _, err := checkFullManifest(ref, raw); err != nil {
		t.Fatal(err)
	}
	if _, err := checkFullManifest(ref, append(raw, ' ')); err == nil {
		t.Fatal("accepted corrupt manifest")
	}
	manifest.Engine = "firecracker"
	raw, _ = json.Marshal(manifest)
	ref.ManifestSHA256 = vmRuntimeSHA256Bytes(raw)
	if _, err := checkFullManifest(ref, raw); err == nil {
		t.Fatal("accepted wrong engine")
	}
	req := func(url string) *http.Request { return httptest.NewRequest("GET", url, nil) }
	for _, url := range []string{"https://other.example/disk", "http://github.com/x", "https://github.com:8080/x"} {
		if validateTrustedVMRuntimeRedirect(req(url), []*http.Request{req(vmImageReleases)}) == nil {
			t.Fatal(url)
		}
	}
	if err := validateTrustedVMRuntimeRedirect(req("https://release-assets.githubusercontent.com/disk"), []*http.Request{req(vmImageReleases)}); err != nil {
		t.Fatal(err)
	}
}
func TestQMPHandshakeEventsAndRequestIDs(t *testing.T) {
	for _, bad := range []bool{true, false} {
		client, server := net.Pipe()
		s := qmpSession{Conn: client, scanner: bufio.NewScanner(client)}
		go func() {
			defer server.Close()
			fmt.Fprintln(server, `{"QMP":{}}`)
			decoder := json.NewDecoder(server)
			for i, value := range []string{"{}", `{"enabled":true}`, "{}", `{"running":true}`} {
				var command struct {
					ID      int
					Execute string
				}
				if decoder.Decode(&command) != nil {
					return
				}
				if command.Execute != []string{"qmp_capabilities", "query-kvm", "cont", "query-status"}[i] {
					return
				}
				if bad && i == 1 {
					command.ID++
				}
				fmt.Fprintln(server, `{"event":"RESET"}`)
				fmt.Fprintf(server, "{\"id\":%d,\"return\":%s}\n", command.ID, value)
			}
		}()
		if err := s.handshake(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := s.resume(); (err != nil) != bad {
			t.Fatalf("bad=%t: %v", bad, err)
		}
		client.Close()
	}
}
func TestMachineBootFences(t *testing.T) {
	dir := t.TempDir()
	lock, err := AcquireCatchInstallTransactionLock(t.Context(), dir, uint32(os.Geteuid()))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer cancel()
	if _, err := AcquireCatchInstallTransactionLock(ctx, dir, uint32(os.Geteuid())); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "vm-restore.pending"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := BootVM(t.Context(), dir, dir, "guest"); err == nil || !strings.Contains(err.Error(), "pending") {
		t.Fatal(err)
	}
	if err := CheckVMGeneration(dir, ""); err == nil {
		t.Fatal("accepted recovery in flight")
	}
	if err := ResumeVMRestore(t.Context(), dir, dir); err == nil {
		t.Fatal("invalid restore journal accepted")
	}
	if err := waitQEMU(ctx, "/nonexistent", qemuUIDBase); err == nil {
		t.Fatal("wait did not stop on cancellation")
	}
}
