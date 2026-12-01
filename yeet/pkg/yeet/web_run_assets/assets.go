// Copyright (c) 2026 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style license in the LICENSE file.

// Package webassets shares the pinned libghostty browser runtime with the host dashboard.
package webassets

import "embed"

// Ghostty contains the JavaScript renderer and its matching WASM module.
//
//go:embed ghostty-web.js ghostty-vt.wasm
var Ghostty embed.FS
