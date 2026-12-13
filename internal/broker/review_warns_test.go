package broker

import "testing"

// A warn the posting filters drop still counts (docs/69): auto merge must not
// pass on a warning that never reached the comment.
func TestWarnFindingsCountsEveryWarnBeforeFiltering(t *testing.T) {
	op := ReviewOpinion{Findings: []ReviewFinding{
		{Severity: "info", Path: "a.go", Note: "n", Evidence: "e"},
		{Severity: "warn", Path: "not-sent.go", Note: "n", Evidence: "not in the diff"},
		{Severity: "warn", Path: "b.go", Note: "n", Evidence: "e"},
	}}
	if got := warnFindings(op); got != 2 {
		t.Fatalf("warns %d, want 2", got)
	}
	if warnFindings(ReviewOpinion{}) != 0 {
		t.Fatal("no findings: 0")
	}
}
