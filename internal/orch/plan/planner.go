package plan

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"

	obroker "aigate/internal/orch/broker"
	"aigate/internal/plandoc"
)

// ErrBadPlan means a planner returned a document that failed validation. Its
// text never carries the model's words.
var ErrBadPlan = errors.New("plan: the planner returned an unusable plan document")

// File is one repository file shown to the planning AI.
type File struct{ Path, Content string }

// Input is one planning round: the requirement, the files the user's held
// selection allows, the document so far (nil for the first draft), the answers
// and a free note of this round. Selection is the held selection id, passed
// through for the broker's log.
type Input struct {
	Repo, Requirement, Selection string
	Files                        []File
	Prior                        *plandoc.Doc
	Answers                      []plandoc.Answer
	Note                         string
}

// Usage is the model's reported token use (0 when it reported none).
type Usage struct{ InputTokens, OutputTokens int64 }

// Planner turns Input into a plan document. The API implementation asks the
// broker (docs/71 P-D1); an agent implementation comes later behind the same
// interface. An error is either an *broker.OpError (the broker's fixed code),
// ErrBadPlan, or another failure of the planner itself.
type Planner interface {
	Mode() string
	Plan(ctx context.Context, in Input) (plandoc.Doc, Usage, error)
}

// Doer is the part of the broker client the API planner needs.
type Doer interface {
	Do(ctx context.Context, op string, args any) (json.RawMessage, *obroker.OpError)
}

type apiPlanner struct{ c Doer }

// NewAPIPlanner returns the planner that calls the broker's plan op.
func NewAPIPlanner(c Doer) Planner { return apiPlanner{c: c} }

func (apiPlanner) Mode() string { return "api" }

func (p apiPlanner) Plan(ctx context.Context, in Input) (plandoc.Doc, Usage, error) {
	files := make([]map[string]string, len(in.Files))
	sent := make(map[string]bool, len(in.Files))
	for i, f := range in.Files {
		files[i] = map[string]string{"path": f.Path, "content": f.Content}
		sent[f.Path] = true
	}
	answers := make([]map[string]string, len(in.Answers))
	for i, a := range in.Answers {
		answers[i] = map[string]string{"id": a.ID, "text": a.Text}
	}
	args := map[string]any{
		"repo": in.Repo, "requirement": in.Requirement, "files": files, "selection": in.Selection,
		"prior": in.Prior, "answers": answers, "note": in.Note,
	}
	// Too big for the wire: refused before the broker is bothered.
	if enc, err := obroker.Encode("plan", args); err != nil || len(enc) > obroker.MaxRequestBytes {
		return plandoc.Doc{}, Usage{}, &obroker.OpError{Code: obroker.CodeTooLarge, Unsent: true}
	}
	res, oerr := p.c.Do(ctx, "plan", args)
	if oerr != nil {
		return plandoc.Doc{}, Usage{}, oerr
	}
	var reply struct {
		Doc   plandoc.Doc `json:"doc"`
		Usage struct {
			In  int64 `json:"input_tokens"`
			Out int64 `json:"output_tokens"`
		} `json:"usage"`
	}
	dec := json.NewDecoder(bytes.NewReader(res))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&reply); err != nil {
		return plandoc.Doc{}, Usage{}, ErrBadPlan
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return plandoc.Doc{}, Usage{}, ErrBadPlan
	}
	// The broker checked it already; the same rules apply again here.
	if err := plandoc.ValidateDoc(reply.Doc, sent); err != nil {
		return plandoc.Doc{}, Usage{}, ErrBadPlan
	}
	return reply.Doc, Usage{InputTokens: reply.Usage.In, OutputTokens: reply.Usage.Out}, nil
}
