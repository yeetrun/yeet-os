// Copyright (c) 2026 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style license in the LICENSE file.

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"tailscale.com/atomicfile"
	"tailscale.com/util/singleflight"
)

const iconSource = "https://raw.githubusercontent.com/homarr-labs/dashboard-icons/main/"

var iconSlug = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,127}$`)

// Names are matched locally. Only catalogued public filenames leave the host.
type iconLibrary struct {
	dir, source string
	client      *http.Client
	mu          sync.Mutex
	names       map[string]string // public names and aliases mapped to asset filenames
	checkAfter  time.Time
	loads       singleflight.Group[string, []byte]
}

func (lib *iconLibrary) fetch(ctx context.Context, path string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, lib.source+path, nil)
	if err != nil {
		return nil, err
	}
	res, err := lib.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer closeResource(res.Body)
	if res.StatusCode != http.StatusOK {
		return nil, errors.New(res.Status)
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if int64(len(body)) > limit {
		return nil, errors.New("icon resource too large")
	}
	return body, err
}

func addIconAlias(names map[string]string, alias, name string) {
	key := strings.Join(strings.Fields(strings.ToLower(alias)), "-")
	if !iconSlug.MatchString(key) {
		return
	}
	if previous, ok := names[key]; !ok {
		names[key] = name
	} else if previous != key && previous != name {
		names[key] = "" // Conflicting aliases resolve to the runtime icon.
	}
}

func iconFiles(treeJSON []byte) (map[string]string, error) {
	var tree struct {
		WebP []string `json:"webp"`
	}
	if err := json.Unmarshal(treeJSON, &tree); err != nil {
		return nil, err
	}
	names := make(map[string]string)
	for _, file := range tree.WebP {
		name, ok := strings.CutSuffix(file, ".webp")
		if ok && iconSlug.MatchString(name) {
			names[name] = name
		}
	}
	if len(names) == 0 {
		return nil, errors.New("empty icon catalog")
	}
	return names, nil
}

func parseIconCatalog(treeJSON, metadata []byte) (map[string]string, error) {
	names, err := iconFiles(treeJSON)
	if err != nil {
		return nil, err
	}
	var meta map[string]struct {
		Aliases []string `json:"aliases"`
	}
	if err := json.Unmarshal(metadata, &meta); err != nil {
		return nil, err
	}
	for name, entry := range meta {
		if names[name] != name {
			continue
		}
		if base, ok := strings.CutSuffix(name, "-alt"); ok {
			addIconAlias(names, base, name)
		}
		for _, alias := range entry.Aliases {
			addIconAlias(names, alias, name)
		}
	}
	for key, name := range names {
		if name == "" {
			delete(names, key)
		}
	}
	return names, nil
}

func (lib *iconLibrary) update(ctx context.Context) (map[string]string, error) {
	tree, err := lib.fetch(ctx, "tree.json", 2<<20)
	if err != nil {
		return nil, err
	}
	meta, err := lib.fetch(ctx, "metadata.json", 4<<20)
	if err != nil {
		return nil, err
	}
	return parseIconCatalog(tree, meta)
}

func (lib *iconLibrary) catalog(ctx context.Context) map[string]string {
	lib.mu.Lock()
	defer lib.mu.Unlock()
	if time.Now().Before(lib.checkAfter) {
		return lib.names
	}
	path := filepath.Join(lib.dir, "catalog.json")
	if lib.names == nil {
		if raw, err := os.ReadFile(path); err == nil {
			var cached map[string]string
			if json.Unmarshal(raw, &cached) == nil && len(cached) > 0 {
				lib.names = cached
				if info, err := os.Stat(path); err == nil && time.Since(info.ModTime()) < 24*time.Hour {
					lib.checkAfter = info.ModTime().Add(24 * time.Hour)
					return lib.names
				}
			}
		}
	}
	lib.checkAfter = time.Now().Add(5 * time.Minute)
	names, err := lib.update(ctx)
	if err != nil {
		return lib.names
	}
	lib.names = names
	lib.checkAfter = time.Now().Add(24 * time.Hour)
	raw, _ := json.Marshal(names)
	if err := atomicfile.WriteFile(path, raw, 0600); err != nil {
		log.Printf("cache icon catalog: %v", err)
	}
	return names
}

func isWebP(body []byte) bool {
	return len(body) >= 12 && string(body[:4]) == "RIFF" && string(body[8:12]) == "WEBP"
}

func (lib *iconLibrary) image(ctx context.Context, file string) ([]byte, error) {
	path := filepath.Join(lib.dir, file)
	cached, _ := os.ReadFile(path)
	if len(cached) > 0 {
		if info, err := os.Stat(path); err == nil && time.Since(info.ModTime()) < 30*24*time.Hour {
			return cached, nil
		}
	}
	body, err := lib.fetch(ctx, "webp/"+file, 1<<20)
	if err == nil && !isWebP(body) {
		err = errors.New("invalid WebP icon")
	}
	if err != nil {
		if len(cached) > 0 {
			return cached, nil
		}
		return nil, err
	}
	if err := atomicfile.WriteFile(path, body, 0600); err != nil {
		return nil, err
	}
	return body, nil
}

func (lib *iconLibrary) serve(w http.ResponseWriter, r *http.Request) {
	file := r.PathValue("name")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	names := lib.catalog(r.Context())
	if len(names) == 0 {
		http.Error(w, "Icon catalog unavailable", http.StatusServiceUnavailable)
		return
	}
	if file == "catalog.json" {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "private, max-age=3600")
		_ = json.NewEncoder(w).Encode(names)
		return
	}
	name, ok := strings.CutSuffix(file, ".webp")
	if !ok || !iconSlug.MatchString(name) || names[name] != name {
		http.NotFound(w, r)
		return
	}
	data, err, _ := lib.loads.Do(file, func() ([]byte, error) { return lib.image(context.WithoutCancel(r.Context()), file) })
	if err != nil {
		http.Error(w, "Icon unavailable", http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "image/webp")
	w.Header().Set("Cache-Control", "private, max-age=86400")
	http.ServeContent(w, r, file, time.Time{}, bytes.NewReader(data))
}
