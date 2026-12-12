package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"sort"

	"aigate/internal/buildinfo"
	"aigate/internal/gate"
	"aigate/internal/orch/policy"
)

// GET /api/v1/settings/server (docs/61): the read-only settings view. orchd
// composes its own in-memory policy, its build identity and ONE broker
// `settings_view` call. Only numbers, fixed words and name-rule-checked
// strings reach the client: no config free text, user names, paths, token
// names, model data or host names. A broker that cannot answer (old broker,
// connection failure, malformed answer) only makes commands/web_urls null and
// "broker":"unavailable"; the rest is normal and the status stays 200.

// The fixed vocabularies and bounds of the view (one place; the web side has
// its own copy of the words).
var (
	// settingsFeatureIDs are the allowlist kinds shown, in this order. "notify"
	// is a known policy kind but is not a console-visible feature.
	settingsFeatureIDs = []string{"push_branch", "draft_pr", "ai_review", "pr_commands", "pr_revise", "base_repair", "auto_revise"}
	// settingsClassRe and settingsLevelRe are what a class name and a level
	// must match to be shown; anything else is skipped and counted.
	settingsClassRe = regexp.MustCompile(`^[a-z][a-z0-9-]{0,39}$`)
	settingsLevelRe = regexp.MustCompile(`^L[0-9]$`)
	settingsHashRe  = regexp.MustCompile(`^[0-9a-f]{12}$`)
)

const (
	settingsBrokerOK          = "ok"
	settingsBrokerUnavailable = "unavailable"
	settingsMaxCount          = 100000 // authors, pins, per hour
	settingsMaxLevel          = 60     // GitLab access levels are 0..50
)

// SettingsFeature is one allowlist kind and whether the policy lists it.
type SettingsFeature struct {
	ID      string `json:"id"`
	Enabled bool   `json:"enabled"`
}

// SettingsLimits are the policy limits (0 = not set; the daemon default applies).
type SettingsLimits struct {
	AgentTimeoutSeconds int   `json:"agent_timeout_seconds"`
	MaxConcurrent       int   `json:"max_concurrent"`
	MaxCommits          int   `json:"max_commits"`
	MaxFetchBytes       int64 `json:"max_fetch_bytes"`
}

// SettingsClass is one class with its level.
type SettingsClass struct {
	Name  string `json:"name"`
	Level string `json:"level"`
}

// SettingsPolicy is the policy part of the view.
type SettingsPolicy struct {
	Features       []SettingsFeature `json:"features"`
	AIReviewers    []string          `json:"ai_reviewers"`
	Limits         SettingsLimits    `json:"limits"`
	DefaultLevel   string            `json:"default_level"`
	Classes        []SettingsClass   `json:"classes"`
	ClassesSkipped int               `json:"classes_skipped"`
	RepoRoots      int               `json:"repo_roots"`
	Hash12         string            `json:"hash12"`
}

// SettingsCommands is the pr_commands part (counts and levels only).
type SettingsCommands struct {
	ReviewAuthors   int `json:"review_authors"`
	ReviseAuthors   int `json:"revise_authors"`
	MemberReviewMin int `json:"member_review_min"`
	MemberReviseMin int `json:"member_revise_min"`
	ListPerHour     int `json:"list_per_hour"`
}

// SettingsWebURLs is the gitlab_web_urls part.
type SettingsWebURLs struct {
	Pins int `json:"pins"`
}

// SettingsBuild is the three build identities ("" = broker unavailable).
type SettingsBuild struct {
	Orchd  string `json:"orchd"`
	Gate   string `json:"gate"`
	Broker string `json:"broker"`
}

// SettingsServerView is the whole response.
type SettingsServerView struct {
	Policy   SettingsPolicy    `json:"policy"`
	Commands *SettingsCommands `json:"commands"`
	WebURLs  *SettingsWebURLs  `json:"web_urls"`
	Build    SettingsBuild     `json:"build"`
	Broker   string            `json:"broker"`
}

// settingsPolicyOf renders a policy through the fixed vocabularies.
func settingsPolicyOf(p policy.Policy) SettingsPolicy {
	listed := map[string]bool{}
	for _, k := range p.Allowlist {
		listed[k] = true
	}
	out := SettingsPolicy{Features: make([]SettingsFeature, 0, len(settingsFeatureIDs)),
		AIReviewers: []string{}, Classes: []SettingsClass{}, DefaultLevel: p.DefaultLevel.String()}
	if !settingsLevelRe.MatchString(out.DefaultLevel) {
		out.DefaultLevel = policy.L0.String()
	}
	for _, id := range settingsFeatureIDs {
		out.Features = append(out.Features, SettingsFeature{ID: id, Enabled: listed[id]})
	}
	known := map[string]bool{}
	for _, r := range policy.KnownReviewers {
		known[r] = true
	}
	for _, r := range p.Reviewers() {
		if known[r] {
			out.AIReviewers = append(out.AIReviewers, r)
		}
	}
	out.Limits = SettingsLimits{AgentTimeoutSeconds: int(p.Limits.AgentTimeout.Seconds()), MaxConcurrent: p.Limits.MaxConcurrent,
		MaxCommits: p.Limits.MaxCommits, MaxFetchBytes: p.Limits.MaxFetchBytes}
	names := make([]string, 0, len(p.Classes))
	for n := range p.Classes {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		lv := p.Classes[n].String()
		if !settingsClassRe.MatchString(n) || !settingsLevelRe.MatchString(lv) {
			out.ClassesSkipped++
			continue
		}
		out.Classes = append(out.Classes, SettingsClass{Name: n, Level: lv})
	}
	out.RepoRoots = len(p.RepoRoots)
	if h := p.Hash(); len(h) >= 12 && settingsHashRe.MatchString(h[:12]) {
		out.Hash12 = h[:12]
	}
	return out
}

// parseBrokerSettings validates the broker's settings_view result. Exactly the
// contract's keys, integers within bounds, a well-formed build identity;
// anything else is not usable.
func parseBrokerSettings(raw []byte) (*SettingsCommands, *SettingsWebURLs, string, bool) {
	var top map[string]json.RawMessage
	if json.Unmarshal(raw, &top) != nil || len(top) != 3 {
		return nil, nil, "", false
	}
	prRaw, ok1 := top["pr_commands"]
	pinsRaw, ok2 := top["web_url_pins"]
	buildRaw, ok3 := top["build"]
	if !ok1 || !ok2 || !ok3 {
		return nil, nil, "", false
	}
	var pins int
	var build string
	if strictJSON(pinsRaw, &pins) != nil || pins < 0 || pins > settingsMaxCount ||
		strictJSON(buildRaw, &build) != nil || !buildinfo.Valid(build) {
		return nil, nil, "", false
	}
	var cmds *SettingsCommands
	if !bytes.Equal(bytes.TrimSpace(prRaw), []byte("null")) {
		var c SettingsCommands
		var keys map[string]json.RawMessage
		// exactly the five contract keys (a missing one would decode as 0)
		if json.Unmarshal(prRaw, &keys) != nil || len(keys) != 5 || strictJSON(prRaw, &c) != nil {
			return nil, nil, "", false
		}
		for _, n := range []int{c.ReviewAuthors, c.ReviseAuthors, c.ListPerHour} {
			if n < 0 || n > settingsMaxCount {
				return nil, nil, "", false
			}
		}
		for _, l := range []int{c.MemberReviewMin, c.MemberReviseMin} {
			if l < 0 || l > settingsMaxLevel {
				return nil, nil, "", false
			}
		}
		cmds = &c
	}
	return cmds, &SettingsWebURLs{Pins: pins}, build, true
}

// strictJSON decodes v refusing unknown fields and trailing data.
func strictJSON(b []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if dec.More() {
		return errTrailing
	}
	return nil
}

var errTrailing = errors.New("trailing data")

// settingsServer is GET /api/v1/settings/server. The method is fixed by the
// route pattern; the session check is the daemon's, like every read.
func (h *handler) settingsServer(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, h.settingsView(r.Context()))
}

// settingsView composes the read-only settings view (also read by the chatbot's
// get_server_settings tool).
func (h *handler) settingsView(ctx context.Context) SettingsServerView {
	v := SettingsServerView{Broker: settingsBrokerUnavailable,
		Build: SettingsBuild{Orchd: buildinfo.Unknown, Gate: gate.ToolVersion}}
	v.Policy = settingsPolicyOf(policy.Policy{})
	if h.settingsPolicy != nil {
		if p, ok := h.settingsPolicy(); ok {
			v.Policy = settingsPolicyOf(p)
		}
	}
	if buildinfo.Valid(h.buildID) {
		v.Build.Orchd = h.buildID
	}
	if h.broker != nil && h.broker.Socket != "" {
		if raw, oerr := h.broker.SettingsView(ctx); oerr == nil {
			if cmds, pins, build, ok := parseBrokerSettings(raw); ok {
				v.Commands, v.WebURLs, v.Build.Broker, v.Broker = cmds, pins, build, settingsBrokerOK
			}
		}
	}
	return v
}
