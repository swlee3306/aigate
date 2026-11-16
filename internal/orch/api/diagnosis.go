package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"aigate/internal/orch/steps"
	"aigate/internal/orch/store"
)

// maxDiagnosisBytes caps a served diagnosis file (a few hundred bytes in
// practice); a larger or malformed file is treated as absent.
const maxDiagnosisBytes = 16 << 10

// diagnosisView is the response of GET /api/v1/tasks/{id}/diagnosis
// (docs/43 D-D5): exactly these five fields.
type diagnosisView struct {
	Cause      string `json:"cause"`
	Evidence   string `json:"evidence"`
	Proposal   string `json:"proposal"`
	Confidence string `json:"confidence"`
	CreatedAt  string `json:"created_at"`
}

// diagnosis serves the stored base failure diagnosis of a task. Only the
// regular file <report dir>/<id>.diagnosis.json is opened (no symlink); its
// content is decoded strictly, checked again and re-encoded, so the answer
// always has the fixed shape. No diagnosis (or an unusable file) is 404
// with the fixed code diagnosis_not_found.
func (h *handler) diagnosis(w http.ResponseWriter, r *http.Request) {
	id, err := taskID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if _, err := h.st.GetTask(r.Context(), id); errors.Is(err, store.ErrNotFound) {
		writeErr(w, &httpError{code: http.StatusNotFound, msg: "작업을 찾을 수 없습니다"})
		return
	} else if err != nil {
		writeErr(w, err)
		return
	}
	v, ok := h.readDiagnosis(id)
	if !ok {
		writeErr(w, &httpError{code: http.StatusNotFound, msg: "진단이 없습니다", v1Code: "diagnosis_not_found"})
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (h *handler) readDiagnosis(id int64) (diagnosisView, bool) {
	if h.reportDir == "" {
		return diagnosisView{}, false
	}
	root, err := filepath.EvalSymlinks(h.reportDir)
	if err != nil {
		return diagnosisView{}, false
	}
	f, err := os.OpenFile(steps.DiagnosisPath(root, id), os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return diagnosisView{}, false
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return diagnosisView{}, false
	}
	b, err := io.ReadAll(io.LimitReader(f, maxDiagnosisBytes+1))
	if err != nil || len(b) > maxDiagnosisBytes {
		return diagnosisView{}, false
	}
	var raw map[string]json.RawMessage
	if json.Unmarshal(b, &raw) != nil || len(raw) != 5 {
		return diagnosisView{}, false
	}
	for _, k := range []string{"cause", "evidence", "proposal", "confidence", "created_at"} {
		if _, ok := raw[k]; !ok { // exact spelling (encoding/json matches keys case-insensitively)
			return diagnosisView{}, false
		}
	}
	var v struct {
		Cause      *string `json:"cause"`
		Evidence   *string `json:"evidence"`
		Proposal   *string `json:"proposal"`
		Confidence *string `json:"confidence"`
		CreatedAt  *string `json:"created_at"`
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if dec.Decode(&v) != nil || v.Cause == nil || v.Evidence == nil || v.Proposal == nil || v.Confidence == nil || v.CreatedAt == nil {
		return diagnosisView{}, false
	}
	if _, err := dec.Token(); err != io.EOF {
		return diagnosisView{}, false
	}
	d := steps.Diagnosis{Cause: *v.Cause, Evidence: *v.Evidence, Proposal: *v.Proposal, Confidence: *v.Confidence}
	at, err := time.Parse(time.RFC3339, *v.CreatedAt)
	if !steps.ValidDiagnosis(d) || err != nil {
		return diagnosisView{}, false
	}
	return diagnosisView{Cause: d.Cause, Evidence: d.Evidence, Proposal: d.Proposal, Confidence: d.Confidence,
		CreatedAt: at.UTC().Format(time.RFC3339)}, true
}
