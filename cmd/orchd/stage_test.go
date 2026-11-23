package main

import (
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aigate/internal/orch/steps"
	"aigate/internal/orch/store"
)

func parseVM(t *testing.T, args ...string) *vmFlags {
	t.Helper()
	var v vmFlags
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	v.register(fs)
	if err := fs.Parse(args); err != nil {
		t.Fatal(err)
	}
	return &v
}

func TestAgentStageFlagDefaultsToOffAndIsValidated(t *testing.T) {
	v := parseVM(t)
	if v.AgentStage != "off" || v.agentStageMode() != "off" {
		t.Fatalf("default %q", v.AgentStage)
	}
	if err := v.checkAgentStage(); err != nil {
		t.Fatal(err)
	}
	for _, ok := range []string{"off", "auto"} {
		w := parseVM(t, "--agent-stage="+ok)
		if err := w.checkAgentStage(); err != nil || w.agentStageMode() != ok {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{"on", "AUTO", "Off", "true", "1", " auto", "auto ", "off,auto", "always"} {
		w := parseVM(t, "--agent-stage="+bad)
		err := w.checkAgentStage()
		if err == nil || !strings.Contains(err.Error(), "--agent-stage") {
			t.Errorf("%q accepted: %v", bad, err)
		}
	}
}

func TestAgentStageBadValueRefusedBeforeAnythingIsCreated(t *testing.T) {
	for _, vm := range [][]string{nil, fullVMArgs("")} {
		dir := t.TempDir()
		args := append([]string{"--db", filepath.Join(dir, "db", "o.db"), "--socket", filepath.Join(dir, "s"), "--agent-stage", "sometimes"}, vm...)
		if rc := run(args); rc != 2 {
			t.Fatalf("rc %d, want 2", rc)
		}
		if _, err := os.Stat(filepath.Join(dir, "db")); err == nil {
			t.Fatal("the db dir was created for an invalid --agent-stage")
		}
	}
}

func TestAgentStageEnvironmentIsTheDefaultAndTheFlagWins(t *testing.T) {
	t.Setenv("ORCHD_AGENT_STAGE", "auto")
	if v := parseVM(t); v.AgentStage != "auto" {
		t.Fatalf("env: %q", v.AgentStage)
	}
	if v := parseVM(t, "--agent-stage", "off"); v.AgentStage != "off" {
		t.Fatalf("flag: %q", v.AgentStage)
	}
	t.Setenv("ORCHD_AGENT_STAGE", "bogus")
	if err := parseVM(t).checkAgentStage(); err == nil {
		t.Fatal("a bogus environment value passed")
	}
}

func TestAgentStageIsWiredAndLogged(t *testing.T) {
	for _, mode := range []string{"off", "auto"} {
		v := parseVM(t, append(fullVMArgs(""), "--agent-stage", mode)...)
		st, err := store.Open(filepath.Join(t.TempDir(), "o.db"))
		if err != nil {
			t.Fatal(err)
		}
		// the real provider accepts both modes (the real agent driver has the staging calls)
		if _, err := v.provider(st, filepath.Join(t.TempDir(), "o.db")); err != nil {
			t.Fatalf("%s: %v", mode, err)
		}
		st.Close()
		if out := strings.Join(v.describe("db", 1), "\n"); !strings.Contains(out, "agent dependency staging: "+mode) {
			t.Fatalf("%s: not in the startup log:\n%s", mode, out)
		}
	}
	if !steps.ValidStageMode("") || steps.ValidStageMode("on") {
		t.Fatal("ValidStageMode")
	}
}
