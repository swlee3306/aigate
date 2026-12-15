# 78. 체인 보강 (P2 미룬 Minor 처리 + 병합 대기 안내)

2026-12-15. P2 최종 리뷰에서 미룬 Minor 8건(M1~M8)과 "병합 대기 안내"를 처리한다. 브랜치 `impl/chain-hardening`. 서버 반영은 사용자 승인 후(orchd와 Mac mini poller).

## 범위 결정

| 항목 | 결정 | 이유 |
|---|---|---|
| M1 정지된 계획서의 진행 중 조각이 같은 저장소의 다른 체인을 막지 않음 | **구현** | 한 저장소에 체인 둘이 동시에 PR을 만들 수 있었다. `toRunning`의 점유 검사에 "정지됐지만 조각이 submitted/waiting_merge인 계획서"를 포함 |
| M2 일시적 `error`/`needs_approval`이 곧바로 정지·DM | **구현** | 10분(`plan.TaskStuckGrace`) 지난 뒤에만 정지. `failed`/`cancelled`는 그대로 즉시 정지 |
| M3 일시적 `GetTask` 오류가 `task_missing`으로 보이고 시도 횟수를 씀 | **구현** | 없음(`ErrNotFound`)과 읽기 실패를 구분. 읽기 실패는 `TaskView.Unknown`으로 이번 평가를 건너뜀 |
| M4 `pr_state` 영구 오류(not_github/not_found/bad_request)가 24시간 조용히 재시도 | **구현** | 영구 오류는 즉시 `pr_unreadable`로 정지(종류 human_wait, 조각 failed). 일시 오류(unavailable 등)는 그대로 재시도. poller DM 허용 목록에 `pr_unreadable` 추가 |
| M7 `busy`/5xx 재시도에 시간 상한 없음 | **구현** | 대기열 가득 참과 같은 30분 시계(`chainMarkBlocked`)를 공유, 넘으면 `queue_blocked`로 정지. 정지 시 시계를 지워 재개 직후 바로 다시 멈추지 않게 함 |
| M8 일시정지 버튼으로 running을 벗어나도 화면 폴링이 계속 | **구현** | 폴러가 어느 상태용인지(`pollerFor`) 기억하고 상태가 바뀌면 멈춤 |
| 병합 대기 안내(`cap_reached` 등으로 자동 병합이 안 될 때) | **구현(문구만)** | 자동 병합 결과는 원장에만 남아 화면에서 원인을 알 수 없다. 대신 병합 대기 조각이 있으면 "자동 병합이 꺼져 있거나 하루 상한에 걸렸다면 PR을 직접 병합해야 한다"를 보여 준다. 상한은 1000으로 올려서 실제 발생 가능성은 낮다 |
| M5 다중 건너뛰기가 원자적이지 않음, 정지 후 수정하면 시도 횟수 초기화 | **미룸** | 저장소 트랜잭션 재설계가 필요하고 사람이 순서대로 누르는 경로라 실제 피해가 작다 |
| M6 `nothing_merged`/`blocked_dependency` 재개 시 바로 다시 정지·DM | **미룸** | 사람이 재개를 눌렀을 때만 발생하고 한 번에 DM 한 통이다. 수정(편집) 경로가 정식 해법이다 |

## 시험 (먼저 실패 확인 후 통과)

- `plan`: `TestDecideTransientTaskStatesWaitBeforePausing`, `TestDecideUnreadableTaskIsNotMissing`
- `api`: `TestChainUnreadableTaskDoesNotPauseOrBurnAnAttempt`, `TestChainBusyRepositoryPausesAfter30m`, `TestChainPermanentPRStateErrorPausesAtOnce`
- `store`: `TestPausedPlanWithSliceInFlightKeepsTheProjectBusy`
- `web`: `TestPlanViewStopsPollingWhenThePauseButtonMovesTheChain`, `TestPlanViewTellsWhatAMergeWaitNeeds`

## 반영 순서

1. orchd 교체(스키마 변경 없음). 2. Mac mini `poller.py` 교체(`pr_unreadable` 사유 DM). 둘 다 이전 파일 백업 후.
