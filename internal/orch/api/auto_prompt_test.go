package api

import (
	"testing"

	"aigate/internal/orch/steps"
)

// docs/65: the prompt of an automatic fix task is checked against the same limit
// as a submitted one, so steps keeps its own copy (it cannot import api).
func TestAutoPromptMaxIsTheSubmitLimit(t *testing.T) {
	if steps.AutoPromptMax != MaxPromptBytes {
		t.Fatalf("steps.AutoPromptMax %d, MaxPromptBytes %d", steps.AutoPromptMax, MaxPromptBytes)
	}
}
