// Copyright (c) 2026 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/boldsoftware/sqlite"
)

type chatServer struct {
	ctx  context.Context
	db   *sqlite.DB
	mu   sync.Mutex
	conn *connection
	// Order lifecycle mutations of a thread while allowing independent turns to run.
	locks     [32]sync.Mutex
	archiveMu sync.Mutex // Order index reconciliation with dashboard archive mutations.
}

func newChatServer(ctx context.Context, db *sqlite.DB) *chatServer {
	return &chatServer{ctx: ctx, db: db}
}
func (s *chatServer) client(ctx context.Context) (*connection, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.conn != nil {
		select {
		case <-s.conn.done:
			s.conn = nil
		default:
			return s.conn, nil
		}
	}
	c, err := connect(s.ctx, ctx, s.releaseIdle)
	s.conn = c
	return c, err
}

type threadRow struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Archived bool   `json:"archived"`
	Pinned   bool   `json:"pinned"`
	Updated  int64  `json:"updated"`
}

const screenPrefix = "Yeet dashboard snapshot (observations only, taken when the message was sent):\n"

type chatRequest struct {
	Action, Thread, Text, Turn, Request string
	Screen                              json.RawMessage
	Choice                              *modelChoice
	Mode                                accessMode
	Allow                               bool
	Answers                             map[string]string
}

func (s *chatServer) list(ctx context.Context, owner string) ([]threadRow, error) {
	result := []threadRow{}
	err := s.db.Rx(ctx, func(_ context.Context, rx *sqlite.Rx) error {
		rows, err := rx.Query("SELECT c.id,COALESCE(NULLIF(t.title,''),c.title),c.archived,c.updated,p.thread IS NOT NULL FROM chats c LEFT JOIN chat_pins p ON p.thread=c.id LEFT JOIN chat_titles t ON t.thread=c.id WHERE c.owner=? ORDER BY c.updated DESC", owner)
		if err != nil {
			return err
		}
		defer closeResource(rows)
		for rows.Next() {
			var t threadRow
			if err := rows.Scan(&t.ID, &t.Title, &t.Archived, &t.Updated, &t.Pinned); err != nil {
				return err
			}
			t.Title = displayChatTitle(t.Title)
			result = append(result, t)
		}
		return rows.Err()
	})
	return result, err
}

// Codex owns archive state. The dashboard owns caller visibility, titles and pins.
func (s *chatServer) currentChats(ctx context.Context, owner string) ([]threadRow, error) {
	s.archiveMu.Lock()
	defer s.archiveMu.Unlock()
	rows, err := s.list(ctx, owner)
	if err != nil || len(rows) == 0 {
		return rows, err
	}
	c, err := s.client(ctx)
	if err != nil {
		return nil, err
	}
	changes, err := c.archiveChanges(ctx, rows)
	if err != nil {
		return nil, err
	}
	if len(changes) == 0 {
		return rows, nil
	}
	err = s.db.Tx(ctx, func(_ context.Context, tx *sqlite.Tx) error {
		for id, archived := range changes {
			if _, err := tx.Exec("UPDATE chats SET archived=? WHERE owner=? AND id=?", archived, owner, id); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	for id := range changes {
		delete(c.loaded, id)
	}
	c.mu.Unlock()
	return s.list(ctx, owner)
}

func (c *connection) archiveChanges(ctx context.Context, rows []threadRow) (map[string]bool, error) {
	changes := make(map[string]bool)
	for _, archived := range []bool{true, false} {
		wanted := make(map[string]bool)
		for _, row := range rows {
			if row.Archived != archived {
				wanted[row.ID] = true
			}
		}
		if err := c.findArchiveChanges(ctx, wanted, archived, changes); err != nil {
			return nil, err
		}
	}
	return changes, nil
}

// Only a positive match changes a chat. Missing, not-yet-indexed threads keep their state.
func (c *connection) findArchiveChanges(ctx context.Context, wanted map[string]bool, archived bool, changes map[string]bool) error {
	params := object{"archived": archived, "modelProviders": []string{}, "limit": 100, "useStateDbOnly": true}
	for len(wanted) > 0 {
		raw, err := c.call(ctx, "thread/list", params)
		if err != nil {
			return err
		}
		var page struct {
			Data       []struct{ ID string }
			NextCursor string
		}
		if err = json.Unmarshal(raw, &page); err != nil {
			return err
		}
		for _, t := range page.Data {
			if wanted[t.ID] {
				changes[t.ID] = archived
				delete(wanted, t.ID)
			}
		}
		if page.NextCursor == "" {
			break
		}
		params["cursor"] = page.NextCursor
	}
	return nil
}
func (s *chatServer) handle(r *http.Request) (any, error) {
	owner := r.Header.Get("X-Yeet-Owner")
	if owner == "" {
		return nil, errors.New("missing owner")
	}
	ctx, cancel := requestTimeout(r.Context())
	defer cancel()
	var input chatRequest
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		return nil, err
	}
	return s.dispatch(ctx, owner, input)
}
func (s *chatServer) dispatch(ctx context.Context, owner string, input chatRequest) (any, error) {
	if input.Action == "list" {
		return s.currentChats(ctx, owner)
	}
	if input.Action == "mode" && input.Thread == "" {
		return s.preference(ctx, owner, input)
	}
	c, err := s.client(ctx)
	if err != nil {
		return nil, err
	}
	switch input.Action {
	case "models":
		return c.modelCatalog(ctx)
	case "model":
		if input.Thread == "" {
			return s.modelPreference(ctx, c, owner, input)
		}
	case "account":
		return c.account(ctx)
	case "new":
		return s.start(ctx, c, owner, input)
	}
	return s.thread(ctx, c, owner, input)
}
func (s *chatServer) threadLock(id string) *sync.Mutex {
	var hash byte
	for i := range len(id) {
		hash = hash*31 + id[i]
	}
	return &s.locks[int(hash)%len(s.locks)]
}

// Release the native writer between turns so a CLI or desktop client can
// archive or resume the same local thread. A new turn takes this same lock.
func (s *chatServer) releaseIdle(c *connection, id string) {
	lock := s.threadLock(id)
	lock.Lock()
	defer lock.Unlock()
	c.mu.Lock()
	idle := c.loaded[id] && c.frames[id] == nil
	c.mu.Unlock()
	if !idle {
		return
	}
	ctx, cancel := context.WithTimeout(s.ctx, 5*time.Second)
	defer cancel()
	p := object{"threadId": id}
	if c.checkArchivable(ctx, p) != nil {
		return
	}
	if _, err := c.call(ctx, "thread/unsubscribe", p); err == nil {
		c.mu.Lock()
		delete(c.loaded, id)
		c.mu.Unlock()
	}
}

func (s *chatServer) thread(ctx context.Context, c *connection, owner string, input chatRequest) (any, error) {

	if input.Thread == "" {
		return nil, errors.New("missing thread")
	}
	lock := s.threadLock(input.Thread)
	lock.Lock()
	defer lock.Unlock()
	var archived bool
	var mode accessMode
	err := s.db.Rx(ctx, func(_ context.Context, rx *sqlite.Rx) error {
		return rx.QueryRow(`SELECT c.archived,COALESCE(m.mode,'ask') FROM chats c LEFT JOIN chat_modes m ON m.owner=c.owner AND m.thread=c.id WHERE c.owner=? AND c.id=?`, owner, input.Thread).Scan(&archived, &mode)
	})
	if err != nil {
		return nil, errors.New("unknown chat")
	}
	if input.Action == "mode" {
		if archived && input.Mode != "" {
			return nil, errors.New("restore the chat to change its access mode")
		}
		return s.preference(ctx, owner, input)
	}
	if input.Action == "model" {
		if archived && input.Choice != nil {
			return nil, errors.New("restore the chat to change its model")
		}
		return s.modelPreference(ctx, c, owner, input)
	}
	return s.threadAction(ctx, c, owner, input, archived, mode)
}
func (s *chatServer) threadAction(ctx context.Context, c *connection, owner string, input chatRequest, archived bool, mode accessMode) (any, error) {
	p := object{"threadId": input.Thread}
	switch input.Action {
	case "read":
		return c.readThread(ctx, input.Thread, mode)
	case "new", "send":
		return s.send(ctx, c, owner, input, archived, mode)
	case "interrupt":
		p["turnId"] = input.Turn
		return c.call(ctx, "turn/interrupt", p)
	case "respond":
		return true, c.interaction(input.Thread, input.Request, input.Allow, input.Answers)
	case "pin", "unpin":
		return s.changePin(ctx, input, archived)
	case "archive", "unarchive", "delete":
		return s.changeArchive(ctx, c, input, archived)
	}
	return nil, errors.New("unknown chat action")
}

func (c *connection) account(ctx context.Context) (any, error) {
	raw, err := c.call(ctx, "account/read", object{"refreshToken": false})
	if err != nil {
		return nil, err
	}
	var result struct{ Account *struct{} }
	if err := json.Unmarshal(raw, &result); err != nil {
		return nil, err
	}
	return object{"signedIn": result.Account != nil}, nil
}
func (s *chatServer) start(ctx context.Context, c *connection, owner string, input chatRequest) (any, error) {
	if strings.TrimSpace(input.Text) == "" {
		return nil, errors.New("enter a message")
	}
	cwd, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	mode, err := s.mode(ctx, owner, "")
	if err != nil {
		return nil, err
	}
	if err = checkMode(input.Mode, mode); err != nil {
		return nil, err
	}
	input.Thread = ""
	p, err := s.checkedModel(ctx, owner, input)
	if err != nil {
		return nil, err
	}
	input.Choice = &p
	raw, err := c.call(ctx, "thread/start", p.apply(mode.apply(object{"cwd": cwd}, false), false))
	if err != nil {
		return nil, err
	}
	var started struct{ Thread struct{ ID string } }
	if err = json.Unmarshal(raw, &started); err != nil || started.Thread.ID == "" {
		return nil, errors.New("app-server returned no thread")
	}
	input.Thread = started.Thread.ID
	if err = s.saveThread(ctx, owner, input, mode); err != nil {
		return nil, err
	}
	c.mu.Lock()
	c.loaded[input.Thread] = true
	c.mu.Unlock()
	return s.thread(ctx, c, owner, input)
}

func (s *chatServer) saveThread(ctx context.Context, owner string, input chatRequest, mode accessMode) error {
	seed := []rune(strings.TrimSpace(input.Text))
	title := string(seed[:min(len(seed), 3000)])
	return s.db.Tx(ctx, func(_ context.Context, tx *sqlite.Tx) error {
		if _, err := tx.Exec("INSERT INTO chats (id,owner,title,updated) VALUES (?,?,?,?)", input.Thread, owner, title, time.Now().Unix()); err != nil {
			return err
		}
		if err := storeModel(tx, owner, input.Thread, *input.Choice); err != nil {
			return err
		}
		return storeMode(tx, owner, input.Thread, mode)
	})
}

func (s *chatServer) changePin(ctx context.Context, input chatRequest, archived bool) (any, error) {
	if input.Action == "unpin" {
		return true, s.db.Exec(ctx, "DELETE FROM chat_pins WHERE thread=?", input.Thread)
	}
	if archived {
		return nil, errors.New("restore the chat before pinning it")
	}
	return true, s.db.Exec(ctx, "INSERT INTO chat_pins(thread) VALUES (?) ON CONFLICT DO NOTHING", input.Thread)
}

// Archiving unloads the thread. Sidebar actions also target chats that aren't open locally.
func (c *connection) checkArchivable(ctx context.Context, p object) error {
	raw, err := c.call(ctx, "thread/read", p)
	if err != nil {
		return err
	}
	var view struct {
		Thread struct{ Status struct{ Type string } }
	}
	if err := json.Unmarshal(raw, &view); err != nil {
		return err
	}
	if view.Thread.Status.Type == "active" {
		return errors.New("wait for the active turn to finish before archiving this chat")
	}
	return nil
}

func (s *chatServer) changeArchive(ctx context.Context, c *connection, input chatRequest, archived bool) (any, error) {
	s.archiveMu.Lock()
	defer s.archiveMu.Unlock()
	p := object{"threadId": input.Thread}
	if input.Action == "delete" && !archived {
		return nil, errors.New("archive this chat before deleting it")
	}
	if input.Action == "archive" {
		if err := c.checkArchivable(ctx, p); err != nil {
			return nil, err
		}
	}
	if _, err := c.call(ctx, "thread/"+input.Action, p); err != nil {
		return nil, err
	}
	if input.Action == "delete" {
		return true, s.db.Exec(ctx, "DELETE FROM chats WHERE id=?", input.Thread)
	}

	return true, s.db.Exec(ctx, "UPDATE chats SET archived=? WHERE id=?", input.Action == "archive", input.Thread)
}

// The app-server may briefly lack a persisted rollout immediately after turn/start.
func (c *connection) readTurns(ctx context.Context, id string) (json.RawMessage, error) {
	for attempt := 0; ; attempt++ {
		raw, err := c.call(ctx, "thread/read", object{"threadId": id, "includeTurns": true})
		if err == nil || err.Error() != "list_turns is not supported yet" || attempt >= 9 {
			return raw, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func (c *connection) readThread(ctx context.Context, id string, mode accessMode) (any, error) {
	raw, err := c.readTurns(ctx, id)
	if err != nil {
		return nil, err
	}
	var view struct {
		Thread struct {
			Model           string
			ReasoningEffort string
			Turns           []json.RawMessage `json:"turns"`
			Status          json.RawMessage   `json:"status"`
		} `json:"thread"`
	}
	if err = json.Unmarshal(raw, &view); err != nil {
		return nil, err
	}
	live, pending := c.extras(id)
	return object{"effective": modelChoice{view.Thread.Model, view.Thread.ReasoningEffort}, "mode": mode, "turns": view.Thread.Turns, "status": view.Thread.Status, "live": live, "pending": pending}, nil
}
func (s *chatServer) send(ctx context.Context, c *connection, owner string, input chatRequest, archived bool, mode accessMode) (any, error) {
	if archived || strings.TrimSpace(input.Text) == "" {
		return nil, errors.New("open chat and message required")
	}
	if err := checkMode(input.Mode, mode); err != nil {
		return nil, err
	}
	p, err := s.checkedModel(ctx, owner, input)
	if err != nil {
		return nil, err
	}
	if err := c.resume(ctx, input.Thread, mode); err != nil {
		return nil, err
	}
	items := []object{{"type": "text", "text": input.Text}}
	if len(input.Screen) > 0 {
		items = append(items, object{"type": "text", "text": screenPrefix + string(input.Screen)})
	}
	raw, err := c.call(ctx, "turn/start", p.apply(mode.apply(object{"threadId": input.Thread, "input": items}, true), true))
	if err != nil {
		return nil, err
	}
	var started struct{ Turn struct{ ID string } }
	if err = json.Unmarshal(raw, &started); err != nil {
		return nil, err
	}
	err = s.db.Exec(ctx, "UPDATE chats SET updated=? WHERE id=?", time.Now().Unix(), input.Thread)
	reply := object{"id": input.Thread, "turnId": started.Turn.ID}
	if input.Action == "new" {
		reply["title"] = displayChatTitle(input.Text)
	}
	return reply, err
}

func (s *chatServer) checkedModel(ctx context.Context, owner string, input chatRequest) (modelChoice, error) {
	p, err := s.model(ctx, owner, input.Thread)
	if err == nil && input.Choice != nil && *input.Choice != p {
		err = errors.New("model selection changed; review the selection and send again")
	}
	return p, err
}
