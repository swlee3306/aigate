# 계획서와 대화(P1) 구현 계획

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 사용자가 아이디어와 프로젝트를 고르면 AI(API 방식)가 코드를 읽고 계획서(요약·항목·질문·범위 밖·조각 목록)를 만들고, 사용자가 답·수정으로 여러 번 다듬은 뒤 **한 번 승인**하는 "계획" 화면과 서버 저장소를 만든다. 체인 실행(조각 제출)은 이 계획의 범위 밖(P2)이다.

**Architecture:** 계획서는 SQLite(스키마 v11)에 저장되고, 순수 로직(검증·사용자 수정 병합·요청문 조립·승인 해시·상태 전이표)은 `internal/plandoc`(broker와 orchd가 공유)와 `internal/orch/plan`에 둔다. AI 호출은 broker에 새 연산 `plan`을 두어 refine의 키·예산·비밀 검사·허용 저장소 규칙을 그대로 쓴다. orchd는 `Planner` 인터페이스(API 구현만) 뒤에서 broker를 부르고, 미리보기 선택(selection) 검증은 refine과 헬퍼를 공유한다. 화면은 `#/tasks/plans…`(작업 메뉴 아래, 새 메뉴 없음).

**Tech Stack:** Go(orchd, broker, SQLite `modernc`), 정책 YAML, 바닐라 JS 웹(`node --test`, `fake-ctx`/`dom-stub`), 기존 `refinesize`·`ledger` 패키지.

**Spec:** `docs/71-DESIGN-plan-chain.md` (승인됨 2026-12-14). 이 계획은 그 §5.1~5.4·5.6~5.7(저장·대화·쪼개기·화면)과 §6의 P1만 구현한다. §5.5(체인 실행), §5.8(DM), P3(에이전트 방식)는 제외.

## Global Constraints

- 모든 새 엔드포인트: 인증 뒤, 변경은 `requireWrite`(세션 + CSRF), 본문 크기 상한, 주체별 한도(AI 호출은 기존 `refineLimit`(시간당 5)에 합산, 그 외 쓰기는 `PlanWritePerActorMinute = 30`).
- 사용자·AI 글은 적대적 텍스트: 서버는 길이·개수·문자(제어문자·구분자 `<<<ORCH`·`ORCH-DATA>>>` 금지)를 검증하고, 화면은 `el()`/`sanitize()`로 **텍스트 노드로만** 렌더한다.
- 한도(상수, `plandoc`): 요구사항 2000자, 요약 600자, 항목 ≤30(제목 120·설명 800), 질문 ≤10(300자), 답 500자, 범위 밖 ≤15(200자), **조각 ≤12**(제목 ≤80, 요청문 ≤1500, 의존 id ≤11개, 메모 ≤300), 질문·답 **라운드 ≤6**.
- 계획서 id는 서버가 매기고(`i1…`, `q1…`, `s1…`), 재작성에서 AI는 기존 id를 유지해야 하며 새 항목만 `""`을 보낸다(서버가 새 id 부여).
- 코드 내용·프롬프트 전문은 DB·원장에 저장하지 않는다(원장은 `plan` 이벤트: 주체·계획서·상태 전이·토큰 수·성공 여부).
- 승인은 세션 + CSRF(패스키 서명 없음, P-D11), 큰 조각은 경고만(P-D12). 승인 뒤 서버·AI는 조각 내용을 바꿀 수 없다(`approved_hash` 고정).
- 기능 스위치: 정책 허용 목록에 종류 `plan`이 있어야 쓸 수 있다(기본 없음 = 꺼짐, 화면은 "꺼짐" 안내). `plan_ai_mode`는 P1에서 `api`만 허용한다(그 외 값은 정책 로드 오류).
- 스키마는 `migrations` 슬라이스에 `migrateV11`을 더한다(멱등). 롤백은 코드 되돌림 + 테이블은 그대로 둬도 안전해야 한다.
- 웹 JS 시험은 한 번에 하나씩(`node --test <파일>`), 전체는 `go test ./internal/orch/web`. 시험에 일반화 대상 이름(`sample-app`, `example-group` 등)을 쓰지 않는다.

## Review Focus (명세가 암시하지만 작업 시험에서 놓치기 쉬운 것)

- 한 계획서에서 **동시에 두 라운드**(두 탭)가 들어오면 AI를 두 번 부르고 비용이 두 번 든다 → 조건부 상태 갱신(`reviewing→drafting`)이 한 쪽만 통과시켜야 한다(T1·T5).
- AI 호출 중 **orchd가 죽으면** 계획서가 `drafting`에 영원히 남는다 → 시작 시·조회 시 5분 지난 `drafting`을 정리한다(T1·T5).
- **사용자가 고친 항목을 AI가 되돌리거나 지우면** 신뢰가 깨진다 → 서버가 병합 때 사용자 값으로 복원하고 삭제된 사용자 항목도 되살린다(T2).
- AI가 **존재하지 않는 id·사이클·13번째 조각**을 내면 계획서가 깨진다 → 검증이 거부하고 라운드는 소비되지 않는다(T2·T3).
- **승인 뒤 수정 요청**(`PUT`)은 거부돼야 하고, 승인 해제 뒤에만 가능하다(T5).
- 요청문에 **구분자 문자열**을 심은 입력이 조각 요청문 조립을 깨뜨리면 안 된다(T2).
- **다른 사용자의 계획서**는 존재하지 않는 것처럼 보여야 한다(404, 챗봇 저장소와 같은 규칙)(T1·T5).

---

### Task 1: 저장소 — 스키마 v11과 계획서 CRUD

**Files:**
- Create: `internal/orch/store/plans.go`, `internal/orch/store/plans_test.go`
- Modify: `internal/orch/store/store.go` (migrations에 `migrateV11` 추가, 스키마 상수 `schemaV11`)

**Interfaces:**
- Produces (`package store`):
  - `type Plan struct { ID, Owner, Project, Branch, Class, Agent, Requirement, State, AIMode, PausedReason, PausedKind string; Round int; Doc string /*JSON*/; ApprovedHash, ApprovedBy string; MergeWaitSince, CreatedAt, UpdatedAt time.Time }`
  - `type PlanSlice struct { PlanID, SliceID string; Ord int; Title, Instruction, InstructionHash, DependsOn string /*JSON*/; EstFiles, EstLines int; Large, UserEdited bool; State, TaskID string; PRIID int64; Attempts int; LastPRCheckAt time.Time }` (P1은 `State="waiting"`만 쓴다)
  - `type PlanEvent struct { PlanID string; At time.Time; Kind, Actor, Detail string }`
  - `func (s *Store) CreatePlan(ctx, p Plan) error` — 소유자당 활성 계획서 상한 `MaxPlansPerOwner = 30`(초과 시 `ErrPlanCap`)
  - `func (s *Store) GetPlan(ctx, owner, id string) (Plan, []PlanSlice, error)` — 없거나 남의 것이면 `ErrNotFound`
  - `func (s *Store) ListPlans(ctx, owner string) ([]Plan, error)`
  - `func (s *Store) TransitionPlan(ctx, owner, id, from, to string, mut func(*Plan)) error` — `UPDATE … WHERE id=? AND owner=? AND state=?`가 0행이면 `ErrPlanState`; `mut`로 doc·round 등 같은 갱신에서 바꾼다
  - `func (s *Store) ReplaceSlices(ctx, owner, id string, expectState string, sl []PlanSlice) error` — 상태가 `expectState`일 때만
  - `func (s *Store) SweepStaleDrafting(ctx, olderThan time.Duration) (int, error)` — `drafting`이고 `updated_at`이 오래된 계획서: 문서(`doc`)가 있으면 `reviewing`, 없으면 `draft_failed`
  - `func (s *Store) AppendPlanEvent(ctx, e PlanEvent) error` (계획서당 200개 상한, 넘으면 가장 오래된 것 삭제)
  - 오류: `ErrPlanState`, `ErrPlanCap`
- Consumes: 기존 `s.nowNanos()`, `ts()`, `ErrNotFound`, `scanner` 도우미(`store/chat.go`와 같은 방식).

- [ ] **Step 1: 시험 작성** (`plans_test.go`): `TestPlansMigrationIdempotent`(이미 테이블이 있는 DB에서 다시 열어도 성공, 스키마 버전 11), `TestPlanOwnerIsolation`(소유자 B가 A의 계획서를 GetPlan하면 `ErrNotFound`), `TestPlanTransitionIsConditional`(from이 다르면 `ErrPlanState`, 두 고루틴이 같은 `reviewing→drafting`을 시도하면 정확히 하나만 성공), `TestPlanCap`(31번째 `CreatePlan`은 `ErrPlanCap`), `TestReplaceSlicesRequiresState`, `TestSweepStaleDrafting`(doc 있음→reviewing, 없음→draft_failed, 최근 것은 그대로), `TestPlanEventCap`.
- [ ] **Step 2: 실패 확인**: `go test ./internal/orch/store -run 'Plan' -count=1` → 컴파일 실패(없는 심볼).
- [ ] **Step 3: 구현** — `schemaV11`: `plans`(id TEXT PK, owner, project, branch, class, agent, requirement, state, ai_mode, round INTEGER, doc TEXT, approved_hash, approved_by, paused_reason, paused_kind, merge_wait_since INTEGER, created_at INTEGER, updated_at INTEGER), `plan_slices`(plan_id, slice_id, ord, title, instruction, instruction_hash, depends_on, est_files, est_lines, large, user_edited, state, task_id, pr_iid, attempts, last_pr_check_at, PRIMARY KEY(plan_id, slice_id), FOREIGN KEY plan_id REFERENCES plans ON DELETE CASCADE), `plan_events`(plan_id, at, kind, actor, detail), 인덱스 `plans(owner, updated_at)`. `migrateV11`은 `pragma_table_info`/`IF NOT EXISTS`로 멱등. 시간은 nanos 정수(기존 방식). 상태 문자열은 상수(`PlanDrafting` … `PlanCancelled`).
- [ ] **Step 4: 통과 확인**: 같은 명령 + `go test ./internal/orch/store -count=1`.
- [ ] **Step 5: 커밋**: `git add internal/orch/store && git commit -m "store: plans, plan_slices, plan_events (schema v11)"`

---

### Task 2: 순수 로직 — `internal/plandoc`와 `internal/orch/plan`

**Files:**
- Create: `internal/plandoc/plandoc.go`, `internal/plandoc/plandoc_test.go` (broker·orchd 공유, 의존 없는 순수 패키지)
- Create: `internal/orch/plan/state.go`, `internal/orch/plan/assemble.go`, `internal/orch/plan/plan_test.go`

**Interfaces:**
- Produces (`package plandoc`):
  - `type Item struct { ID, Title, Description string; Files []string; Checked bool; Edited bool; Comment string }`, `type Question struct { ID, Text, Answer string }`, `type Slice struct { ID, Title, Instruction string; DependsOn []string; EstFiles, EstLines int; Notes string; Edited bool }`, `type Doc struct { Summary string; Items []Item; Questions []Question; OutOfScope []string; Slices []Slice }`, `type Answer struct { ID, Text string }`(질문 id와 답)
  - 상수: `MaxItems=30, MaxQuestions=10, MaxSlices=12, MaxRounds=6`, 문자열 상한, `LargeFiles=5, LargeLines=150`
  - `func ParseAIOutput(raw []byte, prior *Doc, sent map[string]bool) (Doc, error)` — 엄격 JSON(알 수 없는 필드 거부), 상한·문자 검증, id: `prior`에 있는 id는 유지, `""`은 새 id 부여(`i`/`q`/`s` + 다음 번호), 모르는 id·중복 id는 오류, 조각 `depends_on`의 존재·사이클 검사(`ErrCycle`), 파일 경로는 `sent`(전송한 파일 집합)에 있어야 한다
  - `func MergeUserEdits(prior, next Doc) Doc` — `prior`에서 `Edited`인 항목·조각은 값을 prior 것으로 복원(AI가 지웠으면 되살림), `Checked`는 항상 prior 값을 유지(AI는 체크 상태를 바꾸지 못한다), 질문의 `Answer`는 prior 값 유지
  - `func MarkLarge(d Doc) []string` — 예상이 5파일·150줄을 넘는 조각 id 목록(저장 열 `large`는 이것으로 채운다)
  - `func TopoOrder(d Doc) ([]string, error)` — 위상 정렬(같은 단계는 문서 순서), 사이클이면 `ErrCycle`
  - `func ApprovalHash(d Doc, class, agent, branch string) string` — 조각(id·제목·요청문·의존·순서)·요약·범위 밖·체크 해제 항목·class·agent·branch의 정규화 JSON의 SHA-256 64자리 16진수
  - `func CheckText(s string, max int) error` — 제어문자·`<<<ORCH`·`ORCH-DATA>>>` 거부(모든 사용자·AI 문자열 검증에 공용)
- Produces (`package plan`):
  - 상태 상수와 `func CanTransition(from, to string) bool` — 설계서 §5.1 전이 표 그대로(P1에서 쓰는 것: drafting↔reviewing, reviewing→approved, approved→reviewing, → cancelled, drafting→draft_failed; 나머지 `running`/`paused`/`done` 전이도 표에 넣어 두되 P1 핸들러는 부르지 않는다)
  - `func AssembleInstruction(d plandoc.Doc, sliceID string, done []string) (string, error)` — 고정 영어 템플릿(목표 요약 + 이 조각의 지시 + "하지 마라" 목록(범위 밖 + 체크 해제 항목) + 앞서 병합된 조각 제목). 모델 글은 `<<<ORCH-DATA` … `ORCH-DATA>>>` 구분자 안에 넣고, 구분자가 들어간 글은 `CheckText`가 이미 거부한다. 결정적(같은 입력은 같은 출력)

- [ ] **Step 1: 시험 작성** — `plandoc`: `TestParseRejectsUnknownFieldAndBounds`(알 수 없는 필드, 13번째 조각, 31번째 항목, 1501자 요청문 각각 거부), `TestParseKeepsKnownIDsAndAssignsNew`(prior `i1,i2` + 응답 `i1,""` → `i1,i3`), `TestParseRejectsUnknownOrDuplicateID`, `TestParseRejectsDependencyCycleAndMissingDep`, `TestParseRejectsFileNotSent`, `TestMergeRestoresEditedAndDeleted`(Edited 항목을 AI가 바꾸거나 지움 → 복원), `TestMergeKeepsCheckedAndAnswers`, `TestMarkLarge`(5파일·150줄 경계: 5/150 정상, 6/150·5/151 large), `TestTopoOrderStable`, `TestApprovalHashChangesOnAnyChange`(조각 요청문 1글자·순서·체크 해제·class 각각 해시가 달라짐, 같은 입력은 같음), `TestCheckTextRejectsDelimitersAndControls`. `plan`: `TestCanTransitionTable`(설계서 표의 모든 허용·거부 쌍을 표로 단언), `TestAssembleInstructionDeterministicAndFramed`(두 번 호출 같은 출력, 모델 글이 구분자 안에만 있음, 범위 밖과 체크 해제 항목이 "하지 마라" 절에 있음, 구분자를 심은 입력은 `plandoc`가 이미 거부).
- [ ] **Step 2: 실패 확인**: `go test ./internal/plandoc ./internal/orch/plan -count=1` → 컴파일 실패.
- [ ] **Step 3: 구현** — 위 시그니처대로. 새 id 부여는 `prior`와 응답에 나온 id 중 접두사별 최댓값 + 1. 사이클 검사는 위상 정렬로 겸한다.
- [ ] **Step 4: 통과 확인**: 같은 명령, 이어서 `go vet ./internal/plandoc ./internal/orch/plan`.
- [ ] **Step 5: 커밋**: `git commit -m "plandoc, plan: document model, validation, edit merge, state table, instruction assembly"`

---

### Task 3: broker 연산 `plan`

**Files:**
- Create: `internal/broker/plan.go`, `internal/broker/plan_test.go`
- Modify: `internal/refinesize/refinesize.go` (`PlanSystem(nonce string) string`, `PlanSchema string` 추가), `internal/broker/server.go` (연산 등록·타임아웃 `"plan": 90*time.Second`·허용 연산 목록)

**Interfaces:**
- Consumes: `refineHandler`의 검사 순서(허용 저장소, 요구사항·파일·비밀 검사, 키, 시간당 한도 `s.State.Refine.Allow()`, 예산 예약·정산, `CompleteWithKey`)를 **같은 순서·같은 오류 코드**로 재사용한다. 공통 부분은 `refine.go`의 비공개 도우미로 뽑아 두 핸들러가 공유한다(동작 불변: 기존 refine 시험이 그대로 통과해야 한다).
- Produces: `planHandler(ctx, raw) (any, *OpError)` — 인자 `{repo, requirement, files[{path,content}], selection, prior(JSON|null), answers[{id,text}], note string}`; 응답 `{doc: <plandoc.Doc JSON>, usage:{input_tokens,output_tokens}}`. 응답 문서는 `plandoc.ParseAIOutput`으로 broker에서도 검증(실패는 `bad_plan`). 새 오류 코드 없음.

- [ ] **Step 1: 시험 작성** (`plan_test.go`, 기존 `refine_test.go`의 가짜 OpenAI·가짜 등록부 도우미 사용): `TestPlanRefusesUnlistedRepo`(`repo_not_allowed`, OpenAI 호출 0), `TestPlanRefusesSecretInPriorOrAnswers`(`looks_like_secret`), `TestPlanSharesBudgetAndRateWithRefine`(refine 한 번 + plan 한 번이 같은 시간당 한도·예산을 소모), `TestPlanBadAIOutputIsBadPlan`(사이클·13개 조각·알 수 없는 필드), `TestPlanKeepsPriorIDs`(prior `i1`을 보냈고 응답이 `i1`을 유지하면 그대로), `TestPlanOpIsInAllowlistAndTimeout`, `TestRefineUnchangedAfterExtraction`(기존 refine 핸들러의 대표 오류 경로 3개).
- [ ] **Step 2: 실패 확인**: `go test ./internal/broker -run 'TestPlan|TestRefine' -count=1`
- [ ] **Step 3: 구현** — `refinesize`에 계획서용 시스템 프롬프트(구분자 nonce 방식은 refine과 같음)와 JSON 스키마(structured output: `summary, items[{id,title,description,files}], questions[{id,text}], out_of_scope[], slices[{id,title,instruction,depends_on[],est_files,est_lines,notes}]`, 새 항목의 id는 `""`)를 둔다. 프롬프트는 각 조각을 "단독으로 시험이 통과하는 작은 변경, 가능하면 5파일·150줄 이하"로 쪼개게 하고 기존 id를 유지하게 하며 사용자 답·수정을 데이터로 취급하게 한다. 입력 크기 상한(`MaxInputBytes`)에는 prior와 answers를 포함한다.
- [ ] **Step 4: 통과 확인**: 위 명령 + `go test -race ./internal/broker -count=1`(약 200초).
- [ ] **Step 5: 커밋**: `git commit -m "broker: plan op (AI plan document with slices), shares refine budget and checks"`

---

### Task 4: orchd의 Planner 인터페이스와 API 구현

**Files:**
- Create: `internal/orch/plan/planner.go`, `internal/orch/plan/planner_test.go`

**Interfaces:**
- Produces (`package plan`):
  - `type Input struct { Repo, Requirement string; Files []File; Prior *plandoc.Doc; Answers []plandoc.Answer; Round int; Selection string }`, `type File struct{ Path, Content string }`, `type Usage struct{ InputTokens, OutputTokens int64 }`
  - `type Planner interface { Mode() string; Plan(ctx context.Context, in Input) (plandoc.Doc, Usage, error) }`
  - `func NewAPIPlanner(c Doer) Planner` where `type Doer interface { Do(ctx context.Context, op string, args any) (json.RawMessage, *broker.OpError) }` (`*broker.Client` 만족) — `Mode()=="api"`; 응답을 `plandoc.ParseAIOutput(…, in.Prior, sentPaths)`로 재검증; `*broker.OpError`는 그대로 호출자에게 돌려준다(오류 코드 변환은 API 계층).
- [ ] **Step 1: 시험**: `TestAPIPlannerSendsPriorAndAnswersAndRevalidates`(가짜 Doer가 받은 인자에 prior·answers·files가 있고, 응답에 알 수 없는 id가 있으면 오류), `TestAPIPlannerPassesBrokerErrorCode`, `TestPlannerInterfaceIsSwappable`(다른 가짜 Planner로 같은 호출 경로 사용).
- [ ] **Step 2: 실패 확인**: `go test ./internal/orch/plan -run Planner -count=1`
- [ ] **Step 3: 구현**: 인자는 `map[string]any`(refinePlan과 같은 방식), 요청 크기는 `broker.Encode("plan", args)`로 `broker.MaxRequestBytes` 확인.
- [ ] **Step 4: 통과 확인**: 같은 명령.
- [ ] **Step 5: 커밋**: `git commit -m "orchd: Planner interface and API planner over the broker plan op"`

---

### Task 5: orchd API — `/api/v1/plans…`

**Files:**
- Create: `internal/orch/api/plans.go`, `internal/orch/api/plans_test.go`
- Modify: `internal/orch/api/v1.go` (라우트), `internal/orch/api/refine.go` (선택 검증 헬퍼 추출: `func (h *handler) heldSelection(ctx, actor, repoInput, selectionID, text string) (refine.Selection, []plan.File, map[string]bool, error)` — refinePlan의 검증 블록을 옮기고 refinePlan이 이를 부른다. 동작 불변), `internal/orch/api/api.go` (`handler`에 `planner plan.Planner`, `planWriteLimit *actorLimiter`, 시작 시 `SweepStaleDrafting`)
- Modify: 경로 고정 시험(`v1`의 라우트 목록을 고정하는 기존 시험이 있으면 새 라우트를 추가)

**Interfaces:**
- 라우트(모두 `requireWrite` 아닌 것은 읽기):
  - `GET /plans`, `GET /plans/{id}`(계획서 + 조각 + 사건 요약)
  - `POST /plans` `{project, text, selection_id}` → 계획서 생성 + 첫 초안(상태 `drafting`→`reviewing`, 실패 시 `draft_failed`)
  - `POST /plans/{id}/round` `{selection_id, edits: {items:[{id,title?,description?,checked?,comment?}], questions:[{id,answer}], slices:[…전체 조각 편집], note}}` → 사용자 수정 적용(`Edited=true`) 후 AI 재작성(`reviewing→drafting→reviewing`, 라운드 +1, 최대 6)
  - `PUT /plans/{id}/doc` `{edits…}` → AI 호출 없이 사용자 수정만 저장(`reviewing`에서만)
  - `POST /plans/{id}/approve` → 조각 검증(`TopoOrder`)·`ApprovalHash`·`approved_hash`·`approved_by` 기록(`reviewing→approved`), 조각 행 저장(`large` 표시)
  - `POST /plans/{id}/unapprove`(`approved→reviewing`), `POST /plans/{id}/cancel`
  - `GET /plans/{id}/slices/{sid}/instruction` → 최종 문장(읽기 전용, `AssembleInstruction`)
- 정책: 종류 `plan`이 허용 목록에 없으면 모든 쓰기 라우트와 목록은 `403 plan_disabled`("계획 기능이 꺼져 있습니다")를 돌려주고 `GET /plans`는 `{"enabled":false}`를 돌려준다.
- 오류 코드(고정 문장): `plan_disabled`, `plan_not_found`(404), `plan_state`(409, 현재 상태에서 불가), `plan_round_limit`(409), `plan_cap`(409), `bad_plan`(502, AI 응답 불량; 라운드 소비 안 함), 그 밖은 refine의 `brokerError` 변환 재사용.
- 원장: `plan` 이벤트 `{actor, plan, from, to, round, input_tokens, output_tokens, ok}` (내용 없음).

- [ ] **Step 1: 시험**: `TestPlansDisabledByPolicy`, `TestPlanCreateAndFirstDraft`(가짜 Planner가 문서를 돌려주면 `reviewing`, DB에 doc·round 0), `TestPlanFirstDraftFailureIsDraftFailed`, `TestPlanRoundAppliesUserEditsAndRestoresEdited`(사용자가 항목 제목을 고친 뒤 AI가 되돌려도 사용자 값 유지), `TestPlanRoundSecondTabIsRefusedAndCostsOnce`(동시 두 라운드: 한 쪽 `plan_state`, Planner 호출 1회), `TestPlanRoundFailureKeepsRoundAndReturnsToReviewing`, `TestPlanRoundLimit`(7번째 `plan_round_limit`), `TestPlanApproveFreezesHashAndRejectsLaterEdit`(승인 뒤 `PUT`/`round`는 `plan_state`, unapprove 뒤 가능, 해시가 바뀜), `TestPlanApproveRejectsCycleAndMarksLarge`, `TestPlanOwnerIsolation404`, `TestPlanWriteRoutesNeedCSRFAndRateLimit`, `TestPlanStaleDraftingSweptOnGet`, `TestPlanInstructionEndpointIsDeterministic`, `TestPlanLedgerEventHasNoContent`, `TestRefinePlanUnchangedAfterHelperExtraction`(기존 refine 시험 전체).
- [ ] **Step 2: 실패 확인**: `go test ./internal/orch/api -run 'Plan' -count=1`
- [ ] **Step 3: 구현** — 핸들러는 `refine.go`·챗봇 핸들러와 같은 구조(본문 디코드 도우미 `decodeRefineBody`, `writeErr`, `store.ActorFrom`). AI 호출은 `context.WithoutCancel`(브라우저가 닫혀도 호출·기록이 끝나게, refinePlan과 같다)이고 시간당 한도 환불 규칙도 refinePlan과 같다. 상태 전이는 모두 `store.TransitionPlan`의 조건부 갱신으로 하고, `drafting` 진입이 곧 라운드 잠금이다.
- [ ] **Step 4: 통과 확인**: 위 명령 + `go test -race ./internal/orch/api -count=1`(약 380초, 백그라운드로).
- [ ] **Step 5: 커밋**: `git commit -m "api: /plans (create, rounds, edit, approve, cancel, instruction preview)"`

---

### Task 6: 정책 — `plan` 종류와 `plan_ai_mode`

**Files:**
- Modify: `internal/orch/policy/policy.go` (`KnownKinds`에 `"plan"` 추가, `plan_ai_mode` 키와 `Policy.PlanAIMode() string`, 기본 `api`, 허용 값은 P1에서 `api`만), `internal/orch/policy/policy_test.go`, `GET /policy` 뷰(`internal/orch/api`의 정책 응답)에 `plan: {enabled, mode}` 노출, `cmd/orchd`(정책 주입)

- [ ] **Step 1: 시험**: `TestPolicyPlanKindKnown`(허용 목록에 `plan`이 있으면 로드 성공), `TestPolicyPlanAIModeDefaultsToAPI`, `TestPolicyPlanAIModeRejectsOthersInP1`(`claude`/`codex`/`x` 로드 오류), `TestPolicyViewReportsPlan`, 기존 정책 시험 전체 통과(하드 바닥이 `plan`을 거부하지 않음 확인).
- [ ] **Step 2: 실패 확인**: `go test ./internal/orch/policy -count=1`
- [ ] **Step 3: 구현**: 정책 해시(`canonicalHash`)에 새 키가 들어가도 기존 정책 파일(키 없음)의 해시는 **변하지 않아야** 한다(키가 없을 때는 정규화 JSON에 넣지 않는다). 이 불변을 시험으로 고정(`TestPolicyHashUnchangedWithoutPlanKeys`: 기존 픽스처 정책의 해시 값 비교).
- [ ] **Step 4: 통과 확인**: 같은 명령 + `go build ./...`
- [ ] **Step 5: 커밋**: `git commit -m "policy: plan kind and plan_ai_mode (api only)"`

---

### Task 7: 웹 — 계획 화면

**Files:**
- Create: `internal/orch/web/static/views/plans.js` (목록 + 새 계획), `internal/orch/web/static/views/planview.js` (계획서 상세·대화·승인), `internal/orch/web/test/plans.test.js`, `internal/orch/web/test/planview.test.js`
- Modify: `internal/orch/web/static/router.js`(`#/tasks/plans`, `#/tasks/plans/new`, `#/tasks/plans/<id>` → 이름 `plans`, `plans-new`, `plan-doc`; 모두 `navItem`이 작업 메뉴를 강조), `internal/orch/web/static/app.js`(`VIEW_MODULES`에 `'plans','planview'`), 작업 목록 화면의 `새 작업` 옆에 `계획서` 링크(`views/tasks.js`), 기존 라우터·내비 고정 시험(`router.test.js`, `ia_nav.test.js`)이 새 라우트를 알도록 갱신, `internal/orch/web/static/api.js`에 `plans*` 호출 도우미

**Interfaces:** 화면 계약은 `registerView(name, fn)`(`fn(ctx)`), 기존 `views/plan.js`(W2b 한 번짜리 계획 화면)는 **그대로 둔다**. 모든 문자열은 `el()`/`sanitize()`로만, 입력값은 value로(마크업·속성·링크 금지), `LIMITS`는 `plandoc` 상수와 같은 값을 쓴다.

- [ ] **Step 1: 시험 작성**: `plans.test.js` — `TestPlansListShowsStateAndProgress`, `TestPlansDisabledShowsOffNote`(`enabled:false`), `TestPlansNewRequiresPreviewBeforeCreate`(미리보기 호출 전 "계획서 만들기" 비활성, 미리보기 파일 목록 텍스트), `TestPlansNewSendsSelectionID`. `planview.test.js` — `TestPlanViewRendersHostileTextAsText`(제목·요청문에 `<img onerror>`·`javascript:`가 텍스트 노드로만), `TestPlanViewQuestionsAndEditsSentOnRound`(답·항목 수정이 `round` 본문에 담김), `TestPlanViewApproveShowsFinalSentencePerSlice`(조각마다 "최종 문장 보기"가 `instruction` 엔드포인트를 읽기 전용으로 표시), `TestPlanViewLargeSliceWarnsButAllowsApprove`, `TestPlanViewApprovedIsReadOnlyUntilUnapprove`, `TestPlanViewRoundCounterAndLimit`, `TestPlanViewLeaveGuardWhenUnsavedEdits`(`state.guard`), `TestPlanViewDraftingStateBlocksEdits`(`drafting`이면 입력 비활성·폴링). 라우터 시험: `parseRoute('#/tasks/plans/new')` 등과 `navItem`.
- [ ] **Step 2: 실패 확인**: `node --test internal/orch/web/test/plans.test.js`(하나씩)
- [ ] **Step 3: 구현** — 화면 구성은 설계서 §5.7의 스케치대로(목표 요약, 항목 체크리스트, 질문, 조각 목록, 다시 다듬기 n/6, 승인). `drafting`이면 2초 폴링으로 상태를 새로 읽는다(챗봇·작업 화면의 폴링 규칙 재사용). 한 줄 가이드 문구는 짧게(문서 51).
- [ ] **Step 4: 통과 확인**: 각 파일 + `go test ./internal/orch/web -count=1`(웹 시험 전체를 도는 Go 시험).
- [ ] **Step 5: 커밋**: `git commit -m "web: plans screens under #/tasks/plans (list, new, document view)"`

---

### Task 8: 문서·전체 검증

**Files:**
- Modify: `docs/10-OPERATIONS-orchestrator.md`(새 장: 계획서 기능 켜기·스키마 v11 반영·롤백·한도), `docs/71-DESIGN-plan-chain.md`(상태 줄에 P1 구현 반영)
- Create: `docs/73-RESULTS-plan-chain-p1.md`(결과·판정·서버 미검증 목록)

- [ ] **Step 1: 런북 작성**: 서버 반영 순서(백업 → broker → orchd, `plan` 정책 항목은 **별도 단계**로 켜기), 스키마 v11 롤백(코드만 되돌려도 테이블은 남아 안전, DB 복원은 불필요), 켜지 않아도 기존 기능에 영향 없음을 적는다.
- [ ] **Step 2: 전체 검증**: `go build ./... && go vet ./...`, `go test -race ./internal/broker/... ./internal/orch/... ./internal/plandoc/... ./cmd/...`(병렬 가능한 것은 백그라운드), `node --test`(웹 전체는 `go test ./internal/orch/web`), 공개 사본 일반화 규칙에 걸릴 이름 점검(`grep -rn 'sample-app\|example-group\|dev-macbook.local' internal/plandoc internal/orch/plan internal/orch/web/test/plan*.js`은 비어야 한다).
- [ ] **Step 3: 변이 점검**: (a) `MergeUserEdits`가 `Edited`를 무시하게 바꾸면 `TestMergeRestoresEditedAndDeleted`가, (b) `TransitionPlan`의 `WHERE state=?`를 빼면 `TestPlanTransitionIsConditional`·`TestPlanRoundSecondTabIsRefusedAndCostsOnce`가 실패하는지 확인하고 되돌린다.
- [ ] **Step 4: 결과 문서**: 통과한 시험, 변이 점검 결과, **서버에서 아직 안 본 것**(실제 OpenAI 계획서 품질, broker `plan` 연산 실호출, 마이그레이션 v11, 화면 실브라우저, 큰 저장소 컨텍스트) 목록을 적는다.
- [ ] **Step 5: 커밋**: `git commit -m "docs: plan P1 runbook and results"`

---

## 범위 밖 (이 계획이 하지 않는 것)

체인 실행·`pr_state`·`plan_chain` 정책·DM(P2), 에이전트 방식 Planner(P3), 차수·병렬, 새 프로젝트 생성, 서버 반영(별도 허락으로 런북 순서대로), 공개 저장소 게시.

## 의존 순서

T1 → T2 → (T3, T4 병행 가능, T4는 T2 필요) → T5(T1·T2·T4·T6의 정책 읽기 필요: **T6을 T5보다 먼저** 하면 시험이 쉽다) → T7 → T8. 따라서 실행 순서는 **T1, T2, T6, T3, T4, T5, T7, T8**.
