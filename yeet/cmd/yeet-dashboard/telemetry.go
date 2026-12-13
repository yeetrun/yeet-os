// Copyright (c) 2026 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/boldsoftware/sqlite"
	"github.com/yeetrun/yeet/pkg/catchrpc"
	"github.com/yeetrun/yeet/pkg/serviceid"
	"golang.org/x/sys/unix"
)

const interval = 15 * time.Second

type reading struct {
	CPU    *float64 `json:"cpu"`
	Memory *int64   `json:"memory"`
}
type point struct {
	Interfaces   json.RawMessage `json:"interfaces,omitempty"`
	Receive      *float64        `json:"receive,omitempty"`
	Send         *float64        `json:"send,omitempty"`
	Interface    *string         `json:"interface,omitempty"`
	Temperatures json.RawMessage `json:"temperatures,omitempty"`
	InBytes      *int64          `json:"inBytes,omitempty"`
	OutBytes     *int64          `json:"outBytes,omitempty"`
	In           *int64          `json:"in,omitempty"`
	Out          *int64          `json:"out,omitempty"`
	At           int64           `json:"at"`
	CPUTime      json.RawMessage `json:"cpuTime,omitempty"`
	RAM          json.RawMessage `json:"ram,omitempty"`
	reading
}
type tick struct {
	reading
	Details any
}
type hostDetails struct {
	Interfaces map[string][2]*float64 `json:"interfaces,omitempty"`
	Capacity   int64                  `json:"capacity"`
	CPUs       int                    `json:"cpus"`
	Model      string                 `json:"model"`
	Disk       *float64               `json:"disk"`
	Sensors    []tempSensor           `json:"sensors"`
	CPUTime    map[string]float64     `json:"cpuTime,omitempty"`
	RAM        *ramUsage              `json:"ram,omitempty"`
	Load       []float64              `json:"load,omitempty"`
	Receive    *float64               `json:"receive"`
	Send       *float64               `json:"send"`
	Network    *float64               `json:"network"`
	Interface  string                 `json:"interface"`
}
type counters struct {
	cpu     [10]int64
	links   map[string]netCount
	cores   int
	when    time.Time
	groups  map[string]int64
	traffic map[string]netCount
}

func fileText(path string) string { b, _ := os.ReadFile(path); return strings.TrimSpace(string(b)) }
func numbers(path string) map[string]int64 {
	m := map[string]int64{}
	for line := range strings.SplitSeq(fileText(path), "\n") {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		n, err := strconv.ParseInt(f[1], 10, 64)
		if err == nil {
			m[strings.TrimSuffix(f[0], ":")] = n
		}
	}
	return m
}
func number(path string) (int64, error) { return strconv.ParseInt(fileText(path), 10, 64) }
func hostReading(root string, prev, cur *counters) (tick, error) {
	if err := readHostCPU(cur, fileText(filepath.Join(root, "proc/stat"))); err != nil {
		return tick{}, err
	}
	mem := numbers(filepath.Join(root, "proc/meminfo"))
	capacity := mem["MemTotal"] * 1024
	used := capacity - mem["MemAvailable"]*1024
	h := hostDetails{CPUs: cur.cores, Capacity: capacity}
	r := reading{}
	if capacity > 0 && mem["MemAvailable"] > 0 {
		r.Memory = &used
	}
	r.CPU, h.CPUTime = cpuUsage(prev.cpu, cur.cpu)
	h.RAM = memoryUsage(mem, fileText(filepath.Join(root, "proc/spl/kstat/zfs/arcstats")))
	h.Load = loadAverage(fileText(filepath.Join(root, "proc/loadavg")))
	h.Model = cpuModel(root)
	h.Disk = rootDiskUsage()
	h.Sensors = temperatures(root)
	h.Interfaces = interfaceRates(root, prev, cur)
	h.Interface = defaultInterface(root, h.Interfaces)
	primary := h.Interfaces[h.Interface]
	h.Receive, h.Send = primary[0], primary[1]
	if h.Receive != nil && h.Send != nil {
		n := *h.Receive + *h.Send
		h.Network = &n
	}
	return tick{r, h}, nil
}

type group struct {
	service, part, path string
	started             int64
	image               string
	netKey              string
	net                 *netCount
	sharedNet           bool
}

func activeGroups(ctx context.Context, services []service) []group {
	var groups []group
	wanted := map[string]bool{}
	units := map[string]string{}
	vms := map[string]*catchrpc.ServiceVM{}
	args := []string{"show", "--timestamp=unix", "-p", "Id,ControlGroup,ActiveState,ActiveEnterTimestamp,IPAccounting,IPIngressBytes,IPEgressBytes", "--"}
	for _, s := range services {
		if serviceid.Validate(s.Name) != nil {
			continue
		}
		wanted[s.Name] = true
		if s.Type != "docker-compose" {
			unit := s.Name + ".service"
			if s.Type == "vm" {
				unit = "yeet-vm-" + unit
				vms[s.Name] = s.Info.VM
			}
			args = append(args, unit)
			units[unit] = s.Name
		}
	}
	if len(units) > 0 {
		txt, _ := command(ctx, "systemctl", args...)
		groups = unitGroups(txt, units, vms)
	}
	return append(groups, dockerGroups(ctx, wanted)...)
}
func unitGroups(txt string, units map[string]string, vms map[string]*catchrpc.ServiceVM) []group {
	var groups []group
	for block := range strings.SplitSeq(strings.TrimSpace(txt), "\n\n") {
		props := map[string]string{}
		for line := range strings.SplitSeq(block, "\n") {
			k, v, _ := strings.Cut(line, "=")
			props[k] = v
		}
		name, path := units[props["Id"]], props["ControlGroup"]
		if name == "" || path == "" {
			continue
		}
		started, _ := strconv.ParseInt(strings.TrimPrefix(props["ActiveEnterTimestamp"], "@"), 10, 64)
		g := group{service: name, part: name, path: path}
		if props["ActiveState"] == "active" {
			g.started = started
			g.netKey = props["Id"] + "/" + props["ActiveEnterTimestamp"]
			if vm, isVM := vms[name]; isVM {
				g.net, g.netKey = vmTraffic("/sys/class/net", vm, g.netKey)
			} else if props["IPAccounting"] == "yes" {
				g.net = parseTraffic(props["IPIngressBytes"], props["IPEgressBytes"])
			}
		}
		groups = append(groups, g)
	}
	return groups
}
func dockerGroups(ctx context.Context, wanted map[string]bool) []group {
	ids, err := command(ctx, "docker", "ps", "-q")
	if err != nil || strings.TrimSpace(ids) == "" {
		return nil
	}
	inspect := []string{"inspect", "--format", `{{.State.Pid}} {{index .Config.Labels "com.docker.compose.project"}} {{index .Config.Labels "com.docker.compose.service"}} {{.State.StartedAt}} {{.Config.Image}} {{.HostConfig.NetworkMode}} {{printf "%q" .NetworkSettings.SandboxKey}} {{.Id}} {{.Name}}`}
	text, _ := command(ctx, "docker", append(inspect, strings.Fields(ids)...)...)
	return dockerUsage("/proc", text, wanted)
}

func dockerUsage(proc, text string, wanted map[string]bool) []group {
	var members []*dockerMember
	containers := map[string]*dockerMember{}
	for line := range strings.SplitSeq(text, "\n") {
		c, ok := parseDockerMember(line)
		if !ok || !wanted[c.service] {
			continue
		}
		dir := filepath.Join(proc, c.pid)
		path, ok := strings.CutPrefix(fileText(filepath.Join(dir, "cgroup")), "0::")
		if !ok || !strings.HasPrefix(path, "/") {
			continue
		}
		c.path = path
		if c.netKey != "" {
			c.net = containerTraffic(fileText(filepath.Join(dir, "net/dev")))
		}
		containers[c.id], containers[c.name] = &c, &c
		members = append(members, &c)
	}
	// Docker may list a sidecar before the container whose network it joins.
	groups := make([]group, len(members))
	for i, c := range members {
		groups[i] = c.group
		if c.target != "" {
			groups[i].sharedNet = c.sharesMeasuredNetwork(containers)
		}
	}
	return groups
}

type dockerMember struct {
	group
	id, name, pid, target string
}

func (c dockerMember) sharesMeasuredNetwork(containers map[string]*dockerMember) bool {
	target := c.target
	// Follow chained joins, bounding the walk even for cyclic references.
	for range containers {
		owner := containers[strings.TrimPrefix(target, "/")]
		if owner == nil || owner.service != c.service {
			return false
		}
		if owner.target == "" {
			return owner.net != nil
		}
		target = owner.target
	}
	return false
}

func parseDockerMember(line string) (dockerMember, bool) {
	f := strings.Fields(line)
	if len(f) != 9 || !strings.HasPrefix(f[1], "catch-") {
		return dockerMember{}, false
	}
	if pid, err := strconv.Atoi(f[0]); err != nil || pid <= 0 {
		return dockerMember{}, false
	}
	started, _ := time.Parse(time.RFC3339Nano, f[3])
	c := dockerMember{pid: f[0], id: f[7], name: strings.TrimPrefix(f[8], "/")}
	c.service, c.part, c.image = strings.TrimPrefix(f[1], "catch-"), f[2], f[4]
	if !started.IsZero() {
		c.started = started.Unix()
	}
	sandbox, _ := strconv.Unquote(f[6])
	if target, joined := strings.CutPrefix(f[5], "container:"); joined {
		c.target = target
	} else if sandbox != "" && f[5] != "host" {
		c.netKey = sandbox + "/" + f[3]
	}
	return c, true
}
func combine(a, b reading) reading {
	if b.CPU != nil {
		n := *b.CPU
		if a.CPU != nil {
			n += *a.CPU
		}
		a.CPU = &n
	}
	if b.Memory != nil {
		n := *b.Memory
		if a.Memory != nil {
			n += *a.Memory
		}
		a.Memory = &n
	}
	return a
}
func (d *dashboard) takeSample(ctx context.Context, prev, cur *counters) error {
	d.mu.RLock()
	services := d.services
	d.mu.RUnlock()
	groups := activeGroups(ctx, services)
	cur.when = time.Now()
	host, err := hostReading("/", prev, cur)
	if err != nil {
		return err
	}
	cur.traffic = map[string]netCount{}
	ticks := map[string]tick{"": host}
	for _, s := range services {
		ticks[s.Name] = tick{Details: map[string]componentSample{}}
	}
	for _, g := range groups {
		r := groupReading(filepath.Join("/sys/fs/cgroup", g.path), prev, cur)
		t := ticks[g.service]
		t.reading = combine(t.reading, r)
		parts := t.Details.(map[string]componentSample)
		parts[g.part] = mergeComponent(parts[g.part], r, g, prev, cur)
		ticks[g.service] = t
	}
	// This initial pass seeds the cumulative counters. Only measured intervals enter history.
	if prev.when.IsZero() {
		return nil
	}
	return d.saveTick(ctx, cur.when.Unix(), ticks)
}
func (d *dashboard) saveTick(ctx context.Context, at int64, ticks map[string]tick) error {
	return d.db.Tx(ctx, func(_ context.Context, tx *sqlite.Tx) error {
		for name, t := range ticks {
			detail, err := json.Marshal(t.Details)
			if err != nil {
				return err
			}
			if _, err = tx.Exec("INSERT OR REPLACE INTO samples VALUES (?,?,?,?,?)", name, at, t.CPU, t.Memory, string(detail)); err != nil {
				return err
			}
		}
		_, err := tx.Exec("DELETE FROM samples WHERE at<=?", at-86400)
		return err
	})
}
func (d *dashboard) telemetry(ctx context.Context, inventoryReady <-chan struct{}) {
	select {
	case <-ctx.Done():
		return
	case <-inventoryReady:
	}
	timer := time.NewTimer(0)
	defer timer.Stop()
	var prev counters
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		started := time.Now()
		delay := interval
		cur := counters{groups: map[string]int64{}}
		tick, cancel := context.WithTimeout(ctx, 12*time.Second)
		err := d.takeSample(tick, &prev, &cur)
		cancel()
		if err != nil {
			log.Printf("sample: %v", err)
		} else {
			if prev.when.IsZero() {
				delay = time.Second
			}
			prev = cur
		}
		timer.Reset(max(0, delay-time.Since(started)))
	}
}

// A partial component sum would understate the service's network usage.
func serviceTrafficSQL(field string) string {
	v := "json_extract(value,'$." + field + "')"
	return "(SELECT CASE WHEN count(*)=count(" + v + ") THEN sum(" + v + ") END FROM json_each(samples.details))"
}

// The first six columns describe resource usage. Only host rows also carry
// interface readings and the requested temperature channels.
func historyColumns(name string, sensorIDs, interfaces []string) (string, []any) {
	if name != "" {
		return "NULL,NULL," + serviceTrafficSQL("in") + "," + serviceTrafficSQL("out") + "," + serviceTrafficSQL("inBytes") + "," + serviceTrafficSQL("outBytes") + ",NULL,NULL,NULL,NULL,NULL", nil
	}
	const host = "json_extract(details,'$.cpuTime'),json_extract(details,'$.ram'),NULL,NULL,NULL,NULL,json_extract(details,'$.receive'),json_extract(details,'$.send'),json_extract(details,'$.interface'),"
	temps, links := "NULL", "NULL"
	var args []any
	if len(sensorIDs) > 0 {
		pins, _ := json.Marshal(sensorIDs)
		temps = `(SELECT json_group_object(pin.key,json_extract(sensor.value,'$.celsius'))
            FROM json_each(?) pin JOIN json_each(samples.details,'$.sensors') sensor
            ON json_extract(sensor.value,'$.id')=pin.value)`
		args = append(args, string(pins))
	}
	if len(interfaces) > 0 {
		pins, _ := json.Marshal(interfaces)
		links = `(SELECT json_group_object(key,json(value)) FROM json_each(samples.details,'$.interfaces')
            WHERE key IN (SELECT value FROM json_each(?)))`
		args = append(args, string(pins))
	}
	return host + temps + "," + links, args
}

func historyRange(span, until string) (int64, int64, error) {
	period := map[string]int64{"3m": 180, "1h": 3600, "24h": 86400}[span]
	if period == 0 {
		return 0, 0, fmt.Errorf("unknown time range")
	}
	now := time.Now().Unix()
	end := now
	if value := until; value != "" {
		anchor, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			return 0, 0, err
		}
		end = max(now-86400, min(now, anchor))
	}
	return end - period, end, nil
}

func (d *dashboard) history(r *http.Request) (any, error) {
	q := r.URL.Query()
	name := q.Get("name")
	if name != "" {
		if err := serviceid.Validate(name); err != nil {
			return nil, err
		}
	}
	start, end, err := historyRange(q.Get("range"), q.Get("end"))
	if err != nil {
		return nil, err
	}
	sensorIDs := q["sensor"]
	if len(sensorIDs) > 3 {
		return nil, fmt.Errorf("select up to three sensors")
	}
	interfaces := q["interface"]
	if len(interfaces) > 2 {
		return nil, fmt.Errorf("select up to two interfaces")
	}
	points := []point{}
	err = d.db.Rx(r.Context(), func(_ context.Context, rx *sqlite.Rx) error {
		columns, args := historyColumns(name, sensorIDs, interfaces)
		args = append(args, name, start, end)
		rows, err := rx.Query("SELECT at,cpu,memory,"+columns+" FROM samples WHERE name=? AND at BETWEEN ? AND ? ORDER BY at", args...)
		if err != nil {
			return err
		}
		defer closeResource(rows)
		for rows.Next() {
			var p point
			var cpu, ram, temps, links []byte
			if err := rows.Scan(&p.At, &p.CPU, &p.Memory, &cpu, &ram, &p.In, &p.Out, &p.InBytes, &p.OutBytes, &p.Receive, &p.Send, &p.Interface, &temps, &links); err != nil {
				return err
			}
			p.CPUTime, p.RAM, p.Temperatures, p.Interfaces = cpu, ram, temps, links
			points = append(points, p)
		}
		return rows.Err()
	})
	return map[string]any{"start": start, "end": end, "points": points}, err
}
func (d *dashboard) sample(r *http.Request) (any, error) {
	at := int64(0)
	v := r.URL.Query().Get("at")
	if v != "" {
		var err error
		at, err = strconv.ParseInt(v, 10, 64)
		if err != nil {
			return nil, err
		}
	}
	values := map[string]any{}
	err := d.db.Rx(r.Context(), func(_ context.Context, rx *sqlite.Rx) error {
		if v == "" {
			if err := rx.QueryRow("SELECT at FROM samples WHERE name='' ORDER BY at DESC LIMIT 1").Scan(&at); err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					return nil
				}
				return err
			}
		}
		return readTick(rx, at, values)
	})
	return map[string]any{"at": at, "values": values}, err
}

func readHostCPU(cur *counters, text string) error {
	stat := strings.Split(text, "\n")
	ticks := strings.Fields(stat[0])
	if len(ticks) < 9 {
		return fmt.Errorf("missing /proc/stat CPU counters")
	}
	for i, v := range ticks[1:min(len(ticks), 11)] {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return err
		}
		cur.cpu[i] = n
	}
	for _, line := range stat[1:] {
		if strings.HasPrefix(line, "cpu") {
			cur.cores++
		}
	}
	return nil
}
func cpuModel(root string) string {
	for line := range strings.SplitSeq(fileText(filepath.Join(root, "proc/cpuinfo")), "\n") {
		k, v, _ := strings.Cut(line, ":")
		if strings.TrimSpace(k) == "model name" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
func rootDiskUsage() *float64 {
	var disk unix.Statfs_t
	if unix.Statfs("/", &disk) == nil && disk.Blocks > 0 {
		n := 100 * float64(disk.Blocks-disk.Bfree) / float64(disk.Blocks-disk.Bfree+disk.Bavail)
		return &n
	}
	return nil
}

// Read all link counters in one procfs snapshot. A recreated interface with
// the same name has a new ifindex and must start with a fresh baseline.
func interfaceRates(root string, prev, cur *counters) map[string][2]*float64 {
	rates := make(map[string][2]*float64)
	cur.links = make(map[string]netCount)
	elapsed := cur.when.Sub(prev.when).Seconds()
	for line := range strings.SplitSeq(fileText(filepath.Join(root, "proc/net/dev")), "\n") {
		name, fields, ok := strings.Cut(line, ":")
		name = strings.TrimSpace(name)
		f := strings.Fields(fields)
		if !ok || len(f) < 16 || name == "lo" {
			continue
		}
		count := parseTraffic(f[0], f[8])
		if count == nil {
			continue
		}
		rates[name] = [2]*float64{}
		index := fileText(filepath.Join(root, "sys/class/net", name, "ifindex"))
		if index == "" {
			continue
		}
		key := name + "/" + index
		cur.links[key] = *count
		if last, ok := prev.links[key]; ok && elapsed > 0 {
			rates[name] = [2]*float64{byteRate(count.in, last.in, elapsed), byteRate(count.out, last.out, elapsed)}
		}
	}
	return rates
}
func defaultInterface(root string, rates map[string][2]*float64) string {
	for line := range strings.SplitSeq(fileText(filepath.Join(root, "proc/net/route")), "\n") {
		f := strings.Fields(line)
		if len(f) >= 4 && f[1] == "00000000" {
			if _, ok := rates[f[0]]; ok {
				return f[0]
			}
		}
	}
	return ""
}
func byteRate(current, previous int64, seconds float64) *float64 {
	if current < previous {
		return nil
	}
	n := math.Round(float64(current-previous) / seconds)
	return &n
}

func groupReading(base string, prev, cur *counters) reading {
	r := reading{}
	cpu, ok := numbers(filepath.Join(base, "cpu.stat"))["usage_usec"]
	if ok {
		cur.groups[base] = cpu
		if last, ok := prev.groups[base]; ok && cpu >= last && cur.cores > 0 {
			v := math.Min(100, 100*float64(cpu-last)/1e6/cur.when.Sub(prev.when).Seconds()/float64(cur.cores))
			r.CPU = &v
		}
	}
	mem, err := number(filepath.Join(base, "memory.current"))
	if err == nil {
		v := max(int64(0), mem-numbers(filepath.Join(base, "memory.stat"))["inactive_file"])
		r.Memory = &v
	}
	return r
}

func readTick(rx *sqlite.Rx, at int64, values map[string]any) error {
	rows, err := rx.Query("SELECT name,cpu,memory,details FROM samples WHERE at=?", at)
	if err != nil {
		return err
	}
	defer closeResource(rows)
	for rows.Next() {
		var name, detail string
		var reading reading
		if err := rows.Scan(&name, &reading.CPU, &reading.Memory, &detail); err != nil {
			return err
		}
		values[name] = struct {
			CPU     *float64        `json:"cpu"`
			Memory  *int64          `json:"memory"`
			Details json.RawMessage `json:"details"`
		}{reading.CPU, reading.Memory, json.RawMessage(detail)}
	}
	return rows.Err()
}
