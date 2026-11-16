# W3d-1 구현 계획: 제공자에 연결된 프로젝트의 Draft MR/PR 자동 생성 (GitLab MR, GitHub PR)

상위: `19-DESIGN-webconsole-W3-projects.md` 4.4·4.6(자동 병합 설계; W3d를 둘로 나눈 것은 사용자 결정 2026-11-14), `31`·`33`(직전 결과). 사용자 승인: 2026-11-14("승인, 구현 시작해줘"). **병합은 W3d-2이고 이 계획에 없다.**

## 배경
- 병합 코드는 아직 없다. MR은 항상 Draft이고 설명문이 "orch never merges"라고 말한다(`internal/broker/mr.go`). (2026-11-16 이후 로컬: 본문은 한국어 고정 문구로 바뀌었다. 같은 뜻의 마지막 줄은 "병합은 사람이 합니다. orch는 이 PR을 병합하지 않습니다."이고, 선택 인자 `facts`의 숫자·경로·검사 이름만 더해진다. `docs/37-PLAN-pr-korean-summary.md`, 결과는 35번 끝.)
- `create_mr`은 **전역 GitLab 설정**(`broker.json`의 `gitlab`: 주소·토큰·`target_branch`·프로젝트 매핑) 위에 서 있다. 실서버 `broker.json`에는 `gitlab` 설정이 없고, 등록부 시대의 제공자(`example-group-gitlab`, `swlee3306-github`)와 연결되어 있지 않다. 그래서 MR은 서버에서 한 번도 돌아 본 적이 없다.
- GitHub는 PR을 만드는 코드가 없다.
- 등록부 시대의 제공자 클라이언트는 `providerForEntry(prov)`(`provider_iface.go`)로 얻고 `RepoProvider` 인터페이스(`DefaultBranch` 등)를 쓴다. GitHub 클라이언트(`githubapi.go`)에는 `DefaultBranch`가 있고 호출 허용 목록(`githubapi.go` allowlist)이 있다.

## 전역 제약
- 새 등록부 변경·새 연산·새 서명 필드·새 오류 코드 없음(등록부는 v5 그대로, orchd DB v8 그대로). `create_mr`의 요청·응답 모양(`iid`, `url`, `created`)도 그대로다.
- MR/PR은 **항상 Draft**이고 병합·수정·닫기 호출은 어떤 코드 경로에도 없다(허용 목록 시험이 가짜 서버에서 모든 요청을 확인한다).
- 비밀 취급: 토큰 값은 로그·오류·응답에 없다. 본문은 기존 비밀 검사를 그대로 거친다.
- 게이트: gofmt, go vet(+linux/darwin), `go test ./internal/... ./cmd/... -count=1 -race -timeout 30m` 완주(**항상 `-timeout 30m`**, 다른 무거운 작업과 동시에 돌리지 않는다), `node --test "internal/orch/web/test/*.test.js"`, `TestConstantsAgreeWithWeb` PASS(SKIP 없음), 변이는 복사본에서만.

## 정해 둔 결정 (구현자가 다시 정하지 않는다)
- **M-D1 분기.** `create_mr` 핸들러는 등록부에서 프로젝트를 찾은 뒤, 행에 **`Provider`와 `Remote`가 모두 있으면 제공자 경로**를 쓴다(전역 GitLab 설정이 있어도 제공자 경로가 우선). 그렇지 않으면 **기존 경로를 한 줄도 바꾸지 않고** 그대로 둔다(`GitLabProject` 매핑 + `Config.GitLab.Configured()`, 아니면 `repo_not_mapped`). `Remote == nil`(원격 삭제 뒤, 옛 행)은 `repo_not_mapped`.
- **M-D2 대상 브랜치.** 제공자 경로의 MR/PR 대상 브랜치는 **제공자에서 읽은 저장소의 기본 브랜치**다(`RepoProvider.DefaultBranch`, 매번 읽는다, 캐시 없음). 비어 있거나 읽지 못하면 `upstream_error`(아무것도 만들지 않는다). 원본 브랜치는 `orch/<작업번호>`로 고정(기존 `mrBranchRE` 검사 그대로, 같은 저장소 안의 브랜치만).
- **M-D3 Draft와 본문.** GitLab은 제목 `Draft: …`(기존 `buildMRTitle`)와 Draft 인자, GitHub는 PR 생성 인자 `draft: true`. 제목·설명 텍스트는 기존 `buildMRTitle`·`buildMRDescription`을 그대로 쓴다(둘 다 "병합하지 않는다"는 말이 이 단계에서도 참이다).
- **M-D4 멱등.** 기존처럼 작업당 하나: 먼저 열린 MR/PR을 같은 원본·대상으로 조회해 있으면 그것을 돌려주고(`created:false`), 없으면 만든다. 생성이 "이미 있음"(GitLab 409, GitHub 422)으로 실패하면 다시 조회해 그것을 돌려준다(기존 `errConflict` 처리와 같은 모양). `s.mrLock`(한 번에 하나)과 `s.State.CreateMR.Allow()`(속도 제한)는 그대로 쓴다.
- **M-D5 GitHub 호출 허용 목록(추가분만, 이 셋뿐).** `GET /repos/{owner}/{repo}/pulls`(쿼리 `head={owner}:{branch}&base={기본 브랜치}&state=open`; 소유자는 **등록부의 원격 경로**에서 온 값, 브랜치는 `orch/<n>` 검사를 통과한 값, 쿼리는 URL 인코딩), `POST /repos/{owner}/{repo}/pulls`(본문 `title`, `head`, `base`, `body`, `draft:true`), 그리고 이미 있는 `GET /repos/{owner}/{repo}`. `PATCH`·`PUT`·`DELETE`와 `…/merge`는 만들 수 없다.
- **M-D6 GitLab 제공자 경로.** 등록부 시대의 GitLab 클라이언트(`newGitLabAPI`, 호출 허용 목록 포함)에 MR 조회·생성을 더하고(`GET /projects/:id/merge_requests?…state=opened`, `POST /projects/:id/merge_requests`), 프로젝트는 행의 `remote.id`(없으면 인코딩한 `remote.path`)로 지정한다. 옛 전역 `GitLabClient`는 건드리지 않는다.
- **M-D7 오류.** 새 코드를 만들지 않는다: 기존 `bad_request`, `bad_branch`, `repo_not_mapped`, `looks_like_secret`, `rate_limited`, `upstream_error`, `bad_url`, `registry_unavailable`. 토큰 이름 없음·토큰 거부·권한 부족(GitHub 403/404)·제공자 연결 실패는 모두 `upstream_error`(고정 문장, 응답 본문·토큰을 싣지 않는다). 제공자 주소 검사(`bad_url`)·리다이렉트 비추종은 기존 클라이언트 규칙을 따른다.
- **M-D8 orchd.** orchd 쪽 `create_mr` 호출·`mr_state`·재시도(`RetryMR`)는 모양이 같다. 웹의 MR 표시 문구가 GitLab 전용이면 "MR/PR"로 일반화한다(작업 화면의 링크 문구만).
- **M-D9 서버 설정.** 변경 없음(`broker.json`·유닛·방화벽·정책). 단 `api.github.com:443`·GitLab 주소는 이미 열려 있다(W3e·W3c). 새 PR 호출이 막히면 `upstream_error`로 보인다.
- **M-D10 정책 관문(사용자 결정 2026-11-14, 구현 뒤 추가).** orchd는 정책 허용 목록(정책 파일이 없으면 `--publish-allow`)에 `draft_pr`가 있을 때만 broker에 `create_mr`을 보낸다. 없으면 broker 호출 없이 `mr_state=skipped`, `mr_code=policy`(orchd만의 코드; 저장 규칙에서 skipped가 가질 수 있는 유일한 코드)다. MR 훅과 재시도 끝점이 같은 관문을 지난다. 정책은 orchd 시작 때와 각 작업 시작 때 다시 읽는다. 실서버 허용 목록이 `[push_branch]`이므로 갱신 직후 MR/PR 생성은 꺼져 있다.
- **M-D11 본문 규칙(사용자 결정 2026-11-14, 구현 뒤 추가).** MR/PR 제목은 `Draft: orch task <n>`, 설명은 작업 번호·브랜치·head·판정과 고정 문장("orch never merges")뿐이다. 요청 문장(제목 힌트·요약)과 요청자는 서버 밖으로 나가지 않는다. orchd의 `create_mr` 인자는 그대로 보내고(선 위 계약 불변), broker는 비밀 검사만 하고 버린다. 옛 GitLab 경로에도 같이 적용된다(M-D3의 "기존 `buildMRTitle`·`buildMRDescription`을 그대로"를 대체). (2026-11-16 이후 로컬: 본문은 한국어 고정 문구로 바뀌었다. 같은 뜻의 마지막 줄은 "병합은 사람이 합니다. orch는 이 PR을 병합하지 않습니다."이고, 선택 인자 `facts`의 숫자·경로·검사 이름만 더해진다. `docs/37-PLAN-pr-korean-summary.md`, 결과는 35번 끝.)

## 검토 초점 (개별 시험이 놓치기 쉬운 것, 가능성 순)
1. 제공자가 연결된 행에서 **전역 GitLab 설정이 없어도** 동작하고, 제공자가 없는 행은 기존 결과(`repo_not_mapped`)가 그대로인가.
2. GitHub 쿼리/본문에 들어가는 값(소유자, 브랜치, 기본 브랜치, 제목)의 인코딩·주입: `head`에 다른 소유자(포크 PR)를 넣을 수 없는가, 브랜치에 `&`·`#`·공백·`:`이 들어갈 수 없는가.
3. 가짜 GitHub/GitLab 서버가 받은 **모든 요청**이 허용 목록의 (메서드, 경로 모양) 안인가(병합·수정·닫기 호출 0건), `draft:true`가 항상 실려 가는가.
4. 열린 PR이 이미 있을 때 새로 만들지 않는가, 생성 경합(422/409) 뒤 재조회, `s.mrLock` 아래 동시 두 요청이 하나만 만드는가.
5. 토큰 이름이 없거나 거부될 때, 제공자가 5xx일 때, 응답이 이상한 모양일 때 모두 고정된 `upstream_error`이고 토큰·응답 본문이 새지 않는가.
6. 기본 브랜치 이름이 의심스러운 값(공백, `..`, 비정상 길이)일 때 거부되는가.
7. 원격 삭제 뒤 행(`Remote==nil`)·`origin: legacy` 행에서 `repo_not_mapped`.

## Task 1 (M1): broker
**파일:** 수정 `internal/broker/mr.go`, `provider_iface.go`(+ 필요 시 `RepoProvider`에 조회·생성 추가), `githubapi.go`(PR 조회·생성 + 허용 목록 두 행), `gitlabapi.go`(MR 조회·생성 + 허용 목록 두 행), 시험.
- 시험(먼저 실패하는 것부터): `TestCreateMRUsesTheRegistryProviderWithoutGlobalGitLabConfig`, `TestCreateMRLegacyPathUnchanged`(제공자 없는 행, 전역 설정 없음 → `repo_not_mapped`), `TestCreateMRRemoteNilIsNotMapped`, `TestGitHubPRCreatedAsDraftAgainstDefaultBranch`, `TestGitHubPRExistingOpenPRIsReused`, `TestGitHubPRCreateConflictRereadsTheOpenPR`, `TestGitLabProviderMRCreatedAsDraftAgainstDefaultBranch`, `TestGitHubPRAllowlistExactAndNoMerge`(가짜 서버가 본 모든 요청), `TestGitLabMRAllowlistExactAndNoMerge`, `TestPRQueryInjectionRefused`(소유자·브랜치), `TestDefaultBranchSuspiciousRefused`, `TestMRUpstreamFailuresAreFixedCodesWithoutLeaks`(토큰 없음/거부/5xx/이상한 응답), `TestMRConcurrentRequestsCreateOne`.
- 커밋 `feat(broker): create Draft MR/PR through the registry provider (GitLab MR, GitHub PR)`.

## Task 2 (M2): orchd와 웹
**파일:** 수정 `internal/orch/steps/mr.go`(문구가 GitLab 전용일 때만), 웹 작업 화면(`internal/orch/web/static/views/*`: MR 링크 문구), 시험.
- 확인: orchd가 제공자 경로의 결과(`iid`, `url`, `created`)를 같은 `mr_state=created`로 기록한다(GitHub PR URL도 `http(s)` 검증을 통과한다), `repo_not_mapped`는 `mr_state=skipped`, 그 밖은 `failed`와 고정 코드이고 `RetryMR`이 그대로 동작한다. 웹 문구가 "MR"만 말하면 "MR/PR"로 고치고 시험으로 고정한다.
- 시험: `TestTaskViewShowsGitHubPRURL`, `TestMRStateFromProviderPathRecorded`(가짜 broker 응답), 웹 문구 시험.
- 커밋 `feat(orchd): show MR/PR links of provider-linked projects`.

## Task 3 (M3): 적대 시험, 결과(`docs/35`), 런북(`docs/10` 19장)
- 적대 시험과 변이 표(Draft 인자 빼기, 분기에서 `Remote` 검사 빼기, 대상 브랜치를 고정값으로, 소유자/브랜치 인코딩 빼기, 허용 목록에 병합 행 더하기, 제공자 없는 행을 제공자 경로로 보내기, 멱등 조회 빼기 등).
- 결과 문서 `docs/35-RESULTS-webconsole-W3d1.md`(본 것과 못 본 것 구분, 특히 "실서버·실제 GitHub/GitLab에서 처음 만나는 것": 기본 브랜치 응답 모양, 토큰의 PR 쓰기 권한, Draft PR 생성, 방화벽), 런북 `docs/10` 19장(W3h→W3d-1 갱신 순서: 등록부·DB 변경이 없으므로 orchd 정지 → 백업 → broker → orchd, 시험 절차: 새 GitHub 저장소를 만들고 작업 하나를 돌려 Draft PR이 생기는지, 롤백: 바이너리 복원만), `docs/19` 상태 줄.
- 커밋 `test: adversarial suite for W3d-1`, `docs: W3d-1 results and cutover runbook`.

## 자체 검토 기록
- 서명 필드·등록부·DB·오류 코드·`create_mr` 응답 모양을 건드리지 않으므로 혼합 버전(W3h orchd + W3d-1 broker, 반대)에서도 안전하다: 옛 orchd는 같은 요청을 보내고 broker가 분기한다.
- 이 경로는 실서버에서 한 번도 돌아 본 적이 없다(MR 자체가 서버에서 켜진 적이 없다). 시험은 가짜 서버로 하고 실제는 컷오버에서 처음 만난다고 문서에 적는다.
