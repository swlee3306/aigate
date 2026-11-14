package steps

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"aigate/internal/orch/broker"
	"aigate/internal/orch/store"
)

// W3d-1 (M3): the orchd half of "a bad_url retry succeeds after the operator
// fixed the provider", end to end through the real merge request hook, the real
// BrokerMR client and a unix-socket broker that answers from a script (the
// broker half is internal/broker TestW3d1BadURLThenFixedProviderCreatesOnce).

// scriptedBroker answers create_mr with replies[i] for the i-th call (the last
// one repeats) and records the args.
func scriptedBroker(t *testing.T, replies ...string) (string, func() []map[string]any) {
	t.Helper()
	d, err := os.MkdirTemp("/tmp", "mrs")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	sock := filepath.Join(d, "b.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	var mu sync.Mutex
	var got []map[string]any
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			line, _ := bufio.NewReader(c).ReadBytes('\n')
			var req struct {
				Op   string         `json:"op"`
				Args map[string]any `json:"args"`
			}
			json.Unmarshal(line, &req)
			mu.Lock()
			i := len(got)
			got = append(got, req.Args)
			mu.Unlock()
			if i >= len(replies) {
				i = len(replies) - 1
			}
			c.Write([]byte(replies[i] + "\n"))
			c.Close()
		}
	}()
	return sock, func() []map[string]any { mu.Lock(); defer mu.Unlock(); return append([]map[string]any(nil), got...) }
}

func TestW3d1BadURLRetryEndToEndThroughTheBrokerClient(t *testing.T) {
	const pr = "https://github.com/alice/webapp/pull/41"
	sock, got := scriptedBroker(t,
		`{"ok":false,"code":"bad_url","message":"the provider web address differs"}`, // the hook
		`{"ok":false,"code":"bad_url","message":"still"}`,                            // a retry before the fix
		`{"ok":true,"result":{"iid":41,"url":"`+pr+`","created":true}}`)              // after the fix
	e := newEnv(t, withMR(&BrokerMR{Client: &broker.Client{Socket: sock}}))
	tk := e.drain()
	if tk.State != "done" || tk.MRState != store.MRFailed || tk.MRCode != "bad_url" || tk.MRURL != "" {
		t.Fatalf("hook: %+v", tk)
	}
	var me *MRError
	ctx := store.WithActor(context.Background(), "session:alice")
	if _, err := e.p.RetryMR(ctx, e.id); !errors.As(err, &me) || me.Code != "bad_url" {
		t.Fatalf("retry before the fix: %v", err)
	}
	tk, err := e.p.RetryMR(ctx, e.id)
	if err != nil || tk.MRState != store.MRCreated || tk.MRURL != pr || tk.MRIID != 41 || tk.MRCode != "" || tk.Branch != "orch/1" {
		t.Fatalf("retry after the fix: %+v %v", tk, err)
	}
	args := got()
	if len(args) != 3 {
		t.Fatalf("create_mr calls %d", len(args))
	}
	for _, a := range args {
		if a["repo"] != e.repo || a["branch"] != "orch/1" || a["task"] != float64(1) {
			t.Fatalf("args %v", a)
		}
	}
	// created: a further retry does not ask the broker
	if _, err := e.p.RetryMR(ctx, e.id); !errors.Is(err, ErrMRAlreadyCreated) || len(got()) != 3 {
		t.Fatalf("after created: %v calls %d", err, len(got()))
	}
	l := e.ledgerMR(t)
	if len(l) != 3 || l[0].Payload["code"] != "bad_url" || l[1].Payload["actor"] != "session:alice" || l[2].Payload["state"] != "created" {
		t.Fatalf("ledger %+v", l)
	}
}
