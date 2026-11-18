# 그룹 보기 패널: 모든 그룹 표시, 기존 그룹도 삭제, 프로젝트·하위 그룹 만들기 바로가기 — 계획

상태: 계획 확정, 구현 전. 두 갈래를 동시에 구현한다: Go(`impl/groupview-go`)와 웹(`impl/groupview-web`). 두 쪽은 아래 "API 계약"만으로 맞물린다(웹은 모의 서버로 화면을 본다).

사용자 결정(2026-11-18): ① 제공자 행의 **`그룹 보기` 버튼 → 옆 패널**로 그룹을 보여 준다(제공자 표 아래 섹션은 없앤다). ② 보이는 그룹은 **모두**(이 도구가 만든 것만이 아니라 토큰으로 볼 수 있는 모든 그룹). ③ 패널은 오른쪽에서 열리는 형태. ④ **이 도구가 만들지 않은 기존 그룹도 삭제 가능**(`docs/52` G-D9의 "도구가 만든 그룹만"을 이 계획이 대체한다). 프로젝트 만들기 화면의 `새 그룹 만들기`는 그대로 둔다.
이 계획이 docs/52에서 **바꾸는 것**: ① 삭제 대상에서 "등록부에 기록 있음" 조건 제거 ② 기록이 없는 그룹은 확인 입력을 **전체 경로**로 받는다. **그대로인 것**: 비어 있을 때만(프로젝트·하위 그룹 0, 100개로 가득 차면 비어 있지 않은 것으로 봄), 이 서버에 등록된 프로젝트가 안에 있으면 거절(`group_in_use`), 패스키 서명, 라이브 id·경로 대조, 쓰기 직전 한도 사용, DELETE는 `DELETE /groups/{숫자 id}` 한 줄(202만 성공, 한 번만, 재시도 없음), 결과 불명이면 등록부 불변.

## 원칙
- 기존 그룹은 사람이 만든 것일 수 있어 삭제의 위험이 더 크다. 그래서 (a) 비어 있을 때만, (b) 확인 입력을 **전체 경로**(`team/sub/leaf`)로, (c) 화면에 "이 도구가 만들지 않은 그룹입니다. 다른 사람이 만든 그룹일 수 있고 삭제하면 되돌릴 수 없습니다" 경고, (d) 서명 메시지에 `confirm_name`이 들어가므로 전체 경로 확인도 서명 대상이다.
- 비어 있지 않은 그룹을 지우는 기능(재귀 삭제)은 **만들지 않는다**(요청 없음).
- 서명 단계는 계속 **화면 안(인라인)**이다. 패널은 보고 고르는 곳이고, 서명이 필요한 동작(만들기, 삭제)을 누르면 패널이 닫히고 기존 인라인 서명 화면이 열린다(`docs/51` D-8).

## API 계약 (Go가 구현하고 웹이 소비한다; 이 모양을 바꾸지 않는다)
1. `GET /api/v1/providers/{id}/groups/overview` (읽기 인증, 사용자별 읽기 한도는 `created-groups`와 같은 방식): GitLab 제공자만(GitHub는 `not_supported_for_provider`). 응답 `{"provider":id,"groups":[{"path","name","id"(int),"tool_created":bool,"registered_projects":int}],"truncated":bool}`. 토큰으로 볼 수 있는 **모든** 그룹(권한 필터 없음)을 `path` 순으로, 최대 5쪽×100. `tool_created`는 등록부 그룹 기록에 (제공자, id, 경로)가 있을 때 true. `registered_projects`는 등록부의 프로젝트 행 중 원격 경로가 `path + "/"`로 시작하는 것의 수(소문자 비교, 어느 제공자든). 경로 형태가 우리 규칙에 맞지 않는 항목은 건너뛰고 `truncated:true`.
2. `GET /api/v1/providers/{id}/groups/describe?path=<그룹 전체 경로>` (읽기): 한 그룹을 라이브로 읽어 `{"path","name","id","state":"ok|missing|changed|unknown","tool_created":bool,"registered_projects":int,"project_count":int,"subgroup_count":int,"capped":bool}`(개수와 name은 state가 `ok`일 때만 의미). `path`는 `registrymsg.ValidGroupPath` 검사 후에만 쓴다. `changed`는 이 계획에서는 기록이 있는 그룹의 id/경로가 기록과 다를 때만 쓴다(기록 없는 그룹은 `ok` 또는 `missing`).
3. 삭제(모든 그룹): `POST /api/v1/providers/{id}/groups/delete/propose` 본문 `{"path","confirm_name"}`과 `POST /api/v1/providers/{id}/groups/delete/apply` 본문 `{"path","confirm_name","change","request","issued","signature"}`. 모양은 기존 `created-groups/delete/*`와 같고 응답 `group` 행과 propose 응답에 `tool_created`가 더해진다. 기존 `…/created-groups/delete/*` 두 경로는 **같은 핸들러의 별칭으로 남긴다**(제거하지 않는다). `confirm_name` 규칙: 등록부에 그 그룹의 기록이 있으면 경로의 **마지막 구간**과 같아야 하고(지금과 같음), 기록이 없으면 **전체 경로**와 같아야 한다(`confirm_mismatch`). 서명 필드 `confirm_name`의 검증 규칙(Go `registrymsg`와 웹 `checkField` 둘 다)은 "한 구간 이름 또는 그룹 전체 경로"로 넓힌다; 서명 메시지 형식·필드 이름·순서는 **바뀌지 않는다**. `not_created_by_tool` 거절은 삭제에서 없어진다(코드 상수는 다른 곳에서 쓰이면 남긴다).
4. 기존 `GET …/groups`(프로젝트 만들기가 쓰는 Maintainer 이상 목록)와 `GET …/created-groups`는 **그대로** 둔다.

## Go 쪽 결정
- **P-D1 broker 새 읽기 op 두 개** `list_provider_groups`(args `{provider}`)와 `describe_group`(args `{provider, path}`): 서명 불필요, 비밀 없음, 새 시간당 제한 없음(`list_created_groups`와 같은 읽기 종류), 엄격 인자, GitLab 제공자만. 허용 API 표는 **바뀌지 않는다**(`GET groups`는 이미 `min_access_level` 등 쿼리를 허용하고 생략은 허용된 사용이며, `GET groups/{경로}`와 개수용 두 줄은 이미 있다; 이를 시험으로 확인하고, 표에 새 줄이 필요하면 거기서 멈추고 보고한다). `TestOpAllowlist`에 연산 정확히 두 개 추가.
- **P-D2 `delete_group` 완화**: `deleteGroupCode`에서 기록 필수 조건을 없애고 기록이 있으면 기존 규칙, 없으면 전체 경로 확인 규칙. 라이브 확인은 기록 없는 그룹에서도 `LiveGroup(path)`가 서명된 `group_id`와 같은 id·같은 전체 경로를 돌려줄 때만 진행(서명된 `group_id`와 불일치면 `remote_changed`). 삭제 성공 뒤 등록부에서 그 기록을 지우는 단계는 **기록이 있을 때만**(없으면 건너뜀). 나머지(`group_in_use`, 비어 있음, 한도, 한 번만, 202만, 결과 불명 처리)는 그대로.
- **P-D3 orchd**: 새 읽기 두 엔드포인트와 일반화된 삭제 propose/apply(별칭 유지), orchd의 broker 클라이언트에 두 op 추가. propose는 broker `describe_group`으로 id·상태·개수·`tool_created`를 읽어 서명 전에 `not_found`/`missing`, `group_not_empty`, `group_in_use`, `confirm_mismatch`를 거절한다(기존 코드 재사용). 오류 문구 매핑은 기존 방식.
- **P-D4 서명 벡터**: `delete_group`의 `confirm_name` 검증이 넓어졌으므로 `internal/orch/web/test/fixtures/groupdel-vectors.json`에 전체 경로 확인 사례를 추가하고, Go 거절 사례(전체 경로 형태가 잘못된 값 등)도 추가한다.
- **P-D5 하지 않는 것**: 재귀 삭제, 기존 그룹을 "관리 대상으로 등록", 그룹 이름 변경·이동·멤버, 서버 반영, 서버 설정 변경.

## 웹 쪽 결정
- **W-D1 위치**: 제공자 표의 각 행에 `그룹 보기` 버튼(GitHub 제공자는 `소유자 보기`, 읽기 전용: 기존 `/groups` 목록을 `내 계정`/`조직`으로 보여 주고 만들기·삭제 없음). 지금 제공자 표 아래의 "이 도구가 만든 그룹" 섹션은 **제거**하고 그 기능(삭제 흐름)을 패널의 `삭제`로 옮긴다.
- **W-D2 패널**: `ui.js`의 `openDialog`에 오른쪽 패널 변형(`variant: 'drawer'`: 오른쪽 고정, 폭 480px, 전체 높이, 본문만 스크롤, <640px에서는 아래 시트)을 최소로 추가한다(포커스 가두기·ESC·배경 클릭·포커스 복귀는 기존 그대로, 시험 추가). 패널 헤더: 제공자 이름·종류, `새로고침`, 닫기. 본문: 검색 입력(경로·이름 부분 일치), 필터 칩(전체 / 도구가 만듦 / 프로젝트 있음 / 기존), **하위 그룹은 들여쓴 트리**(경로 구간 수만큼, 상위가 목록에 없어도 경로로 위치를 보여 줌), 한 쪽 20개(`renderPager`), 열 때 스켈레톤, 결과는 그 화면을 보는 동안 보관하고 `새로고침`으로 다시 읽기(제한 시간은 목록 80초). 하단 고정 `새 그룹 만들기`.
- **W-D3 행**: 이름·경로(`ui-code`), 배지(`도구가 만듦`, `프로젝트 N개 등록` , 없으면 `기존`), `개수 보기`(눌렀을 때만 `describe` 호출해 프로젝트·하위 그룹 수 표시; `도구가 만듦`과 `프로젝트 있음` 그룹은 열 때 자동으로 읽지 않는다 — 개수 호출은 눌렀을 때만, 한 번에 하나), `⋯` 메뉴: `이 그룹에 프로젝트 만들기`, `하위 그룹 만들기`, `삭제`, `경로 복사`(클립보드, 안전한 대체 동작 포함).
- **W-D4 동작 연결**: ① `이 그룹에 프로젝트 만들기` → `#/projects?newproject=1&provider=<id>&group=<경로>`로 이동해 프로젝트 만들기 폼이 제공자·그룹이 미리 골라진 채 열린다(`views/projects.js`가 해시 질의를 읽는다; 알 수 없거나 잘못된 값은 무시하고 평소 화면). ② `하위 그룹 만들기` → `#/projects?newgroup=1&provider=<id>&parent=<경로>`로 이동해 기존 `새 그룹 만들기` 폼이 상위 그룹이 채워진 채 열린다. ③ `삭제` → 패널이 닫히고 제공자 화면 안에 기존 삭제 확인 패널(인라인, 서명)이 열린다. 삭제 확인 패널은 그룹 이름·경로·그룹 번호·`프로젝트 0개 · 하위 그룹 0개`와 GitLab이 잠시 뒤 지운다는 안내를 보여 주고, **`도구가 만듦`이면 마지막 구간 이름을, 아니면 전체 경로를 입력**해야 `패스키로 승인`이 켜진다. 도구가 만들지 않은 그룹이면 빨간 경고 문장(원칙 (c))을 추가로 보인다. `삭제` 메뉴는 `describe` 결과가 비어 있을 때만 켜지고, 아직 개수를 모르면 먼저 `개수 보기`를 누르게 하는 안내(비활성 + 이유)를 보인다(이미 비어 있음이 알려진 `도구가 만듦` 그룹은 바로 켜짐).
- **W-D5 제공자 추가·수정 직후**: 성공 문구 아래에 "이 제공자의 그룹 보기" 바로가기(패널을 연다).
- **W-D6 규칙**: `docs/51` D-1..D-11 그대로(색 유지, 토큰만, 서명 단계 인라인, CSP·`ui-` 접두사, 감소 모션), 새 CSS는 파일 끝 `/* ---- phase 6: groups panel ---- */` 블록에만. 서명 메시지 규칙은 건드리지 않되 `delete_group`의 `confirm_name` 검증만 넓힌다(`checkField`, 벡터 시험).
- **W-D7 하지 않는 것**: 서버 변경, 재귀 삭제, 이름 변경, 멤버, "관리 대상으로 등록", 기존 `새 그룹 만들기`의 서명 흐름 변경.

## 시험
- Go: `list_provider_groups`(권한 필터 없음, 5쪽 상한과 `truncated`, 경로 규칙 위반 건너뜀, `tool_created`와 `registered_projects` 계산, GitHub 거절, 인자 엄격성, 응답에 토큰·본문 없음), `describe_group`(ok/missing/changed/unknown, 개수·capped, 경로 검증, GitHub 거절), `delete_group` 완화(기록 없는 그룹: 전체 경로 확인으로 성공, 마지막 구간만 입력하면 `confirm_mismatch`, 기록 있는 그룹은 마지막 구간으로 성공, 기록 없는 그룹 성공 시 등록부 불변, 라이브 id 불일치 `remote_changed`, 비어 있지 않음/`group_in_use`/한도/`busy`/결과 불명은 기존 시험 그대로 통과), 허용 API 표 불변(핀 시험 그대로), `TestOpAllowlist`에 정확히 두 개 추가, orchd 엔드포인트(읽기 인증, 쓰기 권한·CSRF·한도, propose 서버 재계산, 별칭 경로 동작, 오류 문구), 서명 벡터 갱신(웹·Go 일치).
- 웹: 패널 열기/닫기/ESC/포커스 복귀(drawer 변형), 필터·검색·트리·페이지 나누기, 배지, `개수 보기`가 눌렀을 때만 호출됨, `⋯` 메뉴 각 항목과 비활성 이유, 해시 질의로 프로젝트 만들기·새 그룹 폼이 미리 채워짐(잘못된 값은 무시), 삭제 확인 패널(도구가 만듦=마지막 구간, 기존=전체 경로, 경고 문장, 이름이 정확해야 승인 단추 활성), 서명 흐름 순서와 오류 코드 문구, 서명 단계가 인라인(대화상자 아님), GitHub는 읽기 전용, 제공자 표 아래 섹션이 사라짐, 적대 문자열은 텍스트 노드, 서명 벡터 시험(전체 경로 확인 사례 포함).
- 게이트: gofmt, go vet(+GOOS linux), `go test ./internal/... ./cmd/... -count=1 -race`(전체 트리), `node --test`, 웹 화면 1280/1024/390 캡처와 가로 넘침 0, 감소 모션.
