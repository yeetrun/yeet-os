// Copyright (c) 2026 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"

	"github.com/boldsoftware/sqlite"
)

type modelChoice struct {
	Model  string `json:"model"`
	Effort string `json:"effort"`
}
type effortOption struct {
	Effort      string `json:"reasoningEffort"`
	Description string `json:"description"`
}
type modelOption struct {
	Model         string         `json:"model"`
	DisplayName   string         `json:"displayName"`
	Default       bool           `json:"isDefault"`
	DefaultEffort string         `json:"defaultReasoningEffort"`
	Efforts       []effortOption `json:"supportedReasoningEfforts"`
}

func (c *connection) models(ctx context.Context) ([]modelOption, error) {
	catalog := []modelOption{}
	params := object{"limit": 100, "includeHidden": false}
	seen := map[string]bool{}
	for {
		raw, err := c.call(ctx, "model/list", params)
		if err != nil {
			return nil, err
		}
		var page struct {
			Data       []modelOption
			NextCursor string
		}
		if err = json.Unmarshal(raw, &page); err != nil {
			return nil, err
		}
		catalog = append(catalog, page.Data...)
		if page.NextCursor == "" {
			return catalog, nil
		}
		if seen[page.NextCursor] {
			return nil, errors.New("repeated model list cursor")
		}
		seen[page.NextCursor] = true
		params["cursor"] = page.NextCursor
	}
}
func (s *chatServer) model(ctx context.Context, owner, thread string) (modelChoice, error) {
	var p modelChoice
	err := s.db.Rx(ctx, func(_ context.Context, rx *sqlite.Rx) error {
		return rx.QueryRow("SELECT COALESCE(m.model,''),COALESCE(m.effort,'') FROM (SELECT 1) LEFT JOIN chat_models m ON m.owner=? AND m.thread=?", owner, thread).Scan(&p.Model, &p.Effort)
	})
	return p, err
}
func storeModel(tx *sqlite.Tx, owner, thread string, p modelChoice) error {
	_, err := tx.Exec("INSERT INTO chat_models VALUES (?,?,?,?) ON CONFLICT(owner,thread) DO UPDATE SET model=excluded.model,effort=excluded.effort", owner, thread, p.Model, p.Effort)
	return err
}
func (s *chatServer) modelPreference(ctx context.Context, c *connection, owner string, input chatRequest) (any, error) {
	if input.Choice == nil {
		return s.model(ctx, owner, input.Thread)
	}
	choices, err := c.models(ctx)
	if err != nil {
		return nil, err
	}
	p := *input.Choice
	valid := slices.ContainsFunc(choices, func(m modelOption) bool {
		return m.Model == p.Model && (p.Effort == m.DefaultEffort || slices.ContainsFunc(m.Efforts, func(o effortOption) bool { return o.Effort == p.Effort }))
	})
	resetDefault := input.Thread == "" && p == (modelChoice{})
	if !valid && !resetDefault {
		return nil, errors.New("model or reasoning effort is no longer available")
	}
	err = s.db.Tx(ctx, func(_ context.Context, tx *sqlite.Tx) error {
		if input.Thread != "" {
			if err := storeModel(tx, owner, input.Thread, p); err != nil {
				return err
			}
		}
		return storeModel(tx, owner, "", p)
	})
	return p, err
}
func (p modelChoice) apply(params object, turn bool) object {
	if p.Model != "" {
		params["model"] = p.Model
	}
	if turn && p.Effort != "" {
		params["effort"] = p.Effort
	}
	return params
}

func (c *connection) modelCatalog(ctx context.Context) (any, error) {
	rows, err := c.models(ctx)
	if err != nil {
		return nil, err
	}
	cwd, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	raw, err := c.call(ctx, "config/read", object{"cwd": cwd})
	if err != nil {
		return nil, err
	}
	// Only expose the two settings needed by the picker.
	var config struct {
		Config struct {
			Model  string
			Effort string `json:"model_reasoning_effort"`
		}
	}
	if err := json.Unmarshal(raw, &config); err != nil {
		return nil, err
	}
	return object{"models": rows, "defaults": modelChoice{config.Config.Model, config.Config.Effort}}, nil
}
