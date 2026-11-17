package broker

import (
	"bytes"
	"encoding/json"
	"io"
	"regexp"
	"strconv"
	"strings"
)

// PR body facts (docs/37, K-D1..K-D3): orchd may send a typed "facts" object
// with the task's change statistics and check counts. Only numbers, file
// paths and check ids that pass the rules below are used, and the sentences
// around them are constants here: orchd cannot put free text into the body.
// Anything wrong with facts drops the facts (the body then carries only the
// verdict); it never fails create_mr.

const (
	maxFactFiles  = 20
	maxFactChecks = 12
	maxFactNumber = 10_000_000
	maxRepairOf   = 999_999_999
)

var (
	factPathRE    = regexp.MustCompile(`^[A-Za-z0-9._/@+-]{1,160}$`)
	factCheckIDRE = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)
)

type factFile struct {
	Path    string `json:"path"`
	Added   int64  `json:"added"`
	Deleted int64  `json:"deleted"`
	Binary  bool   `json:"binary"`
}

type factCheck struct {
	ID      string `json:"id"`
	Passed  int64  `json:"passed"`
	Failed  int64  `json:"failed"`
	Errored int64  `json:"errored"`
	Skipped int64  `json:"skipped"`
}

// mrFacts is a validated facts object. HasFiles is true when the change
// statistics (files and the three totals, which come together) were sent.
type mrFacts struct {
	HasFiles     bool
	Files        []factFile
	FilesTotal   int64
	AddedTotal   int64
	DeletedTotal int64
	Checks       []factCheck
	Approved     bool
	// RepairOf (docs/47 R-D7) is the failed task whose red base this task
	// repairs (0: not a repair task).
	RepairOf int64
}

var (
	factKeys      = []string{"files", "files_total", "added_total", "deleted_total", "checks", "approved", "repair_of"}
	factFileKeys  = []string{"path", "added", "deleted", "binary"}
	factCheckKeys = []string{"id", "passed", "failed", "errored", "skipped"}
)

// factKeysOnly reports whether raw is one JSON object whose keys are all in
// allowed with exactly that spelling (encoding/json matches names
// case-insensitively, so DisallowUnknownFields alone would take "Path").
func factKeysOnly(raw json.RawMessage, allowed []string) (map[string]json.RawMessage, bool) {
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil || m == nil {
		return nil, false
	}
	for k := range m {
		ok := false
		for _, w := range allowed {
			if k == w {
				ok = true
			}
		}
		if !ok {
			return nil, false
		}
	}
	return m, true
}

// factDecode decodes one value into v with no unknown fields and no
// trailing data.
func factDecode(raw json.RawMessage, v any) bool {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(v) != nil {
		return false
	}
	_, err := dec.Token()
	return err == io.EOF
}

func factNumberOK(n int64) bool { return n >= 0 && n <= maxFactNumber }

// validFactPath: the K-D2 path rule (no "..", no leading "/") and no
// secret-looking text.
func validFactPath(p string) bool {
	if !factPathRE.MatchString(p) || strings.HasPrefix(p, "/") || LooksLikeSecret(p) {
		return false
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return false
		}
	}
	return true
}

// decodeFacts validates the facts argument. ok is false when facts are absent
// (missing or null) or break any rule; the caller then builds the body
// without them.
func decodeFacts(raw json.RawMessage) (mrFacts, bool) {
	var f mrFacts
	if len(bytes.TrimSpace(raw)) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return f, false
	}
	top, ok := factKeysOnly(raw, factKeys)
	if !ok {
		return f, false
	}
	// The change statistics come as a group: all four keys or none.
	n := 0
	for _, k := range []string{"files", "files_total", "added_total", "deleted_total"} {
		if _, has := top[k]; has {
			n++
		}
	}
	if n != 0 && n != 4 {
		return f, false
	}
	if n == 4 {
		f.HasFiles = true
		var files []json.RawMessage
		if !factDecode(top["files"], &files) || files == nil || len(files) > maxFactFiles {
			return f, false
		}
		for _, r := range files {
			if _, ok := factKeysOnly(r, factFileKeys); !ok {
				return f, false
			}
			var ff factFile
			if !factDecode(r, &ff) || !validFactPath(ff.Path) || !factNumberOK(ff.Added) || !factNumberOK(ff.Deleted) {
				return f, false
			}
			f.Files = append(f.Files, ff)
		}
		if !factDecode(top["files_total"], &f.FilesTotal) || !factDecode(top["added_total"], &f.AddedTotal) ||
			!factDecode(top["deleted_total"], &f.DeletedTotal) {
			return f, false
		}
		if !factNumberOK(f.FilesTotal) || !factNumberOK(f.AddedTotal) || !factNumberOK(f.DeletedTotal) ||
			f.FilesTotal < int64(len(f.Files)) {
			return f, false
		}
	}
	if r, has := top["checks"]; has {
		var checks []json.RawMessage
		if !factDecode(r, &checks) || checks == nil || len(checks) > maxFactChecks {
			return f, false
		}
		for _, c := range checks {
			if _, ok := factKeysOnly(c, factCheckKeys); !ok {
				return f, false
			}
			var fc factCheck
			if !factDecode(c, &fc) || !factCheckIDRE.MatchString(fc.ID) || LooksLikeSecret(fc.ID) ||
				!factNumberOK(fc.Passed) || !factNumberOK(fc.Failed) || !factNumberOK(fc.Errored) || !factNumberOK(fc.Skipped) {
				return f, false
			}
			f.Checks = append(f.Checks, fc)
		}
	}
	if r, has := top["approved"]; has {
		if !factDecode(r, &f.Approved) {
			return f, false
		}
	}
	if r, has := top["repair_of"]; has {
		if !factDecode(r, &f.RepairOf) || f.RepairOf < 1 || f.RepairOf > maxRepairOf {
			return f, false
		}
	}
	return f, true
}

func fitoa(n int64) string { return strconv.FormatInt(n, 10) }

// writeFactLines writes the fact lines of the body (K-D3) for a validated
// facts object.
func writeFactLines(b *strings.Builder, f mrFacts) {
	if len(f.Checks) > 0 {
		parts := make([]string, 0, len(f.Checks))
		for _, c := range f.Checks {
			s := c.ID + " 통과 " + fitoa(c.Passed)
			if c.Failed > 0 {
				s += "·실패 " + fitoa(c.Failed)
			}
			if c.Errored > 0 {
				s += "·오류 " + fitoa(c.Errored)
			}
			if c.Skipped > 0 {
				s += "·건너뜀 " + fitoa(c.Skipped)
			}
			parts = append(parts, s)
		}
		b.WriteString("- 검사: " + strings.Join(parts, ", ") + "\n")
	}
	if f.HasFiles {
		b.WriteString("- 변경: 파일 " + fitoa(f.FilesTotal) + "개, +" + fitoa(f.AddedTotal) + " −" + fitoa(f.DeletedTotal) + "\n")
		for _, x := range f.Files {
			if x.Binary {
				b.WriteString("  - `" + x.Path + "` (바이너리)\n")
			} else {
				b.WriteString("  - `" + x.Path + "` (+" + fitoa(x.Added) + " −" + fitoa(x.Deleted) + ")\n")
			}
		}
		if k := f.FilesTotal - int64(len(f.Files)); k > 0 {
			b.WriteString("  - 외 " + fitoa(k) + "개\n")
		}
	}
	if f.Approved {
		b.WriteString("- 보호 파일 변경: 사람이 승인했습니다\n")
	}
	if f.RepairOf > 0 {
		b.WriteString("- 복구 작업: 작업 " + fitoa(f.RepairOf) + "의 빨간 base를 고칩니다\n")
	}
}
