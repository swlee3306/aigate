package broker

import (
	"context"
	"net"
	"strings"
	"testing"
	"time"
)

// create_partial is the only failure that carries a payload: the orphan
// facts (public values). The client validates every field and keeps nothing
// else; a malformed or hostile detail is dropped, never half-kept.
func TestCreatePartialDetailKept(t *testing.T) {
	good := `{"provider":"gl","project":"team/new-app","project_id":42,"step":"deploy_key","orphan_recorded":true,"orphan_dropped":false}`
	for name, tc := range map[string]struct {
		reply  string
		want   bool
		wantID int64
	}{
		"good":                {`{"ok":false,"code":"create_partial","message":"SECRET-TEXT","detail":` + good + `}`, true, 42},
		"null project id":     {`{"ok":false,"code":"create_partial","detail":{"provider":"gl","project":"team/new-app","project_id":null,"step":"project","orphan_recorded":false,"orphan_dropped":false}}`, true, 0},
		"no detail":           {`{"ok":false,"code":"create_partial"}`, false, 0},
		"detail on other":     {`{"ok":false,"code":"gitlab_refused","detail":` + good + `}`, false, 0},
		"bad provider":        {`{"ok":false,"code":"create_partial","detail":{"provider":"G L","project":"team/new-app","project_id":1,"step":"project","orphan_recorded":true,"orphan_dropped":false}}`, false, 0},
		"bad project":         {`{"ok":false,"code":"create_partial","detail":{"provider":"gl","project":"../x","project_id":1,"step":"project","orphan_recorded":true,"orphan_dropped":false}}`, false, 0},
		"bad step":            {`{"ok":false,"code":"create_partial","detail":{"provider":"gl","project":"team/x","project_id":1,"step":"rm -rf","orphan_recorded":true,"orphan_dropped":false}}`, false, 0},
		"unknown key":         {`{"ok":false,"code":"create_partial","detail":{"provider":"gl","project":"team/xx","project_id":1,"step":"project","orphan_recorded":true,"orphan_dropped":false,"token":"x"}}`, false, 0},
		"negative id":         {`{"ok":false,"code":"create_partial","detail":{"provider":"gl","project":"team/xx","project_id":-3,"step":"project","orphan_recorded":true,"orphan_dropped":false}}`, false, 0},
		"detail not object":   {`{"ok":false,"code":"create_partial","detail":"text"}`, false, 0},
		"id not a number":     {`{"ok":false,"code":"create_partial","detail":{"provider":"gl","project":"team/xx","project_id":"7","step":"project","orphan_recorded":true,"orphan_dropped":false}}`, false, 0},
		"recorded not bool":   {`{"ok":false,"code":"create_partial","detail":{"provider":"gl","project":"team/xx","project_id":1,"step":"project","orphan_recorded":"yes","orphan_dropped":false}}`, false, 0},
		"duplicate key":       {`{"ok":false,"code":"create_partial","detail":{"provider":"gl","provider":"gl","project":"team/xx","project_id":1,"step":"project","orphan_recorded":true,"orphan_dropped":false}}`, false, 0},
		"six-segment project": {`{"ok":false,"code":"create_partial","detail":{"provider":"gl","project":"aa/bb/cc/dd/ee/ff","project_id":1,"step":"project","orphan_recorded":true,"orphan_dropped":false}}`, false, 0},
	} {
		sock := serve(t, func(c net.Conn, _ string) { c.Write([]byte(tc.reply + "\n")) })
		_, oerr := (&Client{Socket: sock}).Do(context.Background(), OpCreateProject, map[string]any{})
		if oerr == nil || (oerr.Code != "create_partial") != (name == "detail on other") {
			t.Fatalf("%s: %v", name, oerr)
		}
		d := oerr.Partial
		if (d != nil) != tc.want {
			t.Errorf("%s: detail kept=%v want %v", name, d != nil, tc.want)
			continue
		}
		if d != nil {
			if d.Provider != "gl" || d.Project != "team/new-app" || d.Step == "" {
				t.Errorf("%s: %+v", name, d)
			}
			if (tc.wantID == 0) != (d.ProjectID == nil) || (d.ProjectID != nil && *d.ProjectID != tc.wantID) {
				t.Errorf("%s: id %v", name, d.ProjectID)
			}
		}
	}
}

func TestClientTimedOutFlag(t *testing.T) {
	hang := serve(t, func(c net.Conn, _ string) { time.Sleep(2 * time.Second) })
	_, oerr := (&Client{Socket: hang, Timeout: 100 * time.Millisecond}).Do(context.Background(), OpCreateProject, map[string]any{})
	if oerr == nil || oerr.Unsent || !oerr.TimedOut || !oerr.UnknownOutcome() {
		t.Fatalf("client deadline: %+v", oerr)
	}
	drop := serve(t, func(c net.Conn, _ string) {})
	_, oerr = (&Client{Socket: drop}).Do(context.Background(), OpCreateProject, map[string]any{})
	if oerr == nil || oerr.TimedOut || !oerr.UnknownOutcome() {
		t.Fatalf("dropped connection: %+v", oerr)
	}
	brokerTimeout := serve(t, func(c net.Conn, _ string) { c.Write([]byte("{\"ok\":false,\"code\":\"timeout\"}\n")) })
	_, oerr = (&Client{Socket: brokerTimeout}).Do(context.Background(), OpCreateProject, map[string]any{})
	if oerr == nil || oerr.Code != "timeout" || oerr.TimedOut || !oerr.UnknownOutcome() {
		t.Fatalf("broker timeout: %+v", oerr)
	}
}

// create_project gets 70 s (the broker's own limit is 60 s); the broker's
// limit stays shorter than the client's, and the web waits longer still.
func TestW3cDefaultTimeouts(t *testing.T) {
	want := map[string]time.Duration{OpCreateProject: 70 * time.Second, OpCreateGroup: 25 * time.Second, OpListGroups: 25 * time.Second,
		OpSetProvider: 20 * time.Second, OpDeleteProvider: 15 * time.Second, OpProviders: 8 * time.Second,
		OpLinkProject: 55 * time.Second, OpAttachRemote: 55 * time.Second}
	brokerLimit := map[string]time.Duration{OpCreateProject: 60 * time.Second, OpCreateGroup: 20 * time.Second, OpListGroups: 20 * time.Second,
		OpSetProvider: 15 * time.Second, OpDeleteProvider: 10 * time.Second, OpProviders: 5 * time.Second,
		OpLinkProject: 45 * time.Second, OpAttachRemote: 45 * time.Second}
	for op, d := range want {
		if defaultTimeouts[op] != d {
			t.Errorf("%s: %v want %v", op, defaultTimeouts[op], d)
		}
		if defaultTimeouts[op] <= brokerLimit[op] {
			t.Errorf("%s: client limit not above the broker's", op)
		}
	}
}

func TestRegistryViewDecodesProvidersAndOrphans(t *testing.T) {
	sock := serve(t, func(c net.Conn, _ string) {
		c.Write([]byte(`{"ok":true,"result":{"projects":[{"id":"a-app","path":"/r/a-app","kind":"registered","ai_context":false,"provider":"gl","remote":{"path":"team/a-app","id":5},"auto_merge":{"enabled":false}}],` +
			`"providers":[{"id":"gl","kind":"gitlab","base_url":"http://h:1","ssh_url":"ssh://git@h","token_ref":"gl-admin"}],` +
			`"auto_merge_global":{"enabled":false,"max_per_day":5},` +
			`"orphans":[{"provider":"gl","project":"team/x","project_id":null,"step":"project","at":"2026-11-09T12:00:00Z"}]}}` + "\n"))
	})
	v, oerr := (&Client{Socket: sock}).Projects(context.Background())
	if oerr != nil {
		t.Fatal(oerr)
	}
	if len(v.Providers) != 1 || v.Providers[0].SSHURL != "ssh://git@h" || v.Projects[0].Provider == nil || *v.Projects[0].Provider != "gl" ||
		len(v.Orphans) != 1 || v.Orphans[0].Step != "project" || v.Orphans[0].ProjectID != nil {
		t.Fatalf("%+v", v)
	}
}

// docs/52: the client waits a little longer than the broker for the group ops,
// and the list reply is read as it is (the API layer validates it).
func TestCreatedGroupOps(t *testing.T) {
	if defaultTimeouts[OpListCreatedGroups] <= 60*time.Second || defaultTimeouts[OpDeleteGroup] <= 45*time.Second {
		t.Fatalf("timeouts %v %v", defaultTimeouts[OpListCreatedGroups], defaultTimeouts[OpDeleteGroup])
	}
	got := make(chan string, 1)
	sock := serve(t, func(c net.Conn, line string) {
		got <- strings.TrimSpace(line)
		c.Write([]byte(`{"ok":true,"result":{"provider":"gl","groups":[{"path":"team/sub","id":9,"name":"sub","created_at":"2026-11-18T01:02:03Z","state":"ok","project_count":0,"subgroup_count":0,"capped":false}]}}` + "\n"))
	})
	l, oerr := (&Client{Socket: sock}).CreatedGroups(context.Background(), "gl")
	if oerr != nil || l.Provider != "gl" || len(l.Groups) != 1 || l.Groups[0].ID != 9 || l.Groups[0].State != "ok" {
		t.Fatalf("%+v %v", l, oerr)
	}
	if g := <-got; g != `{"v":1,"op":"list_created_groups","args":{"provider":"gl"}}` {
		t.Fatalf("request %s", g)
	}
	sock = serve(t, func(c net.Conn, _ string) {
		c.Write([]byte(`{"ok":false,"code":"delete_group_partial","message":"x"}` + "\n"))
	})
	_, oerr = (&Client{Socket: sock}).Do(context.Background(), OpDeleteGroup, map[string]any{})
	if oerr == nil || oerr.Code != CodeDeleteGroupPartial || oerr.UnknownOutcome() {
		t.Fatalf("%+v", oerr)
	}
}

// docs/53: the groups panel reads. The client waits a little longer than the
// broker, sends exactly the documented args and decodes the replies as they
// are (the API layer validates them).
func TestGroupPanelOps(t *testing.T) {
	if defaultTimeouts[OpListProviderGroups] <= 60*time.Second || defaultTimeouts[OpDescribeGroup] <= 30*time.Second {
		t.Fatalf("timeouts %v %v", defaultTimeouts[OpListProviderGroups], defaultTimeouts[OpDescribeGroup])
	}
	got := make(chan string, 1)
	sock := serve(t, func(c net.Conn, line string) {
		got <- strings.TrimSpace(line)
		c.Write([]byte(`{"ok":true,"result":{"provider":"gl","groups":[{"path":"team/sub","id":9,"name":"sub","tool_created":true,"registered_projects":2}],"truncated":true}}` + "\n"))
	})
	l, oerr := (&Client{Socket: sock}).ProviderGroups(context.Background(), "gl")
	if oerr != nil || l.Provider != "gl" || len(l.Groups) != 1 || l.Groups[0].ID != 9 || !l.Groups[0].ToolCreated || l.Groups[0].RegisteredProjects != 2 || !l.Truncated {
		t.Fatalf("%+v %v", l, oerr)
	}
	if g := <-got; g != `{"v":1,"op":"list_provider_groups","args":{"provider":"gl"}}` {
		t.Fatalf("request %s", g)
	}
	sock = serve(t, func(c net.Conn, line string) {
		got <- strings.TrimSpace(line)
		c.Write([]byte(`{"ok":true,"result":{"path":"team/sub","name":"sub","id":9,"state":"ok","tool_created":false,"registered_projects":0,"project_count":1,"subgroup_count":2,"capped":true}}` + "\n"))
	})
	d, oerr := (&Client{Socket: sock}).DescribeGroup(context.Background(), "gl", "team/sub")
	if oerr != nil || d.Path != "team/sub" || d.ID != 9 || d.State != "ok" || d.ToolCreated || d.ProjectCount != 1 || d.SubgroupCount != 2 || !d.Capped {
		t.Fatalf("%+v %v", d, oerr)
	}
	if g := <-got; g != `{"v":1,"op":"describe_group","args":{"path":"team/sub","provider":"gl"}}` {
		t.Fatalf("request %s", g)
	}
}

// docs/54: the repository picker read. The client waits a little longer than
// the broker, sends exactly the documented args and decodes the reply as it
// is (null booleans stay null; the API layer validates the rest).
func TestProviderReposOp(t *testing.T) {
	if defaultTimeouts[OpListProviderRepos] != 70*time.Second {
		t.Fatalf("timeout %v", defaultTimeouts[OpListProviderRepos])
	}
	got := make(chan string, 1)
	sock := serve(t, func(c net.Conn, line string) {
		got <- strings.TrimSpace(line)
		c.Write([]byte(`{"ok":true,"result":{"provider":"gl","repos":[{"path":"team/app","name":"App","id":21,"private":null,"archived":null,"added":true,"project":"app-one"},` +
			`{"path":"a/b","name":"b","id":22,"private":true,"archived":false,"added":false,"project":""}],"page":2,"has_more":true,"truncated":true}}` + "\n"))
	})
	l, oerr := (&Client{Socket: sock}).ProviderRepos(context.Background(), "gl", "team a", 2)
	if oerr != nil || l.Provider != "gl" || l.Page != 2 || !l.HasMore || !l.Truncated || len(l.Repos) != 2 {
		t.Fatalf("%+v %v", l, oerr)
	}
	r0, r1 := l.Repos[0], l.Repos[1]
	if r0.Path != "team/app" || r0.Name != "App" || r0.ID != 21 || r0.Private != nil || r0.Archived != nil || !r0.Added || r0.Project != "app-one" ||
		r1.Private == nil || !*r1.Private || r1.Archived == nil || *r1.Archived {
		t.Fatalf("rows %+v %+v", r0, r1)
	}
	if g := <-got; g != `{"v":1,"op":"list_provider_repos","args":{"page":2,"provider":"gl","search":"team a"}}` {
		t.Fatalf("request %s", g)
	}
}
