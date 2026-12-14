package api

import (
	"bufio"
	"bytes"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"aigate/internal/gate"
	"aigate/internal/orch/policy"
)

// docs/61 S-D1/S-D3: GET /api/v1/settings/server.

const settingsPolicyYAML = `version: 1
default_level: L0
classes:
  toy: {level: L1}
  docs: {level: L2}
  버그수정: {level: L1}
  snake_case: {level: L3}
  9lives: {level: L1}
allowlist: [push_branch, draft_pr, notify, ai_review, pr_commands]
limits: {agent_timeout: 10m, max_concurrent: 1, max_commits: 50, max_fetch_bytes: 20971520}
repo_roots: [/srv/repos-HOSTILE-PATH, /srv/other]
ai_review_reviewers: [openai, codex]
`

// fakeSettingsBroker answers settings_view with a script; reply "" = unknown_op,
// "DROP" = close the connection.
type fakeSettingsBroker struct {
	mu    sync.Mutex
	reply string
	calls []string
	args  []string
}

func startSettingsBroker(t *testing.T, reply string) (*fakeSettingsBroker, string) {
	t.Helper()
	fb := &fakeSettingsBroker{reply: reply}
	sock := filepath.Join(shortDir(t), "s.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				line, err := bufio.NewReader(c).ReadBytes('\n')
				if err != nil {
					return
				}
				var req struct {
					Op   string          `json:"op"`
					Args json.RawMessage `json:"args"`
				}
				json.Unmarshal(line, &req)
				fb.mu.Lock()
				fb.calls = append(fb.calls, req.Op)
				fb.args = append(fb.args, string(req.Args))
				r := fb.reply
				fb.mu.Unlock()
				switch {
				case req.Op != "settings_view" || r == "":
					c.Write([]byte(`{"ok":false,"code":"unknown_op"}` + "\n"))
				case r == "DROP":
				default:
					c.Write([]byte(`{"ok":true,"result":` + r + "}\n"))
				}
			}()
		}
	}()
	return fb, sock
}

const goodBrokerReply = `{"pr_commands":{"review_authors":3,"revise_authors":2,"member_review_min":30,"member_revise_min":0,"list_per_hour":20},"web_url_pins":1,"build":"0123456789ab+dirty"}`

func settingsEnv(t *testing.T, p policy.Policy, sock string) *env {
	t.Helper()
	return newEnv(t, noSteps{}, 1, func(c *Config) {
		c.BrokerSocket = sock
		c.BuildID = "2a98350fe9c6"
		if p.Version != 0 {
			c.SettingsPolicy = func() (policy.Policy, bool) { return p, true }
		}
	})
}

func parsedPolicy(t *testing.T) policy.Policy {
	t.Helper()
	p, err := policy.Parse([]byte(settingsPolicyYAML))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func getSettings(t *testing.T, e *env) (int, []byte) {
	t.Helper()
	c, _, b := e.sockDo(t, "GET", "/api/v1/settings/server", "", nil)
	return c, b
}

func TestSettingsServerShapeAndValues(t *testing.T) {
	p := parsedPolicy(t)
	fb, sock := startSettingsBroker(t, goodBrokerReply)
	e := settingsEnv(t, p, sock)
	code, b := getSettings(t, e)
	if code != 200 {
		t.Fatalf("%d %s", code, b)
	}
	t.Logf("settings/server response: %s", b)
	want := `{"policy":{"features":[{"id":"push_branch","enabled":true},{"id":"draft_pr","enabled":true},{"id":"ai_review","enabled":true},{"id":"pr_commands","enabled":true},{"id":"pr_revise","enabled":false},{"id":"base_repair","enabled":false},{"id":"auto_revise","enabled":false}],` +
		`"ai_reviewers":["codex","openai"],"limits":{"agent_timeout_seconds":600,"max_concurrent":1,"max_commits":50,"max_fetch_bytes":20971520},"default_level":"L0",` +
		`"classes":[{"name":"docs","level":"L2"},{"name":"toy","level":"L1"}],"classes_skipped":3,"repo_roots":2,"hash12":"` + p.Hash()[:12] + `"},` +
		`"commands":{"review_authors":3,"revise_authors":2,"member_review_min":30,"member_revise_min":0,"list_per_hour":20},"web_urls":{"pins":1},` +
		`"build":{"orchd":"2a98350fe9c6","gate":"` + gate.ToolVersion + `","broker":"0123456789ab+dirty"},"broker":"ok"}`
	var a, w any
	if json.Unmarshal(b, &a) != nil || json.Unmarshal([]byte(want), &w) != nil || !reflect.DeepEqual(a, w) {
		t.Fatalf("got  %s\nwant %s", b, want)
	}
	// Field names of the contract, pinned.
	var top map[string]json.RawMessage
	json.Unmarshal(b, &top)
	if len(top) != 5 {
		t.Fatalf("top-level keys: %s", b)
	}
	var pol map[string]json.RawMessage
	json.Unmarshal(top["policy"], &pol)
	if len(pol) != 8 {
		t.Fatalf("policy keys: %s", top["policy"])
	}
	if len(fb.calls) != 1 || fb.calls[0] != "settings_view" || fb.args[0] != "{}" {
		t.Fatalf("broker calls %v %v", fb.calls, fb.args)
	}
	for _, s := range []string{"HOSTILE-PATH", "/srv", "버그수정", "snake_case", "9lives"} {
		if strings.Contains(string(b), s) {
			t.Fatalf("response leaks %q: %s", s, b)
		}
	}
}

func TestSettingsServerSixFeaturesAlways(t *testing.T) {
	_, sock := startSettingsBroker(t, goodBrokerReply)
	// no policy file: still seven features, all off, empty hash
	e := settingsEnv(t, policy.Policy{}, sock)
	_, b := getSettings(t, e)
	var v SettingsServerView
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	ids := []string{}
	for _, f := range v.Policy.Features {
		ids = append(ids, f.ID)
		if f.Enabled {
			t.Fatalf("%s enabled without a policy", f.ID)
		}
	}
	if !reflect.DeepEqual(ids, []string{"push_branch", "draft_pr", "ai_review", "pr_commands", "pr_revise", "base_repair", "auto_revise"}) {
		t.Fatalf("%v", ids)
	}
	if v.Policy.Hash12 != "" || v.Policy.Classes == nil || v.Policy.AIReviewers == nil {
		t.Fatalf("%s", b)
	}
	if !strings.Contains(string(b), `"classes":[]`) {
		t.Fatalf("classes must be [] not null: %s", b)
	}
	// every real policy kind but "notify", "plan" and "plan_chain" is one of the seven ("plan" has no settings
	// switch in P1: the plan screens show their own off-note, docs/72 ruling; "plan_chain" (docs/75) is turned on
	// by an operator's policy edit as the last rollout step, so it has no switch either)
	for _, k := range policy.KnownKinds {
		found := false
		for _, id := range settingsFeatureIDs {
			found = found || id == k
		}
		if !found && k != "notify" && k != "plan" && k != "plan_chain" {
			t.Fatalf("known kind %q is neither shown nor an excluded kind (notify, plan, plan_chain)", k)
		}
	}
}

func TestSettingsServerClassNameRules(t *testing.T) {
	long := "a" + strings.Repeat("b", 40) // 41 chars
	p := policy.Policy{Version: 1, DefaultLevel: policy.L2, Classes: map[string]policy.Level{
		"ok-1": policy.L1, "a": policy.L0, strings.Repeat("c", 40): policy.L3,
		"<script>alert(1)</script>": policy.L1, "A": policy.L1, "1a": policy.L1, "-a": policy.L1, "a_b": policy.L1,
		"a/b": policy.L1, "../etc": policy.L1, "a\nb": policy.L1, "버그": policy.L1, long: policy.L1, "": policy.L1,
		"badlevel": policy.Level(9),
	}}
	got := settingsPolicyOf(p)
	names := []string{}
	for _, c := range got.Classes {
		names = append(names, c.Name+":"+c.Level)
	}
	want := []string{"a:L0", strings.Repeat("c", 40) + ":L3", "ok-1:L1"} // sorted by name
	if !reflect.DeepEqual(names, want) {
		t.Fatalf("classes %v want %v", names, want)
	}
	if got.ClassesSkipped != 12 || got.DefaultLevel != "L2" {
		t.Fatalf("skipped %d default %s", got.ClassesSkipped, got.DefaultLevel)
	}
	if b, _ := json.Marshal(got); strings.Contains(string(b), "script") || strings.Contains(string(b), "..") {
		t.Fatalf("%s", b)
	}
}

func TestSettingsServerHostileFreeTextNeverAppears(t *testing.T) {
	const canary = "CANARY-HOSTILE-7f3a"
	p := policy.Policy{Version: 1,
		Allowlist:         []string{"push_branch", canary + "-kind", "draft_pr"},
		AIReviewReviewers: []string{"openai", canary, "claude"},
		RepoRoots:         []string{"/srv/" + canary},
		Classes:           map[string]policy.Level{canary: policy.L1, "ok": policy.L1}}
	// the broker answer is well-formed except that it carries free text in a
	// field the contract does not have: it must not be passed through.
	hostile := `{"pr_commands":null,"web_url_pins":0,"build":"unknown","note":"` + canary + `"}`
	_, sock := startSettingsBroker(t, hostile)
	e := settingsEnv(t, p, sock)
	code, b := getSettings(t, e)
	if code != 200 || strings.Contains(string(b), canary) || strings.Contains(string(b), "note") {
		t.Fatalf("%d %s", code, b)
	}
	var v SettingsServerView
	json.Unmarshal(b, &v)
	if !reflect.DeepEqual(v.Policy.AIReviewers, []string{"openai", "claude"}) {
		t.Fatalf("reviewers %v", v.Policy.AIReviewers)
	}
	if v.Broker != "unavailable" {
		t.Fatalf("a broker answer with an unknown field must be unavailable: %s", b)
	}
	// a valid answer carrying hostile text in the build is refused too
	fb, sock2 := startSettingsBroker(t, `{"pr_commands":null,"web_url_pins":0,"build":"`+canary+`"}`)
	_ = fb
	e2 := settingsEnv(t, p, sock2)
	if _, b := getSettings(t, e2); strings.Contains(string(b), canary) || !strings.Contains(string(b), `"broker":"unavailable"`) {
		t.Fatalf("%s", b)
	}
}

func TestSettingsServerBrokerUnavailableKeepsRest(t *testing.T) {
	p := parsedPolicy(t)
	unavailable := func(t *testing.T, name, sock string) {
		t.Helper()
		e := settingsEnv(t, p, sock)
		code, b := getSettings(t, e)
		if code != 200 {
			t.Fatalf("%s: status %d %s", name, code, b)
		}
		var v SettingsServerView
		if err := json.Unmarshal(b, &v); err != nil {
			t.Fatal(err)
		}
		if v.Commands != nil || v.WebURLs != nil || v.Build.Broker != "" || v.Broker != "unavailable" {
			t.Fatalf("%s: %s", name, b)
		}
		if !strings.Contains(string(b), `"commands":null`) || !strings.Contains(string(b), `"web_urls":null`) || !strings.Contains(string(b), `"broker":""`) {
			t.Fatalf("%s: nulls/empty must be explicit: %s", name, b)
		}
		if v.Policy.Hash12 != p.Hash()[:12] || len(v.Policy.Features) != 7 || v.Build.Orchd != "2a98350fe9c6" || v.Build.Gate != gate.ToolVersion {
			t.Fatalf("%s: rest of the answer damaged: %s", name, b)
		}
	}
	_, old := startSettingsBroker(t, "") // old broker: unknown_op
	unavailable(t, "unknown_op", old)
	_, drop := startSettingsBroker(t, "DROP")
	unavailable(t, "dropped connection", drop)
	unavailable(t, "no socket", filepath.Join(shortDir(t), "nobody.sock"))
	unavailable(t, "no broker configured", "")
	for name, reply := range map[string]string{
		"not an object":     `[]`,
		"missing key":       `{"pr_commands":null,"build":"unknown"}`,
		"negative count":    `{"pr_commands":null,"web_url_pins":-1,"build":"unknown"}`,
		"huge count":        `{"pr_commands":null,"web_url_pins":100001,"build":"unknown"}`,
		"string count":      `{"pr_commands":null,"web_url_pins":"1","build":"unknown"}`,
		"bad build":         `{"pr_commands":null,"web_url_pins":0,"build":"ABCDEF012345"}`,
		"empty build":       `{"pr_commands":null,"web_url_pins":0,"build":""}`,
		"level too high":    `{"pr_commands":{"review_authors":1,"revise_authors":1,"member_review_min":61,"member_revise_min":0,"list_per_hour":1},"web_url_pins":0,"build":"unknown"}`,
		"authors too many":  `{"pr_commands":{"review_authors":100001,"revise_authors":1,"member_review_min":0,"member_revise_min":0,"list_per_hour":1},"web_url_pins":0,"build":"unknown"}`,
		"names instead":     `{"pr_commands":{"review_authors":["alice"],"revise_authors":1,"member_review_min":0,"member_revise_min":0,"list_per_hour":1},"web_url_pins":0,"build":"unknown"}`,
		"extra pr key":      `{"pr_commands":{"review_authors":1,"revise_authors":1,"member_review_min":0,"member_revise_min":0,"list_per_hour":1,"authors":3},"web_url_pins":0,"build":"unknown"}`,
		"missing pr key":    `{"pr_commands":{"review_authors":1},"web_url_pins":0,"build":"unknown"}`,
		"negative per hour": `{"pr_commands":{"review_authors":1,"revise_authors":1,"member_review_min":0,"member_revise_min":0,"list_per_hour":-1},"web_url_pins":0,"build":"unknown"}`,
	} {
		_, sock := startSettingsBroker(t, reply)
		unavailable(t, name, sock)
	}
}

func TestSettingsServerBrokerNullPRCommands(t *testing.T) {
	_, sock := startSettingsBroker(t, `{"pr_commands":null,"web_url_pins":0,"build":"unknown"}`)
	e := settingsEnv(t, parsedPolicy(t), sock)
	_, b := getSettings(t, e)
	var v SettingsServerView
	json.Unmarshal(b, &v)
	// the broker answered, but has no pr_commands section: commands null, broker ok
	if v.Broker != "ok" || v.Commands != nil || v.WebURLs == nil || v.WebURLs.Pins != 0 || v.Build.Broker != "unknown" {
		t.Fatalf("%s", b)
	}
	if !strings.Contains(string(b), `"commands":null`) {
		t.Fatalf("%s", b)
	}
}

func TestSettingsServerSessionRequiredAndGetOnly(t *testing.T) {
	_, sock := startSettingsBroker(t, goodBrokerReply)
	e := settingsEnv(t, parsedPolicy(t), sock)
	srv := e.httpServer(t)
	if c, _, b := httpDo(t, srv, "GET", "/api/v1/settings/server", "", nil); c != 401 || strings.Contains(string(b), "hash12") {
		t.Fatalf("anonymous: %d %s", c, b)
	}
	if c, _, _ := httpDo(t, srv, "GET", "/api/v1/settings/server", "", hdr{"Cookie": cookie("sess-nope")}); c != 401 {
		t.Fatalf("bad session: %d", c)
	}
	tok, csrf := e.newSession(t, "alice")
	// a session reads without a CSRF header
	c, _, b := httpDo(t, srv, "GET", "/api/v1/settings/server", "", hdr{"Cookie": cookie(tok)})
	if c != 200 || !strings.Contains(string(b), `"broker":"ok"`) {
		t.Fatalf("session read: %d %s", c, b)
	}
	// a token principal reads too
	if c, _, _ := httpDo(t, srv, "GET", "/api/v1/settings/server", "", hdr{"Authorization": "Bearer " + e.newToken(t, "mac")}); c != 200 {
		t.Fatalf("token read: %d", c)
	}
	for _, m := range []string{"POST", "PUT", "PATCH", "DELETE"} {
		c, _, b := httpDo(t, srv, m, "/api/v1/settings/server", "{}", hdr{"Cookie": cookie(tok), CSRFHeader: csrf})
		if c != 405 || v1Code(b) != "method_not_allowed" {
			t.Fatalf("%s: %d %s", m, c, b)
		}
	}
}

func TestSettingsServerReadOnly(t *testing.T) {
	p := parsedPolicy(t)
	fb, sock := startSettingsBroker(t, goodBrokerReply)
	e := settingsEnv(t, p, sock)
	before := p.Hash()
	for i := 0; i < 3; i++ {
		getSettings(t, e)
	}
	for _, op := range fb.calls {
		if op != "settings_view" {
			t.Fatalf("unexpected broker op %q", op)
		}
	}
	if p.Hash() != before {
		t.Fatal("policy hash changed")
	}
	if _, err := os.Stat(filepath.Join(e.root, "..", "approvals")); err == nil {
		t.Log("approvals dir exists (unrelated)")
	}
}

func TestSettingsServerBuildIDFormatting(t *testing.T) {
	_, sock := startSettingsBroker(t, goodBrokerReply)
	for in, want := range map[string]string{"2a98350fe9c6": "2a98350fe9c6", "2a98350fe9c6+dirty": "2a98350fe9c6+dirty",
		"unstamped": "unknown", "": "unknown", "<b>x</b>": "unknown", "2A98350FE9C6": "unknown"} {
		e := newEnv(t, noSteps{}, 1, func(c *Config) { c.BrokerSocket = sock; c.BuildID = in })
		_, b := getSettings(t, e)
		var v SettingsServerView
		json.Unmarshal(b, &v)
		if v.Build.Orchd != want {
			t.Errorf("BuildID %q -> %q want %q", in, v.Build.Orchd, want)
		}
	}
}

var _ = bytes.Equal
var _ = time.Second
