# 프로젝트 추가: 토큰으로 볼 수 있는 모든 저장소에서 골라 추가 — 계획

상태: 계획 확정, 구현 전. 선행: `docs/53`(그룹 패널) 병합 뒤에 시작한다(같은 파일 `projects.js`·허용 표·op 목록을 만진다). 구현은 Go(`impl/repopicker-go`)와 웹(`impl/repopicker-web`) 두 갈래로 동시에 한다.

사용자 요청(2026-11-18): "프로젝트 → 프로젝트 추가할 때 허용된 저장소 말고 **토큰으로 볼 수 있는 모든 프로젝트**에 대해 추가할 수 있게." 해석: 지금 `프로젝트 추가`(`register_project`)는 서버의 허용된 폴더(`repo_roots`) 안에 **이미 있는 클론**만 목록에 보여 준다. 제공자(GitLab/GitHub)에 있는 저장소는 `기존 저장소 연결`(`link_project`)에서 **경로를 직접 입력**해야 한다. 이를 **`프로젝트 추가` 화면에서 제공자 저장소를 목록에서 골라** 추가하게 만든다. 고른 뒤에는 기존 `link_project` 흐름(서명, 배포 키, 서버 클론)을 **그대로** 쓴다.

## 원칙
- 추가의 실제 쓰기(서명, 배포 키 등록, 등록부 쓰기, 클론)는 `link_project` 그대로다. 이 계획은 **읽기 전용 목록과 선택 화면**만 더한다. `link_project`의 의미·한도(시간당 10)·실패 처리는 바꾸지 않는다.
- 목록은 읽기 전용이고 제공자의 응답 본문은 우리가 정한 필드만 골라 내보낸다(그 밖의 필드, 토큰, 오류 본문은 로그·응답에 없다).
- 허용 API 표에 **읽기 줄 두 개**만 더한다(아래 R-D3). 그 밖의 표 변경은 없다.

## 결정 (구현자가 다시 정하지 않는다)
- **R-D1 화면(웹).** `#/projects`의 `프로젝트 추가`를 눌렀을 때 화면 위쪽에 **출처 선택**(탭 두 개)을 둔다: `서버 폴더`(지금 화면 그대로, 기본값)와 `제공자 저장소`(새). `제공자 저장소` 탭: ① 제공자 선택(등록된 제공자 모두: GitLab·GitHub), ② 검색 입력(경로·이름 부분 일치, 입력 후 400ms 뒤 또는 Enter로 조회), ③ 저장소 목록(한 쪽 20개, `renderPager`; 첫 로딩은 스켈레톤; 불러오기 실패는 짧은 한국어 문장 + `다시 시도`), 각 행: 경로(`ui-code`), 이름, 배지(`이미 추가됨`(프로젝트 id 표시)·`비공개`/`공개`(GitHub만)·`보관됨`(GitHub만)). `이미 추가됨`과 GitHub `보관됨` 행은 선택 불가(비활성 + 이유). 행을 고르면 **기존 `기존 저장소 연결` 폼**(`startRemote('link', …)`)을 제공자와 원격 경로(`remote_path`)가 **미리 채워진 상태로** 연다(프로젝트 id는 저장소 이름에서 `registrymsg` 이름 규칙에 맞게 제안하되 사람이 고칠 수 있음). 이후 흐름(공개 범위, AI 전송, 서명 화면, 결과)은 지금 그대로. `기존 저장소 연결`의 직접 입력도 그대로 남긴다.
- **R-D2 broker 읽기 op `list_provider_repos`.** 인자(엄격) `{provider, search, page}`: `search`는 빈 문자열 또는 `[A-Za-z0-9 ._/-]{1,100}`(그 밖은 `bad_request`), `page`는 1~50. 서명 불필요, 비밀 없음, 새 시간당 제한 없음(읽기 종류; 제공자 호출은 기존 제공자 한도 방식), 응답 `{"provider","repos":[{"path","name","id","private":bool|null,"archived":bool|null,"added":bool,"project":string}],"page":int,"has_more":bool,"truncated":bool}`. 한 쪽 최대 50개. `added`/`project`: 등록부 프로젝트 행의 원격 경로가 그 저장소 경로와 같으면(GitLab 정확 일치, GitHub 대소문자 무시) true와 그 프로젝트 id, 아니면 false와 "". `private`/`archived`는 GitLab에서는 null(`simple=true` 응답에 없음), GitHub에서는 응답의 값. 제공자의 응답 필드 중 `id`, `path_with_namespace`/`full_name`, `name`, GitHub의 `private`, `archived`만 읽는다(모르는 필드는 무시, 필수 필드가 없거나 모양이 틀린 항목은 건너뛰고 `truncated:true`). 경로가 우리 규칙(`registrymsg.ValidRemotePathForKind`)에 맞지 않는 항목도 건너뛰고 `truncated:true`.
  - **GitLab**: `GET /api/v4/projects?simple=true&order_by=path&sort=asc&per_page=50&page=<page>&search=<search>`(`search`가 비면 키를 보내지 않는다; 서버 쪽 검색·쪽 나누기; `membership`·`owned` 필터는 쓰지 않는다: 토큰이 볼 수 있는 모든 프로젝트). `has_more`는 응답 항목이 50개일 때 true.
  - **GitHub**: `GET /user/repos?per_page=100&sort=full_name&affiliation=owner,collaborator,organization_member&page=<n>`를 최대 5쪽(500개) 읽어 `search`(소문자 부분 일치, `full_name` 대상)로 걸러 낸 뒤 요청 `page`의 50개를 잘라 돌려준다. 5쪽을 다 읽고 마지막 쪽이 가득 차 있으면 `truncated:true`. `has_more`는 걸러 낸 결과가 `page*50`보다 많을 때 true.
- **R-D3 허용 API 표(정확히 두 줄 추가, 읽기).** 새 별도 표(`gitlabSharedKeyRows` 방식): GitLab `GET projects`(쿼리 키 `simple`, `order_by`, `sort`, `per_page`, `page`, `search`만), GitHub `GET user/repos`(쿼리 키 `per_page`, `sort`, `affiliation`, `page`만; 기존 `POST user/repos`는 그대로 따로 있다). 기존 표들은 불변이고, 기존에 "목록 조회 없음"이나 "정확히 이 줄만"을 못 박는 시험(GitLab·GitHub 허용 표를 핀하는 시험들)은 **의도적으로** 갱신해 새 줄까지만 허용함을 다시 못 박는다. `GET projects`에 `membership`·`owned`·`archived`·`statistics`·`with_*` 같은 쿼리, 그리고 `POST/PUT/DELETE projects`(경로 없는 것)는 여전히 거절됨을 새 시험으로 고정한다.
- **R-D4 orchd API.** `GET /api/v1/providers/{id}/repos?search=<s>&page=<n>`: 읽기 인증만(쓰기 권한·CSRF 불필요), 사용자별 읽기 한도(시간당 120), 질의는 `search`와 `page`만(다른 키·중복 키·형식 위반은 broker에 가기 전에 400 `bad_request`), 응답은 broker의 것을 그대로(위 모양), 오류는 기존 한국어 매핑(`provider_unknown`, `provider_unreachable` 등). orchd의 broker 클라이언트에 op 추가, 대기 시간은 broker 60초·orchd 70초.
- **R-D5 하지 않는 것.** 여러 개를 한 번에 추가, 저장소 생성, 조직·그룹 단위 가져오기, 추가한 뒤 자동 클론 방식 변경, 서버 반영, 서버 설정 변경, 목록 캐시를 디스크에 저장.

## 시험
- Go: broker `list_provider_repos`(GitLab: 쿼리 정확히 위 키와 값, 빈 `search`면 `search` 키 없음, 서버 쪽 쪽 나누기와 `has_more`; GitHub: 5쪽 상한과 `truncated`, 부분 일치 걸러내기와 쪽 자르기, 대소문자 무시; 규칙 위반·필드 누락 항목 건너뜀; `added`/`project` 계산(GitLab 정확, GitHub 대소문자 무시); 인자 엄격성(`search` 문자·길이·`page` 범위); 응답에 토큰·제공자 본문·허용 밖 필드 없음; 제공자 오류 매핑), 허용 표(새 읽기 두 줄 정확히, 금지 쿼리·메서드 거절, 기존 표 불변), `TestOpAllowlist`에 연산 정확히 하나 추가, orchd 엔드포인트(읽기 인증, 질의 검증, 한도, 오류 문구), `TestConstantsAgreeWithWeb`에 새 경로 고정.
- 웹: 출처 탭(기본 `서버 폴더` 그대로, 기존 시험 통과), 제공자 선택·검색 지연·페이지 나누기, 스켈레톤·실패·`다시 시도`, 배지·비활성 행(이미 추가됨·보관됨)과 이유, 행 선택 시 연결 폼이 제공자·경로가 채워진 채 열림(잘못된 값은 거부), 프로젝트 id 제안이 이름 규칙에 맞음, 서명 흐름은 기존 그대로(대화상자 아님), 적대 문자열은 텍스트 노드, GitHub·GitLab 둘 다.
- 게이트: gofmt, go vet(+GOOS linux), `go test ./internal/... ./cmd/... -count=1 -race`(전체 트리), `node --test`, 1280/1024/390 캡처와 가로 넘침 0.
