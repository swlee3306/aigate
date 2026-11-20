package broker

import (
	"bytes"
	"encoding/json"
	"io"
	"math"
	"regexp"
	"unicode/utf8"
)

// The chat tool list is a code constant (docs/62): eight read-only tools that
// orchd executes. The broker never runs them; it only (1) offers exactly these
// definitions to the model and (2) accepts a model request only when its name
// and arguments fit the fixed schema. Nothing else can be requested.

type chatTool struct {
	Name        string
	Description string
	Properties  map[string]any // JSON schema properties
	Required    []string       // the fields the model must send (optional ones may be null)
	// check validates the decoded arguments and returns them normalised
	// (absent and null optional fields dropped).
	check func(m map[string]json.RawMessage) (map[string]any, bool)
}

var (
	chatProjectRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
	chatCallIDRE  = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	chatItemIDRE  = regexp.MustCompile(`^[A-Za-z0-9_-]{1,100}$`)
)

var chatTaskStates = []string{"queued", "preparing", "agent_running", "collecting", "verifying", "needs_approval",
	"passed", "publishing", "done", "failed", "cancelled", "error"}

const (
	chatMaxPathLen  = 200
	chatMaxQueryLen = 100
	chatMaxReadLen  = 64 * 1024
)

func nullableOf(t string) map[string]any { return map[string]any{"type": []string{t, "null"}} }

func decodeNum(raw json.RawMessage) (int64, bool) {
	if t := bytes.TrimSpace(raw); len(t) == 0 || t[0] == '"' { // json.Number would accept a quoted number
		return 0, false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var n json.Number
	if dec.Decode(&n) != nil {
		return 0, false
	}
	v, err := n.Int64()
	if err != nil || math.Abs(float64(v)) > 1e15 {
		return 0, false
	}
	return v, true
}

func decodeStr(raw json.RawMessage) (string, bool) {
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return "", false
	}
	return s, true
}

func isNull(raw json.RawMessage) bool { return bytes.Equal(bytes.TrimSpace(raw), []byte("null")) }

// field helpers: ok=false means the field is malformed; present=false means
// it was absent or null.
func optInt(m map[string]json.RawMessage, k string, lo, hi int64) (v int64, present, ok bool) {
	raw, has := m[k]
	if !has || isNull(raw) {
		return 0, false, true
	}
	n, good := decodeNum(raw)
	if !good || n < lo || n > hi {
		return 0, false, false
	}
	return n, true, true
}

func optStr(m map[string]json.RawMessage, k string, maxLen int, allowEmpty bool) (v string, present, ok bool) {
	raw, has := m[k]
	if !has || isNull(raw) {
		return "", false, true
	}
	s, good := decodeStr(raw)
	if !good || len(s) > maxLen || !utf8.ValidString(s) || badText(s, false) || (s == "" && !allowEmpty) {
		return "", false, false
	}
	return s, true, true
}

func onlyAllowed(m map[string]json.RawMessage, keys ...string) bool { return onlyKeys(m, keys...) }

func noArgs(m map[string]json.RawMessage) (map[string]any, bool) {
	return map[string]any{}, len(m) == 0
}

func projectField(m map[string]json.RawMessage) (string, bool) {
	raw, has := m["project"]
	if !has {
		return "", false
	}
	s, ok := decodeStr(raw)
	return s, ok && chatProjectRE.MatchString(s)
}

var chatTools = []chatTool{
	{
		Name:        "list_tasks",
		Description: "List recent orchestrator tasks (newest first), optionally only those in one state.",
		Properties: map[string]any{
			"state": map[string]any{"type": []string{"string", "null"}, "enum": append(append([]any{}, anyStrings(chatTaskStates)...), nil)},
			"limit": nullableOf("integer"),
		},
		Required: []string{"state", "limit"},
		check: func(m map[string]json.RawMessage) (map[string]any, bool) {
			if !onlyAllowed(m, "state", "limit") {
				return nil, false
			}
			out := map[string]any{}
			if raw, has := m["state"]; has && !isNull(raw) {
				s, ok := decodeStr(raw)
				if !ok || !inList(chatTaskStates, s) {
					return nil, false
				}
				out["state"] = s
			}
			n, present, ok := optInt(m, "limit", 1, 20)
			if !ok {
				return nil, false
			}
			if present {
				out["limit"] = n
			}
			return out, true
		},
	},
	{
		Name:        "get_task",
		Description: "Get one task: summary, event timeline (no raw logs) and gate result summary.",
		Properties:  map[string]any{"id": map[string]any{"type": "integer"}},
		Required:    []string{"id"},
		check: func(m map[string]json.RawMessage) (map[string]any, bool) {
			if !onlyAllowed(m, "id") {
				return nil, false
			}
			raw, has := m["id"]
			if !has {
				return nil, false
			}
			n, ok := decodeNum(raw)
			if !ok || n < 1 || n > 1<<53 {
				return nil, false
			}
			return map[string]any{"id": n}, true
		},
	},
	{
		Name:        "list_approvals",
		Description: "List the pending approvals (count and summaries).",
		Properties:  map[string]any{},
		Required:    []string{},
		check:       noArgs,
	},
	{
		Name:        "list_projects",
		Description: "List the registered projects: id, provider, repository path and state.",
		Properties:  map[string]any{},
		Required:    []string{},
		check:       noArgs,
	},
	{
		Name:        "project_tree",
		Description: "List files and folders of a project clone, at most 200 entries and depth 3. Hidden/secret paths are not listed.",
		Properties: map[string]any{
			"project": map[string]any{"type": "string"},
			"path":    nullableOf("string"),
			"depth":   nullableOf("integer"),
		},
		Required: []string{"project", "path", "depth"},
		check: func(m map[string]json.RawMessage) (map[string]any, bool) {
			if !onlyAllowed(m, "project", "path", "depth") {
				return nil, false
			}
			p, ok := projectField(m)
			if !ok {
				return nil, false
			}
			out := map[string]any{"project": p}
			path, present, ok := optStr(m, "path", chatMaxPathLen, false)
			if !ok {
				return nil, false
			}
			if present {
				out["path"] = path
			}
			d, present, ok := optInt(m, "depth", 1, 3)
			if !ok {
				return nil, false
			}
			if present {
				out["depth"] = d
			}
			return out, true
		},
	},
	{
		Name:        "read_file",
		Description: "Read a text file of a project clone, at most 64 KB per call. Use offset to continue. Secret-looking lines are replaced by a placeholder.",
		Properties: map[string]any{
			"project": map[string]any{"type": "string"},
			"path":    map[string]any{"type": "string"},
			"offset":  nullableOf("integer"),
			"length":  nullableOf("integer"),
		},
		Required: []string{"project", "path", "offset", "length"},
		check: func(m map[string]json.RawMessage) (map[string]any, bool) {
			if !onlyAllowed(m, "project", "path", "offset", "length") {
				return nil, false
			}
			p, ok := projectField(m)
			if !ok {
				return nil, false
			}
			path, present, ok := optStr(m, "path", chatMaxPathLen, false)
			if !ok || !present {
				return nil, false
			}
			out := map[string]any{"project": p, "path": path}
			off, present, ok := optInt(m, "offset", 0, 1<<40)
			if !ok {
				return nil, false
			}
			if present {
				out["offset"] = off
			}
			ln, present, ok := optInt(m, "length", 1, chatMaxReadLen)
			if !ok {
				return nil, false
			}
			if present {
				out["length"] = ln
			}
			return out, true
		},
	},
	{
		Name:        "search_code",
		Description: "Literal (not regex) case-sensitive substring search over the text files of a project clone, line by line, at most 20 hits.",
		Properties: map[string]any{
			"project": map[string]any{"type": "string"},
			"query":   map[string]any{"type": "string"},
			"limit":   nullableOf("integer"),
		},
		Required: []string{"project", "query", "limit"},
		check: func(m map[string]json.RawMessage) (map[string]any, bool) {
			if !onlyAllowed(m, "project", "query", "limit") {
				return nil, false
			}
			p, ok := projectField(m)
			if !ok {
				return nil, false
			}
			q, present, ok := optStr(m, "query", chatMaxQueryLen, false)
			if !ok || !present {
				return nil, false
			}
			out := map[string]any{"project": p, "query": q}
			n, present, ok := optInt(m, "limit", 1, 20)
			if !ok {
				return nil, false
			}
			if present {
				out["limit"] = n
			}
			return out, true
		},
	},
	{
		Name:        "get_server_settings",
		Description: "Get the read-only server settings view (policy features, limits, build ids).",
		Properties:  map[string]any{},
		Required:    []string{},
		check:       noArgs,
	},
}

func anyStrings(s []string) []any {
	out := make([]any, len(s))
	for i, v := range s {
		out[i] = v
	}
	return out
}

func inList(l []string, s string) bool {
	for _, v := range l {
		if v == s {
			return true
		}
	}
	return false
}

// ChatToolNames is the fixed list, in order (tests pin it).
func ChatToolNames() []string {
	out := make([]string, len(chatTools))
	for i, t := range chatTools {
		out[i] = t.Name
	}
	return out
}

// chatToolDefs are the definitions sent to the model (strict function tools).
func chatToolDefs() []any {
	defs := make([]any, len(chatTools))
	for i, t := range chatTools {
		req := t.Required
		if req == nil {
			req = []string{}
		}
		defs[i] = map[string]any{
			"type": "function", "name": t.Name, "description": t.Description, "strict": true,
			"parameters": map[string]any{"type": "object", "properties": t.Properties, "required": req, "additionalProperties": false},
		}
	}
	return defs
}

// checkToolCall validates a tool request (name and arguments text) against
// the fixed list and returns the normalised arguments.
func checkToolCall(name, arguments string) (map[string]any, bool) {
	for _, t := range chatTools {
		if t.Name != name {
			continue
		}
		var m map[string]json.RawMessage
		dec := json.NewDecoder(bytes.NewReader([]byte(arguments)))
		if dec.Decode(&m) != nil || m == nil {
			return nil, false
		}
		if _, err := dec.Token(); err != io.EOF {
			return nil, false
		}
		return t.check(m)
	}
	return nil, false
}

// chatEncOK: an opaque encrypted reasoning blob (base64-like, bounded).
func chatEncOK(s string) bool {
	if s == "" || len(s) > 200000 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '+' || c == '/' || c == '=' || c == '-') {
			return false
		}
	}
	return true
}
