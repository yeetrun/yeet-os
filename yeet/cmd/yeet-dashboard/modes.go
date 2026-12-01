// Copyright (c) 2026 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"context"
	"errors"

	"github.com/boldsoftware/sqlite"
)

type accessMode string

const (
	ask        accessMode = "ask"
	autoReview accessMode = "auto"
	fullAccess accessMode = "full"
)

func (mode accessMode) valid() bool { return mode == ask || mode == autoReview || mode == fullAccess }

// App-server uses a sandbox mode for thread/start and thread/resume, but a
// tagged SandboxPolicy object for turn/start, including already loaded threads.
func (mode accessMode) apply(params object, turn bool) object {
	sandbox, policy, approval, reviewer := "workspace-write", "workspaceWrite", "on-request", "user"
	switch mode {
	case autoReview:
		reviewer = "auto_review"
	case fullAccess:
		sandbox, policy, approval = "danger-full-access", "dangerFullAccess", "never"
	}
	params["approvalPolicy"] = approval
	params["approvalsReviewer"] = reviewer
	if turn {
		params["sandboxPolicy"] = object{"type": policy}
	} else {
		params["sandbox"] = sandbox
	}
	return params
}

func (s *chatServer) mode(ctx context.Context, owner, thread string) (accessMode, error) {
	var mode accessMode
	err := s.db.Rx(ctx, func(_ context.Context, rx *sqlite.Rx) error {
		return rx.QueryRow("SELECT COALESCE((SELECT mode FROM chat_modes WHERE owner=? AND thread=?),'ask')", owner, thread).Scan(&mode)
	})
	if err == nil && !mode.valid() {
		return "", errors.New("invalid saved access mode")
	}
	return mode, err
}

func storeMode(tx *sqlite.Tx, owner, thread string, mode accessMode) error {
	_, err := tx.Exec("INSERT INTO chat_modes(owner,thread,mode) VALUES(?,?,?) ON CONFLICT(owner,thread) DO UPDATE SET mode=excluded.mode", owner, thread, mode)
	return err
}

// An empty thread holds the operator's preference for future chats. A choice
// in a conversation also updates that preference without changing other chats.
func (s *chatServer) preference(ctx context.Context, owner string, input chatRequest) (any, error) {
	if input.Mode == "" {
		return s.mode(ctx, owner, input.Thread)
	}
	if !input.Mode.valid() {
		return nil, errors.New("unknown access mode")
	}
	err := s.db.Tx(ctx, func(_ context.Context, tx *sqlite.Tx) error {
		if input.Thread != "" {
			if err := storeMode(tx, owner, input.Thread, input.Mode); err != nil {
				return err
			}
		}
		return storeMode(tx, owner, "", input.Mode)
	})
	return input.Mode, err
}
func checkMode(displayed, saved accessMode) error {
	// Older dashboard clients displayed only the original approval mode.
	if displayed == "" {
		displayed = ask
	}
	if displayed != saved {
		return errors.New("access mode changed; review the current selection and send again")
	}
	return nil
}
