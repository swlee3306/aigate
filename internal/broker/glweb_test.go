package broker

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// docs/49: gitlab_web_urls pins, per GitLab provider, the web root its
// web_url values are compared against (a GitLab whose external_url differs
// from the registered API base URL). Requests still go only to base_url; the
// pinned value is a comparison string that is never dialed, resolved or
// checked against the address policy.

const glwebLAN = "http://lan.example:1"

// ---------- W-D3, W-D4: the comparison base ----------

// newMRPWeb is newMRP (no legacy gitlab section) with gitlab_web_urls set in
// broker.json, so the value reaches the Server through LoadConfig and New.
func newMRPWeb(t *testing.T, pins map[string]any) *mrpEnv {
	t.Helper()
	e := newE3Cfg(t, func(te *testEnv, t *testing.T) {
		te.set(t, []string{"limits", "create_mr_per_hour"}, 100)
		te.set(t, []string{"gitlab"}, nil)
		if pins != nil {
			te.set(t, []string{"gitlab_web_urls"}, pins)
		}
	})
	e.gh.mu.Lock()
	e.gh.repos[mrpGHRemote] = mrpGHRemote
	e.gh.mu.Unlock()
	e.gl.mu.Lock()
	e.gl.existP[mrpGLRemote] = true
	e.gl.mu.Unlock()
	return &mrpEnv{e3env: e, legacy: newFakeGitLab(t)}
}

// glWeb makes the fake GitLab answer every web_url (project and merge
// requests) under wb, like a GitLab whose external_url is wb.
func (m *mrpEnv) glWeb(wb string) {
	m.gl.mu.Lock()
	m.gl.webBase = wb
	m.gl.mu.Unlock()
}

// countLookups replaces the resolver seam with one that counts and fails: a
// pinned web root must never be resolved.
func (m *mrpEnv) countLookups() *atomic.Int32 {
	n := new(atomic.Int32)
	m.s.apiSeams.lookup = func(context.Context, string) ([]netip.Addr, error) {
		n.Add(1)
		return nil, fmt.Errorf("no lookups")
	}
	return n
}

func TestGitLabWebURLPinCreatesMRUnderThePinnedRoot(t *testing.T) {
	// without a pin the different web root is refused before any create (as before)
	m := newMRPWeb(t, nil)
	m.glRow("glproj")
	m.glWeb(glwebLAN)
	m.wantMRCode(m.mrArgs("glproj"), "bad_url")
	wantShapes(t, "no pin", m.glSeen(), "GET /api/v4/projects/team%2Fexist")
	if m.gl.mrCount() != 0 {
		t.Fatal("no pin: an MR was created")
	}

	// with the pin the MR is created and its URL is under the pinned root
	m = newMRPWeb(t, map[string]any{"gl": glwebLAN})
	m.glRow("glproj")
	m.glWeb(glwebLAN)
	lookups := m.countLookups()
	out := m.mustMR(m.mrArgs("glproj"))
	if out["created"] != true || out["iid"] != float64(7) || out["url"] != glwebLAN+"/team/exist/-/merge_requests/7" {
		t.Fatalf("pinned create %v", out)
	}
	wantShapes(t, "pinned", m.glSeen(),
		"GET /api/v4/projects/team%2Fexist", "GET /api/v4/projects/21/merge_requests", "POST /api/v4/projects/21/merge_requests")
	// FindOpenMR (reuse of the open MR) uses the same root
	if out := m.mustMR(m.mrArgs("glproj")); out["created"] != false || out["url"] != glwebLAN+"/team/exist/-/merge_requests/7" {
		t.Fatalf("pinned reuse %v", out)
	}
	// the pinned name was never resolved (requests go to the registered base)
	if n := lookups.Load(); n != 0 {
		t.Fatalf("%d name lookup(s)", n)
	}

	// the pin replaces the base: the registered root itself is now refused
	m = newMRPWeb(t, map[string]any{"gl": glwebLAN})
	m.glRow("glproj")
	m.wantMRCode(m.mrArgs("glproj"), "bad_url")
	wantShapes(t, "pin, base answer", m.glSeen(), "GET /api/v4/projects/team%2Fexist")
}

// The pinned root is a reachable address that counts connections: the whole
// create flow sends every request to the registered base URL and none to it.
func TestGitLabWebURLPinIsNeverDialed(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	hits := new(atomic.Int32)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			hits.Add(1)
			c.Close()
		}
	}()
	decoy := "http://" + ln.Addr().String()
	m := newMRPWeb(t, map[string]any{"gl": decoy})
	m.glRow("glproj")
	m.glWeb(decoy)
	if out := m.mustMR(m.mrArgs("glproj")); out["created"] != true || out["url"] != decoy+"/team/exist/-/merge_requests/7" {
		t.Fatalf("decoy pin %v", out)
	}
	if out := m.mustMR(m.mrArgs("glproj")); out["created"] != false {
		t.Fatalf("decoy reuse %v", out)
	}
	if n := len(m.glSeen()); n != 5 {
		t.Fatalf("%d requests at the registered base, want 5", n)
	}
	time.Sleep(50 * time.Millisecond)
	if n := hits.Load(); n != 0 {
		t.Fatalf("%d connection(s) to the pinned web root", n)
	}
}

func TestGitLabWebURLPinStaysExact(t *testing.T) {
	for _, wb := range []string{
		"http://lan.example:10",  // the pin is a prefix
		"http://lan.example",     // port missing
		"https://lan.example:1",  // other scheme
		"http://other.example:1", // other host
		"http://LAN.example:1",   // written differently
		glwebLAN + "/sub",        // longer path
		"http://lan.example:1@x", // userinfo trick
	} {
		m := newMRPWeb(t, map[string]any{"gl": glwebLAN})
		m.glRow("glproj")
		m.glWeb(wb)
		m.wantMRCode(m.mrArgs("glproj"), "bad_url")
		wantShapes(t, "web "+wb, m.glSeen(), "GET /api/v4/projects/team%2Fexist")
		if m.gl.mrCount() != 0 {
			t.Fatalf("%s: an MR was created", wb)
		}
	}
}

// A create answer whose web_url is not the pinned MR page is refused, and so
// is an open MR (FindOpenMR) answered under another root.
func TestGitLabWebURLPinChecksMRAnswers(t *testing.T) {
	m := newMRPWeb(t, map[string]any{"gl": glwebLAN})
	m.glRow("glproj")
	m.glWeb(glwebLAN)
	m.gl.mrWebBase = "http://evil.example:1" // the merge request answers only
	m.wantMRCode(m.mrArgs("glproj"), "bad_url")
	wantShapes(t, "tampered create", m.glSeen(),
		"GET /api/v4/projects/team%2Fexist", "GET /api/v4/projects/21/merge_requests", "POST /api/v4/projects/21/merge_requests")

	o := newMRPWeb(t, map[string]any{"gl": glwebLAN})
	o.glRow("glproj")
	o.glWeb(glwebLAN)
	o.gl.mu.Lock()
	o.gl.mrs = append(o.gl.mrs, fakeMR{IID: 30, Source: "orch/12", Target: "main", State: "opened", Draft: true})
	o.gl.mrWebBase = "http://" + strings.TrimPrefix(o.gl.URL, "http://") // the registered root, not the pin
	o.gl.mu.Unlock()
	o.wantMRCode(o.mrArgs("glproj"), "bad_url")
	wantShapes(t, "tampered list", o.glSeen(), "GET /api/v4/projects/team%2Fexist", "GET /api/v4/projects/21/merge_requests")
}

// Pins of other providers, of an unregistered id or under a GitHub provider's
// id change nothing for GitHub and for an unpinned GitLab provider.
func TestGitLabWebURLPinOtherProvidersUnaffected(t *testing.T) {
	m := newMRPWeb(t, map[string]any{"gh": glwebLAN, "not-registered": glwebLAN, "other-gitlab": glwebLAN})
	m.ghRow("webapp-local")
	m.glRow("glproj")
	if out := m.mustMR(m.mrArgs("webapp-local")); out["created"] != true {
		t.Fatalf("github %v", out)
	}
	if out := m.mustMR(m.mrArgs("glproj")); out["created"] != true || out["url"] != m.gl.URL+"/team/exist/-/merge_requests/7" {
		t.Fatalf("unpinned gitlab %v", out)
	}
	// GitHub still refuses a foreign web root even with its id pinned
	g := newMRPWeb(t, map[string]any{"gh": glwebLAN})
	g.ghRow("webapp-local")
	g.gh.mu.Lock()
	g.gh.webBase = glwebLAN
	g.gh.mu.Unlock()
	g.wantMRCode(g.mrArgs("webapp-local"), "bad_url")
}

// GitLabAPIFor builds the same pinned client; the request address is the
// registered base URL either way.
func TestGitLabAPIForCarriesThePin(t *testing.T) {
	m := newMRPWeb(t, map[string]any{"gl": glwebLAN})
	a, err := m.s.GitLabAPIFor("gl")
	if err != nil {
		t.Fatal(err)
	}
	if a.base != m.gl.URL || a.webBase != glwebLAN {
		t.Fatalf("base %q web %q", a.base, a.webBase)
	}
	if !a.RepoWebURLOK(glwebLAN+"/team/exist", "team/exist") || a.RepoWebURLOK(m.gl.URL+"/team/exist", "team/exist") {
		t.Fatal("RepoWebURLOK does not use the pin")
	}
	p := newMRPWeb(t, nil)
	b, _ := p.s.GitLabAPIFor("gl")
	if b.webBase != b.base {
		t.Fatalf("default web root %q, base %q", b.webBase, b.base)
	}
}
