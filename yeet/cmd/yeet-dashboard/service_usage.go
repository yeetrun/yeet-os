// Copyright (c) 2026 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"path/filepath"
	"strconv"
	"strings"

	"github.com/yeetrun/yeet/pkg/catchrpc"
)

type netCount struct{ in, out int64 }
type componentSample struct {
	reading
	Started  int64  `json:"started,omitempty"`
	Image    string `json:"image,omitempty"`
	In       *int64 `json:"in,omitempty"`
	Out      *int64 `json:"out,omitempty"`
	InBytes  *int64 `json:"inBytes,omitempty"`
	OutBytes *int64 `json:"outBytes,omitempty"`
	replicas int
}

func parseTraffic(in, out string) *netCount {
	rx, e := strconv.ParseInt(in, 10, 64)
	tx, e2 := strconv.ParseInt(out, 10, 64)
	if e != nil || e2 != nil || rx < 0 || tx < 0 {
		return nil
	}
	return &netCount{rx, tx}
}

func containerTraffic(text string) *netCount {
	var total *netCount
	for line := range strings.SplitSeq(text, "\n") {
		name, data, ok := strings.Cut(line, ":")
		if !ok || strings.TrimSpace(name) == "lo" {
			continue
		}
		f := strings.Fields(data)
		if len(f) < 16 {
			return nil
		}
		n := parseTraffic(f[0], f[8])
		if n == nil {
			return nil
		}
		if total == nil {
			total = &netCount{}
		}
		total.in += n.in
		total.out += n.out
	}
	return total
}

// The host transmits into a guest TAP and receives from it.
func vmTraffic(root string, vm *catchrpc.ServiceVM, key string) (*netCount, string) {
	if vm == nil || len(vm.Networks) == 0 {
		return nil, key
	}
	var total netCount
	for _, n := range vm.Networks {
		tap := n.HostTap
		if tap == "" || tap == "." || tap == ".." || filepath.Base(tap) != tap {
			return nil, key
		}
		dir := filepath.Join(root, tap)
		index := fileText(filepath.Join(dir, "ifindex"))
		c := parseTraffic(fileText(filepath.Join(dir, "statistics/tx_bytes")), fileText(filepath.Join(dir, "statistics/rx_bytes")))
		if index == "" || c == nil {
			return nil, key
		}
		key += "/" + index
		total.in += c.in
		total.out += c.out
	}
	return &total, key
}

func (g group) rate(prev, cur *counters) *netCount {
	if g.net == nil {
		return nil
	}
	cur.traffic[g.netKey] = *g.net
	last, ok := prev.traffic[g.netKey]
	seconds := cur.when.Sub(prev.when).Seconds()
	if !ok || seconds <= 0 || g.net.in < last.in || g.net.out < last.out {
		return nil
	}
	return &netCount{int64(float64(g.net.in-last.in) / seconds), int64(float64(g.net.out-last.out) / seconds)}
}

func mergeComponent(s componentSample, r reading, g group, prev, cur *counters) componentSample {
	s.reading = combine(s.reading, r)
	s.Started = max(s.Started, g.started)
	s.Image = g.image
	rate, total := g.rate(prev, cur), g.net
	if g.sharedNet {
		// Only the namespace owner contributes bytes to the service sum.
		// Keep the owner's missing rates (e.g. after restart) unknown.
		rate, total = &netCount{}, &netCount{}
	}
	s.In, s.Out = sumTraffic(s.In, s.Out, s.replicas, rate)
	s.InBytes, s.OutBytes = sumTraffic(s.InBytes, s.OutBytes, s.replicas, total)
	s.replicas++
	return s
}

// Missing a single replica makes the service total unknown.
func sumTraffic(in, out *int64, replicas int, value *netCount) (*int64, *int64) {
	if value == nil {
		return nil, nil
	}
	n := *value
	if replicas > 0 {
		if in == nil {
			return nil, nil
		}
		n.in += *in
		n.out += *out
	}
	return &n.in, &n.out
}
