package broker

import (
	"context"
	"encoding/json"

	"aigate/internal/buildinfo"
)

// settingsViewHandler is the read-only `settings_view` op (docs/61 S-D2): the
// numbers the console's settings view shows. It reads the started config and
// the build identity only: no registry, token, key or model setting, no file
// and no external call. Author lists are reported as counts, never as names.
//
// Reply: {"pr_commands":{review_authors, revise_authors, member_review_min,
// member_revise_min, list_per_hour}|null, "web_url_pins":K, "build":"..."}.
func (s *Server) settingsViewHandler(_ context.Context, args json.RawMessage) (any, *OpError) {
	if !emptyArgs(args) {
		return fail("bad_request")
	}
	var pr any // null when the config has no pr_commands section
	if p := s.Config.PRCommands; p != nil {
		pr = map[string]any{
			"review_authors":    len(p.Authors),
			"revise_authors":    len(p.ReviseAuthors),
			"member_review_min": p.GitLabMemberReviewMinLevel,
			"member_revise_min": p.GitLabMemberReviseMinLevel,
			"list_per_hour":     s.Config.listCommandsLimit(),
		}
	}
	return map[string]any{"pr_commands": pr, "web_url_pins": len(s.Config.GitLabWebURLs), "build": buildinfo.Current()}, nil
}

// emptyArgs: no args, null or an empty object.
func emptyArgs(args json.RawMessage) bool {
	if len(args) == 0 {
		return true
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(args, &m); err != nil {
		return false
	}
	return len(m) == 0
}
