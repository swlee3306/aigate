package store

import (
	"context"
	"testing"
)

// W3d-1: a skipped merge request may carry exactly one code, "policy" (orchd
// did not ask because draft_pr is not allowed); any other code, or data, is
// refused as before.
func TestSkippedMRCarriesOnlyThePolicyCode(t *testing.T) {
	s, _ := openTemp(t)
	ctx := context.Background()
	id, _ := s.CreateTask(ctx, Task{Repo: "/r", Base: "b", Prompt: "p"})
	s.db.Exec(`UPDATE tasks SET state='done' WHERE id=?`, id)
	for _, c := range []string{"upstream_error", "bad_url", "Policy", "policy ", "repo_not_mapped"} {
		if err := s.SetMR(ctx, id, "", 0, "", MRSkipped, c); err == nil {
			t.Fatalf("skipped with code %q accepted", c)
		}
	}
	if err := s.SetMR(ctx, id, "orch/1", 0, "", MRSkipped, MRCodePolicy); err != nil {
		t.Fatal(err)
	}
	got, _ := s.GetTask(ctx, id)
	if got.MRState != MRSkipped || got.MRCode != "policy" {
		t.Fatalf("%+v", got)
	}
	// from skipped/policy the retry path may still record created
	if err := s.SetMRFrom(ctx, id, []string{MRSkipped}, "orch/1", 3, "https://g/x/-/merge_requests/3", MRCreated, ""); err != nil {
		t.Fatal(err)
	}
}
