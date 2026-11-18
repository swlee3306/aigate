package api

import (
	"encoding/json"
	"strings"
	"testing"

	"aigate/internal/registrymsg"
)

// docs/59 (U-D5): set_provider carries web_url (optional in the body, "" when
// absent, always in the signed fields); GET /api/v1/providers passes the
// broker's web_url, web_url_effective and web_url_source.

const orchWebLAN = "http://192.168.0.100:18082"

func spFields(over map[string]any) map[string]any {
	f := map[string]any{"kind": "gitlab", "base_url": "http://gitlab.example:18082", "ssh_url": "ssh://git@gitlab.example", "token_ref": "gl-admin"}
	for k, v := range over {
		if v == nil {
			delete(f, k)
		} else {
			f[k] = v
		}
	}
	return f
}

func TestSetProviderProposeWebURL(t *testing.T) {
	e := newW3cEnv(t)
	for name, tc := range map[string]struct {
		in   map[string]any
		want string
	}{
		"absent": {spFields(nil), ""},
		"empty":  {spFields(map[string]any{"web_url": ""}), ""},
		"lan":    {spFields(map[string]any{"web_url": orchWebLAN}), orchWebLAN},
		"https":  {spFields(map[string]any{"web_url": "https://git.example.com:8443"}), "https://git.example.com:8443"},
	} {
		p := e.propose(t, "set_provider", "gl", tc.in)
		if got, ok := p.Fields["web_url"]; !ok || got != tc.want || len(p.Fields) != 5 {
			t.Errorf("%s: fields %v", name, p.Fields)
		}
		want := spFields(map[string]any{"web_url": tc.want})
		if ch, err := registrymsg.ChangeHash("set_provider", "gl", want); err != nil || p.Change != ch {
			t.Errorf("%s: change %s want %s (%v)", name, p.Change, ch, err)
		}
	}
	// refused before anything: bad values, a GitHub web root, unknown keys
	e.wb.addGitHub()
	for name, f := range map[string]map[string]any{
		"path":           spFields(map[string]any{"web_url": "http://lan.example/x"}),
		"trailing slash": spFields(map[string]any{"web_url": "http://lan.example/"}),
		"userinfo":       spFields(map[string]any{"web_url": "http://u@lan.example"}),
		"ftp":            spFields(map[string]any{"web_url": "ftp://lan.example"}),
		"query":          spFields(map[string]any{"web_url": "http://lan.example?x"}),
		"not a string":   spFields(map[string]any{"web_url": true}),
		"github":         {"kind": "github", "base_url": "https://api.github.com", "ssh_url": "ssh://git@github.com", "token_ref": "gh-main", "web_url": "http://lan.example"},
		"unknown key":    spFields(map[string]any{"web_root": orchWebLAN}),
	} {
		code, b := e.sockJSON(t, "POST", "/api/v1/providers/propose", jsonBody(map[string]any{"action": "set_provider", "subject": "gl", "fields": f}))
		if code != 400 || v1Code(b) != "bad_request" {
			t.Errorf("%s: %d %s", name, code, b)
		}
	}
	// a GitHub provider without a web root is fine
	p := e.propose(t, "set_provider", "gh", map[string]any{"kind": "github", "base_url": "https://api.github.com", "ssh_url": "ssh://git@github.com", "token_ref": "gh-main", "web_url": ""})
	if p.Fields["web_url"] != "" {
		t.Fatalf("github fields %v", p.Fields)
	}
	if ops := e.wb.allOps(); len(ops) != 0 {
		t.Fatalf("propose called the broker: %v", ops)
	}
}

func TestSetProviderApplyWebURL(t *testing.T) {
	e := newW3cEnv(t)
	p := e.propose(t, "set_provider", "gl", spFields(map[string]any{"web_url": orchWebLAN}))
	code, b := e.apply(t, p)
	if code != 200 {
		t.Fatalf("apply %d %s", code, b)
	}
	calls := e.wb.opsNamed("set_provider")
	if len(calls) != 1 {
		t.Fatalf("calls %v", calls)
	}
	var args map[string]any
	json.Unmarshal(calls[0].Args, &args)
	if args["web_url"] != orchWebLAN || args["change"] != p.Change {
		t.Fatalf("broker args %v", args)
	}
	// an apply body without web_url is the change with web_url "" (the server
	// recomputes it the same way as the proposal did)
	p = e.propose(t, "set_provider", "gl", spFields(nil))
	body := e.applyBody(p, webauthnSig)
	delete(body["fields"].(map[string]any), "web_url")
	if code, b := e.sockJSON(t, "POST", "/api/v1/providers/apply", jsonBody(body)); code != 200 {
		t.Fatalf("apply without web_url %d %s", code, b)
	}
	calls = e.wb.opsNamed("set_provider")
	args = nil
	json.Unmarshal(calls[len(calls)-1].Args, &args)
	if w, ok := args["web_url"]; !ok || w != "" {
		t.Fatalf("broker args %v", args)
	}
	// a web root other than the signed one is a change mismatch, never forwarded
	p = e.propose(t, "set_provider", "gl", spFields(map[string]any{"web_url": orchWebLAN}))
	body = e.applyBody(p, webauthnSig)
	body["fields"].(map[string]any)["web_url"] = "http://other.example:1"
	before := len(e.wb.opsNamed("set_provider"))
	if code, b := e.sockJSON(t, "POST", "/api/v1/providers/apply", jsonBody(body)); code != 403 && code != 409 && code != 400 {
		t.Fatalf("mismatch %d %s", code, b)
	}
	// unknown keys and a GitHub web root are refused by apply too
	body = e.applyBody(p, webauthnSig)
	body["fields"].(map[string]any)["web_root"] = orchWebLAN
	if code, b := e.sockJSON(t, "POST", "/api/v1/providers/apply", jsonBody(body)); code != 400 {
		t.Fatalf("unknown key %d %s", code, b)
	}
	gh := map[string]any{"kind": "github", "base_url": "https://api.github.com", "ssh_url": "ssh://git@github.com", "token_ref": "gh-main", "web_url": "http://lan.example"}
	ch, _ := registrymsg.ChangeHash("set_provider", "gh", gh)
	body = map[string]any{"action": "set_provider", "subject": "gh", "fields": gh, "change": ch, "request": p.Request, "issued": p.Issued, "signature": webauthnSig}
	if code, b := e.sockJSON(t, "POST", "/api/v1/providers/apply", jsonBody(body)); code != 400 || v1Code(b) != "bad_request" {
		t.Fatalf("github web root %d %s", code, b)
	}
	if n := len(e.wb.opsNamed("set_provider")); n != before {
		t.Fatalf("%d refused apply(s) reached the broker", n-before)
	}
	// a broker answer that does not echo the signed web root is an unknown outcome
	e.wb.setReply(func(op string, _ json.RawMessage) string {
		if op == "set_provider" {
			return `{"ok":true,"result":{"id":"gl","kind":"gitlab","base_url":"http://gitlab.example:18082","ssh_url":"ssh://git@gitlab.example","token_ref":"gl-admin","web_url":"http://evil.example"}}`
		}
		return ""
	})
	p = e.propose(t, "set_provider", "gl", spFields(map[string]any{"web_url": orchWebLAN}))
	if code, b := e.apply(t, p); code != 504 || v1Code(b) != "outcome_unknown" {
		t.Fatalf("echo mismatch %d %s", code, b)
	}
}

func TestProvidersListPassesWebURLFields(t *testing.T) {
	e := newW3cEnv(t)
	e.wb.addGitHub()
	code, b := e.sockJSON(t, "GET", "/api/v1/providers", "")
	if code != 200 {
		t.Fatalf("%d %s", code, b)
	}
	var got struct {
		Providers []map[string]any `json:"providers"`
	}
	if err := json.Unmarshal(b, &got); err != nil || len(got.Providers) != 2 {
		t.Fatalf("%v %s", err, b)
	}
	for _, p := range got.Providers {
		if ledgerKeys(p) != "base_url,id,in_use,kind,ssh_url,token_ref,web_url,web_url_effective,web_url_source" {
			t.Errorf("keys %v", p)
		}
	}
	if gl := got.Providers[0]; gl["web_url"] != "" || gl["web_url_effective"] != "http://gitlab.example:18082" || gl["web_url_source"] != "default" {
		t.Errorf("gl %v", gl)
	}
	if gh := got.Providers[1]; gh["web_url"] != "" || gh["web_url_effective"] != "" || gh["web_url_source"] != "default" {
		t.Errorf("gh %v", gh)
	}
	row := func(extra string) string {
		return `{"ok":true,"result":{"providers":[{"id":"gl","kind":"gitlab","base_url":"http://h.example","ssh_url":"ssh://git@h.example","token_ref":"t","in_use":true` + extra + `}]}}`
	}
	ghRow := func(extra string) string {
		return `{"ok":true,"result":{"providers":[{"id":"gh","kind":"github","base_url":"https://api.github.com","ssh_url":"ssh://git@github.com","token_ref":"g","in_use":false` + extra + `}]}}`
	}
	good := map[string]struct {
		reply string
		want  [3]string
	}{
		"provider": {row(`,"web_url":"` + orchWebLAN + `","web_url_effective":"` + orchWebLAN + `","web_url_source":"provider"`), [3]string{orchWebLAN, orchWebLAN, "provider"}},
		"config":   {row(`,"web_url":"","web_url_effective":"http://cfg.example:1","web_url_source":"config"`), [3]string{"", "http://cfg.example:1", "config"}},
		"default":  {row(`,"web_url":"","web_url_effective":"http://h.example","web_url_source":"default"`), [3]string{"", "http://h.example", "default"}},
		"github":   {ghRow(`,"web_url":"","web_url_effective":"","web_url_source":"default"`), [3]string{"", "", "default"}},
	}
	for name, tc := range good {
		r := tc.reply
		e.wb.setReply(func(op string, _ json.RawMessage) string {
			if op == "providers" {
				return r
			}
			return ""
		})
		code, b := e.sockJSON(t, "GET", "/api/v1/providers", "")
		var got struct {
			Providers []map[string]any `json:"providers"`
		}
		json.Unmarshal(b, &got)
		if code != 200 || len(got.Providers) != 1 {
			t.Errorf("%s: %d %s", name, code, b)
			continue
		}
		p := got.Providers[0]
		if p["web_url"] != tc.want[0] || p["web_url_effective"] != tc.want[1] || p["web_url_source"] != tc.want[2] {
			t.Errorf("%s: %v", name, p)
		}
	}
	bad := map[string]string{
		"source unknown":        row(`,"web_url":"","web_url_effective":"http://h.example","web_url_source":"env"`),
		"source missing":        row(`,"web_url":"","web_url_effective":"http://h.example"`),
		"effective missing":     row(`,"web_url":"","web_url_source":"default"`),
		"bad web_url":           row(`,"web_url":"javascript:x","web_url_effective":"javascript:x","web_url_source":"provider"`),
		"bad effective":         row(`,"web_url":"","web_url_effective":"http://h.example/x","web_url_source":"config"`),
		"provider mismatch":     row(`,"web_url":"` + orchWebLAN + `","web_url_effective":"http://h.example","web_url_source":"provider"`),
		"provider without":      row(`,"web_url":"","web_url_effective":"http://h.example","web_url_source":"provider"`),
		"config with web_url":   row(`,"web_url":"` + orchWebLAN + `","web_url_effective":"http://cfg.example:1","web_url_source":"config"`),
		"default not base":      row(`,"web_url":"","web_url_effective":"http://other.example","web_url_source":"default"`),
		"github with web_url":   ghRow(`,"web_url":"http://lan.example","web_url_effective":"","web_url_source":"default"`),
		"github with effective": ghRow(`,"web_url":"","web_url_effective":"https://github.com","web_url_source":"default"`),
		"github from config":    ghRow(`,"web_url":"","web_url_effective":"","web_url_source":"config"`),
		"hostile":               row(`,"web_url":"","web_url_effective":"http://h.example‮","web_url_source":"default"`),
	}
	for name, reply := range bad {
		r := reply
		e.wb.setReply(func(op string, _ json.RawMessage) string {
			if op == "providers" {
				return r
			}
			return ""
		})
		if code, b := e.sockJSON(t, "GET", "/api/v1/providers", ""); code != 502 || v1Code(b) != "broker_error" || strings.Contains(string(b), "h.example") {
			t.Errorf("%s: %d %s", name, code, b)
		}
	}
	// an older broker without the three fields: the rows pass without them
	e.wb.setReply(func(op string, _ json.RawMessage) string {
		if op == "providers" {
			return row(``)
		}
		return ""
	})
	code, b = e.sockJSON(t, "GET", "/api/v1/providers", "")
	got.Providers = nil
	json.Unmarshal(b, &got)
	if code != 200 || len(got.Providers) != 1 || ledgerKeys(got.Providers[0]) != "base_url,id,in_use,kind,ssh_url,token_ref" {
		t.Fatalf("older broker: %d %s", code, b)
	}
}
