package plandoc

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func raw(s string) []byte { return []byte(s) }

const okAI = `{"summary":"s","items":[{"id":"","title":"t1","description":"d","files":["a.go"]}],"questions":[],"out_of_scope":[],"slices":[{"id":"","title":"x","instruction":"do x","depends_on":[],"est_files":1,"est_lines":10,"notes":""}]}`

func TestParseRejectsUnknownFieldAndBounds(t *testing.T) {
	sent := map[string]bool{"a.go": true}
	if _, err := ParseAIOutput(raw(okAI), nil, sent); err != nil {
		t.Fatalf("baseline: %v", err)
	}
	slice := func(i int) string {
		return fmt.Sprintf(`{"id":"","title":"t%d","instruction":"i","depends_on":[],"est_files":1,"est_lines":1,"notes":""}`, i)
	}
	item := func(i int) string {
		return fmt.Sprintf(`{"id":"","title":"t%d","description":"d","files":[]}`, i)
	}
	join := func(n int, f func(int) string) string {
		var p []string
		for i := 0; i < n; i++ {
			p = append(p, f(i))
		}
		return strings.Join(p, ",")
	}
	cases := map[string]string{
		"unknown field":    `{"summary":"s","items":[],"questions":[],"out_of_scope":[],"slices":[],"extra":1}`,
		"13 slices":        `{"summary":"s","items":[],"questions":[],"out_of_scope":[],"slices":[` + join(13, slice) + `]}`,
		"31 items":         `{"summary":"s","items":[` + join(31, item) + `],"questions":[],"out_of_scope":[],"slices":[]}`,
		"long instruction": `{"summary":"s","items":[],"questions":[],"out_of_scope":[],"slices":[{"id":"","title":"t","instruction":"` + strings.Repeat("x", 1501) + `","depends_on":[],"est_files":1,"est_lines":1,"notes":""}]}`,
		"long summary":     `{"summary":"` + strings.Repeat("s", 601) + `","items":[],"questions":[],"out_of_scope":[],"slices":[]}`,
		"trailing data":    okAI + `{}`,
	}
	for name, in := range cases {
		if _, err := ParseAIOutput(raw(in), nil, sent); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := ParseAIOutput(raw(`{"summary":"s","items":[],"questions":[],"out_of_scope":[],"slices":[`+join(12, slice)+`]}`), nil, sent); err != nil {
		t.Errorf("12 slices must be accepted: %v", err)
	}
}

func TestParseKeepsKnownIDsAndAssignsNew(t *testing.T) {
	prior := &Doc{Items: []Item{{ID: "i1", Title: "a"}, {ID: "i2", Title: "b"}}}
	in := `{"summary":"s","items":[{"id":"i1","title":"a","description":"","files":[]},{"id":"","title":"new","description":"","files":[]}],"questions":[],"out_of_scope":[],"slices":[]}`
	d, err := ParseAIOutput(raw(in), prior, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Items) != 2 || d.Items[0].ID != "i1" || d.Items[1].ID != "i3" {
		t.Fatalf("ids = %+v, want i1 kept and i3 assigned (i2 was in the prior doc, so the next free number is 3)", d.Items)
	}
}

func TestParseRejectsMalformedOrDuplicateID(t *testing.T) {
	prior := &Doc{Items: []Item{{ID: "i1"}}}
	malformed := `{"summary":"s","items":[{"id":"x9","title":"t","description":"","files":[]}],"questions":[],"out_of_scope":[],"slices":[]}`
	wrongKind := `{"summary":"s","items":[],"questions":[{"id":"i1","text":"t"}],"out_of_scope":[],"slices":[]}`
	dup := `{"summary":"s","items":[{"id":"i1","title":"t","description":"","files":[]},{"id":"i1","title":"u","description":"","files":[]}],"questions":[],"out_of_scope":[],"slices":[]}`
	dupNew := `{"summary":"s","items":[{"id":"i7","title":"t","description":"","files":[]},{"id":"i7","title":"u","description":"","files":[]}],"questions":[],"out_of_scope":[],"slices":[]}`
	for name, in := range map[string]string{"malformed": malformed, "wrong kind": wrongKind, "duplicate": dup, "duplicate proposal": dupNew} {
		if _, err := ParseAIOutput(raw(in), prior, nil); err == nil {
			t.Errorf("%s id accepted", name)
		}
	}
}

// Found on the real server (2026-12-14): the model names its NEW entries itself (q1, s1, s2...) because a new
// slice must be nameable for others to depend on it. Those ids are proposals: orchd gives the entries its own ids
// and translates the dependencies; a dependency on an id nobody proposed is still refused.
func TestParseTreatsUnknownWellFormedIDsAsProposalsAndRemapsDependencies(t *testing.T) {
	in := `{"summary":"s","items":[{"id":"i1","title":"t","description":"","files":[]}],"questions":[{"id":"q1","text":"q?"}],"out_of_scope":[],
		"slices":[` + sl("s1", "") + `,` + sl("s7", `"s1","s9"`) + `,` + sl("s9", "") + `]}`
	d, err := ParseAIOutput(raw(in), nil, nil)
	if err != nil {
		t.Fatalf("a first draft with model-chosen ids was refused: %v", err)
	}
	if d.Items[0].ID != "i1" || d.Questions[0].ID != "q1" {
		t.Errorf("ids: %+v %+v", d.Items, d.Questions)
	}
	if d.Slices[0].ID != "s1" || d.Slices[1].ID != "s2" || d.Slices[2].ID != "s3" {
		t.Fatalf("slice ids %s %s %s, want s1 s2 s3", d.Slices[0].ID, d.Slices[1].ID, d.Slices[2].ID)
	}
	if got := d.Slices[1].DependsOn; len(got) != 2 || got[0] != "s1" || got[1] != "s3" {
		t.Errorf("dependencies not translated (s7 depends on s1 and the LATER s9 = s3): %v", got)
	}
	bad := `{"summary":"s","items":[],"questions":[],"out_of_scope":[],"slices":[` + sl("s1", `"s5"`) + `]}`
	if _, err := ParseAIOutput(raw(bad), nil, nil); err == nil {
		t.Errorf("a dependency on an id nobody proposed was accepted")
	}
}

func sl(id, deps string) string {
	return fmt.Sprintf(`{"id":"%s","title":"t","instruction":"i","depends_on":[%s],"est_files":1,"est_lines":1,"notes":""}`, id, deps)
}

func TestParseRejectsDependencyCycleAndMissingDep(t *testing.T) {
	prior := &Doc{Slices: []Slice{{ID: "s1"}, {ID: "s2"}}}
	pre := `{"summary":"s","items":[],"questions":[],"out_of_scope":[],"slices":[`
	cycle := pre + sl("s1", `"s2"`) + "," + sl("s2", `"s1"`) + `]}`
	self := pre + sl("s1", `"s1"`) + `]}`
	missing := pre + sl("s1", `"s7"`) + `]}`
	if _, err := ParseAIOutput(raw(cycle), prior, nil); !errors.Is(err, ErrCycle) {
		t.Errorf("cycle: %v, want ErrCycle", err)
	}
	if _, err := ParseAIOutput(raw(self), prior, nil); !errors.Is(err, ErrCycle) {
		t.Errorf("self dependency: %v, want ErrCycle", err)
	}
	if _, err := ParseAIOutput(raw(missing), prior, nil); err == nil {
		t.Error("dependency on a missing slice accepted")
	}
}

func TestParseRejectsUnsafeFileNotSent(t *testing.T) {
	for _, f := range []string{"../secret.go", "/etc/passwd", ".git/config", "a/../../b", `a\b.go`, "-rf", "a//b", "./a.go", "a/"} {
		in := `{"summary":"s","items":[{"id":"","title":"t","description":"","files":["` + strings.ReplaceAll(f, `\`, `\\`) + `"]}],"questions":[],"out_of_scope":[],"slices":[]}`
		if _, err := ParseAIOutput(raw(in), nil, map[string]bool{"a.go": true}); err == nil {
			t.Errorf("%q: an unsafe path that was never sent to the model was accepted", f)
		}
	}
}

// A plan that adds files names files that do not exist yet, so they were never shown to the model.
func TestParseAcceptsNewCleanFile(t *testing.T) {
	in := `{"summary":"s","items":[{"id":"","title":"t","description":"","files":["trial-a.txt","docs/new.md"]}],"questions":[],"out_of_scope":[],"slices":[]}`
	if _, err := ParseAIOutput(raw(in), nil, map[string]bool{"a.go": true}); err != nil {
		t.Fatalf("a new file with a clean relative path was refused: %v", err)
	}
}

func TestMergeRestoresEditedAndDeleted(t *testing.T) {
	prior := Doc{
		Items:  []Item{{ID: "i1", Title: "mine", Description: "my words", Edited: true, Checked: true}, {ID: "i2", Title: "plain", Checked: true}},
		Slices: []Slice{{ID: "s1", Title: "mine", Instruction: "my instruction", Edited: true}},
	}
	next := Doc{
		Items:  []Item{{ID: "i1", Title: "AI rewrote", Checked: true}}, // i1 changed, i2 dropped
		Slices: []Slice{{ID: "s2", Title: "other", Instruction: "x"}},  // s1 deleted by the AI
	}
	got := MergeUserEdits(prior, next)
	if got.Items[0].Title != "mine" || got.Items[0].Description != "my words" {
		t.Errorf("edited item not restored: %+v", got.Items[0])
	}
	for _, it := range got.Items {
		if it.ID == "i2" {
			t.Errorf("an unedited item the AI dropped must stay dropped")
		}
	}
	var s1 *Slice
	for i := range got.Slices {
		if got.Slices[i].ID == "s1" {
			s1 = &got.Slices[i]
		}
	}
	if s1 == nil || s1.Instruction != "my instruction" {
		t.Errorf("a slice the user edited and the AI deleted must come back: %+v", got.Slices)
	}
}

func TestMergeKeepsCheckedAndAnswers(t *testing.T) {
	prior := Doc{
		Items:     []Item{{ID: "i1", Title: "a", Checked: false, Comment: "skip this"}},
		Questions: []Question{{ID: "q1", Text: "which?", Answer: "the first"}},
	}
	next := Doc{
		Items:     []Item{{ID: "i1", Title: "a", Checked: true}, {ID: "i2", Title: "new", Checked: true}},
		Questions: []Question{{ID: "q1", Text: "which one?"}},
	}
	got := MergeUserEdits(prior, next)
	if got.Items[0].Checked || got.Items[0].Comment != "skip this" {
		t.Errorf("the AI changed a check state or lost a comment: %+v", got.Items[0])
	}
	if !got.Items[1].Checked {
		t.Errorf("a new item starts checked")
	}
	if got.Questions[0].Answer != "the first" {
		t.Errorf("answer lost: %+v", got.Questions[0])
	}
}

func TestMarkLarge(t *testing.T) {
	d := Doc{Slices: []Slice{
		{ID: "s1", EstFiles: 5, EstLines: 150},
		{ID: "s2", EstFiles: 6, EstLines: 150},
		{ID: "s3", EstFiles: 5, EstLines: 151},
	}}
	got := MarkLarge(d)
	if len(got) != 2 || got[0] != "s2" || got[1] != "s3" {
		t.Fatalf("large = %v, want [s2 s3]", got)
	}
}

func TestTopoOrderStable(t *testing.T) {
	d := Doc{Slices: []Slice{
		{ID: "s1", DependsOn: []string{"s3"}},
		{ID: "s2"},
		{ID: "s3"},
		{ID: "s4", DependsOn: []string{"s1"}},
	}}
	got, err := TopoOrder(d)
	if err != nil || strings.Join(got, ",") != "s2,s3,s1,s4" {
		t.Fatalf("order = %v, %v; want s2,s3,s1,s4 (document order among the ready ones)", got, err)
	}
	d.Slices[2].DependsOn = []string{"s4"}
	if _, err := TopoOrder(d); !errors.Is(err, ErrCycle) {
		t.Fatalf("cycle: %v, want ErrCycle", err)
	}
}

func TestApprovalHashChangesOnAnyChange(t *testing.T) {
	base := func() Doc {
		return Doc{Summary: "s", OutOfScope: []string{"x"},
			Items:  []Item{{ID: "i1", Title: "a", Checked: true}},
			Slices: []Slice{{ID: "s1", Title: "a", Instruction: "do a"}, {ID: "s2", Title: "b", Instruction: "do b", DependsOn: []string{"s1"}}}}
	}
	h0 := ApprovalHash(base(), "registered", "claude", "main")
	if len(h0) != 64 {
		t.Fatalf("hash length %d, want 64", len(h0))
	}
	if h0 != ApprovalHash(base(), "registered", "claude", "main") {
		t.Fatal("not deterministic")
	}
	mut := map[string]func() string{
		"instruction": func() string {
			d := base()
			d.Slices[0].Instruction = "do a!"
			return ApprovalHash(d, "registered", "claude", "main")
		},
		"order": func() string {
			d := base()
			d.Slices[0], d.Slices[1] = d.Slices[1], d.Slices[0]
			return ApprovalHash(d, "registered", "claude", "main")
		},
		"unchecked": func() string {
			d := base()
			d.Items[0].Checked = false
			return ApprovalHash(d, "registered", "claude", "main")
		},
		"class":        func() string { return ApprovalHash(base(), "new", "claude", "main") },
		"agent":        func() string { return ApprovalHash(base(), "registered", "codex", "main") },
		"branch":       func() string { return ApprovalHash(base(), "registered", "claude", "dev") },
		"out of scope": func() string { d := base(); d.OutOfScope = nil; return ApprovalHash(d, "registered", "claude", "main") },
	}
	for name, f := range mut {
		if f() == h0 {
			t.Errorf("hash did not change when the %s changed", name)
		}
	}
}

func TestCheckTextRejectsDelimitersAndControls(t *testing.T) {
	for name, s := range map[string]string{
		"open delimiter":  "hi <<<ORCH-DATA x",
		"close delimiter": "x ORCH-DATA>>> y",
		"control":         "a\x00b",
		"escape":          "a\x1bb",
		"too long":        strings.Repeat("x", 11),
	} {
		if err := CheckText(s, 10); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if err := CheckText("line one\nline two\ttabbed 한글", 50); err != nil {
		t.Errorf("a normal multi-line text was refused: %v", err)
	}
}

func TestValidateDocAcceptsParsedOutputAndRefusesTheRest(t *testing.T) {
	sent := map[string]bool{"a.go": true}
	d, err := ParseAIOutput(raw(okAI), nil, sent)
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateDoc(d, sent); err != nil {
		t.Fatalf("a document ParseAIOutput produced must validate: %v", err)
	}
	mut := map[string]func(*Doc){
		"duplicate item id": func(x *Doc) { x.Items = append(x.Items, x.Items[0]) },
		"malformed id":      func(x *Doc) { x.Items[0].ID = "x1" },
		"empty id":          func(x *Doc) { x.Slices[0].ID = "" },
		"unsafe file":       func(x *Doc) { x.Items[0].Files = []string{"../zzz.go"} },
		"delimiter in text": func(x *Doc) { x.Summary = "a " + DelimOpen },
		"13 slices": func(x *Doc) {
			for len(x.Slices) < 13 {
				n := x.Slices[0]
				n.ID = fmt.Sprintf("s%d", len(x.Slices)+2)
				x.Slices = append(x.Slices, n)
			}
		},
		"self dependency":    func(x *Doc) { x.Slices[0].DependsOn = []string{x.Slices[0].ID} },
		"unknown dependency": func(x *Doc) { x.Slices[0].DependsOn = []string{"s77"} },
		"long answer":        func(x *Doc) { x.Questions = []Question{{ID: "q1", Text: "t", Answer: strings.Repeat("a", 501)}} },
		"long comment":       func(x *Doc) { x.Items[0].Comment = strings.Repeat("c", 301) },
	}
	for name, f := range mut {
		c, _ := ParseAIOutput(raw(okAI), nil, sent)
		f(&c)
		if err := ValidateDoc(c, sent); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// Review I3: an item the user unchecked (or commented) and the model then dropped must come back, or the
// "do not do this" list silently loses it and the model can re-add the same work as a new, checked item.
func TestMergeRevivesUncheckedAndCommentedItemsTheModelDropped(t *testing.T) {
	prior := Doc{Items: []Item{
		{ID: "i1", Title: "delete legacy API", Checked: false},
		{ID: "i2", Title: "rename", Checked: true, Comment: "keep the old name too"},
		{ID: "i3", Title: "plain", Checked: true},
	}}
	next := Doc{Items: []Item{{ID: "i4", Title: "something new", Checked: true}}}
	got := MergeUserEdits(prior, next)
	ids := map[string]Item{}
	for _, x := range got.Items {
		ids[x.ID] = x
	}
	if _, ok := ids["i1"]; !ok || ids["i1"].Checked {
		t.Errorf("the unchecked item was lost or re-checked: %+v", got.Items)
	}
	if _, ok := ids["i2"]; !ok {
		t.Errorf("the commented item was lost: %+v", got.Items)
	}
	if _, ok := ids["i3"]; ok {
		t.Errorf("an untouched item the model dropped must stay dropped: %+v", got.Items)
	}
}

// Review I3 (second part): reviving an edited slice must not break the document (13 slices, a dependency on a
// slice the model dropped), or a paid round ends in bad_plan with no way out.
func TestMergeKeepsRevivedSlicesWithinLimitsAndDependenciesValid(t *testing.T) {
	prior := Doc{
		Summary: "s",
		Items:   []Item{{ID: "i1", Title: "t", Checked: true}},
		Slices:  []Slice{{ID: "s1", Title: "mine", Instruction: "my words", Edited: true}},
	}
	next := Doc{Summary: "s", Items: []Item{{ID: "i1", Title: "t", Checked: true}}}
	for i := 2; i <= 13; i++ { // twelve new slices from the model, the first depends on the dropped s1
		s := Slice{ID: fmt.Sprintf("s%d", i), Title: "t", Instruction: "do it"}
		if i == 2 {
			s.DependsOn = []string{"s1"}
		}
		next.Slices = append(next.Slices, s)
	}
	got := MergeUserEdits(prior, next)
	if err := ValidateDoc(got, nil); err != nil {
		t.Fatalf("the merged document is invalid: %v", err)
	}
	if len(got.Slices) > MaxSlices {
		t.Fatalf("%d slices", len(got.Slices))
	}
	found := false
	for _, s := range got.Slices {
		if s.ID == "s1" && s.Instruction == "my words" {
			found = true
		}
	}
	if !found {
		t.Errorf("the user's edited slice must survive: %+v", got.Slices)
	}
}

// Found on the real server: the model writes "no dependency" as [""].
func TestParseDropsEmptyDependencyStrings(t *testing.T) {
	in := `{"summary":"s","items":[],"questions":[],"out_of_scope":[],"slices":[` + sl("s1", `""`) + `,` + sl("s2", `"","s1"`) + `]}`
	d, err := ParseAIOutput(raw(in), nil, nil)
	if err != nil {
		t.Fatalf("%v", err)
	}
	if len(d.Slices[0].DependsOn) != 0 || len(d.Slices[1].DependsOn) != 1 || d.Slices[1].DependsOn[0] != "s1" {
		t.Errorf("deps: %v %v", d.Slices[0].DependsOn, d.Slices[1].DependsOn)
	}
}
