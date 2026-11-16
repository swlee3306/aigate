package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// docs/43: GET /api/v1/tasks/{id}/diagnosis.

func diagURL(id int64) string { return fmt.Sprintf("/api/v1/tasks/%d/diagnosis", id) }

const goodDiagFile = `{"cause":"병합에서 max_of가 사라졌습니다.","evidence":"cannot import name 'max_of'","proposal":"calc/core.py에 max_of를 되살리세요.","confidence":"high","created_at":"2026-11-17T01:02:03Z"}`

func writeDiag(t *testing.T, dir string, id int64, body string) string {
	t.Helper()
	p := filepath.Join(dir, fmt.Sprintf("%d.diagnosis.json", id))
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestDiagnosisServedWithFixedShape(t *testing.T) {
	e, dir := reportEnv(t)
	id := e.reportTask(t, "")
	writeDiag(t, dir, id, goodDiagFile)
	code, b := e.do(t, "GET", diagURL(id), "")
	if code != 200 {
		t.Fatalf("got %d %s", code, b)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil || len(m) != 5 || m["cause"] != "병합에서 max_of가 사라졌습니다." ||
		m["evidence"] != "cannot import name 'max_of'" || m["proposal"] != "calc/core.py에 max_of를 되살리세요." ||
		m["confidence"] != "high" || m["created_at"] != "2026-11-17T01:02:03Z" {
		t.Fatalf("body %s", b)
	}
}

func TestDiagnosisMissingOrUnusableIs404(t *testing.T) {
	e, dir := reportEnv(t)
	id := e.reportTask(t, "")
	code, b := e.do(t, "GET", diagURL(id), "")
	if code != 404 || v1Code(b) != "diagnosis_not_found" {
		t.Fatalf("absent: %d %s", code, b)
	}
	for name, body := range map[string]string{
		"analysis kept":    strings.Replace(goodDiagFile, `"confidence"`, `"analysis":"x","confidence"`, 1),
		"missing field":    `{"cause":"c","evidence":"","proposal":"p","confidence":"low"}`,
		"bad confidence":   strings.Replace(goodDiagFile, `"high"`, `"certain"`, 1),
		"high, no quote":   strings.Replace(goodDiagFile, `"cannot import name 'max_of'"`, `""`, 1),
		"empty cause":      strings.Replace(goodDiagFile, `"병합에서 max_of가 사라졌습니다."`, `" "`, 1),
		"bad time":         strings.Replace(goodDiagFile, `2026-11-17T01:02:03Z`, `yesterday`, 1),
		"trailing data":    goodDiagFile + `{}`,
		"not json":         `<b>x</b>`,
		"too long cause":   strings.Replace(goodDiagFile, `"병합에서 max_of가 사라졌습니다."`, `"`+strings.Repeat("가", 301)+`"`, 1),
		"line break":       strings.Replace(goodDiagFile, `되살리세요.`, `되살리세요.\n<script>`, 1),
		"oversized file":   strings.Replace(goodDiagFile, `"high"`, `"high"`+strings.Repeat(" ", 17<<10), 1),
		"case variant key": strings.Replace(goodDiagFile, `"cause"`, `"Cause"`, 1),
	} {
		writeDiag(t, dir, id, body)
		code, b := e.do(t, "GET", diagURL(id), "")
		if code != 404 || v1Code(b) != "diagnosis_not_found" || strings.Contains(string(b), "script") {
			t.Fatalf("%s: %d %s", name, code, b)
		}
	}
	// a symlink in place of the file is never followed
	os.Remove(filepath.Join(dir, fmt.Sprintf("%d.diagnosis.json", id)))
	outside := filepath.Join(filepath.Dir(dir), "x.json")
	if err := os.WriteFile(outside, []byte(goodDiagFile), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, fmt.Sprintf("%d.diagnosis.json", id))); err != nil {
		t.Fatal(err)
	}
	if code, b := e.do(t, "GET", diagURL(id), ""); code != 404 {
		t.Fatalf("symlink: %d %s", code, b)
	}
	// an unknown task is the task 404; a bad id is 400
	if code, b := e.do(t, "GET", diagURL(9999), ""); code != 404 || v1Code(b) != "not_found" {
		t.Fatalf("unknown task: %d %s", code, b)
	}
	if code, _ := e.do(t, "GET", "/api/v1/tasks/x/diagnosis", ""); code != 400 && code != 404 {
		t.Fatalf("bad id: %d", code)
	}
	// without a report dir nothing is served
	e2 := newEnv(t, noSteps{}, 1)
	id2 := e2.reportTask(t, "")
	if code, b := e2.do(t, "GET", diagURL(id2), ""); code != 404 || v1Code(b) != "diagnosis_not_found" {
		t.Fatalf("no report dir: %d %s", code, b)
	}
}

func TestDiagnosisNeedsAuthAndIsReadOnly(t *testing.T) {
	e, dir := reportEnv(t)
	id := e.reportTask(t, "")
	writeDiag(t, dir, id, goodDiagFile)
	srv := e.httpServer(t)
	code, _, b := httpDo(t, srv, "GET", diagURL(id), "", nil)
	if code != http.StatusUnauthorized || v1Code(b) != "unauthenticated" || strings.Contains(string(b), "max_of") {
		t.Fatalf("no credentials: %d %s", code, b)
	}
	for _, m := range []string{"POST", "PUT", "DELETE"} {
		if code, _ := e.do(t, m, diagURL(id), "{}"); code != http.StatusMethodNotAllowed {
			t.Fatalf("%s: %d", m, code)
		}
	}
}
