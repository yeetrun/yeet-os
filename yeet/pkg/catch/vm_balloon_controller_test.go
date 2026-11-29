// Copyright (c) 2025 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package catch

import (
	"context"
	"maps"
	"testing"
	"time"

	"github.com/yeetrun/yeet/pkg/db"
	"github.com/yeetrun/yeet/pkg/svc"
)

func TestVMBalloonControllerPlansNoTargetsWhenMemoryHealthy(t *testing.T) {
	plan := planVMBalloonTargets(vmBalloonControllerInput{
		HostBytes:    16 << 30,
		MemAvailable: 8 << 30,
		Candidates: []vmBalloonReclaimCandidate{
			{Service: "a", MaxBytes: 4 << 30, MinBytes: 1 << 30, FreeBytes: 2 << 30, AvailableBytes: new(int64(3 << 30))},
		},
	})
	if len(plan) != 0 {
		t.Fatalf("targets = %#v, want none", plan)
	}
}

func TestVMBalloonControllerReclaimsUnderPressureWithoutPassingFloor(t *testing.T) {
	const almostFull = (3 << 30) - (32 << 20)
	plan := planVMBalloonTargets(vmBalloonControllerInput{
		HostBytes:    16 << 30,
		MemAvailable: 1 << 30,
		Candidates: []vmBalloonReclaimCandidate{
			{Service: "a", MaxBytes: 4 << 30, MinBytes: 1 << 30, CurrentTarget: almostFull, ActualBytes: almostFull, FreeBytes: 1 << 30, AvailableBytes: new(int64(1 << 30))},
		},
	})
	if len(plan) != 1 {
		t.Fatalf("targets = %#v, want one target", plan)
	}
	if plan["a"] != 3<<30 {
		t.Fatalf("target = %d, want max-floor", plan["a"])
	}
}

func TestVMBalloonControllerCapsReclaimAtGuestFreeBytes(t *testing.T) {
	plan := planVMBalloonTargets(vmBalloonControllerInput{
		HostBytes:    16 << 30,
		MemAvailable: 512 << 20,
		Candidates: []vmBalloonReclaimCandidate{
			{Service: "a", MaxBytes: 4 << 30, MinBytes: 1 << 30, FreeBytes: 64 << 20, AvailableBytes: new(int64(1 << 30))},
		},
	})
	if got := plan["a"]; got != 64<<20 {
		t.Fatalf("target = %d, want guest free cap %d", got, int64(64<<20))
	}
}

func TestVMBalloonControllerDoesNotReclaimWhenGuestReportsNoFreeMemory(t *testing.T) {
	plan := planVMBalloonTargets(vmBalloonControllerInput{
		HostBytes:    16 << 30,
		MemAvailable: 512 << 20,
		Candidates: []vmBalloonReclaimCandidate{
			{Service: "a", MaxBytes: 4 << 30, MinBytes: 1 << 30, AvailableBytes: new(int64(1 << 30))},
		},
	})
	if len(plan) != 0 {
		t.Fatalf("targets = %#v, want none when guest reports no free memory", plan)
	}
}

func TestVMBalloonControllerReclaimNeedsHostPressureAndGuestHeadroom(t *testing.T) {
	const mib = vmBalloonTargetUnit
	const host = int64(16 << 30)
	threshold := vmHostMemoryReserve(host) + host/10
	for _, tt := range []struct {
		name           string
		hostAvailable  int64
		guestAvailable *int64
		want           map[string]int64
	}{
		{name: "no reclaim at the host threshold", hostAvailable: threshold, guestAvailable: new(int64(2 << 30))},
		{name: "reclaim only to the host threshold", hostAvailable: threshold - 32*mib, guestAvailable: new(int64(2 << 30)), want: map[string]int64{"a": 32 * mib}},
		{name: "keep a guest cushion", hostAvailable: 1 << 30, guestAvailable: new(int64(544 * mib)), want: map[string]int64{"a": 32 * mib}},
		{name: "hold at the guest cushion", hostAvailable: 1 << 30, guestAvailable: new(int64(512 * mib))},
		{name: "missing guest statistics", hostAvailable: 1 << 30},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := planVMBalloonTargets(vmBalloonControllerInput{
				HostBytes: host, MemAvailable: tt.hostAvailable,
				Candidates: []vmBalloonReclaimCandidate{
					{Service: "a", MaxBytes: 4 << 30, MinBytes: 1 << 30, FreeBytes: 1 << 30, AvailableBytes: tt.guestAvailable},
				},
			})
			if !maps.Equal(got, tt.want) {
				t.Fatalf("targets = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestVMBalloonControllerTargetAdjustments(t *testing.T) {
	const host = int64(16 << 30)
	returnThreshold := vmHostMemoryReserve(host) + host*15/100
	lowFree := vmBalloonReclaimCandidate{Service: "a", MaxBytes: 4 << 30, MinBytes: 1 << 30, CurrentTarget: 1 << 30, ActualBytes: 1 << 30, AvailableBytes: new(int64(768 << 20))}
	highFree := vmBalloonReclaimCandidate{Service: "b", MaxBytes: 4 << 30, MinBytes: 1 << 30, CurrentTarget: 1 << 30, ActualBytes: 1 << 30, FreeBytes: 512 << 20, AvailableBytes: new(int64(1 << 30))}
	stalled := vmBalloonReclaimCandidate{Service: "a", CurrentTarget: 3 << 30, ActualBytes: (1 << 30) + 4096, Stalled: true, BackingOff: true}
	pressured := vmBalloonReclaimCandidate{Service: "a", MaxBytes: 4 << 30, CurrentTarget: 1 << 30, ActualBytes: 1 << 30, AvailableBytes: new(int64(0))}
	for _, tt := range []struct {
		name       string
		available  int64
		candidates []vmBalloonReclaimCandidate
		want       map[string]int64
	}{
		{
			name:       "hold targets between thresholds",
			available:  4 << 30,
			candidates: []vmBalloonReclaimCandidate{lowFree, highFree},
		},
		{
			name:       "cancel stalled inflation during host pressure and reclaim elsewhere",
			available:  1 << 30,
			candidates: []vmBalloonReclaimCandidate{stalled, highFree},
			want:       map[string]int64{"a": 1 << 30, "b": (1 << 30) + vmBalloonInflateStep},
		},
		{
			name:       "cancel stalled inflation between thresholds",
			available:  4 << 30,
			candidates: []vmBalloonReclaimCandidate{stalled, highFree},
			want:       map[string]int64{"a": 1 << 30},
		},
		{
			name:       "return memory to a pressured guest with a settled target",
			available:  3 << 30,
			candidates: []vmBalloonReclaimCandidate{pressured, highFree},
			want:       map[string]int64{"a": (1 << 30) - vmBalloonReturnStep, "b": (1 << 30) + vmBalloonInflateStep},
		},
		{
			name:       "protect the host reserve while a healthy guest can still donate",
			available:  vmHostMemoryReserve(host),
			candidates: []vmBalloonReclaimCandidate{pressured, highFree},
			want:       map[string]int64{"b": (1 << 30) + vmBalloonInflateStep},
		},
		{
			name:      "account for another guest's pending return without delaying urgent relief",
			available: vmHostMemoryReserve(host) + vmBalloonReturnStep + (32 << 20),
			candidates: []vmBalloonReclaimCandidate{
				pressured,
				{Service: "b", ActualBytes: vmBalloonReturnStep},
			},
			want: map[string]int64{"a": (1 << 30) - (32 << 20)},
		},
		{
			name:       "return to the pressured guest before the ordinary return order",
			available:  8 << 30,
			candidates: []vmBalloonReclaimCandidate{lowFree, {Service: "b", MaxBytes: 4 << 30, CurrentTarget: 1 << 30, ActualBytes: 1 << 30, FreeBytes: 32 << 20, AvailableBytes: new(int64(64 << 20))}},
			want:       map[string]int64{"b": (1 << 30) - vmBalloonReturnStep},
		},
		{
			name:      "reduce pending inflation before the guest runs low",
			available: 4 << 30,
			candidates: []vmBalloonReclaimCandidate{
				{Service: "a", MaxBytes: 4 << 30, CurrentTarget: 128 << 20, ActualBytes: 32 << 20, AvailableBytes: new(int64(544 << 20))},
			},
			want: map[string]int64{"a": 64 << 20},
		},
		{
			name:       "limit aggregate return and prioritize guests with less free memory",
			available:  8 << 30,
			candidates: []vmBalloonReclaimCandidate{highFree, lowFree},
			want:       map[string]int64{"a": (1 << 30) - vmBalloonReturnStep},
		},
		{
			name:       "return only available host headroom",
			available:  returnThreshold + (32 << 20),
			candidates: []vmBalloonReclaimCandidate{lowFree},
			want:       map[string]int64{"a": (1 << 30) - (32 << 20)},
		},
		{
			name:      "subtract memory already being returned",
			available: 8 << 30,
			candidates: []vmBalloonReclaimCandidate{
				{Service: "a", CurrentTarget: 0, ActualBytes: 96 << 20},
				highFree,
			},
			want: map[string]int64{"b": (1 << 30) - (32 << 20)},
		},
		{
			name:      "cancel pending inflation once the host recovers",
			available: returnThreshold,
			candidates: []vmBalloonReclaimCandidate{
				{Service: "a", CurrentTarget: 1 << 30, ActualBytes: 256 << 20},
			},
			want: map[string]int64{"a": 256 << 20},
		},
		{
			name:      "account for pending inflation before requesting more",
			available: 1 << 30,
			candidates: []vmBalloonReclaimCandidate{
				{Service: "a", MaxBytes: 8 << 30, CurrentTarget: 4 << 30, AvailableBytes: new(int64(6 << 30))},
				highFree,
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := planVMBalloonTargets(vmBalloonControllerInput{
				HostBytes: host, MemAvailable: tt.available, Candidates: tt.candidates,
			})
			if !maps.Equal(got, tt.want) {
				t.Fatalf("targets = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestVMBalloonControllerReconcilesStallAndRecovery(t *testing.T) {
	server, api, socketPath, hostAvailable := newVMBalloonControllerTestServer(t)

	observations := make(map[string]vmBalloonObservation)
	start := time.Unix(1000, 0)
	settled := int64(64 << 20)
	for _, step := range []struct {
		name        string
		elapsed     time.Duration
		actual      int64
		recovered   bool
		want        int64
		wantRequest bool
	}{
		{name: "inflate under pressure", want: vmBalloonInflateStep, wantRequest: true},
		{name: "observe inflation", elapsed: 5 * time.Second, want: vmBalloonInflateStep},
		{name: "progress resets the timer", elapsed: 30 * time.Second, actual: settled, want: vmBalloonInflateStep},
		{name: "hold past the original stall deadline", elapsed: 40 * time.Second, actual: settled, want: vmBalloonInflateStep},
		{name: "partial inflation stalls", elapsed: 60 * time.Second, actual: settled, want: settled, wantRequest: true},
		{name: "back off with host still under pressure", elapsed: 65 * time.Second, actual: settled, want: settled},
		{name: "return memory when host recovers", elapsed: 70 * time.Second, actual: settled, recovered: true, wantRequest: true},
		{name: "allow inflation after cooldown", elapsed: 120 * time.Second, want: vmBalloonInflateStep, wantRequest: true},
	} {
		t.Run(step.name, func(t *testing.T) {
			*hostAvailable = 1 << 30
			if step.recovered {
				*hostAvailable = 8 << 30
			}
			stats := api.stats[socketPath]
			stats.ActualBytes = step.actual
			api.stats[socketPath] = stats
			clear(api.targets)
			if err := server.reconcileVMBalloons(context.Background(), api, start.Add(step.elapsed), observations); err != nil {
				t.Fatalf("reconcileVMBalloons: %v", err)
			}
			got, requested := api.targets[socketPath]
			if requested != step.wantRequest || (requested && got != step.want) {
				t.Fatalf("requested target = %d (%t), want %d (%t)", got, requested, step.want, step.wantRequest)
			}
			dv, err := server.getDB()
			if err != nil {
				t.Fatalf("getDB: %v", err)
			}
			if got := dv.Services().Get("devbox").VM().Balloon().LastTargetBytes; got != step.want {
				t.Fatalf("LastTargetBytes = %d, want %d", got, step.want)
			}
		})
	}
}

func TestVMBalloonControllerReturnsMemoryToPressuredGuestDuringHostPressure(t *testing.T) {
	server, api, socketPath, hostAvailable := newVMBalloonControllerTestServer(t)
	*hostAvailable = 3 << 30
	const mib = vmBalloonTargetUnit
	const held = 3059 * mib
	api.stats[socketPath] = vmBalloonStats{TargetBytes: 3065 * mib}

	observations := make(map[string]vmBalloonObservation)
	start := time.Unix(1000, 0)
	for _, step := range []struct {
		name       string
		elapsed    time.Duration
		actual     int64
		available  int64
		wantTarget int64
	}{
		{name: "return memory on the first low sample", actual: held, available: 32 * mib, wantTarget: held - vmBalloonReturnStep},
		{name: "wait for pending return", elapsed: 5 * time.Second, actual: held, available: 32 * mib},
		{name: "return another step while still low", elapsed: 10 * time.Second, actual: held - vmBalloonReturnStep, available: 160 * mib, wantTarget: held - 2*vmBalloonReturnStep},
		{name: "do not reclaim immediately after guest recovery", elapsed: 15 * time.Second, actual: held - 2*vmBalloonReturnStep, available: 768 * mib},
		{name: "reclaim cautiously after cooldown", elapsed: 70 * time.Second, actual: held - 2*vmBalloonReturnStep, available: 768 * mib, wantTarget: held - 2*vmBalloonReturnStep + vmBalloonInflateStep},
	} {
		t.Run(step.name, func(t *testing.T) {
			stats := api.stats[socketPath]
			stats.ActualBytes = step.actual
			stats.AvailableMemoryBytes = new(step.available)
			stats.FreeMemoryBytes = step.available / 2
			api.stats[socketPath] = stats
			clear(api.targets)
			if err := server.reconcileVMBalloons(context.Background(), api, start.Add(step.elapsed), observations); err != nil {
				t.Fatal(err)
			}
			if got, requested := api.targets[socketPath]; got != step.wantTarget || requested != (step.wantTarget != 0) {
				t.Fatalf("target = %d MiB (requested = %t), want %d MiB", got/mib, requested, step.wantTarget/mib)
			}
		})
	}
}

func newVMBalloonControllerTestServer(t *testing.T) (*Server, *recordingVMBalloonAPI, string, *int64) {
	t.Helper()
	server := newTestServer(t)
	socketPath := "/run/firecracker/devbox.sock"
	if _, err := server.cfg.DB.MutateData(func(d *db.Data) error {
		d.Services = map[string]*db.Service{
			"devbox": {
				Name:        "devbox",
				ServiceType: db.ServiceTypeVM,
				VM: &db.VMConfig{
					MemoryBytes: 4 << 30,
					Balloon: db.VMBalloonConfig{
						Mode:                 vmBalloonModeAuto,
						MinBytes:             1 << 30,
						StatsIntervalSeconds: vmBalloonDefaultStatsIntervalSeconds,
					},
					Sockets: db.VMSocketConfig{APISocketPath: socketPath},
				},
			},
		}
		return nil
	}); err != nil {
		t.Fatalf("seed db: %v", err)
	}
	oldVMStatus := serverVMStatusFunc
	serverVMStatusFunc = func(name string) (svc.Status, error) {
		if name == "devbox" {
			return svc.StatusRunning, nil
		}
		return svc.StatusStopped, nil
	}
	t.Cleanup(func() { serverVMStatusFunc = oldVMStatus })
	api := &recordingVMBalloonAPI{
		stats: map[string]vmBalloonStats{
			socketPath: {FreeMemoryBytes: 3 << 30, AvailableMemoryBytes: new(int64(3 << 30))},
		},
	}
	oldMemTotal := linuxMemTotalBytesFunc
	oldMemAvailable := linuxMemAvailableBytesFunc
	hostAvailable := int64(1 << 30)
	linuxMemTotalBytesFunc = func() int64 { return 16 << 30 }
	linuxMemAvailableBytesFunc = func() int64 { return hostAvailable }
	t.Cleanup(func() {
		linuxMemTotalBytesFunc = oldMemTotal
		linuxMemAvailableBytesFunc = oldMemAvailable
	})
	return server, api, socketPath, &hostAvailable
}

type recordingVMBalloonAPI struct {
	stats   map[string]vmBalloonStats
	targets map[string]int64
}

func (a *recordingVMBalloonAPI) SetTarget(_ context.Context, socket string, targetBytes int64) error {
	if a.targets == nil {
		a.targets = map[string]int64{}
	}
	a.targets[socket] = targetBytes
	stats := a.stats[socket]
	stats.TargetBytes = targetBytes
	a.stats[socket] = stats
	return nil
}

func (a *recordingVMBalloonAPI) Stats(_ context.Context, socket string) (vmBalloonStats, error) {
	return a.stats[socket], nil
}
