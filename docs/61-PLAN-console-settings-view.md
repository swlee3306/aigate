# 콘솔 5단계: 서버·설정 읽기 전용 보기 — 계획

상태: 계획 초안, 구현 전(사용자 승인 대기). 근거: `docs/58` 5단계. 작성일 2026-11-20.

## 목적
지금은 "서버가 어떤 기능을 켜 두었고 어떤 규칙으로 도는지"를 보려면 서버에 접속해 `policy.yml`·`broker.json`을 읽어야 한다. `#/server`(서버·설정) 화면에 **읽기 전용** 섹션을 더해 콘솔에서 확인하게 한다. 값을 **바꾸는** 기능은 없다(변경은 계속 서버의 설정 파일과 운영 문서 절차로만).

## 보여 줄 것 / 보여 주지 않을 것
보여 줄 것(모두 사실 확인된 서버 값, 고정 문구 + 값):
1. **정책(orchd `policy.yml`)**: 켜진 기능 목록(`allowlist`: push_branch, draft_pr, ai_review, pr_commands, pr_revise, base_repair 각각 한국어 이름과 켜짐/꺼짐), AI 리뷰어 목록, 제한(`agent_timeout`, `max_concurrent`, `max_commits`, `max_fetch_bytes`), 저장소 등급별 수준(`classes`: 이름 → L0/L1…), 저장소 루트 수, **정책 해시 앞 12자**.
2. **PR 코멘트 명령(broker `pr_commands`)**: `/orch review`, `/orch revise <지시>` 문법 안내(고정 문장), 허용 사용자 **수**(review용, revise용), GitLab 구성원 최소 권한(review/revise 각각 숫자와 이름: 30 = Developer 등, 0 = 꺼짐), 시간당 조회 한도.
3. **제공자 웹 주소 고정**: 제공자별 `웹 주소`는 이미 `연결 > 제공자` 표에 있으므로 이 섹션은 "서버 설정 파일 예비값(`gitlab_web_urls`) 개수"와 `연결 > 제공자` 링크만 보인다.
4. **빌드**: orchd 빌드 식별(VCS 리비전 앞 12자 + 수정 여부), 게이트 도구 버전(`gate.ToolVersion`), broker 빌드 식별.
보여 주지 않을 것: 토큰·키 값과 경로, 토큰 이름, 사용자 이름(허용 사용자 **이름 목록은 수만 보인다**), 모델 ID·단가·예산, 파일 시스템 경로, 호스트 주소, 서명 키, `broker.json`/`policy.yml` 원문.

## 결정 (구현자가 다시 정하지 않는다)
- **S-D1 읽기 API(orchd)**: `GET /api/v1/settings/server`(새, 읽기 전용, 세션 필요, CSRF 불필요, 시간당 호출 제한은 다른 읽기와 같음). 응답은 고정 모양 `{"policy":{…},"commands":{…}|null,"web_urls":{…}|null,"build":{…},"broker":"ok"|"unavailable"}`. 알 수 없는 필드를 만들지 않고, 모든 문자열은 고정 단어표(열거) 또는 숫자이며 서버의 자유 텍스트를 그대로 싣지 않는다(정책의 `classes` 키는 이름 규칙 `^[a-z][a-z0-9-]{0,39}$`을 통과한 것만, 아니면 건너뛰고 `skipped` 수만 알림).
- **S-D2 broker 읽기 op**: 새 읽기 op `settings_view`(인자 없음). 응답: `{"pr_commands":{"review_authors":N,"revise_authors":M,"member_review_min":L1,"member_revise_min":L2,"list_per_hour":H}|null,"web_url_pins":K,"build":"<12자>[+dirty]"}`. 등록부·토큰·키·모델 설정은 읽지 않는다. 허용 소켓 접근은 다른 읽기 op(`providers` 등)와 같다. 시간 제한 5초(`opTimeouts`에 추가).
- **S-D3 orchd 합성**: orchd는 자기 정책(이미 메모리에 있는 구조체)과 빌드 정보를 읽고 broker `settings_view`를 한 번 부른다. broker를 못 부르면(옛 broker가 `unknown_op`로 답하거나 연결 실패) 응답은 `commands:null, web_urls:null, broker:"unavailable"`로 **나머지는 정상** 반환한다(오류로 돌리지 않는다).
- **S-D4 웹**: `#/server` 아래에 `설정 보기` 섹션(읽기 전용 카드 4개: 켜진 기능, PR 코멘트 명령, 웹 주소 고정, 빌드). 각 값은 텍스트 노드, 숫자와 이름 열거만. 맨 위에 "이 화면은 보기 전용입니다. 변경은 서버의 설정 파일에서 합니다" 한 줄. broker가 `unavailable`이면 해당 카드만 "확인하지 못했습니다". 새 CSS는 `docs/51` 규칙(토큰, `ui-`, 인라인 스타일 금지)과 새 표시 블록. 용어는 `docs/58` 용어표.
- **S-D5 정확성**: 화면의 값은 **서버가 실제로 쓰는 값**이어야 한다. orchd 정책은 시작 때 읽은 메모리 값(정책 해시와 같은 출처), broker 값은 시작 때 읽은 설정. 파일을 시작 뒤에 고쳤다면 재시작 전까지 화면과 파일이 다를 수 있다는 한 줄을 카드 아래에 보인다.
- **S-D6 안전**: 서명·승인 흐름, 정책, 설정, 등록부(v8)는 바뀌지 않는다. 정책 해시 불변. 허용 API 표(제공자 호출) 불변. 새 broker op는 읽기만이며 외부 호출을 하지 않는다.
- **S-D7 하지 않는 것**: 설정 변경 UI, 설정 파일 원문 노출, 사용자·토큰·모델 정보, 로그 보기, 서버 반영(별도 승인), 서버 설정 변경.
- **S-D8 반영**: broker와 orchd 둘 다 바뀐다(새 op). 순서는 직전 배포와 같다(비종료 작업 0, 백업, 새 broker `-check`를 서비스 사용자로, 교체·재시작). 등록부는 v8 그대로(마이그레이션 없음). 되돌리기는 두 바이너리 복원이면 된다(등록부 변경 없음).

## 시험
- Go: broker `settings_view`(필드 고정, 허용 사용자 수만 나오고 이름·경로·모델 정보가 응답에 없음, `pr_commands` 없으면 null, 허용 소켓 접근, 시간 제한), orchd `GET /settings/server`(응답 모양 고정, 정책 열거, 이름 규칙 위반 `classes` 건너뜀, 옛 broker `unknown_op`·연결 실패 때 `broker:"unavailable"`이고 나머지 정상, 자유 텍스트가 새지 않음: 적대 정책 값을 넣은 시험), `TestConstantsAgreeWithWeb`(단어표), 허용 API 표 불변(핀 시험).
- 웹: 섹션 렌더링(각 카드, 켜짐/꺼짐, 숫자, unavailable 카드), 적대 문자열은 텍스트 노드, 읽기 전용(쓰기 요청 0건), 용어, 1280/1024/390 캡처와 가로 넘침 0.
- 게이트: gofmt, go vet(+GOOS linux), `go test ./internal/... ./cmd/... -count=1 -race`(전체 트리, 종료 코드 직접 확인), `node --test`.
