// Copyright (c) 2026 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package catch

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/yeetrun/yeet/pkg/catchrpc"
	"github.com/yeetrun/yeet/pkg/db"
	"github.com/yeetrun/yeet/pkg/iso"
)

func TestReplaceUnitExecutable(t *testing.T) {
	raw := "[Unit]\nConditionFileIsExecutable=/bin/old\n[Service]\nEnvironmentFile=/env/dummy\nExecStart=" + bubblewrapPath + " --ro-bind /bin/old /bin/old -- /bin/old --arg /bin/old\n"
	got, err := replaceUnitExecutable(raw, "/bin/old", "/bin/new", true)
	if err != nil || got != strings.Replace(raw, "/bin/old", "/bin/new", 4) {
		t.Fatalf("wrong executable or arguments: %q, %v", got, err)
	}
	for _, malformed := range []string{strings.Replace(raw, "--ro-bind", "--bind", 1), raw + "ExecStart=/bin/other\n", strings.Replace(raw, "-- /bin/old", "-- /bin/other", 1)} {
		if _, err := replaceUnitExecutable(malformed, "/bin/old", "/bin/new", true); err == nil {
			t.Fatal("accepted inconsistent active unit")
		}
	}
}

func testBinaryReplacementAfterRollback(t *testing.T, watch func(*testing.T, string) func()) {
	for _, scheduled := range []bool{false, true} {
		name := "daemon"
		if scheduled {
			name = "timer"
		}
		t.Run(name, func(t *testing.T) {
			defer installServiceSandboxMutationTestDeps(t)()
			verifyGeneratedSystemdUnitForSandboxMutation = func(context.Context, string) error { return nil }
			validateServiceSandboxPolicyForMutation = sandboxMutationTestValidate
			probeServiceSandboxForMutation = func(context.Context, serviceSandboxPlan, uint32, uint32) error { return nil }
			ensureBubblewrapForServiceSandboxMutation = func(context.Context) error { t.Fatal("unexpected host dependency mutation"); return nil }
			log := installFakeSystemctl(t)
			systemDir := useTestSystemdSystemDir(t)
			if err := os.MkdirAll(systemDir, 0755); err != nil {
				t.Fatal(err)
			}
			server, record := newServiceSandboxMutationFixture(t, serviceSandboxPolicy{State: "off"})
			root := server.serviceRootFromView(record.View())
			binDir := serviceBinDirForRoot(root)
			cred := filepath.Join(root, "dummy.env")
			write := func(path, content string) {
				t.Helper()
				if err := os.WriteFile(path, []byte(content), 0644); err != nil {
					t.Fatal(err)
				}
			}
			write(cred, "TEST_TOKEN=dummy-only\n")
			checkCredential := watch(t, cred)
			record.Network = &db.ServiceNetworkConfig{Modes: []string{"svc", "ts"}, TSTags: []string{"tag:demo"}}
			record.Publish = []string{"8080:80"}
			modes := "svc,ts"
			if !scheduled {
				modes = "iso"
				record.Network = &db.ServiceNetworkConfig{Modes: []string{"iso"}}
				record.ISO = &db.ISOAllocation{Kind: string(iso.PayloadNative), State: string(iso.StateReady), DesiredModes: []string{"iso"}, NetNS: "api"}
				record.Publish = nil
			}
			record.Artifacts[db.ArtifactEnvFile] = &db.Artifact{Refs: map[db.ArtifactRef]string{db.Gen(1): cred}}
			record.Artifacts[db.ArtifactTSEnv] = &db.Artifact{Refs: map[db.ArtifactRef]string{db.Gen(1): filepath.Join(root, "unreadable")}}
			record.Artifacts[db.ArtifactTSConfig] = &db.Artifact{Refs: map[db.ArtifactRef]string{"latest": "stale-only", "staged": "stale-only"}}
			if scheduled {
				timer := filepath.Join(binDir, "api-1.timer")
				write(timer, "[Timer]\nOnCalendar=daily\n")
				write(filepath.Join(systemDir, "api.timer"), "[Timer]\nOnCalendar=daily\n")
				record.Artifacts[db.ArtifactSystemdTimerFile] = &db.Artifact{Refs: map[db.ArtifactRef]string{db.Gen(1): timer}}
			}
			old, _ := record.Artifacts.Gen(db.ArtifactBinary, 1)
			unit, _ := record.Artifacts.Gen(db.ArtifactSystemdUnit, 1)
			raw := "[Unit]\nConditionFileIsExecutable=" + old + "\n[Service]\nExecStart=" + old + " TEST_TOKEN\nWorkingDirectory=" + serviceDataDirForRoot(root) + "\nEnvironmentFile=" + cred + "\nNetworkNamespacePath=/run/netns/api\nBindReadOnlyPaths=/etc/resolv.conf:/etc/resolv.conf\nPrivateMounts=yes\n"
			if scheduled {
				policy := serviceSandboxPolicy{State: "on"}
				record.Sandbox.Refs[db.Gen(1)] = serviceSandboxPolicyToDB(policy)
				plan, err := buildValidatedServiceSandboxPlan(serviceSandboxPlanRequest{
					Service: "api", Policy: policy, Payload: old, DataDir: serviceDataDirForRoot(root), ResolverSource: "/etc/resolv.conf", Hostname: "api",
				})
				if err != nil {
					t.Fatal(err)
				}
				raw = strings.Replace(raw, "[Service]\n", "[Service]\nEnvironment=HOME="+serviceDataDirForRoot(root)+" USER=root LOGNAME=root SHELL=/bin/sh\n", 1)
				raw, _, err = renderNativeSandboxUnitWithPlan(raw, nativeSandboxUnitRequest{
					CurrentPolicy: serviceSandboxPolicy{State: "off"}, TargetPolicy: policy, Identity: *record.Identity, Payload: old, DataDir: serviceDataDirForRoot(root), Resolver: "/etc/resolv.conf", Hostname: "api",
				}, &plan)
				if err != nil {
					t.Fatal(err)
				}
			}
			write(unit, raw)
			for _, a := range record.Artifacts {
				for _, ref := range []db.ArtifactRef{db.Gen(2), db.Gen(3), "latest", "staged"} {
					a.Refs[ref] = "stale"
				}
			}
			stale := "on"
			if scheduled {
				stale = "off"
			}
			record.Sandbox.Refs["staged"] = &db.ServiceSandboxPolicy{State: stale}
			record.Generation, record.LatestGeneration = 3, 3
			for range 2 {
				if err := selectPreviousGeneration(record); err != nil {
					t.Fatal(err)
				}
				commitGeneratedServiceRefs(nil, record, record.Name, generatedServiceCommitForGen(record.Generation, record.LatestGeneration))
			}
			if err := server.cfg.DB.Set(&db.Data{Services: map[string]*db.Service{"api": record.Clone()}}); err != nil {
				t.Fatal(err)
			}
			si, err := server.NewInstaller(InstallerCfg{ServiceName: "api"})
			if err != nil {
				t.Fatal(err)
			}
			active, err := newSystemdInstallService(si, record)
			if err != nil {
				t.Fatal(err)
			}
			installed, err := active.RenderedPrimaryUnit()
			if err != nil {
				t.Fatal(err)
			}
			dst := filepath.Join(systemDir, "api.service")
			write(dst, installed)
			printenv, err := exec.LookPath("printenv")
			if err != nil {
				t.Fatal(err)
			}
			binary, err := os.ReadFile(printenv)
			if err != nil {
				t.Fatal(err)
			}
			install := func(body []byte, modes ...string) error {
				e := &ttyExecer{s: server, sn: "api", ctx: t.Context(), rawRW: bytes.NewBuffer(body), rw: &bytes.Buffer{}, bypassPtyInput: true}
				if runtime.GOOS == "darwin" {
					// The host cannot execute Linux payloads. Exercise the real installer
					// after format validation, with a local executable and fake systemctl.
					e.installFunc = func(_ string, in io.Reader, cfg FileInstallerCfg) error {
						inst, err := e.newFileInstaller(cfg)
						if err != nil {
							return err
						}
						defer inst.Abort()
						if _, err := io.Copy(inst, in); err != nil {
							return err
						}
						if err := inst.closeTempFile(); err != nil {
							return err
						}
						if !bytes.Equal(body, binary) {
							return inst.replaceNativeBinary()
						}
						return inst.installVerifiedNativeBinary()
					}
				}
				return e.dispatch(append([]string{catchrpc.ExecReplaceNativeBinary}, modes...))
			}
			if err := install([]byte("#!/bin/sh\nexit 0\n")); err == nil {
				t.Fatal("accepted script")
			}
			if err := install(binary, "lan"); err == nil {
				t.Fatal("accepted network drift")
			}
			if err := install(binary, modes); err != nil {
				t.Fatal(err)
			}
			v, err := server.serviceView("api")
			if err != nil {
				t.Fatal(err)
			}
			got := v.AsStruct()
			if got.Generation != 4 || got.LatestGeneration != 4 {
				t.Fatalf("active=%d latest=%d", got.Generation, got.LatestGeneration)
			}
			for k, a := range record.Artifacts {
				if k == db.ArtifactBinary || k == db.ArtifactSystemdUnit {
					continue
				}
				want, exists := a.Refs[db.Gen(1)]
				for _, ref := range []db.ArtifactRef{db.Gen(4), "latest", "staged"} {
					if path, ok := got.Artifacts[k].Refs[ref]; path != want || ok != exists {
						t.Fatalf("incorrect %s ref %s", k, ref)
					}
				}
				if got.Artifacts[k].Refs[db.Gen(3)] != "stale" {
					t.Fatal("modified history")
				}
			}
			if !reflect.DeepEqual(got.ISO, record.ISO) || !reflect.DeepEqual(got.Network, record.Network) || !reflect.DeepEqual(got.Identity, record.Identity) || !reflect.DeepEqual(got.Publish, record.Publish) || !reflect.DeepEqual(got.Sandbox.Refs[db.Gen(4)], record.Sandbox.Refs[db.Gen(1)]) {
				t.Fatal("changed service settings")
			}
			path, _ := got.Artifacts.Gen(db.ArtifactBinary, 4)
			read := func(path string) string {
				t.Helper()
				b, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				return string(b)
			}
			checkCredential()
			if path == old || read(path) != string(binary) || read(dst) != strings.ReplaceAll(installed, old, path) || read(cred) != "TEST_TOKEN=dummy-only\n" {
				t.Fatal("incorrect installed payload, unit, or credentials")
			}
			if !scheduled && runtime.GOOS == "linux" {
				// Launch the replacement with only the disposable fixture's environment.
				cmd := exec.Command(path, "TEST_TOKEN")
				cmd.Env = []string{strings.TrimSpace(read(cred))}
				if out, err := cmd.Output(); err != nil || string(out) != "dummy-only\n" {
					t.Fatalf("dummy readiness failed: %v", err)
				}
			}
			want := "systemctl daemon-reload\n"
			if !scheduled {
				want = "systemctl is-active api.service\n" + want + "systemctl restart api.service\nsystemctl is-active api.service\n"
			}
			if calls := read(log); calls != want {
				t.Fatalf("systemctl calls = %q", calls)
			}
			if !scheduled {
				// Fail the first restart only. Restoration must use the old unit
				// and leave the last healthy generation in place.
				script := filepath.Join(filepath.Dir(log), "systemctl")
				body := "#!/bin/sh\nif [ \"$1\" = restart ] && [ ! -e \"$0.once\" ]; then : > \"$0.once\"; exit 1; fi\nexit 0\n"
				if err := os.WriteFile(script, []byte(body), 0755); err != nil {
					t.Fatal(err)
				}
				before := read(dst)
				if err := install(binary); err == nil || read(dst) != before {
					t.Fatal("failed restart did not restore previous unit")
				}
				restored, err := server.serviceView("api")
				if err != nil || !reflect.DeepEqual(restored.AsStruct(), got) {
					t.Fatal("activation failure changed generation")
				}
			}
			// Refuse to overwrite drift, even if the database is unchanged.
			write(dst, installed)
			if err := install(binary); err == nil {
				t.Fatal("accepted drifted service unit")
			}
			after, err := server.serviceView("api")
			if err != nil || !reflect.DeepEqual(got, after.AsStruct()) || read(dst) != installed || read(log) != want {
				t.Fatal("failed update mutated the generation or runtime")
			}
		})
	}
}

func TestBinaryReplacementRejectsIncompleteService(t *testing.T) {
	_, record := newServiceSandboxMutationFixture(t, serviceSandboxPolicy{State: "off"})
	for _, change := range []func(*db.Service){
		func(s *db.Service) { s.Generation = 0 },
		func(s *db.Service) { s.ServiceType = db.ServiceTypeDockerCompose },
		func(s *db.Service) { s.ISO = &db.ISOAllocation{Kind: "native", State: "quarantined"} },
		func(s *db.Service) { delete(s.Artifacts[db.ArtifactBinary].Refs, db.Gen(1)) },
		func(s *db.Service) { delete(s.Sandbox.Refs, db.Gen(1)) },
	} {
		s := record.Clone()
		change(s)
		if err := validateBinaryReplacement("api", s.View(), ""); err == nil {
			t.Fatal("accepted incomplete or incompatible service")
		}
	}
}
