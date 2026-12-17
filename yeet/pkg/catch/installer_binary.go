// Copyright (c) 2026 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package catch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/yeetrun/yeet/pkg/db"
	"github.com/yeetrun/yeet/pkg/fileutil"
	"github.com/yeetrun/yeet/pkg/ftdetect"
	"github.com/yeetrun/yeet/pkg/iso"
	"github.com/yeetrun/yeet/pkg/svc"
)

func validateBinaryReplacement(name string, view db.ServiceView, expectedModes string) error {
	if !view.Valid() || name == CatchService || name == SystemService || view.ServiceType() != db.ServiceTypeSystemd || view.Generation() <= 0 || view.IdentityInstallPending() {
		return errors.New("binary replacement requires an existing native workload")
	}
	if expectedModes != "" {
		if err := checkBinaryNetworkMode(view, expectedModes); err != nil {
			return err
		}
	}
	return validateBinaryGeneration(view.AsStruct())
}

func checkBinaryNetworkMode(view db.ServiceView, expectedModes string) error {
	modes := normalizedServiceNetworkModes(desiredServiceNetworkConfig(view).Modes)
	if len(modes) == 0 {
		modes = []string{"host"}
	}
	if expectedModes != strings.Join(modes, ",") {
		return errors.New("network changes for existing services require yeet service set")
	}
	return nil
}

func validateBinaryGeneration(record *db.Service) error {
	if err := validateServiceSandboxMutationGeneration(record.Name, record); err != nil {
		return err
	}
	if a := record.ISO; a != nil && (a.Kind != string(iso.PayloadNative) || (a.State != string(iso.StateReady) && a.State != string(iso.StateStopped))) {
		return errors.New("binary replacement requires a stable native iso allocation")
	}
	if err := validateInstallNetworkRequest(record); err != nil {
		return err
	}
	return validateBinaryIdentityAndArtifacts(record)
}

func validateBinaryIdentityAndArtifacts(record *db.Service) error {
	if record.Identity != nil {
		if err := validateServiceIdentityDrift(*record.Identity); err != nil {
			return err
		}
	}
	for _, key := range []db.ArtifactName{db.ArtifactBinary, db.ArtifactSystemdUnit} {
		if a := record.Artifacts[key]; a == nil || a.Refs[db.Gen(record.Generation)] == "" {
			return fmt.Errorf("no exact active %s artifact", key)
		}
	}
	return nil
}

// replaceNativeBinary runs under the ordinary per-service installer lock. Do
// not pass through staging, network reconciliation, or a full artifact install.
func (i *FileInstaller) replaceNativeBinary() error {
	kind, err := detectInstallPayloadType(i.tempFilePath())
	if err != nil {
		return err
	}
	if kind != ftdetect.Binary {
		return errors.New("binary replacement requires a native binary for this host")
	}
	return i.installVerifiedNativeBinary()
}

func (i *FileInstaller) installVerifiedNativeBinary() (retErr error) {
	previous := i.existingService.AsStruct()
	si, err := i.s.NewInstaller(i.cfg.InstallerCfg)
	if err != nil {
		return err
	}
	active, err := newSystemdInstallService(si, previous)
	if err != nil {
		return err
	}
	path := filepath.Join(i.serviceBinDir(), previous.Name+"-"+i.version())
	proof, err := stageBinaryUnit(previous, active, path)
	if err != nil {
		return err
	}
	keepArtifacts := false
	defer func() {
		if !keepArtifacts {
			retErr = errors.Join(retErr, removeServiceSandboxMutationUnit(proof))
		}
	}()
	if err := i.publishBinary(path); err != nil {
		return err
	}
	defer func() {
		if !keepArtifacts {
			retErr = errors.Join(retErr, os.Remove(path))
		}
	}()
	target, err := stageActiveServiceGeneration(previous)
	if err != nil {
		return err
	}
	target.Artifacts[db.ArtifactBinary].Refs["staged"] = path
	target.Artifacts[db.ArtifactSystemdUnit].Refs["staged"] = proof.Path
	commitGeneratedServiceRefs(nil, target, target.Name, generatedServiceCommitForGen(0, target.LatestGeneration))
	keepArtifacts, retErr = i.activateBinaryGeneration(si, active, previous, target)
	return retErr
}

// The caller must retain the new files once the database is published or if
// restoration failed and the installed unit might still reference them.
func (i *FileInstaller) activateBinaryGeneration(si *Installer, active *svc.SystemdService, previous, target *db.Service) (bool, error) {
	keepArtifacts := false
	if err := i.s.verifyBinaryReplacement(target); err != nil {
		return false, err
	}
	next, err := newSystemdInstallService(si, target)
	if err != nil {
		return false, err
	}
	err = i.s.withServiceSnapshot(context.Background(), snapshotOperation{
		Service: previous, Event: snapshotEventRun, Writer: si.snapshotWriter(),
		Operation: func() error {
			var publishedErr *db.PostPublicationError
			err := active.ActivateBinaryUnit(next, func() error {
				err := i.s.commitServiceIfUnchanged(previous.Name, previous, target)
				if errors.As(err, &publishedErr) && publishedErr.MutationCommitted {
					return nil // The new generation already owns both files.
				}
				return err
			})
			if err != nil {
				keepArtifacts = errors.Is(err, svc.ErrBinaryUnitRestore)
				return err
			}
			keepArtifacts = true
			if publishedErr != nil {
				return publishedErr
			}
			si.publishInstallEvent(target, EventTypeServiceConfigChanged)
			i.printf("Updated binary for %s from generation %d to %d\n", target.Name, previous.Generation, target.Generation)
			return nil
		},
	})
	return keepArtifacts, err
}

// Reuse activation validation and probes without provisioning dependencies
// or changing the host's sandbox settings.
func (s *Server) verifyBinaryReplacement(record *db.Service) error {
	ctx := context.Background()
	target, err := s.loadSandboxGenerationActivationTarget(record, record.Generation)
	if err != nil {
		return err
	}
	if target.policy.State == "legacy" {
		return preflightLegacySandboxGenerationActivation(ctx, record, record.Generation, target)
	}
	policy, plan, err := validateSandboxMutationTarget(record.Name, target.request, target.policy.State == "on")
	if err != nil {
		return err
	}
	return verifySandboxActivationTarget(ctx, record, record.Generation, target, policy, plan)
}

// Link without replacing an existing generation, even on a version collision.
func (i *FileInstaller) publishBinary(path string) error {
	temp := i.tempFilePath()
	file, err := os.Open(temp)
	if err != nil {
		return err
	}
	if err := errors.Join(file.Chmod(0o755), file.Sync(), file.Close()); err != nil {
		return err
	}
	if err := os.Link(temp, path); err != nil {
		return err
	}
	if err := os.Remove(temp); err != nil {
		return errors.Join(err, os.Remove(path))
	}
	if err := fileutil.SyncDir(i.serviceBinDir()); err != nil {
		return errors.Join(err, os.Remove(path))
	}
	return nil
}

func stageBinaryUnit(previous *db.Service, active *svc.SystemdService, path string) (serviceIdentityPathProof, error) {
	unit, _ := previous.Artifacts.Gen(db.ArtifactSystemdUnit, previous.Generation)
	old, _ := previous.Artifacts.Gen(db.ArtifactBinary, previous.Generation)
	if filepath.Dir(unit) != filepath.Dir(path) || filepath.Dir(old) != filepath.Dir(path) {
		return serviceIdentityPathProof{}, errors.New("active binary and unit must be managed artifacts")
	}
	raw, err := active.RenderedPrimaryUnit()
	if err != nil {
		return serviceIdentityPathProof{}, err
	}
	policy, err := serviceSandboxPolicyForExactGeneration(previous, previous.Generation)
	if err != nil {
		return serviceIdentityPathProof{}, err
	}
	content, err := replaceUnitExecutable(raw, old, path, policy.State == "on")
	if err != nil {
		return serviceIdentityPathProof{}, err
	}
	return stageServiceSandboxMutationUnit(previous, unit, content)
}

// Change only the executable and its managed read-only bubblewrap bind. In
// particular, an argument equal to the old executable is still an argument.
func replaceUnitExecutable(raw, old, path string, sandboxed bool) (string, error) {
	lines := strings.Split(raw, "\n")
	index, argv, err := nativeSandboxExecStart(lines)
	if err != nil {
		return "", err
	}
	payload := argv
	if sandboxed {
		payload, err = nativeSandboxPayloadAfterSeparator(argv)
		if err != nil {
			return "", err
		}
		if err := replaceBinaryBind(argv[:len(argv)-len(payload)-1], old, path); err != nil {
			return "", err
		}
	}
	if len(payload) == 0 || payload[0] != old {
		return "", errors.New("active ExecStart does not match the active binary")
	}
	payload[0] = path
	command, err := svc.RenderSystemdExecStart(argv)
	if err != nil {
		return "", err
	}
	lines[index] = "ExecStart=" + command
	for n, line := range lines {
		if strings.TrimSpace(line) == "ConditionFileIsExecutable="+old {
			lines[n] = "ConditionFileIsExecutable=" + path
		}
	}
	return strings.Join(lines, "\n"), nil
}

func replaceBinaryBind(args []string, old, path string) error {
	found := false
	for n, arg := range args {
		if arg != old {
			continue
		}
		if n > 0 && args[n-1] == "--ro-bind" && n+1 < len(args) && args[n+1] == old && !found {
			args[n], args[n+1] = path, path
			found = true
			continue
		}
		return errors.New("ambiguous sandbox executable bind")
	}
	if !found {
		return errors.New("missing read-only sandbox executable bind")
	}
	return nil
}
