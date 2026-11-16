package steps

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"aigate/internal/gate"
	"aigate/internal/ledger"
	"aigate/internal/orch/broker"
	"aigate/internal/orch/machine"
	"aigate/internal/orch/policy"
	"aigate/internal/orch/store"
	"aigate/internal/report"
	"aigate/internal/rules"
)

// docs/43: the base failure diagnosis, orchd's half.

const diagPrompt = "Add stats PROMPT-SENTINEL-91c"

var diagOK = Diagnosis{Cause: "병합에서 max_of가 사라졌습니다.", Evidence: "cannot import name 'max_of'",
	Proposal: "calc/core.py에 max_of를 되살리세요.", Confidence: "high"}

type fakeDiagnoser struct {
	mu      sync.Mutex
	tasks   []store.Task
	reports []report.Report
	d       Diagnosis
	code    string
	release chan struct{}
}

func (f *fakeDiagnoser) DiagnoseBase(ctx context.Context, t store.Task, r report.Report) (Diagnosis, string) {
	f.mu.Lock()
	f.tasks = append(f.tasks, t)
	f.reports = append(f.reports, r)
	d, code, rel := f.d, f.code, f.release
	f.mu.Unlock()
	if rel != nil {
		select {
		case <-rel:
		case <-ctx.Done():
			return Diagnosis{}, "upstream_error"
		}
	}
	return d, code
}

func (f *fakeDiagnoser) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.tasks)
}

// gateWith makes the fake gate return category c with violations of rules.
func gateWith(c rules.Category, vrules ...string) GateFunc {
	return func(_ context.Context, o gate.Options) (report.Report, error) {
		r := report.Report{SchemaVersion: 1, Category: c, Repo: o.Repo, Base: o.Base, Head: o.Head}
		for _, v := range vrules {
			r.Violations = append(r.Violations, rules.Violation{Rule: v, Category: c, Detail: "base 실패 | 출력 끝: ImportError: cannot import name 'max_of'"})
		}
		return r, nil
	}
}

func withDiagnose(d BaseDiagnoser, g GateFunc, kinds ...string) func(*Config, *env) {
	return func(c *Config, _ *env) {
		c.Diagnose = d
		c.Gate = g
		c.MRAllow = policy.NewAllowlist(kinds...)
	}
}

func (e *env) ledgerDiagnosis(t *testing.T) []ledger.Event {
	t.Helper()
	evs, err := ledger.Events(policy.OrchLedgerPath(e.p.cfg.GateHome))
	if err != nil {
		t.Fatal(err)
	}
	var out []ledger.Event
	for _, ev := range evs {
		if ev.Type == "ai_diagnosis" {
			out = append(out, ev)
		}
	}
	return out
}

func (e *env) diagFile() string { return DiagnosisPath(e.p.cfg.ReportDir, e.id) }

func TestDiagnosisOnlyForBaseFailuresWhenAllowed(t *testing.T) {
	inc := rules.CategoryIncomplete
	for name, c := range map[string]struct {
		gate  GateFunc
		kinds []string
	}{
		"verdict ok":                 {gateWith(rules.CategoryOK), []string{"ai_review"}},
		"behavior failure":           {gateWith(rules.CategoryBehavior, "tests_failed"), []string{"ai_review"}},
		"incomplete, other rule":     {gateWith(inc, "no_tests_ran", "timeout"), []string{"ai_review"}},
		"weakened":                   {gateWith(rules.CategoryWeakened, "test_missing"), []string{"ai_review"}},
		"base rule, policy off":      {gateWith(inc, "base_not_green"), nil},
		"base rule, draft_pr only":   {gateWith(inc, "base_not_green"), []string{"draft_pr"}},
		"base rule, other category":  {gateWith(rules.CategoryBehavior, "base_not_green"), []string{"ai_review"}},
		"base rule, ok verdict kind": {gateWith(rules.CategoryOK, "base_unreliable"), []string{"ai_review"}},
	} {
		d := &fakeDiagnoser{d: diagOK, code: "posted"}
		e := newEnv(t, withDiagnose(d, c.gate, c.kinds...))
		e.drain()
		e.p.waitDiagnoses()
		if d.calls() != 0 || len(e.ledgerDiagnosis(t)) != 0 {
			t.Fatalf("%s: calls %d ledger %d", name, d.calls(), len(e.ledgerDiagnosis(t)))
		}
		if _, err := os.Stat(e.diagFile()); !os.IsNotExist(err) {
			t.Fatalf("%s: a diagnosis file exists", name)
		}
	}
	// each of the three base rules starts exactly one diagnosis (ai_review alone is enough)
	for _, rule := range []string{"base_not_green", "base_unreliable", "setup_or_collection_error"} {
		d := &fakeDiagnoser{d: diagOK, code: "posted"}
		e := newEnv(t, withDiagnose(d, gateWith(inc, "test_missing", rule), "ai_review"))
		if tk := e.drain(); tk.State != machine.StateFailed || tk.Verdict != string(inc) {
			t.Fatalf("%s: task %s %s", rule, tk.State, tk.Verdict)
		}
		e.p.waitDiagnoses()
		if d.calls() != 1 || d.tasks[0].ID != e.id || d.reports[0].Head != fakeHead {
			t.Fatalf("%s: calls %d", rule, d.calls())
		}
		l := e.ledgerDiagnosis(t)
		if len(l) != 1 || fmt.Sprint(l[0].Payload["task"]) != fmt.Sprint(e.id) || l[0].Payload["code"] != "posted" || len(l[0].Payload) != 2 {
			t.Fatalf("%s: ledger %+v", rule, l)
		}
	}
}

func TestDiagnosisFileAtomicPrivateOnceWithoutAnalysis(t *testing.T) {
	d := &fakeDiagnoser{d: diagOK, code: "posted"}
	e := newEnv(t, withDiagnose(d, gateWith(rules.CategoryIncomplete, "base_not_green"), "ai_review", "draft_pr"))
	e.drain()
	e.p.waitDiagnoses()
	fi, err := os.Lstat(e.diagFile())
	if err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm() != 0o600 {
		t.Fatalf("file %v %v", fi, err)
	}
	raw, _ := os.ReadFile(e.diagFile())
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 5 || got["cause"] != diagOK.Cause || got["evidence"] != diagOK.Evidence || got["proposal"] != diagOK.Proposal ||
		got["confidence"] != "high" || strings.Contains(string(raw), "analysis") {
		t.Fatalf("file %s", raw)
	}
	at, err := time.Parse(time.RFC3339, got["created_at"].(string))
	if err != nil || at.Location() != time.UTC || time.Since(at) > time.Minute {
		t.Fatalf("created_at %v %v", got["created_at"], err)
	}
	// no temporary file is left in the report dir
	ents, _ := os.ReadDir(e.p.cfg.ReportDir)
	for _, en := range ents {
		if strings.HasPrefix(en.Name(), ".tmp") {
			t.Fatalf("left behind: %s", en.Name())
		}
	}
	// a second failure of the same task never replaces it and never calls again
	before := string(raw)
	e.p.diagnoseHook(context.Background(), e.task())
	e.p.waitDiagnoses()
	after, _ := os.ReadFile(e.diagFile())
	if d.calls() != 1 || string(after) != before {
		t.Fatalf("calls %d, file changed", d.calls())
	}
	l := e.ledgerDiagnosis(t)
	if len(l) != 2 || l[1].Payload["code"] != "skipped" {
		t.Fatalf("ledger %+v", l)
	}
	// the race: the file appears while the model works; the link refuses
	if s, why := e.p.saveDiagnosis(e.id, diagOK); s != DiagnosisSkipped || why != "exists" {
		t.Fatalf("save over an existing file: %s %s", s, why)
	}
	if _, err := ledger.Verify(policy.OrchLedgerPath(e.p.cfg.GateHome)); err != nil {
		t.Fatal(err)
	}
}

func TestDiagnosisOutcomeNeverChangesTheTask(t *testing.T) {
	for name, c := range map[string]struct {
		d      Diagnosis
		code   string
		ledger string
	}{
		"secret":         {Diagnosis{}, "looks_like_secret", "secret"},
		"broker failure": {Diagnosis{}, "rate_limited", "failed"},
		"bad diagnosis":  {Diagnosis{Cause: "c", Proposal: "p", Confidence: "high"}, "posted", "failed"},
		"weird code":     {Diagnosis{}, "Not A Code!", "failed"},
	} {
		d := &fakeDiagnoser{d: c.d, code: c.code, release: make(chan struct{})}
		e := newEnv(t, withDiagnose(d, gateWith(rules.CategoryIncomplete, "base_unreliable"), "ai_review"))
		tk := e.drain() // returns while the diagnosis still waits
		before := e.events()
		close(d.release)
		e.p.waitDiagnoses()
		after := e.task()
		if after.State != tk.State || after.Verdict != tk.Verdict || after.ErrorText != tk.ErrorText || after.Retries != tk.Retries ||
			after.MRState != tk.MRState || len(e.events()) != len(before) {
			t.Fatalf("%s: task changed %+v", name, after)
		}
		if l := e.ledgerDiagnosis(t); len(l) != 1 || l[0].Payload["code"] != c.ledger {
			t.Fatalf("%s: ledger %+v", name, l)
		}
		if _, err := os.Stat(e.diagFile()); !os.IsNotExist(err) {
			t.Fatalf("%s: file written", name)
		}
	}
	// a hung diagnosis ends at its own limit
	d := &fakeDiagnoser{d: diagOK, code: "posted", release: make(chan struct{})}
	e := newEnv(t, withDiagnose(d, gateWith(rules.CategoryIncomplete, "base_not_green"), "ai_review"))
	e.p.diagnoseTimeout = 50 * time.Millisecond
	e.drain()
	e.p.waitDiagnoses()
	if l := e.ledgerDiagnosis(t); len(l) != 1 || l[0].Payload["code"] != "failed" {
		t.Fatalf("timeout ledger %+v", l)
	}
	close(d.release)
}

// diagBroker answers every op with reply and records diagnose_base args.
func diagBroker(t *testing.T, reply string) (string, func() []map[string]any) {
	t.Helper()
	d, err := os.MkdirTemp("/tmp", "dgb")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	sock := filepath.Join(d, "b.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	var mu sync.Mutex
	var got []map[string]any
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				line, _ := bufio.NewReader(c).ReadBytes('\n')
				var req struct {
					Op   string         `json:"op"`
					Args map[string]any `json:"args"`
				}
				json.Unmarshal(line, &req)
				mu.Lock()
				req.Args["__op"] = req.Op
				req.Args["__raw"] = string(line)
				got = append(got, req.Args)
				mu.Unlock()
				c.Write([]byte(reply + "\n"))
			}()
		}
	}()
	return sock, func() []map[string]any { mu.Lock(); defer mu.Unlock(); return append([]map[string]any(nil), got...) }
}

const diagReply = `{"ok":true,"result":{"diagnosis":{"cause":"병합에서 max_of가 사라졌습니다.","evidence":"cannot import name 'max_of'","proposal":"calc/core.py에 max_of를 되살리세요.","confidence":"high"}}}`

// diagRepo: a feature branch merged into main; the merge removes max_of.
func diagRepo(t *testing.T) (repo, base string) {
	t.Helper()
	repo = t.TempDir()
	git(t, repo, "init", "-q", "-b", "main")
	writeFile(t, repo, "calc/core.py", "def max_of(a, b):\n    return a if a > b else b\n")
	writeFile(t, repo, "tests/test_calc.py", "from calc.core import max_of\n")
	writeFile(t, repo, "README.md", "calc\n")
	commitAll(t, repo, "add calc")
	git(t, repo, "checkout", "-q", "-b", "feature")
	writeFile(t, repo, "calc/core.py", "def min_of(a, b):\n    return a if a < b else b\n")
	commitAll(t, repo, "replace max_of with min_of")
	git(t, repo, "checkout", "-q", "main")
	writeFile(t, repo, "docs.txt", "d\n")
	commitAll(t, repo, "docs")
	git(t, repo, "merge", "-q", "--no-ff", "-m", "Merge branch feature", "feature")
	return repo, git(t, repo, "rev-parse", "HEAD")
}

func diagReport(base string) report.Report {
	return report.Report{SchemaVersion: 1, Category: rules.CategoryIncomplete, Repo: "r", Base: base, Head: fakeHead,
		Checks: []report.CheckResult{{ID: "unit", Base: report.RunSummary{Counts: report.Counts{Passed: 2, Error: 1}},
			Head: report.RunSummary{Counts: report.Counts{Passed: 50}}}},
		Violations: []rules.Violation{
			{Rule: "test_missing", Category: rules.CategoryWeakened, Detail: "테스트가 사라졌습니다: tests/test_x.py"},
			{Rule: "base_not_green", Category: rules.CategoryIncomplete, Detail: "base 검사가 실패했습니다 | 출력 끝: ImportError: cannot import name 'max_of'"},
			{Rule: "base_unreliable", Category: rules.CategoryIncomplete, Detail: "base 실행이 불안정합니다"},
		}}
}

func TestBrokerDiagnoseSendsOnlyFacts(t *testing.T) {
	g := realGit(t)
	repo, base := diagRepo(t)
	sock, got := diagBroker(t, diagReply)
	c := &BrokerMR{Client: &broker.Client{Socket: sock}, ReportDir: t.TempDir(), Git: g}
	tk := store.Task{ID: 56, Repo: repo, Base: "main", HeadSHA: fakeHead, Prompt: diagPrompt, Verdict: "verification_incomplete"}
	ctx := store.WithActor(context.Background(), "session:mac-passkey")
	before := snapshotGitDir(t, repo)
	d, code := c.DiagnoseBase(ctx, tk, diagReport(base))
	if code != "posted" || d != diagOK {
		t.Fatalf("code %s %+v", code, d)
	}
	if after := snapshotGitDir(t, repo); strings.Join(after, "\n") != strings.Join(before, "\n") {
		t.Fatal("the facts changed the repository")
	}
	a := got()[0]
	raw := a["__raw"].(string)
	for _, s := range []string{"PROMPT-SENTINEL", "Add stats", "session:mac-passkey", "actor", "prompt"} {
		if strings.Contains(raw, s) {
			t.Fatalf("%q sent", s)
		}
	}
	if len(a) != 5 || a["__op"] != "diagnose_base" || a["repo"] != repo || a["task"] != float64(56) {
		t.Fatalf("args %v", a)
	}
	f := a["facts"].(map[string]any)
	js := func(v any) string { b, _ := json.Marshal(v); return string(b) }
	if len(f) != 5 {
		t.Fatalf("facts keys %v", f)
	}
	// the base rules first, the tail after the mark, the sentence when there is none
	if js(f["violations"]) != `[{"rule":"base_not_green","tail":"ImportError: cannot import name 'max_of'"},{"rule":"base_unreliable","tail":"base 실행이 불안정합니다"},{"rule":"test_missing","tail":"테스트가 사라졌습니다: tests/test_x.py"}]` {
		t.Fatalf("violations %s", js(f["violations"]))
	}
	if js(f["checks"]) != `[{"errored":1,"failed":0,"id":"unit","passed":2,"skipped":0}]` {
		t.Fatalf("checks (base side) %s", js(f["checks"]))
	}
	log := js(f["log"])
	if !strings.Contains(log, " Merge branch feature\"") || !strings.Contains(log, " replace max_of with min_of\"") || !strings.Contains(log, " add calc\"") {
		t.Fatalf("log %s", log)
	}
	stat := js(f["stat"])
	if !strings.Contains(stat, " Merge branch feature\"") || !strings.Contains(stat, "calc/core.py | 4 ++--") {
		t.Fatalf("stat %s", stat)
	}
	if js(f["files"]) != `["README.md","calc","docs.txt","tests"]` {
		t.Fatalf("files %s", js(f["files"]))
	}
}

func TestBrokerDiagnoseCapsAndSecrets(t *testing.T) {
	g := realGit(t)
	repo := t.TempDir()
	git(t, repo, "init", "-q", "-b", "main")
	for i := 0; i < 90; i++ {
		writeFile(t, repo, fmt.Sprintf("f%02d.txt", i), "x\n")
	}
	for i := 0; i < 15; i++ {
		writeFile(t, repo, "n.txt", fmt.Sprint(i))
		commitAll(t, repo, "change "+strings.Repeat("y", 280)+fmt.Sprint(i))
	}
	base := git(t, repo, "rev-parse", "HEAD")
	sock, got := diagBroker(t, diagReply)
	c := &BrokerMR{Client: &broker.Client{Socket: sock}, Git: g}
	r := diagReport(base)
	long := strings.Repeat("가", 1000) // 3000 bytes
	r.Violations = []rules.Violation{{Rule: "base_not_green", Detail: "x | 출력 끝: " + long + "END"},
		{Rule: "setup_or_collection_error", Detail: long}, {Rule: "base_unreliable", Detail: long}}
	if _, code := c.DiagnoseBase(context.Background(), store.Task{ID: 3, Repo: repo}, r); code != "posted" {
		t.Fatalf("code %s", code)
	}
	f := got()[0]["facts"].(map[string]any)
	tails := 0
	for _, v := range f["violations"].([]any) {
		tail := v.(map[string]any)["tail"].(string)
		if len(tail) > 1536 {
			t.Fatalf("tail %d bytes", len(tail))
		}
		tails += len(tail)
	}
	if v0 := f["violations"].([]any)[0].(map[string]any)["tail"].(string); !strings.HasSuffix(v0, "END") || tails > 4096 {
		t.Fatalf("tail end kept? %v total %d", strings.HasSuffix(v0, "END"), tails)
	}
	hist := 0
	for _, k := range []string{"log", "stat"} {
		for _, l := range f[k].([]any) {
			if len(l.(string)) > 300 {
				t.Fatalf("line %d bytes", len(l.(string)))
			}
			hist += len(l.(string))
		}
	}
	if n := len(f["log"].([]any)); hist > 3072 || n == 0 || n > 12 {
		t.Fatalf("history %d bytes, %d log lines", hist, n)
	}
	if n := len(f["files"].([]any)); n != 80 {
		t.Fatalf("files %d", n)
	}

	// a credential-shaped fact: nothing is sent
	sock2, got2 := diagBroker(t, diagReply)
	c2 := &BrokerMR{Client: &broker.Client{Socket: sock2}, Git: g}
	r2 := diagReport(base)
	r2.Violations[1].Detail = "x | 출력 끝: token = \"" + "AKIA" + "ABCDEFGHIJKLMNOP\""
	if _, code := c2.DiagnoseBase(context.Background(), store.Task{ID: 3, Repo: repo}, r2); code != "looks_like_secret" || len(got2()) != 0 {
		t.Fatalf("secret: code %s, sent %d", code, len(got2()))
	}
	// a malformed broker answer is upstream_error
	for _, reply := range []string{
		`{"ok":true,"result":{"diagnosis":{"cause":"c","evidence":"","proposal":"p","confidence":"high"}}}`,
		`{"ok":true,"result":{"diagnosis":{"cause":"c","evidence":"","proposal":"p","confidence":"low","analysis":"x"}}}`,
		`{"ok":true,"result":{"posted":true}}`,
	} {
		s3, _ := diagBroker(t, reply)
		c3 := &BrokerMR{Client: &broker.Client{Socket: s3}, Git: g}
		if _, code := c3.DiagnoseBase(context.Background(), store.Task{ID: 3, Repo: repo}, diagReport(base)); code != "upstream_error" {
			t.Fatalf("reply %s: code %s", reply, code)
		}
	}
	s4, _ := diagBroker(t, `{"ok":false,"code":"rate_limited","message":"x"}`)
	c4 := &BrokerMR{Client: &broker.Client{Socket: s4}, Git: g}
	if _, code := c4.DiagnoseBase(context.Background(), store.Task{ID: 3, Repo: repo}, diagReport(base)); code != "rate_limited" {
		t.Fatalf("code %s", code)
	}
}

func TestBrokerDiagnoseGitIsHardened(t *testing.T) {
	g, argsFile, envFile := fakeGit(t, `printf 'abc1234 subject\n'`)
	sock, got := diagBroker(t, diagReply)
	repo := t.TempDir()
	base := strings.Repeat("b", 40)
	c := &BrokerMR{Client: &broker.Client{Socket: sock}, Git: g}
	if _, code := c.DiagnoseBase(context.Background(), store.Task{ID: 8, Repo: repo}, diagReport(base)); code != "posted" {
		t.Fatalf("code %s", code)
	}
	// the last git call is ls-tree (rev-list printed no merge sha, so no show)
	args, _ := os.ReadFile(argsFile)
	want := strings.Join([]string{"-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false", "-c", "log.showSignature=false",
		"-c", "core.quotePath=true", "-C", repo, "ls-tree", "--name-only", "-z", base}, "\n") + "\n"
	if string(args) != want {
		t.Fatalf("args:\n%s\nwant:\n%s", args, want)
	}
	env, _ := os.ReadFile(envFile)
	for _, w := range []string{"GIT_CONFIG_NOSYSTEM=1\n", "GIT_CONFIG_GLOBAL=/dev/null\n", "GIT_TERMINAL_PROMPT=0\n", "GIT_OPTIONAL_LOCKS=0\n", "LC_ALL=C\n",
		"GIT_CEILING_DIRECTORIES=" + filepath.Dir(repo) + "\n"} {
		if !strings.Contains(string(env), w) {
			t.Fatalf("env lacks %q", w)
		}
	}
	home, _ := os.ReadFile(envFile + ".home")
	if !strings.Contains(string(home), factsHomePrefix) || string(home) == os.Getenv("HOME") {
		t.Fatalf("HOME %q", home)
	}
	if f := got()[0]["facts"].(map[string]any); fmt.Sprint(f["log"]) != "[abc1234 subject]" || fmt.Sprint(f["stat"]) != "[]" {
		t.Fatalf("facts %v", f)
	}
	// a base that is not a sha: no git at all, the report facts still go
	os.Remove(argsFile)
	r := diagReport("main")
	if _, code := c.DiagnoseBase(context.Background(), store.Task{ID: 8, Repo: repo}, r); code != "posted" {
		t.Fatalf("code %s", code)
	}
	if _, err := os.Stat(argsFile); !os.IsNotExist(err) {
		t.Fatal("git ran for a non-sha base")
	}
}
