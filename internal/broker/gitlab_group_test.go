package broker

import (
	"errors"
	"net/url"
	"reflect"
	"strings"
	"testing"
)

// docs/52 (G-D5): the three group rows and the client methods that use them.

func TestGitLabGroupRowsExact(t *testing.T) {
	want := []string{
		"GET ^/api/v4/groups/" + reID + "/projects$ q=per_page,page,include_subgroups,archived",
		"GET ^/api/v4/groups/" + reID + "/subgroups$ q=per_page,page",
		"DELETE ^/api/v4/groups/" + reID + "$ q=",
	}
	if got := rowStrings(gitlabGroupRows); !reflect.DeepEqual(got, want) {
		t.Fatalf("group rows:\n%v\nwant\n%v", got, want)
	}
	q := func(s string) url.Values { v, _ := url.ParseQuery(s); return v }
	for _, tc := range []struct {
		m, p, q string
		want    bool
	}{
		{"DELETE", "/api/v4/groups/7", "", true},
		{"GET", "/api/v4/groups/7/projects", "per_page=100&include_subgroups=true&archived=true", true},
		{"GET", "/api/v4/groups/7/projects", "per_page=100&page=2", true},
		{"GET", "/api/v4/groups/7/subgroups", "per_page=100", true},
		// only numeric ids, never a full path
		{"DELETE", "/api/v4/groups/team", "", false},
		{"DELETE", "/api/v4/groups/team%2Fsub", "", false},
		{"GET", "/api/v4/groups/team/projects", "", false},
		{"GET", "/api/v4/groups/team%2Fsub/subgroups", "", false},
		// no query on the delete (permanently_remove, full_path)
		{"DELETE", "/api/v4/groups/7", "permanently_remove=true", false},
		{"DELETE", "/api/v4/groups/7", "full_path=team", false},
		// no other query key
		{"GET", "/api/v4/groups/7/projects", "search=x", false},
		{"GET", "/api/v4/groups/7/subgroups", "include_subgroups=true", false},
		{"GET", "/api/v4/groups/7/subgroups", "archived=true", false},
		// no update, member, transfer, sub path delete or token
		{"PUT", "/api/v4/groups/7", "", false},
		{"PATCH", "/api/v4/groups/7", "", false},
		{"POST", "/api/v4/groups/7", "", false},
		{"DELETE", "/api/v4/groups/7/", "", false},
		{"DELETE", "/api/v4/groups/7/projects", "", false},
		{"DELETE", "/api/v4/groups/7/subgroups", "", false},
		{"DELETE", "/api/v4/groups/7/members/3", "", false},
		{"GET", "/api/v4/groups/7/members", "", false},
		{"POST", "/api/v4/groups/7/transfer", "", false},
		{"DELETE", "/api/v4/groups/7/access_tokens/1", "", false},
		{"DELETE", "/api/v4/groups/7/deploy_tokens/1", "", false},
		{"DELETE", "/api/v4/groups/7/projects/21", "", false},
		{"DELETE", "/api/v4/groups/..%2F7", "", false},
		{"DELETE", "/api/v4/groups/0x7", "", false},
		{"DELETE", "/api/v4/groups/1234567890123456789", "", false},
	} {
		if got := allowed(tc.m, tc.p, q(tc.q)); got != tc.want {
			t.Errorf("allowed(%s %s ?%s) = %v, want %v", tc.m, tc.p, tc.q, got, tc.want)
		}
	}
	// the earlier tables are unchanged and carry no group delete
	for _, rows := range [][]allowEntry{allowlist, gitlabDeleteRows, gitlabMRRows, gitlabReviewRows, gitlabSharedKeyRows, gitlabMemberRows} {
		for _, r := range rows {
			if strings.HasPrefix(r.path.String(), "^/api/v4/groups") && r.method != "GET" && r.method != "POST" {
				t.Errorf("group row outside gitlabGroupRows: %s %s", r.method, r.path)
			}
		}
	}
}

func TestGitHubClientHasNoGroupDelete(t *testing.T) {
	for _, typ := range []reflect.Type{reflect.TypeOf(&GitHubAPI{}), reflect.TypeOf(GitHubAPI{})} {
		for i := 0; i < typ.NumMethod(); i++ {
			if n := typ.Method(i).Name; strings.Contains(n, "Group") || strings.Contains(n, "Org") {
				t.Errorf("GitHub client method %s", n)
			}
		}
	}
	gl := reflect.TypeOf(&GitLabAPI{})
	for _, n := range []string{"GroupCounts", "DeleteGroup", "LiveGroup"} {
		if _, ok := gl.MethodByName(n); !ok {
			t.Errorf("GitLab client has no %s", n)
		}
	}
}

func newGroupAPI(t *testing.T) (*c3env, *GitLabAPI) {
	t.Helper()
	c := newC3(t)
	api, oe := c.s.apiFor("gl")
	if oe != nil {
		t.Fatal(oe.Code)
	}
	return c, api
}

func TestGroupCountsCountsEveryProjectAndSubgroup(t *testing.T) {
	c, api := newGroupAPI(t)
	ctx := t.Context()
	inv, err := api.GroupCounts(ctx, 9)
	if err != nil || inv.Projects != 0 || inv.Subgroups != 0 || inv.Capped || inv.Incomplete {
		t.Fatalf("empty: %+v %v", inv, err)
	}
	// both the active and the archived projects count, whatever GitLab's
	// default of the archived filter is
	for _, tc := range []struct{ active, archived, subs, np, ns int }{
		{1, 0, 0, 1, 0}, {0, 1, 0, 1, 0}, {2, 3, 0, 5, 0}, {0, 0, 4, 0, 4}, {60, 39, 99, 99, 99},
	} {
		c.gl.mu.Lock()
		c.gl.grpActive[9], c.gl.grpArchived[9], c.gl.grpSubs[9] = tc.active, tc.archived, tc.subs
		c.gl.mu.Unlock()
		inv, err := api.GroupCounts(ctx, 9)
		if err != nil || inv.Projects != tc.np || inv.Subgroups != tc.ns || inv.Capped {
			t.Errorf("%+v: %+v %v", tc, inv, err)
		}
	}
	// one page of 100 on either side is capped (never read as complete), and
	// so are 100 or more projects over the two lists (docs/55: never signed)
	for _, set := range []func(){
		func() { c.gl.grpActive[9], c.gl.grpArchived[9], c.gl.grpSubs[9] = 100, 0, 0 },
		func() { c.gl.grpActive[9], c.gl.grpArchived[9], c.gl.grpSubs[9] = 0, 250, 0 },
		func() { c.gl.grpActive[9], c.gl.grpArchived[9], c.gl.grpSubs[9] = 0, 0, 100 },
		func() { c.gl.grpActive[9], c.gl.grpArchived[9], c.gl.grpSubs[9] = 60, 40, 0 },
		func() { c.gl.grpActive[9], c.gl.grpArchived[9], c.gl.grpSubs[9] = 99, 99, 0 },
	} {
		c.gl.mu.Lock()
		set()
		c.gl.mu.Unlock()
		if inv, err := api.GroupCounts(ctx, 9); err != nil || !inv.Capped || inv.ProjectPaths != nil || inv.SubgroupPaths != nil {
			t.Errorf("not capped, or paths of a capped group: %+v %v", inv, err)
		}
	}
	// the requests: numeric id, the fixed queries, no page beyond the first
	for _, r := range c.gl.all() {
		u := strings.TrimPrefix(r.URI, "/api/v4")
		switch u {
		case "/groups/9/projects?archived=true&include_subgroups=true&per_page=100",
			"/groups/9/projects?archived=false&include_subgroups=true&per_page=100",
			"/groups/9/subgroups?per_page=100":
		default:
			t.Errorf("request %s %s", r.Method, r.URI)
		}
	}
	// a refusal is an error, not a count
	c.gl.fail["GET /api/v4/groups/9/subgroups"] = 403
	if _, err := api.GroupCounts(ctx, 9); err == nil {
		t.Fatal("a refusal counted")
	}
	if _, err := api.GroupCounts(ctx, 0); !errors.Is(err, ErrBadInput) {
		t.Fatalf("id 0: %v", err)
	}
}

// docs/55 (X-D3): the paths come from the same three list requests (no new
// request, no new query key): path_with_namespace of a project, full_path of a
// subgroup, each through our path rules; anything else of an entry is ignored.
func TestGroupCountsReadsThePathsOfTheSameLists(t *testing.T) {
	c, api := newGroupAPI(t)
	ctx := t.Context()
	c.gl.mu.Lock()
	c.gl.grpActive[9], c.gl.grpArchived[9], c.gl.grpSubs[9] = 2, 1, 2
	c.gl.mu.Unlock()
	before := len(c.gl.all())
	inv, err := api.GroupCounts(ctx, 9)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(c.gl.all()) - before; n != 3 {
		t.Fatalf("%d requests, want exactly 3: %v", n, c.gl.trace())
	}
	want := GroupInventory{Projects: 3, Subgroups: 2, ProjectPaths: []string{"team/sub/a00", "team/sub/p00", "team/sub/p01"},
		SubgroupPaths: []string{"team/sub/s00", "team/sub/s01"}}
	if !reflect.DeepEqual(inv, want) {
		t.Fatalf("inventory\n%+v\nwant\n%+v", inv, want)
	}
	// an entry outside our rules is counted, its path is skipped: incomplete
	c.gl.mu.Lock()
	c.gl.grpRaw = map[string][]string{
		"9/projects/false": {`{"id":1,"path_with_namespace":"Team/Sub/Upper"}`, `{"id":2,"name":"no-path"}`, `{"id":3,"path_with_namespace":7}`,
			`{"id":4,"path_with_namespace":"a1/b2/c3/d4/e5/deep"}`, `{"id":5,"path_with_namespace":"team/sub/ok-one","full_path":"x/evil"}`},
		"9/subgroups": {`{"id":6,"full_path":"team/sub/../x"}`, `{"id":7,"path_with_namespace":"team/sub/wrong-key"}`},
	}
	c.gl.grpActive[9], c.gl.grpArchived[9], c.gl.grpSubs[9] = 0, 0, 0
	c.gl.mu.Unlock()
	inv, err = api.GroupCounts(ctx, 9)
	want = GroupInventory{Projects: 5, Subgroups: 2, Incomplete: true, ProjectPaths: []string{"team/sub/ok-one"}, SubgroupPaths: []string{}}
	if err != nil || !reflect.DeepEqual(inv, want) {
		t.Fatalf("inventory\n%+v %v\nwant\n%+v", inv, err, want)
	}
	// an entry that is not an object is a bad answer, as before
	c.gl.mu.Lock()
	c.gl.grpRaw = map[string][]string{"9/subgroups": {`"team/sub/x"`}}
	c.gl.mu.Unlock()
	if _, err := api.GroupCounts(ctx, 9); err == nil {
		t.Fatal("a string entry was accepted")
	}
}

func TestDeleteGroupNeedsTheLiveReadOfThisClient(t *testing.T) {
	c, api := newGroupAPI(t)
	ctx := t.Context()
	// a hand-built group is refused before anything is sent
	if err := api.DeleteGroup(ctx, Group{ID: 9, FullPath: "team/sub", Path: "sub", Name: "sub"}); !errors.Is(err, ErrBadInput) {
		t.Fatalf("hand-built: %v", err)
	}
	if n := len(c.gl.writes()); n != 0 {
		t.Fatalf("writes: %v", c.gl.writes())
	}
	g, err := api.LiveGroup(ctx, "team/sub")
	if err != nil || g.ID != 9 || g.FullPath != "team/sub" {
		t.Fatalf("live: %+v %v", g, err)
	}
	// another client instance cannot use this one's read
	other, _ := c.s.apiFor("gl")
	if err := other.DeleteGroup(ctx, g); !errors.Is(err, ErrBadInput) {
		t.Fatalf("other instance: %v", err)
	}
	// another id under the same path is refused
	if err := api.DeleteGroup(ctx, Group{ID: 7, FullPath: "team/sub"}); !errors.Is(err, ErrBadInput) {
		t.Fatalf("other id: %v", err)
	}
	if err := api.DeleteGroup(ctx, g); err != nil {
		t.Fatalf("delete: %v", err)
	}
	w := c.gl.writes()
	if len(w) != 1 || w[0].Method != "DELETE" || w[0].URI != "/api/v4/groups/9" || w[0].Body != "" {
		t.Fatalf("writes: %+v", w)
	}
	// the handle is consumed: a second delete needs a second read
	if err := api.DeleteGroup(ctx, g); !errors.Is(err, ErrBadInput) {
		t.Fatalf("second delete: %v", err)
	}
	if len(c.gl.writes()) != 1 {
		t.Fatal("second delete was sent")
	}
}

func TestDeleteGroupStatuses(t *testing.T) {
	for _, tc := range []struct {
		st       int
		code     string
		ok       bool
		statusIn int
	}{
		{202, "", true, 0},
		{200, CodeGitLabRefused, false, 200},
		{204, CodeGitLabRefused, false, 204},
		{500, CodeProviderUnreachable, false, 500},
		{302, CodeProviderUnreachable, false, 302},
		{403, CodeGitLabRefused, false, 403},
		{404, CodeNotFound, false, 404},
		{409, CodeGitLabRefused, false, 409},
		{422, CodeGitLabRefused, false, 422},
		// docs/52: GitLab's rate limit answer means nothing was deleted
		{429, CodeProviderRateLimited, false, 429},
	} {
		c, api := newGroupAPI(t)
		c.gl.grpDelStatus = tc.st
		g, err := api.LiveGroup(t.Context(), "team")
		if err != nil {
			t.Fatal(err)
		}
		err = api.DeleteGroup(t.Context(), g)
		if (err == nil) != tc.ok || ErrCode(err) != tc.code || ErrStatus(err) != tc.statusIn {
			t.Errorf("%d: %v code %q status %d", tc.st, err, ErrCode(err), ErrStatus(err))
		}
		if n := len(c.gl.writes()); n != 1 {
			t.Errorf("%d: %d writes", tc.st, n)
		}
	}
}
