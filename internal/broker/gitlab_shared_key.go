package broker

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
)

// docs/48: the shared server deploy key on a second GitLab project.
//
// The server has ONE deploy key line for every GitLab project. GitLab 19 refuses
// to add the same public key to another project as a new key (POST
// /projects/{id}/deploy_keys answers 400 "has already been taken"). AddDeployKey
// then falls back to enabling the existing instance key on the project:
//
//	GET  /deploy_keys?per_page=100&page=N            find it (admin only; at most 10 pages)
//	POST /projects/{id}/deploy_keys/{key_id}/enable  enable it on THIS project (201)
//	PUT  /projects/{id}/deploy_keys/{key_id}         {"can_push": ...} for THIS project (200)
//	GET  /projects/{id}/deploy_keys                  check: the key with the asked can_push
//
// The refusal's body is never read, so "already taken" is not told from the
// answer: the fallback goes on only when exactly one instance key has our key
// type and body (the comment of a line differs between hosts). Otherwise the
// original error is returned unchanged. The instance list holds other projects'
// key titles and lines: it is used in memory for the match only, never logged
// or returned. Nothing is undone when a step after enable fails (the caller
// records a partial result; another project's key is never touched).

const sharedKeyMaxPages = 10

// gitlabSharedKeyRows are the docs/48 rows, kept apart like gitlabDeleteRows;
// allowed consults them too. TestGitLabSharedKeyRowsExact pins the exact set.
// There is no global key create, update or delete (/deploy_keys/{id}), no way
// to switch a key off a project but the W3f delete row, and the PUT row is the
// only PUT of the GitLab client.
var gitlabSharedKeyRows = []allowEntry{
	al("GET", `deploy_keys`, "per_page", "page"),
	al("POST", `projects/`+reID+`/deploy_keys/`+reID+`/enable`),
	al("PUT", `projects/`+reID+`/deploy_keys/`+reID),
}

// sharedKeyFallback runs after POST .../deploy_keys was refused with orig (a 400
// or 422). ids is the validated project id path, key the validated key line.
func (a *GitLabAPI) sharedKeyFallback(ctx context.Context, ids, key string, canPush bool, orig error) error {
	want, ok := keyBody(key)
	if !ok {
		return orig
	}
	keyID, ok := a.findInstanceKey(ctx, want)
	if !ok {
		return orig
	}
	kp := "/api/v4/projects/" + ids + "/deploy_keys/" + strconv.FormatInt(keyID, 10)
	if _, err := a.do(ctx, http.MethodPost, kp+"/enable", nil, nil, http.StatusCreated); err != nil {
		return err
	}
	// From here on the key IS enabled on the project: a refusal of a later call
	// must not read as "nothing changed" to the caller (link_project records no
	// orphan for that), so a 4xx answer becomes a status-less refusal, which is
	// of unknown outcome. Other errors (5xx, transport) already are.
	// always set explicitly: enable alone leaves the permission to GitLab
	if _, err := a.do(ctx, http.MethodPut, kp, nil, postJSON(map[string]any{"can_push": canPush}), http.StatusOK); err != nil {
		return afterEnable(err)
	}
	return afterEnable(a.checkProjectKey(ctx, ids, keyID, want, canPush))
}

// afterEnable maps an error that follows a successful enable: a refusal the
// callers would take for "before any write" becomes badResponse() (no status).
func afterEnable(err error) error {
	if err != nil && refusedBeforeWrite(err) {
		return badResponse()
	}
	return err
}

// findInstanceKey returns the id of the one instance key whose "type base64"
// is want. Any failure, an incomplete list (cap reached with a full page), no
// match or more than one match: ok false.
func (a *GitLabAPI) findInstanceKey(ctx context.Context, want string) (int64, bool) {
	var match []int64
	for page := 1; page <= sharedKeyMaxPages; page++ {
		q := url.Values{"per_page": {strconv.Itoa(apiPerPage)}, "page": {strconv.Itoa(page)}}
		raw, err := a.do(ctx, http.MethodGet, "/api/v4/deploy_keys", q, nil, http.StatusOK)
		if err != nil {
			return 0, false
		}
		keys, ok := decodeKeys(raw)
		if !ok {
			return 0, false
		}
		for _, k := range keys {
			if k.Body == want {
				match = append(match, k.ID)
			}
		}
		if len(keys) < apiPerPage {
			if len(match) != 1 {
				return 0, false
			}
			return match[0], true
		}
	}
	return 0, false
}

type projKeyJSON struct {
	ID      *int64  `json:"id"`
	Key     *string `json:"key"`
	CanPush *bool   `json:"can_push"`
}

// checkProjectKey reads the project's key list and requires exactly one entry
// keyID with our key body and the asked can_push.
func (a *GitLabAPI) checkProjectKey(ctx context.Context, ids string, keyID int64, want string, canPush bool) error {
	found := 0
	for page := 1; page <= apiMaxPages; page++ {
		q := url.Values{"per_page": {strconv.Itoa(apiPerPage)}, "page": {strconv.Itoa(page)}}
		raw, err := a.do(ctx, http.MethodGet, "/api/v4/projects/"+ids+"/deploy_keys", q, nil, http.StatusOK)
		if err != nil {
			return err
		}
		var list []projKeyJSON
		if !decodeFields(raw, &list) {
			return badResponse()
		}
		for _, k := range list {
			if k.ID == nil || *k.ID != keyID {
				continue
			}
			found++
			body, ok := "", false
			if k.Key != nil {
				body, ok = keyBody(*k.Key)
			}
			if !ok || body != want || k.CanPush == nil || *k.CanPush != canPush {
				return badResponse()
			}
		}
		if len(list) < apiPerPage {
			if found != 1 {
				return badResponse()
			}
			return nil
		}
	}
	return badResponse()
}
