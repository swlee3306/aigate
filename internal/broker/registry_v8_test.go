package broker

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// docs/59 (U-D1): registry v8. A GitLab provider may carry web_url, the web
// root its web_url values are compared against (empty = none); a v7 file is
// rewritten as v8 with every row unchanged, after a once-only
// registry.json.v7.bak.

// v7Rich is v6Rich as a v7 file that also carries a group record (a v7
// property a careless migration could lose).
var v7Rich = strings.Replace(strings.Replace(v6Rich, `"version":6`, `"version":7`, 1),
	"]}\n", `],"groups":[{"provider":"gl","path":"team/sub","id":9,"created_at":"2026-11-18T01:02:03Z"}]}`+"\n", 1)

func TestRegistryV7MigratesToV8Atomically(t *testing.T) {
	if !strings.Contains(v7Rich, `"groups":[{`) || !strings.Contains(v7Rich, `"pr":false`) || !strings.HasSuffix(v7Rich, "}\n") {
		t.Fatalf("sample: %s", v7Rich)
	}
	dir := stateDirFor(t)
	p := writeRegFile(t, dir, v7Rich, 0o600)
	st := mustOpen(t, dir, LegacySource{ContextRepos: []string{"/srv/ignored"}})
	if got := string(readFile(t, p)); got != curOf(v7Rich) {
		t.Fatalf("file differs from the expected v8:\n%s\n%s", got, curOf(v7Rich))
	}
	snap := st.Snapshot()
	if snap.Version != 10 || len(snap.Groups) != 1 || snap.Groups[0] != groupRec("gl", "team/sub", 9) || strings.Contains(string(readFile(t, p)), `"web_url"`) {
		t.Fatalf("migrated: version %d groups %v", snap.Version, snap.Groups)
	}
	var old Registry
	if err := json.Unmarshal([]byte(v7Rich), &old); err != nil {
		t.Fatal(err)
	}
	if jsonOf(t, snap.Projects) != jsonOf(t, old.Projects) || jsonOf(t, snap.Orphans) != jsonOf(t, old.Orphans) ||
		jsonOf(t, snap.Providers) != jsonOf(t, old.Providers) || jsonOf(t, snap.Groups) != jsonOf(t, old.Groups) {
		t.Fatal("rows changed by the migration")
	}
	for _, pr := range snap.Providers {
		if pr.WebURL != "" {
			t.Fatalf("a migrated provider has a web root: %+v", pr)
		}
	}
	bak := p + ".v7.bak"
	if got, err := os.ReadFile(bak); err != nil || string(got) != v7Rich {
		t.Fatalf("backup missing or different: %v", err)
	}
	if fi, _ := os.Stat(bak); fi.Mode().Perm() != 0o600 {
		t.Fatalf("backup mode %v", fi.Mode())
	}
	// idempotent: a second open neither rewrites nor touches the backup
	before := readFile(t, p)
	st2 := mustOpen(t, dir, LegacySource{})
	if !bytes.Equal(before, readFile(t, p)) {
		t.Fatal("second open rewrote the file")
	}
	if err := st2.Update(func(r *Registry) error { r.Providers[0].WebURL = "http://192.168.0.100:18082"; return nil }); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(bak); string(got) != v7Rich {
		t.Fatal("backup changed by a later write")
	}
	// round trip: the web root is written and read back exactly
	st3 := mustOpen(t, dir, LegacySource{})
	if w := st3.Snapshot().Providers[0]; w.ID != "gl" || w.WebURL != "http://192.168.0.100:18082" {
		t.Fatalf("round trip: %+v", w)
	}
	if !strings.Contains(string(readFile(t, p)), `{"id":"gl","kind":"gitlab","base_url":"http://h","ssh_url":"ssh://git@h","token_ref":"t","web_url":"http://192.168.0.100:18082"}`) {
		t.Fatalf("file: %s", readFile(t, p))
	}
	// an existing backup is never overwritten
	dir2 := stateDirFor(t)
	p2 := writeRegFile(t, dir2, v7Rich, 0o600)
	if err := os.WriteFile(p2+".v7.bak", []byte("keep me"), 0o600); err != nil {
		t.Fatal(err)
	}
	mustOpen(t, dir2, LegacySource{})
	if got, _ := os.ReadFile(p2 + ".v7.bak"); string(got) != "keep me" {
		t.Fatal("existing backup overwritten")
	}
	// a failed rewrite leaves the v7 file untouched (backup already on disk)
	dir3 := stateDirFor(t)
	p3 := writeRegFile(t, dir3, v7Rich, 0o600)
	o := regOpts()
	o.failAt = func(string) error { return errors.New("boom") }
	if _, err := OpenRegistry(dir3, LegacySource{}, o); err == nil {
		t.Fatal("a failed rewrite was not a start failure")
	}
	if string(readFile(t, p3)) != v7Rich {
		t.Fatal("v7 file changed by a failed migration")
	}
	if got, _ := os.ReadFile(p3 + ".v7.bak"); string(got) != v7Rich {
		t.Fatal("backup not written before the rewrite")
	}
}

// A docs/52 broker (registry version 7) refuses every v8 file by its version;
// a v7 (or older) file can never carry web_url.
func TestOldBrokerRefusesV8(t *testing.T) {
	if registryVersion != 10 || registryVersionV7 != 7 || emptyRegistry().Version != 10 {
		t.Fatalf("version constants moved: %d %d", registryVersion, registryVersionV7)
	}
	oldAccepts := func(b []byte) bool {
		dec := json.NewDecoder(bytes.NewReader(b))
		dec.DisallowUnknownFields()
		var r registryV7 // the docs/52 shape, exactly
		return dec.Decode(&r) == nil && r.Version == 7
	}
	if !oldAccepts([]byte(v7Rich)) {
		t.Fatal("replica of the v7 loader rejects a v7 file")
	}
	dir := stateDirFor(t)
	st := mustOpen(t, dir, LegacySource{ContextRepos: []string{"/srv/a"}})
	path := filepath.Join(dir, RegistryFileName)
	if oldAccepts(readFile(t, path)) {
		t.Fatal("a v8 file would be accepted by v7 code")
	}
	if err := st.Update(func(r *Registry) error {
		r.Providers = append(r.Providers, Provider{ID: "gl", Kind: "gitlab", BaseURL: "http://h", SSHURL: "ssh://git@h", TokenRef: "t", WebURL: "http://lan.example:1"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{"7", "6", "5", "4", "3", "2"} {
		forced := strings.Replace(string(readFile(t, path)), `"version":10`, `"version":`+v, 1)
		if v == "7" && oldAccepts([]byte(forced)) {
			t.Fatal("a v8 web_url would pass the v7 strict decoder")
		}
		// the current code refuses the same thing: an older file with web_url is broken
		dir2 := stateDirFor(t)
		writeRegFile(t, dir2, forced, 0o600)
		if _, err := OpenRegistry(dir2, LegacySource{}, regOpts()); !errors.Is(err, ErrRegistryBroken) {
			t.Errorf("a v%s file with web_url was accepted: %v", v, err)
		}
	}
}

func TestRegistryV8WebURLRules(t *testing.T) {
	file := func(gl, gh string) string {
		return `{"version":8,"providers":[{"id":"gl","kind":"gitlab","base_url":"http://h","ssh_url":"ssh://git@h","token_ref":"t"` + gl + `},` +
			`{"id":"gh","kind":"github","base_url":"https://api.github.com","ssh_url":"ssh://git@github.com","token_ref":"g"` + gh + `}],` +
			`"projects":[],"auto_merge_global":{"enabled":false,"max_per_day":5},"orphans":[]}`
	}
	ok := map[string]string{
		"absent":    file(``, ``),
		"empty":     file(`,"web_url":""`, `,"web_url":""`),
		"lan":       file(`,"web_url":"http://192.168.0.100:18082"`, ``),
		"https":     file(`,"web_url":"https://git.example.com:8443"`, ``),
		"loopback":  file(`,"web_url":"http://127.0.0.1:1"`, ``), // never dialed: no address policy
		"same base": file(`,"web_url":"http://h"`, ``),
	}
	for name, content := range ok {
		dir := stateDirFor(t)
		writeRegFile(t, dir, content, 0o600)
		st, err := OpenRegistry(dir, LegacySource{}, regOpts())
		if err != nil || st.Err() != nil {
			t.Errorf("%s refused: %v", name, err)
		}
	}
	bad := map[string]string{
		"github web_url":  file(``, `,"web_url":"http://lan.example"`),
		"path":            file(`,"web_url":"http://lan.example/x"`, ``),
		"trailing slash":  file(`,"web_url":"http://lan.example/"`, ``),
		"userinfo":        file(`,"web_url":"http://u@lan.example"`, ``),
		"ftp":             file(`,"web_url":"ftp://lan.example"`, ``),
		"query":           file(`,"web_url":"http://lan.example?x"`, ``),
		"not a string":    file(`,"web_url":1`, ``),
		"null":            file(`,"web_url":null`, ``),
		"other spelling":  file(`,"WEB_URL":"http://lan.example"`, ``),
		"duplicate key":   file(`,"web_url":"http://a.example","web_url":"http://b.example"`, ``),
		"control char":    file(`,"web_url":"http://lan.example\u0001"`, ``),
		"201 bytes":       file(`,"web_url":"http://`+strings.Repeat("a", 194)+`"`, ``),
		"unknown sibling": file(`,"web_root":"http://lan.example"`, ``),
	}
	for name, content := range bad {
		dir := stateDirFor(t)
		p := writeRegFile(t, dir, content, 0o600)
		st, err := OpenRegistry(dir, LegacySource{}, regOpts())
		if !errors.Is(err, ErrRegistryBroken) || st.Err() == nil {
			t.Errorf("%s: not refused: %v", name, err)
			continue
		}
		if string(readFile(t, p)) != content {
			t.Errorf("%s: broken file modified", name)
		}
	}
	// Update validates too: nothing changes on a refused web root
	st := mustOpen(t, stateDirFor(t), LegacySource{})
	if err := st.Update(func(r *Registry) error {
		r.Providers = append(r.Providers, Provider{ID: "gh", Kind: "github", BaseURL: "https://api.github.com", SSHURL: "ssh://git@github.com", TokenRef: "g", WebURL: "http://lan.example"})
		return nil
	}); err == nil {
		t.Fatal("a GitHub provider with a web root was written")
	}
	if len(st.Snapshot().Providers) != 0 {
		t.Fatal("memory changed by a refused update")
	}
}
