package api

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"aigate/internal/orch/reposync"
)

// Example values only (no real host, address or person).
const (
	syncRemote   = "ssh://git@git.example/team/proj.git"
	syncKeyField = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl"
)

type syncEnv struct {
	*env
	key, known string
	mu         sync.Mutex
	calls      []reposync.Options
	reply      func(o reposync.Options) reposync.Result
	resolve    func(repo string) (string, string, bool)
}

// newSyncEnv: an orchd with a deploy key path, a pinning file for
// git.example, a resolver the test controls and a recording sync function.
func newSyncEnv(t *testing.T) *syncEnv {
	t.Helper()
	dir := shortDir(t)
	se := &syncEnv{key: filepath.Join(dir, "id_deploy"), known: filepath.Join(dir, "known_hosts")}
	if err := os.WriteFile(se.known, []byte("git.example "+syncKeyField+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	se.env = newEnv(t, noSteps{}, 1, func(c *Config) {
		c.GitSSHKey, c.GitSSHKnownHosts = se.key, se.known
		c.RemoteResolver = func(repo string) (string, string, bool) {
			if se.resolve == nil {
				return "", "", false
			}
			return se.resolve(repo)
		}
	})
	se.d.pauseWorkers()
	se.resolve = func(repo string) (string, string, bool) {
		if repo == se.repo {
			return syncRemote, se.key, true
		}
		return "", "", false
	}
	se.reply = func(o reposync.Options) reposync.Result {
		return reposync.Result{Status: reposync.StatusUpToDate, Head: se.sha}
	}
	se.d.handler.syncFn = func(ctx context.Context, o reposync.Options) reposync.Result {
		se.mu.Lock()
		se.calls = append(se.calls, o)
		se.mu.Unlock()
		return se.reply(o)
	}
	return se
}

func (se *syncEnv) ncalls() int {
	se.mu.Lock()
	defer se.mu.Unlock()
	return len(se.calls)
}

type syncOut struct {
	Status   string `json:"status"`
	Head     string `json:"head"`
	Previous string `json:"previous"`
}

func (se *syncEnv) sync(t *testing.T, repo string) (int, []byte, syncOut) {
	t.Helper()
	code, b := se.do(t, "POST", "/api/v1/repos/sync", jsonBody(map[string]string{"repo": repo}))
	var out syncOut
	if code == 200 {
		if err := json.Unmarshal(b, &out); err != nil {
			t.Fatalf("not JSON: %s", b)
		}
	}
	return code, b, out
}

func TestRepoSyncUpdatedResponseAndLog(t *testing.T) {
	se := newSyncEnv(t)
	logs := captureLog(t)
	prev := strings.Repeat("a", 40)
	se.reply = func(o reposync.Options) reposync.Result {
		return reposync.Result{Status: reposync.StatusUpdated, Head: se.sha, Previous: prev}
	}
	code, b, out := se.sync(t, se.repo)
	if code != 200 || out.Status != "updated" || out.Head != se.sha[:12] || out.Previous != prev[:12] {
		t.Fatalf("%d %s", code, b)
	}
	var raw map[string]any
	json.Unmarshal(b, &raw)
	if len(raw) != 3 {
		t.Fatalf("unexpected fields: %s", b)
	}
	if se.ncalls() != 1 {
		t.Fatalf("sync calls %d", se.ncalls())
	}
	o := se.calls[0]
	if o.Repo != se.repo || o.Remote != syncRemote || o.SSHKey != se.key || o.KnownHosts != se.known ||
		o.KeepBranch == nil || o.Busy == nil || o.Timeout != reposync.DefaultTimeout {
		t.Fatalf("options: %+v", o)
	}
	if o.KeepBranch("a\x01b") || !o.KeepBranch("main") {
		t.Fatal("KeepBranch is not safeRefName")
	}
	l := logs.String()
	if !strings.Contains(l, "orchd: repo sync updated proj\n") {
		t.Fatalf("log: %q", l)
	}
	for _, leak := range []string{se.root, "git.example", se.key} {
		if strings.Contains(l, leak) || strings.Contains(string(b), leak) {
			t.Fatalf("leaked %q: log %q body %s", leak, l, b)
		}
	}
}

func TestRepoSyncStatusesPassThrough(t *testing.T) {
	se := newSyncEnv(t)
	se.d.handler.syncLimit = newActorLimiter(1000, time.Minute)
	for _, st := range []string{"up_to_date", "ahead", "diverged", "dirty", "busy", "detached", "failed"} {
		se.reply = func(o reposync.Options) reposync.Result { return reposync.Result{Status: st, Head: se.sha} }
		code, b, out := se.sync(t, se.repo)
		if code != 200 || out.Status != st || out.Head != se.sha[:12] || strings.Contains(string(b), "previous") {
			t.Fatalf("%s: %d %s", st, code, b)
		}
	}
	// An unknown status from below is never passed on.
	se.reply = func(o reposync.Options) reposync.Result { return reposync.Result{Status: "weird"} }
	if _, b, out := se.sync(t, se.repo); out.Status != "failed" {
		t.Fatalf("unknown status: %s", b)
	}
}

func TestRepoSyncUnsupported(t *testing.T) {
	se := newSyncEnv(t)
	se.d.handler.syncLimit = newActorLimiter(1000, time.Minute)
	check := func(name string) {
		t.Helper()
		before := se.ncalls()
		code, b, out := se.sync(t, se.repo)
		if code != 200 || out.Status != "unsupported" || out.Head != se.sha[:12] {
			t.Fatalf("%s: %d %s", name, code, b)
		}
		if se.ncalls() != before {
			t.Fatalf("%s: git ran for an unsupported repository", name)
		}
	}
	se.resolve = func(string) (string, string, bool) { return "", "", false }
	check("not provider-linked")
	se.resolve = func(string) (string, string, bool) { return "", "", true }
	check("linked but unresolved")
	se.resolve = func(string) (string, string, bool) { return "ssh://git@other.example/team/proj.git", se.key, true }
	check("host not pinned")
	se.resolve = func(string) (string, string, bool) { return "/srv/bare/proj.git", se.key, true }
	check("not an ssh remote")
	se.resolve = func(r string) (string, string, bool) { return syncRemote, se.key, true }
	se.d.handler.staticRepos[se.repo] = true
	check("static remote")
	delete(se.d.handler.staticRepos, se.repo)
	se.d.handler.remoteResolver = nil
	check("no resolver")
}

func TestRepoSyncUnusableProjectKeyFails(t *testing.T) {
	se := newSyncEnv(t)
	other := filepath.Join(filepath.Dir(se.key), "keys", "proj", "id_ed25519")
	se.resolve = func(string) (string, string, bool) { return syncRemote, other, true }
	if code, b, out := se.sync(t, se.repo); code != 200 || out.Status != "failed" || se.ncalls() != 0 {
		t.Fatalf("missing per-project key: %d %s", code, b)
	}
	os.MkdirAll(filepath.Dir(other), 0o700)
	os.WriteFile(other, []byte("not a real key\n"), 0o600)
	if code, b, out := se.sync(t, se.repo); code != 200 || out.Status != "up_to_date" || se.ncalls() != 1 || se.calls[0].SSHKey != other {
		t.Fatalf("usable per-project key: %d %s", code, b)
	}
}

func TestRepoSyncBusyWithActiveTask(t *testing.T) {
	se := newSyncEnv(t)
	se.reply = func(o reposync.Options) reposync.Result {
		if o.Busy() {
			return reposync.Result{Status: reposync.StatusBusy, Head: se.sha}
		}
		return reposync.Result{Status: reposync.StatusUpToDate, Head: se.sha}
	}
	if _, b, out := se.sync(t, se.repo); out.Status != "up_to_date" {
		t.Fatalf("idle: %s", b)
	}
	if code, b := se.submit(t, se.repo, "HEAD", "do the thing", "docs", "claude"); code != 201 {
		t.Fatalf("submit: %d %s", code, b)
	}
	if _, b, out := se.sync(t, se.repo); out.Status != "busy" {
		t.Fatalf("with a queued task: %s", b)
	}
}

func TestRepoSyncOneAtATimePerRepo(t *testing.T) {
	se := newSyncEnv(t)
	entered, release := make(chan struct{}), make(chan struct{})
	se.reply = func(o reposync.Options) reposync.Result {
		close(entered)
		<-release
		return reposync.Result{Status: reposync.StatusUpToDate, Head: se.sha}
	}
	done := make(chan syncOut)
	go func() {
		_, _, out := se.sync(t, se.repo)
		done <- out
	}()
	<-entered
	code, b, out := se.sync(t, se.repo)
	if code != 200 || out.Status != "busy" || out.Head != se.sha[:12] {
		t.Fatalf("second request: %d %s", code, b)
	}
	close(release)
	if first := <-done; first.Status != "up_to_date" {
		t.Fatalf("first request: %+v", first)
	}
	if se.ncalls() != 1 {
		t.Fatalf("sync ran %d times", se.ncalls())
	}
	// Released: the next one runs.
	se.reply = func(o reposync.Options) reposync.Result {
		return reposync.Result{Status: reposync.StatusUpToDate, Head: se.sha}
	}
	if _, b, out := se.sync(t, se.repo); out.Status != "up_to_date" {
		t.Fatalf("after release: %s", b)
	}
}

func TestRepoSyncRefusesPathBeingRemoved(t *testing.T) {
	se := newSyncEnv(t)
	if !se.d.handler.guard.tryRemove(se.repo) {
		t.Fatal("tryRemove")
	}
	_, b, out := se.sync(t, se.repo)
	se.d.handler.guard.endRemove(se.repo)
	if out.Status != "busy" || se.ncalls() != 0 {
		t.Fatalf("during removal: %s", b)
	}
	// And a removal cannot start while a sync runs.
	entered, release := make(chan struct{}), make(chan struct{})
	se.reply = func(o reposync.Options) reposync.Result {
		close(entered)
		<-release
		return reposync.Result{Status: reposync.StatusUpToDate, Head: se.sha}
	}
	done := make(chan struct{})
	go func() { se.sync(t, se.repo); close(done) }()
	<-entered
	if se.d.handler.guard.tryRemove(se.repo) {
		t.Fatal("removal started during a sync")
	}
	close(release)
	<-done
}

func TestRepoSyncBadRequests(t *testing.T) {
	se := newSyncEnv(t)
	se.d.handler.syncLimit = newActorLimiter(1000, time.Minute)
	outside := filepath.Join(filepath.Dir(se.root), "outside")
	mkRepo(t, outside)
	plain := filepath.Join(se.root, "plain")
	os.MkdirAll(plain, 0o755)
	link := filepath.Join(se.root, "link")
	os.Symlink(outside, link)
	cases := []struct {
		name, body string
		code       int
		v1         string
	}{
		{"relative", `{"repo":"repos/proj"}`, 400, "bad_repo"},
		{"unclean", `{"repo":"` + se.root + `/x/../proj"}`, 400, "bad_repo"},
		{"outside", `{"repo":"` + outside + `"}`, 403, "repo_not_allowed"},
		{"symlink outside", `{"repo":"` + link + `"}`, 403, "repo_not_allowed"},
		{"missing", `{"repo":"` + se.root + `/nope"}`, 400, "bad_repo"},
		{"not git", `{"repo":"` + plain + `"}`, 400, "bad_repo"},
		{"unknown field", `{"repo":"` + se.repo + `","force":true}`, 400, "bad_request"},
		{"trailing", `{"repo":"` + se.repo + `"} {}`, 400, "bad_request"},
		{"not json", `repo=x`, 400, "bad_request"},
		{"empty", ``, 400, "bad_request"},
	}
	for _, c := range cases {
		code, b := se.do(t, "POST", "/api/v1/repos/sync", c.body)
		if code != c.code || v1Code(b) != c.v1 {
			t.Errorf("%s: %d %s", c.name, code, b)
		}
		if strings.Contains(string(b), se.root) || strings.Contains(string(b), "outside") {
			t.Errorf("%s: path in the answer: %s", c.name, b)
		}
	}
	if se.ncalls() != 0 {
		t.Fatalf("git ran for a bad request")
	}
	if code, _ := se.do(t, "GET", "/api/v1/repos/sync", ""); code != 405 {
		t.Fatalf("GET: %d", code)
	}
}

func TestRepoSyncRequiresWriteTier(t *testing.T) {
	se := newSyncEnv(t)
	srv := se.httpServer(t)
	body := jsonBody(map[string]string{"repo": se.repo})
	if code, _, b := httpDo(t, srv, "POST", "/api/v1/repos/sync", body, nil); code != 401 {
		t.Fatalf("anonymous: %d %s", code, b)
	}
	tok, csrf := se.newSession(t, "alice")
	if code, _, b := httpDo(t, srv, "POST", "/api/v1/repos/sync", body, hdr{"Cookie": cookie(tok)}); code != 403 {
		t.Fatalf("session without CSRF: %d %s", code, b)
	}
	if se.ncalls() != 0 {
		t.Fatal("refused requests ran git")
	}
	code, _, b := httpDo(t, srv, "POST", "/api/v1/repos/sync", body, hdr{"Cookie": cookie(tok), CSRFHeader: csrf})
	if code != 200 || se.ncalls() != 1 {
		t.Fatalf("session + CSRF: %d %s", code, b)
	}
}

func TestRepoSyncPerActorRateLimit(t *testing.T) {
	se := newSyncEnv(t)
	clk := &testClock{}
	se.d.handler.now = clk.now
	for i := 0; i < RepoSyncPerActorMinute; i++ {
		if code, b, _ := se.sync(t, se.repo); code != 200 {
			t.Fatalf("%d: %d %s", i, code, b)
		}
	}
	code, b, _ := se.sync(t, se.repo)
	if code != 429 || v1Code(b) != "sync_rate_limited" {
		t.Fatalf("over the limit: %d %s", code, b)
	}
	if se.ncalls() != RepoSyncPerActorMinute {
		t.Fatalf("sync calls %d", se.ncalls())
	}
	clk.advance(time.Minute + time.Second)
	if code, b, _ := se.sync(t, se.repo); code != 200 {
		t.Fatalf("after the window: %d %s", code, b)
	}
}
