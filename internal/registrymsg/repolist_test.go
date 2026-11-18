package registrymsg

import (
	"strings"
	"testing"
)

// docs/54 R-D2: the search text of the repository picker and its page range.
func TestValidRepoSearch(t *testing.T) {
	for _, ok := range []string{"", "a", "team/app", "My App 2", "a.b_c-d", strings.Repeat("a", 100), " "} {
		if !ValidRepoSearch(ok) {
			t.Errorf("%q should be a search", ok)
		}
	}
	for _, bad := range []string{strings.Repeat("a", 101), "a&b", "a=b", "a?b", "a#b", "a%2F", "a+b", "a\nb", "a\tb", "한글", "a\x00", "a\\b", "‮a", "a'b", `a"b`, "a:b"} {
		if ValidRepoSearch(bad) {
			t.Errorf("%q should not be a search", bad)
		}
	}
	if RepoListMaxPage != 50 || RepoListPerPage != 50 {
		t.Fatalf("page bounds %d %d", RepoListMaxPage, RepoListPerPage)
	}
}
