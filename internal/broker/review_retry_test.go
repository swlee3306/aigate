package broker

import (
	"strings"
	"testing"
)

// The OpenAI review producer names why it rejected an answer (a fixed code,
// never any text of the answer) and retries once for truncated, json_invalid
// and empty answers.

const (
	retryCap      = 1500
	secretAnswer  = "SEKRIT-MODEL-WORDS-4711"
	rawIncomplete = `RAW:{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"output":[{"type":"message","content":[{"type":"output_text","text":"{\"analysis\":\"` + secretAnswer + `"}]}],"usage":{"input_tokens":100,"output_tokens":1500}}`
	rawEmpty      = `RAW:{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"  "}]}],"usage":{"input_tokens":100,"output_tokens":3}}`
	rawRefusal    = `RAW:{"status":"completed","output":[{"type":"message","content":[{"type":"refusal","refusal":"` + secretAnswer + `"}]}],"usage":{"input_tokens":100,"output_tokens":9}}`
	invalidJSON   = `{"analysis":"` + secretAnswer + `","summary":`
	shapeBad      = `{"analysis":"` + secretAnswer + `","summary":"x","findings":[],"extra":1}`
	retryCapRaise = 3000 // min(2 x 1500, 4000)
)

// newRetryRev builds a review env with a 1500 token cap whose model answers
// the given texts in order (the last one repeats).
func newRetryRev(t *testing.T, limit int, budgetUSD float64, answers ...string) *revEnv {
	t.Helper()
	e := newRev(t, func(te *testEnv, t *testing.T) {
		te.set(t, []string{"openai", "max_output_tokens"}, retryCap)
		te.set(t, []string{"limits", "review_mr_per_hour"}, limit)
		if budgetUSD > 0 {
			te.set(t, []string{"limits", "weekly_budget_usd"}, budgetUSD)
		}
	})
	e.onAI = func(e *revEnv) {
		i := len(e.aiReqs) - 1
		if i >= len(answers) {
			i = len(answers) - 1
		}
		e.aiText = answers[i]
	}
	return e
}

func (e *revEnv) reqCap(i int) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return int(e.aiReqs[i]["max_output_tokens"].(float64))
}

func (e *revEnv) logLines() string { return e.logs.String() }

func (e *revEnv) assertLogClean(diffMarks ...string) {
	e.t.Helper()
	l := e.logLines()
	for _, bad := range append([]string{secretAnswer, "func healthz", "ok_status"}, diffMarks...) {
		if strings.Contains(l, bad) {
			e.t.Fatalf("the log shows model or diff text %q:\n%s", bad, l)
		}
	}
}

func (e *revEnv) rejectedLines() []string {
	var out []string
	for _, ln := range strings.Split(e.logLines(), "\n") {
		if strings.Contains(ln, "openai answer rejected") {
			out = append(out, ln[strings.Index(ln, "review_mr:"):])
		}
	}
	return out
}

func TestReviewRejectReasonsClassifiedAndLogged(t *testing.T) {
	cases := []struct {
		name, answer, reason string
		retried              bool
	}{
		{"truncated", rawIncomplete, "truncated", true},
		{"empty", rawEmpty, "empty", true},
		{"json_invalid", invalidJSON, "json_invalid", true},
		{"shape", shapeBad, "shape", false},
		{"refusal", rawRefusal, "refusal", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newRetryRev(t, 10, 0, c.answer)
			e.wantReview(e.args("webapp-local", 41), "bad_review")
			want := 1
			if c.retried {
				want = 2
			}
			if e.aiHits() != want || e.posts() != 0 {
				t.Fatalf("requests %d (want %d), posts %d", e.aiHits(), want, e.posts())
			}
			lines := e.rejectedLines()
			if len(lines) != want {
				t.Fatalf("log lines %v", lines)
			}
			for _, ln := range lines {
				if !strings.Contains(ln, "reason="+c.reason) || !strings.Contains(ln, "out_tokens=") || !strings.Contains(ln, "cap=") {
					t.Fatalf("line %q", ln)
				}
			}
			e.assertLogClean()
			t.Log(strings.Join(lines, " | "))
		})
	}
}

func TestReviewRetryAfterTruncatedUsesLargerCap(t *testing.T) {
	e := newRetryRev(t, 10, 0, rawIncomplete, modelAnswer(revOpinion))
	e.wantReview(e.args("webapp-local", 41), "")
	if e.aiHits() != 2 || e.posts() != 1 {
		t.Fatalf("requests %d posts %d", e.aiHits(), e.posts())
	}
	if e.reqCap(0) != retryCap || e.reqCap(1) != retryCapRaise {
		t.Fatalf("caps %d %d", e.reqCap(0), e.reqCap(1))
	}
	if e.reqCap(1) > 4000 || e.reqCap(1) > 2*retryCap {
		t.Fatal("retry cap above the limits")
	}
	e.assertLogClean()
	t.Log(strings.Join(e.rejectedLines(), " | "))
}

func TestReviewRetryCapIsCeilinged(t *testing.T) {
	for in, want := range map[int64]int64{1500: 3000, 2500: 4000, 3999: 4000, 4000: 4000, 4096: 4096, 100: 200} {
		if got := retryOutputCap(in); got != want {
			t.Fatalf("retryOutputCap(%d) = %d, want %d", in, got, want)
		}
	}
}

// With the default 4096 cap a truncated answer cannot get a larger cap, so it
// is not retried (the same request would only cost twice).
func TestReviewTruncatedAtCeilingIsNotRetried(t *testing.T) {
	e := newRev(t, nil)
	e.setAI(rawIncomplete)
	e.wantReview(e.args("webapp-local", 41), "bad_review")
	if e.aiHits() != 1 {
		t.Fatalf("requests %d", e.aiHits())
	}
}

func TestReviewRetryAfterInvalidJSONKeepsCap(t *testing.T) {
	e := newRetryRev(t, 10, 0, invalidJSON, modelAnswer(revOpinion))
	e.wantReview(e.args("webapp-local", 41), "")
	if e.aiHits() != 2 || e.reqCap(0) != retryCap || e.reqCap(1) != retryCap {
		t.Fatalf("requests %d caps %d %d", e.aiHits(), e.reqCap(0), e.reqCap(1))
	}
	e.assertLogClean()
}

func TestReviewShapeFailureIsNotRetried(t *testing.T) {
	e := newRetryRev(t, 10, 0, shapeBad, modelAnswer(revOpinion))
	e.wantReview(e.args("webapp-local", 41), "bad_review")
	if e.aiHits() != 1 {
		t.Fatalf("requests %d", e.aiHits())
	}
}

func TestReviewTwoFailuresSpendLimiterAndBudgetTwice(t *testing.T) {
	e := newRetryRev(t, 10, 0, rawIncomplete, invalidJSON)
	before := e.s.State.ReviewMR.Remaining()
	e.wantReview(e.args("webapp-local", 41), "bad_review")
	if e.aiHits() != 2 {
		t.Fatalf("requests %d", e.aiHits())
	}
	if used := before - e.s.State.ReviewMR.Remaining(); used != 2 {
		t.Fatalf("limiter charged %d times", used)
	}
	b := e.s.State.Budget
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.entries) != 2 {
		t.Fatalf("ledger entries %d", len(b.entries))
	}
	// each entry settled to the reported usage (100 in / 1500 out, 100 in / 50 out),
	// none is left at its worst-case reservation
	if b.entries[0].MicroUSD != 250+15000 || b.entries[1].MicroUSD != 250+500 {
		t.Fatalf("ledger %+v", b.entries)
	}
	lines := e.rejectedLines()
	if len(lines) != 2 || !strings.Contains(lines[0], "reason=truncated") || !strings.Contains(lines[1], "reason=json_invalid") {
		t.Fatalf("log %v", lines)
	}
	t.Log(strings.Join(lines, " | "))
}

func TestReviewRetryBlockedByRateLimit(t *testing.T) {
	e := newRetryRev(t, 1, 0, rawIncomplete, modelAnswer(revOpinion))
	e.wantReview(e.args("webapp-local", 41), "rate_limited")
	if e.aiHits() != 1 {
		t.Fatalf("requests %d", e.aiHits())
	}
	if l := e.rejectedLines(); len(l) != 1 || !strings.Contains(l[0], "reason=truncated") {
		t.Fatalf("log %v", l)
	}
}

func TestReviewRetryBlockedByBudget(t *testing.T) {
	// probe: the first reservation (worst case at the 1500 cap)
	var worst1 int64
	p := newRetryRev(t, 10, 0, modelAnswer(revOpinion))
	p.onAI = func(e *revEnv) {
		b := e.s.State.Budget
		b.mu.Lock()
		worst1 = b.entries[0].MicroUSD
		b.mu.Unlock()
		e.aiText = modelAnswer(revOpinion)
	}
	p.wantReview(p.args("webapp-local", 41), "")
	// the retry's worst case is worst1 + 1500 more output tokens at 10 USD/Mtok;
	// the first attempt settles to 750. A limit between "worst2" and "750 + worst2"
	// lets the first call in and keeps the second out.
	worst2 := worst1 + 15000
	e := newRetryRev(t, 10, float64(worst2+100)/1e6, rawIncomplete, modelAnswer(revOpinion))
	e.wantReview(e.args("webapp-local", 41), "budget_exceeded")
	if e.aiHits() != 1 {
		t.Fatalf("requests %d", e.aiHits())
	}
	if l := e.rejectedLines(); len(l) != 1 || !strings.Contains(l[0], "reason=truncated") {
		t.Fatalf("log %v", l)
	}
}
