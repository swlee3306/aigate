package api

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// docs/54 R-D4: GET /api/v1/providers/{id}/repos, the repository picker's
// list (the broker's list_provider_repos, read tier).

const rpBase = "/api/v1/providers/gl/repos"

// rpEnv is a W3c environment whose fake broker answers list_provider_repos
// with reply (nil = the default page below, for the asked provider and page).
type rpEnv struct {
	*w3cEnv
	mu    sync.Mutex
	reply func(args map[string]any) string
}

func rpRow(path, name string, id int64, private, archived any, added bool, project string) map[string]any {
	return map[string]any{"path": path, "name": name, "id": id, "private": private, "archived": archived, "added": added, "project": project}
}

func rpOK(v any) string {
	b, _ := json.Marshal(map[string]any{"ok": true, "result": v})
	return string(b)
}

func newRPEnv(t *testing.T) *rpEnv {
	t.Helper()
	e := &rpEnv{w3cEnv: newW3cEnv(t)}
	e.wb.setReply(func(op string, a json.RawMessage) string {
		if op != "list_provider_repos" {
			return ""
		}
		var m map[string]any
		_ = json.Unmarshal(a, &m)
		e.mu.Lock()
		fn := e.reply
		e.mu.Unlock()
		if fn != nil {
			return fn(m)
		}
		return rpOK(map[string]any{"provider": m["provider"], "page": m["page"], "has_more": true, "truncated": false,
			"repos": []map[string]any{rpRow("team/app", "App One", 21, nil, nil, true, "app-one"), rpRow("team/sub/tool", "tool", 22, nil, nil, false, "")}})
	})
	return e
}

func (e *rpEnv) setPage(fn func(args map[string]any) string) {
	e.mu.Lock()
	e.reply = fn
	e.mu.Unlock()
}

func TestProviderReposList(t *testing.T) {
	e := newRPEnv(t)
	c, b := e.sockJSON(t, "GET", rpBase, "")
	if c != 200 || string(b) != `{"provider":"gl","repos":[`+
		`{"path":"team/app","name":"App One","id":21,"private":null,"archived":null,"added":true,"project":"app-one"},`+
		`{"path":"team/sub/tool","name":"tool","id":22,"private":null,"archived":null,"added":false,"project":""}`+
		`],"page":1,"has_more":true,"truncated":false}`+"\n" {
		t.Fatalf("%d %s", c, b)
	}
	// no query: search "" and page 1, exactly the three broker arguments
	calls := e.wb.opsNamed("list_provider_repos")
	if len(calls) != 1 || string(calls[0].Args) != `{"page":1,"provider":"gl","search":""}` {
		t.Fatalf("calls %+v", calls)
	}
	// search and page pass through (the escaped and the plain form are the same)
	for _, q := range []string{"?search=team/sub+t&page=3", "?page=3&search=team%2Fsub%20t"} {
		if c, b := e.sockJSON(t, "GET", rpBase+q, ""); c != 200 || !strings.Contains(string(b), `"page":3`) {
			t.Fatalf("%s: %d %s", q, c, b)
		}
		calls = e.wb.opsNamed("list_provider_repos")
		if got := string(calls[len(calls)-1].Args); got != `{"page":3,"provider":"gl","search":"team/sub t"}` {
			t.Fatalf("%s: args %s", q, got)
		}
	}
	// an explicitly empty search is no search; page 50 is the last
	if c, _ := e.sockJSON(t, "GET", rpBase+"?search=&page=50", ""); c != 200 {
		t.Fatalf("empty search, page 50: %d", c)
	}
	// GitHub rows keep their booleans
	e.setPage(func(m map[string]any) string {
		return rpOK(map[string]any{"provider": "gh", "page": 1, "has_more": false, "truncated": true,
			"repos": []map[string]any{rpRow("Acme-Org/Tools", "Tools", 9, true, false, false, ""), rpRow("alice/x", "x", 10, false, true, true, "x-one")}})
	})
	c, b = e.sockJSON(t, "GET", "/api/v1/providers/gh/repos", "")
	if c != 200 || string(b) != `{"provider":"gh","repos":[`+
		`{"path":"Acme-Org/Tools","name":"Tools","id":9,"private":true,"archived":false,"added":false,"project":""},`+
		`{"path":"alice/x","name":"x","id":10,"private":false,"archived":true,"added":true,"project":"x-one"}`+
		`],"page":1,"has_more":false,"truncated":true}`+"\n" {
		t.Fatalf("github: %d %s", c, b)
	}
	// an empty page is a page
	e.setPage(func(m map[string]any) string {
		return rpOK(map[string]any{"provider": "gl", "page": 2, "has_more": false, "truncated": false, "repos": []any{}})
	})
	if c, b := e.sockJSON(t, "GET", rpBase+"?page=2", ""); c != 200 || string(b) != `{"provider":"gl","repos":[],"page":2,"has_more":false,"truncated":false}`+"\n" {
		t.Fatalf("empty: %d %s", c, b)
	}
}

func TestProviderReposQueryValidation(t *testing.T) {
	e := newRPEnv(t)
	n := len(e.wb.allOps())
	for _, q := range []string{"?page=0", "?page=51", "?page=01", "?page=1.0", "?page=-1", "?page=x", "?page=", "?page=1&page=1", "?page=100000000000000000000",
		"?search=a&search=b", "?search=a%26b", "?search=a%3Db", "?search=%E2%80%AE", "?search=%ED%95%9C", "?search=a%0Ab", "?search=a%2Bb", "?search=a%25b",
		"?search=" + strings.Repeat("a", 101), "?x=1", "?Search=a", "?search=a&token=x", "?per_page=100", "?page=1;search=a", "?search=%zz", "?search"} {
		if c, b := e.sockJSON(t, "GET", rpBase+q, ""); c != 400 || v1Code(b) != "bad_request" {
			t.Errorf("%q: %d %s", q, c, b)
		}
	}
	for _, id := range []string{"G_L", "gl.x", strings.Repeat("a", 64)} {
		if c, b := e.sockJSON(t, "GET", "/api/v1/providers/"+id+"/repos", ""); c != 400 || v1Code(b) != "bad_request" {
			t.Errorf("id %q: %d %s", id, c, b)
		}
	}
	if len(e.wb.allOps()) != n {
		t.Fatalf("a bad query reached the broker: %v", e.wb.allOps()[n:])
	}
	if c, _ := e.sockJSON(t, "GET", rpBase+"?search="+strings.Repeat("a", 100), ""); c != 200 {
		t.Fatalf("100 characters: %d", c)
	}
}

func TestProviderReposReplyBounds(t *testing.T) {
	e := newRPEnv(t)
	page := func(provider string, pg any, repos ...map[string]any) func(map[string]any) string {
		return func(map[string]any) string {
			return rpOK(map[string]any{"provider": provider, "page": pg, "has_more": false, "truncated": false, "repos": repos})
		}
	}
	ok := rpRow("team/app", "app", 21, nil, nil, false, "")
	var many []map[string]any
	for i := 0; i < 51; i++ {
		many = append(many, ok)
	}
	for name, fn := range map[string]func(map[string]any) string{
		"other provider": page("other", 1, ok),
		"other page":     page("gl", 2, ok),
		"51 rows":        page("gl", 1, many...),
		"bad path":       page("gl", 1, rpRow("../x", "x", 21, nil, nil, false, "")),
		"path one seg":   page("gl", 1, rpRow("team", "x", 21, nil, nil, false, "")),
		"empty name":     page("gl", 1, rpRow("team/app", "", 21, nil, nil, false, "")),
		"hostile name":   page("gl", 1, rpRow("team/app", "a‮b", 21, nil, nil, false, "")),
		"long name":      page("gl", 1, rpRow("team/app", strings.Repeat("a", 201), 21, nil, nil, false, "")),
		"id zero":        page("gl", 1, rpRow("team/app", "app", 0, nil, nil, false, "")),
		"added no id":    page("gl", 1, rpRow("team/app", "app", 21, nil, nil, true, "")),
		"bad project":    page("gl", 1, rpRow("team/app", "app", 21, nil, nil, true, "App_One")),
		"project only":   page("gl", 1, rpRow("team/app", "app", 21, nil, nil, false, "app-one")),
		"half booleans":  page("gl", 1, rpRow("team/app", "app", 21, true, nil, false, "")),
		"no repos": func(map[string]any) string {
			return rpOK(map[string]any{"provider": "gl", "page": 1, "has_more": false, "truncated": false})
		},
	} {
		e.setPage(fn)
		if c, b := e.sockJSON(t, "GET", rpBase, ""); c != 502 || v1Code(b) != "broker_error" {
			t.Errorf("%s: %d %s", name, c, b)
		}
	}
	// a reply the client cannot decode is the broker client's unavailable
	// (as for the groups panel reads), never shown
	for name, fn := range map[string]func(map[string]any) string{
		"string bool": page("gl", 1, rpRow("team/app", "app", 21, "true", false, false, "")),
		"not json":    func(map[string]any) string { return `{"ok":true,"result":[1,2]}` },
	} {
		e.setPage(fn)
		if c, b := e.sockJSON(t, "GET", rpBase, ""); c != 503 || v1Code(b) != "broker_unavailable" {
			t.Errorf("%s: %d %s", name, c, b)
		}
	}
	// broker refusals map to the fixed (neutral) sentences; nothing the broker said is shown
	for code, want := range map[string]struct {
		status int
		code   string
	}{
		"provider_unknown":      {404, "provider_unknown"},
		"provider_unreachable":  {502, "provider_unreachable"},
		"gitlab_refused":        {502, "gitlab_refused"},
		"github_refused":        {502, "github_refused"},
		"provider_rate_limited": {429, "provider_rate_limited"},
		"token_ref_unknown":     {400, "token_ref_unknown"},
		"bad_request":           {400, "bad_request"},
		"registry_unavailable":  {503, "registry_unavailable"},
	} {
		e.setPage(func(map[string]any) string {
			return `{"ok":false,"code":"` + code + `","message":"SECRET-BROKER-TEXT"}`
		})
		c, b := e.sockJSON(t, "GET", rpBase, "")
		if c != want.status || v1Code(b) != want.code || strings.Contains(string(b), "SECRET") {
			t.Errorf("%s: %d %s", code, c, b)
		}
		if code == "provider_unreachable" && strings.Contains(string(b), "GitLab") {
			t.Errorf("unreachable names one provider kind: %s", b)
		}
	}
}

func TestProviderReposLimitAndRefund(t *testing.T) {
	if ListReposPerActorHour != 120 {
		t.Fatalf("limit %d", ListReposPerActorHour)
	}
	e := newRPEnv(t)
	clk := &testClock{}
	e.d.handler.now = clk.now
	for i := 0; i < ListReposPerActorHour; i++ {
		if code, b := e.sockJSON(t, "GET", rpBase, ""); code != 200 {
			t.Fatalf("%d: %d %s", i+1, code, b)
		}
	}
	code, b := e.sockJSON(t, "GET", rpBase, "")
	if code != 429 || v1Code(b) != "project_rate_limited" {
		t.Fatalf("%d %s", code, b)
	}
	// its own bucket: the group reads are not spent
	if code, b := e.sockJSON(t, "GET", "/api/v1/providers/gl/groups", ""); code != 200 {
		t.Fatalf("groups: %d %s", code, b)
	}
	other := e.tokenCallerW3c(t, "mac-ssh")
	if code, b := other("GET", rpBase, ""); code != 200 {
		t.Fatalf("second actor: %d %s", code, b)
	}
	clk.set(time.Hour + time.Minute)
	if code, b := e.sockJSON(t, "GET", rpBase, ""); code != 200 {
		t.Fatalf("after an hour: %d %s", code, b)
	}
	// a bad query costs nothing
	e2 := newRPEnv(t)
	for i := 0; i < ListReposPerActorHour+5; i++ {
		if c, _ := e2.sockJSON(t, "GET", rpBase+"?page=0", ""); c != 400 {
			t.Fatalf("bad query %d: %d", i, c)
		}
	}
	if c, b := e2.sockJSON(t, "GET", rpBase, ""); c != 200 {
		t.Fatalf("after bad queries: %d %s", c, b)
	}
	// a dead broker costs nothing: unlimited tries
	dead := newEnv(t, noSteps{}, 1, func(c *Config) { c.BrokerSocket = filepath.Join(shortDir(t), "none.sock") })
	for i := 0; i < ListReposPerActorHour+5; i++ {
		if c, _, b := dead.sockDo(t, "GET", rpBase, "", nil); c != 503 || v1Code(b) != "broker_unavailable" {
			t.Fatalf("dead try %d: %d %s", i+1, c, b)
		}
	}
}

func TestProviderReposTier(t *testing.T) {
	e := newRPEnv(t)
	srv := e.httpServer(t)
	tok, _ := e.newSession(t, "alice")
	if c, _, _ := httpDo(t, srv, "GET", rpBase, "", hdr{}); c != 401 {
		t.Fatalf("without credentials: %d", c)
	}
	if c, _, _ := httpDo(t, srv, "GET", rpBase, "", hdr{"Authorization": "Bearer nope"}); c != 401 {
		t.Fatalf("bad bearer: %d", c)
	}
	// a session without the CSRF header may read
	if c, _, b := httpDo(t, srv, "GET", rpBase, "", hdr{"Cookie": cookie(tok)}); c != 200 {
		t.Fatalf("with a session: %d %s", c, b)
	}
	// no other method
	for _, m := range []string{"POST", "PUT", "DELETE"} {
		if c, _, _ := httpDo(t, srv, m, rpBase, "", hdr{"Cookie": cookie(tok)}); c != 405 && c != 403 {
			t.Errorf("%s: %d", m, c)
		}
	}
	if len(e.wb.opsNamed("list_provider_repos")) != 1 {
		t.Fatalf("calls %v", e.wb.allOps())
	}
}
