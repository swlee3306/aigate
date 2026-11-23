# 에이전트 의존성 준비(dependency staging) — 설계

상태: 설계 초안, 구현 전(사용자 검토 대기). 작성일 2026-11-23. 코드와 서버는 이 문서가 승인되고 M0(가설 검증)이 끝나기 전에는 바뀌지 않는다.

## 1. 문제와 근본 원인

사용자 질문: "작업 툴로 개발하는데 왜 실패가 나는가." 증상은 여러 가지(작업 76 네트워크, 78 문서 순서, 81~83 시험·셰이더 오류, 사람이 만든 참고 문서·의존성 PR)였지만 **뿌리는 하나**다.

> **에이전트의 작업 공간이 프로젝트의 의존성 없이 만들어진다.** 에이전트는 셸(`Bash`)을 쓸 수 있지만(`agent-runner`의 `--allowedTools "Bash,Edit,Write,Read,Glob,Grep"`) 작업 공간은 `prepare`가 **git 번들 하나**로 만든다. `node_modules`는 git에 없으므로 에이전트는 `tsc`와 `jest`를 돌릴 수 없고 라이브러리 타입도 읽을 수 없다. 코드가 처음 실행되는 곳은 게이트(검사 VM)다.

이 설계의 숨은 가정은 "프로젝트의 검증이 도구체인만으로 오프라인에서 돈다"였다. go, python, node 템플릿이 모두 "의존성 없음"으로 만들어진 이유다. 실제 프로젝트(expo 앱은 npm 패키지 약 1,000개)는 이 가정을 깬다.

### 데이터 (2026-11-23, 운영 DB의 작업 결과)
| 프로젝트 | 성공 | 실패 | 성격 |
|---|---|---|---|
| sample-app | 26 | 1 | 의존성 없음 |
| python-test-project | 8 | 1 | 표준 라이브러리 |
| toy | 16 | 2 | |
| film-cam | 3 | 5 | npm 패키지 1,000여 개 |

(`repair-test`의 실패는 복구 시험용으로 일부러 깨뜨린 저장소라 제외.) film-cam의 최근 실패 3건(81~83)은 모두 "에이전트가 돌려 볼 수 없는 코드의 오류"였다: 셰이더 변수 선언 순서, 시험의 위치 비교 오류, 임의의 문자열 개수 기준. **인과를 실험으로 증명한 것은 아니다**(프로젝트가 서로 달라 다른 요인도 섞여 있다). 그래서 구현 전에 M0에서 먼저 확인한다(8장).

### 이 설계가 해결하는 것과 해결하지 않는 것
- 해결: 에이전트가 제출 전에 자기 코드의 `tsc`·`jest`(CanvasKit 픽셀 시험 포함)를 직접 돌려 본다. 라이브러리 타입을 읽는다(사람이 만든 참고 문서 불필요). 의존성 PR 외의 사람 보정이 줄어든다.
- 해결하지 않음: 기기 전용 동작(카메라, 실제 GPU)은 에이전트도 게이트도 못 본다(사람이 기기에서 확인). 에이전트가 새 의존성을 **추가**하는 것(여전히 사람이 PR로).

## 2. 원칙

1. **에이전트 VM의 네트워크는 바뀌지 않는다.** 허용 목록(LLM API 도메인, Ubuntu 저장소)은 그대로. 위협 모델("에이전트는 프롬프트 주입 등으로 악의적으로 행동할 수 있다", docs/07 8장)을 약화하지 않는다.
2. **신뢰의 근거는 락파일의 해시다.** `package-lock.json`의 항목마다 sha512 무결성 값이 있고 npm은 캐시에서 읽을 때 이를 검증한다. 그래서 전송 경로나 캐시가 변조되어도 `npm ci --offline`은 **실패할 뿐 변조된 코드를 설치하지 않는다.** 이것이 끝에서 끝까지의 보증이다.
3. **설정(setup)은 에이전트가 실행되기 전에, 에이전트와 무관하게 한다.** 에이전트가 쓴 코드도, 저장소가 정한 명령도 네트워크가 있는 환경에서 실행되지 않는다. 명령은 래퍼에 **고정**되어 있고 저장소가 바꿀 수 없다.
4. **의존성 변경은 계속 사람의 PR로만 일어난다.** 락파일은 사람이 병합한 기준 커밋의 것만 쓴다. 지금의 정책("의존성은 사람 승인")과 일치한다.
5. **게이트는 바뀌지 않는다.** 검사 VM은 지금처럼 깨끗한 환경에서 `npm ci --ignore-scripts`부터 다시 한다. 에이전트의 `node_modules`는 어떤 결과에도 영향을 주지 않는다(커밋되지 않고, 게이트가 새로 설치함).

## 3. 개요

```
[락파일이 바뀔 때만]                                   [작업마다]
 orchd ── restore ──▶ 검사 VM(레지스트리 O)             orchd ── prepare(번들 + deps=<해시>) ──▶ 에이전트 VM
   (stage-build: 깨끗한 폴더에 package.json과              wrapper: 번들 풀기
    package-lock.json만, npm ci --ignore-scripts          → 깨끗한 폴더에서 npm ci --offline --ignore-scripts
    --cache C)                                              --cache <해시 캐시>  (네트워크 없음, 약 11초(맥 기준))
   tar(C) ──스트림(orchd 경유, 디스크에 안 둠)──▶ 에이전트 VM: stage-store <해시> → /srv/aigate/cache/npm/<해시>/
                                                          → node_modules를 작업 공간으로 이동, git 제외 설정
                                                        run: 에이전트가 tsc/jest를 직접 실행 (오프라인)
                                                        collect/verify: 지금과 같음 (게이트가 새로 설치)
```

- **캐시 키:** `package-lock.json`의 sha256(기준 커밋 기준). 같은 락파일이면 작업마다 다시 만들지 않는다.
- **캐시가 이미 있으면:** 검사 VM 복원(약 55초), 빌드, 전송이 모두 생략되고 작업당 추가 비용은 `npm ci --offline` 시간뿐이다.

## 4. 결정 (구현자가 다시 정하지 않는다)

- **D1 대상 범위(v1): npm만.** 기준 커밋에 `package.json`과 `package-lock.json`(lockfileVersion 2 또는 3)이 있을 때. `workspaces` 키, `file:`·`git+`·tarball URL 의존성이 락파일에 있으면 준비를 건너뛰고(`deps=skipped:unsupported`) 지금처럼 진행한다. go와 python은 이미 오프라인 도구체인으로 도는 것이 확인돼 있어 v1에서 다루지 않는다.
- **D2 명령은 고정.** 검사 VM: 깨끗한 새 폴더에 기준 커밋의 `package.json`과 `package-lock.json`만 내려받고(`git show <sha>:path`), `npm ci --ignore-scripts --no-audit --no-fund --userconfig <빈 파일 A> --globalconfig <빈 파일 B> --registry https://registry.npmjs.org/ --cache <C>`를 실행한다. 저장소의 `.npmrc`는 읽히지 않는다(폴더에 없으므로). 에이전트 VM: 같은 방식의 깨끗한 폴더에서 `npm ci --offline --ignore-scripts --no-audit --no-fund --userconfig <빈 파일 A> --globalconfig <빈 파일 B> --cache <해시 캐시>`.
- (정정 2026-11-23, M0에서 확인) npm은 `--userconfig`와 `--globalconfig`에 **같은 파일을 주면 거부**한다(`/dev/null` 두 번은 안 됨). 서로 다른 빈 파일 두 개를 쓴다.
- **D3 캐시 형식: npm 캐시(cacache) 디렉터리.** 약 434MB(측정, 14.G). 대안인 `node_modules` 압축본은 1.4GB(압축 408MB)이고 심볼릭 링크(`.bin`)가 있어 압축 해제 안전성이 더 복잡하다. **캐시 방식은 두 VM의 npm 버전 호환성에 의존한다**(에이전트 VM은 node v22.23.4 / npm 9.2.0 확인, 검사 VM은 미확인). 호환이 안 되면 대안(`node_modules` 압축본)으로 전환한다(M0에서 확인).
- **D4 전송: orchd 경유 스트림.** 검사 VM의 `stage-build` 표준 출력을 orchd가 에이전트 VM의 `stage-store` 표준 입력으로 연결한다(ssh 두 개, orchd 디스크에 쓰지 않음; orch-vm 디스크 여유가 3.8GB뿐). 새 스트리밍 호출이 필요하다(현재 `remote.SSH.call`은 응답을 메모리에 모으고 상한이 있다). 크기 상한 1GiB, 제한 시간 15분.
- **D5 에이전트 VM 저장.** `/srv/aigate/cache/npm/<해시>/`. 임시 폴더에 풀고 `.complete` 표지를 쓴 뒤 원자적으로 이름을 바꾼다. 마지막으로 쓴 3개만 보관(오래된 것부터 삭제). 압축 해제는 일반 파일과 폴더만 허용하고, 절대 경로·`..`·링크·장치 파일이 있으면 통째로 거부한다.
- **D6 작업 공간 연결.** `prepare`가 번들을 풀고 체크아웃한 뒤(지금과 같음) 임시 폴더에서 설치하고 `node_modules`를 작업 공간으로 옮긴다(같은 파일 시스템의 이동). 작업 공간의 `.git/info/exclude`에 `node_modules/`를 쓴다(래퍼의 `git add -A`가 `.gitignore`가 빠진 프로젝트에서 수백 MB를 커밋하는 것을 막는다; 게이트의 `**/node_modules/**` 내장 보호는 그대로).
- **D7 정리.** 새 `prepare`는 다른 작업의 `node_modules`를 최근 2개만 남기고 지운다. 디스크 여유가 5GiB 미만이면 준비를 건너뛰고 `deps=skipped:disk`로 진행한다.
- **D8 실패 처리는 best-effort.** 준비가 실패하면 작업은 **계속** 진행하되(지금과 같은 "눈먼" 실행) 작업 이벤트에 `deps: skipped|failed(<고정 사유 코드>)`를 남기고 콘솔 작업 상세에 한 줄로 보인다. 이유: 레지스트리 장애 같은 일시 문제로 모든 작업이 막히면 안 된다. 사유 코드는 고정 집합: `no_lockfile`, `unsupported`, `disk`, `build_failed`, `transfer_failed`, `install_failed`, `integrity`.
- **D9 점진 도입.** orchd 플래그 `--agent-stage=off|auto`(기본 `off`). `off`면 오늘과 완전히 같다(래퍼의 새 명령도 호출하지 않는다). M0 검증 뒤에만 `auto`로 켠다. 정책 파일(`policy.yml`)은 바꾸지 않는다(정책 해시 불변).
- **D10 호환성.** 새 `agent-runner`는 인자가 없는 `prepare <task>`를 지금과 똑같이 처리한다(옛 orchd와 호환). 새 orchd가 옛 래퍼를 만나면(`prepare`에 `deps` 인자를 보내 래퍼가 거절) 한 번 인자 없이 재시도하고 `deps: skipped(old_wrapper)`를 남긴다.

## 5. 변경 지점

1. **`infra/agent-runner/agent-runner` (root 소유로 설치되는 강제 명령 래퍼):** 명령 추가 `stage-have <sha256>`(있으면 `STAGE-HAVE`/`STAGE-MISSING`), `stage-store <sha256>`(stdin tar), `prepare <task> deps <sha256>`; 입력 검증 정규식, 크기·디스크 검사, 위 D2~D7. 재설치(`infra/agent-runner/install.sh`)가 필요하다.
2. **`internal/remote` (검사 VM 쪽 `wrapper` bash 문자열):** `stage-build <sha>` 모드. 래퍼가 Go 소스 안에 있으므로 검사 VM에 설치할 파일은 없다(orchd 교체로 반영). 기준 커밋이 검사 VM의 bare 저장소에 있어야 하므로 기존 `Prepare`(번들 전송)를 먼저 호출한다.
3. **`internal/orch/vm/agent.go`:** `AgentVM.StageHave`, `StageStore(ctx, hash, r io.Reader)`, `Prepare(..., deps string)`. **`internal/orch/steps/steps.go` `prepare`:** 락파일 해시 계산, `stage-have`, 필요하면 검사 VM 복원과 `stage-build` → `stage-store` 스트림, 그리고 `prepare ... deps`. 작업 이벤트에 `deps` 결과 기록.
4. **orchd 설정:** `--agent-stage` 플래그와 `cmd/orchd/main.go` 연결. **콘솔:** 작업 상세에 "의존성 준비: 성공/건너뜀/실패(사유)" 한 줄(웹, 읽기 전용).
5. **문서:** `docs/10` 새 장(설치 순서, 롤백), `infra/agent-runner/README.md`.

## 6. 보안 분석

| 위협 | 대응 |
|---|---|
| 에이전트가 프롬프트 주입 등으로 네트워크 유출을 시도 | 에이전트 VM의 방화벽은 바뀌지 않음. 준비 단계는 에이전트 실행 전에 끝나고 네트워크를 쓰지 않음(`--offline`) |
| 저장소의 `.npmrc`/스크립트로 임의 명령 실행 | 깨끗한 폴더에 `package*.json`만 두고 설치(`.npmrc` 없음), `--ignore-scripts`, 명령 고정 |
| 검사 VM에서 악성 패키지 설치 | 사람이 병합한 락파일의 sha512 무결성 값이 정확히 같은 패키지만 설치됨(게이트가 이미 같은 방식으로 설치) |
| 전송 중 또는 캐시 변조 | `npm ci --offline`이 락파일의 무결성 값으로 검증해 실패(`integrity`). 변조본이 설치되지 않음 |
| 에이전트가 공유 캐시를 지우거나 망가뜨려 다음 작업을 방해 | 안전하게 실패(DoS 수준). 설치 실패 시 해당 해시를 `stage-have`가 없다고 답하도록 표지를 지우고 한 번 재준비. 캐시는 에이전트 계정이 쓰는 같은 소유자이므로 완전한 차단은 아님(알려진 한계) |
| 압축 해제로 경로 탈출 | 일반 파일·폴더만 허용, 절대 경로·`..`·링크 거부, 임시 폴더에서만 풀기 |
| 디스크 고갈 | 크기 상한 1GiB, 캐시 3개, `node_modules` 2개, 여유 5GiB 미만이면 건너뜀 |
| `node_modules`가 커밋에 섞여 게이트·수집이 막힘 | `.git/info/exclude`, 게이트의 내장 보호(F7), 수집의 크기 상한 |

**위협 모델 변화:** 에이전트가 사용할 수 있는 것이 늘어난다(설치된 패키지의 코드를 에이전트가 실행할 수 있다). 이미 에이전트는 임의의 셸 명령을 같은 VM에서 실행할 수 있으므로 새로운 권한은 아니다. 새로 가능해지는 것은 "락파일의 패키지 코드(검증된 해시)를 실행"이다.

## 7. 자원 (측정과 미측정)

- 측정(맥, film-cam 락파일): `node_modules` 1.4GB(압축 408MB), npm 캐시 434MB, `npm ci`(캐시 없음) 42초, **`npm ci --offline`(캐시 있음) 11초**.
- 미측정: 에이전트 VM과 검사 VM의 실제 디스크 여유·CPU·메모리, 두 VM 사이 전송 속도, VM에서의 `npm ci --offline` 시간(맥보다 느릴 것), 검사 VM의 npm 버전.
- 추정(검증 필요): 락파일이 바뀐 첫 작업에 +2~4분(복원 약 55초, 빌드 약 1분, 전송), 그 뒤 작업은 +수십 초.

## 8. 가설 검증 (M0, 코드 변경 전)

인과를 먼저 확인한다. 가장 싼 방법: 에이전트 VM에서 **수동으로** 한 번 해 본다.
1. 에이전트 VM에 root로 접속해(방법 확인 필요: 현재 관리자 경로는 래퍼뿐) 디스크 여유, npm 버전, 캐시를 올릴 위치를 측정한다.
2. film-cam의 현재 락파일로 맥에서 만든 npm 캐시 434MB를 올리고, 임시로 수정한 `prepare`(또는 수동 명령)로 `npm ci --offline`이 에이전트 VM에서 되는지, 시간은 얼마인지 확인한다.
3. 같은 요청(작업 81 계열)을 다시 제출해서 에이전트가 **스스로 `jest`를 돌려 보고 고치는지**, 첫 제출에 게이트를 통과하는지 본다. 이것이 가설의 직접 증거다.
4. 결과가 가설과 다르면(예: 에이전트가 설치본이 있어도 시험을 돌리지 않음) 이 설계를 접고 다른 원인을 다시 찾는다.
M0는 에이전트 VM을 수동으로 바꾸는 일이라 **별도 승인**을 받는다.

## 9. 단계

- **M0** 가설 검증(위, 수동, 승인 필요)
- **M1** 래퍼 두 개(`agent-runner`의 새 명령, 검사 쪽 `stage-build`) + 시험(가짜 npm과 임시 폴더로 래퍼를 직접 실행하는 셸 시험, 압축 해제 거부 시험, 무결성 실패 시험)
  - (2026-11-23 기록) **M1 구현 완료**(브랜치 `impl/stage-m1`, 병합·반영 전): 두 래퍼와 Go 쪽 `StageBuild`·틀 파서, 시험. 상세와 설계와 다른 점은 docs/35 마지막 절. **미룬 것**: orchd 쪽(`AgentVM.StageHave/StageStore/Prepare(..., deps)`, `steps.prepare`, 두 ssh의 스트림 연결, `--agent-stage`, 이벤트 기록, 옛 래퍼 재시도)은 M2; 운영 에이전트 VM의 래퍼 교체(M0 실험본 대체)와 콘솔 표시는 M3; 실제 VM·레지스트리 검증은 하지 못했다. M2가 알아둘 것: `prepare ... deps`는 설치가 최대 600초라 orchd의 prepare 호출 제한(현재 10분+Grace)을 넘길 수 있다.
- **M2** orchd 단계(`prepare`)와 스트리밍, 이벤트 기록, `--agent-stage` 플래그, 단위·통합 시험(가짜 VM)
  - (2026-11-23 기록) **M2 구현 완료**(브랜치 `impl/stage-m2`, 병합·반영 전): `AgentVM.StageHave/StageStore/PrepareDeps`, `steps.prepare`의 자동 모드(락파일 해시, 두 ssh를 `io.Pipe`로 이은 스트림, 옛 래퍼 재시도, 이벤트 `deps:`), `--agent-stage=off|auto`(기본 `off`), 작업 상세의 읽기 전용 한 줄, 시험(가짜 VM + 진짜 래퍼). 상세와 설계와 다른 점은 docs/35 마지막 절, 사용법은 docs/10 29장. **M3에 남은 것**: 운영 에이전트 VM의 `agent-runner` 재설치(M0 실험본 교체, 캐시 소유자 확인), orchd 반영과 `auto`로 켜기, 실제 VM·레지스트리·두 VM 사이 전송의 실측(처리량, 시험 VM의 npm 버전과 `--libc`, 하드 링크가 있는 실제 캐시가 `stage-store`를 통과하는지, film-cam 락파일의 `unsupported` 판별), 중단 뒤 시험 VM에 남는 임시 폴더 확인.
- **M3** 콘솔 표시, 운영 문서, 반영(에이전트 VM 래퍼 재설치 포함, 기본 `off`로 먼저), 이후 `auto`로 켜기
- **M4** 후속(별도 설계): go·python, 게이트 실패 되먹임(보조 안전망), 저장소 지침 파일(`CLAUDE.md`)로 규약을 한 번만 적기

각 단계는 독립 브랜치와 게이트(gofmt, vet, `-race` 전체, node)를 거치고, 서버 반영은 승인 후에만 한다.

## 10. 열린 질문 (사실 확인, 구현 전)

1. 에이전트 VM의 root 접근 방법과 디스크·CPU·메모리 여유.
2. 검사 VM의 node/npm 버전(캐시 호환성)과 `npm ci --cache <dir>` 동작.
3. orchd가 두 ssh 프로세스를 이어 스트림하는 방식의 처리량과 중단 시 정리.
4. 에이전트 CLI(`claude -p`)가 작업 공간의 `CLAUDE.md`를 읽는지(M4용).
5. 에이전트 VM이 작업마다 새로 만들어지는지 재사용되는지(현재 `prepare`가 1~2초이므로 재사용으로 보이나 확인 필요; 캐시가 VM 디스크에 남는다는 전제의 근거).

## 11. 하지 않는 것

에이전트 VM의 방화벽 변경, 에이전트가 새 의존성을 추가하게 하는 것, 저장소가 설치 명령을 정하게 하는 것, 게이트 규칙·보호 경로·승인 규칙 변경, 서버 반영과 서버 설정 변경(이 문서의 승인과는 별개), go·python·모노레포(workspaces)·git/파일 의존성 지원(v1).

## 12. M0 결과 (2026-11-23, 수동 검증)

**접속 방법(확인됨):** 맥에서 orch-vm을 점프 호스트로 거쳐 에이전트 VM의 `ubuntu`(관리자 키)로 접속한다. 점프 구간에도 같은 키를 쓰려면 `-J`가 아니라 `-o ProxyCommand="ssh -i <키> -o IdentitiesOnly=yes -W %h:%p ubuntu@192.168.1.200"`를 써야 한다(`-i`는 점프 구간에 전달되지 않는다). 키는 VM에 복사되지 않는다(infra/README의 규칙 준수).

**에이전트 VM 자원(측정):** CPU 2, 메모리 3.9GB(가용 약 3.4GB), 디스크 19GB 중 여유 약 14GB. node v22.23.4, npm 9.2.0, `claude` CLI. `/srv/aigate/work`에 작업 폴더 85개가 쌓여 있다(약 389MB). → **D7(정리)이 필수**다: `node_modules`가 작업마다 1.4~1.5GB이므로 정리 없이는 몇 개 작업 뒤 디스크가 찬다.

**확인된 것**
- 에이전트 VM의 npm 9.2.0은 **맥의 npm 11이 만든 캐시**로 `npm ci --offline`을 한다(캐시 형식 호환, D3의 열린 질문 해소). 1,025개 패키지, 약 42~46초, `node_modules` 1.4GB, 업로드(맥에서 점프 호스트 경유 약 416~445MB) 46~146초.
- `prepare` 패치본(최소 추가)이 임시 작업 폴더에서 응답 형식(`AGENT-RUNNER-PREPARE-OK`)을 그대로 유지하고, 43초에 `node_modules`를 채우고, `.git/info/exclude`로 git 상태를 깨끗하게 유지했다. 그 작업 공간에서 `tsc`(5초)와 `jest`(8개 묶음 52개, CanvasKit 픽셀 시험 포함, 9초)가 통과한다.

**설계에 반영해야 할 발견 (D2/D3 보강)**
1. **캐시는 소비하는 플랫폼에서 만들어야 한다.** 맥에서 만든 캐시는 Linux용 선택 의존성(예: `@unrs/resolver-binding-linux-x64-gnu`)이 없어 `tsc`는 통과하지만 **`jest`가 실패**했다(런타임에 내려받으려다 네트워크가 막혀 167초 정지). 검사 VM(Linux x64)에서 만드는 원래 설계는 맞고 이 요건을 명시한다. M0는 맥에서 `--os=linux --cpu=x64 --libc=glibc`를 줘서 Linux용 패키지를 캐시에 담아 해결했다(445MB). **검사 VM에서 만든 캐시도 이 플랫폼 요건을 자동으로 만족하는지 M1에서 확인한다.**
2. **npm은 `--userconfig`와 `--globalconfig`에 같은 파일을 주면 거부한다**(위 D2에 정정 반영).
3. 선택 의존성이 캐시에 없으면 `npm ci --offline`이 **조용히 건너뛰고 성공**한다. 설치 성공만으로는 충분하지 않으므로 M1의 검증 단계에 "핵심 네이티브 패키지 존재" 같은 확인이나 `jest` 스모크를 넣을지 결정한다.

**현재 서버 상태(M0 실험 중, 임시):** 에이전트 VM의 `/usr/local/sbin/agent-runner`가 M0 패치본(sha256 `2b13c7d8…`)이고 원본은 `/usr/local/sbin/agent-runner.pre-m0`(sha256 `8c3866ee…`)에 있다. 캐시는 `/srv/aigate/cache/npm/8ced1f8a875690de7d454ef1809c16da1cc4e1b35cd2d958a6bf5cfa85182563/`(film-cam 락파일 해시 하나, 약 414MB). 이 락파일과 해시가 다른 프로젝트·락파일에는 아무 영향이 없다.
**되돌리기:** 에이전트 VM에서 `sudo cp -p /usr/local/sbin/agent-runner.pre-m0 /usr/local/sbin/agent-runner` (실행 중 작업이 없을 때). 캐시는 `sudo rm -rf /srv/aigate/cache`로 지운다.
**남은 M0 단계:** 같은 요청(작업 4)을 `node_modules`가 있는 환경에서 제출해 에이전트가 스스로 `tsc`와 `jest`를 돌려 보고 첫 제출에 게이트를 통과하는지 본다(가설의 직접 증거).

### 12.1 M0 실험 결과: 작업 84 (2026-11-23) — 가설 확인

같은 요청(작업 4, 카메라에 실시간 필터)을 `node_modules`가 있는 환경에서 제출했다. 요청문은 참고 문서를 읽으라는 지시만 "node_modules의 타입을 직접 읽고 제출 전에 `tsc`와 `jest`를 직접 돌려 통과시켜라"로 바꿨다.

| | 이전(node_modules 없음) | 작업 84(있음) |
|---|---|---|
| 에이전트의 자기 검증 | 불가("실행해 확인하지 못했다") | **`npx tsc --noEmit` 통과, `npx jest --ci` 10개 묶음 64개 통과를 직접 보고** (게이트가 센 `unit` 64개와 일치) |
| 라이브러리 API | 사람이 만든 참고 문서 PR 필요 | `node_modules`의 타입을 직접 읽음(참고 문서 없이 성공) |
| 게이트 결과 | 81~83: 셰이더 컴파일 오류, 에이전트가 쓴 시험 2건 오류로 3회 연속 실패 | **첫 제출에 통과**(시험·타입 검사 모두 ok), `protected_modified`(기존 시험 파일에 **추가만** 있음)로 `needs_approval` |
| 에이전트 단계 시간 | 약 80~100초 | 약 70초(준비 단계 약 40초 추가) |

한 번의 시도이므로 증거의 강도는 제한적이지만, 이전 실패 3건의 원인(에이전트가 돌려 볼 수 없는 코드)이 정확히 사라졌고 에이전트가 스스로 시험을 돌렸다는 직접 증거가 마지막 출력에 있다. **설계(M1 이후)로 진행한다.** 이 작업의 기기 확인(워크릿 캡처, 실제 필터)은 별개로 사람이 한다.
