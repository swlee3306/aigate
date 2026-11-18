// Package broker is the orch-broker service: the only process that holds the
// AI key and the GitLab token. It serves one JSON request per connection on a
// unix socket, for allow-listed uids only, under hourly and rolling weekly
// limits. Secrets never appear in replies, logs or error strings.
package broker

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/url"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"aigate/internal/registrymsg"
)

// Config is /etc/orch-broker/broker.json (shape fixed by decision D2).
type Config struct {
	Version      int          `json:"version"`
	Socket       string       `json:"socket"`
	SocketGroup  string       `json:"socket_group"`
	AllowUIDs    []string     `json:"allow_uids"`
	OpenAI       OpenAIConfig `json:"openai"`
	Limits       LimitsConfig `json:"limits"`
	ContextRepos []string     `json:"context_repos"` // legacy: read once for migration, then the registry wins
	RepoRoots    []string     `json:"repo_roots"`    // optional: directories whose direct children may be registered
	GitLab       GitLabConfig `json:"gitlab"`
	// PRCommands (docs/45) is optional: absent, nobody may command a PR.
	PRCommands *PRCommandsConfig `json:"pr_commands,omitempty"`
	// GitLabWebURLs (docs/49) is optional: per GitLab provider id, the web
	// root its web_url values are compared against instead of base_url.
	GitLabWebURLs GitLabWebURLs `json:"gitlab_web_urls,omitempty"`
	uids          []uint32      // allow_uids resolved at start
}

// OpenAIConfig names the model and its price; both are required.
//
// docs/40 Q-D5: review_model (optional) is the model review_mr uses instead
// of model. The price list has one entry (pricing, the price of model), so a
// review_model other than model must come with its own review_pricing, or
// the budget would be computed with the wrong price; without it the load
// fails. Absent (or equal to model), review_mr uses model and pricing as
// before.
type OpenAIConfig struct {
	Model           string   `json:"model"`
	ReviewModel     string   `json:"review_model,omitempty"`
	KeyFile         string   `json:"key_file"`
	MaxOutputTokens int64    `json:"max_output_tokens"`
	MaxInputBytes   int64    `json:"max_input_bytes"`
	Pricing         Pricing  `json:"pricing"`
	ReviewPricing   *Pricing `json:"review_pricing,omitempty"`
}

// ReviewModelAndPricing is the model review_mr calls and the price its budget
// is reserved and settled with (docs/40 Q-D5).
func (o OpenAIConfig) ReviewModelAndPricing() (string, Pricing) {
	if o.ReviewModel == "" || o.ReviewModel == o.Model {
		return o.Model, o.Pricing
	}
	if o.ReviewPricing == nil {
		return o.Model, o.Pricing // unreachable after validate
	}
	return o.ReviewModel, *o.ReviewPricing
}

// Pricing is USD per million tokens. Cached input is billed at the input rate
// (conservative).
type Pricing struct {
	InputPerMTok  float64 `json:"input_usd_per_mtok"`
	OutputPerMTok float64 `json:"output_usd_per_mtok"`
}

// LimitsConfig holds the hourly caps and the rolling 7-day USD budget.
type LimitsConfig struct {
	RefinePerHour   int     `json:"refine_per_hour"`
	CreateMRPerHour int     `json:"create_mr_per_hour"`
	ReviewMRPerHour int     `json:"review_mr_per_hour"` // docs/38
	DiagnosePerHour int     `json:"diagnose_per_hour"`  // docs/43
	WeeklyBudgetUSD float64 `json:"weekly_budget_usd"`
	// PostNoticePerHour caps post_notice (docs/46, default 120).
	PostNoticePerHour int `json:"post_notice_per_hour"`
	// DeleteGroupPerHour caps delete_group (docs/52, default 5).
	DeleteGroupPerHour int `json:"delete_group_per_hour"`
}

// GitLabConfig is the single GitLab the broker may talk to. An empty BaseURL
// means MR creation is not configured.
type GitLabConfig struct {
	BaseURL      string            `json:"base_url"`
	TokenFile    string            `json:"token_file"`
	Projects     map[string]string `json:"projects"`
	TargetBranch string            `json:"target_branch"`
}

// Configured reports whether a GitLab base URL is set.
func (g GitLabConfig) Configured() bool { return g.BaseURL != "" }

// UIDs returns the allow-listed uids resolved from allow_uids.
func (c Config) UIDs() []uint32 { return append([]uint32(nil), c.uids...) }

// LoadOptions are the test seams of LoadConfig.
type LoadOptions struct {
	Trust      TrustOptions
	LookupUser func(name string) (uint32, error) // nil: os/user
}

// LoadConfig reads the config after the trust checks (root-owned, no
// group/other write, trusted ancestor chain). Fails closed.
func LoadConfig(path string) (Config, error) { return LoadConfigOpts(path, LoadOptions{}) }

// Defaults for settings whose key is absent. An explicit 0 or negative value
// is refused: a safety limit is never silently widened.
const (
	defaultMaxOutputTokens = 4096
	defaultMaxInputBytes   = 262144
	defaultRefinePerHour   = 20
	defaultCreateMRPerHour = 30
	defaultReviewMRPerHour = 20
	defaultDiagnosePerHour = 10
	defaultWeeklyBudgetUSD = 25
)

var (
	errConfigFormat = errors.New("설정 형식이 올바르지 않습니다")
	errBadLimit     = errors.New("한도 값은 생략하거나 양수여야 합니다(0 이하는 시작 거부)")
	projectRE       = regexp.MustCompile(`^[A-Za-z0-9_.-]+(/[A-Za-z0-9_.-]+)+$`)
	branchRE        = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,99}$`)
)

// LoadConfigOpts is LoadConfig with injectable trust and user lookup. Error
// texts are fixed sentences; they never reflect configuration values.
func LoadConfigOpts(path string, o LoadOptions) (Config, error) {
	data, err := readTrustedFile(path, o.Trust)
	if err != nil {
		return Config{}, err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	// Absent sections take their defaults (present ones go through the
	// presence-aware UnmarshalJSON methods).
	c := Config{Limits: defaultLimits()}
	if err := dec.Decode(&c); err != nil {
		if errors.Is(err, errBadLimit) {
			return Config{}, errBadLimit
		}
		if errors.Is(err, errBadGitLabWebURLs) {
			return Config{}, errBadGitLabWebURLs
		}
		return Config{}, errConfigFormat // not wrapped: json errors can quote values
	}
	if _, err := dec.Token(); err != io.EOF {
		return Config{}, errors.New("설정 뒤에 불필요한 데이터가 있습니다")
	}
	lookup := o.LookupUser
	if lookup == nil {
		lookup = lookupUserUID
	}
	if err := c.validate(lookup); err != nil {
		return Config{}, err
	}
	return c, nil
}

func lookupUserUID(name string) (uint32, error) {
	u, err := user.Lookup(name)
	if err != nil {
		return 0, err
	}
	n, err := strconv.ParseUint(u.Uid, 10, 32)
	if err != nil {
		return 0, err
	}
	return uint32(n), nil
}

func goodPositive(v float64) bool { return v > 0 && !math.IsNaN(v) && !math.IsInf(v, 0) && v < 1e9 }

func (c *Config) validate(lookup func(string) (uint32, error)) error {
	if c.Version != 1 {
		return errors.New("지원하지 않는 설정 버전입니다")
	}
	if !filepath.IsAbs(c.Socket) || filepath.Clean(c.Socket) != c.Socket {
		return errors.New("소켓 경로는 정리된 절대 경로여야 합니다")
	}
	if c.SocketGroup == "" {
		return errors.New("socket_group이 비어 있습니다")
	}
	if len(c.AllowUIDs) == 0 {
		return errors.New("allow_uids가 비어 있습니다")
	}
	c.uids = nil
	for _, name := range c.AllowUIDs {
		uid, err := lookup(name)
		if name == "" || err != nil {
			return errors.New("allow_uids의 계정을 확인할 수 없습니다")
		}
		c.uids = append(c.uids, uid)
	}
	oa := &c.OpenAI
	if oa.Model == "" {
		return errors.New("openai.model이 비어 있습니다(사용자가 설정에 적어야 합니다)")
	}
	if !goodPositive(oa.Pricing.InputPerMTok) || !goodPositive(oa.Pricing.OutputPerMTok) {
		return errors.New("openai.pricing의 입력·출력 단가는 양수여야 합니다(사용자가 설정에 적어야 합니다)")
	}
	if oa.ReviewModel != "" && oa.ReviewModel != oa.Model {
		if oa.ReviewPricing == nil || !goodPositive(oa.ReviewPricing.InputPerMTok) || !goodPositive(oa.ReviewPricing.OutputPerMTok) {
			return errors.New("openai.review_model의 가격(openai.review_pricing)이 없습니다(사용자가 설정에 적어야 합니다)")
		}
	} else if oa.ReviewPricing != nil {
		return errors.New("openai.review_pricing은 openai.review_model이 openai.model과 다를 때만 씁니다")
	}
	if !filepath.IsAbs(oa.KeyFile) {
		return errors.New("openai.key_file은 절대 경로여야 합니다")
	}
	if oa.MaxOutputTokens <= 0 || oa.MaxInputBytes <= 0 {
		return errBadLimit
	}
	l := &c.Limits
	if l.RefinePerHour <= 0 || l.CreateMRPerHour <= 0 || l.ReviewMRPerHour <= 0 || l.DiagnosePerHour <= 0 || l.PostNoticePerHour <= 0 || l.DeleteGroupPerHour <= 0 || !goodPositive(l.WeeklyBudgetUSD) {
		return errBadLimit
	}
	for _, r := range c.ContextRepos {
		if !filepath.IsAbs(r) || filepath.Clean(r) != r {
			return errors.New("context_repos는 정리된 절대 경로여야 합니다")
		}
	}
	for _, r := range c.RepoRoots {
		if !cleanAbs(r) {
			return errors.New("repo_roots는 정리된 절대 경로여야 합니다")
		}
	}
	if !c.GitLabWebURLs.valid() {
		return errBadGitLabWebURLs
	}
	return c.GitLab.validate()
}

func (g *GitLabConfig) validate() error {
	if g.BaseURL == "" {
		if g.TokenFile != "" || len(g.Projects) != 0 {
			return errors.New("gitlab.base_url 없이 다른 gitlab 값을 쓸 수 없습니다")
		}
		return nil
	}
	u, err := url.Parse(g.BaseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil ||
		u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return errors.New("gitlab.base_url은 http(s)://주소[:포트] 형식이어야 합니다")
	}
	if !filepath.IsAbs(g.TokenFile) {
		return errors.New("gitlab.token_file은 절대 경로여야 합니다")
	}
	for repo, proj := range g.Projects {
		if !filepath.IsAbs(repo) || filepath.Clean(repo) != repo || !projectRE.MatchString(proj) || strings.Contains("/"+proj+"/", "/../") || strings.Contains("/"+proj+"/", "/./") {
			return errors.New("gitlab.projects 항목이 올바르지 않습니다")
		}
	}
	if g.TargetBranch == "" {
		g.TargetBranch = "main"
	}
	if !branchRE.MatchString(g.TargetBranch) {
		return errors.New("gitlab.target_branch가 올바르지 않습니다")
	}
	return nil
}

// Secrets are the AI key and the GitLab token read from their files. The
// values are only reachable through accessors; formatting a Secrets value
// prints a fixed placeholder.
type Secrets struct {
	openai string
	gitlab string
}

// OpenAIKey returns the AI key (only for the outbound request code).
func (s Secrets) OpenAIKey() string { return s.openai }

// GitLabToken returns the GitLab token (only for the outbound request code).
func (s Secrets) GitLabToken() string { return s.gitlab }

func (Secrets) String() string   { return "[secrets]" }
func (Secrets) GoString() string { return "[secrets]" }

func (s Secrets) values() []string {
	var v []string
	if s.openai != "" {
		v = append(v, s.openai)
	}
	if s.gitlab != "" {
		v = append(v, s.gitlab)
	}
	return v
}

// LoadSecrets reads the key and token files. A key file the broker's own
// account does not own, or that anyone else can access, refuses start.
// ownerOK nil means "owned by the current effective uid".
func LoadSecrets(c Config, ownerOK func(uint32) bool) (Secrets, error) {
	if ownerOK == nil {
		euid := uint32(os.Geteuid())
		ownerOK = func(uid uint32) bool { return uid == euid }
	}
	var s Secrets
	k, err := readSecretFile(c.OpenAI.KeyFile, ownerOK)
	if err != nil {
		return Secrets{}, errors.New("OpenAI " + err.Error())
	}
	s.openai = k
	if c.GitLab.Configured() {
		t, err := readSecretFile(c.GitLab.TokenFile, ownerOK)
		if err != nil {
			return Secrets{}, errors.New("GitLab 토큰 " + err.Error())
		}
		s.gitlab = t
	}
	return s, nil
}

// strictDecode decodes b into v refusing unknown keys.
func strictDecode(b []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}

// UnmarshalJSON makes the limits presence-aware: an absent key takes its
// default, an explicit 0 or negative value is refused.
func (l *LimitsConfig) UnmarshalJSON(b []byte) error {
	var a struct {
		Refine   *int     `json:"refine_per_hour"`
		CreateMR *int     `json:"create_mr_per_hour"`
		ReviewMR *int     `json:"review_mr_per_hour"`
		Diagnose *int     `json:"diagnose_per_hour"`
		Budget   *float64 `json:"weekly_budget_usd"`
		Notice   *int     `json:"post_notice_per_hour"`
		DelGroup *int     `json:"delete_group_per_hour"`
	}
	if err := strictDecode(b, &a); err != nil {
		return errConfigFormat
	}
	*l = defaultLimits()
	if a.Refine != nil {
		if *a.Refine <= 0 {
			return errBadLimit
		}
		l.RefinePerHour = *a.Refine
	}
	if a.CreateMR != nil {
		if *a.CreateMR <= 0 {
			return errBadLimit
		}
		l.CreateMRPerHour = *a.CreateMR
	}
	if a.ReviewMR != nil {
		if *a.ReviewMR <= 0 {
			return errBadLimit
		}
		l.ReviewMRPerHour = *a.ReviewMR
	}
	if a.Diagnose != nil {
		if *a.Diagnose <= 0 {
			return errBadLimit
		}
		l.DiagnosePerHour = *a.Diagnose
	}
	if a.Budget != nil {
		if !goodPositive(*a.Budget) {
			return errBadLimit
		}
		l.WeeklyBudgetUSD = *a.Budget
	}
	if a.Notice != nil {
		if *a.Notice <= 0 {
			return errBadLimit
		}
		l.PostNoticePerHour = *a.Notice
	}
	if a.DelGroup != nil {
		if *a.DelGroup <= 0 {
			return errBadLimit
		}
		l.DeleteGroupPerHour = *a.DelGroup
	}
	return nil
}

// defaultLimits are the limits of an absent limits section or key.
func defaultLimits() LimitsConfig {
	return LimitsConfig{RefinePerHour: defaultRefinePerHour, CreateMRPerHour: defaultCreateMRPerHour, ReviewMRPerHour: defaultReviewMRPerHour,
		DiagnosePerHour: defaultDiagnosePerHour, WeeklyBudgetUSD: defaultWeeklyBudgetUSD, PostNoticePerHour: defaultPostNoticePerHour,
		DeleteGroupPerHour: defaultDeleteGroupPerHour}
}

// UnmarshalJSON makes max_output_tokens and max_input_bytes presence-aware
// in the same way.
func (o *OpenAIConfig) UnmarshalJSON(b []byte) error {
	var a struct {
		Model           string   `json:"model"`
		ReviewModel     *string  `json:"review_model"`
		KeyFile         string   `json:"key_file"`
		MaxOutputTokens *int64   `json:"max_output_tokens"`
		MaxInputBytes   *int64   `json:"max_input_bytes"`
		Pricing         Pricing  `json:"pricing"`
		ReviewPricing   *Pricing `json:"review_pricing"`
	}
	if err := strictDecode(b, &a); err != nil {
		return errConfigFormat
	}
	if a.ReviewModel != nil && *a.ReviewModel == "" {
		return errConfigFormat // present but empty: a typo, not "use model"
	}
	*o = OpenAIConfig{Model: a.Model, KeyFile: a.KeyFile, Pricing: a.Pricing, ReviewPricing: a.ReviewPricing,
		MaxOutputTokens: defaultMaxOutputTokens, MaxInputBytes: defaultMaxInputBytes}
	if a.ReviewModel != nil {
		o.ReviewModel = *a.ReviewModel
	}
	if a.MaxOutputTokens != nil {
		if *a.MaxOutputTokens <= 0 {
			return errBadLimit
		}
		o.MaxOutputTokens = *a.MaxOutputTokens
	}
	if a.MaxInputBytes != nil {
		if *a.MaxInputBytes <= 0 {
			return errBadLimit
		}
		o.MaxInputBytes = *a.MaxInputBytes
	}
	return nil
}

// ---------- gitlab_web_urls (docs/49) ----------

const (
	maxGitLabWebURLs   = 20
	maxGitLabWebURLLen = 200
)

var errBadGitLabWebURLs = errors.New("gitlab_web_urls 설정이 올바르지 않습니다(제공자 id → http(s)://주소[:포트], 경로·끝 '/' 없음, 200바이트 이하, 20개 이하, 중복 없음)")

// GitLabWebURLs maps a GitLab provider id to the web root (scheme://host[:port])
// that GitLab writes in its web_url values when its external_url differs from
// the registered base URL. The value is only compared, exactly as written:
// it is never dialed, resolved or checked against the address policy.
type GitLabWebURLs map[string]string

// UnmarshalJSON refuses duplicate keys (encoding/json would keep the last
// one silently), a second gitlab_web_urls key and non-string values. null is
// no pins. The shape of keys and values is checked by valid.
func (g *GitLabWebURLs) UnmarshalJSON(b []byte) error {
	if *g != nil {
		return errBadGitLabWebURLs // the key appeared twice
	}
	if bytes.Equal(bytes.TrimSpace(b), []byte("null")) {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return errBadGitLabWebURLs
	}
	out := GitLabWebURLs{}
	for dec.More() {
		kt, err := dec.Token()
		key, isStr := kt.(string)
		if err != nil || !isStr {
			return errBadGitLabWebURLs
		}
		vt, err := dec.Token()
		val, isStr := vt.(string)
		if _, dup := out[key]; err != nil || !isStr || dup {
			return errBadGitLabWebURLs
		}
		out[key] = val
	}
	if t, err := dec.Token(); err != nil || t != json.Delim('}') {
		return errBadGitLabWebURLs
	}
	*g = out
	return nil
}

// valid: at most maxGitLabWebURLs entries, each key a provider id and each
// value a web root.
func (g GitLabWebURLs) valid() bool {
	if len(g) > maxGitLabWebURLs {
		return false
	}
	for id, v := range g {
		if !registrymsg.ValidProviderID(id) || !validWebRoot(v) {
			return false
		}
	}
	return true
}

// validWebRoot: printable ASCII, at most maxGitLabWebURLLen bytes, exactly
// "http(s)://host[:port]" (no path, trailing '/', query, fragment or user
// information; the string must be what scheme and host rebuild).
func validWebRoot(v string) bool {
	if v == "" || len(v) > maxGitLabWebURLLen || !printableASCII(v) {
		return false
	}
	u, err := url.Parse(v)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.Scheme+"://"+u.Host != v {
		return false
	}
	return !strings.HasSuffix(u.Host, ":")
}
