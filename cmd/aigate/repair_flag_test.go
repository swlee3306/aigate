package main

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

// docs/47 R-D5: repair mode (gate.Options.RepairBase) is set only by orchd
// from a signed repair link. The aigate CLI, which a repository's own
// scripts could call, has no way to set it.
func TestCLICannotEnableRepairMode(t *testing.T) {
	for _, flagName := range []string{"--repair-base", "--repair", "-repair-base", "--repairbase"} {
		var out, errb bytes.Buffer
		code := cmdRun([]string{"--base", "HEAD~1", flagName}, &out, &errb)
		if code == 0 || !strings.Contains(errb.String(), "flag provided but not defined") {
			t.Fatalf("%s: code %d stderr %q", flagName, code, errb.String())
		}
	}
	for _, f := range []string{"cli.go", "main.go", "approve_shared.go", "stats.go"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "RepairBase") {
			t.Fatalf("%s mentions RepairBase", f)
		}
	}
}
