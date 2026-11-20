package buildinfo

import "testing"

func TestFormat(t *testing.T) {
	full := "2a98350fe9c6abcdef0123456789abcdef012345"
	for _, c := range []struct {
		rev  string
		mod  bool
		want string
	}{
		{full, false, "2a98350fe9c6"},
		{full, true, "2a98350fe9c6+dirty"},
		{"2A98350FE9C6ff", false, "2a98350fe9c6"},
		{"", false, "unknown"},
		{"abc", true, "unknown"},
		{"zzzzzzzzzzzzzzzz", false, "unknown"},
		{"2a98350fe9c\n/etc/passwd", false, "unknown"},
	} {
		if got := Format(c.rev, c.mod); got != c.want {
			t.Errorf("Format(%q,%v)=%q want %q", c.rev, c.mod, got, c.want)
		}
	}
	for s, ok := range map[string]bool{"2a98350fe9c6": true, "2a98350fe9c6+dirty": true, "unknown": true,
		"": false, "2a98350fe9c": false, "2A98350FE9C6": false, "2a98350fe9c6+dirt": false, "2a98350fe9c6\n": false, "unstamped": false} {
		if Valid(s) != ok {
			t.Errorf("Valid(%q)=%v", s, !ok)
		}
	}
	if !Valid(Current()) {
		t.Errorf("Current() = %q", Current())
	}
}
