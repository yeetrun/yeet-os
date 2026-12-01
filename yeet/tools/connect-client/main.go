// Copyright (c) 2026 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style license in the LICENSE file.

// Command connect-client runs one locally approved VM terminal for Yeet Connect.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/creack/pty"
	"github.com/gorilla/websocket"
	"github.com/yeetrun/yeet/pkg/catchrpc"
	"github.com/yeetrun/yeet/pkg/serviceid"
)

type request struct {
	Host, Service, Ticket string
	Approved              bool
}

var dnsName = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+ts\.net$`)
var ticketFormat = regexp.MustCompile(`^[A-Z2-7]{26,64}$`)

func readRequest(r io.Reader) (request, error) {
	var v request
	if err := json.NewDecoder(io.LimitReader(r, 4096)).Decode(&v); err != nil {
		return v, err
	}
	if len(v.Host) > 253 || !dnsName.MatchString(v.Host) || !ticketFormat.MatchString(v.Ticket) {
		return v, errors.New("invalid VM connection request")
	}
	return v, serviceid.Validate(v.Service)
}

func run(ctx context.Context, cli string, v request) error {
	endpoint := url.URL{Scheme: "wss", Host: v.Host, Path: "/dashboard/connect/" + v.Service}
	headers := http.Header{"Authorization": []string{"Bearer " + v.Ticket}}
	dialer := websocket.Dialer{HandshakeTimeout: 8 * time.Second}
	conn, resp, err := dialer.DialContext(ctx, endpoint.String(), headers)
	if err != nil {
		if resp != nil {
			_ = resp.Body.Close()
			return fmt.Errorf("connection request refused (%s). Reopen the SSH tab on this Mac", resp.Status)
		}
		return fmt.Errorf("connect to dashboard: %w", err)
	}
	defer func() { _ = conn.Close() }()
	if !v.Approved {
		return sendExit(conn, 1, "Canceled on Mac")
	}
	return runShell(ctx, cli, v, conn)
}
func runShell(parent context.Context, cli string, v request, conn *websocket.Conn) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	cmd := exec.CommandContext(ctx, cli, "--host="+v.Host, "ssh", "-o", "ForwardAgent=no", "-o", "ClearAllForwardings=yes", "-o", "ForwardX11=no", "-o", "EscapeChar=none", "-o", "BatchMode=yes", v.Service)
	cmd.Env = append(os.Environ(), "TERM=xterm-256color")
	// The CLI and its OpenSSH subprocess share the PTY's new process group.
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGHUP) }
	cmd.WaitDelay = 2 * time.Second
	term, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: 24, Cols: 80})
	if err != nil {
		_ = sendExit(conn, 1, "Could not start the local Yeet CLI")
		return err
	}

	inputDone := make(chan struct{})
	go func() { defer close(inputDone); defer cancel(); receiveInput(conn, term) }()
	_, copyErr := io.Copy(terminalWriter{conn}, term)
	if copyErr != nil && !errors.Is(copyErr, syscall.EIO) {
		cancel()
	}
	err = cmd.Wait()
	code := 0
	if err != nil {
		code = 1
	}
	_ = sendExit(conn, code, "")
	_ = conn.Close()
	_ = term.Close()
	<-inputDone
	return nil
}

type terminalWriter struct{ c *websocket.Conn }

func (w terminalWriter) Write(p []byte) (int, error) {
	_ = w.c.SetWriteDeadline(time.Now().Add(10 * time.Second))
	if err := w.c.WriteMessage(websocket.BinaryMessage, p); err != nil {
		return 0, err
	}
	return len(p), nil
}
func receiveInput(conn *websocket.Conn, term *os.File) {
	conn.SetReadLimit(256 << 10)
	for {
		kind, data, err := conn.ReadMessage()
		if err != nil {
			return
		}
		if kind == websocket.BinaryMessage {
			if _, err := term.Write(data); err != nil {
				return
			}
			continue
		}
		var size struct {
			Type       string
			Rows, Cols uint16
		}
		if json.Unmarshal(data, &size) == nil && size.Type == "resize" && size.Rows > 0 && size.Cols > 0 {
			_ = pty.Setsize(term, &pty.Winsize{Rows: size.Rows, Cols: size.Cols})
		}
	}
}
func sendExit(c *websocket.Conn, code int, reason string) error {
	_ = c.SetWriteDeadline(time.Now().Add(5 * time.Second))
	return c.WriteJSON(catchrpc.ExecMessage{Type: "exit", Code: code, Error: reason})
}
func main() {
	v, err := readRequest(os.Stdin)
	if err == nil {
		if len(os.Args) != 2 || !filepath.IsAbs(os.Args[1]) {
			err = errors.New("missing installed Yeet CLI")
		} else {
			err = run(context.Background(), os.Args[1], v)
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, strings.TrimSpace(err.Error()))
		os.Exit(1)
	}
}
