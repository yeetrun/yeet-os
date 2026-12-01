// Copyright (c) 2026 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style license in the LICENSE file.

package catch

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const cronTestID = "fedcba98765432100123456789abcdef"

func TestDashboardCronRun(t *testing.T) {
	server, _, counter := serviceActivationSandboxFixture(t, "legacy", true)
	old := verifyGeneratedSystemdUnitForSandboxMutation
	verifyGeneratedSystemdUnitForSandboxMutation = func(context.Context, string) error { return nil }
	t.Cleanup(func() { verifyGeneratedSystemdUnitForSandboxMutation = old })
	t.Setenv("YEET_DASHBOARD_SOCKET", "unused")
	dir := t.TempDir()
	commands := map[string]string{
		"systemctl": `case "$1" in
show) printf 'Type=oneshot\nLoadState=loaded\nActiveState=%s\n' "${ACTIVE:-inactive}";;
list-jobs) echo "${JOBS:-}";;
*) exit 1;;
esac`,
		"systemd-id128": "echo " + cronTestID,
		"busctl": `test "$*" = 'call org.freedesktop.systemd1 /org/freedesktop/systemd1 org.freedesktop.systemd1.Manager StartUnit ss api.service fail' || exit 1
echo 'o "/org/freedesktop/systemd1/job/42"'`,
		"journalctl": `case "$*" in
*'--output-fields=JOB_ID,JOB_RESULT _PID=1 UNIT=api.service JOB_TYPE=start') echo "$HISTORY";;
*'UNIT=api.service JOB_TYPE=start JOB_ID=42') echo "$MANAGER";;
*'_SYSTEMD_UNIT=api.service _SYSTEMD_INVOCATION_ID=00000000000000000000000000000001 + _PID=1 UNIT=api.service INVOCATION_ID=00000000000000000000000000000001') echo '{"MESSAGE":"only this execution"}';;
*) exit 1;;
esac`,
	}
	for name, script := range commands {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script+"\n"), 0755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	handler := server.HTTPSMux()
	request := func(method, path string, confirmed bool) (int, string) {
		t.Helper()
		r := httptest.NewRequest(method, "/dashboard/cron/"+path, nil)
		if confirmed {
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("X-Yeet-Dashboard", "1")
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w.Code, w.Body.String()
	}
	if code, _ := request("POST", "api", false); code != 403 {
		t.Fatalf("unmarked POST: %d", code)
	}
	if code, _ := request("POST", "-invalid", true); code != 400 {
		t.Fatalf("invalid service: %d", code)
	}
	if code, body := request("POST", "api", true); code != 200 || strings.TrimSpace(body) != "\""+cronTestID+".42\"" {
		t.Fatalf("start: %d %s", code, body)
	}
	t.Setenv("ACTIVE", "activating")
	if code, body := request("POST", "api", true); code != 400 || !strings.Contains(body, "already active") {
		t.Fatalf("duplicate: %d %s", code, body)
	}
	if code, body := request("GET", "api", false); code != 200 || strings.TrimSpace(body) != "[]" {
		t.Fatalf("empty history: %d %s", code, body)
	}
	oldBoot := "00000000000000000000000000000001"
	t.Setenv("HISTORY", strings.Join([]string{
		cronJournalEntry(cronTestID, "42", 5900, ""),
		cronJournalEntry(oldBoot, "42", 4800, ""),
		cronJournalEntry(oldBoot, "14", 3900, "failed"),
		cronJournalEntry(oldBoot, "14", 3000, ""),
	}, "\n"))
	t.Setenv("JOBS", "42 api.service start running")
	code, body := request("GET", "api", false)
	var rows []cronHistoryRow
	want := []cronHistoryRow{{cronTestID + ".42", 5900, "running"}, {oldBoot + ".42", 4800, "unavailable"}, {oldBoot + ".14", 3000, "failed"}}
	if code != 200 || json.Unmarshal([]byte(body), &rows) != nil || !slices.Equal(rows, want) {
		t.Fatalf("history: %d %s", code, body)
	}
	path := "api/" + cronTestID + ".42"
	for _, state := range []string{"done", "failed", "running", "unavailable"} {
		t.Setenv("JOBS", "")
		result := state
		if state == "running" || state == "unavailable" {
			result = ""
		}
		if state == "running" {
			t.Setenv("JOBS", "42 api.service start running")
		}
		t.Setenv("MANAGER", `{"INVOCATION_ID":"00000000000000000000000000000001","JOB_RESULT":"`+result+`"}`)
		code, body := request("GET", path, false)
		var got cronResult
		if code != 200 || json.Unmarshal([]byte(body), &got) != nil || got.State != state || got.Output != "only this execution" {
			t.Fatalf("status %s: %d %s", state, code, body)
		}
	}
	if code, _ := request("GET", "api/nope", false); code != 400 {
		t.Fatalf("invalid receipt: %d", code)
	}
	seedNativeService(t, server, "daemon")
	if code, body := request("POST", "daemon", true); code != 400 || !strings.Contains(body, "no installed schedule") {
		t.Fatalf("daemon: %d %s", code, body)
	}
	if _, err := os.Stat(counter); !os.IsNotExist(err) {
		t.Fatal("fixture payload executed unexpectedly")
	}
}

func FuzzCronMessages(f *testing.F) {
	f.Add("{\"MESSAGE\":\"example\"}\n{\"MESSAGE\":[79,75]}\n{\"MESSAGE\":null}")
	f.Add("{\"MESSAGE\":[999]}")
	f.Fuzz(func(t *testing.T, raw string) { _, _ = cronMessages(raw) })
}

func cronJournalEntry(boot, job string, ms int64, state string) string {
	return fmt.Sprintf(`{"_BOOT_ID":%q,"JOB_ID":%q,"__REALTIME_TIMESTAMP":"%d","JOB_RESULT":%q}`, boot, job, ms*1000, state)
}

func TestCronHistoryLimit(t *testing.T) {
	var input []string
	input = append(input, cronJournalEntry("bad", "100", 1000, ""), cronJournalEntry(cronTestID, "10", 0, ""))
	for i := 8; i > 0; i-- {
		id := fmt.Sprint(i)
		input = append(input, cronJournalEntry(cronTestID, id, int64(i*100+50), "done"), cronJournalEntry(cronTestID, id, int64(i*100), ""))
	}
	rows, err := cronHistoryRows(strings.Join(input, "\n"))
	if err != nil || len(rows) != 5 || rows[0].State != "done" || rows[0].At != 800 || rows[4].ID != cronTestID+".4" {
		t.Fatalf("rows %v, error %v", rows, err)
	}
	if _, err := cronHistoryRows("invalid"); err == nil {
		t.Fatal("accepted malformed journal")
	}
}

func FuzzCronHistoryRows(f *testing.F) {
	f.Add(cronJournalEntry(cronTestID, "184", 1234567, "done"))
	f.Add("{}\n{}")
	f.Fuzz(func(t *testing.T, raw string) {
		rows, _ := cronHistoryRows(raw)
		if len(rows) > 5 {
			t.Fatal("unbounded history")
		}
	})
}
