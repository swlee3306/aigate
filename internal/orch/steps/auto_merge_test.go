package steps

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"

	"aigate/internal/ledger"
	"aigate/internal/orch/policy"
	"aigate/internal/orch/store"
)

// docs/69-70: orchd's half of the automatic merge. Every test that takes one
// condition away must see that the broker is never asked to merge.

type fakeMerger struct {
	*fakeMR
	mmu    sync.Mutex
	merges []string
	answer string
	files  int
	lines  int64
	sizeOK bool
}

func (f *fakeMerger) MergePR(ctx context.Context, t store.Task, iid int64) string {
	f.mmu.Lock()
	defer f.mmu.Unlock()
	f.merges = append(f.merges, fmt.Sprintf("%s %d %s %d", t.Repo, iid, t.HeadSHA, t.ID))
	return f.answer
}

func (f *fakeMerger) ChangeSize(ctx context.Context, t store.Task) (int, int64, bool) {
	return f.files, f.lines, f.sizeOK
}

func (f *fakeMerger) count() int {
	f.mmu.Lock()
	defer f.mmu.Unlock()
	return len(f.merges)
}

func mergeEnv(t *testing.T, on func(context.Context, string) bool) (*env, *fakeMerger) {
	t.Helper()
	m := &fakeMerger{fakeMR: okMR(), answer: "merged", files: 2, lines: 40, sizeOK: true}
	e := newEnv(t, withReview(m, &fakeReviewer{code: "posted"}, "draft_pr", "ai_review"))
	e.p.cfg.AutoMergeOn = on
	return e, m
}

func always(context.Context, string) bool { return true }

func (e *env) autoMergeEvents(t *testing.T) []ledger.Event {
	t.Helper()
	evs, err := ledger.Events(policy.OrchLedgerPath(e.p.cfg.GateHome))
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatal(err)
	}
	var out []ledger.Event
	for _, ev := range evs {
		if ev.Type == "auto_merge" {
			out = append(out, ev)
		}
	}
	return out
}

func okTask(e *env) store.Task {
	return store.Task{ID: e.id, Repo: "/work/repo", HeadSHA: fakeHead, Verdict: "ok"}
}

func posted(warns int) reviewResult {
	return reviewResult{Reviewer: "openai", Code: reviewPosted, Warns: warns, Known: true}
}

func TestAutoMergeMergesOnlyWhenEveryConditionHolds(t *testing.T) {
	e, m := mergeEnv(t, always)
	e.p.maybeAutoMerge(context.Background(), okTask(e), 7, []reviewResult{posted(0)}, 1)
	if m.count() != 1 || m.merges[0] != fmt.Sprintf("/work/repo 7 %s %d", fakeHead, e.id) {
		t.Fatalf("merges %v", m.merges)
	}
	evs := e.autoMergeEvents(t)
	if len(evs) != 1 || evs[0].Payload["code"] != "merged" || len(evs[0].Payload) != 2 || fmt.Sprint(evs[0].Payload["task"]) != fmt.Sprint(e.id) {
		t.Fatalf("ledger %+v", evs)
	}
}

func TestAutoMergeNeverAsksTheBrokerWhenAConditionFails(t *testing.T) {
	two := []reviewResult{{Reviewer: "openai", Code: reviewPosted, Known: true}, {Reviewer: "claude", Code: reviewPosted, Known: true}}
	for _, tc := range []struct {
		name string
		mod  func(e *env, m *fakeMerger, tk *store.Task)
		rs   []reviewResult
		n    int
		want string
	}{
		{"verdict not ok", func(e *env, m *fakeMerger, tk *store.Task) { tk.Verdict = "behavior_failure" }, []reviewResult{posted(0)}, 1, "not_ok"},
		{"head is not a commit id", func(e *env, m *fakeMerger, tk *store.Task) { tk.HeadSHA = "abc" }, []reviewResult{posted(0)}, 1, "not_ok"},
		{"no reviewer ran", nil, nil, 0, "review_incomplete"},
		{"one of two reviewers missing", nil, []reviewResult{posted(0)}, 2, "review_incomplete"},
		{"a reviewer did not post", nil, []reviewResult{posted(0), {Reviewer: "claude", Code: "timeout"}}, 2, "review_incomplete"},
		{"warn count unknown", nil, []reviewResult{{Reviewer: "openai", Code: reviewPosted}}, 1, "review_incomplete"},
		{"every reviewer found no diff", nil, []reviewResult{{Reviewer: "openai", Code: "no_diff"}, {Reviewer: "claude", Code: "no_diff"}}, 2, "nothing_to_review"},
		{"one reviewer found no diff, one posted", nil, []reviewResult{posted(0), {Reviewer: "claude", Code: "no_diff"}}, 2, "review_incomplete"},
		{"one warn", nil, []reviewResult{posted(1)}, 1, "review_warn"},
		{"a warn of the second reviewer", nil, append([]reviewResult(nil), two[0], reviewResult{Reviewer: "claude", Code: reviewPosted, Warns: 1, Known: true}), 2, "review_warn"},
		{"six files", func(e *env, m *fakeMerger, tk *store.Task) { m.files = 6 }, []reviewResult{posted(0)}, 1, "too_large"},
		{"151 lines", func(e *env, m *fakeMerger, tk *store.Task) { m.lines = 151 }, []reviewResult{posted(0)}, 1, "too_large"},
		{"size unknown", func(e *env, m *fakeMerger, tk *store.Task) { m.sizeOK = false }, []reviewResult{posted(0)}, 1, "size_unknown"},
		{"approval history of the task itself", func(e *env, m *fakeMerger, tk *store.Task) {
			e.approve(t, e.id)
		}, []reviewResult{posted(0)}, 1, "approval_history"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, m := mergeEnv(t, always)
			tk := okTask(e)
			if tc.mod != nil {
				tc.mod(e, m, &tk)
			}
			e.p.maybeAutoMerge(context.Background(), tk, 7, tc.rs, tc.n)
			if m.count() != 0 {
				t.Fatalf("the broker was asked to merge: %v", m.merges)
			}
			evs := e.autoMergeEvents(t)
			if len(evs) != 1 || evs[0].Payload["code"] != tc.want {
				t.Fatalf("ledger %+v, want code %s", evs, tc.want)
			}
		})
	}
}

// The boundary itself still merges: exactly 5 files and exactly 150 lines.
func TestAutoMergeSizeLimitsAreInclusive(t *testing.T) {
	e, m := mergeEnv(t, always)
	m.files, m.lines = 5, 150
	e.p.maybeAutoMerge(context.Background(), okTask(e), 7, []reviewResult{posted(0)}, 1)
	if m.count() != 1 {
		t.Fatal("5 files and 150 lines must merge")
	}
}

func (e *env) approve(t *testing.T, id int64) {
	t.Helper()
	ctx := context.Background()
	if err := e.p.st.Transition(ctx, id, store.StateQueued, store.StateNeedsApproval, ""); err != nil {
		t.Fatal(err)
	}
	if err := e.p.st.Transition(ctx, id, store.StateNeedsApproval, store.StateQueued, "approved"); err != nil {
		t.Fatal(err)
	}
}

// An ancestor of the auto-revise chain that once needed an approval blocks too;
// an unreadable link or a loop fails closed.
func TestAutoMergeLooksUpTheWholeAutoReviseChain(t *testing.T) {
	link := func(e *env, id, parent, root int64) {
		t.Helper()
		if err := os.MkdirAll(e.p.cfg.ReportDir, 0o700); err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(autoLink{Root: root, Parent: parent, Attempt: 1})
		if err := os.WriteFile(AutoPath(e.p.cfg.ReportDir, id), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	newT := func(e *env) int64 {
		id, err := e.p.st.CreateTask(context.Background(), store.Task{Repo: e.repo, Base: e.base, Prompt: "p", Class: "docs", Agent: "claude"})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	for _, tc := range []struct {
		name string
		prep func(e *env) store.Task
		want string
	}{
		{"clean chain merges", func(e *env) store.Task {
			p := newT(e)
			link(e, e.id, p, p)
			return okTask(e)
		}, ""},
		{"parent once needed approval", func(e *env) store.Task {
			p := newT(e)
			e.approve(t, p)
			link(e, e.id, p, p)
			return okTask(e)
		}, "approval_history"},
		{"grandparent once needed approval", func(e *env) store.Task {
			p, g := newT(e), newT(e)
			e.approve(t, g)
			link(e, e.id, p, g)
			link(e, p, g, g)
			return okTask(e)
		}, "approval_history"},
		{"unreadable link", func(e *env) store.Task {
			if err := os.MkdirAll(e.p.cfg.ReportDir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(AutoPath(e.p.cfg.ReportDir, e.id), []byte("{not json"), 0o600); err != nil {
				t.Fatal(err)
			}
			return okTask(e)
		}, "check_failed"},
		{"a loop", func(e *env) store.Task {
			p := newT(e)
			link(e, e.id, p, p)
			link(e, p, e.id, e.id)
			return okTask(e)
		}, "check_failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, m := mergeEnv(t, always)
			tk := tc.prep(e)
			e.p.maybeAutoMerge(context.Background(), tk, 7, []reviewResult{posted(0)}, 1)
			want := tc.want
			if want == "" {
				want = "merged"
			}
			evs := e.autoMergeEvents(t)
			if len(evs) != 1 || evs[0].Payload["code"] != want || (m.count() == 1) != (tc.want == "") {
				t.Fatalf("ledger %+v merges %v, want %s", evs, m.merges, want)
			}
		})
	}
}

func TestAutoMergeDoesNothingWithoutTheSwitch(t *testing.T) {
	for name, on := range map[string]func(context.Context, string) bool{
		"nil reader": nil,
		"off":        func(context.Context, string) bool { return false },
	} {
		e, m := mergeEnv(t, on)
		e.p.maybeAutoMerge(context.Background(), okTask(e), 7, []reviewResult{posted(0)}, 1)
		if m.count() != 0 || len(e.autoMergeEvents(t)) != 0 {
			t.Fatalf("%s: merges %v ledger %v", name, m.merges, e.autoMergeEvents(t))
		}
		if got, _ := e.p.st.AutoMergeCodes(context.Background(), []int64{e.id}); len(got) != 0 {
			t.Fatalf("%s: a switch that is off stored %v", name, got)
		}
	}
}

func TestAutoMergeRecordsTheBrokersAnswerAndNeverRetries(t *testing.T) {
	for _, answer := range []string{"unknown", "sha_mismatch", "cap_reached", "BAD CODE", ""} {
		e, m := mergeEnv(t, always)
		m.answer = answer
		e.p.maybeAutoMerge(context.Background(), okTask(e), 7, []reviewResult{posted(0)}, 1)
		want := answer
		if !mrCodeRe.MatchString(answer) {
			want = "unknown"
		}
		evs := e.autoMergeEvents(t)
		if m.count() != 1 || len(evs) != 1 || evs[0].Payload["code"] != want {
			t.Fatalf("answer %q: merges %v ledger %+v, want %s", answer, m.merges, evs, want)
		}
		// the same code is kept with the task so the console can say why it was not merged
		if got, err := e.p.st.AutoMergeCodes(context.Background(), []int64{e.id}); err != nil || got[e.id] != want {
			t.Fatalf("answer %q: stored %v %v, want %s", answer, got, err, want)
		}
	}
}

func TestAutoMergeRefusesWhenNoMergerIsWired(t *testing.T) {
	e := newEnv(t, withReview(okMR(), &fakeReviewer{code: "posted"}, "draft_pr", "ai_review"))
	e.p.cfg.AutoMergeOn = always
	e.p.maybeAutoMerge(context.Background(), okTask(e), 7, []reviewResult{posted(0)}, 1)
	// okMR has no ChangeSize: the size check refuses first, then (never reached) the merger
	evs := e.autoMergeEvents(t)
	if len(evs) != 1 || evs[0].Payload["code"] != "unsupported" {
		t.Fatalf("ledger %+v", evs)
	}
}

// Through the whole hook: PR created, reviewers done, then the decision. The
// fake reviewer reports no warn counts (Known false), so nothing merges; with a
// reviewer that reports 0 it does, once, with the gate's head.
type warnReviewer struct {
	*fakeReviewer
	warns int
	known bool
}

func (w *warnReviewer) ReviewWarns(id int64, reviewer string) (int, bool) { return w.warns, w.known }

func TestAutoMergeThroughTheReviewHook(t *testing.T) {
	for _, tc := range []struct {
		name  string
		warns int
		known bool
		merge bool
		code  string
	}{{"no count from the broker", 0, false, false, "review_incomplete"}, {"a warn", 1, true, false, "review_warn"}, {"clean", 0, true, true, "merged"}} {
		t.Run(tc.name, func(t *testing.T) {
			m := &fakeMerger{fakeMR: okMR(), answer: "merged", files: 1, lines: 3, sizeOK: true}
			r := &warnReviewer{fakeReviewer: &fakeReviewer{code: "posted"}, warns: tc.warns, known: tc.known}
			e := newEnv(t, withReview(m, r, "draft_pr", "ai_review"))
			e.p.cfg.AutoMergeOn = always
			tk := e.drain()
			e.p.waitReviews()
			if tk.MRState != store.MRCreated {
				t.Fatalf("mr state %q", tk.MRState)
			}
			evs := e.autoMergeEvents(t)
			if len(evs) != 1 || evs[0].Payload["code"] != tc.code || (m.count() == 1) != tc.merge {
				t.Fatalf("ledger %+v merges %v", evs, m.merges)
			}
			if tc.merge && !strings.HasSuffix(m.merges[0], fmt.Sprintf(" 7 %s %d", tk.HeadSHA, tk.ID)) {
				t.Fatalf("merge call %q", m.merges[0])
			}
		})
	}
}

// ChangeSize says "unknown" whenever the reviewers could not have seen the whole
// change: a deleted file, a binary file, an unusual path. A plain small change is
// counted.
func TestChangeSizeIsKnownOnlyWhenTheReviewersSawEverything(t *testing.T) {
	mk := func(edit func(repo string)) (*BrokerMR, store.Task) {
		repo := t.TempDir()
		git(t, repo, "init", "-q")
		writeFile(t, repo, "keep.txt", "one\ntwo\nthree\n")
		writeFile(t, repo, "gone.txt", "bye\n")
		git(t, repo, "add", "-A")
		git(t, repo, "commit", "-q", "-m", "base")
		base := git(t, repo, "rev-parse", "HEAD")
		edit(repo)
		git(t, repo, "add", "-A")
		git(t, repo, "commit", "-q", "-m", "head")
		head := git(t, repo, "rev-parse", "HEAD")
		return &BrokerMR{ReportDir: t.TempDir(), Git: realGit(t)}, store.Task{ID: 5, Repo: repo, Base: base, HeadSHA: head}
	}
	for _, tc := range []struct {
		name  string
		edit  func(repo string)
		ok    bool
		files int
		lines int64
	}{
		{"plain small change", func(r string) {
			writeFile(t, r, "keep.txt", "one\ntwo\nthree\nfour\n")
			writeFile(t, r, "a.go", "package a\n")
		}, true, 2, 2},
		{"a deleted file", func(r string) { _ = os.Remove(r + "/gone.txt") }, false, 1, 1},
		{"a binary file", func(r string) { writeFile(t, r, "img.bin", "\x00\x01\x02bin\x00") }, false, 1, 0},
		{"an unusual path", func(r string) { writeFile(t, r, "dir with space/b.txt", "b\n") }, false, 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, tk := mk(tc.edit)
			files, lines, ok := b.ChangeSize(context.Background(), tk)
			if ok != tc.ok || (tc.ok && (files != tc.files || lines != tc.lines)) {
				t.Fatalf("files %d lines %d ok %v, want ok %v (%d, %d)", files, lines, ok, tc.ok, tc.files, tc.lines)
			}
		})
	}
}

// A task built on another task (revise, repair) never merges by itself, and a
// root whose middle link is gone still has its approval history counted.
func TestAutoMergeRefusesLinkedTasksAndKeepsTheRootHistory(t *testing.T) {
	put := func(e *env, path string) {
		if err := os.MkdirAll(e.p.cfg.ReportDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for name, mark := range map[string]func(e *env) string{
		"revise": func(e *env) string { return RevisePath(e.p.cfg.ReportDir, e.id) },
		"repair": func(e *env) string { return RepairPath(e.p.cfg.ReportDir, e.id) },
	} {
		e, m := mergeEnv(t, always)
		put(e, mark(e))
		e.p.maybeAutoMerge(context.Background(), okTask(e), 7, []reviewResult{posted(0)}, 1)
		evs := e.autoMergeEvents(t)
		if m.count() != 0 || len(evs) != 1 || evs[0].Payload["code"] != "linked_task" {
			t.Fatalf("%s: merges %v ledger %+v", name, m.merges, evs)
		}
	}
	e, m := mergeEnv(t, always)
	root, err := e.p.st.CreateTask(context.Background(), store.Task{Repo: e.repo, Base: e.base, Prompt: "p", Class: "docs", Agent: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	mid := root + 100 // a parent whose own link file is missing
	e.approve(t, root)
	b, _ := json.Marshal(autoLink{Root: root, Parent: mid, Attempt: 1})
	put(e, AutoPath(e.p.cfg.ReportDir, e.id))
	if err := os.WriteFile(AutoPath(e.p.cfg.ReportDir, e.id), b, 0o600); err != nil {
		t.Fatal(err)
	}
	e.p.maybeAutoMerge(context.Background(), okTask(e), 7, []reviewResult{posted(0)}, 1)
	evs := e.autoMergeEvents(t)
	if m.count() != 0 || len(evs) != 1 || evs[0].Payload["code"] != "approval_history" {
		t.Fatalf("merges %v ledger %+v", m.merges, evs)
	}
}
