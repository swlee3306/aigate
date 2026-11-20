// Package buildinfo formats the build identity shown by the read-only console
// settings view (docs/61): the first 12 hex characters of the VCS revision,
// "+dirty" when the tree was modified, "unknown" when the binary carries no
// usable revision. The same shape is produced by orchd and orch-broker and is
// re-checked by orchd before it reaches a browser.
package buildinfo

import (
	"regexp"
	"runtime/debug"
	"strings"
)

// Unknown is the identity of a binary without a usable revision.
const Unknown = "unknown"

var validRe = regexp.MustCompile(`^(?:[0-9a-f]{12}(?:\+dirty)?|unknown)$`)

// Valid reports whether s is a well-formed build identity.
func Valid(s string) bool { return validRe.MatchString(s) }

// Format returns the identity of a revision: lower-case hex only (at least 12
// characters), cut to 12, "+dirty" appended when modified; anything else is
// Unknown.
func Format(rev string, modified bool) string {
	rev = strings.ToLower(rev)
	if len(rev) < 12 {
		return Unknown
	}
	for _, c := range rev[:12] {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return Unknown
		}
	}
	if modified {
		return rev[:12] + "+dirty"
	}
	return rev[:12]
}

// Current is the identity of the running binary.
func Current() string {
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return Unknown
	}
	rev, mod := "", false
	for _, s := range bi.Settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
		case "vcs.modified":
			mod = s.Value == "true"
		}
	}
	return Format(rev, mod)
}
