package broker

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"aigate/internal/registrymsg"
)

// C3 test kit: a stateful fake GitLab, an environment with one provider and
// one gitlab token, and builders of signed args for the six ops.

const c3Canary = "canary-NOT-A-REAL-TOKEN-C3C3C3C3C3C3C3C3C3C3"

type glReq struct {
	Method, URI, Body string
}

type c3GL struct {
	*httptest.Server
	mu          sync.Mutex
	reqs        []glReq
	fail        map[string]int // "METHOD escaped-path-prefix" -> status
	groups      map[string]int64
	existP      map[string]bool // project full paths that exist from the start
	created     string          // full path of the project created by POST /projects
	defBr       string
	protect     string // "" (rule absent until POSTed), "weak", "strong"
	posted      bool
	delay       map[string]time.Duration // "METHOD path-prefix" -> sleep before answering
	listAll     []string                 // raw group list pages override: page body by index (1-based)
	onReq       func(r glReq)
	files       int
	mrs         []fakeMR                                          // W3d-1: merge requests (GET/POST /projects/:id/merge_requests)
	mrProj      string                                            // the project path the merge requests belong to ("" = team/exist)
	webBase     string                                            // M1 fix 1: web root in the project answer's web_url ("" = http://<host the client used>)
	mrWebBase   string                                            // docs/49: web root of the merge request answers only ("" = webBase, then http://<host>)
	mrNoFilter  bool                                              // M1 fix 2a: GET merge_requests ignores every filter (returns all)
	mrUndraft   bool                                              // M1 fix 2b: the create answer says draft:false
	override    func(w http.ResponseWriter, r *http.Request) bool // W3d-1 M3: answer a request itself (true = handled)
	mrCreateSrc int64                                             // final review: the create answer names this source_project_id
	keyTaken    bool                                              // docs/48: POST /projects/:id/deploy_keys answers 400 (the key is on another project)
	instKeys    []fakeKey                                         // docs/48: the instance deploy keys (admin GET /deploy_keys)
	projKeys    []fakeKey                                         // docs/48: the keys enabled on project 21
	members     map[int64]string                                  // docs/50: raw answer of GET /projects/21/members/all/{user_id} (absent = 404)
	// docs/52: per group id, the projects (active and archived, like GitLab's
	// archived filter: true = archived only, false = active only, absent = all)
	// and the subgroups the group holds; grpDelStatus answers DELETE
	// /groups/{id} (0 = 202, the group is then gone).
	grpActive, grpArchived, grpSubs map[int64]int
	grpDelStatus                    int
	// docs/55: generated entries carry path_with_namespace (projects:
	// <group>/pNN active, <group>/aNN archived) or full_path (subgroups:
	// <group>/sNN) when the group id is in groups; grpRaw holds raw entries
	// served first, keyed "<id>/projects/<archived>" or "<id>/subgroups".
	grpRaw map[string][]string
	// docs/54: GET /projects (the repository picker): projList holds raw
	// project entries served like GitLab (search on the path, per_page and
	// page); projPaths are full paths turned into entries (ids 1000+i).
	projList  []string
	projPaths []string
}

var (
	fakeGroupListRE = regexp.MustCompile(`^/api/v4/groups/([0-9]+)/(projects|subgroups)$`)
	fakeGroupDelRE  = regexp.MustCompile(`^/api/v4/groups/([0-9]+)$`)
)

// serveProjectList answers GET /projects (docs/54) from projList and
// projPaths: an entry is kept when its path_with_namespace (or, for a raw
// entry without one, its text) contains search case-insensitively, then the
// page of per_page entries is served. Called with f.mu held.
func (f *c3GL) serveProjectList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	items := append([]string(nil), f.projList...)
	for i, pth := range f.projPaths {
		items = append(items, fmt.Sprintf(`{"id":%d,"name":%q,"path":%q,"path_with_namespace":%q,"description":"%s","visibility":"private","web_url":"x"}`,
			1000+i, pth[strings.LastIndex(pth, "/")+1:], pth[strings.LastIndex(pth, "/")+1:], pth, c3Canary))
	}
	var kept []string
	for _, it := range items {
		var m struct {
			P string `json:"path_with_namespace"`
		}
		_ = json.Unmarshal([]byte(it), &m)
		hay := m.P
		if hay == "" {
			hay = it
		}
		if s := q.Get("search"); s == "" || strings.Contains(strings.ToLower(hay), strings.ToLower(s)) {
			kept = append(kept, it)
		}
	}
	per, page := 20, 1
	fmt.Sscanf(q.Get("per_page"), "%d", &per)
	fmt.Sscanf(q.Get("page"), "%d", &page)
	lo, hi := (page-1)*per, page*per
	if lo > len(kept) {
		lo = len(kept)
	}
	if hi > len(kept) {
		hi = len(kept)
	}
	fmt.Fprint(w, "["+strings.Join(kept[lo:hi], ",")+"]")
}

// serveGroups answers the docs/52 group endpoints. Called with f.mu held.
func (f *c3GL) serveGroups(w http.ResponseWriter, r *http.Request) bool {
	p := r.URL.EscapedPath()
	switch {
	case r.Method == "GET" && fakeGroupListRE.MatchString(p):
		m := fakeGroupListRE.FindStringSubmatch(p)
		var id int64
		fmt.Sscanf(m[1], "%d", &id)
		gp := ""
		for p, gid := range f.groups {
			if gid == id {
				gp = p
			}
		}
		// one generated entry: the path key only when the group is known
		entry := func(i int, seg, key string) string {
			e := fmt.Sprintf(`{"id":%d,"name":"%s%02d","path":"%s%02d","description":"`+c3Canary+`"`, 500+i, seg, i, seg, i)
			if gp != "" {
				e += fmt.Sprintf(`,%q:"%s/%s%02d"`, key, gp, seg, i)
			}
			return e + "}"
		}
		var parts []string
		gen := func(n int, seg, key string) {
			for i := 0; i < n; i++ {
				parts = append(parts, entry(i, seg, key))
			}
		}
		if m[2] == "projects" {
			a := r.URL.Query().Get("archived")
			parts = append(parts, f.grpRaw[m[1]+"/projects/"+a]...)
			if a != "true" {
				gen(f.grpActive[id], "p", "path_with_namespace")
			}
			if a != "false" {
				gen(f.grpArchived[id], "a", "path_with_namespace")
			}
		} else {
			parts = append(parts, f.grpRaw[m[1]+"/subgroups"]...)
			gen(f.grpSubs[id], "s", "full_path")
		}
		per := 20
		fmt.Sscanf(r.URL.Query().Get("per_page"), "%d", &per)
		if len(parts) > per {
			parts = parts[:per]
		}
		fmt.Fprint(w, "["+strings.Join(parts, ",")+"]")
	case r.Method == "DELETE" && fakeGroupDelRE.MatchString(p):
		st := f.grpDelStatus
		if st == 0 {
			st = 202
		}
		if st == 202 {
			for gp, id := range f.groups {
				if fmt.Sprint(id) == fakeGroupDelRE.FindStringSubmatch(p)[1] {
					delete(f.groups, gp)
				}
			}
		}
		w.WriteHeader(st)
		fmt.Fprint(w, `{"message":"`+c3Canary+`-REFLECT"}`)
	default:
		return false
	}
	return true
}

// fakeKey is one deploy key of the fake GitLab (docs/48).
type fakeKey struct {
	ID         int64
	Title, Key string
	CanPush    bool
}

func (k fakeKey) json() string {
	return fmt.Sprintf(`{"id":%d,"title":%q,"key":%q,"fingerprint_sha256":"SHA256:fake","created_at":"2026-11-17T00:00:00Z","can_push":%v}`, k.ID, k.Title, k.Key, k.CanPush)
}

// keyPage answers one page of keys like GitLab (per_page, page; default 20, 1).
func keyPage(w http.ResponseWriter, r *http.Request, keys []fakeKey) {
	per, page := 20, 1
	fmt.Sscanf(r.URL.Query().Get("per_page"), "%d", &per)
	fmt.Sscanf(r.URL.Query().Get("page"), "%d", &page)
	var parts []string
	for i := (page - 1) * per; i >= 0 && i < len(keys) && i < page*per; i++ {
		parts = append(parts, keys[i].json())
	}
	fmt.Fprint(w, "["+strings.Join(parts, ",")+"]")
}

var (
	fakeMemberRE = regexp.MustCompile(`^/api/v4/projects/21/members/all/([0-9]+)$`)
	fakeEnableRE = regexp.MustCompile(`^/api/v4/projects/21/deploy_keys/([0-9]+)/enable$`)
	fakeKeyRE    = regexp.MustCompile(`^/api/v4/projects/21/deploy_keys/([0-9]+)$`)
)

// serveKeys answers the docs/48 shared key endpoints. Called with f.mu held.
func (f *c3GL) serveKeys(w http.ResponseWriter, r *http.Request, b []byte) bool {
	p := r.URL.EscapedPath()
	find := func(keys []fakeKey, id string) int {
		for i, k := range keys {
			if fmt.Sprint(k.ID) == id {
				return i
			}
		}
		return -1
	}
	switch {
	case r.Method == "GET" && p == "/api/v4/deploy_keys":
		keyPage(w, r, f.instKeys)
	case r.Method == "GET" && p == "/api/v4/projects/21/deploy_keys":
		keyPage(w, r, f.projKeys)
	case r.Method == "POST" && fakeEnableRE.MatchString(p):
		i := find(f.instKeys, fakeEnableRE.FindStringSubmatch(p)[1])
		if i < 0 {
			w.WriteHeader(404)
			return true
		}
		k := f.instKeys[i]
		k.CanPush = false
		if find(f.projKeys, fmt.Sprint(k.ID)) < 0 {
			f.projKeys = append(f.projKeys, k)
		}
		w.WriteHeader(201)
		fmt.Fprint(w, k.json())
	case r.Method == "PUT" && fakeKeyRE.MatchString(p):
		i := find(f.projKeys, fakeKeyRE.FindStringSubmatch(p)[1])
		var body struct {
			CanPush *bool `json:"can_push"`
		}
		if i < 0 || json.Unmarshal(b, &body) != nil {
			w.WriteHeader(404)
			return true
		}
		if body.CanPush != nil {
			f.projKeys[i].CanPush = *body.CanPush
		}
		fmt.Fprint(w, f.projKeys[i].json())
	case r.Method == "DELETE" && fakeKeyRE.MatchString(p):
		i := find(f.projKeys, fakeKeyRE.FindStringSubmatch(p)[1])
		if i < 0 {
			w.WriteHeader(404)
			return true
		}
		f.projKeys = append(f.projKeys[:i], f.projKeys[i+1:]...)
		w.WriteHeader(204)
	default:
		return false
	}
	return true
}

// fakeMR is one merge request of the fake GitLab (W3d-1).
type fakeMR struct {
	IID                   int64
	Source, Target, State string
	Draft                 bool
	Title                 string
	SourceProj            int64 // source_project_id (0 = 21, this project); another id = a fork's MR
	NoProjIDs             bool  // the answer carries no source/target project ids
	TargetProj            int64 // target_project_id (0 = 21); another id = an MR into another project
}

// serveMRs answers GET (filtered like GitLab: state, source_branch,
// target_branch) and POST (409 when an open MR for the same branches exists).
// Called with f.mu held.
func (f *c3GL) serveMRs(w http.ResponseWriter, r *http.Request, b []byte) {
	proj := f.mrProj
	if proj == "" {
		proj = "team/exist"
	}
	wb := f.mrWebBase
	if wb == "" {
		wb = f.webBase
	}
	if wb == "" {
		wb = "http://" + r.Host
	}
	js := func(m fakeMR) string {
		ids := ""
		if !m.NoProjIDs {
			src := m.SourceProj
			if src == 0 {
				src = 21
			}
			dst := m.TargetProj
			if dst == 0 {
				dst = 21
			}
			ids = fmt.Sprintf(`,"source_project_id":%d,"target_project_id":%d`, src, dst)
		}
		return fmt.Sprintf(`{"iid":%d,"web_url":%q,"state":%q,"source_branch":%q,"target_branch":%q,"draft":%v,"title":%q%s}`,
			m.IID, wb+"/"+proj+"/-/merge_requests/"+fmt.Sprint(m.IID), m.State, m.Source, m.Target, m.Draft, m.Title, ids)
	}
	if r.Method == "GET" {
		q := r.URL.Query()
		var parts []string
		for _, m := range f.mrs {
			if f.mrNoFilter || (q.Get("state") == "" || m.State == q.Get("state")) && (q.Get("source_branch") == "" || m.Source == q.Get("source_branch")) &&
				(q.Get("target_branch") == "" || m.Target == q.Get("target_branch")) {
				parts = append(parts, js(m))
			}
		}
		fmt.Fprint(w, "["+strings.Join(parts, ",")+"]")
		return
	}
	var body struct {
		Source string `json:"source_branch"`
		Target string `json:"target_branch"`
		Title  string `json:"title"`
		Draft  bool   `json:"draft"`
	}
	json.Unmarshal(b, &body)
	for _, m := range f.mrs {
		// like GitLab: only an open MR from the SAME source project blocks (a
		// fork's MR with the same branch name does not)
		if m.Source == body.Source && m.Target == body.Target && m.State == "opened" && (m.SourceProj == 0 || m.SourceProj == 21) && (m.TargetProj == 0 || m.TargetProj == 21) {
			w.WriteHeader(409)
			fmt.Fprint(w, `{"message":["Another open merge request already exists `+c3Canary+`-REFLECT"]}`)
			return
		}
	}
	m := fakeMR{IID: int64(7 + len(f.mrs)), Source: body.Source, Target: body.Target, State: "opened", Draft: body.Draft, Title: body.Title}
	f.mrs = append(f.mrs, m)
	w.WriteHeader(201)
	if f.mrUndraft {
		m.Draft = false
	}
	if f.mrCreateSrc != 0 {
		m.SourceProj = f.mrCreateSrc
	}
	fmt.Fprint(w, js(m))
}

func newC3GL(t *testing.T) *c3GL {
	t.Helper()
	f := &c3GL{fail: map[string]int{}, groups: map[string]int64{"team": 7, "team/sub": 9}, existP: map[string]bool{}, defBr: "main", delay: map[string]time.Duration{},
		grpActive: map[int64]int{}, grpArchived: map[int64]int{}, grpSubs: map[int64]int{}}
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.Close)
	return f
}

func (f *c3GL) serve(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	rq := glReq{r.Method, r.RequestURI, string(b)}
	f.mu.Lock()
	f.reqs = append(f.reqs, rq)
	hook := f.onReq
	f.mu.Unlock()
	if hook != nil {
		hook(rq)
	}
	f.mu.Lock()
	ov := f.override
	f.mu.Unlock()
	if ov != nil && ov(w, r) {
		return
	}
	key := r.Method + " " + r.URL.EscapedPath()
	for k, d := range f.delay {
		if strings.HasPrefix(key, k) {
			time.Sleep(d)
		}
	}
	for k, st := range f.fail {
		if strings.HasPrefix(key, k) {
			w.WriteHeader(st)
			fmt.Fprint(w, `{"message":"`+c3Canary+`-REFLECT"}`)
			return
		}
	}
	p := r.URL.EscapedPath()
	w.Header().Set("Content-Type", "application/json")
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case f.serveGroups(w, r):
	case r.Method == "GET" && p == "/api/v4/projects":
		f.serveProjectList(w, r)
	case r.Method == "GET" && p == "/api/v4/groups":
		page := r.URL.Query().Get("page")
		if f.listAll != nil {
			var n int
			fmt.Sscanf(page, "%d", &n)
			if n >= 1 && n <= len(f.listAll) {
				fmt.Fprint(w, f.listAll[n-1])
				return
			}
			fmt.Fprint(w, `[]`)
			return
		}
		if r.URL.Query().Get("min_access_level") == "" {
			// docs/53: every group the token can see, ordered like GitLab's
			// order_by=path (the last segment), not by full path
			full := make([]string, 0, len(f.groups))
			for gp := range f.groups {
				full = append(full, gp)
			}
			seg := func(s string) string { return s[strings.LastIndex(s, "/")+1:] }
			sort.Slice(full, func(i, j int) bool {
				return seg(full[i]) < seg(full[j]) || seg(full[i]) == seg(full[j]) && full[i] < full[j]
			})
			var parts []string
			if r.URL.Query().Get("page") == "1" {
				for _, gp := range full {
					parts = append(parts, fmt.Sprintf(`{"id":%d,"name":%q,"path":%q,"full_path":%q,"description":"%s"}`, f.groups[gp], seg(gp), seg(gp), gp, c3Canary))
				}
			}
			fmt.Fprint(w, "["+strings.Join(parts, ",")+"]")
			return
		}
		fmt.Fprint(w, `[{"id":7,"name":"team","path":"team","full_path":"team"},{"id":9,"name":"sub","path":"sub","full_path":"team/sub"}]`)
	case r.Method == "GET" && strings.HasPrefix(p, "/api/v4/groups/"):
		full := strings.ReplaceAll(strings.TrimPrefix(p, "/api/v4/groups/"), "%2F", "/")
		id, ok := f.groups[full]
		if !ok {
			w.WriteHeader(404)
			return
		}
		seg := full[strings.LastIndex(full, "/")+1:]
		fmt.Fprintf(w, `{"id":%d,"name":%q,"path":%q,"full_path":%q}`, id, seg, seg, full)
	case r.Method == "POST" && p == "/api/v4/groups":
		var body struct {
			Name     string `json:"name"`
			Path     string `json:"path"`
			ParentID int64  `json:"parent_id"`
		}
		json.Unmarshal(b, &body)
		full := body.Path
		for gp, id := range f.groups {
			if id == body.ParentID && body.ParentID != 0 {
				full = gp + "/" + body.Path
			}
		}
		f.groups[full] = 30 + int64(len(f.groups))
		w.WriteHeader(201)
		fmt.Fprintf(w, `{"id":%d,"name":%q,"path":%q,"full_path":%q}`, f.groups[full], body.Name, body.Path, full)
	case r.Method == "GET" && strings.HasPrefix(p, "/api/v4/projects/") && strings.Count(p, "/") == 4:
		full := strings.ReplaceAll(strings.TrimPrefix(p, "/api/v4/projects/"), "%2F", "/")
		if f.existP[full] || (f.created != "" && f.created == full) {
			wb := f.webBase
			if wb == "" {
				wb = "http://" + r.Host
			}
			fmt.Fprintf(w, `{"id":21,"path_with_namespace":%q,"default_branch":%q,"web_url":%q}`, full, f.defBr, wb+"/"+full)
			return
		}
		w.WriteHeader(404)
	case r.Method == "POST" && p == "/api/v4/projects":
		var body struct {
			Path        string `json:"path"`
			NamespaceID int64  `json:"namespace_id"`
		}
		json.Unmarshal(b, &body)
		gp := ""
		for g, id := range f.groups {
			if id == body.NamespaceID {
				gp = g
			}
		}
		f.created = gp + "/" + body.Path
		w.WriteHeader(201)
		fmt.Fprintf(w, `{"id":21,"path_with_namespace":%q}`, f.created)
	case r.Method == "POST" && strings.Contains(p, "/repository/files/"):
		f.files++
		w.WriteHeader(201)
		fp := strings.ReplaceAll(p[strings.Index(p, "/repository/files/")+len("/repository/files/"):], "%2F", "/")
		fmt.Fprintf(w, `{"file_path":%q,"branch":"main"}`, fp)
	case r.Method == "GET" && strings.Contains(p, "/protected_branches/"):
		switch {
		case f.protect == "" && !f.posted:
			w.WriteHeader(404)
		case f.protect == "weak":
			fmt.Fprint(w, `{"name":"main","allow_force_push":true,"push_access_levels":[{"access_level":30}],"merge_access_levels":[{"access_level":40}]}`)
		default:
			fmt.Fprint(w, `{"name":"main","allow_force_push":false,"push_access_levels":[{"access_level":40}],"merge_access_levels":[{"access_level":40}]}`)
		}
	case r.Method == "POST" && strings.HasSuffix(p, "/protected_branches"):
		f.posted = true
		w.WriteHeader(201)
		fmt.Fprint(w, `{"name":"main"}`)
	case r.Method == "POST" && strings.HasSuffix(p, "/deploy_keys") && f.keyTaken:
		w.WriteHeader(400)
		fmt.Fprint(w, `{"message":{"deploy_key.fingerprint_sha256":["has already been taken `+c3Canary+`-REFLECT"]}}`)
	case r.Method == "POST" && strings.HasSuffix(p, "/deploy_keys"):
		w.WriteHeader(201)
		fmt.Fprint(w, `{"id":5}`)
	case (r.Method == "GET" || r.Method == "POST") && strings.HasPrefix(p, "/api/v4/projects/") && strings.HasSuffix(p, "/merge_requests") && strings.Count(p, "/") == 5:
		f.serveMRs(w, r, b)
	case f.serveKeys(w, r, b):
	case r.Method == "GET" && fakeMemberRE.MatchString(p):
		var id int64
		fmt.Sscanf(fakeMemberRE.FindStringSubmatch(p)[1], "%d", &id)
		raw, ok := f.members[id]
		if !ok {
			w.WriteHeader(404)
			fmt.Fprint(w, `{"message":"404 Not found"}`)
			return
		}
		fmt.Fprint(w, raw)
	default:
		w.WriteHeader(404)
	}
}

func (f *c3GL) all() []glReq {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]glReq(nil), f.reqs...)
}

func (f *c3GL) hits() int { return len(f.all()) }

func (f *c3GL) writes() []glReq {
	var out []glReq
	for _, r := range f.all() {
		if r.Method != "GET" {
			out = append(out, r)
		}
	}
	return out
}

// shape returns "METHOD kind" lines, ids and file names reduced.
func (f *c3GL) trace() []string {
	var out []string
	for _, r := range f.all() {
		u := r.URI
		if i := strings.Index(u, "?"); i >= 0 {
			u = u[:i]
		}
		out = append(out, r.Method+" "+strings.TrimPrefix(u, "/api/v4"))
	}
	return out
}

type c3env struct {
	*wenv
	gl *c3GL
}

const c3Name = "demo"

func c3Key() string { return goodKey }

func c3Hash(key string) string {
	h := sha256.Sum256([]byte(key))
	return hex.EncodeToString(h[:])
}

// newC3 starts a broker whose provider "gl" points at the fake GitLab (the
// loopback policy is a test seam) with a stored gitlab token "gl-admin".
func newC3(t *testing.T) *c3env {
	t.Helper()
	return newC3Mod(t, nil)
}

func newC3Mod(t *testing.T, mod func(*Server)) *c3env {
	t.Helper()
	return newC3CfgMod(t, nil, mod)
}

// newC3CfgMod is newC3Mod with a change to the broker config first.
func newC3CfgMod(t *testing.T, cfg func(*testEnv, *testing.T), mod func(*Server)) *c3env {
	t.Helper()
	f := newC3GL(t)
	w := newWEnvCfgMod(t, cfg, func(s *Server) {
		s.apiSeams = &apiSeams{policy: allowLoopback}
		if mod != nil {
			mod(s)
		}
	})
	if err := w.s.Tokens.Set("gl-admin", "gitlab", "", c3Canary, tokNow); err != nil {
		t.Fatal(err)
	}
	if err := w.s.AddProviderChecked(Provider{ID: "gl", Kind: "gitlab", BaseURL: f.URL, SSHURL: "ssh://git@10.0.0.1", TokenRef: "gl-admin"}); err != nil {
		t.Fatal(err)
	}
	return &c3env{wenv: w, gl: f}
}

func (c *c3env) providerFields(url string) map[string]any {
	return map[string]any{"kind": "gitlab", "base_url": url, "ssh_url": "ssh://git@10.0.0.1", "token_ref": "gl-admin", "web_url": ""}
}

func (c *c3env) setProviderArgs(id, url string) map[string]any {
	return c.signedArgs(c.alice, registrymsg.ActionSetProvider, id, c.providerFields(url))
}

func (c *c3env) deleteProviderArgs(id string) map[string]any {
	return c.signedArgs(c.alice, registrymsg.ActionDeleteProvider, id, map[string]any{})
}

func (c *c3env) groupArgs(name, path, parent string) map[string]any {
	return c.signedArgs(c.alice, registrymsg.ActionCreateGroup, "gl", map[string]any{"name": name, "path": path, "parent_path": parent})
}

func (c *c3env) projFields(name string) map[string]any {
	return map[string]any{"provider": "gl", "group_path": "team", "template": "basic", "description": "demo project",
		"ai_context": false, "publish": "write", "deploy_key_sha256": c3Hash(c3Key())}
}

// projectArgs is fully valid create_project args for name (deploy key attached).
func (c *c3env) projectArgs(name string, mod func(fields map[string]any)) map[string]any {
	f := c.projFields(name)
	if mod != nil {
		mod(f)
	}
	a := c.signedArgs(c.alice, registrymsg.ActionCreateProject, name, f)
	a["deploy_key"] = c3Key()
	return a
}

func (c *c3env) orphans() []Orphan { return c.s.Registry.Snapshot().Orphans }

func (c *c3env) noGLHits(what string) {
	c.t.Helper()
	if n := c.gl.hits(); n != 0 {
		c.t.Fatalf("%s: %d request(s) reached GitLab: %v", what, n, c.gl.trace())
	}
}

func readFileOrEmpty(p string) string {
	b, _ := os.ReadFile(p)
	return string(b)
}

func repoRootEntries(t *testing.T, root string) []string {
	t.Helper()
	ents, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range ents {
		out = append(out, filepath.Join(root, e.Name()))
	}
	return out
}

func (f *c3GL) mrCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.mrs)
}
