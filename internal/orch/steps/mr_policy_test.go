package steps

import (
	"context"
	"errors"
	"os"
	"testing"

	"aigate/internal/orch/machine"
	"aigate/internal/orch/policy"
	"aigate/internal/orch/store"
)

// W3d-1 (user decision): orchd asks for a Draft MR/PR ONLY when the policy
// allowlist names draft_pr (without a policy file: the --publish-allow list).
// Otherwise there is no broker call at all and the MR is skipped with the
// orchd-only code "policy". The policy is the one the provider already uses
// (re-read when a task starts and when orchd starts).

func policyWith(allow string) string {
	return "version: 1\nclasses:\n  docs: {level: L1}\nallowlist: [" + allow + "]\n"
}

func TestDraftPRPolicyOffMeansNoBrokerCall(t *testing.T) {
	// no policy file and no draft_pr in the static list
	for _, allow := range []policy.Allowlist{nil, policy.NewAllowlist("push_branch", "notify")} {
		mr := okMR()
		e := newEnv(t, func(c *Config, _ *env) { c.MR = mr; c.Publisher = &fakePub{}; c.MRAllow = allow })
		tk := e.drain()
		if tk.State != machine.StateDone || tk.MRState != store.MRSkipped || tk.MRCode != store.MRCodePolicy || tk.Branch != "" || mr.calls() != 0 {
			t.Fatalf("allow %v: %+v calls %d", allow, tk, mr.calls())
		}
		if l := e.ledgerMR(t); len(l) != 1 || l[0].Payload["state"] != "skipped" || l[0].Payload["code"] != "policy" {
			t.Fatalf("ledger %+v", l)
		}
		// a retry under the same policy changes nothing and asks nobody
		if _, err := e.p.RetryMR(context.Background(), e.id); !errors.Is(err, ErrMRNotApplicable) || mr.calls() != 0 {
			t.Fatalf("retry: %v calls %d", err, mr.calls())
		}
	}
	// the static list naming draft_pr: created
	mr := okMR()
	e := newEnv(t, func(c *Config, _ *env) {
		c.MR = mr
		c.Publisher = &fakePub{}
		c.MRAllow = policy.NewAllowlist("push_branch", "draft_pr")
	})
	if tk := e.drain(); tk.MRState != store.MRCreated || mr.calls() != 1 {
		t.Fatalf("draft_pr listed: %+v", tk)
	}
}

// With a policy file the policy decides (the static list is ignored): off with
// allowlist [push_branch], and after the operator adds draft_pr and the policy
// is re-read (orchd restart or the next task's start) a retry creates it.
func TestDraftPRPolicyGateAndRetryAfterTurningItOn(t *testing.T) {
	mr := okMR()
	e, live, path := polEnv(t, "L1", &planPub{kinds: []string{"push_branch"}}, func(c *Config) {
		c.MR = mr
		c.MRAllow = policy.NewAllowlist("draft_pr") // must not matter with a policy
	})
	if err := os.WriteFile(path, []byte(policyWith("push_branch")), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := live.Reload(); err != nil {
		t.Fatal(err)
	}
	tk := e.drain()
	if tk.State != machine.StateDone || tk.MRState != store.MRSkipped || tk.MRCode != store.MRCodePolicy || mr.calls() != 0 {
		t.Fatalf("policy off: %+v calls %d", tk, mr.calls())
	}
	// still off: the retry asks nobody
	if _, err := e.p.RetryMR(context.Background(), e.id); !errors.Is(err, ErrMRNotApplicable) || mr.calls() != 0 {
		t.Fatalf("retry while off: %v calls %d", err, mr.calls())
	}
	// the operator adds draft_pr; the policy is re-read
	if err := os.WriteFile(path, []byte(policyWith("push_branch, draft_pr")), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := live.Reload(); err != nil {
		t.Fatal(err)
	}
	tk, err := e.p.RetryMR(context.Background(), e.id)
	if err != nil || tk.MRState != store.MRCreated || tk.MRCode != "" || mr.calls() != 1 {
		t.Fatalf("retry after turning it on: %+v %v calls %d", tk, err, mr.calls())
	}
	// and a policy that names draft_pr from the start creates it in the hook
	mr2 := okMR()
	e2, _, _ := polEnv(t, "L1", &planPub{kinds: []string{"push_branch"}}, func(c *Config) { c.MR = mr2 })
	if tk := e2.drain(); tk.MRState != store.MRCreated || mr2.calls() != 1 {
		t.Fatalf("policy on: %+v", tk)
	}
}
