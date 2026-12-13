package broker

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// docs/52 (G-D1): registry v7. The registry gains the optional record list
// `groups` ({provider, path, id, created_at}: GitLab groups this tool created);
// a v6 file is rewritten as v7 with every row unchanged, after a once-only
// registry.json.v6.bak.

// v6Rich is v4Rich as a v6 file with a switch set (a v6 property a careless
// migration could lose).
var v6Rich = strings.Replace(strings.Replace(v4Rich, `"version":4`, `"version":6`, 1),
	`"origin":"linked"},`, `"origin":"linked","pr":false},`, 1)

func groupRec(provider, path string, id int64) CreatedGroup {
	return CreatedGroup{Provider: provider, Path: path, ID: id, CreatedAt: "2026-11-18T01:02:03Z"}
}

func TestRegistryV6MigratesToV7Atomically(t *testing.T) {
	if !strings.Contains(v6Rich, `"pr":false`) {
		t.Fatal("sample has no switch")
	}
	dir := stateDirFor(t)
	p := writeRegFile(t, dir, v6Rich, 0o600)
	st := mustOpen(t, dir, LegacySource{ContextRepos: []string{"/srv/ignored"}})
	if got := string(readFile(t, p)); got != curOf(v6Rich) {
		t.Fatalf("file differs from the expected v7:\n%s\n%s", got, curOf(v6Rich))
	}
	snap := st.Snapshot()
	if snap.Version != 10 || len(snap.Groups) != 0 || strings.Contains(string(readFile(t, p)), `"groups"`) {
		t.Fatalf("migrated: version %d groups %v", snap.Version, snap.Groups)
	}
	var old Registry
	if err := json.Unmarshal([]byte(v6Rich), &old); err != nil {
		t.Fatal(err)
	}
	if jsonOf(t, snap.Projects) != jsonOf(t, old.Projects) || jsonOf(t, snap.Orphans) != jsonOf(t, old.Orphans) ||
		jsonOf(t, snap.Providers) != jsonOf(t, old.Providers) {
		t.Fatal("rows changed by the migration")
	}
	bak := p + ".v6.bak"
	if got, err := os.ReadFile(bak); err != nil || string(got) != v6Rich {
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
	if err := st2.Update(func(r *Registry) error { r.Groups = append(r.Groups, groupRec("gl", "team/sub", 9)); return nil }); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(bak); string(got) != v6Rich {
		t.Fatal("backup changed by a later write")
	}
	// round trip: the record is written and read back exactly
	st3 := mustOpen(t, dir, LegacySource{})
	if g := st3.Snapshot().Groups; len(g) != 1 || g[0] != groupRec("gl", "team/sub", 9) {
		t.Fatalf("round trip: %v", g)
	}
	if !strings.Contains(string(readFile(t, p)), `"groups":[{"provider":"gl","path":"team/sub","id":9,"created_at":"2026-11-18T01:02:03Z"}]`) {
		t.Fatalf("file: %s", readFile(t, p))
	}
	// an existing backup is never overwritten
	dir2 := stateDirFor(t)
	p2 := writeRegFile(t, dir2, v6Rich, 0o600)
	if err := os.WriteFile(p2+".v6.bak", []byte("keep me"), 0o600); err != nil {
		t.Fatal(err)
	}
	mustOpen(t, dir2, LegacySource{})
	if got, _ := os.ReadFile(p2 + ".v6.bak"); string(got) != "keep me" {
		t.Fatal("existing backup overwritten")
	}
	// a failed rewrite leaves the v6 file untouched (backup already on disk)
	dir3 := stateDirFor(t)
	p3 := writeRegFile(t, dir3, v6Rich, 0o600)
	o := regOpts()
	o.failAt = func(string) error { return errors.New("boom") }
	if _, err := OpenRegistry(dir3, LegacySource{}, o); err == nil {
		t.Fatal("a failed rewrite was not a start failure")
	}
	if string(readFile(t, p3)) != v6Rich {
		t.Fatal("v6 file changed by a failed migration")
	}
	if got, _ := os.ReadFile(p3 + ".v6.bak"); string(got) != v6Rich {
		t.Fatal("backup not written before the rewrite")
	}
}

// A docs/42 broker (registry version 6) refuses every v7 file by its version;
// a v6 file can never carry groups.
func TestOldBrokerRefusesV7(t *testing.T) {
	if registryVersion != 10 || registryVersionV6 != 6 || emptyRegistry().Version != 10 {
		t.Fatalf("version constants moved: %d %d", registryVersion, registryVersionV6)
	}
	oldAccepts := func(b []byte) bool {
		dec := json.NewDecoder(bytes.NewReader(b))
		dec.DisallowUnknownFields()
		var r registryV6 // the docs/42 shape, exactly
		return dec.Decode(&r) == nil && r.Version == 6
	}
	if !oldAccepts([]byte(v6Rich)) {
		t.Fatal("replica of the v6 loader rejects a v6 file")
	}
	dir := stateDirFor(t)
	st := mustOpen(t, dir, LegacySource{ContextRepos: []string{"/srv/a"}})
	path := filepath.Join(dir, RegistryFileName)
	if oldAccepts(readFile(t, path)) {
		t.Fatal("a v8 file would be accepted by v6 code")
	}
	if err := st.Update(func(r *Registry) error {
		r.Providers = append(r.Providers, Provider{ID: "gl", Kind: "gitlab", BaseURL: "http://h", SSHURL: "ssh://git@h", TokenRef: "t"})
		r.Groups = []CreatedGroup{groupRec("gl", "team", 7)}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	forced := strings.Replace(string(readFile(t, path)), `"version":10`, `"version":6`, 1)
	if oldAccepts([]byte(forced)) {
		t.Fatal("v7 groups would pass the v6 strict decoder")
	}
	// the current code refuses the same thing: a v6 file with groups is broken
	dir2 := stateDirFor(t)
	writeRegFile(t, dir2, forced, 0o600)
	if _, err := OpenRegistry(dir2, LegacySource{}, regOpts()); !errors.Is(err, ErrRegistryBroken) {
		t.Fatalf("a v6 file with groups was accepted: %v", err)
	}
}

func TestRegistryV7GroupRules(t *testing.T) {
	const provs = `[{"id":"gl","kind":"gitlab","base_url":"http://h","ssh_url":"ssh://git@h","token_ref":"t"},` +
		`{"id":"gh","kind":"github","base_url":"https://api.github.com","ssh_url":"ssh://git@github.com","token_ref":"g"}]`
	file := func(groups string) string {
		return `{"version":7,"providers":` + provs + `,"projects":[],"auto_merge_global":{"enabled":false,"max_per_day":5},"orphans":[]` + groups + `}`
	}
	rec := func(p, path, id, at string) string {
		return `{"provider":` + p + `,"path":` + path + `,"id":` + id + `,"created_at":` + at + `}`
	}
	g := func(rs ...string) string { return `,"groups":[` + strings.Join(rs, ",") + `]` }
	good := rec(`"gl"`, `"team"`, `7`, `"2026-11-18T01:02:03Z"`)
	ok := map[string]string{
		"absent":    file(``),
		"empty":     file(`,"groups":[]`),
		"one":       file(g(good)),
		"nested":    file(g(good, rec(`"gl"`, `"team/sub"`, `9`, `"2026-11-18T01:02:04Z"`))),
		"four deep": file(g(rec(`"gl"`, `"a1/b2/c3/d4"`, `999999999999999`, `"2026-11-18T01:02:03Z"`))),
	}
	for name, content := range ok {
		dir := stateDirFor(t)
		writeRegFile(t, dir, content, 0o600)
		st, err := OpenRegistry(dir, LegacySource{}, regOpts())
		if err != nil || st.Err() != nil {
			t.Errorf("%s refused: %v", name, err)
		}
	}
	var many []string
	for i := 1; i <= 201; i++ {
		many = append(many, rec(`"gl"`, fmt.Sprintf(`"g%d"`, i+10), fmt.Sprint(i), `"2026-11-18T01:02:03Z"`))
	}
	bad := map[string]string{
		"duplicate id":      file(g(good, rec(`"gl"`, `"other"`, `7`, `"2026-11-18T01:02:03Z"`))),
		"duplicate path":    file(g(good, rec(`"gl"`, `"team"`, `8`, `"2026-11-18T01:02:03Z"`))),
		"id zero":           file(g(rec(`"gl"`, `"team"`, `0`, `"2026-11-18T01:02:03Z"`))),
		"id negative":       file(g(rec(`"gl"`, `"team"`, `-3`, `"2026-11-18T01:02:03Z"`))),
		"id string":         file(g(rec(`"gl"`, `"team"`, `"7"`, `"2026-11-18T01:02:03Z"`))),
		"unknown provider":  file(g(rec(`"nope"`, `"team"`, `7`, `"2026-11-18T01:02:03Z"`))),
		"github provider":   file(g(rec(`"gh"`, `"team"`, `7`, `"2026-11-18T01:02:03Z"`))),
		"bad path":          file(g(rec(`"gl"`, `"Team"`, `7`, `"2026-11-18T01:02:03Z"`))),
		"five segments":     file(g(rec(`"gl"`, `"a1/b2/c3/d4/e5"`, `7`, `"2026-11-18T01:02:03Z"`))),
		"path dotdot":       file(g(rec(`"gl"`, `"team/../x"`, `7`, `"2026-11-18T01:02:03Z"`))),
		"bad time":          file(g(rec(`"gl"`, `"team"`, `7`, `"2026-11-18 01:02:03"`))),
		"null time":         file(g(rec(`"gl"`, `"team"`, `7`, `null`))),
		"unknown key":       file(g(`{"provider":"gl","path":"team","id":7,"created_at":"2026-11-18T01:02:03Z","name":"x"}`)),
		"missing id":        file(g(`{"provider":"gl","path":"team","created_at":"2026-11-18T01:02:03Z"}`)),
		"groups null entry": file(`,"groups":[null]`),
		"201 records":       file(g(many...)),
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
	// 200 records are fine
	dir := stateDirFor(t)
	writeRegFile(t, dir, file(g(many[:200]...)), 0o600)
	if _, err := OpenRegistry(dir, LegacySource{}, regOpts()); err != nil {
		t.Fatalf("200 records refused: %v", err)
	}
	// Update validates too: nothing changes on a bad record
	st := mustOpen(t, stateDirFor(t), LegacySource{})
	if err := st.Update(func(r *Registry) error { r.Groups = []CreatedGroup{groupRec("gl", "team", 7)}; return nil }); err == nil {
		t.Fatal("a record of an unknown provider was written")
	}
	if len(st.Snapshot().Groups) != 0 {
		t.Fatal("memory changed by a refused update")
	}
}

// A provider that group records name is in use: it can be neither deleted nor
// moved (its kind or addresses), exactly like a provider projects use. The
// record would otherwise name a missing or non-GitLab provider.
func TestGroupRecordKeepsProviderInUse(t *testing.T) {
	c := newC3(t)
	if err := c.s.Registry.Update(func(r *Registry) error {
		r.Groups = append(r.Groups, groupRec("gl", "team", 7))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	c.wantCode("delete_provider", c.deleteProviderArgs("gl"), "provider_in_use")
	c.wantCode("set_provider", c.setProviderArgs("gl", "http://10.9.9.9:8080"), "provider_in_use")
	if len(c.s.Registry.Snapshot().Groups) != 1 {
		t.Fatal("record lost")
	}
}
