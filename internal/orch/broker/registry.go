package broker

import (
	"context"
	"encoding/json"
	"time"
)

// Registry ops (W3a). Reads (`projects`) are unsigned and secret-free; the two
// write ops carry a signature the broker verifies, never orchd. This file only
// shapes the calls and the replies: the broker's own text is never read.

// Op names of the registry.
const (
	OpProjects        = "projects"
	OpRegisterProject = "register_project"
	OpSetFlag         = "set_flag"
	// OpDisableFlag turns one project switch off (docs/42): unsigned, only ever to false.
	OpDisableFlag = "disable_flag"
	// W3f deletion ops (all signed).
	OpRemoveProject    = "remove_project"
	OpDeleteRemoteRepo = "delete_remote_repo"
	OpRemoveDeployKey  = "remove_deploy_key"
	OpClearOrphan      = "clear_orphan"
)

// Timeout is the broker's `timeout` reply code.
const CodeTimeout = "timeout"

func init() {
	// A little above the broker's own 10 s limit for these ops.
	defaultTimeouts[OpProjects] = 15 * time.Second
	defaultTimeouts[OpRegisterProject] = 15 * time.Second
	defaultTimeouts[OpSetFlag] = 15 * time.Second
	defaultTimeouts[OpDisableFlag] = 15 * time.Second
	// The broker gives these 60 s (W3g: detach_key reads, pages and deletes), 45 s, 60 s and 10 s: the client waits a
	// little longer, so a slow but successful delete is not reported as an
	// unknown outcome by orchd's own clock.
	defaultTimeouts[OpRemoveProject] = 70 * time.Second
	defaultTimeouts[OpDeleteRemoteRepo] = 55 * time.Second
	defaultTimeouts[OpRemoveDeployKey] = 70 * time.Second
	defaultTimeouts[OpClearOrphan] = 15 * time.Second
}

// RemoteLink is a project's remote repository (registry v3): Path is
// group/…/name (GitLab) or owner/repo (GitHub), ID the provider's numeric id
// when it confirmed one. KeySHA256 (registry v5, W3h) is the lowercase hex
// SHA-256 of the deploy key line signed when the remote was registered; empty
// when the row has none (an older row, or an older broker that does not send it).
type RemoteLink struct {
	Path      string `json:"path"`
	ID        *int64 `json:"id"`
	KeySHA256 string `json:"key_sha256,omitempty"`
}

// AutoMerge is a project's auto-merge setting (always off in W3a).
type AutoMerge struct {
	Enabled bool `json:"enabled"`
}

// Project is one registry entry as the broker reports it. Unknown fields of a
// newer broker are ignored.
type Project struct {
	ID        string      `json:"id"`
	Path      string      `json:"path"`
	Kind      string      `json:"kind"`
	AIContext bool        `json:"ai_context"`
	Provider  *string     `json:"provider"`
	Remote    *RemoteLink `json:"remote"`
	AutoMerge AutoMerge   `json:"auto_merge"`
	// Origin (registry v4): created, linked, unknown or legacy. A broker that
	// does not send it is read as unknown.
	Origin string `json:"origin"`
	// RemoteDeletedAt (registry v4): set (UTC "2006-01-02T15:04:05Z") only when
	// this tool deleted the project's remote repository; Remote is then null.
	RemoteDeletedAt *string `json:"remote_deleted_at"`
	// Switches (registry v6, docs/42): nil (absent, or an older broker) is on.
	PR           *bool `json:"pr"`
	ReviewOpenAI *bool `json:"review_openai"`
	ReviewClaude *bool `json:"review_claude"`
	ReviewCodex  *bool `json:"review_codex"`
	// AutoRevise (registry v9, docs/66): the automatic retry of a failed task.
	// nil (absent, or an older broker) is OFF: the opposite of the switches above.
	AutoRevise *bool `json:"auto_revise"`
	// MergeOnPass (registry v10, docs/69): the automatic merge. nil is OFF.
	MergeOnPass *bool `json:"merge_on_pass"`
}

// SwitchOn reads a switch of a project row: absent (nil) is on.
func SwitchOn(v *bool) bool { return v == nil || *v }

// SwitchExplicitOn reads a switch that is OFF unless the row says true (auto_revise).
func SwitchExplicitOn(v *bool) bool { return v != nil && *v }

// AutoMergeGlobal is the registry-wide switch.
type AutoMergeGlobal struct {
	Enabled   bool `json:"enabled"`
	MaxPerDay int  `json:"max_per_day"`
}

// RegistryView is the `projects` reply.
type RegistryView struct {
	Projects        []Project       `json:"projects"`
	Providers       []ProviderRow   `json:"providers"`
	AutoMergeGlobal AutoMergeGlobal `json:"auto_merge_global"`
	Orphans         []OrphanRow     `json:"orphans"`
}

// ProviderRow is one provider as the registry lists it (W3c): addresses and
// the NAME of its token, never a value.
type ProviderRow struct {
	ID       string `json:"id"`
	Kind     string `json:"kind"`
	BaseURL  string `json:"base_url"`
	SSHURL   string `json:"ssh_url"`
	TokenRef string `json:"token_ref"`
	// WebURL (docs/59) is the GitLab web root of the entry ("" when none); the
	// set_provider answer echoes it.
	WebURL string `json:"web_url,omitempty"`
}

// OrphanRow is a GitLab project a failed create_project left behind. Values
// only; the broker never deletes it.
type OrphanRow struct {
	Provider  string `json:"provider"`
	Project   string `json:"project"`
	ProjectID *int64 `json:"project_id"`
	Step      string `json:"step"`
	At        string `json:"at"`
	Origin    string `json:"origin"` // "created" or "linked" ("" from an older broker: created)
}

// Projects reads the registry (no signature, no side effect).
func (c *Client) Projects(ctx context.Context) (*RegistryView, *OpError) {
	res, oerr := c.Do(ctx, OpProjects, map[string]any{})
	if oerr != nil {
		return nil, oerr
	}
	var v RegistryView
	if err := json.Unmarshal(res, &v); err != nil {
		return nil, unavailable()
	}
	return &v, nil
}

// Write sends register_project or set_flag once. It never retries: see
// UnknownOutcome for what a failure may mean.
func (c *Client) Write(ctx context.Context, op string, args any) (*Project, *OpError) {
	res, oerr := c.Do(ctx, op, args)
	if oerr != nil {
		return nil, oerr
	}
	var p Project
	if err := json.Unmarshal(res, &p); err != nil {
		return nil, &OpError{Code: "bad_reply"}
	}
	return &p, nil
}

// UnknownOutcome reports whether a failed WRITE may still have happened: the
// request was completely sent and the answer was a broker `timeout`, or none
// arrived intact (dropped connection, garbage, client time limit). A failure
// before the request was fully written, or any other broker refusal, is known
// not to have changed anything.
func (e *OpError) UnknownOutcome() bool {
	return !e.Unsent && (e.Code == CodeTimeout || e.Code == CodeUnavailable)
}
