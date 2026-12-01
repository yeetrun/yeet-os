// Copyright (c) 2026 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"sort"
	"sync"
	"time"
)

type object = map[string]any
type rpcMessage struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Message string `json:"message"`
	} `json:"error"`
}
type approval struct {
	ID      string `json:"id"`
	Thread  string `json:"-"`
	Method  string `json:"method"`
	Details object `json:"details"`
}
type connection struct {
	onTurnDone func(*connection, string)
	frames     map[string]*streamFrame
	write      sync.Mutex
	stdin      io.WriteCloser
	mu         sync.Mutex
	next       int
	requests   map[string]chan rpcMessage
	approvals  map[string]approval
	loaded     map[string]bool
	titles     map[string]*titleResult
	done       chan struct{}
}

func connect(lifetime, ctx context.Context, onTurnDone func(*connection, string)) (*connection, error) {
	cmd := exec.CommandContext(lifetime, "codex", "app-server", "-c", "thread_unload_delay_secs=0", "--listen", "stdio://")
	cmd.Stderr = os.Stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err = cmd.Start(); err != nil {
		return nil, err
	}
	c := &connection{onTurnDone: onTurnDone, stdin: in, done: make(chan struct{}), requests: map[string]chan rpcMessage{}, approvals: map[string]approval{}, loaded: map[string]bool{}, titles: map[string]*titleResult{}}
	go func() {
		scanner := bufio.NewScanner(out)
		scanner.Buffer(make([]byte, 65536), 32<<20)
		for scanner.Scan() {
			var m rpcMessage
			if json.Unmarshal(scanner.Bytes(), &m) != nil {
				break
			}
			c.receive(m)
		}
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		close(c.done)
	}()
	_, err = c.call(ctx, "initialize", object{"clientInfo": object{"name": "yeet_dashboard", "title": "Yeet OS", "version": "1"}, "capabilities": object{"experimentalApi": true}})
	if err == nil {
		err = c.send(object{"method": "initialized"})
	}
	if err != nil {
		_ = cmd.Process.Kill()
		return nil, err
	}
	return c, nil
}
func (c *connection) send(msg object) error {
	c.write.Lock()
	defer c.write.Unlock()
	return json.NewEncoder(c.stdin).Encode(msg)
}
func (c *connection) call(ctx context.Context, method string, params object) (json.RawMessage, error) {
	c.mu.Lock()
	c.next++
	id := c.next
	key := fmt.Sprint(id)
	ch := make(chan rpcMessage, 1)
	c.requests[key] = ch
	c.mu.Unlock()
	defer func() { c.mu.Lock(); delete(c.requests, key); c.mu.Unlock() }()
	if err := c.send(object{"id": id, "method": method, "params": params}); err != nil {
		return nil, err
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-c.done:
		return nil, errors.New("app-server disconnected")
	case m := <-ch:
		if m.Error != nil {
			return nil, errors.New(m.Error.Message)
		}
		return m.Result, nil
	}
}
func (c *connection) receive(m rpcMessage) {
	key := string(m.ID)
	if m.Method == "" {
		c.mu.Lock()
		ch := c.requests[key]
		c.mu.Unlock()
		if ch != nil {
			select {
			case ch <- m:
			default:
			}
		}
		return
	}
	var p object
	_ = json.Unmarshal(m.Params, &p)
	thread, _ := p["threadId"].(string)
	if key != "" {
		switch m.Method {
		case "item/commandExecution/requestApproval", "item/fileChange/requestApproval", "item/permissions/requestApproval", "item/tool/requestUserInput":
			if thread != "" {
				c.mu.Lock()
				c.approvals[key] = approval{key, thread, m.Method, p}
				c.mu.Unlock()
				return
			}
		}
		_ = c.send(object{"id": m.ID, "error": object{"code": -32601, "message": "Unsupported dashboard interaction"}})
		return
	}
	c.notify(m.Method, thread, p)
}
func (c *connection) notify(method, thread string, p object) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if job := c.titles[thread]; job != nil {
		job.notify(method, p)
		return
	}
	c.updateStream(method, thread, p)
	switch method {
	case "turn/completed", "thread/closed":
		maps.DeleteFunc(c.approvals, func(_ string, a approval) bool { return a.Thread == thread })
		if method == "thread/closed" {
			delete(c.loaded, thread)
		} else if c.onTurnDone != nil {
			go c.onTurnDone(c, thread)
		}
	case "serverRequest/resolved":
		if id, ok := p["requestId"]; ok {
			raw, _ := json.Marshal(id)
			delete(c.approvals, string(raw))
		}
	}
}
func (c *connection) interaction(thread, key string, allow bool, answers map[string]string) error {
	c.mu.Lock()
	a, ok := c.approvals[key]
	if ok && a.Thread == thread {
		delete(c.approvals, key)
	}
	c.mu.Unlock()
	if !ok || a.Thread != thread {
		return errors.New("request is no longer pending")
	}
	return c.send(object{"id": json.RawMessage(key), "result": approvalResult(a, allow, answers)})
}
func approvalResult(a approval, allow bool, answers map[string]string) object {
	var result object
	switch a.Method {
	case "item/tool/requestUserInput":
		vals := object{}
		for id, answer := range answers {
			vals[id] = object{"answers": []string{answer}}
		}
		result = object{"answers": vals}
	case "item/permissions/requestApproval":
		result = object{"permissions": object{}, "scope": "turn"}
		if allow {
			result["permissions"] = a.Details["permissions"]
		}
	default:
		decision := "decline"
		if allow {
			decision = "accept"
		}
		result = object{"decision": decision}
	}
	return result
}
func (c *connection) extras(thread string) (map[string]string, []approval) {
	c.mu.Lock()
	defer c.mu.Unlock()
	live := map[string]string{}
	if f := c.frames[thread]; f != nil && f.Item != "" {
		live[f.Item] = f.Answer
	}
	approvals := []approval{}
	for _, a := range c.approvals {
		if a.Thread == thread {
			approvals = append(approvals, a)
		}
	}
	sort.Slice(approvals, func(i, j int) bool { return approvals[i].ID < approvals[j].ID })
	return live, approvals
}
func (c *connection) resume(ctx context.Context, id string, mode accessMode) error {
	c.mu.Lock()
	known := c.loaded[id]
	c.mu.Unlock()
	if known {
		return nil
	}
	_, err := c.call(ctx, "thread/resume", mode.apply(object{"threadId": id, "excludeTurns": true}, false))
	if err == nil {
		c.mu.Lock()
		c.loaded[id] = true
		c.mu.Unlock()
	}
	return err
}
func requestTimeout(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, 45*time.Second)
}
