package broker

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strconv"
	"strings"
)

// post_notice (docs/46 V-D6): after a `/orch revise` command orchd tells the
// parent PR, in a FIXED sentence that carries only numbers, that the follow-up
// task started (kind "started", ref = the new task) or that its PR exists
// (kind "pr", ref = the new PR number). Nothing orchd sends becomes text other
// than those numbers: no instruction, no author, no free text. The flow is
// review_mr's: a provider-linked row only, the parent PR read live (ours, the
// same number and head), the comments searched for the notice marker (one
// notice per task, kind and ref), one comment POST. The provider calls are the
// same three review_mr makes (pull list, comment list, comment POST).

const (
	noticeKindStarted = "started"
	noticeKindPR      = "pr"

	// defaultPostNoticePerHour is limits.post_notice_per_hour when absent.
	defaultPostNoticePerHour = 120

	// noticeMarkerPrefix starts every notice's first line (isOrchComment).
	noticeMarkerPrefix = "<!-- orch-notice "
)

type postNoticeArgs struct {
	Repo string `json:"repo"`
	Task int64  `json:"task"`
	IID  int64  `json:"iid"`
	Head string `json:"head"`
	Kind string `json:"kind"`
	Ref  int64  `json:"ref"`
}

var postNoticeKeys = []string{"repo", "task", "iid", "head", "kind", "ref"}

// decodePostNoticeArgs is strict: one object, exactly the six keys, no
// trailing data.
func decodePostNoticeArgs(raw json.RawMessage) (postNoticeArgs, bool) {
	var a postNoticeArgs
	top, ok := exactObjectKeys(raw, postNoticeKeys)
	if !ok || len(top) != len(postNoticeKeys) {
		return a, false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&a) != nil {
		return a, false
	}
	_, err := dec.Token()
	return a, err == io.EOF
}

// noticeMarker is the first line of a notice and what the duplicate check
// looks for.
func noticeMarker(task int64, kind string, ref int64) string {
	return noticeMarkerPrefix + "task:" + strconv.FormatInt(task, 10) + " kind:" + kind + " ref:" + strconv.FormatInt(ref, 10) + " -->"
}

// noticeBody is the whole comment: the marker and one fixed sentence. The
// reference in the pr sentence is intended: GitHub links "#N" to the new PR and
// GitLab links "!N" to the new MR (a GitLab "#N" would name an issue), so the
// words and the mark follow the provider kind (mrNoun).
func noticeBody(task int64, kind string, ref int64, provKind string) (string, bool) {
	n := strconv.FormatInt(ref, 10)
	noun, mark := mrNoun(provKind), "#"
	if provKind == "gitlab" {
		mark = "!"
	}
	var line string
	switch kind {
	case noticeKindStarted:
		line = "후속 작업 " + n + "번이 시작되었습니다. 완료되면 새 " + noun + "이 만들어집니다."
	case noticeKindPR:
		line = "후속 " + noun + " " + mark + n + "이 만들어졌습니다. 이 " + noun + "은 필요하면 직접 닫아 주세요."
	default:
		return "", false
	}
	return noCommandLines(noticeMarker(task, kind, ref) + "\n" + line), true
}

func (s *Server) postNoticeHandler(ctx context.Context, raw json.RawMessage) (any, *OpError) {
	a, ok := decodePostNoticeArgs(raw)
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
	if a.Task < 1 || a.Task > maxTaskNumber || !validIID(a.IID) || !mrHeadRE.MatchString(a.Head) ||
		!validIID(a.Ref) {
		return fail("bad_request")
	}
	body, ok := noticeBody(a.Task, a.Kind, a.Ref, s.providerKindOfRow(row))
	if !ok {
		return fail("bad_request")
	}
	if !s.State.PostNotice.Allow() {
		return fail("rate_limited")
	}
	// One check+post at a time: two requests for the same notice must not
	// both see "no comment yet" and post twice.
	select {
	case s.noticeLock <- struct{}{}:
		defer func() { <-s.noticeLock }()
	case <-ctx.Done():
		return fail("upstream_error")
	}
	tgt, oe := s.reviewTargetFor(ctx, row, reviewArgs{Repo: a.Repo, Task: a.Task, IID: a.IID, Head: a.Head}, nil)
	if oe != nil {
		return nil, oe
	}
	// The parent PR live: open (else pr_closed: the notice is skipped), the
	// same number and head. A notice does not need the PR to still be a Draft
	// (a person may have marked it ready; it is still orch's PR).
	st, found, err := tgt.rp.OpenPRState(ctx, tgt.repo, tgt.branch, tgt.base)
	if err != nil {
		_, oe := providerMRFail(err)
		return nil, oe
	}
	if !found {
		return fail("pr_closed")
	}
	if st.IID != a.IID || st.Head != a.Head {
		return fail("pr_mismatch")
	}
	bodies, err := tgt.rp.CommentBodies(ctx, tgt.repo, a.IID)
	if err != nil {
		_, oe := providerMRFail(err)
		return nil, oe
	}
	marker := noticeMarker(a.Task, a.Kind, a.Ref)
	for _, b := range bodies {
		first, _, _ := strings.Cut(b, "\n")
		if strings.TrimSuffix(first, "\r") == marker {
			return fail("already_posted")
		}
	}
	if err := tgt.rp.PostComment(ctx, tgt.repo, a.IID, body); err != nil {
		return providerMRFail(err)
	}
	return map[string]any{"posted": true}, nil
}
