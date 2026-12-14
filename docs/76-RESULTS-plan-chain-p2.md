# 계획서 체인 P2 구현 결과 (docs/75)

상태: 구현·시험 완료, **main에 병합됨(2026-12-14, fast-forward). 서버에는 반영하지 않았다.** 정책 `plan_chain`도 켜지 않았다. 런북은 docs/10 33장.

## 구현한 것
T1 저장소 원자 전이(`StartPlan/ResumePlan/PausePlan/FinishPlan/SetSliceState/SubmitSliceTask`) · T2 broker 읽기 전용 op `pr_state` · T3 순수 결정 함수 `plan.Decide` + `steps.AutoSuccessor` · T4 orchd `chainLoop` 실행기 · T5 시작/일시정지/재개/재시도/건너뛰기 API와 승인 해제 재개 · T6 DM `plan_chain`(poller·feed) · T7 콘솔(진행 칩·단추·5초 갱신·목록 진행·홈 "멈춘 계획서" 카드, 목록 API에 `slices_done/slices_total`) · T8 문서.

## 시험 결과(실제 출력)
- `go build ./... && go vet ./...`: 출력 없음(통과).
- `go test -race ./... -count=1`: 45개 패키지 `ok`, **1개 실패 `aigate/e2e` `TestTSScenarios/incomplete/no_node_modules_no_setup`**. 실패 내용은 `npx`가 취소되어 기대한 `ERR_MODULE_NOT_FOUND` 문구가 없다는 것으로, npm/네트워크 환경 의존으로 보이며 P2 코드와 무관해 보인다(**main에서 같은 시험을 돌려 대조하지는 않았다**).
- 이 실행 중 `internal/orch/api`의 `TestSettingsServerSixFeaturesAlways`가 실패했다(새 정책 종류 `plan_chain`이 설정 화면 항목도 제외 목록도 아니라서). 제외 목록에 `plan_chain`을 더해 고쳤고 해당 시험은 통과(ledger Ruling).
- `python3 -I -m unittest`(infra/orch-notify): 26개 OK.
- 웹: `go test ./internal/orch/web` ok(planview 21, plans 10, home 28 노드 시험 통과).
- 변이 확인: T1(조건 `state=` 제거), T4(후속 작업 추적·sync 검사)에서 시험이 실제로 깨짐을 확인. T2·T3·T6은 구현과 시험을 함께 써서 엄격한 RED를 보지 않았다(한계).

## 한계·미확인
- 실서버·실제 GitHub·실제 poller/DM 확인 없음(가짜 broker/PR 상태로만).
- 설정 화면에 `plan_chain` 스위치 없음(정책 파일 편집).
- `internal/orch/web/static/views/new.js:388` 주석에 기존부터 있던 실제 프로젝트 이름이 있다(P2 변경 아님). 공개 게시 때 일반화 절차에서 걸러진다.
- 금지 이름 점검: P2가 만든·바꾼 파일에서 새 항목 없음.

## 최종 검토(새 맥락 opus reviewer)
Critical 2건을 먼저 실패하는 시험을 쓴 뒤 고쳤다: ① 승인 해제 시 진행된 조각 행 삭제(`TestUnapproveApprovedKeepsProgressedSlices`), ② 작업 `done` 직후 PR 기록 전의 오탐 `no_pr`(`TestChainWaitsWhilePRIsBeingCreated`, 대기 2분). 수정 뒤 `go test -race ./internal/orch/... ./cmd/...` 24개 패키지 `ok`. 미룬 Minor 8건은 작업 기록(`.superpowers/sdd/75-PLAN-plan-chain-p2/progress.md`)에 있다: 같은 저장소 점유 판단, 일시적 `error`/`needs_approval` DM, `GetTask` 일시 오류, `pr_state` 영구 오류 재시도, 다중 건너뛰기 원자성·수정 시 시도 횟수 초기화, `nothing_merged` 재개 반복, `busy` 재시도 상한, 갱신 poller 정리.
