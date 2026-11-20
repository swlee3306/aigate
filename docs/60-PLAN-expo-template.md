# Expo(모바일) 프로젝트 템플릿 + GitHub Actions 빌드 검증 — 계획

상태: 계획 초안, 구현 전(사용자 승인 대기). 결정일 2026-11-19.

## 사용자 결정
- **E1 범위**: 프로젝트 템플릿 + 게이트 시험 + GitHub Actions 빌드 검증(EAS 클라우드 빌드 포함).
- **E2 EAS 빌드 트리거**: 사람이 병합한 **main 푸시와 수동 실행(workflow_dispatch)에서만** EAS 토큰을 쓴다. PR에서는 시크릿 없는 검사만 돌린다.

## 원칙
- 템플릿 파일은 기존 템플릿처럼 코드 상수이고, 이름만 치환한다(`templates.go`, 이름 규칙 통과 뒤).
- EAS 토큰은 **이 도구가 다루지 않는다**(broker·orchd·로그·화면에 값이 없다). 사용자가 GitHub 저장소의 Secrets(`EXPO_TOKEN`)에 직접 넣는다. 도구는 시크릿 API를 호출하지 않으므로 허용 API 표는 바뀌지 않는다.
- AI가 만든 PR이 워크플로를 고쳐 토큰을 읽는 경로를 막는다: `.github/**`를 게이트 보호 경로(`protected`)에 넣고, EAS 빌드 워크플로는 `push: main`·`workflow_dispatch`에서만 돌고 `pull_request` 트리거에는 시크릿을 쓰는 단계가 없다. PR 워크플로의 `permissions`는 `contents: read`.
- GitHub 제공자 전용이다(GitLab은 Actions가 없다). GitLab 제공자에서 이 템플릿을 고르면 사유를 보이고 막는다.

## 결정 (구현자가 다시 정하지 않는다)
- **E-D1 템플릿 `expo`**: `app.json`, `package.json`(Expo SDK 고정 버전, jest-expo, typescript), `App.tsx`, `src/greeting.ts`와 시험, `tsconfig.json`, `eas.json`(profile `preview`), `.gitignore`, `README.md`, `.aigate.yml`. 의존성 버전은 구현자가 공식 문서(Context7)로 확인해 한 곳에 고정한다.
- **E-D2 게이트 시험**: 검사 VM(비밀 없음)에서 `npm ci` → 타입 검사(`tsc --noEmit`) → jest. 시험 파일·`package.json`·`eas.json`·`.github/**`는 보호 경로. 검사 VM에 Node·npm 레지스트리 접근이 있는지 구현 전에 확인한다(없으면 사용자에게 보고).
- **E-D3 워크플로 2개**: `check.yml`(pull_request, 시크릿 없음: `npm ci`, tsc, jest, `npx expo export`), `eas-build.yml`(push main + workflow_dispatch, `EXPO_TOKEN` 사용, `eas build --profile preview --non-interactive`). 워크플로 파일은 GitHub 쪽 저장소 생성 때 커밋하며, 토큰에 `workflow` 권한이 필요한지 구현 전에 확인한다.
- **E-D4 시크릿 안내**: 프로젝트 만들기 결과 화면에 "`EXPO_TOKEN`을 GitHub 저장소 Settings → Secrets에 넣어야 EAS 빌드가 돕니다" 고정 문장을 보인다(값은 입력받지 않는다).
- **E-D5 하지 않는 것**: 시크릿 자동 등록, PR에서 EAS 빌드, 스토어 제출, 서버 반영, 서버 설정 변경.

## 구현 전에 확인할 것 (사실 확인, 사용자 결정 아님)
1. 검사 VM의 Node/npm 사용 가능 여부와 레지스트리 접근.
2. broker의 GitHub 토큰 범위로 `.github/workflows/*` 커밋이 되는지(`workflow` 권한).
3. Expo SDK·jest-expo 호환 버전(공식 문서 기준).

## 시험
- Go: 템플릿 파일 목록·치환·이름 규칙, GitLab 제공자에서 거절, 보호 경로에 `.github/**`와 시험·설정 파일, 허용 API 표 불변.
- 웹: 템플릿 선택지(GitHub일 때만), 시크릿 안내 문장.
- 템플릿 자체: 새 시험 저장소를 만들어 게이트가 초록이 되는지, 시크릿 없이 `check.yml`이 초록이 되는지(실서버 시험은 별도 승인).
- 게이트: gofmt, go vet(+GOOS linux), `go test ./internal/... ./cmd/... -count=1 -race`(종료 코드 직접 확인), `node --test`.

## 사실 확인 결과 (2026-11-19)
1. **검사 실행 위치와 Node**: 게이트는 별도 검사 VM이 아니라 **orchd가 도는 orch-vm 자신**에서 돈다(`executor_local.go`가 유일한 실행기). orch-vm에는 **Node/npm이 설치돼 있지 않다**(`/usr/local/bin`엔 `orch-broker`만, `which node` 없음). npm 레지스트리(`registry.npmjs.org`)는 접근된다(HTTP 200). 자원: 디스크 여유 4.0GB(전체 8.7GB), 메모리 2GB. 게이트는 base와 head 워크트리 각각에서 `setup: npm ci`를 하므로 node_modules가 두 벌 생긴다. Expo가 요구하는 Node는 `^22.13 || ^24.3 …`.
2. **`.github/workflows` 커밋 권한**: 토큰 값을 읽을 수 없어 확인하지 못했다. 새 시험 저장소를 실제로 만들어 커밋해 보면 알 수 있다(승인 필요). 클래식 토큰은 `workflow` 범위, 세분화 토큰은 Workflows 쓰기 권한이 있어야 한다.
3. **버전(npm 레지스트리, 오늘)**: jest-expo 58.0.15(peer: jest ^29||^30, `@react-native/jest-preset ^0.88.1`), jest 30.5.2, react-native 0.88.1, react 19.3.1, typescript 7.0.2. 구현 때 `npx expo install`이 정하는 SDK 호환 버전을 기준으로 고정한다(위는 참고값).

## 막힌 점
orch-vm에 Node를 설치하지 않으면 expo 템플릿의 게이트 시험이 돌지 않는다. 서버 변경이라 사용자 승인이 필요하다(결정 대기).

## 구현·시험 결과 (2026-11-19)
- **Node 설치(승인됨)**: orch-vm에 공식 바이너리 Node v22.23.5(sha256 검증)를 `/opt/node-v22.23.5-linux-x64`에 풀고 `/opt/node22`와 `/usr/local/bin/{node,npm,npx}` 심볼릭 링크를 만들었다. 되돌리기: 링크 3개와 `/opt/node*` 삭제. apt는 건드리지 않았다.
- **자원 시험(서비스 사용자 orch, 서버)**: `npm ci --ignore-scripts` 51초·최대 450MB, tsc 4초·205MB, jest 6초·206MB, 한 벌 디스크 786MB, OOM 없음. 게이트는 검사 2개 × base·head로 `npm ci`를 4번 하므로 약 3.5분, 디스크는 워크트리가 정리되는지에 따라 최대 1.6GB(여유 3.0GB, 스왑 없음). 실제 게이트 실행은 시험 저장소가 필요해 아직 하지 않았다.
- **구현**: `registrymsg.Templates`에 `expo`, `broker/templatedata/expo/`(go:embed, 파일 14개), `package-lock.json`만 한도 1MiB(`maxLockfileBytes`), GitLab 제공자에서 `not_supported_for_provider`, 웹 폼은 expo가 GitHub 전용이며 선택하면 EXPO_TOKEN 안내 문장을 보인다.
- **시험**: broker·registrymsg·web·api Go 시험 통과, node 476개 통과, gofmt·vet 통과. 맥에서 템플릿 파일 그대로 `npm ci`·tsc·jest-junit·`expo export` 통과.
- **미확인**: `.github/workflows` 커밋 권한(토큰 범위), 실제 게이트 초록, GitHub Actions 실행, EAS 첫 빌드(`eas init`과 자격 증명 필요, README에 안내).

## 실서버 시험 1 (2026-11-19~20)
사용자가 콘솔에서 GitHub `swlee3306/expo-test-app`(비공개, 템플릿 expo)을 만들었다. 결과: 그룹 확인·저장소 만들기·**첫 커밋과 기본 브랜치 완료**, `main 브랜치 보호` **실패**, 이후 배포 키·등록·복제는 실행 안 됨(부분 생성, 이 도구는 지우지 않음).
- **확인됨**: 토큰에 `.github/workflows` 커밋 권한이 있다(저장소에 파일 14개와 `check.yml`·`eas-build.yml` 모두 올라감). 템플릿 파일이 GitHub 쓰기 규칙을 통과한다(락파일 포함).
- **발견(expo와 무관, 기존 설계)**: 브랜치 보호는 GitHub 무료 요금제의 **비공개 저장소에서 쓸 수 없어**(docs/19) `create_project`가 닫힌 채로 실패한다. 즉 이 도구는 지금 무료 요금제에서 비공개 GitHub 저장소를 만들 수 없다(공개는 가능). 선택지: 공개로 만들기 / 유료 요금제 / 룰셋 대안 설계(별도 결정).
- **이어가는 방법**: 연결(link) 흐름은 브랜치 보호를 호출하지 않으므로(`EnsureProtectedMain`은 `create_project`에서만 호출) 올라간 저장소를 `기존 저장소 가져오기`로 등록하면 삭제·재생성 없이 시험을 이어갈 수 있다. 이때 `main` 보호는 없는 상태다.

## 실서버 시험 2 (2026-11-20)
사용자가 개인 계정을 GitHub Pro로 올리고(월 $4), 부분 생성된 저장소를 지운 뒤 같은 값으로 다시 만들었다. **생성이 끝까지 성공**: broker `op=create_project ok dur=20.6s`(이전 시도는 `step=protect provider_code=github_refused http_status=403`), 등록부에 `expo-test-app`(kind registered, provider swlee3306-github, origin created), 서버 클론 `/home/orch/repos/expo-test-app`에 파일 14개(락파일 포함), GitHub에서 비공개 저장소, `main` 브랜치 보호 규칙 1개(`Branch protection rules: main`), 배포 키 `orchd expo-test-app`. 즉 Pro 업그레이드로 비공개 저장소 생성이 해결됐다.
미확인: 게이트 실행(서버의 Node로 `npm ci`·tsc·jest), PR이 만들어질 때 `check.yml`이 시크릿 없이 도는지, `eas-build.yml`이 토큰 없을 때 건너뛰는지(main 푸시 때 도는지).

## 실서버 시험 3: 작업 75와 PR (2026-11-20)
`expo-test-app`에 작업 75("greet 함수와 시험 추가")를 제출. 결과: 에이전트 628초(이전 작업들은 전체 76~80초; 이유 미확인), 게이트 1차 `check_weakened`(보호 파일 `src/greeting.test.ts` 변경 → 사람 승인 필요, 설계대로), 사용자가 패스키로 승인 → 재검증 `verdict ok`(위반 0, 승인 1) → `push_branch` → Draft PR #1 `orch task 75` → AI 리뷰 3개(openai·claude·codex) 게시.
- 게이트 검사: `unit`(jest) base 1개·head 2개 통과, `typecheck`(tsc) 통과. 검사 시간 base 47s/32s, head 32s/30s(검사 2개 × `npm ci`).
- GitHub Actions: `check #1`(pull_request) 47초 성공(시크릿 미사용, 주석 1개: Node.js 20 deprecated 경고 = actions/checkout·setup-node v4 런타임), `eas-build #1`(첫 커밋 push to main) 10초 성공, 주석 `EXPO_TOKEN secret is not set, skipping the EAS build`. 즉 토큰 없을 때 건너뛰는 동작 확인.
- PR #1은 Draft로 열려 있고 병합하지 않았다(사용자 결정).

### 정정 (중요)
이 문서의 "사실 확인 결과 1"과 Node 설치는 **전제가 틀렸다**. "게이트는 orch-vm 자신에서 돈다(`executor_local.go`가 유일한 실행기)"고 적었지만, 실제 검증은 **시험 VM(`--test-host`, 스냅샷 `test-vm-clean3`)을 복원해서 거기서 돈다**(작업 75 이벤트: `restore 54s (delete_server, create_volume, create_server, wait_ssh) | gate 79s`). 근거: orch-vm에 `/home/orch/.npm`이 없고 `node_modules`도 새로 생기지 않았으며, 시험 VM의 `npm ci`·jest·tsc는 시험 VM의 Node로 통과했다(그 VM에 Node가 이미 있다). 따라서 orch-vm에 설치한 Node v22.23.5(`/opt/node22` 등)와 자원 시험은 이번 기능에 **필요하지 않았다**. 원인: `executor_local.go`만 읽고 orchd의 `--test-host` 파이프라인(복원된 시험 VM)을 확인하지 않았다.

### 정리 (2026-11-20, 사용자 승인 "제거해줘")
비종료 작업 0개 확인 후 orch-vm에서 Node를 제거: `/usr/local/bin/{node,npm,npx}`(링크가 `/opt/node22/…`를 가리키는 것만 확인하고 삭제), `/opt/node22`, `/opt/node-v22.23.5-linux-x64`. 이후 `/usr/local/bin`에는 `orch-broker`만, `/opt`는 비어 있고 `which node npm npx`는 없음, 디스크 여유 3.9GB, orchd·broker active(재시작·설정 변경 없음). 서비스 영향은 없다(게이트는 시험 VM의 Node를 쓴다).
