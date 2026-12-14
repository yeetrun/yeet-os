// Copyright (c) 2025 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package catch

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"time"
)

// QMP connections are short-lived. Each operation negotiates its own session,
// so losing a monitor connection never implies that the VMM has stopped.
type qmpSession struct {
	net.Conn
	scanner *bufio.Scanner
	id      uint64
}

type qmpResponse struct {
	QMP    json.RawMessage
	ID     uint64
	Return json.RawMessage
	Event  string
	Error  *struct{ Class, Desc string }
}

func (s *qmpSession) read() (qmpResponse, error) {
	var msg qmpResponse
	if !s.scanner.Scan() {
		if err := s.scanner.Err(); err != nil {
			return msg, err
		}
		return msg, fmt.Errorf("QMP disconnected")
	}
	err := json.Unmarshal(s.scanner.Bytes(), &msg)
	return msg, err
}

func connectQMP(ctx context.Context, path string, uid uint32) (*qmpSession, error) {
	var dial net.Dialer
	conn, err := dial.DialContext(ctx, "unix", path)
	if err != nil {
		return nil, err
	}
	if uid < qemuUIDBase || uid >= qemuUIDLimit || !qemuPeer(conn, uid) {
		_ = conn.Close()
		return nil, fmt.Errorf("unexpected QMP peer")
	}
	s := &qmpSession{Conn: conn, scanner: bufio.NewScanner(conn)}
	err = s.handshake(ctx)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	return s, nil
}

func (s *qmpSession) command(name string, out any) error {
	s.id++
	if err := json.NewEncoder(s.Conn).Encode(map[string]any{"execute": name, "id": s.id}); err != nil {
		return err
	}
	for {
		msg, err := s.read()
		if err != nil {
			return err
		}
		if msg.Event != "" {
			continue
		}
		if msg.ID != s.id {
			return fmt.Errorf("unexpected QMP response id %d", msg.ID)
		}
		if msg.Error != nil {
			return fmt.Errorf("QMP %s: %s: %s", name, msg.Error.Class, msg.Error.Desc)
		}
		if len(msg.Return) == 0 {
			return fmt.Errorf("missing QMP response for %s", name)
		}
		if out == nil {
			return nil
		}
		return json.Unmarshal(msg.Return, out)
	}
}

func (s *qmpSession) resume() error {
	var kvm struct{ Enabled bool }
	if err := s.command("query-kvm", &kvm); err != nil {
		return err
	}
	if !kvm.Enabled {
		return fmt.Errorf("QEMU started without KVM")
	}
	if err := s.command("cont", nil); err != nil {
		return err
	}
	var status struct{ Running bool }
	if err := s.command("query-status", &status); err != nil {
		return err
	}
	if !status.Running {
		return fmt.Errorf("QEMU did not enter running state")
	}
	return nil
}

func powerDownQEMU(ctx context.Context, path string, uid uint32) error {
	s, err := connectQMP(ctx, path, uid)
	if err != nil {
		return err
	}
	defer func() { _ = s.Close() }()
	return s.command("system_powerdown", nil)
}

func (s *qmpSession) handshake(ctx context.Context) error {
	deadline := time.Now().Add(5 * time.Second)
	if t, ok := ctx.Deadline(); ok && t.Before(deadline) {
		deadline = t
	}
	if err := s.SetDeadline(deadline); err != nil {
		return err
	}

	msg, err := s.read()
	if err == nil && len(msg.QMP) == 0 {
		err = fmt.Errorf("expected QMP greeting")
	}
	if err == nil {
		err = s.command("qmp_capabilities", nil)
	}
	return err
}
