package reposync

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// All fixtures are example values: no real host, address or person.
const (
	goodRemote = "ssh://git@git.example/team/proj.git"
	keyField   = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl"
)

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	c := exec.Command("git", args...)
	c.Dir = dir
	c.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com"}
	out, err := c.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// fix is one sync scenario: up is a work tree that stands for the provider
// side (commits are made there and pushed to bare), bare is the "remote" and
// srv is the server's clone that Sync updates.
type fix struct {
	up, bare, srv, key, known string
}

func newFix(t *testing.T) fix {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Fatalf("git is required: %v", err)
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := fix{up: filepath.Join(base, "up"), bare: filepath.Join(base, "remote.git"), srv: filepath.Join(base, "repos", "proj"),
		key: filepath.Join(base, "ssh", "id_deploy"), known: filepath.Join(base, "ssh", "known_hosts")}
	for _, d := range []string{f.up, filepath.Dir(f.srv), filepath.Dir(f.key)} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// The private key is never created: Sync must only name it.
	if err := os.WriteFile(f.known, []byte("git.example "+keyField+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, f.up, "init", "-q", "-b", "main")
	f.write(t, f.up, "README.md", "one\n")
	git(t, f.up, "add", ".")
	git(t, f.up, "commit", "-q", "-m", "first")
	git(t, filepath.Dir(f.bare), "clone", "-q", "--bare", f.up, f.bare)
	git(t, f.up, "remote", "add", "origin", f.bare)
	git(t, filepath.Dir(f.srv), "clone", "-q", f.bare, f.srv)
	return f
}

func (f fix) write(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// upstream commits a change on branch in up and pushes it to the bare remote.
func (f fix) upstream(t *testing.T, branch, file, body string) string {
	t.Helper()
	git(t, f.up, "checkout", "-q", "-B", branch)
	f.write(t, f.up, file, body)
	git(t, f.up, "add", ".")
	git(t, f.up, "commit", "-q", "-m", "up "+file)
	git(t, f.up, "push", "-q", "origin", branch)
	return git(t, f.up, "rev-parse", "HEAD")
}

func (f fix) opts() Options {
	return Options{Repo: f.srv, Remote: goodRemote, SSHKey: f.key, KnownHosts: f.known}
}

// local is the seam every real-git test uses: the remote becomes the local
// bare repository and the file transport is opened (production never does).
func (f fix) local() *seams {
	return &seams{rewriteRemote: func(string) string { return f.bare }, extraConfig: []string{"protocol.file.allow=always"}}
}

type snap struct{ head, branch, status, tracking, readme string }

func (f fix) snapshot(t *testing.T) snap {
	t.Helper()
	b, _ := os.ReadFile(filepath.Join(f.srv, "README.md"))
	return snap{head: git(t, f.srv, "rev-parse", "HEAD"), branch: git(t, f.srv, "rev-parse", "refs/heads/main"),
		status: git(t, f.srv, "status", "--porcelain"), tracking: git(t, f.srv, "rev-parse", "refs/remotes/origin/main"), readme: string(b)}
}

func TestSyncUpToDate(t *testing.T) {
	f := newFix(t)
	head := git(t, f.srv, "rev-parse", "HEAD")
	res := run(context.Background(), f.opts(), f.local())
	if res.Status != StatusUpToDate || res.Head != head || res.Previous != "" {
		t.Fatalf("got %+v want up_to_date at %s", res, head)
	}
}

func TestSyncFastForwards(t *testing.T) {
	f := newFix(t)
	before := git(t, f.srv, "rev-parse", "HEAD")
	want := f.upstream(t, "main", "README.md", "two\n")
	res := run(context.Background(), f.opts(), f.local())
	if res.Status != StatusUpdated || res.Head != want || res.Previous != before {
		t.Fatalf("got %+v want updated %s -> %s", res, before, want)
	}
	s := f.snapshot(t)
	if s.head != want || s.branch != want || s.readme != "two\n" || s.status != "" {
		t.Fatalf("work tree not fast-forwarded: %+v", s)
	}
	// A second call has nothing to do.
	if res := run(context.Background(), f.opts(), f.local()); res.Status != StatusUpToDate || res.Head != want {
		t.Fatalf("second call: %+v", res)
	}
}

func TestSyncAheadLeavesLocalUnchanged(t *testing.T) {
	f := newFix(t)
	f.write(t, f.srv, "local.txt", "mine\n")
	git(t, f.srv, "add", ".")
	git(t, f.srv, "commit", "-q", "-m", "local only")
	before := f.snapshot(t)
	res := run(context.Background(), f.opts(), f.local())
	if res.Status != StatusAhead || res.Head != before.head || res.Previous != "" {
		t.Fatalf("got %+v want ahead", res)
	}
	if after := f.snapshot(t); after != before {
		t.Fatalf("local changed: %+v -> %+v", before, after)
	}
}

func TestSyncDivergedNeverChangesLocal(t *testing.T) {
	f := newFix(t)
	f.write(t, f.srv, "README.md", "server edit\n")
	git(t, f.srv, "commit", "-q", "-am", "server side")
	remote := f.upstream(t, "main", "README.md", "provider edit\n")
	before := f.snapshot(t)
	res := run(context.Background(), f.opts(), f.local())
	if res.Status != StatusDiverged || res.Head != before.head {
		t.Fatalf("got %+v want diverged", res)
	}
	after := f.snapshot(t)
	// Only the remote-tracking ref moved (the fetch); branch, HEAD, index and
	// files are exactly as they were: no reset, no merge commit, no rebase.
	if after.head != before.head || after.branch != before.branch || after.status != "" || after.readme != "server edit\n" {
		t.Fatalf("local changed: %+v -> %+v", before, after)
	}
	if after.tracking != remote {
		t.Fatalf("remote-tracking ref %s want %s", after.tracking, remote)
	}
	if n := git(t, f.srv, "rev-list", "--count", "HEAD"); n != "2" {
		t.Fatalf("history changed: %s commits", n)
	}
}

func TestSyncDirtyFetchesNothing(t *testing.T) {
	for name, dirty := range map[string]func(f fix){
		"modified":  func(f fix) { f.write(t, f.srv, "README.md", "edited\n") },
		"untracked": func(f fix) { f.write(t, f.srv, "new.txt", "x\n") },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFix(t)
			f.upstream(t, "main", "README.md", "two\n")
			dirty(f)
			before := f.snapshot(t)
			res := run(context.Background(), f.opts(), f.local())
			if res.Status != StatusDirty || res.Head != before.head {
				t.Fatalf("got %+v want dirty", res)
			}
			if after := f.snapshot(t); after != before {
				t.Fatalf("changed: %+v -> %+v", before, after)
			}
		})
	}
}

func TestSyncBusyFetchesNothing(t *testing.T) {
	f := newFix(t)
	f.upstream(t, "main", "README.md", "two\n")
	before := f.snapshot(t)
	o := f.opts()
	asked := 0
	o.Busy = func() bool { asked++; return true }
	res := run(context.Background(), o, f.local())
	if res.Status != StatusBusy || asked != 1 || res.Head != before.head {
		t.Fatalf("got %+v (asked %d) want busy", res, asked)
	}
	if after := f.snapshot(t); after != before {
		t.Fatalf("changed: %+v -> %+v", before, after)
	}
}

func TestSyncDetached(t *testing.T) {
	f := newFix(t)
	f.upstream(t, "main", "README.md", "two\n")
	head := git(t, f.srv, "rev-parse", "HEAD")
	git(t, f.srv, "checkout", "-q", "--detach")
	o := f.opts()
	o.Busy = func() bool { t.Fatal("busy asked for a detached HEAD"); return false }
	res := run(context.Background(), o, f.local())
	if res.Status != StatusDetached || res.Head != head {
		t.Fatalf("got %+v want detached", res)
	}
	if got := git(t, f.srv, "rev-parse", "refs/remotes/origin/main"); got != head {
		t.Fatal("a detached HEAD was fetched for")
	}
}

func TestSyncBranchNames(t *testing.T) {
	// A legal name with "--" inside is synced normally (it is never an option:
	// the refspec starts with "+refs/heads/" and comes after "--").
	f := newFix(t)
	git(t, f.srv, "checkout", "-q", "-b", "feat--x")
	want := f.upstream(t, "feat--x", "README.md", "branch\n")
	res := run(context.Background(), f.opts(), f.local())
	if res.Status != StatusUpdated || res.Head != want {
		t.Fatalf("feat--x: %+v", res)
	}

	// Names git itself refuses (space, glob) or that look like options, or
	// that the caller's filter refuses, are never fetched for.
	for name, tc := range map[string]struct {
		head string
		keep func(string) bool
		want string
	}{
		"space":          {"ref: refs/heads/a b\n", nil, StatusFailed},
		"glob":           {"ref: refs/heads/x*\n", nil, StatusFailed},
		"leading dash":   {"ref: refs/heads/-x\n", nil, StatusDetached},
		"filter refuses": {"ref: refs/heads/main\n", func(string) bool { return false }, StatusDetached},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFix(t)
			f.upstream(t, "main", "README.md", "two\n")
			before := git(t, f.srv, "rev-parse", "refs/heads/main")
			if err := os.WriteFile(filepath.Join(f.srv, ".git", "HEAD"), []byte(tc.head), 0o644); err != nil {
				t.Fatal(err)
			}
			o := f.opts()
			o.KeepBranch = tc.keep
			res := run(context.Background(), o, f.local())
			if res.Status != tc.want {
				t.Fatalf("got %+v want %s", res, tc.want)
			}
			if got := git(t, f.srv, "rev-parse", "refs/heads/main"); got != before {
				t.Fatal("branch moved")
			}
			if got := git(t, f.srv, "rev-parse", "refs/remotes/origin/main"); got != before {
				t.Fatal("fetched for a refused branch name")
			}
		})
	}
}

func TestValidBranch(t *testing.T) {
	for _, ok := range []string{"main", "feat--x", "기능/새것", "release/1.2", "a_b-c"} {
		if !validBranch(ok) {
			t.Errorf("refused %q", ok)
		}
	}
	for _, bad := range []string{"", "-x", "--force", "a b", "a\tb", "x*", "a..b", "a@{1}", "a~1", "a^", "a:b", "a?", "a[", `a\b`,
		"a.lock", "/a", "a/", "a//b", ".a", "a/.b", "a.", "@", "a\x00", "a\x7f", "a\nb"} {
		if validBranch(bad) {
			t.Errorf("accepted %q", bad)
		}
	}
}

// TestSyncHooksNeverRun: hooks and fsmonitor in the server clone stay off
// for the fetch and the fast-forward. The control runs the same fast-forward
// with plain git and sees the hook fire, so the test does prove something.
func TestSyncHooksNeverRun(t *testing.T) {
	f := newFix(t)
	marker := filepath.Join(t.TempDir(), "hook-ran")
	hooks := filepath.Join(f.srv, ".git", "hooks")
	for _, h := range []string{"post-merge", "post-checkout", "reference-transaction", "pre-merge-commit", "post-rewrite"} {
		if err := os.WriteFile(filepath.Join(hooks, h), []byte("#!/bin/sh\necho "+h+" >> '"+marker+"'\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	fsmon := filepath.Join(t.TempDir(), "fsmonitor-ran")
	git(t, f.srv, "config", "core.fsmonitor", "touch "+fsmon+" #")
	want := f.upstream(t, "main", "README.md", "two\n")
	res := run(context.Background(), f.opts(), f.local())
	if res.Status != StatusUpdated || res.Head != want {
		t.Fatalf("got %+v", res)
	}
	for _, m := range []string{marker, fsmon} {
		if b, err := os.ReadFile(m); err == nil {
			t.Fatalf("ran during sync: %s", b)
		}
	}
	// Control: plain git fires the hook on the same kind of fast-forward.
	git(t, f.srv, "config", "--unset", "core.fsmonitor")
	next := f.upstream(t, "main", "README.md", "three\n")
	git(t, f.srv, "fetch", "-q", "origin")
	git(t, f.srv, "merge", "-q", "--ff-only", next)
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("control: the hook mechanism did not fire (%v): the test proves nothing", err)
	}
}

func TestSyncMissingRemoteFails(t *testing.T) {
	f := newFix(t)
	before := f.snapshot(t)
	sm := f.local()
	sm.rewriteRemote = func(string) string { return filepath.Join(t.TempDir(), "no-such.git") }
	res := run(context.Background(), f.opts(), sm)
	if res.Status != StatusFailed || res.Head != before.head {
		t.Fatalf("got %+v want failed", res)
	}
	if after := f.snapshot(t); after != before {
		t.Fatalf("changed: %+v -> %+v", before, after)
	}
}

// Without the seam's config the production command refuses the file
// transport, so a request can never make orchd fetch a local path.
func TestSyncProductionRefusesFileTransport(t *testing.T) {
	f := newFix(t)
	f.upstream(t, "main", "README.md", "two\n")
	before := f.snapshot(t)
	res := run(context.Background(), f.opts(), &seams{rewriteRemote: func(string) string { return f.bare }})
	if res.Status != StatusFailed {
		t.Fatalf("file transport was not refused: %+v", res)
	}
	if after := f.snapshot(t); after != before {
		t.Fatalf("changed: %+v -> %+v", before, after)
	}
}

// Options that do not pass the checks fail before git runs (the seam would
// otherwise make the fetch succeed and the status be "updated").
func TestSyncRefusesBadOptions(t *testing.T) {
	for name, mod := range map[string]func(o *Options, f fix){
		"https remote":   func(o *Options, f fix) { o.Remote = "https://git.example/team/proj.git" },
		"option remote":  func(o *Options, f fix) { o.Remote = "-uploadpack=touch" },
		"unpinned host":  func(o *Options, f fix) { o.Remote = "ssh://git@other.example/team/proj.git" },
		"key with space": func(o *Options, f fix) { o.SSHKey = f.key + " -o ProxyCommand=x" },
		"relative key":   func(o *Options, f fix) { o.SSHKey = "id_deploy" },
		"no known_hosts": func(o *Options, f fix) { o.KnownHosts = "" },
		"bad ssh binary": func(o *Options, f fix) { o.SSH = "ssh;touch" },
		"relative repo":  func(o *Options, f fix) { o.Repo = "repos/proj" },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFix(t)
			f.upstream(t, "main", "README.md", "two\n")
			before := f.snapshot(t)
			o := f.opts()
			mod(&o, f)
			if res := run(context.Background(), o, f.local()); res.Status != StatusFailed {
				t.Fatalf("got %+v want failed", res)
			}
			if after := f.snapshot(t); after != before {
				t.Fatalf("changed: %+v -> %+v", before, after)
			}
		})
	}
}

// A repository whose own configuration could run a program (a filter) or
// send the fetch elsewhere (url.*.insteadOf, include) is not synced.
func TestSyncRefusesRiskyRepoConfig(t *testing.T) {
	for name, kv := range map[string][2]string{
		"filter":    {"filter.x.smudge", "touch filter-ran"},
		"insteadof": {"url./tmp/elsewhere.insteadOf", goodRemote},
		"include":   {"include.path", "/dev/null"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFix(t)
			f.upstream(t, "main", "README.md", "two\n")
			git(t, f.srv, "config", kv[0], kv[1])
			before := f.snapshot(t)
			if res := run(context.Background(), f.opts(), f.local()); res.Status != StatusFailed {
				t.Fatalf("got %+v want failed", res)
			}
			if after := f.snapshot(t); after != before {
				t.Fatalf("changed: %+v -> %+v", before, after)
			}
		})
	}
}

func TestSyncUnbornFails(t *testing.T) {
	f := newFix(t)
	empty := filepath.Join(filepath.Dir(f.srv), "empty")
	os.MkdirAll(empty, 0o700)
	git(t, empty, "init", "-q", "-b", "main")
	o := f.opts()
	o.Repo = empty
	if res := run(context.Background(), o, f.local()); res.Status != StatusFailed || res.Head != "" {
		t.Fatalf("got %+v want failed", res)
	}
}

func TestSyncCanceledContextFails(t *testing.T) {
	f := newFix(t)
	f.upstream(t, "main", "README.md", "two\n")
	before := f.snapshot(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if res := run(ctx, f.opts(), f.local()); res.Status != StatusFailed {
		t.Fatalf("got %+v want failed", res)
	}
	if after := f.snapshot(t); after != before {
		t.Fatalf("changed: %+v -> %+v", before, after)
	}
}

// TestProductionCannotEnableSyncSeams: the seams type is unexported and, in
// the non-test files, appears only in its declaration and in the signature of
// run; Sync passes the literal nil. Production code never builds one, and the
// package has no package-level variables other than fixed Err* sentinels, so
// nothing can be swapped from outside.
func TestProductionCannotEnableSyncSeams(t *testing.T) {
	files, _ := filepath.Glob("*.go")
	fset := token.NewFileSet()
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		af, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range af.Decls {
			fn := "(type/var)"
			if fd, ok := d.(*ast.FuncDecl); ok {
				fn = fd.Name.Name
			}
			if gd, ok := d.(*ast.GenDecl); ok && gd.Tok == token.VAR {
				for _, sp := range gd.Specs {
					for _, nm := range sp.(*ast.ValueSpec).Names {
						if !strings.HasPrefix(nm.Name, "Err") {
							t.Errorf("%s: package-level variable %s", f, nm.Name)
						}
					}
				}
			}
			skip := map[*ast.Ident]bool{}
			ast.Inspect(d, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.SelectorExpr:
					skip[x.Sel] = true
				case *ast.CompositeLit:
					if id, ok := x.Type.(*ast.Ident); ok && id.Name == "seams" {
						t.Errorf("%s: production code builds a seams literal (%s)", f, fn)
					}
				case *ast.CallExpr:
					if id, ok := x.Fun.(*ast.Ident); ok && id.Name == "run" && fn == "Sync" {
						if nid, ok := x.Args[len(x.Args)-1].(*ast.Ident); !ok || nid.Name != "nil" {
							t.Errorf("Sync passes something other than nil as the seams")
						}
					}
				case *ast.Ident:
					if x.Name == "seams" && !skip[x] && !(f == "sync.go" && (fn == "(type/var)" || fn == "run")) {
						t.Errorf("unexpected reference to seams in %s (%s)", f, fn)
					}
				}
				return true
			})
		}
	}
}

// A task's gate run leaves .aigate/reports in the clone; that folder alone must
// not count as a change (seen on the real server: every project would have
// stayed "dirty" after its first task), while a tracked-looking change next to
// it still does.
func TestSyncIgnoresTheGateReportFolder(t *testing.T) {
	f := newFix(t)
	f.upstream(t, "main", "README.md", "two\n")
	if err := os.MkdirAll(filepath.Join(f.srv, ".aigate", "reports"), 0o755); err != nil {
		t.Fatal(err)
	}
	f.write(t, f.srv, ".aigate/reports/abc.md", "report\n")
	res := run(context.Background(), f.opts(), f.local())
	if res.Status != StatusUpdated {
		t.Fatalf("got %+v want updated with only .aigate/ untracked", res)
	}

	g := newFix(t)
	g.upstream(t, "main", "README.md", "two\n")
	if err := os.MkdirAll(filepath.Join(g.srv, ".aigate", "reports"), 0o755); err != nil {
		t.Fatal(err)
	}
	g.write(t, g.srv, ".aigate/reports/abc.md", "report\n")
	g.write(t, g.srv, "new.txt", "x\n")
	if res := run(context.Background(), g.opts(), g.local()); res.Status != StatusDirty {
		t.Fatalf("got %+v want dirty when another file is untracked too", res)
	}
}
