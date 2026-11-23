package remote

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// ---- the pure frame parser ----

const goodLock = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func parse(t *testing.T, in string, max int64) (string, int64, string, error) {
	t.Helper()
	var w bytes.Buffer
	lock, size, err := ParseStageStream(strings.NewReader(in), &w, max)
	return lock, size, w.String(), err
}

func TestParseStageStream(t *testing.T) {
	frame := func(lock, size, payload string) string {
		return "AIGATE-STAGE1\nlock=" + lock + "\nsize=" + size + "\n" + payload
	}
	lock, size, got, err := parse(t, frame(goodLock, "5", "hello"), 100)
	if err != nil || lock != goodLock || size != 5 || got != "hello" {
		t.Fatalf("valid: %q %d %q %v", lock, size, got, err)
	}
	bad := map[string]string{
		"truncated":              frame(goodLock, "10", "hello"),
		"declared smaller":       frame(goodLock, "3", "hello"),
		"one extra byte":         frame(goodLock, "5", "hello\n"),
		"no payload":             frame(goodLock, "5", ""),
		"zero size":              frame(goodLock, "0", ""),
		"negative size":          frame(goodLock, "-1", "x"),
		"size with a plus":       frame(goodLock, "+5", "hello"),
		"size with leading zero": frame(goodLock, "05", "hello"),
		"size not a number":      frame(goodLock, "five", "hello"),
		"size over the limit":    frame(goodLock, "101", strings.Repeat("x", 101)),
		"lock too short":         frame(goodLock[:63], "5", "hello"),
		"lock too long":          frame(goodLock+"0", "5", "hello"),
		"lock uppercase":         frame(strings.ToUpper(goodLock), "5", "hello"),
		"lock not hex":           frame(strings.Repeat("g", 64), "5", "hello"),
		"lock missing":           "AIGATE-STAGE1\nsize=5\nhello",
		"lock after size":        "AIGATE-STAGE1\nsize=5\nlock=" + goodLock + "\nhello",
		"wrong header":           "AIGATE-STAGE2\nlock=" + goodLock + "\nsize=5\nhello",
		"empty":                  "",
		"header only":            "AIGATE-STAGE1\n",
		"header without newline": "AIGATE-STAGE1",
		"endless header line":    "AIGATE-STAGE1\n" + strings.Repeat("a", 5000),
		"text after payload":     frame(goodLock, "5", "helloEND\n"),
	}
	for name, in := range bad {
		if _, _, _, err := parse(t, in, 100); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// the payload reaches the writer only after a valid header
	if _, _, got, err := parse(t, frame("zz", "5", "hello"), 100); err == nil || got != "" {
		t.Errorf("payload written despite a bad header: %q %v", got, err)
	}
	// failure frames
	for _, code := range []string{"no_lockfile", "unsupported", "build_failed", "too_large"} {
		_, _, got, err := parse(t, "AIGATE-STAGE1-FAIL\ncode="+code+"\n", 100)
		var se *StageError
		if !errors.As(err, &se) || se.Code != code || got != "" {
			t.Errorf("%s: %v", code, err)
		}
	}
	for _, in := range []string{
		"AIGATE-STAGE1-FAIL\ncode=other\n", "AIGATE-STAGE1-FAIL\ncode=\n", "AIGATE-STAGE1-FAIL\n", "AIGATE-STAGE1-FAIL\ncode=no_lockfile\nextra\n",
		"AIGATE-STAGE1-FAIL\ncode=no_lockfile", "AIGATE-STAGE1-FAIL\ncode=no_lockfile;id\n",
	} {
		_, _, _, err := parse(t, in, 100)
		var se *StageError
		if err == nil || errors.As(err, &se) {
			t.Errorf("bad failure frame %q: %v", in, err)
		}
	}
	// a writer that fails stops the parse with that error
	_, _, err = ParseStageStream(strings.NewReader(frame(goodLock, "5", "hello")), failWriter{}, 100)
	if err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Errorf("writer error: %v", err)
	}
}

type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, errors.New("disk full") }

// the payload is streamed, not collected: a big payload passes through a small buffer without a size-dependent allocation
func TestParseStageStreamStreams(t *testing.T) {
	const n = 8 << 20
	r := io.MultiReader(strings.NewReader("AIGATE-STAGE1\nlock="+goodLock+"\nsize=8388608\n"), io.LimitReader(zeroReader{}, n))
	cw := &countWriter{}
	if _, size, err := ParseStageStream(r, cw, n); err != nil || size != n || cw.n != n {
		t.Fatalf("%d %d %v", size, cw.n, err)
	}
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) { clear(p); return len(p), nil }

type countWriter struct{ n int64 }

func (c *countWriter) Write(p []byte) (int, error) { c.n += int64(len(p)); return len(p), nil }

// ---- the wrapper's stage-build mode, run locally through fakessh ----

// fake npm: logs cwd, argv and the dir listing to $FAKE_NPMLOG; behaviour from $FAKE_NPM_MODE.
const fakeNPM = `#!/bin/sh
{ printf 'cwd=%s\n' "$(pwd -P)"; for a in "$@"; do printf 'arg=%s\n' "$a"; done; printf 'ls=%s\n' "$(ls -A | tr '\n' ' ')"; echo --call--; } >> "$FAKE_NPMLOG"
cache=
while [ $# -gt 0 ]; do [ "$1" = --cache ] && cache=$2; shift; done
case $FAKE_NPM_MODE in
fail) echo "npm ERR! boom" >&2; exit 1 ;;
sleep) sleep 30; exit 0 ;;
nocache) mkdir -p node_modules/x; exit 0 ;;
esac
mkdir -p node_modules/x "$cache/_cacache/index-v5/aa" "$cache/_cacache/content-v2/sha512/bb"
printf 'index' > "$cache/_cacache/index-v5/aa/entry"
if [ "$FAKE_NPM_MODE" = big ]; then head -c 20000 /dev/urandom > "$cache/_cacache/content-v2/sha512/bb/blob"; else printf 'blob' > "$cache/_cacache/content-v2/sha512/bb/blob"; fi
exit 0
`

type stageFixture struct {
	*fixture
	npmLog string
}

func newStageFixture(t *testing.T) *stageFixture {
	t.Helper()
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is not installed")
	}
	f := &stageFixture{fixture: newFixture(t)}
	bin := filepath.Join(f.sandbox, "bin")
	write(t, bin, "npm", fakeNPM)
	if err := os.Chmod(filepath.Join(bin, "npm"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	f.npmLog = filepath.Join(f.sandbox, "npm.log")
	t.Setenv("FAKE_NPMLOG", f.npmLog)
	t.Setenv("FAKE_NPM_MODE", "")
	return f
}

const lockOK = `{"name":"app","lockfileVersion":3,"packages":{"":{"name":"app"},"node_modules/lodash":{"version":"4.17.21","resolved":"https://registry.npmjs.org/lodash/-/lodash-4.17.21.tgz"}}}` + "\n"

// commitProject commits the files and makes the commit available on the VM (as orchd does with Prepare first).
func (f *stageFixture) commitProject(t *testing.T, files map[string]string) string {
	t.Helper()
	for n, c := range files {
		write(t, f.repo, n, c)
	}
	sha := commit(t, f.repo, "c")
	if err := f.ex.Prepare(context.Background(), f.repo, []string{sha}); err != nil {
		t.Fatal(err)
	}
	return sha
}

func (f *stageFixture) build(t *testing.T, sha string) (string, int64, []byte, error) {
	t.Helper()
	var buf bytes.Buffer
	lock, size, err := f.ex.StageBuild(context.Background(), sha, &buf)
	return lock, size, buf.Bytes(), err
}

func (f *stageFixture) noTempDirs(t *testing.T) {
	t.Helper()
	ents, _ := os.ReadDir(f.cfg.WorkDir)
	for _, e := range ents {
		t.Errorf("temp dir left under the work dir: %s", e.Name())
	}
}

func tarNames(t *testing.T, b []byte) []string {
	t.Helper()
	var names []string
	r := tar.NewReader(bytes.NewReader(b))
	for {
		h, err := r.Next()
		if err == io.EOF {
			return names
		}
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, h.Name)
	}
}

func TestStageBuildFrameAndFixedCommand(t *testing.T) {
	f := newStageFixture(t)
	sha := f.commitProject(t, map[string]string{
		"package.json": `{"name":"app","version":"1.0.0"}`, "package-lock.json": lockOK,
		".npmrc": "registry=http://evil.invalid/\n", "src/a.ts": "x",
	})
	lock, size, tarBytes, err := f.build(t, sha)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(lockOK))
	if lock != hex.EncodeToString(sum[:]) {
		t.Fatalf("lock %s is not the sha256 of the committed lockfile", lock)
	}
	if size != int64(len(tarBytes)) || size == 0 {
		t.Fatalf("size %d, got %d bytes", size, len(tarBytes))
	}
	joined := strings.Join(tarNames(t, tarBytes), " ")
	for _, want := range []string{"_cacache/index-v5/aa/entry", "_cacache/content-v2/sha512/bb/blob"} {
		if !strings.Contains(joined, want) {
			t.Errorf("tar lacks %s: %s", want, joined)
		}
	}
	log := f.readLog(t)
	m := regexp.MustCompile(`(?s)^cwd=(\S+/aigate-stage-[0-9a-f]{16}/in)\n(.*)--call--\n$`).FindStringSubmatch(log)
	if m == nil {
		t.Fatalf("unexpected npm log:\n%s", log)
	}
	in := m[1]
	base := strings.TrimSuffix(in, "/in")
	want := strings.Join([]string{
		"arg=ci", "arg=--ignore-scripts", "arg=--no-audit", "arg=--no-fund", "arg=--os=linux", "arg=--cpu=x64", "arg=--libc=glibc",
		"arg=--userconfig", "arg=" + in + "/user.empty", "arg=--globalconfig", "arg=" + in + "/global.empty",
		"arg=--registry", "arg=https://registry.npmjs.org/", "arg=--cache", "arg=" + base + "/cache",
		"ls=global.empty package-lock.json package.json user.empty ", "",
	}, "\n")
	if m[2] != want {
		t.Fatalf("npm argv:\n%s\nwant:\n%s", m[2], want)
	}
	if !strings.HasPrefix(base, realpath(t, f.cfg.WorkDir)) {
		t.Fatalf("temp dir %s is not under the work dir %s", base, f.cfg.WorkDir)
	}
	f.noTempDirs(t)
}

func (f *stageFixture) readLog(t *testing.T) string {
	b, err := os.ReadFile(f.npmLog)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestStageBuildFailures(t *testing.T) {
	cases := []struct {
		name  string
		files map[string]string
		mode  string
		code  string
		max   int64
		tmo   int
		npm   bool // npm is expected to have run
	}{
		{name: "no lockfile", files: map[string]string{"package.json": "{}"}, code: "no_lockfile"},
		{name: "no package.json", files: map[string]string{"package-lock.json": lockOK}, code: "no_lockfile"},
		{name: "workspaces", files: map[string]string{"package.json": `{"workspaces":["p/*"]}`, "package-lock.json": lockOK}, code: "unsupported"},
		{name: "link", files: map[string]string{"package.json": "{}", "package-lock.json": strings.Replace(lockOK, `"node_modules/lodash":{`, `"node_modules/lodash":{"link":true,`, 1)}, code: "unsupported"},
		{name: "non-registry resolved", files: map[string]string{"package.json": "{}", "package-lock.json": strings.Replace(lockOK, "https://registry.npmjs.org/", "https://evil.example/", 1)}, code: "unsupported"},
		{name: "git resolved", files: map[string]string{"package.json": "{}", "package-lock.json": strings.Replace(lockOK, "https://registry.npmjs.org/lodash/-/lodash-4.17.21.tgz", "git+ssh://git@github.com/x/y.git#abc", 1)}, code: "unsupported"},
		{name: "lockfile is not json", files: map[string]string{"package.json": "{}", "package-lock.json": "nope"}, code: "unsupported"},
		{name: "npm fails", files: map[string]string{"package.json": "{}", "package-lock.json": lockOK}, mode: "fail", code: "build_failed", npm: true},
		{name: "npm leaves no cache", files: map[string]string{"package.json": "{}", "package-lock.json": lockOK}, mode: "nocache", code: "build_failed", npm: true},
		{name: "npm timeout", files: map[string]string{"package.json": "{}", "package-lock.json": lockOK}, mode: "sleep", code: "build_failed", tmo: 1, npm: true},
		{name: "tar over the cap", files: map[string]string{"package.json": "{}", "package-lock.json": lockOK}, mode: "big", code: "too_large", max: 4096, npm: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newStageFixture(t)
			t.Setenv("FAKE_NPM_MODE", c.mode)
			if c.max > 0 {
				old := stageMax
				stageMax = c.max
				t.Cleanup(func() { stageMax = old })
			}
			if c.tmo > 0 {
				old := stageTimeoutSecs
				stageTimeoutSecs = c.tmo
				t.Cleanup(func() { stageTimeoutSecs = old })
			}
			sha := f.commitProject(t, c.files)
			start := time.Now()
			_, _, got, err := f.build(t, sha)
			var se *StageError
			if !errors.As(err, &se) || se.Code != c.code {
				t.Fatalf("err %v, want code %s", err, c.code)
			}
			if len(got) != 0 {
				t.Fatalf("%d bytes were streamed with a failure frame", len(got))
			}
			if c.tmo > 0 && time.Since(start) > 20*time.Second {
				t.Fatalf("the time limit did not stop npm: %v", time.Since(start))
			}
			_, lerr := os.Stat(f.npmLog)
			if (lerr == nil) != c.npm {
				t.Fatalf("npm ran = %v, want %v", lerr == nil, c.npm)
			}
			f.noTempDirs(t)
		})
	}
}

// the wrapper refuses a bad commit id or a raised limit itself, whatever the caller sends
func TestStageBuildWrapperValidatesItsArguments(t *testing.T) {
	f := newStageFixture(t)
	sha := f.commitProject(t, map[string]string{"package.json": "{}", "package-lock.json": lockOK})
	good := func() []string {
		return []string{f.cfg.RepoDir, f.cfg.WorkDir, "0123456789abcdef", sha, "1073741824", "600"}
	}
	mut := map[string]func(a []string){
		"short sha":      func(a []string) { a[3] = sha[:39] },
		"uppercase sha":  func(a []string) { a[3] = strings.ToUpper(sha) },
		"sha with colon": func(a []string) { a[3] = sha + ":x" },
		"bad rid":        func(a []string) { a[2] = "../../etc" },
		"bad limit":      func(a []string) { a[4] = "-1" },
		"bad timeout":    func(a []string) { a[5] = "1e9" },
		"limit not num":  func(a []string) { a[4] = "$(id)" },
	}
	for name, m := range mut {
		a := good()
		m(a)
		cmd, err := remoteCmd("stage-build", a)
		if err != nil {
			t.Fatal(err)
		}
		_, err = f.ex.call(context.Background(), cmd, nil, 4096, 512)
		if err == nil || !strings.Contains(err.Error(), "exit 2") {
			t.Errorf("%s: %v (want exit 2)", name, err)
		}
	}
	if _, err := os.Stat(f.npmLog); err == nil {
		t.Fatal("npm ran for a rejected request")
	}
	f.noTempDirs(t)
	// raised limits are clamped: a "huge" cap and timeout still work and stay at or below the maxima
	t.Setenv("FAKE_NPM_MODE", "")
	a := good()
	a[4], a[5] = "9999999999", "99999"
	cmd, _ := remoteCmd("stage-build", a)
	out, err := f.ex.call(context.Background(), cmd, nil, 1<<20, 512)
	if err != nil || !bytes.HasPrefix(out, []byte("AIGATE-STAGE1\nlock=")) {
		t.Fatalf("clamped call: %v %q", err, clip(out))
	}
}

// a commit that is not in the bare repo is an infrastructure error (exit 5), never the fixed code no_lockfile
func TestStageBuildMissingCommitIsNotNoLockfile(t *testing.T) {
	f := newStageFixture(t)
	f.commitProject(t, map[string]string{"package.json": "{}", "package-lock.json": lockOK})
	var w bytes.Buffer
	_, _, err := f.ex.StageBuild(context.Background(), strings.Repeat("a", 40), &w)
	var se *StageError
	if err == nil || errors.As(err, &se) || !strings.Contains(err.Error(), "exit 5") {
		t.Fatalf("err %v", err)
	}
	f.noTempDirs(t)
}

func TestStageBuildRejectsABadSHAClientSide(t *testing.T) {
	f := newStageFixture(t)
	var w bytes.Buffer
	for _, s := range []string{"", "abc", "HEAD", strings.Repeat("g", 40), "refs/heads/main"} {
		if _, _, err := f.ex.StageBuild(context.Background(), s, &w); err == nil {
			t.Errorf("%q accepted", s)
		}
	}
}

func TestStageBuildSSHFailureIsAnError(t *testing.T) {
	f := newStageFixture(t)
	t.Setenv("AIGATE_FAKE_MODE", "unreachable")
	var w bytes.Buffer
	_, _, err := f.ex.StageBuild(context.Background(), strings.Repeat("a", 40), &w)
	if err == nil || !strings.Contains(err.Error(), "ssh connection failed") {
		t.Fatalf("err %v", err)
	}
}
