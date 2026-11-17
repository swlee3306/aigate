# PR 코멘트 명령 2단계: `/orch revise <지시>` — 계획

상태: impl/revise 브랜치에 구현 완료, main 병합과 서버 반영 전

사용자 결정(2026-11-17): 결과는 **새 PR, 이전 PR의 head에서 이어서** / 명령 권한은 **수정 전용 목록** / 새 PR이 만들어지면 이전 PR에 **고정 문장 알림 코멘트**를 남긴다. 전제: `45-PLAN-pr-commands-review.md`(`/orch review`, 서버 반영 완료: 폴러 `list_commands`, 상태 파일 `<task>.commands.json`, 작성자 목록, 요청 마커).

## 원칙(보안)
- 이 명령은 **코멘트의 자유 문장이 에이전트 지시문이 되는 첫 경로**다. 방어선: (1) 수정 전용 작성자 목록(`pr_commands.revise_authors`, 비어 있으면 수정 명령은 꺼짐: 목록 밖 작성자의 글은 어디에도 전달되지 않는다), (2) 지시문 길이·문자 제한과 비밀 검사, (3) 정책의 새 항목 `pr_revise`(기본 꺼짐), (4) PR당 시간당 2회·연쇄 깊이 3단계, (5) 수정 작업도 보통 작업과 같은 게이트·보호 파일 승인(콘솔 패스키)을 거친다. 코멘트로 승인을 우회할 수 없다.
- **지시문은 에이전트 프롬프트에만 들어간다.** PR 제목·본문·코멘트·로그·원장·상태 파일에는 지시문을 넣지 않는다(기존 W3d-1 결정 유지: 요청 글은 PR 본문에 없다). 알림 코멘트는 번호만 들어 있는 고정 문장이다.
- orch는 `/orch`로 시작하는 줄을 쓰지 않는다(기존 규칙, 알림 코멘트에도 적용).

## 결정 (구현자가 다시 정하지 않는다)
- **V-D1 문법.** 한 줄이 `/orch revise <지시>`일 때(앞 3칸까지 공백 허용, 탭·4칸 이상 들여쓰기·코드 펜스·인용 안은 명령 아님; `45`의 `indentedCode`·`fenceOf` 규칙 재사용). `<지시>`는 `/orch revise ` 뒤의 나머지 한 줄을 앞뒤 공백 제거한 것: 1~800 룬, 유효한 UTF-8, 제어·서식 문자(개행 포함) 없음, 그 밖에 걸리면 명령이 아니다. 한 코멘트에 여러 명령 줄이 있으면 첫 명령 줄만. `/orch review ...`와 `/orch revise ...`가 한 코멘트에 같이 있어도 위에서부터 첫 명령 줄만.
- **V-D2 브로커 `list_commands` 확장.** 응답의 각 명령에 `command`(`"review"`|`"revise"`)와 revise일 때만 `instruction`(문자열)을 더한다(리뷰 명령의 응답 모양은 그대로, 필드 없음). 인정 조건: 작성자가 `revise_authors`에 있을 때만 revise 명령(`authors`는 리뷰만 인정; 두 목록은 독립). `instruction`은 브로커가 `LooksLikeSecret`로 검사해 걸리면 그 명령을 건너뛴다(응답에 없음). 지시문 외 코멘트 글은 여전히 응답·로그에 없다. 같은 호출이 PR의 현재 `head`(40자 sha)도 돌려준다(PR 라이브 확인에서 이미 아는 값; 새 필드 `head`). 설정 `pr_commands.revise_authors`(같은 로그인 형식 검사, 최대 50개, 중복 거부, 없으면 revise 꺼짐). 새 허용 API 행은 없다(코멘트 읽기만).
- **V-D3 정책.** 정책 허용 목록의 새 항목 `pr_revise`(`policy.KnownKinds`, `publish.KindPRRevise`, `ai_review`·`pr_commands`와 같은 방식). orchd가 revise 명령을 처리하려면 `pr_revise`, `pr_commands`, `draft_pr`이 모두 있어야 한다(없으면 revise는 무시하고 ledger에 한 줄 `skipped`도 남기지 않는다: 정책 꺼짐은 조용히).
- **V-D4 새 작업 만들기(orchd).** revise 명령을 받으면 부모 작업(그 PR의 작업)의 `repo`, `class`, `agent`를 그대로 쓰고 **base는 응답의 `head`(부모 PR의 현재 head sha; 부모 작업의 `HeadSHA`와 같아야 하며 다르면 `head_changed`로 거절)**, prompt는 고정 접두 한 줄 `Goal: ` + 지시문(콘솔 제출 작업의 프롬프트 형식과 같게; 접두에 번호 외의 글을 넣지 않는다)으로 **기존 제출 경로의 검증과 큐 한도**(허용 저장소, `baseRe`, 큐 한도, 종류·에이전트 검사)를 그대로 통과시켜 작업을 만든다(내부용 제출 인터페이스를 두되 HTTP 제출 핸들러와 같은 검증 함수를 쓴다; 검증을 복제하지 말 것). 행위자는 `system:pr_comment`(원장에 작성자 로그인은 넣지 않는다). 거절·실패는 원장 `pr_command`에 `queue_full|head_changed|invalid|depth|rate_limited|failed`로만 남긴다.
- **V-D5 연쇄·제한.** 부모 링크는 보고서 폴더의 새 파일 `<새 작업>.revise.json`(0600, 원자적: `{"parent":N,"depth":D}`)에 기록하고 `D = 부모의 depth + 1`(부모 파일이 없으면 부모 depth 0 → D=1). `D > 3`이면 `depth`로 거절. PR당 시간당 revise 2회(원장 시각으로 세며 review 한도와 별개). 같은 코멘트 id는 한 번만 처리(`<task>.commands.json`의 processed에 review와 같은 방식으로 기록, 재시작 후에도).
- **V-D6 알림 코멘트(고정 문장, 브로커).** 새 브로커 연산 `post_notice`: 인자(엄격) `{repo, task, iid, head, kind, ref}`(`task`=부모 작업, `iid`=부모 PR 번호, `head`=부모 head sha, `kind`=`started`|`pr`, `ref`=새 작업 번호(started) 또는 새 PR 번호(pr), 양의 정수). 흐름: 제공자 연결 행만, 부모 PR을 라이브로 확인(우리 PR, head 일치; 닫혔어도 알림은 건너뛴다: `pr_closed`), 마커 `<!-- orch-notice task:{task} kind:{kind} ref:{ref} -->`로 중복 방지, 고정 문장: started → `후속 작업 {ref}번이 시작되었습니다. 완료되면 새 PR이 만들어집니다.`, pr → `후속 PR #{ref}이 만들어졌습니다. 이 PR은 필요하면 직접 닫아 주세요.` (`#{ref}`는 GitHub가 PR 링크로 바꿔 주는 의도된 표기), 나머지 글 없음. 새 연산 하나만 `TestOpAllowlist`에 추가, 새 허용 API 행 없음(코멘트 읽기·쓰기만), 시간당 제한 `post_notice_per_hour`(기본 120). orchd는 (a) 작업 생성 직후 started 알림, (b) 새 작업의 PR이 `created`로 기록될 때 `<새 작업>.revise.json`이 있으면 pr 알림(새 PR 번호)을 부모 PR에 보낸다. 알림 실패는 작업·PR에 영향 없음(로그·원장 한 줄).
- **V-D7 하지 않는 것.** 리뷰 코멘트의 지적을 에이전트에 자동으로 넘기는 것(모델 출력이 에이전트 입력이 되는 별도 위험), 이전 PR 수정·닫기, 쌓는 PR, 웹 화면 표시, 다른 명령(`merge` 등), 서버 반영과 서버 설정 변경.

## 시험
- broker: 문법(정확/공백/탭·4칸/펜스/인용/여러 줄/첫 명령 줄/길이 1·800·801/제어 문자·개행/`/orch reviseX`), 작성자 분리(revise_authors만 revise, authors만 있으면 revise 무시, 둘 다 있어도 독립), 지시문 비밀 모양이면 건너뜀, 응답에 지시문 외 글·작성자 외 정보 없음(표식 문자열이 로그에 없음), review 응답 모양 불변(`instruction` 없음), `head` 필드, 설정 검증, `post_notice`(고정 문장 정확한 본문, 마커 중복 방지, 닫힌 PR 건너뜀, PR 불일치 거부, 인자 엄격성, 제한, `/orch`로 시작하는 줄 없음, 허용 API 표 불변, `TestOpAllowlist`에 하나만 추가).
- orchd: 정책에 `pr_revise`·`pr_commands`·`draft_pr` 중 하나라도 없으면 아무것도 안 함(조용히), revise가 부모의 repo·class·agent를 쓰고 base가 응답 head와 같음(다르면 거절), 기존 제출 검증·큐 한도를 같은 함수로 통과, 연쇄 깊이 3 거절과 파일 기록(원자적, 0600), PR당 시간당 2회 제한, 재시작 후 같은 코멘트 재처리 없음, 지시문이 PR 제목·본문·코멘트 인자·로그·원장·상태 파일 어디에도 없음(표식 문자열 검사), started 알림과 새 PR 생성 시 pr 알림, 알림 실패가 작업에 영향 없음.
- 게이트: gofmt, go vet(+GOOS linux), 바뀐 패키지 `-race`(전체 트리는 컨트롤러가), 웹 테스트 변화 없음.
