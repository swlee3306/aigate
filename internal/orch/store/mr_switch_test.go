package store

import (
	"context"
	"testing"
)

// docs/42: a skipped merge request may also carry "switch" (the project's PR
// switch was off and the broker refused with switched_off).
func TestSkippedMRCarriesTheSwitchCode(t *testing.T) {
	s, _ := openTemp(t)
	ctx := context.Background()
	id, _ := s.CreateTask(ctx, Task{Repo: "/r", Base: "b", Prompt: "p"})
	s.db.Exec(`UPDATE tasks SET state='done' WHERE id=?`, id)
	for _, c := range []string{"Switch", "switch ", "switched_off"} {
		if err := s.SetMR(ctx, id, "", 0, "", MRSkipped, c); err == nil {
			t.Fatalf("skipped with code %q accepted", c)
		}
	}
	if err := s.SetMR(ctx, id, "", 0, "", MRSkipped, MRCodeSwitch); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetTask(ctx, id); got.MRState != MRSkipped || got.MRCode != "switch" {
		t.Fatalf("%+v", got)
	}
	if err := s.SetMR(ctx, id, "", 0, "", MRSkipped, MRCodeSwitch); err != nil || MRCodeSwitch == MRCodePolicy {
		t.Fatal(err)
	}
}
