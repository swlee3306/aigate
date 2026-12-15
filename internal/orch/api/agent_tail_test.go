package api

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"aigate/internal/orch/store"
)

// GET /tasks/{id} and /tasks/{id}/events carry agent_tail ("" when none); the list never does;
// the mutating answers (cancel, retry) keep the old TaskView shape. A web session is needed.
func TestAgentTailOnDetailOnly(t *testing.T) {
	w, _ := adversaryEnv(t)
	tok, csrf := w.newSession(t, "alice")
	h := sessionHdr(tok, csrf)
	ctx := context.Background()
	mk := func(p string) int64 {
		id, err := w.env.st.CreateTask(ctx, store.Task{Repo: w.repo, Base: "HEAD", Prompt: p, Class: "c", Agent: "claude"})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	withTail, without := mk("with"), mk("without")
	const tail = "에이전트 마지막 메시지 AGENTTAIL-MARK\n두 번째 줄"
	if err := w.env.st.SetAgentTail(ctx, withTail, tail); err != nil {
		t.Fatal(err)
	}

	for _, path := range []string{"/api/v1/tasks/%d", "/api/v1/tasks/%d/events"} {
		// with a tail
		code, _, b := w.web(t, "GET", fmt.Sprintf(path, withTail), "", h)
		if code != 200 {
			t.Fatalf("%s: %d %s", path, code, b)
		}
		t.Logf("GET %s -> %s", fmt.Sprintf(path, withTail), b)
		var m map[string]json.RawMessage
		json.Unmarshal(b, &m)
		raw := b
		if path != "/api/v1/tasks/%d" {
			raw = m["task"]
		}
		var d map[string]any
		if err := json.Unmarshal(raw, &d); err != nil {
			t.Fatal(err)
		}
		if d["agent_tail"] != tail || d["id"] == nil || d["state"] != "queued" || d["prompt"] != "with" {
			t.Fatalf("%s with tail: %s", path, raw)
		}
		// without: the key is present as an empty string
		code, _, b = w.web(t, "GET", fmt.Sprintf(path, without), "", h)
		if code != 200 {
			t.Fatalf("%s: %d %s", path, code, b)
		}
		raw = b
		if path != "/api/v1/tasks/%d" {
			json.Unmarshal(b, &m)
			raw = m["task"]
		}
		var d2 map[string]any
		json.Unmarshal(raw, &d2)
		if v, ok := d2["agent_tail"]; !ok || v != "" {
			t.Fatalf("%s without tail: %s", path, raw)
		}
		if strings.Contains(string(raw), "AGENTTAIL-MARK") {
			t.Fatalf("tail of another task: %s", raw)
		}
	}

	// the list does not carry the key or the text
	code, _, b := w.web(t, "GET", "/api/v1/tasks", "", h)
	if code != 200 || strings.Contains(string(b), "agent_tail") || strings.Contains(string(b), "AGENTTAIL-MARK") {
		t.Fatalf("list: %d %s", code, b)
	}
	// the cancel answer keeps the TaskView shape
	code, _, b = w.web(t, "POST", fmt.Sprintf("/api/v1/tasks/%d/cancel", withTail), "", h)
	if code != 200 || strings.Contains(string(b), "agent_tail") || strings.Contains(string(b), "AGENTTAIL-MARK") {
		t.Fatalf("cancel: %d %s", code, b)
	}
	// without a session nothing is served
	code, _, b = w.web(t, "GET", fmt.Sprintf("/api/v1/tasks/%d", withTail), "", nil)
	if code == 200 || strings.Contains(string(b), "AGENTTAIL-MARK") {
		t.Fatalf("anonymous read: %d %s", code, b)
	}
}

// The task detail carries the fixed code auto merge ended with (docs/79); the list and a task without one do not.
func TestAutoMergeCodeOnTaskDetailOnly(t *testing.T) {
	w, _ := adversaryEnv(t)
	tok, csrf := w.newSession(t, "alice")
	h := sessionHdr(tok, csrf)
	ctx := context.Background()
	mk := func(p string) int64 {
		id, err := w.env.st.CreateTask(ctx, store.Task{Repo: w.repo, Base: "HEAD", Prompt: p, Class: "c", Agent: "claude"})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	with, without := mk("with"), mk("without")
	if err := w.env.st.SetAutoMerge(ctx, with, "cap_reached"); err != nil {
		t.Fatal(err)
	}
	if err := w.env.st.SetAutoMerge(ctx, without, "Bad Code<img>"); err != nil {
		t.Fatal(err)
	}
	get := func(id int64) map[string]any {
		code, _, b := w.web(t, "GET", fmt.Sprintf("/api/v1/tasks/%d", id), "", h)
		if code != 200 {
			t.Fatalf("detail %d: %d %s", id, code, b)
		}
		var d map[string]any
		if err := json.Unmarshal(b, &d); err != nil {
			t.Fatal(err)
		}
		return d
	}
	if d := get(with); d["auto_merge"] != "cap_reached" {
		t.Fatalf("with: %v", d["auto_merge"])
	}
	if d := get(without); d["auto_merge"] != nil {
		t.Fatalf("a code of the wrong shape was sent: %v", d["auto_merge"])
	}
	code, _, b := w.web(t, "GET", "/api/v1/tasks", "", h)
	if code != 200 || strings.Contains(string(b), "auto_merge") {
		t.Fatalf("the list must not carry it: %d %s", code, b)
	}
}
