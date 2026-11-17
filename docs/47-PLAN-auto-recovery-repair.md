# 자동 복구 2단계: 승인 후 복구 작업 — 계획

상태: impl/repair 브랜치에 구현 완료, main 병합과 서버 반영 전

사용자 결정(2026-11-17): 지시문은 **AI 제안문을 채워서 사용자가 수정 가능**하게 하고 그 최종 글에 서명 / 범위 상한은 **5개 파일, 150줄** / 보호 파일(시험·설정)은 **기존 diff 해시 승인 흐름 그대로**. 전제: `43-PLAN-auto-recovery-diagnosis.md`(1단계, 서버 반영 완료: `<task>.diagnosis.json`, `GET /api/v1/tasks/{id}/diagnosis`, 작업 상세의 진단 상자).

## 배경과 목표
`main`이 빨갛게 되면(예: 병합 충돌 해결에서 함수가 사라짐) 게이트가 `base_not_green`/`base_unreliable`로 **모든 작업을 막아서**, orch 작업으로는 고칠 수도 없는 막다른 상황이 된다(2026-11-16 실제 발생). 이 단계는 **사람이 서명한 경우에만** 복구 작업 하나에 한해 그 두 규칙을 풀어 준다.

## 원칙
- AI(진단)는 제안만 한다. **에이전트가 받는 지시문은 사람이 화면에서 읽고(수정 가능) 서명한 글 그대로**여야 한다(서명이 그 글의 해시와 대상 base에 묶인다). 진단 글이 서명 없이 에이전트 입력이 되는 경로는 없다.
- 완화되는 것은 **base 쪽 두 규칙(`base_not_green`, `base_unreliable`)뿐**이다. 그대로인 것: 결과(head)는 필수 검사가 모두 통과해야 함(시험 0개 실행·수집 오류·설정 오류는 실패), 회귀 규칙, 보호 파일 변경의 diff 해시 승인(콘솔 패스키), 병합은 사람이 함.
- 서명은 "웹 세션 탈취·CSRF로 복구 시작"을 막는다. orchd 자체가 뚫린 경우는 방어 범위 밖(orchd가 게이트를 돌림).
- orch는 `/orch`로 시작하는 줄을 쓰지 않는다. PR 본문에 지시문을 넣지 않는다(기존 결정).

## 결정 (구현자가 다시 정하지 않는다)
- **R-D1 대상 조건(propose 단계에서 서버가 검사).** 작업이 `failed`이고 verdict `verification_incomplete`이며 보고서의 위반 규칙에 `base_not_green` 또는 `base_unreliable`이 있고, 1단계 진단 파일이 있고(사용 가능), 같은 `repo`·같은 `base` sha에 대한 복구 작업이 아직 없고(한 base당 한 번), 시간당 복구 시작 3회 이내이며, 정책 허용 목록에 새 항목 **`base_repair`**가 있을 때만. 하나라도 아니면 고정 코드로 거절(`not_repairable`, `diagnosis_missing`, `already_repaired`, `rate_limited`, `policy_off` 등 기존 오류 코드 체계를 따르고 새 코드는 최소).
- **R-D2 서명되는 변경(레지스트리 방식 재사용).** 새 서명 동작 `repair_task`(`registrymsg`): subject = 그 저장소의 등록부 프로젝트 id, fields = `{task: "<실패한 작업 번호 문자열>", base: "<40자 sha>", prompt_sha256: "<지시문 UTF-8의 SHA-256 소문자 16진 64자>"}`(필드 종류는 모두 문자열). **서명 메시지 형식·`REGISTRY_MESSAGE_RE`·변경 해시 계산·기존 벡터는 바꾸지 않는다.** 웹과 Go의 canonical 계산이 같다는 시험(`TestConstantsAgreeWithWeb`, 벡터)을 기존 방식대로 추가. 브로커 새 연산 `authorize_repair`: 인자(엄격) `{id, task, base, prompt_sha256, change, request, issued, signature}`; 서명 검증과 요청 ID 소비는 기존 `verifySigned`를 그대로 쓰고, 프로젝트 id가 등록부에 있어야 한다(`project_unknown`). 응답은 고정 모양(`{"ok":true}`)이고 지시문 원문은 브로커에 오지 않는다(해시만). 새 연산 하나만 `TestOpAllowlist`에 추가.
- **R-D3 orchd API(레지스트리 propose/apply 방식 따라).** `POST /api/v1/tasks/{id}/repair/propose` 본문 `{prompt}`(1~800 룬, 유효 UTF-8, 제어 문자·NUL 없음, 비밀 검사)로 R-D1을 검사하고 서명할 메시지·변경 해시를 돌려준다(기존 프로젝트 propose와 같은 모양: `message`, `change`, `request`, `issued`). `POST /api/v1/tasks/{id}/repair/apply` 본문은 같은 `prompt`와 서명으로, **서버가 propose와 같은 값을 다시 계산**해 broker `authorize_repair`로 보내고, 성공하면 복구 작업을 만든다. 쓰기 권한·CSRF·사용자별 제한기는 기존 쓰기 엔드포인트와 같다. 진단의 `proposal` 문장은 propose 응답에 `suggested_prompt`로 같이 준다(화면이 입력칸에 채움; 서버는 이 값을 신뢰하지 않고 apply에서 받은 `prompt`의 해시만 서명과 대조).
- **R-D4 복구 작업 만들기.** base = 실패한 작업의 `Base`(빨간 base), repo·class·agent는 실패한 작업과 같게, prompt = `Goal: ` + 서명된 지시문(콘솔 제출 작업의 형식), 행위자 `system:repair`. **콘솔·코멘트 제출과 같은 검증·큐 한도 함수(`admitSubmit`/`submitInternal`)**를 통과해야 한다(복사 금지). 만든 뒤 보고서 폴더에 `<새 작업>.repair.json`(0600, 원자적: `{"parent":N,"base":"<sha>","prompt_sha256":"<hex>"}`)을 쓰고(실패하면 방금 만든 작업을 취소), 원장에 `repair` 한 줄(작업 번호들·결과 코드만, 지시문·작성자 없음).
- **R-D5 게이트 완화(orchd가 게이트를 부를 때).** 게이트 옵션 `RepairBase`를 **`<작업>.repair.json`이 있고 그 `base`가 작업의 base와 같고 `prompt_sha256`이 작업에 저장된 프롬프트의 해시와 같을 때만** 켠다(하나라도 다르면 일반 규칙). 옵션이 켜지면 `rules`에서 `base_not_green`과 `base_unreliable`이 위반이 되지 않는다. **다른 규칙은 전혀 바꾸지 않는다**(head 쪽 `no_tests_ran`·`setup_or_collection_error`·회귀·보호 파일 규칙 그대로). 이 옵션은 저장소 설정(`.aigate.yml`)이나 에이전트 출력으로는 켤 수 없고 orchd 인자로만 켠다.
- **R-D6 범위 상한(복구 모드에서만 평가).** 옵션이 켜졌을 때 게이트가 base..head의 변경을 세어 **파일 5개 초과 또는 (추가+삭제) 150줄 초과**면 새 위반 `repair_too_large`(범주 `verification_incomplete`, **승인 불가**)를 낸다. 일반 작업에는 영향 없음.
- **R-D7 PR.** 복구 작업의 PR은 평소처럼 만들어지고(본문 한국어 요약, 지시문 없음), 본문에 고정 줄 하나를 더한다: `- 복구 작업: 작업 {부모}의 빨간 base를 고칩니다`(번호만; `facts`에 선택 정수 필드 `repair_of`를 더하는 방식, 엄격 해석 유지). 이전 PR 알림 코멘트는 이번 범위가 아니다.
- **R-D8 정책.** `base_repair`를 허용 목록의 새 항목으로(`policy.KnownKinds`, `publish.KindBaseRepair`, 기본 꺼짐). 정책이 꺼져 있으면 propose는 `policy_off`, 화면은 단추를 숨긴다.
- **R-D9 화면(작업 상세).** 작업 상세에서 R-D1을 만족하는 실패 작업이면 진단 상자 아래에 **"복구 작업 만들기"** 단추. 누르면 확인 화면(기존 `confirmPanel` 방식): 사실 줄(대상 작업·빨간 base 앞 8자·진단의 원인 한 줄), **지시문 입력칸**(진단의 복구 방법으로 채워짐, 800자 제한 표시, 수정 가능), 한 줄 설명 "서명하면 이 base의 빨간 상태를 허용하고 결과가 초록일 때만 통과합니다(변경 5개 파일·150줄 이내)", 서명 단추 `패스키로 승인`. 문구는 짧게(기존 폴리시: 한 줄 상태 + 다음 행동, 내부 이름 금지). 서명 직전 화면의 사실 줄·지시문 해시가 서버 응답과 일치하는지 브라우저가 다시 계산해 확인(기존 서명 화면과 같은 방식). **개발 서버 화면을 직접 보고(데스크톱·390px) 결과를 보고서에 적을 것**(과거에 CSS 클래스 충돌로 실서버 화면이 깨진 적이 있음: 새 클래스 이름은 `style.css`에서 겹치는지 확인).
- **R-D10 하지 않는 것.** PR 코멘트로 복구 시작, 충돌 PR 자동 감지, 복구의 자동 재시도, 복구 작업 연쇄, 승인 없는 복구, 서버 반영과 서버 설정 변경.

## 시험
- registrymsg/web: `repair_task` canonical·변경 해시 벡터(Go와 웹 일치), 서명 필드 형식 불변, 기존 벡터 불변.
- broker: `authorize_repair` 서명 필수(없으면 거절)·잘못된 서명·요청 ID 재사용·변경 해시 불일치·알 수 없는 프로젝트·엄격 인자, 지시문 원문이 브로커 로그·응답에 없음, `TestOpAllowlist`에 하나만 추가.
- gate/rules: `RepairBase` 켜짐에서 `base_not_green`·`base_unreliable`이 위반이 아님, **꺼짐에서는 그대로 위반**, 켜짐에서도 head `no_tests_ran`·`setup_or_collection_error`·회귀·보호 파일 위반은 그대로, `repair_too_large`(파일 6개, 151줄 경계 포함 5개·150줄은 통과)와 일반 작업 불변.
- orchd steps/api: R-D1 각 거절 코드(진단 없음·같은 base 두 번째·시간당 한도·정책 꺼짐·성공했던 작업), propose/apply가 서버 재계산값으로만 서명을 확인(프롬프트가 propose와 다르면 거절), 복구 작업이 실패 작업의 repo·class·agent·base를 쓰고 `Goal: `+지시문 프롬프트를 가짐, 공유 제출 검증 통과, `.repair.json` 원자적·0600·실패 시 작업 취소, **게이트 옵션이 파일의 base·프롬프트 해시가 모두 맞을 때만 켜짐**(base 불일치·해시 불일치·파일 없음 각각 꺼짐), 지시문 누출 시험(표식 문자열이 PR 본문·코멘트·로그·원장·보고서 폴더 파일에 없고 에이전트 프롬프트에만 있음), PR 본문의 `repair_of` 줄.
- 웹: 단추 표시 조건(조건 충족·정책 꺼짐·진단 없음), 입력칸 채움과 길이 제한, 서명 화면 사실 줄과 해시 확인, 서명 흐름 호출, 지시문이 텍스트 노드로만 들어감(HTML 주입 불가), 문구 규칙.
- 게이트: gofmt, go vet(+GOOS linux), 바뀐 패키지 `-race`(전체 트리는 컨트롤러가), 웹 테스트, `TestConstantsAgreeWithWeb` PASS(건너뜀 없음).
