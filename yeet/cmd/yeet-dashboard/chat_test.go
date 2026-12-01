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
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestAppServerPeer is the subprocess at the other end of the stdio transport.
// Keep fixtures at the protocol boundary so this also exercises initialization,
// request correlation and the same resume path used after a daemon restart.
func TestAppServerPeer(t *testing.T) {
	if os.Getenv("YEET_TEST_APP_SERVER") != "1" {
		return
	}
	firstRead := true
	firstTitle := true
	archived := false
	in, out := json.NewDecoder(os.Stdin), json.NewEncoder(os.Stdout)
	for {
		var m rpcMessage
		if err := in.Decode(&m); err != nil {
			return
		}
		if len(m.ID) == 0 {
			continue
		}
		if path := os.Getenv("YEET_TEST_MODE_LOG"); path != "" {
			f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
			if err != nil {
				t.Fatal(err)
			}
			if err = json.NewEncoder(f).Encode(m); err != nil {
				t.Fatal(err)
			}
			closeResource(f)
		}
		var result any = object{}
		switch m.Method {
		case "thread/archive":
			archived = true
		case "thread/unarchive":
			archived = false
		case "thread/list":
			var params struct {
				Archived bool
				Cursor   string
			}
			if err := json.Unmarshal(m.Params, &params); err != nil {
				t.Fatal(err)
			}
			result = object{"data": []object{{"id": "unowned"}}}
			if params.Archived == archived {
				if params.Cursor == "" {
					result = object{"data": []object{}, "nextCursor": "next"}
				} else {
					result = object{"data": []object{{"id": "thread-one"}}}
				}
			}
		case "thread/start":
			result = object{"thread": object{"id": "thread-one"}}
			if strings.Contains(string(m.Params), `"ephemeral":true`) {
				result = object{"thread": object{"id": "metadata"}, "sandbox": object{"type": "readOnly"}}
			}
		case "turn/start":
			result = object{"turn": object{"id": "turn-one"}}
			if strings.Contains(string(m.Params), `"threadId":"metadata"`) {
				if firstTitle {
					firstTitle = false
					if err := out.Encode(object{"id": m.ID, "error": object{"message": "model temporarily unavailable"}}); err != nil {
						return
					}
					continue
				}
				for _, msg := range []object{
					{"method": "item/completed", "params": object{"threadId": "metadata", "item": object{"type": "agentMessage", "text": `{"title":"Inspect host services"}`}}},
					{"method": "turn/completed", "params": object{"threadId": "metadata", "turn": object{"status": "completed"}}},
				} {
					if err := out.Encode(msg); err != nil {
						return
					}
				}
			}
		case "model/list":
			result = object{"data": []modelOption{{Model: "test-model", DefaultEffort: "low", Efforts: []effortOption{{Effort: "high"}}}}}
		case "account/read":
			result = object{"account": object{"type": "chatgpt", "email": "operator@example.org", "extra": "private"}}
		case "thread/read":
			if firstRead {
				firstRead = false
				if err := out.Encode(object{"id": m.ID, "error": object{"message": "list_turns is not supported yet"}}); err != nil {
					return
				}
				continue
			}
			result = object{"thread": object{"turns": []object{{"id": "turn-one", "status": "completed"}}}}
		}
		if err := out.Encode(object{"id": m.ID, "result": result}); err != nil {
			return
		}
	}
}
func TestChatLifecycle(t *testing.T) {
	dir := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "codex"), "#!/bin/sh\nexec \"$YEET_TEST_EXECUTABLE\" -test.run=^TestAppServerPeer$\n", 0700)
	logPath := filepath.Join(dir, "requests.jsonl")
	t.Setenv("YEET_TEST_MODE_LOG", logPath)
	t.Setenv("YEET_TEST_EXECUTABLE", exe)
	t.Setenv("YEET_TEST_APP_SERVER", "1")
	t.Setenv("PATH", dir)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s := newChatServer(ctx, testDB(t))
	input := func(owner string, v chatRequest) (any, error) {
		b, _ := json.Marshal(v)
		r := httptest.NewRequest("POST", "/dashboard/chat", strings.NewReader(string(b)))
		r.Header.Set("X-Yeet-Owner", owner)
		return s.handle(r)
	}
	choice := modelChoice{Model: "test-model", Effort: "high"}
	if _, err := input("operator", chatRequest{Action: "model", Choice: &choice}); err != nil {
		t.Fatal(err)
	}
	invalid := modelChoice{Model: "test-model", Effort: "unknown"}
	if _, err := input("operator", chatRequest{Action: "model", Choice: &invalid}); err == nil {
		t.Fatal("accepted unsupported effort")
	}
	for _, step := range []chatRequest{{Action: "account"}, {Action: "mode", Mode: autoReview}, {Action: "new", Text: "Inspect my host", Mode: autoReview}, {Action: "list"}, {Action: "read"}, {Action: "mode", Mode: fullAccess, Thread: "thread-one"}, {Action: "send", Text: "Continue", Mode: fullAccess}, {Action: "interrupt", Turn: "turn-one"}, {Action: "archive"}, {Action: "unarchive"}, {Action: "archive"}, {Action: "delete"}} {
		if step.Action != "mode" {
			step.Thread = "thread-one"
		}
		if step.Action == "send" {
			s.conn.mu.Lock()
			delete(s.conn.loaded, step.Thread)
			s.conn.mu.Unlock()
		}
		value, err := input("operator", step)
		if err != nil {
			t.Fatalf("%s: %v", step.Action, err)
		}
		if (step.Action == "new" || step.Action == "send") && value.(object)["turnId"] != "turn-one" {
			t.Fatal("missing acknowledged turn", value)
		}
		if step.Action == "new" {
			pending, err := s.list(ctx, "operator")
			if err != nil || len(pending) != 1 || pending[0].Title != "Inspect my host" || value.(object)["title"] != pending[0].Title {
				t.Fatalf("pending title: %+v %v", pending, err)
			}
			verifyChatPins(t, s, input)
			verifyExternalArchive(t, s, ctx)
			if err := s.nextTitle(ctx); err != nil {
				t.Fatal(err)
			}
			if err := s.nextTitle(ctx); !errors.Is(err, sql.ErrNoRows) {
				t.Fatalf("did not back off after title failure: %v", err)
			}
			pending, err = s.list(ctx, "operator")
			if err != nil || len(pending) != 1 || pending[0].Title != "Inspect my host" {
				t.Fatalf("lost preview after title failure: %+v %v", pending, err)
			}
			if err := s.db.Exec(ctx, "UPDATE chat_titles SET retry=0 WHERE thread=?", "thread-one"); err != nil {
				t.Fatal(err)
			}
			if err := s.nextTitle(ctx); err != nil {
				t.Fatal(err)
			}
			rows, err := s.list(ctx, "operator")
			if err != nil || rows[0].Title != "Inspect host services" {
				t.Fatal(rows, err)
			}
		}
		if step.Action == "unarchive" {
			rows, err := s.list(ctx, "operator")
			if err != nil || rows[0].Pinned {
				t.Fatal("restored chat retained its pin", err)
			}
		}
		if step.Action == "account" {
			encoded, _ := json.Marshal(value)
			if strings.Contains(string(encoded), "private") {
				t.Fatal("account exposed extra fields")
			}
		}
	}
	result, err := input("operator", chatRequest{Action: "list"})
	if err != nil || len(result.([]threadRow)) != 0 {
		t.Fatal(result, err)
	}
	verifyModeRequests(t, logPath)
	mode, err := newChatServer(ctx, s.db).mode(ctx, "operator", "")
	if err != nil || mode != fullAccess {
		t.Fatalf("saved preference: %s, %v", mode, err)
	}
	other, err := s.mode(ctx, "other", "")
	if err != nil || other != ask {
		t.Fatal(other, err)
	}
	if _, err := input("operator", chatRequest{Action: "new", Mode: ask, Text: "stale selection"}); err == nil {
		t.Fatal("accepted stale selection")
	}
	if _, err := input("operator", chatRequest{Action: "mode", Mode: "invalid"}); err == nil {
		t.Fatal("accepted invalid mode")
	}
	cancel()
	select {
	case <-s.conn.done:
	case <-time.After(2 * time.Second):
		t.Fatal("app-server survived shutdown")
	}
}
func TestApprovalResponses(t *testing.T) {
	for _, step := range []struct {
		method   string
		allow    bool
		contains string
	}{
		{"item/commandExecution/requestApproval", false, "decline"}, {"item/fileChange/requestApproval", true, "accept"}, {"item/tool/requestUserInput", true, "yes"}, {"item/permissions/requestApproval", false, "map[]"}, {"item/permissions/requestApproval", true, "network"},
	} {
		value := approvalResult(approval{Method: step.method, Details: object{"permissions": object{"network": true}}}, step.allow, map[string]string{"q": "yes"})
		if !strings.Contains(fmt.Sprint(value), step.contains) {
			t.Fatal(step, value)
		}
	}
}

func verifyModeRequests(t *testing.T, path string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var req rpcMessage
		if err = json.Unmarshal([]byte(line), &req); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(req.Params), `"ephemeral":true`) || strings.Contains(string(req.Params), `"threadId":"metadata"`) {
			continue
		}
		switch req.Method {
		case "thread/start", "thread/resume", "turn/start":
		default:
			continue
		}
		var p struct {
			Model, Effort                              string
			ApprovalPolicy, ApprovalsReviewer, Sandbox string
			SandboxPolicy                              struct{ Type string }
		}
		if err = json.Unmarshal(req.Params, &p); err != nil {
			t.Fatal(err)
		}
		if req.Method == "turn/start" && (p.Model != "test-model" || p.Effort != "high") {
			t.Fatalf("turn model and effort: %s %s", p.Model, p.Effort)
		}
		got = append(got, strings.Join([]string{req.Method, p.ApprovalPolicy, p.ApprovalsReviewer, p.Sandbox + p.SandboxPolicy.Type}, " "))
	}
	want := []string{"thread/start on-request auto_review workspace-write", "turn/start on-request auto_review workspaceWrite", "thread/resume never user danger-full-access", "turn/start never user dangerFullAccess"}
	if !slices.Equal(got, want) {
		t.Fatalf("policy calls %v, want %v", got, want)
	}
}

func verifyChatPins(t *testing.T, s *chatServer, request func(string, chatRequest) (any, error)) {
	t.Helper()
	for _, action := range []string{"pin", "unpin", "pin"} {
		input := chatRequest{Action: action, Thread: "thread-one"}
		if _, err := request("other", input); err == nil {
			t.Fatal("another owner changed the pin")
		}
		if _, err := request("operator", input); err != nil {
			t.Fatal(err)
		}
		rows, err := s.list(t.Context(), "operator")
		if err != nil || rows[0].Pinned != (action == "pin") {
			t.Fatalf("%s: %v %v", action, rows, err)
		}
	}
}

func verifyExternalArchive(t *testing.T, s *chatServer, ctx context.Context) {
	t.Helper()
	for _, action := range []string{"archive", "unarchive"} {
		if _, err := s.conn.call(ctx, "thread/"+action, object{"threadId": "thread-one"}); err != nil {
			t.Fatal(err)
		}
		rows, err := s.currentChats(ctx, "operator")
		if err != nil || len(rows) != 1 || rows[0].Archived != (action == "archive") || rows[0].Pinned {
			t.Fatalf("external %s: rows=%v, err=%v", action, rows, err)
		}
	}
}

func TestChatTitlePreview(t *testing.T) {
	long := strings.Repeat("界", 81)
	for _, tc := range []struct{ input, want string }{
		{"  inspect\n running\tservices  ", "inspect running services"},
		{long, strings.Repeat("界", 79) + "…"}, {"", "New chat"},
	} {
		if got := displayChatTitle(tc.input); got != tc.want {
			t.Errorf("title %q, want %q", got, tc.want)
		}
	}
}
