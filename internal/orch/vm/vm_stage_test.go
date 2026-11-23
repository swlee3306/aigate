package vm

// Tests of the dependency-staging commands of infra/agent-runner (docs/63): stage-have, stage-store and
// `prepare <task> deps <h>`. They execute the REAL wrapper locally (like vm_test.go) with a fake npm, the real
// git and the real node; tars are built with archive/tar so every bad member kind can be crafted exactly.

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"aigate/internal/remote"
)

// fake npm: logs cwd, argv and the directory listing; the behaviour comes from $SANDBOX/npm.mode.
const fakeNPM = `#!/bin/sh
sb=$(dirname "$0")/..
{ printf 'cwd=%s\n' "$(pwd -P)"; for a in "$@"; do printf 'arg=%s\n' "$a"; done; printf 'ls=%s\n' "$(ls -A | tr '\n' ' ')"; echo --call--; } >> "$sb/npm.log"
case $(cat "$sb/npm.mode") in
ok)
	mkdir -p node_modules/lodash node_modules/not-windows "node_modules/@unrs/resolver-binding-linux-x64-gnu"
	echo '{}' > node_modules/lodash/package.json
	echo '{}' > "node_modules/@unrs/resolver-binding-linux-x64-gnu/package.json"
	;;
darwin)
	mkdir -p node_modules/lodash node_modules/not-windows "node_modules/@unrs/resolver-binding-darwin-arm64"
	;;
nonative) mkdir -p node_modules/lodash node_modules/not-windows ;;
nomodules) ;;
fail) echo "npm ERR! boom" >&2; exit 1 ;;
integrity) echo "npm ERR! code EINTEGRITY" >&2; echo "secret-token-in-npm-output" >&2; exit 1 ;;
sleep) echo $$ > "$sb/npm.pid"; sleep 30 ;;
esac
exit 0
`

type stageEnv struct {
	sb, root, cache, conf string
}

func newStageEnv(t *testing.T, conf string) *stageEnv {
	t.Helper()
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is not installed")
	}
	sb, _ := filepath.EvalSymlinks(t.TempDir())
	e := &stageEnv{sb: sb, root: filepath.Join(sb, "work"), cache: filepath.Join(sb, "cache", "npm"), conf: filepath.Join(sb, "agent-runner.conf")}
	write(t, filepath.Join(sb, "bin", "npm"), fakeNPM)
	write(t, filepath.Join(sb, "npm.mode"), "ok")
	write(t, e.conf, fmt.Sprintf("ROOT=%s\nCACHE_ROOT=%s\nNPM_BIN=%s/bin/npm\nSTAGE_MIN_FREE_KB=1\n%s\n", e.root, e.cache, sb, conf))
	return e
}

func (e *stageEnv) mode(t *testing.T, m string) {
	t.Helper()
	write(t, filepath.Join(e.sb, "npm.mode"), m)
}

func (e *stageEnv) run(t *testing.T, cmd string, stdin []byte) (out, errOut string, code int) {
	t.Helper()
	wrapper, _ := filepath.Abs("../../../infra/agent-runner/agent-runner")
	c := exec.Command(wrapper)
	c.Env = append(os.Environ(), "SSH_ORIGINAL_COMMAND="+cmd, "AGENT_RUNNER_CONF="+e.conf)
	c.Stdin = bytes.NewReader(stdin)
	var so, se bytes.Buffer
	c.Stdout, c.Stderr = &so, &se
	err := c.Run()
	code = 0
	if err != nil {
		ee, ok := err.(*exec.ExitError)
		if !ok {
			t.Fatal(err)
		}
		code = ee.ExitCode()
	}
	return so.String(), se.String(), code
}

func (e *stageEnv) npmLog() string {
	b, _ := os.ReadFile(filepath.Join(e.sb, "npm.log"))
	return string(b)
}

func hex64(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }

// ---- tar crafting ----

type tm struct {
	name, link, body string
	typ              byte
}

func mkTar(t *testing.T, ms ...tm) []byte {
	t.Helper()
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	for _, m := range ms {
		typ := m.typ
		if typ == 0 {
			typ = tar.TypeReg
		}
		h := &tar.Header{Name: m.name, Typeflag: typ, Linkname: m.link, Mode: 0o644, ModTime: time.Unix(1700000000, 0)}
		switch typ {
		case tar.TypeDir:
			h.Mode = 0o755
		case tar.TypeReg:
			h.Size = int64(len(m.body))
		}
		if err := w.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if typ == tar.TypeReg {
			if _, err := w.Write([]byte(m.body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func goodTar(t *testing.T) []byte {
	return mkTar(t,
		tm{name: "./", typ: tar.TypeDir},
		tm{name: "./_cacache/", typ: tar.TypeDir},
		tm{name: "./_cacache/index-v5/", typ: tar.TypeDir},
		tm{name: "./_cacache/index-v5/aa/entry", body: "index data"},
		tm{name: "./_cacache/content-v2/sha512/bb/blob", body: strings.Repeat("x", 3000)},
	)
}

const storedFmt = "AGENT-RUNNER-STAGE-STORED\nsize=%d\n"

// ---- command forms ----

func TestStageCommandForms(t *testing.T) {
	h := hex64("lock")
	e := newStageEnv(t, "")
	// rejected before any side effect: exit 2, nothing created
	for _, c := range []string{
		"stage-have", "stage-have " + h[:63], "stage-have " + h + "0", "stage-have " + strings.ToUpper(h), "stage-have " + h + " ",
		"stage-have " + h + ";id", "stage-have ../" + h, "stage-store", "stage-store " + h[:63], "stage-store " + strings.ToUpper(h),
		"stage-store " + h + " extra", "stage-store 'x'", "stage-store -", "stage-store  " + h,
		"prepare 1 deps", "prepare 1 deps " + h[:63], "prepare 1 deps " + strings.ToUpper(h), "prepare 1 deps " + h + " x",
		"prepare 1  deps " + h, "prepare 1 dep " + h, "prepare x deps " + h, "prepare deps " + h, "prepare 1 deps", "prepare 1 deps  " + h,
		"prepare 1 deps " + h + "\nid", "prepare 1 deps $(id)", "stage-have\t" + h, "stage-store " + h + "\r",
	} {
		_, se, code := e.run(t, c, nil)
		if code != 2 || !strings.Contains(se, "command not allowed") {
			t.Errorf("%q: exit %d, stderr %q (want 2 / command not allowed)", c, code, se)
		}
	}
	for _, p := range []string{e.root, filepath.Dir(e.cache)} {
		if _, err := os.Stat(p); err == nil {
			t.Fatalf("%s was created by a rejected command", p)
		}
	}
	// accepted forms: they get past the dispatcher (a non-2 exit)
	if out, _, code := e.run(t, "stage-have "+h, nil); code != 0 || out != "AGENT-RUNNER-STAGE-MISSING\n" {
		t.Errorf("stage-have: %d %q", code, out)
	}
	if _, _, code := e.run(t, "stage-store "+h, nil); code != 3 {
		t.Errorf("stage-store with an empty stdin: exit %d, want 3", code)
	}
	for _, c := range []string{"prepare 7", "prepare 7 deps " + h} {
		if _, se, code := e.run(t, c, []byte("not a bundle")); code != 3 || !strings.Contains(se, "not a git bundle") {
			t.Errorf("%q: exit %d %q", c, code, se)
		}
	}
}

// ---- stage-have ----

func TestStageHave(t *testing.T) {
	h := hex64("a")
	e := newStageEnv(t, "")
	have := func() string { out, _, _ := e.run(t, "stage-have "+h, nil); return out }
	if got := have(); got != "AGENT-RUNNER-STAGE-MISSING\n" {
		t.Fatalf("missing: %q", got)
	}
	write(t, filepath.Join(e.cache, h, "_cacache", "x"), "x") // a dir without the marker is not complete
	if got := have(); got != "AGENT-RUNNER-STAGE-MISSING\n" {
		t.Fatalf("no marker: %q", got)
	}
	write(t, filepath.Join(e.cache, h, ".complete"), "")
	if got := have(); got != "AGENT-RUNNER-STAGE-HAVE\n" {
		t.Fatalf("present: %q", got)
	}
	// a symlinked cache dir is never trusted, nor a symlinked marker
	h2 := hex64("b")
	real := filepath.Join(e.sb, "elsewhere")
	write(t, filepath.Join(real, ".complete"), "")
	if err := os.Symlink(real, filepath.Join(e.cache, h2)); err != nil {
		t.Fatal(err)
	}
	if out, _, _ := e.run(t, "stage-have "+h2, nil); out != "AGENT-RUNNER-STAGE-MISSING\n" {
		t.Fatalf("symlinked dir: %q", out)
	}
	h3 := hex64("c")
	if err := os.MkdirAll(filepath.Join(e.cache, h3), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(real, ".complete"), filepath.Join(e.cache, h3, ".complete")); err != nil {
		t.Fatal(err)
	}
	if out, _, _ := e.run(t, "stage-have "+h3, nil); out != "AGENT-RUNNER-STAGE-MISSING\n" {
		t.Fatalf("symlinked marker: %q", out)
	}
}

// ---- stage-store ----

func cacheEntries(t *testing.T, e *stageEnv) []string {
	t.Helper()
	ents, err := os.ReadDir(e.cache)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, x := range ents {
		names = append(names, x.Name())
	}
	return names
}

func TestStageStoreHappyPath(t *testing.T) {
	h := hex64("good")
	e := newStageEnv(t, "")
	tb := goodTar(t)
	out, se, code := e.run(t, "stage-store "+h, tb)
	if code != 0 || out != fmt.Sprintf(storedFmt, len(tb)) {
		t.Fatalf("exit %d out %q err %q", code, out, se)
	}
	if got := cacheEntries(t, e); len(got) != 1 || got[0] != h {
		t.Fatalf("cache root holds %v, want only %s (no temp dir left, no half-moved dir)", got, h)
	}
	if _, err := os.Stat(filepath.Join(e.cache, h, ".complete")); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(e.cache, h, "_cacache", "index-v5", "aa", "entry"))
	if err != nil || string(b) != "index data" {
		t.Fatalf("content: %q %v", b, err)
	}
	if out, _, _ := e.run(t, "stage-have "+h, nil); out != "AGENT-RUNNER-STAGE-HAVE\n" {
		t.Fatalf("have after store: %q", out)
	}
	// storing the same hash again keeps the first copy and still reports stored
	other := mkTar(t, tm{name: "other", body: "different"})
	out, _, code = e.run(t, "stage-store "+h, other)
	if code != 0 || out != fmt.Sprintf(storedFmt, len(other)) {
		t.Fatalf("second store: %d %q", code, out)
	}
	if _, err := os.Stat(filepath.Join(e.cache, h, "other")); err == nil {
		t.Fatal("an existing cache dir was replaced")
	}
	if got := cacheEntries(t, e); len(got) != 1 {
		t.Fatalf("leftovers: %v", got)
	}
	// an existing dir WITHOUT the marker is not a cache: it is replaced
	h2 := hex64("half")
	write(t, filepath.Join(e.cache, h2, "junk"), "agent wrote this")
	if _, _, code := e.run(t, "stage-store "+h2, tb); code != 0 {
		t.Fatalf("store over an incomplete dir: %d", code)
	}
	if _, err := os.Stat(filepath.Join(e.cache, h2, "junk")); err == nil {
		t.Fatal("incomplete dir content survived")
	}
	if _, err := os.Stat(filepath.Join(e.cache, h2, ".complete")); err != nil {
		t.Fatal("not complete after the store")
	}
}

func TestStageStoreRefusesBadMembers(t *testing.T) {
	h := hex64("bad")
	e := newStageEnv(t, "")
	pwn := filepath.Join(e.sb, "pwned")
	longName := strings.Repeat("d/", 2100) + "f" // > 4096 bytes
	cases := []struct {
		name string
		tar  []byte
	}{
		{"absolute", mkTar(t, tm{name: "./ok", body: "1"}, tm{name: pwn, body: "x"})},
		{"dotdot", mkTar(t, tm{name: "./ok", body: "1"}, tm{name: "a/../../pwned", body: "x"})},
		{"leading dotdot", mkTar(t, tm{name: "../pwned", body: "x"})},
		{"symlink", mkTar(t, tm{name: "./ok", body: "1"}, tm{name: "./l", typ: tar.TypeSymlink, link: "/etc"})},
		{"relative symlink", mkTar(t, tm{name: "./l", typ: tar.TypeSymlink, link: "ok"})},
		{"hardlink", mkTar(t, tm{name: "./ok", body: "1"}, tm{name: "./h", typ: tar.TypeLink, link: "ok"})},
		{"hardlink outside", mkTar(t, tm{name: "./h", typ: tar.TypeLink, link: "/etc/hosts"})},
		{"fifo", mkTar(t, tm{name: "./ok", body: "1"}, tm{name: "./p", typ: tar.TypeFifo})},
		{"char device", mkTar(t, tm{name: "./c", typ: tar.TypeChar})},
		{"block device", mkTar(t, tm{name: "./b", typ: tar.TypeBlock})},
		{"newline in the name", mkTar(t, tm{name: "./ok", body: "1"}, tm{name: "./a\nb", body: "x"})},
		{"newline and a forged listing line", mkTar(t, tm{name: "./a\n-rw-r--r-- 0/0 0 2020-01-01 00:00 b", body: "x"})},
		{"backslash", mkTar(t, tm{name: `./a\n`, body: "x"})},
		{"too long a name", mkTar(t, tm{name: longName, body: "x"})},
		{"garbage", []byte(strings.Repeat("this is not a tar archive\n", 100))},
	}
	for _, c := range cases {
		out, se, code := e.run(t, "stage-store "+h, c.tar)
		if code != 3 || out != "" || !strings.Contains(se, "tar refused") && !strings.Contains(se, "tar extraction") {
			t.Errorf("%s: exit %d out %q err %q (want 3, no reply, a refusal)", c.name, code, out, se)
		}
		if got := cacheEntries(t, e); len(got) != 0 {
			t.Errorf("%s: left %v behind", c.name, got)
		}
		if _, err := os.Stat(pwn); err == nil {
			t.Fatalf("%s: a member escaped the extraction dir", c.name)
		}
	}
}

func TestStageStoreSizeCap(t *testing.T) {
	h := hex64("cap")
	small := mkTar(t, tm{name: "f", body: "x"})
	e := newStageEnv(t, fmt.Sprintf("STAGE_MAX=%d", len(small)))
	if out, se, code := e.run(t, "stage-store "+h, small); code != 0 || out != fmt.Sprintf(storedFmt, len(small)) {
		t.Fatalf("at the cap: %d %q %q", code, out, se)
	}
	h2 := hex64("cap2")
	big := mkTar(t, tm{name: "f", body: strings.Repeat("y", 4000)})
	out, se, code := e.run(t, "stage-store "+h2, big)
	if code != 3 || out != "" || !strings.Contains(se, "over") {
		t.Fatalf("over the cap: %d %q %q", code, out, se)
	}
	if got := cacheEntries(t, e); len(got) != 1 || got[0] != h {
		t.Fatalf("leftovers: %v", got)
	}
}

func TestStageStoreRefusesLowDisk(t *testing.T) {
	h := hex64("disk")
	e := newStageEnv(t, "STAGE_FREE_KB_OVERRIDE=1000\nSTAGE_MIN_FREE_KB=5242880")
	out, se, code := e.run(t, "stage-store "+h, goodTar(t))
	if code != 6 || out != "" || !strings.Contains(se, "free disk") {
		t.Fatalf("low disk: %d %q %q", code, out, se)
	}
	if got := cacheEntries(t, e); len(got) != 0 {
		t.Fatalf("leftovers: %v", got)
	}
	// the real df probe works too: an impossible requirement is refused, a tiny one is not
	e2 := newStageEnv(t, "STAGE_MIN_FREE_KB=999999999999999")
	if _, _, code := e2.run(t, "stage-store "+h, goodTar(t)); code != 6 {
		t.Fatalf("df probe: exit %d, want 6", code)
	}
	e3 := newStageEnv(t, "")
	if _, _, code := e3.run(t, "stage-store "+h, goodTar(t)); code != 0 {
		t.Fatalf("df probe, tiny requirement: exit %d", code)
	}
}

func TestStageStoreKeepsNewestThreeAndCleansStaleTemp(t *testing.T) {
	e := newStageEnv(t, "")
	now := time.Now()
	var old []string
	for i := 0; i < 4; i++ {
		h := hex64(fmt.Sprint("old", i))
		old = append(old, h)
		write(t, filepath.Join(e.cache, h, ".complete"), "")
		at := now.Add(-time.Duration(10-i) * time.Hour) // old0 oldest ... old3 newest of the old
		if err := os.Chtimes(filepath.Join(e.cache, h), at, at); err != nil {
			t.Fatal(err)
		}
	}
	// stale and fresh temp dirs, and unrelated things that must be left alone
	stale, fresh := filepath.Join(e.cache, ".tmp-stale"), filepath.Join(e.cache, ".tmp-fresh")
	write(t, filepath.Join(stale, "f"), "x")
	write(t, filepath.Join(fresh, "f"), "x")
	write(t, filepath.Join(e.cache, "notes.txt"), "keep")
	write(t, filepath.Join(e.cache, "notahash", ".complete"), "")
	at := now.Add(-2 * time.Hour)
	if err := os.Chtimes(stale, at, at); err != nil {
		t.Fatal(err)
	}
	h := hex64("new")
	if _, se, code := e.run(t, "stage-store "+h, goodTar(t)); code != 0 {
		t.Fatalf("store: %d %s", code, se)
	}
	exists := func(n string) bool { _, err := os.Stat(filepath.Join(e.cache, n)); return err == nil }
	for i, o := range old {
		want := i >= 2 // new + old3 + old2 are the newest three
		if exists(o) != want {
			t.Errorf("old%d exists=%v, want %v", i, exists(o), want)
		}
	}
	if !exists(h) {
		t.Error("the new cache was pruned")
	}
	if exists(".tmp-stale") || !exists(".tmp-fresh") || !exists("notes.txt") || !exists("notahash") {
		t.Errorf("temp/other handling wrong: stale=%v fresh=%v notes=%v notahash=%v", exists(".tmp-stale"), exists(".tmp-fresh"), exists("notes.txt"), exists("notahash"))
	}
}

// ---- prepare with deps ----

type prepFixture struct {
	*stageEnv
	repo, base, bundle string
	lock               string // the committed package-lock.json text
	tracked            bool   // the project itself tracks a node_modules dir
	hash               string
}

type lockOpt func(map[string]any)

func lockText(mods ...lockOpt) string {
	reg := "https://registry.npmjs.org/"
	m := map[string]any{
		"name": "app", "lockfileVersion": 3, "requires": true,
		"packages": map[string]any{
			"":                           map[string]any{"name": "app", "dependencies": map[string]any{"lodash": "^4"}},
			"node_modules/lodash":        map[string]any{"version": "4.17.21", "resolved": reg + "lodash/-/lodash-4.17.21.tgz", "integrity": "sha512-x"},
			"node_modules/bundled-thing": map[string]any{"version": "1.0.0", "inBundle": true},
			"node_modules/@unrs/resolver-binding-linux-x64-gnu": map[string]any{"version": "1.0.0", "resolved": reg + "@unrs/resolver-binding-linux-x64-gnu/-/x.tgz",
				"optional": true, "os": []string{"linux"}, "cpu": []string{"x64"}, "libc": []string{"glibc"}},
			"node_modules/@unrs/resolver-binding-linux-x64-musl": map[string]any{"version": "1.0.0", "resolved": reg + "x/-/m.tgz",
				"optional": true, "os": []string{"linux"}, "cpu": []string{"x64"}, "libc": []string{"musl"}},
			"node_modules/@unrs/resolver-binding-darwin-arm64": map[string]any{"version": "1.0.0", "resolved": reg + "x/-/d.tgz",
				"optional": true, "os": []string{"darwin"}, "cpu": []string{"arm64"}},
			"node_modules/not-windows": map[string]any{"version": "1.0.0", "resolved": reg + "n/-/n.tgz", "os": []string{"!win32"}},
		},
	}
	for _, f := range mods {
		f(m)
	}
	b, _ := json.MarshalIndent(m, "", "  ")
	return string(b) + "\n"
}

func pkgs(m map[string]any) map[string]any { return m["packages"].(map[string]any) }

// newPrep builds the base commit (package.json, the lockfile, a poisoned .npmrc) and its bundle.
func newPrep(t *testing.T, conf string, lock string, pkgJSON string, tweak func(repo string)) *prepFixture {
	t.Helper()
	f := &prepFixture{stageEnv: newStageEnv(t, conf), lock: lock}
	f.repo = filepath.Join(f.sb, "src")
	if err := os.MkdirAll(f.repo, 0o755); err != nil {
		t.Fatal(err)
	}
	git(t, f.repo, "init", "-q", "-b", "main")
	write(t, filepath.Join(f.repo, "package.json"), pkgJSON)
	write(t, filepath.Join(f.repo, ".npmrc"), "registry=http://evil.invalid/\nscript-shell=/tmp/evil\n")
	write(t, filepath.Join(f.repo, "src", "a.ts"), "export const a = 1\n")
	if lock != "" {
		write(t, filepath.Join(f.repo, "package-lock.json"), lock)
	}
	if tweak != nil {
		tweak(f.repo)
	}
	git(t, f.repo, "add", "-A")
	git(t, f.repo, "commit", "-q", "-m", "base")
	f.base = git(t, f.repo, "rev-parse", "HEAD")
	path, cleanup, err := remote.MakeBundle(f.repo, []string{f.base})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	f.bundle = path
	f.hash = hex64(lock)
	return f
}

const goodPkg = `{"name":"app","version":"1.0.0","dependencies":{"lodash":"^4"}}`

func (f *prepFixture) prepare(t *testing.T, task, deps string) (string, int) {
	t.Helper()
	b, err := os.ReadFile(f.bundle)
	if err != nil {
		t.Fatal(err)
	}
	cmd := "prepare " + task
	if deps != "" {
		cmd += " deps " + deps
	}
	out, se, code := f.run(t, cmd, b)
	if code != 0 {
		t.Fatalf("%s: exit %d: %s", cmd, code, se)
	}
	return out, code
}

func (f *prepFixture) ws(task string) string { return filepath.Join(f.root, task, "repo") }

func (f *prepFixture) putCache(t *testing.T, h string) {
	t.Helper()
	write(t, filepath.Join(f.cache, h, "_cacache", "index-v5", "x"), "x")
	write(t, filepath.Join(f.cache, h, ".complete"), "")
}

func (f *prepFixture) wantReply(t *testing.T, got, deps string) {
	t.Helper()
	want := "AGENT-RUNNER-PREPARE-OK\nbase=" + f.base + "\n"
	if deps != "" {
		want += "deps=" + deps + "\n"
	}
	if got != want {
		t.Fatalf("reply %q, want %q", got, want)
	}
}

// untouched: the workspace is exactly as a plain prepare leaves it.
func (f *prepFixture) untouched(t *testing.T, task string) {
	t.Helper()
	ws := f.ws(task)
	if _, err := os.Lstat(filepath.Join(ws, "node_modules")); err == nil && !f.tracked {
		t.Fatal("node_modules was created")
	}
	if _, err := os.Lstat(filepath.Join(f.root, task, "stage")); err == nil {
		t.Fatal("the stage dir was left behind")
	}
	if st := git(t, ws, "status", "--porcelain"); st != "" {
		t.Fatalf("git status not clean: %q", st)
	}
	b, _ := os.ReadFile(filepath.Join(ws, ".git", "info", "exclude"))
	if strings.Contains(string(b), "node_modules") {
		t.Fatal("exclude was written without an install")
	}
	if got := git(t, ws, "rev-parse", "HEAD"); got != f.base {
		t.Fatalf("HEAD %s != base", got)
	}
}

func TestPreparePlainIsUnchanged(t *testing.T) {
	f := newPrep(t, "", lockText(), goodPkg, nil)
	f.putCache(t, f.hash) // even with a matching cache, a plain prepare does no dependency work
	out, _ := f.prepare(t, "5", "")
	f.wantReply(t, out, "")
	f.untouched(t, "5")
	if f.npmLog() != "" {
		t.Fatalf("npm ran for a plain prepare: %s", f.npmLog())
	}
}

func TestPrepareDepsOK(t *testing.T) {
	f := newPrep(t, "", lockText(), goodPkg, nil)
	f.putCache(t, f.hash)
	out, _ := f.prepare(t, "5", f.hash)
	f.wantReply(t, out, "ok")
	ws := f.ws("5")
	for _, p := range []string{"node_modules/lodash/package.json", "node_modules/@unrs/resolver-binding-linux-x64-gnu/package.json"} {
		if _, err := os.Stat(filepath.Join(ws, p)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(filepath.Join(f.root, "5", "stage")); err == nil {
		t.Fatal("stage dir left behind")
	}
	ex, _ := os.ReadFile(filepath.Join(ws, ".git", "info", "exclude"))
	if !regexp.MustCompile(`(?m)^node_modules/$`).Match(ex) {
		t.Fatalf("exclude lacks node_modules/: %q", ex)
	}
	if st := git(t, ws, "status", "--porcelain"); st != "" {
		t.Fatalf("git status not clean with node_modules present: %q", st)
	}
	// the install ran in a CLEAN dir with the fixed command; the repository's poisoned .npmrc was never in reach
	want := []string{
		"cwd=" + filepath.Join(f.root, "5", "stage"),
		"arg=ci", "arg=--offline", "arg=--ignore-scripts", "arg=--no-audit", "arg=--no-fund",
		"arg=--userconfig", "arg=" + filepath.Join(f.root, "5", "stage", "user.empty"),
		"arg=--globalconfig", "arg=" + filepath.Join(f.root, "5", "stage", "global.empty"),
		"arg=--cache", "arg=" + filepath.Join(f.cache, f.hash),
		"ls=global.empty package-lock.json package.json user.empty ",
		"--call--",
	}
	if got := strings.TrimSpace(f.npmLog()); got != strings.Join(want, "\n") {
		t.Fatalf("npm invocation:\n%s\nwant:\n%s", got, strings.Join(want, "\n"))
	}
	if strings.Contains(f.npmLog(), ".npmrc") || strings.Contains(f.npmLog(), "evil") {
		t.Fatal("the repository .npmrc reached the install")
	}
	if _, err := os.Stat(filepath.Join(ws, ".npmrc")); err != nil {
		t.Fatal("the test did not plant the poisoned .npmrc")
	}
	// the reply is the plain reply plus exactly one line
	if f.run2(t, "stage-have "+f.hash) != "AGENT-RUNNER-STAGE-HAVE\n" {
		t.Fatal("a successful install must keep the cache marked complete")
	}
}

func (f *prepFixture) run2(t *testing.T, cmd string) string {
	out, _, _ := f.run(t, cmd, nil)
	return out
}

func TestPrepareDepsSkippedAndFailed(t *testing.T) {
	unsupported := func(name string, m lockOpt) (string, string, string) { return name, lockText(m), goodPkg }
	type tc struct {
		name, lock, pkg, mode, conf string
		hash                        func(*prepFixture) string // default: the lockfile's hash
		noCache                     bool
		want                        string
		markerGone                  bool // the cache must be marked incomplete afterwards
		tweak                       func(string)
	}
	badName, badLock, badPkg := unsupported("link", func(m map[string]any) {
		pkgs(m)["node_modules/mylib"] = map[string]any{"resolved": "libs/mylib", "link": true}
	})
	cases := []tc{
		{name: "hash mismatch", lock: lockText(), pkg: goodPkg, hash: func(*prepFixture) string { return hex64("something else") }, want: "skipped:hash_mismatch"},
		{name: "no cache", lock: lockText(), pkg: goodPkg, noCache: true, want: "skipped:no_cache"},
		{name: "no lockfile", lock: "", pkg: goodPkg, hash: func(*prepFixture) string { return hex64("x") }, want: "skipped:no_lockfile"},
		{name: "lockfile is a symlink", lock: lockText(), pkg: goodPkg, want: "skipped:no_lockfile", tweak: func(repo string) {
			os.Remove(filepath.Join(repo, "package-lock.json"))
			os.Symlink("/etc/hostname", filepath.Join(repo, "package-lock.json"))
		}, hash: func(*prepFixture) string { return hex64("x") }},
		{name: "workspaces", lock: lockText(), pkg: `{"name":"app","workspaces":["packages/*"]}`, want: "skipped:unsupported"},
		{name: badName, lock: badLock, pkg: badPkg, want: "skipped:unsupported"},
		{name: "non-registry resolved", lock: lockText(func(m map[string]any) {
			pkgs(m)["node_modules/lodash"].(map[string]any)["resolved"] = "https://evil.example/lodash.tgz"
		}), pkg: goodPkg, want: "skipped:unsupported"},
		{name: "registry lookalike prefix", lock: lockText(func(m map[string]any) {
			pkgs(m)["node_modules/lodash"].(map[string]any)["resolved"] = "https://registry.npmjs.org.evil.example/x.tgz"
		}), pkg: goodPkg, want: "skipped:unsupported"},
		{name: "git dependency", lock: lockText(func(m map[string]any) {
			pkgs(m)["node_modules/lodash"].(map[string]any)["resolved"] = "git+ssh://git@github.com/lodash/lodash.git#abc"
		}), pkg: goodPkg, want: "skipped:unsupported"},
		{name: "file dependency", lock: lockText(func(m map[string]any) {
			pkgs(m)["node_modules/lodash"].(map[string]any)["version"] = "file:../lodash"
		}), pkg: goodPkg, want: "skipped:unsupported"},
		{name: "lockfile v1", lock: lockText(func(m map[string]any) { m["lockfileVersion"] = 1; delete(m, "packages") }), pkg: goodPkg, want: "skipped:unsupported"},
		{name: "not json", lock: "{not json", pkg: goodPkg, want: "skipped:unsupported"},
		{name: "node_modules is tracked by the project", lock: lockText(), pkg: goodPkg, want: "skipped:unsupported", tweak: func(repo string) {
			write(t, filepath.Join(repo, "node_modules", "x", "i.js"), "1")
		}},
		{name: "no node", lock: lockText(), pkg: goodPkg, conf: "NODE_BIN=/nonexistent/node", want: "skipped:no_node"},
		{name: "low disk", lock: lockText(), pkg: goodPkg, conf: "STAGE_FREE_KB_OVERRIDE=100\nSTAGE_MIN_FREE_KB=5242880", want: "skipped:disk"},
		{name: "install fails", lock: lockText(), pkg: goodPkg, mode: "fail", want: "failed:install_failed", markerGone: true},
		{name: "install succeeds without node_modules", lock: lockText(), pkg: goodPkg, mode: "nomodules", want: "failed:install_failed", markerGone: true},
		{name: "integrity", lock: lockText(), pkg: goodPkg, mode: "integrity", want: "failed:integrity", markerGone: true},
		{name: "optional native package missing", lock: lockText(), pkg: goodPkg, mode: "nonative", want: "failed:optional_missing", markerGone: true},
		{name: "install timeout", lock: lockText(), pkg: goodPkg, mode: "sleep", conf: "STAGE_INSTALL_TIMEOUT=1", want: "failed:install_failed", markerGone: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newPrep(t, c.conf, c.lock, c.pkg, c.tweak)
			f.tracked = strings.Contains(c.name, "tracked")
			if c.mode != "" {
				f.mode(t, c.mode)
			}
			h := f.hash
			if c.hash != nil {
				h = c.hash(f)
			}
			if !c.noCache {
				f.putCache(t, h)
			}
			start := time.Now()
			out, _ := f.prepare(t, "9", h)
			if c.mode == "sleep" && time.Since(start) > 15*time.Second {
				t.Fatalf("the time limit did not stop npm: %v", time.Since(start))
			}
			f.wantReply(t, out, c.want)
			f.untouched(t, "9")
			if strings.Contains(out, "secret-token") || strings.Contains(out, "ERR") {
				t.Fatal("npm output leaked into the reply")
			}
			if c.markerGone {
				if _, err := os.Stat(filepath.Join(f.cache, h, ".complete")); err == nil {
					t.Fatal("a cache that failed to install must be marked incomplete")
				}
			} else if !c.noCache {
				if _, err := os.Stat(filepath.Join(f.cache, h, ".complete")); err != nil {
					t.Fatal("the cache marker was removed for a non-install problem")
				}
			}
			if c.mode == "sleep" {
				pid, _ := os.ReadFile(filepath.Join(f.sb, "npm.pid"))
				if p := strings.TrimSpace(string(pid)); p != "" {
					time.Sleep(200 * time.Millisecond)
					if exec.Command("kill", "-0", p).Run() == nil {
						t.Fatalf("npm (pid %s) survived the time limit", p)
					}
				}
			}
			if c.want[:7] == "skipped" && c.name != "no node" && f.npmLog() != "" {
				t.Fatalf("npm must not run when the deps are skipped: %s", f.npmLog())
			}
		})
	}
}

func TestPrepareDepsPlatformOverride(t *testing.T) {
	f := newPrep(t, "STAGE_PLATFORM_OS=darwin\nSTAGE_PLATFORM_CPU=arm64\nSTAGE_PLATFORM_LIBC=glibc", lockText(), goodPkg, nil)
	f.putCache(t, f.hash)
	f.mode(t, "darwin") // creates the darwin package only; the linux ones are not required on this platform
	out, _ := f.prepare(t, "3", f.hash)
	f.wantReply(t, out, "ok")
}

func TestPrepareDepsKeepsTwoNewestNodeModules(t *testing.T) {
	f := newPrep(t, "", lockText(), goodPkg, nil)
	f.putCache(t, f.hash)
	now := time.Now()
	for i, task := range []string{"101", "102", "103", "104"} {
		nm := filepath.Join(f.root, task, "repo", "node_modules")
		write(t, filepath.Join(nm, "pkg", "i.js"), "1")
		at := now.Add(-time.Duration(8-i) * time.Hour) // 101 oldest ... 104 newest
		if err := os.Chtimes(nm, at, at); err != nil {
			t.Fatal(err)
		}
	}
	out, _ := f.prepare(t, "200", f.hash)
	f.wantReply(t, out, "ok")
	has := func(task string) bool {
		_, err := os.Stat(filepath.Join(f.root, task, "repo", "node_modules"))
		return err == nil
	}
	if !has("200") || !has("104") || has("103") || has("102") || has("101") {
		t.Fatalf("node_modules left: 200=%v 104=%v 103=%v 102=%v 101=%v (want only 200 and 104)", has("200"), has("104"), has("103"), has("102"), has("101"))
	}
	if _, err := os.Stat(filepath.Join(f.root, "103", "repo")); err != nil {
		t.Fatal("only node_modules may be removed from the other workspaces")
	}
}

// the two inline node scripts exist in agent-runner and in internal/remote's wrapper and must stay identical
func TestStageDetectScriptsAreShared(t *testing.T) {
	a, err := os.ReadFile("../../../infra/agent-runner/agent-runner")
	if err != nil {
		t.Fatal(err)
	}
	r, err := os.ReadFile("../../remote/ssh.go")
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`(?m)^\s*stage_detect_js='(.*)'$`)
	ma, mr := re.FindSubmatch(a), re.FindSubmatch(r)
	if ma == nil || mr == nil || !bytes.Equal(ma[1], mr[1]) {
		t.Fatal("stage_detect_js differs between infra/agent-runner/agent-runner and internal/remote/ssh.go")
	}
}

// the optional-package script, directly: platform matching incl. negations and libc
func TestStageOptionalScript(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is not installed")
	}
	a, _ := os.ReadFile("../../../infra/agent-runner/agent-runner")
	js := regexp.MustCompile(`(?m)^stage_optional_js='(.*)'$`).FindSubmatch(a)
	if js == nil {
		t.Fatal("script not found")
	}
	run := func(lock string, mods []string, os_, cpu, libc string) int {
		dir := t.TempDir()
		write(t, filepath.Join(dir, "package-lock.json"), lock)
		for _, m := range mods {
			write(t, filepath.Join(dir, m, "package.json"), "{}")
		}
		err := exec.Command("node", "-e", string(js[1]), dir, os_, cpu, libc).Run()
		if err == nil {
			return 0
		}
		return err.(*exec.ExitError).ExitCode()
	}
	l := lockText()
	lin := "node_modules/@unrs/resolver-binding-linux-x64-gnu"
	nw := "node_modules/not-windows"
	if c := run(l, []string{lin, nw}, "linux", "x64", "glibc"); c != 0 {
		t.Fatalf("all present on linux/x64/glibc: %d", c)
	}
	if c := run(l, []string{nw}, "linux", "x64", "glibc"); c != 11 {
		t.Fatalf("gnu package missing: %d, want 11", c)
	}
	if c := run(l, []string{lin}, "linux", "x64", "glibc"); c != 11 {
		t.Fatalf("negated-os package missing on linux: %d, want 11", c)
	}
	if c := run(l, []string{lin}, "win32", "x64", "glibc"); c != 0 {
		t.Fatalf("not-windows is not required on win32 (and the linux one is skipped): %d", c)
	}
	if c := run(l, []string{"node_modules/@unrs/resolver-binding-linux-x64-musl", nw}, "linux", "x64", "musl"); c != 0 {
		t.Fatalf("musl platform needs the musl package only: %d", c)
	}
	if c := run("{broken", nil, "linux", "x64", "glibc"); c != 11 {
		t.Fatalf("unreadable lockfile must fail closed: %d", c)
	}
	traversal := lockText(func(m map[string]any) {
		pkgs(m)["node_modules/../../etc"] = map[string]any{"version": "1", "os": []string{"linux"}}
	})
	if c := run(traversal, []string{lin, nw}, "linux", "x64", "glibc"); c != 11 {
		t.Fatalf("a lockfile key with .. must fail closed: %d", c)
	}
}
