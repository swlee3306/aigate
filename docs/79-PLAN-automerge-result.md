# 79. 자동 병합 결과 표시

2026-12-15. 병합 대기 중인 조각이 왜 자동으로 병합되지 않았는지(`cap_reached`, `review_warn`, `too_large` …)를 계획서 화면에 보여 준다. 지금까지는 원장(ledger)에만 남아서 화면에는 "자동 병합이 꺼져 있거나 상한에 걸렸다면"이라는 추측 문구뿐이었다. 브랜치 `impl/automerge-result`.

## 설계

- **저장:** 스키마 v13, 새 표 `task_auto_merge(task_id PK, code, at)`. 자동 병합이 끝나는 곳(`steps.maybeAutoMerge`의 마무리)에서 원장 기록과 함께 저장한다(마지막 값이 이김, 실패해도 병합 흐름은 막지 않는 best effort). 스위치가 꺼져 있으면 아무것도 저장하지 않는다.
- **표 하나로 한 이유:** `tasks` 열을 더하면 모든 작업 조회·스캔 코드를 건드린다. 새 표는 더하기만이라 되돌리기 쉽다(스키마 버전만 12로 내리면 표는 쓰이지 않고 남음).
- **API:** 계획서 응답의 각 조각에 `auto_merge`(고정 코드, 없으면 생략). 모양이 `^[a-z_]{1,32}$`가 아닌 값은 보내지 않는다.
- **화면:** 병합 대기 조각의 코드에 맞춘 한 문장을 실행 중·정지 상태에서 보여 준다. 코드가 `merged`면 아무것도 안 보이고, 코드가 없으면 기존의 일반 안내를 보여 준다. 모르는 코드는 "사유 코드 X"로 보여 준다. 사람이 할 일(병합 요청을 직접 병합)을 항상 함께 적는다.
- **용어:** "PR"·"원격" 대신 "병합 요청"(`ia_terms` 시험 규칙).

## 작업 상세 화면 (같은 날 후속, 브랜치 `impl/task-automerge`)

`GET /tasks/{id}`(상세)에만 `auto_merge`를 싣는다(목록에는 없음, 모양 검사는 같다). 작업 상세에 "자동 병합" 구역을 더해, `merged`면 "자동으로 병합되었습니다", 나머지는 계획서 화면과 같은 사유 문장을 보여 준다. 문장 표는 `static/automerge.js`로 빼서 계획서 화면과 작업 화면이 함께 쓴다. 기록이 없거나 코드 모양이 틀리면 구역을 그리지 않는다.

## 알림(DM) (같은 날 후속, 브랜치 `impl/dm-automerge`)

원장의 `auto_merge` 이벤트로 이미 나가던 DM은 "사유 코드 X"만 알려 줬다. 흔한 코드 18종에 고정된 한 문장(화면과 같은 말)을 붙였다: "자동 병합을 하지 않았습니다. 하루 자동 병합 상한에 걸렸습니다. 직접 확인해 주세요(사유 코드 cap_reached)." 문장이 없는 코드(`switch_off`, `bad_request`, `registry_unavailable`, `broker_unavailable`)는 이전 문장 그대로다. `merged`와 `nothing_to_review` 문장도 그대로다. 서버(orchd) 변경은 없고 Mac mini `poller.py` 교체만 필요하다. 시험: `test_auto_merge_not_merged_says_why_and_what_to_do`.

## 범위 밖

과거 작업은 기록이 없어 일반 안내가 나오거나 구역이 없다.

## 시험

- store: `TestAutoMergeCodeIsRecordedPerTask`(upsert·조회·빈 목록)
- steps: `TestAutoMergeRecordsTheBrokersAnswerAndNeverRetries`(저장된 코드가 원장 코드와 같음), `TestAutoMergeDoesNothingWithoutTheSwitch`(꺼져 있으면 저장 안 함)
- api: `TestPlanViewCarriesTheAutoMergeCodeOfASlicesTask`
- api: `TestAutoMergeCodeOnTaskDetailOnly`
- web: `TestTaskDetailShowsWhyAutoMergeDidNotMerge`, `TestTaskDetailAutoMergeMergedAndMissing`, `TestAutoMergeTextIsSharedAndSafe`, `TestPlanViewSaysWhyAutoMergeDidNotMerge`(사유별 문구, 모양이 틀린 코드·`merged`·코드 없음)

## 반영

orchd 교체(스키마 v13 자동 마이그레이션, DB 백업 필수). 롤백은 이전 바이너리 + `schema_version`을 12로.
