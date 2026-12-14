# 계획서 체인 실행(P2) 구현 계획

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 승인된 계획서(`approved`)를 사용자가 "시작"하면, orchd가 조각을 **한 번에 하나씩 일반 작업으로 제출**하고 PR이 **병합될 때까지** 기다렸다가 다음 조각으로 넘어가며, 멈춰야 할 때(실패·닫힘·대기 초과·정책 끔) 정지하고 DM으로 알리는 체인 실행기를 만든다. 체인은 **병합하지 않는다**(병합은 기존 B3 `merge_pr`와 사람).

**Architecture:** 실행기는 orchd 안의 주기 루프(메모리 상태 없음, 상태는 SQLite의 `plans`/`plan_slices`)다. 판단은 순수 함수(`plan.Decide`)로 분리해 표로 시험하고, 부수효과(작업 제출·복제본 동기화·PR 상태 조회·원장·DM)는 얇은 어댑터가 한다. 작업 생성과 조각 갱신은 **한 트랜잭션**이라 `submitting`이 크래시로 남지 않는다. PR 병합 감지는 broker의 새 읽기 전용 연산 `pr_state`가 기준이다.

**Tech Stack:** Go(orchd, broker, SQLite `modernc`), 정책 YAML, 바닐라 JS 웹(`node --test`), Python(`infra/orch-notify` feed·poller, `python3 -I -m unittest`).

**Spec:** `docs/71-DESIGN-plan-chain.md` §5.1 전이 표, §5.5 체인 실행기, §5.8 알림, §6 P2. P1 결과는 `docs/73-RESULTS-plan-chain-p1.md`. 이 계획은 P2만 구현한다. P3(에이전트 방식 Planner), 차수(④), 병렬(③)은 제외.

## Global Constraints

- 체인은 **제출과 읽기만** 한다. 병합·PR 닫기·브랜치 쓰기는 하지 않는다. broker 새 연산은 읽기 전용 `pr_state` 하나뿐(허용 목록 `GET repos/{o}/{r}/pulls/{n}`는 이미 있음, `internal/broker/githubapi.go`).
- 체인 제출의 주체(actor)는 `system:plan`(`store.NormalizeActor` 형식). 제출은 기존 `submitInternal` 검증(`admitSubmit`: class 목록·허용 저장소·base 해석·삭제 가드)과 큐 상한(`CreateTaskLimited` 규칙)을 **그대로** 지난다.
- 정책 허용 목록 종류 `plan_chain`이 있어야 새 조각이 나간다(기본 없음 = 꺼짐, P-D7). 프로젝트별 스위치는 만들지 않는다. 꺼지면 `running` 계획서는 다음 평가에서 `paused(policy_off)`; 이미 제출된 작업은 그대로 진행한다.
- 제한: 계획서당 동시 진행 조각 **1개**, 프로젝트당 `running` 계획서 **1개**(시작 때 DB 조건부 갱신으로 보장), 조각당 재시도 **3회**(`planSliceAttemptsMax`).
- 상수: 평가 주기 `planEvalInterval = 20s`, PR 조회 간격 `planPRCheckInterval = 60s`, 병합 대기 상한 `planMergeWaitMax = 24h`, 큐 막힘 상한 `planQueueBlockedMax = 30m`.
- DM은 **멈출 때(`paused`)와 끝날 때(`done`)만** 보낸다. 문장은 고정 문장, 계획서·조각 내용·PR 본문·오류 글을 넣지 않는다(번호·저장소 이름·이유 코드만). `merge_on_pass`가 꺼진 프로젝트의 정상 대기는 알리지 않고 `stalled`만 알린다.
- 원장 `plan` 이벤트에는 주체·계획서 id·상태 전이·조각 id·작업 번호·이유 코드만 쓴다(내용 없음).
- 반영 순서(이 계획은 **실행하지 않는다**, 사용자 승인 필요): broker(`pr_state`) → poller(DM `plan` 문장) → orchd. 정책 `plan_chain`은 맨 마지막에 켠다.
- 일반화 대상 이름(`sample-app`, `example-group`, `dev-macbook.local`, 사용자 식별자, 토큰 끝자리)을 시험·문서에 쓰지 않는다.
- 웹 JS 시험은 `node --test <파일>` 하나씩, 전체는 `go test ./internal/orch/web`. Go는 `-race`로 `orch/api`, `orch/store`, `orch/plan`, `broker`를 돈다.

## Review Focus

- 같은 조각이 **두 번 제출**되면 PR이 둘 생긴다(평가 겹침, 재시작 중 평가, 두 사람이 동시에 "시작/재시도") → 조각 `waiting→submitted`와 작업 INSERT가 한 트랜잭션이고 조건부라 한 쪽만 통과해야 한다(T1·T4).
- **프로젝트에 이미 `running` 계획서가 있는데 두 번째를 시작** → 거부(T1).
- 사람이 PR을 **병합 없이 닫으면** 무한 대기가 아니라 `paused(pr_closed)`(T3·T4).
- **자동 수정이 후속 작업을 만들면** 체인이 원 작업의 `failed`를 보고 잘못 멈추면 안 된다 → 후속 작업을 따라간다(T4).
- **복제본이 `diverged`·`dirty`** 이거나 동기화가 실패하면 제출하지 않고 정지한다(T4).
- **재시작·정책 끔·정책 다시 켬**에서 상태가 어긋나지 않는다(T4). 정책을 끈 채 재개하려 하면 거부(T5).
- 의존 조각을 **건너뛰기**하면 그 조각에 의존하는 조각이 영영 `waiting`이 된다 → 거부하거나 의존 조각도 함께 건너뛰도록 확인(T5).
- `merge_on_pass`가 꺼진 프로젝트에서 사람이 병합해 주기를 기다리는 동안 DM이 쏟아지면 안 된다(T6).
- 마지막 조각이 건너뛰기뿐이라 **병합된 조각이 0개**인데 `done`이 되면 안 된다(T3).

---

### Task 1: 저장소 — 시작·진행 상태의 원자적 갱신

스키마 변경 없음(v11의 `plans.paused_*`, `merge_wait_since`, `plan_slices.task_id/pr_iid/attempts/last_pr_check_at/state`로 충분). 새 스키마가 필요해 보이면 구현자가 멈추고 원장에 Ruling으로 남긴다.

**Files:**
- Modify: `internal/orch/store/plans.go`, `internal/orch/store/store.go`(`CreateTaskLimited`의 트랜잭션 본문을 `createTaskTx(ctx, tx, t, perActor, total)`로 분리, 동작 불변)
- Test: `internal/orch/store/plans_chain_test.go`

**Interfaces:**
- Produces:
  - `func (s *Store) StartPlan(ctx, owner, id string) error` — `approved→running`을 **한 트랜잭션**으로: 같은 `project`의 `running` 계획서가 있으면 `ErrPlanProjectBusy`. 승인 해시·슬라이스 행이 있어야 한다(없으면 `ErrStateMismatch`).
  - `func (s *Store) SubmitSliceTask(ctx, planID, sliceID string, t Task, perActor, total int) (taskID int64, err error)` — 한 트랜잭션: 조각이 `waiting`이고 계획서가 `running`일 때만 작업 INSERT(`createTaskTx`) + 조각 `state='submitted'`, `task_id`, `attempts+1`. 조건 불일치는 `ErrStateMismatch`, 큐 상한은 `ErrQueueFull`/`ErrQueueFullTotal` 그대로(롤백, 조각 불변).
  - `func (s *Store) ChainPlans(ctx) ([]Plan, error)` — `state='running'` 전체(소유자 무관, 실행기용).
  - `func (s *Store) SetSliceState(ctx, planID, sliceID, from, to string, mut func(*PlanSlice)) error` — 조건부(`WHERE state=from`) 단일 조각 갱신(`pr_iid`, `task_id`, `last_pr_check_at`, `attempts` 변경 포함).
  - `func (s *Store) PausePlan(ctx, owner, id, reason, kind string) error` / `ResumePlan(ctx, owner, id string) error`(`paused→running`, 이유 비움, `merge_wait_since` 재설정) / `FinishPlan(ctx, owner, id string) error`(`running→done`, 병합된 조각 ≥1 조건 포함).
  - 오류: `ErrPlanProjectBusy`. 상수: `PausedFailure="failure"`, `PausedHumanWait="human_wait"`, `PausedCapWait="cap_wait"`, `PausedStalled="stalled"`, `PausedPolicyOff="policy_off"`, `PausedQueueBlocked="queue_blocked"`, `PausedUser="user"`, 조각 상태 `SliceWaiting/Submitted/WaitingMerge/Merged/Skipped/Failed/Cancelled`.

- [ ] **Step 1: 실패하는 시험을 쓴다** — `TestStartPlanRefusesSecondRunningPlanOfSameProject`, `TestStartPlanRequiresApprovedState`, `TestSubmitSliceTaskIsOneTransaction`(작업 행과 조각 행이 함께 생기거나 함께 없음; 큐 상한 거부 시 조각이 `waiting`으로 남고 `attempts` 불변), `TestSubmitSliceTaskTwiceCreatesOneTask`(같은 조각에 순차 두 번 → 두 번째는 `ErrStateMismatch`, 작업 1개), `TestSubmitSliceTaskConcurrentCreatesOneTask`(고루틴 8개), `TestFinishPlanNeedsOneMergedSlice`, `TestSetSliceStateIsConditional`.
- [ ] **Step 2: 실행해 실패 확인** — `go test ./internal/orch/store -run 'StartPlan|SubmitSliceTask|FinishPlan|SetSliceState' -v` / Expected: 컴파일 실패(미정의) 후, 스텁을 두면 시험이 실패.
- [ ] **Step 3: 구현** — 모든 갱신은 `WHERE state=?` 조건부, 트랜잭션은 기존 `_txlock=immediate`에 의존. `createTaskTx` 분리 뒤 `go test ./internal/orch/store`가 기존대로 통과해야 한다.
- [ ] **Step 4: 통과 확인** — `go test -race ./internal/orch/store -count=1` / Expected: ok.
- [ ] **Step 5: 변이 확인(기록용)** — `SubmitSliceTask`의 `state='waiting'` 조건을 지우면 `TestSubmitSliceTaskConcurrentCreatesOneTask`가 실패함을 확인하고 되돌린다.
- [ ] **Step 6: Commit** — `git commit -m "plan chain: store start/submit/finish are atomic"`

---

### Task 2: broker 읽기 연산 `pr_state`

**Files:**
- Modify: `internal/broker/githubapi.go`(`PRState`), `internal/broker/server.go`(연산 등록·타임아웃), `internal/orch/broker/client.go`(타임아웃 표·`PRState` 메서드)
- Create: `internal/broker/pr_state.go`
- Test: `internal/broker/pr_state_test.go`, 기존 연산 목록을 고정한 시험(연산 이름 목록, 허용 목록 행 시험)에 `pr_state` 추가

**Interfaces:**
- Produces (broker): 연산 `pr_state` 인자 `{"repo": string, "pr": int64}`(필드 고정, 알 수 없는 키 거부, `pr` 1..999999999) → `{"state": "open"|"merged"|"closed"}`. 오류는 기존 고정 코드만(`bad_request`, `not_found`, `unavailable`, …). GitHub 응답의 본문·제목·오류 글을 내보내지 않는다.
- Produces (orchd 클라이언트): `func (c *Client) PRState(ctx, repo string, pr int64) (state string, oerr *OpError)`; 타임아웃 `pr_state` 15s.
- Consumes: 기존 `PRMerged`와 같은 GET `pulls/{n}` 호출(`state`, `merged`, `number` 필드 검증 — `number`가 요청과 같아야 함, `merged==true`면 `merged`, 아니면 `state=="closed"`면 `closed`, `"open"`이면 `open`).

- [ ] **Step 1: 시험** — `TestPRStateReportsOpenMergedClosed`(가짜 GitHub 서버 3응답), `TestPRStateRefusesMismatchedNumber`, `TestPRStateRefusesUnknownArgKeys`, `TestPRStateRefusesRepoNotLinkedToGitHub`(레지스트리에 없는/GitHub 아님 → 고정 코드), `TestPRStateLeaksNothingFromGitHubBody`(응답에 비밀처럼 보이는 문자열을 넣어도 결과에 없음), `TestPRStateDoesNotCountAsMergeAttempt`(`merge_pr` 하루 카운터 불변).
- [ ] **Step 2: 실패 확인** — `go test ./internal/broker -run PRState -v` / Expected: FAIL(연산 없음).
- [ ] **Step 3: 구현** — `merge_pr` 핸들러의 프로젝트 조회·GitHub 연결 검사를 재사용하되 스위치(`merge_on_pass`)는 요구하지 **않는다**(읽기 전용이므로). 이 선택을 코드 주석에 쓴다.
- [ ] **Step 4: 통과** — `go test -race ./internal/broker/... ./internal/orch/broker/... -count=1` / Expected: ok.
- [ ] **Step 5: Commit** — `git commit -m "broker: read-only pr_state operation"`

---

### Task 3: 순수 판단 `plan.Decide`

**Files:**
- Create: `internal/orch/plan/chain.go`, `internal/orch/plan/chain_test.go`

**Interfaces:**
- Produces:
  ```go
  type SliceView struct{ ID, State string; TaskID int64; PRIID int64; Attempts int; DependsOn []string; LastPRCheck time.Time }
  type TaskView struct{ State store.State; MRState string; MRIID int64; Exists bool }
  type Facts struct {
      Now time.Time; PolicyOn bool; MergeWaitSince time.Time
      Slices []SliceView; Task map[int64]TaskView   // 작업 번호 → 현재 상태(후속 작업을 따라간 뒤의 번호)
      PRState map[int64]string                         // PR 번호 → open|merged|closed (조회했을 때만 존재)
      BlockedSince time.Time                           // 큐 막힘이 시작된 때(없으면 zero)
  }
  type Action struct{ Kind ActionKind; Slice string; PRIID int64; Reason, PausedKind string }
  // Kind: Noop | Submit | RecordPR | MarkMerged | Pause | Finish | NeedPRCheck
  func Decide(f Facts) Action
  ```
  한 번 호출에 **행동 하나**만 돌려준다(실행기가 적용 후 다시 평가).
- 규칙(설계 §5.5): 정책 꺼짐 → `Pause(policy_off, policy_off)`. 진행 조각이 있으면(`submitted`/`waiting_merge`) 순차 규칙으로 새 제출 없음. `submitted`: 작업 `done`+`MRState=created` → `RecordPR(iid)`; `done`인데 PR 없음 → `Pause(no_pr, failure)`; `failed|needs_approval|cancelled|error` → `Pause(<state>, failure)`; 작업 아직 진행 중 → `Noop`. `waiting_merge`: PR 조회 필요(마지막 조회 후 60s 경과) → `NeedPRCheck`; `merged` → `MarkMerged`; `closed` → `Pause(pr_closed, human_wait)`; 대기가 24h 초과 → `Pause(stalled, stalled)`. 진행 조각이 없을 때: 의존이 모두 `merged`인 첫 `waiting` 조각 → `Submit`; 남은 조각이 없고 병합 ≥1 → `Finish`; 의존이 `failed`/`skipped`뿐이라 진행 불가 → `Pause(blocked_dependency, failure)`.

- [ ] **Step 1: 표 시험을 먼저 쓴다** — `TestDecideTable`(위 규칙 각 행 1건 이상, 입력 `Facts`와 기대 `Action`을 표로), `TestDecideSubmitsOnlyOneSliceAtATime`, `TestDecideRespectsDependencyOrder`, `TestDecideNeverFinishesWithZeroMerged`, `TestDecidePolicyOffBeatsEverything`, `TestDecideStalledAfter24h`, `TestDecideDoesNotSubmitWhileDependencySkipped`.
- [ ] **Step 2: 실패 확인** — `go test ./internal/orch/plan -run Decide -v` / Expected: FAIL.
- [ ] **Step 3: 구현** — I/O 없는 순수 함수. 시간은 `Facts.Now`만 쓴다.
- [ ] **Step 4: 통과** — `go test -race ./internal/orch/plan -count=1` / Expected: ok.
- [ ] **Step 5: Commit** — `git commit -m "plan chain: pure decision table"`

---

### Task 4: 실행기 루프(orchd)

**Files:**
- Create: `internal/orch/api/chain.go`, `internal/orch/api/chain_test.go`
- Modify: `internal/orch/api/daemon.go`(`Run`에 `chainLoop` 고루틴 추가, 종료 시 `wg`로 기다림), `internal/orch/api/internal_submit.go`(필요 시 `system:plan` 주체용 호출 경로만 추가, 검증 로직은 복제 금지), `internal/orch/policy/policy.go`(`KnownKinds`에 `plan_chain` 추가), `cmd/orchd/main.go`(어댑터 배선)

**Interfaces:**
- Consumes: T1 store 메서드, T2 `Client.PRState`, T3 `plan.Decide`, 기존 `h.submitInternal(ctx, store.Task)`(코드는 id 또는 고정 코드), `h.syncRepoPath/runSync`(`repo_sync.go`), `policy().Allows("plan_chain")`에 해당하는 기존 허용 목록 조회, 자동 수정 후속 작업 조회.
- Produces:
  ```go
  type chainDeps interface {
      PRState(ctx context.Context, repo string, pr int64) (string, error) // broker 어댑터
      SyncRepo(ctx context.Context, repo string) (status string)          // "updated|current|diverged|dirty|failed|..."
      Successor(taskID int64) (int64, bool)                               // 자동 수정이 만든 후속 작업(없으면 false)
      Ledger(kind string, fields map[string]any)                          // 원장 plan 이벤트(내용 없음)
  }
  func (d *Daemon) chainTick(ctx context.Context) // 한 번 평가: ChainPlans 순회, 계획서마다 Decide→적용을 행동이 Noop일 때까지(최대 4회)
  ```
- 적용 규칙: `Submit` → 먼저 `SyncRepo`(`updated|current`만 통과, 나머지는 `Pause(sync_<status>, failure)`) → 조각 지시문 조립(`AssembleInstruction`; 지금까지 병합된 조각 제목 목록 포함) → `store.SubmitSliceTask`(주체 `system:plan`, 멱등 키 `plan:<id>:<slice>:<attempt>`는 원장 상관용). 큐 상한 거부는 **정지 없이** `BlockedSince`를 기록하고 다음 평가에서 재시도, 30분이 넘으면 `Pause(queue_blocked, queue_blocked)`. `RecordPR` → 조각 `waiting_merge` + `pr_iid` + `merge_wait_since`. `NeedPRCheck` → `PRState` 호출 후 `last_pr_check_at` 갱신(조회 실패는 상태 불변, 다음 평가에서 재시도). 작업이 `failed`이고 `Successor`가 있으면 조각 `task_id`를 후속으로 옮기고 정지하지 않는다.
- 시작 때 이어받기: 상태는 전부 DB이므로 별도 복구 코드 없이 첫 `chainTick`이 이어간다.

- [ ] **Step 1: 시험(가짜 의존성·실제 SQLite)** — `TestChainSubmitsFirstSliceAfterSync`, `TestChainRunsSlicesInOrderAndFinishes`(3조각 직선 의존; 작업 `done`+PR → 가짜 `PRState` merged → 다음 조각 → 마지막 병합 뒤 `done`), `TestChainPausesWhenSyncDiverged`·`...Dirty`·`...Failed`(작업이 만들어지지 않음), `TestChainPausesOnTaskFailedWithoutSuccessor`, `TestChainFollowsAutoReviseSuccessor`(실패한 원 작업 → 후속 작업 `done`+PR → 정지 없이 이어감), `TestChainPausesWhenPRClosedUnmerged`, `TestChainQueueFullRetriesThenPausesAfter30m`(가짜 시계), `TestChainPolicyOffPausesAndLeavesSubmittedTaskAlone`, `TestChainRestartResumesWaitingMerge`(새 `Daemon`으로 같은 DB에서 이어감), `TestChainTwoTicksConcurrentlyCreateOneTask`, `TestChainWritesLedgerWithoutContent`(원장 줄에 지시문·제목 문자열이 없음).
- [ ] **Step 2: 실패 확인** — `go test ./internal/orch/api -run Chain -v` / Expected: FAIL(미정의).
- [ ] **Step 3: 구현** — `chainLoop`는 `planEvalInterval`마다 `chainTick`을 돌리고 `ctx` 취소로 끝난다. 한 평가의 외부 호출(sync·broker)은 각각 타임아웃을 건다. 후속 작업 조회(`Successor`)는 `steps` 패키지의 자동 수정 연결 파일(`AutoPath`/`loadAuto`)에서 **부모→자식 역방향**이 필요하다. 역방향 색인이 없으면 보고 디렉터리를 한 번 훑는 방식 또는 부모 링크를 읽는 작은 색인을 `steps`에 추가하고(시험 포함), 원장에 Ruling으로 기록한다. 어느 쪽도 어려우면 안전한 기본(`Successor` 없음 = `failed`는 정지)으로 두고 결과 문서에 한계로 적는다.
- [ ] **Step 4: 통과** — `go test -race ./internal/orch/api -run Chain -count=1`, 이어서 `go test -race ./internal/orch/... ./internal/broker/... ./cmd/... -count=1` / Expected: ok(기존 시험 불변).
- [ ] **Step 5: Commit** — `git commit -m "plan chain: executor loop in orchd"`

---

### Task 5: 사용자 조작 API와 전이표

**Files:**
- Modify: `internal/orch/api/plans.go`, `internal/orch/api/v1.go`(경로 등록), `internal/orch/plan/state.go`(필요 시), 조회 응답(`GET /plans/{id}`)에 진행 정보 추가
- Test: `internal/orch/api/plans_chain_test.go`

**Interfaces:**
- Produces(모두 `requireWrite`, 주체별 `PlanWritePerActorMinute`): `POST /api/v1/plans/{id}/start`(`approved→running`; 정책 `plan_chain` 꺼짐 → `409 plan_chain_disabled`, 같은 프로젝트에 이미 `running` → `409 plan_project_busy`), `.../pause`(`running→paused(user)`), `.../resume`(`paused→running`; 정책 꺼짐이면 거부; 사유가 `policy_off`/`stalled`/`pr_closed`가 아니면 먼저 조각 조치 필요), `.../slices/{sid}/retry`(조각 `failed|waiting` 등 → `waiting`, `attempts<3`, 초과면 `409 attempts_exhausted`), `.../slices/{sid}/skip`(`confirm_dependents` 불리언이 없는데 의존 조각이 있으면 `409 has_dependents`; 있으면 의존 조각도 함께 `skipped`), 기존 `unapprove`·`cancel`을 `paused`/`running`에도 허용(`cancel`은 제출된 작업을 취소하지 않고 조각만 `cancelled`).
- 조회 응답에 추가: 계획서 `paused_reason`, `paused_kind`, `merge_wait_since`; 조각별 `state`, `task_id`, `pr_iid`, `attempts`. PR 주소 문자열은 넣지 않는다(번호만).
- 사람이 `paused`에서 **수정**하면(`paused→reviewing`) 아직 제출되지 않은 조각만 바뀌고, 이미 제출·병합된 조각 행은 유지한다는 규칙을 시험으로 고정한다(승인 해시는 재승인 때 새로 계산).

- [ ] **Step 1: 시험** — `TestStartRefusedWhenPolicyOff`, `TestStartRefusedWhenProjectBusy`, `TestStartOnlyFromApproved`, `TestPauseThenResumeContinues`, `TestResumeRefusedWhilePolicyOff`, `TestRetryRaisesAttemptsAndStopsAtThree`, `TestSkipWithDependentsNeedsConfirmation`, `TestSkipLastLiveSliceWithZeroMergedDoesNotFinish`, `TestOtherUsersPlanIs404ForChainEndpoints`, `TestChainEndpointsNeedCSRF`, `TestEditWhilePausedKeepsSubmittedSlices`.
- [ ] **Step 2: 실패 확인** — `go test ./internal/orch/api -run 'Start|Resume|Retry|Skip|Pause' -v` / Expected: FAIL.
- [ ] **Step 3: 구현** — 모든 전이는 T1 조건부 store 메서드와 `plan.CanTransition`을 지난다. 오류 코드는 고정 한국어 문장.
- [ ] **Step 4: 통과** — `go test -race ./internal/orch/api -count=1` / Expected: ok.
- [ ] **Step 5: Commit** — `git commit -m "plan chain: start/pause/resume/retry/skip API"`

---

### Task 6: 알림 — 원장 `plan` 이벤트, feed, poller

**Files:**
- Modify: `infra/orch-notify/feed.py`(`TYPES`에 `plan` 추가), `infra/orch-notify/poller.py`(`render`, `event_key`에 `plan`), `infra/orch-notify/test_feed.py`, `infra/orch-notify/test_poller.py`, `infra/orch-notify/README.md`; Go 쪽은 T4의 `Ledger` 어댑터가 `plan` 이벤트(`payload: {plan: "p_…", code: "paused|done", reason, slice}`)를 쓰는지 시험(`internal/orch/api/chain_test.go`)
- 고정 문장(poller): `paused` → `[orch] {repo} 계획서 {plan}: 체인이 멈췄습니다(사유 코드 {reason}). 콘솔에서 확인해 주세요.`, `done` → `[orch] {repo} 계획서 {plan}: 모든 조각이 병합되어 끝났습니다.` 사유 코드는 허용 목록(`failed|needs_approval|cancelled|error|pr_closed|stalled|policy_off|queue_blocked|no_pr|blocked_dependency|sync_diverged|sync_dirty|sync_failed|user`)에 있을 때만 렌더하고 아니면 이벤트를 버린다.

**Interfaces:**
- feed 줄: `{"ts","type":"plan","plan":"p_<16 hex>","code":"paused|done","reason":"<코드>","repo":"<마지막 폴더명>"}` — 계획서 id 형식 `^p_[0-9a-f]{16}$` 검증, 그 외 필드는 버린다. 기존 `auto_*` 이벤트 처리는 불변(`event_key` 기존 형식 유지).

- [ ] **Step 1: 시험** — `test_feed.py`: plan 이벤트 수집, 잘못된 id·알 수 없는 코드·제목/지시문이 섞인 payload는 출력되지 않음. `test_poller.py`: 고정 문장 두 개, 허용 목록 밖 reason은 드롭, 첫 실행 시 보내지 않고 기록만(기존 규칙), 기존 auto_revise/auto_merge 문장 불변.
- [ ] **Step 2: 실패 확인** — `cd infra/orch-notify && python3 -I -m unittest` / Expected: 새 시험만 FAIL.
- [ ] **Step 3: 구현** — 위 인터페이스대로. 모르는 `type`을 받은 구 poller가 이벤트를 **버리고 죽지 않는지**(반영 순서가 poller 먼저이므로 반대 방향은 문제없음) 확인하는 시험을 하나 둔다.
- [ ] **Step 4: 통과** — `python3 -I -m unittest` / Expected: OK. Go: `go test ./internal/orch/api -run ChainLedger -count=1`.
- [ ] **Step 5: Commit** — `git commit -m "plan chain: DM event type plan (poller first)"`

---

### Task 7: 웹 콘솔 — 진행·정지·조작

**Files:**
- Modify: `internal/orch/web/static/views/planview.js`, `internal/orch/web/static/views/plans.js`(목록의 진행 n/m·상태 칩), `internal/orch/web/static/api.js`(호출 추가), 홈 카드 "멈춘 계획서"(`views/` 중 홈 카드 구현 파일, 문서 66과 같은 방식), `internal/orch/web/test/fake-ctx.js`(새 경로 응답)
- Test: `internal/orch/web/test/planview.test.js`, `plans.test.js`, 홈 카드 시험

**Interfaces:**
- Consumes: T5 응답 필드(조각 `state/task_id/pr_iid/attempts`, 계획서 `paused_reason/paused_kind/merge_wait_since`).
- Produces: 승인 후 영역 — 조각 줄 `1 ✔ 병합됨 #72 · 2 ▶ 작업 #160 · 3 대기`(작업·PR 번호는 기존 작업 화면 링크, 텍스트 노드만), `paused`일 때 사유 문장(고정 표: `human_wait`→"사람 확인 대기", `cap_wait`→"자동 병합 상한 대기", `stalled`→"24시간 넘게 대기", `policy_off`→"정책이 꺼짐", `failure`→"조각 실패", `queue_blocked`→"대기열이 가득 참", `user`→"사용자가 멈춤") + 버튼 **시작/일시정지/재개/재시도/건너뛰기/수정/취소**(상태·권한에 맞는 것만). 건너뛰기는 의존 조각이 있으면 확인 단계. `running`/`submitted`일 때 폴링 5초(숨겨진 탭이면 중지), 그 외 정지.

- [ ] **Step 1: 시험** — `TestPlanViewShowsProgressChips`, `TestPlanViewPausedShowsReasonAndRetrySkipEdit`, `TestPlanViewStartButtonOnlyWhenApproved`, `TestPlanViewSkipAsksConfirmationWhenDependentsExist`, `TestPlanViewRendersTaskTitlesAsText`(`<img onerror>` 같은 문자열이 DOM 요소가 되지 않음), `TestPlansListShowsProgress`, `TestHomeCardListsPausedPlansOnly`, `TestPlanViewPollsWhileRunningAndStopsWhenPaused`.
- [ ] **Step 2: 실패 확인** — `cd internal/orch/web && node --test test/planview.test.js` / Expected: 새 시험 FAIL.
- [ ] **Step 3: 구현** — 기존 `el()`·접근성 규칙(문서 51): 버튼은 `<button>`, 상태는 색만이 아니라 글자로도 표시, 긴 문구 금지.
- [ ] **Step 4: 통과** — `go test ./internal/orch/web -count=1` / Expected: ok(기존 views 시험의 링크 목록 시험 갱신 포함).
- [ ] **Step 5: Commit** — `git commit -m "plan chain: console progress and controls"`

---

### Task 8: 문서와 결과 기록

**Files:**
- Modify: `docs/10-OPERATIONS-orchestrator.md`(P2 장: 켜는 순서, 끄는 법, 정지 사유 표, 복구), `docs/71-DESIGN-plan-chain.md`(상태 줄), `docs/74-GUIDE-plan-console-trial.md`(체인 시험 단계는 "서버 반영 뒤"로 표시)
- Create: `docs/76-RESULTS-plan-chain-p2.md`(시험 결과·변이 확인·한계·서버 미반영 명시)

- [ ] **Step 1:** 운영 장에 **반영 순서**(broker → poller → orchd → 마지막에 정책 `plan_chain`), 롤백(정책 항목 제거만으로 새 조각 정지, 코드 롤백은 스키마 변경이 없어 안전), 정지 사유별 사람의 조치 표를 쓴다.
- [ ] **Step 2:** 전체 시험을 돌려 결과를 문서에 **실제 출력 기준**으로 적는다 — `go build ./... && go vet ./...`, `go test -race ./internal/broker/... ./internal/orch/... ./internal/plandoc/... ./cmd/... -count=1`, `cd infra/orch-notify && python3 -I -m unittest` / Expected: 모두 통과. 실패가 있으면 이름과 함께 그대로 적는다.
- [ ] **Step 3:** 금지 이름 점검 — `rg -n 'sample-app|example-group|dev-macbook.local' internal/orch/plan internal/orch/api/chain*.go internal/broker/pr_state*.go infra/orch-notify docs/75* docs/76*` / Expected: 출력 없음.
- [ ] **Step 4: Commit** — `git commit -m "plan chain P2: docs and results"`

---

## 실서버 시험 계획(구현 뒤, **별도 승인 후**)

일회용 GitHub 시험 저장소 + 작은 조각 2~3개(자동 병합 켠 프로젝트)로 체인 한 번 → 조각 중 하나를 일부러 실패시켜 정지·재시도 한 번 → 정책 끄기/켜기 한 번 → DM 도착 확인. film-cam 같은 실제 프로젝트는 사용자 결정 뒤. 이 시험의 서버 반영(broker→poller→orchd→정책)은 각 단계마다 사용자 승인을 받는다.

## Self-Review

- **명세 커버리지**: §5.5 순차 제출(T1·T3·T4), 시작 전 조건 동기화(T4), 중복 제출 방지(T1), 결과 추적·병합 감지 `pr_state`(T2·T3·T4), 대기 24h(T3), 재시도 3회·건너뛰기·수정·취소(T5), 정책 끔(T3·T4·T5), 재시작 복구(T4), §5.8 DM·poller 먼저(T6), §5.7 화면·홈 카드(T7), 반영 순서·롤백(T8).
- **명세와 다르게 정한 것(Ruling 후보)**: ① 설계는 크래시 복구용 `submitting` 상태를 두었으나, 작업 INSERT와 조각 갱신을 한 트랜잭션으로 묶어 `submitting`이 남지 않게 했다(상태 값은 스키마에 남겨 두되 쓰지 않음). ② `pr_state`는 `merge_on_pass` 스위치를 요구하지 않는다(읽기 전용, `merge_on_pass` 꺼진 프로젝트의 사람 병합 대기도 감지해야 하므로). ③ 자동 수정 후속 작업 추적은 설계에 없던 요구(자동 수정이 켜진 프로젝트에서 필요)이며 T4 Step 3에 안전한 후퇴 경로를 둔다.
- **타입 일관성**: `PausedKind` 상수(T1) = 화면 사유 표(T7) = poller 허용 코드(T6)의 `reason`은 서로 다른 집합이다(종류 vs 세부 사유). T6은 `reason`(세부 코드)만, T7은 `paused_kind`(종류)만 쓴다.
- **비례**: 시험 이름과 인터페이스를 고정하고 본문 코드는 `Decide` 규칙 표 외에는 적지 않았다.
- **알려진 위험**: 자동 병합 하루 5건 상한에 닿으면 사람 병합까지 대기(설계 P-D8 그대로); 상한 카운터는 broker 메모리라 재시작 시 0.
