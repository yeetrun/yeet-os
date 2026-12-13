// Copyright (c) 2026 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/boldsoftware/sqlite"
)

func testDB(t *testing.T) *sqlite.DB {
	t.Helper()
	db, err := sqlite.New(filepath.Join(t.TempDir(), "dashboard.sqlite"), 2)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeResource(db) })
	if err = db.Exec(t.Context(), schema); err != nil {
		t.Fatal(err)
	}
	return db
}
func TestSampleRetentionAndHistory(t *testing.T) {
	d := dashboard{db: testDB(t)}
	now := time.Now().Unix()
	cpu := 2.5
	memory := int64(1024)
	ticks := map[string]tick{"": {reading{&cpu, &memory}, hostDetails{Capacity: 4096, Interfaces: map[string][2]*float64{"eth0": {&cpu, nil}, "bridge0": {nil, &cpu}}, Interface: "eth0", Receive: &cpu, Sensors: []tempSensor{{ID: "chip/one", Celsius: 42}}, CPUTime: map[string]float64{"user": 2.5}, RAM: &ramUsage{Other: 1024, Free: 3072}}}, "example": {reading{nil, &memory}, map[string]reading{"app": {nil, &memory}}}}
	for _, at := range []int64{now - 86400, now - 300, now} {
		if err := d.saveTick(t.Context(), at, ticks); err != nil {
			t.Fatal(err)
		}
	}
	for _, test := range []struct {
		window string
		want   int
	}{{"3m", 1}, {"1h", 2}, {"24h", 2}} {
		v, err := d.history(httptest.NewRequest("GET", "/dashboard/history?name=example&range="+test.window, nil))
		if err != nil {
			t.Fatal(err)
		}
		points := v.(map[string]any)["points"].([]point)
		if len(points) != test.want || points[0].CPU != nil || *points[0].Memory != memory {
			t.Fatalf("%s: %+v", test.window, points)
		}
	}
	host, err := d.history(httptest.NewRequest("GET", "/dashboard/history?range=1h&interface=bridge0&sensor=missing&sensor=chip%2Fone", nil))
	if err != nil {
		t.Fatal(err)
	}
	p := host.(map[string]any)["points"].([]point)[0]
	if string(p.Interfaces) != `{"bridge0":[null,2.5]}` {
		t.Fatalf("interface history: %s", p.Interfaces)
	}
	var temperatures map[string]float64
	if err := json.Unmarshal(p.Temperatures, &temperatures); err != nil || len(temperatures) != 1 || temperatures["1"] != 42 {
		t.Fatalf("temperature data does not match pin positions: %s", p.Temperatures)
	}
	if !json.Valid(p.RAM) || !json.Valid(p.CPUTime) || p.Receive == nil || *p.Receive != cpu || p.Send != nil {
		t.Fatal(p)
	}
	frozen, err := d.history(httptest.NewRequest("GET", "/dashboard/history?name=example&range=3m&end="+strconv.FormatInt(now-300, 10), nil))
	if err != nil {
		t.Fatal(err)
	}
	points := frozen.(map[string]any)["points"].([]point)
	if len(points) != 1 || points[0].At != now-300 {
		t.Fatalf("selected time moved: %+v", points)
	}

	for _, test := range []struct {
		at   int64
		want int
	}{{now - 86400, 0}, {now - 300, 2}, {now, 2}} {
		sample, err := d.sample(httptest.NewRequest("GET", "/dashboard/sample?at="+strconv.FormatInt(test.at, 10), nil))
		if err != nil {
			t.Fatal(err)
		}
		if len(sample.(map[string]any)["values"].(map[string]any)) != test.want {
			t.Fatal(sample)
		}
	}
}
func TestChatOwnership(t *testing.T) {
	db := testDB(t)
	if err := db.Exec(t.Context(), "INSERT INTO chats VALUES ('one','first','First chat',0,1)"); err != nil {
		t.Fatal(err)
	}
	s := newChatServer(t.Context(), db)
	for _, owner := range []string{"first", "second"} {
		result, err := s.list(t.Context(), owner)
		if err != nil {
			t.Fatal(err)
		}
		if (len(result) == 1) != (owner == "first") {
			t.Fatal(result)
		}
	}
	for _, action := range []string{"read", "send", "respond", "archive", "unarchive", "delete", "interrupt", "mode"} {
		if _, err := s.thread(t.Context(), nil, "second", chatRequest{Thread: "one", Action: action}); err == nil {
			t.Fatalf("allowed %s", action)
		}
	}
}
func TestServerRequestsStayWithTheirThread(t *testing.T) {
	c := connection{approvals: map[string]approval{}, loaded: map[string]bool{}}
	c.receive(rpcMessage{Method: "turn/started", Params: json.RawMessage(`{"threadId":"one"}`)})
	c.receive(rpcMessage{Method: "item/agentMessage/delta", Params: json.RawMessage(`{"threadId":"one","itemId":"i","delta":"hello"}`)})
	c.receive(rpcMessage{ID: json.RawMessage("17"), Method: "item/commandExecution/requestApproval", Params: json.RawMessage(`{"threadId":"one","command":"pwd"}`)})
	if err := c.interaction("two", "17", true, nil); err == nil {
		t.Fatal("wrong thread accepted decision")
	}
	live, pending := c.extras("one")
	if live["i"] != "hello" || len(pending) != 1 {
		t.Fatal(live, pending)
	}
	if out, requests := c.extras("two"); len(out)+len(requests) != 0 {
		t.Fatal(out, requests)
	}
	c.receive(rpcMessage{Method: "turn/completed", Params: json.RawMessage(`{"threadId":"one"}`)})
	if live, pending = c.extras("one"); len(live)+len(pending) != 0 {
		t.Fatal(live, pending)
	}
}
func FuzzHostCPUCounters(f *testing.F) {
	f.Add("cpu 1 0 2 3 4 5 6 7\ncpu0 1 0 2 3")
	f.Fuzz(func(t *testing.T, input string) { var cur counters; _ = readHostCPU(&cur, input) })
}

func TestServiceRateAttribution(t *testing.T) {
	text := "lo: 999 0 0 0 0 0 0 0 888 0 0 0 0 0 0 0\neth0: 30 0 0 0 0 0 0 0 60 0 0 0 0 0 0 0"
	g := group{netKey: "namespace", net: containerTraffic(text)}
	if g.net == nil || *g.net != (netCount{30, 60}) {
		t.Fatalf("counters %v", g.net)
	}
	old := counters{when: time.Unix(3, 0), traffic: map[string]netCount{"namespace": {10, 20}}}
	cur := counters{when: time.Unix(5, 0), traffic: map[string]netCount{}}
	result := mergeComponent(componentSample{}, reading{}, g, &old, &cur)
	if result.In == nil || *result.In != 10 || *result.Out != 20 || *result.InBytes != 30 || *result.OutBytes != 60 {
		t.Fatal(result)
	}
	g.netKey = "recreated"
	result = mergeComponent(result, reading{}, g, &old, &cur)
	if result.In != nil || result.Out != nil {
		t.Fatal("partial network total", result)
	}
}

func TestSharedDockerTraffic(t *testing.T) {
	root := t.TempDir()
	const inspect = `1 catch-app proxy 2026-01-01T00:00:00Z image container:abc "" def /proxy
2 catch-app tunnel 2026-01-01T00:00:00Z image bridge "/ns/a" abc /tunnel
3 catch-app web 2026-01-01T00:00:00Z image bridge "/ns/b" ghi /web
4 catch-app proxy 2026-01-01T00:00:00Z image container:proxy "" jkl /proxy-2`
	for _, pid := range []string{"1", "2", "3", "4"} {
		writeFile(t, filepath.Join(root, pid, "cgroup"), "0::/"+pid, 0600)
	}
	sample := func(prev, cur *counters, rx, tx string) map[string]componentSample {
		t.Helper()
		for _, pid := range []string{"1", "2", "3", "4"} {
			writeFile(t, filepath.Join(root, pid, "net/dev"), "eth0: "+rx+" 0 0 0 0 0 0 0 "+tx+" 0 0 0 0 0 0 0", 0600)
		}
		parts := map[string]componentSample{}
		for _, g := range dockerUsage(root, inspect, map[string]bool{"app": true}) {
			parts[g.part] = mergeComponent(parts[g.part], reading{}, g, prev, cur)
		}
		if len(parts) != 3 || parts["proxy"].replicas != 2 {
			t.Fatalf("lost container data: %+v", parts)
		}
		return parts
	}
	now := time.Now()
	prev := counters{when: now.Add(-2 * time.Second), traffic: map[string]netCount{}}
	cur := counters{when: now, traffic: map[string]netCount{}}
	first := sample(&counters{}, &prev, "100", "200")
	second := sample(&prev, &cur, "130", "240")
	d := dashboard{db: testDB(t)}
	for at, parts := range map[int64]map[string]componentSample{prev.when.Unix(): first, now.Unix(): second} {
		if err := d.saveTick(t.Context(), at, map[string]tick{"app": {Details: parts}}); err != nil {
			t.Fatal(err)
		}
	}
	h, err := d.history(httptest.NewRequest("GET", "/dashboard/history?name=app&range=3m", nil))
	if err != nil {
		t.Fatal(err)
	}
	points := h.(map[string]any)["points"].([]point)
	if len(points) != 2 || points[0].In != nil || points[0].Out != nil {
		t.Fatalf("unexpected initial rates: %+v", points)
	}
	p := points[1]
	if p.In == nil || p.Out == nil || p.InBytes == nil || p.OutBytes == nil ||
		*p.In != 30 || *p.Out != 40 || *p.InBytes != 260 || *p.OutBytes != 480 {
		b, _ := json.Marshal(p)
		t.Fatalf("expected exactly two networks: %s", b)
	}
}

func TestSharedDockerTrafficUnavailable(t *testing.T) {
	root := t.TempDir()
	for _, pid := range []string{"1", "2"} {
		writeFile(t, filepath.Join(root, pid, "cgroup"), "0::/"+pid, 0600)
		writeFile(t, filepath.Join(root, pid, "net/dev"), "eth0: 30 0 0 0 0 0 0 0 60 0 0 0 0 0 0 0", 0600)
	}
	const join = "1 catch-app proxy start image container:abc \"\" def /proxy\n"
	for _, owner := range []string{
		"",
		`2 catch-other web start image bridge "/ns/a" abc /web`,
		`2 catch-app web start image host "/ns/default" abc /web`,
		`2 catch-app web start image container:def "" abc /web`,
		`2 catch-app web start image bridge "" abc /web`,
	} {
		groups := dockerUsage(root, join+owner, map[string]bool{"app": true, "other": true})
		s := mergeComponent(componentSample{}, reading{}, groups[0], &counters{}, &counters{})
		if s.In != nil || s.Out != nil || s.InBytes != nil || s.OutBytes != nil {
			t.Errorf("incorrectly attributed traffic for %q", owner)
		}
	}
}

func FuzzDockerMember(f *testing.F) {
	f.Add(`1 catch-app proxy start image container:abc "" def /proxy`)
	f.Add(`2 catch-app web start image bridge "/ns/a" abc /web`)
	f.Fuzz(func(t *testing.T, line string) {
		c, ok := parseDockerMember(line)
		if ok && c.target != "" && c.netKey != "" {
			t.Fatal("joined container cannot own counters")
		}
	})
}

func TestLiveChatStream(t *testing.T) {
	db := testDB(t)
	if err := db.Exec(t.Context(), "INSERT INTO chats VALUES ('one','owner','test',0,1)"); err != nil {
		t.Fatal(err)
	}
	s := newChatServer(t.Context(), db)
	c := &connection{done: make(chan struct{})}
	s.conn = c
	c.updateStream("turn/started", "one", object{"turn": object{"id": "t"}})
	c.updateStream("item/started", "one", object{"item": object{"type": "commandExecution", "command": "pwd"}})
	c.updateStream("item/commandExecution/outputDelta", "one", object{"delta": "output"})
	c.updateStream("item/reasoning/textDelta", "one", object{"delta": "private"})
	c.updateStream("item/started", "one", object{"item": object{"type": "agentMessage", "phase": "final_answer", "id": "a"}})
	c.updateStream("item/agentMessage/delta", "one", object{"itemId": "a", "delta": "hello"})
	ctx, cancel := context.WithCancel(t.Context())
	r := httptest.NewRequestWithContext(ctx, "GET", "/dashboard/chat/stream?thread=one", nil)
	w := httptest.NewRecorder()
	cancel()
	c.writeFrames(w, r, "one")
	if !strings.Contains(w.Body.String(), "pwd") || !strings.Contains(w.Body.String(), "output") || !strings.Contains(w.Body.String(), "hello") || strings.Contains(w.Body.String(), "private") {
		t.Fatal(w.Body.String())
	}
	prev := c.frame("one")
	c.updateStream("item/agentMessage/delta", "one", object{"itemId": "a", "delta": " there"})
	w = httptest.NewRecorder()
	if err := c.frame("one").write(w, prev); err != nil || !strings.Contains(w.Body.String(), `"answer":" there"`) || !strings.Contains(w.Body.String(), `"append":true`) {
		t.Fatal(w.Body.String(), err)
	}
	c.updateStream("turn/completed", "one", nil)
	for _, owner := range []string{"other", "owner"} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", "/dashboard/chat/stream?thread=one", nil)
		r.Header.Set("X-Yeet-Owner", owner)
		s.stream(w, r)
		if (owner == "other" && w.Code != 404) || (owner == "owner" && !strings.Contains(w.Body.String(), "event: idle")) {
			t.Fatal(owner, w.Code, w.Body.String())
		}
	}
}
