package broker

import (
	"aigate/internal/plandoc"
	"aigate/internal/refinesize"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"regexp"
	"strings"
	"unicode/utf8"
)

// Limits of the extra plan arguments (docs/72 Global Constraints).
const (
	maxPriorBytes  = 96 * 1024
	maxPlanAnswers = plandoc.MaxQuestions
	maxNoteRunes   = 500
)

var answerIDRE = regexp.MustCompile(`^q[0-9]{1,3}$`)

type planAnswer struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

type planArgs struct {
	Repo        string          `json:"repo"`
	Requirement string          `json:"requirement"`
	Files       []refineFile    `json:"files"`
	Selection   string          `json:"selection"`
	Prior       json.RawMessage `json:"prior"`
	Answers     []planAnswer    `json:"answers"`
	Note        string          `json:"note"`
}

// planHandler is the plan op (docs/71, docs/72): like refine, but the model
// returns a plan document with slices, can be shown the previous document, the
// user's answers and a note, and keeps entry ids stable. It shares refine's
// allow list, secret scan, key, hourly limit and budget (callAI), so a plan
// round counts exactly like a refine call. Whatever the model returns is
// checked again by plandoc.ParseAIOutput; a bad document is bad_plan and the
// model's text never reaches an error.
func (s *Server) planHandler(ctx context.Context, raw json.RawMessage) (any, *OpError) {
	var a planArgs
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&a); err != nil {
		return fail("bad_request")
	}
	if _, err := dec.Token(); err != io.EOF {
		return fail("bad_request")
	}
	seen, code := s.validateRefineInput(a.Repo, a.Requirement, a.Selection, a.Files)
	if code != "" {
		return fail(code)
	}
	// the previous document: strict, bounded, re-encoded compactly
	var prior *plandoc.Doc
	priorText := ""
	if len(a.Prior) > 0 && string(a.Prior) != "null" {
		if len(a.Prior) > maxPriorBytes {
			return fail("too_large")
		}
		var d plandoc.Doc
		pd := json.NewDecoder(bytes.NewReader(a.Prior))
		pd.DisallowUnknownFields()
		if err := pd.Decode(&d); err != nil {
			return fail("bad_request")
		}
		if _, err := pd.Token(); err != io.EOF {
			return fail("bad_request")
		}
		enc, err := json.Marshal(d)
		if err != nil {
			return fail("bad_request")
		}
		prior, priorText = &d, string(enc)
	}
	if len(a.Answers) > maxPlanAnswers {
		return fail("too_large")
	}
	answers := make([]refinesize.Answer, 0, len(a.Answers))
	for _, x := range a.Answers {
		if !answerIDRE.MatchString(x.ID) || x.Text == "" || badText(x.Text, true) {
			return fail("bad_request")
		}
		if utf8.RuneCountInString(x.Text) > plandoc.MaxAnswer {
			return fail("too_large")
		}
		answers = append(answers, refinesize.Answer{ID: x.ID, Text: x.Text})
	}
	if badText(a.Note, true) {
		return fail("bad_request")
	}
	if utf8.RuneCountInString(a.Note) > maxNoteRunes {
		return fail("too_large")
	}
	// secret scan of the extra material (the common part scanned the rest)
	// (scanned as plain strings: inside the JSON encoding a quote is escaped and a pattern would not match)
	if LooksLikeSecret(a.Note) {
		return fail("looks_like_secret")
	}
	if prior != nil {
		for _, t := range docStrings(*prior) {
			if LooksLikeSecret(t) {
				return fail("looks_like_secret")
			}
		}
	}
	for _, x := range answers {
		if LooksLikeSecret(x.Text) {
			return fail("looks_like_secret")
		}
	}
	nonce, err := newNonce()
	if err != nil {
		return fail("internal_error")
	}
	files := make([]refinesize.File, len(a.Files))
	for i, f := range a.Files {
		files[i] = refinesize.File{Path: f.Path, Content: f.Content}
	}
	text, usage, code := s.callAI(ctx, aiCall{
		system: refinesize.PlanSystem(nonce),
		user:   refinesize.PlanUser(nonce, a.Requirement, files, priorText, answers, a.Note),
		schema: refinesize.PlanSchema,
	})
	if code != "" {
		return fail(code)
	}
	doc, perr := plandoc.ParseAIOutput([]byte(text), prior, seen)
	if perr != nil || doc.Summary == "" || len(doc.Slices) == 0 {
		// The reason names a rule, an id or a path (never the document's free text); it is cut to 120 characters so
		// an operator can tell a model that ignores the format from a rule that is too strict.
		reason := "empty summary or no slices"
		if perr != nil {
			reason = perr.Error()
		}
		if r := []rune(reason); len(r) > 120 {
			reason = string(r[:120])
		}
		s.logf("plan rejected: %s", strings.Map(func(r rune) rune {
			if r < 0x20 || r == 0x7f {
				return ' '
			}
			return r
		}, reason))
		return fail("bad_plan")
	}
	if a.Selection != "" {
		s.logf("plan selection=%s", a.Selection)
	}
	return map[string]any{
		"doc":   doc,
		"usage": map[string]int64{"input_tokens": tokenCount(usage.InputTokens), "output_tokens": tokenCount(usage.OutputTokens)},
	}, nil
}

// docStrings lists every free-text string of a plan document.
func docStrings(d plandoc.Doc) []string {
	out := []string{d.Summary}
	for _, x := range d.Items {
		out = append(out, x.Title, x.Description, x.Comment)
		out = append(out, x.Files...)
	}
	for _, x := range d.Questions {
		out = append(out, x.Text, x.Answer)
	}
	out = append(out, d.OutOfScope...)
	for _, x := range d.Slices {
		out = append(out, x.Title, x.Instruction, x.Notes)
	}
	return out
}
