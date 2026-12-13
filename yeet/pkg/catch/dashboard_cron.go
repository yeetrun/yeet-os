// Copyright (c) 2026 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style license in the LICENSE file.

package catch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/yeetrun/yeet/pkg/db"
	"github.com/yeetrun/yeet/pkg/iso"
	"github.com/yeetrun/yeet/pkg/serviceid"
)

// All run endpoints require manage. Resolve the current generation on Catch, including
// the activation checks used by CLI starts, before asking systemd to run the job.
func (s *Server) dashboardCron(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !allowServiceOrigin(w, r) {
		http.Error(w, "Dashboard origin or request not allowed", http.StatusForbidden)
		return
	}
	if err := s.authorizeCaller(r.Context(), r.RemoteAddr, permissionManage); err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	name := r.PathValue("name")
	if err := serviceid.Validate(name); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	result, err := s.cronRequest(ctx, name, r.PathValue("run"), r.Method)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(result)
}

func (s *Server) cronRequest(ctx context.Context, name, run, method string) (any, error) {
	if method == http.MethodGet {
		if _, err := s.installedCron(name); err != nil {
			return nil, err
		}
		if run == "" {
			return recentCronRuns(ctx, name+".service")
		}
		return readCronRun(ctx, name+".service", run)
	}
	e := &ttyExecer{s: s, ctx: ctx, sn: name}
	var receipt string
	err := e.withLockedServiceActivationMutation(func() error {
		v, err := s.installedCron(name)
		if err != nil {
			return err
		}
		if allocation := v.ISO(); allocation.Valid() && allocation.State() != string(iso.StateReady) {
			return fmt.Errorf("iso network is %s", allocation.State())
		}
		if err := e.preflightActiveSandboxGeneration(); err != nil {
			return err
		}
		return e.withTailscaleResolverReadyForActivation(func() error {
			var err error
			receipt, err = startCronJob(ctx, name)
			return err
		})
	})
	return receipt, err
}

func (s *Server) installedCron(name string) (db.ServiceView, error) {
	v, err := s.serviceView(name)
	if err != nil {
		return v, err
	}
	_, installed := activeGenerationArtifactPath(v, db.ArtifactSystemdTimerFile)
	if name == SystemService || name == CatchService || v.ServiceType() != db.ServiceTypeSystemd || v.Generation() <= 0 || !installed {
		return v, errors.New("this service has no installed schedule")
	}
	return v, nil
}

var (
	cronID      = regexp.MustCompile(`^[0-9a-f]{32}$`)
	cronJobPath = regexp.MustCompile(`^o "/org/freedesktop/systemd1/job/([0-9]{1,10})"$`)
	cronReceipt = regexp.MustCompile(`^([0-9a-f]{32})\.([0-9]{1,10})$`)
)

func cronCommand(ctx context.Context, cmd string, args ...string) (string, error) {
	b, err := exec.CommandContext(ctx, cmd, args...).Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && len(exit.Stderr) > 0 {
			return "", fmt.Errorf("%s: %s", cmd, strings.TrimSpace(string(exit.Stderr)))
		}
		return "", fmt.Errorf("%s: %w", cmd, err)
	}
	return strings.TrimSuffix(string(b), "\n"), nil
}

func startCronJob(ctx context.Context, name string) (string, error) {
	unit := name + ".service"
	props, err := cronCommand(ctx, "systemctl", "show", "-p", "Type,ActiveState,LoadState", "--", unit)
	if err != nil {
		return "", err
	}
	fields := "\n" + props + "\n"
	if !strings.Contains(fields, "\nType=oneshot\n") || !strings.Contains(fields, "\nLoadState=loaded\n") {
		return "", errors.New("scheduled payload is not a loaded oneshot service")
	}
	if !strings.Contains(fields, "\nActiveState=inactive\n") && !strings.Contains(fields, "\nActiveState=failed\n") {
		return "", errors.New("job is already active")
	}
	boot, err := cronCommand(ctx, "systemd-id128", "boot-id")
	if err != nil {
		return "", err
	}
	if !cronID.MatchString(boot) {
		return "", errors.New("cannot identify host boot")
	}
	path, err := cronCommand(ctx, "busctl", "call", "org.freedesktop.systemd1", "/org/freedesktop/systemd1", "org.freedesktop.systemd1.Manager", "StartUnit", "ss", unit, "fail")
	if err != nil {
		return "", err
	}
	m := cronJobPath.FindStringSubmatch(path)
	if m == nil {
		return "", errors.New("systemd accepted the request but returned an unknown job ID")
	}
	return boot + "." + m[1], nil
}

type cronResult struct {
	State  string `json:"state"`
	Output string `json:"output,omitempty"`
}

type cronHistoryRow struct {
	ID    string `json:"id"`
	At    int64  `json:"at"`
	State string `json:"state"`
}

// Both timer and manual starts produce manager records for the same payload.
// Pair start and finish records by boot and job, never by time proximity.
func recentCronRuns(ctx context.Context, unit string) ([]cronHistoryRow, error) {
	raw, err := cronCommand(ctx, "journalctl", "--quiet", "--no-pager", "--reverse", "-n", "32", "-o", "json", "--output-fields=JOB_ID,JOB_RESULT", "_PID=1", "UNIT="+unit, "JOB_TYPE=start")
	if err != nil {
		return nil, err
	}
	rows, err := cronHistoryRows(raw)
	if err != nil {
		return nil, err
	}
	for i, r := range rows {
		if r.State == "" {
			boot, id, _ := strings.Cut(r.ID, ".")
			rows[i].State, err = cronPendingState(ctx, unit, boot, id)
			if err != nil {
				return nil, err
			}
		}
	}
	return rows, nil
}

func cronHistoryRows(raw string) ([]cronHistoryRow, error) {
	const limit = 5
	rows := make([]cronHistoryRow, 0, limit)
	indices := make(map[string]int)
	for line := range strings.SplitSeq(raw, "\n") {
		if line == "" {
			continue
		}
		var entry struct {
			Boot   string `json:"_BOOT_ID"`
			Job    string `json:"JOB_ID"`
			Time   string `json:"__REALTIME_TIMESTAMP"`
			Result string `json:"JOB_RESULT"`
		}
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			return nil, err
		}
		id := entry.Boot + "." + entry.Job
		us, err := strconv.ParseInt(entry.Time, 10, 64)
		if err != nil || us <= 0 || !cronReceipt.MatchString(id) {
			continue
		}
		if i, ok := indices[id]; ok {
			rows[i].At = min(rows[i].At, us/1000)
		} else if len(rows) < limit {
			indices[id] = len(rows)
			rows = append(rows, cronHistoryRow{ID: id, At: us / 1000, State: entry.Result})
		}
	}
	return rows, nil
}

// Match the manager's specific start job within one boot. A timer firing later
// has its own job and invocation, even if the first job lasted milliseconds.
func readCronRun(ctx context.Context, unit, receipt string) (cronResult, error) {
	m := cronReceipt.FindStringSubmatch(receipt)
	if m == nil {
		return cronResult{}, errors.New("invalid run ID")
	}
	row, err := cronCommand(ctx, "journalctl", "--quiet", "--no-pager", "--boot="+m[1], "-n", "1", "-o", "json", "--output-fields=INVOCATION_ID,JOB_RESULT", "_PID=1", "UNIT="+unit, "JOB_TYPE=start", "JOB_ID="+m[2])
	if err != nil {
		return cronResult{}, err
	}
	var job struct {
		Invocation string `json:"INVOCATION_ID"`
		Result     string `json:"JOB_RESULT"`
	}
	if row != "" {
		if err := json.Unmarshal([]byte(row), &job); err != nil {
			return cronResult{}, err
		}
	}
	result := cronResult{State: job.Result}
	if result.State == "" {
		result.State, err = cronPendingState(ctx, unit, m[1], m[2])
		if err != nil {
			return result, err
		}
	}
	if !cronID.MatchString(job.Invocation) {
		return result, nil
	}
	// JSON mode bounds each entry by default, even for very large messages.
	lines, err := cronCommand(ctx, "journalctl", "--quiet", "--no-pager", "--boot="+m[1], "-n", "120", "-o", "json", "--output-fields=MESSAGE", "_SYSTEMD_UNIT="+unit, "_SYSTEMD_INVOCATION_ID="+job.Invocation, "+", "_PID=1", "UNIT="+unit, "INVOCATION_ID="+job.Invocation)
	if err != nil {
		return result, err
	}
	result.Output, err = cronMessages(lines)
	return result, err
}

func cronPendingState(ctx context.Context, unit, boot, id string) (string, error) {
	jobs, err := cronCommand(ctx, "systemctl", "list-jobs", "--no-pager", "--no-legend", "--", unit)
	if err != nil {
		return "", err
	}
	for line := range strings.SplitSeq(jobs, "\n") {
		f := strings.Fields(line)
		if len(f) >= 4 && f[0] == id && f[1] == unit {
			current, err := cronCommand(ctx, "systemd-id128", "boot-id")
			if err != nil {
				return "", err
			}
			if current == boot {
				return "running", nil
			}
		}
	}
	return "unavailable", nil
}

func cronMessages(raw string) (string, error) {
	var lines []string
	for line := range strings.SplitSeq(raw, "\n") {
		if line == "" {
			continue
		}
		var item struct {
			Message json.RawMessage `json:"MESSAGE"`
		}
		if err := json.Unmarshal([]byte(line), &item); err != nil {
			return "", err
		}
		var message string
		switch {
		case len(item.Message) == 0 || string(item.Message) == "null":
			message = "[Journal entry omitted due to size]"
		case item.Message[0] == '[':
			var b []byte
			if err := json.Unmarshal(item.Message, &b); err != nil {
				return "", err
			}
			message = string(b)
		default:
			if err := json.Unmarshal(item.Message, &message); err != nil {
				return "", err
			}
		}
		lines = append(lines, message)
	}
	return strings.Join(lines, "\n"), nil
}
