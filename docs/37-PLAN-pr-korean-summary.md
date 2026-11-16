# PR 본문 한국어 요약 (단계 1: 규칙 기반) 계획

상태: 로컬 구현 완료, 서버 반영 전

사용자 요청: 2026-11-16("PR 날릴 때 한국어로 의견도 적어줬으면"). 선택: "둘 다(단계로)" — 이 문서는 **단계 1(규칙 기반 한국어 요약)**만 다룬다. 단계 2(AI 리뷰 의견)는 별도 계획.

## 배경
지금 MR/PR 본문은 영어 고정 문장(작업 번호, 브랜치, head, 판정, "orch never merges…")이다(W3d-1 결정: 요청 글·행위자는 본문에 넣지 않는다 — 유지). 사용자는 PR을 보면서 무엇이 바뀌었고 게이트가 무엇을 봤는지 한국어로 바로 알고 싶다.

## 결정 (구현자가 다시 정하지 않는다)
- **K-D1 본문은 broker가 만든다(지금처럼).** orchd는 **사실만** 타입이 있는 `facts` 객체로 보내고, 문장은 broker의 코드 상수가 만든다. orchd가 임의 문장을 넣을 수 없다는 성질을 유지한다. 요청 글(prompt)·행위자·요약은 본문에 들어가지 않는다(변경 없음).
- **K-D2 `create_mr` 인자 `facts`(선택).** 모양: `{"files":[{"path":string,"added":int,"deleted":int,"binary":bool}], "files_total":int, "added_total":int, "deleted_total":int, "checks":[{"id":string,"passed":int,"failed":int,"errored":int,"skipped":int}], "approved":bool}`. broker는 **엄격하게** 해석한다(알 수 없는 키 거부, 대소문자 정확). 한도: files 최대 20(나머지는 `files_total`에만 반영), path는 `^[A-Za-z0-9._/@+-]{1,160}$`이고 `..` 조각·앞 `/` 금지, 숫자는 0 이상 10,000,000 이하, checks 최대 12, check id는 `^[a-z][a-z0-9_-]{0,31}$`. 모든 문자열에 `LooksLikeSecret` 검사. **facts가 없거나 규칙에 어긋나면 facts를 버리고(본문은 사실 줄 없이 판정만) PR은 그대로 만든다**(장식이므로 PR 생성을 막지 않는다). 기존 `mrArgKeys`/엄격 해석에 `facts`를 추가하되 다른 키 처리는 바꾸지 않는다.
- **K-D3 본문 형식(고정, 한국어).** 아래 줄 순서와 문구를 그대로 쓴다(`{}`는 값):
  ```
  orch가 작업 #{task}에 대해 만든 Draft PR입니다.

  - 브랜치: `{branch}`
  - 커밋: `{head 40자}`
  - 게이트 판정: {판정}
  - 검사: {id} 통과 {n}·실패 {n}, {id} 통과 {n}   ← checks가 있을 때만(실패·오류가 0이면 생략, 건너뜀 n>0이면 ·건너뜀 {n} 추가)
  - 변경: 파일 {files_total}개, +{added_total} −{deleted_total}   ← facts가 있을 때만
    - `{path}` (+{a} −{d})   ← files 항목마다(binary면 `(바이너리)`), 20개 넘으면 마지막에 "외 {k}개" 한 줄
  - 보호 파일 변경: 사람이 승인했습니다   ← approved가 true일 때만

  확인할 점
  - 시험과 설정 파일이 약해지지 않았는지 변경 내용에서 확인하세요.   ← approved가 true일 때만
  - 병합은 사람이 합니다. orch는 이 PR을 병합하지 않습니다.
  ```
  판정 문구: `ok`는 `통과(ok)`, 그 밖은 판정 문자열을 그대로(기존 `cleanLine` 한도). 제목은 그대로 `Draft: orch task {n}`.
- **K-D4 orchd가 사실을 모은다(실패해도 PR은 만든다).** `steps.BrokerMR`에 `ReportDir`(작업 보고서가 저장되는 곳, `steps.Config.ReportDir`와 같은 값)와 git 실행 파일 경로를 넘긴다(`cmd/orchd/vm.go`에서 배선). (a) 보고서: `<ReportDir>/<taskID>.json`의 head 쪽 검사 개수(`checks[].head.counts`)와 `approvals`(승인이 하나라도 있으면 `approved=true`; 정확한 기준은 보고서 `ApprovalState`의 필드를 읽고 "사람이 승인한 보호 파일 변경이 있었다"는 뜻으로 정한다). (b) 변경 통계: `git -C <repo> diff --numstat -z --no-renames --no-ext-diff --no-textconv <base> <head> --`를 **읽기 전용·강화된 환경**(임시 HOME, `GIT_CONFIG_NOSYSTEM=1`, `GIT_CONFIG_GLOBAL=/dev/null`, `-c core.hooksPath=/dev/null`, 출력 64 KiB 상한, 10초 제한)으로. 어느 한쪽이 실패하면 그 부분만 생략(전체 facts를 버리지 않고, 둘 다 실패하면 facts 없음).
- **K-D5 기존 시험 정리.** 영어 본문을 고정하던 시험(`internal/broker/mr_test.go`, `adversarial_w3d1_test.go` 등)과 W3d-1 결과 문서의 본문 설명을 새 형식에 맞게 고친다. 실서버 PR #1·#2의 본문(영어)은 과거 기록으로 둔다.
- **K-D6 하지 않는 것.** AI 의견, 서명 필드 변경, 정책 변경, 새 연산·새 오류 코드, GitLab 전용 분기(두 경로가 같은 본문 함수를 쓴다).

## 시험
- broker: 형식 전체(facts 있음/없음/일부), 한도(파일 21개, 경로 `..`·공백·한글·`#`, 숫자 상한, 알 수 없는 키, 비밀 모양 문자열)에서 **facts만 버려지고 PR은 만들어짐**, 요청 글이 본문에 절대 없음(기존 시험 유지), approved 줄 조건.
- orchd: 보고서에서 개수를 읽음, numstat 파싱(바이너리 `-`, 파일명에 공백·탭·개행이 있어도 `-z`로 안전), git 실패·보고서 없음에서도 CreateMR이 facts 없이 진행, 읽기 전용(저장소 상태 불변), 인자 모양(`facts` 키만 추가됨).
- 게이트: gofmt, go vet(+GOOS linux), `go test ./internal/... ./cmd/... -count=1 -race -timeout 30m`, 웹 테스트(변경 없음 확인).
