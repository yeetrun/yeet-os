// Copyright (c) 2025 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package catch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/yeetrun/yeet/pkg/catchrpc"
	"github.com/yeetrun/yeet/pkg/db"
	"github.com/yeetrun/yeet/pkg/serviceid"
)

// Dashboard controls require manage and SSH access and operate only on
// existing VMs. Provisioning belongs to the normal Yeet run path.
type machineRequest struct {
	Action, Name, Image string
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
	if len(vmProvisionCapabilities().Engines) == 0 {
		return nil, errors.New("VM hosting requires Yeet OS with KVM and TUN")
	}
	if err := serviceid.Validate(in.Name); err != nil {
		return nil, err
	}
	if in.Name == SystemService || in.Name == CatchService {
		return nil, errors.New("reserved service name")
	}
	if in.Action == "installers" {
		return s.vmInstallers(in.Name)
	}
	var output bytes.Buffer
	e := &ttyExecer{s: s, ctx: ctx, sn: in.Name, user: s.cfg.InstallUser, progress: catchrpc.ProgressQuiet, rawRW: &output, rw: &output}
	err := e.withLockedServiceMutation(func() error {
		return in.operate(e)
	})
	return map[string]string{"name": in.Name}, err
}

func (s *Server) vmInstallers(name string) ([]string, error) {
	row, err := s.serviceView(name)
	if err != nil {
		return nil, err
	}
	if row.ServiceType() != db.ServiceTypeVM || !row.VM().Valid() || !row.VM().QEMU().Valid() || !row.VM().QEMU().Display() {
		return nil, errors.New("select a QEMU VM with a display")
	}
	images, err := listFullImages(s.cfg.RootDir)
	if err != nil {
		return nil, err
	}
	names := []string{}
	for _, image := range images {
		if image.Installer != nil && image.Firmware == row.VM().QEMU().Firmware() {
			names = append(names, image.Name)
		}
	}
	return names, nil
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
