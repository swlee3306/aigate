package steps

import (
	"context"

	"aigate/internal/orch/broker"
)

// Project switches (docs/42 P-D4). The broker is the authority: create_mr,
// review_mr and post_review refuse with switched_off when the project's
// switch is off. orchd only skips early where skipping saves real work: a CLI
// reviewer (claude, codex) runs on the agent VM before post_review, so its
// switch is read first. A failed read skips nothing (the broker still refuses).

// cliReviewSwitchedOff reports whether the registry row of repo is a
// provider-linked row whose switch of reviewer is off.
func (b *BrokerMR) cliReviewSwitchedOff(ctx context.Context, repo, reviewer string) bool {
	if b.Client == nil {
		return false
	}
	rv, oerr := b.Client.Projects(ctx)
	if oerr != nil || rv == nil {
		return false
	}
	for _, p := range rv.Projects {
		if p.Path != repo || p.Provider == nil || p.Remote == nil {
			continue
		}
		switch reviewer {
		case reviewerClaude:
			return !broker.SwitchOn(p.ReviewClaude)
		case reviewerCodex:
			return !broker.SwitchOn(p.ReviewCodex)
		}
	}
	return false
}
