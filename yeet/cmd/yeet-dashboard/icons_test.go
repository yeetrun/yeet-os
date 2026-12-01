// Copyright (c) 2026 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style license in the LICENSE file.

package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDynamicIconLibrary(t *testing.T) {
	const tree = `{"webp":["photo-app.webp","photo-viewer-alt.webp","../outside.webp"]}`
	const meta = `{"photo-app":{"aliases":["Photo Gallery","both"]},"photo-viewer-alt":{"aliases":["both","photo-app"]}}`
	const image = "RIFF\x10\x00\x00\x00WEBPexample"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/tree.json":
			_, _ = io.WriteString(w, tree)
		case "/metadata.json":
			_, _ = io.WriteString(w, meta)
		case "/webp/photo-app.webp":
			_, _ = io.WriteString(w, image)
		default:
			t.Errorf("unexpected upstream request %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	dir := t.TempDir()
	library := func() *iconLibrary {
		return &iconLibrary{dir: dir, source: upstream.URL + "/", client: upstream.Client()}
	}
	lib := library()
	get := func(name string) (string, int) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/dashboard/icons/"+name, nil)
		req.SetPathValue("name", name)
		w := httptest.NewRecorder()
		lib.serve(w, req)
		return w.Body.String(), w.Code
	}
	catalog, code := get("catalog.json")
	if code != 200 || !strings.Contains(catalog, `"photo-gallery":"photo-app"`) || !strings.Contains(catalog, `"photo-viewer":"photo-viewer-alt"`) || strings.Contains(catalog, "both") || strings.Contains(catalog, "outside") {
		t.Fatal(code, catalog)
	}
	if _, code := get("private-service.webp"); code != 404 {
		t.Fatal(code)
	}
	if got, code := get("photo-app.webp"); code != 200 || got != image {
		t.Fatal(code, got)
	}
	upstream.Close()
	// Offline startup with an expired catalog must still serve the saved match and artwork.
	yesterday := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(filepath.Join(dir, "catalog.json"), yesterday, yesterday); err != nil {
		t.Fatal(err)
	}
	oldImage := time.Now().Add(-31 * 24 * time.Hour)
	if err := os.Chtimes(filepath.Join(dir, "photo-app.webp"), oldImage, oldImage); err != nil {
		t.Fatal(err)
	}
	lib = library()
	if got, code := get("photo-app.webp"); code != 200 || got != image {
		t.Fatal(code, got)
	}
}

func FuzzIconCatalog(f *testing.F) {
	f.Add(`{"webp":["example.webp","../escape.webp"]}`, `{"example":{"aliases":["Example App"]}}`)
	f.Fuzz(func(t *testing.T, tree, meta string) {
		matches, err := parseIconCatalog([]byte(tree), []byte(meta))
		if err != nil {
			return
		}
		for key, name := range matches {
			if !iconSlug.MatchString(key) || !iconSlug.MatchString(name) || matches[name] != name {
				t.Fatalf("invalid mapping %q to %q", key, name)
			}
		}
	})
}
