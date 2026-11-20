package chat

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"aigate/internal/redact"
)

// The eight read-only tools. Each takes arguments the broker already validated
// against the fixed schema (and that are validated again here), reads, and
// returns plain text. No tool writes, runs a command, runs project code or
// opens a network connection. Every returned text passes redact.Mask line by
// line before it is counted, sent or stored.

const limitNotice = "상한 도달: 도구 호출 횟수 또는 결과 크기 상한에 도달했습니다. 지금까지 얻은 내용으로 답하세요."

// AllowedTools is the fixed tool list (tests compare it with the broker's).
var AllowedTools = []string{"list_tasks", "get_task", "list_approvals", "list_projects", "project_tree", "read_file", "search_code", "get_server_settings"}

type toolEnv struct {
	d        *Deps
	projects []Project
	loaded   bool
	calls    int
	outBytes int
	limitHit bool
	masked   int
	files    []string // project:path of files actually read
	errs     int
}

type toolOut struct {
	text    string
	summary string
	files   []string
	code    string // non-empty: the call failed with this fixed code
}

func (e *toolEnv) project(ctx context.Context, id string) (Project, bool) {
	if !e.loaded {
		e.loaded = true
		if ps, err := e.d.Projects(ctx); err == nil {
			e.projects = ps
		}
	}
	for _, p := range e.projects {
		if p.ID == id {
			return p, true
		}
	}
	return Project{}, false
}

func oneLine(s string, max int) string {
	s = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == '\t' {
			return ' '
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, s)
	r := []rune(strings.TrimSpace(s))
	if len(r) > max {
		return string(r[:max]) + "…"
	}
	return string(r)
}

func argStr(a map[string]any, k string) string { s, _ := a[k].(string); return s }

func argInt(a map[string]any, k string, def int64) int64 {
	switch v := a[k].(type) {
	case float64:
		return int64(v)
	case int64:
		return v
	case int:
		return int64(v)
	case json.Number:
		n, _ := v.Int64()
		return n
	}
	return def
}

// run executes one tool call and does all the accounting: the call cap, the
// mask, the output budget. The returned text is what the model sees.
func (e *toolEnv) run(ctx context.Context, name string, args map[string]any) (string, ToolRecord, map[string]any) {
	e.calls++
	var o toolOut
	if e.calls > MaxToolCalls {
		e.limitHit = true
		o = toolOut{text: limitNotice, summary: "도구 호출 상한에 도달해 실행하지 않았습니다", code: "limit"}
	} else {
		o = e.exec(ctx, name, args)
	}
	text, n := redact.Mask(o.text)
	e.masked += n
	if o.code != "" && o.code != "limit" {
		e.errs++
	}
	// output budget (JSON-escaped size, what travels in the request)
	esc := func(s string) int { b, _ := json.Marshal(s); return len(b) }
	if left := MaxToolOutputSize - e.outBytes; esc(text) > left {
		e.limitHit = true
		if left < 300 {
			text = limitNotice
		} else {
			cut := []rune(text)
			keep := len(cut)
			build := func(n int) string { return string(cut[:n]) + "\n…(잘림)\n" + limitNotice }
			for keep > 0 && esc(build(keep)) > left {
				keep = keep * 9 / 10
			}
			text = build(keep)
		}
	}
	e.outBytes += esc(text)
	if e.calls >= MaxToolCalls || e.outBytes >= MaxToolOutputSize {
		e.limitHit = true
	}
	e.files = append(e.files, o.files...)
	summary, _ := redact.Mask(o.summary)
	rec := ToolRecord{Name: name, Summary: summary, Files: o.files}
	// what is stored of the call: names, arguments, paths and sizes only
	stored := map[string]any{"name": name, "args": maskArgs(args), "result_bytes": len(text), "masked": n}
	if len(o.files) > 0 {
		stored["files"] = o.files
	}
	if o.code != "" {
		stored["error"] = o.code
	}
	return text, rec, stored
}

func maskArgs(a map[string]any) map[string]any {
	out := make(map[string]any, len(a))
	for k, v := range a {
		if s, ok := v.(string); ok {
			s, _ = redact.Mask(s)
			out[k] = oneLine(s, 200)
			continue
		}
		out[k] = v
	}
	return out
}

func (e *toolEnv) exec(ctx context.Context, name string, a map[string]any) toolOut {
	switch name {
	case "list_tasks":
		return e.listTasks(ctx, a)
	case "get_task":
		return e.getTask(ctx, a)
	case "list_approvals":
		return e.listApprovals(ctx)
	case "list_projects":
		return e.listProjects(ctx)
	case "project_tree":
		return e.projectTree(ctx, a)
	case "read_file":
		return e.readFile(ctx, a)
	case "search_code":
		return e.searchCode(ctx, a)
	case "get_server_settings":
		return e.serverSettings(ctx)
	}
	// unreachable: the broker refuses names outside the list; refuse here too
	return toolOut{text: "오류: 알 수 없는 도구입니다.", summary: "알 수 없는 도구 요청을 거부했습니다", code: "unknown_tool"}
}

func toolErr(code, summary string) toolOut {
	msg := map[string]string{
		"not_found": "오류: 찾을 수 없습니다(없거나 읽을 수 없는 대상입니다).",
		"not_text":  "오류: 텍스트(UTF-8) 파일이 아니어서 읽지 않습니다.",
		"too_large": "오류: 파일이 너무 커서 읽지 않습니다.",
		"internal":  "오류: 읽는 중 문제가 생겼습니다.",
		"bad_args":  "오류: 인자가 올바르지 않습니다.",
	}[code]
	return toolOut{text: msg, summary: summary + " 실패(" + code + ")", code: code}
}

// ---------- state tools ----------

func (e *toolEnv) projectOfRepo(ctx context.Context, repo string) string {
	e.project(ctx, "") // load
	for _, p := range e.projects {
		if p.Dir != "" && p.Dir == repo {
			return p.ID
		}
	}
	return path.Base(filepath.ToSlash(repo))
}

func (e *toolEnv) listTasks(ctx context.Context, a map[string]any) toolOut {
	limit := int(argInt(a, "limit", maxListItems))
	if limit < 1 || limit > maxListItems {
		limit = maxListItems
	}
	state := argStr(a, "state")
	ts, err := e.d.Reader.ListTasks(ctx, 200)
	if err != nil {
		return toolErr("internal", "작업 목록 조회")
	}
	var b strings.Builder
	n := 0
	for _, t := range ts {
		if state != "" && string(t.State) != state {
			continue
		}
		if n == limit {
			break
		}
		n++
		fmt.Fprintf(&b, "#%d %s project=%s class=%s agent=%s updated=%s 요청: %s", t.ID, t.State, e.projectOfRepo(ctx, t.Repo), t.Class, t.Agent,
			t.UpdatedAt.UTC().Format("2006-01-02T15:04:05Z"), oneLine(t.Prompt, 120))
		if t.Verdict != "" {
			fmt.Fprintf(&b, " 결과: %s", oneLine(t.Verdict, 40))
		}
		if t.ErrorText != "" {
			fmt.Fprintf(&b, " 오류: %s", oneLine(t.ErrorText, 120))
		}
		b.WriteByte('\n')
	}
	if n == 0 {
		b.WriteString("(해당하는 작업이 없습니다)\n")
	}
	return toolOut{text: b.String(), summary: fmt.Sprintf("작업 목록 %d건 조회", n)}
}

func (e *toolEnv) getTask(ctx context.Context, a map[string]any) toolOut {
	id := argInt(a, "id", 0)
	t, err := e.d.Reader.GetTask(ctx, id)
	if err != nil {
		return toolErr("not_found", fmt.Sprintf("작업 #%d 조회", id))
	}
	var b strings.Builder
	fmt.Fprintf(&b, "작업 #%d 상태=%s project=%s class=%s agent=%s attempts=%d retries=%d\n", t.ID, t.State, e.projectOfRepo(ctx, t.Repo), t.Class, t.Agent, t.Attempts, t.Retries)
	fmt.Fprintf(&b, "생성=%s 갱신=%s base=%s head=%s\n", t.CreatedAt.UTC().Format("2006-01-02T15:04:05Z"), t.UpdatedAt.UTC().Format("2006-01-02T15:04:05Z"), short(t.Base), short(t.HeadSHA))
	fmt.Fprintf(&b, "요청: %s\n", oneLine(t.Prompt, 400))
	if t.Verdict != "" {
		fmt.Fprintf(&b, "게이트 판정: %s\n", oneLine(t.Verdict, 40))
	}
	if e.d.GateSummary != nil {
		if g := e.d.GateSummary(ctx, t); g != "" {
			fmt.Fprintf(&b, "게이트 보고서 요약: %s\n", oneLine(g, 400))
		}
	}
	if t.ErrorText != "" {
		fmt.Fprintf(&b, "오류: %s\n", oneLine(t.ErrorText, 500))
	}
	if t.MRState != "" {
		fmt.Fprintf(&b, "MR: state=%s branch=%s iid=%d code=%s\n", t.MRState, oneLine(t.Branch, 80), t.MRIID, oneLine(t.MRCode, 40))
	}
	evs, err := e.d.Reader.Events(ctx, id)
	if err == nil {
		if len(evs) > 40 {
			evs = evs[len(evs)-40:]
		}
		b.WriteString("이벤트 타임라인:\n")
		for _, ev := range evs {
			fmt.Fprintf(&b, "- %s %s -> %s %s\n", ev.At.UTC().Format("2006-01-02T15:04:05Z"), ev.From, ev.To, oneLine(ev.Note, 160))
		}
	}
	return toolOut{text: b.String(), summary: fmt.Sprintf("작업 #%d 조회", id)}
}

func short(s string) string {
	if len(s) > 12 {
		return s[:12]
	}
	return s
}

func (e *toolEnv) listApprovals(ctx context.Context) toolOut {
	as, err := e.d.Reader.PendingApprovals(ctx)
	if err != nil {
		return toolErr("internal", "승인 대기 조회")
	}
	var b strings.Builder
	fmt.Fprintf(&b, "승인 대기 %d건\n", len(as))
	for i, ap := range as {
		if i == maxListItems {
			fmt.Fprintf(&b, "…(%d건 더 있음)\n", len(as)-maxListItems)
			break
		}
		fmt.Fprintf(&b, "- 승인 #%d 작업 #%d kind=%s 생성=%s 사유: %s\n", ap.ID, ap.TaskID, ap.Kind, ap.CreatedAt.UTC().Format("2006-01-02T15:04:05Z"), oneLine(ap.Reason, 120))
	}
	return toolOut{text: b.String(), summary: fmt.Sprintf("승인 대기 %d건 조회", len(as))}
}

func (e *toolEnv) listProjects(ctx context.Context) toolOut {
	e.project(ctx, "")
	var b strings.Builder
	for i, p := range e.projects {
		if i == 100 {
			b.WriteString("…(더 있음)\n")
			break
		}
		state := "cloned"
		if p.Dir == "" {
			state = "not_cloned"
		}
		prov := p.Provider
		if prov == "" {
			prov = "-"
		}
		remote := p.Remote
		if remote == "" {
			remote = "-"
		}
		fmt.Fprintf(&b, "- id=%s provider=%s repo=%s 상태=%s\n", p.ID, prov, oneLine(remote, 120), state)
	}
	if len(e.projects) == 0 {
		b.WriteString("(등록된 프로젝트가 없습니다)\n")
	}
	return toolOut{text: b.String(), summary: fmt.Sprintf("프로젝트 %d개 조회", len(e.projects))}
}

func (e *toolEnv) serverSettings(ctx context.Context) toolOut {
	v, err := e.d.Settings(ctx)
	if err != nil {
		return toolErr("internal", "서버 설정 조회")
	}
	b, err := json.Marshal(v)
	if err != nil || len(b) > 32*1024 {
		return toolErr("internal", "서버 설정 조회")
	}
	return toolOut{text: string(b) + "\n", summary: "서버 설정 보기 조회"}
}

// ---------- file tools ----------

// CleanRel validates a project-relative path argument: relative, slash
// separated, clean (no "..", ".", "//", trailing "/"), no NUL or control
// characters, at most 200 bytes. allowEmpty admits "" (the project root).
func CleanRel(p string, allowEmpty bool) bool {
	if p == "" {
		return allowEmpty
	}
	if len(p) > 200 || !utf8.ValidString(p) || strings.ContainsAny(p, "\\\x00") || strings.HasPrefix(p, "/") {
		return false
	}
	for _, r := range p {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == 0x2028 || r == 0x2029 {
			return false
		}
	}
	if path.Clean(p) != p || p == "." || p == ".." || strings.HasPrefix(p, "../") {
		return false
	}
	return true
}

func within(root, p string) (string, bool) {
	rel, err := filepath.Rel(root, p)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", false
	}
	return filepath.ToSlash(rel), true
}

// resolve maps a validated relative path to the real path inside the
// project's clone folder. code is "" or "not_found" (hidden paths, missing
// files, escapes and everything else share it).
func resolve(dir, rel string) (real, relReal string, code string) {
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", "", "not_found"
	}
	if rel != "" && redact.HiddenPath(rel) {
		return "", "", "not_found"
	}
	real, err = filepath.EvalSymlinks(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		return "", "", "not_found"
	}
	relReal, ok := within(root, real)
	if !ok {
		return "", "", "not_found" // a symlink led out of the clone
	}
	if relReal != "." && redact.HiddenPath(relReal) { // a symlink to a hidden file
		return "", "", "not_found"
	}
	return real, relReal, ""
}

func trimIncompleteTail(b []byte) []byte {
	for i := 1; i <= 3 && i <= len(b); i++ {
		if utf8.RuneStart(b[len(b)-i]) {
			if !utf8.FullRune(b[len(b)-i:]) {
				return b[:len(b)-i]
			}
			break
		}
	}
	return b
}

func looksBinary(b []byte, atEOF bool) bool {
	if len(b) == 0 {
		return false
	}
	if strings.IndexByte(string(b), 0) >= 0 {
		return true
	}
	if !atEOF {
		b = trimIncompleteTail(b)
	}
	return !utf8.Valid(b)
}

func openRegular(real string) (*os.File, os.FileInfo, string) {
	fi, err := os.Stat(real)
	if err != nil || !fi.Mode().IsRegular() {
		return nil, nil, "not_found"
	}
	f, err := os.Open(real)
	if err != nil {
		return nil, nil, "not_found"
	}
	got, err := f.Stat()
	if err != nil || !os.SameFile(fi, got) || !got.Mode().IsRegular() { // swapped between the check and the open
		f.Close()
		return nil, nil, "not_found"
	}
	return f, got, ""
}

func (e *toolEnv) readFile(ctx context.Context, a map[string]any) toolOut {
	pid, rel := argStr(a, "project"), argStr(a, "path")
	label := pid + ":" + rel
	p, ok := e.project(ctx, pid)
	if !ok || p.Dir == "" || !CleanRel(rel, false) {
		return toolErr("not_found", label+" 읽기")
	}
	real, relReal, code := resolve(p.Dir, rel)
	if code != "" {
		return toolErr(code, label+" 읽기")
	}
	f, fi, code := openRegular(real)
	if code != "" {
		return toolErr(code, label+" 읽기")
	}
	defer f.Close()
	size := fi.Size()
	if size > maxFileBytes {
		return toolErr("too_large", label+" 읽기")
	}
	// binary sniff of the head, whatever the offset
	head := make([]byte, 8192)
	hn, _ := f.ReadAt(head, 0)
	head = head[:hn]
	if looksBinary(head, int64(hn) >= size) {
		return toolErr("not_text", label+" 읽기")
	}
	off := argInt(a, "offset", 0)
	length := argInt(a, "length", maxReadBytes)
	if length < 1 || length > maxReadBytes {
		length = maxReadBytes
	}
	if off < 0 || off >= size && size > 0 {
		return toolOut{text: fmt.Sprintf("오류: offset %d이(가) 파일 크기 %d를 넘었습니다.", off, size), summary: label + " 읽기 실패(offset)", code: "bad_args"}
	}
	buf := make([]byte, length)
	n, err := f.ReadAt(buf, off)
	if err != nil && err != io.EOF {
		return toolErr("internal", label+" 읽기")
	}
	buf = buf[:n]
	start := off
	// a window may begin or end inside a character: move to character borders
	for len(buf) > 0 && !utf8.RuneStart(buf[0]) && start-off < 3 {
		buf = buf[1:]
		start++
	}
	atEOF := off+int64(n) >= size
	if !atEOF {
		buf = trimIncompleteTail(buf)
	}
	if looksBinary(buf, true) {
		return toolErr("not_text", label+" 읽기")
	}
	end := start + int64(len(buf))
	next := "끝"
	if end < size {
		next = fmt.Sprintf("%d", end)
	}
	text := fmt.Sprintf("파일: %s\n바이트: %d-%d / 전체 %d\n다음 offset: %s\n---\n%s", relReal, start, end, size, next, buf)
	return toolOut{text: text, summary: fmt.Sprintf("%s 읽음 (%d바이트)", label, len(buf)), files: []string{pid + ":" + relReal}}
}

func (e *toolEnv) projectTree(ctx context.Context, a map[string]any) toolOut {
	pid, rel := argStr(a, "project"), argStr(a, "path")
	depth := int(argInt(a, "depth", 2))
	if depth < 1 || depth > 3 {
		depth = 2
	}
	label := pid + ":" + rel
	if rel == "" {
		label = pid + ":/"
	}
	p, ok := e.project(ctx, pid)
	if !ok || p.Dir == "" || !CleanRel(rel, true) || (rel != "" && redact.HiddenDir(rel)) {
		return toolErr("not_found", label+" 구조 조회")
	}
	real, relReal, code := resolve(p.Dir, rel)
	if code != "" {
		return toolErr(code, label+" 구조 조회")
	}
	if fi, err := os.Stat(real); err != nil || !fi.IsDir() || (relReal != "." && redact.HiddenDir(relReal)) {
		return toolErr("not_found", label+" 구조 조회")
	}
	var lines []string
	truncated := false
	var walk func(dir, prefix string, d int)
	walk = func(dir, prefix string, d int) {
		ents, err := os.ReadDir(dir) // sorted by name
		if err != nil {
			return
		}
		for _, en := range ents {
			if ctx.Err() != nil {
				return
			}
			rp := path.Join(prefix, en.Name())
			switch {
			case en.Type()&fs.ModeSymlink != 0:
				continue // never followed, never listed
			case en.IsDir():
				if redact.HiddenDir(rp) {
					continue
				}
				if len(lines) >= maxTreeEntries {
					truncated = true
					return
				}
				lines = append(lines, rp+"/")
				if d < depth {
					walk(filepath.Join(dir, en.Name()), rp, d+1)
				}
			case en.Type().IsRegular():
				if redact.HiddenPath(rp) {
					continue
				}
				if len(lines) >= maxTreeEntries {
					truncated = true
					return
				}
				size := int64(-1)
				if info, err := en.Info(); err == nil {
					size = info.Size()
				}
				lines = append(lines, fmt.Sprintf("%s (%d바이트)", rp, size))
			}
			if truncated {
				return
			}
		}
	}
	prefix := relReal
	if prefix == "." {
		prefix = ""
	}
	walk(real, prefix, 1)
	text := strings.Join(lines, "\n")
	if text == "" {
		text = "(비어 있습니다)"
	}
	if truncated {
		text += fmt.Sprintf("\n…(항목이 %d개를 넘어 잘렸습니다)", maxTreeEntries)
	}
	return toolOut{text: text + "\n", summary: fmt.Sprintf("%s 구조 조회 (%d개 항목)", label, len(lines))}
}

func (e *toolEnv) searchCode(ctx context.Context, a map[string]any) toolOut {
	pid, q := argStr(a, "project"), argStr(a, "query")
	limit := int(argInt(a, "limit", maxListItems))
	if limit < 1 || limit > maxListItems {
		limit = maxListItems
	}
	label := pid + ":" + oneLine(q, 40)
	p, ok := e.project(ctx, pid)
	if !ok || p.Dir == "" || q == "" || len(q) > 100 || strings.ContainsAny(q, "\n\r\x00") {
		return toolErr("not_found", label+" 검색")
	}
	root, err := filepath.EvalSymlinks(p.Dir)
	if err != nil {
		return toolErr("not_found", label+" 검색")
	}
	var hits []string
	files := 0
	truncated := false
	_ = filepath.WalkDir(root, func(pth string, d fs.DirEntry, err error) error {
		if err != nil || ctx.Err() != nil {
			return fs.SkipDir
		}
		rel, ok := within(root, pth)
		if !ok {
			return fs.SkipDir
		}
		if rel == "." {
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return nil // not followed (WalkDir does not follow; a symlinked file is skipped)
		}
		if d.IsDir() {
			if redact.HiddenDir(rel) {
				return fs.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() || redact.HiddenPath(rel) {
			return nil
		}
		info, err := d.Info()
		if err != nil || info.Size() > maxSearchFileBytes {
			return nil
		}
		if files++; files > maxSearchFiles {
			truncated = true
			return fs.SkipAll
		}
		f, _, code := openRegular(pth)
		if code != "" {
			return nil
		}
		data, err := io.ReadAll(io.LimitReader(f, maxSearchFileBytes+1))
		f.Close()
		if err != nil || len(data) > maxSearchFileBytes || looksBinary(data, true) {
			return nil
		}
		for i, line := range strings.Split(string(data), "\n") {
			if !strings.Contains(line, q) {
				continue
			}
			hits = append(hits, fmt.Sprintf("%s:%d: %s", rel, i+1, oneLine(line, 200)))
			if len(hits) >= limit {
				return fs.SkipAll
			}
		}
		return nil
	})
	text := strings.Join(hits, "\n")
	if text == "" {
		text = "(일치하는 줄이 없습니다)"
	}
	if truncated {
		text += fmt.Sprintf("\n…(검사한 파일이 %d개를 넘어 중단했습니다)", maxSearchFiles)
	}
	return toolOut{text: text + "\n", summary: fmt.Sprintf("%s 검색 (%d건)", label, len(hits))}
}
