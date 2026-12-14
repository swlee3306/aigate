package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"aigate/internal/orch/policy"
	"aigate/internal/orch/vm"
)

func TestCountJSON(t *testing.T) {
	if n := countJSON(filepath.Join(t.TempDir(), "missing")); n != 0 {
		t.Errorf("missing dir: %d", n)
	}
	d := t.TempDir()
	for _, f := range []string{"a.json", "b.json", "c.txt"} {
		os.WriteFile(filepath.Join(d, f), []byte("{}"), 0o600)
	}
	os.Mkdir(filepath.Join(d, "dir.json"), 0o700)
	if n := countJSON(d); n != 2 {
		t.Errorf("want 2, got %d", n)
	}
}

func TestOpsSupplier(t *testing.T) {
	at := time.Unix(1000, 0)
	rec := vm.RestoreRecord{At: at, Duration: 3 * time.Second, Phases: []vm.Phase{{Name: "boot", Dur: time.Second}, {Name: "ssh", Dur: 2 * time.Second, Err: "x"}}}
	v := opsSupplier("rev", at, func() string { return "h" }, func() (vm.RestoreRecord, bool) { return rec, true }, t.TempDir())()
	if v.Build != "rev" || v.PolicyHash != "h" || v.LastRestore == nil || v.LastRestore.Seconds != 3 ||
		len(v.LastRestore.Phases) != 2 || v.LastRestore.Phases[1].OK || !v.LastRestore.OK {
		t.Errorf("got %+v", v)
	}
	if v := opsSupplier("rev", at, nil, nil, "")(); v.LastRestore != nil || v.PolicyHash != "" {
		t.Errorf("no providers: %+v", v)
	}
	if v := policySupplier(nil, true)(); v.Hash != "" {
		t.Errorf("nil live: %+v", v)
	}
}

func TestCloudSupplierMapsAndHidesText(t *testing.T) {
	if cloudSupplier(nil) != nil {
		t.Fatal("no VM must give a nil supplier (no cloud block in /ops)")
	}
	at := time.Date(2026, 11, 9, 10, 0, 0, 0, time.UTC)
	ok := cloudSupplier(func(context.Context) vm.CloudInfo {
		return vm.CloudInfo{OK: true, Gigabytes: vm.CloudLimit{Limit: 300, InUse: 180, Reserved: 30},
			Volumes: vm.CloudLimit{Limit: -1, InUse: 7, Unlimited: true}, VMName: "test-vm", VMStatus: "ACTIVE",
			RestoreVolumes: 2, CheckedAt: at,
			History: []vm.RestoreRecord{{At: at, Duration: 53 * time.Second, Err: "secret host text"}}}
	})(context.Background())
	if !ok.OK || ok.Quota.Gigabytes.Limit != 300 || !ok.Quota.Volumes.Unlimited || ok.TestVM.Status != "ACTIVE" ||
		ok.RestoreVolumes != 2 || len(ok.History) != 1 || ok.History[0].OK || ok.History[0].Seconds != 53 {
		t.Errorf("%+v", ok)
	}
	for in, want := range map[string]string{vm.CloudTimeout: "cloud_timeout", vm.CloudUnavailable: "cloud_unavailable", "weird: host x": "cloud_unavailable"} {
		v := cloudSupplier(func(context.Context) vm.CloudInfo { return vm.CloudInfo{Code: in} })(context.Background())
		if v.OK || v.Code != want || v.Quota != nil || v.TestVM != nil {
			t.Errorf("%q -> %+v", in, v)
		}
	}
}

func TestPolicySupplierReportsPlan(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "policy.yml")
	body := "version: 1\ndefault_level: L0\nclasses:\n  docs: {level: L2}\nallowlist: [push_branch, plan]\n" +
		"limits: {agent_timeout: 20m, max_concurrent: 2, max_commits: 50, max_fetch_bytes: 1048576}\nrepo_roots: [/srv/repos]\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	live, err := policy.NewLive(path, filepath.Join(dir, "ledger.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	v := policySupplier(live, false)()
	if v.PlanAIMode != "api" {
		t.Errorf("plan_ai_mode = %q, want api", v.PlanAIMode)
	}
	found := false
	for _, k := range v.Allowlist {
		found = found || k == "plan"
	}
	if !found {
		t.Errorf("allowlist = %v, want plan in it (the screen reads it to know the feature is on)", v.Allowlist)
	}
	if z := policySupplier(nil, false)(); z.PlanAIMode != "" {
		t.Errorf("without a policy file the view is empty: %+v", z)
	}
}
