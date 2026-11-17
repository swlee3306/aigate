# GitLab 웹 주소 고정(운영자 설정): API 주소와 웹 주소가 다른 GitLab에서 MR 만들기 — 계획

상태: 계획 확정, 구현 전 (브랜치 impl/glweb 예정)

## 배경 (실서버 확인 2026-11-17)
`example-group-gitlab` 제공자의 등록 주소(`base_url`)는 `http://100.64.0.10:18082`(tailnet, 서버가 닿는 유일한 주소)인데, 이 GitLab의 `external_url`은 `http://192.168.0.100:18082`(사내 LAN, 서버에서 닿지 않음)다. 그래서 프로젝트의 `web_url`이 `http://192.168.0.100:18082/<경로>`로 나오고, `create_mr`의 안전장치 `RepoWebURLOK`(`web_url == base_url + "/" + path`, 정확히 일치)가 MR을 만들기 **전에** `bad_url`로 거절한다(실서버 작업 72: 에이전트·검사·푸시는 정상, `mr_state: failed`, broker 로그 `op=create_mr failed: code=bad_url`). MR을 만든 뒤 응답의 `web_url`을 `<base>/<경로>/-/merge_requests/<iid>`와 대조하는 곳(`mrResult`, `glWebURLIs`)도 같은 기준이다. 모의 GitLab 시험은 두 주소가 항상 같아서 이 결함을 잡지 못했다.
안전장치의 목적은 MR 링크(기록·화면에 남는 주소)가 등록된 곳이 아닌 다른 주소를 가리키지 못하게 하는 것이다. 그 방어선은 **유지하되 비교 기준만 운영자가 서버에서 지정**하게 한다.

## 결정 (구현자가 다시 정하지 않는다)
- **W-D1 설정.** `/etc/orch-broker/broker.json`에 선택 항목 `gitlab_web_urls`: `{ "<제공자 id>": "<웹 주소>" }`. 없거나 비면 지금과 같다(기준 = 제공자의 `base_url`). 이 파일은 서버에서 사람이 편집한다(orchd·콘솔은 바꾸지 못한다). 등록부(v6)·서명 메시지·웹은 **바뀌지 않는다**.
- **W-D2 검증(설정 읽을 때).** 키는 제공자 id 모양(기존 provider id 규칙, 같은 정규식 재사용), 값은 `http://` 또는 `https://` 로 시작하는 `scheme://host[:port]`만: 경로·쿼리·조각·사용자 정보 없음, 끝 `/` 없음, 인쇄 가능한 ASCII, 최대 200바이트, 소문자 호스트로 정규화하지 말고 **쓴 그대로** 비교에 쓴다(기존 비교는 정확 일치). 최대 20개, 중복 키 거부(JSON 파서가 마지막 값을 쓰는 것을 막는 기존 방식이 있으면 따른다). 잘못되면 지금의 다른 설정 오류처럼 **시작하지 않는다**. 값은 **접속하지 않는다**(비교용 문자열일 뿐): 주소 정책(`ipPolicy`) 검사나 DNS 조회를 하지 않는다. 이 값 때문에 새 네트워크 접근이 생기지 않는다는 것을 시험으로 고정한다.
- **W-D3 쓰임.** `GitLabAPI`에 비교용 `webBase`(기본 `base`)를 둔다. `RepoWebURLOK`와 MR 응답의 `web_url` 대조(`mrResult` 쪽)는 `a.base` 대신 `a.webBase`를 쓴다. **요청은 계속 `a.base`로만 보낸다**(API 호출 주소는 불변). 이 두 곳 외에 `web_url`을 쓰는 GitLab 코드가 있으면 같이 맞추되(grep), 없으면 건드리지 않는다. 비교는 여전히 정확 일치(`glWebURLIs`)이고 `printable` 검사 유지.
- **W-D4 연결.** `Server`가 설정의 `gitlab_web_urls`를 받아 `GitLabAPIFor(providerID)`가 만드는 클라이언트에 그 제공자의 값을 넣는다(`newGitLabAPI`에 인자나 필드로 전달; `NewGitLabAPI`의 공개 시그니처가 시험·다른 곳에서 쓰이면 호환 유지). 설정에 없는 제공자는 기본 동작. 제공자 id가 설정에는 있지만 등록부에는 없는 경우는 조용히 무시(오류 아님; 나중에 등록될 수 있음).
- **W-D5 하지 않는 것.** 등록부·서명·콘솔 변경, GitHub 경로, 안전장치 제거나 완화(호스트만 다르면 허용 같은 것), 서버 반영과 서버 설정 변경(`broker.json` 실제 편집은 컨트롤러가 사용자 승인 후 한다), 알림 문장의 `#번호`/`!번호` 문제(별도).

## 시험
- 설정: 항목 없음 = 기존 동작; 올바른 값 통과; 잘못된 값 거부(경로 포함·끝 `/`·사용자 정보·쿼리·`ftp://`·빈 문자열·201바이트·제어 문자·잘못된 제공자 id·21개·중복 키); 거부되면 시작 실패.
- 동작(모의 GitLab 확장): 모의 GitLab이 `web_url`에 **다른 호스트**(예 `http://lan.example:1`)를 돌려줄 때, `gitlab_web_urls`에 그 값이 없으면 `create_mr`가 `bad_url`(기존 시험이 이미 있으면 그대로 통과해야 함), 있으면 MR이 만들어지고 응답 URL이 그 주소 기준이다. 설정 값과 다른 호스트·다른 경로·접두사만 같은 주소(`http://lan.example:10`처럼 포트가 더 긴 것)는 여전히 `bad_url`. MR 생성 응답의 `web_url`이 설정 기준과 다르면(조작된 응답) 거절. `FindOpenMR` 경로(이미 열린 MR 재사용)에서도 같은 기준.
- 요청 주소 불변: 설정 값이 있어도 모의 GitLab으로 가는 모든 요청은 등록된 `base_url`로만 가고 설정 값 호스트로는 요청 0건(DNS 조회 시도도 없음).
- 다른 제공자(GitHub)·설정에 없는 GitLab 제공자는 영향 없음.
- 게이트: gofmt, go vet(+GOOS linux), `go test ./internal/broker -count=1 -race`, `./cmd/orch-broker` 포함 전체 트리.
