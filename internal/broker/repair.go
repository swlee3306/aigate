package broker

import (
	"context"
	"encoding/json"

	"aigate/internal/approval/signing"
	"aigate/internal/registrymsg"
)

// authorize_repair (docs/47 R-D2): orchd asks whether a person signed the
// repair of one red base. The signed change is repair_task (subject: the
// registry project id of the task's repository; fields: the failed task's
// number, the red base and the SHA-256 of the instruction). The instruction
// itself never reaches the broker: only its hash. The checks are the shared
// verifySigned order (signature present, message built from the request,
// signer list reloaded, signature verified, change recomputed and equal,
// request id spent); before anything is verified the fields must have their
// shape and the project must be registered (project_unknown). Nothing is
// written to the registry. The answer is always {"ok": true}.

var authorizeRepairKeys = []string{"id", "task", "base", "prompt_sha256", "change", "request", "issued", "signature"}

type authorizeRepairArgs struct {
	ID           string             `json:"id"`
	Task         string             `json:"task"`
	Base         string             `json:"base"`
	PromptSHA256 string             `json:"prompt_sha256"`
	Change       string             `json:"change"`
	Request      string             `json:"request"`
	Issued       string             `json:"issued"`
	Signature    *signing.Signature `json:"signature"`
}

func (s *Server) authorizeRepairHandler(_ context.Context, raw json.RawMessage) (any, *OpError) {
	var a authorizeRepairArgs
	if !decodeStrict(raw, &a, authorizeRepairKeys) {
		return fail("bad_request")
	}
	if s.Registry.Err() != nil {
		return fail("registry_unavailable")
	}
	fields := map[string]any{"task": a.Task, "base": a.Base, "prompt_sha256": a.PromptSHA256}
	shape := func() *OpError {
		if !registrymsg.ValidSubject(a.ID) {
			return fail1("bad_request")
		}
		if _, err := registrymsg.CanonicalChange(registrymsg.ActionRepairTask, a.ID, fields); err != nil {
			return fail1("bad_request")
		}
		reg := s.Registry.Snapshot()
		for _, p := range reg.Projects {
			if p.ID == a.ID {
				return nil
			}
		}
		return fail1("project_unknown")
	}
	if oe := s.verifySignedShape(registrymsg.ActionRepairTask, a.ID, fields, a.Change, a.Request, a.Issued, a.Signature, shape); oe != nil {
		return nil, oe
	}
	return map[string]any{"ok": true}, nil
}
