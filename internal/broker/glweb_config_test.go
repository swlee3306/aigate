package broker

import (
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
)

// docs/49: broker.json's optional gitlab_web_urls (see glweb_test.go).

// ---------- W-D1, W-D2: the setting ----------

func TestConfigGitLabWebURLs(t *testing.T) {
	long := "http://" + strings.Repeat("a", 200-len("http://")) // exactly 200 bytes
	many := func(n int) map[string]any {
		m := map[string]any{}
		for i := 0; i < n; i++ {
			m[fmt.Sprintf("gl-%d", i)] = "http://h.example"
		}
		return m
	}
	for name, tc := range map[string]struct {
		v  any
		ok bool
	}{
		"empty map":     {map[string]any{}, true},
		"lan with port": {map[string]any{"example-group-gitlab": "http://192.168.0.100:18082"}, true},
		// a value the address policy would refuse is fine: it is never dialed
		"loopback":   {map[string]any{"gl": "http://127.0.0.1:1"}, true},
		"https name": {map[string]any{"gl": "https://GitLab.Example"}, true},
		"ipv6":       {map[string]any{"gl": "http://[fd00::1]:8080"}, true},
		"200 bytes":  {map[string]any{"gl": long}, true},
		"20 entries": {many(20), true},
		"null":       {nil, true},

		"path":            {map[string]any{"gl": "http://lan.example/gitlab"}, false},
		"trailing slash":  {map[string]any{"gl": "http://lan.example/"}, false},
		"userinfo":        {map[string]any{"gl": "http://u:p@lan.example"}, false},
		"user only":       {map[string]any{"gl": "http://u@lan.example"}, false},
		"query":           {map[string]any{"gl": "http://lan.example?x=1"}, false},
		"empty query":     {map[string]any{"gl": "http://lan.example?"}, false},
		"fragment":        {map[string]any{"gl": "http://lan.example#x"}, false},
		"ftp":             {map[string]any{"gl": "ftp://lan.example"}, false},
		"upper scheme":    {map[string]any{"gl": "HTTP://lan.example"}, false},
		"no scheme":       {map[string]any{"gl": "lan.example:1"}, false},
		"no host":         {map[string]any{"gl": "http://"}, false},
		"empty":           {map[string]any{"gl": ""}, false},
		"201 bytes":       {map[string]any{"gl": long + "a"}, false},
		"control char":    {map[string]any{"gl": "http://lan.example\x01"}, false},
		"space":           {map[string]any{"gl": "http://lan .example"}, false},
		"non-ascii":       {map[string]any{"gl": "http://läan.example"}, false},
		"empty port":      {map[string]any{"gl": "http://lan.example:"}, false},
		"bad port":        {map[string]any{"gl": "http://lan.example:x"}, false},
		"bad provider id": {map[string]any{"Bad_ID": "http://lan.example"}, false},
		"empty id":        {map[string]any{"": "http://lan.example"}, false},
		"21 entries":      {many(21), false},
		"not a string":    {map[string]any{"gl": 1}, false},
		"not an object":   {[]string{"http://lan.example"}, false},
	} {
		te := newTestEnv(t)
		if tc.v != nil {
			te.set(t, []string{"gitlab_web_urls"}, tc.v)
		} else if name == "null" {
			b, _ := os.ReadFile(te.CfgPath)
			os.WriteFile(te.CfgPath, []byte(strings.Replace(string(b), `{`, `{"gitlab_web_urls":null,`, 1)), 0o644)
		}
		cfg, err := LoadConfigOpts(te.CfgPath, te.loadOpts())
		if (err == nil) != tc.ok {
			t.Errorf("%s: err %v", name, err)
			continue
		}
		if err != nil {
			for _, leak := range []string{"lan.example", "Bad_ID", "u:p"} {
				if strings.Contains(err.Error(), leak) {
					t.Errorf("%s: error echoes a value: %v", name, err)
				}
			}
		}
		if name == "lan with port" && cfg.GitLabWebURLs["example-group-gitlab"] != "http://192.168.0.100:18082" {
			t.Errorf("value not kept: %v", cfg.GitLabWebURLs)
		}
		if name == "https name" && cfg.GitLabWebURLs["gl"] != "https://GitLab.Example" {
			t.Errorf("value normalised: %v", cfg.GitLabWebURLs)
		}
	}
	// absent: no pins
	if cfg := newTestEnv(t).load(t); len(cfg.GitLabWebURLs) != 0 {
		t.Fatalf("absent: %v", cfg.GitLabWebURLs)
	}
	// a duplicate key is refused (encoding/json would silently keep the last)
	for _, dup := range []string{
		`{"gitlab_web_urls":{"gl":"http://a.example","gl":"http://b.example"},`,
		`{"gitlab_web_urls":{"gl":"http://a.example"},"gitlab_web_urls":{"gl":"http://b.example"},`,
	} {
		te := newTestEnv(t)
		b, _ := os.ReadFile(te.CfgPath)
		os.WriteFile(te.CfgPath, []byte(strings.Replace(string(b), `{`, dup, 1)), 0o644)
		if _, err := LoadConfigOpts(te.CfgPath, te.loadOpts()); err == nil {
			t.Errorf("duplicate accepted: %s", dup)
		}
	}
}

// A refused setting refuses start (New is never reached: LoadConfig fails),
// and loading the setting performs no lookup or connection.
func TestConfigGitLabWebURLsLoadIsOffline(t *testing.T) {
	te := newTestEnv(t)
	te.set(t, []string{"gitlab_web_urls"}, map[string]any{"gl": "http://never-resolved.invalid:1"})
	old := http.DefaultTransport
	http.DefaultTransport = roundTripFail{t}
	defer func() { http.DefaultTransport = old }()
	cfg := te.load(t)
	if cfg.GitLabWebURLs["gl"] != "http://never-resolved.invalid:1" {
		t.Fatalf("%v", cfg.GitLabWebURLs)
	}
}

type roundTripFail struct{ t *testing.T }

func (f roundTripFail) RoundTrip(r *http.Request) (*http.Response, error) {
	f.t.Errorf("outbound request %s", r.URL.Redacted())
	return nil, fmt.Errorf("blocked")
}
