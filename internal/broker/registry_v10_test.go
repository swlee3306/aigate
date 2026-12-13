package broker

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"aigate/internal/registrymsg"
)

// v9Rich is a version 9 file: the version 8 sample with the version token raised
// (version 9 knows auto_revise but not merge_on_pass).
var v9Rich = strings.Replace(v8Rich, `"version":8`, `"version":9`, 1)

func TestRegistryV9MigratesToV10Atomically(t *testing.T) {
	dir := stateDirFor(t)
	p := writeRegFile(t, dir, v9Rich, 0o600)
	st := mustOpen(t, dir, LegacySource{ContextRepos: []string{"/srv/ignored"}})
	if got := string(readFile(t, p)); got != curOf(v8Rich) {
		t.Fatalf("file differs from the expected v10:\n%s\n%s", got, curOf(v8Rich))
	}
	if strings.Contains(string(readFile(t, p)), `"merge_on_pass"`) {
		t.Fatal("a migrated row must not get a merge_on_pass key (absent = off)")
	}
	if got, _ := os.ReadFile(p + ".v9.bak"); string(got) != v9Rich {
		t.Fatal("v9 backup missing or changed")
	}
	for _, pr := range st.Snapshot().Projects {
		if pr.MergeOnPass != nil {
			t.Fatalf("project %s: merge_on_pass %v, want absent", pr.ID, *pr.MergeOnPass)
		}
	}
	// a second open changes nothing and does not touch the backup
	before := string(readFile(t, p))
	_ = mustOpen(t, dir, LegacySource{})
	if string(readFile(t, p)) != before {
		t.Fatal("second open rewrote the file")
	}
}

func mergeOnPassFile(version, extra string) string {
	return `{"version":` + version + `,"providers":[],"projects":[{"id":"p","path":"/srv/p","kind":"registered","ai_context":false,` +
		`"provider":null,"remote":null,"auto_merge":{"enabled":false},"origin":"unknown"` + extra + `}],` +
		`"auto_merge_global":{"enabled":false,"max_per_day":5},"orphans":[]}` + "\n"
}

func TestRegistryMergeOnPassKeyRules(t *testing.T) {
	for extra, want := range map[string]string{``: "absent", `,"merge_on_pass":true`: "true", `,"merge_on_pass":false`: "false"} {
		r, migrated, err := parseRegistry([]byte(mergeOnPassFile("10", extra)))
		if err != nil || migrated || len(r.Projects) != 1 {
			t.Fatalf("%q: %v migrated=%v", extra, err, migrated)
		}
		got := "absent"
		if v := r.Projects[0].MergeOnPass; v != nil {
			got = fmt.Sprint(*v)
		}
		if got != want {
			t.Fatalf("%q read as %s, want %s", extra, got, want)
		}
	}
	for name, extra := range map[string]string{
		"null":      `,"merge_on_pass":null`,
		"string":    `,"merge_on_pass":"yes"`,
		"number":    `,"merge_on_pass":1`,
		"upper":     `,"MERGE_ON_PASS":true`,
		"duplicate": `,"merge_on_pass":true,"merge_on_pass":false`,
	} {
		if _, _, err := parseRegistry([]byte(mergeOnPassFile("10", extra))); !errors.Is(err, ErrRegistryBroken) {
			t.Fatalf("%s: err %v, want broken", name, err)
		}
	}
	// version 9 and older do not know the key
	for _, v := range []string{"6", "7", "8", "9"} {
		if r, migrated, err := parseRegistry([]byte(mergeOnPassFile(v, ``))); err != nil || !migrated || r.Version != 10 {
			t.Fatalf("v%s without the key: %v migrated=%v", v, err, migrated)
		}
		if _, _, err := parseRegistry([]byte(mergeOnPassFile(v, `,"merge_on_pass":true`))); !errors.Is(err, ErrRegistryBroken) {
			t.Fatalf("v%s file with merge_on_pass: err %v, want broken", v, err)
		}
	}
	if _, _, err := parseRegistry([]byte(mergeOnPassFile("11", ``))); !errors.Is(err, ErrRegistryBroken) {
		t.Fatalf("v11: %v", err)
	}
}

func TestMergeOnPassIsASwitchOfTheSetFlagFamily(t *testing.T) {
	var p Project
	if f := switchField(&p, registrymsg.FlagMergeOnPass); f == nil || f != &p.MergeOnPass {
		t.Fatal("switchField must give the merge_on_pass field")
	}
	if !registrymsg.ValidSwitchFlag("merge_on_pass") || !registrymsg.ValidSetFlagName("merge_on_pass") {
		t.Fatal("merge_on_pass must be a switch and a set_flag name")
	}
	on := true
	reg := emptyRegistry()
	reg.Projects = []Project{{ID: "p", Path: "/srv/p", Kind: "registered", Origin: "unknown", MergeOnPass: &on}}
	c := cloneRegistry(reg)
	*c.Projects[0].MergeOnPass = false
	if !*reg.Projects[0].MergeOnPass {
		t.Fatal("clone shares the merge_on_pass pointer")
	}
	// the placeholder auto_merge struct stays forced off and is not this switch
	if registrymsg.ValidSwitchFlag("auto_merge") {
		t.Fatal("auto_merge must not be a switch name")
	}
}
