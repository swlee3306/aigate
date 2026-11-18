package broker

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// docs/37: the Korean PR body and its typed facts.

const factHead = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

func wantNoFactsBody(verdict string) string {
	return "orch가 작업 12번에 대해 만든 Draft MR입니다.\n\n" +
		"- 브랜치: `orch/12`\n" +
		"- 커밋: `" + factHead + "`\n" +
		"- 게이트 판정: " + verdict + "\n" +
		"\n확인할 점\n" +
		"- 병합은 사람이 합니다. orch는 이 MR을 병합하지 않습니다.\n"
}

func goodFacts() map[string]any {
	return map[string]any{
		"files": []any{
			map[string]any{"path": "cmd/app/main.go", "added": 10, "deleted": 4, "binary": false},
			map[string]any{"path": "assets/logo.png", "added": 0, "deleted": 0, "binary": true},
			map[string]any{"path": "docs/notes.md", "added": 2, "deleted": 0, "binary": false},
		},
		"files_total": 3, "added_total": 12, "deleted_total": 4,
		"checks": []any{
			map[string]any{"id": "unit", "passed": 10, "failed": 1, "errored": 0, "skipped": 0},
			map[string]any{"id": "lint", "passed": 3, "failed": 0, "errored": 0, "skipped": 0},
			map[string]any{"id": "e2e-web", "passed": 5, "failed": 0, "errored": 2, "skipped": 1},
		},
		"approved": true,
	}
}

// mrDescription runs create_mr on the legacy GitLab path and returns the
// description it sent (the call must succeed).
func (m *mrEnv) mrDescription(t *testing.T, a map[string]any) string {
	t.Helper()
	before := len(m.posts())
	if _, oerr := m.call(t, a); oerr != nil {
		t.Fatalf("create_mr failed: %s", oerr.Code)
	}
	ps := m.posts()
	if len(ps) != before+1 {
		t.Fatalf("posts %d -> %d", before, len(ps))
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(ps[len(ps)-1].Body), &body); err != nil {
		t.Fatal(err)
	}
	d, _ := body["description"].(string)
	return d
}

func newFactsEnv(t *testing.T) *mrEnv {
	return newMREnv(t, func(e *testEnv, t *testing.T) { e.set(t, []string{"limits", "create_mr_per_hour"}, 1000) })
}

func TestMRKoreanBodyWithoutFacts(t *testing.T) {
	m := newFactsEnv(t)
	if d := m.mrDescription(t, m.args()); d != wantNoFactsBody("pass") {
		t.Fatalf("body:\n%s", d)
	}
	a := m.args()
	a["verdict"] = "ok"
	a["facts"] = nil // null is "no facts"
	if d := m.mrDescription(t, a); d != wantNoFactsBody("통과(ok)") {
		t.Fatalf("body:\n%s", d)
	}
}

func TestMRKoreanBodyWithFacts(t *testing.T) {
	m := newFactsEnv(t)
	a := m.args()
	a["verdict"] = "ok"
	a["facts"] = goodFacts()
	want := "orch가 작업 12번에 대해 만든 Draft MR입니다.\n\n" +
		"- 브랜치: `orch/12`\n" +
		"- 커밋: `" + factHead + "`\n" +
		"- 게이트 판정: 통과(ok)\n" +
		"- 검사: unit 통과 10·실패 1, lint 통과 3, e2e-web 통과 5·오류 2·건너뜀 1\n" +
		"- 변경: 파일 3개, +12 −4\n" +
		"  - `cmd/app/main.go` (+10 −4)\n" +
		"  - `assets/logo.png` (바이너리)\n" +
		"  - `docs/notes.md` (+2 −0)\n" +
		"- 보호 파일 변경: 사람이 승인했습니다\n" +
		"\n확인할 점\n" +
		"- 시험과 설정 파일이 약해지지 않았는지 변경 내용에서 확인하세요.\n" +
		"- 병합은 사람이 합니다. orch는 이 MR을 병합하지 않습니다.\n"
	if d := m.mrDescription(t, a); d != want {
		t.Fatalf("body:\n%s\nwant:\n%s", d, want)
	}
}

func TestMRFactsPartsAndApprovedLines(t *testing.T) {
	m := newFactsEnv(t)
	// checks only, not approved: no change lines, no approval lines
	a := m.args()
	a["facts"] = map[string]any{"checks": []any{map[string]any{"id": "unit", "passed": 4, "failed": 0, "errored": 0, "skipped": 0}}, "approved": false}
	d := m.mrDescription(t, a)
	if !strings.Contains(d, "- 검사: unit 통과 4\n") || strings.Contains(d, "변경:") || strings.Contains(d, "보호 파일") || strings.Contains(d, "약해지지") {
		t.Fatalf("checks only:\n%s", d)
	}
	// files only, with more files than listed: "외 k개"
	files := []any{}
	for i := 0; i < 20; i++ {
		files = append(files, map[string]any{"path": fmt.Sprintf("pkg/f%02d.go", i), "added": 1, "deleted": 0, "binary": false})
	}
	a = m.args()
	a["facts"] = map[string]any{"files": files, "files_total": 25, "added_total": 30, "deleted_total": 0}
	d = m.mrDescription(t, a)
	if !strings.Contains(d, "- 변경: 파일 25개, +30 −0\n") || !strings.Contains(d, "  - `pkg/f19.go` (+1 −0)\n  - 외 5개\n") ||
		strings.Contains(d, "검사:") || strings.Contains(d, "보호 파일") {
		t.Fatalf("files only:\n%s", d)
	}
	// approved only: both approval lines
	a = m.args()
	a["facts"] = map[string]any{"approved": true}
	d = m.mrDescription(t, a)
	if !strings.Contains(d, "- 보호 파일 변경: 사람이 승인했습니다\n") || !strings.Contains(d, "확인할 점\n- 시험과 설정 파일이 약해지지 않았는지 변경 내용에서 확인하세요.\n- 병합은") {
		t.Fatalf("approved only:\n%s", d)
	}
	// an empty facts object: no fact lines at all
	a = m.args()
	a["facts"] = map[string]any{}
	if d = m.mrDescription(t, a); d != wantNoFactsBody("pass") {
		t.Fatalf("empty facts:\n%s", d)
	}
}

// Every rule violation drops the facts (the body is the plain one) and the
// PR is still created.
func TestMRBadFactsAreDroppedPRStillCreated(t *testing.T) {
	m := newFactsEnv(t)
	file := func(path string) map[string]any {
		return map[string]any{"path": path, "added": 1, "deleted": 1, "binary": false}
	}
	withFiles := func(fs ...any) map[string]any {
		return map[string]any{"files": fs, "files_total": len(fs) + 1, "added_total": 1, "deleted_total": 1}
	}
	many := []any{}
	for i := 0; i < 21; i++ {
		many = append(many, file(fmt.Sprintf("f%d.go", i)))
	}
	manyChecks := []any{}
	for i := 0; i < 13; i++ {
		manyChecks = append(manyChecks, map[string]any{"id": fmt.Sprintf("c%d", i), "passed": 1, "failed": 0, "errored": 0, "skipped": 0})
	}
	check := func(id string, n any) map[string]any {
		return map[string]any{"checks": []any{map[string]any{"id": id, "passed": n, "failed": 0, "errored": 0, "skipped": 0}}}
	}
	bad := map[string]any{
		"21 files":           map[string]any{"files": many, "files_total": 21, "added_total": 21, "deleted_total": 21},
		"dotdot":             withFiles(file("a/../etc/passwd")),
		"dotdot lead":        withFiles(file("../x")),
		"dotdot only":        withFiles(file("..")),
		"leading slash":      withFiles(file("/etc/passwd")),
		"space":              withFiles(file("a b.go")),
		"hangul":             withFiles(file("문서.md")),
		"hash":               withFiles(file("a#1.md")),
		"backtick":           withFiles(file("a`b")),
		"newline":            withFiles(file("a\nb")),
		"empty path":         withFiles(file("")),
		"long path":          withFiles(file(strings.Repeat("a", 161))),
		"secret path":        withFiles(file("AKIAIOSFODNN7EXAMPLE.txt")),
		"secret check id":    check("sk-abcdefghijklmnop0123456", 1),
		"bad check id":       check("Unit", 1),
		"check id space":     check("unit test", 1),
		"check id long":      check("a"+strings.Repeat("b", 32), 1),
		"13 checks":          map[string]any{"checks": manyChecks},
		"number over cap":    check("unit", 10_000_001),
		"negative":           check("unit", -1),
		"float":              check("unit", 1.5),
		"string number":      check("unit", "1"),
		"total over cap":     map[string]any{"files": []any{}, "files_total": 0, "added_total": 10_000_001, "deleted_total": 0},
		"total below listed": map[string]any{"files": []any{file("a.go"), file("b.go")}, "files_total": 1, "added_total": 2, "deleted_total": 2},
		"partial group":      map[string]any{"files": []any{file("a.go")}, "files_total": 1},
		"null files":         map[string]any{"files": nil, "files_total": 0, "added_total": 0, "deleted_total": 0},
		"unknown key":        map[string]any{"approved": true, "note": "hello"},
		"wrong case key":     map[string]any{"Approved": true},
		"wrong case file":    withFiles(map[string]any{"Path": "a.go", "added": 1, "deleted": 1, "binary": false}),
		"extra file key":     withFiles(map[string]any{"path": "a.go", "added": 1, "deleted": 1, "binary": false, "text": "x"}),
		"wrong case check":   map[string]any{"checks": []any{map[string]any{"ID": "unit", "passed": 1, "failed": 0, "errored": 0, "skipped": 0}}},
		"approved string":    map[string]any{"approved": "yes"},
		"facts string":       "the summary as free text",
		"facts array":        []any{1, 2},
		"facts number":       7,
	}
	for name, f := range bad {
		a := m.args()
		a["facts"] = f
		d := m.mrDescription(t, a)
		if d != wantNoFactsBody("pass") {
			t.Fatalf("%s: facts were used:\n%s", name, d)
		}
	}
}

// The request text never reaches the body, with or without facts.
func TestMRFactsNoRequestText(t *testing.T) {
	m := newFactsEnv(t)
	a := m.args()
	a["title_hint"] = "CanaryHint add the login page"
	a["summary"] = "CanarySummary from the request"
	a["actor"] = "session:canaryactor"
	a["facts"] = goodFacts()
	d := strings.ToLower(m.mrDescription(t, a))
	for _, c := range []string{"canaryhint", "canarysummary", "canaryactor", "healthz"} {
		if strings.Contains(d, c) {
			t.Fatalf("request text %q in the body:\n%s", c, d)
		}
	}
}

// The provider paths (GitHub PR, GitLab MR) build the same body.
func TestMRFactsProviderPathsSameBody(t *testing.T) {
	m := newMRP(t, true)
	m.ghRow("webapp-local")
	m.glRow("glproj")
	for _, id := range []string{"webapp-local", "glproj"} {
		a := m.mrArgs(id)
		a["verdict"] = "ok"
		a["facts"] = goodFacts()
		m.mustMR(a)
	}
	var ghBody, glBody string
	for _, r := range m.ghSeen() {
		if r.Method == "POST" {
			ghBody, _ = r.Body["body"].(string)
		}
	}
	for _, r := range m.glSeen() {
		if r.Method == "POST" {
			glBody, _ = r.Body["description"].(string)
		}
	}
	for what, b := range map[string]string{"github": ghBody, "gitlab": glBody} {
		if !strings.Contains(b, "- 게이트 판정: 통과(ok)\n- 검사: unit 통과 10·실패 1") ||
			!strings.Contains(b, "  - `assets/logo.png` (바이너리)\n") || !strings.Contains(b, "- 보호 파일 변경: 사람이 승인했습니다\n") {
			t.Fatalf("%s body:\n%s", what, b)
		}
	}
	// the two bodies differ only in what the provider calls a change request
	if !strings.Contains(ghBody, "Draft PR입니다") || !strings.Contains(ghBody, "이 PR을 병합하지 않습니다") ||
		!strings.Contains(glBody, "Draft MR입니다") || !strings.Contains(glBody, "이 MR을 병합하지 않습니다") {
		t.Fatalf("provider wording:\n%s\n---\n%s", ghBody, glBody)
	}
	if ghBody != strings.NewReplacer("MR", "PR").Replace(glBody) {
		t.Fatalf("bodies differ beyond the wording:\n%s\n---\n%s", ghBody, glBody)
	}
}

func TestDecodeFactsUnit(t *testing.T) {
	for _, raw := range []string{``, `null`, ` null `} {
		if _, ok := decodeFacts(json.RawMessage(raw)); ok {
			t.Fatalf("%q accepted", raw)
		}
	}
	f, ok := decodeFacts(json.RawMessage(`{"files":[{"path":"a/b.go","added":0,"deleted":10000000,"binary":false}],"files_total":1,"added_total":0,"deleted_total":10000000}`))
	if !ok || !f.HasFiles || len(f.Files) != 1 || f.DeletedTotal != 10_000_000 {
		t.Fatalf("%+v %v", f, ok)
	}
	// "..." and "a..b" are names, not ".." segments
	if _, ok := decodeFacts(json.RawMessage(`{"files":[{"path":"a..b/...","added":1,"deleted":0,"binary":false}],"files_total":1,"added_total":1,"deleted_total":0}`)); !ok {
		t.Fatal("a..b refused")
	}
	// trailing data after the facts object is refused
	if _, ok := decodeFacts(json.RawMessage(`{"approved":true} {}`)); ok {
		t.Fatal("trailing data accepted")
	}
}

// The words and the mark of the fixed sentences follow the provider: GitLab
// says MR and links "!N" ("#N" would name an issue there), GitHub and anything
// unknown keep PR and "#N". The marker (the duplicate check) never changes.
func TestWordingFollowsTheProviderKind(t *testing.T) {
	a := mrArgs{Task: 12, Branch: "orch/12", Head: factHead}
	for kind, want := range map[string][2]string{"gitlab": {"Draft MR입니다", "이 MR을 병합하지 않습니다"}, "github": {"Draft PR입니다", "이 PR을 병합하지 않습니다"}, "": {"Draft PR입니다", "이 PR을 병합하지 않습니다"}} {
		d := buildMRDescription(a, "pass", nil, kind)
		for _, w := range want {
			if !strings.Contains(d, w) {
				t.Fatalf("%q body lacks %q: %s", kind, w, d)
			}
		}
	}
	for kind, want := range map[string]string{
		"gitlab": "후속 MR !45이 만들어졌습니다. 이 MR은 필요하면 직접 닫아 주세요.",
		"github": "후속 PR #45이 만들어졌습니다. 이 PR은 필요하면 직접 닫아 주세요.",
		"":       "후속 PR #45이 만들어졌습니다. 이 PR은 필요하면 직접 닫아 주세요.",
	} {
		b, ok := noticeBody(12, noticeKindPR, 45, kind)
		if !ok || !strings.HasSuffix(b, "\n"+want) || !strings.HasPrefix(b, noticeMarker(12, noticeKindPR, 45)+"\n") {
			t.Fatalf("%q notice %q", kind, b)
		}
	}
	if b, _ := noticeBody(12, noticeKindStarted, 130, "gitlab"); !strings.HasSuffix(b, "완료되면 새 MR이 만들어집니다.") {
		t.Fatalf("gitlab started notice %q", b)
	}
	if b, _ := noticeBody(12, noticeKindStarted, 130, "github"); !strings.HasSuffix(b, "완료되면 새 PR이 만들어집니다.") {
		t.Fatalf("github started notice %q", b)
	}
}
