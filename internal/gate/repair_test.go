package gate

import (
	"context"
	"strings"
	"testing"

	"aigate/internal/ledger"
	"aigate/internal/rules"
)

// redBase commits a base whose required check fails (no unit.flag), the
// repair task's starting point (docs/47).
func redBase(t *testing.T) (env, string) {
	t.Helper()
	e := setup(t)
	write(t, e.repo, ".aigate.yml", checkYAML(e.log, "", "unit"))
	write(t, e.repo, "src/a.txt", "a\n")
	write(t, e.repo, "tests/t.txt", "strict\n")
	return e, commit(t, e.repo, "red base")
}

func repairOpts(e env, base string) Options {
	o := e.opts(base)
	o.RepairBase = true
	return o
}

func TestRepairBaseOnlyRelaxesTheBaseRules(t *testing.T) {
	e, base := redBase(t)
	write(t, e.repo, "unit.flag", "")
	commit(t, e.repo, "repair")
	off, err := Run(context.Background(), e.opts(base))
	if err != nil {
		t.Fatal(err)
	}
	if off.Category != rules.CategoryIncomplete || !hasRule(off.Violations, "base_not_green") {
		t.Fatalf("off: %s %+v", off.Category, off.Violations)
	}
	on, err := Run(context.Background(), repairOpts(e, base))
	if err != nil {
		t.Fatal(err)
	}
	if on.Category != rules.CategoryOK || len(on.Violations) != 0 {
		t.Fatalf("on: %s %+v", on.Category, on.Violations)
	}
	// the ledger records that this run's base rules were relaxed (and the off run did not)
	id, _, _ := RepoID(e.repo)
	evs, err := ledger.Events(LedgerPath(e.home, id))
	if err != nil || len(evs) != 2 {
		t.Fatalf("ledger %v %d", err, len(evs))
	}
	if _, has := evs[0].Payload["repair_base"]; has {
		t.Fatal("off run marked repair")
	}
	if evs[1].Payload["repair_base"] != true {
		t.Fatalf("on run: %v", evs[1].Payload)
	}
}

func TestRepairBaseHeadStillMustBeGreen(t *testing.T) {
	// the repair did not fix anything: head still fails the check
	e, base := redBase(t)
	write(t, e.repo, "src/a.txt", "b\n")
	commit(t, e.repo, "no fix")
	r, err := Run(context.Background(), repairOpts(e, base))
	if err != nil {
		t.Fatal(err)
	}
	if r.Category == rules.CategoryOK || !hasRule(r.Violations, rules.RuleRepairHeadFailing) {
		t.Fatalf("got %s %+v", r.Category, r.Violations)
	}
}

func TestRepairBaseKeepsProtectedApproval(t *testing.T) {
	e, base := redBase(t)
	write(t, e.repo, "unit.flag", "")
	write(t, e.repo, "tests/t.txt", "weakened\n")
	commit(t, e.repo, "repair touching a test")
	r, err := Run(context.Background(), repairOpts(e, base))
	if err != nil {
		t.Fatal(err)
	}
	if r.Category != rules.CategoryWeakened || !hasRule(r.Violations, "protected_modified") || len(r.Approvals) != 1 || r.Approvals[0].Valid {
		t.Fatalf("got %s %+v %+v", r.Category, r.Violations, r.Approvals)
	}
}

func TestRepairScopeCap(t *testing.T) {
	lines := func(n int) string { return strings.Repeat("x\n", n) }
	for _, c := range []struct {
		name  string
		files map[string]string // besides unit.flag (empty: 1 path, 0 lines)
		over  bool
	}{
		{"5 files", map[string]string{"f1": "1\n", "f2": "1\n", "f3": "1\n", "f4": "1\n"}, false},
		{"6 files", map[string]string{"f1": "1\n", "f2": "1\n", "f3": "1\n", "f4": "1\n", "f5": "1\n"}, true},
		{"150 lines", map[string]string{"f1": lines(150)}, false},
		{"151 lines", map[string]string{"f1": lines(151)}, true},
		{"149 added plus a deleted line", map[string]string{"f1": lines(149), "src/a.txt": ""}, false},
		{"binary", map[string]string{"f1.bin": "\x00\x01\x02"}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, base := redBase(t)
			write(t, e.repo, "unit.flag", "")
			for n, body := range c.files {
				write(t, e.repo, n, body)
			}
			commit(t, e.repo, "repair")
			r, err := Run(context.Background(), repairOpts(e, base))
			if err != nil {
				t.Fatal(err)
			}
			if got := hasRule(r.Violations, rules.RuleRepairTooLarge); got != c.over {
				t.Fatalf("over %v: %s %+v", got, r.Category, r.Violations)
			}
			if c.over && r.Category != rules.CategoryIncomplete {
				t.Fatalf("category %s", r.Category)
			}
			// an ordinary run never counts the scope
			off, err := Run(context.Background(), e.opts(base))
			if err != nil {
				t.Fatal(err)
			}
			if hasRule(off.Violations, rules.RuleRepairTooLarge) {
				t.Fatal("scope cap outside repair mode")
			}
		})
	}
}

func TestRepairBaseNotFromConfigOrInitial(t *testing.T) {
	// .aigate.yml cannot switch repair mode on: the strict config refuses the key
	e := setup(t)
	write(t, e.repo, ".aigate.yml", checkYAML(e.log, "", "unit")+"repair_base: true\n")
	base := commit(t, e.repo, "red base with a repair key")
	write(t, e.repo, "unit.flag", "")
	commit(t, e.repo, "head")
	if _, err := Run(context.Background(), e.opts(base)); err == nil {
		t.Fatal("config with repair_base accepted")
	}
	// initial mode has no base to relax
	e2, _ := redBase(t)
	o := e2.initialOpts()
	o.RepairBase = true
	if _, err := Run(context.Background(), o); err == nil || !strings.Contains(err.Error(), "repair") {
		t.Fatalf("initial repair: %v", err)
	}
}
