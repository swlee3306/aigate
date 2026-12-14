package broker

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"aigate/internal/registrymsg"
)

// W3e GitHub API client (E2). Same shape as the GitLab client: it speaks to ONE
// provider (a registered GitHub or GitHub Enterprise Server) with the token of
// that provider's token_ref, and every request goes through (*GitHubAPI).do,
// which checks (method, path shape, query keys) against `githubAllowlist`
// BEFORE the token is read or anything is sent. The table is the whole reach
// of the broker's GitHub token:
//
//	GET  /user                                          the token's own account
//	GET  /user/orgs                                     organizations (page, per_page)
//	GET  /repos/{owner}/{repo}                          existence, default branch
//	POST /user/repos                                    create a repository (own account)
//	POST /orgs/{org}/repos                              create a repository (organization)
//	PUT  /repos/{owner}/{repo}/contents/{path}          first commit, one file per call
//	GET  /repos/{owner}/{repo}/branches/{branch}/protection
//	PUT  /repos/{owner}/{repo}/branches/{branch}/protection   only for a repo created in THIS flow
//	POST /repos/{owner}/{repo}/keys                     deploy key
//
// docs/54 adds one row (githubRepoListRows, repo_list.go): GET /user/repos, every
// query value pinned (the repository picker; read only).
//
// W3d-1 adds two rows (githubMRRows): GET and POST /repos/{owner}/{repo}/pulls,
// to find the open pull request of an orch branch and to create a DRAFT one.
// Nothing reads, edits, merges or closes a single pull request (/pulls/{n}...).
//
// There is no DELETE, no PATCH, no merge, no fork/transfer/hook and no token
// endpoint anywhere in this file. (PUT appears twice, both create-only:
// a new file without `sha`, and the protection of a repository this flow just
// created; an existing protection rule is only ever read.)
//
// No GitHub response text is read into an error or a log: non-2xx bodies are not
// read at all; the status class decides the fixed code. 2xx bodies are decoded
// into small structs of the needed fields and cross-checked against what was
// asked. Only the rate-limit HEADERS of an error answer are looked at (to tell
// a rate limit from a refusal), never their text. Pagination: page=N up to
// apiMaxPages; Link headers are never read or followed.
//
// Names are used as written in the path: the owner and repository charsets
// exclude every character that would need percent-encoding, so nothing is
// encoded (and nothing can be encoded twice or smuggle a separator). GitHub
// treats names case-insensitively: a case variant that exists counts as taken.

const (
	githubAPIVersion = "2022-11-28" // supported until 2028-03-10 per the official versions page
	githubAccept     = "application/vnd.github+json"
	githubUserAgent  = "orch-broker-github-api/1"
	githubHost       = "api.github.com"
)

// Fixed codes of the GitHub client (registered in fixedMessages).
const (
	CodeGitHubRefused         = "github_refused"
	CodeProviderRateLimited   = "provider_rate_limited"
	CodeDefaultBranchMismatch = "default_branch_mismatch"
)

var (
	ErrGitHubRefused       = &CodeError{Code: CodeGitHubRefused}
	ErrProviderRateLimited = &CodeError{Code: CodeProviderRateLimited}
	// ErrDefaultBranchMismatch: after the first file the repository's default
	// branch is not main. Internal code (the call site maps it to create_partial
	// step default_branch); the repository exists and holds the first file.
	ErrDefaultBranchMismatch = &CodeError{Code: CodeDefaultBranchMismatch}
)

// ---------- allowlist ----------

const (
	ghOwner = registrymsg.GitHubLoginPattern
	ghRepo  = registrymsg.GitHubRepoPattern
	ghFile  = reFSeg + `(?:/` + reFSeg + `){0,3}`
)

func gal(method, re string, q ...string) allowEntry {
	return allowEntry{method, regexp.MustCompile(`^/` + re + `$`), q}
}

// githubAllowlist is the complete set of (method, path shape) the client may
// send, relative to the API root. TestGitHubOnlyAllowlistedRequests and
// TestGitHubDoRefusesOffList pin it.
var githubAllowlist = []allowEntry{
	gal("GET", `user`),
	gal("GET", `user/orgs`, "per_page", "page"),
	gal("GET", `repos/`+ghOwner+`/`+ghRepo),
	gal("POST", `user/repos`),
	gal("POST", `orgs/`+ghOwner+`/repos`),
	gal("PUT", `repos/`+ghOwner+`/`+ghRepo+`/contents/`+ghFile),
	gal("GET", `repos/`+ghOwner+`/`+ghRepo+`/branches/`+reBr+`/protection`),
	gal("PUT", `repos/`+ghOwner+`/`+ghRepo+`/branches/`+reBr+`/protection`),
	gal("POST", `repos/`+ghOwner+`/`+ghRepo+`/keys`),
}

// githubDeleteRows are the W3f rows (the only DELETE the GitHub client can send,
// plus the read that finds a deploy key). Kept apart from githubAllowlist so the
// pre-W3f table stays byte for byte what it was; githubAllowed consults both.
// TestOnlyDeleteRowsAddedToAllowlist pins the exact set.
//
//	DELETE /repos/{owner}/{repo}            a repository this tool created (broker op delete_remote_repo)
//	GET    /repos/{owner}/{repo}/keys       list deploy keys (to find ours)
//	DELETE /repos/{owner}/{repo}/keys/{id}  one deploy key of ours
//
// Nothing else is deletable: no branch, protection, file, hook, collaborator,
// organization, user key or token.
var githubDeleteRows = []allowEntry{
	gal("DELETE", `repos/`+ghOwner+`/`+ghRepo),
	gal("GET", `repos/`+ghOwner+`/`+ghRepo+`/keys`, "per_page", "page"),
	gal("DELETE", `repos/`+ghOwner+`/`+ghRepo+`/keys/`+reID),
}

// githubMRRows are the W3d-1 rows (create_mr through a GitHub provider), kept
// apart like githubDeleteRows; githubAllowed consults them too.
// TestGitHubPRAllowlistExactAndNoMerge pins the exact set.
//
//	GET  /repos/{owner}/{repo}/pulls   ?head={owner}:orch/<n>&base={default branch}&state=open (all three, nothing else)
//	POST /repos/{owner}/{repo}/pulls   body title, head, base, body, draft:true
//
// The row's path ends at /pulls: no /pulls/{n}, /merge, /reviews or
// /update-branch shape can pass, and PATCH/PUT/DELETE have no row.
var githubMRRows = []allowEntry{
	gal("GET", `repos/`+ghOwner+`/`+ghRepo+`/pulls`, "head", "base", "state"),
	gal("POST", `repos/`+ghOwner+`/`+ghRepo+`/pulls`),
}

// githubMergeRows are the docs/69 rows (merge_pr), kept apart like the others;
// githubAllowed consults them too. TestGitHubPRAllowlistExactAndNoMerge pins the
// exact set: this is the ONLY place a merge shape can pass.
//
//	GET /repos/{owner}/{repo}/pulls/{n}         read one pull request (reconcile after an unclear merge)
//	PUT /repos/{owner}/{repo}/pulls/{n}/merge   body sha (pinned head), merge_method merge
//
// No query is allowed on either row; /reviews, /update-branch, /comments and
// every other shape under /pulls/{n} still have no row.
var githubMergeRows = []allowEntry{
	gal("GET", `repos/`+ghOwner+`/`+ghRepo+`/pulls/`+reID),
	gal("PUT", `repos/`+ghOwner+`/`+ghRepo+`/pulls/`+reID+`/merge`),
}

// ghPullsQueryOK checks the VALUES of the pull request list query: exactly one
// head, base and state; head is the repository owner of the path, a colon and
// an orch branch (no other owner, so no fork); base is a plain branch name;
// state is open.
func ghPullsQueryOK(owner string, q url.Values) bool {
	if len(q) != 3 || len(q["head"]) != 1 || len(q["base"]) != 1 || len(q["state"]) != 1 {
		return false
	}
	o, br, ok := strings.Cut(q.Get("head"), ":")
	return ok && o == owner && mrBranchRE.MatchString(br) && validBaseBranch(q.Get("base")) && q.Get("state") == "open"
}

// githubReviewRows are the docs/38 rows (review_mr: the AI review comment),
// kept apart like githubMRRows; githubAllowed consults them too.
// TestGitHubReviewRowsExact pins the exact set.
//
//	GET  /repos/{owner}/{repo}/issues/{n}/comments  ?per_page&page (both, numbers)
//	POST /repos/{owner}/{repo}/issues/{n}/comments  body {"body": the fixed-format comment}
//
// The path ends at /comments: no /issues/comments/{id} (edit, delete), no
// /issues/{n} (edit, close, lock) and no other sub path can pass.
var githubReviewRows = []allowEntry{
	gal("GET", `repos/`+ghOwner+`/`+ghRepo+`/issues/`+rePRNum+`/comments`, "per_page", "page"),
	gal("POST", `repos/`+ghOwner+`/`+ghRepo+`/issues/`+rePRNum+`/comments`),
}

// rePRNum is a pull request / merge request number (1 to 999999999).
const rePRNum = `[1-9][0-9]{0,8}`

var pageNumRE = regexp.MustCompile(`^[1-9][0-9]{0,2}$`)

// pageQueryOK: a comment list query is exactly per_page and page, one small
// number each.
func pageQueryOK(q url.Values) bool {
	return len(q) == 2 && len(q["per_page"]) == 1 && len(q["page"]) == 1 &&
		pageNumRE.MatchString(q.Get("per_page")) && pageNumRE.MatchString(q.Get("page"))
}

func githubAllowed(method, path string, q url.Values) bool {
	for _, e := range githubReviewRows {
		if e.method == method && e.path.MatchString(path) {
			for _, seg := range strings.Split(path, "/") {
				if seg == "." || seg == ".." {
					return false
				}
			}
			return (method == http.MethodGet && pageQueryOK(q)) || (method == http.MethodPost && len(q) == 0)
		}
	}
	rows := append(append([]allowEntry(nil), githubAllowlist...), githubDeleteRows...)
	rows = append(rows, githubRepoListRows...)
	rows = append(rows, githubMergeRows...)
	for _, e := range append(rows, githubMRRows...) {
		if e.method != method || !e.path.MatchString(path) {
			continue
		}
		segs := strings.Split(strings.TrimPrefix(path, "/"), "/")
		if segs[0] == "repos" {
			if segs[2] == "." || segs[2] == ".." {
				return false
			}
			if len(segs) > 4 {
				for _, s := range segs[4:] {
					if s == "." || s == ".." {
						return false
					}
				}
			}
		}
		for k := range q {
			ok := false
			for _, a := range e.query {
				ok = ok || a == k
			}
			if !ok {
				return false
			}
		}
		if e.path == githubMRRows[0].path && e.method == http.MethodGet && !ghPullsQueryOK(segs[1], q) {
			return false
		}
		if e.path == githubRepoListRows[0].path && !ghRepoListQueryOK(q) {
			return false
		}
		return true
	}
	return false
}

// ---------- client ----------

// GitHubAPI is the client of one GitHub provider. Safe for concurrent use. It
// holds no token: the value is read from the token store for every request.
type GitHubAPI struct {
	base     string
	prefix   string // "" for api.github.com, "/api/v3" for an Enterprise Server host
	tokenRef string
	tokens   *TokenStore
	policy   ipPolicy
	lookup   func(context.Context, string) ([]netip.Addr, error)
	hc       *http.Client

	// created: the lower-cased full_name -> repository id of every repository
	// THIS client instance created. justCreated is honoured only for a handle
	// that matches an entry (a copied, edited or foreign handle is not).
	// One flow = one client instance (see Server.RepoProviderFor).
	mu      sync.Mutex
	created map[string]int64

	del delState // W3f: handles of the delete flows (see delete_clients.go)
}

// githubAPIPrefix is the kind-aware part of the API address: github.com serves
// the API on api.github.com, an Enterprise Server host under /api/v3.
func githubAPIPrefix(base string) string {
	_, rest, _ := strings.Cut(base, "://")
	if authorityHost(rest) == githubHost {
		return ""
	}
	return "/api/v3"
}

// validateGitHubBase is the provider URL rule for kind github: the generic
// rules (https, http only for private/tailnet literals, address policy) plus:
// the web hosts github.com and www.github.com are not API hosts (the API of
// github.com is api.github.com), so they are refused as bad_url. api.github.com
// and any other host (GitHub Enterprise Server, served under /api/v3) pass.
func validateGitHubBase(base string, allow ipPolicy, strict bool) error {
	if err := validateProviderURL(base, allow, strict); err != nil {
		return err
	}
	_, rest, _ := strings.Cut(base, "://")
	if h := authorityHost(rest); h == "github.com" || h == "www.github.com" {
		return ErrBadURL
	}
	return nil
}

// NewGitHubAPI builds the client of provider p. The base URL must pass the
// provider URL rules (https; http only for private/tailnet literals).
func NewGitHubAPI(p Provider, tokens *TokenStore) (*GitHubAPI, error) {
	return newGitHubAPI(p, tokens, nil)
}

func newGitHubAPI(p Provider, tokens *TokenStore, sm *apiSeams) (*GitHubAPI, error) {
	a := &GitHubAPI{tokenRef: p.TokenRef, tokens: tokens, policy: defaultIPPolicy, lookup: defaultLookup, created: map[string]int64{}}
	conn, total := apiConnTimeout, apiTotalTime
	if sm != nil {
		if sm.policy != nil {
			a.policy = sm.policy
		}
		if sm.lookup != nil {
			a.lookup = sm.lookup
		}
		if sm.conn > 0 {
			conn = sm.conn
		}
		if sm.total > 0 {
			total = sm.total
		}
	}
	if p.Kind != "github" || !registrymsg.ValidTokenRef(p.TokenRef) {
		return nil, ErrBadInput
	}
	if err := validateGitHubBase(p.BaseURL, a.policy, sm.strictHTTP()); err != nil {
		return nil, err
	}
	a.base = p.BaseURL
	a.prefix = githubAPIPrefix(p.BaseURL)
	dialer := &net.Dialer{
		Timeout: conn,
		// Second layer: whatever address the connection really goes to is
		// checked once more by the kernel-level hook.
		Control: func(_, address string, _ syscall.RawConn) error {
			ap, err := netip.ParseAddrPort(address)
			if err != nil || !a.policy(ap.Addr()) {
				return ErrBadURL
			}
			return nil
		},
	}
	a.hc = &http.Client{
		Timeout: total,
		Transport: &http.Transport{
			Proxy:               nil,
			DialContext:         a.dialContext(dialer),
			TLSHandshakeTimeout: conn,
			DisableKeepAlives:   true,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return a, nil
}

// dialContext resolves the host itself, re-checks EVERY resolved address at
// connect time (DNS rebinding) and connects to an address that passed. Public
// addresses (api.github.com) pass the policy; loopback, link-local and
// metadata addresses never do.
func (a *GitHubAPI) dialContext(d *net.Dialer) func(context.Context, string, string) (net.Conn, error) {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, ErrBadURL
		}
		var ips []netip.Addr
		if ip, perr := netip.ParseAddr(host); perr == nil {
			ips = []netip.Addr{ip}
		} else if ips, err = a.lookup(ctx, host); err != nil {
			return nil, ErrProviderUnreachable
		}
		var last error = ErrBadURL
		for _, ip := range ips {
			if !a.policy(ip) {
				continue
			}
			c, derr := d.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
			if derr == nil {
				return c, nil
			}
			last = derr
		}
		return nil, last
	}
}

// do is the ONLY place a request is built and sent. path is the unprefixed API
// path. wantStatus is the one success status; anything else becomes a fixed
// CodeError. The body of a non-2xx answer is never read.
func (a *GitHubAPI) do(ctx context.Context, method, path string, q url.Values, body []byte, wantStatus int) ([]byte, error) {
	if !githubAllowed(method, path, q) {
		return nil, ErrNotAllowlisted // before any token read or network access
	}
	token, ok := a.token()
	if !ok {
		return nil, ErrTokenRefUnknown
	}
	u := a.base + a.prefix + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return nil, ErrProviderUnreachable
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", githubAccept)
	req.Header.Set("X-GitHub-Api-Version", githubAPIVersion)
	req.Header.Set("User-Agent", githubUserAgent)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := a.hc.Do(req) // url.Error would quote the URL: never returned
	if err != nil {
		if errors.Is(err, ErrBadURL) { // the dial-time address policy refused
			return nil, ErrBadURL
		}
		return nil, ErrProviderUnreachable
	}
	defer resp.Body.Close()
	if resp.StatusCode != wantStatus {
		return nil, githubStatusError(resp, method)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, apiMaxBody+1))
	if err != nil || len(raw) > apiMaxBody {
		return nil, ErrProviderUnreachable
	}
	return raw, nil
}

// githubStatusError maps an unwanted answer to a fixed code from the status
// class (and, for 403, the rate-limit headers; never the body).
func githubStatusError(resp *http.Response, method string) error {
	st := resp.StatusCode
	switch {
	case st == http.StatusNotFound && method == http.MethodGet:
		// "absent" for a read; a 404 on a write (create, contents, protection,
		// keys) is a refusal (no such owner/repo for this token), never "not found"
		return &CodeError{Code: CodeNotFound, Status: st}
	case st == http.StatusTooManyRequests:
		return &CodeError{Code: CodeProviderRateLimited, Status: st}
	case st == http.StatusForbidden && (resp.Header.Get("Retry-After") != "" || strings.TrimSpace(resp.Header.Get("X-RateLimit-Remaining")) == "0"):
		return &CodeError{Code: CodeProviderRateLimited, Status: st}
	case st >= 500 || (st >= 300 && st < 400):
		return &CodeError{Code: CodeProviderUnreachable, Status: st}
	default: // 401, 403, 400, 409, 422, other 4xx and unexpected 2xx
		return &CodeError{Code: CodeGitHubRefused, Status: st}
	}
}

func ghBadResponse() error { return &CodeError{Code: CodeGitHubRefused} }

// token reads the provider token for this request only.
func (a *GitHubAPI) token() (string, bool) {
	v, ok := a.tokens.ValueOfKind(a.tokenRef, "github")
	if !ok || v == "" {
		return "", false
	}
	return v, true
}

// ---------- names ----------

func validGHLogin(s string) bool { return registrymsg.ValidGitHubLogin(s) }

// validGHOwnerLogin is the rule for the SIGNED owner of a GitHub create; the
// rule itself is registrymsg's, shared with orchd's propose-time check.
func validGHOwnerLogin(s string) bool { return registrymsg.ValidGitHubOwner(s) }

func validGHRepoName(s string) bool { return registrymsg.ValidGitHubRepoName(s) }

// splitGH splits "owner/repo" (exactly two valid segments).
func splitGH(path string) (owner, repo string, ok bool) { return registrymsg.SplitGitHubPath(path) }

func validGHRepoInfo(r RepoInfo) (owner, repo string, ok bool) {
	owner, repo, ok = splitGH(r.Path)
	return owner, repo, ok && r.ID > 0
}

// ---------- decoding ----------

type ghRepoJSON struct {
	ID            *int64  `json:"id"`
	FullName      *string `json:"full_name"`
	DefaultBranch *string `json:"default_branch"`
	Private       *bool   `json:"private"`
	HTMLURL       *string `json:"html_url"`
}

func (j ghRepoJSON) ok(want string) (RepoInfo, bool) {
	if j.ID == nil || *j.ID <= 0 || j.FullName == nil || !strings.EqualFold(*j.FullName, want) {
		return RepoInfo{}, false
	}
	if _, _, ok := splitGH(*j.FullName); !ok {
		return RepoInfo{}, false
	}
	info := RepoInfo{ID: *j.ID, Path: *j.FullName}
	if j.DefaultBranch != nil && branchNameRE.MatchString(*j.DefaultBranch) {
		info.DefaultBranch = *j.DefaultBranch
	}
	if j.HTMLURL != nil && printable(*j.HTMLURL) {
		info.WebURL = *j.HTMLURL
	}
	return info, true
}

// ---------- operations ----------

func (a *GitHubAPI) Kind() string { return "github" }

// ListOwners returns the authenticated account first, then its organizations
// (pages of 100, at most apiMaxPages pages, by page number only: Link headers
// are never followed). Entries whose login does not fit the name rules are
// skipped and flagged as truncated.
func (a *GitHubAPI) ListOwners(ctx context.Context) ([]Owner, bool, error) {
	raw, err := a.do(ctx, http.MethodGet, "/user", nil, nil, http.StatusOK)
	if err != nil {
		return nil, false, err
	}
	var me struct {
		Login *string `json:"login"`
	}
	if !decodeFields(raw, &me) || me.Login == nil || !validGHLogin(*me.Login) {
		return nil, false, ghBadResponse()
	}
	out := []Owner{{Name: *me.Login, Path: *me.Login, Kind: "user", fromProvider: true}}
	truncated := false
	for page := 1; page <= apiMaxPages; page++ {
		q := url.Values{"per_page": {strconv.Itoa(apiPerPage)}, "page": {strconv.Itoa(page)}}
		raw, err := a.do(ctx, http.MethodGet, "/user/orgs", q, nil, http.StatusOK)
		if err != nil {
			return nil, false, err
		}
		var list []struct {
			Login *string `json:"login"`
		}
		if !decodeFields(raw, &list) {
			return nil, false, ghBadResponse()
		}
		for _, o := range list {
			if o.Login != nil && validGHLogin(*o.Login) {
				out = append(out, Owner{Name: *o.Login, Path: *o.Login, Kind: "org", fromProvider: true})
			} else {
				truncated = true
			}
		}
		if len(list) < apiPerPage {
			break
		}
		if page == apiMaxPages {
			truncated = true
		}
	}
	return out, truncated, nil
}

// GetOwner finds path among the token's owners (case-insensitive) and returns
// it with GitHub's own spelling; ErrNotFound when the token has no such owner.
func (a *GitHubAPI) GetOwner(ctx context.Context, path string) (Owner, error) {
	if !validGHLogin(path) {
		return Owner{}, ErrBadInput
	}
	owners, _, err := a.ListOwners(ctx)
	if err != nil {
		return Owner{}, err
	}
	for _, o := range owners {
		if strings.EqualFold(o.Path, path) {
			return o, nil
		}
	}
	return Owner{}, ErrNotFound
}

// GetRepo looks a repository up by "owner/repo" (ErrNotFound when absent). A
// case variant of an existing repository is that repository: the answer
// carries GitHub's spelling and the caller treats it as taken.
func (a *GitHubAPI) GetRepo(ctx context.Context, fullPath string) (RepoInfo, error) {
	owner, repo, ok := splitGH(fullPath)
	if !ok {
		return RepoInfo{}, ErrBadInput
	}
	raw, err := a.do(ctx, http.MethodGet, "/repos/"+owner+"/"+repo, nil, nil, http.StatusOK)
	if err != nil {
		return RepoInfo{}, err
	}
	var j ghRepoJSON
	if !decodeFields(raw, &j) {
		return RepoInfo{}, ghBadResponse()
	}
	info, ok := j.ok(fullPath)
	if !ok {
		return RepoInfo{}, ghBadResponse()
	}
	return info, nil
}

// DefaultBranch reads the default branch of the repository.
func (a *GitHubAPI) DefaultBranch(ctx context.Context, repo RepoInfo) (string, error) {
	if _, _, ok := validGHRepoInfo(repo); !ok {
		return "", ErrBadInput
	}
	info, err := a.GetRepo(ctx, repo.Path)
	if err != nil {
		return "", err
	}
	if info.ID != repo.ID {
		return "", ghBadResponse() // the name now belongs to another repository
	}
	return info.DefaultBranch, nil
}

// CreateRepo creates an empty repository (auto_init false) under an owner that
// came from ListOwners/GetOwner. private is the signed visibility; the answer
// must confirm owner/name AND that visibility, or the call is an error.
//
// Orphans: a 4xx answer (400/403/404/422) from the POST means GitHub created
// nothing, so a caller must NOT record an orphan for it. Only a 2xx answer that
// fails the checks, a 5xx, a 3xx or a transport error leaves the outcome unknown.
func (a *GitHubAPI) CreateRepo(ctx context.Context, req CreateRepoReq) (RepoInfo, error) {
	o := req.Owner
	if !o.fromProvider || (o.Kind != "user" && o.Kind != "org") || !validGHLogin(o.Path) ||
		!validGHRepoName(req.Name) || !registrymsg.ValidDescription(req.Description) {
		return RepoInfo{}, ErrBadInput
	}
	body := map[string]any{"name": req.Name, "private": req.Private, "auto_init": false}
	if req.Description != "" {
		body["description"] = req.Description
	}
	path := "/user/repos"
	if o.Kind == "org" {
		path = "/orgs/" + o.Path + "/repos"
	}
	raw, err := a.do(ctx, http.MethodPost, path, nil, postJSON(body), http.StatusCreated)
	if err != nil {
		return RepoInfo{}, err
	}
	var j ghRepoJSON
	if !decodeFields(raw, &j) {
		return RepoInfo{}, ghBadResponse()
	}
	info, ok := j.ok(o.Path + "/" + req.Name)
	if !ok || j.Private == nil || *j.Private != req.Private {
		return RepoInfo{}, ghBadResponse()
	}
	info.justCreated = true
	a.mu.Lock()
	a.created[strings.ToLower(info.Path)] = info.ID
	a.mu.Unlock()
	return info, nil
}

// madeHere reports whether repo is a repository THIS client instance created:
// justCreated alone is not enough, the lower-cased path and the id must match
// what CreateRepo recorded (a copied, edited or foreign handle fails).
func (a *GitHubAPI) madeHere(repo RepoInfo) bool {
	if !repo.justCreated {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	id, ok := a.created[strings.ToLower(repo.Path)]
	return ok && id == repo.ID
}

// CommitFiles writes the files to a repository created by this client
// instance, one contents-API request per file in the given order. The FIRST file
// is sent WITHOUT `branch`, so GitHub initializes the empty repository on its own
// default branch; the default branch is then read (GET repo, id must match) and
// must be main, else ErrDefaultBranchMismatch (nothing more is written). The
// remaining files go to branch main. No `sha` is ever sent, so an existing file
// can never be replaced. Not atomic: an error means some files may already be
// committed. Whether the contents API initializes an empty repository is
// UNVERIFIED against the docs (see the E2 report).
func (a *GitHubAPI) CommitFiles(ctx context.Context, repo RepoInfo, files []CommitFile) error {
	owner, name, ok := validGHRepoInfo(repo)
	if !ok || !a.madeHere(repo) || !validCommitFiles(files) {
		return ErrBadInput
	}
	for i, f := range files {
		body := map[string]any{"message": "Add " + f.Path, "content": base64.StdEncoding.EncodeToString([]byte(f.Content))}
		if i > 0 {
			body["branch"] = apiBranch
		}
		raw, err := a.do(ctx, http.MethodPut, "/repos/"+owner+"/"+name+"/contents/"+f.Path, nil, postJSON(body), http.StatusCreated)
		if err != nil {
			return err
		}
		var r struct {
			Content *struct {
				Path *string `json:"path"`
			} `json:"content"`
			Commit *struct {
				SHA *string `json:"sha"`
			} `json:"commit"`
		}
		if !decodeFields(raw, &r) || r.Content == nil || r.Content.Path == nil || *r.Content.Path != f.Path || r.Commit == nil || r.Commit.SHA == nil {
			return ghBadResponse()
		}
		if i == 0 {
			br, err := a.DefaultBranch(ctx, repo)
			if err != nil {
				return err
			}
			if br != apiBranch {
				return ErrDefaultBranchMismatch
			}
		}
	}
	return nil
}

type ghFlag struct {
	Enabled *bool `json:"enabled"`
}

type ghProtectionJSON struct {
	AllowForce    *ghFlag `json:"allow_force_pushes"`
	AllowDelete   *ghFlag `json:"allow_deletions"`
	EnforceAdmins *ghFlag `json:"enforce_admins"`
}

// strong: force pushes and deletion are off and the rules apply to admins too
// (the owner is an admin; without enforce_admins the other two would not bind
// the one account that can push).
func (p ghProtectionJSON) strong() (strong, ok bool) {
	if p.AllowForce == nil || p.AllowForce.Enabled == nil || p.EnforceAdmins == nil || p.EnforceAdmins.Enabled == nil {
		return false, false
	}
	if p.AllowDelete != nil && p.AllowDelete.Enabled == nil {
		return false, false
	}
	del := p.AllowDelete != nil && *p.AllowDelete.Enabled
	return !*p.AllowForce.Enabled && !del && *p.EnforceAdmins.Enabled, true
}

// EnsureProtectedMain reads the protection of main. A strong rule is fine; a
// weaker rule is ErrProtectionWeaker and is never edited. When there is no rule
// (404) the rule is written ONLY for a repository created in this flow
// (repo.justCreated set by CreateRepo and remembered by this client instance): no required checks,
// no required reviews, no restrictions, admins included, force pushes and
// deletion off. For any other repository "no rule" is ErrProtectionWeaker and
// nothing is written.
func (a *GitHubAPI) EnsureProtectedMain(ctx context.Context, repo RepoInfo) error {
	owner, name, ok := validGHRepoInfo(repo)
	if !ok {
		return ErrBadInput
	}
	path := "/repos/" + owner + "/" + name + "/branches/" + apiBranch + "/protection"
	raw, err := a.do(ctx, http.MethodGet, path, nil, nil, http.StatusOK)
	if err == nil {
		var j ghProtectionJSON
		if !decodeFields(raw, &j) {
			return ghBadResponse()
		}
		strong, ok := j.strong()
		if !ok {
			return ghBadResponse()
		}
		if strong {
			return nil
		}
		return ErrProtectionWeaker
	}
	if !errors.Is(err, ErrNotFound) {
		return err
	}
	if !a.madeHere(repo) {
		return ErrProtectionWeaker
	}
	body := map[string]any{
		"required_status_checks":        nil,
		"enforce_admins":                true,
		"required_pull_request_reviews": nil,
		"restrictions":                  nil,
		"allow_force_pushes":            false,
		"allow_deletions":               false,
	}
	raw, err = a.do(ctx, http.MethodPut, path, nil, postJSON(body), http.StatusOK)
	if err != nil {
		return err
	}
	// the answer must show the rule we asked for (same check as for a rule we read)
	var pj ghProtectionJSON
	if !decodeFields(raw, &pj) {
		return ghBadResponse()
	}
	if strong, ok := pj.strong(); !ok || !strong {
		return ErrProtectionWeaker
	}
	return nil
}

// AddDeployKey adds one public key line to the repository as a deploy key.
// GitHub's read_only is the inverse of GitLab's can_push.
func (a *GitHubAPI) AddDeployKey(ctx context.Context, repo RepoInfo, title, key string, canPush bool) error {
	owner, name, ok := validGHRepoInfo(repo)
	if !ok || !printable(title) || len(title) > 100 || !deployKeyRE.MatchString(key) {
		return ErrBadInput
	}
	body := map[string]any{"title": title, "key": key, "read_only": !canPush}
	raw, err := a.do(ctx, http.MethodPost, "/repos/"+owner+"/"+name+"/keys", nil, postJSON(body), http.StatusCreated)
	if err != nil {
		return err
	}
	var r struct {
		ID       *int64 `json:"id"`
		ReadOnly *bool  `json:"read_only"`
	}
	if !decodeFields(raw, &r) || r.ID == nil || *r.ID <= 0 || r.ReadOnly == nil || *r.ReadOnly == canPush {
		return ghBadResponse()
	}
	return nil
}

// ---------- pull requests (W3d-1) ----------

type ghRefJSON struct {
	Ref  *string `json:"ref"`
	SHA  *string `json:"sha"` // docs/38: the head commit (review_mr compares it)
	Repo *struct {
		FullName *string `json:"full_name"`
	} `json:"repo"`
}

type ghPRJSON struct {
	Number  *int64     `json:"number"`
	HTMLURL *string    `json:"html_url"`
	State   *string    `json:"state"`
	Draft   *bool      `json:"draft"`
	Head    *ghRefJSON `json:"head"`
	Base    *ghRefJSON `json:"base"`
}

// matches: an open pull request from branch of THIS repository (not a fork's
// branch of the same name) into base. GitHub's filter is checked, not trusted.
func (p ghPRJSON) matches(full, branch, base string) bool {
	return p.State != nil && *p.State == "open" &&
		p.Head != nil && p.Head.Ref != nil && *p.Head.Ref == branch &&
		p.Head.Repo != nil && p.Head.Repo.FullName != nil && strings.EqualFold(*p.Head.Repo.FullName, full) &&
		p.Base != nil && p.Base.Ref != nil && *p.Base.Ref == base
}

// webRoot is where GitHub serves the web pages of this API host: github.com
// for api.github.com, the host itself for an Enterprise Server.
func (a *GitHubAPI) webRoot() string {
	if a.prefix == "" {
		return "https://github.com"
	}
	return a.base
}

// prResult checks number and html_url: the URL must be the pull request page
// of this repository on this provider's web host (ErrBadURL otherwise).
func (a *GitHubAPI) prResult(p ghPRJSON, full string) (MR, error) {
	if p.Number == nil || *p.Number <= 0 || p.HTMLURL == nil {
		return MR{}, ghBadResponse()
	}
	if !a.webURLIs(*p.HTMLURL, full+"/pull/"+strconv.FormatInt(*p.Number, 10)) {
		return MR{}, ErrBadURL
	}
	return MR{IID: *p.Number, WebURL: *p.HTMLURL}, nil
}

// webURLIs: u is exactly <web root>/<rest>; the web root as written, the rest
// case-insensitively (GitHub writes names in its own spelling).
func (a *GitHubAPI) webURLIs(u, rest string) bool {
	root := a.webRoot()
	return printable(u) && strings.HasPrefix(u, root+"/") && strings.EqualFold(u[len(root)+1:], rest)
}

// RepoWebURLOK: the repository's html_url is exactly <web root>/<path> (the
// same rule as a pull request's html_url), checked before anything is created.
func (a *GitHubAPI) RepoWebURLOK(webURL, path string) bool { return a.webURLIs(webURL, path) }

// FindOpenMR finds the open pull request of repo from branch (an orch branch of
// the same repository) into base. found is false when there is none.
func (a *GitHubAPI) FindOpenMR(ctx context.Context, repo RepoInfo, branch, base string) (MR, bool, error) {
	owner, name, ok := splitGH(repo.Path)
	if !ok || !mrBranchRE.MatchString(branch) || !validBaseBranch(base) {
		return MR{}, false, ErrBadInput
	}
	q := url.Values{"head": {owner + ":" + branch}, "base": {base}, "state": {"open"}}
	raw, err := a.do(ctx, http.MethodGet, "/repos/"+owner+"/"+name+"/pulls", q, nil, http.StatusOK)
	if err != nil {
		return MR{}, false, err
	}
	var list []ghPRJSON
	if !decodeFields(raw, &list) {
		return MR{}, false, ghBadResponse()
	}
	for _, p := range list {
		if !p.matches(repo.Path, branch, base) {
			continue
		}
		mr, err := a.prResult(p, repo.Path)
		return mr, err == nil, err
	}
	return MR{}, false, nil
}

// CreateDraftMR creates a DRAFT pull request from in.SourceBranch (same
// repository: head carries no owner) into in.TargetBranch. A request that is
// not a draft is refused before anything is sent. errConflict: GitHub answered
// 422 (most often: an open pull request for the branch exists already).
func (a *GitHubAPI) CreateDraftMR(ctx context.Context, repo RepoInfo, in MRCreate) (MR, error) {
	owner, name, ok := splitGH(repo.Path)
	if !ok || !in.Draft || !mrBranchRE.MatchString(in.SourceBranch) || !validBaseBranch(in.TargetBranch) || in.Title == "" {
		return MR{}, ErrBadInput
	}
	body := map[string]any{"title": in.Title, "head": in.SourceBranch, "base": in.TargetBranch, "body": in.Description, "draft": true}
	raw, err := a.do(ctx, http.MethodPost, "/repos/"+owner+"/"+name+"/pulls", nil, postJSON(body), http.StatusCreated)
	if err != nil {
		if ErrCode(err) == CodeGitHubRefused && ErrStatus(err) == http.StatusUnprocessableEntity {
			return MR{}, errConflict
		}
		return MR{}, err
	}
	var p ghPRJSON
	if !decodeFields(raw, &p) || !p.matches(repo.Path, in.SourceBranch, in.TargetBranch) || p.Draft == nil || !*p.Draft {
		return MR{}, ghBadResponse()
	}
	return a.prResult(p, repo.Path)
}

// CreateOpenPR creates a REGULAR (not draft) pull request, for a project that has
// merge_on_pass on (docs/69). Same checks and answer as CreateDraftMR; the
// request is refused here when it is a draft, so the two cannot be mixed up.
func (a *GitHubAPI) CreateOpenPR(ctx context.Context, repo RepoInfo, in MRCreate) (MR, error) {
	owner, name, ok := splitGH(repo.Path)
	if !ok || in.Draft || !mrBranchRE.MatchString(in.SourceBranch) || !validBaseBranch(in.TargetBranch) || in.Title == "" {
		return MR{}, ErrBadInput
	}
	body := map[string]any{"title": in.Title, "head": in.SourceBranch, "base": in.TargetBranch, "body": in.Description, "draft": false}
	raw, err := a.do(ctx, http.MethodPost, "/repos/"+owner+"/"+name+"/pulls", nil, postJSON(body), http.StatusCreated)
	if err != nil {
		if ErrCode(err) == CodeGitHubRefused && ErrStatus(err) == http.StatusUnprocessableEntity {
			return MR{}, errConflict
		}
		return MR{}, err
	}
	var p ghPRJSON
	if !decodeFields(raw, &p) || !p.matches(repo.Path, in.SourceBranch, in.TargetBranch) || p.Draft == nil || *p.Draft {
		return MR{}, ghBadResponse()
	}
	return a.prResult(p, repo.Path)
}

// MergePR merges pull request n of repo with the merge method "merge", pinned to
// sha (GitHub answers 409 when the head is another commit). Only an answer with
// merged:true is a merge. Every refusal keeps its status in the CodeError
// (409 sha changed, 405 not mergeable, 403 forbidden); an unclear failure
// (network, 5xx) is returned as is and the caller must not retry.
func (a *GitHubAPI) MergePR(ctx context.Context, repo RepoInfo, n int64, sha string) error {
	owner, name, ok := splitGH(repo.Path)
	if !ok || n < 1 || !mrHeadRE.MatchString(sha) {
		return ErrBadInput
	}
	body := map[string]any{"sha": sha, "merge_method": "merge"}
	raw, err := a.do(ctx, http.MethodPut, "/repos/"+owner+"/"+name+"/pulls/"+strconv.FormatInt(n, 10)+"/merge", nil, postJSON(body), http.StatusOK)
	if err != nil {
		return err
	}
	var res struct {
		Merged *bool `json:"merged"`
	}
	if !decodeFields(raw, &res) || res.Merged == nil || !*res.Merged {
		return ghBadResponse()
	}
	return nil
}

// PRSize reads pull request n and returns what GitHub counts as its whole change
// against the base: changed files and added plus deleted lines. docs/69: the
// broker checks this itself, so a pull request that carries more than the
// reviewed diff (stacked on another branch) is not merged.
func (a *GitHubAPI) PRSize(ctx context.Context, repo RepoInfo, n int64) (files, lines int64, err error) {
	owner, name, ok := splitGH(repo.Path)
	if !ok || n < 1 {
		return 0, 0, ErrBadInput
	}
	raw, err := a.do(ctx, http.MethodGet, "/repos/"+owner+"/"+name+"/pulls/"+strconv.FormatInt(n, 10), nil, nil, http.StatusOK)
	if err != nil {
		return 0, 0, err
	}
	var res struct {
		Number       *int64 `json:"number"`
		ChangedFiles *int64 `json:"changed_files"`
		Additions    *int64 `json:"additions"`
		Deletions    *int64 `json:"deletions"`
	}
	if !decodeFields(raw, &res) || res.Number == nil || *res.Number != n || res.ChangedFiles == nil || res.Additions == nil || res.Deletions == nil ||
		*res.ChangedFiles < 0 || *res.Additions < 0 || *res.Deletions < 0 {
		return 0, 0, ghBadResponse()
	}
	return *res.ChangedFiles, *res.Additions + *res.Deletions, nil
}

// PRMerged reads pull request n of repo (this repository, not a fork) and
// reports whether it is merged. It reads only: used to settle an unclear merge.
func (a *GitHubAPI) PRMerged(ctx context.Context, repo RepoInfo, n int64) (bool, error) {
	owner, name, ok := splitGH(repo.Path)
	if !ok || n < 1 {
		return false, ErrBadInput
	}
	raw, err := a.do(ctx, http.MethodGet, "/repos/"+owner+"/"+name+"/pulls/"+strconv.FormatInt(n, 10), nil, nil, http.StatusOK)
	if err != nil {
		return false, err
	}
	var res struct {
		Number *int64 `json:"number"`
		Merged *bool  `json:"merged"`
	}
	if !decodeFields(raw, &res) || res.Number == nil || *res.Number != n || res.Merged == nil {
		return false, ghBadResponse()
	}
	return *res.Merged, nil
}

// PRStatus reads pull request n of repo (this repository) and returns "merged", "closed" (closed without a
// merge) or "open". It reads only.
func (a *GitHubAPI) PRStatus(ctx context.Context, repo RepoInfo, n int64) (string, error) {
	owner, name, ok := splitGH(repo.Path)
	if !ok || n < 1 {
		return "", ErrBadInput
	}
	raw, err := a.do(ctx, http.MethodGet, "/repos/"+owner+"/"+name+"/pulls/"+strconv.FormatInt(n, 10), nil, nil, http.StatusOK)
	if err != nil {
		return "", err
	}
	var res struct {
		Number *int64  `json:"number"`
		State  *string `json:"state"`
		Merged *bool   `json:"merged"`
	}
	if !decodeFields(raw, &res) || res.Number == nil || *res.Number != n || res.State == nil || res.Merged == nil {
		return "", ghBadResponse()
	}
	switch {
	case *res.Merged:
		return "merged", nil
	case *res.State == "closed":
		return "closed", nil
	case *res.State == "open":
		return "open", nil
	}
	return "", ghBadResponse()
}
