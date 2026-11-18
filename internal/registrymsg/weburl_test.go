package registrymsg

import (
	"strings"
	"testing"
)

// docs/59 (U-D2, U-D3): a GitLab provider's web root (web_url) is a signed
// set_provider field. The value rule is broker.json's gitlab_web_urls rule
// (docs/49) plus "" (no value), kept in one place here.

func TestValidProviderWebURL(t *testing.T) {
	long := "http://" + strings.Repeat("a", 200-len("http://")) // exactly 200 bytes
	for _, s := range []string{
		"", // no value: the comparison root falls back (config, then base_url)
		"http://192.168.0.100:18082",
		"https://git.example.com:8443",
		"https://GitLab.Example", // compared exactly as written: case is not folded
		"http://127.0.0.1:1",     // never dialed, so no address policy
		"http://[fd00::1]:8080",
		"http://lan.example",
		long,
	} {
		if !ValidProviderWebURL(s) {
			t.Errorf("refused %q", s)
		}
	}
	for name, s := range map[string]string{
		"path":           "http://lan.example/gitlab",
		"trailing slash": "http://lan.example/",
		"userinfo":       "http://u:p@lan.example",
		"user only":      "http://u@lan.example",
		"query":          "http://lan.example?x=1",
		"empty query":    "http://lan.example?",
		"fragment":       "http://lan.example#x",
		"ftp":            "ftp://lan.example",
		"upper scheme":   "HTTP://lan.example",
		"no scheme":      "lan.example:1",
		"no host":        "http://",
		"201 bytes":      long + "a",
		"control char":   "http://lan.example\x01",
		"newline":        "http://lan.example\n",
		"space":          "http://lan .example",
		"leading space":  " http://lan.example",
		"non-ascii":      "http://läan.example",
		"empty port":     "http://lan.example:",
		"bad port":       "http://lan.example:x",
		"escaped host":   "http://a%20b.example",
	} {
		if ValidProviderWebURL(s) {
			t.Errorf("%s: accepted %q", name, s)
		}
	}
}

func TestSetProviderSignsWebURL(t *testing.T) {
	got, err := CanonicalChange(ActionSetProvider, "gl", providerFields())
	want := `{"action":"set_provider","fields":{"base_url":"http://100.64.0.10:18082","kind":"gitlab","ssh_url":"ssh://git@100.64.0.10:22","token_ref":"gitlab-admin","web_url":""},"subject":"gl"}`
	if err != nil || string(got) != want {
		t.Fatalf("golden set_provider: %s %v", got, err)
	}
	f := providerFields()
	f["web_url"] = "http://192.168.0.100:18082"
	got, err = CanonicalChange(ActionSetProvider, "gl", f)
	want = `{"action":"set_provider","fields":{"base_url":"http://100.64.0.10:18082","kind":"gitlab","ssh_url":"ssh://git@100.64.0.10:22","token_ref":"gitlab-admin","web_url":"http://192.168.0.100:18082"},"subject":"gl"}`
	if err != nil || string(got) != want {
		t.Fatalf("golden set_provider with web_url: %s %v", got, err)
	}
	// a different web root is a different change
	h1, _ := ChangeHash(ActionSetProvider, "gl", providerFields())
	h2, _ := ChangeHash(ActionSetProvider, "gl", f)
	if h1 == "" || h1 == h2 {
		t.Fatal("web_url is not covered by the change hash")
	}
	// the field is required (empty allowed), a string, and follows the rule
	miss := providerFields()
	delete(miss, "web_url")
	if _, err := CanonicalChange(ActionSetProvider, "gl", miss); err == nil {
		t.Error("missing web_url accepted")
	}
	for _, bad := range []any{true, "http://lan.example/", "ftp://lan.example", "http://u@lan.example", "http://lan.example\x01"} {
		f := providerFields()
		f["web_url"] = bad
		if _, err := CanonicalChange(ActionSetProvider, "gl", f); err == nil {
			t.Errorf("web_url %q accepted", bad)
		}
	}
	// the schema layer does not know the provider's kind rule: a GitHub
	// set_provider with a web root is refused by the broker's shape stage and
	// by orchd, not here (the browser checks fields one by one too)
	g := githubProviderFields()
	g["web_url"] = "http://lan.example"
	if _, err := CanonicalChange(ActionSetProvider, "gh", g); err != nil {
		t.Errorf("schema refused a well-formed field: %v", err)
	}
}
