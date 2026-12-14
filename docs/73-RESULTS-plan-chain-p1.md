# 계획서 P1 결과 (docs/71 설계, docs/72 계획)

상태: **구현·시험 완료, 서버 반영 전.** 브랜치 `impl/plan-chain`. 런북: docs/10 32장.

## 만든 것
스키마 v11(`plans`·`plan_slices`·`plan_events`), 공용 패키지 `plandoc`(검증·편집 병합·승인 해시), 상태표·조각 지시문 조립(`internal/orch/plan`), Planner 인터페이스와 API 구현, broker op `plan`(`refine`과 같은 허용 목록·비밀 스캔·키·시간당 한도·예산), 계획서 API 9개, 정책 `plan`·`plan_ai_mode`, 웹 화면 셋(`#/tasks/plans`, `/new`, `/<id>`). 체인 실행·시작 버튼은 없다(P2).

## 통과한 시험
- `go build ./... && go vet ./...` 통과.
- `go test -race ./internal/broker/... ./internal/orch/... ./internal/plandoc/... ./cmd/... -count=1`: **EXIT=0, 실패 0** (api 404s, broker 201s, steps 176s 포함).
- 웹: `go test ./internal/orch/web` 통과(신규 `plans.test.js` 9개, `planview.test.js` 12개; 기존 `views.test.js` 머리 링크 예외 목록에 계획서 링크 추가).
- 금지 이름 점검(`sample-app|example-group|dev-macbook.local`, 계획서 관련 소스·시험): 해당 없음.

## 변이 점검
| 변이 | 기대 | 결과 |
|---|---|---|
| (a) `MergeUserEdits`가 `Edited`를 무시 | `TestMergeRestoresEditedAndDeleted` 실패 | **실패함(잡힘)** |
| (b) `TransitionPlan`의 `state = ?` 조건 제거 | store·API 시험 실패 | store `TestPlanTransitionIsConditional` **실패(잡힘)**. API `TestPlanRoundSecondTabIsRefusedAndCostsOnce`는 **통과함(못 잡음)** |
| (c) 웹: 저장 안 된 수정이 있어도 승인 허용 | `TestPlanViewApproveWaitsForUnsavedEdits` 실패 | **실패함(잡힘)** |

(b)의 API 시험은 두 번째 요청을 핸들러의 상태 검사(`drafting`)에서 순차적으로 거절하므로 조건부 UPDATE를 시험하지 않는다. 같은 순간의 경합은 store 시험만 지킨다. 숨기지 않고 남긴다(후속 후보: API 수준 경합 시험).

## 서버에서 아직 안 본 것
실제 OpenAI 계획서 품질 · broker `plan` op 실호출(70초 한도 포함) · 실제 DB의 v11 마이그레이션 · 실브라우저 화면(포커스·모바일·접근성) · 큰 저장소 컨텍스트 · 정책 `plan` 켠 뒤 전체 흐름 · 예산 차감. 모두 런북 32장 순서로, 별도 승인 뒤에 확인한다.

## 범위 밖
체인 실행·`pr_state`·`plan_chain`·DM(P2), 에이전트 방식 Planner(P3), 차수·병렬, 서버 반영, 공개 저장소 게시.

## 최종 리뷰와 수정 (한 번)
독립 리뷰(Opus)가 Critical 0, Important 3, Minor 5를 냈고 Important 셋을 고쳤다(각각 먼저 실패하는 시험 → 통과, 영향 패키지 `-race` 통과): ① 잠금을 얻은 뒤 요청이 취소돼도(화면 이동) 이미 낸 AI 결과를 저장한다 ② 저장·라운드·승인이 "본 문서"가 그대로일 때만 쓰이고 승인은 조각 행·해시·상태를 한 트랜잭션으로 쓴다 ③ 체크 해제·의견 달린 항목을 AI가 빼도 되살리고, 되살린 조각이 13개·끊긴 의존을 만들지 않게 한다. 보류한 Minor: 취소와 겹친 실패 경로의 기록(M1), 메모 길이 UI 2000/서버 500(M2), orchd·broker 글자 규칙 차이(ZWJ 이모지, M3), plan 출력 토큰 상한 4096 공유(M4, 측정 안 함). 수정 ②의 시험은 store 수준이며 HTTP 수준 경합 시험은 없다.
