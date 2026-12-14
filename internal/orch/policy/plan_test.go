package policy

import (
	"strings"
	"testing"
)

func TestPolicyPlanKindKnown(t *testing.T) {
	p, err := Parse([]byte(strings.Replace(good, "notify]", "notify, plan]", 1)))
	if err != nil {
		t.Fatalf("an allowlist naming plan: %v", err)
	}
	found := false
	for _, k := range p.Allowlist {
		found = found || k == "plan"
	}
	if !found {
		t.Fatalf("allowlist = %v, want plan in it", p.Allowlist)
	}
	if err := Floor("plan"); err != nil {
		t.Fatalf("the hard floor must not refuse plan: %v", err)
	}
}

func TestPolicyPlanAIModeDefaultsToAPI(t *testing.T) {
	g, _ := Parse([]byte(good))
	if g.PlanAIMode() != "api" {
		t.Fatalf("default mode %q, want api", g.PlanAIMode())
	}
	explicit, err := Parse([]byte(good + "plan_ai_mode: api\n"))
	if err != nil || explicit.PlanAIMode() != "api" {
		t.Fatalf("explicit api: %v %q", err, explicit.PlanAIMode())
	}
}

func TestPolicyPlanAIModeRejectsOthersInP1(t *testing.T) {
	for _, v := range []string{"claude", "codex", "x", "API", "''", "[api]"} {
		if _, err := Parse([]byte(good + "plan_ai_mode: " + v + "\n")); err == nil {
			t.Errorf("plan_ai_mode %s accepted", v)
		}
	}
}

func TestPolicyHashUnchangedWithoutPlanKeys(t *testing.T) {
	g, _ := Parse([]byte(good))
	if g.Hash() != "24779c3622572f07ce37a8ae908dff313d22755db35150840a57765aa26e22c2" {
		t.Fatalf("the hash of a policy without plan keys changed: %s", g.Hash())
	}
	explicit, _ := Parse([]byte(good + "plan_ai_mode: api\n"))
	if explicit.Hash() != g.Hash() {
		t.Fatal("api is the default, so naming it must not change the hash")
	}
	withKind, _ := Parse([]byte(strings.Replace(good, "notify]", "notify, plan]", 1)))
	if withKind.Hash() == g.Hash() {
		t.Fatal("allowing plan is a change of meaning and must change the hash")
	}
}
