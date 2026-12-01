// Copyright (c) 2026 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"context"
	"math"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// This inventory describes the machine independently of the selected telemetry sample.
type hostHardware struct {
	Manufacturer string `json:"manufacturer,omitempty"`
	Family       string `json:"family,omitempty"`
	Product      string `json:"product,omitempty"`
	Firmware     string `json:"firmware,omitempty"`
	Architecture string `json:"architecture"`
	Processor    string `json:"processor,omitempty"`
	Cores        int    `json:"cores,omitempty"`
	LogicalCPUs  int    `json:"logicalCPUs,omitempty"`
	UsableRAM    int64  `json:"usableRAM,omitempty"`
}

func readHostHardware(root string) hostHardware {
	dmi := func(key string) string { return fileText(filepath.Join(root, "sys/class/dmi/id", key)) }
	product := dmi("product_name")
	if product == "" {
		product = strings.TrimRight(fileText(filepath.Join(root, "sys/firmware/devicetree/base/model")), "\x00")
	}
	// SMT siblings report the same core_cpus_list, including across multi-socket machines.
	paths, _ := filepath.Glob(filepath.Join(root, "sys/devices/system/cpu/cpu[0-9]*/topology/core_cpus_list"))
	cores := map[string]bool{}
	for _, path := range paths {
		if siblings := fileText(path); siblings != "" {
			cores[siblings] = true
		}
	}
	var cpu counters
	_ = readHostCPU(&cpu, fileText(filepath.Join(root, "proc/stat")))
	return hostHardware{
		Manufacturer: dmi("sys_vendor"), Family: dmi("product_family"), Product: product,
		Firmware: dmi("bios_version"), Architecture: runtime.GOARCH, Processor: cpuModel(root),
		Cores: len(cores), LogicalCPUs: cpu.cores, UsableRAM: numbers(filepath.Join(root, "proc/meminfo"))["MemTotal"] * 1024,
	}
}

// udev's DMI properties expose DIMM sizes without granting access to raw firmware tables.
func installedMemory(parent context.Context) int64 {
	ctx, cancel := context.WithTimeout(parent, 2*time.Second)
	defer cancel()
	props, err := command(ctx, "udevadm", "info", "--query=property", "--path=/sys/devices/virtual/dmi/id")
	if err != nil {
		return 0
	}
	return moduleCapacity(props)
}

func moduleCapacity(props string) int64 {
	var total int64
	for line := range strings.SplitSeq(props, "\n") {
		key, value, _ := strings.Cut(line, "=")
		slot, field, ok := strings.Cut(strings.TrimPrefix(key, "MEMORY_DEVICE_"), "_")
		if !strings.HasPrefix(key, "MEMORY_DEVICE_") || !ok || field != "SIZE" {
			continue
		}
		if _, err := strconv.ParseUint(slot, 10, 16); err != nil {
			continue
		}
		size, err := strconv.ParseInt(value, 10, 64)
		if err != nil || size < 0 || size > math.MaxInt64-total {
			return 0
		}
		total += size
	}
	return total
}

func cpuUsage(prev, cur [10]int64) (*float64, map[string]float64) {
	if prev == [10]int64{} {
		return nil, nil
	}
	var d [10]int64
	var total int64
	for i := range cur {
		// Linux permits iowait to decrease. A backwards counter isn't a measured interval.
		if cur[i] < prev[i] {
			return nil, nil
		}
		d[i] = cur[i] - prev[i]
		if i < 8 {
			total += d[i]
		}
	}
	if total == 0 {
		return nil, nil
	}
	// Guest ticks are already included in user and nice.
	guest := min(d[8]+d[9], d[0]+d[1])
	parts := map[string]float64{}
	for key, ticks := range map[string]int64{"user": d[0] + d[1] - guest, "system": d[2], "guest": guest, "interrupt": d[5] + d[6], "steal": d[7], "wait": d[4], "idle": d[3]} {
		parts[key] = 100 * float64(ticks) / float64(total)
	}
	busy := 100 * float64(total-d[3]-d[4]) / float64(total)
	return &busy, parts
}

func loadAverage(text string) []float64 {
	f := strings.Fields(text)
	if len(f) < 3 {
		return nil
	}
	values := make([]float64, 3)
	for i := range values {
		n, err := strconv.ParseFloat(f[i], 64)
		if err != nil || n < 0 || math.IsNaN(n) || math.IsInf(n, 0) {
			return nil
		}
		values[i] = n
	}
	return values
}

type ramUsage struct {
	Other int64 `json:"other"`
	Cache int64 `json:"cache"`
	ARC   int64 `json:"arc,omitempty"`
	Free  int64 `json:"free"`
}

func memoryUsage(mem map[string]int64, stats string) *ramUsage {
	total := mem["MemTotal"] * 1024
	free, ok := mem["MemFree"]
	if !ok || total <= 0 {
		return nil
	}
	r := ramUsage{Free: min(total, max(0, free*1024))}
	r.Cache = min(total-r.Free, max(0, (mem["Cached"]+mem["Buffers"]-mem["Shmem"])*1024))
	for line := range strings.SplitSeq(stats, "\n") {
		if !strings.HasPrefix(line, "size ") && !strings.HasPrefix(line, "size\t") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) == 3 {
			arc, err := strconv.ParseInt(fields[2], 10, 64)
			if err == nil {
				r.ARC = min(total-r.Free-r.Cache, max(0, arc))
			}
		}
		break
	}
	r.Other = total - r.Free - r.Cache - r.ARC
	return &r
}

type tempSensor struct {
	ID      string  `json:"id"`
	Device  string  `json:"device"`
	Label   string  `json:"label"`
	Celsius float64 `json:"celsius"`
}

func temperatures(root string) []tempSensor {
	paths, _ := filepath.Glob(filepath.Join(root, "sys/class/hwmon/hwmon*/temp*_input"))
	sensors := []tempSensor{}
	for _, path := range paths {
		dir := filepath.Dir(path)
		raw, err := number(path)
		if err != nil {
			continue
		}
		channel := strings.TrimSuffix(filepath.Base(path), "_input")
		label := fileText(filepath.Join(dir, channel+"_label"))
		chip := fileText(filepath.Join(dir, "name"))
		if chip == "" {
			continue
		}
		device, err := filepath.EvalSymlinks(filepath.Join(dir, "device"))
		if err != nil {
			resolved, _ := filepath.EvalSymlinks(dir)
			device = filepath.Dir(filepath.Dir(resolved))
		}
		display := filepath.Base(device)
		// NVMe controller numbering follows discovery order. Use the PCI location for pins.
		if chip == "nvme" && filepath.Base(filepath.Dir(device)) == "nvme" {
			device = filepath.Dir(filepath.Dir(device))
		}
		if display != chip {
			display = chip + " · " + display
		}
		if label == "" {
			label = channel
		}
		stable, _ := filepath.Rel(filepath.Join(root, "sys"), device)
		sensors = append(sensors, tempSensor{stable + "/" + chip + "/" + channel, display, label, float64(raw) / 1000})
	}
	return sensors
}
