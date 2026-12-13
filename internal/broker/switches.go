package broker

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"

	"aigate/internal/registrymsg"
)

// Project switches (docs/42). The policy file is the limit, a switch is the
// current state: what runs is what the policy allows AND what the project's
// switch has on. The broker is the authority: create_mr, review_mr and
// post_review refuse with the fixed code switched_off (no model, no provider
// call) when the switch of a provider-linked row is off. Legacy rows (no
// provider or no remote) are not affected.
//
// Turning a switch ON is a signed set_flag (it lets a PR or a comment leave
// the server). Turning one OFF only takes capability away, so it is the
// unsigned disable_flag: {id, flag}, always to false, no request id spent.

// switchOn reads a switch: absent (nil) is on.
func switchOn(v *bool) bool { return v == nil || *v }

// switchField returns the row field of a switch name; nil for any other name.
func switchField(p *Project, flag string) **bool {
	switch flag {
	case registrymsg.FlagPR:
		return &p.PR
	case registrymsg.FlagReviewOpenAI:
		return &p.ReviewOpenAI
	case registrymsg.FlagReviewClaude:
		return &p.ReviewClaude
	case registrymsg.FlagReviewCodex:
		return &p.ReviewCodex
	case registrymsg.FlagAutoRevise:
		return &p.AutoRevise
	case registrymsg.FlagMergeOnPass:
		return &p.MergeOnPass
	}
	return nil
}

// reviewSwitchOff reports whether the reviewer's switch of row is off. An
// unknown reviewer reads as off (fail closed; the handlers refuse it anyway).
func reviewSwitchOff(row Project, reviewer string) bool {
	f := switchField(&row, "review_"+reviewer)
	return f == nil || !switchOn(*f)
}

// switchedOffReview is the review_mr/post_review gate: switched_off when the
// reviewer's switch of the provider-linked row is off.
func switchedOffReview(row Project, reviewer string) *OpError {
	if reviewSwitchOff(row, reviewer) {
		return fail1("switched_off")
	}
	return nil
}

// switchKeysStrict checks the raw "projects" array of a version 6 file: a
// switch key must be spelled exactly (the struct decoder would also match
// "PR"), appear at most once in its row (the decoder keeps the last one) and
// not be null (null would decode as absent, which is on).
func switchKeysStrict(raw json.RawMessage) bool {
	var rows []json.RawMessage
	if json.Unmarshal(raw, &rows) != nil {
		return false
	}
	for _, row := range rows {
		dec := json.NewDecoder(bytes.NewReader(row))
		if t, err := dec.Token(); err != nil || t != json.Delim('{') {
			return false
		}
		seen := map[string]bool{}
		for dec.More() {
			kt, err := dec.Token()
			k, isStr := kt.(string)
			if err != nil || !isStr {
				return false
			}
			var v json.RawMessage
			if dec.Decode(&v) != nil {
				return false
			}
			lk := strings.ToLower(k)
			if !registrymsg.ValidSwitchFlag(lk) {
				continue
			}
			if k != lk || seen[lk] || bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
				return false
			}
			seen[lk] = true
		}
	}
	return true
}

var disableFlagKeys = []string{"id", "flag"}

type disableFlagArgs struct {
	ID   string `json:"id"`
	Flag string `json:"flag"`
}

// disableFlagHandler turns one switch of one project off. Strict args, only
// the four switch names; the value is always false (there is no way to turn
// anything on here). It returns the updated row.
func (s *Server) disableFlagHandler(_ context.Context, raw json.RawMessage) (any, *OpError) {
	var a disableFlagArgs
	if !decodeStrict(raw, &a, disableFlagKeys) {
		return fail("bad_request")
	}
	if !registrymsg.ValidSubject(a.ID) || !registrymsg.ValidSwitchFlag(a.Flag) {
		return fail("bad_request")
	}
	if s.Registry.Err() != nil {
		return fail("registry_unavailable")
	}
	var out Project
	err := s.Registry.Update(func(r *Registry) error {
		for i := range r.Projects {
			if r.Projects[i].ID == a.ID {
				off := false
				*switchField(&r.Projects[i], a.Flag) = &off
				out = r.Projects[i]
				return nil
			}
		}
		return opCodeErr("project_unknown")
	})
	if err != nil {
		return nil, updateFailure(err)
	}
	return out, nil
}
