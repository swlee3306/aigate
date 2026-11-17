package gitx

import (
	"bytes"
	"fmt"
	"strconv"
	"strings"
)

// DiffStat is the size of the change base..head: the number of changed
// paths, the added plus deleted text lines, and how many of the paths are
// binary (git reports no line counts for those).
type DiffStat struct {
	Files  int
	Lines  int64
	Binary int
}

// DiffSize counts the change base..head with `git diff --numstat -z` under
// the same pinned diff configuration as ProtectedDiff (no renames, no
// external diff or textconv, attributes ignored), so the numbers depend only
// on the two commits.
func DiffSize(repo, base, head string) (DiffStat, error) {
	out, err := run(repo, diffCmd(base, head, nil, "--numstat", "-z")...)
	if err != nil {
		return DiffStat{}, err
	}
	return parseNumstat(out)
}

// parseNumstat parses "added TAB deleted TAB path NUL" records ("-" counts
// for a binary path). Anything else is an error.
func parseNumstat(out []byte) (DiffStat, error) {
	var s DiffStat
	if len(out) == 0 {
		return s, nil
	}
	if out[len(out)-1] != 0 {
		return DiffStat{}, fmt.Errorf("numstat output does not end with NUL")
	}
	for _, rec := range bytes.Split(out[:len(out)-1], []byte{0}) {
		parts := strings.SplitN(string(rec), "\t", 3)
		if len(parts) != 3 || parts[2] == "" {
			return DiffStat{}, fmt.Errorf("unexpected numstat record")
		}
		s.Files++
		if parts[0] == "-" && parts[1] == "-" {
			s.Binary++
			continue
		}
		a, err1 := strconv.ParseInt(parts[0], 10, 64)
		d, err2 := strconv.ParseInt(parts[1], 10, 64)
		if err1 != nil || err2 != nil || a < 0 || d < 0 {
			return DiffStat{}, fmt.Errorf("unexpected numstat counts")
		}
		s.Lines += a + d
	}
	return s, nil
}
