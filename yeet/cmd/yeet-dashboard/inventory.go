// Copyright (c) 2026 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/yeetrun/yeet/pkg/serviceid"
	"golang.org/x/sync/errgroup"
)

func (d *dashboard) inventoryLoop(ctx context.Context, ready chan<- struct{}) {
	for ctx.Err() == nil {
		update, cancel := context.WithTimeout(ctx, 90*time.Second)
		err := d.collectInventory(update)
		cancel()
		if err == nil && ready != nil {
			close(ready)
			ready = nil
		}
		if err != nil && ctx.Err() == nil {
			log.Printf("service inventory: %v", err)
		}
		delay := time.Minute
		if err != nil {
			delay = 5 * time.Second
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		case <-d.refresh:
		}
	}
}

func peerNames(ctx context.Context) map[string]string {
	text, _ := command(ctx, "tailscale", "status", "--json")
	var status struct {
		Peer map[string]struct{ ID, DNSName string }
	}
	names := map[string]string{}
	if json.Unmarshal([]byte(text), &status) == nil {
		for _, peer := range status.Peer {
			names[peer.ID] = strings.TrimSuffix(peer.DNSName, ".")
		}
	}
	return names
}

// Only offer an HTTPS link when that service's actual tailnet peer serves HTTP.
var appProbe = &http.Client{Timeout: 1500 * time.Millisecond, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func discoverApp(ctx context.Context, client *http.Client, name string) string {
	if name == "" {
		return ""
	}
	address := "https://" + name
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, address, nil)
	if err != nil {
		return ""
	}
	resp, err := client.Do(req)
	if err != nil {
		return ""
	}
	closeResource(resp.Body)
	if resp.StatusCode >= 500 || resp.StatusCode == 404 {
		return ""
	}
	return address
}
func (d *dashboard) collectInventory(ctx context.Context) error {
	var list []service
	if err := d.rpc.Call(ctx, "catch.ServicesList", nil, &list); err != nil {
		return err
	}
	storage := collectStorage(ctx)
	sizes := storage.datasetSizes()
	peers := peerNames(ctx)
	group, gctx := errgroup.WithContext(ctx)
	group.SetLimit(4)
	for i := range list {
		group.Go(func() error {
			s := &list[i]
			if serviceid.Validate(s.Name) != nil {
				return nil
			}
			info, err := d.rpc.ServiceInfo(gctx, s.Name)
			if err != nil {
				s.Info.Status.Error = err.Error()
				return nil
			}
			s.Info = info.Info
			if s.Info.DataType == "cron" {
				s.Schedule = readJobSchedule(gctx, s.Name)
			}
			if n, ok := sizes[s.Info.Paths.ServiceRootZFS]; ok {
				s.Storage = &n
			}
			if ts := s.Info.Network.Tailscale; ts != nil {
				s.URL = discoverApp(gctx, appProbe, peers[ts.StableID])
			}
			return nil
		})
	}
	if err := group.Wait(); err != nil {
		return err
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	d.mu.Lock()
	d.services = list
	d.storage = storage
	d.inventoryTime = time.Now().Unix()
	d.mu.Unlock()
	return nil
}
