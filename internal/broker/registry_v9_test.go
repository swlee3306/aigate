package broker

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"aigate/internal/registrymsg"
)

// docs/66 (S-D1, S-D2): registry v9. A project may carry auto_revise, a boolean;
// ABSENT MEANS OFF (the other switches mean on). A v8 file is rewritten as v9
// with every row unchanged and no auto_revise key, after a once-only
// registry.json.v8.bak.

// v8Rich is v7Rich as a v8 file that also carries a provider web_url (a v8
// property a careless migration could lose).
var v8Rich = strings.Replace(strings.Replace(v7Rich, `"version":7`, `"version":8`, 1),
	`"token_ref":"t"}`, `"token_ref":"t","web_url":"http://192.168.0.100:18082"}`, 1)

func TestRegistryV8MigratesToV9Atomically(t *testing.T) {
	if !strings.Contains(v8Rich, `"web_url":"http://192.168.0.100:18082"`) || !strings.Contains(v8Rich, `"groups":[{`) || !strings.Contains(v8Rich, `"pr":false`) {
		t.Fatalf("sample: %s", v8Rich)
	}
	dir := stateDirFor(t)
	p := writeRegFile(t, dir, v8Rich, 0o600)
	st := mustOpen(t, dir, LegacySource{ContextRepos: []string{"/srv/ignored"}})
	if got := string(readFile(t, p)); got != curOf(v8Rich) {
		t.Fatalf("file differs from the expected v9:\n%s\n%s", got, curOf(v8Rich))
	}
	if strings.Contains(string(readFile(t, p)), `"auto_revise"`) {
		t.Fatal("a migrated row must not get an auto_revise key (absent = off)")
	}
	snap := st.Snapshot()
	if snap.Version != 10 {
		t.Fatalf("version %d", snap.Version)
	}
	for _, pr := range snap.Projects {
		if pr.AutoRevise != nil {
			t.Fatalf("project %s: auto_revise %v, want absent", pr.ID, *pr.AutoRevise)
		}
	}
	var old Registry
	if err := json.Unmarshal([]byte(v8Rich), &old); err != nil {
		t.Fatal(err)
	}
	if jsonOf(t, snap.Projects) != jsonOf(t, old.Projects) || jsonOf(t, snap.Orphans) != jsonOf(t, old.Orphans) ||
		jsonOf(t, snap.Providers) != jsonOf(t, old.Providers) || jsonOf(t, snap.Groups) != jsonOf(t, old.Groups) {
		t.Fatal("rows changed by the migration")
	}
	bak := p + ".v8.bak"
	if got, err := os.ReadFile(bak); err != nil || string(got) != v8Rich {
		t.Fatalf("backup missing or different: %v", err)
	}
	if fi, _ := os.Stat(bak); fi.Mode().Perm() != 0o600 {
		t.Fatalf("backup mode %v", fi.Mode())
	}
	// idempotent
	before := readFile(t, p)
	mustOpen(t, dir, LegacySource{})
	if !bytes.Equal(before, readFile(t, p)) {
		t.Fatal("second open rewrote the file")
	}
	// an existing backup is never overwritten
	dir2 := stateDirFor(t)
	p2 := writeRegFile(t, dir2, v8Rich, 0o600)
	if err := os.WriteFile(p2+".v8.bak", []byte("keep me"), 0o600); err != nil {
		t.Fatal(err)
	}
	mustOpen(t, dir2, LegacySource{})
	if got, _ := os.ReadFile(p2 + ".v8.bak"); string(got) != "keep me" {
		t.Fatal("existing backup overwritten")
	}
	// a failed rewrite leaves the v8 file untouched (backup already on disk)
	dir3 := stateDirFor(t)
	p3 := writeRegFile(t, dir3, v8Rich, 0o600)
	o := regOpts()
	o.failAt = func(string) error { return errors.New("boom") }
	if _, err := OpenRegistry(dir3, LegacySource{}, o); err == nil {
		t.Fatal("a failed rewrite was not a start failure")
	}
	if string(readFile(t, p3)) != v8Rich {
		t.Fatal("v8 file changed by a failed migration")
	}
	if got, _ := os.ReadFile(p3 + ".v8.bak"); string(got) != v8Rich {
		t.Fatal("backup not written before the rewrite")
	}
}

// row builds a one-project file of the given version around extra project keys.
func autoReviseFile(version, extra string) string {
	return `{"version":` + version + `,"providers":[],"projects":[{"id":"p","path":"/srv/p","kind":"registered","ai_context":false,` +
		`"provider":null,"remote":null,"auto_merge":{"enabled":false},"origin":"unknown"` + extra + `}],` +
		`"auto_merge_global":{"enabled":false,"max_per_day":5},"orphans":[]}` + "\n"
}

func TestRegistryAutoReviseKeyRules(t *testing.T) {
	// v10 (current) and v9: absent, true and false are valid and read as written
	for extra, want := range map[string]string{``: "absent", `,"auto_revise":true`: "true", `,"auto_revise":false`: "false"} {
		r, migrated, err := parseRegistry([]byte(autoReviseFile("10", extra)))
		if err != nil || migrated || len(r.Projects) != 1 {
			t.Fatalf("%q: %v migrated=%v", extra, err, migrated)
		}
		got := "absent"
		if v := r.Projects[0].AutoRevise; v != nil {
			got = map[bool]string{true: "true", false: "false"}[*v]
		}
		if got != want {
			t.Fatalf("%q read as %s, want %s", extra, got, want)
		}
	}
	// v9 files keep the key and migrate to v10
	for extra, want := range map[string]string{`,"auto_revise":true`: "true", `,"auto_revise":false`: "false"} {
		r, migrated, err := parseRegistry([]byte(autoReviseFile("9", extra)))
		if err != nil || !migrated || r.Version != 10 || r.Projects[0].AutoRevise == nil || fmt.Sprint(*r.Projects[0].AutoRevise) != want {
			t.Fatalf("v9 %q: %v migrated=%v", extra, err, migrated)
		}
	}
	// v10: anything but a plain boolean under the exact lower-case name is a broken file
	for name, extra := range map[string]string{
		"null":      `,"auto_revise":null`,
		"string":    `,"auto_revise":"yes"`,
		"number":    `,"auto_revise":1`,
		"upper":     `,"AUTO_REVISE":true`,
		"mixed":     `,"Auto_Revise":true`,
		"duplicate": `,"auto_revise":true,"auto_revise":false`,
	} {
		if _, _, err := parseRegistry([]byte(autoReviseFile("10", extra))); !errors.Is(err, ErrRegistryBroken) {
			t.Fatalf("%s: err %v, want broken", name, err)
		}
	}
	// versions 6, 7 and 8 do not know the key: it is an unknown key there
	for _, v := range []string{"6", "7", "8"} {
		if r, migrated, err := parseRegistry([]byte(autoReviseFile(v, ``))); err != nil || !migrated || r.Version != 10 {
			t.Fatalf("v%s without the key: %v migrated=%v", v, err, migrated)
		}
		if _, _, err := parseRegistry([]byte(autoReviseFile(v, `,"auto_revise":true`))); !errors.Is(err, ErrRegistryBroken) {
			t.Fatalf("v%s file with auto_revise: err %v, want broken", v, err)
		}
	}
	// a version 11 file is refused (an older/newer shape is never guessed)
	if _, _, err := parseRegistry([]byte(autoReviseFile("11", ``))); !errors.Is(err, ErrRegistryBroken) {
		t.Fatalf("v11: %v", err)
	}
}

func TestAutoReviseIsASwitchOfTheSetFlagFamily(t *testing.T) {
	var p Project
	f := switchField(&p, registrymsg.FlagAutoRevise)
	if f == nil || f != &p.AutoRevise {
		t.Fatal("switchField must give the auto_revise field")
	}
	if !registrymsg.ValidSwitchFlag("auto_revise") || !registrymsg.ValidSetFlagName("auto_revise") {
		t.Fatal("auto_revise must be a switch and a set_flag name")
	}
	// a copy of a registry does not share the pointer (deep copy)
	on := true
	reg := emptyRegistry()
	reg.Projects = []Project{{ID: "p", Path: "/srv/p", Kind: "registered", Origin: "unknown", AutoRevise: &on}}
	c := cloneRegistry(reg)
	*c.Projects[0].AutoRevise = false
	if !*reg.Projects[0].AutoRevise {
		t.Fatal("clone shares the auto_revise pointer")
	}
}
