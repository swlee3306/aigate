package steps

import (
	"aigate/internal/orch/policy"
	"context"
	"errors"
	"strings"
	"testing"

	"aigate/internal/orch/broker"
	"aigate/internal/orch/store"
)

// W3d-1 (M2a): the broker's create_mr now also answers for provider-linked
// projects (GitHub PR, GitLab MR through the registry provider). The answer
// shape and the codes are the same, so orchd records them exactly like the
// GitLab ones. These tests pin that, through the real BrokerMR client and a
// fake broker socket.

func brokerEnv(t *testing.T, reply string) (*env, func() []map[string]any) {
	t.Helper()
	sock, got := brokerFake(t, reply)
	e := newEnv(t, withMR(&BrokerMR{Client: &broker.Client{Socket: sock}}))
	return e, got
}

func TestGitHubPRResultRecordedAsCreated(t *testing.T) {
	for _, c := range []struct {
		url     string
		iid     int
		created string
	}{
		{"https://github.com/alice/webapp/pull/41", 41, "true"},
		{"https://github.com/Alice/WebApp/pull/42", 42, "false"}, // an open PR the broker found
		{"https://ghe.example.com/team/svc/pull/3", 3, "true"},   // GitHub Enterprise Server
		{"http://10.0.0.5:8929/team/exist/-/merge_requests/7", 7, "true"},
	} {
		e, got := brokerEnv(t, `{"ok":true,"result":{"iid":`+itoa(c.iid)+`,"url":"`+c.url+`","created":`+c.created+`}}`)
		tk := e.drain()
		if tk.State != "done" || tk.MRState != store.MRCreated || tk.MRURL != c.url || tk.MRIID != int64(c.iid) || tk.MRCode != "" || tk.Branch != "orch/1" {
			t.Fatalf("%s: %+v", c.url, tk)
		}
		args := got()
		if len(args) != 1 || args[0]["repo"] != e.repo || args[0]["branch"] != "orch/1" {
			t.Fatalf("%s: create_mr args %v (task repo %s)", c.url, args, e.repo)
		}
		if l := e.ledgerMR(t); len(l) != 1 || l[0].Payload["state"] != "created" {
			t.Fatalf("%s: ledger %+v", c.url, l)
		}
		if !validMRURL(c.url) {
			t.Fatalf("validMRURL(%q) false", c.url)
		}
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for ; n > 0; n /= 10 {
		b = append([]byte{byte('0' + n%10)}, b...)
	}
	return string(b)
}

func TestOddMRURLsRejected(t *testing.T) {
	bad := []string{
		"javascript:alert(1)//github.com/o/r/pull/1", "github.com/alice/webapp/pull/1", "//github.com/alice/webapp/pull/1",
		"https://github.com/alice/webapp/pull/" + strings.Repeat("1", 2100), "https://user@github.com/alice/webapp/pull/1",
		"https://u:p@github.com/alice/webapp/pull/1", "https://github.com/alice/webapp/pull/1\n", "https://github.com/alice/webapp/pull/1\r\nX: y",
		"https://github.com/alice/webapp/pull/1\t", "https://github.com/alice webapp/pull/1", "https://github.com\\@evil/x",
		"https:///alice/webapp/pull/1", "ftp://github.com/alice/webapp/pull/1",
		"https://github.com/alice/webapp/pull/1‮", "", "HTTPS://github.com/x",
	}
	for _, u := range bad {
		if validMRURL(u) {
			t.Errorf("validMRURL(%q) true", u)
		}
		e := newEnv(t, withMR(&fakeMR{res: MRResult{IID: 1, URL: u, Created: true}}))
		tk := e.drain()
		if tk.State != "done" || tk.MRState != store.MRFailed || tk.MRCode != "bad_url" || tk.MRURL != "" || tk.MRIID != 0 {
			t.Fatalf("%q stored: %+v", u, tk)
		}
		// bad_url is retryable (M2a ruling); the same hostile answer is
		// refused again and nothing is stored
		var me *MRError
		if _, err := e.p.RetryMR(context.Background(), e.id); !errors.As(err, &me) || me.Code != "bad_url" {
			t.Fatalf("%q: retry %v", u, err)
		}
		if tk := e.task(); tk.MRState != store.MRFailed || tk.MRCode != "bad_url" || tk.MRURL != "" || tk.MRIID != 0 {
			t.Fatalf("%q stored on retry: %+v", u, tk)
		}
	}
}

// TestMRCodeToStateTable is the code -> state -> retry table for every code the
// broker's create_mr can answer (both paths share them) plus the client's own.
func TestMRCodeToStateTable(t *testing.T) {
	type row struct {
		reply     string
		state     string
		code      string
		retryCall bool // RetryMR calls the broker again
	}
	errReply := func(c string) string { return `{"ok":false,"code":"` + c + `","message":"glpat-SECRET text"}` }
	rows := []row{
		{errReply("repo_not_mapped"), store.MRSkipped, "", true},
		// bad_url is retryable since the M2a ruling (it was final)
		{errReply("bad_url"), store.MRFailed, "bad_url", true},
		{errReply("upstream_error"), store.MRFailed, "upstream_error", true},
		{errReply("looks_like_secret"), store.MRFailed, "looks_like_secret", true},
		{errReply("rate_limited"), store.MRFailed, "rate_limited", true},
		{errReply("timeout"), store.MRFailed, "timeout", true},
		{errReply("registry_unavailable"), store.MRFailed, "registry_unavailable", true},
		{errReply("bad_request"), store.MRFailed, "bad_request", true},
		{errReply("bad_branch"), store.MRFailed, "bad_branch", true},
		{errReply("busy"), store.MRFailed, "busy", true},
		{errReply("internal_error"), store.MRFailed, "internal_error", true},
		{"garbage", store.MRFailed, "broker_unavailable", true},
		{`{"ok":true,"result":{"iid":1,"url":"https://github.com/a/b/pull/1","created":true,"extra":1}}`, store.MRFailed, "upstream_error", true},
		{`{"ok":true,"result":{"iid":0,"url":"https://github.com/a/b/pull/1","created":true}}`, store.MRFailed, "upstream_error", true},
		{`{"ok":true,"result":{"iid":1,"url":"javascript:x","created":true}}`, store.MRFailed, "bad_url", true},
	}
	for _, r := range rows {
		e, got := brokerEnv(t, r.reply)
		tk := e.drain()
		if tk.State != "done" || tk.MRState != r.state || tk.MRCode != r.code || tk.MRURL != "" || tk.MRIID != 0 {
			t.Fatalf("%s: %+v", r.reply, tk)
		}
		if r.state == store.MRSkipped && tk.Branch != "" {
			t.Fatalf("%s: skipped keeps branch %q", r.reply, tk.Branch)
		}
		for _, ev := range e.events() {
			if strings.Contains(ev.Note, "SECRET") {
				t.Fatalf("broker text leaked: %+v", ev)
			}
		}
		n := len(got())
		_, err := e.p.RetryMR(context.Background(), e.id)
		if called := len(got()) > n; called != r.retryCall {
			t.Fatalf("%s: retry called the broker: %v, want %v", r.reply, called, r.retryCall)
		}
		switch {
		case !r.retryCall || r.state == store.MRSkipped:
			if !errors.Is(err, ErrMRNotApplicable) {
				t.Fatalf("%s: retry %v", r.reply, err)
			}
		default:
			var me *MRError
			if !errors.As(err, &me) || me.Code != r.code {
				t.Fatalf("%s: retry %v", r.reply, err)
			}
		}
	}
}

// The merge request hook runs after publishing -> done whatever the publisher
// did: with the local-only publisher (nothing pushed) create_mr is still asked,
// with the task's repository path. Pinned so a change here is visible (see the
// M2a report: the broker then finds no orch/<n> branch at the provider).
func TestMRHookRunsEvenWhenNothingWasPushed(t *testing.T) {
	sock, got := brokerFake(t, `{"ok":false,"code":"upstream_error","message":"x"}`)
	e := newEnv(t, func(c *Config, _ *env) {
		c.MR = &BrokerMR{Client: &broker.Client{Socket: sock}}
		c.MRAllow = policy.NewAllowlist("draft_pr")
		c.Publisher = LocalOnlyPublisher{}
	})
	tk := e.drain()
	if tk.State != "done" || tk.MRState != store.MRFailed || tk.MRCode != "upstream_error" {
		t.Fatalf("%+v", tk)
	}
	if a := got(); len(a) != 1 || a[0]["repo"] != e.repo {
		t.Fatalf("create_mr args %v", a)
	}
}

// After the operator fixed the provider (its base URL now matches its web
// address), a retry of a bad_url task succeeds.
func TestBadURLRetryCanSucceedAfterTheProviderIsFixed(t *testing.T) {
	f := &fakeMR{err: &MRError{Code: "bad_url"}}
	e := newEnv(t, withMR(f))
	if tk := e.drain(); tk.MRState != store.MRFailed || tk.MRCode != "bad_url" {
		t.Fatalf("first: %+v", tk)
	}
	// still misconfigured: failed again, still retryable
	var me *MRError
	if _, err := e.p.RetryMR(context.Background(), e.id); !errors.As(err, &me) || me.Code != "bad_url" {
		t.Fatalf("second: %v", err)
	}
	f.mu.Lock()
	f.err, f.res = nil, MRResult{IID: 41, URL: "https://github.com/alice/webapp/pull/41", Created: true}
	f.mu.Unlock()
	tk, err := e.p.RetryMR(context.Background(), e.id)
	if err != nil || tk.MRState != store.MRCreated || tk.MRIID != 41 || tk.MRURL != "https://github.com/alice/webapp/pull/41" || tk.MRCode != "" {
		t.Fatalf("after the fix: %+v %v", tk, err)
	}
	if f.calls() != 3 {
		t.Fatalf("calls %d", f.calls())
	}
	if l := e.ledgerMR(t); len(l) != 3 || l[2].Payload["state"] != "created" {
		t.Fatalf("ledger %+v", l)
	}
}
