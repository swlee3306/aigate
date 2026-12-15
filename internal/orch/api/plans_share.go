package api

import (
	"errors"
	"log"
	"net/http"
	"regexp"
	"strings"
	"time"

	"aigate/internal/approval/signing"
	"aigate/internal/orch/store"
)

// docs/77: sharing a plan. Only the owner shares, lists or removes shares; the viewer and the editor roles are
// enforced by loadPlanAccess in every other plan endpoint.

var (
	errBadShare      = apiErr(http.StatusBadRequest, "bad_share", "공유할 수 없는 대상이나 권한입니다")
	errShareCap      = apiErr(http.StatusConflict, "share_cap", "한 계획서는 최대 10명과 공유할 수 있습니다")
	errSignersUnsure = apiErr(http.StatusServiceUnavailable, "signers_unavailable", "서명자 목록을 신뢰할 수 없어 공유할 수 없습니다")
)

// sharePrincipalRe is an actor string a plan can be shared with: a console session or a token of a signer id.
var sharePrincipalRe = regexp.MustCompile(`^(session|token):([A-Za-z0-9._-]{1,64})$`)

// signerIDOf returns the signer id part of an actor string ("session:home-passkey" -> "home-passkey").
func signerIDOf(actor string) string {
	if i := strings.IndexByte(actor, ':'); i >= 0 {
		return actor[i+1:]
	}
	return actor
}

// signerList is the active passkey signers: the accounts a plan can be shared with.
func (h *handler) signerList() ([]signerView, error) {
	if h.passkeySigners != nil {
		return h.passkeySigners()
	}
	reg, err := signing.LoadRegistry(signing.RegistryPath(), signing.DefaultOptions)
	switch {
	case errors.Is(err, signing.ErrRegistryAbsent):
		return nil, nil
	case err != nil:
		log.Printf("orchd: plan share: signers registry unavailable: %v", err)
		return nil, err
	}
	var out []signerView
	for _, s := range reg.Signers {
		if s.Type == signing.TypeWebAuthnES256 {
			out = append(out, signerView{ID: s.ID, CredentialID: s.CredentialID, Label: s.Label})
		}
	}
	return out, nil
}

type planShareRequest struct {
	Principal string `json:"principal"`
	Role      string `json:"role"`
}

type planShareRemoveRequest struct {
	Principal string `json:"principal"`
}

type planShareCandidate struct {
	Principal string `json:"principal"`
	Label     string `json:"label"`
}

// planSharesGet is GET /api/v1/plans/{id}/shares: the plan's shares and the accounts it could still be shared with.
func (h *handler) planSharesGet(w http.ResponseWriter, r *http.Request) {
	p, _, _, _, ok := h.loadPlanAccess(w, r, needOwner)
	if !ok {
		return
	}
	shares, err := h.st.ListShares(r.Context(), p.Owner, p.ID)
	if err != nil {
		writeErr(w, err)
		return
	}
	signers, err := h.signerList()
	if err != nil {
		writeErr(w, errSignersUnsure)
		return
	}
	out := struct {
		Shares     []planShareView      `json:"shares"`
		Candidates []planShareCandidate `json:"candidates"`
	}{Shares: []planShareView{}, Candidates: []planShareCandidate{}}
	for _, x := range shares {
		out.Shares = append(out.Shares, planShareView{Principal: x.Principal, Role: x.Role, GrantedBy: x.GrantedBy, At: x.At.Format(time.RFC3339)})
	}
	ownerID := signerIDOf(p.Owner)
	for _, s := range signers {
		if s.ID == ownerID {
			continue
		}
		out.Candidates = append(out.Candidates, planShareCandidate{Principal: "session:" + s.ID, Label: s.Label})
	}
	writeJSON(w, http.StatusOK, out)
}

// planSharePut is PUT /api/v1/plans/{id}/shares: share with an account, or change its role.
func (h *handler) planSharePut(w http.ResponseWriter, r *http.Request) {
	p, _, actor, _, ok := h.loadPlanAccess(w, r, needOwner)
	if !ok || !h.planWriteSlot(w, actor) {
		return
	}
	var req planShareRequest
	if err := decodeRefineBody(w, r, &req); err != nil {
		writeErr(w, err)
		return
	}
	m := sharePrincipalRe.FindStringSubmatch(req.Principal)
	if m == nil || m[2] == signerIDOf(p.Owner) || (req.Role != store.ShareViewer && req.Role != store.ShareEditor && req.Role != store.ShareApprover) {
		writeErr(w, errBadShare)
		return
	}
	signers, err := h.signerList()
	if err != nil {
		writeErr(w, errSignersUnsure)
		return
	}
	known := false
	for _, s := range signers {
		known = known || s.ID == m[2]
	}
	if !known {
		writeErr(w, errBadShare)
		return
	}
	switch err := h.st.SetShare(r.Context(), p.Owner, p.ID, req.Principal, req.Role, actor); {
	case errors.Is(err, store.ErrShareCap):
		writeErr(w, errShareCap)
		return
	case errors.Is(err, store.ErrShareSelf), errors.Is(err, store.ErrShareRole):
		writeErr(w, errBadShare)
		return
	case err != nil:
		writeErr(w, err)
		return
	}
	h.planEvent(r.Context(), actor, p.ID, "share", req.Principal+" "+req.Role)
	h.writeView(w, r.Context(), actor, p.ID)
}

// planShareRemove is POST /api/v1/plans/{id}/shares/remove: end a share.
func (h *handler) planShareRemove(w http.ResponseWriter, r *http.Request) {
	p, _, actor, _, ok := h.loadPlanAccess(w, r, needOwner)
	if !ok || !h.planWriteSlot(w, actor) {
		return
	}
	var req planShareRemoveRequest
	if err := decodeRefineBody(w, r, &req); err != nil {
		writeErr(w, err)
		return
	}
	if sharePrincipalRe.FindStringSubmatch(req.Principal) == nil {
		writeErr(w, errBadShare)
		return
	}
	if err := h.st.RemoveShare(r.Context(), p.Owner, p.ID, req.Principal); err != nil {
		writeErr(w, err)
		return
	}
	h.planEvent(r.Context(), actor, p.ID, "unshare", req.Principal)
	h.writeView(w, r.Context(), actor, p.ID)
}
