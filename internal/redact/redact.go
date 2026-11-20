// Package redact holds the secret-shape rules shared by the broker (which
// refuses to send such text to the AI) and the dashboard chatbot (which masks
// tool output line by line), plus the set of paths the chatbot never shows.
//
// The detection is a best-effort second line of defence: it knows well-known
// credential shapes only and may flag harmless text. A flagged line is
// replaced as a whole, never edited, so no part of a secret survives in a
// partially masked line.
package redact

import (
	"regexp"
	"strings"
)

var secretPatterns = []*regexp.Regexp{
	regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----`),
	regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`),
	regexp.MustCompile(`(?i)["']?(?:api[_-]?key|secret|token|password|passwd)["']?\s*[:=]\s*["'][^"'\s]{12,}["']`),
	regexp.MustCompile(`\b(?:sk|glpat|ghp|gho)[-_][A-Za-z0-9_\-]{20,}`),
	regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{4,}`), // JWT
	regexp.MustCompile(`\bxox[abprs]-[A-Za-z0-9-]{10,}`),                               // Slack
}

// assignRE finds unquoted assignments such as API_KEY=..., YAML "token: ..."
// or ENV PASSWORD=...; AssignLooksSecret then judges the value.
var assignRE = regexp.MustCompile(`(?i)\b[A-Za-z0-9_.-]*(?:api[_-]?key|secret|token|password|passwd|private[_-]?key|access[_-]?key)[A-Za-z0-9_]*["']?\s*[:=]\s*["']?([A-Za-z0-9_\-+/=.]{16,})`)

// AssignLooksSecret: the value must contain a digit or mix upper and lower
// case (pure lowercase words are identifiers), and a value with '.' or '/'
// (property access, paths) needs a digit.
func AssignLooksSecret(v string) bool {
	var digit, upper, lower bool
	for _, r := range v {
		switch {
		case r >= '0' && r <= '9':
			digit = true
		case r >= 'A' && r <= 'Z':
			upper = true
		case r >= 'a' && r <= 'z':
			lower = true
		}
	}
	dotSlash := strings.ContainsAny(v, "./")
	return (digit || (upper && lower)) && (!dotSlash || digit)
}

// LooksLikeSecret reports whether text has the shape of a credential: a
// private key header, an AWS access key id, a long quoted value assigned to
// api_key/secret/token/password, or a well-known token prefix.
func LooksLikeSecret(text string) bool {
	for _, re := range secretPatterns {
		if re.MatchString(text) {
			return true
		}
	}
	for _, m := range assignRE.FindAllStringSubmatch(text, -1) {
		if AssignLooksSecret(m[1]) {
			return true
		}
	}
	return false
}

// Placeholder replaces a masked line.
const Placeholder = "[가림]"

var privateKeyBeginRE = secretPatterns[0]

// Mask returns text with every line that looks like a credential replaced by
// Placeholder, and how many lines were replaced. Line endings are kept. A
// private key block is masked from its BEGIN line through its END line (or the
// end of the text), because the base64 body lines have no recognisable shape of
// their own. Mask is idempotent: Mask(masked) changes nothing.
func Mask(text string) (string, int) {
	if text == "" {
		return text, 0
	}
	lines := strings.SplitAfter(text, "\n")
	var b strings.Builder
	b.Grow(len(text))
	n := 0
	inKey := false
	for _, l := range lines {
		if l == "" {
			continue
		}
		body, eol := splitEOL(l)
		switch {
		case inKey:
			if strings.Contains(body, "-----END") {
				inKey = false
			}
			b.WriteString(Placeholder)
			b.WriteString(eol)
			n++
		case privateKeyBeginRE.MatchString(body):
			inKey = !strings.Contains(body[strings.Index(body, "-----BEGIN"):], "-----END")
			b.WriteString(Placeholder)
			b.WriteString(eol)
			n++
		case LooksLikeSecret(body):
			b.WriteString(Placeholder)
			b.WriteString(eol)
			n++
		default:
			b.WriteString(l)
		}
	}
	return b.String(), n
}

func splitEOL(l string) (body, eol string) {
	switch {
	case strings.HasSuffix(l, "\r\n"):
		return l[:len(l)-2], "\r\n"
	case strings.HasSuffix(l, "\n"):
		return l[:len(l)-1], "\n"
	}
	return l, ""
}

// HiddenPath reports whether the project-relative, slash-separated path names
// something the chatbot must not list, search or read: .git/, .aigate/,
// node_modules/, .env*, *.pem, id_*, *.key, keys*/ directories, *.sqlite and
// *.db files. It looks at every component, case-insensitively (a case-
// insensitive file system resolves ".GIT" to ".git"). A directory path is
// checked with HiddenDir.
func HiddenPath(rel string) bool {
	parts := strings.Split(strings.ReplaceAll(rel, `\`, "/"), "/")
	for i, p := range parts {
		if p == "" || p == "." {
			continue
		}
		l := strings.ToLower(p)
		switch {
		case l == ".git" || l == ".aigate" || l == "node_modules":
			return true
		case strings.HasPrefix(l, ".env"):
			return true
		case strings.HasPrefix(l, "id_"):
			return true
		case strings.HasSuffix(l, ".pem"), strings.HasSuffix(l, ".key"),
			strings.HasSuffix(l, ".sqlite"), strings.HasSuffix(l, ".sqlite3"), strings.HasSuffix(l, ".db"):
			return true
		case strings.HasPrefix(l, "keys") && i < len(parts)-1: // keys*/ is a directory rule
			return true
		}
	}
	return false
}

// HiddenDir is HiddenPath for a path that names a directory (so a final
// component such as "keys-prod" counts).
func HiddenDir(rel string) bool {
	return HiddenPath(strings.TrimRight(strings.ReplaceAll(rel, `\`, "/"), "/") + "/x")
}
