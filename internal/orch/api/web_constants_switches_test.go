package api

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"aigate/internal/registrymsg"
)

// checkSwitchConstants is the "switches" subtest of TestConstantsAgreeWithWeb
// (docs/42): the console's switch names, the set_flag name list, the screen
// labels and the two preview marks are pinned to Go. A missing constant or file
// is a failure, never a skip.
func checkSwitchConstants(t *testing.T) {
	b, err := os.ReadFile("../web/static/views/projects.js")
	if err != nil {
		t.Fatalf("web/static/views/projects.js must exist and be readable: %v", err)
	}
	js := string(b)
	one := func(pat, what string) string {
		m := regexp.MustCompile(pat).FindStringSubmatch(js)
		if m == nil {
			t.Fatalf("%s not found", what)
		}
		return m[1]
	}
	jsList := func(name string) []string {
		body := one(`(?m)^export const `+name+` = \[([^\]]*)\];\s*$`, "JS list constant "+name)
		var out []string
		for _, m := range regexp.MustCompile(`'([^']*)'`).FindAllStringSubmatch(body, -1) {
			out = append(out, m[1])
		}
		return out
	}
	jsString := func(name string) string {
		return one(`(?m)^export const `+name+` = '([^']*)';\s*$`, "JS string constant "+name)
	}
	if got, want := strings.Join(jsList("SWITCH_FLAGS"), ","), strings.Join(registrymsg.SwitchFlags, ","); got != want {
		t.Errorf("SWITCH_FLAGS %q != %q", got, want)
	}
	if got, want := strings.Join(jsList("SET_FLAG_NAMES"), ","), strings.Join(registrymsg.SetFlagNames, ","); got != want {
		t.Errorf("SET_FLAG_NAMES %q != %q", got, want)
	}
	labels := one(`(?m)^export const SWITCH_LABELS = \{(.*)\};\s*$`, "SWITCH_LABELS")
	jsLabels := map[string]string{}
	for _, m := range regexp.MustCompile(`([a-z_]+): '([^']*)'`).FindAllStringSubmatch(labels, -1) {
		jsLabels[m[1]] = m[2]
	}
	if len(jsLabels) != len(switchLabels) {
		t.Errorf("SWITCH_LABELS has %d entries, Go %d", len(jsLabels), len(switchLabels))
	}
	for _, f := range registrymsg.SwitchFlags {
		if switchLabels[f] == "" || jsLabels[f] != switchLabels[f] {
			t.Errorf("label of %s: JS %q, Go %q", f, jsLabels[f], switchLabels[f])
		}
	}
	if got := jsString("SWITCH_ON_MARK"); got != switchOnMark {
		t.Errorf("SWITCH_ON_MARK %q != %q", got, switchOnMark)
	}
	if got := jsString("SWITCH_OFF_MARK"); got != switchOffMark {
		t.Errorf("SWITCH_OFF_MARK %q != %q", got, switchOffMark)
	}
	// the marks are really in the server's sentences, once, for the right label, and never with an AI mark
	for _, f := range registrymsg.SwitchFlags {
		for _, v := range []bool{true, false} {
			pv := previewSentences(registryChange{Action: registrymsg.ActionSetFlag, Subject: "a", Fields: map[string]any{"flag": f, "value": v}})
			want, other := switchOnMark, switchOffMark
			if !v {
				want, other = other, want
			}
			n, labelled := 0, false
			for _, line := range pv {
				if strings.Contains(line, want) {
					n++
					labelled = strings.Contains(line, "'"+switchLabels[f]+"'")
				}
				if strings.Contains(line, other) || strings.Contains(line, jsString("AI_ON_MARK")) || strings.Contains(line, jsString("AI_OFF_MARK")) {
					t.Errorf("%s=%v: a foreign mark in %q", f, v, line)
				}
			}
			if n != 1 || !labelled {
				t.Errorf("%s=%v: preview %q", f, v, pv)
			}
		}
	}
}
