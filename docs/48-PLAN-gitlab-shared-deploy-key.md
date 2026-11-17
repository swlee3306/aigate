# GitLab 공용 배포 키: 이미 있는 키를 새 프로젝트에 켜기 — 계획

상태: 계획 확정, 구현 전 (브랜치 impl/glkey 예정)

## 배경 (실서버 확인 2026-11-17)
GitLab 쪽 배포 키는 서버 공용 키 하나(`/home/orch/orchd/ssh/id_gitlab_deploy.pub`, ED25519, 지문 `SHA256:eaTttiDj…`)다. 그 키는 이미 인스턴스에 `orch-vm key`(id 8)로 `sample-collector`에 등록돼 있다. GitLab 19.0.8은 **같은 키를 다른 프로젝트에 새 키로 추가하면 거절**한다: `POST /api/v4/projects/{id}/deploy_keys` → `400 {"message":{"deploy_key.fingerprint_sha256":["has already been taken"]}}`(`can_push` true/false 모두 동일, 관리자 계정 포함, 화면도 같은 문구). 그래서 GitLab에 **두 번째** 프로젝트를 만들려면 항상 `create_project`가 `deploy_key` 단계에서 `create_partial`로 끝난다(GitHub는 프로젝트마다 다른 키라 해당 없음). 이 결함은 지금까지 모의 GitLab 시험으로는 잡히지 않았다.
같은 계정으로 아래 순서를 실제 GitLab에서 시험해 모두 성공했다(2026-11-17, 지울 예정인 시험 프로젝트): `GET /deploy_keys?per_page=100&page=1`(200, 관리자 전용, 키 4개, 각 항목에 `id`, `title`, `key`, `fingerprint_sha256` 등) → `POST /projects/{id}/deploy_keys/{key_id}/enable`(201) → `PUT /projects/{id}/deploy_keys/{key_id}` body `{"can_push":true}`(200) → `GET /projects/{id}/deploy_keys?per_page=100&page=1`(200: 그 키, `can_push:true`). 토큰 계정은 관리자(`root`)다.
키의 줄 끝 주석은 다르다(우리 줄 `… orchd-deploy-key`, 등록된 키 `… orch-vm`): **키 종류와 본문(공백으로 나눈 앞 두 칸)만 비교**해야 한다.

## 범위
- 한다: `GitLabAPI.AddDeployKey`가 "이미 있는 키라서 거절"일 때 그 키를 찾아 이 프로젝트에 켜고 쓰기 권한을 맞춘다. `create_project`와 `link_project`가 같은 함수를 쓰므로 둘 다 고쳐진다.
- 안 한다: GitHub 경로 변경, 공개(public) 키 만들기, 키 삭제·수정(다른 프로젝트의 키), 서버 반영, 서버 설정 변경, 공용 키 교체.

## 결정 (구현자가 다시 정하지 않는다)
- **K-D1 언제 폴백하나.** `POST …/deploy_keys`가 `CodeGitLabRefused`이고 HTTP 상태가 `400` 또는 `422`일 때만. 그 밖의 오류(401·403·404·5xx·네트워크)는 지금처럼 즉시 반환(폴백 없음). 본문은 읽지 않는다(기존 설계: 비 2xx 응답 본문은 읽지 않음). 따라서 "이미 있는 키"인지 본문으로 판정하지 않고, 폴백이 **본문 일치로 그 키를 실제로 찾을 수 있을 때만** 진행한다(못 찾으면 원래 오류 그대로).
- **K-D2 폴백 순서.** (1) `GET /api/v4/deploy_keys?per_page=100&page=N`, N=1부터 최대 10쪽, 응답이 100개 미만이면 중단. 각 항목의 `key`에서 앞 두 칸(종류, 본문)이 우리 키 줄의 앞 두 칸과 같고 `id`가 양의 정수인 **정확히 하나**를 고른다(둘 이상이면 모호하므로 폴백 실패). 목록 요청이 거절되거나(관리자가 아니면 403) 못 찾으면 **원래 POST의 오류를 그대로 반환**. (2) `POST /api/v4/projects/{id}/deploy_keys/{key_id}/enable`, 성공 상태 201. (3) `PUT /api/v4/projects/{id}/deploy_keys/{key_id}` 본문 `{"can_push": <canPush>}`, 성공 상태 200(켜기 직후 항상 명시적으로 설정, false일 때도). (4) 확인: 기존 `ListDeployKeys`(프로젝트의 키 목록, 쪽 나눔)로 그 `key_id`가 있고 키 종류·본문이 우리 키와 같고 `can_push`가 요청한 값과 같을 것. 하나라도 어긋나면 `badResponse` 계열 오류(기존 함수가 쓰는 고정 오류).
- **K-D3 실패 후 상태.** (2) 이후 단계가 실패해도 되돌리지 않는다(만들던 프로젝트는 어차피 부분 결과로 orphan 기록되고 사용자가 정리한다; 다른 프로젝트의 키는 건드리지 않는다). 그 밖의 호출자 동작(`create_partial`/`apiFailKind`, 로그 `providerErrNote`)은 그대로.
- **K-D4 허용 API 표.** 새 표 `gitlabSharedKeyRows`(기존 `gitlabDeleteRows`·`gitlabMRRows`처럼 따로 두고 `allowed`가 함께 본다): `GET deploy_keys`(쿼리 `per_page`,`page`만), `POST projects/{id}/deploy_keys/{key_id}/enable`(쿼리 없음), `PUT projects/{id}/deploy_keys/{key_id}`(쿼리 없음). `{id}`, `{key_id}`는 기존 `reID`(숫자). **이 세 줄 외에 새 줄은 없다**; 전역 삭제·수정·키 생성 경로, 그룹·사용자·토큰 경로는 여전히 없다. 허용 표를 못 박는 기존 시험들(예: `TestOnlyDeleteRowsAddedToAllowlist` 계열, `TestGitLabMRAllowlistExactAndNoMerge`)과 같은 방식으로 새 표를 못 박고, 기존 표가 바뀌지 않았음도 확인한다. `PUT`은 새 메서드이므로 `do`·`allowed`·HTTP 계층에서 메서드 제한이 있으면 그 위치까지 함께 확인한다.
- **K-D5 정보 취급.** `GET /deploy_keys` 응답은 다른 프로젝트의 키 제목·공개 키를 담지만 **메모리 안에서 일치 검사에만** 쓰고 어디에도 기록·반환하지 않는다(로그에 키 id·제목·본문 금지; 고정 한 줄 로그 "GitLab: 이미 있는 공용 배포 키를 이 프로젝트에 켰습니다"는 허용, 번호 없이). 요청 본문은 키 줄을 담지 않는다(enable·PUT에는 키 줄이 없다).
- **K-D6 떼기와의 호환.** 기존 키 떼기(W3g/W3h)는 프로젝트의 키 목록에서 **본문으로** 찾아 `DELETE /projects/{id}/deploy_keys/{key_id}`로 이 프로젝트에서만 뗀다. 켜진 공용 키도 같은 목록에 나오므로 그대로 동작해야 한다(시험으로 확인; 코드 변경이 필요하면 최소로).
- **K-D7 하지 않는 것.** 공용 키를 공개 키로 승격, 관리자가 아닌 토큰을 위한 대체 경로, 키 생성 방식 변경, 이미 만들어진 부분 프로젝트 자동 정리.

## 시험 (모의 GitLab `c3GL` 확장)
- 폴백 성공(쓰기·읽기 각각): POST가 400 → 목록에서 찾음 → enable → PUT `{"can_push":…}` → 확인; `create_project`가 끝까지(`create_partial` 아님) 가고 등록부에 행이 생김. 요청 순서·본문 정확(키 줄이 enable·PUT 본문에 없음).
- 주석만 다른 키(종류·본문 같음)도 일치. 본문이 다른 키·종류가 다른 키는 불일치. 정확히 하나가 아니면(0개·2개) 원래 오류로 `create_partial`(단계 `deploy_key`), 로그에 `http_status=400` 유지.
- 목록 쪽 나눔(둘째 쪽에 키가 있음), 100개 정확히 채운 쪽 뒤 빈 쪽, 10쪽 상한 넘으면 폴백 실패.
- 목록이 403(관리자 아님) → 원래 오류. 목록 5xx → 원래 오류(또는 제공자 오류 코드; 기존 매핑 따름). enable 실패, PUT 실패, 확인 단계 불일치(다른 `can_push`, 목록에 키 없음) → `create_partial` + 로그에 새 호출의 상태.
- POST가 400이 아닌 거절(403 등)이면 폴백 호출 0회.
- `link_project`(기존 프로젝트 연결)도 같은 폴백으로 성공.
- 허용 표: 새 표 정확히 3줄, 기존 표 불변, `PUT`·`POST …/enable`이 다른 경로에는 거절(예: `/deploy_keys/{id}` 전역 DELETE·PUT, `/projects/{id}/deploy_keys/{id}/disable`), 쿼리 제한.
- 누출 시험: 가짜 GitLab 응답 본문·다른 키의 제목·본문·토큰 값이 로그·응답에 없음.
- 떼기: 켜진 공용 키를 이 프로젝트에서만 뗌(전역 DELETE 요청 0).
- 게이트: gofmt, go vet(+GOOS linux), `go test ./internal/broker -count=1 -race`, 허용 표를 쓰는 다른 패키지가 있으면 그것도.
