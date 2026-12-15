package api

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// shareEnv is a planEnv whose signer registry knows alice, bob and carol.
func newShareEnv(t *testing.T) *planEnv {
	t.Helper()
	e := newPlanEnv(t, true)
	e.d.handler.passkeySigners = func() ([]signerView, error) {
		return []signerView{{ID: "alice", Label: "Alice"}, {ID: "bob", Label: "Bob"}, {ID: "carol", Label: "Carol"}}, nil
	}
	return e
}

func (e *planEnv) share(t *testing.T, who, id, principal, role string) (int, []byte) {
	t.Helper()
	return e.do(t, who, "PUT", "/api/v1/plans/"+id+"/shares", map[string]any{"principal": principal, "role": role})
}

func TestPlanSharingViewerReadsButNeverWrites(t *testing.T) {
	e := newShareEnv(t)
	pv := e.mustCreate(t, "alice")
	if c, _ := e.do(t, "bob", "GET", "/api/v1/plans/"+pv.ID, nil); c != 404 {
		t.Fatalf("unshared: %d", c)
	}
	if c, b := e.share(t, "alice", pv.ID, "token:bob", "viewer"); c != 200 {
		t.Fatalf("share: %d %s", c, b)
	}
	got := e.get(t, "bob", pv.ID)
	if got.MyRole != "viewer" || got.Owner != "token:alice" || got.Shares != nil {
		t.Fatalf("viewer view: role %q owner %q shares %v", got.MyRole, got.Owner, got.Shares)
	}
	if c, b := e.do(t, "bob", "GET", "/api/v1/plans/"+pv.ID+"/slices/s1/instruction", nil); c != 200 {
		t.Fatalf("viewer reads an instruction: %d %s", c, b)
	}
	for _, rq := range []struct{ m, p string }{
		{"PUT", "/doc"}, {"POST", "/approve"}, {"POST", "/unapprove"}, {"POST", "/cancel"}, {"POST", "/start"},
		{"POST", "/pause"}, {"POST", "/resume"}, {"POST", "/slices/s1/retry"}, {"POST", "/slices/s1/skip"},
	} {
		body := map[string]any{"edits": map[string]any{}}
		if c, b := e.do(t, "bob", rq.m, "/api/v1/plans/"+pv.ID+rq.p, body); c != 403 || v1Code(b) != "plan_forbidden" {
			t.Errorf("viewer %s %s: %d %s", rq.m, rq.p, c, b)
		}
	}
	if c, b := e.round(t, "bob", pv, nil); c != 403 || v1Code(b) != "plan_forbidden" {
		t.Errorf("viewer round: %d %s", c, b)
	}
	if c, b := e.share(t, "bob", pv.ID, "token:carol", "viewer"); c != 403 {
		t.Errorf("viewer shares: %d %s", c, b)
	}
	if c, _ := e.do(t, "bob", "GET", "/api/v1/plans/"+pv.ID+"/shares", nil); c != 403 {
		t.Errorf("viewer lists shares: %d", c)
	}
	if after := e.get(t, "alice", pv.ID); after.State != "reviewing" || after.Round != 0 {
		t.Fatalf("a refused viewer changed the plan: %+v", after)
	}
}

func TestPlanSharingEditorEditsButOnlyTheOwnerDecides(t *testing.T) {
	e := newShareEnv(t)
	pv := e.mustCreate(t, "alice")
	if c, b := e.share(t, "alice", pv.ID, "token:bob", "editor"); c != 200 {
		t.Fatalf("share: %d %s", c, b)
	}
	edit := map[string]any{"edits": map[string]any{"items": []map[string]any{{"id": "i1", "comment": "bob was here"}}}}
	if c, b := e.do(t, "bob", "PUT", "/api/v1/plans/"+pv.ID+"/doc", edit); c != 200 {
		t.Fatalf("editor edit: %d %s", c, b)
	}
	got := e.get(t, "alice", pv.ID)
	if got.Doc == nil || len(got.Doc.Items) == 0 || got.Doc.Items[0].Comment != "bob was here" {
		t.Fatalf("the edit did not land: %+v", got.Doc)
	}
	last := got.Events[len(got.Events)-1]
	if last.Kind != "edit" || last.Actor != "token:bob" {
		t.Fatalf("the edit must name the editor: %+v", last)
	}
	if c, b := e.round(t, "bob", pv, nil); c != 200 {
		t.Fatalf("editor refine: %d %s", c, b)
	}
	if again := e.get(t, "alice", pv.ID); again.Round != 1 || again.Events[len(again.Events)-1].Actor != "token:bob" {
		t.Fatalf("refine by the editor: round %d events %+v", again.Round, again.Events)
	}
	for _, rq := range []struct{ m, p string }{
		{"POST", "/approve"}, {"POST", "/unapprove"}, {"POST", "/cancel"}, {"POST", "/start"}, {"POST", "/pause"},
		{"POST", "/resume"}, {"POST", "/slices/s1/retry"}, {"POST", "/slices/s1/skip"},
	} {
		if c, b := e.do(t, "bob", rq.m, "/api/v1/plans/"+pv.ID+rq.p, map[string]any{}); c != 403 || v1Code(b) != "plan_forbidden" {
			t.Errorf("editor %s %s: %d %s", rq.m, rq.p, c, b)
		}
	}
	if c, _ := e.share(t, "bob", pv.ID, "token:carol", "viewer"); c != 403 {
		t.Errorf("editor shares: %d", c)
	}
	// the owner still approves
	if c, b := e.do(t, "alice", "POST", "/api/v1/plans/"+pv.ID+"/approve", map[string]any{}); c != 200 {
		t.Fatalf("owner approve: %d %s", c, b)
	}
	// an approved plan is frozen for everyone, the editor included
	if c, b := e.do(t, "bob", "PUT", "/api/v1/plans/"+pv.ID+"/doc", edit); c != 409 {
		t.Fatalf("editor edits an approved plan: %d %s", c, b)
	}
}

func TestPlanSharingListShowsOwnAndSharedWithRole(t *testing.T) {
	e := newShareEnv(t)
	mine := e.mustCreate(t, "bob")
	theirs := e.mustCreate(t, "alice")
	hidden := e.mustCreate(t, "alice")
	if c, b := e.share(t, "alice", theirs.ID, "token:bob", "viewer"); c != 200 {
		t.Fatalf("share: %d %s", c, b)
	}
	_, lb := e.do(t, "bob", "GET", "/api/v1/plans", nil)
	var out struct {
		Plans []planListItem `json:"plans"`
	}
	if err := json.Unmarshal(lb, &out); err != nil {
		t.Fatal(err)
	}
	roles := map[string]planListItem{}
	for _, p := range out.Plans {
		roles[p.ID] = p
	}
	if len(roles) != 2 || roles[mine.ID].Role != "owner" || roles[theirs.ID].Role != "viewer" || roles[theirs.ID].Owner != "token:alice" {
		t.Fatalf("bob's list: %s", lb)
	}
	if strings.Contains(string(lb), hidden.ID) {
		t.Fatalf("bob sees a plan nobody shared: %s", lb)
	}
}

func TestPlanShareManagement(t *testing.T) {
	e := newShareEnv(t)
	pv := e.mustCreate(t, "alice")
	for _, bad := range []struct{ principal, role, code string }{
		{"token:alice", "viewer", "bad_share"},   // the owner itself
		{"session:alice", "viewer", "bad_share"}, // the owner under another kind
		{"token:bob", "admin", "bad_share"},      // unknown role
		{"token:mallory", "viewer", "bad_share"}, // not a known account
		{"bob", "viewer", "bad_share"},           // not an actor string
		{"token:bob\nx", "viewer", "bad_share"},  // control characters
		{"", "viewer", "bad_share"},
	} {
		if c, b := e.share(t, "alice", pv.ID, bad.principal, bad.role); c != 400 || v1Code(b) != bad.code {
			t.Errorf("share %q as %q: %d %s", bad.principal, bad.role, c, b)
		}
	}
	if c, _ := e.share(t, "alice", pv.ID, "session:bob", "viewer"); c != 200 {
		t.Fatalf("share with a session actor")
	}
	if c, _ := e.share(t, "alice", pv.ID, "token:carol", "editor"); c != 200 {
		t.Fatalf("share with carol")
	}
	_, lb := e.do(t, "alice", "GET", "/api/v1/plans/"+pv.ID+"/shares", nil)
	var sh struct {
		Shares []struct {
			Principal, Role, GrantedBy string
		} `json:"shares"`
		Candidates []struct{ Principal, Label string } `json:"candidates"`
	}
	if err := json.Unmarshal(lb, &sh); err != nil || len(sh.Shares) != 2 {
		t.Fatalf("shares: %v %s", err, lb)
	}
	for _, c := range sh.Candidates {
		if strings.HasSuffix(c.Principal, ":alice") {
			t.Fatalf("the owner is offered as a share target: %s", lb)
		}
	}
	if len(sh.Candidates) != 2 || sh.Candidates[0].Principal != "session:bob" || sh.Candidates[0].Label != "Bob" {
		t.Fatalf("candidates: %s", lb)
	}
	// remove
	if c, b := e.do(t, "alice", "POST", "/api/v1/plans/"+pv.ID+"/shares/remove", map[string]any{"principal": "session:bob"}); c != 200 {
		t.Fatalf("remove: %d %s", c, b)
	}
	got := e.get(t, "alice", pv.ID)
	kinds := []string{}
	for _, ev := range got.Events {
		kinds = append(kinds, ev.Kind+":"+ev.Detail)
	}
	joined := strings.Join(kinds, " ")
	if !strings.Contains(joined, "share:session:bob viewer") || !strings.Contains(joined, "unshare:session:bob") {
		t.Fatalf("share events: %v", kinds)
	}
	if got.Shares == nil || len(got.Shares) != 1 || got.Shares[0].Principal != "token:carol" {
		t.Fatalf("owner view shares: %+v", got.Shares)
	}
	// a stranger sees a plain 404 on every share route
	if c, _ := e.do(t, "bob", "GET", "/api/v1/plans/"+pv.ID+"/shares", nil); c != 404 {
		t.Errorf("stranger lists shares: %d", c)
	}
}

func TestPlanShareByAnotherActorIsRefused(t *testing.T) {
	e := newShareEnv(t)
	pv := e.mustCreate(t, "alice")
	c, _, _ := e.sockDo(t, "PUT", "/api/v1/plans/"+pv.ID+"/shares", jsonBody(map[string]any{"principal": "token:bob", "role": "viewer"}), nil)
	if c == 200 {
		// the socket peer is a different actor from alice: it must not be able to share alice's plan
		t.Fatalf("a different actor shared alice's plan")
	}
}

func TestPlanSharingApproverDecidesButOnlyTheOwnerCancelsAndShares(t *testing.T) {
	e := newShareEnv(t)
	pv := e.mustCreate(t, "alice")
	if c, b := e.share(t, "alice", pv.ID, "token:bob", "approver"); c != 200 {
		t.Fatalf("share as approver: %d %s", c, b)
	}
	if got := e.get(t, "bob", pv.ID); got.MyRole != "approver" {
		t.Fatalf("role %q", got.MyRole)
	}
	edit := map[string]any{"edits": map[string]any{"items": []map[string]any{{"id": "i1", "comment": "bob was here"}}}}
	if c, b := e.do(t, "bob", "PUT", "/api/v1/plans/"+pv.ID+"/doc", edit); c != 200 {
		t.Fatalf("approver edit: %d %s", c, b)
	}
	if c, b := e.do(t, "bob", "POST", "/api/v1/plans/"+pv.ID+"/approve", map[string]any{}); c != 200 {
		t.Fatalf("approver approve: %d %s", c, b)
	}
	// the approval names the approver, not the owner
	p, _, err := e.d.handler.st.GetPlan(context.Background(), "token:alice", pv.ID)
	if err != nil || p.ApprovedBy != "token:bob" {
		t.Fatalf("approved_by %q %v", p.ApprovedBy, err)
	}
	got := e.get(t, "alice", pv.ID)
	var approver string
	for _, ev := range got.Events {
		if ev.Kind == "approve" {
			approver = ev.Actor
		}
	}
	if approver != "token:bob" {
		t.Fatalf("the approve event names %q", approver)
	}
	// start passes the role check (the chain is off in this environment, which is a different, 409 answer)
	if c, b := e.do(t, "bob", "POST", "/api/v1/plans/"+pv.ID+"/start", map[string]any{}); c != 409 || v1Code(b) != "plan_chain_disabled" {
		t.Fatalf("approver start: %d %s", c, b)
	}
	if c, b := e.do(t, "bob", "POST", "/api/v1/plans/"+pv.ID+"/unapprove", map[string]any{}); c != 200 {
		t.Fatalf("approver unapprove: %d %s", c, b)
	}
	// still owner-only
	if c, b := e.do(t, "bob", "POST", "/api/v1/plans/"+pv.ID+"/cancel", map[string]any{}); c != 403 || v1Code(b) != "plan_forbidden" {
		t.Errorf("approver cancel: %d %s", c, b)
	}
	if c, _ := e.share(t, "bob", pv.ID, "token:carol", "viewer"); c != 403 {
		t.Errorf("approver shares: %d", c)
	}
	if c, _ := e.do(t, "bob", "GET", "/api/v1/plans/"+pv.ID+"/shares", nil); c != 403 {
		t.Errorf("approver lists shares: %d", c)
	}
}
