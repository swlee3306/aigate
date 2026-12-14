// Package plandoc is the plan document model shared by orch-broker (which checks
// what the model returned) and orchd (which stores and edits it): types, strict
// validation of AI output, the merge that keeps the user's edits, topological
// order, large-slice marking and the approval hash (docs/71 sections 5.1-5.4).
// It is pure: no I/O, no clock, no dependencies beyond the standard library.
package plandoc

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Bounds (docs/72 Global Constraints). Lengths count runes.
const (
	MaxRequirement   = 2000
	MaxSummary       = 600
	MaxItems         = 30
	MaxItemTitle     = 120
	MaxItemDesc      = 800
	MaxItemFiles     = 10
	MaxFilePath      = 200
	MaxQuestions     = 10
	MaxQuestionLen   = 300
	MaxAnswer        = 500
	MaxOutOfScope    = 15
	MaxOutOfScopeLen = 200
	MaxSlices        = 12
	MaxSliceTitle    = 80
	MaxInstruction   = 1500
	MaxSliceDeps     = 11
	MaxSliceNotes    = 300
	MaxComment       = 300
	MaxRounds        = 6

	// A slice estimated above either bound is "large" (shown with a warning).
	LargeFiles = 5
	LargeLines = 150

	maxEstimate = 100000
)

// Delimiters that frame model text inside an assembled instruction. Text that
// contains one is refused everywhere (CheckText), so it can never close its own frame.
const (
	DelimOpen  = "<<<ORCH-DATA"
	DelimClose = "ORCH-DATA>>>"
)

var (
	// ErrCycle means the slice dependencies contain a cycle (a slice depending on itself included).
	ErrCycle = errors.New("plandoc: slice dependencies contain a cycle")
	// ErrDocument wraps every other validation failure.
	ErrDocument = errors.New("plandoc: invalid document")
)

func bad(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrDocument, fmt.Sprintf(format, a...))
}

// Item is one checklist entry. Checked, Edited and Comment belong to the user:
// the model can neither set nor change them.
type Item struct {
	ID          string   `json:"id"`
	Title       string   `json:"title"`
	Description string   `json:"description"`
	Files       []string `json:"files"`
	Checked     bool     `json:"checked"`
	Edited      bool     `json:"edited"`
	Comment     string   `json:"comment"`
}

// Question is a question for the user; Answer is the user's reply.
type Question struct {
	ID     string `json:"id"`
	Text   string `json:"text"`
	Answer string `json:"answer"`
}

// Slice is one small task of the chain.
type Slice struct {
	ID          string   `json:"id"`
	Title       string   `json:"title"`
	Instruction string   `json:"instruction"`
	DependsOn   []string `json:"depends_on"`
	EstFiles    int      `json:"est_files"`
	EstLines    int      `json:"est_lines"`
	Notes       string   `json:"notes"`
	Edited      bool     `json:"edited"`
}

// Doc is the plan document.
type Doc struct {
	Summary    string     `json:"summary"`
	Items      []Item     `json:"items"`
	Questions  []Question `json:"questions"`
	OutOfScope []string   `json:"out_of_scope"`
	Slices     []Slice    `json:"slices"`
}

// Answer is the user's reply to a question, sent along with a round.
type Answer struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

// CheckText refuses text that is too long (in runes), holds a control character
// other than newline and tab, or contains a frame delimiter.
func CheckText(s string, max int) error {
	if utf8.RuneCountInString(s) > max {
		return bad("text longer than %d characters", max)
	}
	if !utf8.ValidString(s) {
		return bad("text is not valid UTF-8")
	}
	for _, r := range s {
		if r != '\n' && r != '\t' && unicode.IsControl(r) {
			return bad("text holds a control character")
		}
	}
	if strings.Contains(s, DelimOpen) || strings.Contains(s, DelimClose) {
		return bad("text holds a reserved delimiter")
	}
	return nil
}

// The shapes the model returns: no Checked/Edited/Answer, so none can be forged.
type aiItem struct {
	ID          string   `json:"id"`
	Title       string   `json:"title"`
	Description string   `json:"description"`
	Files       []string `json:"files"`
}
type aiQuestion struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}
type aiSlice struct {
	ID          string   `json:"id"`
	Title       string   `json:"title"`
	Instruction string   `json:"instruction"`
	DependsOn   []string `json:"depends_on"`
	EstFiles    int      `json:"est_files"`
	EstLines    int      `json:"est_lines"`
	Notes       string   `json:"notes"`
}
type aiDoc struct {
	Summary    string       `json:"summary"`
	Items      []aiItem     `json:"items"`
	Questions  []aiQuestion `json:"questions"`
	OutOfScope []string     `json:"out_of_scope"`
	Slices     []aiSlice    `json:"slices"`
}

// idAllocator keeps the ids the prior document already used and hands out the
// next free number per prefix for new entries.
type idAllocator struct {
	known map[string]bool // ids that exist in the prior doc
	seen  map[string]bool // ids already used by this response
	next  map[byte]int
	alias map[string]string // an id the model proposed for a NEW entry -> the id orchd gave it
}

func newAllocator(prior *Doc) *idAllocator {
	a := &idAllocator{known: map[string]bool{}, seen: map[string]bool{}, alias: map[string]string{}, next: map[byte]int{'i': 1, 'q': 1, 's': 1}}
	note := func(id string) {
		a.known[id] = true
		a.bump(id)
	}
	if prior != nil {
		for _, x := range prior.Items {
			note(x.ID)
		}
		for _, x := range prior.Questions {
			note(x.ID)
		}
		for _, x := range prior.Slices {
			note(x.ID)
		}
	}
	return a
}

func (a *idAllocator) bump(id string) {
	if len(id) < 2 {
		return
	}
	var n int
	if _, err := fmt.Sscanf(id[1:], "%d", &n); err == nil && n >= a.next[id[0]] {
		a.next[id[0]] = n + 1
	}
}

// resolve returns the id for an entry the model sent with id `got`: "" gets a
// fresh id, an id of the prior document is kept (once), and any other
// well-formed id is only a PROPOSAL for a new entry: the model has to name a new
// slice to let others depend on it, so the entry gets a fresh id and the
// proposal is remembered (alias) to translate dependencies. A malformed id, one
// of another kind, or a repeat is refused.
func (a *idAllocator) resolve(prefix byte, got string) (string, error) {
	fresh := func() string {
		id := fmt.Sprintf("%c%d", prefix, a.next[prefix])
		a.next[prefix]++
		a.seen[id] = true
		return id
	}
	if got == "" {
		return fresh(), nil
	}
	if got[0] != prefix || !idRE[prefix].MatchString(got) {
		return "", bad("malformed id %q", got)
	}
	if a.known[got] {
		if a.seen[got] {
			return "", bad("duplicate id %q", got)
		}
		a.seen[got] = true
		return got, nil
	}
	if _, dup := a.alias[got]; dup {
		return "", bad("duplicate id %q", got)
	}
	id := fresh()
	a.alias[got] = id
	return id, nil
}

// dep translates a dependency the model wrote: a proposed id becomes the id it was given, anything else is
// kept as written (ValidateDoc refuses one that names no slice).
func (a *idAllocator) dep(id string) string {
	if to, ok := a.alias[id]; ok && !a.known[id] {
		return to
	}
	return id
}

// ParseAIOutput strictly decodes the model's JSON into a Doc. prior (may be nil)
// is the document the round started from: ids that exist there are kept, "" ids
// and other well-formed ids get new numbers (dependencies follow), a malformed id is refused. sent (may be nil to skip the check)
// is the set of file paths the model was shown: a file outside it must be a clean relative path (a file the plan adds).
// New items start Checked. The result has passed every bound and the
// dependency check (ErrCycle for a cycle).
func ParseAIOutput(rawJSON []byte, prior *Doc, sent map[string]bool) (Doc, error) {
	var in aiDoc
	dec := json.NewDecoder(bytes.NewReader(rawJSON))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return Doc{}, bad("not a plan document: %v", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Doc{}, bad("data after the plan document")
	}
	if len(in.Items) > MaxItems || len(in.Questions) > MaxQuestions || len(in.Slices) > MaxSlices || len(in.OutOfScope) > MaxOutOfScope {
		return Doc{}, bad("too many entries")
	}
	alloc := newAllocator(prior)
	out := Doc{Summary: in.Summary, Items: []Item{}, Questions: []Question{}, OutOfScope: []string{}, Slices: []Slice{}}
	for _, x := range in.Items {
		id, err := alloc.resolve('i', x.ID)
		if err != nil {
			return Doc{}, err
		}
		files := append([]string{}, x.Files...)
		out.Items = append(out.Items, Item{ID: id, Title: x.Title, Description: x.Description, Files: files, Checked: true})
	}
	for _, x := range in.Questions {
		id, err := alloc.resolve('q', x.ID)
		if err != nil {
			return Doc{}, err
		}
		out.Questions = append(out.Questions, Question{ID: id, Text: x.Text})
	}
	out.OutOfScope = append(out.OutOfScope, in.OutOfScope...)
	for _, x := range in.Slices {
		id, err := alloc.resolve('s', x.ID)
		if err != nil {
			return Doc{}, err
		}
		out.Slices = append(out.Slices, Slice{ID: id, Title: x.Title, Instruction: x.Instruction, DependsOn: append([]string{}, x.DependsOn...),
			EstFiles: x.EstFiles, EstLines: x.EstLines, Notes: x.Notes})
	}
	// dependencies are translated after every slice has its id (a slice may depend on one listed later)
	// An empty string in depends_on is how a model writes "none" ([""]): it is dropped, not a dependency.
	for i := range out.Slices {
		deps := []string{}
		for _, d := range out.Slices[i].DependsOn {
			if d != "" {
				deps = append(deps, alloc.dep(d))
			}
		}
		out.Slices[i].DependsOn = deps
	}
	if err := ValidateDoc(out, sent); err != nil {
		return Doc{}, err
	}
	return out, nil
}

var idRE = map[byte]*regexp.Regexp{
	'i': regexp.MustCompile(`^i[0-9]{1,4}$`),
	'q': regexp.MustCompile(`^q[0-9]{1,4}$`),
	's': regexp.MustCompile(`^s[0-9]{1,4}$`),
}

// cleanRelPath reports whether p is a plain relative path inside a repository: no leading slash or dash, no
// backslash, no empty, "." or ".." segment, no trailing slash, and nothing under .git.
func cleanRelPath(p string) bool {
	if p == "" || p[0] == '/' || p[0] == '-' || strings.ContainsAny(p, "\\\x00") {
		return false
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." || seg == ".." || strings.EqualFold(seg, ".git") {
			return false
		}
	}
	return true
}

// ValidateDoc checks a whole document against every bound: counts, lengths,
// characters, well-formed and unique ids, files (when sent is not nil, only
// paths in it) and the slice dependencies (ErrCycle for a cycle). It is the
// single rule set behind ParseAIOutput and the one orchd applies again to what
// the broker returned.
func ValidateDoc(d Doc, sent map[string]bool) error {
	if len(d.Items) > MaxItems || len(d.Questions) > MaxQuestions || len(d.Slices) > MaxSlices || len(d.OutOfScope) > MaxOutOfScope {
		return bad("too many entries")
	}
	if err := CheckText(d.Summary, MaxSummary); err != nil {
		return err
	}
	ids := map[string]bool{}
	checkID := func(prefix byte, id string) error {
		if !idRE[prefix].MatchString(id) {
			return bad("malformed id %q", id)
		}
		if ids[id] {
			return bad("duplicate id %q", id)
		}
		ids[id] = true
		return nil
	}
	for _, x := range d.Items {
		if err := checkID('i', x.ID); err != nil {
			return err
		}
		if x.Title == "" {
			return bad("item without a title")
		}
		if err := firstErr(CheckText(x.Title, MaxItemTitle), CheckText(x.Description, MaxItemDesc), CheckText(x.Comment, MaxComment)); err != nil {
			return err
		}
		if len(x.Files) > MaxItemFiles {
			return bad("too many files on an item")
		}
		for _, f := range x.Files {
			if err := CheckText(f, MaxFilePath); err != nil || f == "" || strings.ContainsAny(f, "\n\t") {
				return bad("bad file path")
			}
			// A file the model was not shown is a file the plan adds (it does not exist yet): allowed only as a
			// clean relative path inside the repository.
			if sent != nil && !sent[f] && !cleanRelPath(f) {
				return bad("file %q was not shown to the model and is not a clean relative path", f)
			}
		}
	}
	for _, x := range d.Questions {
		if err := checkID('q', x.ID); err != nil {
			return err
		}
		if x.Text == "" {
			return bad("empty question")
		}
		if err := firstErr(CheckText(x.Text, MaxQuestionLen), CheckText(x.Answer, MaxAnswer)); err != nil {
			return err
		}
	}
	for _, s := range d.OutOfScope {
		if s == "" {
			return bad("empty out-of-scope entry")
		}
		if err := CheckText(s, MaxOutOfScopeLen); err != nil {
			return err
		}
	}
	for _, x := range d.Slices {
		if err := checkID('s', x.ID); err != nil {
			return err
		}
		if x.Title == "" || x.Instruction == "" {
			return bad("slice without a title or instruction")
		}
		if err := firstErr(CheckText(x.Title, MaxSliceTitle), CheckText(x.Instruction, MaxInstruction), CheckText(x.Notes, MaxSliceNotes)); err != nil {
			return err
		}
		if x.EstFiles < 0 || x.EstLines < 0 || x.EstFiles > maxEstimate || x.EstLines > maxEstimate {
			return bad("estimate out of range")
		}
		if len(x.DependsOn) > MaxSliceDeps {
			return bad("too many dependencies on a slice")
		}
	}
	_, err := TopoOrder(d)
	return err
}

func firstErr(errs ...error) error {
	for _, e := range errs {
		if e != nil {
			return e
		}
	}
	return nil
}

// MergeUserEdits puts the user's work back over the model's rewrite: items and
// slices the user edited keep the user's values (and come back when the model
// dropped them), check states, comments and answers always keep the prior
// values. Entries the user never touched follow the model.
func MergeUserEdits(prior, next Doc) Doc {
	pItems := map[string]Item{}
	for _, x := range prior.Items {
		pItems[x.ID] = x
	}
	out := next
	out.Items = make([]Item, 0, len(next.Items))
	have := map[string]bool{}
	for _, x := range next.Items {
		have[x.ID] = true
		if p, ok := pItems[x.ID]; ok {
			if p.Edited {
				x.Title, x.Description, x.Files = p.Title, p.Description, p.Files
			}
			x.Checked, x.Edited, x.Comment = p.Checked, p.Edited, p.Comment
		}
		out.Items = append(out.Items, x)
	}
	for _, p := range prior.Items {
		// a dropped item comes back when the user touched it: edited, unchecked ("do not do this") or commented
		if (p.Edited || !p.Checked || p.Comment != "") && !have[p.ID] {
			out.Items = append(out.Items, p)
		}
	}

	pAns := map[string]string{}
	for _, q := range prior.Questions {
		pAns[q.ID] = q.Answer
	}
	out.Questions = make([]Question, 0, len(next.Questions))
	for _, q := range next.Questions {
		if a, ok := pAns[q.ID]; ok {
			q.Answer = a
		}
		out.Questions = append(out.Questions, q)
	}

	pSl := map[string]Slice{}
	for _, s := range prior.Slices {
		pSl[s.ID] = s
	}
	out.Slices = make([]Slice, 0, len(next.Slices))
	haveSl := map[string]bool{}
	for _, s := range next.Slices {
		haveSl[s.ID] = true
		if p, ok := pSl[s.ID]; ok && p.Edited {
			s = p
		}
		out.Slices = append(out.Slices, s)
	}
	for _, p := range prior.Slices {
		if p.Edited && !haveSl[p.ID] {
			out.Slices = append(out.Slices, p)
		}
	}
	// Reviving must not break the document: over the cap, the model's own new slices (never the user's, never
	// ones that existed before) are cut from the end; a dependency on a slice that is gone is dropped.
	for len(out.Slices) > MaxSlices {
		cut := -1
		for i := len(out.Slices) - 1; i >= 0; i-- {
			if _, existed := pSl[out.Slices[i].ID]; !existed {
				cut = i
				break
			}
		}
		if cut < 0 {
			break
		}
		out.Slices = append(out.Slices[:cut:cut], out.Slices[cut+1:]...)
	}
	known := map[string]bool{}
	for _, s := range out.Slices {
		known[s.ID] = true
	}
	for i, s := range out.Slices {
		var deps []string
		for _, d := range s.DependsOn {
			if known[d] {
				deps = append(deps, d)
			}
		}
		if len(deps) != len(s.DependsOn) {
			out.Slices[i].DependsOn = deps
		}
	}
	return out
}

// MarkLarge returns the ids of slices estimated above LargeFiles or LargeLines.
func MarkLarge(d Doc) []string {
	var out []string
	for _, s := range d.Slices {
		if s.EstFiles > LargeFiles || s.EstLines > LargeLines {
			out = append(out, s.ID)
		}
	}
	return out
}

// TopoOrder returns the slice ids in execution order: a slice comes after all
// it depends on; among the ready ones, document order wins. An unknown
// dependency is ErrDocument, a cycle (or self-dependency) is ErrCycle.
func TopoOrder(d Doc) ([]string, error) {
	idx := map[string]int{}
	for i, s := range d.Slices {
		if _, dup := idx[s.ID]; dup {
			return nil, bad("duplicate slice id %q", s.ID)
		}
		idx[s.ID] = i
	}
	for _, s := range d.Slices {
		for _, dep := range s.DependsOn {
			if _, ok := idx[dep]; !ok {
				return nil, bad("slice %s depends on unknown slice %q", s.ID, dep)
			}
		}
	}
	done := map[string]bool{}
	order := make([]string, 0, len(d.Slices))
	for len(order) < len(d.Slices) {
		progressed := false
		for _, s := range d.Slices {
			if done[s.ID] {
				continue
			}
			ready := true
			for _, dep := range s.DependsOn {
				if !done[dep] {
					ready = false
					break
				}
			}
			if ready {
				done[s.ID] = true
				order = append(order, s.ID)
				progressed = true
				break // restart from the top: document order among the ready ones
			}
		}
		if !progressed {
			return nil, ErrCycle
		}
	}
	return order, nil
}

// ApprovalHash fingerprints everything an approval freezes: the slices (order,
// ids, titles, instructions, dependencies), the summary, the out-of-scope list,
// the unchecked items, and where the work goes (class, agent, branch). SHA-256, 64 hex digits.
func ApprovalHash(d Doc, class, agent, branch string) string {
	type hs struct {
		ID, Title, Instruction string
		DependsOn              []string
	}
	type hi struct{ ID, Title, Description string }
	canon := struct {
		Summary    string
		OutOfScope []string
		Unchecked  []hi
		Slices     []hs
		Class      string
		Agent      string
		Branch     string
	}{Summary: d.Summary, OutOfScope: nonNil(d.OutOfScope), Unchecked: []hi{}, Slices: []hs{}, Class: class, Agent: agent, Branch: branch}
	for _, it := range d.Items {
		if !it.Checked {
			canon.Unchecked = append(canon.Unchecked, hi{it.ID, it.Title, it.Description})
		}
	}
	for _, s := range d.Slices {
		canon.Slices = append(canon.Slices, hs{s.ID, s.Title, s.Instruction, nonNil(s.DependsOn)})
	}
	b, _ := json.Marshal(canon) // structs and slices only: deterministic
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
