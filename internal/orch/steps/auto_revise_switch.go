package steps

import (
	"context"
	"sync"
	"time"

	"aigate/internal/orch/broker"
)

// docs/66 (S-D6): the project's auto_revise switch, read by orchd from the
// broker's registry. Unlike the other switches (docs/42: the broker enforces and a
// failed read skips nothing), this one is FAIL-CLOSED: a read that fails, a row
// that is missing, a row that is not linked to a provider, or a switch the row
// does not carry all mean OFF. Turning it off is one unsigned broker call, so the
// answer may be at most one TTL late.

// projectsReader is the broker client's registry read (*broker.Client).
type projectsReader interface {
	Projects(ctx context.Context) (*broker.RegistryView, *broker.OpError)
}

// DefaultAutoReviseTTL is how long a registry read is reused.
const DefaultAutoReviseTTL = 30 * time.Second

// NewAutoReviseSwitch returns the function for Config.AutoReviseOn: whether the
// registry row of repo (matched by its path) has auto_revise explicitly true.
func NewAutoReviseSwitch(c projectsReader, ttl time.Duration) func(context.Context, string) bool {
	return newAutoReviseSwitch(c, ttl, time.Now)
}

// NewAutoMergeSwitch is the same reader for a project's merge_on_pass switch
// (docs/69), with the same fail-closed rules. It is only a pre-filter: the broker
// reads its own registry again right before a merge.
func NewAutoMergeSwitch(c projectsReader, ttl time.Duration) func(context.Context, string) bool {
	return newFlagSwitch(c, ttl, time.Now, func(p broker.Project) *bool { return p.MergeOnPass })
}

func newAutoReviseSwitch(c projectsReader, ttl time.Duration, now func() time.Time) func(context.Context, string) bool {
	return newFlagSwitch(c, ttl, now, func(p broker.Project) *bool { return p.AutoRevise })
}

func newFlagSwitch(c projectsReader, ttl time.Duration, now func() time.Time, flag func(broker.Project) *bool) func(context.Context, string) bool {
	var (
		mu    sync.Mutex
		on    map[string]bool // path -> on (false when any linked row of that path says off)
		at    time.Time
		fresh bool
	)
	return func(ctx context.Context, repo string) bool {
		if c == nil || repo == "" {
			return false
		}
		mu.Lock()
		defer mu.Unlock()
		if fresh && now().Sub(at) < ttl {
			return on[repo]
		}
		rv, oerr := c.Projects(ctx)
		if oerr != nil || rv == nil {
			fresh, on = false, nil // a failed read leaves nothing to reuse
			return false
		}
		m := map[string]bool{}
		for _, p := range rv.Projects {
			if p.Provider == nil || p.Remote == nil {
				continue // a legacy row: not provider-linked, never on
			}
			want := broker.SwitchExplicitOn(flag(p))
			if prev, seen := m[p.Path]; seen {
				want = prev && want // two linked rows for one path: on only if both are on
			}
			m[p.Path] = want
		}
		on, at, fresh = m, now(), true
		return on[repo]
	}
}
