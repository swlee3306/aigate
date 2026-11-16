package steps

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"aigate/internal/orch/broker"
	"aigate/internal/orch/store"
	"aigate/internal/report"
	"aigate/internal/rules"
)

// docs/37 K-D4: the PR body facts orchd sends to the broker.

const okReply = `{"ok":true,"result":{"iid":5,"url":"http://gl/g/p/-/merge_requests/5","created":true}}`

func realGit(t *testing.T) string {
	t.Helper()
	g, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not installed")
	}
	g, _ = filepath.Abs(g)
	return g
}

func writeTaskReport(t *testing.T, dir string, id int64, r report.Report) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, fmt.Sprint(id)+".json"), r.JSON(), 0o600); err != nil {
		t.Fatal(err)
	}
}

func sampleReport(base, head string, approved bool) report.Report {
	r := report.Report{SchemaVersion: 1, Category: rules.CategoryOK, Repo: "r", Base: base, Head: head,
		Checks: []report.CheckResult{
			{ID: "unit", Base: report.RunSummary{Counts: report.Counts{Passed: 99}}, Head: report.RunSummary{Counts: report.Counts{Passed: 10, Failed: 1, Error: 2, Skipped: 3}}},
			{ID: "lint", Head: report.RunSummary{Counts: report.Counts{Passed: 4}}},
		}}
	if approved {
		r.Approvals = []report.ApprovalState{{Hash: strings.Repeat("c", 64), Valid: true}}
	}
	return r
}

// snapshotGitDir lists every file under .git with size and mtime.
func snapshotGitDir(t *testing.T, repo string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(filepath.Join(repo, ".git"), func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		out = append(out, fmt.Sprintf("%s %d %d", p, fi.Size(), fi.ModTime().UnixNano()))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(out)
	return out
}

// factsRepo makes a repository with a base and a head commit whose diff has
// plain, binary, deleted-line and unusual names (space, tab, newline, Hangul).
func factsRepo(t *testing.T) (repo, base, head string) {
	t.Helper()
	repo = t.TempDir()
	git(t, repo, "init", "-q")
	writeFile(t, repo, "keep.txt", "one\ntwo\nthree\nfour\n")
	git(t, repo, "add", "-A")
	git(t, repo, "commit", "-q", "-m", "base")
	base = git(t, repo, "rev-parse", "HEAD")
	writeFile(t, repo, "keep.txt", "one\nfour\n")                // -2
	writeFile(t, repo, "src/a.go", "package a\n\nfunc A() {}\n") // +3
	writeFile(t, repo, "img.bin", "\x00\x01\x02binary\x00")
	writeFile(t, repo, "dir with space/b.txt", "b\n")
	writeFile(t, repo, "tab\tname.txt", "t\n")
	writeFile(t, repo, "new\nline.txt", "n\n")
	writeFile(t, repo, "문서.md", "한글\n")
	git(t, repo, "add", "-A")
	git(t, repo, "commit", "-q", "-m", "head")
	head = git(t, repo, "rev-parse", "HEAD")
	return repo, base, head
}

func TestParseNumstatZ(t *testing.T) {
	got, ok := parseNumstatZ([]byte("3\t1\ta b.go\x00-\t-\timg.bin\x000\t2\ttab\tin\nname\x00"))
	want := []numstatEntry{{Path: "a b.go", Added: 3, Deleted: 1}, {Path: "img.bin", Binary: true}, {Path: "tab\tin\nname", Deleted: 2}}
	if !ok || !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v %v", got, ok)
	}
	if got, ok := parseNumstatZ(nil); !ok || len(got) != 0 {
		t.Fatalf("empty: %+v %v", got, ok)
	}
	for _, bad := range []string{"3\t1\ta.go", "x\t1\ta.go\x00", "3\ta.go\x00", "3\t1\t\x00", "-\t1\ta.go\x00", "-3\t1\ta.go\x00", "3\t1\ta.go\x00junk"} {
		if _, ok := parseNumstatZ([]byte(bad)); ok {
			t.Fatalf("%q accepted", bad)
		}
	}
}

func TestBrokerMRFactsFromReportAndRealRepo(t *testing.T) {
	repo, base, head := factsRepo(t)
	dir := t.TempDir()
	writeTaskReport(t, dir, 7, sampleReport(base, head, true))
	sock, got := brokerFake(t, okReply)
	c := &BrokerMR{Client: &broker.Client{Socket: sock}, ReportDir: dir, Git: realGit(t)}
	status := git(t, repo, "status", "--porcelain") // (this may refresh the index: before the snapshot)
	before := snapshotGitDir(t, repo)
	if _, err := c.CreateMR(context.Background(), store.Task{ID: 7, Repo: repo, Base: "main", Prompt: "p", HeadSHA: head, Verdict: "ok"}); err != nil {
		t.Fatal(err)
	}
	// read-only: nothing under .git changed, the work tree is as it was
	if after := snapshotGitDir(t, repo); !reflect.DeepEqual(before, after) {
		t.Fatalf(".git changed:\n%v\n%v", before, after)
	}
	if s := git(t, repo, "status", "--porcelain"); s != status {
		t.Fatalf("status %q -> %q", status, s)
	}
	a := got()[0]
	if len(a) != 9 {
		t.Fatalf("keys: %v", a)
	}
	f, _ := a["facts"].(map[string]any)
	if f == nil || len(f) != 6 || f["approved"] != true {
		t.Fatalf("facts %v", f)
	}
	// 7 files changed; only the 3 with plain names are listed, the totals count all
	if f["files_total"] != float64(7) || f["added_total"] != float64(3+1+1+1+1) || f["deleted_total"] != float64(2) {
		t.Fatalf("totals %v", f)
	}
	files, _ := f["files"].([]any)
	var names []string
	for _, x := range files {
		m := x.(map[string]any)
		names = append(names, fmt.Sprintf("%s %v %v %v", m["path"], m["added"], m["deleted"], m["binary"]))
	}
	sort.Strings(names)
	want := []string{"img.bin 0 0 true", "keep.txt 0 2 false", "src/a.go 3 0 false"}
	if !reflect.DeepEqual(names, want) {
		t.Fatalf("files %v", names)
	}
	checks, _ := f["checks"].([]any)
	if len(checks) != 2 {
		t.Fatalf("checks %v", checks)
	}
	c0 := checks[0].(map[string]any)
	if c0["id"] != "unit" || c0["passed"] != float64(10) || c0["failed"] != float64(1) || c0["errored"] != float64(2) || c0["skipped"] != float64(3) || len(c0) != 5 {
		t.Fatalf("check %v", c0)
	}
}

// fakeGit writes a git stand-in that records its argv and environment and
// runs body.
func fakeGit(t *testing.T, body string) (path, argsFile, envFile string) {
	t.Helper()
	d := t.TempDir()
	path, argsFile, envFile = filepath.Join(d, "git"), filepath.Join(d, "args"), filepath.Join(d, "env")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + argsFile + "\nenv > " + envFile + "\nprintf '%s' \"$HOME\" > " + envFile + ".home\n" + body + "\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path, argsFile, envFile
}

func TestBrokerMRFactsGitIsHardened(t *testing.T) {
	g, argsFile, envFile := fakeGit(t, `printf '2\t1\tx.go\000'`)
	sock, got := brokerFake(t, okReply)
	repo := t.TempDir()
	base := strings.Repeat("b", 40)
	c := &BrokerMR{Client: &broker.Client{Socket: sock}, ReportDir: t.TempDir(), Git: g}
	if _, err := c.CreateMR(context.Background(), store.Task{ID: 8, Repo: repo, Base: base, Prompt: "p", HeadSHA: fakeHead, Verdict: "ok"}); err != nil {
		t.Fatal(err)
	}
	args, _ := os.ReadFile(argsFile)
	wantArgs := strings.Join([]string{"-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false", "-C", repo,
		"diff", "--numstat", "-z", "--no-renames", "--no-ext-diff", "--no-textconv", base, fakeHead, "--"}, "\n") + "\n"
	if string(args) != wantArgs {
		t.Fatalf("args:\n%s\nwant:\n%s", args, wantArgs)
	}
	env, _ := os.ReadFile(envFile)
	for _, w := range []string{"GIT_CONFIG_NOSYSTEM=1\n", "GIT_CONFIG_GLOBAL=/dev/null\n", "GIT_TERMINAL_PROMPT=0\n", "GIT_OPTIONAL_LOCKS=0\n", "LC_ALL=C\n",
		"GIT_CEILING_DIRECTORIES=" + filepath.Dir(repo) + "\n"} {
		if !strings.Contains(string(env), w) {
			t.Fatalf("env lacks %q:\n%s", w, env)
		}
	}
	home, _ := os.ReadFile(envFile + ".home")
	if len(home) == 0 || string(home) == os.Getenv("HOME") || !strings.Contains(string(home), factsHomePrefix) {
		t.Fatalf("HOME %q", home)
	}
	if _, err := os.Stat(string(home)); !os.IsNotExist(err) {
		t.Fatalf("temporary HOME left behind: %v", err)
	}
	f := got()[0]["facts"].(map[string]any)
	if f["files_total"] != float64(1) || f["added_total"] != float64(2) || f["deleted_total"] != float64(1) || len(f) != 4 {
		t.Fatalf("facts %v", f)
	}
}

// Every failure drops only its own part; CreateMR always goes on.
func TestBrokerMRFactsFailClosed(t *testing.T) {
	base := strings.Repeat("b", 40)
	run := func(name string, c *BrokerMR, tk store.Task, sock string, got func() []map[string]any) map[string]any {
		t.Helper()
		c.Client = &broker.Client{Socket: sock}
		n := len(got())
		if _, err := c.CreateMR(context.Background(), tk); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		a := got()[n]
		if a["prompt"] != nil || len(a) < 8 {
			t.Fatalf("%s: args %v", name, a)
		}
		f, _ := a["facts"].(map[string]any)
		if f == nil && len(a) != 8 {
			t.Fatalf("%s: args %v", name, a)
		}
		return f
	}
	sock, got := brokerFake(t, okReply)
	task := func(id int64, b string) store.Task {
		return store.Task{ID: id, Repo: t.TempDir(), Base: b, Prompt: "p", HeadSHA: fakeHead, Verdict: "ok"}
	}
	// no report, no git: no facts key at all
	if f := run("nothing", &BrokerMR{ReportDir: t.TempDir()}, task(1, base), sock, got); f != nil {
		t.Fatalf("facts %v", f)
	}
	// git fails (exit 1, a path on stderr): no files part, the report part stays
	dir := t.TempDir()
	writeTaskReport(t, dir, 2, sampleReport(base, fakeHead, false))
	g, _, _ := fakeGit(t, `echo "fatal: /srv/secret/path not a repo" >&2; exit 128`)
	f := run("git fails", &BrokerMR{ReportDir: dir, Git: g}, task(2, base), sock, got)
	if f == nil || f["approved"] != false || f["checks"] == nil || f["files"] != nil || len(f) != 2 {
		t.Fatalf("git fails: %v", f)
	}
	// git hangs: the time limit drops the files part
	g, _, _ = fakeGit(t, `exec sleep 5`)
	start := time.Now()
	f = run("git hangs", &BrokerMR{ReportDir: dir, Git: g, factsTimeout: 200 * time.Millisecond}, task(2, base), sock, got)
	if f == nil || f["files"] != nil || time.Since(start) > 3*time.Second {
		t.Fatalf("git hangs: %v after %v", f, time.Since(start))
	}
	// output over 64 KiB: dropped, not truncated
	g, _, _ = fakeGit(t, `i=0; while [ $i -lt 7000 ]; do printf '1\t1\tsome/file/name.go\000'; i=$((i+1)); done`)
	f = run("too big", &BrokerMR{ReportDir: dir, Git: g}, task(2, base), sock, got)
	if f == nil || f["files"] != nil {
		t.Fatalf("too big: %v", f)
	}
	// malformed output: dropped
	g, _, _ = fakeGit(t, `printf 'garbage'`)
	if f = run("garbage", &BrokerMR{ReportDir: dir, Git: g}, task(2, base), sock, got); f == nil || f["files"] != nil {
		t.Fatalf("garbage: %v", f)
	}
	// a relative git path is not run
	if f = run("relative git", &BrokerMR{ReportDir: dir, Git: "git"}, task(2, base), sock, got); f == nil || f["files"] != nil {
		t.Fatalf("relative git: %v", f)
	}
	// a report for another head: no report part; the base is not a sha and
	// there is no report base, so git is never run
	g, argsFile, _ := fakeGit(t, `printf '1\t1\ta.go\000'`)
	dir2 := t.TempDir()
	writeTaskReport(t, dir2, 3, sampleReport(base, strings.Repeat("d", 40), true))
	if f = run("stale report", &BrokerMR{ReportDir: dir2, Git: g}, task(3, "main"), sock, got); f != nil {
		t.Fatalf("stale report: %v", f)
	}
	if _, err := os.Stat(argsFile); !os.IsNotExist(err) {
		t.Fatal("git ran with a ref name as base")
	}
	// a corrupt report: no report part, files still come from git
	if err := os.WriteFile(filepath.Join(dir2, "4.json"), []byte(`{"schema_version":1,"extra":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if f = run("corrupt report", &BrokerMR{ReportDir: dir2, Git: g}, task(4, base), sock, got); f == nil || f["approved"] != nil || f["files_total"] != float64(1) {
		t.Fatalf("corrupt report: %v", f)
	}
	// a check id the broker would refuse: no checks, approval kept
	r := sampleReport(base, fakeHead, true)
	r.Checks[1].ID = "Lint Suite"
	writeTaskReport(t, dir2, 5, r)
	if f = run("bad check id", &BrokerMR{ReportDir: dir2}, task(5, base), sock, got); f == nil || f["checks"] != nil || f["approved"] != true || len(f) != 1 {
		t.Fatalf("bad check id: %v", f)
	}
	// a secret-looking check id: no checks
	r.Checks[1].ID = "sk-abcdefghijklmnop0123456"
	writeTaskReport(t, dir2, 6, r)
	if f = run("secret check id", &BrokerMR{ReportDir: dir2}, task(6, base), sock, got); f == nil || f["checks"] != nil {
		t.Fatalf("secret check id: %v", f)
	}
}

// More than 20 listable files: 20 are listed, the totals cover all.
func TestBrokerMRFactsFileCap(t *testing.T) {
	var list []numstatEntry
	for i := 0; i < 25; i++ {
		list = append(list, numstatEntry{Path: fmt.Sprintf("f%02d.go", i), Added: 1})
	}
	list = append(list, numstatEntry{Path: "../escape", Added: 1}, numstatEntry{Path: "AKIAIOSFODNN7EXAMPLE.txt", Added: 1})
	fs, ok := factFiles(list)
	if !ok || len(fs["files"].([]map[string]any)) != 20 || fs["files_total"] != int64(27) || fs["added_total"] != int64(27) {
		t.Fatalf("%v %v", fs, ok)
	}
	for _, x := range fs["files"].([]map[string]any) {
		if p := x["path"].(string); strings.Contains(p, "..") || strings.Contains(p, "AKIA") {
			t.Fatalf("listed %q", p)
		}
	}
	if _, ok := factFiles([]numstatEntry{{Path: "a", Added: 10_000_001}}); ok {
		t.Fatal("number over cap accepted")
	}
	if _, ok := factFiles([]numstatEntry{{Path: "a", Added: 6_000_000}, {Path: "b", Added: 6_000_000}}); ok {
		t.Fatal("total over cap accepted")
	}
}

// Only a valid approval (a human approved this diff) sets approved; the gate
// records an invalid one for a protected-file change nobody approved.
func TestBrokerMRFactsInvalidApprovalIsNotApproved(t *testing.T) {
	sock, got := brokerFake(t, okReply)
	dir := t.TempDir()
	r := sampleReport(strings.Repeat("b", 40), fakeHead, false)
	r.Category = rules.CategoryWeakened
	r.Approvals = []report.ApprovalState{{Hash: strings.Repeat("c", 64), Valid: false}}
	writeTaskReport(t, dir, 9, r)
	c := &BrokerMR{Client: &broker.Client{Socket: sock}, ReportDir: dir}
	if _, err := c.CreateMR(context.Background(), store.Task{ID: 9, Repo: t.TempDir(), Base: "main", Prompt: "p", HeadSHA: fakeHead, Verdict: "ok"}); err != nil {
		t.Fatal(err)
	}
	if f := got()[0]["facts"].(map[string]any); f["approved"] != false {
		t.Fatalf("facts %v", f)
	}
}

// numstat runs git only with two 40-hex commits and an absolute repo.
func TestNumstatRefusesNonSHAArguments(t *testing.T) {
	g, argsFile, _ := fakeGit(t, `printf '1\t1\ta.go\000'`)
	b := &BrokerMR{Git: g}
	sha := strings.Repeat("b", 40)
	for _, c := range [][3]string{{t.TempDir(), "main", fakeHead}, {t.TempDir(), "--output=/tmp/x", fakeHead}, {t.TempDir(), sha, "HEAD"}, {"relative", sha, fakeHead}} {
		if _, ok := b.numstat(context.Background(), c[0], c[1], c[2]); ok {
			t.Fatalf("%v accepted", c)
		}
	}
	if _, err := os.Stat(argsFile); !os.IsNotExist(err) {
		t.Fatal("git ran")
	}
	if l, ok := b.numstat(context.Background(), t.TempDir(), sha, fakeHead); !ok || len(l) != 1 {
		t.Fatalf("control: %v %v", l, ok)
	}
}
