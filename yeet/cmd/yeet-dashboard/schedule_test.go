// Copyright (c) 2026 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style license in the LICENSE file.

package main

import (
	"context"
	"testing"
)

func TestJobSchedule(t *testing.T) {
	const timer = "Id=task.timer\nLoadState=loaded\nSubState=waiting\nTimersCalendar={ OnCalendar=Mon *-*-* 10:00:00 ; next_elapse=@300 }\nTimersCalendar={ OnCalendar=Fri *-*-* 12:00:00 ; next_elapse=@400 }\nNextElapseUSecRealtime=@300\nLastTriggerUSec=@100"
	const job = "Id=task.service\nLoadState=loaded\n"
	idle := parseJobSchedule("task", timer+"\n\n"+job+"ActiveState=inactive\nResult=success")
	if idle.Timer != "waiting" || idle.Next != 300 || idle.Triggered != 100 || idle.Result != "" || len(idle.Calendar) != 2 || idle.Calendar[1] != "Fri *-*-* 12:00:00" {
		t.Fatalf("idle timer: %+v", idle)
	}
	failed := parseJobSchedule("task", job+"ActiveState=failed\nExecMainExitTimestamp=@123.45\nResult=exit-code")
	if failed.Finished != 123 || failed.Result != "exit-code" || failed.Job != "failed" {
		t.Fatalf("failed job: %+v", failed)
	}
	missing := parseJobSchedule("other", timer+"\n\nId=other.timer\nLoadState=not-found")
	if missing.Timer != "" || missing.Next != 0 {
		t.Fatalf("unrelated unit: %+v", missing)
	}
	t.Setenv("PATH", t.TempDir())
	if s := readJobSchedule(context.Background(), "task"); s.Timer != "" || s.Result != "" {
		t.Fatalf("missing systemctl: %+v", s)
	}
}
