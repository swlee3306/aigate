package broker

import (
	"context"
	"encoding/json"
)

// PR states the broker's pr_state op answers (docs/75).
const (
	PROpen   = "open"
	PRMerged = "merged"
	PRClosed = "closed" // closed without a merge
)

// PRState asks the broker whether pull request pr of repo (a registered project path) is open, merged or closed.
// It only reads. Any other answer is a failure.
func (c *Client) PRState(ctx context.Context, repo string, pr int64) (string, *OpError) {
	res, oerr := c.Do(ctx, "pr_state", map[string]any{"repo": repo, "pr": pr})
	if oerr != nil {
		return "", oerr
	}
	var r struct {
		State string `json:"state"`
	}
	if err := json.Unmarshal(res, &r); err != nil {
		return "", unavailable()
	}
	switch r.State {
	case PROpen, PRMerged, PRClosed:
		return r.State, nil
	}
	return "", unavailable()
}
