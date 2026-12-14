// Copyright (c) 2025 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package catch

import (
	"os"
	"testing"
	"time"
)

func TestDisplayTicketBindsGuestProcessAndTailnetCaller(t *testing.T) {
	var tickets displayTickets
	target := displayTarget{"caller", "host", "one", "machine", qemuUIDBase}
	socket, err := os.Stat(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	other, err := os.Stat(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	issue := func() string { return tickets.issue(target, socket, now) }
	for _, key := range []string{"node", "service", "instance", "host"} {
		bad := target
		switch key {
		case "node":
			bad.node = "other"
		case "host":
			bad.host = "peer"
		case "service":
			bad.service = "two"
		case "instance":
			bad.instance = "clone"
		}
		if tickets.claim(issue(), bad, socket, now) {
			t.Fatalf("accepted wrong %s", key)
		}
	}
	if tickets.claim(issue(), target, other, now) || tickets.claim(issue(), target, socket, now.Add(time.Minute)) {
		t.Fatal("accepted stale display")
	}
	id := issue()
	if !tickets.claim(id, target, socket, now) || tickets.claim(id, target, socket, now) {
		t.Fatal("ticket must work exactly once")
	}
}
