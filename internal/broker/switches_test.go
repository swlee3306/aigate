package broker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// docs/42: project switches. Registry v6 (pr, review_openai, review_claude,
// review_codex on a project row; absent = on), set_flag on the four names
// (signed), disable_flag (unsigned, only to false), and the switched_off gates
// of create_mr, review_mr and post_review.

// ---------- registry v6 ----------

func TestRegistryV5MigratesToV6Atomically(t *testing.T) {
	v5 := v5Of(v4Rich)
	dir := stateDirFor(t)
	p := writeRegFile(t, dir, v5, 0o600)
	st := mustOpen(t, dir, LegacySource{ContextRepos: []string{"/srv/ignored"}})
	if got := string(readFile(t, p)); got != curOf(v5) {
		t.Fatalf("file differs from the expected v6:\n%s\n%s", got, curOf(v5))
	}
	if strings.Contains(string(readFile(t, p)), `"pr"`) || strings.Contains(string(readFile(t, p)), `"review_`) {
		t.Fatal("the migration invented a switch")
	}
	for _, pr := range st.Snapshot().Projects {
		if pr.PR != nil || pr.ReviewOpenAI != nil || pr.ReviewClaude != nil || pr.ReviewCodex != nil {
			t.Fatalf("%s: a switch appeared", pr.ID)
		}
		if pr.Remote != nil && pr.ID == "made" && pr.Remote.ID == nil {
			t.Fatal("remote id lost")
		}
	}
	bak := p + ".v5.bak"
	if got, err := os.ReadFile(bak); err != nil || string(got) != v5 {
		t.Fatalf("backup missing or different: %v", err)
	}
	if fi, _ := os.Stat(bak); fi.Mode().Perm() != 0o600 {
		t.Fatalf("backup mode %v", fi.Mode())
	}
	if left := tempLeftovers(t, dir); len(left) != 0 {
		t.Fatalf("temp files left: %v", left)
	}
	// idempotent: a second open neither rewrites nor touches the backup
	before := readFile(t, p)
	st2 := mustOpen(t, dir, LegacySource{})
	if !bytes.Equal(before, readFile(t, p)) {
		t.Fatal("second open rewrote the file")
	}
	if err := st2.Update(func(r *Registry) error { r.AutoMergeGlobal.MaxPerDay = 12; return nil }); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(bak); string(got) != v5 {
		t.Fatal("backup changed by a later write")
	}
	// an existing backup is never overwritten
	dir2 := stateDirFor(t)
	p2 := writeRegFile(t, dir2, v5, 0o600)
	if err := os.WriteFile(p2+".v5.bak", []byte("keep me"), 0o600); err != nil {
		t.Fatal(err)
	}
	mustOpen(t, dir2, LegacySource{})
	if got, _ := os.ReadFile(p2 + ".v5.bak"); string(got) != "keep me" {
		t.Fatal("existing backup overwritten")
	}
	if string(readFile(t, p2)) != curOf(v5) {
		t.Fatal("not migrated next to an existing backup")
	}
	// a failed rewrite leaves the v5 file untouched (backup already on disk); a retry migrates
	dir3 := stateDirFor(t)
	p3 := writeRegFile(t, dir3, v5, 0o600)
	o := regOpts()
	o.failAt = func(string) error { return errors.New("boom") }
	if _, err := OpenRegistry(dir3, LegacySource{}, o); err == nil {
		t.Fatal("a failed rewrite was not a start failure")
	}
	if string(readFile(t, p3)) != v5 {
		t.Fatal("v5 file changed by a failed migration")
	}
	if got, _ := os.ReadFile(p3 + ".v5.bak"); string(got) != v5 {
		t.Fatal("backup not written before the rewrite")
	}
	if st := mustOpen(t, dir3, LegacySource{}); st.Snapshot().Version != 10 || string(readFile(t, p3)) != curOf(v5) {
		t.Fatal("retry did not migrate")
	}
}

// A W3h broker (registry version 5) must refuse a v6 file that carries a
// switch: rolling the binary back needs the docs/10 v6 -> v5 edit (strip the
// switches, version 5) or registry.json.v5.bak. A v6 file with no switch and
// the version edited back to 5 is a valid v5 file (that is the edit).
func TestOldBrokerRefusesV6(t *testing.T) {
	if registryVersion != 10 || registryVersionV6 != 6 || registryVersionV5 != 5 {
		t.Fatalf("version constants moved: %d %d %d", registryVersion, registryVersionV6, registryVersionV5)
	}
	if emptyRegistry().Version != 10 {
		t.Fatal("fresh registry is not v8")
	}
	oldAccepts := func(b []byte) bool {
		dec := json.NewDecoder(bytes.NewReader(b))
		dec.DisallowUnknownFields()
		var r registryV5 // the W3h shape, exactly
		return dec.Decode(&r) == nil && r.Version == 5
	}
	if !oldAccepts([]byte(v5Of(v4Rich))) {
		t.Fatal("replica of the W3h loader rejects a v5 file (the check below would mean nothing)")
	}
	dir := stateDirFor(t)
	st := mustOpen(t, dir, LegacySource{ContextRepos: []string{"/srv/a"}})
	path := filepath.Join(dir, RegistryFileName)
	if oldAccepts(readFile(t, path)) {
		t.Fatal("a v6 file would be accepted by W3h code")
	}
	if err := st.Update(func(r *Registry) error {
		off := false
		r.Projects[0].PR = &off
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// (docs/52: the live file is v8; with no group record it is the v6 file with another version)
	forced := strings.Replace(string(readFile(t, path)), `"version":10`, `"version":5`, 1)
	if !strings.Contains(forced, `"pr":false`) || oldAccepts([]byte(forced)) {
		t.Fatalf("a v6 switch would pass the W3h strict decoder: %s", forced)
	}
	// the rollback edit: strip the switch, version 5
	stripped := strings.Replace(forced, `,"pr":false`, ``, 1)
	if !oldAccepts([]byte(stripped)) {
		t.Fatalf("the documented rollback edit does not give a W3h registry: %s", stripped)
	}
}

func TestRegistryV6SwitchRules(t *testing.T) {
	const tail = `"auto_merge_global":{"enabled":false,"max_per_day":5},"orphans":[]}`
	provs := `[{"id":"gl","kind":"gitlab","base_url":"http://h","ssh_url":"ssh://git@h","token_ref":"t"}]`
	row := func(extra string) string {
		return `{"id":"a","path":"/x/a","kind":"registered","ai_context":false,"provider":"gl","remote":{"path":"team/a","id":5},"auto_merge":{"enabled":false},"origin":"linked"` + extra + `}`
	}
	file := func(r string) string { return `{"version":6,"providers":` + provs + `,"projects":[` + r + `],` + tail }
	ok := map[string]string{
		"no switch":   file(row(``)),
		"pr off":      file(row(`,"pr":false`)),
		"all four":    file(row(`,"pr":true,"review_openai":false,"review_claude":true,"review_codex":false`)),
		"legacy row":  file(`{"id":"a","path":"/x/a","kind":"registered","ai_context":false,"provider":null,"remote":null,"auto_merge":{"enabled":false},"origin":"unknown","pr":false}`),
		"no projects": `{"version":6,"providers":[],"projects":[],` + tail,
	}
	for name, content := range ok {
		dir := stateDirFor(t)
		p := writeRegFile(t, dir, content, 0o600)
		st, err := OpenRegistry(dir, LegacySource{}, regOpts())
		if err != nil || st.Err() != nil {
			t.Errorf("%s refused: %v", name, err)
			continue
		}
		// docs/52: a valid v6 file is migrated to v7, rows unchanged
		if string(readFile(t, p)) != curOf(content)+"\n" {
			t.Errorf("%s: a valid v6 file was not migrated unchanged", name)
		}
	}
	bad := map[string]string{
		"pr null":            file(row(`,"pr":null`)),
		"review null":        file(row(`,"review_codex":null`)),
		"pr string":          file(row(`,"pr":"false"`)),
		"pr number":          file(row(`,"pr":0`)),
		"pr object":          file(row(`,"pr":{}`)),
		"pr upper case":      file(row(`,"PR":false`)),
		"review mixed case":  file(row(`,"Review_OpenAI":false`)),
		"pr twice":           file(row(`,"pr":true,"pr":false`)),
		"unknown switch":     file(row(`,"review_gemini":false`)),
		"auto merge on":      strings.Replace(file(row(``)), `"auto_merge":{"enabled":false}`, `"auto_merge":{"enabled":true}`, 1),
		"version 11":         strings.Replace(file(row(``)), `"version":6`, `"version":11`, 1),
		"switch on the root": strings.Replace(file(row(``)), `"version":6,`, `"version":6,"pr":false,`, 1),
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
	// writes: an absent switch is not written at all; a set one is written as a bool
	st := mustOpen(t, stateDirFor(t), LegacySource{})
	if err := st.Update(func(r *Registry) error {
		r.Projects = []Project{{ID: "a", Path: "/srv/a", Kind: "k", Origin: OriginUnknown}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if b := string(mustMarshalRegistry(st.Snapshot())); strings.Contains(b, `"pr"`) || strings.Contains(b, "review_") {
		t.Fatalf("an absent switch is written: %s", b)
	}
	off := false
	if err := st.Update(func(r *Registry) error { r.Projects[0].ReviewClaude = &off; return nil }); err != nil {
		t.Fatal(err)
	}
	if b := string(mustMarshalRegistry(st.Snapshot())); !strings.Contains(b, `"origin":"unknown","review_claude":false}`) {
		t.Fatalf("wire shape: %s", b)
	}
	// a Snapshot is a deep copy
	snap := st.Snapshot()
	*snap.Projects[0].ReviewClaude = true
	if v := st.Snapshot().Projects[0].ReviewClaude; v == nil || *v {
		t.Fatal("snapshot shares a switch with the store")
	}
}

func TestSwitchOnReadsAbsentAsOn(t *testing.T) {
	on, off := true, false
	if !switchOn(nil) || !switchOn(&on) || switchOn(&off) {
		t.Fatal("switchOn")
	}
	row := Project{ReviewCodex: &off}
	if reviewSwitchOff(row, "openai") || reviewSwitchOff(row, "claude") || !reviewSwitchOff(row, "codex") {
		t.Fatal("reviewSwitchOff")
	}
	if !reviewSwitchOff(Project{}, "gemini") || !reviewSwitchOff(Project{}, "") {
		t.Fatal("an unknown reviewer must read as off")
	}
	if switchField(&row, "ai_context") != nil || switchField(&row, "auto_merge") != nil {
		t.Fatal("switchField knows only the four switches")
	}
}

// ---------- set_flag (signed) and disable_flag (unsigned) ----------

func usedReqFile(w *wenv) []byte {
	b, _ := os.ReadFile(filepath.Join(w.e.Dir, "state", UsedRequestsFileName))
	return b
}

func TestSetFlagSwitchesNeedASignature(t *testing.T) {
	w := newWEnv(t)
	for _, f := range []string{"pr", "review_openai", "review_claude", "review_codex"} {
		// unsigned: refused, nothing changes, the request id is not spent
		before, used := w.regFile(), usedReqFile(w)
		a := w.signedArgs(w.alice, "set_flag", "repo-a", flagFields(f, false))
		unsigned := map[string]any{}
		for k, v := range a {
			unsigned[k] = v
		}
		delete(unsigned, "signature")
		w.wantCode("set_flag", unsigned, "not_signed")
		if !bytes.Equal(before, w.regFile()) || !bytes.Equal(used, usedReqFile(w)) {
			t.Fatalf("%s: unsigned set_flag changed state", f)
		}
		// the same request, signed, works (the id was not spent) and writes false
		if _, e := w.do("set_flag", a); e != nil {
			t.Fatalf("%s off: %v", f, e)
		}
		pr, _ := w.find("repo-a")
		if v := *switchField(&pr, f); v == nil || *v {
			t.Fatalf("%s: not off: %+v", f, pr)
		}
		// replay: request_reused (the id is spent now)
		w.wantCode("set_flag", a, "request_reused")
		// signed on
		if _, e := w.do("set_flag", w.signedArgs(w.alice, "set_flag", "repo-a", flagFields(f, true))); e != nil {
			t.Fatalf("%s on: %v", f, e)
		}
		pr, _ = w.find("repo-a")
		if v := *switchField(&pr, f); v == nil || !*v {
			t.Fatalf("%s: not on", f)
		}
		if pr.AIContext != true {
			t.Fatalf("%s: ai_context moved", f)
		}
	}
	// a signature over another flag does not cover this one
	a := w.signedArgs(w.alice, "set_flag", "repo-a", flagFields("review_codex", true))
	a["flag"] = "pr"
	w.wantCode("set_flag", a, "change_mismatch")
}

func TestDisableFlagOnlyTurnsOff(t *testing.T) {
	w := newWEnv(t)
	used := usedReqFile(w)
	for _, f := range []string{"pr", "review_openai", "review_claude", "review_codex"} {
		res, e := w.do("disable_flag", map[string]any{"id": "repo-a", "flag": f})
		if e != nil {
			t.Fatalf("%s: %v", f, e)
		}
		p, ok := res.(Project)
		if !ok || p.ID != "repo-a" {
			t.Fatalf("%s: reply %#v", f, res)
		}
		got, _ := w.find("repo-a")
		if v := *switchField(&got, f); v == nil || *v {
			t.Fatalf("%s: not off", f)
		}
		// twice is fine and stays off
		if _, e := w.do("disable_flag", map[string]any{"id": "repo-a", "flag": f}); e != nil {
			t.Fatalf("%s again: %v", f, e)
		}
		if got, _ := w.find("repo-a"); *switchField(&got, f) == nil || **switchField(&got, f) {
			t.Fatalf("%s: turned on by a second disable", f)
		}
	}
	if !bytes.Equal(used, usedReqFile(w)) {
		t.Fatal("disable_flag spent a request id")
	}
	if got, _ := w.find("repo-a"); !got.AIContext {
		t.Fatal("ai_context moved")
	}
	// strict args: no value, no signature fields, only the four names
	before := w.regFile()
	for name, args := range map[string]map[string]any{
		"value true":       {"id": "repo-a", "flag": "pr", "value": true},
		"value false":      {"id": "repo-a", "flag": "pr", "value": false},
		"signature":        {"id": "repo-a", "flag": "pr", "signature": nil},
		"ai_context":       {"id": "repo-a", "flag": "ai_context"},
		"auto_merge":       {"id": "repo-a", "flag": "auto_merge"},
		"upper":            {"id": "repo-a", "flag": "PR"},
		"empty flag":       {"id": "repo-a", "flag": ""},
		"no flag":          {"id": "repo-a"},
		"no id":            {"flag": "pr"},
		"bad id":           {"id": "Repo-A", "flag": "pr"},
		"flag not string":  {"id": "repo-a", "flag": true},
		"case-folded keys": {"ID": "repo-a", "flag": "pr"},
	} {
		w.wantCode("disable_flag", args, "bad_request")
		if !bytes.Equal(before, w.regFile()) {
			t.Fatalf("%s: registry changed", name)
		}
	}
	w.wantCode("disable_flag", map[string]any{"id": "nope", "flag": "pr"}, "project_unknown")
	if !bytes.Equal(before, w.regFile()) {
		t.Fatal("unknown project changed the registry")
	}
	// over the socket too (the op is registered, the reply is the row)
	r, raw := call(t, w.sock, `{"v":1,"op":"disable_flag","args":{"id":"repo-a","flag":"review_codex"}}`)
	if !r.OK || !strings.Contains(string(raw), `"review_codex":false`) {
		t.Fatalf("socket: %s", raw)
	}
	if d := defaultOpTimeouts["disable_flag"]; d <= 0 {
		t.Fatal("no timeout for disable_flag")
	}
}

func TestDisableFlagRegistryBroken(t *testing.T) {
	w := newWEnv(t)
	if err := os.WriteFile(filepath.Join(w.e.Dir, "state", RegistryFileName), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := w.restart(nil)
	raw, _ := json.Marshal(map[string]any{"id": "repo-a", "flag": "pr"})
	if _, oe := s.Handlers["disable_flag"](context.Background(), raw); codeOf(oe) != "registry_unavailable" {
		t.Fatalf("code %q", codeOf(oe))
	}
}

func TestSwitchedOffHasItsOwnFixedSentence(t *testing.T) {
	m, ok := fixedMessages["switched_off"]
	if !ok || strings.TrimSpace(m) == "" {
		t.Fatal("switched_off is not registered")
	}
	for c, o := range fixedMessages {
		if c != "switched_off" && o == m {
			t.Fatalf("switched_off shares its sentence with %s", c)
		}
	}
}

// ---------- the gates ----------

func (m *mrpEnv) disable(id, flag string) {
	m.t.Helper()
	if _, oe := m.do("disable_flag", map[string]any{"id": id, "flag": flag}); oe != nil {
		m.t.Fatalf("disable_flag %s %s: %s", id, flag, oe.Code)
	}
}

func TestCreateMRSwitchedOffCallsNoProvider(t *testing.T) {
	for _, gh := range []bool{true, false} {
		m := newMRP(t, true)
		id := "glproj"
		if gh {
			m.ghRow("webapp-local")
			id = "webapp-local"
		} else {
			m.glRow(id)
		}
		m.disable(id, "pr")
		left := m.s.State.CreateMR.Remaining()
		m.wantMRCode(m.mrArgs(id), "switched_off")
		m.noProviderHits("pr switched off")
		if m.s.State.CreateMR.Remaining() != left {
			t.Fatal("a switched-off create_mr spent the hourly limit")
		}
		// the other switches do not matter to create_mr
		m.disable(id, "review_openai")
		m.wantMRCode(m.mrArgs(id), "switched_off")
	}
	// absent = on: a row without the field creates as before
	m := newMRP(t, true)
	m.ghRow("webapp-local")
	if out := m.mustMR(m.mrArgs("webapp-local")); out["created"] != true {
		t.Fatalf("absent switch: %v", out)
	}
	// legacy rows are not affected: a provider-less row with pr false keeps the legacy path
	g := newMRP(t, false)
	g.row("plain", "", &RemoteLink{Path: "grp/x"})
	g.disable("plain", "pr")
	out, oe := g.mr(g.mrArgs("plain"))
	if oe != nil || out["created"] != true {
		t.Fatalf("legacy row: %v %v", out, codeOf(oe))
	}
}

func TestReviewSwitchedOffCallsNoModelOrProvider(t *testing.T) {
	e := newRev(t, nil)
	e.disable("webapp-local", "review_openai")
	ghBefore := e.gh.hits()
	e.wantReview(e.args("webapp-local", 41), "switched_off")
	if e.aiHits() != 0 || e.posts() != 0 || e.gh.hits() != ghBefore {
		t.Fatalf("model %d posts %d provider %d", e.aiHits(), e.posts(), e.gh.hits()-ghBefore)
	}
	// the other project is not affected
	if _, oe := e.review(e.args("glproj", 7)); oe != nil {
		t.Fatalf("glproj: %s", oe.Code)
	}
	// post_review: claude off, codex on
	e.disable("webapp-local", "review_claude")
	ghBefore = e.gh.hits()
	e.wantPost(e.postArgs("webapp-local", 41, "claude", revOpinion), "switched_off")
	if e.gh.hits() != ghBefore {
		t.Fatal("a switched-off post_review reached the provider")
	}
	e.wantPost(e.postArgs("webapp-local", 41, "codex", revOpinion), "")
	e.disable("webapp-local", "review_codex")
	e.wantPost(e.postArgs("glproj", 7, "codex", revOpinion), "")
	e.wantPost(e.postArgs("webapp-local", 41, "codex", revOpinion), "switched_off")
}
