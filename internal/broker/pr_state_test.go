package broker

import (
	"encoding/json"
	"strings"
	"testing"
)

// docs/75 T2: pr_state reads one pull request and answers open | merged | closed.

func (e *mergeEnv) prState(args map[string]any) (string, *OpError) {
	e.t.Helper()
	res, oe := e.do("pr_state", args)
	if oe != nil {
		return "", oe
	}
	b, _ := json.Marshal(res)
	var out map[string]string
	if err := json.Unmarshal(b, &out); err != nil || len(out) != 1 {
		e.t.Fatalf("answer %s", b)
	}
	return out["state"], nil
}

func prArgs(e *mergeEnv) map[string]any { return map[string]any{"repo": e.root + "/webapp", "pr": 41} }

func TestPRStateReportsOpenMergedClosed(t *testing.T) {
	e := newMergeEnv(t, nil) // no merge_on_pass switch: a read needs none
	for _, c := range []struct {
		state  string
		merged bool
		want   string
	}{{"open", false, "open"}, {"closed", true, "merged"}, {"closed", false, "closed"}} {
		e.f.mu.Lock()
		e.f.ghState, e.f.merged = c.state, c.merged
		e.f.mu.Unlock()
		got, oe := e.prState(prArgs(e))
		if oe != nil || got != c.want {
			t.Fatalf("state=%s merged=%v → %q, %v; want %q", c.state, c.merged, got, oe, c.want)
		}
	}
}

func TestPRStateRefusesMismatchedNumber(t *testing.T) {
	e := newMergeEnv(t, nil)
	e.f.mu.Lock()
	e.f.number = 99
	e.f.mu.Unlock()
	if got, oe := e.prState(prArgs(e)); oe == nil || got != "" {
		t.Fatalf("a different pull request number was accepted: %q", got)
	}
}

func TestPRStateRefusesBadArguments(t *testing.T) {
	e := newMergeEnv(t, nil)
	for name, a := range map[string]map[string]any{
		"extra key": {"repo": e.root + "/webapp", "pr": 41, "sha": mergeSHA},
		"pr zero":   {"repo": e.root + "/webapp", "pr": 0},
		"no repo":   {"pr": 41},
		"huge pr":   {"repo": e.root + "/webapp", "pr": 99999999999},
	} {
		if _, oe := e.prState(a); oe == nil || oe.Code != "bad_request" {
			t.Fatalf("%s: %+v, want bad_request", name, oe)
		}
	}
}

func TestPRStateRefusesRepoNotLinkedToGitHub(t *testing.T) {
	e := newMergeEnv(t, nil)
	if _, oe := e.prState(map[string]any{"repo": e.root + "/nothing", "pr": 41}); oe == nil || oe.Code != "not_github" {
		t.Fatalf("unknown repo: %+v", oe)
	}
}

func TestPRStateLeaksNothingFromGitHub(t *testing.T) {
	e := newMergeEnv(t, nil)
	e.f.mu.Lock()
	e.f.getStatus = 404
	e.f.mu.Unlock()
	_, oe := e.prState(prArgs(e))
	if oe == nil || oe.Code != "not_found" {
		t.Fatalf("404 → %+v, want not_found", oe)
	}
	b, _ := json.Marshal(oe)
	if strings.Contains(string(b), "canary") || strings.Contains(string(b), "gone") {
		t.Fatalf("GitHub text leaked: %s", b)
	}
	e.f.mu.Lock()
	e.f.getStatus = 500
	e.f.mu.Unlock()
	if _, oe := e.prState(prArgs(e)); oe == nil || oe.Code != "unavailable" {
		t.Fatalf("500 → %+v, want unavailable", oe)
	}
}

func TestPRStateDoesNotCountAsMergeAttempt(t *testing.T) {
	e := newMergeEnv(t, boolp(true))
	for i := 0; i < 12; i++ { // far over any daily merge cap
		if _, oe := e.prState(prArgs(e)); oe != nil {
			t.Fatal(oe)
		}
	}
	code, oe := e.merge(e.args())
	if oe != nil || code != "merged" {
		t.Fatalf("merge after reads = %q, %+v", code, oe)
	}
	if e.f.putCount() != 1 {
		t.Fatalf("puts = %d", e.f.putCount())
	}
}
