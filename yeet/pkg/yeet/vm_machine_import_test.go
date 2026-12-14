// Copyright (c) 2025 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package yeet

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yeetrun/yeet/pkg/cli"
	"github.com/yeetrun/yeet/pkg/vm"
)

func TestMachineUploadFramesAndNegotiation(t *testing.T) {
	host, exec := fullGuestHost, execRemoteFn
	defer func() { fullGuestHost, execRemoteFn = host, exec }()
	c := vm.Capabilities{Engines: []vm.Engine{vm.QEMU}, Machines: []string{"pc-q35-10.2"}, LAN: true}
	fullGuestHost = func(context.Context) (vm.Capabilities, error) { return c, nil }
	var payload []byte
	execRemoteFn = func(_ context.Context, svc string, args []string, stdin io.Reader, tty bool) error {
		if svc != systemServiceName || tty {
			t.Fatal("unexpected VM upload destination")
		}
		b, err := io.ReadAll(stdin)
		payload = b
		return err
	}
	dir := t.TempDir()
	write := func(name, content string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	media := write("seed.iso", "boot")
	write("system.raw", strings.Repeat("x", 512))
	spec := write("machine.json", `{"schema":1,"uuid":"9139a566-c66d-4689-aba9-b21148786ff1","machine":"pc-q35-10.2","firmware":"bios","mac":"52:54:00:00:00:01","disks":[{"file":"system.raw","format":"raw"}],"seed":{"file":"seed.iso","format":"iso"}}`)
	if err := handleVMImagesImportParsed(t.Context(), cli.VMImagesFlags{DiskFormat: "machine"}, []string{"import", "lab/test", spec}); err != nil {
		t.Fatal(err)
	}
	head, data, _ := bytes.Cut(payload, []byte("\n"))
	m, err := vm.DecodeImport(head, true)
	if err != nil || m.Disks[0].Bytes != 512 || string(data) != strings.Repeat("x", 512)+"boot" {
		t.Fatalf("upload %s %v", head, err)
	}
	if _, err := uploadFullImage(t.Context(), cli.VMImagesFlags{SHA256: "broken"}, "lab/test", media); err == nil {
		t.Fatal("bad digest")
	}
	payload = nil
	ref, args, err := prepareGuestRequest(t.Context(), "vm://installer", []string{"--net=lan", "--iso=" + media})
	if err != nil || !strings.HasPrefix(ref, "vm://media/") || strings.Contains(strings.Join(args, ","), media) || string(payload) != "boot" {
		t.Fatalf("installer %q %v %v", ref, args, err)
	}
	c.Engines = []vm.Engine{vm.Firecracker}
	payload = nil
	if _, _, err := prepareGuestRequest(t.Context(), "vm://installer", []string{"--net=lan", "--iso=" + media}); err == nil || payload != nil {
		t.Fatal("unsupported host received installer")
	}
}
