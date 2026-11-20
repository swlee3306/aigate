package broker

import (
	"bytes"
	"encoding/json"
	"net"
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"
)

// docs/61 S-D2: settings_view is a read-only op of counts and a build id.

func settingsView(t *testing.T, e *testEnv) (reply, []byte) {
	t.Helper()
	return call(t, e.Raw["socket"].(string), `{"v":1,"op":"settings_view","args":{}}`)
}

func keysOf(m map[string]json.RawMessage) []string {
	var k []string
	for x := range m {
		k = append(k, x)
	}
	sort.Strings(k)
	return k
}

func TestSettingsViewFieldSetAndNoNames(t *testing.T) {
	e := newTestEnv(t)
	e.Raw["pr_commands"] = map[string]any{
		"authors":                        []string{"alice-secret", "bob-secret", "carol-secret"},
		"revise_authors":                 []string{"dave-secret", "erin-secret"},
		"list_per_hour":                  12,
		"gitlab_member_review_min_level": 30,
		"gitlab_member_revise_min_level": 40,
	}
	e.Raw["gitlab_web_urls"] = map[string]string{"gl": "http://web-host-secret.example:8080"}
	e.write(t)
	e.newServer(t, nil)
	r, out := settingsView(t, e)
	if !r.OK {
		t.Fatalf("%s", out)
	}
	var res map[string]json.RawMessage
	if err := json.Unmarshal(r.Result, &res); err != nil {
		t.Fatal(err)
	}
	if got := keysOf(res); !reflect.DeepEqual(got, []string{"build", "pr_commands", "web_url_pins"}) {
		t.Fatalf("top-level keys %v", got)
	}
	var pr map[string]json.RawMessage
	if err := json.Unmarshal(res["pr_commands"], &pr); err != nil {
		t.Fatal(err)
	}
	if got := keysOf(pr); !reflect.DeepEqual(got, []string{"list_per_hour", "member_review_min", "member_revise_min", "review_authors", "revise_authors"}) {
		t.Fatalf("pr_commands keys %v", got)
	}
	want := `{"list_per_hour":12,"member_review_min":30,"member_revise_min":40,"review_authors":3,"revise_authors":2}`
	var a, b any
	json.Unmarshal(res["pr_commands"], &a)
	json.Unmarshal([]byte(want), &b)
	if !reflect.DeepEqual(a, b) {
		t.Fatalf("pr_commands %s", res["pr_commands"])
	}
	if string(res["web_url_pins"]) != "1" {
		t.Fatalf("web_url_pins %s", res["web_url_pins"])
	}
	var build string
	json.Unmarshal(res["build"], &build)
	if build == "" || (build != "unknown" && len(strings.TrimSuffix(build, "+dirty")) != 12) {
		t.Fatalf("build %q", build)
	}
	for _, s := range []string{"alice-secret", "bob-secret", "carol-secret", "dave-secret", "erin-secret", "web-host-secret",
		testOpenAIKey, testGitLabToken, "test-model", e.Dir, "authors\"", "key_file", "token"} {
		if bytes.Contains(out, []byte(s)) {
			t.Fatalf("reply carries %q: %s", s, out)
		}
	}
}

func TestSettingsViewNoPRCommandsIsNull(t *testing.T) {
	e := newTestEnv(t)
	e.newServer(t, nil)
	r, out := settingsView(t, e)
	if !r.OK {
		t.Fatalf("%s", out)
	}
	var res struct {
		PR   json.RawMessage `json:"pr_commands"`
		Pins int             `json:"web_url_pins"`
	}
	if err := json.Unmarshal(r.Result, &res); err != nil || string(res.PR) != "null" || res.Pins != 0 {
		t.Fatalf("%v %s", err, out)
	}
}

func TestSettingsViewRejectsArgsAndSameAccessAsProviders(t *testing.T) {
	e := newTestEnv(t)
	e.newServer(t, nil)
	sock := e.Raw["socket"].(string)
	for _, line := range []string{`{"v":1,"op":"settings_view","args":{"x":1}}`, `{"v":1,"op":"settings_view","args":"x"}`} {
		if r, _ := call(t, sock, line); r.OK || r.Code != "bad_request" {
			t.Fatalf("%s -> %+v", line, r)
		}
	}
	for _, line := range []string{`{"v":1,"op":"settings_view"}`, `{"v":1,"op":"settings_view","args":null}`} {
		if r, out := call(t, sock, line); !r.OK {
			t.Fatalf("%s -> %s", line, out)
		}
	}
	// A peer that providers refuses is refused here too, and no handler runs.
	e2 := newTestEnv(t)
	e2.newServer(t, func(s *Server) {
		s.PeerUID = func(net.Conn) (uint32, error) { return 4242, nil }
		s.AllowUID = func(uid uint32) bool { return uid == 1 }
	})
	for _, op := range []string{"providers", "settings_view"} {
		if r, _ := call(t, e2.Raw["socket"].(string), `{"v":1,"op":"`+op+`"}`); r.OK || r.Code != "forbidden" {
			t.Fatalf("%s: %+v", op, r)
		}
	}
}

func TestSettingsViewTimeoutEntryAndNoWrites(t *testing.T) {
	if defaultOpTimeouts["settings_view"] != 5*time.Second || defaultOpTimeouts["providers"] != 5*time.Second {
		t.Fatalf("timeouts %v %v", defaultOpTimeouts["settings_view"], defaultOpTimeouts["providers"])
	}
	e := newTestEnv(t)
	e.newServer(t, nil)
	state := e.Dir + "/state"
	snap := func() map[string]string {
		m := map[string]string{}
		es, _ := os.ReadDir(state)
		for _, f := range es {
			b, _ := os.ReadFile(state + "/" + f.Name())
			m[f.Name()] = string(b)
		}
		return m
	}
	before := snap()
	for i := 0; i < 3; i++ {
		if r, out := settingsView(t, e); !r.OK {
			t.Fatalf("%s", out)
		}
	}
	if after := snap(); !reflect.DeepEqual(before, after) {
		t.Fatalf("state files changed by a read")
	}
}
