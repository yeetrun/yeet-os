// Copyright (c) 2026 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style license in the LICENSE file.

package main

import (
	"context"
	"regexp"
	"strconv"
	"strings"
)

type jobSchedule struct {
	Calendar  []string `json:"calendar,omitempty"`
	Timer     string   `json:"timer,omitempty"`
	Job       string   `json:"job,omitempty"`
	Next      int64    `json:"next,omitempty"`
	Triggered int64    `json:"triggered,omitempty"`
	Finished  int64    `json:"finished,omitempty"`
	Result    string   `json:"result,omitempty"`
}

func readJobSchedule(ctx context.Context, name string) *jobSchedule {
	const fields = "Id,LoadState,ActiveState,SubState,TimersCalendar,NextElapseUSecRealtime,LastTriggerUSec,ExecMainExitTimestamp,Result"
	out, _ := command(ctx, "systemctl", "show", "--timestamp=unix", "--property="+fields, "--", name+".timer", name+".service")
	return parseJobSchedule(name, out)
}

var calendarExpression = regexp.MustCompile(`OnCalendar=([^;}]+)`)

func unitTime(v string) int64 {
	seconds, _, _ := strings.Cut(strings.TrimPrefix(v, "@"), ".")
	at, _ := strconv.ParseInt(seconds, 10, 64)
	return at
}

func parseJobSchedule(name, text string) *jobSchedule {
	s := &jobSchedule{}
	for block := range strings.SplitSeq(strings.TrimSpace(text), "\n\n") {
		props := map[string]string{}
		for line := range strings.SplitSeq(block, "\n") {
			k, v, _ := strings.Cut(line, "=")
			if k == "TimersCalendar" {
				props[k] += v + "\n"
			} else {
				props[k] = v
			}
		}
		if props["LoadState"] != "loaded" {
			continue
		}
		switch props["Id"] {
		case name + ".timer":
			s.Timer = props["SubState"]
			s.Next = unitTime(props["NextElapseUSecRealtime"])
			s.Triggered = unitTime(props["LastTriggerUSec"])
			for _, m := range calendarExpression.FindAllStringSubmatch(props["TimersCalendar"], -1) {
				s.Calendar = append(s.Calendar, strings.TrimSpace(m[1]))
			}
		case name + ".service":
			s.Job = props["ActiveState"]
			s.Finished = unitTime(props["ExecMainExitTimestamp"])
			// Idle oneshots may report Result=success before any recorded invocation.
			if s.Finished > 0 || s.Job == "failed" {
				s.Result = props["Result"]
			}
		}
	}
	return s
}
