// Copyright (c) 2026 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style license in the LICENSE file.

package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"github.com/gorilla/websocket"
	"github.com/yeetrun/yeet/pkg/catchrpc"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestReadConnectionRequest(t *testing.T) {
	ticket := rand.Text()
	for _, tc := range []struct {
		host, service, ticket string
		valid                 bool
	}{
		{"lab.example.ts.net", "editor", ticket, true},
		{"lab.example.ts.net", "-o", ticket, false},
		{"lab.example.ts.net", "../editor", ticket, false},
		{"lab.example.ts.net.other.test", "editor", ticket, false},
		{"localhost", "editor", ticket, false},
		{"lab.example.ts.net", "editor", "", false},
	} {
		v := request{Host: tc.host, Service: tc.service, Ticket: tc.ticket, Approved: true}
		data, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		got, err := readRequest(bytes.NewReader(data))
		if (err == nil) != tc.valid || (tc.valid && got != v) {
			t.Errorf("%s / %s: %v", tc.host, tc.service, err)
		}
	}
}

func TestLocalCLIReceivesTerminal(t *testing.T) {
	cli := filepath.Join(t.TempDir(), "yeet")
	const stub = "#!/bin/sh\nprintf 'guest arguments %s\\n' \"$*\"\nread -r input\nprintf 'received %s at ' \"$input\"\nstty size\n"
	if err := os.WriteFile(cli, []byte(stub), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	upgrader := websocket.Upgrader{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err == nil {
			defer conn.Close()
			err = runShell(ctx, cli, request{Host: "lab.example.ts.net", Service: "editor"}, conn)
		}
		done <- err
	}))
	defer server.Close()
	client, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	_ = client.SetReadDeadline(time.Now().Add(10 * time.Second))
	if err := client.WriteMessage(websocket.TextMessage, []byte(`{"type":"resize","rows":32,"cols":100}`)); err != nil {
		t.Fatal(err)
	}
	if err := client.WriteMessage(websocket.BinaryMessage, []byte("sample\r")); err != nil {
		t.Fatal(err)
	}
	var output strings.Builder
	for {
		kind, data, err := client.ReadMessage()
		if err != nil {
			t.Fatal(err)
		}
		if kind == websocket.TextMessage {
			var msg catchrpc.ExecMessage
			if err := json.Unmarshal(data, &msg); err != nil || msg.Type != "exit" || msg.Code != 0 {
				t.Fatalf("exit: %s", data)
			}
			break
		}
		output.Write(data)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"--host=lab.example.ts.net ssh", "ForwardAgent=no", "BatchMode=yes editor", "received sample at 32 100"} {
		if !strings.Contains(output.String(), want) {
			t.Fatalf("missing %q in %q", want, output.String())
		}
	}
}
