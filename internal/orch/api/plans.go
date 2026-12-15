package api

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"regexp"
	"strconv"
	"time"
	"unicode/utf8"

	"aigate/internal/gate"
	"aigate/internal/ledger"
	"aigate/internal/orch/broker"
	"aigate/internal/orch/plan"
	"aigate/internal/orch/policy"
	"aigate/internal/orch/store"
	"aigate/internal/plandoc"
)

// The plan endpoints (docs/71, docs/72 P1): a plan document is drafted by the
// planning AI, edited and re-drafted by the user in rounds, and approved once.
// Nothing here runs a slice (that is P2). Every state change is a conditional
// store update, so a second browser tab cannot start a second paid round; every
// error is a fixed sentence; content never reaches the ledger.

const (
	// PlanWritePerActorMinute bounds the writes that cost no AI call (edit,
	// approve, unapprove, cancel); AI calls share the refine bucket.
	PlanWritePerActorMinute = 30
	// planStaleDrafting is how long a plan may sit in drafting before a read
	// settles it (orchd died during the AI call).
	planStaleDrafting      = 5 * time.Minute
	maxPlanListRequirement = 100
)

var (
	errPlanDisabled    = apiErr(http.StatusForbidden, "plan_disabled", "계획 기능이 꺼져 있습니다. 관리자가 정책에서 plan을 허용해야 합니다")
	errPlanNotFound    = apiErr(http.StatusNotFound, "plan_not_found", "계획서를 찾을 수 없습니다")
	errPlanLockedSlice = apiErr(http.StatusConflict, "plan_locked_slice", "이미 진행된 조각은 바꾸거나 지울 수 없습니다. 아직 시작하지 않은 조각만 수정하세요")
	errSliceNotFound   = apiErr(http.StatusNotFound, "slice_not_found", "조각을 찾을 수 없습니다")
	errPlanState       = apiErr(http.StatusConflict, "plan_state", "지금 상태에서는 할 수 없는 동작입니다. 화면을 새로 고쳐 확인하세요")
	errPlanRoundLimit  = apiErr(http.StatusConflict, "plan_round_limit", "다듬기는 최대 6번까지 할 수 있습니다")
	errPlanCap         = apiErr(http.StatusConflict, "plan_cap", "끝나지 않은 계획서가 너무 많습니다(30개). 쓰지 않는 것을 취소하세요")
	errPlanBadEdit     = apiErr(http.StatusBadRequest, "bad_request", "수정 내용이 올바르지 않습니다(없는 항목, 너무 긴 글, 순환하는 선행 관계 등)")
	errPlanBadParams   = apiErr(http.StatusBadRequest, "bad_request", "계획서 설정(class, agent, branch)이 올바르지 않습니다")
	errPlanNotReady    = apiErr(http.StatusConflict, "plan_not_ready", "조각이 없는 계획서는 승인할 수 없습니다")
	errPlanRate        = apiErr(http.StatusTooManyRequests, "plan_rate_limited", "계획서 변경이 너무 잦습니다. 잠시 후 다시 시도하세요")
)

var (
	planIDRe     = regexp.MustCompile(`^p_[0-9a-f]{16}$`)
	planClassRe  = regexp.MustCompile(`^[a-z][a-z0-9-]{0,39}$`)
	planBranchRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,99}$`)
)

type planSliceView struct {
	ID        string   `json:"id"`
	Title     string   `json:"title"`
	Ord       int      `json:"ord"`
	DependsOn []string `json:"depends_on"`
	EstFiles  int      `json:"est_files"`
	EstLines  int      `json:"est_lines"`
	Large     bool     `json:"large"`
	State     string   `json:"state"`
	// docs/75: where the slice stands in the chain (numbers only).
	TaskID   int64 `json:"task_id"`
	PRIID    int64 `json:"pr_iid"`
	Attempts int   `json:"attempts"`
	// AutoMerge is the fixed code auto merge ended with for the slice's task (docs/79), empty when it did not run.
	AutoMerge string `json:"auto_merge,omitempty"`
}

type planEventView struct {
	At     string `json:"at"`
	Kind   string `json:"kind"`
	Actor  string `json:"actor"`
	Detail string `json:"detail"`
}

type planView struct {
	ID           string       `json:"id"`
	Project      string       `json:"project"`
	Branch       string       `json:"branch"`
	Class        string       `json:"class"`
	Agent        string       `json:"agent"`
	Requirement  string       `json:"requirement"`
	State        string       `json:"state"`
	AIMode       string       `json:"ai_mode"`
	Round        int          `json:"round"`
	MaxRounds    int          `json:"max_rounds"`
	Doc          *plandoc.Doc `json:"doc"`
	ApprovedHash string       `json:"approved_hash"`
	// docs/75: why a paused plan is paused (fixed codes) and since when a slice has waited for its merge.
	PausedReason   string          `json:"paused_reason"`
	PausedKind     string          `json:"paused_kind"`
	MergeWaitSince string          `json:"merge_wait_since"`
	Slices         []planSliceView `json:"slices"`
	Events         []planEventView `json:"events"`
	CreatedAt      string          `json:"created_at"`
	UpdatedAt      string          `json:"updated_at"`
	// docs/77: the creator, the caller's role, and (owner only) who it is shared with.
	Owner  string          `json:"owner"`
	MyRole string          `json:"my_role"`
	Shares []planShareView `json:"shares,omitempty"`
}

// planShareView is one share as the owner sees it.
type planShareView struct {
	Principal string `json:"principal"`
	Role      string `json:"role"`
	GrantedBy string `json:"granted_by"`
	At        string `json:"at"`
}

type planListItem struct {
	// docs/77: who made it and what the caller may do with it (owner, editor, viewer).
	Owner       string `json:"owner"`
	Role        string `json:"role"`
	ID          string `json:"id"`
	Project     string `json:"project"`
	Requirement string `json:"requirement"`
	State       string `json:"state"`
	Round       int    `json:"round"`
	UpdatedAt   string `json:"updated_at"`
	// docs/75: slices finished (merged or skipped) out of all; 0 and 0 before approval.
	SlicesDone  int `json:"slices_done"`
	SlicesTotal int `json:"slices_total"`
}

func (h *handler) planEnabled() bool {
	if h.policy == nil {
		return false
	}
	for _, k := range h.policy().Allowlist {
		if k == "plan" {
			return true
		}
	}
	return false
}

// plannerFor returns the injected planner, else the API planner over the broker
// (nil when there is no broker).
func (h *handler) plannerFor() plan.Planner {
	if h.planner != nil {
		return h.planner
	}
	if h.broker == nil || h.broker.Socket == "" {
		return nil
	}
	return plan.NewAPIPlanner(h.broker)
}

func newPlanID() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "p_" + hex.EncodeToString(b[:]), nil
}

func decodeDoc(p store.Plan) (*plandoc.Doc, error) {
	if p.Doc == "" {
		return nil, nil
	}
	var d plandoc.Doc
	if err := json.Unmarshal([]byte(p.Doc), &d); err != nil {
		return nil, err
	}
	return &d, nil
}

func encodeDoc(d plandoc.Doc) (string, error) {
	b, err := json.Marshal(d)
	return string(b), err
}

// autoMergeCodeRe is the shape of the fixed codes auto merge records; anything else is never shown.
var autoMergeCodeRe = regexp.MustCompile(`^[a-z_]{1,32}$`)

func (h *handler) viewOf(ctx context.Context, p store.Plan, sl []store.PlanSlice, role string) (planView, error) {
	doc, err := decodeDoc(p)
	if err != nil {
		return planView{}, err
	}
	v := planView{ID: p.ID, Project: p.Project, Branch: p.Branch, Class: p.Class, Agent: p.Agent, Requirement: p.Requirement,
		State: p.State, AIMode: p.AIMode, Round: p.Round, MaxRounds: plandoc.MaxRounds, Doc: doc, ApprovedHash: p.ApprovedHash,
		Slices: []planSliceView{}, Events: []planEventView{},
		CreatedAt: p.CreatedAt.Format(time.RFC3339), UpdatedAt: p.UpdatedAt.Format(time.RFC3339), Owner: p.Owner, MyRole: role}
	v.PausedReason, v.PausedKind = p.PausedReason, p.PausedKind
	if !p.MergeWaitSince.IsZero() {
		v.MergeWaitSince = p.MergeWaitSince.Format(time.RFC3339)
	}
	if p.ApprovedHash != "" {
		for _, s := range sl {
			var deps []string
			_ = json.Unmarshal([]byte(s.DependsOn), &deps)
			if deps == nil {
				deps = []string{}
			}
			tid, _ := strconv.ParseInt(s.TaskID, 10, 64)
			v.Slices = append(v.Slices, planSliceView{ID: s.SliceID, Title: s.Title, Ord: s.Ord, DependsOn: deps,
				EstFiles: s.EstFiles, EstLines: s.EstLines, Large: s.Large, State: s.State,
				TaskID: tid, PRIID: s.PRIID, Attempts: s.Attempts})
		}
		var ids []int64
		for _, s := range v.Slices {
			if s.TaskID > 0 {
				ids = append(ids, s.TaskID)
			}
		}
		codes, err := h.st.AutoMergeCodes(ctx, ids)
		if err != nil {
			return planView{}, err
		}
		for i := range v.Slices {
			if c := codes[v.Slices[i].TaskID]; autoMergeCodeRe.MatchString(c) {
				v.Slices[i].AutoMerge = c
			}
		}
	}
	evs, err := h.st.PlanEvents(ctx, p.Owner, p.ID)
	if err != nil {
		return planView{}, err
	}
	for _, e := range evs {
		v.Events = append(v.Events, planEventView{At: e.At.Format(time.RFC3339), Kind: e.Kind, Actor: e.Actor, Detail: e.Detail})
	}
	if role == store.RoleOwner {
		shares, err := h.st.ListShares(ctx, p.Owner, p.ID)
		if err != nil {
			return planView{}, err
		}
		for _, x := range shares {
			v.Shares = append(v.Shares, planShareView{Principal: x.Principal, Role: x.Role, GrantedBy: x.GrantedBy, At: x.At.Format(time.RFC3339)})
		}
	}
	return v, nil
}

// planNeed is the least role an endpoint accepts: viewer reads, editor also edits, owner does everything.
type planNeed int

const (
	needViewer planNeed = iota
	needEditor
	needApprover
	needOwner
)

var errPlanForbidden = apiErr(http.StatusForbidden, "plan_forbidden", "이 계획서에서는 할 수 없는 동작입니다. 만든 사람이 권한을 바꿔야 합니다")

func roleAllows(role string, need planNeed) bool {
	switch need {
	case needViewer:
		return true
	case needEditor:
		return role == store.RoleOwner || role == store.ShareEditor || role == store.ShareApprover
	case needApprover:
		return role == store.RoleOwner || role == store.ShareApprover
	}
	return role == store.RoleOwner
}

// loadPlanAccess is the front of every per-plan endpoint: the feature is on, the id is well formed, stale drafting
// plans are settled, and the plan is the caller's or shared with the caller (anything else is the same 404). A
// caller whose role is below need gets 403 plan_forbidden. It returns the plan, its slices, the caller's actor
// and the caller's role.
func (h *handler) loadPlanAccess(w http.ResponseWriter, r *http.Request, need planNeed) (store.Plan, []store.PlanSlice, string, string, bool) {
	if !h.planEnabled() {
		writeErr(w, errPlanDisabled)
		return store.Plan{}, nil, "", "", false
	}
	actor := store.ActorFrom(r.Context())
	id := r.PathValue("id")
	if !planIDRe.MatchString(id) {
		writeErr(w, errPlanNotFound)
		return store.Plan{}, nil, "", "", false
	}
	if _, err := h.st.SweepStaleDrafting(r.Context(), planStaleDrafting); err != nil {
		log.Printf("orchd: plan sweep failed")
	}
	p, sl, role, err := h.st.PlanAccess(r.Context(), id, actor)
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, errPlanNotFound)
		return store.Plan{}, nil, "", "", false
	}
	if err != nil {
		writeErr(w, err)
		return store.Plan{}, nil, "", "", false
	}
	if !roleAllows(role, need) {
		writeErr(w, errPlanForbidden)
		return store.Plan{}, nil, "", "", false
	}
	return p, sl, actor, role, true
}

// loadPlanApprover is loadPlanAccess for the endpoints an approver may call too (approve, unapprove, start, pause,
// resume, retry, skip); the returned string is the caller, which is not always the plan's owner.
func (h *handler) loadPlanApprover(w http.ResponseWriter, r *http.Request) (store.Plan, []store.PlanSlice, string, bool) {
	p, sl, actor, _, ok := h.loadPlanAccess(w, r, needApprover)
	return p, sl, actor, ok
}

// loadPlan is loadPlanAccess for the endpoints only the owner may call; the returned string is the owner.
func (h *handler) loadPlan(w http.ResponseWriter, r *http.Request) (store.Plan, []store.PlanSlice, string, bool) {
	p, sl, actor, _, ok := h.loadPlanAccess(w, r, needOwner)
	return p, sl, actor, ok
}

// writeView writes the plan as the actor sees it (the actor's role decides what the view carries).
func (h *handler) writeView(w http.ResponseWriter, ctx context.Context, actor, id string) {
	p, sl, role, err := h.st.PlanAccess(ctx, id, actor)
	if err != nil {
		writeErr(w, err)
		return
	}
	v, err := h.viewOf(ctx, p, sl, role)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (h *handler) planWriteSlot(w http.ResponseWriter, owner string) bool {
	if !h.planWriteLimit.take(owner, h.clock()) {
		writeErr(w, errPlanRate)
		return false
	}
	return true
}

// planList is GET /api/v1/plans: whether the feature is on and the caller's plans.
func (h *handler) planList(w http.ResponseWriter, r *http.Request) {
	out := struct {
		Enabled bool           `json:"enabled"`
		Plans   []planListItem `json:"plans"`
	}{Plans: []planListItem{}}
	if !h.planEnabled() {
		writeJSON(w, http.StatusOK, out)
		return
	}
	out.Enabled = true
	if _, err := h.st.SweepStaleDrafting(r.Context(), planStaleDrafting); err != nil {
		log.Printf("orchd: plan sweep failed")
	}
	ps, err := h.st.ListVisiblePlans(r.Context(), store.ActorFrom(r.Context()))
	if err != nil {
		writeErr(w, err)
		return
	}
	counts, err := h.st.SliceCountsVisible(r.Context(), store.ActorFrom(r.Context()))
	if err != nil {
		writeErr(w, err)
		return
	}
	for _, p := range ps {
		req := p.Requirement
		if utf8.RuneCountInString(req) > maxPlanListRequirement {
			req = string([]rune(req)[:maxPlanListRequirement])
		}
		out.Plans = append(out.Plans, planListItem{Owner: p.Owner, Role: p.Role, ID: p.ID, Project: p.Project, Requirement: req, State: p.State, Round: p.Round,
			UpdatedAt: p.UpdatedAt.Format(time.RFC3339), SlicesDone: counts[p.ID][0], SlicesTotal: counts[p.ID][1]})
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *handler) planGet(w http.ResponseWriter, r *http.Request) {
	p, sl, _, role, ok := h.loadPlanAccess(w, r, needViewer)
	if !ok {
		return
	}
	v, err := h.viewOf(r.Context(), p, sl, role)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

type planCreateRequest struct {
	Project     string `json:"project"`
	Text        string `json:"text"`
	SelectionID string `json:"selection_id"`
	Class       string `json:"class"`
	Agent       string `json:"agent"`
	Branch      string `json:"branch"`
}

// planErr turns a planner failure into a fixed error.
func planErr(err error) *httpError {
	var oe *broker.OpError
	switch {
	case errors.As(err, &oe):
		return brokerError(oe)
	case errors.Is(err, plan.ErrBadPlan):
		return errRefineBadPlan
	}
	return errRefineUpstream
}

func (h *handler) planEvent(ctx context.Context, owner, id, kind, detail string) {
	if err := h.st.AppendPlanEvent(ctx, store.PlanEvent{PlanID: id, Kind: kind, Actor: owner, Detail: detail}); err != nil {
		log.Printf("orchd: plan event not stored")
	}
}

// recordPlan appends the plan ledger event: who, which plan, the state change,
// the round, the token usage and the outcome. Never a requirement, a note or a
// document.
func (h *handler) recordPlan(actor, id, from, to string, round int, u plan.Usage, ok bool) {
	home, err := gate.Home(h.grants.Home)
	if err != nil {
		log.Printf("orchd: plan not recorded in the ledger: home unknown")
		return
	}
	err = ledger.Append(policy.OrchLedgerPath(home), "plan", policy.OrchRepo, map[string]any{
		"actor": actor, "plan": id, "from": from, "to": to, "round": round,
		"input_tokens": u.InputTokens, "output_tokens": u.OutputTokens, "ok": ok,
	}, h.clock().UTC())
	if err != nil {
		log.Printf("orchd: plan not recorded in the ledger")
	}
}

// planCreate is POST /api/v1/plans: a new plan for a project, drafted at once
// from the previewed selection.
func (h *handler) planCreate(w http.ResponseWriter, r *http.Request) {
	if !h.planEnabled() {
		writeErr(w, errPlanDisabled)
		return
	}
	var req planCreateRequest
	if err := decodeRefineBody(w, r, &req); err != nil {
		writeErr(w, err)
		return
	}
	text, err := refineText(req.Text)
	if err != nil {
		writeErr(w, err)
		return
	}
	planner := h.plannerFor()
	if planner == nil {
		writeErr(w, errBrokerUnavailable)
		return
	}
	class, agent, branch := req.Class, req.Agent, req.Branch
	if class == "" {
		class = "registered"
	}
	if agent == "" {
		agent = "claude"
	}
	if branch == "" {
		branch = "main"
	}
	if !planClassRe.MatchString(class) || (agent != "claude" && agent != "codex") || !planBranchRe.MatchString(branch) {
		writeErr(w, errPlanBadParams)
		return
	}
	ctx := r.Context()
	repo, err := h.refineRepo(ctx, req.Project)
	if err != nil {
		writeErr(w, err)
		return
	}
	actor := store.ActorFrom(ctx)
	sel, _, _, err := h.heldSelection(ctx, actor, repo, req.SelectionID, text)
	if err != nil {
		writeErr(w, err)
		return
	}
	slotAt := h.clock()
	if !h.refineLimit.take(actor, slotAt) {
		writeErr(w, errRefineRateLimited)
		return
	}
	id, err := newPlanID()
	if err != nil {
		h.refineLimit.refund(actor, slotAt)
		writeErr(w, err)
		return
	}
	err = h.st.CreatePlan(ctx, store.Plan{ID: id, Owner: actor, Project: repo, Branch: branch, Class: class, Agent: agent,
		Requirement: text, State: store.PlanDrafting, AIMode: planner.Mode()})
	if errors.Is(err, store.ErrPlanCap) {
		h.refineLimit.refund(actor, slotAt)
		writeErr(w, errPlanCap)
		return
	}
	if err != nil {
		h.refineLimit.refund(actor, slotAt)
		writeErr(w, err)
		return
	}
	// From here the AI call is paid for: the rest runs to the end even if the browser leaves (the console aborts
	// its fetch on navigation), or the result would be dropped and the plan left in drafting.
	ctx = context.WithoutCancel(ctx)
	h.planEvent(ctx, actor, id, "create", "drafting")
	files := make([]plan.File, len(sel.Contents))
	for i, f := range sel.Contents {
		files[i] = plan.File{Path: f.Path, Content: f.Content}
	}
	// The call goes on even if the browser goes away (see refinePlan).
	doc, usage, perr := planner.Plan(ctx, plan.Input{Repo: repo, Requirement: text, Selection: req.SelectionID, Files: files})
	if perr == nil {
		if enc, eerr := encodeDoc(doc); eerr == nil {
			perr = h.st.TransitionPlan(ctx, actor, id, store.PlanDrafting, store.PlanReviewing, func(p *store.Plan) { p.Doc = enc })
			if perr == nil {
				h.planEvent(ctx, actor, id, "draft", "drafting->reviewing")
				h.recordPlan(actor, id, store.PlanDrafting, store.PlanReviewing, 0, usage, true)
				h.writeView(w, ctx, actor, id)
				return
			}
		} else {
			perr = eerr
		}
	}
	var oe *broker.OpError
	if errors.As(perr, &oe) && slotRefundable(oe) {
		h.refineLimit.refund(actor, slotAt)
	}
	_ = h.st.TransitionPlan(ctx, actor, id, store.PlanDrafting, store.PlanDraftFailed, nil)
	h.planEvent(ctx, actor, id, "draft", "drafting->draft_failed")
	h.recordPlan(actor, id, store.PlanDrafting, store.PlanDraftFailed, 0, usage, false)
	writeErr(w, planErr(perr))
}

// planEdits are the user's changes to a document: only the fields a user may
// touch. Absent fields stay as they are.
type planEdits struct {
	Items []struct {
		ID          string  `json:"id"`
		Title       *string `json:"title"`
		Description *string `json:"description"`
		Checked     *bool   `json:"checked"`
		Comment     *string `json:"comment"`
	} `json:"items"`
	Questions []struct {
		ID     string  `json:"id"`
		Answer *string `json:"answer"`
	} `json:"questions"`
	Slices []struct {
		ID          string    `json:"id"`
		Title       *string   `json:"title"`
		Instruction *string   `json:"instruction"`
		DependsOn   *[]string `json:"depends_on"`
		Notes       *string   `json:"notes"`
	} `json:"slices"`
	OutOfScope *[]string `json:"out_of_scope"`
}

// applyEdits changes doc in place; an unknown id or a result that breaks a
// document bound (including a dependency cycle) is errPlanBadEdit. Changing the
// words of an item or a slice marks it edited, so a later AI round cannot undo it.
func applyEdits(doc *plandoc.Doc, e *planEdits) error {
	if e == nil {
		return nil
	}
	for _, x := range e.Items {
		var it *plandoc.Item
		for i := range doc.Items {
			if doc.Items[i].ID == x.ID {
				it = &doc.Items[i]
			}
		}
		if it == nil {
			return errPlanBadEdit
		}
		if x.Title != nil && *x.Title != it.Title {
			it.Title, it.Edited = *x.Title, true
		}
		if x.Description != nil && *x.Description != it.Description {
			it.Description, it.Edited = *x.Description, true
		}
		if x.Checked != nil {
			it.Checked = *x.Checked
		}
		if x.Comment != nil {
			it.Comment = *x.Comment
		}
	}
	for _, x := range e.Questions {
		var q *plandoc.Question
		for i := range doc.Questions {
			if doc.Questions[i].ID == x.ID {
				q = &doc.Questions[i]
			}
		}
		if q == nil {
			return errPlanBadEdit
		}
		if x.Answer != nil {
			q.Answer = *x.Answer
		}
	}
	for _, x := range e.Slices {
		var s *plandoc.Slice
		for i := range doc.Slices {
			if doc.Slices[i].ID == x.ID {
				s = &doc.Slices[i]
			}
		}
		if s == nil {
			return errPlanBadEdit
		}
		if x.Title != nil && *x.Title != s.Title {
			s.Title, s.Edited = *x.Title, true
		}
		if x.Instruction != nil && *x.Instruction != s.Instruction {
			s.Instruction, s.Edited = *x.Instruction, true
		}
		if x.DependsOn != nil {
			s.DependsOn, s.Edited = append([]string{}, *x.DependsOn...), true
		}
		if x.Notes != nil && *x.Notes != s.Notes {
			s.Notes, s.Edited = *x.Notes, true
		}
	}
	if e.OutOfScope != nil {
		doc.OutOfScope = append([]string{}, *e.OutOfScope...)
	}
	if plandoc.ValidateDoc(*doc, nil) != nil {
		return errPlanBadEdit
	}
	return nil
}

type planRoundRequest struct {
	SelectionID string     `json:"selection_id"`
	Edits       *planEdits `json:"edits"`
	Note        string     `json:"note"`
}

// planRound is POST /api/v1/plans/{id}/round: the user's edits and answers are
// saved, the planning AI rewrites the document, and the user's work is put back
// over the rewrite. Moving to drafting is the lock: a second request for the
// same plan is refused before it can start another paid call.
func (h *handler) planRound(w http.ResponseWriter, r *http.Request) {
	p, _, actor, _, ok := h.loadPlanAccess(w, r, needEditor)
	if !ok {
		return
	}
	var req planRoundRequest
	if err := decodeRefineBody(w, r, &req); err != nil {
		writeErr(w, err)
		return
	}
	if p.State != store.PlanReviewing {
		writeErr(w, errPlanState)
		return
	}
	if p.Round >= plandoc.MaxRounds {
		writeErr(w, errPlanRoundLimit)
		return
	}
	planner := h.plannerFor()
	if planner == nil {
		writeErr(w, errBrokerUnavailable)
		return
	}
	doc, err := decodeDoc(p)
	if err != nil || doc == nil {
		writeErr(w, errPlanState)
		return
	}
	if err := applyEdits(doc, req.Edits); err != nil {
		writeErr(w, err)
		return
	}
	if plandoc.CheckText(req.Note, 500) != nil {
		writeErr(w, errPlanBadEdit)
		return
	}
	ctx := r.Context()
	sel, _, _, err := h.heldSelection(ctx, actor, p.Project, req.SelectionID, p.Requirement)
	if err != nil {
		writeErr(w, err)
		return
	}
	slotAt := h.clock()
	if !h.refineLimit.take(actor, slotAt) {
		writeErr(w, errRefineRateLimited)
		return
	}
	saved, err := encodeDoc(*doc)
	if err != nil {
		h.refineLimit.refund(actor, slotAt)
		writeErr(w, err)
		return
	}
	switch err := h.st.TransitionPlanIfDoc(ctx, p.Owner, p.ID, store.PlanReviewing, store.PlanDrafting, p.Doc, func(x *store.Plan) { x.Doc = saved }); {
	case errors.Is(err, store.ErrPlanState):
		h.refineLimit.refund(actor, slotAt) // another request got there first: no call, no cost
		writeErr(w, errPlanState)
		return
	case err != nil:
		h.refineLimit.refund(actor, slotAt)
		writeErr(w, err)
		return
	}
	ctx = context.WithoutCancel(ctx) // the lock is held and the call is paid for: finish even if the browser leaves
	var answers []plandoc.Answer
	for _, q := range doc.Questions {
		if q.Answer != "" {
			answers = append(answers, plandoc.Answer{ID: q.ID, Text: q.Answer})
		}
	}
	files := make([]plan.File, len(sel.Contents))
	for i, f := range sel.Contents {
		files[i] = plan.File{Path: f.Path, Content: f.Content}
	}
	next, usage, perr := planner.Plan(ctx, plan.Input{Repo: p.Project, Requirement: p.Requirement,
		Selection: req.SelectionID, Files: files, Prior: doc, Answers: answers, Note: req.Note})
	if perr == nil {
		merged := plandoc.MergeUserEdits(*doc, next)
		if verr := plandoc.ValidateDoc(merged, nil); verr != nil {
			perr = plan.ErrBadPlan
		} else if enc, eerr := encodeDoc(merged); eerr != nil {
			perr = eerr
		} else {
			round := p.Round + 1
			if terr := h.st.TransitionPlan(ctx, p.Owner, p.ID, store.PlanDrafting, store.PlanReviewing, func(x *store.Plan) { x.Doc, x.Round = enc, round }); terr != nil {
				perr = terr
			} else {
				h.planEvent(ctx, actor, p.ID, "round", "drafting->reviewing")
				h.recordPlan(actor, p.ID, store.PlanDrafting, store.PlanReviewing, round, usage, true)
				h.writeView(w, ctx, actor, p.ID)
				return
			}
		}
	}
	// A failed round does not use up a round: the plan goes back to reviewing with the user's edits kept.
	var oe *broker.OpError
	if errors.As(perr, &oe) && slotRefundable(oe) {
		h.refineLimit.refund(actor, slotAt)
	}
	_ = h.st.TransitionPlan(ctx, p.Owner, p.ID, store.PlanDrafting, store.PlanReviewing, nil)
	h.planEvent(ctx, actor, p.ID, "round", "drafting->reviewing (failed)")
	h.recordPlan(actor, p.ID, store.PlanDrafting, store.PlanReviewing, p.Round, usage, false)
	writeErr(w, planErr(perr))
}

type planEditRequest struct {
	Edits *planEdits `json:"edits"`
}

// planEdit is PUT /api/v1/plans/{id}/doc: the user's edits without an AI call.
func (h *handler) planEdit(w http.ResponseWriter, r *http.Request) {
	p, _, actor, _, ok := h.loadPlanAccess(w, r, needEditor)
	if !ok {
		return
	}
	var req planEditRequest
	if err := decodeRefineBody(w, r, &req); err != nil {
		writeErr(w, err)
		return
	}
	if !h.planWriteSlot(w, actor) {
		return
	}
	if p.State != store.PlanReviewing {
		writeErr(w, errPlanState)
		return
	}
	doc, err := decodeDoc(p)
	if err != nil || doc == nil {
		writeErr(w, errPlanState)
		return
	}
	if err := applyEdits(doc, req.Edits); err != nil {
		writeErr(w, err)
		return
	}
	enc, err := encodeDoc(*doc)
	if err != nil {
		writeErr(w, err)
		return
	}
	// an edit, not a state change: from and to are the same state
	switch err := h.st.TransitionPlanIfDoc(r.Context(), p.Owner, p.ID, store.PlanReviewing, store.PlanReviewing, p.Doc, func(x *store.Plan) { x.Doc = enc }); {
	case errors.Is(err, store.ErrPlanState):
		writeErr(w, errPlanState)
		return
	case err != nil:
		writeErr(w, err)
		return
	}
	h.planEvent(r.Context(), actor, p.ID, "edit", "reviewing")
	h.writeView(w, r.Context(), actor, p.ID)
}

func hashText(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// planApprove is POST /api/v1/plans/{id}/approve: the slice list is fixed (in
// execution order) and its hash recorded; the plan is then read-only until it is unapproved.
func (h *handler) planApprove(w http.ResponseWriter, r *http.Request) {
	p, old, actor, ok := h.loadPlanApprover(w, r)
	if !ok {
		return
	}
	if !h.planWriteSlot(w, actor) {
		return
	}
	if p.State != store.PlanReviewing {
		writeErr(w, errPlanState)
		return
	}
	doc, err := decodeDoc(p)
	if err != nil || doc == nil || plandoc.ValidateDoc(*doc, nil) != nil {
		writeErr(w, errPlanState)
		return
	}
	if len(doc.Slices) == 0 {
		writeErr(w, errPlanNotReady)
		return
	}
	order, err := plandoc.TopoOrder(*doc)
	if err != nil {
		writeErr(w, errPlanBadEdit)
		return
	}
	large := map[string]bool{}
	for _, id := range plandoc.MarkLarge(*doc) {
		large[id] = true
	}
	byID := map[string]plandoc.Slice{}
	for _, s := range doc.Slices {
		byID[s.ID] = s
	}
	rows := make([]store.PlanSlice, 0, len(order))
	for i, id := range order {
		s := byID[id]
		deps, _ := json.Marshal(s.DependsOn)
		rows = append(rows, store.PlanSlice{PlanID: p.ID, SliceID: id, Ord: i, Title: s.Title, Instruction: s.Instruction,
			InstructionHash: hashText(s.Instruction), DependsOn: string(deps), EstFiles: s.EstFiles, EstLines: s.EstLines,
			Large: large[id], UserEdited: s.Edited, State: "waiting"})
	}
	// A plan reopened from paused still holds the rows of the slices that already ran: those are kept as they are,
	// and the document may not change or drop them (docs/75 T5).
	if rows, ok = keepProgressedSlices(old, rows); !ok {
		writeErr(w, errPlanLockedSlice)
		return
	}
	hash := plandoc.ApprovalHash(*doc, p.Class, p.Agent, p.Branch)
	ctx := r.Context()
	// rows, hash and state are written together, and only if the stored document is still the one they were made from
	if err := h.st.ApprovePlan(ctx, p.Owner, actor, p.ID, p.Doc, hash, rows); err != nil {
		if errors.Is(err, store.ErrPlanState) {
			writeErr(w, errPlanState)
			return
		}
		writeErr(w, err)
		return
	}
	h.planEvent(ctx, actor, p.ID, "approve", "reviewing->approved")
	h.recordPlan(actor, p.ID, store.PlanReviewing, store.PlanApproved, p.Round, plan.Usage{}, true)
	h.writeView(w, ctx, actor, p.ID)
}

// planUnapprove is POST /api/v1/plans/{id}/unapprove: back to reviewing, the fixed hash and slice rows dropped.
func (h *handler) planUnapprove(w http.ResponseWriter, r *http.Request) {
	p, rows, actor, ok := h.loadPlanApprover(w, r)
	if !ok {
		return
	}
	if !h.planWriteSlot(w, actor) {
		return
	}
	ctx := r.Context()
	keep := p.State == store.PlanPaused
	if p.State == store.PlanApproved { // an approved plan whose slices already ran keeps them too
		for _, x := range rows {
			if x.State != store.SliceWaiting && x.State != store.SliceCancelled {
				keep = true
			}
		}
	}
	if keep {
		// docs/75: "edit" of a paused chain keeps the rows of the slices that already ran.
		err := h.st.TransitionPlan(ctx, p.Owner, p.ID, p.State, store.PlanReviewing, func(x *store.Plan) {
			x.ApprovedHash, x.ApprovedBy, x.PausedReason, x.PausedKind = "", "", "", ""
		})
		if errors.Is(err, store.ErrPlanState) {
			writeErr(w, errPlanState)
			return
		} else if err != nil {
			writeErr(w, err)
			return
		}
		h.planEvent(ctx, actor, p.ID, "unapprove", p.State+"->reviewing")
		h.recordPlan(actor, p.ID, p.State, store.PlanReviewing, p.Round, plan.Usage{}, true)
		h.writeView(w, ctx, actor, p.ID)
		return
	}
	switch err := h.st.UnapprovePlan(ctx, p.Owner, p.ID); {
	case errors.Is(err, store.ErrPlanState):
		writeErr(w, errPlanState)
		return
	case err != nil:
		writeErr(w, err)
		return
	}
	h.planEvent(ctx, actor, p.ID, "unapprove", "approved->reviewing")
	h.recordPlan(actor, p.ID, store.PlanApproved, store.PlanReviewing, p.Round, plan.Usage{}, true)
	h.writeView(w, ctx, actor, p.ID)
}

// planCancel is POST /api/v1/plans/{id}/cancel: any plan that is not finished.
func (h *handler) planCancel(w http.ResponseWriter, r *http.Request) {
	p, _, owner, ok := h.loadPlan(w, r)
	if !ok {
		return
	}
	if !h.planWriteSlot(w, owner) {
		return
	}
	if !plan.CanTransition(p.State, store.PlanCancelled) {
		writeErr(w, errPlanState)
		return
	}
	ctx := r.Context()
	switch err := h.st.TransitionPlan(ctx, owner, p.ID, p.State, store.PlanCancelled, nil); {
	case errors.Is(err, store.ErrPlanState):
		writeErr(w, errPlanState)
		return
	case err != nil:
		writeErr(w, err)
		return
	}
	h.cancelIdleSlices(ctx, p.ID)
	h.planEvent(ctx, owner, p.ID, "cancel", p.State+"->cancelled")
	h.recordPlan(owner, p.ID, p.State, store.PlanCancelled, p.Round, plan.Usage{}, true)
	h.writeView(w, ctx, owner, p.ID)
}

// planInstruction is GET /api/v1/plans/{id}/slices/{sid}/instruction: the final
// sentence that would be submitted for one slice, read-only.
func (h *handler) planInstruction(w http.ResponseWriter, r *http.Request) {
	p, _, _, _, ok := h.loadPlanAccess(w, r, needViewer)
	if !ok {
		return
	}
	doc, err := decodeDoc(p)
	if err != nil || doc == nil {
		writeErr(w, errSliceNotFound)
		return
	}
	sid := r.PathValue("sid")
	found := false
	for _, s := range doc.Slices {
		found = found || s.ID == sid
	}
	if !found {
		writeErr(w, errSliceNotFound)
		return
	}
	text, err := plan.AssembleInstruction(*doc, sid, nil)
	if err != nil {
		writeErr(w, errSliceNotFound)
		return
	}
	large := false
	for _, id := range plandoc.MarkLarge(*doc) {
		large = large || id == sid
	}
	writeJSON(w, http.StatusOK, map[string]any{"instruction": text, "large": large})
}
