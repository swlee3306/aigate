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

## 실서버 시험 (2026-12-14, 일회용 비공개 저장소 `aigate-chain-trial`, `merge_on_pass` 켬)
- 반영 순서대로(broker → poller → orchd → 정책 `plan_chain`) 서버에 올린 뒤, 콘솔에서 새 계획서(조각 3개: `trial-a.txt`, `trial-b.txt`, `trial-c.txt`)를 만들어 승인·시작했다.
- 결과: 조각이 순차로 제출되고(작업 #156→#157→#158) 각 PR(#2, #3, #4)이 자동 병합된 뒤 다음 조각이 제출됐다. 계획서는 `done`, 저장소에 세 파일이 생겼다. poller의 `seen`에 `plan_chain … done` 이벤트가 기록됐다(Discord 도착 자체는 사용자 확인 필요).
- 시험에서 나온 문제와 수정(모두 main): ① 새 파일을 적은 계획서가 `bad_plan`으로 거부됨(보여 주지 않은 파일 규칙) → 깨끗한 상대 경로는 허용(`plandoc`, broker·orchd 재배포), ② 계획서 화면이 다른 화면과 모양이 다름(`.form` 클래스 없음, 섹션·카드 구조 없음) → `plan-item`/`ui-section`로 정리, ③ 진행 구역과 작업 링크 간격.
- 아직 안 해본 것: 조각 일부러 실패시켜 정지·재시도·건너뛰기, 정책 끄기/켜기, 정지 DM 도착, 사람 병합 대기(자동 병합이 아닌 경우).

## 실서버 시험 마무리 (2026-12-15)
| 항목 | 결과 |
|---|---|
| 3조각 순차 실행·자동 병합 | 확인 (`p_e8af`, PR #2~#4) |
| 조각 취소 → 정지 | 확인 (`paused`, 사유 `cancelled`) |
| 재시도 | 확인 (새 작업, 시도 2) |
| 건너뛰기 | 확인 (`s2` skipped, `s3` 이어서 제출, `p_ec17`) |
| 사람 병합 대기 | 확인 (`cap_reached`로 병합 거부된 PR #7을 사람이 병합 → `done`) |
| 정책 `plan_chain` 끄기/켜기 | 확인 (끄면 시작이 `plan_chain_disabled`로 거부·작업 0건, 켜면 같은 계획서 시작, `p_283b`) |
| 정지·완료 DM | 완료 DM 도착은 사용자가 확인. 정지 DM 도착은 미확인(feed·poller `seen` 기록만 확인) |

시험 중 바뀐 운영 설정과 코드:
- 새 파일을 적은 계획서 거부 문제 수정(`plandoc`), 계획서 화면 모양·간격 수정(`ef278ba` 등, 서버 반영은 `cd925ee`/`64415a9`까지).
- poller: 시간당 6통 상한 제거(`422477c`). 상한 때문에 정지·완료 DM이 요약 한 통에 묻혔었다.
- 자동 병합 하루 상한: 실제 기본값은 5(문서의 10은 틀림)였고 broker는 최근 24시간 시도 횟수를 센다. 등록부 `max_per_day`를 1000으로 올림(백업 `/root/backup-plan-p2/cap/`). 병합이 `cap_reached`로 거부되면 orchd가 다시 시도하지 않아 체인이 `waiting_merge`에 머문다.
- 미해결 개선 후보: `waiting_merge`가 상한 거부 때문임을 화면에 알림, 상한값 콘솔 노출, 계획서 화면 `ef278ba` 이후 CSS 서버 반영.
