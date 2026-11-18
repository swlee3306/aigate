package broker

import (
	"encoding/json"
	"net"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"aigate/internal/approval/signing"
	"aigate/internal/registrymsg"
)

// docs/59: a GitLab provider's web root (web_url) moves from broker.json's
// gitlab_web_urls into the signed provider entry. The comparison root is the
// provider's web_url, else gitlab_web_urls[id], else base_url; requests still
// go only to base_url and the web root is never dialed or resolved.

const weburlLAN = "http://192.168.0.100:18082"

func (c *c3env) webProviderArgs(id, base, web string) map[string]any {
	f := c.providerFields(base)
	f["web_url"] = web
	return c.signedArgs(c.alice, registrymsg.ActionSetProvider, id, f)
}

// ---------- U-D4: set_provider stores web_url ----------

func TestSetProviderStoresWebURL(t *testing.T) {
	c := newC3(t)
	out, e := c.do("set_provider", c.webProviderArgs("gl2", c.gl.URL, weburlLAN))
	if e != nil {
		t.Fatalf("set_provider with web_url: %v", e.Code)
	}
	if m := out.(map[string]any); m["web_url"] != weburlLAN || m["base_url"] != c.gl.URL || len(m) != 6 {
		t.Fatalf("answer %v", m)
	}
	if p, _ := c.s.Registry.ProviderByID("gl2"); p.WebURL != weburlLAN || p.BaseURL != c.gl.URL {
		t.Fatalf("stored %+v", p)
	}
	// clearing it is a signed change too
	if _, e := c.do("set_provider", c.webProviderArgs("gl2", c.gl.URL, "")); e != nil {
		t.Fatalf("clear web_url: %v", e.Code)
	}
	if p, _ := c.s.Registry.ProviderByID("gl2"); p.WebURL != "" {
		t.Fatalf("not cleared %+v", p)
	}
	// an older orchd that sends no web_url signs "" and is understood
	a := c.webProviderArgs("gl3", c.gl.URL, "")
	delete(a, "web_url")
	if _, e := c.do("set_provider", a); e != nil {
		t.Fatalf("absent web_url: %v", e.Code)
	}
	// a signed web root that differs from the one sent is a change mismatch
	a = c.webProviderArgs("gl4", c.gl.URL, weburlLAN)
	a["web_url"] = "http://other.example:1"
	c.wantCode("set_provider", a, "change_mismatch")
	// the web root is only a string: storing it sends nothing to it (and the
	// name lookup of the base URL is the only lookup: an IP literal needs none)
	c.noGLHits("set_provider is registry-only")
}

// Bad web roots are refused in the shape stage: bad_request, nothing stored,
// and the request ID is not burnt (the same request then succeeds).
func TestSetProviderBadWebURLIsAShapeError(t *testing.T) {
	c := newC3(t)
	for _, bad := range []string{"http://lan.example/", "http://lan.example/x", "ftp://lan.example", "http://u@lan.example",
		"http://lan.example?x", "http://lan.example#x", "HTTP://lan.example", "http://lan .example", "http://lan.example\x01",
		"http://" + strings.Repeat("a", 194)} {
		a := c.webProviderArgs("gl2", c.gl.URL, weburlLAN)
		a["web_url"] = bad
		c.wantCode("set_provider", a, "bad_request")
		a["web_url"] = weburlLAN // the same signed request is still fresh
		c.wantCode("set_provider", a, "")
		if err := c.s.Registry.DeleteProvider("gl2"); err != nil {
			t.Fatal(err)
		}
	}
	a := c.webProviderArgs("gl2", c.gl.URL, weburlLAN)
	a["web_url"] = 1
	c.wantCode("set_provider", a, "bad_request")
	if _, ok := c.s.Registry.ProviderByID("gl2"); ok {
		t.Fatal("stored despite a bad web root")
	}
}

// U-D3: a GitHub provider has no web root. A non-empty one is bad_request in
// the shape stage: no ID burnt, nothing stored, nothing sent.
func TestSetProviderGitHubWebURLRefusedBeforeTheID(t *testing.T) {
	c := newE1(t)
	before := c.s.Registry.Snapshot()
	ghFields := func(web string) map[string]any {
		f := c.providerFields(c.gl.URL)
		f["kind"], f["token_ref"], f["web_url"] = "github", "gh-tok", web
		return f
	}
	req := registrymsg.NewRequestID()
	bad := c.signedArgsWith(c.alice, registrymsg.ActionSetProvider, "gh2", ghFields("http://lan.example"), req, c.now, signing.NamespaceRegistry)
	c.wantCode("set_provider", bad, "bad_request")
	if jsonOf(t, c.s.Registry.Snapshot()) != jsonOf(t, before) {
		t.Fatal("registry changed by a refused GitHub web root")
	}
	// the request ID is still fresh: a correct change under the same ID passes
	good := c.signedArgsWith(c.alice, registrymsg.ActionSetProvider, "gh2", ghFields(""), req, c.now, signing.NamespaceRegistry)
	if _, e := c.do("set_provider", good); e != nil {
		t.Fatalf("same request id after a shape refusal: %v", e.Code)
	}
	if p, _ := c.s.Registry.ProviderByID("gh2"); p.Kind != "github" || p.WebURL != "" {
		t.Fatalf("stored %+v", p)
	}
	// a gitlab provider turned github while it carries a web root: the request
	// itself carries the (empty) web root, so nothing of the old one survives
	if _, e := c.do("set_provider", c.webProviderArgs("gl2", c.gl.URL, weburlLAN)); e != nil {
		t.Fatal(e.Code)
	}
	f := ghFields("")
	if _, e := c.do("set_provider", c.signedArgs(c.alice, registrymsg.ActionSetProvider, "gl2", f)); e != nil {
		t.Fatal(e.Code)
	}
	if p, _ := c.s.Registry.ProviderByID("gl2"); p.Kind != "github" || p.WebURL != "" {
		t.Fatalf("stored %+v", p)
	}
	c.noGLHits("github web root")
}

// U-D4: the in-use rule looks at base_url, ssh_url and kind only. A change of
// web_url alone is allowed while projects or group records use the provider;
// every other restricted change is still refused, with or without a web root.
func TestSetProviderWebURLOnlyEditAllowedWhileInUse(t *testing.T) {
	c := newE1(t)
	c.ownProject("gl", "p-one")
	if _, e := c.do("set_provider", c.webProviderArgs("gl", c.gl.URL, weburlLAN)); e != nil {
		t.Fatalf("web_url-only edit of a provider in use: %v", e.Code)
	}
	if p, _ := c.s.Registry.ProviderByID("gl"); p.WebURL != weburlLAN || p.BaseURL != c.gl.URL || p.SSHURL != "ssh://git@10.0.0.1" {
		t.Fatalf("stored %+v", p)
	}
	// change it again, then clear it
	for _, w := range []string{"https://git.example.com:8443", ""} {
		if _, e := c.do("set_provider", c.webProviderArgs("gl", c.gl.URL, w)); e != nil {
			t.Fatalf("web_url %q while in use: %v", w, e.Code)
		}
		if p, _ := c.s.Registry.ProviderByID("gl"); p.WebURL != w {
			t.Fatalf("stored %+v", p)
		}
	}
	// the other restricted changes are still refused (alone and with a web root)
	for _, web := range []string{"", weburlLAN} {
		c.wantCode("set_provider", c.webProviderArgs("gl", "http://10.1.1.1:82", web), "provider_in_use")
		f := c.providerFields(c.gl.URL)
		f["ssh_url"], f["web_url"] = "ssh://git@10.0.0.9", web
		c.wantCode("set_provider", c.signedArgs(c.alice, registrymsg.ActionSetProvider, "gl", f), "provider_in_use")
	}
	k := c.providerFields(c.gl.URL)
	k["kind"], k["token_ref"] = "github", "gh-tok"
	c.wantCode("set_provider", c.signedArgs(c.alice, registrymsg.ActionSetProvider, "gl", k), "provider_in_use")
	if p, _ := c.s.Registry.ProviderByID("gl"); p.Kind != "gitlab" || p.BaseURL != c.gl.URL || p.SSHURL != "ssh://git@10.0.0.1" || p.WebURL != "" {
		t.Fatalf("provider in use changed: %+v", p)
	}
	// a group record (docs/52) keeps the provider in use the same way
	g := newC3(t)
	if err := g.s.Registry.Update(func(r *Registry) error { r.Groups = append(r.Groups, groupRec("gl", "team", 7)); return nil }); err != nil {
		t.Fatal(err)
	}
	if _, e := g.do("set_provider", g.webProviderArgs("gl", g.gl.URL, weburlLAN)); e != nil {
		t.Fatalf("web_url-only edit with a group record: %v", e.Code)
	}
	g.wantCode("set_provider", g.webProviderArgs("gl", "http://10.1.1.1:82", weburlLAN), "provider_in_use")
}

// ---------- U-D5: the providers read ----------

func TestProvidersReadWebURLFields(t *testing.T) {
	c := newE1(t)
	add := func(id, web string) {
		t.Helper()
		if err := c.s.AddProviderChecked(Provider{ID: id, Kind: "gitlab", BaseURL: c.gl.URL, SSHURL: "ssh://git@10.0.0.1", TokenRef: "gl-admin", WebURL: web}); err != nil {
			t.Fatal(err)
		}
	}
	add("gl-own", weburlLAN)
	add("gl-cfg", "")
	add("gl-both", "https://git.example.com:8443")
	c.s.Config.GitLabWebURLs = GitLabWebURLs{"gl-cfg": "http://cfg.example:1", "gl-both": "http://cfg.example:2", "gh": "http://cfg.example:3"}
	out, e := c.do("providers", map[string]any{})
	if e != nil {
		t.Fatalf("providers: %v", e.Code)
	}
	raw, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	var res struct {
		Providers []map[string]any `json:"providers"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		t.Fatal(err)
	}
	want := map[string][3]string{
		"gl":      {"", c.gl.URL, "default"},
		"gh":      {"", "", "default"}, // GitHub: no comparison root here, a config pin is ignored
		"gl-own":  {weburlLAN, weburlLAN, "provider"},
		"gl-cfg":  {"", "http://cfg.example:1", "config"},
		"gl-both": {"https://git.example.com:8443", "https://git.example.com:8443", "provider"},
	}
	if len(res.Providers) != len(want) {
		t.Fatalf("rows %v", res.Providers)
	}
	for _, p := range res.Providers {
		id, _ := p["id"].(string)
		w, ok := want[id]
		if !ok || p["web_url"] != w[0] || p["web_url_effective"] != w[1] || p["web_url_source"] != w[2] {
			t.Errorf("%s: %v", id, p)
		}
		var keys []string
		for k := range p {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		if strings.Join(keys, ",") != "base_url,id,in_use,kind,ssh_url,token_ref,web_url,web_url_effective,web_url_source" {
			t.Errorf("%s: keys %v", id, keys)
		}
	}
	if strings.Contains(string(raw), c3Canary) {
		t.Fatal("token value in reply")
	}
	c.noGLHits("providers is registry-only")
}

// ---------- U-D4: the comparison root precedence ----------

// setGLWeb stores a web root on the registered GitLab provider "gl".
func (m *mrpEnv) setGLWeb(t *testing.T, web string) {
	t.Helper()
	if err := m.s.Registry.Update(func(r *Registry) error {
		r.Providers[findProvider(r, "gl")].WebURL = web
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestProviderWebURLWinsOverConfigAndBase(t *testing.T) {
	const own = "http://own.example:2"
	// provider only: created under the provider's root, never resolved
	m := newMRPWeb(t, nil)
	m.setGLWeb(t, own)
	m.glRow("glproj")
	m.glWeb(own)
	lookups := m.countLookups()
	if out := m.mustMR(m.mrArgs("glproj")); out["created"] != true || out["url"] != own+"/team/exist/-/merge_requests/7" {
		t.Fatalf("provider root %v", out)
	}
	if out := m.mustMR(m.mrArgs("glproj")); out["created"] != false || out["url"] != own+"/team/exist/-/merge_requests/7" {
		t.Fatalf("provider root reuse %v", out)
	}
	if n := lookups.Load(); n != 0 {
		t.Fatalf("%d name lookup(s)", n)
	}

	// provider and config: the provider's value wins; the config's root and
	// the base itself are refused before anything is created
	for _, answer := range []string{glwebLAN, ""} {
		m = newMRPWeb(t, map[string]any{"gl": glwebLAN})
		m.setGLWeb(t, own)
		m.glRow("glproj")
		if answer != "" {
			m.glWeb(answer)
		}
		m.wantMRCode(m.mrArgs("glproj"), "bad_url")
		wantShapes(t, "provider over config "+answer, m.glSeen(), "GET /api/v4/projects/team%2Fexist")
		if m.gl.mrCount() != 0 {
			t.Fatal("an MR was created under a root that is not the provider's")
		}
	}
	m = newMRPWeb(t, map[string]any{"gl": glwebLAN})
	m.setGLWeb(t, own)
	m.glRow("glproj")
	m.glWeb(own)
	if out := m.mustMR(m.mrArgs("glproj")); out["created"] != true || out["url"] != own+"/team/exist/-/merge_requests/7" {
		t.Fatalf("provider over config %v", out)
	}

	// cleared provider value: the config pin applies again (docs/49 fallback)
	m = newMRPWeb(t, map[string]any{"gl": glwebLAN})
	m.setGLWeb(t, own)
	m.setGLWeb(t, "")
	m.glRow("glproj")
	m.glWeb(glwebLAN)
	if out := m.mustMR(m.mrArgs("glproj")); out["created"] != true || out["url"] != glwebLAN+"/team/exist/-/merge_requests/7" {
		t.Fatalf("config fallback %v", out)
	}

	// neither: the base URL (as before)
	m = newMRPWeb(t, nil)
	m.glRow("glproj")
	if out := m.mustMR(m.mrArgs("glproj")); out["created"] != true || out["url"] != m.gl.URL+"/team/exist/-/merge_requests/7" {
		t.Fatalf("default %v", out)
	}
	m = newMRPWeb(t, nil)
	m.glRow("glproj")
	m.glWeb(own)
	m.wantMRCode(m.mrArgs("glproj"), "bad_url")

	// the client carries the same precedence
	m = newMRPWeb(t, map[string]any{"gl": glwebLAN})
	m.setGLWeb(t, own)
	a, err := m.s.GitLabAPIFor("gl")
	if err != nil || a.base != m.gl.URL || a.webBase != own {
		t.Fatalf("base %q web %q %v", a.base, a.webBase, err)
	}
}

// The provider's web root is a reachable address that counts connections: the
// whole create flow sends every request to the registered base URL and none to
// it, and no name is resolved.
func TestProviderWebURLIsNeverDialed(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	hits := new(atomic.Int32)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			hits.Add(1)
			conn.Close()
		}
	}()
	decoy := "http://" + ln.Addr().String()
	m := newMRPWeb(t, map[string]any{"gl": glwebLAN})
	m.setGLWeb(t, decoy)
	m.glRow("glproj")
	m.glWeb(decoy)
	lookups := m.countLookups()
	if out := m.mustMR(m.mrArgs("glproj")); out["created"] != true || out["url"] != decoy+"/team/exist/-/merge_requests/7" {
		t.Fatalf("decoy root %v", out)
	}
	if out := m.mustMR(m.mrArgs("glproj")); out["created"] != false {
		t.Fatalf("decoy reuse %v", out)
	}
	if n := len(m.glSeen()); n != 5 {
		t.Fatalf("%d requests at the registered base, want 5", n)
	}
	time.Sleep(50 * time.Millisecond)
	if n := hits.Load(); n != 0 {
		t.Fatalf("%d connection(s) to the provider's web root", n)
	}
	if n := lookups.Load(); n != 0 {
		t.Fatalf("%d name lookup(s)", n)
	}
}
