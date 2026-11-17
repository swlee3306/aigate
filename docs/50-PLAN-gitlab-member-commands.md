# PR/MR 코멘트 명령: GitLab 프로젝트(그룹) 구성원 허용 — 계획

상태: 계획 확정, 구현 전 (브랜치 impl/glmember 예정)

사용자 결정(2026-11-17): GitLab에서는 그룹에 들어와 있는 계정이면 `/orch review`·`/orch revise`를 쓸 수 있게 한다. 최소 권한은 **둘 다 Developer(30) 이상**. 전제: `45`(review)·`46`(revise)의 작성자 목록(`pr_commands.authors`, `revise_authors`)은 그대로 있고, 새 규칙은 **추가로** 허용한다(합집합).

## 원칙 (보안)
- 허용 판정은 **GitLab이 말하는 현재 구성원 권한**을 그 호출 시점에 읽어서 한다(캐시를 저장하지 않는다). 지정한 최소 권한 미만(Guest 10, Reporter 20)은 허용되지 않는다. 구성원이 아니면(404) 허용되지 않는다.
- 이 기능은 **기본 꺼짐**이다(`broker.json`의 새 설정이 있어야 켜짐). 설정은 서버에서 사람이 편집한다(orchd·콘솔은 못 바꾼다).
- `/orch revise`는 코멘트 글이 에이전트 지시가 되는 경로다(docs/46): 새 규칙을 켜도 기존 방어(길이·문자 제한, 비밀 검사, 정책 `pr_revise`, PR당 시간당 2회, 연쇄 3단계, 게이트·보호 파일 승인)는 그대로다. 구성원 허용은 "누가"만 넓힌다.
- GitHub에는 적용하지 않는다(그룹 개념이 다르다). GitHub는 명시 목록만.
- 코멘트 글은 여전히 orchd로 가지 않고(지시문 제외), 구성원 조회 결과(권한 숫자)도 응답·로그에 넣지 않는다.

## 결정 (구현자가 다시 정하지 않는다)
- **M-D1 설정.** `broker.json`의 `pr_commands`에 선택 항목 두 개를 더한다: `gitlab_member_review_min_level`, `gitlab_member_revise_min_level`(정수). 없거나 0이면 해당 명령의 구성원 허용은 꺼짐. 허용 값은 GitLab 권한 값 `10, 20, 30, 40, 50`만(그 밖은 설정 오류로 시작 거부, 고정 문장에 값 미포함). 기존 `commandsInert`(작성자 목록 둘 다 비어 있으면 아무것도 안 함)는 **두 새 값 중 하나라도 켜져 있으면 비활성이 아니다**로 고친다.
- **M-D2 판정 순서.** `listCommandsHandler`의 각 코멘트에서 명령 줄이 문법에 맞을 때만 작성자 판정을 한다: (1) 명시 목록(`authors`/`revise_authors`)에 있으면 허용(제공자 호출 없음, 지금과 같음). (2) 아니면 그 명령 종류의 구성원 규칙이 켜져 있고 제공자가 GitLab이며 코멘트의 작성자 id(양의 정수)를 알 때 구성원 조회: `GET /api/v4/projects/{id}/members/all/{user_id}`(상속 구성원 포함, 즉 프로젝트가 속한 그룹의 구성원도 인정). 응답이 200이고 `id`가 요청한 user_id와 같고 `username`이 코멘트 작성자와 대소문자 무시로 같고 `state`가 `active`이고 `access_level`이 최소 권한 이상이면 허용. 404는 "구성원 아님", 그 밖의 오류·모양 이상은 **허용하지 않음**(그 코멘트만 건너뜀, 오류로 전체 응답을 실패시키지 않음, 로그 한 줄 고정 문장, 사용자·권한 값 없음). revise는 그 뒤에도 기존처럼 지시문 비밀 검사.
- **M-D3 호출 한도.** 한 번의 `list_commands`에서 구성원 조회는 작성자(user_id)별로 한 번만(같은 호출 안에서 결과를 재사용), 조회 총 10번까지(넘으면 남은 코멘트는 건너뜀). 별도 시간당 제한은 두지 않는다(기존 `ListCommands` 제한기가 호출 자체를 제한). 조회 결과는 호출 밖으로 저장하지 않는다.
- **M-D4 코멘트 작성자 id.** GitLab 코멘트 읽기(`CommandComments`)가 `author.id`도 읽어 `prComment.AuthorID`(int64, GitHub는 0)에 담는다. id가 없거나 양수가 아니면 구성원 규칙을 쓰지 않는다(명시 목록만).
- **M-D5 허용 API 표.** 새 줄은 정확히 하나: `GET projects/{id}/members/all/{user_id}`(쿼리 없음; `{id}`, `{user_id}`는 기존 숫자 `reID`). 기존 표 불변, 기존 표를 못 박는 시험과 같은 방식으로 이 줄도 못 박는다(`gitlabSharedKeyRows`를 만든 방식 참고: 별도 표 + `allowed`가 함께 본다). 구성원 목록 전체 조회(`/members`, `/members/all` 목록)·그룹 구성원 경로는 허용하지 않는다(한 사람씩 조회만).
- **M-D6 인터페이스.** 선택적 제공자 인터페이스 `memberAccessProvider { MemberAccess(ctx, repo RepoInfo, userID int64) (level int, username string, found bool, err error) }`. GitLab 클라이언트와 `gitlabRepoProvider` 어댑터가 구현하고, GitHub 클라이언트는 구현하지 않는다(타입 단언 실패 = 규칙 미적용). 프로젝트 id는 `repo.liveID`(PR 라이브 확인으로 이미 맞춘 값)를 쓴다.
- **M-D7 하지 않는 것.** GitHub 구성원 규칙, 그룹 경로(`/groups/.../members`)로의 조회, 응답 캐시 저장, 콘솔 설정 화면, 서버 반영과 `broker.json` 실제 편집(컨트롤러가 사용자 승인 후), 알림 문장 `#번호`/`!번호` 문제와 MR 용어(별도).

## 시험 (모의 GitLab 확장)
- 설정: 두 항목 없음 = 기존 동작; 허용 값 `10/20/30/40/50` 통과; 그 밖의 값(`0`은 꺼짐으로 허용, `25`, `-1`, `60`, 문자열) 거부; 새 값만 켜져 있어도(명시 목록 비어 있음) 비활성이 아님; 거부 시 시작 실패.
- 동작: (a) Developer(30)가 `/orch review`를 쓰면 허용, Reporter(20)·Guest(10)는 제외; (b) revise 최소 30도 같은 방식, 리뷰 최소와 revise 최소가 달라도 각각 적용; (c) 구성원 아님(404) 제외; (d) `state`가 `active`가 아니면 제외, 응답의 `id`·`username`이 요청·코멘트와 다르면 제외; (e) 모의 GitLab이 구성원 조회에 5xx·모양 이상을 돌려주면 그 코멘트만 건너뛰고 나머지·전체 응답은 정상; (f) 명시 목록에 있는 작성자는 구성원 조회 요청 0건; (g) 같은 작성자의 여러 명령은 조회 1번, 총 10번 상한; (h) 명령 줄이 문법에 안 맞는 코멘트는 조회 요청 0건; (i) revise 지시문이 비밀 모양이면 구성원이어도 제외; (j) 규칙이 꺼져 있으면 구성원 조회 요청 0건(기존 시험 전부 통과); (k) GitHub 제공자는 영향 없음.
- 누출: 응답·로그에 권한 숫자·사용자 id·다른 작성자 정보가 없다.
- 허용 표: 새 표 정확히 1줄, 기존 표 불변, `/members`·`/members/all` 목록 경로와 쿼리가 붙은 경로·그룹 경로는 거절.
- 게이트: gofmt, go vet(+GOOS linux), `go test ./internal/broker ./cmd/... -count=1 -race`, 전체 트리.
