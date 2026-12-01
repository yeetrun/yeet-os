// Copyright (c) 2026 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style license in the LICENSE file.

package main

import (
	"github.com/yeetrun/yeet/pkg/catchrpc"
	"testing"
)

func TestStopAndDieDescribeOneComponentExit(t *testing.T) {
	d := dashboard{}
	evt := func(at int64, service string, c *catchrpc.ComponentChange) {
		d.recordActivity(catchrpc.Event{Time: at, Type: "ServiceStatusChanged", ServiceName: service, Change: c})
	}
	evt(1, "media", &catchrpc.ComponentChange{Name: "db", From: "stopping", To: "stopped", Action: "stop"})
	evt(2, "media", &catchrpc.ComponentChange{Name: "web", To: "running", Action: "start"})
	code := 143
	evt(3, "media", &catchrpc.ComponentChange{Name: "db", From: "stopped", To: "stopped", Action: "die", ExitCode: &code})
	if len(d.events) != 2 || d.events[0].Change.ExitCode == nil || *d.events[0].Change.ExitCode != 143 || d.events[0].Change.From != "stopping" {
		t.Fatal(d.events)
	}
	d.recordActivity(catchrpc.Event{Type: "ServiceConfigChanged", ServiceName: "media", Data: "private configuration"})
	if d.events[2].Data != nil {
		t.Fatal("configuration exposed")
	}
	d.recordActivity(catchrpc.Event{Type: "ServiceStatusChanged", ServiceName: "legacy", Data: map[string]any{"components": []any{map[string]any{"name": "web", "status": "running"}}}})
	if rows := d.events[3].Data.([]catchrpc.ServiceComponentStatus); len(rows) != 1 || rows[0].Name != "web" || rows[0].Status != "running" {
		t.Fatal(rows)
	}
}
