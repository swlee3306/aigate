# agent-runner: 에이전트 VM의 제한된 실행 경로

오케스트레이터(orch-vm)가 에이전트 VM(`agent-vm`, 10.70.0.12)에서 Claude/Codex를 돌리는 **유일한 길**이다. 오케스트레이터가 항상 먼저 연결하고, 에이전트 VM에서 나가는 연결 경로는 없다(LLM API 도메인 제외, VM 방화벽).

## 구성

| 파일 | 설치 위치 | 역할 |
|---|---|---|
| `agent-runner` | `/usr/local/sbin/agent-runner` (root 0755) | 강제 명령(bash). `$SSH_ORIGINAL_COMMAND`를 엄격히 검사 |
| `agent-runner.conf.example` | `/etc/agent-runner.conf` (root 0644, 없을 때만) | 호출자가 바꿀 수 없는 설정: 시간 제한, 로그 꼬리 크기, `claude`/`codex` 인자 |
| `authorized_keys.example` | `/etc/ssh/aigate/agent_authorized_keys` (root 0644) | `command=...,no-port-forwarding,no-X11-forwarding,no-agent-forwarding,no-pty` 한 줄 |
| `sshd-agent.conf` | `/etc/ssh/sshd_config.d/aigate-agent.conf` | `Match User agent`만 root 소유 authorized_keys를 사용 |
| `install.sh` | (맥에서 실행) | 위를 설치. 기본 dry-run, `--apply` 필요 |

authorized_keys를 `agent` 홈이 아니라 root 소유 파일에 두는 이유: 에이전트(와 그가 실행하는 코드)가 `agent` 사용자로 돌기 때문에 홈의 `~/.ssh/authorized_keys`는 스스로 고칠 수 있다. 그러면 `command=` 제한을 지울 수 있다.

## 허용 명령 (그 밖은 종료 코드 2, 부작용 없음)
- `prepare <task>`: stdin의 git bundle(최대 200 MiB, `refs/aigate/<sha>` 하나)로 `/srv/aigate/work/<task>/repo`를 지우고 다시 만든다. 기준 커밋에서 브랜치 `task-<task>`, 훅 비활성(`core.hooksPath=/dev/null`), 서브모듈 갱신 없음.
- `run <task> <claude|codex>`: stdin의 프롬프트(최대 64 KiB)로 작업 폴더에서 에이전트 실행. `RUN_TIMEOUT`(기본 3600초) 후 프로세스 그룹을 SIGKILL, 로그는 마지막 64 KiB만. 에이전트가 커밋 안 한 변경은 래퍼가 `git add -A && git commit`(고정 신원 `agent-runner`, 훅 없음). 응답은 `rc`, `timedout`, `committed`, `tail`이 든 고정 형식.
- `collect-info <task>`: `head`, `base`, `commits`(base..head), `bytes`(객체 크기 추정)만 출력. 파일 내용은 출력하지 않는다.
- `review <task> <claude|codex>`(docs/39): stdin의 리뷰 프롬프트(최대 64 KiB)로 CLI를 **비어 있는 임시 폴더**(`mktemp -d`, 끝나면 삭제)에서 실행한다. 작업 폴더·`run.lock`·`run.pid`는 읽지도 건드리지도 않는다. 인자는 `/etc/agent-runner.conf`의 `CLAUDE_REVIEW_ARGS`(기본 `-p --tools "" --strict-mcp-config --permission-prompts none --no-session-persistence`: 도구 모두 끔, 출력 전용)와 `CODEX_REVIEW_ARGS`(기본 `exec --skip-git-repo-check --sandbox read-only --ephemeral --color never -`: 읽기 전용 샌드박스)에서만 정한다. `REVIEW_TIMEOUT`(기본 180초) 뒤 프로세스 그룹 SIGKILL, 표준출력만(표준에러는 버림) 최대 `REVIEW_OUT_MAX`(64 KiB), 넘으면 `overflow=1`에 출력 없음. 응답은 `AGENT-RUNNER-REVIEW1`, `rc`, `timedout`, `overflow`, `out` 고정 형식. 한계: Codex 읽기 전용 샌드박스는 모델이 낸 셸 명령이 `agent` 사용자로 읽을 수 있는 파일(다른 작업 폴더 포함)을 **읽는 것**까지 막지는 않는다(빈 폴더는 완화책일 뿐).
- `upload-pack '/<task>'`: 그 작업 폴더의 저장소에 대한 `git-upload-pack`만 실행(읽기 전용). `refs/heads/task-<task>` 외 모든 ref(다른 브랜치, 태그)는 숨긴다. 오케스트레이터의 `git fetch --upload-pack=upload-pack`이 쓴다. 다른 경로는 거부.
- `stage-have <h>`(docs/63): `<h>`는 정확히 소문자 16진수 64자(`package-lock.json`의 sha256). `/srv/aigate/cache/npm/<h>/.complete`가 있으면(디렉터리와 표지가 심볼릭 링크가 아닐 때) `AGENT-RUNNER-STAGE-HAVE\n`, 아니면 `AGENT-RUNNER-STAGE-MISSING\n`.
- `stage-store <h>`: stdin은 npm 캐시 디렉터리의 **압축 없는 tar**. 여유 디스크가 `STAGE_MIN_FREE_KB`(기본 5 GiB) 미만이면 읽기 전에 종료 코드 6으로 거부한다. 최대 `STAGE_MAX`(기본 1 GiB)+1바이트만 읽고 넘으면 거부. **압축을 풀기 전에 모든 멤버를 검사**한다(`tar -tf` 이름과 `tar -tvf`의 종류 문자, GNU tar·bsdtar 모두): 일반 파일과 디렉터리만 허용, 절대 경로·`..` 성분·심볼릭/하드 링크·장치·fifo·줄바꿈이나 제어 문자·역슬래시가 든 이름·4096바이트 초과 이름·`STAGE_MAX_ENTRIES` 초과 멤버는 통째로 거부(래퍼가 `LC_ALL=C`로 돌아 GNU tar가 비ASCII 바이트를 `\NNN`으로 이스케이프해 보여주므로 **비ASCII 이름도 역슬래시 규칙으로 거부될 것으로 예상**한다. npm 캐시의 이름은 16진수·ASCII라 영향이 없지만 M3에서 거부가 나면 이것부터 본다. 실제 GNU tar에서는 확인하지 못했다)(종료 코드 3, stderr에 `agent-runner: tar refused: <사유>`). 통과하면 `CACHE_ROOT/.tmp-<난수>`에 `tar --no-same-owner`로 풀고(풀린 뒤에도 일반 파일·디렉터리만, 하드 링크 없음을 다시 확인), `.complete`를 쓰고, `mv`로 `<h>`에 원자적으로 옮긴다. `<h>`가 이미 완전하면 그대로 두고 저장됨으로 답한다(표지 없는 `<h>`는 믿지 않고 지운 뒤 다시 만든다). 끝나면 가장 최근(mtime) 3개의 완전한 캐시만 남기고(`STAGE_KEEP`) 나머지와 1시간 넘은 `.tmp-*`를 지운다. 응답 `AGENT-RUNNER-STAGE-STORED\nsize=<tar 바이트>\n`. 실패하면 임시 폴더를 지우고 기존 `fail()` 규약(stderr 한 줄, 종료 코드 3/5/6)으로 끝난다.
- `prepare <task> deps <h>`: 먼저 평소의 `prepare <task>`와 **똑같이** 작업 공간을 만든 뒤 의존성을 설치한다(best effort: 어떤 문제도 prepare를 실패시키지 않고, 그때 작업 공간은 `deps` 없는 prepare와 같다). 순서: `package.json`/`package-lock.json`이 일반 파일인지(`no_lockfile`) → 작업 공간 락파일의 sha256이 `<h>`와 같은지(`hash_mismatch`) → 캐시 `<h>/.complete`(`no_cache`) → 여유 디스크(`disk`; 부족하면 오래된 `node_modules`를 먼저 지우고 한 번 더 본다) → `node` 존재(`no_node`)와 미지원 프로젝트 판별(`unsupported`: `workspaces`, 락파일 v1, 레지스트리(`https://registry.npmjs.org/`) 밖의 `resolved`, `link: true`, `file:`/`git+` 항목, 작업 공간에 이미 `node_modules`가 추적됨) → 설치. 설치는 `$ws`가 아니라 `/srv/aigate/work/<task>/stage`(두 JSON 파일과 빈 설정 파일 둘뿐이라 저장소의 `.npmrc`는 읽히지 않는다)에서 고정 명령 `npm ci --offline --ignore-scripts --no-audit --no-fund --userconfig <빈 파일 A> --globalconfig <빈 파일 B> --cache <CACHE_ROOT>/<h>`를 `STAGE_INSTALL_TIMEOUT`(기본 600초, 프로세스 그룹 KILL) 안에 실행한다(실패 `install_failed`, npm 출력에 `EINTEGRITY`가 있으면 `integrity`; npm 출력은 응답에 싣지 않는다). 성공 뒤 락파일의 `os`/`cpu`/`libc` 제한 패키지 중 **이 플랫폼**(`STAGE_PLATFORM_*`, 기본 linux/x64/glibc)에 해당하는 것이 모두 `node_modules`에 있는지 확인한다(`npm ci --offline`은 캐시에 없는 선택 의존성을 조용히 건너뛰므로; 없으면 `optional_missing`, 작업 공간에는 아무것도 옮기지 않음). 통과하면 `.git/info/exclude`에 `node_modules/`를 쓰고 `node_modules`를 작업 공간으로 옮기고 stage 폴더를 지우고, 다른 작업의 `node_modules`는 최근 2개 작업 것만 남긴다. `install_failed`/`integrity`/`optional_missing`이면 그 캐시의 `.complete`를 지워 다음 `stage-have`가 없다고 답하게 한다(오케스트레이터가 다시 올릴 수 있게; 설계 문서 6장).

### 응답 형식(시험이 그대로 확인)
```
prepare <task>            AGENT-RUNNER-PREPARE-OK\nbase=<sha>\n                      (예전과 바이트 단위로 같다)
prepare <task> deps <h>   AGENT-RUNNER-PREPARE-OK\nbase=<sha>\ndeps=<값>\n
                          값: ok | skipped:<코드> | failed:<코드>
                          skipped: no_lockfile, unsupported, no_node, disk, hash_mismatch, no_cache
                          failed:  install_failed, optional_missing, integrity
stage-have <h>            AGENT-RUNNER-STAGE-HAVE\n  또는  AGENT-RUNNER-STAGE-MISSING\n
stage-store <h>           AGENT-RUNNER-STAGE-STORED\nsize=<tar 바이트>\n
```
`<h>`가 소문자 16진수 64자가 아니거나 인자가 더 있으면 종료 코드 2(`command not allowed`), 부작용 없음. 옛 래퍼는 `prepare <task> deps <h>`를 거절(종료 코드 2)하므로 새 orchd는 옛 래퍼에 인자 없이 다시 시도한다(설계 D10, M2).

### 의존성 준비 설정(`/etc/agent-runner.conf`, 호출자는 못 바꾼다)
래퍼에 기본값이 들어 있어 **기존 `/etc/agent-runner.conf`를 고칠 필요가 없다**(고치려면 `agent-runner.conf.example`의 주석 줄 참고).

| 변수 | 기본값 | 뜻 |
|---|---|---|
| `CACHE_ROOT` | `/srv/aigate/cache/npm` | 해시별 캐시 폴더의 위치(`ROOT`처럼 conf로만) |
| `STAGE_MAX` | `1073741824` | `stage-store`가 받는 tar의 최대 바이트 |
| `STAGE_MAX_ENTRIES` | `500000` | tar 멤버 수 상한 |
| `STAGE_MIN_FREE_KB` | `5242880` | 저장·설치 전 필요한 여유 디스크(KiB, 5 GiB) |
| `STAGE_INSTALL_TIMEOUT` | `600` | `npm ci --offline` 제한 시간(초) |
| `STAGE_KEEP` | `3` | 보관하는 완전한 캐시 수 |
| `STAGE_PLATFORM_OS` / `_CPU` / `_LIBC` | `linux` / `x64` / `glibc` | 있어야 하는 선택 네이티브 패키지의 플랫폼 |
| `NPM_BIN`, `NODE_BIN` | `npm`, `node` | 시험에서 가짜로 바꾸는 용도 |
| `STAGE_FREE_KB_OVERRIDE` | (비어 있음) | 시험 전용 여유 디스크 값. `AGENT_RUNNER_CONF`가 있을 때만 쓰인다(sshd는 강제 명령에 설정하지 않음) |

### 설치와 되돌리기 (M3의 일부: **이 절차는 아직 실행하지 않았다**)
운영 에이전트 VM의 `/usr/local/sbin/agent-runner`는 지금 **M0 실험 패치본**(sha256 `2b13c7d8…`)이고 원본은 `/usr/local/sbin/agent-runner.pre-m0`(sha256 `8c3866ee…`)에 있다. 새 래퍼의 설치는 이 실험본을 **대체**한다.
1. 실행 중인 작업이 없는지 확인한다(orchd 작업 상태, `pgrep -u agent -f agent-runner`).
2. 지금 파일을 백업한다: `sudo cp -p /usr/local/sbin/agent-runner /usr/local/sbin/agent-runner.m0` (M0 패치본 보관; `.pre-m0`는 그대로 둔다).
2b. **기존 캐시의 소유자 확인(운영 VM에는 M0에서 관리자 경로로 올린 `/srv/aigate/cache/npm/<film-cam 해시>/`가 있다. 소유자는 아직 확인하지 않았다)**: `stat -c '%U:%G %a %n' /srv/aigate/cache /srv/aigate/cache/npm /srv/aigate/cache/npm/*`. 래퍼는 `agent` 사용자로 돌므로 `agent:agent`가 아니면 `.complete` 삭제·`touch`·오래된 캐시 정리가 조용히 실패해 나쁜 캐시를 무효화하지 못한다. 그러면 `sudo chown -R agent:agent /srv/aigate/cache`로 고치거나 지우고(`sudo rm -rf /srv/aigate/cache/npm/*`) M2가 다시 올리게 한다.
3. 설치: 이 저장소의 `infra/agent-runner/install.sh` 절차(위 3단계, `--apply`)가 래퍼를 `agent-runner.new`로 쓴 뒤 `mv`로 바꾸고 `/srv/aigate/cache/npm`을 `agent:agent 0700`으로 만든다(이미 있는 캐시 내용은 건드리지 않는다). 기존 conf는 유지된다.
4. 확인: `command not allowed` 거부 목록(위 4단계)에 `stage-have x`, `prepare 1 deps x`를 더해 종료 코드 2를 확인하고, `stage-have <film-cam 락파일 해시>`가 `HAVE`(M0에서 올린 캐시가 있다면)인지 본다.
5. **되돌리기**: `sudo cp -p /usr/local/sbin/agent-runner.pre-m0 /usr/local/sbin/agent-runner`(원본) 또는 `.m0`(실험본). 캐시는 `sudo rm -rf /srv/aigate/cache`로 지운다. 옛 래퍼는 새 명령을 모두 종료 코드 2로 거절하므로 되돌려도 `--agent-stage=off`인 오케스트레이터에는 영향이 없다.

`<task>`는 `[0-9]{1,18}`. 인자 추가, 셸 문자, 줄바꿈은 모두 거부한다.

에이전트 인자는 `/etc/agent-runner.conf`에서만 바꾼다(기본: `claude -p --permission-mode acceptEdits --allowedTools "Bash,Edit,Write,Read,Glob,Grep"`, `codex exec --skip-git-repo-check --sandbox workspace-write -`). 도구를 줄이려면 이 파일의 `CLAUDE_ARGS`를 고친다. 호출자(오케스트레이터)는 못 바꾼다.

## 절차

0. 전제(이미 완료): agent-vm에 Node, `claude`, `codex` CLI가 설치되어 있고, 사용자가 `infra/agent-login.sh`로 로그인했다. 확인:
   ```sh
   sh infra/agent-login.sh status      # claude/codex 모두 "credentials file present" 이어야 함
   ```
   로그인이 없으면 **사용자가 자기 터미널에서** `sh infra/agent-login.sh claude`, `sh infra/agent-login.sh codex`를 실행한다. 토큰은 이 대화, 저장소, 로그에 붙이지 않는다(에이전트 홈에 CLI가 600 권한으로 저장).

1. 오케스트레이터 전용 **새** 키를 orch-vm에서 만든다(개인 키는 orch-vm을 떠나지 않는다. 관리자 키와 `aigate_ed25519`를 재사용하지 않는다):
   ```sh
   ssh ubuntu@192.168.1.200 'ssh-keygen -q -t ed25519 -N "" -C aigate-orchestrator -f ~/.ssh/aigate_agent_runner_ed25519'
   ```
   공개키(`.pub`)만 맥으로 가져온다: `scp ubuntu@192.168.1.200:.ssh/aigate_agent_runner_ed25519.pub /tmp/agent_runner.pub`.
   개인 키는 orchd를 돌리는 사용자(orch)만 읽을 수 있게 둔다(0600).

2. 계획 확인(dry-run, 아무것도 바꾸지 않음):
   ```sh
   sh infra/agent-runner/install.sh /tmp/agent_runner.pub
   ```
   지문과 authorized_keys 줄, 설치 경로가 맞는지 본다.

3. 사용자 확인 후 적용:
   ```sh
   sh infra/agent-runner/install.sh --apply /tmp/agent_runner.pub
   ```
   스크립트는 바뀌는 파일을 `*.pre-agent-runner`로 한 번 백업하고, `sshd -t`가 실패하면 sshd 설정을 되돌리고 멈춘다.

4. 강제 키 검증(선택이지만 권장). 개인 키는 orch-vm에 있으므로 orch-vm에서 직접 확인하거나, 키 파일을 맥에 두었다면:
   ```sh
   sh infra/agent-runner/install.sh --apply --verify-key <개인 키 경로> /tmp/agent_runner.pub
   ```
   `id`, `cat /etc/passwd`, `prepare abc`, `run 1 evil`, `review 1 evil`, `upload-pack '/etc'`가 모두 거부되는지 확인한다. orch-vm에서의 같은 확인:
   `ssh -i ~/.ssh/aigate_agent_runner_ed25519 -o IdentitiesOnly=yes agent@10.70.0.12 id` 는 `agent-runner: command not allowed`로 끝나야 한다.

5. 로그인 상태 재확인: `sh infra/agent-login.sh status`. 방화벽 허용 목록 밖으로 나가지 않는지 `infra/verify-firewall.sh`를 다시 돌린다.

6. (사용자 참여) 작은 작업으로 끝에서 끝까지 확인한다. orch-vm에서:
   ```sh
   git -C /tmp/t init -q && ... && git -C /tmp/t commit -q --allow-empty -m base
   # 오케스트레이터의 vm.AgentVM{Host: "10.70.0.12", KeyPath: ".../aigate_agent_runner_ed25519", KnownHosts: ...}로
   # Prepare, Run("파일 hello.txt를 만들어라"), Collect 순서로 실행
   ```
   결과로 `refs/orch/<task>/head`가 생기고 `hello.txt`가 든 커밋 한 개가 있어야 한다.

## Crash recovery (같은 작업의 남은 실행 정리)
오케스트레이터(orchd)가 에이전트 실행 중 죽거나 재시작되면 `run`의 에이전트 프로세스 그룹이 `RUN_TIMEOUT`까지 남고, 복구가 같은 단계를 다시 실행하면 같은 작업 폴더에서 에이전트가 둘이 된다. 이를 막으려고 `run`은 에이전트를 띄우기 **전에** 프로세스 그룹 리더 pid, 시작 시각, 에이전트 바이너리 이름, 래퍼 pid를 `/srv/aigate/work/<task>/run.pid`(600, 원자적 쓰기)에 적고 정상 종료(또는 SIGTERM/HUP)하면 지운다. 같은 작업의 `run`과 `prepare`는 시작할 때 `run.pid`를 읽어 남은 실행을 정리한다: 이전 래퍼에 TERM, 그 프로세스 그룹에 TERM(최대 5초 대기) 후 KILL, `reaped previous agent run (pid N)`을 stderr에 한 줄 남긴다. **pid가 숫자이고 1보다 크며, 살아 있고, 시작 시각이 기록과 같고, 자기 프로세스 그룹의 리더이며, 명령줄에 기록된 이름이 있을 때만** 죽인다(재사용된 pid는 건드리지 않음). 읽을 수 없거나 낡은 파일은 지우기만 한다. 다른 작업 폴더는 건드리지 않는다. `run`은 `run.lock`(mkdir 잠금, 소유자 pid+시작 시각)을 잡고, 정리 뒤에도 살아 있는 다른 실행이 잠금을 쥐고 있으면 종료 코드 5로 거부한다. **적용하려면 `install.sh --apply`로 래퍼를 agent-vm에 다시 설치해야 한다**(설치 전에 시작된 실행은 `run.pid`가 없어 정리되지 않는다).

## 되돌리기
agent-vm에서(관리자 키로): `sudo rm /etc/ssh/sshd_config.d/aigate-agent.conf && sudo sshd -t && sudo systemctl reload ssh` 하면 `agent`가 다시 홈의 authorized_keys를 쓴다. 래퍼와 설정은 `*.pre-agent-runner`가 있으면 그것으로 복원한다.

## 알려진 한계
- 호스트 키: 래퍼 경로는 `StrictHostKeyChecking=yes`로 고정된 known_hosts를 쓴다. agent-vm은 복원 대상이 아니므로 키가 바뀌지 않지만, VM을 다시 만들면 known_hosts를 다시 고정해야 한다.
- 타임아웃은 에이전트의 프로세스 그룹만 죽인다. `setsid`로 빠져나간 자손은 남을 수 있다(VM 단위 격리가 최종 방어).
- `agent` 사용자와 에이전트가 같은 계정이므로 에이전트는 작업 폴더·`.git`을 자유롭게 바꾼다. 그래서 오케스트레이터는 가져온 객체를 격리 저장소에서 fsck·재계산한 뒤에만 받아들인다.

## 실제 VM 검증 결과 (2026-11-06)
- 설치: `install.sh --apply <orch 전용 공개키>` 적용됨. `sshd -T -C user=agent` 에서 `authorizedkeysfile /etc/ssh/aigate/agent_authorized_keys`.
  (첫 적용은 `Match` 안에 `PermitUserEnvironment`가 있어 `sshd -t`가 거부했고 스크립트가 drop-in을 지우고 중단했다. 지시어를 빼고 재적용.)
- orch-vm(`orch` 계정, 전용 키 `~/.ssh/id_aigate`, 호스트키 고정 `~/.ssh/known_hosts_aigate`)에서:
  - 허용되지 않은 명령(`ls /`, `collect-info 1; id`, `upload-pack /etc`)은 `command not allowed`(rc 2).
  - `prepare 5001`(번들) → `run 5001 claude`(8 s) → 에이전트가 커밋 → `collect-info`가 commits=1 보고.
  - 오케스트레이터 쪽 `git fetch --upload-pack=upload-pack ssh://agent@10.70.0.12/<task>`가 작업 브랜치만 가져옴(fsck 켬). 다른 ref·경로 밖 요청은 거부.
  - 호스트키 미등록이면 `StrictHostKeyChecking=yes`로 연결 거부.
- **Codex (2026-11-06 해결):** `codex exec --sandbox workspace-write`가 `bwrap: loopback: Failed RTM_NEWADDR`로 실패했다(Ubuntu 24.04의
  `kernel.apparmor_restrict_unprivileged_userns=1`). 전역 sysctl을 푸는 대신 **Codex가 자체 포함한 bwrap 바이너리 하나에만** 사용자 네임스페이스를 허용하는
  AppArmor 프로파일을 `infra/agent-codex-sandbox.sh --apply`로 설치(사용자가 직접 실행). 전역 sysctl은 1 유지, 일반 `unshare`는 계속 차단.
  확인: `--check`, 그리고 오케스트레이터 작업 8(`--agent codex`): prepare → codex 실행 → 커밋 → 수집 → 판정 ok → push, 34 s.
  롤백 `--rollback`. Codex 업그레이드로 바이너리 경로가 바뀌면 `--apply`를 다시 실행해야 한다. 샌드박스는 켜져 있다(해제 플래그 미사용).
