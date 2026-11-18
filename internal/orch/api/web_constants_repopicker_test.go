package api

import (
	"os"
	"strings"
	"testing"

	"aigate/internal/registrymsg"
)

// checkRepoPickerConstants is the "repopicker" subtest of
// TestConstantsAgreeWithWeb (docs/54): the repository picker's route is the
// one v1.go mounts, on the read tier (no requireWrite), and the shared search
// and page bounds are registrymsg's. The console's own copy is pinned by the
// web side's tests.
func checkRepoPickerConstants(t *testing.T) {
	v1, err := os.ReadFile("v1.go")
	if err != nil {
		t.Fatalf("v1.go must exist and be readable: %v", err)
	}
	route := `mux.HandleFunc("GET "+v1Prefix+"/providers/{id}/repos", h.providerRepos)`
	if !strings.Contains(string(v1), route) {
		t.Errorf("v1.go has no read-tier route %s", route)
	}
	if registrymsg.RepoListMaxPage != 50 || registrymsg.RepoListPerPage != 50 || ListReposPerActorHour != 120 {
		t.Errorf("bounds %d %d %d", registrymsg.RepoListMaxPage, registrymsg.RepoListPerPage, ListReposPerActorHour)
	}
	if !registrymsg.ValidRepoSearch(strings.Repeat("a", 100)) || registrymsg.ValidRepoSearch(strings.Repeat("a", 101)) || !registrymsg.ValidRepoSearch("team/app x.y_z-1") {
		t.Error("search rule")
	}
}
