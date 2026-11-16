# 저장소 동기화(병합 결과 가져오기) 계획

사용자 승인: 2026-11-16("1": 새 작업을 만들 때 자동으로 맞춘다).
상태: 로컬 구현 완료(`cf89a76`~`c30fa24`), 서버 반영 전. 결과는 `35-RESULTS-webconsole-W3d1.md` 끝의 "저장소 동기화 구현" 참고.

## 배경
서버 복제본(`/home/orch/repos/<이름>`)은 GitHub에서 PR이 병합돼도 `main`을 따라가지 않는다(fetch 기능이 없다). 작업의 base는 복제본의 HEAD라서, 병합 뒤 두 번째 작업은 병합 전 코드를 base로 삼아 충돌하거나 같은 변경을 다시 만든다(실서버 관찰: python-test-project PR #1 병합 뒤 서버 `main`은 `467a695`, GitHub는 `0f4562d`).

## 결정 (구현자가 다시 정하지 않는다)
- **S-D1 엔드포인트.** `POST /api/v1/repos/sync`, 본문 `{"repo":"<경로>"}`. 제출(`POST /tasks`)과 같은 인증·CSRF·주소 검사를 따른다. 서명은 없다(서버의 저장소를 읽기 전용 fetch하고 fast-forward만 한다). 사용자별 횟수 제한(분당 10회 등 기존 limiter 방식).
- **S-D2 대상.** 허용 루트 아래의 저장소(`ownRepo`와 같은 검사)이고, 등록부에서 제공자와 원격이 모두 있는 프로젝트(게시 resolver가 `remote`와 배포 키를 돌려주는 저장소)만. 그 밖(`toy`, `sample-app`, 정적 원격)은 `unsupported`로 답하고 아무것도 하지 않는다.
- **S-D3 동작.** (1) HEAD가 브랜치 위에 있어야 한다(분리된 HEAD면 `detached`). 브랜치 이름은 기존 `safeRefName` 검사를 통과해야 한다. (2) 이 저장소에 끝나지 않은 작업(queued~needs_approval 등 종료 상태가 아닌 것)이 있으면 `busy`, 작업 트리가 깨끗하지 않으면(`git status --porcelain` 비어 있지 않음) `dirty`. (3) `git fetch --no-tags --no-recurse-submodules -- <remote> +refs/heads/<branch>:refs/remotes/origin/<branch>`를 배포 키·고정된 known_hosts로 실행한다(게시와 같은 강화된 환경: 임시 HOME, `GIT_CONFIG_NOSYSTEM=1`, `GIT_CONFIG_GLOBAL=/dev/null`, `GIT_TERMINAL_PROMPT=0`, `GIT_ALLOW_PROTOCOL=file:https:ssh` 중 필요한 만큼, `-c core.hooksPath=/dev/null -c credential.helper= -c protocol.ext.allow=never`, `GIT_SSH_COMMAND`는 `publish.sshCommand`와 같은 형태). 30초 제한. (4) 결과 비교: 원격 == HEAD 이면 `up_to_date`; HEAD가 원격의 조상이면 `git merge --ff-only`(훅 끔)로 옮기고 `updated`(이전·새 HEAD 12자리 반환); 원격이 HEAD의 조상이면(로컬이 앞섬) `ahead`; 그 밖은 `diverged`. 어떤 경우에도 reset·checkout --force·merge(비 ff)·rebase를 하지 않는다. 작업 트리와 로컬 브랜치는 `updated`일 때만 바뀐다.
- **S-D4 응답.** `200 {"status":"<up_to_date|updated|ahead|diverged|dirty|busy|detached|unsupported>","head":"<12자리>","previous":"<12자리, updated일 때만>"}`. fetch 실패는 `502`가 아니라 `200 {"status":"failed"}`(고정 문구, git 출력·경로·원격 주소는 응답과 로그에 싣지 않는다). 잘못된 저장소는 기존 오류 코드 방식(`bad_repo` 계열)을 따른다.
- **S-D5 동시성.** 저장소마다 한 번에 하나(뮤텍스). 같은 저장소에 두 번째 요청은 기다리지 않고 `busy`.
- **S-D6 웹(새 작업).** 저장소를 고르면 자동으로 동기화를 한 번 호출하고(진행 중에는 제출 단추 비활성), 끝나면 저장소 목록의 HEAD를 다시 읽어 base 칸을 새 HEAD로 채운다. 상태 문구(한 줄): `up_to_date` "원격과 같은 최신 상태입니다", `updated` "원격의 새 커밋을 가져왔습니다 (이전 → 새 HEAD)", `ahead` "이 서버에만 있는 커밋이 있어 가져오지 않았습니다", `diverged` "원격과 갈라져 있어 가져오지 않았습니다. 관리자가 정리해야 합니다", `dirty` "작업 폴더에 저장하지 않은 변경이 있어 가져오지 않았습니다", `busy` "이 저장소의 작업이 진행 중이라 지금은 가져오지 않았습니다", `detached`, `failed` "원격에서 가져오지 못했습니다. 이전 상태로 진행합니다", `unsupported`는 문구 없음. `diverged`·`failed`·`dirty`·`busy`·`ahead`에서도 제출은 막지 않는다(사용자가 알고 진행). 문구는 짧게, 화면 규칙은 기존 폴리시(한 줄, 상태 + 다음 행동)를 따른다.
- **S-D6b CLI.** 이번 범위가 아니다.
- **S-D7 감사.** 기존 원장·로그 규칙: 한 줄 로그(`orchd: repo sync <status> <저장소 이름만>`), 비밀 없음. 원장은 바꾸지 않는다.

## 시험
- Go: 실제 git 임시 저장소 + 로컬 bare 원격(`file://`은 시험용 seam으로만 허용)으로: up_to_date / updated(ff) / ahead / diverged / dirty / busy / detached / unsupported / failed(없는 원격), 위험 입력(`repo`가 허용 루트 밖, 브랜치 이름에 `--`·공백, 훅 스크립트가 있는 저장소에서 훅이 실행되지 않음), 비 ff 상황에서 로컬이 절대 바뀌지 않음, 동시 두 요청.
- 웹: 저장소 선택 시 호출·문구·base 갱신·진행 중 제출 비활성, `unsupported`는 무소음, 오류 시 이전 상태로 진행.
- 게이트: gofmt, go vet(+GOOS linux), `go test ./internal/... ./cmd/... -count=1 -race -timeout 30m`, `node --test "internal/orch/web/test/*.test.js"`.

## 못 하는 것(이번 범위 밖)
- 갈라진 저장소를 자동으로 합치거나 reset하는 것, 수동 단추, CLI, GitLab/GitHub 외 원격.
