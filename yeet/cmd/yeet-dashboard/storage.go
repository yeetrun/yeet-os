// Copyright (c) 2026 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style license in the LICENSE file.

package main

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
)

type volume struct {
	Kind   string `json:"kind"`
	Name   string `json:"name"`
	Mount  string `json:"mount,omitempty"`
	Detail string `json:"detail,omitempty"`
	Size   int64  `json:"size"`
	Used   *int64 `json:"used,omitempty"`
	Free   *int64 `json:"free,omitempty"`
}
type storageInventory struct {
	Volumes     []volume `json:"volumes"`
	Unavailable []string `json:"unavailable,omitempty"`
}

func (s *storageInventory) zfs(ctx context.Context, pool bool) {
	tool, kind, args := "zfs", "dataset", []string{"list", "-Hp", "-t", "filesystem,volume", "-o", "name,used,avail,mountpoint"}
	if pool {
		tool, kind, args = "zpool", "pool", []string{"list", "-Hp", "-o", "name,alloc,free,health"}
	}
	raw, err := command(ctx, tool, args...)
	if err != nil {
		s.Unavailable = append(s.Unavailable, tool)
		return
	}
	for line := range strings.SplitSeq(raw, "\n") {
		fields := strings.Split(line, "\t")
		if len(fields) != 4 {
			continue
		}
		used, e1 := strconv.ParseInt(fields[1], 10, 64)
		free, e2 := strconv.ParseInt(fields[2], 10, 64)
		if e1 != nil || e2 != nil {
			continue
		}
		v := volume{Kind: kind, Name: fields[0], Size: used + free, Used: &used, Free: &free}
		if pool {
			v.Detail = fields[3]
		} else {
			v.Mount = fields[3]
		}
		s.Volumes = append(s.Volumes, v)
	}
}

func (s *storageInventory) mounts(ctx context.Context) {
	raw, err := command(ctx, "findmnt", "--json", "--bytes", "--list", "--real", "-o", "SOURCE,TARGET,FSTYPE,SIZE,USED,AVAIL,FSROOT")
	var data struct {
		Filesystems []struct {
			Source, Target, Fstype, Fsroot string
			Size                           int64
			Used, Avail                    *int64
		}
	}
	if err != nil || json.Unmarshal([]byte(raw), &data) != nil {
		s.Unavailable = append(s.Unavailable, "mounted filesystems")
		return
	}
	for _, m := range data.Filesystems {
		if m.Target != "/" && (m.Fstype == "zfs" || m.Fsroot != "/" || m.Size == 0) {
			continue
		}
		s.Volumes = append(s.Volumes, volume{Kind: "mount", Name: m.Target, Mount: m.Source, Detail: m.Fstype, Size: m.Size, Used: m.Used, Free: m.Avail})
	}
}

func (s *storageInventory) devices(ctx context.Context) {
	raw, err := command(ctx, "lsblk", "--json", "--bytes", "--nodeps", "--exclude", "7,230", "--output", "NAME,SIZE,TYPE,MODEL")
	var data struct {
		Blockdevices []struct {
			Name, Type, Model string
			Size              int64
		}
	}
	if err != nil || json.Unmarshal([]byte(raw), &data) != nil {
		s.Unavailable = append(s.Unavailable, "block devices")
		return
	}
	for _, v := range data.Blockdevices {
		if v.Type == "disk" {
			s.Volumes = append(s.Volumes, volume{Kind: "disk", Name: v.Name, Size: v.Size, Detail: strings.TrimSpace(v.Model)})
		}
	}
}

func collectStorage(ctx context.Context) storageInventory {
	var s storageInventory
	s.mounts(ctx)
	s.zfs(ctx, true)
	s.zfs(ctx, false)
	s.devices(ctx)
	return s
}

func (storage storageInventory) datasetSizes() map[string]int64 {
	sizes := map[string]int64{}
	for _, v := range storage.Volumes {
		if v.Kind == "dataset" {
			sizes[v.Name] = *v.Used
		}
	}
	return sizes
}
