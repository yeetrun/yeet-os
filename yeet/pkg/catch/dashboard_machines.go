// Copyright (c) 2025 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package catch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"strings"
	"time"

	"github.com/yeetrun/yeet/pkg/catchrpc"
	"github.com/yeetrun/yeet/pkg/cli"
	"github.com/yeetrun/yeet/pkg/db"
	"github.com/yeetrun/yeet/pkg/serviceid"
	"github.com/yeetrun/yeet/pkg/vm"
)

// The dashboard accepts only typed machine settings. No paths, command
// lines, remote URLs, or caller-controlled host accounts cross this boundary.
type machineRequest struct {
	Action, Name, Image, Network, Memory, Disk, PublicKey string
	CPUs                                                  int
	Options                                               vm.Options
}

type machineChoice struct {
	Name               string
	Installer, Managed bool
	DiskBytes          int64
}

func (s *Server) dashboardMachines(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s.cfg.Standalone || s.dashboardReadOnly() || len(r.Header.Values("Origin")) != 1 || r.Header.Get("Origin") != "https://"+r.Host || !validDashboardRequest(r) {
		http.Error(w, "VM operations unavailable", http.StatusForbidden)
		return
	}
	if _, err := s.terminalNode(r); err != nil {
		http.Error(w, "VM management requires manage and SSH access", http.StatusForbidden)
		return
	}
	var request machineRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&request) != nil || decoder.Decode(&struct{}{}) != io.EOF {
		http.Error(w, "invalid VM request", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Minute)
	defer cancel()
	result, err := s.applyMachineRequest(ctx, request)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(result)
}

func (s *Server) applyMachineRequest(ctx context.Context, in machineRequest) (any, error) {
	caps := vmProvisionCapabilities()
	if len(caps.Engines) == 0 {
		return nil, errors.New("VM hosting requires Yeet OS with KVM and TUN")
	}
	if in.Action == "options" {
		return s.machineChoices(caps)
	}
	if err := serviceid.Validate(in.Name); err != nil {
		return nil, err
	}
	if in.Name == SystemService || in.Name == CatchService {
		return nil, errors.New("reserved service name")
	}
	var output bytes.Buffer
	e := &ttyExecer{s: s, ctx: ctx, sn: in.Name, user: s.cfg.InstallUser, progress: catchrpc.ProgressQuiet, rawRW: &output, rw: &output}
	var result any = map[string]string{"name": in.Name}
	err := e.withLockedServiceMutation(func() error {
		if in.Action == "plan" || in.Action == "create" {
			return in.provision(e, &result)
		}
		return in.operate(e)
	})
	return result, err
}

func (in machineRequest) creationFlags(e *ttyExecer) (cli.RunFlags, error) {
	var f cli.RunFlags
	if in.Image != "ubuntu/26.04" && in.Image != "nixos/26.11" {
		if _, err := loadFullImage(e.s.cfg.RootDir, in.Image); err != nil {
			return f, errors.New("select a managed image or an imported disk or installer")
		}
	}
	if in.Network != "svc" && in.Network != "lan" {
		return f, errors.New("select service or LAN networking")
	}
	if in.CPUs < 1 || in.Memory == "" || in.Disk == "" {
		return f, errors.New("specify vCPUs, memory and disk size")
	}
	f = cli.RunFlags{VM: in.Options, CPUs: in.CPUs, Memory: in.Memory, Disk: in.Disk, Net: in.Network, Restart: true}
	return f, validateVMProvisionFlags(f)
}

func (s *Server) machineChoices(caps vm.Capabilities) (any, error) {
	images, err := listFullImages(s.cfg.RootDir)
	if err != nil {
		return nil, err
	}
	choices := []machineChoice{{Name: "ubuntu/26.04", Managed: true}, {Name: "nixos/26.11", Managed: true}}
	for _, image := range images {
		item := machineChoice{Name: image.Name, Installer: image.Installer != nil}
		if image.Disk != nil {
			item.DiskBytes = image.Disk.Bytes
		}
		choices = append(choices, item)
	}
	return map[string]any{"images": choices, "host": caps}, nil
}

func (in machineRequest) operate(e *ttyExecer) error {
	if err := in.validateOperation(e); err != nil {
		return err
	}
	switch in.Action {
	case "start":
		return e.startCmdFunc()
	case "stop":
		return e.stopCmdFunc()
	case "eject":
		return e.changeVMMedia("")
	case "attach":
		if _, err := fullImageDir(e.s.cfg.RootDir, in.Image); err != nil {
			return err
		}
		return e.changeVMMedia(in.Image)
	default:
		return errors.New("unknown VM action")
	}
}

func (in machineRequest) authorizeKey(e *ttyExecer) error {
	key := strings.TrimSpace(in.PublicKey)
	parts := strings.Fields(key)
	if strings.ContainsAny(key, "\r\n") || len(parts) < 2 || !isVMSSHKeyType(parts[0]) {
		return errors.New("provide one SSH public key without options")
	}
	e.vmSSHAuthorizedKey = strings.Join(parts[:2], " ")
	check := exec.CommandContext(e.ctx, "ssh-keygen", "-l", "-f", "-")
	check.Stdin = strings.NewReader(e.vmSSHAuthorizedKey + "\n")
	if err := check.Run(); err != nil {
		return errors.New("invalid SSH public key")
	}
	return nil
}

func (in machineRequest) provision(e *ttyExecer, result *any) error {
	flags, err := in.creationFlags(e)
	if err != nil {
		return err
	}
	if err := e.requireNewMachine(); err != nil {
		return err
	}
	payload := "vm://" + in.Image
	plan, source, err := e.planGuest(flags, payload)
	if err != nil {
		return err
	}
	flags.VM = plan
	if plan.Engine == vm.QEMU {
		flags.Balloon = "off"
	}
	shape, err := e.vmProvisionShape(resolvedServiceRoot{Root: e.s.cfg.ServicesRoot}, flags)
	if err != nil {
		return err
	}
	if source.diskTooLarge(shape) {
		return fmt.Errorf("disk must be at least %s", formatBytesInt(source.Disk.Bytes))
	}
	if in.Action == "plan" {
		*result = map[string]any{"hardware": plan, "shape": vmProvisionShapeLine(shape), "network": in.Network}
		return nil
	}
	if source == nil {
		if err := in.authorizeKey(e); err != nil {
			return err
		}
	}
	return e.runCmdFunc(flags, []string{payload})
}

func (e *ttyExecer) requireNewMachine() error {
	if exists, err := e.serviceExists(); err != nil {
		return err
	} else if exists {
		return fmt.Errorf("service %s already exists", e.sn)
	}
	return nil
}

func (source *fullImage) diskTooLarge(shape vmShape) bool {
	return source != nil && source.Disk != nil && source.Disk.Bytes > shape.DiskBytes
}

func (in machineRequest) validateOperation(e *ttyExecer) error {
	row, err := e.s.serviceView(e.sn)
	if err != nil {
		return err
	}
	if row.ServiceType() != db.ServiceTypeVM || !row.VM().Valid() {
		return errors.New("select a VM")
	}
	if in.Action == "stop" && !row.VM().QEMU().Valid() {
		return errors.New("use yeet stop to shut down a Firecracker guest over SSH")
	}
	return nil
}
