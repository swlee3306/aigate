# PR 코멘트 명령 1단계: `/orch review` — 계획

상태: impl/cmds 브랜치에 구현 완료, main 병합과 서버 반영 전

사용자 요청(2026-11-16, 로드맵 확정 2026-11-17): PR에 사용자가 코멘트로 명령을 달면 orch가 처리한다. 1단계는 **새 작업을 만들지 않는 `/orch review`**(AI 리뷰를 다시 요청)만. `/orch revise <지시>`(수정 후 재 PR)는 2단계(별도 설계: 지시문이 에이전트 입력이 되므로 입력 신뢰 문제가 큼).

## 원칙 (보안)
- **자유 텍스트는 orchd에 오지 않는다.** PR 코멘트 원문은 브로커 안에서만 읽고, **정해진 문법에 정확히 맞는 줄만** 구조화된 값(`{comment_id, author, command, reviewer}`)으로 orchd에 돌려준다. 코멘트의 나머지 글(요청 글, 주입 시도)은 어디에도 전달·저장·로그되지 않는다.
- **누가 명령할 수 있나**: 브로커 설정(`/etc/orch-broker/broker.json`의 새 항목 `pr_commands.authors`, 코멘트 작성자 GitHub/GitLab 로그인 목록, 없거나 비면 아무도 못 함 = 기능이 죽어 있음)에 있는 로그인만. 이 파일은 사람이 서버에서 편집한다(orchd·콘솔은 못 바꾼다).
- **봇과 사람 구분 불가**(orch의 코멘트도 토큰 주인 계정으로 올라감): orch는 `/orch`로 시작하는 줄을 **절대 쓰지 않는다**(리뷰 코멘트 본문에 그런 줄이 나오면 정화 단계에서 제거). 명령은 코멘트의 **한 줄 전체**가 문법과 일치할 때만 인정한다(코드 블록·인용 안은 인정하지 않는다).
- 기능은 **기본 꺼짐**: 정책 허용 목록의 새 항목 `pr_commands`(와 기존 `ai_review`)가 있어야 orchd가 움직이고, 브로커 설정의 작성자 목록이 있어야 명령이 인정된다. 프로젝트 스위치(`review_*`)는 그대로 집행된다(꺼진 리뷰어는 명령에도 `switched_off`).
- 명령당 비용·연쇄 제한: PR당 `/orch review`는 시간당 3회, 같은 코멘트 id는 한 번만 처리(재시작해도 재처리 없음).

## 결정 (구현자가 다시 정하지 않는다)
- **C-D1 문법.** 한 줄 전체가 정확히 `/orch review` 또는 `/orch review <리뷰어>`(`<리뷰어>` = `openai`|`claude`|`codex`). 앞뒤 공백은 허용, 대소문자는 정확히, 다른 글자가 붙으면 명령이 아니다. 리뷰어를 안 쓰면 **정책의 `ai_review_reviewers` 전체**. 코멘트 하나에 명령 줄이 여럿이면 **첫 줄만** 인정한다.
- **C-D2 새 브로커 연산 `list_commands`.** 인자(엄격): `{repo, iid, head, task}`. 흐름: 제공자 연결 행만(`providerLinkedRow`), PR을 **라이브로 읽어** 우리 Draft PR인지·열려 있는지·head가 같은지 확인(리뷰의 기존 `reviewTarget.check`와 같은 확인; 닫혔거나 병합됐으면 코드 `pr_closed`로 알리고 더 폴링하지 않게 한다 — 새 오류 코드 1개 허용), 코멘트 목록을 읽어(기존 GET `issues/{n}/comments`, 쿼리는 `per_page`, `page`만; **새 허용 API 행 없음**) 마커가 있는 orch 코멘트는 건너뛰고, 작성자가 `pr_commands.authors`에 있는 코멘트에서 C-D1 문법의 줄을 찾아 `{"commands":[{"comment_id":int64,"author":string,"reviewer":""|"openai"|"claude"|"codex"}]}`를 돌려준다(최대 5개, 최근 것부터). 응답에 코멘트 글은 없다. 새 연산 하나만 `TestOpAllowlist`에 추가, 시간당 제한(`pr_commands.list_per_hour`, 기본 1200), 모델·예산 사용 없음.
- **C-D3 재리뷰 실행.** orchd가 명령을 받으면 기존 리뷰 경로를 **그 PR의 현재 head로** 다시 실행한다(리뷰어 선택·스위치·정책 규칙·diff 수집 모두 기존 코드). 중복 방지 마커를 요청 단위로 바꾼다: 기존 `<!-- orch-ai-review task:{n} head:{sha} reviewer:{r} -->`에 명령일 때만 ` req:{comment_id}`를 덧붙인 마커를 쓴다(자동 리뷰의 마커는 그대로). 같은 `req`는 한 번만 올라간다. `review_mr`/`post_review` 인자에 선택 필드 `request`(int64, 양수)를 더하고 브로커가 마커·중복 확인에 쓴다(엄격 디코딩, 없으면 지금과 같음). 시간당 PR당 3회는 orchd가 센다(원장 기록으로).
- **C-D4 폴링과 상태.** orchd가 60초마다(상수) `mr_state=created`이고 마지막 3일 이내인 작업 최대 10개의 PR에 대해 `list_commands`를 부른다(정책에 `pr_commands`와 `ai_review`가 허용돼 있을 때만, 둘 중 하나라도 없으면 아무것도 안 부름). 처리한 코멘트 id는 보고서 폴더의 `<task>.commands.json`(0600, 원자적 쓰기, 처리한 id 목록 최대 50개)에 기록해 재시작 후에도 재처리하지 않는다. `pr_closed`를 받으면 그 작업의 폴링을 멈춘다(같은 파일에 `closed:true`). 한 번의 폴링 실패는 조용히 다음 주기에 다시 한다(로그 한 줄).
- **C-D5 기록.** 원장 한 줄(`pr_command`: 작업, 명령, 리뷰어, 코멘트 id, 결과 코드 `accepted|rate_limited|switched_off|failed`), 로그 한 줄. 코멘트 글·작성자 이름은 원장에 넣지 않는다(작성자는 인정/무시만 결정).
- **C-D6 리뷰 코멘트에서 `/orch` 줄 제거.** 리뷰 코멘트 정화(`cleanReviewText`와 근거 줄)가 줄 시작의 `/orch`(앞 공백 포함)를 제거하도록 한다(봇이 명령처럼 보이는 줄을 쓰지 못하게). 시험으로 고정.
- **C-D7 하지 않는 것.** `/orch revise`, 다른 명령(`/orch merge` 등), 웹훅, 코멘트 수정·삭제·반응, 서명 승인(이 명령은 새 외부 쓰기를 만들지 않고 리뷰 코멘트만 올린다), 화면 변경(작업 화면에 명령 상태 표시는 범위 밖), 서버 반영, `broker.json`의 실제 서버 설정 변경.

## 시험
- broker: `list_commands` 문법(정확히 일치/공백/대소문자/추가 글자/코드 블록·인용 안/여러 줄/첫 줄만), 작성자 목록(없음·비어 있음=아무도 없음, 목록 밖 작성자 무시), 응답에 코멘트 글이 없음(표식 문자열이 응답·로그에 없음), orch 마커 코멘트 건너뜀, PR 확인(우리 PR 아님/닫힘 `pr_closed`/head 불일치), 허용 API 표 불변, `TestOpAllowlist` 연산 하나만 추가, 제한기, `request` 마커(같은 req 한 번만, 자동 리뷰 마커 불변), 설정 검증(`pr_commands.authors` 로그인 형식 검사, `list_per_hour` 양수).
- orchd: 정책에 `pr_commands`(+`ai_review`)가 없으면 호출 0회, 폴링 대상 선택(created·3일·10개), 처리한 id 기록과 재시작 후 재처리 없음, `pr_closed`로 폴링 중단, PR당 시간당 3회 제한, 명령이 기존 리뷰 경로를 현재 head로 부름(리뷰어 인자 존중, 스위치·정책 존중), 실패가 작업·PR에 영향 없음, 원장 한 줄에 글·작성자 없음, 정책 파서가 `pr_commands`를 아는 항목으로 받음(`KnownKinds`).
- 리뷰 코멘트의 `/orch` 줄 제거(정화) 시험.
- 게이트: gofmt, go vet(+GOOS linux), 바뀐 패키지 `-race`(전체 트리는 컨트롤러), 웹 테스트 변화 없음.
