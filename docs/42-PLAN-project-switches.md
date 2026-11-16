# 프로젝트별 기능 스위치(PR 만들기, AI 리뷰, 리뷰어) 계획

상태: impl/switches 브랜치에 구현 완료, main 병합과 서버 반영 전

사용자 결정(2026-11-17): **프로젝트별** / **끄기는 로그인 세션만으로 즉시, 켜기는 패스키 서명** / 대상은 **PR 만들기 + AI 리뷰 + 리뷰어 선택**. 요청 배경: PR·리뷰를 켜고 끄려면 서버에서 `policy.yml`을 고치고 orchd를 재시작해야 한다.

## 원칙
- **정책 파일은 한도, 스위치는 현재 상태.** `policy.yml`(사람이 서버에서 편집; orchd는 절대 쓰지 않는다)의 `allowlist`(`draft_pr`, `ai_review`)와 `ai_review_reviewers`는 **허용되는 최대 범위**다. 실제 동작 = 정책이 허용한 것 ∩ 프로젝트 스위치가 켜진 것. 스위치로 정책이 허용하지 않은 것을 켤 수 없다. 정책 파일·정책 해시·진행 중 작업의 승인 규칙은 바뀌지 않는다.
- 끄기는 능력을 줄이기만 하므로 서명이 필요 없다. 켜기는 외부로 PR·코멘트가 나가므로 기존 `set_flag`와 같은 패스키 서명을 쓴다.

## 결정 (구현자가 다시 정하지 않는다)
- **P-D1 저장 위치는 브로커 등록부.** `Project` 행에 선택 필드 4개: `pr`(bool), `review_openai`, `review_claude`, `review_codex`(bool). **없으면 켜짐**(배포 직후 동작이 전과 같아야 한다). 등록부 버전을 v5 → v6으로 올리고(필드 추가이므로 v4→v5 때와 같은 규칙: 원자적 마이그레이션, `registry.json.v5.bak`을 한 번만 쓰고 덮어쓰지 않음, 옛 broker는 v6을 거부), 등록부 검증은 새 필드가 bool일 때만 통과시킨다. 롤백 방법(v6 → v5: 새 필드 제거 후 version만 5로)을 런북에 쓴다.
- **P-D2 켜기 = 기존 서명 `set_flag` 확장.** 서명되는 메시지 모양(`flag`, `value`)과 `REGISTRY_MESSAGE_RE`·변경 해시 계산은 **바꾸지 않는다**. `registrymsg`의 `ActionSetFlag`가 받는 `flag` 값에 `pr`, `review_openai`, `review_claude`, `review_codex`를 더하고(웹과 Go의 허용 값 일치 시험 포함), 브로커 `setFlagHandler`가 이 이름들을 그 행의 해당 필드에 쓴다(`ai_context`는 그대로). 서명 검증·요청 ID 소비 순서는 기존과 같다. **정책이 허용하지 않은 리뷰어를 켜는 요청**은 브로커가 서명 전에 거부한다(`not_supported`)가 아니라 **켜기는 허용하되 효과는 정책 ∩ 스위치로 결정**한다: 정책 한도 밖 값을 켜도 동작은 변하지 않으며 화면에는 "정책이 허용하지 않아 효과 없음"이라고 보인다(정책 파일 내용을 브로커가 모르는 구조이므로 이 판정은 orchd 쪽 `GET /policy`로 한다).
- **P-D3 끄기 = 새 서명 없는 브로커 연산 `disable_flag`.** 인자(엄격): `{id, flag}`; `flag`는 위 네 개 중 하나, 값은 항상 false(켜기는 이 연산으로 불가능). 로그인 세션 + CSRF + orchd 사용자만 부를 수 있는 기존 방식(orchd API는 기존 쓰기 엔드포인트와 같은 인증·제한기)이다. 새 연산 하나만 `TestOpAllowlist`에 추가. 요청 ID는 소비하지 않는다. 행위는 원장에 기록(누가, 어느 프로젝트, 어느 스위치, 끔).
- **P-D4 집행은 브로커가 한다(권위), orchd는 일찍 건너뛴다.** 브로커의 `create_mr`는 그 프로젝트 행의 `pr`가 꺼져 있으면 모델·제공자 호출 없이 고정 코드 `switched_off`로 거절하고, `review_mr`/`post_review`는 `review_<리뷰어>`가 꺼져 있으면 `switched_off`로 거절한다(새 오류 코드 하나: `switched_off`; 기존 코드 표 시험 갱신). orchd는 이 코드를 받으면 PR은 `mr_state=skipped, mr_code=switch`(기존 policy 건너뜀과 같은 방식, 새 DB 열 없음), 리뷰는 원장·로그 한 줄만 남긴다. 레거시 행(제공자·원격 없음)은 해당 없음(기존 동작 그대로).
- **P-D5 orchd 읽기 모양.** `projects` 읽기 응답의 각 행에 `switches: {pr, review_openai, review_claude, review_codex}`(없던 행은 모두 true)를 더한다. 알 수 없는 필드를 막지 않는 읽기이므로 옛 orchd와도 안전하다(P-D2·P-D3 결정은 웹이 이 값으로 화면을 그린다).
- **P-D6 화면(프로젝트 목록).** 제공자에 연결된 프로젝트 행마다 "PR 만들기", "AI 리뷰: OpenAI / Claude / Codex" 스위치를 보인다. 켜진 상태를 누르면 즉시 끈다(`disable_flag`, 확인 한 줄). 꺼진 상태를 누르면 기존 `set_flag` 서명 흐름(변경 내용 확인 → 패스키로 승인)으로 간다(`ai_context` 토글과 같은 화면 흐름과 문구 규칙을 재사용: 확인 화면의 사실 줄은 "프로젝트 / 바뀌는 항목 / 이전 → 이후"). 정책이 허용하지 않은 항목은 비활성 표시와 "정책에서 허용되지 않음". 문구는 짧게, 기존 폴리시(한 줄, 상태 + 다음 행동)를 따른다. `GET /api/v1/policy`의 `allowlist`/리뷰어 목록으로 한도를 안다(`ai_review_reviewers`를 `GET /policy` 응답에 노출해야 하면 읽기 전용 필드로 더한다).
- **P-D7 하지 않는 것.** `policy.yml`을 orchd/콘솔이 고치는 것, 전체 하나짜리 스위치, 자동 병합·`push_branch`·자율 수준 스위치, 서버 반영.

## 시험
- registrymsg: `set_flag`가 새 flag 이름 네 개와 `ai_context`만 허용, 나머지 거부, 웹 목록과 Go 목록 일치(`TestConstantsAgreeWithWeb` 방식), 서명 필드·변경 해시 벡터는 그대로(변경 없음 확인).
- broker: 등록부 v5→v6 마이그레이션(원자적, 백업 한 번, 옛 broker 거부, 새 필드 검증), `set_flag` 새 이름 서명 필요(서명 없으면 거부, ID 소모 규칙 기존과 동일), `disable_flag`(false만, 켜기 시도 거부, 알 수 없는 flag 거부, 서명 불필요, 원장), 집행(`create_mr`·`review_mr`·`post_review`가 꺼진 스위치에서 `switched_off`로 모델·제공자 호출 0회), 행에 필드가 없으면 켜짐, 레거시 행 불변, `TestOpAllowlist`에 `disable_flag` 하나만 추가, 오류 코드 표 갱신.
- orchd: `switched_off` → `mr_state=skipped, mr_code=switch`, 정책이 꺼져 있으면 스위치와 무관하게 아무것도 안 함(정책 ∩ 스위치), `projects` 읽기가 `switches`를 받음, 끄기 API 인증·제한.
- 웹: 스위치 표시(켜짐/꺼짐/정책 불허), 끄기 즉시 호출과 결과 갱신, 켜기 서명 흐름(확인 화면 문구, 서명 필드), 정책 불허 항목 비활성, 서명 직전 본문 고정 규칙은 `set_flag`의 기존 시험 방식을 따른다.
- 게이트: gofmt, go vet(+GOOS linux), 바뀐 패키지 `-race`(전체 트리는 컨트롤러가), 웹 테스트, `infra/test/run.sh`는 infra를 건드릴 때만.
