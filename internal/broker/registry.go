package broker

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"aigate/internal/registrymsg"
)

// The project registry (decision D1) is owned by the broker: one JSON file in
// the 0700 state directory, 0600, written atomically. The broker is the only
// writer, and this file holds the only write code (writeAtomic is also used by
// the used-request store).
//
// Fail closed: only a truly missing file starts a fresh registry (and migrates
// the legacy broker.json entries once). A file that is broken, unknown-keyed,
// of a version other than 1 to 8, not owned by the broker account or not
// 0600 is never treated as "absent": the broker keeps running but every read
// and write that depends on the registry answers registry_unavailable.
//
// Versions. The file is version 8 (docs/59: a GitLab provider may carry
// web_url, the web root its web_url values are compared against; absent or ""
// means none). Version 7 (docs/52) let the registry carry `groups`,
// the records of the GitLab groups this tool created; absent means none.
// Version 6 (docs/42) let a project carry the switches
// pr, review_openai, review_claude and review_codex, booleans; absent means
// on. Version 5 (W3h) let a remote carry key_sha256, the
// signed deploy_key_sha256 of the registration that linked it. Version 4 (W3f)
// gave every project its origin, created|linked|unknown|legacy, and
// remote_deleted_at. Version 3
// (W3e) added provider kinds gitlab and github, per-project remote:{path,id}
// and orphan records. A valid version 1 (W3a/W3b), version 2 (W3c,
// gitlab:{project,project_id} links), version 3, 4, 5, 6 or 7 file is migrated
// to 8 when it is opened: same content and meaning (v1-v3 rows get their
// origin; v4 rows are kept as they are, with no key hash; v5 rows get no
// switch fields, which means every switch is on; no file before v7 has group
// records; no file before v8 has a provider web_url), rewritten
// atomically as 0600 (temp file, fsync, rename), after a byte-exact backup
// registry.json.v<N>.bak that is never overwritten; if either write fails the
// old file is untouched and the open is a start failure. An older broker
// accepts only its own version and refuses unknown keys, so it treats a newer
// file as broken (fail closed): rolling the broker back means restoring the
// registry from that backup (W3g: registry.json.v4.bak; docs/42:
// registry.json.v5.bak; docs/52: registry.json.v6.bak; docs/59:
// registry.json.v7.bak).

const (
	// RegistryFileName and UsedRequestsFileName live in the state directory.
	RegistryFileName     = "registry.json"
	UsedRequestsFileName = "used-requests.json"

	// registryVersion is what this code writes. registryVersionV9, V8, V7, V6, V5, V4,
	// V3, V2 and V1 are the older versions it still reads (and migrates).
	// TestOldBrokerRefusesV10, TestOldBrokerRefusesV9, TestOldBrokerRefusesV8, TestOldBrokerRefusesV7, TestOldBrokerRefusesV6, TestOldBrokerRefusesV5,
	// TestOldBrokerRefusesV4, TestOldBrokerRefusesV3 and
	// TestOldBrokerVersionRefusesV2 pin them.
	registryVersion = 10
	// registryVersionV9 is the docs/66 file shape: projects have no merge_on_pass.
	registryVersionV9 = 9
	// registryVersionV8 is the docs/59 file shape: projects have no auto_revise.
	registryVersionV8 = 8
	// registryVersionV7 is the docs/52 file shape: providers have no web_url.
	registryVersionV7 = 7
	// registryVersionV6 is the docs/42 file shape: no group records.
	registryVersionV6 = 6
	// registryVersionV5 is the W3h file shape: projects have no switches.
	registryVersionV5 = 5
	// registryVersionV4 is the W3f/W3g file shape: remotes have no key_sha256.
	registryVersionV4 = 4
	// registryVersionV3 is the W3e file shape: projects have no origin.
	registryVersionV3 = 3
	// registryVersionV2 is the W3c file shape: project links are
	// gitlab:{project,project_id}; read once and migrated to version 3.
	registryVersionV2 = 2
	registryVersionV1 = 1
	maxStateFile      = 1 << 20
	maxProjects       = 500
	maxPathBytes      = 4096
	maxProviders      = 20
	maxOrphans        = 100
	maxGroups         = 200 // docs/52: records of created groups
)

var (
	// ErrRegistryBroken: the registry file exists but cannot be trusted.
	ErrRegistryBroken = errors.New("프로젝트 등록부를 사용할 수 없습니다")
	// ErrMigrationConflict: legacy entries cannot be turned into a valid registry.
	ErrMigrationConflict = errors.New("옛 설정을 등록부로 옮길 수 없습니다(프로젝트 id 충돌 또는 형식 오류)")

	projectIDRE   = regexp.MustCompile(`^[a-z][a-z0-9-]{0,39}$`)
	projectKindRE = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)
	orphanStepRE  = regexp.MustCompile(`^[a-z][a-z_]{0,31}$`)
	keySHA256RE   = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// orphanTimeLayout is the only accepted form of Orphan.At (UTC, whole seconds).
const orphanTimeLayout = "2006-01-02T15:04:05Z"

// legacyKind is the policy class name given to projects migrated from
// broker.json (the old config knows no classes).
const legacyKind = "legacy"

// Registry is the D1 shape (version 8).
type Registry struct {
	Version         int           `json:"version"`
	Providers       []Provider    `json:"providers"`
	Projects        []Project     `json:"projects"`
	AutoMergeGlobal AutoMergeGlob `json:"auto_merge_global"`
	Orphans         []Orphan      `json:"orphans"`
	// Groups (version 7, docs/52 G-D1) records the GitLab groups this tool
	// created (create_group). Optional: absent means none (and none is not
	// written). Only a group with a record may be deleted (delete_group).
	Groups []CreatedGroup `json:"groups,omitempty"`
}

// CreatedGroup is the record of one GitLab group create_group made: the
// provider (a registered GitLab provider), the group's full path and numeric
// id as GitLab answered them, and when (UTC "2006-01-02T15:04:05Z").
type CreatedGroup struct {
	Provider  string `json:"provider"`
	Path      string `json:"path"`
	ID        int64  `json:"id"`
	CreatedAt string `json:"created_at"`
}

// Provider is a configured Git provider: kind gitlab or github. TokenRef names
// a token of the same kind in the token store; the token value is never here.
//
// WebURL (version 8, docs/59 U-D1) is optional and GitLab only: the web root
// (registrymsg.ValidProviderWebURL) GitLab writes in its web_url values when
// its external_url differs from BaseURL. It is only compared, never dialed or
// resolved; requests go to BaseURL alone. "" (absent) means none.
type Provider struct {
	ID       string `json:"id"`
	Kind     string `json:"kind"`
	BaseURL  string `json:"base_url"`
	SSHURL   string `json:"ssh_url"`
	TokenRef string `json:"token_ref"`
	WebURL   string `json:"web_url,omitempty"`
}

// providerV7 is a provider of a version 2 to 7 file: no web_url.
type providerV7 struct {
	ID       string `json:"id"`
	Kind     string `json:"kind"`
	BaseURL  string `json:"base_url"`
	SSHURL   string `json:"ssh_url"`
	TokenRef string `json:"token_ref"`
}

// providersOf converts the providers of an older file (nil stays nil).
func providersOf(old []providerV7) []Provider {
	if old == nil {
		return nil
	}
	out := make([]Provider, 0, len(old))
	for _, p := range old {
		out = append(out, Provider{ID: p.ID, Kind: p.Kind, BaseURL: p.BaseURL, SSHURL: p.SSHURL, TokenRef: p.TokenRef})
	}
	return out
}

// Orphan records a GitLab project that a failed create_project left behind
// (the broker never deletes it). Values only: no tokens, no response bodies.
// ProjectID is null when GitLab did not confirm the id. At is UTC
// "2006-01-02T15:04:05Z". Provider need not exist any more.
type Orphan struct {
	Provider  string `json:"provider"`
	Project   string `json:"project"`
	ProjectID *int64 `json:"project_id"`
	Step      string `json:"step"`
	At        string `json:"at"`
	// Origin says how the repository came to be: "created" (a create_project
	// that stopped part way: the repository is ours to be cleaned by hand) or
	// "linked" (link_project/attach_remote: the repository existed before and
	// only a deploy key may have been added: remove the key, NEVER the
	// repository). Records written before W3e's fix round have none: they are
	// read as "created".
	Origin string `json:"origin"`
}

// Orphan and project origins. A project's origin is how it came to be:
// created (create_project made the repository), linked (link_project took an
// existing one), unknown (registered before origins were recorded, or by
// register_project: nothing proves who made the repository) or legacy (a
// project that came from broker.json, kind legacy). Orphans only use created
// and linked.
const (
	OriginCreated = "created"
	OriginLinked  = "linked"
	OriginUnknown = "unknown"
	OriginLegacy  = "legacy"
)

func validProjectOrigin(o string) bool {
	return o == OriginCreated || o == OriginLinked || o == OriginUnknown || o == OriginLegacy
}

// originForKind is the origin of a project that exists without a recorded one:
// legacy for the legacy kind, unknown for everything else.
func originForKind(kind string) string {
	if kind == legacyKind {
		return OriginLegacy
	}
	return OriginUnknown
}

// orphanDroppedLog is the fixed log line written when the oldest orphan record
// is dropped to stay within maxOrphans (no values).
const orphanDroppedLog = "orphan record dropped: the list is at its limit of 100"

// AddOrphan appends o. The registry never holds more than maxOrphans (100)
// records: when the list overflows, the OLDEST records are dropped and dropped
// is true (callers tell the user).
func (r *Registry) AddOrphan(o Orphan) (dropped bool) {
	if o.Origin == "" {
		o.Origin = OriginCreated
	}
	if o.ProjectID != nil {
		id := *o.ProjectID
		o.ProjectID = &id
	}
	r.Orphans = append(r.Orphans, o)
	if n := len(r.Orphans) - maxOrphans; n > 0 {
		r.Orphans = append([]Orphan(nil), r.Orphans[n:]...)
		return true
	}
	return false
}

// AddOrphan stores an orphan record (see Registry.AddOrphan) and persists it.
// dropped reports that the oldest record was discarded; that is also logged as
// one fixed line. If the write fails nothing changes and dropped is false.
func (s *RegistryStore) AddOrphan(o Orphan) (dropped bool, err error) {
	d := false
	if err = s.Update(func(r *Registry) error { d = r.AddOrphan(o); return nil }); err != nil {
		return false, err
	}
	if d {
		if s.opts.Logf != nil {
			s.opts.Logf("%s", orphanDroppedLog)
		} else {
			log.Print(orphanDroppedLog)
		}
	}
	return d, nil
}

// Project is one registered repository. Provider is a provider id or null (a
// project that has no provider, such as every project of a v1 registry). Remote
// carries the repository path (group/…/name for GitLab, owner/repo for GitHub)
// used by create_mr and the publish resolver; with a provider it may also carry
// the numeric repository id.
type Project struct {
	ID        string      `json:"id"`
	Path      string      `json:"path"`
	Kind      string      `json:"kind"`
	AIContext bool        `json:"ai_context"`
	Provider  *string     `json:"provider"`
	Remote    *RemoteLink `json:"remote"`
	AutoMerge AutoMerge   `json:"auto_merge"`
	// Origin (version 4) is required. RemoteDeletedAt is set only when the tool
	// deleted the project's remote repository: UTC "2006-01-02T15:04:05Z", only
	// with Remote null and origin created.
	Origin          string  `json:"origin"`
	RemoteDeletedAt *string `json:"remote_deleted_at,omitempty"`
	// Switches (version 6, docs/42 P-D1). Absent (nil) means on: a row from
	// before version 6 behaves as before. Only a provider-linked row (provider
	// and remote) is affected: create_mr refuses with switched_off when PR is
	// false, review_mr/post_review when the reviewer's switch is false.
	// set_flag (signed) writes true or false; disable_flag writes false.
	PR           *bool `json:"pr,omitempty"`
	ReviewOpenAI *bool `json:"review_openai,omitempty"`
	ReviewClaude *bool `json:"review_claude,omitempty"`
	ReviewCodex  *bool `json:"review_codex,omitempty"`
	// AutoRevise (version 9, docs/66): the automatic retry of a failed task.
	// Absent (nil) means OFF, the opposite of the switches above. Only orchd
	// reads it (no broker operation depends on it); set_flag (signed) writes
	// true or false, disable_flag writes false.
	AutoRevise *bool `json:"auto_revise,omitempty"`
	// MergeOnPass (version 10, docs/69-70): the automatic merge of a PR that
	// passed the gate and the AI review. Absent (nil) means OFF. The merge_pr
	// operation reads it; set_flag (signed) writes true or false, disable_flag
	// writes false. (The older AutoMerge struct above is a placeholder that
	// validation keeps off; it is not used.)
	MergeOnPass *bool `json:"merge_on_pass,omitempty"`
}

// projectV8 is the exact version 6-8 project shape: Project without
// auto_revise (so that key in a version 6, 7 or 8 file is an unknown key).
type projectV8 struct {
	ID              string      `json:"id"`
	Path            string      `json:"path"`
	Kind            string      `json:"kind"`
	AIContext       bool        `json:"ai_context"`
	Provider        *string     `json:"provider"`
	Remote          *RemoteLink `json:"remote"`
	AutoMerge       AutoMerge   `json:"auto_merge"`
	Origin          string      `json:"origin"`
	RemoteDeletedAt *string     `json:"remote_deleted_at,omitempty"`
	PR              *bool       `json:"pr,omitempty"`
	ReviewOpenAI    *bool       `json:"review_openai,omitempty"`
	ReviewClaude    *bool       `json:"review_claude,omitempty"`
	ReviewCodex     *bool       `json:"review_codex,omitempty"`
}

// projectV9 is the exact version 9 project shape: Project without
// merge_on_pass (so that key in a version 9 file is an unknown key).
type projectV9 struct {
	ID              string      `json:"id"`
	Path            string      `json:"path"`
	Kind            string      `json:"kind"`
	AIContext       bool        `json:"ai_context"`
	Provider        *string     `json:"provider"`
	Remote          *RemoteLink `json:"remote"`
	AutoMerge       AutoMerge   `json:"auto_merge"`
	Origin          string      `json:"origin"`
	RemoteDeletedAt *string     `json:"remote_deleted_at,omitempty"`
	PR              *bool       `json:"pr,omitempty"`
	ReviewOpenAI    *bool       `json:"review_openai,omitempty"`
	ReviewClaude    *bool       `json:"review_claude,omitempty"`
	ReviewCodex     *bool       `json:"review_codex,omitempty"`
	AutoRevise      *bool       `json:"auto_revise,omitempty"`
}

// projectsOfV9 converts version 9 rows to the current shape (merge_on_pass absent = off).
func projectsOfV9(old []projectV9) []Project {
	if old == nil {
		return nil
	}
	out := make([]Project, 0, len(old))
	for _, p := range old {
		out = append(out, Project{ID: p.ID, Path: p.Path, Kind: p.Kind, AIContext: p.AIContext, Provider: p.Provider,
			Remote: p.Remote, AutoMerge: p.AutoMerge, Origin: p.Origin, RemoteDeletedAt: p.RemoteDeletedAt,
			PR: p.PR, ReviewOpenAI: p.ReviewOpenAI, ReviewClaude: p.ReviewClaude, ReviewCodex: p.ReviewCodex, AutoRevise: p.AutoRevise})
	}
	return out
}

// projectsOfV8 converts version 6-8 rows to the current shape (auto_revise absent = off).
func projectsOfV8(old []projectV8) []Project {
	if old == nil {
		return nil
	}
	out := make([]Project, 0, len(old))
	for _, p := range old {
		out = append(out, Project{ID: p.ID, Path: p.Path, Kind: p.Kind, AIContext: p.AIContext, Provider: p.Provider,
			Remote: p.Remote, AutoMerge: p.AutoMerge, Origin: p.Origin, RemoteDeletedAt: p.RemoteDeletedAt,
			PR: p.PR, ReviewOpenAI: p.ReviewOpenAI, ReviewClaude: p.ReviewClaude, ReviewCodex: p.ReviewCodex})
	}
	return out
}

// RemoteLink is the project's remote repository: Path is group/…/name (GitLab)
// or owner/repo (GitHub); ID is the provider's numeric id (null for a link
// without a provider, such as a migrated broker.json entry, or when the
// provider did not confirm it).
//
// KeySHA256 (version 5, W3h) is the signed deploy_key_sha256 of the
// create_project/link_project/attach_remote that registered this remote:
// lowercase hex SHA-256 of the whole public key line the deploy key was made
// from. Only with a provider. Absent on rows registered before W3h. A detach
// (remove_project detach_key, remove_deploy_key) requires the key line orchd
// sends to hash to it. It lives inside the remote, so a remote set to null
// (remote deleted) takes it along.
type RemoteLink struct {
	Path      string  `json:"path"`
	ID        *int64  `json:"id"`
	KeySHA256 *string `json:"key_sha256,omitempty"`
}

// gitlabLinkV2 is the link shape of version 1 and 2 files: gitlab:{project,project_id}.
type gitlabLinkV2 struct {
	Project   string `json:"project"`
	ProjectID *int64 `json:"project_id"`
}

func (g *gitlabLinkV2) toRemote() *RemoteLink {
	if g == nil {
		return nil
	}
	r := &RemoteLink{Path: g.Project}
	if g.ProjectID != nil {
		id := *g.ProjectID
		r.ID = &id
	}
	return r
}

// AutoMerge is per project; W3a keeps it off.
type AutoMerge struct {
	Enabled bool `json:"enabled"`
}

// AutoMergeGlob is the global switch; W3a keeps it off.
type AutoMergeGlob struct {
	Enabled   bool `json:"enabled"`
	MaxPerDay int  `json:"max_per_day"`
}

// LegacySource is what broker.json used to hold (read once, for migration).
type LegacySource struct {
	ContextRepos   []string
	GitLabProjects map[string]string
}

// RegistryOptions are the seams of the state stores. OwnerOK reports whether a
// uid may own the state directory and files (nil: the current effective uid).
type RegistryOptions struct {
	OwnerOK func(uint32) bool
	// failAt, when set, is called at the named write stage ("temp-written",
	// "synced"); a non-nil result aborts the write there. Tests only.
	failAt func(stage string) error
	// beforeCreate runs after OpenRegistry saw no registry file and before it
	// creates one (simulates a file appearing late). Tests only.
	beforeCreate func()
	// Logf receives fixed, value-free log lines (nil: the standard logger).
	Logf func(format string, a ...any)
	// fileOwnerOK, when set, replaces OwnerOK for state files (not the dir). Tests only.
	fileOwnerOK func(uint32) bool
}

func (o RegistryOptions) ownerOK() func(uint32) bool {
	if o.OwnerOK != nil {
		return o.OwnerOK
	}
	euid := uint32(os.Geteuid())
	return func(uid uint32) bool { return uid == euid }
}

func (o RegistryOptions) fileOwner() func(uint32) bool {
	if o.fileOwnerOK != nil {
		return o.fileOwnerOK
	}
	return o.ownerOK()
}

// RegistryStore is the in-memory registry plus its file. Safe for concurrent use.
type RegistryStore struct {
	mu     sync.RWMutex
	path   string
	opts   RegistryOptions
	reg    Registry
	broken bool
}

// OpenRegistry opens (or, when the file is truly absent, creates by migrating
// legacy) the registry in dir. A file that cannot be trusted yields a store
// that refuses everything together with ErrRegistryBroken; the legacy source is
// never consulted in that case. Any other error is a start failure.
func OpenRegistry(dir string, legacy LegacySource, o RegistryOptions) (*RegistryStore, error) {
	st := &RegistryStore{path: filepath.Join(dir, RegistryFileName), opts: o}
	if err := ensureStateDir(dir, o.ownerOK()); err != nil {
		if errors.Is(err, errStateUntrusted) {
			st.broken = true
			return st, ErrRegistryBroken
		}
		return nil, err
	}
	sweepStaleTemps(dir)
	for attempt := 0; attempt < 2; attempt++ {
		data, exists, err := readStateFile(st.path, o.fileOwner())
		if err != nil {
			st.broken = true
			return st, ErrRegistryBroken
		}
		if exists {
			reg, migrated, err := parseRegistry(data)
			if err != nil {
				st.broken = true
				return st, ErrRegistryBroken
			}
			if migrated {
				// v1-v5 -> v6: same content, atomic replace (never
				// exclusive: the old file is the one being replaced). First a
				// byte-exact backup registry.json.v<N>.bak (0600, only if absent,
				// never overwritten, fsynced): an older broker cannot read v6, so
				// a rollback restores it. Any error is a start failure. Per
				// stage: before the rename (temp write, fsync) the old file is
				// untouched; after the rename (only the directory fsync can
				// still fail) the file is already v6 and the next start reads
				// it as a normal v6 file. There is no lock between reading the
				// old file and renaming v6: stop the old broker first.
				if berr := writeBackupOnce(st.path, data, string(topLevelVersion(data))); berr != nil {
					return nil, errors.New("프로젝트 등록부의 백업을 저장할 수 없습니다")
				}
				if _, werr := writeAtomic(st.path, mustMarshalRegistry(reg), o.failAt, false); werr != nil {
					return nil, errors.New("프로젝트 등록부를 저장할 수 없습니다")
				}
			}
			st.reg = reg
			return st, nil
		}
		reg, err := migrateLegacy(legacy)
		if err != nil {
			return nil, err
		}
		if o.beforeCreate != nil {
			o.beforeCreate()
		}
		// Exclusive create: never replaces a file that appeared after the
		// absence check. If one did, judge it by the normal load rules.
		_, err = writeAtomic(st.path, mustMarshalRegistry(reg), o.failAt, true)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return nil, errors.New("프로젝트 등록부를 저장할 수 없습니다")
		}
		st.reg = reg
		return st, nil
	}
	return nil, errors.New("프로젝트 등록부를 저장할 수 없습니다")
}

// Err is ErrRegistryBroken when the registry cannot be trusted, else nil.
func (s *RegistryStore) Err() error {
	if s == nil || s.broken {
		return ErrRegistryBroken
	}
	return nil
}

// Snapshot returns a deep copy; a broken registry yields an empty one.
func (s *RegistryStore) Snapshot() Registry {
	if s.Err() != nil {
		return emptyRegistry()
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return cloneRegistry(s.reg)
}

// Update runs fn on a copy under the write lock, validates the result, writes
// it atomically and only then makes it the live state. If fn, validation or the
// write fails, the live state is unchanged (rolled back) and the file keeps its
// previous content.
func (s *RegistryStore) Update(fn func(*Registry) error) error {
	if err := s.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	next := cloneRegistry(s.reg)
	if err := fn(&next); err != nil {
		return err
	}
	if err := validateRegistry(&next); err != nil {
		return err
	}
	data := mustMarshalRegistry(next)
	if len(data) > maxStateFile {
		return errRegTooBig
	}
	prev := s.reg
	s.reg = next
	// A panic inside the write (only test hooks can cause one) must not leave
	// the memory ahead of the file: roll back, then let the panic go on.
	defer func() {
		if p := recover(); p != nil {
			s.reg = prev
			panic(p)
		}
	}()
	renamed, err := writeAtomic(s.path, data, s.opts.failAt, false)
	if err != nil {
		// If the rename already happened (only the directory fsync failed) the
		// new content is on disk: keep memory equal to disk and still report
		// the failure. Otherwise the file is untouched: roll back.
		if !renamed {
			s.reg = prev
		}
		return errors.New("프로젝트 등록부를 저장할 수 없습니다")
	}
	return nil
}

// AIContextPaths lists the paths of projects with ai_context true.
func (s *RegistryStore) AIContextPaths() []string {
	out := []string{}
	if s.Err() != nil {
		return out
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, p := range s.reg.Projects {
		if p.AIContext {
			out = append(out, p.Path)
		}
	}
	return out
}

// GitLabProject returns the GitLab project path registered for a repo path.
func (s *RegistryStore) GitLabProject(path string) (string, bool) {
	if s.Err() != nil {
		return "", false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, p := range s.reg.Projects {
		// A provider-linked project (W3c) never takes the W2b create_mr path
		// (it would use broker.json's legacy gitlab section): W3d moves it.
		if p.Path == path && p.Remote != nil && p.Provider == nil {
			return p.Remote.Path, true
		}
	}
	return "", false
}

// GitLabPaths lists the repo paths that have a GitLab project, sorted.
func (s *RegistryStore) GitLabPaths() []string {
	out := []string{}
	if s.Err() != nil {
		return out
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, p := range s.reg.Projects {
		if p.Remote != nil && p.Provider == nil { // same rule as GitLabProject
			out = append(out, p.Path)
		}
	}
	sort.Strings(out)
	return out
}

// RegistryStatus inspects the registry in dir without writing or creating
// anything (for orch-broker -check): exists reports a present file, err is
// ErrRegistryBroken when it cannot be trusted. Absent dir or file is not an error.
func RegistryStatus(dir string, o RegistryOptions) (exists bool, err error) {
	if _, serr := os.Lstat(dir); serr != nil {
		if errors.Is(serr, os.ErrNotExist) {
			return false, nil
		}
		return false, ErrRegistryBroken
	}
	if err := checkStateDir(dir, o.ownerOK()); err != nil {
		return false, ErrRegistryBroken
	}
	data, exists, rerr := readStateFile(filepath.Join(dir, RegistryFileName), o.fileOwner())
	if rerr != nil {
		return false, ErrRegistryBroken
	}
	if exists {
		if _, _, perr := parseRegistry(data); perr != nil {
			return true, ErrRegistryBroken
		}
	}
	return exists, nil
}

// MigrationDryRun builds the registry the legacy entries of cfg would become,
// in memory only (for orch-broker -check). ErrMigrationConflict when they
// cannot be turned into a valid registry.
func MigrationDryRun(cfg Config) error {
	_, err := migrateLegacy(LegacySource{ContextRepos: cfg.ContextRepos, GitLabProjects: cfg.GitLab.Projects})
	return err
}

func emptyRegistry() Registry {
	return Registry{Version: registryVersion, Providers: []Provider{}, Projects: []Project{},
		AutoMergeGlobal: AutoMergeGlob{Enabled: false, MaxPerDay: 5}, Orphans: []Orphan{}}
}

func cloneRegistry(r Registry) Registry {
	c := r
	c.Providers = append([]Provider{}, r.Providers...)
	if r.Groups != nil {
		c.Groups = append([]CreatedGroup{}, r.Groups...)
	}
	c.Orphans = make([]Orphan, len(r.Orphans))
	for i, o := range r.Orphans {
		if o.ProjectID != nil {
			id := *o.ProjectID
			o.ProjectID = &id
		}
		c.Orphans[i] = o
	}
	c.Projects = make([]Project, len(r.Projects))
	for i, p := range r.Projects {
		if p.Remote != nil {
			g := *p.Remote
			if g.ID != nil {
				id := *g.ID
				g.ID = &id
			}
			if g.KeySHA256 != nil {
				h := *g.KeySHA256
				g.KeySHA256 = &h
			}
			p.Remote = &g
		}
		if p.Provider != nil {
			v := *p.Provider
			p.Provider = &v
		}
		if p.RemoteDeletedAt != nil {
			v := *p.RemoteDeletedAt
			p.RemoteDeletedAt = &v
		}
		for _, sw := range []**bool{&p.PR, &p.ReviewOpenAI, &p.ReviewClaude, &p.ReviewCodex, &p.AutoRevise, &p.MergeOnPass} {
			if *sw != nil {
				v := **sw
				*sw = &v
			}
		}
		c.Projects[i] = p
	}
	return c
}

func mustMarshalRegistry(r Registry) []byte {
	if r.Providers == nil {
		r.Providers = []Provider{}
	}
	if r.Projects == nil {
		r.Projects = []Project{}
	}
	if r.Orphans == nil {
		r.Orphans = []Orphan{}
	}
	b, err := json.Marshal(r)
	if err != nil { // plain structs: cannot happen
		panic("registry marshal")
	}
	return append(b, '\n')
}

// remoteLinkV4 is the remote of version 3 and 4 files: no key_sha256.
type remoteLinkV4 struct {
	Path string `json:"path"`
	ID   *int64 `json:"id"`
}

func (g *remoteLinkV4) toRemote() *RemoteLink {
	if g == nil {
		return nil
	}
	r := &RemoteLink{Path: g.Path}
	if g.ID != nil {
		id := *g.ID
		r.ID = &id
	}
	return r
}

// registryV9 is the exact version 9 file shape (docs/66): the current shape
// without the projects' merge_on_pass.
type registryV9 struct {
	Version         int            `json:"version"`
	Providers       []Provider     `json:"providers"`
	Projects        []projectV9    `json:"projects"`
	AutoMergeGlobal AutoMergeGlob  `json:"auto_merge_global"`
	Orphans         []Orphan       `json:"orphans"`
	Groups          []CreatedGroup `json:"groups,omitempty"`
}

// registryV8 is the exact version 8 file shape (docs/59): the current shape
// without the projects' auto_revise.
type registryV8 struct {
	Version         int            `json:"version"`
	Providers       []Provider     `json:"providers"`
	Projects        []projectV8    `json:"projects"`
	AutoMergeGlobal AutoMergeGlob  `json:"auto_merge_global"`
	Orphans         []Orphan       `json:"orphans"`
	Groups          []CreatedGroup `json:"groups,omitempty"`
}

// registryV7 is the exact version 7 file shape (docs/52): the version 8 shape
// without the providers' web_url.
type registryV7 struct {
	Version         int            `json:"version"`
	Providers       []providerV7   `json:"providers"`
	Projects        []projectV8    `json:"projects"`
	AutoMergeGlobal AutoMergeGlob  `json:"auto_merge_global"`
	Orphans         []Orphan       `json:"orphans"`
	Groups          []CreatedGroup `json:"groups,omitempty"`
}

// registryV6 is the exact version 6 file shape (docs/42): the version 7 shape
// without the group records.
type registryV6 struct {
	Version         int           `json:"version"`
	Providers       []providerV7  `json:"providers"`
	Projects        []projectV8   `json:"projects"`
	AutoMergeGlobal AutoMergeGlob `json:"auto_merge_global"`
	Orphans         []Orphan      `json:"orphans"`
}

// registryV5 is the exact version 5 file shape (W3h): the current shape
// without the project switches.
type registryV5 struct {
	Version         int           `json:"version"`
	Providers       []providerV7  `json:"providers"`
	Projects        []projectV5   `json:"projects"`
	AutoMergeGlobal AutoMergeGlob `json:"auto_merge_global"`
	Orphans         []Orphan      `json:"orphans"`
}

type projectV5 struct {
	ID              string      `json:"id"`
	Path            string      `json:"path"`
	Kind            string      `json:"kind"`
	AIContext       bool        `json:"ai_context"`
	Provider        *string     `json:"provider"`
	Remote          *RemoteLink `json:"remote"`
	AutoMerge       AutoMerge   `json:"auto_merge"`
	Origin          string      `json:"origin"`
	RemoteDeletedAt *string     `json:"remote_deleted_at,omitempty"`
}

// registryV4 is the exact version 4 file shape (W3f/W3g): the version 5 shape
// without the remote's key_sha256.
type registryV4 struct {
	Version         int           `json:"version"`
	Providers       []providerV7  `json:"providers"`
	Projects        []projectV4   `json:"projects"`
	AutoMergeGlobal AutoMergeGlob `json:"auto_merge_global"`
	Orphans         []Orphan      `json:"orphans"`
}

type projectV4 struct {
	ID              string        `json:"id"`
	Path            string        `json:"path"`
	Kind            string        `json:"kind"`
	AIContext       bool          `json:"ai_context"`
	Provider        *string       `json:"provider"`
	Remote          *remoteLinkV4 `json:"remote"`
	AutoMerge       AutoMerge     `json:"auto_merge"`
	Origin          string        `json:"origin"`
	RemoteDeletedAt *string       `json:"remote_deleted_at,omitempty"`
}

// registryV3 is the exact version 3 file shape (W3e): the version 4 shape
// without the project origin and remote_deleted_at.
type registryV3 struct {
	Version         int           `json:"version"`
	Providers       []providerV7  `json:"providers"`
	Projects        []projectV3   `json:"projects"`
	AutoMergeGlobal AutoMergeGlob `json:"auto_merge_global"`
	Orphans         []Orphan      `json:"orphans"`
}

type projectV3 struct {
	ID        string        `json:"id"`
	Path      string        `json:"path"`
	Kind      string        `json:"kind"`
	AIContext bool          `json:"ai_context"`
	Provider  *string       `json:"provider"`
	Remote    *remoteLinkV4 `json:"remote"`
	AutoMerge AutoMerge     `json:"auto_merge"`
}

// registryV1 is the exact version 1 file shape (W3a/W3b): no orphans, empty
// providers, no provider links, no GitLab ids.
type registryV1 struct {
	Version         int           `json:"version"`
	Providers       []struct{}    `json:"providers"`
	Projects        []projectV1   `json:"projects"`
	AutoMergeGlobal AutoMergeGlob `json:"auto_merge_global"`
}

type projectV1 struct {
	ID        string        `json:"id"`
	Path      string        `json:"path"`
	Kind      string        `json:"kind"`
	AIContext bool          `json:"ai_context"`
	Provider  *struct{}     `json:"provider"`
	GitLab    *gitlabLinkV2 `json:"gitlab"`
	AutoMerge AutoMerge     `json:"auto_merge"`
}

// registryV2 is the exact version 2 file shape (W3c): gitlab links, provider
// kind gitlab only.
type registryV2 struct {
	Version         int           `json:"version"`
	Providers       []providerV7  `json:"providers"`
	Projects        []projectV2   `json:"projects"`
	AutoMergeGlobal AutoMergeGlob `json:"auto_merge_global"`
	Orphans         []Orphan      `json:"orphans"`
}

type projectV2 struct {
	ID        string        `json:"id"`
	Path      string        `json:"path"`
	Kind      string        `json:"kind"`
	AIContext bool          `json:"ai_context"`
	Provider  *string       `json:"provider"`
	GitLab    *gitlabLinkV2 `json:"gitlab"`
	AutoMerge AutoMerge     `json:"auto_merge"`
}

// topLevelVersion is the raw version token of a file parseRegistry accepted
// ("1" to "7" when it is being migrated).
func topLevelVersion(data []byte) string {
	head, _ := topLevelKeys(data)
	return string(head["version"])
}

// writeBackupOnce saves data as <path>.v<version>.bak: 0600, created through a
// temp file in the same directory and linked into place so an existing backup
// is never replaced, fsynced (file and directory). An existing backup is not an
// error.
func writeBackupOnce(path string, data []byte, version string) error {
	if version != "1" && version != "2" && version != "3" && version != "4" && version != "5" && version != "6" && version != "7" && version != "8" && version != "9" {
		return errors.New("unexpected version")
	}
	bak := path + ".v" + version + ".bak"
	if _, err := os.Lstat(bak); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".state-bak-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer func() { tmp.Close(); os.Remove(name) }()
	if err := tmp.Chmod(0o600); err != nil {
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := os.Link(name, bak); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// topLevelKeys returns the raw top-level values of a JSON object (the
// version dispatch reads "version" from it). It refuses anything that the
// strict struct decoder could read differently from that dispatch: a repeated key, or two keys that differ only in case (Go's
// decoder matches struct fields case-insensitively), and trailing data.
func topLevelKeys(data []byte) (map[string]json.RawMessage, bool) {
	dec := json.NewDecoder(bytes.NewReader(data))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, false
	}
	out := map[string]json.RawMessage{}
	seen := map[string]bool{}
	for dec.More() {
		kt, err := dec.Token()
		key, isStr := kt.(string)
		if err != nil || !isStr {
			return nil, false
		}
		folded := strings.ToLower(key)
		if seen[folded] {
			return nil, false
		}
		seen[folded] = true
		var raw json.RawMessage
		if dec.Decode(&raw) != nil {
			return nil, false
		}
		out[key] = raw
	}
	if t, err := dec.Token(); err != nil || t != json.Delim('}') {
		return nil, false
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, false
	}
	return out, true
}

// parseRegistry decodes and validates a registry file. Only versions 1 to 8
// are known; all are decoded strictly, each in its own shape (unknown keys,
// trailing data and wrong types are refused; a key_sha256 in a version 3 or 4
// file, a switch in a version 1-5 file, groups in a version 1-6 file and a
// provider web_url in a version 1-7 file are unknown keys). migrated reports
// that data was a valid version 1 to 7 file that was converted to the
// version 8 shape in memory (content and meaning unchanged; each project of a
// version 1-3 file gets the origin legacy when its kind is legacy and unknown
// otherwise; version 4 rows are kept as they are, without a key hash; no row
// gets a switch field, so every switch reads as on): the caller rewrites it.
func parseRegistry(data []byte) (r Registry, migrated bool, err error) {
	head, ok := topLevelKeys(data)
	if !ok {
		return Registry{}, false, ErrRegistryBroken
	}
	strict := func(v any) bool {
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.DisallowUnknownFields()
		if dec.Decode(v) != nil {
			return false
		}
		_, terr := dec.Token()
		return terr == io.EOF
	}
	needOrigin := false // versions 1-3 have no project origin
	switch string(head["version"]) {
	case "8":
		var v8 registryV8
		if !strict(&v8) || v8.Version != registryVersionV8 || !switchKeysStrict(head["projects"]) || !groupsStrict(head["groups"]) ||
			!webURLKeysStrict(head["providers"]) {
			return Registry{}, false, ErrRegistryBroken
		}
		r = Registry{Version: registryVersion, Providers: v8.Providers, Projects: projectsOfV8(v8.Projects), AutoMergeGlobal: v8.AutoMergeGlobal,
			Orphans: v8.Orphans, Groups: v8.Groups}
		migrated = true
		if r.Providers == nil {
			r.Providers = []Provider{}
		}
		if r.Projects == nil {
			r.Projects = []Project{}
		}
		if r.Orphans == nil {
			r.Orphans = []Orphan{}
		}
	case "9":
		var v9 registryV9
		if !strict(&v9) || v9.Version != registryVersionV9 || !switchKeysStrict(head["projects"]) || !groupsStrict(head["groups"]) ||
			!webURLKeysStrict(head["providers"]) {
			return Registry{}, false, ErrRegistryBroken
		}
		r = Registry{Version: registryVersion, Providers: v9.Providers, Projects: projectsOfV9(v9.Projects), AutoMergeGlobal: v9.AutoMergeGlobal,
			Orphans: v9.Orphans, Groups: v9.Groups}
		migrated = true
		if r.Providers == nil {
			r.Providers = []Provider{}
		}
		if r.Projects == nil {
			r.Projects = []Project{}
		}
		if r.Orphans == nil {
			r.Orphans = []Orphan{}
		}
	case "10":
		if !strict(&r) || r.Version != registryVersion || !switchKeysStrict(head["projects"]) || !groupsStrict(head["groups"]) ||
			!webURLKeysStrict(head["providers"]) {
			return Registry{}, false, ErrRegistryBroken
		}
		if r.Providers == nil {
			r.Providers = []Provider{}
		}
		if r.Projects == nil {
			r.Projects = []Project{}
		}
		if r.Orphans == nil {
			r.Orphans = []Orphan{}
		}
	case "7":
		var v7 registryV7
		if !strict(&v7) || v7.Version != registryVersionV7 || !switchKeysStrict(head["projects"]) || !groupsStrict(head["groups"]) {
			return Registry{}, false, ErrRegistryBroken
		}
		r = Registry{Version: registryVersion, Providers: providersOf(v7.Providers), Projects: projectsOfV8(v7.Projects), AutoMergeGlobal: v7.AutoMergeGlobal,
			Orphans: v7.Orphans, Groups: v7.Groups}
		migrated = true
		if r.Providers == nil {
			r.Providers = []Provider{}
		}
		if r.Projects == nil {
			r.Projects = []Project{}
		}
		if r.Orphans == nil {
			r.Orphans = []Orphan{}
		}
	case "6":
		var v6 registryV6
		if !strict(&v6) || v6.Version != registryVersionV6 || !switchKeysStrict(head["projects"]) {
			return Registry{}, false, ErrRegistryBroken
		}
		r = Registry{Version: registryVersion, Providers: providersOf(v6.Providers), Projects: projectsOfV8(v6.Projects), AutoMergeGlobal: v6.AutoMergeGlobal, Orphans: v6.Orphans}
		migrated = true
		if r.Providers == nil {
			r.Providers = []Provider{}
		}
		if r.Projects == nil {
			r.Projects = []Project{}
		}
		if r.Orphans == nil {
			r.Orphans = []Orphan{}
		}
	case "5":
		var v5 registryV5
		if !strict(&v5) || v5.Version != registryVersionV5 {
			return Registry{}, false, ErrRegistryBroken
		}
		r = Registry{Version: registryVersion, Providers: providersOf(v5.Providers), AutoMergeGlobal: v5.AutoMergeGlobal, Orphans: v5.Orphans}
		r.Projects = []Project{}
		for _, p := range v5.Projects {
			r.Projects = append(r.Projects, Project{ID: p.ID, Path: p.Path, Kind: p.Kind, AIContext: p.AIContext, Provider: p.Provider,
				Remote: p.Remote, AutoMerge: p.AutoMerge, Origin: p.Origin, RemoteDeletedAt: p.RemoteDeletedAt})
		}
		migrated = true
		if r.Providers == nil {
			r.Providers = []Provider{}
		}
		if r.Orphans == nil {
			r.Orphans = []Orphan{}
		}
	case "4":
		var v4 registryV4
		if !strict(&v4) || v4.Version != registryVersionV4 {
			return Registry{}, false, ErrRegistryBroken
		}
		r = Registry{Version: registryVersion, Providers: providersOf(v4.Providers), AutoMergeGlobal: v4.AutoMergeGlobal, Orphans: v4.Orphans}
		r.Projects = []Project{}
		for _, p := range v4.Projects {
			r.Projects = append(r.Projects, Project{ID: p.ID, Path: p.Path, Kind: p.Kind, AIContext: p.AIContext, Provider: p.Provider,
				Remote: p.Remote.toRemote(), AutoMerge: p.AutoMerge, Origin: p.Origin, RemoteDeletedAt: p.RemoteDeletedAt})
		}
		migrated = true
		if r.Providers == nil {
			r.Providers = []Provider{}
		}
		if r.Projects == nil {
			r.Projects = []Project{}
		}
		if r.Orphans == nil {
			r.Orphans = []Orphan{}
		}
	case "3":
		var v3 registryV3
		if !strict(&v3) || v3.Version != registryVersionV3 {
			return Registry{}, false, ErrRegistryBroken
		}
		r = Registry{Version: registryVersion, Providers: providersOf(v3.Providers), AutoMergeGlobal: v3.AutoMergeGlobal, Orphans: v3.Orphans}
		r.Projects = []Project{}
		for _, p := range v3.Projects {
			r.Projects = append(r.Projects, Project{ID: p.ID, Path: p.Path, Kind: p.Kind, AIContext: p.AIContext, Provider: p.Provider,
				Remote: p.Remote.toRemote(), AutoMerge: p.AutoMerge})
		}
		if r.Providers == nil {
			r.Providers = []Provider{}
		}
		if r.Orphans == nil {
			r.Orphans = []Orphan{}
		}
		migrated, needOrigin = true, true
	case "2":
		var v2 registryV2
		if !strict(&v2) || v2.Version != registryVersionV2 {
			return Registry{}, false, ErrRegistryBroken
		}
		r = Registry{Version: registryVersion, Providers: providersOf(v2.Providers), AutoMergeGlobal: v2.AutoMergeGlobal, Orphans: v2.Orphans}
		for _, p := range v2.Providers {
			if p.Kind != "gitlab" { // the only kind a version 2 file can hold
				return Registry{}, false, ErrRegistryBroken
			}
		}
		r.Projects = []Project{}
		for _, p := range v2.Projects {
			r.Projects = append(r.Projects, Project{ID: p.ID, Path: p.Path, Kind: p.Kind, AIContext: p.AIContext, Provider: p.Provider,
				Remote: p.GitLab.toRemote(), AutoMerge: p.AutoMerge})
		}
		if r.Providers == nil {
			r.Providers = []Provider{}
		}
		if r.Orphans == nil {
			r.Orphans = []Orphan{}
		}
		migrated, needOrigin = true, true
	case "1":
		var v1 registryV1
		if !strict(&v1) || v1.Version != registryVersionV1 || len(v1.Providers) != 0 {
			return Registry{}, false, ErrRegistryBroken
		}
		r = emptyRegistry()
		r.AutoMergeGlobal = v1.AutoMergeGlobal
		for _, p := range v1.Projects {
			if p.Provider != nil || (p.GitLab != nil && p.GitLab.ProjectID != nil) {
				return Registry{}, false, ErrRegistryBroken
			}
			r.Projects = append(r.Projects, Project{ID: p.ID, Path: p.Path, Kind: p.Kind, AIContext: p.AIContext, Remote: p.GitLab.toRemote(), AutoMerge: p.AutoMerge})
		}
		migrated, needOrigin = true, true
	default:
		return Registry{}, false, ErrRegistryBroken
	}
	// projects of v1-v3 files have no origin: legacy kind -> legacy, else unknown
	if needOrigin {
		for i := range r.Projects {
			r.Projects[i].Origin = originForKind(r.Projects[i].Kind)
		}
	}
	// orphan records of older files have no origin: they are "created" ones
	for i := range r.Orphans {
		if r.Orphans[i].Origin == "" {
			r.Orphans[i].Origin = OriginCreated
		}
	}
	if err := validateRegistry(&r); err != nil {
		return Registry{}, false, ErrRegistryBroken
	}
	return r, migrated, nil
}

// Validation errors are fixed sentences without values.
var (
	errRegVersion  = errors.New("등록부 버전이 올바르지 않습니다")
	errRegProject  = errors.New("등록부의 프로젝트 항목이 올바르지 않습니다")
	errRegDupID    = errors.New("등록부에 같은 프로젝트 id가 중복되어 있습니다")
	errRegDupPath  = errors.New("등록부에 같은 경로가 중복되어 있습니다")
	errRegAutoOff  = errors.New("자동 병합은 이 버전에서 켤 수 없습니다")
	errRegTooBig   = errors.New("등록부가 너무 커서 저장할 수 없습니다")
	errRegProvider = errors.New("제공자(provider) 항목이 올바르지 않습니다")
	errRegOrphan   = errors.New("등록부의 고아 기록이 올바르지 않습니다")
	errRegGroup    = errors.New("등록부의 그룹 기록이 올바르지 않습니다")
)

func validateRegistry(r *Registry) error {
	if r.Version != registryVersion {
		return errRegVersion
	}
	if len(r.Providers) > maxProviders || len(r.Orphans) > maxOrphans {
		return errRegProvider
	}
	providers := map[string]bool{}
	for _, p := range r.Providers {
		if !registrymsg.ValidProviderID(p.ID) || !registrymsg.ValidProviderKind(p.Kind) || !registrymsg.ValidBaseURL(p.BaseURL) ||
			!registrymsg.ValidSSHURL(p.SSHURL) || !registrymsg.ValidTokenRef(p.TokenRef) || providers[p.ID] || !validProviderWebURL(p) {
			return errRegProvider
		}
		providers[p.ID] = true
	}
	for _, o := range r.Orphans {
		if !validOrphan(o) {
			return errRegOrphan
		}
	}
	if err := validateGroups(r); err != nil {
		return err
	}
	if r.AutoMergeGlobal.Enabled {
		return errRegAutoOff
	}
	if r.AutoMergeGlobal.MaxPerDay < 1 || r.AutoMergeGlobal.MaxPerDay > 1000 {
		return errRegProject
	}
	if len(r.Projects) > maxProjects {
		return errRegProject
	}
	ids := map[string]bool{}
	paths := map[string]bool{}
	for _, p := range r.Projects {
		if len(p.Path) > maxPathBytes || !projectIDRE.MatchString(p.ID) || !projectKindRE.MatchString(p.Kind) || !cleanAbs(p.Path) {
			return errRegProject
		}
		if !validProjectOrigin(p.Origin) || (p.Origin == OriginLegacy) != (p.Kind == legacyKind) {
			return errRegProject
		}
		if p.Origin == OriginCreated && p.Provider == nil {
			return errRegProject // a project this tool created always has its provider
		}
		if p.RemoteDeletedAt != nil {
			// only the tool's own remote delete writes it: origin created, no remote left
			t, terr := time.Parse(orphanTimeLayout, *p.RemoteDeletedAt)
			if terr != nil || t.Format(orphanTimeLayout) != *p.RemoteDeletedAt || p.Remote != nil || p.Origin != OriginCreated {
				return errRegProject
			}
		}
		if p.Provider != nil && !providers[*p.Provider] {
			return errRegProvider // unknown provider id (this also keeps a referenced provider from being removed)
		}
		if p.AutoMerge.Enabled {
			return errRegAutoOff
		}
		if p.Remote != nil {
			g := p.Remote
			if len(g.Path) > registrymsg.MaxRemotePathLen || !projectRE.MatchString(g.Path) || strings.Contains("/"+g.Path+"/", "/../") ||
				strings.Contains("/"+g.Path+"/", "/./") {
				return errRegProject
			}
			// A provider-linked remote is a path the signed link/attach and the
			// create flows can produce; only the legacy (provider-less) link
			// keeps the looser broker.json rule.
			if p.Provider != nil && !registrymsg.ValidRemotePath(g.Path) {
				return errRegProject
			}
			// A repository id belongs to a provider. A link without a provider is
			// only the legacy form (migrated from broker.json or a v1 file).
			if g.ID != nil && (p.Provider == nil || *g.ID <= 0) {
				return errRegProject
			}
			// The signed key hash of the registration (v5) belongs to a
			// provider link: lowercase hex, 64 characters.
			if g.KeySHA256 != nil && (p.Provider == nil || !keySHA256RE.MatchString(*g.KeySHA256)) {
				return errRegProject
			}
		}
		if ids[p.ID] {
			return errRegDupID
		}
		if paths[p.Path] {
			return errRegDupPath
		}
		ids[p.ID] = true
		paths[p.Path] = true
	}
	return nil
}

// validOrphan: values only, every field in a fixed shape. The provider id need
// not be configured any more (the record outlives set_provider/delete_provider).
func validOrphan(o Orphan) bool {
	if !registrymsg.ValidProviderID(o.Provider) || !orphanStepRE.MatchString(o.Step) || (o.Origin != OriginCreated && o.Origin != OriginLinked) {
		return false
	}
	// A GitLab project (group path + lowercase name, up to five segments) or a
	// GitHub/GitLab remote path as link_project and the GitHub create flow
	// write it (owner/repo, case kept). clear_orphan.project uses the same rule.
	if !registrymsg.ValidOrphanProject(o.Project) {
		return false
	}
	if o.ProjectID != nil && *o.ProjectID <= 0 {
		return false
	}
	t, err := time.Parse(orphanTimeLayout, o.At)
	return err == nil && t.Format(orphanTimeLayout) == o.At
}

// validateGroups applies the docs/52 G-D1 rules to the group records: at most
// maxGroups; each names a REGISTERED provider of kind gitlab (a provider a
// record names is in use: providerReferenced), a valid group path, an id
// above zero and a whole-second UTC time; (provider, id) and (provider, path)
// appear once each.
func validateGroups(r *Registry) error {
	if len(r.Groups) > maxGroups {
		return errRegGroup
	}
	kinds := map[string]string{}
	for _, p := range r.Providers {
		kinds[p.ID] = p.Kind
	}
	ids, paths := map[string]bool{}, map[string]bool{}
	for _, g := range r.Groups {
		if kinds[g.Provider] != "gitlab" || !registrymsg.ValidGroupPath(g.Path) || g.ID <= 0 {
			return errRegGroup
		}
		t, err := time.Parse(orphanTimeLayout, g.CreatedAt)
		if err != nil || t.Format(orphanTimeLayout) != g.CreatedAt {
			return errRegGroup
		}
		idKey, pathKey := g.Provider+"#"+strconv.FormatInt(g.ID, 10), g.Provider+"#"+g.Path
		if ids[idKey] || paths[pathKey] {
			return errRegGroup
		}
		ids[idKey], paths[pathKey] = true, true
	}
	return nil
}

// validProviderWebURL: a provider's web_url (docs/59) is "" or, for a GitLab
// provider only, a web root.
func validProviderWebURL(p Provider) bool {
	return p.WebURL == "" || (p.Kind == "gitlab" && registrymsg.ValidProviderWebURL(p.WebURL))
}

// webURLKeysStrict checks the raw "providers" array of a version 8 file: the
// web_url key must be spelled exactly (the struct decoder would also match
// "WEB_URL"), appear at most once in its row (the decoder keeps the last one)
// and not be null.
func webURLKeysStrict(raw json.RawMessage) bool {
	var rows []json.RawMessage
	if json.Unmarshal(raw, &rows) != nil {
		return false
	}
	for _, row := range rows {
		dec := json.NewDecoder(bytes.NewReader(row))
		if t, err := dec.Token(); err != nil || t != json.Delim('{') {
			return false
		}
		seen := false
		for dec.More() {
			kt, err := dec.Token()
			k, isStr := kt.(string)
			if err != nil || !isStr {
				return false
			}
			var v json.RawMessage
			if dec.Decode(&v) != nil {
				return false
			}
			if !strings.EqualFold(k, "web_url") {
				continue
			}
			if k != "web_url" || seen || bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
				return false
			}
			seen = true
		}
	}
	return true
}

// groupsStrict: the top-level "groups" of a version 7 file, when present, is
// an array of objects (a null entry would decode to a zero record and is
// refused here before validation sees it). Absent is fine.
func groupsStrict(raw json.RawMessage) bool {
	if raw == nil {
		return true
	}
	var list []json.RawMessage
	if json.Unmarshal(raw, &list) != nil {
		return false
	}
	for _, e := range list {
		if len(e) == 0 || e[0] != '{' {
			return false
		}
	}
	return true
}

func cleanAbs(p string) bool {
	return p != "/" && filepath.IsAbs(p) && filepath.Clean(p) == p && !strings.ContainsAny(p, "\x00\n\r")
}

// migrateLegacy builds the first registry from the old broker.json entries.
// Every context_repos entry becomes ai_context:true, every gitlab.projects
// entry its GitLab link (a mapped repo missing from context_repos is added with
// ai_context:false). An id clash refuses the migration.
func migrateLegacy(l LegacySource) (Registry, error) {
	reg := emptyRegistry()
	index := map[string]int{}
	add := func(path string) (int, error) {
		if i, ok := index[path]; ok {
			return i, nil
		}
		if !cleanAbs(path) {
			return 0, ErrMigrationConflict
		}
		reg.Projects = append(reg.Projects, Project{ID: legacyID(path), Path: path, Kind: legacyKind, Origin: OriginLegacy})
		index[path] = len(reg.Projects) - 1
		return index[path], nil
	}
	for _, p := range l.ContextRepos {
		i, err := add(p)
		if err != nil {
			return Registry{}, err
		}
		reg.Projects[i].AIContext = true
	}
	mapped := make([]string, 0, len(l.GitLabProjects))
	for p := range l.GitLabProjects {
		mapped = append(mapped, p)
	}
	sort.Strings(mapped)
	for _, p := range mapped {
		i, err := add(p)
		if err != nil {
			return Registry{}, err
		}
		reg.Projects[i].Remote = &RemoteLink{Path: l.GitLabProjects[p]}
	}
	if err := validateRegistry(&reg); err != nil {
		return Registry{}, ErrMigrationConflict
	}
	return reg, nil
}

// legacyID derives a project id from the last path element.
func legacyID(path string) string {
	var sb strings.Builder
	for _, r := range strings.ToLower(filepath.Base(path)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			sb.WriteRune(r)
		} else {
			sb.WriteByte('-')
		}
	}
	s := strings.Trim(sb.String(), "-")
	if s == "" || s[0] < 'a' || s[0] > 'z' {
		s = strings.Trim("p-"+s, "-")
	}
	if len(s) > 40 {
		s = strings.Trim(s[:40], "-")
	}
	return s
}

// --- state directory and file trust, atomic write (shared by usedreq.go) ---

var errStateUntrusted = errors.New("상태 폴더 또는 파일을 신뢰할 수 없습니다")

// ensureStateDir creates the directory 0700 when it is missing and requires it
// to be a real directory owned by the broker account with no group/other access.
func ensureStateDir(dir string, ownerOK func(uint32) bool) error {
	if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return errors.New("상태 폴더를 준비할 수 없습니다")
		}
	}
	return checkStateDir(dir, ownerOK)
}

func checkStateDir(dir string, ownerOK func(uint32) bool) error {
	fi, err := os.Lstat(dir)
	if err != nil || !fi.IsDir() {
		return errStateUntrusted
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || !ownerOK(st.Uid) || fi.Mode().Perm()&0o077 != 0 {
		return errStateUntrusted
	}
	return nil
}

// readStateFile reads a state file. exists is false only when the file is
// truly missing; every other problem (not regular, symlink, wrong owner or
// mode, too large, unreadable, changed while reading) is an error.
func readStateFile(path string, ownerOK func(uint32) bool) (data []byte, exists bool, err error) {
	fi, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, true, errStateUntrusted
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !fi.Mode().IsRegular() || !ok || !ownerOK(st.Uid) || fi.Mode().Perm() != 0o600 || fi.Size() > maxStateFile {
		return nil, true, errStateUntrusted
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, true, errStateUntrusted
	}
	defer f.Close()
	fi2, err := f.Stat()
	if err != nil || !os.SameFile(fi, fi2) {
		return nil, true, errStateUntrusted
	}
	data, err = io.ReadAll(io.LimitReader(f, maxStateFile+1))
	if err != nil || len(data) > maxStateFile {
		return nil, true, errStateUntrusted
	}
	return data, true, nil
}

// sweepStaleTemps removes leftover temp files of interrupted writes: plain
// files named .state-* older than a minute (younger ones may belong to a
// concurrent writer). Symlinks and directories are never touched. Errors are
// ignored.
func sweepStaleTemps(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), ".state-") || !e.Type().IsRegular() {
			continue
		}
		if fi, err := e.Info(); err == nil && time.Since(fi.ModTime()) > time.Minute {
			os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

// writeAtomic is the only file-writing routine of the state stores: temp file
// in the same directory (0600), write, fsync, then either rename over the
// target or, with exclusive, os.Link (fails with os.ErrExist instead of
// replacing an existing target), then fsync of the directory. renamed reports
// that the target now holds the new content; on err with renamed false the old
// file is untouched and the temp file is removed. err with renamed true means
// only the directory fsync failed (content is on disk, durability unconfirmed).
func writeAtomic(path string, data []byte, failAt func(string) error, exclusive bool) (renamed bool, err error) {
	return writeAtomicMode(path, data, 0o600, failAt, exclusive)
}

// writeAtomicMode is writeAtomic with the final file mode chosen by the caller
// (secret files are 0400). The temp file gets that mode before any data is
// written; the open descriptor keeps write access.
func writeAtomicMode(path string, data []byte, mode os.FileMode, failAt func(string) error, exclusive bool) (renamed bool, err error) {
	stage := func(name string) error {
		if failAt != nil {
			return failAt(name)
		}
		return nil
	}
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".state-*")
	if err != nil {
		return false, err
	}
	name := tmp.Name()
	defer func() {
		tmp.Close()
		os.Remove(name) // after a successful rename the name is gone: harmless
	}()
	if err := tmp.Chmod(mode); err != nil {
		return false, err
	}
	if _, err := tmp.Write(data); err != nil {
		return false, err
	}
	if err := stage("temp-written"); err != nil {
		return false, err
	}
	if err := tmp.Sync(); err != nil {
		return false, err
	}
	if err := stage("synced"); err != nil {
		return false, err
	}
	if err := tmp.Close(); err != nil {
		return false, err
	}
	if exclusive {
		if err := os.Link(name, path); err != nil {
			return false, err
		}
	} else if err := os.Rename(name, path); err != nil {
		return false, err
	}
	d, err := os.Open(dir)
	if err != nil {
		return true, errors.New("상태 폴더를 열 수 없습니다")
	}
	defer d.Close()
	if err := d.Sync(); err != nil {
		return true, errors.New("상태 폴더를 동기화할 수 없습니다")
	}
	if err := stage("dir-synced"); err != nil {
		return true, err
	}
	return true, nil
}
