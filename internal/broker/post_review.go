package broker

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
)

// post_review (docs/39 V-D3): orchd brings an opinion of a CLI reviewer
// (Claude or Codex, run on the agent VM) and the broker posts it as one PR
// comment. No model is called here and the OpenAI key, budget and model are
// not touched. The opinion comes from an untrusted VM: it goes through the
// same strict parse (parseReviewOpinion), shape check, sanitizing, secret
// scan, live PR check and marker check as review_mr's (postReview). The
// openai reviewer is review_mr only: post_review refuses it, so no text from
// the VM can ever appear under the OpenAI header.
//
// docs/40 Q-D2: orchd also sends the diff the CLI reviewer was given, so the
// broker can drop findings whose evidence is not in it. It is checked like
// review_mr's (checkReviewDiff, the secret scan) and goes nowhere else.

type postReviewArgs struct {
	Repo         string          `json:"repo"`
	Task         int64           `json:"task"`
	IID          int64           `json:"iid"`
	Head         string          `json:"head"`
	Reviewer     string          `json:"reviewer"`
	Diff         string          `json:"diff"`
	Files        []reviewFile    `json:"files"`
	OmittedFiles int64           `json:"omitted_files"`
	Truncated    bool            `json:"truncated"`
	Opinion      json.RawMessage `json:"opinion"`
	Request      int64           `json:"request"` // docs/45 C-D3: optional, the command's comment id
}

var postReviewArgKeys = []string{"repo", "task", "iid", "head", "reviewer", "diff", "files", "omitted_files", "truncated", "opinion"}

// decodePostReviewArgs is strict like decodeReviewArgs: every key present and
// spelled exactly, files objects with only "path", no trailing data. The
// opinion is kept raw for parseReviewOpinion.
func decodePostReviewArgs(raw json.RawMessage) (postReviewArgs, bool) {
	var a postReviewArgs
	var top map[string]json.RawMessage
	if json.Unmarshal(raw, &top) != nil || top == nil || !onlyKeys(top, append(postReviewArgKeys, "request")...) || len(top) != len(postReviewArgKeys)+requestKeyCount(top) {
		return a, false
	}
	var files []map[string]json.RawMessage
	if json.Unmarshal(top["files"], &files) != nil {
		return a, false
	}
	for _, f := range files {
		if !onlyKeys(f, "path") || len(f) != 1 {
			return a, false
		}
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&a) != nil {
		return a, false
	}
	_, err := dec.Token()
	return a, err == io.EOF && requestOK(top, a.Request)
}

func (s *Server) postReviewHandler(ctx context.Context, raw json.RawMessage) (any, *OpError) {
	a, ok := decodePostReviewArgs(raw)
	if !ok {
		return fail("bad_request")
	}
	if s.Registry.Err() != nil {
		return fail("registry_unavailable")
	}
	row, linked := s.providerLinkedRow(a.Repo)
	if !linked {
		return fail("repo_not_mapped")
	}
	if a.Reviewer != reviewerClaude && a.Reviewer != reviewerCodex {
		return fail("bad_request")
	}
	if oe := switchedOffReview(row, a.Reviewer); oe != nil { // docs/42
		return nil, oe
	}
	if a.Task < 1 || a.Task > maxTaskNumber || !validIID(a.IID) || !mrHeadRE.MatchString(a.Head) ||
		a.OmittedFiles < 0 || a.OmittedFiles > maxReviewOmitted || a.Truncated != (a.OmittedFiles > 0) || len(a.Files) == 0 {
		return fail("bad_request")
	}
	if oe := checkReviewDiff(a.Diff); oe != nil {
		return nil, oe
	}
	if len(a.Files) > maxReviewFiles {
		return fail("too_large")
	}
	files := map[string]bool{}
	for _, f := range a.Files {
		if !safeRelPath(f.Path) || files[f.Path] {
			return fail("bad_file")
		}
		files[f.Path] = true
	}
	if LooksLikeSecret(a.Diff) {
		return fail("looks_like_secret")
	}
	for p := range files {
		if LooksLikeSecret(p) {
			return fail("looks_like_secret")
		}
	}
	// The opinion: the same strict parse as a model answer (exact keys, no
	// trailing data, limits), without "analysis" (docs/41: orchd drops it).
	op, ok := parsePostedOpinion(string(a.Opinion))
	if !ok {
		return fail("bad_review")
	}
	lock := s.reviewLocks[a.Reviewer] // claude or codex: checked above
	select {
	case lock <- struct{}{}:
		defer func() { <-lock }()
	case <-ctx.Done():
		return fail("upstream_error")
	}
	ra := reviewArgs{Repo: a.Repo, Task: a.Task, IID: a.IID, Head: a.Head, Diff: a.Diff, Truncated: a.Truncated, OmittedFiles: a.OmittedFiles, Files: a.Files, Request: a.Request}
	tgt, oe := s.reviewTargetFor(ctx, row, ra, files)
	if oe != nil {
		return nil, oe
	}
	tgt.reviewer = a.Reviewer
	if oe := tgt.check(ctx); oe != nil {
		return nil, oe
	}
	if !s.State.ReviewMR.Allow() {
		return fail("rate_limited")
	}
	return s.postReview(ctx, tgt, op)
}
