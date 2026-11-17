package api

import (
	"context"
	"errors"
	"net/http"

	"aigate/internal/orch/store"
)

// The internal submitter (docs/46 V-D4): orchd itself creates a task for a
// `/orch revise` PR comment. It goes through exactly what POST /tasks goes
// through: admitSubmit (validate: agent, class and the policy's class list,
// prompt, allowed repo roots, git top level, baseRe and the base resolved to a
// commit; then the removal guard), createTask (the per-actor and total queue
// limits, in the inserting transaction) and onSubmitted (the task_submitted
// ledger event). The actor comes from ctx (store.WithActor), so the comment's
// tasks have their own per-actor queue limit. Nothing here logs or returns
// any text of the request: only an id or a fixed code.

// Internal submit codes.
const (
	internalQueueFull = "queue_full"
	internalInvalid   = "invalid"
	internalFailed    = "failed"
)

// submitInternal creates t (repo, base, prompt, class and agent are used)
// and returns its id, or 0 and a fixed code.
func (h *handler) submitInternal(ctx context.Context, t store.Task) (int64, string) {
	req := submitRequest{Repo: t.Repo, Base: t.Base, Prompt: t.Prompt, Class: t.Class, Agent: t.Agent}
	task, release, err := h.admitSubmit(req)
	if err != nil {
		return 0, internalCode(err)
	}
	defer release()
	id, err := h.createTask(ctx, task)
	if err != nil {
		return 0, internalCode(err)
	}
	if h.onSubmitted != nil {
		task.ID = id
		h.onSubmitted(ctx, task)
	}
	return id, ""
}

// cancelInternal cancels a task the internal submitter just created (its
// parent link or ledger record could not be written).
func (h *handler) cancelInternal(ctx context.Context, id int64) error {
	return h.m.Cancel(ctx, id)
}

// internalCode maps a refusal to its fixed code: a full queue, a request the
// shared checks refused (any 4xx: bad request, unknown class, outside the
// allowed roots, repository being removed), or anything else.
func internalCode(err error) string {
	var he *httpError
	switch {
	case errors.As(err, &he) && he.v1Code == "queue_full":
		return internalQueueFull
	case errors.As(err, &he) && he.code >= http.StatusBadRequest && he.code < http.StatusInternalServerError:
		return internalInvalid
	}
	return internalFailed
}
