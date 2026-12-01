// Copyright (c) 2026 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style license in the LICENSE file.

package main

import "github.com/yeetrun/yeet/pkg/catchrpc"

// Older Catch versions sent a component snapshot without identifying the trigger.
func reportedComponents(data any) []catchrpc.ServiceComponentStatus {
	payload, _ := data.(map[string]any)
	components, _ := payload["components"].([]any)
	var result []catchrpc.ServiceComponentStatus
	for _, v := range components {
		item, _ := v.(map[string]any)
		name, _ := item["name"].(string)
		status, _ := item["status"].(string)
		if name != "" && status != "" {
			result = append(result, catchrpc.ServiceComponentStatus{Name: name, Status: status})
		}
	}
	return result
}

// A stop and a die notification can describe the same exit, in either order.
// Keep the transition and attach its exit code when the second event supplies it.
func mergeActivity(events []catchrpc.Event, e catchrpc.Event) bool {
	c := e.Change
	if c == nil || c.From != c.To || (c.Action != "stop" && c.Action != "die") {
		return false
	}
	prev := recentComponent(events, e)
	if prev == nil || prev.Change.To != c.To {
		return false
	}
	if c.ExitCode != nil {
		updated := *prev.Change
		updated.ExitCode = c.ExitCode
		prev.Change = &updated
	}
	return true
}

func recentComponent(events []catchrpc.Event, e catchrpc.Event) *catchrpc.Event {
	for i := len(events) - 1; i >= 0; i-- {
		prev := &events[i]
		if e.Time-prev.Time > 5000 {
			break
		}
		if prev.ServiceName != e.ServiceName {
			continue
		}
		if prev.Change == nil {
			break
		}
		if prev.Change.Name == e.Change.Name {
			return prev
		}
	}
	return nil
}

func (d *dashboard) recordActivity(e catchrpc.Event) {
	data := e.Data
	e.Data = nil // Configuration events may contain the entire service configuration.
	if e.Type == "ServiceStatusChanged" && e.Change == nil {
		reported := reportedComponents(data)
		if len(reported) == 0 {
			return
		}
		e.Data = reported
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if mergeActivity(d.events, e) {
		return
	}
	d.events = append(d.events, e)
	if len(d.events) > 100 {
		d.events = d.events[len(d.events)-100:]
	}
}
