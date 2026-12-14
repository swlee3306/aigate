# B3 조건부 자동 병합 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 조건을 모두 만족한 orch PR을 브로커가 GitHub에서 병합한다(프로젝트 스위치 `auto_merge`, 기본 꺼짐).

**Architecture:** 등록부 v9→v10에 `auto_merge` 스위치를 더하고(B1b와 같은 방식), 브로커에 새 연산 `merge_pr`(스위치·상한·PR 라이브 확인·sha 고정 병합)를 넣고, orchd는 같은 작업의 리뷰가 모두 끝난 직후 조건을 평가해 호출한다. 평가는 메모리 안에서만(끊기면 병합 안 함).

**Tech Stack:** Go (`internal/broker`, `internal/orch/...`, `internal/registrymsg`), 웹 JS(`internal/orch/web/static`), 시험 `go test -race`, `node --test`.

**Spec:** `docs/69-DESIGN-auto-merge-b3.md` (결정 M-D·§4·§9). 템플릿: B1b 구현 커밋 `c2ce468`(등록부 v9, 스위치)와 `docs/66-PLAN-auto-revise-b1b.md`를 **그대로 따른다**.


> **정정 (2026-12-13, 구현 시작 때 코드로 확인):** 등록부에는 이미 프로젝트별 `auto_merge`(구조체 `{"enabled":false}`, 검증이 항상 꺼짐을 강제)와 전역 `auto_merge_global{enabled,max_per_day}`가 **자리표시자**로 있다. 같은 JSON 키에 불리언을 둘 수 없으므로 이 계획의 **스위치 이름은 `merge_on_pass`**다: 아래에서 `auto_merge` 스위치/`AutoMerge *bool`/`FlagAutoMerge`/`registry.json.v9.bak`는 각각 `merge_on_pass` / `MergeOnPass *bool` / `FlagMergeOnPass`(그대로 `.v9.bak`)로 읽는다. 옛 자리표시자 `AutoMerge{Enabled}`·`AutoMergeGlobal.Enabled`는 계속 꺼짐 강제이며 **쓰지 않는다**. **하루 상한은 새 설정 키 대신 기존 `auto_merge_global.max_per_day`(기본 5, 검증 1~1000)**를 쓴다(설계서 §8의 "10"은 5로 정정). 사용자에게 보이는 이름은 "자동 병합"이다.

## Global Constraints
- 스위치 기본 **꺼짐**(`*bool`, 없음=꺼짐, `SwitchExplicitOn`), 켜기 = 서명 `set_flag`, 끄기 = `disable_flag`(서명 없음). 읽기 실패 = 꺼짐(fail-closed).
- 병합 방식 `merge`, 하루 상한 기본 **10**(브로커 root 소유 설정 `auto_merge_max_per_day`, 기준 Asia/Seoul 0시, **PUT을 보낸 시도마다** 증가), 병합 sha = 게이트 통과 `tasks.head_sha`, 헤드 브랜치는 정확히 `orch/<task>`.
- 변경 규모 상한 **5파일 / 150줄**(리뷰와 같은 diff base..head의 numstat, 삭제·이름 변경·락 파일 포함).
- 리뷰 조건: 최소 1명 게시 + 게시한 모든 리뷰어의 `warn` 합계 0. 실패·시간 초과·미게시 = 불통과.
- 승인 이력 조건: 수정 체인(조상 포함) 어느 작업도 `task_events.to_state='needs_approval'`가 없음.
- 결과 코드 고정 집합: `merged`, `switch_off`, `cap_reached`, `not_open`, `draft`, `sha_mismatch`, `bad_branch`, `bad_base`, `not_mergeable`, `forbidden`, `api_error`, `unknown`. 원장 `auto_merge`(task, code)에 번호와 코드만. 요청문·경로·diff·실패 정보는 원장·로그·메시지 어디에도 없음.
- 불확실한 병합 응답은 **재시도 금지**, PR 상태 한 번 조회.
- 허용 목록 시험(`...NoMerge`)은 병합 행 **하나만**(`PUT /repos/{o}/{r}/pulls/{n}/merge`) 통과하도록 의도적으로 갱신. 정책(orchd)에는 `merge` 이름의 종류를 만들지 않는다(하드 바닥).
- 서버·시험 저장소·`film-cam` 스위치는 이 계획에서 건드리지 않는다(코드와 단위 시험까지).

## Review Focus
1. 평가 도중 PR head가 바뀜(force-push) → 병합 안 함(`sha_mismatch`, GitHub 409도 같은 결과). Task 3·5에 시험.
2. 리뷰 응답에 `warns` 필드가 없는 옛 브로커/응답 → warn 불명 = 불통과. Task 4·5.
3. 병합 PUT 응답 유실 → 재시도 없이 PR 조회, `merged`면 `mr_state=merged`. Task 3·5.
4. 승인 이력: 체인의 조상(부모) 작업에서 승인이 있었던 경우. Task 4·5.
5. 스위치 읽기 실패/행 없음/레거시(제공자 없음) → 병합 안 함. Task 5.

---

### Task 1: 등록부 v10 + `auto_merge` 스위치 (broker, registrymsg, orch client)
**Files:** Modify `internal/registrymsg/registrymsg.go`, `internal/broker/registry.go`, `internal/broker/switches.go`, `internal/orch/broker/registry.go`; Create `internal/broker/registry_v10_test.go`; Modify 버전 숫자를 단정하는 기존 시험(`registry_v*_test.go`의 `curOf`, adversarial_*, limits, switches_rollback 등 — B1b 때 바꾼 것과 같은 목록).
**Interfaces:** Produces: `registrymsg.FlagAutoMerge = "auto_merge"`(`SwitchFlags`, `SetFlagNames`에 추가), `Project.AutoMerge *bool` (`json:"auto_merge,omitempty"`), 클라이언트 `orch/broker.Project.AutoMerge *bool`, `registryVersion = 10`, `projectV9`/`registryV9`(v9 파일은 `auto_merge` 키 거부, 백업 `registry.json.v9.bak` 한 번만, `writeBackupOnce`에 `"9"` 허용), `switchField`에 `case registrymsg.FlagAutoMerge: return &p.AutoMerge`.
- [ ] Step 1: `registry_v10_test.go`를 `registry_v9_test.go`를 본떠 작성: v9→v10 마이그레이션(행 불변, `version`만 10, 백업 한 번), v9 파일의 `auto_merge` 키 거부, v10에서 bool만 통과(null·대소문자·중복 키 거부), `set_flag`로 켜기(서명), `disable_flag`로 끄기, 없음=꺼짐. Expected: FAIL.
- [ ] Step 2: 구현(위 Interfaces). 기존 시험의 버전 숫자 갱신(9→10, "version 10 broken"→11).
- [ ] Step 3: `go test -race ./internal/registrymsg/... ./internal/broker/... ./internal/orch/broker/...` 통과.
- [ ] Step 4: Commit `broker: auto_merge switch, registry v10`.

### Task 2: orchd 스위치 표시·API·웹 (서명 문구 포함)
**Files:** Modify `internal/orch/api/switches.go`(`SwitchesView.AutoMerge`, 라벨 "자동 병합", flag별 서명 미리보기 문구 "게이트·리뷰를 통과한 PR이 사람 검토 없이 main에 병합됩니다(하루 상한까지). 되돌릴 수 없습니다."), `internal/orch/api/settings_server.go`(기능 항목 추가), 웹 `projects.js`, `settings-view.js`(상수 3곳: SWITCH_FLAGS, SET_FLAG_NAMES, 라벨; 웹의 `switchesOf`는 `auto_merge`도 `=== true`, 요약 줄에서 리뷰어 수에서 제외), 관련 시험(`switches_test.go`, `web_constants_switches_test.go`, `settings_view.test.js`, `switches.test.js`, `ia_project.test.js`, `rowmenu.test.js`, `dev_test.go`).
**Interfaces:** Consumes: Task 1의 `AutoMerge`, `FlagAutoMerge`.
- [ ] Step 1: B1b(`c2ce468`)에서 `auto_revise`가 닿은 모든 지점을 `auto_merge`로 복제하는 시험을 먼저 수정/추가(기본 꺼짐 표시, 켜기 서명 문구, 끄기 즉시, 기능 개수 7→8). Expected: FAIL.
- [ ] Step 2: 구현. Step 3: `go test -race ./internal/orch/api/... ./internal/orch/web/...` + `node --test test/*.test.js`(한 번에 하나만 실행) 통과.
- [ ] Step 4: Commit `orch: auto_merge switch in console`.

### Task 3: 브로커 `merge_pr` 연산 (GitHub)
**Files:** Modify `internal/broker/githubapi.go`(허용 목록 `gal`에 `PUT …/pulls/{n}/merge` 한 행, `GetPR`, `MergePR`), `internal/broker/server.go`(op 표에 `"merge_pr"`, 타임아웃 `20s`), `internal/broker/config.go`(`auto_merge_max_per_day` 기본 10), Create `internal/broker/merge_pr.go`, `internal/broker/merge_pr_test.go`; Modify `...NoMerge` 시험.
**Interfaces:** Produces: op `merge_pr` 입력 `{repo string, pr int64, sha string, task int64}`(`decode` 엄격: 모르는 키 거부), 출력 `{"code": "<고정 코드>"}`; `(a *GitHubAPI) GetPR(ctx, repo RepoInfo, n int64) (ghPR, error)`(state, draft, head sha, head ref, base ref), `(a *GitHubAPI) MergePR(ctx, repo RepoInfo, n int64, sha string) (code string)`; 일 카운터 `State.AutoMerge`(기존 `CreateMR` 한도 상태와 같은 방식으로 영속, 날짜 키 Asia/Seoul).
- [ ] Step 1: 가짜 GitHub 서버로 시험 작성: (a) 스위치 꺼짐/없음 → `switch_off`, GitHub에 **PUT 없음**; (b) 상한 도달 → `cap_reached`; (c) PR이 닫힘/Draft/헤드 브랜치 `orch/<task>` 아님/base가 기본 브랜치 아님/head sha 불일치 → 각각 `not_open`/`draft`/`bad_branch`/`bad_base`/`sha_mismatch`, PUT 없음; (d) 모두 통과 → PUT이 `{"sha":…,"merge_method":"merge"}` 정확히, `merged`, 카운터 +1; (e) GitHub 409 → `sha_mismatch`, 405 → `not_mergeable`, 403 → `forbidden`; (f) PUT 응답 유실(연결 끊김) → 재시도 없이 GET 한 번, `merged`이면 `merged`, 아니면 `unknown`; (g) 허용 목록: 병합 행 외 모양(`/reviews`, `/update-branch`, 다른 메서드)은 거부. Expected: FAIL.
- [ ] Step 2: 구현. 제공자 연결(GitHub) 행이 아니거나 `AutoMerge`가 명시적 켜짐이 아니면 `switch_off`. Draft/PR 조회와 병합은 같은 `mrLock`(직렬화)로 감싼다.
- [ ] Step 3: `go test -race ./internal/broker/...` 통과. Step 4: Commit `broker: merge_pr for GitHub`.

### Task 4: 브로커 응답 `warns`, 일반 PR 생성, orchd 클라이언트, 승인 이력 조회
**Files:** Modify `internal/broker/review.go`(`return map[string]any{"posted": true}` → `{"posted": true, "warns": <findings 중 severity=="warn" 개수>}`), `internal/broker/post_review.go`(같은 응답), `internal/broker/mr.go`(`createProviderMR` 호출의 `Draft: true`를 **프로젝트 `AutoMerge` 명시적 켜짐이면 false**로), `internal/orch/broker/client.go`(`MergePR(ctx, repo string, pr int64, sha string, task int64) (code string)`, op 타임아웃 `"merge_pr": 25*time.Second`, 리뷰 호출이 `warns`를 파싱하는 `ReviewMRCount`), `internal/orch/store/` (`func (s *Store) ApprovalEverRequested(ctx, ids []int64) (bool, error)`: `task_events`에서 `to_state='needs_approval'` 존재), `internal/orch/steps/` 인터페이스 `ReviewMRCounter interface{ ReviewMRCount(ctx, t store.Task, iid int64, reviewer string) (code string, warns int, known bool) }`.
**Interfaces:** Produces: 위 세 시그니처. `known=false` = 응답에 `warns`가 없음(옛 응답).
- [ ] Step 1: 시험 — 브로커: `review_mr`/`post_review` 응답에 `warns`가 findings의 warn 개수와 같음(0과 2), 경로·본문 없음; Draft: 스위치 켜짐이면 GitHub로 가는 생성 요청의 `draft`가 false, 꺼짐(없음)이면 true; orchd 클라이언트: `warns` 없는 응답 → `known=false`; store: 승인 이력 있음/없음/ids 여러 개. Expected: FAIL.
- [ ] Step 2: 구현. Step 3: `go test -race ./internal/broker/... ./internal/orch/store/... ./internal/orch/broker/...` 통과. Step 4: Commit `orch: review warns, regular PR for auto merge, approval history`.

### Task 5: orchd 평가와 병합 호출
**Files:** Create `internal/orch/steps/auto_merge.go`, `internal/orch/steps/auto_merge_test.go`; Modify `internal/orch/steps/mr_review.go`(`runReviews`: `request == 0`일 때 리뷰 고루틴 결과를 모아, 모두 끝나면 `p.maybeAutoMerge(wctx, t, iid, results)` 호출 — 결과 수집은 채널/뮤텍스, 기존 `reviews.Wait()` 동작 유지), `internal/orch/steps/steps.go`(`Config.AutoMergeOn func(ctx, repo string) bool` — B1b `NewAutoReviseSwitch`를 일반화하거나 같은 모양의 `NewAutoMergeSwitch`, 30초 TTL, fail-closed), `internal/orch/store/mr.go`(`MRStateMerged = "merged"`), `cmd/orchd/vm.go`(배선), 원장 `auto_merge`.
**Interfaces:** Consumes: Task 3·4의 `MergePR`, `ApprovalEverRequested`, `ReviewMRCounter`. Produces: `(p *Provider) maybeAutoMerge(ctx context.Context, t store.Task, iid int64, rs []reviewResult)` (`type reviewResult struct{ Reviewer, Code string; Warns int; Known bool }`).
- [ ] Step 1: 시험 — 조건을 하나씩 빼면 `MergePR`가 **호출되지 않음**: 스위치 꺼짐/읽기 실패, 판정≠ok, 승인 이력 1건(체인의 조상 작업 포함), 리뷰어 0개/게시 0개, warn 1개, 리뷰 코드가 `posted`가 아님, `Known=false`, 변경 규모 6파일 또는 151줄, 리뷰 head ≠ `tasks.head_sha`. 모두 충족 → `MergePR`가 정확히 한 번, 인자 `(repo, iid, head_sha, task)`; 결과 `merged` → `mr_state=merged`와 원장 `auto_merge`(`task`,`code`만); `unknown` → 재시도 없음. 원장·로그에 요청문·경로 없음. Expected: FAIL.
- [ ] Step 2: 구현. 체인 id는 `<id>.autorevise.json`의 `parent`를 따라 올라가며 모은다(`autoLink` 재사용, 순환 방지 상한 10).
- [ ] Step 3: `go test -race ./internal/orch/...` 통과. Step 4: Commit `orch: evaluate and request auto merge`.

### Task 6: 알림 피드와 런북, 전체 검증
**Files:** Modify `infra/orch-notify/feed.py`·`poller.py`·시험(`auto_merge` 이벤트: 코드 `merged`는 "[orch] {repo} 작업 #{task}이 자동 병합되었습니다.", 그 외 코드는 "자동 병합을 하지 않았습니다(사유 코드 {code})." 고정 문장, 허용 코드 집합 검사), `docs/10-OPERATIONS-orchestrator.md`(새 장: v9→v10 반영 순서, 롤백(`auto_merge` 키 삭제 + version 10→9 또는 `.v9.bak`), 스위치 켜기·끄기), `docs/70` 결과 절.
- [ ] Step 1: 알림 시험 추가 후 구현(feed는 원장 이벤트 타입을 `auto_revise`와 `auto_merge`로 확장; 출력 필드는 기존과 같음). `python3 -I -m unittest`(infra/orch-notify) 통과.
- [ ] Step 2: 전체 `go build ./... && go vet ./... && go test -race ./internal/orch/... ./internal/broker/... ./internal/registrymsg/... ./cmd/...` 및 `node --test test/*.test.js`. 모두 통과해야 한다.
- [ ] Step 3: Commit `docs, notify: auto merge runbook and feed`.

## Self-Review
스펙 4.1~4.5·§9: 흐름(Task 5), 조건 1~7(Task 3·4·5: 1=스위치, 2=판정, 3=승인 이력, 4=warns, 5=규모, 6=라이브 확인, 7=상한), `merge_pr`와 허용 목록(Task 3), 스위치(Task 1·2), 일반 PR(Task 4), 알림(Task 6), 반영 순서 0~4는 서버 작업이라 이 계획 밖(구현 후 별도 허락). 타입: `reviewResult`, `ReviewMRCounter`, `MergePR` 서명은 Task 3·4·5에서 일치.

## 구현 기록과 계획 대비 달라진 점 (2026-12-13)

구현은 `impl/auto-merge-b3` 브랜치에서 했다. 코드 변경은 모두 시험으로 고정했고(아래 "검증") 서버에는 아무것도 올리지 않았다. 계획과 다르게 한 것은 다음과 같고, 모두 더 보수적이거나 범위가 더 좁은 쪽이다.

- **스위치 이름.** `merge_on_pass`(기존 자리표시 `auto_merge`와 충돌 회피; 위 정정 메모). 일일 상한은 `auto_merge_global.max_per_day`(기본 5).
- **`mr_state=merged`는 만들지 않았다.** 작업 상태 값은 DB·콘솔·명령 폴링이 모두 알고 있어서 새 값은 스키마와 화면까지 건드리고 서버 반영 위험을 키운다. 병합 결과는 원장 `auto_merge`와 DM, GitHub에서 본다(운영 문서 31장에 적었다). 필요하면 별도 작업으로 한다.
- **`ReviewMRCounter`/`ReviewMRCount`는 만들지 않았다.** 리뷰 개수 확인은 "시작한 리뷰어 수 n과 결과 수가 같고 모두 `posted`"로 한다(`runReviews`가 모은 결과). §9의 "게시한 리뷰어의 warn 합계 0"보다 엄격하게, **하나라도 게시하지 못하면 병합하지 않는다**.
- **`warns` 세는 법.** broker가 게시 필터를 거치기 **전** 의견에서 `warn` 지적 수를 센다(근거가 diff에 없거나 경로가 보낸 파일에 없어 게시에서 떨어진 경고도 센다: 독립 리뷰에서 처음 구현이 이를 놓친 것이 확인되어 고쳤다). orchd는 `review_mr`/`post_review` 응답의 `warns`를 받아 작업·리뷰어별로 한 번만 꺼내 쓴다(명령 리뷰 `request>0`은 저장하지 않음). 옛 broker는 `warns`를 주지 않으므로 `Known=false`로 병합하지 않는다.
- **결과 불명 처리.** 요청을 다 쓴 뒤 응답이 안 오면 broker는 PR을 한 번 읽어 `merged` 또는 `unknown`으로 답하고, orchd 쪽 호출도 응답이 유실되면 `unknown`으로 기록한다. 어느 쪽도 재시도하지 않는다.
- **알림.** 피드가 이벤트에 `type`을 붙인다(`auto_revise`/`auto_merge`). `poller.py`는 `type`이 없는 옛 피드 출력도 `auto_revise`로 받고, 기존 `seen` 키 형식을 유지한다(상태 파일 호환).

## 검증 (코드 쪽)

`go build ./... && go vet ./...` 통과. `go test -race ./internal/broker/...`(약 230초), `./internal/orch/...`, `./internal/registrymsg/...`, `./cmd/...`, 웹 `node --test`, `python3 -I -m unittest`(infra/orch-notify 18건) 결과는 마지막 커밋 메시지와 이 문서 아래 "최종 실행"에 적는다. 변이 시험 두 건(warn 조건 완화, 승인 이력 조건 무력화)은 시험이 실패로 잡는 것을 확인하고 원복했다.

## 독립 리뷰 결과와 조치 (2026-12-13)

새 눈의 리뷰어가 브랜치를 읽고 7건을 보고했다. 1~4·6·7은 코드로 고치고 시험을 더했다. 5는 알려진 한계로 남긴다.

1. **일반 PR이 리뷰에서 `pr_mismatch`로 거부됨**(스위치를 켜면 기능이 아예 안 돎, fail-closed였음): 리뷰 대상 확인이 `merge_on_pass` 켜진 GitHub 프로젝트의 non-draft PR도 받도록 했다(`reviewTarget.regularOK`). 꺼진 프로젝트는 그대로 Draft만 받는다.
2. **revise 자식 PR이 부모의 큰 변경을 함께 병합할 수 있음**(리뷰·규모가 자식의 한 단계만 봄): (a) broker가 병합 직전 GitHub가 세는 **PR 전체** 변경(`changed_files`, `additions+deletions`)을 직접 읽어 5파일·150줄을 넘으면 `too_large`; (b) orchd가 revise·repair 링크가 있는 작업(체인 조상 포함)은 `linked_task`로 병합하지 않는다. 남는 것: 작업 제출 때 base를 main에 아직 없는 커밋으로 준 경우는 (a)의 크기 상한만 막는다(경고·승인 이력은 그 브랜치 몫까지는 보지 못한다). 이런 base는 드문 수동 지정이어서 한계로 적는다.
3. **리뷰어가 못 본 파일(삭제·이진·이상한 경로·예산 초과)이 있어도 통과**: `ChangeSize`가 리뷰와 같은 선택(`selectReviewDiff`)이 모든 변경 파일을 포함했을 때만 규모를 확정한다(아니면 `size_unknown`).
4. **게시 필터로 떨어진 경고가 0으로 셈**: 위 "warns 세는 법".
5. **하루 상한이 메모리**(broker 재시작하면 0으로 초기화, 서울 0시가 아니라 최근 24시간): **고치지 않고 한계로 둔다.** 설계의 "상태 파일, 서울 0시"와 다르다. 재시작은 드물고 상한이 5건이라 최악의 경우도 하루 10건 안팎이며, 켜는 쪽(사용자)이 프로젝트 단위로 끄거나 `max_per_day`를 낮출 수 있다. 필요하면 상태 파일로 옮기는 것은 별도 작업이다.
6. **끄는 요청이 이미 진행 중인 병합을 못 막음**: 락 안에서 PUT 직전에 행을 다시 읽어 스위치를 다시 확인한다(시험 추가).
7. **체인 중간 링크가 없으면 그 위 조상의 승인 이력이 빠짐**: 링크의 `root`도 체인에 넣는다(시험 추가).

## 서버 반영 기록: 1단계 broker (2026-12-14 09:14 KST)

- 사전: orchd·orch-broker active, 등록부 v9(`b7511f57…`), `.v9.bak` 없음, 진행 중 작업 없음(done 117·failed 34·cancelled 1).
- 빌드: `45b2829`에서 `GOOS=linux GOARCH=amd64 go build ./cmd/orch-broker`, sha256 `87230d86…92a6`(서버 `/usr/local/bin/orch-broker`와 같음).
- 백업: `/root/backup-b3/`(root 0700): 옛 바이너리(`c29d1e73…`), `/var/lib/orch-broker`, `/etc/orch-broker`, 유닛.
- 절차: broker 정지 → 설치 → 샌드박스 `-check` 통과(rc 0) → 시작.
- 결과: broker `active`, 등록부 `"version":10`, `registry.json.v9.bak`이 0600으로 생겼고 sha256이 반영 전 등록부와 같음(`b7511f57…`), `merge_on_pass` 키 어디에도 없음(전부 꺼짐), 기존 자리표시 `auto_merge:{enabled:false}` 그대로. `projects` 읽기: toy·sample-app·film-cam 그대로, film-cam의 `auto_revise`는 계속 `true`. `status` 정상.
- **orchd는 옛 빌드 그대로**(2단계 전). 옛 orchd와 새 broker 조합은 안전(병합 경로 없음).
- 롤백: 운영 문서 31장(바이너리 `/root/backup-b3/bin/orch-broker`와 `registry.json.v9.bak`을 함께 복원).

## 서버 반영 기록: 2단계 orchd (2026-12-14 09:20 KST)

- 빌드: `52daf18`(코드는 `45b2829`와 같음), sha256 orchd `16d6b960…`, orch `066dff8f…`, aigate `7808e511…`(서버와 일치).
- 백업: 옛 바이너리를 `/root/backup-b3/bin/`(orchd `a7cbb198…`, orch `ba341413…`, aigate `6ba7213a…`), `policy.yml`, `orchd.service`.
- 절차: 작업 0건 확인 → orchd 정지 → 3개 바이너리 설치 → 시작. `policy.yml`은 바꾸지 않았다(허용 항목에 병합 관련 항목 없음; 스위치는 broker 등록부에 있다).
- 결과: orchd·broker `active`, 시작 로그 정상(설정 줄이 이전과 같음, 허용 목록 `ai_review,auto_revise,base_repair,draft_pr,pr_commands,pr_revise,push_branch`).
- 아직 옛 것: 알림 피드(`orch-notify-feed`)와 맥 미니 `poller.py`. 병합 알림 DM은 이들을 올린 뒤에 간다(그 전에 병합이 일어나도 원장 `auto_merge`에는 남는다).
- 롤백: 백업 바이너리로 되돌리면 된다(등록부는 v10 그대로 두어도 옛 orchd는 병합 경로가 없다). broker까지 되돌리려면 운영 문서 31장.

## 서버 반영 기록: 3단계 알림 피드와 poller (2026-12-14 09:2x KST)

- 피드: orch-vm `/usr/local/lib/aigate/orch-notify-feed`를 새 `feed.py`로 교체(sha256 `31c7806c…`, root 0755). 옛 것은 `/root/backup-b3/bin/orch-notify-feed.old`(`0635512b…`). `authorized_keys`는 건드리지 않았다(강제 명령 경로가 같다). `orch` 계정으로 직접 실행해 확인: 출력에 `type` 필드가 붙고 기존 `auto_revise` 3건이 그대로 나온다(`auto_merge` 이벤트는 아직 없음).
- poller: 맥 미니 `~/.openclaw/orch-notify/poller.py`를 새 것으로 교체(sha256 `502a1339…`, 0700). 옛 것·상태는 같은 폴더의 `poller.py.b3-old`, `state.json.b3-old`. `--dry-run` 정상, 이어진 launchd 주기 실행도 종료 코드 0, `seen` 3건 그대로(재발송 없음).
- 아직 확인하지 못한 것: 실제 `auto_merge` 이벤트가 DM으로 오는 것(시험 저장소 흐름에서 처음 확인한다).
- 롤백: 피드는 `.old`를 같은 자리에 설치, poller는 `poller.py.b3-old`를 `poller.py`로 되돌린다.

## 병합 권한 시험 준비 (2026-12-14)

- 일회용 비공개 저장소 `swlee3306/orch-merge-test-b3`(gh의 사용자 본인 계정으로 생성, **시험이 끝나면 삭제한다**). `main`에 README 하나, 브랜치 `orch/9001`에 파일 하나(+1줄), 일반(non-draft) PR #1, head `5c5ad59d27a9707deaf31afba7ed6e4a1e6b08bf`.
- 이 시험은 오케스트레이터의 에이전트 단계를 거치지 않고 **broker 쪽 절반**(토큰의 병합 권한, sha 고정, 스위치, 상한, 크기 확인)을 `merge_pr`를 직접 불러 확인한다. orchd 쪽 평가는 단위 시험으로 고정했고, 전체 흐름은 첫 실제 작업에서 확인한다.
- 필요한 사용자 조작: 콘솔에서 이 저장소를 `swlee3306-github` 제공자로 프로젝트에 연결하고 `자동 병합`을 패스키로 켠다.

## 병합 권한 시험 결과 (2026-12-14 10:33 KST, 서버 broker 직접 호출)

사용자가 콘솔에서 `swlee3306/orch-merge-test-b3`를 `swlee3306-github`에 연결하고 자동 병합을 켰다(등록부에서 시험 프로젝트만 `merge_on_pass:true`, film-cam은 필드 없음 = 꺼짐을 확인).

| 호출 | 결과 |
|---|---|
| 틀린 sha로 `merge_pr` | `sha_mismatch`, PR 그대로 OPEN |
| 올바른 sha(`5c5ad59d…`)로 `merge_pr` | **`merged`**: GitHub에서 PR #1 MERGED, `main`에 "Merge pull request #1 from swlee3306/orch/9001" 병합 커밋 |
| 같은 PR로 다시 `merge_pr` | `not_open` |

- **broker 토큰(`…xxxx`)은 병합 권한이 있다**(권한을 늘릴 일 없음).
- broker 로그에는 `op=merge_pr ok` 줄만 남고 토큰 문자열·sha는 없다.
- 확인하지 못한 것: 스위치를 끈 뒤의 거부(`switch_off`, 단위 시험으로만 확인), 하루 상한과 `too_large`(단위 시험), orchd 평가를 포함한 전체 흐름(첫 실제 작업에서 확인), `auto_merge` DM 수신.
- 정리 필요: 시험 저장소 삭제(gh 토큰에 `delete_repo` 범위가 없어 사용자가 GitHub에서 삭제하거나 `gh auth refresh -s delete_repo` 후 삭제), 콘솔에서 시험 프로젝트 제거.
- 정리(2026-12-14): 시험 저장소 `swlee3306/orch-merge-test-b3`를 삭제했다(gh에 `delete_repo`를 잠깐 추가해 사용). 콘솔의 시험 프로젝트 제거는 사용자가 한다.

## film-cam 자동 병합 켜짐 (2026-12-14)

사용자가 콘솔에서 패스키로 film-cam의 `자동 병합`을 켰다(등록부 `merge_on_pass:true` 확인). 첫 실제 작업에서 확인할 것: orchd 평가 → 병합 → 원장 `auto_merge` → `auto_merge` DM. **중지 기준:** 의도하지 않은 병합, 예상보다 큰 변경의 병합, 사유 없는 `unknown` 반복. 즉시 중지는 콘솔에서 스위치를 끄는 것(broker가 병합 직전에 다시 읽는다).

## 첫 실제 자동 병합 (2026-12-14, film-cam 작업 153 → PR #72)

- 요청: `docs/orch-merge-test.md` 새 파일 하나(1파일 +3줄). 작업 제출 10:4x → `done`·PR #72(일반 PR) 10:54 → 리뷰어 openai·claude·codex 모두 `posted` → 원장 `auto_merge {code: merged, task: 153}` 10:55 → GitHub PR #72 MERGED, `main` 병합 커밋 "Merge pull request #72 from swlee3306/orch/153". **orchd 평가 + broker 병합 전체 흐름이 실서버에서 동작했다.**
- 시험 파일 `docs/orch-merge-test.md`는 `main`에 남아 있다(삭제는 사용자 결정).
- **발견한 결함: DM이 가지 않았다.** poller가 `openclaw`(`#!/usr/bin/env node`)를 launchd의 기본 PATH(`/usr/bin:/bin:…`)로 실행해 `node`를 찾지 못했다(SSH로 직접 실행하면 성공해서 Dec 12 시험 DM에서는 드러나지 않았다). B1c 자동 수정 알림도 같은 이유로 실제로는 한 번도 안 갔을 것이다(그 사이 이벤트가 없었다).
- 수정: `poller.py`가 PATH(`/opt/homebrew/bin` 포함)를 지정하고, 실패하면 종료 코드와 stderr 마지막 줄 앞 120자(메시지 본문 제외)를 로그에 남긴다. 시험 추가(python 19건 통과). 맥 미니 교체(sha256 `078adb8a…`, 옛 것은 `poller.py.b3-v2`). 교체 뒤 첫 주기에 대기 중이던 병합 DM이 발송되어 `seen`에 기록됨.

## 두 번째 시험: 삭제 변경은 사람에게 (2026-12-14, 작업 154 → PR #73)

- 요청: `docs/orch-merge-test.md` 삭제(1파일 −3줄). 서버 복제본이 `main`보다 뒤처져 있어 orchd의 `POST /repos/sync`(소켓, 빨리감기만)로 `9939045`까지 올린 뒤 그 커밋을 base로 제출(`orch` 계정의 직접 fetch는 배포 키가 broker에 있어 불가).
- 결과: 일반 PR #73 생성, 리뷰어 3명 모두 `no_diff`(삭제만 있는 변경은 리뷰 diff가 없다) → 원장 `auto_merge {code: review_incomplete}`, **병합하지 않음**(설계대로: 리뷰할 수 없는 변경은 사람이 본다). PR은 열려 있고 사람이 처리한다.
- DM: 사용자가 "[orch] film-cam 작업 #154: 자동 병합을 하지 않았습니다(사유 코드 review_incomplete). 직접 확인해 주세요."를 실제로 받았음을 확인했다(발송 경로 전체 검증). 작업 153의 "병합되었습니다" DM 수신은 사용자 확인 대기.
- 결론: B3 실서버 검증 완료 — 병합 성공(153)과 안전한 거부(154), 알림 경로. 남은 것은 브랜치 `main` 병합 결정과 운영하며 관찰.

## 후속 수정: 리뷰할 변경이 없을 때의 사유 코드 (2026-12-14, 코드·시험만, 서버 미반영)

- 계기: 작업 154(삭제만 있는 PR)가 `review_incomplete`로 멈췄는데, "리뷰어가 실패했다"와 "리뷰할 변경이 없다"를 DM에서 구분할 수 없었다.
- 변경: 모든 리뷰어의 결과가 `no_diff`이면 새 코드 **`nothing_to_review`**를 기록한다(`auto_merge.go`). 일부만 `no_diff`이고 나머지가 게시한 경우는 그대로 `review_incomplete`. 병합 여부는 그대로(둘 다 병합하지 않음). 알림은 이 코드에 전용 문장 "리뷰할 변경이 없어(삭제·이름 변경 등) 자동 병합을 하지 않았습니다. 직접 확인해 주세요."를 쓴다(`poller.py`, 피드의 코드 형식 검사는 이미 통과).
- 시험: Go `steps`(race) 통과, python 20건 통과(새 문장 시험 포함).
- **서버 반영 필요**: orchd(새 코드), 맥 미니 `poller.py`. 반영 전에는 옛 코드가 그대로 `review_incomplete`를 낸다(옛 poller는 새 코드를 모르는 코드로 보고 DM을 버리므로 orchd를 먼저 올리면 안 된다 → **poller 먼저, orchd 나중**).

### 서버 반영 기록: nothing_to_review (2026-12-14 11:3x KST)

1. 맥 미니 `poller.py` 교체(sha256 `9ae4f937…`, 옛 것·상태는 `poller.py.b3-v3`, `state.json.b3-v3`), 문법·`--dry-run` 정상.
2. orchd 교체(`b03ef99`에서 빌드, sha256 `590e4a1d…`, 서버와 일치). 옛 바이너리는 `/root/backup-b3/bin/orchd.v2`(`16d6b960…`). 진행 중 작업 없음 확인 후 중지→설치→시작, orchd·broker active, 시작 로그 정상, 오류·panic 0줄.
3. 롤백: orchd는 `orchd.v2`를 같은 자리에 설치(systemctl stop → install → start), poller는 `poller.py.b3-v3` 복원. orchd만 옛 것으로 되돌려도 안전(새 코드를 내지 않을 뿐), poller만 옛 것으로 되돌리면 새 코드 DM이 버려지므로 같이 되돌릴 것.
4. 확인하지 못한 것: 실서버에서 실제 `nothing_to_review` DM(삭제만 있는 다음 작업에서 보게 된다).
