package web_test

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	stdjson "encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"aigate/internal/approval/signing"
	"aigate/internal/orch/api"
	"aigate/internal/orch/web"
	"aigate/internal/registrymsg"
)

// TestDevServer is a manual aid, off by default: ORCH_WEB_DEV=<seconds> serves
// the console on 127.0.0.1:ORCH_WEB_PORT (default 18808) with the real CSP and
// MOCKED API fixtures (no auth, no Host check), so the page can be looked at in
// a browser. It is not a security test.
func TestDevServer(t *testing.T) {
	secs, _ := strconv.Atoi(os.Getenv("ORCH_WEB_DEV"))
	if secs <= 0 {
		t.Skip("set ORCH_WEB_DEV=<seconds> to run the mocked dev server")
	}
	port := os.Getenv("ORCH_WEB_PORT")
	if port == "" {
		port = "18808"
	}
	loggedOut := os.Getenv("ORCH_WEB_LOGGEDOUT") != ""
	// docs/58 phase 2: the home in one of its states (devHome below). Empty: the usual fixtures.
	// Switch with /dev-set-home?state=fresh|partial|todos|calm|failtokens|off.
	var homeMu sync.Mutex
	homeState := os.Getenv("ORCH_WEB_HOME")
	// Task views use the golden fixtures (marshalled from the real API types by
	// api.TestWebFixturesGolden) plus a hostile row, so what is looked at is
	// what the JS tests check.
	fixture := func(name string) []byte {
		b, err := os.ReadFile(filepath.Join("test", "fixtures", name))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	json := func(w http.ResponseWriter, s string) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write([]byte(s))
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/auth/session", func(w http.ResponseWriter, r *http.Request) {
		if loggedOut {
			w.WriteHeader(401)
			json(w, `{"error":{"code":"unauthenticated","message":"인증이 필요합니다"}}`)
			return
		}
		json(w, `{"principal":"phone","kind":"session","csrf":"dev-csrf","expires":"2026-11-10T00:00:00Z"}`)
	})
	mux.HandleFunc("/api/v1/stages", func(w http.ResponseWriter, r *http.Request) {
		json(w, `[{"id":"design","name":"설계","status":"⬜","components":[],"next":"설계서는 아직 Claude 세션에서 씁니다"},
{"id":"implement","name":"구현","status":"🔄","components":["오케스트레이터 ②","에이전트 VM"],"next":"작업을 제출하고 진행을 봅니다"},
{"id":"verify","name":"검증","status":"✅","components":["게이트 ①","검사 VM"],"next":"판정 결과와 보고서를 확인합니다"},
{"id":"approve","name":"승인","status":"🔄","components":["승인 대기 목록"],"next":"승인 대기 1건"},
{"id":"publish","name":"게시·병합","status":"🔄","components":["push_branch","GitLab·GitHub"],"next":"병합은 GitLab·GitHub에서 사람이 합니다"},
{"id":"operate","name":"운영","status":"⬜","components":["정책","복원·정리"],"next":"백업·모니터링은 아직 없습니다"}]`)
	})
	mux.HandleFunc("/api/v1/overview", func(w http.ResponseWriter, r *http.Request) {
		json(w, `{"total":38,"by_state":{"done":36,"failed":2,"needs_approval":1},"pending_approvals":1,
"stage_avg":{"queued":0.2,"preparing":2,"agent_running":25,"collecting":1.3,"verifying":134,"publishing":3},
"todo":[{"kind":"approval","task":5,"approval":9,"text":"작업 #5 승인 대기: 정책 변경 <img src=x onerror=alert(1)>"}]}`)
	})
	serve := func(w http.ResponseWriter, b []byte) { json(w, string(b)) }
	mux.HandleFunc("/api/v1/tasks", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			// submit: 201 with the first task of the actions fixture (id 41)
			var rows []map[string]any
			_ = stdjson.Unmarshal(fixture("tasks-actions.json"), &rows)
			b, _ := stdjson.Marshal(rows[0])
			w.WriteHeader(201)
			serve(w, b)
			return
		}
		var rows []map[string]any
		if err := stdjson.Unmarshal(fixture("tasks.json"), &rows); err != nil {
			t.Fatal(err)
		}
		var more []map[string]any
		_ = stdjson.Unmarshal(fixture("tasks-actions.json"), &more)
		rows = append(rows, more...)
		hostile := "<img src=x onerror=alert(1)> \x1b[31mred\u202eevil\u0000"
		// docs/58 phase 4: tasks of the registry's projects (the project screen and the ?project= filter map a task to its
		// project by the folder it ran in): docs has four (one hostile), billing one, calc none
		hostileReq := "<img src=x onerror=alert(1)> \x1b[31mred\u202eevil\u0000 " + strings.Repeat("긴 요청 ", 30)
		for _, pt := range []struct {
			id           int
			repo, prompt string
			state        string
		}{
			{70, "/home/orch/repos/docs", "README 오타를 고친다", "done"},
			{71, "/home/orch/repos/docs", "설치 안내 문서를 새로 쓴다", "failed"},
			{72, "/home/orch/repos/docs", hostileReq, "running"},
			{73, "/home/orch/repos/docs", "링크 검사를 추가한다", "done"},
			{74, "/home/orch/repos/billing", "청구서 반올림 오류를 고친다", "done"},
		} {
			rows = append(rows, map[string]any{"id": pt.id, "repo": pt.repo, "base": "main", "prompt": pt.prompt, "class": "docs",
				"agent": "claude", "state": pt.state, "attempts": 1, "created_at": "2026-11-18T09:00:00Z", "updated_at": "2026-11-18T10:0" + strconv.Itoa(pt.id-70) + ":00Z"})
		}
		rows = append(rows, map[string]any{"id": 40, "repo": hostile, "base": "main", "prompt": hostile, "class": "docs",
			"agent": "claude", "state": hostile, "attempts": 1, "created_at": "2026-11-09T11:00:00Z", "updated_at": "2026-11-09T11:00:00Z"})
		b, _ := stdjson.Marshal(rows)
		serve(w, b)
	})
	// W2a: repos, policy classes, an in-progress task (41, cancellable), a
	// retryable failed task (42) and the ops variants (select with
	// /dev-set-ops?name=<fixture file>, default ops.json).
	// the policy classes of the real server (toy, sample-app, registered), so the class that follows the
	// chosen repository can be seen (docs/35 W3d1 task class); the rest is the fixture
	mux.HandleFunc("/api/v1/policy", func(w http.ResponseWriter, r *http.Request) {
		var pol map[string]any
		if err := stdjson.Unmarshal(fixture("policy.json"), &pol); err != nil {
			t.Fatal(err)
		}
		pol["classes"] = map[string]any{"toy": "auto", "sample-app": "auto", "registered": "manual"}
		b, _ := stdjson.Marshal(pol)
		serve(w, b)
	})
	// docs/58 phase 4: the repository list also has the registry projects' folders, so 작업 만들기 on a project
	// screen (#/tasks/new?project=<id>) can choose its repository
	mux.HandleFunc("/api/v1/repos", func(w http.ResponseWriter, r *http.Request) {
		var rows []map[string]any
		if err := stdjson.Unmarshal(fixture("repos.json"), &rows); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"docs", "calc", "billing", "toy", "sample-app"} {
			rows = append(rows, map[string]any{"path": "/home/orch/repos/" + name, "head": "0123456789abcdef0123456789abcdef01234567", "branch": "main", "branches": []string{"main"}})
		}
		b, _ := stdjson.Marshal(rows)
		serve(w, b)
	})
	var opsMu sync.Mutex
	opsName := "ops.json"
	mux.HandleFunc("/api/v1/ops", func(w http.ResponseWriter, r *http.Request) {
		opsMu.Lock()
		n := opsName
		opsMu.Unlock()
		serve(w, fixture(n))
	})
	// docs/61 settings view: GET /api/v1/settings/server in four states, from ORCH_WEB_SETTINGS or
	// /dev-set-settings?state=full|nobroker|old|hostile. old answers an HTML 404 like a server without the read;
	// hostile fills every field with odd values (the page must show text only and skip what is not a name).
	var setMu sync.Mutex
	setState := os.Getenv("ORCH_WEB_SETTINGS")
	if setState == "" {
		setState = "full"
	}
	mux.HandleFunc("/api/v1/settings/server", func(w http.ResponseWriter, r *http.Request) {
		setMu.Lock()
		st := setState
		setMu.Unlock()
		if st == "old" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(404)
			_, _ = w.Write([]byte("<html><body>404 page not found</body></html>"))
			return
		}
		policy := map[string]any{
			"features": []map[string]any{{"id": "push_branch", "enabled": true}, {"id": "draft_pr", "enabled": true}, {"id": "ai_review", "enabled": true},
				{"id": "pr_commands", "enabled": true}, {"id": "pr_revise", "enabled": false}, {"id": "base_repair", "enabled": true}},
			"ai_reviewers":  []string{"openai", "claude", "codex"},
			"limits":        map[string]any{"agent_timeout_seconds": 600, "max_concurrent": 1, "max_commits": 50, "max_fetch_bytes": 20971520},
			"default_level": "L0", "classes": []map[string]any{{"name": "toy", "level": "L1"}, {"name": "docs", "level": "L0"}},
			"classes_skipped": 0, "repo_roots": 1, "hash12": "2a98350fe9c6",
		}
		out := map[string]any{
			"policy":   policy,
			"commands": map[string]any{"review_authors": 2, "revise_authors": 1, "member_review_min": 30, "member_revise_min": 40, "list_per_hour": 60},
			"web_urls": map[string]any{"pins": 1},
			"build":    map[string]any{"orchd": "555defbc1234+dirty", "gate": "0.1.0", "broker": "0a1b2c3d4e5f"},
			"broker":   "ok",
		}
		switch st {
		case "nobroker":
			out["commands"], out["web_urls"], out["broker"] = nil, nil, "unavailable"
			out["build"] = map[string]any{"orchd": "555defbc1234", "gate": "0.1.0", "broker": ""}
		case "hostile":
			h := "<img src=x onerror=alert(1)>\u202e\x1b[31m" + strings.Repeat("x", 300)
			policy["features"] = []map[string]any{{"id": h, "enabled": true}, {"id": "draft_pr", "enabled": h}, {"id": "x_" + strings.Repeat("y", 40), "enabled": true},
				{"id": "future_thing", "enabled": true}, {"id": "ai_review", "enabled": false}}
			policy["ai_reviewers"] = []string{h, "claude", "mystery_ai"}
			policy["limits"] = map[string]any{"agent_timeout_seconds": h, "max_concurrent": -3, "max_commits": 1e30, "max_fetch_bytes": 1.5}
			policy["default_level"] = h
			policy["classes"] = []map[string]any{{"name": h, "level": "L1"}, {"name": "ok-class", "level": h}, {"name": "toy", "level": "L2"}}
			policy["classes_skipped"] = 3
			policy["repo_roots"] = h
			policy["hash12"] = h
			out["commands"] = map[string]any{"review_authors": h, "revise_authors": -1, "member_review_min": 35, "member_revise_min": 0, "list_per_hour": 1e30}
			out["web_urls"] = map[string]any{"pins": h}
			out["build"] = map[string]any{"orchd": h, "gate": h, "broker": h}
		}
		b, _ := stdjson.Marshal(out)
		serve(w, b)
	})
	// docs/62 chat drawer: the five /api/v1/chat/* endpoints with a canned conversation store. State from
	// ORCH_WEB_CHAT or /dev-set-chat?state=on|off|locked|swerr|old|slow|errors: on answers (a message with "적대" or "hostile"
	// gets the hostile-string answer), off = enabled:false, old = HTML 404 like an older server, slow = answer after
	// ~3 s, errors = each turn fails with the next error code of the list. docs/62 갱신 adds the runtime switch:
	// status carries config_locked and changed_at; locked = broker.json hard off (POST /chat/switch enable ->
	// 409 chat_hard_off); swerr = every POST /chat/switch fails with the next code of a list (hostile text in
	// the message); on and off flip through POST /chat/switch.
	var chatMu sync.Mutex
	chatChanged := ""
	chatSwErr := 0
	chatState := os.Getenv("ORCH_WEB_CHAT")
	if chatState == "" {
		chatState = "on"
	}
	type chatMsg struct {
		ID      int
		Role    string
		Content string
		Tools   []map[string]any
		At      string
	}
	type chatConv struct {
		ID, Title, Project string
		Updated            string
		Msgs               []chatMsg
	}
	chatConvs := []*chatConv{{ID: "c0123456789abcde0", Title: "대기 중인 승인", Updated: "2026-11-19T09:00:00Z", Msgs: []chatMsg{
		{ID: 1, Role: "user", Content: "대기 중인 승인이 있나요?", At: "2026-11-19T09:00:00Z"},
		{ID: 2, Role: "assistant", Content: "지금 대기 중인 승인은 없습니다.", Tools: []map[string]any{{"name": "list_approvals", "summary": "승인 대기 0건"}}, At: "2026-11-19T09:00:05Z"},
	}}}
	chatNext, chatErr := 1, 0
	chatErrCodes := []struct {
		code   string
		status int
	}{{"disabled", 403}, {"rate_limited", 429}, {"budget_exceeded", 402}, {"chat_blocked", 422}, {"model_no_tools", 422}, {"timeout", 504}, {"bad_request", 400}, {"not_found", 404}, {"broker_unavailable", 503}}
	chatJSON := func(w http.ResponseWriter, code int, v any) {
		b, _ := stdjson.Marshal(v)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_, _ = w.Write(b)
	}
	chatMsgJSON := func(m chatMsg) map[string]any {
		tools := m.Tools
		if tools == nil {
			tools = []map[string]any{}
		}
		return map[string]any{"id": m.ID, "role": m.Role, "content": m.Content, "tools": tools, "created_at": m.At}
	}
	mux.HandleFunc("/api/v1/chat/", func(w http.ResponseWriter, r *http.Request) {
		chatMu.Lock()
		st := chatState
		chatMu.Unlock()
		if st == "old" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(404)
			_, _ = w.Write([]byte("<html><body>404 page not found</body></html>"))
			return
		}
		path := strings.TrimPrefix(r.URL.Path, "/api/v1/chat/")
		switch {
		case path == "status" && r.Method == "GET":
			chatMu.Lock()
			changed := chatChanged
			chatMu.Unlock()
			if changed == "" {
				switch st {
				case "locked":
					changed = "2026-11-19T00:00:00Z"
				case "off":
				default:
					changed = "2026-11-20T01:02:03Z"
				}
			}
			chatJSON(w, 200, map[string]any{"enabled": st != "off" && st != "locked", "remaining_pct": 72, "per_user_hour": 30,
				"config_locked": st == "locked", "changed_at": changed})
		case path == "switch" && r.Method == "POST":
			var in struct {
				Enabled *bool `json:"enabled"`
			}
			dec := stdjson.NewDecoder(r.Body)
			dec.DisallowUnknownFields()
			if err := dec.Decode(&in); err != nil || in.Enabled == nil {
				chatJSON(w, 400, map[string]any{"error": map[string]any{"code": "bad_request", "message": "bad"}})
				return
			}
			if st == "locked" && *in.Enabled {
				chatJSON(w, 409, map[string]any{"error": map[string]any{"code": "chat_hard_off", "message": "<img src=x onerror=alert(1)> server text must never be shown"}})
				return
			}
			if st == "swerr" {
				codes := []struct {
					code   string
					status int
				}{{"rate_limited", 429}, {"broker_unavailable", 503}, {"chat_switch_failed", 503}, {"outcome_unknown", 504}, {"surprise", 500}}
				chatMu.Lock()
				e := codes[chatSwErr%len(codes)]
				chatSwErr++
				chatMu.Unlock()
				chatJSON(w, e.status, map[string]any{"error": map[string]any{"code": e.code, "message": "<img src=x onerror=alert(1)> server text must never be shown"}})
				return
			}
			now := time.Now().UTC().Format(time.RFC3339)
			chatMu.Lock()
			chatChanged = now
			if st == "on" || st == "off" {
				chatState = map[bool]string{true: "on", false: "off"}[*in.Enabled]
			}
			chatMu.Unlock()
			chatJSON(w, 200, map[string]any{"enabled": *in.Enabled, "config_locked": st == "locked", "changed_at": now})
		case path == "turn" && r.Method == "POST":
			if st == "off" {
				chatJSON(w, 403, map[string]any{"error": map[string]any{"code": "disabled", "message": "chat is disabled"}})
				return
			}
			var in struct {
				ConversationID string `json:"conversation_id"`
				ProjectID      string `json:"project_id"`
				TaskID         int    `json:"task_id"`
				Message        string `json:"message"`
			}
			if err := stdjson.NewDecoder(r.Body).Decode(&in); err != nil || strings.TrimSpace(in.Message) == "" || len(in.Message) > 16000 {
				chatJSON(w, 400, map[string]any{"error": map[string]any{"code": "bad_request", "message": "bad"}})
				return
			}
			if st == "errors" {
				chatMu.Lock()
				e := chatErrCodes[chatErr%len(chatErrCodes)]
				chatErr++
				chatMu.Unlock()
				chatJSON(w, e.status, map[string]any{"error": map[string]any{"code": e.code, "message": "<img src=x onerror=alert(1)> server text must never be shown"}})
				return
			}
			if st == "slow" {
				time.Sleep(3 * time.Second)
			}
			ans := "프로젝트 구조를 읽어 봤습니다.\n\n핵심은 두 부분입니다. 서버 코드는 `internal/` 아래에, 웹 콘솔은 `internal/orch/web/static/`에 있습니다.\n\n```go\nfunc main() {\n\tfmt.Println(\"hello\")\n}\n```\n\n더 보고 싶은 파일이 있으면 알려 주세요."
			tools := []map[string]any{{"name": "project_tree", "summary": "폴더 2개를 훑었습니다"}, {"name": "read_file", "summary": "파일 2개를 읽었습니다", "files": []string{"cmd/main.go", "internal/orch/web/static/app.js"}}}
			masked := 1
			if strings.Contains(strings.ToLower(in.Message), "hostile") || strings.Contains(in.Message, "적대") {
				h := "<img src=x onerror=alert(1)> <script>alert(2)</script> [링크](javascript:alert(3)) ![x](http://evil/x.png) \u202e\x1b[31m"
				ans = h + "\n\n```\n" + h + "\n```\n\n" + h
				tools = []map[string]any{{"name": "read_file", "summary": h, "files": []string{h, strings.Repeat("a/", 80) + "very-long-file-name.ts"}}}
				masked = 0
			}
			chatMu.Lock()
			var c *chatConv
			for _, x := range chatConvs {
				if x.ID == in.ConversationID {
					c = x
				}
			}
			if c == nil {
				if in.ConversationID != "" {
					chatMu.Unlock()
					chatJSON(w, 404, map[string]any{"error": map[string]any{"code": "not_found", "message": "no"}})
					return
				}
				chatNext++
				title := in.Message
				if r := []rune(title); len(r) > 30 {
					title = string(r[:30])
				}
				c = &chatConv{ID: "c" + strconv.Itoa(1000000000000000+chatNext), Title: title, Project: in.ProjectID}
				chatConvs = append(chatConvs, c)
			}
			now := time.Now().UTC().Format(time.RFC3339)
			mid := len(c.Msgs) + 1
			c.Msgs = append(c.Msgs, chatMsg{ID: mid, Role: "user", Content: in.Message, At: now}, chatMsg{ID: mid + 1, Role: "assistant", Content: ans, Tools: tools, At: now})
			c.Updated = now
			id := c.ID
			chatMu.Unlock()
			chatJSON(w, 200, map[string]any{"conversation_id": id, "message_id": mid + 1, "answer": ans, "tools": tools, "usage": map[string]any{"tokens": 1234, "hops": 3}, "masked": masked, "blocked": ""})
		case path == "conversations" && r.Method == "GET":
			chatMu.Lock()
			rows := []map[string]any{}
			for _, c := range chatConvs {
				rows = append(rows, map[string]any{"id": c.ID, "title": c.Title, "project_id": c.Project, "updated_at": c.Updated, "message_count": len(c.Msgs)})
			}
			chatMu.Unlock()
			chatJSON(w, 200, rows)
		case strings.HasPrefix(path, "conversations/") && (r.Method == "GET" || r.Method == "DELETE"):
			id := strings.TrimPrefix(path, "conversations/")
			chatMu.Lock()
			defer chatMu.Unlock()
			for i, c := range chatConvs {
				if c.ID != id {
					continue
				}
				if r.Method == "DELETE" {
					chatConvs = append(chatConvs[:i], chatConvs[i+1:]...)
					chatJSON(w, 200, map[string]any{"deleted": true})
					return
				}
				msgs := []map[string]any{}
				for _, m := range c.Msgs {
					msgs = append(msgs, chatMsgJSON(m))
				}
				chatJSON(w, 200, map[string]any{"id": c.ID, "title": c.Title, "project_id": c.Project, "messages": msgs})
				return
			}
			chatJSON(w, 404, map[string]any{"error": map[string]any{"code": "not_found", "message": "no"}})
		default:
			chatJSON(w, 405, map[string]any{"error": map[string]any{"code": "method_not_allowed", "message": "no"}})
		}
	})
	mux.HandleFunc("/api/v1/tasks/41/events", func(w http.ResponseWriter, r *http.Request) {
		var d map[string]any
		_ = stdjson.Unmarshal(fixture("events-running.json"), &d)
		// the open step started 95 s ago, so the progress line shows a live elapsed time
		steps := d["steps"].([]any)
		steps[2].(map[string]any)["at"] = time.Now().Add(-95 * time.Second).UTC().Format(time.RFC3339)
		// A8: steps 0 and 1 carry token:mac-ssh and system (golden fixture), the
		// open step gets a hostile actor; task 38 shows session:alice, system and empty ones.
		steps[2].(map[string]any)["actor"] = "kind:<img src=x onerror=alert(1)>\u202eevil\x1b[31m" + strings.Repeat("x", 120)
		b, _ := stdjson.Marshal(d)
		serve(w, b)
	})
	mux.HandleFunc("/api/v1/tasks/42/events", func(w http.ResponseWriter, r *http.Request) {
		var rows []map[string]any
		_ = stdjson.Unmarshal(fixture("tasks-actions.json"), &rows)
		var d map[string]any
		_ = stdjson.Unmarshal(fixture("events-running.json"), &d)
		steps := d["steps"].([]any)[:3]
		steps = append(steps, map[string]any{"state": "failed", "seconds": 0, "note": "verify: restore failed", "at": "2026-11-09T13:03:00Z"})
		b, _ := stdjson.Marshal(map[string]any{"task": rows[1], "steps": steps, "verify": nil})
		serve(w, b)
	})
	mux.HandleFunc("/api/v1/tasks/41/cancel", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(409)
		json(w, `{"error":{"code":"state_changed","message":"dev"}}`)
	})
	mux.HandleFunc("/api/v1/tasks/42/retry", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(409)
		json(w, `{"error":{"code":"not_retryable","message":"dev","reason":"재시도 한도(3회)를 모두 썼습니다"}}`)
	})
	// B6: the AI plan flow (preview: /srv/repos/docs is "not allowed", any other
	// repository is allowed; refine: plan.json, or a hostile plan when the
	// requirement contains "hostile") and the merge request states of tasks
	// 51 (created), 52 (failed) and 53 (skipped).
	mux.HandleFunc("/api/v1/refine/preview", func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Repo string }
		_ = stdjson.NewDecoder(r.Body).Decode(&req)
		if req.Repo == "/srv/repos/docs" {
			serve(w, fixture("preview-not-allowed.json"))
			return
		}
		serve(w, fixture("preview.json"))
	})
	mux.HandleFunc("/api/v1/refine", func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Text string }
		_ = stdjson.NewDecoder(r.Body).Decode(&req)
		time.Sleep(1500 * time.Millisecond) // so the loading text can be looked at
		if strings.Contains(req.Text, "hostile") {
			hostile := "<img src=x onerror=alert(1)> javascript:alert(1) \x1b[31mred\u202eevil\u0000"
			b, _ := stdjson.Marshal(map[string]any{"summary": hostile + strings.Repeat("A", 3000),
				"items": []map[string]any{{"id": "r1", "title": hostile + strings.Repeat("B", 400), "description": hostile + "\n" + strings.Repeat("C", 2000),
					"files": []string{hostile, "javascript:alert(1)", "../../etc/passwd"}}, {"id": "r2\"><img src=x onerror=alert(1)>", "title": "둘째", "description": "", "files": []string{}}},
				"questions": []map[string]any{{"id": "q1", "text": hostile}}, "out_of_scope": []string{hostile},
				"usage": map[string]int{"input_tokens": 1, "output_tokens": 1}})
			serve(w, b)
			return
		}
		serve(w, fixture("plan.json"))
	})
	for id, name := range map[string]string{"51": "task-mr-created.json", "52": "task-mr-failed.json", "53": "task-mr-skipped.json"} {
		file := name
		mux.HandleFunc("/api/v1/tasks/"+id+"/events", func(w http.ResponseWriter, r *http.Request) { serve(w, fixture(file)) })
	}
	// M2b: a bad_url failure (now retryable; the retry here creates a GitHub PR) and a created GitHub PR,
	// both derived in memory from the golden fixtures (which stay as they are).
	withTask := func(file string, id int, over map[string]any) []byte {
		var doc map[string]any
		_ = stdjson.Unmarshal(fixture(file), &doc)
		task, _ := doc["task"].(map[string]any)
		task["id"] = id
		for k, v := range over {
			task[k] = v
		}
		b, _ := stdjson.Marshal(doc)
		return b
	}
	var badURLRetried bool
	mux.HandleFunc("/api/v1/tasks/55/events", func(w http.ResponseWriter, r *http.Request) {
		if badURLRetried {
			serve(w, withTask("task-mr-created.json", 55, map[string]any{"mr_url": "https://github.com/o/r/pull/3", "mr_iid": 3}))
			return
		}
		serve(w, withTask("task-mr-failed.json", 55, map[string]any{"mr_code": "bad_url"}))
	})
	mux.HandleFunc("/api/v1/tasks/55/mr", func(w http.ResponseWriter, r *http.Request) {
		badURLRetried = true
		json(w, `{"mr_state":"created"}`)
	})
	mux.HandleFunc("/api/v1/tasks/56/events", func(w http.ResponseWriter, r *http.Request) {
		serve(w, withTask("task-mr-created.json", 56, map[string]any{"mr_url": "https://github.com/o/r/pull/3", "mr_iid": 3}))
	})
	// M2c: a merge request skipped by policy (the allowlist has no draft_pr)
	mux.HandleFunc("/api/v1/tasks/57/events", func(w http.ResponseWriter, r *http.Request) {
		serve(w, withTask("task-mr-skipped.json", 57, map[string]any{"mr_code": "policy"}))
	})
	// docs/47: task 61 failed on a red base (base_not_green) with a diagnosis; the
	// repair button, form and confirmation work against a mocked propose (the
	// real change, so the browser's own check passes) and apply (task 62).
	// Task 63 is the same failure whose base already has a repair task.
	const repairBase = "3f9a1c2e7b5d4f6a8c0e1b2d3f4a5b6c7d8e9f01"
	repairTask := func(id int) []byte {
		b, _ := stdjson.Marshal(map[string]any{"task": map[string]any{"id": id, "repo": "/home/orch/repos/calc-lib", "base": repairBase,
			"prompt": "calc 모듈의 합계 함수를 정리해 주세요", "class": "docs", "agent": "codex", "state": "failed", "attempts": 1,
			"verdict": "verification_incomplete", "error": "verification_incomplete: base_not_green",
			"head_sha": "9e8d7c6b5a4f3e2d1c0b9a8f7e6d5c4b3a2f1e0d", "created_at": "2026-11-17T01:00:00Z", "updated_at": "2026-11-17T01:09:00Z"},
			"steps": []map[string]any{{"state": "queued", "seconds": 2, "note": "submitted", "at": "2026-11-17T01:00:00Z"},
				{"state": "agent_running", "seconds": 240, "note": "agent finished (rc=0)", "at": "2026-11-17T01:00:02Z"},
				{"state": "verifying", "seconds": 180, "note": "verification_incomplete: base_not_green", "at": "2026-11-17T01:04:02Z"},
				{"state": "failed", "seconds": 0, "note": "verification_incomplete: base_not_green", "at": "2026-11-17T01:07:02Z"}},
			"verify": nil})
		return b
	}
	repairDiag := `{"cause":"main 병합에서 calc/core.py의 max_of 함수가 사라져 시험 수집이 실패합니다.","evidence":"ImportError: cannot import name 'max_of' from 'calc.core'","proposal":"calc/core.py에 max_of(values)를 되살리고, 그 함수를 쓰는 calc/__init__.py의 import를 그대로 두세요.","confidence":"high","created_at":"2026-11-17T01:08:00Z"}`
	for _, id := range []int{61, 63} {
		id := id
		mux.HandleFunc("/api/v1/tasks/"+strconv.Itoa(id)+"/events", func(w http.ResponseWriter, r *http.Request) { serve(w, repairTask(id)) })
		mux.HandleFunc("/api/v1/tasks/"+strconv.Itoa(id)+"/diagnosis", func(w http.ResponseWriter, r *http.Request) { json(w, repairDiag) })
	}
	// agent tail (docs/10 section 26): tasks 91 (failed, agent made no commit, with a tail), 92 (done, with a tail),
	// 93 (failed, no tail: an older run), 94 (failed, no commit, hostile tail). Their detail answers carry agent_tail.
	tailTask := func(id int, state, tail string, steps []map[string]any) []byte {
		task := map[string]any{"id": id, "repo": "/home/orch/repos/docs", "base": "main", "prompt": "설치 안내 문서를 정리해 주세요",
			"class": "docs", "agent": "claude", "state": state, "attempts": 0, "created_at": "2026-11-20T01:00:00Z", "updated_at": "2026-11-20T01:06:00Z",
			"agent_tail": tail}
		if state == "done" {
			task["head_sha"] = "9e8d7c6b5a4f3e2d1c0b9a8f7e6d5c4b3a2f1e0d"
			task["verdict"] = "ok"
		}
		b, _ := stdjson.Marshal(map[string]any{"task": task, "steps": steps, "verify": nil})
		return b
	}
	noCommitSteps := []map[string]any{{"state": "queued", "seconds": 2, "note": "created", "at": "2026-11-20T01:00:00Z"},
		{"state": "agent_running", "seconds": 240, "note": "agent vm prepared", "at": "2026-11-20T01:00:02Z"},
		{"state": "collecting", "seconds": 1, "note": "agent finished (rc=0)", "at": "2026-11-20T01:04:02Z"},
		{"state": "failed", "seconds": 0, "note": "agent made no commit", "at": "2026-11-20T01:04:03Z"}}
	doneSteps := []map[string]any{{"state": "queued", "seconds": 2, "note": "created", "at": "2026-11-20T01:00:00Z"},
		{"state": "agent_running", "seconds": 200, "note": "agent vm prepared", "at": "2026-11-20T01:00:02Z"},
		{"state": "done", "seconds": 0, "note": "published", "at": "2026-11-20T01:06:00Z"}}
	mux.HandleFunc("/api/v1/tasks/91/events", func(w http.ResponseWriter, r *http.Request) {
		serve(w, tailTask(91, "failed", "요청한 문서는 이미 최신 상태라 바꿀 내용이 없습니다.\n\n- docs/install.md: 변경 없음\n- README.md: 변경 없음\n\n커밋을 만들지 않고 종료합니다.", noCommitSteps))
	})
	mux.HandleFunc("/api/v1/tasks/92/events", func(w http.ResponseWriter, r *http.Request) {
		serve(w, tailTask(92, "done", "설치 안내를 3단계로 정리하고 링크를 고쳤습니다.\n변경한 파일: docs/install.md", doneSteps))
	})
	mux.HandleFunc("/api/v1/tasks/93/events", func(w http.ResponseWriter, r *http.Request) {
		serve(w, tailTask(93, "failed", "", noCommitSteps))
	})
	mux.HandleFunc("/api/v1/tasks/94/events", func(w http.ResponseWriter, r *http.Request) {
		serve(w, tailTask(94, "failed", "<img src=x onerror=alert(1)><script>alert(2)</script> [링크](http://evil.example) https://evil.example/x \x1b[31mred\x07 \u202eevil\n"+
			strings.Repeat("A", 300)+"\n"+strings.Repeat("가나다 ", 120)+"\n마지막 줄 END", noCommitSteps))
	})
	mux.HandleFunc("/api/v1/tasks/61/repair", func(w http.ResponseWriter, r *http.Request) { json(w, `{"available":true,"code":""}`) })
	mux.HandleFunc("/api/v1/tasks/63/repair", func(w http.ResponseWriter, r *http.Request) {
		json(w, `{"available":false,"code":"already_repaired","repair_task":62}`)
	})
	mux.HandleFunc("POST /api/v1/tasks/61/repair/propose", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Prompt string `json:"prompt"`
		}
		_ = stdjson.NewDecoder(r.Body).Decode(&req)
		sum := sha256.Sum256([]byte(req.Prompt))
		fields := map[string]any{"task": "61", "base": repairBase, "prompt_sha256": hex.EncodeToString(sum[:])}
		change, err := registrymsg.ChangeHash(registrymsg.ActionRepairTask, "calc-lib", fields)
		if err != nil {
			w.WriteHeader(400)
			json(w, `{"error":{"code":"bad_prompt","message":"dev"}}`)
			return
		}
		issued := time.Now().UTC().Truncate(time.Second)
		msg := signing.RegistryMessage{Action: registrymsg.ActionRepairTask, Subject: "calc-lib", Change: change, Request: registrymsg.NewRequestID(), Issued: issued}
		b, _ := stdjson.Marshal(map[string]any{"action": "repair_task", "subject": "calc-lib", "fields": fields, "message": msg.Text(), "change": change,
			"request": msg.Request, "issued": issued.Format("2006-01-02T15:04:05Z"),
			"preview": []string{"작업 61의 빨간 base(3f9a1c2e)를 고치는 복구 작업을 하나 만듭니다(프로젝트 'calc-lib')",
				"서명하면 이 base의 빨간 상태를 허용하고 결과가 초록일 때만 통과합니다(변경 5개 파일·150줄 이내)",
				"에이전트는 서명한 지시문만 받습니다. 지시문은 PR 본문에 들어가지 않습니다",
				"서명하면 복구 작업이 바로 만들어집니다. 이 서명은 5분 안에 한 번만 쓸 수 있습니다"},
			"suggested_prompt": "calc/core.py에 max_of(values)를 되살리세요."})
		serve(w, b)
	})
	mux.HandleFunc("POST /api/v1/tasks/61/repair/apply", func(w http.ResponseWriter, r *http.Request) { json(w, `{"task":62}`) })
	mux.HandleFunc("/api/v1/tasks/52/mr", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(502)
		json(w, `{"error":{"code":"upstream_error","message":"dev <img src=x onerror=alert(1)>","reason":"코드: upstream_error"}}`)
	})
	mux.HandleFunc("/api/v1/tasks/38/events", func(w http.ResponseWriter, r *http.Request) { serve(w, fixture("events.json")) })
	mux.HandleFunc("/api/v1/tasks/38/diff", func(w http.ResponseWriter, r *http.Request) { serve(w, fixture("diff.json")) })
	mux.HandleFunc("/api/v1/tasks/37/events", func(w http.ResponseWriter, r *http.Request) { serve(w, fixture("events.json")) })
	mux.HandleFunc("/api/v1/tasks/37/diff", func(w http.ResponseWriter, r *http.Request) { serve(w, fixture("diff-truncated.json")) })
	mux.HandleFunc("/api/v1/tasks/38/report", func(w http.ResponseWriter, r *http.Request) {
		json(w, `{"verdict":"weakened","note":"<script>alert(1)</script> \u001b[31m","checks":[{"id":"unit","ok":true}]}`)
	})
	// Approvals: the golden signed-mode details (9: complete, 10: truncated)
	// and a passkey list for the login screen. Grants are refused (no real
	// passkey here): the dev server never accepts a signature.
	detail := func(name string, id int) []byte {
		var d map[string]any
		if err := stdjson.Unmarshal(fixture(name), &d); err != nil {
			t.Fatal(err)
		}
		d["id"] = id
		b, _ := stdjson.Marshal(d)
		return b
	}
	mux.HandleFunc("/api/v1/approvals", func(w http.ResponseWriter, r *http.Request) {
		json(w, `[{"id":9,"task_id":38,"kind":"protected_modified","hash":"3273763058ed786269abfd318c01a425c417aeb4b196118f5c43206a0396f4ef","base":"1111111111111111111111111111111111111111","head":"89abcdef0123456789abcdef0123456789abcdef","status":"pending","reason":"r"},
{"id":10,"task_id":38,"kind":"protected_modified","hash":"3273763058ed786269abfd318c01a425c417aeb4b196118f5c43206a0396f4ef","base":"1111111111111111111111111111111111111111","head":"89abcdef0123456789abcdef0123456789abcdef","status":"pending","reason":"r"},
{"id":11,"task_id":38,"kind":"publish_outside_allowlist","hash":"dafbe2fdc61a991ad960a71e7d456a2e817b5ed26af792479b6b7e35f8fbe7d6","base":"1111111111111111111111111111111111111111","head":"89abcdef0123456789abcdef0123456789abcdef","status":"pending","reason":"push"}]`)
	})
	mux.HandleFunc("/api/v1/approvals/9", func(w http.ResponseWriter, r *http.Request) { serve(w, detail("approval.json", 9)) })
	mux.HandleFunc("/api/v1/approvals/11", func(w http.ResponseWriter, r *http.Request) { serve(w, fixture("approval-publish.json")) })
	mux.HandleFunc("/api/v1/approvals/10", func(w http.ResponseWriter, r *http.Request) { serve(w, detail("approval-truncated.json", 10)) })
	mux.HandleFunc("/api/v1/approvals/9/grant", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(409)
		json(w, `{"error":{"code":"hash_changed","message":"dev"}}`)
	})
	mux.HandleFunc("/api/v1/auth/signers", func(w http.ResponseWriter, r *http.Request) {
		json(w, `{"signers":[{"id":"phone","credential_id":"AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8","label":"내 폰 <b>x</b>"},
{"id":"mac.backup","credential_id":"HxwdHhscGxoZGBcWFRQTEhEQDw4NDAsKCQgHBgUEAwIBAA","label":"예비 키"}]}`)
	})
	// W3a: the project registry. The state lives in memory. A successful apply
	// changes it (a register adds a row, a set_flag flips ai_context), so the
	// list can be seen to change. No signature is verified here: this is a
	// look at the screens, not a test of the broker. Select behaviour with
	// /dev-set-projects?propose=ok|mismatch&apply=ok|<error code>.
	var projMu sync.Mutex
	projects := []map[string]any{
		{"id": "docs", "path": "/home/orch/repos/docs", "kind": "docs", "ai_context": false, "gitlab": map[string]any{"project": "team/docs", "project_id": nil}, "auto_merge": map[string]any{"enabled": false}},
		{"id": "calc", "path": "/home/orch/repos/calc", "kind": "code", "ai_context": true, "gitlab": nil, "auto_merge": map[string]any{"enabled": false}},
		{"id": "billing", "path": "/home/orch/repos/billing", "kind": "registered", "ai_context": false, "provider": "gl", "gitlab": map[string]any{"project": "team/billing", "project_id": 77}, "auto_merge": map[string]any{"enabled": false}, "cloned": false},
		{"id": "sample-app", "path": "/home/orch/repos/sample-app", "kind": "legacy", "ai_context": false, "gitlab": nil, "auto_merge": map[string]any{"enabled": false}},
		// docs/58 phase 4: a project whose strings are hostile (the id is a valid id; the rest is text)
		{"id": "odd-one", "path": "/home/orch/repos/<img src=x onerror=alert(1)>", "kind": "<b>kind</b>", "ai_context": true, "provider": "gl", "gitlab": map[string]any{"project": "team/<script>alert(1)</script>", "project_id": 5}, "auto_merge": map[string]any{"enabled": false}, "cloned": true, "switches": map[string]any{"pr": true, "review_openai": false, "review_claude": true, "review_codex": false}},
	}
	projPropose, projApply := "ok", "ok"
	projStatus := map[string]int{"not_signed": 400, "bad_signature": 403, "unknown_signer": 403, "stale_signature": 403, "signers_unavailable": 503,
		"request_reused": 409, "change_mismatch": 400, "project_exists": 409, "project_unknown": 404, "path_not_allowed": 400,
		"registry_unavailable": 503, "not_supported": 400, "outcome_unknown": 504, "project_rate_limited": 429}
	mux.HandleFunc("/api/v1/projects/candidates", func(w http.ResponseWriter, r *http.Request) {
		if os.Getenv("ORCH_WEB_LONGPATH") != "" { // a 300-character candidate path, for the 390px check
			long := "/home/orch/repos/" + strings.Repeat("abcdefghij", 28) + "x"
			b, _ := stdjson.Marshal(map[string]any{"candidates": []map[string]any{{"path": long, "head": "0123456789abcdef0123456789abcdef01234567"}}, "kinds": []string{"docs"}})
			serve(w, b)
			return
		}
		serve(w, fixture("projects-candidates.json"))
	})
	type projBody struct {
		Action  string         `json:"action"`
		Subject string         `json:"subject"`
		Fields  map[string]any `json:"fields"`
		Change  string         `json:"change"`
	}
	mux.HandleFunc("/api/v1/projects/propose", func(w http.ResponseWriter, r *http.Request) {
		var in projBody
		_ = stdjson.NewDecoder(r.Body).Decode(&in)
		change, err := registrymsg.ChangeHash(in.Action, in.Subject, in.Fields)
		if err != nil {
			w.WriteHeader(400)
			json(w, `{"error":{"code":"bad_request","message":"dev"}}`)
			return
		}
		projMu.Lock()
		mode := projPropose
		projMu.Unlock()
		shown := change
		if mode == "mismatch" {
			shown = strings.Repeat("0", 64) // a server that signs something else than the screen says
		}
		issued := time.Now().UTC().Truncate(time.Second)
		msg := signing.RegistryMessage{Action: in.Action, Subject: in.Subject, Change: shown, Request: registrymsg.NewRequestID(), Issued: issued}
		ai, _ := in.Fields["ai_context"].(bool)
		if in.Action == "set_flag" {
			ai, _ = in.Fields["value"].(bool)
		}
		on := "[중요] 이 저장소의 파일 내용이 외부 AI 서비스(OpenAI)로 전송될 수 있게 허용합니다. AI 계획 기능을 쓰면 요구사항과 저장소의 일부 파일 내용이 서비스 밖으로 나갑니다"
		off := "이 저장소의 파일 내용은 AI 서비스로 전송되지 않습니다(전송 허용 꺼짐)"
		line := off
		if ai {
			line = on
		}
		pv := []string{"새 프로젝트 '" + in.Subject + "'를 등록합니다", line, "서명하면 이 변경이 바로 적용됩니다. 이 서명은 5분 안에 한 번만 쓸 수 있습니다"}
		if in.Action == "set_flag" {
			pv = []string{"프로젝트 '" + in.Subject + "'의 AI 전송 허용 설정을 바꿉니다", line, "서명하면 이 변경이 바로 적용됩니다. 이 서명은 5분 안에 한 번만 쓸 수 있습니다"}
		}
		b, _ := stdjson.Marshal(map[string]any{"action": in.Action, "subject": in.Subject, "fields": in.Fields, "message": msg.Text(), "change": shown,
			"request": msg.Request, "issued": issued.Format("2006-01-02T15:04:05Z"), "preview": pv})
		serve(w, b)
	})
	mux.HandleFunc("/api/v1/projects/apply", func(w http.ResponseWriter, r *http.Request) {
		var in projBody
		_ = stdjson.NewDecoder(r.Body).Decode(&in)
		projMu.Lock()
		defer projMu.Unlock()
		if projApply != "ok" {
			st := projStatus[projApply]
			if st == 0 {
				st = 500
			}
			w.WriteHeader(st)
			json(w, `{"error":{"code":"`+projApply+`","message":"dev <img src=x onerror=alert(1)> SERVER-WORDS"}}`)
			return
		}
		switch in.Action {
		case "register_project":
			p := map[string]any{"id": in.Subject, "path": in.Fields["path"], "kind": in.Fields["kind"], "ai_context": in.Fields["ai_context"], "gitlab": nil, "auto_merge": map[string]any{"enabled": false}}
			projects = append(projects, p)
			b, _ := stdjson.Marshal(p)
			serve(w, b)
		default:
			for _, p := range projects {
				if p["id"] == in.Subject {
					p["ai_context"] = in.Fields["value"]
					b, _ := stdjson.Marshal(p)
					serve(w, b)
					return
				}
			}
			w.WriteHeader(404)
			json(w, `{"error":{"code":"project_unknown","message":"dev"}}`)
		}
	})
	// W3b: the token menu. State in memory; a successful apply changes the list.
	// No signature is verified and no value is stored: the dev apply only checks
	// the rules the real broker checks (D3, hash bound to the request) and then
	// drops the value. Select behaviour with /dev-set-tokens?apply=ok|<code>&propose=ok|mismatch.
	var tokMu sync.Mutex
	dd := func(n int) *int { return &n }
	tokRows := []api.TokenView{
		{Ref: "openai", Kind: "openai", Last4: "ZQxw", Expires: "2027-06-30", SetAt: "2026-11-09T10:04:05Z", Source: "store", DaysLeft: dd(233), Usable: true},
		{Ref: "gitlab-main", Kind: "gitlab", Last4: "a1B2", Expires: "2026-11-13", SetAt: "2026-10-01T09:00:00Z", Source: "store", DaysLeft: dd(3), Usable: true},
		{Ref: "github-old", Kind: "github", Last4: "x9Y8", Expires: "2026-11-08", SetAt: "2026-05-01T09:00:00Z", Source: "store", DaysLeft: dd(-2), Usable: true},
		{Ref: "gitlab-docs", Kind: "gitlab", Last4: "q7w6", Source: "store", Usable: true},
		{Ref: "github-lost", Kind: "github", Last4: "m5n4", Expires: "2027-01-31", SetAt: "2026-08-01T09:00:00Z", Source: "store", DaysLeft: dd(82), Usable: false},
		{Ref: "github-main", Kind: "github", Last4: "Gh77", Expires: "2027-02-01", SetAt: "2026-10-01T09:00:00Z", Source: "store", DaysLeft: dd(80), Usable: true},
	}
	if os.Getenv("ORCH_WEB_LONGTOKEN") != "" { // long names and path-like strings, for the 390px check
		tokRows = append(tokRows,
			api.TokenView{Ref: "gitlab-" + strings.Repeat("abcdefghij", 3) + "xy", Kind: "gitlab", Last4: "w1w2", Expires: "2026-11-20", Source: "store", DaysLeft: dd(10), Usable: true},
			api.TokenView{Ref: "<img src=x onerror=alert(1)>", Kind: "javascript:" + strings.Repeat("k", 80), Last4: "<b>x", Expires: "2026-11-20", Source: "/very/long/path/" + strings.Repeat("segment/", 12), DaysLeft: dd(10), Usable: true})
	}
	tokApply, tokPropose := "ok", "ok"
	tokStatus := map[string]int{"not_signed": 400, "bad_signature": 403, "unknown_signer": 403, "stale_signature": 403, "signers_unavailable": 503,
		"request_reused": 409, "change_mismatch": 400, "bad_request": 400, "token_unknown": 404, "bad_kind": 400, "token_too_short": 400,
		"token_bad_format": 400, "value_mismatch": 400, "openai_singleton": 400, "token_exists_other_kind": 409, "tokens_unavailable": 503,
		"outcome_unknown": 504, "broker_unavailable": 503, "token_rate_limited": 429, "internal_error": 500, "broker_error": 502}
	tokErr := func(w http.ResponseWriter, code string) {
		st := tokStatus[code]
		if st == 0 {
			st = 500
		}
		w.WriteHeader(st)
		json(w, `{"error":{"code":"`+code+`","message":"dev <img src=x onerror=alert(1)> SERVER-WORDS"}}`)
	}
	mux.HandleFunc("/api/v1/settings/tokens", func(w http.ResponseWriter, r *http.Request) {
		tokMu.Lock()
		defer tokMu.Unlock()
		b, _ := stdjson.Marshal(map[string]any{"tokens": tokRows, "warn_days": 14})
		serve(w, b)
	})
	type tokBody struct {
		Action    string         `json:"action"`
		Subject   string         `json:"subject"`
		Fields    map[string]any `json:"fields"`
		Change    string         `json:"change"`
		Request   string         `json:"request"`
		Issued    string         `json:"issued"`
		Value     string         `json:"value"`
		Signature any            `json:"signature"`
	}
	mux.HandleFunc("/api/v1/tokens/begin", func(w http.ResponseWriter, r *http.Request) {
		var in tokBody
		_ = stdjson.NewDecoder(r.Body).Decode(&in)
		tokMu.Lock()
		mode := tokApply
		tokMu.Unlock()
		if mode == "token_rate_limited_begin" {
			tokErr(w, "token_rate_limited")
			return
		}
		b, _ := stdjson.Marshal(map[string]string{"request": registrymsg.NewRequestID(), "issued": time.Now().UTC().Truncate(time.Second).Format("2006-01-02T15:04:05Z")})
		serve(w, b)
	})
	mux.HandleFunc("/api/v1/tokens/message", func(w http.ResponseWriter, r *http.Request) {
		var in tokBody
		_ = stdjson.NewDecoder(r.Body).Decode(&in)
		change, err := registrymsg.ChangeHash(in.Action, in.Subject, in.Fields)
		issued, ierr := time.Parse("2006-01-02T15:04:05Z", in.Issued)
		if err != nil || ierr != nil {
			w.WriteHeader(400)
			json(w, `{"error":{"code":"bad_request","message":"dev"}}`)
			return
		}
		tokMu.Lock()
		mode := tokPropose
		tokMu.Unlock()
		shown := change
		if mode == "mismatch" {
			shown = strings.Repeat("0", 64)
		}
		msg := signing.RegistryMessage{Action: in.Action, Subject: in.Subject, Change: shown, Request: in.Request, Issued: issued.UTC()}
		stamp := "서명하면 이 변경이 바로 적용됩니다. 이 서명은 5분 안에 한 번만 쓸 수 있습니다"
		var pv []string
		if in.Action == "delete_token" {
			pv = []string{"토큰 '" + in.Subject + "'을(를) 삭제합니다. 이 이름으로 저장된 값이 지워집니다", "삭제 서명에는 토큰의 종류가 들어가지 않습니다. 이름이 맞는지만 확인하세요", stamp}
		} else {
			kind, _ := in.Fields["kind"].(string)
			exp, _ := in.Fields["expires"].(string)
			pv = []string{"토큰 '" + in.Subject + "'을(를) 저장합니다(종류: " + kind + "). 같은 이름이 같은 종류로 이미 있으면 새 값으로 바꿉니다"}
			if exp == "" {
				pv = append(pv, "만료일: 없음")
			} else {
				pv = append(pv, "만료일: "+exp+" (직접 적은 날짜입니다. 서버가 확인하지 않으며 날짜는 UTC로 셉니다)")
			}
			pv = append(pv, "이 토큰은 저장만 되고 아직 어떤 기능도 쓰지 않습니다(이후 연결 기능이 이름으로 가져다 씁니다)",
				"토큰 값은 이 화면과 서명 메시지에 들어가지 않고, 서명에는 값의 해시만 묶입니다", stamp)
		}
		b, _ := stdjson.Marshal(map[string]any{"message": msg.Text(), "change": shown, "request": in.Request, "issued": in.Issued, "preview": pv})
		serve(w, b)
	})
	mux.HandleFunc("/api/v1/tokens/apply", func(w http.ResponseWriter, r *http.Request) {
		var in tokBody
		_ = stdjson.NewDecoder(r.Body).Decode(&in)
		tokMu.Lock()
		defer tokMu.Unlock()
		if tokApply != "ok" {
			tokErr(w, tokApply)
			return
		}
		if in.Action == "delete_token" {
			if in.Value != "" {
				tokErr(w, "bad_request")
				return
			}
			for i, row := range tokRows {
				if row.Ref == in.Subject && row.Source == "store" {
					tokRows = append(tokRows[:i], tokRows[i+1:]...)
					b, _ := stdjson.Marshal(map[string]any{"ref": in.Subject, "deleted": true})
					serve(w, b)
					return
				}
			}
			tokErr(w, "token_unknown")
			return
		}
		// the rules the real broker applies; the value is dropped, never stored or logged
		kind, _ := in.Fields["kind"].(string)
		exp, _ := in.Fields["expires"].(string)
		hash, _ := in.Fields["value_hash"].(string)
		if hash != registrymsg.ValueHash(in.Request, in.Value) {
			tokErr(w, "value_mismatch")
			return
		}
		if len(in.Value) < 32 {
			tokErr(w, "token_too_short")
			return
		}
		for _, c := range []byte(in.Value) {
			if c < 0x21 || c > 0x7e {
				tokErr(w, "token_bad_format")
				return
			}
		}
		row := api.TokenView{Ref: in.Subject, Kind: kind, Last4: in.Value[len(in.Value)-4:], Expires: exp, SetAt: time.Now().UTC().Format("2006-01-02T15:04:05Z"), Source: "store", Usable: true}
		if exp != "" {
			if d, err := time.Parse("2006-01-02", exp); err == nil {
				row.DaysLeft = dd(int(time.Until(d).Hours() / 24))
			}
		}
		replaced := false
		for i := range tokRows {
			if tokRows[i].Ref == in.Subject && tokRows[i].Source == "store" {
				tokRows[i], replaced = row, true
			}
		}
		if !replaced {
			tokRows = append(tokRows, row)
		}
		b, _ := stdjson.Marshal(row)
		serve(w, b)
	})
	// W3c: providers, groups and project creation. State in memory. No signature
	// is verified and nothing real is called: this is a look at the screens. The
	// deploy key is a real ed25519 key from a fixed seed, so its fingerprint and
	// line hash are the ones the browser recomputes. Select what the next call
	// does with /dev-set-w3c?create=ok|partial|clone_failed|unknown|taken&clone=ok|fail|unknown.
	var w3cMu sync.Mutex
	// docs/59: WebURL is the registry's web address of a GitLab provider ("" = none of its own);
	// devConfigWebURLs stands for broker.json's gitlab_web_urls (the fallback). The rows cover every
	// web_url_source: gl (provider), gl-spare (config), gl-lab (default), gh (GitHub, always default),
	// and gl-odd carries a long hostile web address (shown as text only, cut to one line).
	type devProvider struct{ ID, Kind, BaseURL, SSHURL, TokenRef, WebURL string }
	devProviders := []devProvider{
		{"gl", "gitlab", "http://100.64.0.10:18082", "ssh://git@100.64.0.10", "gitlab-main", "http://192.168.0.100:18082"},
		{"gl-spare", "gitlab", "https://git.example.com", "ssh://git@git.example.com:2222", "gitlab-docs", ""},
		{"gh", "github", "https://api.github.com", "ssh://git@github.com", "github-main", ""},
		{"gl-lab", "gitlab", "http://gitlab.lab.example:18082", "ssh://git@gitlab.lab.example", "gitlab-main", ""},
		{"gl-odd", "gitlab", "http://gitlab.odd.example", "ssh://git@gitlab.odd.example", "gitlab-main",
			`http://"><img src=x onerror=alert(1)>.very-long-host-name-of-a-gitlab-web-address.internal.example.com:18082`},
	}
	devConfigWebURLs := map[string]string{"gl-spare": "https://gitlab.internal.example.com:8443"}
	devGroups := []map[string]string{{"path": "team", "name": "team"}, {"path": "team/sub", "name": "sub"}, {"path": "docs-group", "name": "docs-group"},
		// docs/53: some groups of the groups panel too (the panel's "이 그룹에 프로젝트 만들기" preselects them)
		{"path": "team/with-subgroups", "name": "with-subgroups"}, {"path": "platform", "name": "platform"}, {"path": "platform/infra", "name": "infra"},
		{"path": "sandbox", "name": "sandbox"}, {"path": "data/ml", "name": "ml"}}
	// GitHub owners: the account (capitals, as a real login has them) and an organisation
	devOwners := []map[string]string{{"path": "SampleUser", "name": "SampleUser", "kind": "user"}, {"path": "acme-org", "name": "acme-org", "kind": "org"}}
	devOrphans := []map[string]any{}
	createMode, cloneMode := "ok", "ok"
	mkDevKey := func(seed byte, comment string) (string, string, string) {
		priv := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{seed}, 32))
		pk, err := ssh.NewPublicKey(priv.Public())
		if err != nil {
			t.Fatal(err)
		}
		line := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pk))) + " " + comment
		sum := sha256.Sum256([]byte(line))
		return line, ssh.FingerprintSHA256(pk), hex.EncodeToString(sum[:])
	}
	devPub, devFP, devKeyHash := mkDevKey(7, "orchd@deploy")
	// GitHub / link / attach proposals carry a per-repository key (a different one each time in the real server)
	repoPub, repoFP, repoKeyHash := mkDevKey(11, "orchd-deploy")
	linkMode, attachMode := "ok", "ok"
	provUsed := func(id string) bool {
		for _, p := range projects {
			if p["provider"] == id {
				return true
			}
		}
		return false
	}
	provViews := func(withUse bool) []map[string]any {
		out := []map[string]any{}
		for _, p := range devProviders {
			m := map[string]any{"id": p.ID, "kind": p.Kind, "base_url": p.BaseURL, "ssh_url": p.SSHURL, "token_ref": p.TokenRef}
			// docs/59 U-D5: the registry value, the compared one (provider > config > base_url) and where it comes from
			eff, src := p.BaseURL, "default"
			if c, ok := devConfigWebURLs[p.ID]; ok {
				eff, src = c, "config"
			}
			if p.WebURL != "" {
				eff, src = p.WebURL, "provider"
			}
			if p.Kind == "github" {
				eff, src = "", "default"
			}
			m["web_url"], m["web_url_effective"], m["web_url_source"] = p.WebURL, eff, src
			if withUse {
				m["in_use"] = provUsed(p.ID)
			}
			out = append(out, m)
		}
		return out
	}
	// the registry: projects (+ created ones), providers, orphans
	mux.HandleFunc("/api/v1/projects/registry", func(w http.ResponseWriter, r *http.Request) {
		projMu.Lock()
		w3cMu.Lock()
		defer projMu.Unlock()
		defer w3cMu.Unlock()
		b, _ := stdjson.Marshal(map[string]any{"projects": projects, "providers": provViews(true), "orphans": devOrphans, "auto_merge_global": map[string]any{"enabled": false, "max_per_day": 5}})
		serve(w, b)
	})
	mux.HandleFunc("/api/v1/providers", func(w http.ResponseWriter, r *http.Request) {
		projMu.Lock()
		w3cMu.Lock()
		defer projMu.Unlock()
		defer w3cMu.Unlock()
		b, _ := stdjson.Marshal(map[string]any{"providers": provViews(true)})
		serve(w, b)
	})
	mux.HandleFunc("GET /api/v1/providers/{id}/groups", func(w http.ResponseWriter, r *http.Request) {
		w3cMu.Lock()
		defer w3cMu.Unlock()
		if r.PathValue("id") == "gh" {
			b, _ := stdjson.Marshal(map[string]any{"groups": devOwners, "truncated": false})
			serve(w, b)
			return
		}
		b, _ := stdjson.Marshal(map[string]any{"groups": devGroups, "truncated": false})
		serve(w, b)
	})
	devErr := func(w http.ResponseWriter, status int, code string) {
		w.WriteHeader(status)
		json(w, `{"error":{"code":"`+code+`","message":"dev <img src=x onerror=alert(1)> SERVER-WORDS"}}`)
	}
	type w3cBody struct {
		Action  string         `json:"action"`
		Subject string         `json:"subject"`
		Fields  map[string]any `json:"fields"`
	}
	str := func(m map[string]any, k string) string { s, _ := m[k].(string); return s }
	devPropose := func(w http.ResponseWriter, r *http.Request) {
		var in w3cBody
		_ = stdjson.NewDecoder(r.Body).Decode(&in)
		fields := in.Fields
		var extra map[string]any
		_, ghCreate := in.Fields["visibility"]
		perRepo := ghCreate || in.Action == "link_project" || in.Action == "attach_remote"
		if in.Action == "create_project" || perRepo {
			fields = map[string]any{}
			for k, v := range in.Fields {
				fields[k] = v
			}
			fields["deploy_key_sha256"] = devKeyHash
			extra = map[string]any{"deploy_key": map[string]string{"public_key": devPub, "fingerprint": devFP}}
			if perRepo {
				fields["deploy_key_sha256"] = repoKeyHash
				extra = map[string]any{"deploy_key": map[string]string{"public_key": repoPub, "fingerprint": repoFP}}
			}
		}
		change, err := registrymsg.ChangeHash(in.Action, in.Subject, fields)
		if in.Action == registrymsg.ActionSetProvider {
			change, err = devSetProviderChange(in.Subject, fields)
		}
		if err != nil {
			devErr(w, 400, "bad_request")
			return
		}
		issued := time.Now().UTC().Truncate(time.Second)
		msg := signing.RegistryMessage{Action: in.Action, Subject: in.Subject, Change: change, Request: registrymsg.NewRequestID(), Issued: issued}
		stamp := "서명하면 이 변경이 바로 적용됩니다. 이 서명은 5분 안에 한 번만 쓸 수 있습니다"
		var pv []string
		pubLine := "쓰기: 이 서버가 브랜치를 올릴 수 있는 배포 키로 등록합니다"
		if str(fields, "publish") == "read" {
			pubLine = "읽기: 배포 키는 읽기 전용으로 등록합니다(이 서버는 브랜치를 올리지 못합니다)"
		}
		aiLine := "이 프로젝트의 파일 내용은 AI 서비스로 전송되지 않습니다(전송 허용 꺼짐)"
		if v, _ := fields["ai_context"].(bool); v {
			aiLine = "[중요] 이 프로젝트의 파일 내용이 외부 AI 서비스(OpenAI)로 전송될 수 있게 허용합니다. AI 계획 기능을 쓰면 요구사항과 저장소의 일부 파일 내용이 서비스 밖으로 나갑니다"
		}
		keyWarn := "[중요] 이미 있는 저장소의 설정에 이 서버의 배포 키가 등록됩니다. 이 도구는 저장소를 만들거나 지우거나 다른 설정을 바꾸지 않습니다. 연결한 저장소는 이 도구로 지울 수 없고, 등록한 키는 삭제 화면의 \"배포 키만 떼기\"로 뗄 수 있습니다"
		keyLine := "저장소 전용 배포 키 지문(SHA-256): " + repoFP + " (이 저장소 하나를 위해 지금 새로 만든 키입니다)"
		switch {
		case in.Action == "set_provider" && str(fields, "kind") == "github":
			pv = []string{"제공자 '" + in.Subject + "'를 저장합니다(종류: github). 같은 id가 있으면 이 값으로 바뀝니다", "GitHub API 주소: " + str(fields, "base_url"), "ssh 주소: " + str(fields, "ssh_url"),
				"사용할 토큰 이름: " + str(fields, "token_ref") + " (토큰 값은 이 화면에 나오지 않습니다)", "[중요] 이 토큰의 권한으로 위 주소의 GitHub에 저장소를 만들고 저장소별 배포 키를 등록합니다",
				"이 제공자를 쓰는 프로젝트가 있으면 주소는 바꿀 수 없습니다", stamp}
		case in.Action == "link_project":
			pv = []string{"제공자 '" + str(fields, "provider") + "'에 이미 있는 저장소 '" + str(fields, "remote_path") + "'를 새 프로젝트 '" + in.Subject + "'로 가져옵니다", aiLine, "게시 권한 — " + pubLine,
				"배포 키 지문(SHA-256): " + devFP + " (이 서버의 공용 배포 키 공개 키 파일 기준)", keyWarn, "등록 후 정책 종류(kind)는 registered 입니다", "가져온 뒤 이 서버에 자동으로 한 번 복제합니다", stamp}
			if str(fields, "provider") == "gh" {
				pv[3] = keyLine
			}
		case in.Action == "attach_remote":
			pv = []string{"등록된 프로젝트 '" + in.Subject + "'에 제공자 '" + str(fields, "provider") + "'의 저장소 '" + str(fields, "remote_path") + "'를 연결합니다",
				"연결한 뒤 이 프로젝트의 게시(push)와 복제는 이 원격을 씁니다. 프로젝트의 파일과 AI 전송 설정은 바뀌지 않습니다", "게시 권한 — " + pubLine}
			if str(fields, "publish") != "read" {
				pv = append(pv, "[중요] 게시 권한이 쓰기입니다: 이 프로젝트의 로컬 저장소 기록(커밋 이력)이 이 원격으로 올라갈 수 있습니다. 원격이 공개 저장소라면 누구나 그 기록을 읽을 수 있습니다")
			}
			pv = append(pv, keyLine, keyWarn, stamp)
		case in.Action == "create_project" && ghCreate:
			visLine := "비공개 저장소로 만듭니다: 초대받은 사람만 볼 수 있습니다"
			if str(fields, "visibility") == "public" {
				visLine = "[중요] 공개 저장소로 만듭니다: 인터넷의 누구나 이 저장소의 코드를 읽을 수 있습니다"
			}
			desc := str(fields, "description")
			if desc == "" {
				desc = "(없음)"
			}
			pv = []string{"GitHub 제공자 '" + str(fields, "provider") + "'의 소유자 '" + str(fields, "group_path") + "'에 새 저장소 '" + in.Subject + "'를 만듭니다", visLine,
				"템플릿: " + str(fields, "template") + " (코드에 고정된 파일들이 첫 커밋으로 들어갑니다)", "설명: " + desc, aiLine, "게시 권한 — " + pubLine, keyLine, "등록 후 정책 종류(kind)는 registered 입니다",
				"브랜치 보호는 공개 저장소이거나 유료 요금제일 때만 켜집니다(안 되면 일부만 만들어진 것으로 알려 줍니다). 만든 뒤 이 도구로 이 저장소를 지울 수 있지만(삭제 화면에서 서명, 되돌릴 수 없습니다) 연결한 저장소와 달리 만든 저장소만 대상입니다",
				"만든 뒤 이 서버에 자동으로 한 번 복제합니다", stamp}
		case in.Action == "set_provider":
			web := str(fields, "web_url")
			if web == "" {
				web = "(없음: GitLab 주소와 같다고 봅니다)"
			}
			pv = []string{"제공자 '" + in.Subject + "'를 저장합니다(종류: gitlab). 같은 id가 있으면 이 값으로 바뀝니다", "GitLab 주소: " + str(fields, "base_url"), "ssh 주소: " + str(fields, "ssh_url"),
				"웹 주소: " + web, "사용할 토큰 이름: " + str(fields, "token_ref") + " (토큰 값은 이 화면에 나오지 않습니다)", "[중요] 이 토큰의 권한으로 위 주소의 GitLab에 그룹과 프로젝트를 만듭니다",
				"이 제공자를 쓰는 프로젝트가 있으면 주소는 바꿀 수 없습니다", stamp}
		case in.Action == "delete_provider":
			pv = []string{"제공자 '" + in.Subject + "'를 삭제합니다", "이 제공자를 쓰는 프로젝트가 있으면 삭제되지 않습니다", "GitLab의 그룹과 프로젝트는 지워지지 않습니다", stamp}
		case in.Action == "create_group":
			parent := str(fields, "parent_path")
			if parent == "" {
				parent = "(최상위)"
			}
			pv = []string{"제공자 '" + in.Subject + "'의 GitLab에 새 그룹을 만듭니다", "그룹 이름: " + str(fields, "name"), "그룹 경로: " + str(fields, "path"), "상위 그룹: " + parent,
				"비공개 그룹으로 만들어집니다. 이 도구는 그룹을 삭제하지 않습니다", stamp}
		default:
			ai := "이 프로젝트의 파일 내용은 AI 서비스로 전송되지 않습니다(전송 허용 꺼짐)"
			if v, _ := fields["ai_context"].(bool); v {
				ai = "[중요] 이 프로젝트의 파일 내용이 외부 AI 서비스(OpenAI)로 전송될 수 있게 허용합니다. AI 계획 기능을 쓰면 요구사항과 저장소의 일부 파일 내용이 서비스 밖으로 나갑니다"
			}
			pub := "쓰기: 이 서버가 브랜치를 올릴 수 있는 배포 키로 등록합니다"
			if str(fields, "publish") == "read" {
				pub = "읽기: 배포 키는 읽기 전용으로 등록합니다(이 서버는 브랜치를 올리지 못합니다)"
			}
			desc := str(fields, "description")
			if desc == "" {
				desc = "(없음)"
			}
			pv = []string{"GitLab 제공자 '" + str(fields, "provider") + "'의 그룹 '" + str(fields, "group_path") + "'에 새 프로젝트 '" + in.Subject + "'를 만듭니다",
				"템플릿: " + str(fields, "template") + " (코드에 고정된 파일들이 첫 커밋으로 들어갑니다)", "설명: " + desc, ai, "게시 권한 — " + pub,
				"배포 키 지문(SHA-256): " + devFP + " (이 서버의 배포 키 공개 키 파일 기준)", "등록 후 정책 종류(kind)는 registered 입니다",
				"GitLab 프로젝트는 비공개로 만들어지고, 만든 뒤 삭제 화면에서 서명하면 이 도구가 지울 수 있습니다(되돌릴 수 없습니다)", "만든 뒤 이 서버에 자동으로 한 번 복제합니다", stamp}
		}
		out := map[string]any{"action": in.Action, "subject": in.Subject, "fields": fields, "message": msg.Text(), "change": change,
			"request": msg.Request, "issued": issued.Format("2006-01-02T15:04:05Z"), "preview": pv}
		for k, v := range extra {
			out[k] = v
		}
		b, _ := stdjson.Marshal(out)
		serve(w, b)
	}
	mux.HandleFunc("POST /api/v1/providers/propose", devPropose)
	mux.HandleFunc("POST /api/v1/projects/create/propose", devPropose)
	mux.HandleFunc("POST /api/v1/projects/link/propose", devPropose)
	mux.HandleFunc("POST /api/v1/projects/attach/propose", func(w http.ResponseWriter, r *http.Request) {
		w3cMu.Lock()
		mode := attachMode
		w3cMu.Unlock()
		// the real propose refuses these before anything is signed (attach=static: a --git-remote-for project)
		switch mode {
		case "propose-static":
			devErr(w, 409, "static_remote_wins")
		case "propose-already":
			devErr(w, 409, "already_linked")
		default:
			devPropose(w, r)
		}
	})
	mux.HandleFunc("POST /api/v1/providers/apply", func(w http.ResponseWriter, r *http.Request) {
		var in w3cBody
		_ = stdjson.NewDecoder(r.Body).Decode(&in)
		projMu.Lock()
		w3cMu.Lock()
		defer projMu.Unlock()
		defer w3cMu.Unlock()
		switch in.Action {
		case "set_provider":
			p := devProvider{in.Subject, str(in.Fields, "kind"), str(in.Fields, "base_url"), str(in.Fields, "ssh_url"), str(in.Fields, "token_ref"), str(in.Fields, "web_url")}
			view := map[string]any{"id": p.ID, "kind": p.Kind, "base_url": p.BaseURL, "ssh_url": p.SSHURL, "token_ref": p.TokenRef, "web_url": p.WebURL}
			for i := range devProviders {
				if devProviders[i].ID == p.ID {
					devProviders[i] = p
					b, _ := stdjson.Marshal(map[string]any{"provider": view})
					serve(w, b)
					return
				}
			}
			devProviders = append(devProviders, p)
			b, _ := stdjson.Marshal(map[string]any{"provider": view})
			serve(w, b)
		case "delete_provider":
			if provUsed(in.Subject) {
				devErr(w, 409, "provider_in_use")
				return
			}
			for i := range devProviders {
				if devProviders[i].ID == in.Subject {
					devProviders = append(devProviders[:i], devProviders[i+1:]...)
					break
				}
			}
			json(w, `{"id":"`+in.Subject+`","deleted":true}`)
		default: // create_group
			path := str(in.Fields, "path")
			if p := str(in.Fields, "parent_path"); p != "" {
				path = p + "/" + path
			}
			devGroups = append(devGroups, map[string]string{"path": path, "name": str(in.Fields, "name")})
			b, _ := stdjson.Marshal(map[string]any{"provider": in.Subject, "group": map[string]string{"path": path, "name": str(in.Fields, "name")}})
			serve(w, b)
		}
	})
	mux.HandleFunc("POST /api/v1/projects/create/apply", func(w http.ResponseWriter, r *http.Request) {
		var in w3cBody
		_ = stdjson.NewDecoder(r.Body).Decode(&in)
		time.Sleep(700 * time.Millisecond) // long enough to see the waiting screen
		projMu.Lock()
		w3cMu.Lock()
		defer projMu.Unlock()
		defer w3cMu.Unlock()
		group := str(in.Fields, "group_path")
		switch createMode {
		case "taken":
			devErr(w, 409, "project_name_taken")
			return
		case "unknown":
			devErr(w, 504, "outcome_unknown")
			return
		case "partial":
			_, gh := in.Fields["visibility"]
			var pid any = 4242
			step := "deploy_key"
			if gh {
				pid, step = nil, "protect"
			}
			devOrphans = append(devOrphans, map[string]any{"provider": str(in.Fields, "provider"), "project": group + "/" + in.Subject, "project_id": pid, "step": step, "origin": "created", "at": time.Now().UTC().Format("2006-01-02T15:04:05Z")})
			w.WriteHeader(502)
			b, _ := stdjson.Marshal(map[string]any{"error": map[string]any{"code": "create_partial", "message": "dev <img src=x onerror=alert(1)> SERVER-WORDS", "detail": map[string]any{
				"provider": str(in.Fields, "provider"), "project": group + "/" + in.Subject, "project_id": pid, "step": step, "orphan_recorded": true, "orphan_dropped": false, "origin": "created"}}})
			serve(w, b)
			return
		}
		cloned := createMode != "clone_failed"
		var remoteID any = 100 + len(projects)
		if _, gh := in.Fields["visibility"]; gh {
			remoteID = nil
		}
		p := map[string]any{"id": in.Subject, "path": "/home/orch/repos/" + in.Subject, "kind": "registered", "ai_context": in.Fields["ai_context"], "provider": in.Fields["provider"],
			"gitlab": map[string]any{"project": group + "/" + in.Subject, "project_id": remoteID}, "auto_merge": map[string]any{"enabled": false}, "cloned": cloned}
		projects = append(projects, p)
		clone := map[string]any{"status": "cloned", "code": "ok"}
		if !cloned {
			clone = map[string]any{"status": "failed", "code": "host_not_pinned"}
		}
		b, _ := stdjson.Marshal(map[string]any{"project": p, "clone": clone})
		serve(w, b)
	})
	// W3e: link ("기존 저장소 연결") and attach ("원격 연결"). link=ok|clone_failed|partial|unknown|taken,
	// attach=ok|keyfail|static|already|unknown select what the next apply answers; attach=propose-static and
	// propose-already make the propose itself refuse (the real one does, before anything is signed).
	mux.HandleFunc("POST /api/v1/projects/link/apply", func(w http.ResponseWriter, r *http.Request) {
		var in w3cBody
		_ = stdjson.NewDecoder(r.Body).Decode(&in)
		time.Sleep(700 * time.Millisecond)
		projMu.Lock()
		w3cMu.Lock()
		defer projMu.Unlock()
		defer w3cMu.Unlock()
		remote := str(in.Fields, "remote_path")
		switch linkMode {
		case "taken":
			devErr(w, 409, "already_linked")
			return
		case "unknown":
			devErr(w, 504, "outcome_unknown")
			return
		case "partial":
			devOrphans = append(devOrphans, map[string]any{"provider": str(in.Fields, "provider"), "project": remote, "project_id": nil, "step": "deploy_key", "origin": "linked", "at": time.Now().UTC().Format("2006-01-02T15:04:05Z")})
			w.WriteHeader(502)
			b, _ := stdjson.Marshal(map[string]any{"error": map[string]any{"code": "link_partial", "message": "dev <img src=x onerror=alert(1)> SERVER-WORDS", "detail": map[string]any{
				"provider": str(in.Fields, "provider"), "project": remote, "project_id": nil, "step": "deploy_key", "orphan_recorded": true, "orphan_dropped": false, "origin": "linked"}}})
			serve(w, b)
			return
		}
		cloned := linkMode != "clone_failed"
		p := map[string]any{"id": in.Subject, "path": "/home/orch/repos/" + in.Subject, "kind": "registered", "ai_context": in.Fields["ai_context"], "provider": in.Fields["provider"],
			"gitlab": map[string]any{"project": remote, "project_id": nil}, "auto_merge": map[string]any{"enabled": false}, "cloned": cloned}
		projects = append(projects, p)
		clone := map[string]any{"status": "cloned", "code": "ok"}
		if !cloned {
			clone = map[string]any{"status": "failed", "code": "host_not_pinned"}
		}
		b, _ := stdjson.Marshal(map[string]any{"project": p, "clone": clone})
		serve(w, b)
	})
	mux.HandleFunc("POST /api/v1/projects/attach/apply", func(w http.ResponseWriter, r *http.Request) {
		var in w3cBody
		_ = stdjson.NewDecoder(r.Body).Decode(&in)
		time.Sleep(700 * time.Millisecond)
		projMu.Lock()
		w3cMu.Lock()
		defer projMu.Unlock()
		defer w3cMu.Unlock()
		switch attachMode {
		case "static":
			devErr(w, 409, "static_remote_wins")
			return
		case "already":
			devErr(w, 409, "already_linked")
			return
		case "unknown":
			devErr(w, 504, "outcome_unknown")
			return
		}
		for _, p := range projects {
			if p["id"] == in.Subject {
				p["provider"] = in.Fields["provider"]
				p["gitlab"] = map[string]any{"project": str(in.Fields, "remote_path"), "project_id": nil}
				body := map[string]any{"project": p}
				if attachMode == "keyfail" {
					body["key"] = map[string]string{"status": "failed", "code": "key_unavailable"}
				}
				b, _ := stdjson.Marshal(body)
				serve(w, b)
				return
			}
		}
		devErr(w, 404, "project_unknown")
	})
	mux.HandleFunc("POST /api/v1/projects/{id}/clone", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		time.Sleep(500 * time.Millisecond)
		projMu.Lock()
		w3cMu.Lock()
		defer projMu.Unlock()
		defer w3cMu.Unlock()
		switch cloneMode {
		case "fail":
			devErr(w, 502, "clone_failed")
			return
		case "unknown":
			devErr(w, 504, "outcome_unknown")
			return
		}
		for _, p := range projects {
			if p["id"] == id {
				p["cloned"] = true
				b, _ := stdjson.Marshal(map[string]any{"project": p, "clone": map[string]any{"status": "cloned", "code": "ok"}})
				serve(w, b)
				return
			}
		}
		devErr(w, 404, "project_unknown")
	})
	// W3f: the deletion screens. Rows of every origin (a legacy one, created ones with a remote and a
	// repository number, a linked one, one whose remote is already gone, a busy one, one with unknown
	// counts), orphans of the three origins, a removal preview per row and the four propose/apply pairs.
	// Select the apply with /dev-set-w3f?apply=ok|partial_local|partial|unknown|busy_error|broker_unavailable|key_unavailable.
	// W3g: rows with a provider, a remote number and no remote_deleted_at can detach their key (preview and
	// proposal say so; "lab" is a GitLab shared key); key_unavailable refuses a detach at propose. Nothing real
	// is called and no signature is verified: this is a look at the screens.
	var w3fApply = "ok"
	{
		projMu.Lock()
		w3cMu.Lock()
		mk := func(id, origin string, over map[string]any) map[string]any {
			m := map[string]any{"id": id, "path": "/home/orch/repos/" + id, "kind": "registered", "ai_context": false, "provider": nil, "gitlab": nil,
				"auto_merge": map[string]any{"enabled": false}, "cloned": true, "origin": origin}
			for k, v := range over {
				m[k] = v
			}
			return m
		}
		projects = append(projects,
			mk("toy", "legacy", map[string]any{"kind": "legacy"}),
			mk("hello-gh", "created", map[string]any{"provider": "gh", "gitlab": map[string]any{"project": "SampleUser/hello-gh", "project_id": 123456789}}),
			mk("lab", "created", map[string]any{"provider": "gl", "gitlab": map[string]any{"project": "team/lab", "project_id": 21}}),
			mk("existing", "linked", map[string]any{"provider": "gh", "gitlab": map[string]any{"project": "octo/Existing-Repo", "project_id": 4242}}),
			mk("old-app", "created", map[string]any{"provider": "gh", "remote_deleted_at": "2026-11-12T10:04:05Z"}),
			mk("busy-app", "created", nil),
			mk("unknown-counts", "unknown", nil),
		)
		devOrphans = append(devOrphans,
			map[string]any{"provider": "gh", "project": "SampleUser/half-made", "project_id": nil, "step": "protect", "at": "2026-11-12T12:00:00Z", "origin": "created"},
			map[string]any{"provider": "gh", "project": "octo/Existing-Repo-2", "project_id": nil, "step": "deploy_key", "at": "2026-11-12T13:00:00Z", "origin": "linked"},
			map[string]any{"provider": "gl", "project": "team/mystery", "project_id": nil, "step": "project", "at": "2026-11-12T14:00:00Z"},
		)
		w3cMu.Unlock()
		projMu.Unlock()
	}
	mux.HandleFunc("GET /api/v1/projects/{id}/removal-preview", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		time.Sleep(300 * time.Millisecond)
		projMu.Lock()
		defer projMu.Unlock()
		for _, p := range projects {
			if p["id"] != id {
				continue
			}
			origin, _ := p["origin"].(string)
			if origin == "" {
				origin = "unknown"
			}
			_, gone := p["remote_deleted_at"]
			body := map[string]any{"id": id, "origin": origin, "legacy": origin == "legacy", "has_remote": p["gitlab"] != nil, "remote_key_may_remain": p["gitlab"] != nil,
				"remote_deleted_at": nil, "static_remote": id == "toy", "busy": id == "busy-app", "busy_unknown": false, "folder_exists": true, "is_git_repo": true,
				"local_removable": true, "key_dir_exists": p["provider"] != nil, "size_bytes": 5242880, "size_known": true, "unpushed_commits": 0, "unpushed_known": true,
				"changed_files": 0, "changed_known": true}
			if gone {
				body["remote_deleted_at"] = p["remote_deleted_at"]
			}
			body["detach_key_available"], body["deploy_key_title"], body["deploy_key_fingerprint"], body["deploy_key_shared"] = false, nil, nil, false
			if devDetachable(p) {
				body["detach_key_available"], body["deploy_key_title"], body["deploy_key_fingerprint"], body["deploy_key_shared"] = true, "orchd "+id, repoFP, p["provider"] == "gl"
			}
			switch id {
			case "toy":
				body["unpushed_commits"], body["changed_files"] = 2, 5
			case "unknown-counts":
				body["unpushed_known"], body["changed_known"], body["size_known"] = false, false, false
			case "old-app":
				body["unpushed_commits"] = 1
			}
			b, _ := stdjson.Marshal(body)
			serve(w, b)
			return
		}
		devErr(w, 404, "project_unknown")
	})
	devW3fPropose := func(w http.ResponseWriter, r *http.Request) {
		var in w3cBody
		_ = stdjson.NewDecoder(r.Body).Decode(&in)
		detach, _ := in.Fields["detach_key"].(bool)
		// the row's values are copied under projMu (the apply handler changes rows in place)
		var found, detachable, isGL bool
		var remotePath string
		projMu.Lock()
		for _, p := range projects {
			if p["id"] == in.Subject {
				found, detachable, isGL = true, devDetachable(p), p["provider"] == "gl"
				if remote, ok := p["gitlab"].(map[string]any); ok {
					remotePath, _ = remote["project"].(string)
				}
			}
		}
		projMu.Unlock()
		w3cMu.Lock()
		mode := w3fApply
		w3cMu.Unlock()
		if in.Action == "remove_project" && detach && (mode == "key_unavailable" || !found || !detachable) {
			devErr(w, 409, "key_unavailable_for_removal")
			return
		}
		change, err := registrymsg.ChangeHash(in.Action, in.Subject, in.Fields)
		if err != nil {
			devErr(w, 400, "bad_request")
			return
		}
		issued := time.Now().UTC().Truncate(time.Second)
		msg := signing.RegistryMessage{Action: in.Action, Subject: in.Subject, Change: change, Request: registrymsg.NewRequestID(), Issued: issued}
		stamp := "서명하면 이 변경이 바로 적용됩니다. 이 서명은 5분 안에 한 번만 쓸 수 있습니다"
		path := "/home/orch/repos/" + in.Subject
		var pv []string
		switch in.Action {
		case "remove_project":
			pv = []string{"프로젝트 '" + in.Subject + "'를 이 서버에서 지웁니다: 프로젝트 등록, 서버의 복제본 폴더(" + path + "), 이 프로젝트의 배포 키 폴더", "원격 저장소는 지워지지 않고 그대로 남습니다",
				"[중요] 되돌릴 수 없습니다. 원격에 올라가지 않은 커밋과 저장하지 않은 변경은 이 서버의 복제본에만 있으므로 함께 사라집니다", "이 서버의 작업 기록은 남습니다"}
			if detach {
				pv = append(pv[:2], append([]string{"먼저 원격 저장소 '" + remotePath + "'에서 이 서버의 배포 키(지문 " + repoFP + ")를 뗍니다. 키를 떼지 못하거나 결과를 알 수 없으면 프로젝트 등록과 서버의 파일을 지우지 않습니다"}, pv[2:]...)...)
			}
			if ack, _ := in.Fields["legacy_ack"].(bool); ack {
				pv = append(pv, "[중요] 처음부터 있던(legacy) 프로젝트입니다. 지우면 이 저장소로는 더 작업을 낼 수 없습니다(두 번째 확인을 했습니다)")
			}
			if in.Subject == "toy" { // the preview of toy says static_remote
				pv = append(pv, "이 프로젝트에는 서버 설정(--git-remote-for)에 정해진 원격이 있습니다. 그 설정은 바뀌지 않으니 관리자가 따로 정리해야 합니다")
			}
		case "delete_remote_repo":
			pv = []string{"[중요] 원격 저장소 '" + str(in.Fields, "remote_path") + "'를 제공자에서 삭제합니다. 되돌릴 수 없습니다(제공자 설정에 따라 복구 가능 기간이 있을 수 있으나 이 도구는 복구하지 않습니다)",
				"이 도구가 만든 저장소만 지울 수 있으며, 저장소 이름 '" + str(in.Fields, "confirm_name") + "'을 직접 입력해 확인했습니다",
				"삭제가 확실히 끝난 뒤에만 다음 단계를 합니다. 결과를 알 수 없으면 아무것도 더 하지 않고 자동으로 다시 시도하지 않습니다"}
			if also, _ := in.Fields["also_local"].(bool); also {
				pv = append(pv, "원격 삭제가 끝나면 이 서버의 복제본 폴더("+path+")와 이 프로젝트의 배포 키 폴더도 지웁니다",
					"[중요] 원격이 지워지면 이 서버의 복제본이 유일한 사본일 수 있습니다. 원격에 올라가지 않은 커밋과 변경은 복제본과 함께 사라집니다",
					"원격 삭제가 끝나면 프로젝트 등록도 같은 서명으로 지웁니다. 서버의 파일을 지우지 못하면 등록 없는 폴더가 남을 수 있습니다(관리자가 정리)")
			} else {
				pv = append(pv, "이 서버의 복제본과 프로젝트 등록은 그대로 남습니다(등록은 '원격 없음' 상태가 됩니다)")
			}
		case "remove_deploy_key":
			pv = []string{"프로젝트 '" + in.Subject + "'의 저장소 '" + str(in.Fields, "remote_path") + "'에서 이 서버의 배포 키만 뗍니다(지문 " + repoFP + ")",
				"저장소와 다른 키는 지워지지 않습니다. 프로젝트 등록과 서버의 복제본은 그대로입니다", "[중요] 키를 떼면 이 서버는 그 저장소를 복제하거나 게시하지 못합니다"}
		default:
			pv = []string{"제공자 '" + in.Subject + "'의 고아 기록 하나('" + str(in.Fields, "project") + "')를 지웁니다",
				"외부에는 아무것도 보내지 않습니다. 제공자에 남아 있을 수 있는 프로젝트는 지워지지 않으니 제공자 화면에서 직접 정리하세요"}
		}
		pv = append(pv, stamp)
		time.Sleep(400 * time.Millisecond)
		out := map[string]any{"action": in.Action, "subject": in.Subject, "fields": in.Fields, "message": msg.Text(), "change": change,
			"request": msg.Request, "issued": issued.Format("2006-01-02T15:04:05Z"), "preview": pv}
		if in.Action == "remove_deploy_key" {
			out["deploy_key_fingerprint"] = repoFP
		}
		if in.Action == "remove_project" {
			out["detach_key_available"] = found && detachable
			if detach {
				out["deploy_key_title"], out["deploy_key_fingerprint"], out["deploy_key_shared"] = "orchd "+in.Subject, repoFP, isGL
			}
		}
		b, _ := stdjson.Marshal(out)
		serve(w, b)
	}
	devW3fApply := func(w http.ResponseWriter, r *http.Request) {
		var in w3cBody
		_ = stdjson.NewDecoder(r.Body).Decode(&in)
		projMu.Lock()
		w3cMu.Lock()
		defer projMu.Unlock()
		defer w3cMu.Unlock()
		time.Sleep(700 * time.Millisecond)
		detach, _ := in.Fields["detach_key"].(bool)
		removeRow := func() {
			for i, p := range projects {
				if p["id"] == in.Subject {
					projects = append(projects[:i], projects[i+1:]...)
					return
				}
			}
		}
		switch w3fApply {
		case "unknown":
			devErr(w, 504, "outcome_unknown")
			return
		case "partial":
			if in.Action == "delete_remote_repo" || (in.Action == "remove_project" && detach) {
				devErr(w, 504, "delete_partial")
				return
			}
		case "broker_unavailable":
			devErr(w, 503, "broker_unavailable")
			return
		case "busy_error":
			devErr(w, 409, "project_busy")
			return
		case "partial_local":
			if in.Action == "remove_project" || in.Action == "delete_remote_repo" {
				also, _ := in.Fields["also_local"].(bool)
				if in.Action == "remove_project" || also {
					removeRow() // W3g: also_local removed the row before the local removal failed
				}
				keyExtra := ""
				if in.Action == "remove_project" && detach {
					keyExtra = `,"key_state":"removed","key_detached":true`
				}
				w.WriteHeader(502)
				json(w, `{"error":{"code":"delete_partial_local","message":"dev SERVER-WORDS","detail":{"remaining":["clone"],"clone":"kept_in_place","key":"removed","registry_removed":`+
					strconv.FormatBool(in.Action == "remove_project" || also)+`,"remote_deleted":`+strconv.FormatBool(in.Action == "delete_remote_repo")+`,"reason":"remove_failed"`+keyExtra+`}}}`)
				return
			}
		}
		var out map[string]any
		switch in.Action {
		case "remove_project":
			removeRow()
			out = map[string]any{"id": in.Subject, "removed": true, "detach_key": detach, "local": map[string]any{"clone": "removed", "key": "removed"}}
			if detach {
				out["key_state"] = "removed"
			}
		case "delete_remote_repo":
			also, _ := in.Fields["also_local"].(bool)
			for _, p := range projects {
				if p["id"] == in.Subject {
					p["gitlab"] = nil
					p["remote_deleted_at"] = "2026-11-13T01:02:03Z"
				}
			}
			out = map[string]any{"id": in.Subject, "remote_state": "deleted", "remote_deleted_at": "2026-11-13T01:02:03Z", "also_local": also, "registry": "kept"}
			if also { // W3g: the same signature removed the registration
				removeRow()
				out["registry"] = "removed"
				out["local"] = map[string]any{"clone": "removed", "key": "removed"}
			}
		case "remove_deploy_key":
			out = map[string]any{"id": in.Subject, "key_removed": true}
		default:
			for i, o := range devOrphans {
				if o["provider"] == in.Subject && o["project"] == str(in.Fields, "project") {
					devOrphans = append(devOrphans[:i], devOrphans[i+1:]...)
					break
				}
			}
			out = map[string]any{"provider": in.Subject, "project": str(in.Fields, "project"), "cleared": true}
		}
		b, _ := stdjson.Marshal(out)
		serve(w, b)
	}
	for _, p := range []string{"/api/v1/projects/remove", "/api/v1/projects/delete-remote", "/api/v1/projects/remove-key", "/api/v1/orphans/clear"} {
		mux.HandleFunc("POST "+p+"/propose", devW3fPropose)
		mux.HandleFunc("POST "+p+"/apply", devW3fApply)
	}
	// docs/52/53: the GitLab groups a provider's token can see (provider "gl": ~25 of every kind, nested up to
	// four levels, long names, one hostile name; "gl-spare": two). GET .../groups/overview lists them (path
	// order), GET .../groups/describe?path= reads one "live" (ok/missing/changed/unknown, counts, capped). The
	// propose answers what the real one answers: registrymsg's change and signing's message over the fields the
	// server derives (path, id, the typed confirmation: the last segment of a group this tool created, the whole
	// path otherwise) and fixed preview lines, so the browser's own check accepts it. The apply verifies NO
	// signature (a look at the screens): it drops the group and answers "requested". The old created-groups
	// routes stay as aliases of the same handlers. Select with /dev-set-groups?list=ok|fail&apply=ok|<code>.
	// docs/55: a group is deleted WITH its contents. describe lists them (`projects`: project paths,
	// `subgroups`: direct subgroup paths, `inventory_incomplete`) when ok and not capped; the propose signs the
	// live counts as expected_projects/expected_subgroups (echoed in `fields` and on the `group` row) and asks
	// for the whole path when the group is not empty; capped -> group_too_large. /dev-set-groups?drift=1 makes
	// the NEXT propose count one project more than describe said (the page's "content changed" stop).
	// docs/56: the projects registered on this server inside go with the group. describe (state ok) lists them as
	// `registered` ([{id, remote_path}], id order; the ids are RegIDs, else the last segments of the first
	// Registered project paths) and says `registered_foreign` (another provider's row under the path: Foreign,
	// then none are listed). The propose refuses Foreign with group_in_use and signs expected_registered and
	// registered_sha256 (the ids sorted, joined with "\n", SHA-256, docs/56 Y-D1). Switches on /dev-set-groups:
	// propose=busy|ok (the propose refusal of a registered project with work going on), regdrift=1 (the NEXT
	// propose signs another registered list than describe showed: its last id renamed), apply=local_partial (a
	// 200 answer whose first registered project kept its clone and key folders).
	type devGroup struct {
		Path, Name, State         string
		ID, Registered, Proj, Sub int
		Tool, Capped              bool
		Projects                  []string // the project paths describe lists (generated from Proj when nil)
		Incomplete                bool     // describe says inventory_incomplete
		RegIDs                    []string // the registered ids (else from the project paths)
		Foreign                   bool     // the registered rows are another provider's
	}
	devAll := map[string][]devGroup{
		"gl": {
			{Path: "team", Name: "team", ID: 10, Registered: 2, Proj: 3, Sub: 4, State: "ok"},
			{Path: "team/empty-one", Name: "empty-one", ID: 31, Tool: true, State: "ok"},
			{Path: "team/with-projects", Name: "with-projects", ID: 32, Tool: true, Proj: 3, State: "ok"},
			{Path: "team/with-subgroups", Name: "with-subgroups", ID: 33, Tool: true, Sub: 2, State: "ok"},
			{Path: "team/with-subgroups/alpha", Name: "알파 팀 실험", ID: 41, State: "ok"},
			{Path: "team/with-subgroups/beta", Name: "beta", ID: 42, Proj: 1, Sub: 1, State: "ok"},
			{Path: "team/with-subgroups/beta/deep-leaf", Name: "deep-leaf", ID: 43, Tool: true, State: "ok"},
			{Path: "old-tools", Name: "old-tools", ID: 34, Tool: true, State: "missing"},
			{Path: "team/very-full-group-with-a-long-name", Name: "very-full-group-with-a-long-name", ID: 35, Tool: true, Proj: 100, Capped: true, State: "ok"},
			{Path: "team/changed-one", Name: "changed-one", ID: 65, Tool: true, State: "changed"},
			{Path: "platform", Name: "Platform Engineering", ID: 50, Sub: 2, State: "ok"},
			{Path: "platform/infra", Name: "infra", ID: 51, Sub: 1, State: "ok"},
			{Path: "platform/infra/network-automation-and-observability", Name: "Network Automation and Observability Tooling (shared by every infrastructure team)", ID: 52, State: "ok"},
			// docs/56: the one registered row under it is another provider's (삭제 stays off)
			{Path: "platform/web", Name: "web", ID: 53, Registered: 1, Proj: 1, State: "ok", Foreign: true},
			{Path: "legacy-archive", Name: "legacy-archive", ID: 54, State: "ok"},
			{Path: "docs-group", Name: "docs-group", ID: 55, State: "ok"},
			// a project path that is not a path at all (the page leaves it out and says the list is incomplete)
			{Path: "qa", Name: "<img src=x onerror=alert(1)> 이상한 이름 SERVER-WORDS", ID: 56, Proj: 2, State: "ok", Incomplete: true,
				Projects: []string{"qa/smoke-tests", "qa/<img src=x onerror=alert(1)> SERVER-WORDS"}},
			// 25 projects (some in its subgroups) and 2 subgroups: the delete panel shows 20, then 외 5개
			{Path: "archive-2024", Name: "archive-2024", ID: 66, Proj: 25, Sub: 2, Registered: 25, State: "ok"},
			// docs/56: the real case (two projects this tool made and registered) and a registered id the page must drop
			{Path: "del-all-test", Name: "del-all-test", ID: 68, Tool: true, Proj: 2, Registered: 2, State: "ok", Projects: []string{"del-all-test/test-1", "del-all-test/test-2"}},
			{Path: "reg-hostile", Name: "reg-hostile", ID: 67, Tool: true, Proj: 2, Registered: 2, State: "ok", Projects: []string{"reg-hostile/ok-one", "reg-hostile/two"},
				RegIDs: []string{"ok-one", "<img src=x onerror=alert(1)> SERVER-WORDS"}},
			{Path: "sandbox", Name: "sandbox", ID: 57, Tool: true, Sub: 2, State: "ok"},
			{Path: "sandbox/exp-01", Name: "exp-01", ID: 58, Tool: true, State: "ok"},
			{Path: "sandbox/exp-02", Name: "exp-02", ID: 59, Tool: true, State: "ok"},
			{Path: "data", Name: "data", ID: 60, Proj: 5, Sub: 1, State: "ok"},
			{Path: "data/ml", Name: "ml", ID: 61, Sub: 1, State: "ok"},
			{Path: "data/ml/features", Name: "features", ID: 62, State: "ok"},
			{Path: "research-group-with-a-very-long-name-xyz", Name: "research-group-with-a-very-long-name-xyz", ID: 63, State: "ok"},
			{Path: "mobile", Name: "mobile", ID: 64, State: "unknown"},
		},
		"gl-spare": {
			{Path: "docs", Name: "docs", ID: 7, Tool: true, State: "ok"},
			{Path: "docs/archive", Name: "archive", ID: 8, State: "ok"},
		},
	}
	groupsList, groupsApply, groupsDrift := "ok", "ok", false
	groupsPropose, groupsRegDrift := "ok", false
	groupStatus := map[string]int{"group_changed": 409, "group_too_large": 409, "not_created_by_tool": 409, "remote_changed": 409, "provider_unreachable": 502, "group_not_empty": 409, "confirm_mismatch": 400,
		"group_in_use": 409, "change_mismatch": 400, "not_signed": 400, "bad_request": 400, "delete_group_partial": 504, "outcome_unknown": 504, "remove_refused": 502,
		"provider_rate_limited": 429, "delete_rate_limited": 429, "busy": 409, "project_rate_limited": 429, "bad_signature": 403, "stale_signature": 403}
	findGroup := func(provider, path string) (devGroup, bool) {
		for _, g := range devAll[provider] {
			if g.Path == path {
				return g, true
			}
		}
		return devGroup{}, false
	}
	overviewRow := func(g devGroup) map[string]any {
		return map[string]any{"path": g.Path, "name": g.Name, "id": g.ID, "tool_created": g.Tool, "registered_projects": g.Registered}
	}
	mux.HandleFunc("GET /api/v1/providers/{id}/groups/overview", func(w http.ResponseWriter, r *http.Request) {
		w3cMu.Lock()
		defer w3cMu.Unlock()
		id := r.PathValue("id")
		rows, ok := devAll[id]
		switch {
		case id == "gh":
			devErr(w, 400, "not_supported_for_provider")
			return
		case groupsList == "fail":
			devErr(w, 502, "provider_unreachable")
			return
		case !ok:
			devErr(w, 404, "provider_unknown")
			return
		}
		sorted := append([]devGroup(nil), rows...)
		sort.Slice(sorted, func(i, j int) bool { return sorted[i].Path < sorted[j].Path })
		out := []map[string]any{}
		for _, g := range sorted {
			out = append(out, overviewRow(g))
		}
		b, _ := stdjson.Marshal(map[string]any{"provider": id, "groups": out, "truncated": false})
		serve(w, b)
	})
	// contents: the paths describe lists for an ok, not capped group (the real direct subgroups first, then
	// made-up ones up to Sub; projects as given or made up to Proj, a few of them inside the first subgroup)
	contents := func(provider string, g devGroup) ([]string, []string) {
		subs := []string{}
		depth := strings.Count(g.Path, "/") + 1
		for _, c := range devAll[provider] {
			if strings.HasPrefix(c.Path, g.Path+"/") && strings.Count(c.Path, "/")+1 == depth+1 && len(subs) < g.Sub {
				subs = append(subs, c.Path)
			}
		}
		for i := len(subs); i < g.Sub; i++ {
			subs = append(subs, g.Path+"/sub-"+strconv.Itoa(i+1))
		}
		projects := g.Projects
		if projects == nil {
			projects = []string{}
			for i := 0; i < g.Proj; i++ {
				at := g.Path
				if len(subs) > 0 && i%5 == 4 {
					at = subs[0]
				}
				n := strconv.Itoa(101 + i) // project-01, project-02, ...
				projects = append(projects, at+"/project-"+n[1:])
			}
		}
		return projects, subs
	}
	// registeredIn: the registered projects of this provider inside g ({id, remote_path}, id order; none when Foreign)
	registeredIn := func(provider string, g devGroup) []map[string]any {
		out := []map[string]any{}
		if g.Foreign || g.Registered == 0 {
			return out
		}
		projects, _ := contents(provider, g)
		for i := 0; i < g.Registered && i < len(projects); i++ {
			id := projects[i][strings.LastIndex(projects[i], "/")+1:]
			if i < len(g.RegIDs) {
				id = g.RegIDs[i]
			}
			out = append(out, map[string]any{"id": id, "remote_path": projects[i]})
		}
		sort.Slice(out, func(i, j int) bool { return out[i]["id"].(string) < out[j]["id"].(string) })
		return out
	}
	describeIn := func(provider string, g devGroup) map[string]any {
		m := map[string]any{"path": g.Path, "name": g.Name, "id": g.ID, "state": g.State, "tool_created": g.Tool, "registered_projects": g.Registered,
			"project_count": g.Proj, "subgroup_count": g.Sub, "capped": g.Capped}
		if g.State != "ok" {
			m["name"], m["project_count"], m["subgroup_count"], m["capped"] = "", 0, 0, false
		} else {
			m["registered"], m["registered_foreign"] = registeredIn(provider, g), g.Foreign
			if !g.Capped {
				m["projects"], m["subgroups"] = contents(provider, g)
				m["inventory_incomplete"] = g.Incomplete
			}
		}
		return m
	}
	describe := func(g devGroup) map[string]any {
		m := describeIn("", g)
		for _, k := range []string{"projects", "subgroups", "inventory_incomplete", "registered", "registered_foreign"} {
			delete(m, k)
		}
		return m
	}
	mux.HandleFunc("GET /api/v1/providers/{id}/groups/describe", func(w http.ResponseWriter, r *http.Request) {
		id, path := r.PathValue("id"), r.URL.Query().Get("path")
		if !registrymsg.ValidGroupPath(path) {
			devErr(w, 400, "bad_request")
			return
		}
		time.Sleep(600 * time.Millisecond) // a live GitLab read takes a moment
		w3cMu.Lock()
		defer w3cMu.Unlock()
		if groupsList == "fail" {
			devErr(w, 502, "provider_unreachable")
			return
		}
		g, ok := findGroup(id, path)
		if !ok {
			g = devGroup{Path: path, State: "missing"}
		}
		b, _ := stdjson.Marshal(describeIn(id, g))
		serve(w, b)
	})
	type groupDelBody struct {
		Path        string `json:"path"`
		ConfirmName string `json:"confirm_name"`
	}
	groupPropose := func(w http.ResponseWriter, r *http.Request) {
		var in groupDelBody
		_ = stdjson.NewDecoder(r.Body).Decode(&in)
		id := r.PathValue("id")
		w3cMu.Lock()
		g, ok := findGroup(id, in.Path)
		w3cMu.Unlock()
		switch {
		case !ok || g.State == "missing":
			devErr(w, 404, "not_found")
			return
		case g.State != "ok":
			devErr(w, 409, "remote_changed")
			return
		case g.Foreign:
			devErr(w, 409, "group_in_use")
			return
		case g.Capped || g.Proj > 99 || g.Sub > 99:
			devErr(w, 409, "group_too_large")
			return
		}
		w3cMu.Lock()
		refuse := groupsPropose
		w3cMu.Unlock()
		if refuse != "ok" {
			st, ok := groupStatus[refuse]
			if !ok {
				st = 500
			}
			devErr(w, st, refuse)
			return
		}
		// the registered projects the server signs (another list than describe showed after regdrift=1, once)
		regIDs := []string{}
		for _, x := range registeredIn(id, g) {
			regIDs = append(regIDs, x["id"].(string))
		}
		w3cMu.Lock()
		if groupsRegDrift && len(regIDs) > 0 {
			regIDs[len(regIDs)-1] += "-x"
			groupsRegDrift = false
		}
		w3cMu.Unlock()
		// the live counts (one project more after /dev-set-groups?drift=1, once)
		proj, sub := g.Proj, g.Sub
		w3cMu.Lock()
		if groupsDrift {
			proj++
			groupsDrift = false
		}
		w3cMu.Unlock()
		last := in.Path[strings.LastIndex(in.Path, "/")+1:]
		want := in.Path
		if g.Tool && proj+sub == 0 {
			want = last
		}
		if in.ConfirmName != want {
			devErr(w, 400, "confirm_mismatch")
			return
		}
		gid := strconv.Itoa(g.ID)
		fields := map[string]any{"group_path": in.Path, "group_id": gid, "confirm_name": in.ConfirmName,
			"expected_projects": strconv.Itoa(proj), "expected_subgroups": strconv.Itoa(sub),
			"expected_registered": strconv.Itoa(len(regIDs)), "registered_sha256": devRegisteredHash(regIDs)}
		change, err := devGroupDelChange(id, fields)
		if err != nil {
			devErr(w, 400, "bad_request")
			return
		}
		issued := time.Now().UTC().Truncate(time.Second)
		msg := signing.RegistryMessage{Action: registrymsg.ActionDeleteGroup, Subject: id, Change: change, Request: registrymsg.NewRequestID(), Issued: issued}
		counts := "지금 프로젝트 " + strconv.Itoa(proj) + "개·하위 그룹 " + strconv.Itoa(sub) + "개"
		who := "이 도구가 만든 그룹이고, " + counts + "로 비어 있습니다. 그룹 이름 '" + last + "'을 직접 입력해 확인했습니다"
		switch {
		case proj+sub > 0:
			who = "[중요] 그룹 안의 " + counts + "도 함께 삭제됩니다. 전체 경로 '" + in.Path + "'를 직접 입력해 확인했습니다"
		case !g.Tool:
			who = "[중요] 이 도구가 만들지 않은 그룹입니다. " + counts + "로 비어 있습니다. 전체 경로 '" + in.Path + "'를 직접 입력해 확인했습니다"
		}
		pv := []string{
			"[중요] 제공자 '" + id + "'의 GitLab 그룹 '" + in.Path + "'(id " + gid + ")를 삭제합니다. 되돌릴 수 없습니다(GitLab 설정에 따라 복구 가능 기간이 있을 수 있으나 이 도구는 복구하지 않습니다)",
			who,
		}
		if len(regIDs) > 0 {
			pv = append(pv, "[중요] 이 서버에 등록된 프로젝트 "+strconv.Itoa(len(regIDs))+"개의 등록 정보와 서버의 클론·키 폴더도 함께 지웁니다. 작업 기록은 남습니다")
		}
		pv = append(pv, "결과를 알 수 없으면 아무것도 더 하지 않고 자동으로 다시 시도하지 않습니다",
			"서명하면 이 변경이 바로 적용됩니다. 이 서명은 5분 안에 한 번만 쓸 수 있습니다")
		row := describe(g)
		row["project_count"], row["subgroup_count"] = proj, sub
		b, _ := stdjson.Marshal(map[string]any{"action": registrymsg.ActionDeleteGroup, "subject": id, "fields": fields, "message": msg.Text(), "change": change,
			"request": msg.Request, "issued": issued.Format("2006-01-02T15:04:05Z"), "preview": pv, "tool_created": g.Tool, "group": row})
		serve(w, b)
	}
	groupApply := func(w http.ResponseWriter, r *http.Request) {
		var in groupDelBody
		_ = stdjson.NewDecoder(r.Body).Decode(&in)
		id := r.PathValue("id")
		w3cMu.Lock()
		defer w3cMu.Unlock()
		if groupsApply != "ok" && groupsApply != "local_partial" {
			st, ok := groupStatus[groupsApply]
			if !ok {
				st = 500
			}
			devErr(w, st, groupsApply)
			return
		}
		rows := devAll[id]
		for _, g := range rows {
			if g.Path == in.Path {
				// the group goes with everything under it
				kept := []devGroup{}
				for _, c := range rows {
					if c.Path != in.Path && !strings.HasPrefix(c.Path, in.Path+"/") {
						kept = append(kept, c)
					}
				}
				devAll[id] = kept
				// docs/56 Y-D4: the registered projects removed with it and how their local files ended
				removed := []string{}
				local := map[string]any{}
				for i, x := range registeredIn(id, g) {
					rid := x["id"].(string)
					removed = append(removed, rid)
					st := map[string]any{"clone": "removed", "key": "removed"}
					if groupsApply == "local_partial" && i == 0 {
						st = map[string]any{"clone": "kept_in_place", "key": "moved_aside"}
					}
					local[rid] = st
				}
				out := map[string]any{"provider": id, "group": in.Path, "state": "requested", "deleted_projects": g.Proj, "deleted_subgroups": g.Sub,
					"removed_registered": removed, "local": local}
				if groupsApply == "local_partial" {
					out["local_partial"] = true
					if len(removed) > 0 {
						out["remaining"] = map[string]any{removed[0]: []string{"clone", "key"}}
					}
				}
				b, _ := stdjson.Marshal(out)
				serve(w, b)
				return
			}
		}
		devErr(w, 404, "not_found")
	}
	for _, base := range []string{"/groups/delete/", "/created-groups/delete/"} {
		mux.HandleFunc("POST /api/v1/providers/{id}"+base+"propose", groupPropose)
		mux.HandleFunc("POST /api/v1/providers/{id}"+base+"apply", groupApply)
	}
	// the old list of the groups this tool created (an alias the Go side keeps; the page no longer reads it)
	mux.HandleFunc("GET /api/v1/providers/{id}/created-groups", func(w http.ResponseWriter, r *http.Request) {
		w3cMu.Lock()
		defer w3cMu.Unlock()
		id := r.PathValue("id")
		rows, ok := devAll[id]
		if !ok {
			devErr(w, 400, "not_supported_for_provider")
			return
		}
		out := []map[string]any{}
		for _, g := range rows {
			if g.Tool {
				d := describe(g)
				d["created_at"] = "2026-11-18T01:02:03Z"
				delete(d, "tool_created")
				delete(d, "registered_projects")
				out = append(out, d)
			}
		}
		b, _ := stdjson.Marshal(map[string]any{"provider": id, "groups": out})
		serve(w, b)
	})
	// docs/54 R-D2/R-D4: every repository a provider's token can see, for the 프로젝트 추가 →
	// 제공자 저장소 picker. "gl" (GitLab) and "gh" (GitHub) have ~120 each (nested paths, long names, one
	// hostile name, some already registered, GitHub private/archived flags), "gl-spare" none. GitLab answers
	// like its server-side paging (path order, 50 a page, has_more when a page is full, search on path or
	// name); GitHub like the broker's 5-pages-then-filter (has_more when the filtered rows go past page*50).
	// One raw entry of each has a path outside the rules: it is skipped and the answer says truncated.
	// added/project come from the in-memory registry (GitLab exact, GitHub any case), so a link made
	// here shows up as added on the next read. Select with /dev-set-repos?list=ok|fail|slow.
	type devRepo struct {
		Path, Name        string
		ID                int
		Private, Archived *bool
	}
	yes, no := true, false
	devRepoSrc := map[string][]devRepo{}
	{
		gl := []devRepo{
			{Path: "team/billing", Name: "billing"},
			{Path: "team/docs", Name: "docs"},
			{Path: "qa/odd-name", Name: "<img src=x onerror=alert(1)> 이상한 저장소 SERVER-WORDS"},
			{Path: "platform/infra/network-automation-and-observability/edge-config-sync", Name: "Edge Config Sync for every network automation and observability team (shared tooling)"},
			{Path: "research-group-with-a-very-long-name-xyz/" + strings.Repeat("deep-learning-", 5) + "model", Name: strings.Repeat("deep-learning-", 5) + "model"},
			{Path: "Team/Bad Path", Name: "outside the rules"},
		}
		groups := []string{"team", "team/sub", "platform", "platform/infra", "platform/web", "data/ml", "sandbox", "mobile"}
		for i := 0; len(gl) < 122; i++ {
			g := groups[i%len(groups)]
			gl = append(gl, devRepo{Path: g + "/app-" + strconv.Itoa(100+i), Name: "App " + strconv.Itoa(100+i)})
		}
		for i := range gl {
			gl[i].ID = 1000 + i
		}
		gh := []devRepo{
			{Path: "SampleUser/Hello-World", Name: "Hello-World", Private: &no, Archived: &no},
			{Path: "SampleUser/dotfiles", Name: "dotfiles", Private: &yes, Archived: &no},
			{Path: "acme-org/legacy-site", Name: "legacy-site", Private: &no, Archived: &yes},
			{Path: "acme-org/old-private-tool", Name: "old-private-tool", Private: &yes, Archived: &yes},
			{Path: "acme-org/My_Repo.js", Name: "My_Repo.js", Private: &no, Archived: &no},
			{Path: "acme-org/<img src=x onerror=alert(1)>", Name: "<img src=x onerror=alert(1)>"},
			{Path: "acme-org/" + strings.Repeat("a-very-long-repository-name-", 3) + "end", Name: strings.Repeat("a-very-long-repository-name-", 3) + "end", Private: &yes, Archived: &no},
			{Path: "acme-org/repo.git", Name: "repo.git"},
		}
		owners := []string{"SampleUser", "acme-org"}
		for i := 0; len(gh) < 124; i++ {
			p, a := i%3 == 0, i%17 == 5
			gh = append(gh, devRepo{Path: owners[i%2] + "/service-" + strconv.Itoa(200+i), Name: "service-" + strconv.Itoa(200+i), Private: &p, Archived: &a})
		}
		for i := range gh {
			gh[i].ID = 5000 + i
		}
		sort.Slice(gl, func(i, j int) bool { return gl[i].Path < gl[j].Path })
		sort.Slice(gh, func(i, j int) bool { return strings.ToLower(gh[i].Path) < strings.ToLower(gh[j].Path) })
		devRepoSrc["gl"], devRepoSrc["gh"], devRepoSrc["gl-spare"] = gl, gh, nil
	}
	reposList := "ok"
	repoSearchOK := func(s string) bool {
		if len(s) > 100 {
			return false
		}
		for _, c := range s {
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune(" ._/-", c)) {
				return false
			}
		}
		return true
	}
	mux.HandleFunc("GET /api/v1/providers/{id}/repos", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		q := r.URL.Query()
		for k, v := range q {
			if (k != "search" && k != "page") || len(v) != 1 {
				devErr(w, 400, "bad_request")
				return
			}
		}
		search := q.Get("search")
		page := 1
		if v, ok := q["page"]; ok {
			n, err := strconv.Atoi(v[0])
			if err != nil || n < 1 || n > 50 || strconv.Itoa(n) != v[0] {
				devErr(w, 400, "bad_request")
				return
			}
			page = n
		}
		if !repoSearchOK(search) {
			devErr(w, 400, "bad_request")
			return
		}
		w3cMu.Lock()
		mode := reposList
		w3cMu.Unlock()
		delay := 600 * time.Millisecond
		if mode == "slow" {
			delay = 4 * time.Second
		}
		time.Sleep(delay)
		if mode == "fail" {
			devErr(w, 502, "provider_unreachable")
			return
		}
		var kind string
		w3cMu.Lock()
		for _, p := range devProviders {
			if p.ID == id {
				kind = p.Kind
			}
		}
		src := devRepoSrc[id]
		w3cMu.Unlock()
		if kind == "" {
			devErr(w, 404, "provider_unknown")
			return
		}
		gh := kind == "github"
		ls := strings.ToLower(search)
		match := func(d devRepo) bool {
			if search == "" {
				return true
			}
			if gh {
				return strings.Contains(strings.ToLower(d.Path), ls)
			}
			return strings.Contains(strings.ToLower(d.Path), ls) || strings.Contains(strings.ToLower(d.Name), ls)
		}
		// GitLab pages before skipping (the server pages the raw list); GitHub filters everything first
		var raw []devRepo
		truncated := false
		for _, d := range src {
			if gh && !registrymsg.ValidRemotePathForKind(kind, d.Path) {
				truncated = true // the broker skips it before filtering and paging
				continue
			}
			if match(d) {
				raw = append(raw, d)
			}
		}
		hasMore := false
		if gh {
			hasMore = len(raw) > page*50
		}
		lo, hi := (page-1)*50, page*50
		if lo > len(raw) {
			lo = len(raw)
		}
		if hi > len(raw) {
			hi = len(raw)
		}
		if !gh {
			hasMore = hi-lo == 50
		}
		cut := raw[lo:hi]
		projMu.Lock()
		added := map[string]string{}
		for _, p := range projects {
			if g, ok := p["gitlab"].(map[string]any); ok {
				if rp, ok := g["project"].(string); ok {
					pid, _ := p["id"].(string)
					added[rp] = pid
					added["~"+strings.ToLower(rp)] = pid
				}
			}
		}
		projMu.Unlock()
		out := []map[string]any{}
		for _, d := range cut {
			if !registrymsg.ValidRemotePathForKind(kind, d.Path) {
				truncated = true
				continue
			}
			pid, ok := added[d.Path]
			if gh {
				pid, ok = added["~"+strings.ToLower(d.Path)]
			}
			row := map[string]any{"path": d.Path, "name": d.Name, "id": d.ID, "private": nil, "archived": nil, "added": ok, "project": pid}
			if gh {
				row["private"], row["archived"] = *d.Private, *d.Archived
			}
			out = append(out, row)
		}
		b, _ := stdjson.Marshal(map[string]any{"provider": id, "repos": out, "page": page, "has_more": hasMore, "truncated": truncated})
		serve(w, b)
	})
	console := web.Handler()
	srv := &http.Server{Addr: "127.0.0.1:" + port, ReadHeaderTimeout: 5 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Security-Policy", api.ContentSecurityPolicy)
			w.Header().Set("X-Content-Type-Options", "nosniff")
			if r.URL.Path == "/dev-set-projects" {
				projMu.Lock()
				if v := r.URL.Query().Get("propose"); v != "" {
					projPropose = v
				}
				if v := r.URL.Query().Get("apply"); v != "" {
					projApply = v
				}
				projMu.Unlock()
				_, _ = w.Write([]byte("ok"))
				return
			}
			if r.URL.Path == "/dev-set-tokens" {
				tokMu.Lock()
				if v := r.URL.Query().Get("propose"); v != "" {
					tokPropose = v
				}
				if v := r.URL.Query().Get("apply"); v != "" {
					tokApply = v
				}
				tokMu.Unlock()
				_, _ = w.Write([]byte("ok"))
				return
			}
			if r.URL.Path == "/dev-set-groups" {
				w3cMu.Lock()
				if v := r.URL.Query().Get("list"); v != "" {
					groupsList = v
				}
				if v := r.URL.Query().Get("apply"); v != "" {
					groupsApply = v
				}
				if r.URL.Query().Get("drift") == "1" {
					groupsDrift = true
				}
				if v := r.URL.Query().Get("propose"); v != "" {
					groupsPropose = v
				}
				if r.URL.Query().Get("regdrift") == "1" {
					groupsRegDrift = true
				}
				w3cMu.Unlock()
				_, _ = w.Write([]byte("ok"))
				return
			}
			if r.URL.Path == "/dev-set-repos" {
				w3cMu.Lock()
				if v := r.URL.Query().Get("list"); v != "" {
					reposList = v
				}
				w3cMu.Unlock()
				_, _ = w.Write([]byte("ok"))
				return
			}
			if r.URL.Path == "/dev-set-w3f" {
				w3cMu.Lock()
				if v := r.URL.Query().Get("apply"); v != "" {
					w3fApply = v
				}
				w3cMu.Unlock()
				_, _ = w.Write([]byte("ok"))
				return
			}
			if r.URL.Path == "/dev-set-w3c" {
				w3cMu.Lock()
				if v := r.URL.Query().Get("create"); v != "" {
					createMode = v
				}
				if v := r.URL.Query().Get("clone"); v != "" {
					cloneMode = v
				}
				if v := r.URL.Query().Get("link"); v != "" {
					linkMode = v
				}
				if v := r.URL.Query().Get("attach"); v != "" {
					attachMode = v
				}
				w3cMu.Unlock()
				_, _ = w.Write([]byte("ok"))
				return
			}
			if r.URL.Path == "/dev-set-home" {
				v := r.URL.Query().Get("state")
				if _, ok := devHomeStates[v]; !ok && v != "off" {
					http.Error(w, "bad state", 400)
					return
				}
				if v == "off" {
					v = ""
				}
				homeMu.Lock()
				homeState = v
				homeMu.Unlock()
				_, _ = w.Write([]byte("ok " + v))
				return
			}
			homeMu.Lock()
			hs := homeState
			homeMu.Unlock()
			if hs != "" && devHome(hs, w, r) {
				return
			}
			if r.URL.Path == "/dev-set-chat" {
				v := r.URL.Query().Get("state")
				if v != "on" && v != "off" && v != "locked" && v != "swerr" && v != "old" && v != "slow" && v != "errors" {
					http.Error(w, "bad state", 400)
					return
				}
				chatMu.Lock()
				chatState = v
				chatErr = 0
				chatSwErr = 0
				chatChanged = ""
				chatMu.Unlock()
				_, _ = w.Write([]byte("ok " + v))
				return
			}
			if r.URL.Path == "/dev-set-settings" {
				v := r.URL.Query().Get("state")
				if v != "full" && v != "nobroker" && v != "old" && v != "hostile" {
					http.Error(w, "bad state", 400)
					return
				}
				setMu.Lock()
				setState = v
				setMu.Unlock()
				_, _ = w.Write([]byte("ok " + v))
				return
			}
			if r.URL.Path == "/dev-set-ops" {
				n := r.URL.Query().Get("name")
				if !strings.HasPrefix(n, "ops") || !strings.HasSuffix(n, ".json") || strings.ContainsAny(n, "/\\") {
					http.Error(w, "bad name", 400)
					return
				}
				opsMu.Lock()
				opsName = n
				opsMu.Unlock()
				_, _ = w.Write([]byte("ok " + n))
				return
			}
			if strings.HasPrefix(r.URL.Path, "/api/") {
				mux.ServeHTTP(w, r)
				return
			}
			console.ServeHTTP(w, r)
		})}
	go func() { _ = srv.ListenAndServe() }()
	t.Logf("dev console on http://127.0.0.1:%s/ for %ds", port, secs)
	time.Sleep(time.Duration(secs) * time.Second)
	_ = srv.Close()
}

// devDetachable: the dev rows whose deploy key the removal may detach (W3g G-D3): a provider, a remote with a
// number, no remote_deleted_at.
func devDetachable(p map[string]any) bool {
	remote, _ := p["gitlab"].(map[string]any)
	_, gone := p["remote_deleted_at"]
	return p["provider"] != nil && remote != nil && remote["project_id"] != nil && !gone
}

// devRegisteredHash: registered_sha256 of docs/56 Y-D1: the ids sorted (sort.Strings), joined with "\n", the
// SHA-256 of those UTF-8 bytes in lowercase hex (no ids: the hash of the empty input).
func devRegisteredHash(ids []string) string {
	s := append([]string(nil), ids...)
	sort.Strings(s)
	sum := sha256.Sum256([]byte(strings.Join(s, "\n")))
	return hex.EncodeToString(sum[:])
}

// devGroupDelChange: the change hash of a docs/55/56 delete_group (seven string fields). registrymsg.ChangeHash
// is used once it knows all of them (docs/56: the Go branch impl/groupdel-reg-go adds expected_registered and
// registered_sha256); until then the same canonical form is built here: sorted keys, no whitespace, no HTML
// escaping, the SHA-256 in lowercase hex (the values are checked paths, ids, digits and hex).
func devGroupDelChange(subject string, fields map[string]any) (string, error) {
	if h, err := registrymsg.ChangeHash(registrymsg.ActionDeleteGroup, subject, fields); err == nil {
		return h, nil
	}
	str := func(v string) string {
		var b bytes.Buffer
		enc := stdjson.NewEncoder(&b)
		enc.SetEscapeHTML(false)
		_ = enc.Encode(v)
		return strings.TrimSuffix(b.String(), "\n")
	}
	names := make([]string, 0, len(fields))
	for k := range fields {
		names = append(names, k)
	}
	sort.Strings(names)
	parts := make([]string, 0, len(names))
	for _, k := range names {
		v, _ := fields[k].(string)
		parts = append(parts, str(k)+":"+str(v))
	}
	c := `{"action":` + str(registrymsg.ActionDeleteGroup) + `,"fields":{` + strings.Join(parts, ",") + `},"subject":` + str(subject) + `}`
	sum := sha256.Sum256([]byte(c))
	return hex.EncodeToString(sum[:]), nil
}

// devSetProviderChange: the change hash of a docs/59 set_provider (five string fields: kind, base_url, ssh_url,
// token_ref, web_url; web_url may be ""). registrymsg.ChangeHash is used once it knows web_url (the Go branch
// impl/weburl-go adds it); until then the same canonical form is built here like devGroupDelChange (sorted keys,
// no whitespace, no HTML escaping), with the shape checks of the field this mock answers for.
func devSetProviderChange(subject string, fields map[string]any) (string, error) {
	if h, err := registrymsg.ChangeHash(registrymsg.ActionSetProvider, subject, fields); err == nil {
		return h, nil
	}
	if _, ok := fields["web_url"].(string); !ok || len(fields) != 5 {
		return "", errors.New("dev: set_provider needs the five fields")
	}
	four := map[string]any{}
	for k, v := range fields {
		if k != "web_url" {
			four[k] = v
		}
	}
	// the other four as registrymsg checks them (also refuses a non-string)
	if _, err := registrymsg.ChangeHash(registrymsg.ActionSetProvider, subject, four); err != nil {
		return "", err
	}
	if web := fields["web_url"].(string); web != "" && !devWebURLRe.MatchString(web) {
		return "", errors.New("dev: bad web_url")
	}
	str := func(v string) string {
		var b bytes.Buffer
		enc := stdjson.NewEncoder(&b)
		enc.SetEscapeHTML(false)
		_ = enc.Encode(v)
		return strings.TrimSuffix(b.String(), "\n")
	}
	names := make([]string, 0, len(fields))
	for k := range fields {
		names = append(names, k)
	}
	sort.Strings(names)
	parts := make([]string, 0, len(names))
	for _, k := range names {
		v, _ := fields[k].(string)
		parts = append(parts, str(k)+":"+str(v))
	}
	c := `{"action":` + str(registrymsg.ActionSetProvider) + `,"fields":{` + strings.Join(parts, ",") + `},"subject":` + str(subject) + `}`
	sum := sha256.Sum256([]byte(c))
	return hex.EncodeToString(sum[:]), nil
}

// devWebURLRe: the mock's rough web address shape (the real rule is registrymsg.ValidProviderWebURL).
var devWebURLRe = regexp.MustCompile(`^https?://[A-Za-z0-9.-]+(:[0-9]{1,5})?$`)

// devHomeStates: the mocked reads of the home (docs/58 phase 2) for each state of ORCH_WEB_HOME or
// /dev-set-home?state=. Each maps a GET path to its JSON answer ("500" = a server error). The repair
// answers are for the failed tasks of that state only.
var devHomeStates = func() map[string]map[string]string {
	task := func(id int, state, at string) map[string]any {
		return map[string]any{"id": id, "repo": "/srv/repos/billing", "base": "main", "prompt": "작업 " + strconv.Itoa(id), "class": "docs",
			"agent": "claude", "state": state, "attempts": 1, "created_at": "2026-11-19T01:00:00Z", "updated_at": at}
	}
	js := func(v any) string {
		b, err := stdjson.Marshal(v)
		if err != nil {
			panic(err)
		}
		return string(b)
	}
	hostile := "<img src=x onerror=alert(1)> \u202eevil"
	empty := map[string]string{
		"/api/v1/overview":          `{"total":0,"by_state":{},"pending_approvals":0,"stage_avg":{},"todo":[]}`,
		"/api/v1/approvals":         `[]`,
		"/api/v1/tasks":             `[]`,
		"/api/v1/settings/tokens":   `{"tokens":[],"warn_days":14}`,
		"/api/v1/providers":         `{"providers":[]}`,
		"/api/v1/projects/registry": `{"projects":[],"orphans":[],"providers":[],"auto_merge_global":{"enabled":false,"max_per_day":5}}`,
	}
	with := func(base map[string]string, over map[string]string) map[string]string {
		out := map[string]string{}
		for k, v := range base {
			out[k] = v
		}
		for k, v := range over {
			out[k] = v
		}
		return out
	}
	tok := func(ref string, days int) map[string]any {
		return map[string]any{"ref": ref, "kind": "gitlab", "last4": "a1B2", "expires": "2027-06-30", "source": "store", "days_left": days, "usable": true}
	}
	prov := `{"providers":[{"id":"gl","kind":"gitlab","base_url":"https://git.example.com","ssh_url":"ssh://git@git.example.com","token_ref":"gitlab-main","in_use":true}]}`
	folder := map[string]any{"id": "notes", "path": "/home/orch/repos/notes", "kind": "docs", "ai_context": false, "provider": nil, "gitlab": nil, "auto_merge": map[string]any{"enabled": false}, "origin": "legacy", "cloned": true}
	linked := map[string]any{"id": "billing", "path": "/home/orch/repos/billing", "kind": "registered", "ai_context": false, "provider": "gl", "gitlab": map[string]any{"project": "team/billing", "project_id": 77}, "auto_merge": map[string]any{"enabled": false}, "origin": "created", "cloned": true}
	reg := func(orphans []map[string]any, projects ...map[string]any) string {
		return js(map[string]any{"projects": projects, "orphans": orphans, "providers": []any{}, "auto_merge_global": map[string]any{"enabled": false, "max_per_day": 5}})
	}
	orphan := func(project, step string) map[string]any {
		return map[string]any{"provider": "gl", "project": project, "project_id": nil, "step": step, "at": "2026-11-18T09:00:00Z"}
	}
	partial := with(empty, map[string]string{
		"/api/v1/settings/tokens":   js(map[string]any{"tokens": []any{tok("gitlab-main", 200)}, "warn_days": 14}),
		"/api/v1/providers":         prov,
		"/api/v1/projects/registry": reg(nil, folder),
	})
	todos := with(partial, map[string]string{
		"/api/v1/overview": `{"total":8,"by_state":{"done":2,"failed":3,"agent_running":1,"queued":1,"needs_approval":1},"pending_approvals":2,
"stage_avg":{"queued":0.4,"preparing":2,"agent_running":31,"collecting":1.2,"verifying":96,"publishing":3},"todo":[{"kind":"approval","task":77,"approval":21,"text":"` + strings.ReplaceAll(hostile, `"`, ``) + `"}]}`,
		"/api/v1/approvals": js([]any{
			map[string]any{"id": 21, "task_id": 77, "kind": "protected_modified", "status": "pending", "reason": hostile},
			map[string]any{"id": 22, "task_id": 77, "kind": "publish_outside_allowlist", "status": "pending", "reason": "push"},
		}),
		"/api/v1/tasks": js([]any{
			task(78, "agent_running", "2026-11-19T03:10:00Z"), task(77, "needs_approval", "2026-11-19T03:00:00Z"),
			task(76, "queued", "2026-11-19T02:50:00Z"), task(75, "failed", "2026-11-19T02:40:00Z"),
			task(74, "failed", "2026-11-19T02:30:00Z"), task(73, "failed", "2026-11-19T02:20:00Z"),
			task(72, "done", "2026-11-19T02:10:00Z"), task(71, "done", "2026-11-19T02:00:00Z"),
			map[string]any{"id": 70, "repo": hostile, "base": "main", "prompt": hostile, "class": "docs", "agent": "claude", "state": hostile, "attempts": 1, "created_at": "2026-11-19T01:00:00Z", "updated_at": "2026-11-19T01:00:00Z"},
		}),
		"/api/v1/settings/tokens":   js(map[string]any{"tokens": []any{tok("gitlab-main", 200), tok("gitlab-docs", 3), tok("github-old", -2)}, "warn_days": 14}),
		"/api/v1/projects/registry": reg([]map[string]any{orphan("team/half-made", "deploy_key"), orphan("team/half-linked", "register")}, folder, linked),
		"/api/v1/tasks/75/repair":   `{"available":true,"code":""}`,
		"/api/v1/tasks/74/repair":   `{"available":false,"code":"not_failed_base"}`,
		"/api/v1/tasks/73/repair":   `{"available":true,"code":""}`,
	})
	calm := with(partial, map[string]string{
		"/api/v1/overview":          `{"total":3,"by_state":{"done":3},"pending_approvals":0,"stage_avg":{"queued":0.3,"preparing":2,"agent_running":28,"collecting":1.1,"verifying":88,"publishing":3},"todo":[]}`,
		"/api/v1/tasks":             js([]any{task(83, "done", "2026-11-19T03:00:00Z"), task(82, "done", "2026-11-19T02:00:00Z"), task(81, "done", "2026-11-19T01:00:00Z")}),
		"/api/v1/projects/registry": reg(nil, folder, linked),
	})
	failtokens := with(todos, map[string]string{
		"/api/v1/settings/tokens": "500",
		"/api/v1/tasks/74/repair": "500",
	})
	return map[string]map[string]string{"fresh": empty, "partial": partial, "todos": todos, "calm": calm, "failtokens": failtokens}
}()

// devHome answers a GET of the home's reads in the given state; false: not one of them (the usual mux answers).
func devHome(state string, w http.ResponseWriter, r *http.Request) bool {
	set, ok := devHomeStates[state]
	if !ok || r.Method != http.MethodGet {
		return false
	}
	body, ok := set[r.URL.Path]
	if !ok {
		return false
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	if body == "500" {
		w.WriteHeader(http.StatusInternalServerError)
		body = `{"error":{"code":"internal_error","message":"dev <b>x</b> SERVER-WORDS"}}`
	}
	_, _ = w.Write([]byte(body))
	return true
}
