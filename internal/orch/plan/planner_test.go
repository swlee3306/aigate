package plan

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	obroker "aigate/internal/orch/broker"
	"aigate/internal/plandoc"
)

type fakeDoer struct {
	op    string
	args  []byte
	reply string
	oerr  *obroker.OpError
}

func (f *fakeDoer) Do(_ context.Context, op string, args any) (json.RawMessage, *obroker.OpError) {
	f.op = op
	f.args, _ = json.Marshal(args)
	if f.oerr != nil {
		return nil, f.oerr
	}
	return json.RawMessage(f.reply), nil
}

const goodReply = `{"doc":{"summary":"s","items":[{"id":"i1","title":"a","description":"","files":["a.go"],"checked":true,"edited":false,"comment":""},{"id":"i2","title":"b","description":"","files":[],"checked":true,"edited":false,"comment":""}],
"questions":[],"out_of_scope":[],"slices":[{"id":"s1","title":"t","instruction":"do","depends_on":[],"est_files":1,"est_lines":5,"notes":"","edited":false}]},
"usage":{"input_tokens":120,"output_tokens":45}}`

func input() Input {
	return Input{Repo: "/r", Requirement: "req", Selection: "sel-1", Note: "keep it small",
		Files:   []File{{Path: "a.go", Content: "package a"}},
		Prior:   &plandoc.Doc{Summary: "old", Items: []plandoc.Item{{ID: "i1", Title: "a", Edited: true}}},
		Answers: []plandoc.Answer{{ID: "q1", Text: "the first"}}}
}

func TestAPIPlannerSendsPriorAndAnswersAndRevalidates(t *testing.T) {
	f := &fakeDoer{reply: goodReply}
	p := NewAPIPlanner(f)
	if p.Mode() != "api" {
		t.Fatalf("mode %q", p.Mode())
	}
	doc, u, err := p.Plan(context.Background(), input())
	if err != nil {
		t.Fatal(err)
	}
	if f.op != "plan" {
		t.Fatalf("op %q, want plan", f.op)
	}
	var sent map[string]json.RawMessage
	if err := json.Unmarshal(f.args, &sent); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"repo", "requirement", "files", "selection", "prior", "answers", "note"} {
		if _, ok := sent[k]; !ok {
			t.Errorf("argument %q missing from %s", k, f.args)
		}
	}
	if !strings.Contains(string(sent["prior"]), `"old"`) || !strings.Contains(string(sent["answers"]), "the first") || !strings.Contains(string(sent["files"]), "package a") {
		t.Errorf("prior, answers or files did not travel: %s", f.args)
	}
	if len(doc.Items) != 2 || doc.Items[1].ID != "i2" || u.InputTokens != 120 || u.OutputTokens != 45 {
		t.Fatalf("doc %+v usage %+v", doc, u)
	}

	// the same rules apply again to what came back
	for name, reply := range map[string]string{
		"unsafe file not sent": strings.Replace(goodReply, `"files":["a.go"]`, `"files":["../zz.go"]`, 1),
		"duplicate id":         strings.Replace(goodReply, `"id":"i2"`, `"id":"i1"`, 1),
		"cycle":                strings.Replace(goodReply, `"depends_on":[]`, `"depends_on":["s1"]`, 1),
		"unknown field":        strings.Replace(goodReply, `"usage"`, `"extra":1,"usage"`, 1),
		"not an object":        `[]`,
	} {
		_, _, err := NewAPIPlanner(&fakeDoer{reply: reply}).Plan(context.Background(), input())
		if err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestAPIPlannerPassesBrokerErrorCode(t *testing.T) {
	f := &fakeDoer{oerr: &obroker.OpError{Code: "budget_exceeded"}}
	_, _, err := NewAPIPlanner(f).Plan(context.Background(), input())
	var oe *obroker.OpError
	if !errors.As(err, &oe) || oe.Code != "budget_exceeded" {
		t.Fatalf("err = %v, want the broker's OpError with its code", err)
	}
}

type stubPlanner struct{ calls int }

func (s *stubPlanner) Mode() string { return "stub" }
func (s *stubPlanner) Plan(context.Context, Input) (plandoc.Doc, Usage, error) {
	s.calls++
	return plandoc.Doc{Summary: "x"}, Usage{}, nil
}

func TestPlannerInterfaceIsSwappable(t *testing.T) {
	var p Planner = &stubPlanner{}
	if _, _, err := p.Plan(context.Background(), input()); err != nil {
		t.Fatal(err)
	}
	var api Planner = NewAPIPlanner(&fakeDoer{reply: goodReply})
	for _, x := range []Planner{p, api} {
		if x.Mode() == "" {
			t.Error("a planner without a mode")
		}
	}
}

func TestAPIPlannerRefusesARequestTooBigForTheWire(t *testing.T) {
	f := &fakeDoer{reply: goodReply}
	in := input()
	in.Files = []File{{Path: "a.go", Content: strings.Repeat("x", 2<<20)}}
	_, _, err := NewAPIPlanner(f).Plan(context.Background(), in)
	var oe *obroker.OpError
	if !errors.As(err, &oe) || oe.Code != obroker.CodeTooLarge || !oe.Unsent {
		t.Fatalf("err = %v, want an unsent too_large", err)
	}
	if f.op != "" {
		t.Error("the broker was called with a request that cannot fit")
	}
}
