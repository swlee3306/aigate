package broker

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// The review comment's text (task 58 on the live server): parentheses are
// kept in the prose, the evidence is shown in a code span with the quoted
// code intact, and a summary never says "nothing found" above a finding.

func TestReviewProseKeepsParentheses(t *testing.T) {
	for in, want := range map[string]string{
		"예외 상황(0, 1, 음수 …)을 확인하지 않습니다.": "예외 상황(0, 1, 음수 …)을 확인하지 않습니다.",
		"apply_discount(100, 0.5)":      "apply_discount(100, 0.5)",
		"(괄호만)":                         "(괄호만)",
		// link syntax still goes: without "[" and "]" no link can form
		"[click](https://evil.example)": "click(https evil.example)",
		"![i](x) [a](b)":                "i(x) a(b)",
		// mentions, references, code, emphasis: removed as before; "<" and
		// ">" are kept as the inert entities (TestReviewProseAngleEntities)
		"@alice @org/team #12 GH-3":  "alice org/team 12 GH 3",
		"<b>x</b> `c` **b** www.e.x": "&lt;b&gt;x&lt;/b&gt; c b www e.x",
		"see http://x (now)":         "see http x (now)",
		"max_of(a, b)":               "max_of(a, b)",
		"a‮(b)​\x07c\nd":             "a(b)c d",
		// the private stand-ins in the input never become a parenthesis
		"xyz": "xyz",
	} {
		if got := cleanReviewText(in, 200); got != want {
			t.Errorf("cleanReviewText(%q) = %q, want %q", in, got, want)
		}
	}
	// cleanLine (MR title and description) and the diagnosis keep removing them
	if got := cleanLine("f(x) max_of", 200); got != "fx maxof" {
		t.Fatalf("cleanLine changed: %q", got)
	}
	if got := cleanDiagnoseText("call max_of(a, b)", 200); got != "call max_ofa, b" {
		t.Fatalf("cleanDiagnoseText changed: %q", got)
	}
}

func TestReviewEvidenceCleanedForACodeSpan(t *testing.T) {
	long := strings.Repeat("가", 130)
	for in, want := range map[string]string{
		// the live case: round-trips unchanged
		"assert apply_discount(100, 0.5) == 50": "assert apply_discount(100, 0.5) == 50",
		// every backtick goes (a backtick would end the span)
		"x := `a` + ``b``": "x := a + b",
		// markup is inert inside the span and stays
		"[a](b) @bob #12 GH-3 <b>x</b> *y* _z_ a|b \\n": "[a](b) @bob #12 GH-3 <b>x</b> *y* _z_ a|b \\n",
		// "://" and "www." are still broken
		"see http://x and www.e.x": "see http x and www e.x",
		// control and format characters go, white space runs become one space
		"a‮b​c\x07d\n\t  e f": "abcd ef",
		"  padded  ":          "padded",
		long:                  strings.Repeat("가", 120),
	} {
		if got := cleanReviewEvidence(in, 120); got != want {
			t.Errorf("cleanReviewEvidence(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestReviewEvidenceInertInsideTheCodeSpan(t *testing.T) {
	ev := "f(`x`) [l](http://x) @bob #12 <b>y</b>"
	diff := revDiff + "+\t" + ev + "\n"
	op := ReviewOpinion{Summary: "요약", Findings: []ReviewFinding{{Severity: "warn", Path: "main.go", Note: "노트(1)", Evidence: ev}}}
	body, err := buildReviewComment(evidenceTarget(diff), op)
	if err != nil {
		t.Fatal(err)
	}
	want := "\n\n- 주의 `main.go`: 노트(1)\n  - 근거: `f(x) [l](http x) @bob #12 <b>y</b>`\n"
	if !strings.HasSuffix(body, want) {
		t.Fatalf("comment %q\nwant suffix %q", body, want)
	}
}

func TestReviewSummaryNeverContradictsFindings(t *testing.T) {
	for in, want := range map[string]string{
		"문제를 찾지 못했습니다.":                     withFindingsSummary,
		"문제를 찾지 못했습니다":                      withFindingsSummary,
		"문제를 찾지 못했습니다 . ,":                  withFindingsSummary,
		"문제를 찾지 못했습니다. 경계값(0) 시험이 없습니다.":    "경계값(0) 시험이 없습니다.",
		"문제를 찾지 못했습니다, 다만 음수 할인율을 보지 않습니다.": "다만 음수 할인율을 보지 않습니다.",
		"할인 함수의 경계값 시험이 없습니다.":              "할인 함수의 경계값 시험이 없습니다.",
		"경계값은 문제를 찾지 못했습니다.":                "경계값은 문제를 찾지 못했습니다.", // not leading: kept
	} {
		if got := summaryFor(in, 1); got != want {
			t.Errorf("summaryFor(%q, 1) = %q, want %q", in, got, want)
		}
		// without findings the summary is unchanged
		if got := summaryFor(in, 0); got != in {
			t.Errorf("summaryFor(%q, 0) = %q", in, got)
		}
	}
	diff := revDiff + "+\tassert f(1) == 1\n"
	f := ReviewFinding{Severity: "info", Path: "main.go", Note: "경계값 시험이 없습니다.", Evidence: "assert f(1) == 1"}
	// with a finding: the leading clause goes
	body, err := buildReviewComment(evidenceTarget(diff), ReviewOpinion{Summary: "문제를 찾지 못했습니다.", Findings: []ReviewFinding{f}})
	if err != nil || !strings.Contains(body, "\n\n"+withFindingsSummary+"\n\n- 참고 `main.go`: ") || strings.Contains(body, "문제를 찾지 못했습니다") {
		t.Fatalf("with a finding: %q %v", body, err)
	}
	// without findings, and with only a finding that is dropped (evidence not
	// in the diff): the "nothing found" form, summary exactly as today
	sum := "문제를 찾지 못했습니다. 경계값과 오류 처리를 봤습니다."
	for _, fs := range [][]ReviewFinding{nil, {{Severity: "warn", Path: "main.go", Note: "n", Evidence: "not in the diff"}}} {
		body, err := buildReviewComment(evidenceTarget(diff), ReviewOpinion{Summary: sum, Findings: fs})
		if want := noFindingsBody("openai", "OpenAI", "OpenAI 모델이", sum); err != nil || body != want {
			t.Fatalf("no findings:\n%q\nwant\n%q", body, want)
		}
	}
}

// The live task 58 finding, end to end through review_mr: the exact comment.
func TestReviewMRPostsTheDiscountFindingExactly(t *testing.T) {
	e := newRev(t, nil)
	a := e.args("webapp-local", 41)
	a["diff"] = revDiff + "diff --git a/test_discount.py b/test_discount.py\n--- a/test_discount.py\n+++ b/test_discount.py\n" +
		"@@ -0,0 +1,2 @@\n+def test_half():\n+    assert apply_discount(100, 0.5) == 50\n"
	a["files"] = []map[string]any{{"path": "main.go"}, {"path": "README.md"}, {"path": "test_discount.py"}}
	e.setAI(modelAnswer(`{"summary":"문제를 찾지 못했습니다.","findings":[` +
		`{"severity":"info","path":"test_discount.py","note":"예외 상황(0, 1, 음수 할인율)을 확인하는 시험이 없습니다.",` +
		`"evidence":"assert apply_discount(100, 0.5) == 50"}]}`))
	e.wantReview(a, "")
	want := "<!-- orch-ai-review task:12 head:" + revHead + " reviewer:openai -->\n" +
		"### AI 리뷰 의견 — OpenAI (참고용)\n" +
		"OpenAI 모델이 변경 내용만 보고 쓴 의견입니다. 틀릴 수 있고 게이트 판정과는 무관합니다.\n\n" +
		"지적 사항이 있습니다. 아래를 확인하세요.\n\n" +
		"- 참고 `test_discount.py`: 예외 상황(0, 1, 음수 할인율)을 확인하는 시험이 없습니다.\n" +
		"  - 근거: `assert apply_discount(100, 0.5) == 50`\n"
	if len(e.sGH.posted) != 1 || e.sGH.posted[0] != want {
		t.Fatalf("comment\n%q\nwant\n%q", e.sGH.posted, want)
	}
}

// "<" and ">" in review prose (live: "rate가 1 초과" was posted as "rate1"):
// kept as "&lt;" and "&gt;", which GitHub shows as the characters and which
// can never form a tag, an autolink or HTML.
func TestReviewProseAngleEntities(t *testing.T) {
	for in, want := range map[string]string{
		"rate > 1":    "rate &gt; 1",
		"a <= b":      "a &lt;= b",
		"x >= 0":      "x &gt;= 0",
		"rate가 1 > 0": "rate가 1 &gt; 0",
		// markup becomes inert text
		"<b>bold</b>":       "&lt;b&gt;bold&lt;/b&gt;",
		"<script>alert(1)":  "&lt;script&gt;alert(1)",
		"<http://x>":        "&lt;http x&gt;",
		"<img src=x>":       "&lt;img src=x&gt;",
		"<!-- c --> <@bob>": "&lt;-- c --&gt; &lt;bob&gt;",
		// a model-written entity loses its "&": only ours exist
		"&lt;b&gt; &amp; &#60; &#x3c;": "lt;bgt; amp; 60; x3c;",
		"a &< b":                       "a &lt; b",
		// the private stand-ins in the input never become "<" or ">"
		"abc": "abc",
	} {
		got := cleanReviewText(in, 200)
		if got != want {
			t.Errorf("cleanReviewText(%q) = %q, want %q", in, got, want)
		}
		if strings.ContainsAny(got, "<>") {
			t.Errorf("raw angle bracket in %q", got)
		}
		if n := strings.Count(got, "&"); n != strings.Count(got, "&lt;")+strings.Count(got, "&gt;") {
			t.Errorf("an & that is not ours in %q", got)
		}
	}
	// the cap counts each entity as 4 characters and never cuts one
	for _, max := range []int{maxReviewSummary, maxReviewNote, 7, 9} {
		for _, in := range []string{strings.Repeat("<", maxReviewSummary), strings.Repeat("a>", maxReviewSummary/2), "x" + strings.Repeat(" <", 150)} {
			got := cleanReviewText(in, max)
			if utf8.RuneCountInString(got) > max || got == "" {
				t.Errorf("max %d: %d runes %q", max, utf8.RuneCountInString(got), got)
			}
			if strings.Count(got, "&") != strings.Count(got, "&lt;")+strings.Count(got, "&gt;") || strings.HasSuffix(got, "&") || strings.Contains(strings.NewReplacer("&lt;", "", "&gt;", "").Replace(got), "&") {
				t.Errorf("max %d: entity cut in %q", max, got)
			}
		}
	}
	if got := cleanReviewText(strings.Repeat("<", maxReviewSummary), maxReviewSummary); got != strings.Repeat("&lt;", maxReviewSummary/4) {
		t.Errorf("300 x <: %q", got)
	}
	// the diagnosis and cleanLine still remove them (and keep stand-ins as before)
	if got := cleanDiagnoseText("rate > 1 ", 200); got != "rate 1 " {
		t.Errorf("cleanDiagnoseText changed: %q", got)
	}
	if got := cleanLine("a <= b", 200); got != "a = b" {
		t.Errorf("cleanLine changed: %q", got)
	}
	// end to end: the comment carries the entities, passes the secret scan
	// and the layout is unchanged
	diff := revDiff + "+\tif rate > 1 {\n"
	op := ReviewOpinion{Summary: strings.Repeat("a <= b ", 42), Findings: []ReviewFinding{{Severity: "warn", Path: "main.go", Note: "rate > 1 <script>x</script>", Evidence: "if rate > 1 {"}}}
	body, err := buildReviewComment(evidenceTarget(diff), op)
	if err != nil || LooksLikeSecret(body) {
		t.Fatalf("%q %v", body, err)
	}
	if !strings.Contains(body, "\n- 주의 `main.go`: rate &gt; 1 &lt;script&gt;x&lt;/script&gt;\n  - 근거: `if rate > 1 {`\n") || strings.Count(body, "\n") != 8 {
		t.Fatalf("comment %q", body)
	}
}
