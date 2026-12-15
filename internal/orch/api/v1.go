package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
)

const v1Prefix = "/api/v1"

// mountV1 exposes the task and approval handlers under /api/v1. Every route is
// already behind authenticate; mutating routes also need the write tier
// (requireWrite). The grant's authority is the signature it carries, but a
// browser session still needs its CSRF header to reach it. The handlers
// are the legacy ones; v1Wrap (applied in ServeHTTP to every /api/v1 path,
// including paths the mux itself rejects) renders their errors as the v1
// envelope {"error":{"code","message"}}.
func (h *handler) mountV1(mux *http.ServeMux) {
	mux.HandleFunc("POST "+v1Prefix+"/tasks", h.requireWrite(h.submit))
	mux.HandleFunc("GET "+v1Prefix+"/tasks", h.list)
	mux.HandleFunc("GET "+v1Prefix+"/tasks/{id}", h.get)
	mux.HandleFunc("GET "+v1Prefix+"/tasks/{id}/events", h.events)
	mux.HandleFunc("POST "+v1Prefix+"/tasks/{id}/cancel", h.requireWrite(h.cancel))
	mux.HandleFunc("POST "+v1Prefix+"/tasks/{id}/retry", h.requireWrite(h.retry))
	mux.HandleFunc("POST "+v1Prefix+"/tasks/{id}/mr", h.requireWrite(h.mrRetry))
	mux.HandleFunc("GET "+v1Prefix+"/tasks/{id}/report", h.report)
	mux.HandleFunc("GET "+v1Prefix+"/tasks/{id}/diff", h.diff)
	mux.HandleFunc("GET "+v1Prefix+"/tasks/{id}/diagnosis", h.diagnosis) // docs/43
	// docs/47: the signed repair task (repair.go).
	mux.HandleFunc("GET "+v1Prefix+"/tasks/{id}/repair", h.repairStatus)
	mux.HandleFunc("POST "+v1Prefix+"/tasks/{id}/repair/propose", h.requireWrite(h.repairPropose))
	mux.HandleFunc("POST "+v1Prefix+"/tasks/{id}/repair/apply", h.requireWrite(h.repairApply))
	mux.HandleFunc("GET "+v1Prefix+"/approvals", h.approvals)
	mux.HandleFunc("GET "+v1Prefix+"/approvals/{id}", h.approvalGet)
	mux.HandleFunc("POST "+v1Prefix+"/approvals/{id}/reverify", h.requireWrite(h.reverify))
	mux.HandleFunc("POST "+v1Prefix+"/approvals/{id}/grant", h.requireWrite(h.grantSigned))
	mux.HandleFunc("GET "+v1Prefix+"/stages", h.stages)
	mux.HandleFunc("GET "+v1Prefix+"/overview", h.overview)
	mux.HandleFunc("GET "+v1Prefix+"/projects", h.projects)
	// Project registry (projects.go): reads, a read-only proposal, and a signed
	// apply (write tier; the signature is checked by the broker).
	mux.HandleFunc("GET "+v1Prefix+"/projects/registry", h.projectsRegistry)
	mux.HandleFunc("GET "+v1Prefix+"/projects/candidates", h.projectsCandidates)
	mux.HandleFunc("POST "+v1Prefix+"/projects/propose", h.requireWrite(h.projectsPropose))
	mux.HandleFunc("POST "+v1Prefix+"/projects/apply", h.requireWrite(h.projectsApply))
	// docs/42: one project switch off, unsigned (switches.go).
	mux.HandleFunc("POST "+v1Prefix+"/projects/disable", h.requireWrite(h.projectsDisable))
	// Providers, groups and project creation (providers.go, create_project.go).
	mux.HandleFunc("GET "+v1Prefix+"/providers", h.providersList)
	mux.HandleFunc("GET "+v1Prefix+"/providers/{id}/groups", h.providerGroups)
	mux.HandleFunc("POST "+v1Prefix+"/providers/propose", h.requireWrite(h.providersPropose))
	mux.HandleFunc("POST "+v1Prefix+"/providers/apply", h.requireWrite(h.providersApply))
	mux.HandleFunc("POST "+v1Prefix+"/projects/create/propose", h.requireWrite(h.createPropose))
	mux.HandleFunc("POST "+v1Prefix+"/projects/create/apply", h.requireWrite(h.createApply))
	mux.HandleFunc("POST "+v1Prefix+"/projects/link/propose", h.requireWrite(h.linkPropose))
	mux.HandleFunc("POST "+v1Prefix+"/projects/link/apply", h.requireWrite(h.linkApply))
	mux.HandleFunc("POST "+v1Prefix+"/projects/attach/propose", h.requireWrite(h.attachPropose))
	mux.HandleFunc("POST "+v1Prefix+"/projects/attach/apply", h.requireWrite(h.attachApply))
	mux.HandleFunc("POST "+v1Prefix+"/projects/{id}/clone", h.requireWrite(h.projectClone))
	// W3f deletion (delete_project.go): signed propose/apply pairs and a read-only preview.
	mux.HandleFunc("GET "+v1Prefix+"/projects/{id}/removal-preview", h.requireWrite(h.removalPreview))
	mux.HandleFunc("POST "+v1Prefix+"/projects/remove/propose", h.requireWrite(h.removePropose))
	mux.HandleFunc("POST "+v1Prefix+"/projects/remove/apply", h.requireWrite(h.removeApply))
	mux.HandleFunc("POST "+v1Prefix+"/projects/delete-remote/propose", h.requireWrite(h.deleteRemotePropose))
	mux.HandleFunc("POST "+v1Prefix+"/projects/delete-remote/apply", h.requireWrite(h.deleteRemoteApply))
	mux.HandleFunc("POST "+v1Prefix+"/projects/remove-key/propose", h.requireWrite(h.removeKeyPropose))
	mux.HandleFunc("POST "+v1Prefix+"/projects/remove-key/apply", h.requireWrite(h.removeKeyApply))
	mux.HandleFunc("POST "+v1Prefix+"/orphans/clear/propose", h.requireWrite(h.orphanClearPropose))
	mux.HandleFunc("POST "+v1Prefix+"/orphans/clear/apply", h.requireWrite(h.orphanClearApply))
	// docs/52: the GitLab groups this tool created (groups_delete.go): a read
	// and a signed propose/apply pair.
	mux.HandleFunc("GET "+v1Prefix+"/providers/{id}/created-groups", h.createdGroups)
	mux.HandleFunc("POST "+v1Prefix+"/providers/{id}/created-groups/delete/propose", h.requireWrite(h.groupDeletePropose))
	mux.HandleFunc("POST "+v1Prefix+"/providers/{id}/created-groups/delete/apply", h.requireWrite(h.groupDeleteApply))
	// docs/53: the groups panel: two reads and the delete of any empty group
	// (the created-groups/delete/* routes above are aliases of these handlers).
	mux.HandleFunc("GET "+v1Prefix+"/providers/{id}/groups/overview", h.groupsOverview)
	mux.HandleFunc("GET "+v1Prefix+"/providers/{id}/groups/describe", h.groupsDescribe)
	mux.HandleFunc("POST "+v1Prefix+"/providers/{id}/groups/delete/propose", h.requireWrite(h.groupDeletePropose))
	mux.HandleFunc("POST "+v1Prefix+"/providers/{id}/groups/delete/apply", h.requireWrite(h.groupDeleteApply))
	// docs/54: the repository picker of `프로젝트 추가` (read tier; picking a
	// row opens the signed link_project flow above).
	mux.HandleFunc("GET "+v1Prefix+"/providers/{id}/repos", h.providerRepos)
	mux.HandleFunc("GET "+v1Prefix+"/settings/tokens", h.tokensList)
	mux.HandleFunc("POST "+v1Prefix+"/tokens/begin", h.requireWrite(h.tokensBegin))
	mux.HandleFunc("POST "+v1Prefix+"/tokens/message", h.requireWrite(h.tokensMessage))
	mux.HandleFunc("POST "+v1Prefix+"/tokens/apply", h.requireWrite(h.tokensApply))
	mux.HandleFunc("GET "+v1Prefix+"/settings/deploy-key", h.deployKey)
	mux.HandleFunc("GET "+v1Prefix+"/settings/server", h.settingsServer) // docs/61: read-only
	// docs/62: the read-only dashboard chatbot. Status and conversation reads
	// are reads; a question and a delete need the write tier (session + CSRF).
	mux.HandleFunc("GET "+v1Prefix+"/chat/status", h.chatStatus)
	mux.HandleFunc("POST "+v1Prefix+"/chat/turn", h.requireWrite(h.chatTurn))
	mux.HandleFunc("POST "+v1Prefix+"/chat/switch", h.requireWrite(h.chatSwitch))
	mux.HandleFunc("GET "+v1Prefix+"/chat/conversations", h.chatList)
	mux.HandleFunc("GET "+v1Prefix+"/chat/conversations/{id}", h.chatGet)
	mux.HandleFunc("DELETE "+v1Prefix+"/chat/conversations/{id}", h.requireWrite(h.chatDelete))
	mux.HandleFunc("GET "+v1Prefix+"/policy", h.policyView)
	mux.HandleFunc("GET "+v1Prefix+"/ops", h.opsView)
	mux.HandleFunc("GET "+v1Prefix+"/repos", h.repos)
	// Fast-forward a provider-linked clone from its remote (repo_sync.go).
	mux.HandleFunc("POST "+v1Prefix+"/repos/sync", h.requireWrite(h.repoSync))
	// AI plan path: both read the repository's HEAD and may reach the broker,
	// so both need the write tier (and CSRF for sessions).
	mux.HandleFunc("POST "+v1Prefix+"/refine/preview", h.requireWrite(h.refinePreview))
	mux.HandleFunc("POST "+v1Prefix+"/refine", h.requireWrite(h.refinePlan))
	// docs/72: plans (plans.go). Reads are reads; every change is a write (session + CSRF).
	mux.HandleFunc("GET "+v1Prefix+"/plans", h.planList)
	mux.HandleFunc("POST "+v1Prefix+"/plans", h.requireWrite(h.planCreate))
	mux.HandleFunc("GET "+v1Prefix+"/plans/{id}", h.planGet)
	mux.HandleFunc("POST "+v1Prefix+"/plans/{id}/round", h.requireWrite(h.planRound))
	mux.HandleFunc("PUT "+v1Prefix+"/plans/{id}/doc", h.requireWrite(h.planEdit))
	mux.HandleFunc("POST "+v1Prefix+"/plans/{id}/approve", h.requireWrite(h.planApprove))
	mux.HandleFunc("POST "+v1Prefix+"/plans/{id}/unapprove", h.requireWrite(h.planUnapprove))
	mux.HandleFunc("POST "+v1Prefix+"/plans/{id}/cancel", h.requireWrite(h.planCancel))
	mux.HandleFunc("GET "+v1Prefix+"/plans/{id}/slices/{sid}/instruction", h.planInstruction)
	// docs/77: sharing (owner only).
	mux.HandleFunc("GET "+v1Prefix+"/plans/{id}/shares", h.planSharesGet)
	mux.HandleFunc("PUT "+v1Prefix+"/plans/{id}/shares", h.requireWrite(h.planSharePut))
	mux.HandleFunc("POST "+v1Prefix+"/plans/{id}/shares/remove", h.requireWrite(h.planShareRemove))
	// docs/75: the chain's controls.
	mux.HandleFunc("POST "+v1Prefix+"/plans/{id}/start", h.requireWrite(h.planStart))
	mux.HandleFunc("POST "+v1Prefix+"/plans/{id}/pause", h.requireWrite(h.planPause))
	mux.HandleFunc("POST "+v1Prefix+"/plans/{id}/resume", h.requireWrite(h.planResume))
	mux.HandleFunc("POST "+v1Prefix+"/plans/{id}/slices/{sid}/retry", h.requireWrite(h.planSliceRetry))
	mux.HandleFunc("POST "+v1Prefix+"/plans/{id}/slices/{sid}/skip", h.requireWrite(h.planSliceSkip))
	// Socket principals only (adminEnroll refuses sessions and tokens).
	mux.HandleFunc("POST "+v1Prefix+"/admin/enroll", h.requireWrite(h.adminEnroll))
	mux.HandleFunc("GET "+v1Prefix+"/auth/session", h.authSession)
	mux.HandleFunc("POST "+v1Prefix+"/auth/logout", h.requireWrite(h.authLogout))
}

// v1Wrap serves next with errors rewritten into the v1 envelope.
func v1Wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ew := &envWriter{ResponseWriter: w}
		next.ServeHTTP(ew, r)
		ew.finish()
	})
}

func isV1Path(p string) bool { return p == v1Prefix || strings.HasPrefix(p, v1Prefix+"/") }

// codeOf maps an HTTP status to the envelope's machine-readable code.
func codeOf(status int) string {
	switch status {
	case http.StatusBadRequest:
		return "bad_request"
	case http.StatusUnauthorized:
		return "unauthorized"
	case http.StatusForbidden:
		return "forbidden"
	case http.StatusNotFound:
		return "not_found"
	case http.StatusMethodNotAllowed:
		return "method_not_allowed"
	case http.StatusConflict:
		return "conflict"
	case http.StatusRequestEntityTooLarge:
		return "too_large"
	case http.StatusTooManyRequests:
		return "rate_limited"
	}
	if status >= 500 {
		return "internal"
	}
	return "bad_request"
}

// writeV1Err writes the v1 error envelope.
func writeV1Err(w http.ResponseWriter, status int, code, msg string) {
	writeV1ErrReason(w, status, code, msg, "")
}

// writeV1ErrReason is writeV1Err plus an optional error.reason sentence.
func writeV1ErrReason(w http.ResponseWriter, status int, code, msg, reason string) {
	writeV1ErrDetail(w, status, code, msg, reason, nil)
}

// writeV1ErrDetail is writeV1ErrReason plus an optional error.detail object.
func writeV1ErrDetail(w http.ResponseWriter, status int, code, msg, reason string, detail json.RawMessage) {
	body := map[string]any{"code": code, "message": msg}
	if reason != "" {
		body["reason"] = reason
	}
	if len(detail) > 0 && !bytes.Equal(detail, []byte("null")) {
		body["detail"] = detail
	}
	writeJSON(w, status, map[string]any{"error": body})
}

// envWriter buffers error responses (status >= 400) so finish can rewrite
// them into the envelope; successful responses pass straight through.
type envWriter struct {
	http.ResponseWriter
	status int
	buf    bytes.Buffer
}

func (e *envWriter) WriteHeader(code int) {
	if code >= 400 && e.status == 0 {
		e.status = code
		return
	}
	e.ResponseWriter.WriteHeader(code)
}

func (e *envWriter) Write(b []byte) (int, error) {
	if e.status != 0 {
		return e.buf.Write(b)
	}
	return e.ResponseWriter.Write(b)
}

func (e *envWriter) finish() {
	if e.status == 0 {
		return
	}
	h := e.ResponseWriter.Header()
	h.Del("Content-Length")
	msg, code, reason := "", "", ""
	var detail json.RawMessage
	if strings.HasPrefix(h.Get("Content-Type"), "application/json") {
		var flat struct {
			Error  string          `json:"error"`
			Code   string          `json:"code"`
			Reason string          `json:"reason"`
			Detail json.RawMessage `json:"detail"`
		}
		if json.Unmarshal(e.buf.Bytes(), &flat) == nil {
			msg, code, reason, detail = flat.Error, flat.Code, flat.Reason, flat.Detail
		}
	}
	if code == "" {
		code = codeOf(e.status)
	}
	if msg == "" {
		switch e.status {
		case http.StatusNotFound:
			msg = "찾을 수 없는 경로입니다"
		case http.StatusMethodNotAllowed:
			msg = "허용되지 않는 메서드입니다"
		default:
			msg = "요청을 처리할 수 없습니다"
		}
	}
	writeV1ErrDetail(e.ResponseWriter, e.status, code, msg, reason, detail)
}
