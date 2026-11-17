package rules

import (
	"sort"
	"testing"
)

func ruleSet(vs []Violation) []string {
	var out []string
	seen := map[string]bool{}
	for _, v := range vs {
		if !seen[v.Rule] {
			seen[v.Rule] = true
			out = append(out, v.Rule)
		}
	}
	sort.Strings(out)
	return out
}

func hasViol(vs []Violation, rule string) bool {
	for _, v := range vs {
		if v.Rule == rule {
			return true
		}
	}
	return false
}

// A red base (each way base_not_green / base_unreliable can fire) with a
// green head: off, the base rules fire; on, they do not and the verdict is ok.
func TestRepairBaseRelaxesOnlyTheTwoBaseRules(t *testing.T) {
	green := okRun("a", "b")
	for name, base := range map[string]RunInfo{
		"base collection error":  {Results: Results{"pkg": Error}, RC: 1},
		"base no results":        {Results: Results{}, RC: 2},
		"base timed out":         {TimedOut: true},
		"base parse failed":      {ParseFailed: true, RC: 1},
		"base all failed":        {Results: Results{"x": Failed}, RC: 1},
		"base rc without reason": {Results: Results{"a": Passed}, RC: 1},
	} {
		off, _ := Evaluate(Input{Required: true, Base: base, Head: green})
		if !hasViol(off, RuleBaseNotGreen) && !hasViol(off, RuleBaseUnreliable) {
			t.Errorf("%s: off: no base rule fired: %v", name, ruleSet(off))
		}
		on, _ := Evaluate(Input{Required: true, Base: base, Head: green, RepairBase: true})
		if hasViol(on, RuleBaseNotGreen) || hasViol(on, RuleBaseUnreliable) {
			t.Errorf("%s: on: base rule still fired: %v", name, ruleSet(on))
		}
		if Verdict(on) != CategoryOK {
			t.Errorf("%s: on: verdict %s (%v)", name, Verdict(on), ruleSet(on))
		}
	}
}

// Every head rule, the regression rules and the protected-file approval stay
// exactly as they are with RepairBase on.
func TestRepairBaseKeepsEveryOtherRule(t *testing.T) {
	redBase := RunInfo{Results: Results{"pkg": Error}, RC: 1}
	goodBase := RunInfo{Results: Results{"a": Passed, "b": Passed}}
	cases := []struct {
		name string
		in   Input
		rule string
		cat  Category
	}{
		{"head no tests ran", Input{Base: redBase, Head: RunInfo{Results: Results{}, RC: 1}}, "no_tests_ran", CategoryIncomplete},
		{"head parse failed", Input{Base: redBase, Head: RunInfo{ParseFailed: true}}, "parse_failed", CategoryIncomplete},
		{"head timeout", Input{Base: redBase, Head: RunInfo{TimedOut: true}}, "timeout", CategoryIncomplete},
		{"head setup or collection error", Input{Base: redBase, Head: RunInfo{Results: Results{"pkg": Error, "a": Passed}, RC: 1}}, "setup_or_collection_error", CategoryIncomplete},
		{"head runner error", Input{Base: redBase, Head: RunInfo{Results: Results{"a": Passed}, RC: 3}}, "runner_error", CategoryIncomplete},
		{"regression", Input{Base: goodBase, Head: RunInfo{Results: Results{"a": Failed, "b": Passed}, RC: 1}}, "regression", CategoryBehavior},
		{"test missing", Input{Base: goodBase, Head: okRun("a")}, "test_missing", CategoryWeakened},
		{"test skipped", Input{Base: goodBase, Head: okRun("a").withStatus("b", Skipped)}, "test_skipped", CategoryWeakened},
		{"new test fails", Input{Base: redBase, Head: RunInfo{Results: Results{"a": Passed, "n": Failed}, RC: 1}}, "new_test_fails", CategoryBehavior},
		{"protected modified", Input{Base: redBase, Head: okRun("a"), ProtectedChanged: []string{"tests/t_test.go"}}, "protected_modified", CategoryWeakened},
		{"guarded added", Input{Base: redBase, Head: okRun("a"), AddedGuardedFiles: []string{"conftest.py"}}, "protected_modified", CategoryWeakened},
		{"dirty", Input{Base: redBase, Head: okRun("a"), Dirty: true}, "dirty_tree", CategoryIncomplete},
	}
	for _, c := range cases {
		for _, req := range []bool{true, false} {
			in := c.in
			in.Required = req
			off, _ := Evaluate(in)
			in.RepairBase = true
			on, _ := Evaluate(in)
			if !hasViol(on, c.rule) {
				t.Errorf("%s (required %v): on: %s did not fire: %v", c.name, req, c.rule, ruleSet(on))
			}
			if !hasViol(off, c.rule) {
				t.Errorf("%s (required %v): off: %s did not fire: %v", c.name, req, c.rule, ruleSet(off))
			}
			// on differs from off only by the two relaxed rules and repair_head_failing
			strip := func(vs []Violation) []string {
				var out []string
				for _, r := range ruleSet(vs) {
					if !RelaxedInRepair(r) && r != RuleRepairHeadFailing {
						out = append(out, r)
					}
				}
				return out
			}
			if a, b := strip(on), strip(off); len(a) != len(b) {
				t.Errorf("%s: on %v off %v", c.name, a, b)
			}
		}
	}
	// the protected-file approval still resolves protected_modified, and
	// only it
	on, _ := Evaluate(Input{Base: redBase, Head: okRun("a"), ProtectedChanged: []string{"tests/t_test.go"}, ApprovalHashValid: true, RepairBase: true})
	if len(on) != 0 {
		t.Fatalf("approved protected change in repair mode: %v", ruleSet(on))
	}
}

// A test failing at base AND at head is waived by the normal rules; in repair
// mode it is a violation (the repair must leave the base green).
func TestRepairHeadFailingClosesTheWaiverGap(t *testing.T) {
	in := Input{Required: true, Base: RunInfo{Results: Results{"a": Failed, "b": Passed}, RC: 1}, Head: RunInfo{Results: Results{"a": Failed, "b": Passed}, RC: 1}}
	off, w := Evaluate(in)
	if len(off) != 0 || len(w) != 1 || w[0] != "a" {
		t.Fatalf("off: %v waived %v", ruleSet(off), w)
	}
	in.RepairBase = true
	on, _ := Evaluate(in)
	if !hasViol(on, RuleRepairHeadFailing) || Verdict(on) != CategoryBehavior {
		t.Fatalf("on: %v", ruleSet(on))
	}
	// base all failed (base_not_green) and head still failing: the repair did nothing
	in = Input{Required: true, Base: RunInfo{Results: Results{"a": Failed}, RC: 1}, Head: RunInfo{Results: Results{"a": Failed}, RC: 1}, RepairBase: true}
	if on, _ := Evaluate(in); !hasViol(on, RuleRepairHeadFailing) || Verdict(on) == CategoryOK {
		t.Fatalf("unrepaired base passed: %v", ruleSet(on))
	}
	// base error, head failed: the same
	in = Input{Required: true, Base: RunInfo{Results: Results{"a": Error}, RC: 1}, Head: RunInfo{Results: Results{"a": Failed}, RC: 1}, RepairBase: true}
	if on, _ := Evaluate(in); !hasViol(on, RuleRepairHeadFailing) {
		t.Fatalf("base error head failed: %v", ruleSet(on))
	}
	// a skip at head of a test that did not pass at base stays waived
	in = Input{Required: true, Base: RunInfo{Results: Results{"a": Failed, "b": Passed}, RC: 1}, Head: RunInfo{Results: Results{"a": Skipped, "b": Passed}}, RepairBase: true}
	if on, _ := Evaluate(in); len(on) != 0 {
		t.Fatalf("skip: %v", ruleSet(on))
	}
}

func TestRepairScopeBoundaries(t *testing.T) {
	for _, c := range []struct {
		files  int
		lines  int64
		binary int
		over   bool
	}{
		{0, 0, 0, false}, {1, 1, 0, false}, {5, 150, 0, false}, {6, 150, 0, true}, {5, 151, 0, true}, {6, 151, 0, true},
		{1, 0, 1, true}, // a binary path has no line count: over the cap
	} {
		v, over := RepairScope(c.files, c.lines, c.binary)
		if over != c.over {
			t.Errorf("%+v: over %v", c, over)
		}
		if over && (v.Rule != RuleRepairTooLarge || v.Category != CategoryIncomplete) {
			t.Errorf("%+v: %+v", c, v)
		}
	}
	if RepairMaxFiles != 5 || RepairMaxLines != 150 {
		t.Fatal("caps changed")
	}
	if !RelaxedInRepair("base_not_green") || !RelaxedInRepair("base_unreliable") {
		t.Fatal("relaxed set")
	}
	for _, r := range []string{"no_tests_ran", "setup_or_collection_error", "regression", "protected_modified", "base_not_ancestor", "repair_too_large", ""} {
		if RelaxedInRepair(r) {
			t.Errorf("%s relaxed", r)
		}
	}
}
