package broker

import (
	"context"
	"encoding/json"
)

// pr_state (docs/75 T2): read ONE pull request of a GitHub-linked project and say whether it is open, merged or
// closed without a merge. The plan chain uses it to learn that a person merged (or closed) a slice's pull request;
// nothing else in the ledger tells. It only reads: no merge_on_pass switch is needed (a project without the switch
// is exactly where people merge by hand), it does not count toward merge_pr's daily cap, and nothing from GitHub
// but the three words leaves the broker.

var prStateKeys = []string{"repo", "pr"}

type prStateArgs struct {
	Repo string `json:"repo"`
	PR   int64  `json:"pr"`
}

func (s *Server) prStateHandler(ctx context.Context, raw json.RawMessage) (any, *OpError) {
	var a prStateArgs
	if !decodeStrict(raw, &a, prStateKeys) {
		return fail("bad_request")
	}
	if a.Repo == "" || len(a.Repo) > maxPathBytes || !validIID(a.PR) {
		return fail("bad_request")
	}
	if s.Registry.Err() != nil {
		return fail("registry_unavailable")
	}
	row, linked := s.providerLinkedRow(a.Repo)
	if !linked || s.providerKindOfRow(row) != "github" {
		return fail("not_github")
	}
	prov, ok := s.Registry.ProviderByID(*row.Provider)
	if !ok {
		return fail("unavailable")
	}
	rp, err := s.repoProviderForEntry(prov)
	api, isGH := rp.(*GitHubAPI)
	if err != nil || !isGH {
		return fail("unavailable")
	}
	repo := RepoInfo{Path: row.Remote.Path}
	if row.Remote.ID != nil {
		repo.ID = *row.Remote.ID
	}
	info, err := api.GetRepo(ctx, repo.Path)
	if err != nil || (repo.ID != 0 && info.ID != repo.ID) {
		return fail("unavailable")
	}
	repo.liveID = info.ID
	st, err := api.PRStatus(ctx, repo, a.PR)
	if err != nil {
		if ErrCode(err) == CodeNotFound {
			return fail("not_found")
		}
		return fail("unavailable")
	}
	return map[string]any{"state": st}, nil
}
