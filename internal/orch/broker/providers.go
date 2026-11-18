package broker

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"
	"time"

	"aigate/internal/registrymsg"
)

// Provider, group and project-creation ops (W3c). `providers` and `list_groups`
// are unsigned reads; the other four are signed writes (the broker verifies the
// signature, orchd never judges it). Like the other op files this one only
// shapes calls and replies: the broker's own text is never read. The single
// exception to "a failure carries only a code" is create_partial, whose
// `detail` object (public orphan facts) is validated field by field.

// Op names.
const (
	OpProviders      = "providers"
	OpListGroups     = "list_groups"
	OpSetProvider    = "set_provider"
	OpDeleteProvider = "delete_provider"
	OpCreateGroup    = "create_group"
	OpCreateProject  = "create_project"
	// W3e: link an existing remote repository as a new project, or attach one
	// to a registered project.
	OpLinkProject  = "link_project"
	OpAttachRemote = "attach_remote"
)

func init() {
	// A little above the broker's own limits (5, 20, 15, 10, 20 and 60 s). The
	// create_project limit is the middle of the chain broker 60 s < orchd 70 s
	// < web 90 s.
	defaultTimeouts[OpProviders] = 8 * time.Second
	defaultTimeouts[OpListGroups] = 25 * time.Second
	defaultTimeouts[OpSetProvider] = 20 * time.Second
	defaultTimeouts[OpDeleteProvider] = 15 * time.Second
	defaultTimeouts[OpCreateGroup] = 25 * time.Second
	defaultTimeouts[OpCreateProject] = 70 * time.Second
	// The broker gives link/attach 45 s: the client waits a little longer.
	defaultTimeouts[OpLinkProject] = 55 * time.Second
	defaultTimeouts[OpAttachRemote] = 55 * time.Second
}

// CodeCreatePartial is the reply code of a create_project that left a GitLab
// project behind.
const CodeCreatePartial = "create_partial"

// CodeLinkPartial is the reply code of a link_project/attach_remote that
// stopped after the repository was read: an existing repository may hold a
// deploy key of this server (never a thing to delete).
const CodeLinkPartial = "link_partial"

// Orphan origins of the broker's records.
const (
	OriginCreated = "created"
	OriginLinked  = "linked"
)

// ValidOrphanOrigin: "" (a broker that predates the field: read as created) or one of the two origins.
func ValidOrphanOrigin(s string) bool { return s == "" || s == OriginCreated || s == OriginLinked }

// Orphan steps (the broker's fixed list).
var partialSteps = map[string]bool{"project": true, "first_commit": true, "default_branch": true, "protect": true, "deploy_key": true, "register": true}

// ValidOrphanStep reports whether s is one of the broker's fixed step names.
func ValidOrphanStep(s string) bool { return partialSteps[s] }

// PartialDetail is the validated `detail` of a create_partial reply: which
// GitLab project may be left behind and at which step the creation stopped.
// ProjectID is nil when GitLab did not confirm an id.
type PartialDetail struct {
	Provider  string
	Project   string
	ProjectID *int64
	Step      string
	Recorded  bool
	Dropped   bool
	// Origin: OriginCreated or OriginLinked ("created" when an older broker sent none).
	Origin string
	// OriginGiven: the broker's detail carried `origin` (else Origin is the
	// older-broker default "created" and the caller decides by action).
	OriginGiven bool
}

// ValidGitLabProjectPath reports whether s is a GitLab project path as the
// registry holds it: 2 to 5 slash-separated names (a group path of at most 4
// segments plus the project name).
func ValidGitLabProjectPath(s string) bool {
	segs := strings.Split(s, "/")
	if len(segs) < 2 || len(segs) > registrymsg.MaxGroupDepth+1 {
		return false
	}
	for _, seg := range segs {
		if !registrymsg.ValidName(seg) {
			return false
		}
	}
	return true
}

// parsePartialDetail returns nil unless raw is exactly the documented object.
func parsePartialDetail(raw json.RawMessage) *PartialDetail {
	if len(raw) == 0 || len(raw) > 2048 {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil
	}
	vals := map[string]json.RawMessage{}
	for dec.More() {
		kt, err := dec.Token()
		key, ok := kt.(string)
		if err != nil || !ok {
			return nil
		}
		if _, dup := vals[key]; dup {
			return nil
		}
		var v json.RawMessage
		if dec.Decode(&v) != nil {
			return nil
		}
		vals[key] = v
	}
	if t, err := dec.Token(); err != nil || t != json.Delim('}') {
		return nil
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil
	}
	// the six documented members, plus `origin` (additive: an older broker has none)
	want := 6
	if _, hasOrigin := vals["origin"]; hasOrigin {
		want = 7
	}
	if len(vals) != want {
		return nil
	}
	d := &PartialDetail{}
	str := func(key string, dst *string) bool {
		v, ok := vals[key]
		return ok && json.Unmarshal(v, dst) == nil
	}
	boolean := func(key string, dst *bool) bool {
		v, ok := vals[key]
		return ok && json.Unmarshal(v, dst) == nil
	}
	if !str("provider", &d.Provider) || !str("project", &d.Project) || !str("step", &d.Step) ||
		!boolean("orphan_recorded", &d.Recorded) || !boolean("orphan_dropped", &d.Dropped) {
		return nil
	}
	d.Origin = OriginCreated
	if raw, ok := vals["origin"]; ok {
		var o string
		if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) || json.Unmarshal(raw, &o) != nil || o == "" || !ValidOrphanOrigin(o) {
			return nil
		}
		d.Origin = o
		d.OriginGiven = true
	}
	idRaw, ok := vals["project_id"]
	if !ok {
		return nil
	}
	if !bytes.Equal(bytes.TrimSpace(idRaw), []byte("null")) {
		var id int64
		dec := json.NewDecoder(bytes.NewReader(idRaw))
		dec.UseNumber()
		var n json.Number
		if dec.Decode(&n) != nil {
			return nil
		}
		if _, err := dec.Token(); err != io.EOF {
			return nil
		}
		if json.Unmarshal([]byte(n.String()), &id) != nil || id <= 0 || bytes.ContainsAny(idRaw, "\"") {
			return nil
		}
		d.ProjectID = &id
	}
	if !registrymsg.ValidProviderID(d.Provider) || !(ValidGitLabProjectPath(d.Project) || registrymsg.ValidRemotePath(d.Project)) || !partialSteps[d.Step] {
		return nil
	}
	return d
}

// ProviderList is the `providers` reply.
type ProviderList struct {
	Providers []ProviderListRow `json:"providers"`
}

// ProviderListRow is one provider with its in-use flag. docs/59 (U-D5): the
// web root members are nil when the broker predates them.
type ProviderListRow struct {
	ID       string `json:"id"`
	Kind     string `json:"kind"`
	BaseURL  string `json:"base_url"`
	SSHURL   string `json:"ssh_url"`
	TokenRef string `json:"token_ref"`
	InUse    bool   `json:"in_use"`
	// WebURL is the provider entry's web root ("" when none),
	// WebURLEffective the root web_url values are compared against ("" for
	// GitHub) and WebURLSource where it comes from: provider, config or default.
	WebURL          *string `json:"web_url"`
	WebURLEffective *string `json:"web_url_effective"`
	WebURLSource    *string `json:"web_url_source"`
}

// Providers reads the provider list (no signature, no side effect, no values).
func (c *Client) Providers(ctx context.Context) (*ProviderList, *OpError) {
	res, oerr := c.Do(ctx, OpProviders, map[string]any{})
	if oerr != nil {
		return nil, oerr
	}
	var v ProviderList
	if err := json.Unmarshal(res, &v); err != nil {
		return nil, unavailable()
	}
	return &v, nil
}

// docs/52: the GitLab groups this tool created. list_created_groups is an
// unsigned read (each record is read live at GitLab); delete_group is signed
// (the broker verifies, never orchd) and deletes ONE recorded, empty group.
const (
	OpListCreatedGroups = "list_created_groups"
	OpDeleteGroup       = "delete_group"
	// CodeDeleteGroupPartial: the DELETE may have happened or its record could
	// not be removed (never retried).
	CodeDeleteGroupPartial = "delete_group_partial"
)

func init() {
	// A little above the broker's own 60 s and 45 s.
	defaultTimeouts[OpListCreatedGroups] = 70 * time.Second
	defaultTimeouts[OpDeleteGroup] = 55 * time.Second
}

// CreatedGroupList is the `list_created_groups` reply.
type CreatedGroupList struct {
	Provider string            `json:"provider"`
	Groups   []CreatedGroupRow `json:"groups"`
}

// CreatedGroupRow is one record with its live state: ok, missing, changed or
// unknown; the counts and capped (a full page) are only meaningful for ok.
type CreatedGroupRow struct {
	Path          string `json:"path"`
	ID            int64  `json:"id"`
	Name          string `json:"name"`
	CreatedAt     string `json:"created_at"`
	State         string `json:"state"`
	ProjectCount  int    `json:"project_count"`
	SubgroupCount int    `json:"subgroup_count"`
	Capped        bool   `json:"capped"`
}

// CreatedGroups reads the group records of one provider (no signature, no
// side effect).
func (c *Client) CreatedGroups(ctx context.Context, provider string) (*CreatedGroupList, *OpError) {
	res, oerr := c.Do(ctx, OpListCreatedGroups, map[string]any{"provider": provider})
	if oerr != nil {
		return nil, oerr
	}
	var v CreatedGroupList
	if err := json.Unmarshal(res, &v); err != nil {
		return nil, unavailable()
	}
	return &v, nil
}

// docs/53: the groups panel. Both are unsigned reads at GitLab.
const (
	OpListProviderGroups = "list_provider_groups"
	OpDescribeGroup      = "describe_group"
)

func init() {
	// A little above the broker's own 60 s and 30 s.
	defaultTimeouts[OpListProviderGroups] = 70 * time.Second
	defaultTimeouts[OpDescribeGroup] = 40 * time.Second
}

// ProviderGroupList is the `list_provider_groups` reply: every group the
// provider's token can see.
type ProviderGroupList struct {
	Provider  string             `json:"provider"`
	Groups    []ProviderGroupRow `json:"groups"`
	Truncated bool               `json:"truncated"`
}

// ProviderGroupRow is one group of the list.
type ProviderGroupRow struct {
	Path               string `json:"path"`
	Name               string `json:"name"`
	ID                 int64  `json:"id"`
	ToolCreated        bool   `json:"tool_created"`
	RegisteredProjects int    `json:"registered_projects"`
}

// GroupDescription is the `describe_group` reply: one group read live (state
// ok, missing, changed or unknown; name and counts only meaningful for ok).
type GroupDescription struct {
	Path               string `json:"path"`
	Name               string `json:"name"`
	ID                 int64  `json:"id"`
	State              string `json:"state"`
	ToolCreated        bool   `json:"tool_created"`
	RegisteredProjects int    `json:"registered_projects"`
	ProjectCount       int    `json:"project_count"`
	SubgroupCount      int    `json:"subgroup_count"`
	Capped             bool   `json:"capped"`
	// docs/55 (X-D3): present only for an ok group that is not capped: the
	// full paths of its projects and direct subgroups (at most 99 each) and
	// whether an entry was skipped.
	Projects            *[]string `json:"projects,omitempty"`
	Subgroups           *[]string `json:"subgroups,omitempty"`
	InventoryIncomplete *bool     `json:"inventory_incomplete,omitempty"`
	// docs/56 (Y-D3): present only for an ok group: the registry's projects
	// of this provider inside the group (sorted by id, at most 99) and
	// whether a project of another provider has a remote there.
	Registered        *[]GroupRegistered `json:"registered,omitempty"`
	RegisteredForeign *bool              `json:"registered_foreign,omitempty"`
}

// GroupRegistered is one registered project inside a group (docs/56).
type GroupRegistered struct {
	ID         string `json:"id"`
	RemotePath string `json:"remote_path"`
}

// ProviderGroups reads every group the provider's token can see (no
// signature, no side effect).
func (c *Client) ProviderGroups(ctx context.Context, provider string) (*ProviderGroupList, *OpError) {
	res, oerr := c.Do(ctx, OpListProviderGroups, map[string]any{"provider": provider})
	if oerr != nil {
		return nil, oerr
	}
	var v ProviderGroupList
	if err := json.Unmarshal(res, &v); err != nil {
		return nil, unavailable()
	}
	return &v, nil
}

// DescribeGroup reads one group live (no signature, no side effect).
func (c *Client) DescribeGroup(ctx context.Context, provider, path string) (*GroupDescription, *OpError) {
	res, oerr := c.Do(ctx, OpDescribeGroup, map[string]any{"provider": provider, "path": path})
	if oerr != nil {
		return nil, oerr
	}
	var v GroupDescription
	if err := json.Unmarshal(res, &v); err != nil {
		return nil, unavailable()
	}
	return &v, nil
}

// docs/54: the repository picker. An unsigned read at the provider.
const OpListProviderRepos = "list_provider_repos"

func init() {
	// A little above the broker's own 60 s.
	defaultTimeouts[OpListProviderRepos] = 70 * time.Second
}

// ProviderRepoList is the `list_provider_repos` reply: one page of the
// repositories the provider's token can see.
type ProviderRepoList struct {
	Provider  string            `json:"provider"`
	Repos     []ProviderRepoRow `json:"repos"`
	Page      int               `json:"page"`
	HasMore   bool              `json:"has_more"`
	Truncated bool              `json:"truncated"`
}

// ProviderRepoRow is one repository of the page. Private and Archived are
// null for GitLab.
type ProviderRepoRow struct {
	Path     string `json:"path"`
	Name     string `json:"name"`
	ID       int64  `json:"id"`
	Private  *bool  `json:"private"`
	Archived *bool  `json:"archived"`
	Added    bool   `json:"added"`
	Project  string `json:"project"`
}

// ProviderRepos reads one page of the provider's repositories (no signature,
// no side effect).
func (c *Client) ProviderRepos(ctx context.Context, provider, search string, page int) (*ProviderRepoList, *OpError) {
	res, oerr := c.Do(ctx, OpListProviderRepos, map[string]any{"provider": provider, "search": search, "page": page})
	if oerr != nil {
		return nil, oerr
	}
	var v ProviderRepoList
	if err := json.Unmarshal(res, &v); err != nil {
		return nil, unavailable()
	}
	return &v, nil
}
