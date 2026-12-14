package broker

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

// docs/69-70: merge_pr. The fake GitHub of the E3 kit knows no head sha and no
// merge endpoint, so these tests answer the pull request shapes themselves
// through its override hook (repository reads still go to the kit's fake).

const mergeSHA = "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678"

type mergeFake struct {
	mu          sync.Mutex
	number      int64
	head        string
	state       string // "open" lists it, anything else does not
	draft       bool
	mergeStatus int    // status of the merge PUT (200 = merged)
	drop        bool   // close the connection on the merge PUT
	merged      bool   // what GET /pulls/{n} reports
	ghState     string // "state" of GET /pulls/{n} ("" = open)
	getStatus   int    // status of GET /pulls/{n} (0 = 200)
	puts        []string
	changed     int64 // GitHub's changed_files / additions / deletions of the pull request
	adds, dels  int64
	onList      func() // runs while the pull request list is answered
}

func (f *mergeFake) putCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.puts)
}

type mergeEnv struct {
	*mrpEnv
	f *mergeFake
}

// newMergeEnv: project "webapp" linked to the fake GitHub; on sets merge_on_pass.
func newMergeEnv(t *testing.T, on *bool) *mergeEnv {
	t.Helper()
	m := newMRP(t, true)
	m.ghRow("webapp")
	if on != nil {
		if err := m.s.Registry.Update(func(r *Registry) error {
			for i := range r.Projects {
				r.Projects[i].MergeOnPass = on
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	f := &mergeFake{number: 41, head: mergeSHA, state: "open", mergeStatus: 200, changed: 2, adds: 30, dels: 10}
	m.gh.override = func(w http.ResponseWriter, r *http.Request) bool {
		p := r.URL.Path
		f.mu.Lock()
		defer f.mu.Unlock()
		switch {
		case r.Method == "GET" && strings.HasSuffix(p, "/webapp/pulls"):
			if f.onList != nil {
				defer f.onList()
			}
			w.Header().Set("Content-Type", "application/json")
			if f.state != "open" {
				fmt.Fprint(w, "[]")
				return true
			}
			fmt.Fprintf(w, `[{"number":%d,"html_url":"http://%s/alice/webapp/pull/%d","state":"open","draft":%v,"head":{"ref":"orch/12","sha":%q,"repo":{"full_name":"alice/webapp"}},"base":{"ref":"main","repo":{"full_name":"alice/webapp"}}}]`,
				f.number, r.Host, f.number, f.draft, f.head)
			return true
		case r.Method == "GET" && strings.Contains(p, "/webapp/pulls/"):
			if f.getStatus != 0 {
				w.WriteHeader(f.getStatus)
				fmt.Fprint(w, `{"message":"gone `+ghCanary+`"}`)
				return true
			}
			st := f.ghState
			if st == "" {
				st = "open"
			}
			fmt.Fprintf(w, `{"number":%d,"state":%q,"merged":%v,"changed_files":%d,"additions":%d,"deletions":%d}`, f.number, st, f.merged, f.changed, f.adds, f.dels)
			return true
		case r.Method == "PUT" && strings.HasSuffix(p, "/merge"):
			// serve() has read the body already and recorded it
			m.gh.mu.Lock()
			body := m.gh.bodies[len(m.gh.bodies)-1]
			m.gh.mu.Unlock()
			f.puts = append(f.puts, p+" "+body)
			if f.drop {
				if hj, ok := w.(http.Hijacker); ok {
					c, _, _ := hj.Hijack()
					c.Close()
					return true
				}
			}
			w.WriteHeader(f.mergeStatus)
			if f.mergeStatus == 200 {
				fmt.Fprint(w, `{"merged":true,"sha":"x","message":"ok"}`)
			} else {
				fmt.Fprint(w, `{"message":"refused `+ghCanary+`"}`)
			}
			return true
		}
		return false
	}
	return &mergeEnv{mrpEnv: m, f: f}
}

func (e *mergeEnv) args() map[string]any {
	return map[string]any{"repo": e.root + "/webapp", "pr": 41, "sha": mergeSHA, "task": 12}
}

func (e *mergeEnv) merge(args map[string]any) (string, *OpError) {
	e.t.Helper()
	res, oe := e.do("merge_pr", args)
	if oe != nil {
		return "", oe
	}
	b, _ := json.Marshal(res)
	var out map[string]string
	if err := json.Unmarshal(b, &out); err != nil || len(out) != 1 {
		e.t.Fatalf("answer %s", b)
	}
	return out["code"], nil
}

func boolp(b bool) *bool { return &b }

func TestMergePRMergesAPinnedGatedHead(t *testing.T) {
	e := newMergeEnv(t, boolp(true))
	code, oe := e.merge(e.args())
	if oe != nil || code != "merged" {
		t.Fatalf("code %q err %v", code, oe)
	}
	if e.f.putCount() != 1 {
		t.Fatalf("%d merge requests", e.f.putCount())
	}
	path, body, _ := strings.Cut(e.f.puts[0], " ")
	var sent map[string]string
	if err := json.Unmarshal([]byte(body), &sent); err != nil || len(sent) != 2 || sent["sha"] != mergeSHA || sent["merge_method"] != "merge" ||
		!strings.HasSuffix(path, "/repos/alice/webapp/pulls/41/merge") {
		t.Fatalf("path %s body %s", path, body)
	}
}

func TestMergePRNeverSendsAMergeWhenAConditionFails(t *testing.T) {
	cases := []struct {
		name string
		on   *bool
		mod  func(e *mergeEnv)
		args func(a map[string]any)
		want string
	}{
		{"switch absent", nil, nil, nil, "switch_off"},
		{"switch false", boolp(false), nil, nil, "switch_off"},
		{"draft", boolp(true), func(e *mergeEnv) { e.f.draft = true }, nil, "draft"},
		{"closed or merged: not listed", boolp(true), func(e *mergeEnv) { e.f.state = "closed" }, nil, "not_open"},
		{"another pull request number", boolp(true), nil, func(a map[string]any) { a["pr"] = 99 }, "not_open"},
		{"six files in the whole pull request", boolp(true), func(e *mergeEnv) { e.f.changed = 6 }, nil, "too_large"},
		{"151 changed lines in the whole pull request", boolp(true), func(e *mergeEnv) { e.f.adds, e.f.dels = 100, 51 }, nil, "too_large"},
		{"switch turned off while the call was running", boolp(true), func(e *mergeEnv) {
			e.f.onList = func() {
				_ = e.s.Registry.Update(func(r *Registry) error {
					for i := range r.Projects {
						r.Projects[i].MergeOnPass = boolp(false)
					}
					return nil
				})
			}
		}, nil, "switch_off"},
		{"head moved after the gate", boolp(true), func(e *mergeEnv) { e.f.head = strings.Repeat("b", 40) }, nil, "sha_mismatch"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newMergeEnv(t, c.on)
			if c.mod != nil {
				c.mod(e)
			}
			a := e.args()
			if c.args != nil {
				c.args(a)
			}
			code, oe := e.merge(a)
			if oe != nil || code != c.want {
				t.Fatalf("code %q err %v, want %q", code, oe, c.want)
			}
			if e.f.putCount() != 0 {
				t.Fatalf("a merge request went out: %v", e.f.puts)
			}
		})
	}
}

func TestMergePRNotForGitLabOrLegacyRows(t *testing.T) {
	m := newMRP(t, true)
	m.glRow("onlab")
	m.row("loc", "", nil)
	on := true
	_ = m.s.Registry.Update(func(r *Registry) error {
		for i := range r.Projects {
			r.Projects[i].MergeOnPass = &on
		}
		return nil
	})
	for _, id := range []string{"onlab", "loc"} {
		res, oe := m.do("merge_pr", map[string]any{"repo": m.root + "/" + id, "pr": 41, "sha": mergeSHA, "task": 12})
		b, _ := json.Marshal(res)
		if oe != nil || string(b) != `{"code":"switch_off"}` {
			t.Fatalf("%s: %s %v", id, b, oe)
		}
	}
}

func TestMergePRMapsGitHubRefusalsAndCountsEveryAttempt(t *testing.T) {
	for status, want := range map[int]string{409: "sha_mismatch", 405: "not_mergeable", 422: "not_mergeable", 403: "forbidden", 401: "forbidden", 404: "not_open"} {
		e := newMergeEnv(t, boolp(true))
		e.f.mergeStatus = status
		code, oe := e.merge(e.args())
		if oe != nil || code != want || e.f.putCount() != 1 {
			t.Fatalf("status %d: code %q err %v puts %d, want %q once", status, code, oe, e.f.putCount(), want)
		}
	}
	// the daily cap (auto_merge_global.max_per_day) counts attempts, merged or not
	e := newMergeEnv(t, boolp(true))
	_ = e.s.Registry.Update(func(r *Registry) error { r.AutoMergeGlobal.MaxPerDay = 2; return nil })
	e.f.mergeStatus = 409
	for i, want := range []string{"sha_mismatch", "sha_mismatch", "cap_reached"} {
		code, _ := e.merge(e.args())
		if code != want {
			t.Fatalf("attempt %d: %q, want %q", i+1, code, want)
		}
	}
	if e.f.putCount() != 2 {
		t.Fatalf("the third attempt sent a merge request: %d", e.f.putCount())
	}
}

func TestMergePRUnclearOutcomeIsNeverRetried(t *testing.T) {
	for _, mode := range []string{"dropped", "5xx"} {
		for _, wentThrough := range []bool{true, false} {
			e := newMergeEnv(t, boolp(true))
			e.f.merged = wentThrough
			if mode == "dropped" {
				e.f.drop = true
			} else {
				e.f.mergeStatus = 502
			}
			code, oe := e.merge(e.args())
			want := "unknown"
			if wentThrough {
				want = "merged"
			}
			if oe != nil || code != want || e.f.putCount() != 1 {
				t.Fatalf("%s merged=%v: code %q err %v puts %d, want %q after one request", mode, wentThrough, code, oe, e.f.putCount(), want)
			}
		}
	}
}

func TestMergePRRejectsBadRequests(t *testing.T) {
	e := newMergeEnv(t, boolp(true))
	for name, mod := range map[string]func(a map[string]any){
		"unknown key": func(a map[string]any) { a["force"] = true },
		"short sha":   func(a map[string]any) { a["sha"] = "abc" },
		"upper sha":   func(a map[string]any) { a["sha"] = strings.ToUpper(mergeSHA) },
		"zero pr":     func(a map[string]any) { a["pr"] = 0 },
		"zero task":   func(a map[string]any) { a["task"] = 0 },
		"no repo":     func(a map[string]any) { a["repo"] = "" },
	} {
		a := e.args()
		mod(a)
		if _, oe := e.merge(a); codeOf(oe) != "bad_request" {
			t.Fatalf("%s: %v", name, codeOf(oe))
		}
	}
	if e.f.putCount() != 0 {
		t.Fatal("a bad request reached GitHub")
	}
}

func TestMergeCounterIsPerProjectOverARollingDay(t *testing.T) {
	now := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	c := newMergeCounter(func() time.Time { return now })
	if !c.Allow("a", 1) || c.Allow("a", 1) || !c.Allow("b", 1) {
		t.Fatal("limit is per project")
	}
	now = now.Add(24*time.Hour + time.Second)
	if !c.Allow("a", 1) {
		t.Fatal("the window must roll over after 24 hours")
	}
}

// docs/69: a GitHub project with merge_on_pass on gets a regular pull request
// whose text says so; with the switch off (or absent) it is the draft it always was.
func TestCreateMRIsRegularOnlyWhenMergeOnPassIsOn(t *testing.T) {
	for _, tc := range []struct {
		name      string
		on        *bool
		wantDraft bool
	}{{"absent", nil, true}, {"false", boolp(false), true}, {"true", boolp(true), false}} {
		t.Run(tc.name, func(t *testing.T) {
			m := newMRP(t, true)
			m.ghRow("webapp-local")
			if tc.on != nil {
				_ = m.s.Registry.Update(func(r *Registry) error { r.Projects[len(r.Projects)-1].MergeOnPass = tc.on; return nil })
			}
			m.mustMR(m.mrArgs("webapp-local"))
			var sent map[string]any
			for _, b := range m.gh.bodies {
				var v map[string]any
				if json.Unmarshal([]byte(b), &v) == nil && v["head"] == "orch/12" {
					sent = v
				}
			}
			if sent == nil {
				t.Fatal("no create request seen")
			}
			title, _ := sent["title"].(string)
			body, _ := sent["body"].(string)
			if sent["draft"] != tc.wantDraft || strings.HasPrefix(title, "Draft:") != tc.wantDraft ||
				strings.Contains(body, "자동 병합") == tc.wantDraft || strings.Contains(body, "병합은 사람이 합니다") != tc.wantDraft {
				t.Fatalf("draft=%v title=%q body=%q", sent["draft"], title, body)
			}
		})
	}
}

// docs/69: a regular (not draft) pull request is reviewed only for a project with
// merge_on_pass on; every other project still refuses a non-draft one.
func TestReviewAcceptsARegularPRonlyWhenMergeOnPassIsOn(t *testing.T) {
	for _, tc := range []struct {
		name string
		on   *bool
		code string
	}{{"absent", nil, "pr_mismatch"}, {"false", boolp(false), "pr_mismatch"}, {"true", boolp(true), ""}} {
		t.Run(tc.name, func(t *testing.T) {
			e := newRev(t, nil)
			e.sGH.draft = false
			if tc.on != nil {
				_ = e.s.Registry.Update(func(r *Registry) error {
					for i := range r.Projects {
						r.Projects[i].MergeOnPass = tc.on
					}
					return nil
				})
			}
			e.wantPost(e.postArgs("webapp-local", 41, "claude", revOpinion), tc.code)
		})
	}
}
