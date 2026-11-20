package steps

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"aigate/internal/redact"
)

// AgentTailMax is the most the orchestrator keeps of an agent's output (bytes).
const AgentTailMax = 2048

var (
	ansiRE   = regexp.MustCompile("\x1b\\[[0-9;?]*[ -/]*[@-~]|\x1b\\][^\x07\x1b]*(?:\x07|\x1b\\\\)")
	blanksRE = regexp.MustCompile(`\n{3,}`)
)

// AgentTail turns the raw output tail the wrapper returned (up to 64 KB, untrusted) into the text
// that is stored and shown: invalid UTF-8 and terminal escape sequences removed, control
// characters other than newline and tab dropped, line ends normalised, runs of blank lines
// collapsed, every credential-shaped line masked (redact.Mask, over the WHOLE text so a private
// key block that starts above the cut is still masked), and finally the LAST AgentTailMax bytes
// kept on a rune boundary. It is never written to the ledger, events, reports or logs.
func AgentTail(raw string) string {
	s := strings.ToValidUTF8(raw, "")
	s = ansiRE.ReplaceAllString(s, "")
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t':
			return r
		case r == '\r':
			return '\n'
		case unicode.IsControl(r):
			return -1
		}
		return r
	}, s)
	s, _ = redact.Mask(s)
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRight(l, " \t")
	}
	s = blanksRE.ReplaceAllString(strings.Join(lines, "\n"), "\n\n")
	s = strings.Trim(s, "\n")
	if len(s) > AgentTailMax {
		s = s[len(s)-AgentTailMax:]
		for len(s) > 0 && !utf8.RuneStart(s[0]) {
			s = s[1:]
		}
		s = strings.TrimLeft(s, "\n")
	}
	return s
}
