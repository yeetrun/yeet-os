// Copyright (c) 2026 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/boldsoftware/sqlite"
)

// Only the visible working tail and current public reply are needed to resume a view.
type streamFrame struct {
	Turn       string `json:"turn"`
	Label      string `json:"label,omitempty"`
	Tail       string `json:"tail,omitempty"`
	Item       string `json:"item,omitempty"`
	Answer     string `json:"answer,omitempty"`
	Final      bool   `json:"final,omitempty"`
	revision   uint64
	commentary string
}

func (f *streamFrame) appendTail(text string) {
	if len(text) > 4096 {
		text = text[len(text)-4096:]
	}
	f.Tail += text
	if len(f.Tail) > 4096 {
		f.Tail = f.Tail[len(f.Tail)-4096:]
	}
}
func (f *streamFrame) itemStart(item object) {
	id, _ := item["id"].(string)
	switch item["type"] {
	case "commandExecution":
		f.Label = "Running command"
		cmd, _ := item["command"].(string)
		f.appendTail("\n$ " + cmd + "\n")
	case "fileChange":
		f.Label = "Editing files"
		f.appendTail("\nEditing files\n")
	case "mcpToolCall", "dynamicToolCall":
		tool, _ := item["tool"].(string)
		f.Label = "Calling tool"
		f.appendTail("\n" + tool + "\n")
	case "agentMessage":
		if item["phase"] == "commentary" {
			f.commentary = id
			f.appendTail("\n")
			return
		}
		f.Item = id
		f.Answer = ""
		f.Final = item["phase"] == "final_answer"
	}
}
func (c *connection) updateStream(method, id string, p object) {
	if id == "" {
		return
	}
	if method == "turn/started" {
		if c.frames == nil {
			c.frames = map[string]*streamFrame{}
		}
		turn, _ := p["turn"].(map[string]any)
		tid, _ := turn["id"].(string)
		c.frames[id] = &streamFrame{Turn: tid, revision: 1}
		return
	}
	f := c.frames[id]
	if f == nil {
		return
	}
	if method == "turn/completed" || method == "thread/closed" {
		delete(c.frames, id)
		return
	}
	f.apply(method, p)
}
func (f *streamFrame) apply(method string, p object) {
	delta, _ := p["delta"].(string)
	switch method {
	case "item/started":
		item, _ := p["item"].(map[string]any)
		f.itemStart(item)
	case "item/commandExecution/outputDelta", "item/reasoning/summaryTextDelta":
		if method == "item/reasoning/summaryTextDelta" {
			f.Label = "Working"
		}
		f.appendTail(delta)
	case "item/agentMessage/delta":
		f.messageDelta(p, delta)
	default:
		return
	}
	f.revision++
}

func (f *streamFrame) messageDelta(p object, delta string) {
	item, _ := p["itemId"].(string)
	if item == f.commentary {
		f.appendTail(delta)
	} else {
		if item != f.Item {
			f.Item = item
			f.Answer = ""
		}
		f.Answer += delta[:min(len(delta), (256<<10)-len(f.Answer))]
	}
}
func (s *chatServer) stream(w http.ResponseWriter, r *http.Request) {
	owner, id := r.Header.Get("X-Yeet-Owner"), r.URL.Query().Get("thread")
	var exists int
	err := s.db.Rx(r.Context(), func(_ context.Context, rx *sqlite.Rx) error {
		return rx.QueryRow("SELECT 1 FROM chats WHERE owner=? AND id=? AND archived=0", owner, id).Scan(&exists)
	})
	if owner == "" || err != nil {
		http.Error(w, "Unknown chat", http.StatusNotFound)
		return
	}
	c, err := s.client(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	c.writeFrames(w, r, id)
}

func (c *connection) frame(id string) streamFrame {
	c.mu.Lock()
	defer c.mu.Unlock()
	if f := c.frames[id]; f != nil {
		return *f
	}
	return streamFrame{}
}

func (c *connection) writeFrames(w http.ResponseWriter, r *http.Request, id string) {
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	// Reconnect periodically to recheck the caller's Catch grants.
	expires := time.NewTimer(2 * time.Minute)
	defer expires.Stop()
	ctl := http.NewResponseController(w)
	var last streamFrame
	for {
		f := c.frame(id)
		if f.Turn == "" {
			_, _ = fmt.Fprint(w, "event: idle\ndata: {}\n\n")
			_ = ctl.Flush()
			return
		}
		if last.revision != f.revision || last.Turn != f.Turn {
			if err := f.write(w, last); err != nil {
				return
			}
			last = f
		}
		select {
		case <-ticker.C:
		case <-expires.C:
			return
		case <-r.Context().Done():
			return
		case <-c.done:
			return
		}
	}
}

func (f streamFrame) write(w http.ResponseWriter, last streamFrame) error {
	offset := 0
	if f.Item == last.Item && strings.HasPrefix(f.Answer, last.Answer) {
		offset = len(last.Answer)
	}
	payload := struct {
		streamFrame
		Append bool `json:"append"`
	}{f, offset > 0}
	payload.Answer = f.Answer[offset:]
	raw, _ := json.Marshal(payload)
	if _, err := fmt.Fprintf(w, "data: %s\n\n", raw); err != nil {
		return err
	}
	if err := http.NewResponseController(w).Flush(); err != nil {
		return err
	}
	return nil
}
