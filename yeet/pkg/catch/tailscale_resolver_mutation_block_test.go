// Copyright (c) 2025 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package catch

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yeetrun/yeet/pkg/db"
)

func TestVMRuntimeStartupRecoveryHonorsResolverMutationBlockAtEveryBoundary(t *testing.T) {
	tests := []struct {
		name  string
		setup func(*Server)
	}{
		{name: "blocked before startup", setup: func(server *Server) {
			server.blockTailscaleResolverRecovery(assertionError("blocked before startup"))
		}},
		{name: "blocked after install lock", setup: func(server *Server) {
			server.acquireCatchInstallLock = func(context.Context, string) (io.Closer, error) {
				server.blockTailscaleResolverRecovery(assertionError("blocked after install lock"))
				return resolverTestCloser{}, nil
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := newTestServer(t)
			var recoveries atomic.Int32
			server.acquireCatchInstallLock = func(context.Context, string) (io.Closer, error) {
				return resolverTestCloser{}, nil
			}
			restore := func() error {
				recoveries.Add(1)
				return nil
			}
			tt.setup(server)

			if err := server.withStartupRestore(context.Background(), restore); !errors.Is(err, errTailscaleResolverRecoveryBlocked) {
				t.Fatal("blocked VM runtime startup recovery succeeded")
			}
			if got := recoveries.Load(); got != 0 {
				t.Fatalf("VM runtime recoveries = %d, want zero", got)
			}
		})
	}
}

func TestVMStartupRestoreMutationGuardLinearizesRecoveryBlock(t *testing.T) {
	server := newTestServer(t)
	entered := make(chan struct{})
	release := make(chan struct{})
	var recoveries atomic.Int32
	server.acquireCatchInstallLock = func(context.Context, string) (io.Closer, error) {
		return resolverTestCloser{}, nil
	}
	restore := func() error {
		recoveries.Add(1)
		close(entered)
		<-release
		return nil
	}

	mutationDone := make(chan error, 1)
	go func() {
		mutationDone <- server.withStartupRestore(context.Background(), restore)
	}()
	<-entered

	blockDone := make(chan error, 1)
	go func() {
		blockDone <- server.blockTailscaleResolverRecovery(assertionError("concurrent recovery block"))
	}()
	assertResolverBlockStillWaiting(t, blockDone)
	close(release)
	if err := awaitResolverTestResult(t, mutationDone); err != nil {
		t.Fatalf("in-flight restore mutation: %v", err)
	}
	if err := awaitResolverTestResult(t, blockDone); !errors.Is(err, errTailscaleResolverRecoveryBlocked) {
		t.Fatalf("recovery block result = %v, want resolver recovery block", err)
	}

	if err := server.withStartupRestore(context.Background(), restore); !errors.Is(
		err,
		errTailscaleResolverRecoveryBlocked,
	) {
		t.Fatalf("restore mutation after block = %v, want rejection", err)
	}
	if got := recoveries.Load(); got != 1 {
		t.Fatalf("restore recovery calls = %d, want only the completed in-flight mutation", got)
	}
}

func TestVMRestoreJournalMutationGuardLinearizesRecoveryBlock(t *testing.T) {
	server := newTestServer(t)
	journal := filepath.Join(server.cfg.RootDir, "vm-restore.pending")
	if err := writeVMFileAtomic(journal, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{})
	release := make(chan struct{})
	var unlinks atomic.Int32
	unlink := func() error {
		unlinks.Add(1)
		close(entered)
		<-release
		return os.Remove(journal)
	}
	mutationDone := make(chan error, 1)
	go func() {
		mutationDone <- server.withRestoreMutation(t.Context(), unlink)
	}()
	<-entered

	blockDone := make(chan error, 1)
	go func() {
		blockDone <- server.blockTailscaleResolverRecovery(assertionError("concurrent restore block"))
	}()
	assertResolverBlockStillWaiting(t, blockDone)
	close(release)
	if err := awaitResolverTestResult(t, mutationDone); err != nil {
		t.Fatalf("in-flight restore mutation: %v", err)
	}
	if err := awaitResolverTestResult(t, blockDone); !errors.Is(err, errTailscaleResolverRecoveryBlocked) {
		t.Fatalf("recovery block result = %v, want resolver recovery block", err)
	}

	if _, err := os.Stat(journal); !os.IsNotExist(err) {
		t.Fatalf("expected journal removal: %v", err)
	}
	err := server.withRestoreMutation(t.Context(), unlink)
	if !errors.Is(err, errTailscaleResolverRecoveryBlocked) {
		t.Fatalf("restore mutation after block = %v, want rejection", err)
	}
	if got := unlinks.Load(); got != 1 {
		t.Fatalf("restore journal removals = %d, want only the completed in-flight mutation", got)
	}
}

func TestVMRuntimeResolverMutationLockOrderDoesNotDeadlockQueuedBlock(t *testing.T) {
	server := newTestServer(t)
	writerAcquired := make(chan struct{})
	allowWriter := make(chan struct{})
	server.tailscaleResolverRecovery.afterBlockLock = func() {
		close(writerAcquired)
		<-allowWriter
	}
	flockAttempted := make(chan struct{})
	holderEntered := make(chan struct{})
	holderGuard := make(chan struct{})
	holderGuardAttempted := make(chan struct{})
	holderDone := make(chan error, 1)
	go func() {
		holderDone <- WithVMRuntimeTransactionLock(context.Background(), &server.cfg, func() error {
			close(holderEntered)
			<-holderGuard
			close(holderGuardAttempted)
			return server.withTailscaleResolverMutationGuard(func() error { return nil })
		})
	}()
	awaitResolverTestSignal(t, holderEntered, "VM runtime lock holder")

	consumerCtx, cancelConsumer := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancelConsumer()
	consumerDone := make(chan error, 1)
	go func() {
		consumerDone <- server.withMachineMutation(&observedVMWait{Context: consumerCtx, waiting: flockAttempted}, func() error { return errors.New("crossed queued block") })
	}()
	awaitResolverTestSignal(t, flockAttempted, "restore VM runtime lock attempt")

	blockDone := make(chan error, 1)
	go func() {
		blockDone <- server.blockTailscaleResolverRecovery(assertionError("queued recovery block"))
	}()
	awaitResolverTestSignal(t, writerAcquired, "resolver block writer to acquire G")
	close(holderGuard)
	awaitResolverTestSignal(t, holderGuardAttempted, "V holder to attempt G")
	assertResolverTestPending(t, holderDone, "V holder while writer owns G")
	assertResolverTestPending(t, consumerDone, "restore while holder owns V")
	close(allowWriter)

	if err := awaitResolverTestResult(t, blockDone); !errors.Is(err, errTailscaleResolverRecoveryBlocked) {
		t.Fatalf("recovery block result = %v, want resolver recovery block", err)
	}
	if err := awaitResolverTestResult(t, holderDone); !errors.Is(err, errTailscaleResolverRecoveryBlocked) {
		t.Fatalf("V-to-G holder result = %v, want resolver recovery block", err)
	}
	if err := awaitResolverTestResult(t, consumerDone); !errors.Is(err, errTailscaleResolverRecoveryBlocked) {
		t.Fatalf("restore result = %v, want resolver recovery block rather than lock timeout", err)
	}
}

func TestVMRestoreHonorsResolverBlockWithoutSideEffects(t *testing.T) {
	server, resultPath := newResolverRestoreFixture(t)
	beforeResult, err := os.ReadFile(resultPath)
	if err != nil {
		t.Fatal(err)
	}
	beforeRuntime, err := os.ReadFile(filepath.Join(server.cfg.RootDir, "db.json"))
	if err != nil {
		t.Fatal(err)
	}
	beforeJournals := readResolverTestDirNames(t, server.cfg.RootDir)
	server.blockTailscaleResolverRecovery(assertionError("default restore blocked"))
	err = server.withStartupRestore(t.Context(), func() error {
		if _, _, err := server.cfg.DB.MutateService("devbox", func(_ *db.Data, svc *db.Service) error { svc.VM.SetupState = "changed"; return nil }); err != nil {
			return err
		}
		return os.Remove(resultPath)
	})
	if !errors.Is(err, errTailscaleResolverRecoveryBlocked) {
		t.Fatalf("restore error=%v, want resolver recovery block", err)
	}
	afterResult, err := os.ReadFile(resultPath)
	if err != nil {
		t.Fatalf("read blocked restore journal: %v", err)
	}
	if !bytes.Equal(afterResult, beforeResult) {
		t.Fatal("blocked restore changed the restore journal")
	}
	afterRuntime, err := os.ReadFile(filepath.Join(server.cfg.RootDir, "db.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(afterRuntime, beforeRuntime) {
		t.Fatalf("blocked restore changed runtime state:\nbefore: %#v\nafter:  %#v", beforeRuntime, afterRuntime)
	}
	afterJournals := readResolverTestDirNames(t, server.cfg.RootDir)
	if !reflect.DeepEqual(afterJournals, beforeJournals) {
		t.Fatalf("blocked restore changed journal artifacts: before=%v after=%v", beforeJournals, afterJournals)
	}
}

func TestVMRuntimeResolverMutationLocksReleaseOnContextAndError(t *testing.T) {
	t.Run("context while waiting for V", func(t *testing.T) {
		server := newTestServer(t)
		holderEntered := make(chan struct{})
		releaseHolder := make(chan struct{})
		holderDone := make(chan error, 1)
		go func() {
			holderDone <- WithVMRuntimeTransactionLock(
				context.Background(),
				&server.cfg,
				func() error {
					close(holderEntered)
					<-releaseHolder
					return nil
				},
			)
		}()
		awaitResolverTestSignal(t, holderEntered, "VM runtime context-test holder")

		flockAttempted := make(chan struct{})
		ctx, cancel := context.WithCancel(context.Background())
		consumerDone := make(chan error, 1)
		go func() {
			consumerDone <- server.withMachineMutation(&observedVMWait{Context: ctx, waiting: flockAttempted}, func() error { return errors.New("crossed held VM lock") })
		}()
		awaitResolverTestSignal(t, flockAttempted, "cancelled restore VM runtime lock attempt")
		cancel()
		if err := awaitResolverTestResult(t, consumerDone); !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled restore = %v, want context cancellation", err)
		}

		blockDone := make(chan error, 1)
		go func() {
			blockDone <- server.blockTailscaleResolverRecovery(assertionError("block after cancellation"))
		}()
		if err := awaitResolverTestResult(t, blockDone); !errors.Is(err, errTailscaleResolverRecoveryBlocked) {
			t.Fatalf("resolver block after cancellation = %v", err)
		}
		close(releaseHolder)
		if err := awaitResolverTestResult(t, holderDone); err != nil {
			t.Fatalf("VM runtime holder after cancellation: %v", err)
		}
	})

	t.Run("mutation error while holding V and G", func(t *testing.T) {
		server := newTestServer(t)
		mutationErr := assertionError("unprotect failed")
		server.zfsRunner = func(context.Context, ...string) (string, string, error) { return "", "", mutationErr }
		err := server.withMachineMutation(t.Context(), func() error {
			return setSnapshotProperty(t.Context(), server.zfsRunner, "pool/vm@protected", "com.yeetrun:protected", "false")
		})
		if !errors.Is(err, mutationErr) {
			t.Fatalf("recovery-point mutation error = %v, want %v", err, mutationErr)
		}

		lockCtx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := WithVMRuntimeTransactionLock(lockCtx, &server.cfg, func() error {
			return server.withTailscaleResolverMutationGuard(func() error { return nil })
		}); err != nil {
			t.Fatalf("locks retained after mutation error: %v", err)
		}
	})
}

func TestVMBalloonMutationBoundaryStopsAfterDynamicResolverBlock(t *testing.T) {
	server := newTestServer(t)
	for _, name := range []string{"alpha", "bravo"} {
		_, err := server.cfg.DB.MutateData(func(data *db.Data) error {
			if data.Services == nil {
				data.Services = map[string]*db.Service{}
			}
			data.Services[name] = &db.Service{
				Name: name,
				VM: &db.VMConfig{
					Balloon: db.VMBalloonConfig{},
				},
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	api := &blockingVMBalloonAPI{server: server}
	errs := server.applyVMBalloonTargets(
		context.Background(),
		api,
		map[string]int64{"alpha": 0, "bravo": 2 << 20},
		[]vmBalloonReclaimCandidate{
			{Service: "alpha", Socket: "alpha.sock", CurrentTarget: 1 << 20},
			{Service: "bravo", Socket: "bravo.sock"},
		},
	)
	if len(errs) == 0 {
		t.Fatal("dynamic balloon mutation block produced no error")
	}
	if got := api.calls.Load(); got != 1 {
		t.Fatalf("balloon SetTarget calls = %d, want one before dynamic block", got)
	}
	dv, err := server.getDB()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"alpha", "bravo"} {
		if got := dv.Services().Get(name).VM().Balloon().LastTargetBytes; got != 0 {
			t.Fatalf("%s persisted balloon target %d after dynamic block", name, got)
		}
	}
}

func TestVMRestoreProtectionHonorsResolverMutationBlock(t *testing.T) {
	server, _ := newResolverRestoreFixture(t)
	var unprotectCalls atomic.Int32
	server.zfsRunner = func(context.Context, ...string) (string, string, error) {
		unprotectCalls.Add(1)
		return "", "", nil
	}
	server.blockTailscaleResolverRecovery(assertionError("restore mutation blocked"))
	if err := server.withRestoreMutation(t.Context(), func() error {
		return setSnapshotProperty(t.Context(), server.zfsRunner, "pool/vm@protected", "com.yeetrun:protected", "false")
	}); !errors.Is(err, errTailscaleResolverRecoveryBlocked) {
		t.Fatalf("blocked unprotect: %v", err)
	}
	if got := unprotectCalls.Load(); got != 0 {
		t.Fatalf("blocked restore unprotect calls = %d, want zero", got)
	}
}

func TestVMRestoreProtectionHonorsResolverBlockSetAfterLaunch(t *testing.T) {
	server, _ := newResolverRestoreFixture(t)
	var unprotectCalls atomic.Int32
	server.zfsRunner = func(context.Context, ...string) (string, string, error) {
		unprotectCalls.Add(1)
		return "", "", nil
	}
	waiting := make(chan struct{})
	done := make(chan error, 1)
	err := withMachineOperation(t.Context(), server.cfg.RootDir, func() error {
		go func() {
			done <- server.withRestoreMutation(&observedVMWait{Context: t.Context(), waiting: waiting}, func() error {
				return setSnapshotProperty(t.Context(), server.zfsRunner, "pool/vm@protected", "com.yeetrun:protected", "false")
			})
		}()
		awaitResolverTestSignal(t, waiting, "pending restore")
		server.blockTailscaleResolverRecovery(assertionError("blocked after restore launch"))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := awaitResolverTestResult(t, done); !errors.Is(err, errTailscaleResolverRecoveryBlocked) {
		t.Fatalf("queued unprotect: %v", err)
	}
	if got := unprotectCalls.Load(); got != 0 {
		t.Fatalf("dynamically blocked restore unprotect calls = %d, want zero", got)
	}
}

type blockingVMBalloonAPI struct {
	server *Server
	calls  atomic.Int32
}

func (api *blockingVMBalloonAPI) SetTarget(context.Context, string, int64) error {
	if api.calls.Add(1) == 1 {
		api.server.blockTailscaleResolverRecovery(assertionError("blocked after first balloon target"))
	}
	return nil
}

func (*blockingVMBalloonAPI) Stats(context.Context, string) (vmBalloonStats, error) {
	return vmBalloonStats{}, nil
}

type assertionError string

func (err assertionError) Error() string { return string(err) }

type resolverTestCloser struct{}

func (resolverTestCloser) Close() error { return nil }

func assertResolverBlockStillWaiting(t *testing.T, result <-chan error) {
	t.Helper()
	select {
	case err := <-result:
		t.Fatalf("recovery block returned while mutation was in flight: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
}

func awaitResolverTestResult(t *testing.T, result <-chan error) error {
	t.Helper()
	select {
	case err := <-result:
		return err
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for resolver mutation test result")
		return nil
	}
}

func awaitResolverTestSignal(t *testing.T, signal <-chan struct{}, operation string) {
	t.Helper()
	select {
	case <-signal:
	case <-time.After(time.Second):
		t.Fatalf("timed out waiting for %s", operation)
	}
}

func assertResolverTestPending(t *testing.T, result <-chan error, operation string) {
	t.Helper()
	select {
	case err := <-result:
		t.Fatalf("%s completed before its held lock was released: %v", operation, err)
	default:
	}
}

// Done is evaluated only once the actual flock reports contention.
type observedVMWait struct {
	context.Context
	waiting chan struct{}
	once    sync.Once
}

func (o *observedVMWait) Done() <-chan struct{} {
	o.once.Do(func() { close(o.waiting) })
	return o.Context.Done()
}

func newResolverRestoreFixture(t *testing.T) (*Server, string) {
	t.Helper()
	s := newTestServer(t)
	if _, _, err := s.cfg.DB.MutateService("devbox", func(_ *db.Data, row *db.Service) error {
		row.ServiceType = db.ServiceTypeVM
		row.VM = &db.VMConfig{Engine: "qemu", UUID: "0b1b70db-88b2-4003-8543-29b402d37933", SetupState: "ready", QEMU: &db.VMQEMUConfig{}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(s.cfg.RootDir, "vm-restore.pending")
	if err := writeVMFileAtomic(path, []byte("{\"Version\":1,\"Service\":\"devbox\"}"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := withMachineOperation(t.Context(), s.cfg.RootDir, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	return s, path
}

func readResolverTestDirNames(t *testing.T, path string) []string {
	t.Helper()
	entries, err := os.ReadDir(path)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, len(entries))
	for i, entry := range entries {
		names[i] = entry.Name()
	}
	return names
}
