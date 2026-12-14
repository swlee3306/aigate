# B1c 계획: 자동 수정 알림을 Discord DM으로

상태: **계획만 있다. 코드·서버·Mac mini 변경 없음.** 전제: 문서 64·65(자동 수정), 문서 67(서버 반영). 사용자 결정(2026-12-12): **Discord DM으로**, **자동 수정이 멈췄을 때와 새 자동 수정 작업이 만들어졌을 때 둘 다** 알린다. 보내는 곳은 "뭐든 상관없다"고 해서 아래 근거로 Mac mini의 OpenClaw로 정했다.

## 읽어서 확인한 사실 (2026-12-12, 읽기 전용)
- Mac mini(`macmini`, arm64, `python3` 3.9.6, launchd 사용자 도메인 `gui/501`)에 **OpenClaw 2026.10.5**가 있고 **Discord 채널이 설정·활성**이다. `openclaw message send --channel discord --target user:<id> -m <문구>`가 있고 `--dry-run`은 보내지 않고 페이로드만 찍는다(실제로 `user:000000000000000000`로 dry-run을 해서 형식을 확인했다).
- OpenClaw의 Discord `dmPolicy`는 `allowlist`이고 허용 사용자는 **한 명(`000000000000000000`)**이다. 사용자 본인의 Discord id로 보이며 **보내기 전에 사용자가 본인 것인지 확인한다.**
- **Mac mini는 orch-vm에 네트워크로 닿는다**(`192.168.1.200:22`와 `orch-vm.example.ts.net:22` 모두 열림). 그러나 Mac mini의 SSH 설정에 orch-vm이 없고 orch-vm 관리자 키(`aigate_admin_ed25519`)는 설계상 이 MacBook에만 있다 → **새 읽기 전용 키가 필요하다.**
- orch는 DM 토큰이 없고 직접 보내지 않는다(설계). 기존 장비 수집기(`collect-device-metrics.py`)는 경고를 계산만 하고 DM을 누가 보내는지는 확인하지 못했다(기록에도 "실제 DM은 아직 시험 안 함"). 그래서 **이 알림은 기존 경로에 기대지 않고 새로 만든다.**

## 구조
```
orch-vm: 원장(ledger)의 auto_revise 이벤트  --(읽기 전용 피드 스크립트)-->  JSON
   ^ SSH, 전용 키 1개, restrict + 강제 명령(이 스크립트 외에는 아무것도 못 함)
Mac mini: launchd(3분마다) poller.py  --(OpenClaw)-->  Discord DM
```

## 결정 (구현자가 다시 정하지 않는다)
- **N-D1 피드(orch-vm).** `/usr/local/lib/aigate/orch-notify-feed`(root 소유 0755, python3 표준 라이브러리만, 인자 없음). `orch` 사용자로 실행되어(강제 명령 `sudo -n -u orch …`) 원장 `/home/orch/orchd/gate-home/.aigate/ledger/orchd.jsonl`을 **읽기만** 하고 DB를 `-readonly`로 열어 저장소 이름을 찾는다. 출력은 **마지막 50개의 `auto_revise` 이벤트를 한 줄씩 JSON**: `{"ts":"2026-12-12T07:51:05Z","task":149,"code":"accepted","attempt":1,"new_task":150,"repo":"film-cam"}`. `repo`는 작업의 저장소 경로의 **마지막 폴더 이름**만이고 `^[A-Za-z0-9._-]{1,40}$`가 아니면 `"?"`이다. **요청문·실패 정보·경로는 어디에도 없다.** 원장이 없거나 읽을 수 없으면 빈 출력과 종료 코드 0(알림이 조용히 멈추지 서버에 영향을 주지 않는다).
- **N-D2 키와 접근.** Mac mini에서 새 키쌍 `~/.ssh/orch_notify_ed25519`(0600, 비밀번호 없음, 개인 키는 Mac mini 밖으로 나가지 않는다)를 만들고, orch-vm의 `ubuntu` 계정 `authorized_keys`에 **한 줄**을 더한다: `restrict,command="sudo -n -u orch /usr/local/lib/aigate/orch-notify-feed" ssh-ed25519 AAAA… orch-notify-macmini`. `restrict`로 셸·포트 포워딩·에이전트·TTY가 모두 막히고 이 키로는 피드 출력 외에는 불가능하다. 줄 하나를 지우면 즉시 회수된다. 변경 전에 `authorized_keys` 사본을 `/root/backup-orch-notify/`에 둔다.
- **N-D3 poller(Mac mini).** `~/.openclaw/orch-notify/poller.py`(python3 표준 라이브러리, 외부 의존 없음), launchd `com.homeops.orch-notify`(`StartInterval` 180초, `RunAtLoad`, 로그 `~/.openclaw/orch-notify/poller.log`). 한 번의 실행: ssh로 피드를 받고(`-i`, `IdentitiesOnly=yes`, `BatchMode=yes`, `ConnectTimeout=10`, 호스트 키 검증 유지: orch-vm의 키를 `known_hosts`에 **먼저 한 번 사람이 확인해 넣는다**) → 이벤트 키 `ts|task|code`가 `state.json`의 본 목록에 없으면 알릴 후보 → 문구를 만들어 보냄 → **전송에 성공한 것만** 본 목록에 넣는다(실패하면 다음 실행에서 다시 시도). 본 목록은 최근 500개만 남긴다.
- **N-D4 첫 실행은 보내지 않는다.** `state.json`이 없으면 피드의 현재 이벤트를 **모두 "본 것"으로 기록만 하고 아무것도 보내지 않는다**(과거 149~151 알림이 한꺼번에 쏟아지지 않게). 이 사실을 로그에 남긴다.
- **N-D5 문구(고정 문장, 숫자와 코드만).** 허용 코드는 `accepted`, `attempts_exhausted`, `rerun_used`, `rate_limited`, `queue_full`, `invalid`, `failed`이고 그 밖의 값이나 모양이 틀린 필드가 있는 이벤트는 **버린다**(로그에 코드만).
  - `accepted`: `[orch] {repo} 작업 #{task}이 실패해 자동 수정 작업 #{new_task}을 만들었습니다 (수정 {attempt}/2).`
  - `attempts_exhausted`: `[orch] {repo} 작업 #{task}: 자동 수정이 한도(2번)에 닿아 멈췄습니다. 콘솔에서 확인해 주세요.`
  - `rerun_used`: `[orch] {repo} 작업 #{task}: 같은 원인의 재실행을 이미 한 번 써서 멈췄습니다. 콘솔에서 확인해 주세요.`
  - `rate_limited`: `[orch] {repo} 작업 #{task}: 시간당 자동 작업 상한에 닿아 멈췄습니다.`
  - `queue_full`: `[orch] {repo} 작업 #{task}: 대기열이 가득 차 자동 수정을 만들지 못했습니다.`
  - `invalid`: `[orch] {repo} 작업 #{task}: 요청문이 너무 커서 자동 수정을 만들지 못했습니다.`
  - `failed`: `[orch] {repo} 작업 #{task}: 자동 수정을 만들지 못했습니다(내부 오류). 콘솔에서 확인해 주세요.`
- **N-D6 보내는 법과 상한.** `openclaw message send --channel discord --target user:000000000000000000 -m "<문구>"`(절대 경로 `/opt/homebrew/bin/openclaw`, launchd의 빈 PATH에 의존하지 않는다). **시간당 상한 없음(2026-12-15 사용자 결정으로 제거, 이전: 시간당 6통)**: 넘는 후보는 그 실행에서 `[orch] 자동 수정 알림 N건이 더 있습니다. 콘솔을 확인해 주세요.` 한 통으로 묶고(한 시간에 한 번만) 나머지는 본 것으로 기록한다.
- **N-D7 장애 때.** 피드를 못 받으면(ssh 실패, JSON이 아님) 로그에 한 줄과 종료 코드 1, 상태는 바꾸지 않는다(다음 실행에서 재시도). **알림 시스템의 장애는 DM으로 알리지 않는다**(알림이 알림을 부르는 루프와 스팸을 피한다). poller의 마지막 성공 시각은 `state.json`에 있어 사람이 확인할 수 있다.
- **N-D8 하지 않는 것.** orch·orchd·broker 코드나 DB를 바꾸는 것, orch-vm에 토큰·키를 두는 것, 승인 대기 알림(콘솔에 이미 있음), 요청문·실패 정보·경로를 메시지에 넣는 것, 기존 장비 알림 경로를 바꾸는 것, 답장 수신(DM에서 명령 받기).

## 파일 (aigate 저장소, 브랜치 `impl/auto-revise-notify`)
`infra/orch-notify/feed.py`(→ 서버의 `orch-notify-feed`), `infra/orch-notify/poller.py`, `infra/orch-notify/com.homeops.orch-notify.plist`, `infra/orch-notify/test_feed.py`, `infra/orch-notify/test_poller.py`(python `unittest`, 표준 라이브러리만), `infra/orch-notify/README.md`(설치·롤백).

## 시험(서버·Mac mini를 건드리지 않고 Mac에서)
- **feed:** 가짜 원장과 가짜 DB로 마지막 50개만, 모양(필드 7개 이하), `repo` 정화(`"?"`), 요청문·경로가 출력에 없음, 원장이 없으면 빈 출력과 종료 코드 0, 읽기 전용으로만 열림(쓰기 시도가 없음).
- **poller:** 첫 실행은 아무것도 안 보냄(기록만), 새 이벤트만 보냄, 같은 이벤트는 다시 안 보냄, 전송 실패한 것은 다음 실행에서 다시, 모르는 코드와 이상한 필드는 버림, 문구가 정확히 위 고정 문장, 시간당 6통 상한과 묶음 한 통, 피드 실패 시 상태가 바뀌지 않음, 본 목록이 500개로 잘림, 메시지에 `{`, `<`, 줄바꿈 등 제어 문자가 없음. 전송은 가짜 `openclaw`로 대체하고 **실제 Discord로는 보내지 않는다.**

## 반영 순서 (단계마다 사용자 허락)
1. **Mac에서 개발·시험**(부작용 없음).
2. **Mac mini에서 키쌍 생성**(공개 키만 가져옴) 후 **orch-vm의 호스트 키를 사람이 확인해 `known_hosts`에 등록**.
3. **orch-vm:** `authorized_keys` 사본 → 피드 스크립트 설치(root 0755) → `authorized_keys` 한 줄 추가. Mac mini에서 `ssh -i … ubuntu@192.168.1.200`로 **피드 출력만 나오는지**, 다른 명령이 안 되는지(`ssh … id`가 피드만 줌)를 확인.
4. **Mac mini:** poller 설치, **`--dry-run`으로 한 번 실행**해서 보낼 문구를 먼저 본다(보내지 않음).
5. **실제 DM 한 통 시험**(`poller.py --test-message`, 고정 문구 "[orch] 알림 시험입니다"): **보내기 전에 사용자 확인**. 사용자가 받았는지 확인한다.
6. launchd 등록. 첫 실행은 기록만(N-D4).
7. **종단 시험은 자연스러운 이벤트를 기다린다**(실제 원장에 시험 이벤트를 만들지 않는다). 그 전에는 "실제 이벤트로 DM이 온 적은 없음"이라고 적는다.

## 롤백
`launchctl bootout gui/501/com.homeops.orch-notify`와 plist 삭제(알림 중단), orch-vm `authorized_keys`에서 그 한 줄 삭제(접근 회수, 사본은 `/root/backup-orch-notify/`), 피드 스크립트 삭제. orch·broker·정책은 건드리지 않았으므로 되돌릴 것이 없다.

## 알려진 한계·미확인
- OpenClaw로 Discord DM이 **실제로 도착하는지는 시험하기 전까지 미확인**이다(문서에 "DM 실제 전송 미시험"). 5단계에서 처음 본다.
- 허용 사용자 id가 사용자 본인인지는 사용자 확인이 필요하다.
- launchd 환경(PATH, 로그인 세션)에서 `ssh`·`openclaw`가 동작하는지는 6단계에서 처음 본다(절대 경로를 쓰므로 대비함).
- 알림은 최대 3분 늦다.
- Mac mini가 꺼져 있으면 알림이 없다. 켜지면 밀린 이벤트를 한꺼번에 처리하는데 시간당 6통 상한으로 묶인다.

## 반영 기록 (2026-12-12 17:30 KST, 단계 1~3)
- **키:** Mac mini `~/.ssh/orch_notify_ed25519`(0600, 비밀번호 없음) 생성. orch-vm 호스트 키 지문(`SHA256:LPQKhS5C…`)을 서버 쪽 `ssh-keygen -lf` 값과 Mac mini가 받은 값이 **일치함을 대조한 뒤** `known_hosts`에 등록.
- **orch-vm:** `/root/backup-orch-notify/authorized_keys.before` 백업, `/usr/local/lib/aigate/orch-notify-feed`(root 0755) 설치, `ubuntu`의 `authorized_keys`에 `restrict,command="sudo -n -u orch …"` 한 줄 추가(2줄이 됨).
- **확인:** 새 키로 접속하면 피드 3줄(149·150·151)만 나옴. 임의 명령(`id`)을 붙여도 `uid=` 결과 없음(강제 명령). 포워딩은 열리지 않음(9999 포트 수신 0, 남은 프로세스 0; 시험 연결이 끊기지 않고 멈춰 있어서 직접 종료함). 피드 안에 요청문·경로 없음.
- **Mac mini:** `~/.openclaw/orch-notify/poller.py` 설치. `--dry-run` 첫 실행: 3건을 "본 것"으로만 기록, 보낸 것 없음(상태 파일 저장 안 함).
- **아직 안 함:** 실제 DM 시험(단계 5), launchd 등록(단계 6), plist·README. 롤백은 위 "롤백" 절.

### 단계 4~6 기록 (2026-12-12 17:40 KST)
- 4: 고정 시험 DM `[orch] 알림 시험입니다` 한 통 → 사용자가 Discord에서 **도착 확인**.
- 6: launchd `com.homeops.orch-notify`(3분 간격) 등록. 첫 실행 17:42 "recorded 3 events, sent nothing", `state.json` 0600, 종료코드 0.
- **미확인:** 실제 이벤트로 DM이 온 적 없음(자연스러운 `auto_revise` 이벤트를 기다림), 3분 뒤 반복 실행과 Mac mini 재부팅 후 자동 시작.
