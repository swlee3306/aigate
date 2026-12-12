# 자동 수정(B1a·B1b) 서버 반영 계획

상태: **계획만 있다. 서버에서 실행하지 않았다.** 실행은 단계마다 사용자 허락을 받는다. 반영 대상: `impl/auto-revise-b1` 브랜치의 세 커밋(`90bc077` B1a, `d78b6a2` 홈 카드, `c2ce468` B1b; 문서 64·65·66). 이 문서는 10번 문서 12장(W3a 컷오버)과 같은 방식(백업 → 빌드 → broker → orchd → 확인 → 롤백)을 따른다.

## 0. 서버의 지금 상태 (2026-12-12 읽기 전용 조회로 확인한 것)
- orchd 바이너리 `/usr/local/lib/aigate/orchd` 설치 **2026-12-02 09:52**, `orch-broker` **2026-11-20 23:59**. 두 서비스 모두 `active`. 아키텍처 `x86_64`.
- orchd DB `schema_version` = **10**(작업 148개: done 116, failed 31, cancelled 1). 이번 변경은 **DB 스키마를 바꾸지 않는다**(복원 불필요).
- 등록부 `/var/lib/orch-broker/registry.json`은 **v8**이고 백업은 `registry.json.v2.bak ~ .v7.bak`만 있다(**`.v8.bak`이 없으므로 사전 점검 통과**). 프로젝트는 3개: `toy`, `sample-app`(둘 다 제공자 없음, legacy), **`film-cam`(GitHub 제공자에 연결)**. **`python-test-project`는 등록돼 있지 않다.** 제공자는 `example-group-gitlab`(gitlab), `swlee3306-github`(github).
- `policy.yml`의 허용 항목: `push_branch, draft_pr, ai_review, pr_commands, pr_revise, base_repair`(**`auto_revise` 없음**), 리뷰어 `openai, claude, codex`.
- 서버 바이너리가 어느 커밋에서 만들어졌는지는 **확인하지 못했다.** 설치 시각(12-02)과 `main`의 마지막 커밋(`80dd703`, 12-01 23:25 KST), 마지막 broker 커밋(`bd5f148`, 11-20)이 맞아 보여서 **서버 = `main` 그대로이고 이번 반영의 차이는 위 세 커밋뿐**이라고 추정한다. 확인 방법: 반영 전에 콘솔 서버 화면의 orchd 리비전(12자)이 `80dd703bd8e7`인지 본다(다르면 그 사이의 변경도 함께 올라가므로 멈추고 알린다).

## 1. 사전에 해 둔 시험 (Mac)
- **실제 서버 등록부 사본으로 v8 → v9 마이그레이션을 해 봤다**(Mac의 임시 폴더, 사본은 시험 뒤 지움): 프로젝트 3개·제공자 2개가 그대로이고 **`"version"` 토큰 하나만 바뀌고**, 백업 `registry.json.v8.bak`이 **원본과 바이트 단위로 같고**, `auto_revise` 키는 어디에도 없으며(= 전부 꺼짐), 다시 열어도 변화가 없다. 이 시험은 저장소에 커밋하지 않았다.
- 전체 `go test -race`(orch, broker, registrymsg, cmd) 25개 패키지 통과, 웹 시험 642개 통과.
- **못 한 것(처음 한 번 성공하기 전에는 "된다"고 말하지 않는다):** 실제 패스키로 `auto_revise`를 켜는 서명, 실제 에이전트·게이트로 자동 수정이 도는 것, 홈 카드가 실제 데이터로 뜨는 것.

## 2. 변경이 서버에 주는 영향
| 대상 | 바뀜 | 안 바뀜 |
|---|---|---|
| broker | 등록부 v8 → v9(자동), 프로젝트 행에 선택 필드 `auto_revise`(없으면 꺼짐), 서명 허용 이름 하나 추가 | 새 op 없음, 서명 메시지 형식·해시, 다른 스위치, 토큰, 설정 파일 |
| orchd | 자동 수정 엔진(기본 꺼짐), `GET /tasks`에 `auto_stop`(실패 작업, 7일), 홈 카드, 프로젝트 상세에 스위치, 설정 화면 기능 한 줄 | DB 스키마, 유닛·인자, 정책 파일 |
| 켜짐 여부 | 반영만으로는 **아무것도 켜지지 않는다.** 정책 항목과 프로젝트 스위치를 **둘 다** 사람이 켜야 한다 | |

옛 orchd와 새 broker를 잠깐 섞어도 안전하다(옛 orchd는 새 필드를 무시한다). 새 orchd와 옛 broker는 스위치가 전부 꺼짐으로 읽히고 화면만 옛 모양이다. 그래도 순서는 **broker 먼저, orchd 나중**이다.

## 3. 시작 전 조건 (모두 참이어야 한다)
- 실행 중·대기 중인 작업이 없다: `orch list`(broker 정지·orchd 재시작 동안 새 작업을 받지 못한다).
- 서비스 둘 다 `active`, `/var/lib/orch-broker`가 `orch-broker:orch-broker 700`, `sudo ls /var/lib/orch-broker/`에 **`registry.json.v8.bak`이 없다**(0장에서 확인함, 반영 직전에 다시).
- 콘솔 서버 화면의 orchd 리비전이 `80dd703bd8e7`이다(0장의 추정 확인).
- **롤백 바이너리가 있다**: 단계 1의 백업이 끝난 뒤에만 단계 3으로 간다.
- 에이전트 VM의 Claude 로그인이 살아 있다(최근 작업 148이 오늘 `done`이었다). 로그인이 만료된 채 자동 수정을 켜면 작업이 연달아 실패한다.

## 4. 단계

### 단계 1. 백업 [사용자 허락 후 제가 실행 가능][서비스 영향 없음]
`orch`가 쓸 수 없는 root 전용 폴더에 둔다(12장과 같은 이유):
```
B=/root/backup-autorevise
sudo install -d -m 0700 -o root -g root $B $B/bin
sudo stat -c '%U:%G %a %n' $B                      # root:root 700
sudo cp -a /usr/local/bin/orch-broker $B/bin/orch-broker
for f in orchd orch aigate; do sudo cp -a /usr/local/lib/aigate/$f $B/bin/$f; done
sudo cp -a /var/lib/orch-broker $B/var-lib-orch-broker
sudo cp -a /home/orch/orchd/policy.yml $B/policy.yml
sudo cp -a /etc/orch-broker $B/etc-orch-broker
sudo cp -a /etc/systemd/system/orchd.service $B/orchd.service; sudo cp -a /etc/systemd/system/orch-broker.service $B/
sudo sha256sum $B/bin/* $B/var-lib-orch-broker/registry.json | tee $B/SHA256SUMS
```
(백업에는 `openai.key` 사본이 들어간다. `orch`가 쓸 수 있는 폴더에 두지 않는다.)

### 단계 2. 빌드 (Mac)
`impl/auto-revise-b1`의 `c2ce468`에서: `go vet ./...`, `go test -race -count=1 ./...`, `node --test "internal/orch/web/test/*.test.js"`가 통과한 것을 확인한 뒤
`GOOS=linux GOARCH=amd64 go build -o /tmp/ar/<이름> ./cmd/<이름>`을 `orch-broker`, `orchd`, `orch`, `aigate`에 대해 하고 `scp`로 VM `/tmp/ar/`에 보낸다. **아직 설치하지 않는다.** 빌드 결과의 sha256을 적어 둔다(설치 뒤 서버의 sha256과 대조).

### 단계 3. broker 갱신·마이그레이션 [허락 필요][등록부가 v9로 올라간다: 되돌림은 4장 B]
```
sudo systemctl stop orch-broker
sudo install -o root -g root -m 0755 /tmp/ar/orch-broker /usr/local/bin/orch-broker
sudo systemd-run --wait --pipe -p User=orch-broker -p Group=orch-broker -p SupplementaryGroups=orch -p ProtectSystem=strict -p ProtectHome=yes -p SystemCallFilter=@system-service /usr/local/bin/orch-broker -check -config /etc/orch-broker/broker.json -state-dir /var/lib/orch-broker
sudo systemctl start orch-broker
systemctl status orch-broker --no-pager; sudo journalctl -u orch-broker -n 30 --no-pager
```
(`broker.json`은 바뀌지 않으므로 설치하지 않는다.) **확인:**
- `-check`가 `점검 통과`, 종료 코드 0(`registry.json`을 아직 안 건드린다).
- 시작 뒤 `sudo ls -la /var/lib/orch-broker/`에 **`registry.json.v8.bak`이 0600으로 생겼고** `sudo sha256sum`이 단계 1의 `registry.json`과 같다. `registry.json`은 `"version":9`, 모드 0600, 폴더 0700.
- `sudo grep -c auto_revise /var/lib/orch-broker/registry.json`이 `0`.
- 프로젝트 읽기(10번 문서 12장 1-6의 `projects` 호출)가 **3개 프로젝트**를 그대로 준다(`film-cam`의 `provider`·`gitlab` 값이 반영 전과 같음).
- 이 단계부터 orchd 시작까지 AI 계획서·병합 요청은 `broker_unavailable`(기존 기능은 그대로). **안 되면** 4장 B.

### 단계 4. orchd 갱신 [허락 필요]
```
sudo systemctl stop orchd
for f in orchd orch aigate; do sudo install -o root -g root -m 0755 /tmp/ar/$f /usr/local/lib/aigate/$f; done
sudo systemctl start orchd
journalctl -u orchd -n 40 --no-pager
```
유닛·인자는 바꾸지 않는다. **확인:** 로그에 오류 없음(`approvals: mode signed`), `orch list`의 마지막 번호가 148 그대로, 서버의 sha256이 단계 2에서 적은 값과 같음. **안 되면** 4장 A.

### 단계 5. 웹에서 확인 [사용자][아무것도 켜지 않은 상태]
- 콘솔 서버 화면의 orchd 리비전이 새 리비전.
- **프로젝트 `film-cam` 상세:** 스위치 목록에 **"실패 자동 수정"이 `꺼짐`**이고 "정책에서 허용되지 않음"이 보인다. 기존 스위치(병합 요청 만들기, AI 리뷰 세 개)는 **반영 전과 같은 상태**다.
- 서버 설정 보기: 기능 7개, "실패 자동 수정" `꺼짐`.
- 홈: "자동 수정이 멈춘 작업" 카드가 없다. 작업 목록·승인·기존 화면이 이전과 같다.
- (선택) `toy`, `sample-app`는 제공자가 없어 스위치 줄이 아예 없다(기존과 같음).
**여기까지가 단계 3~5의 "반영"이고, 자동 수정은 한 번도 돌지 않는다.** 이 상태로 두어도 안전하다.

### 단계 6. 자동 수정 시험 [**별도 허락**][켜기는 사용자의 패스키 서명]
**시험 대상 문제.** 자동 수정을 켤 수 있는 프로젝트는 **제공자에 연결된 `film-cam` 하나**뿐이고 `python-test-project`는 없다. 선택지:
- **A (권장): `film-cam`에서 직접, 짧게 켜고 끈다.** 실패한 작업은 PR이 없고 에이전트 시간만 든다(작업 하나 5~15분, 최대 3번). 에이전트가 요청을 고쳐서 성공하면 평소처럼 Draft PR이 생기며 닫으면 된다. 코드는 사람이 병합하기 전에는 `main`에 들어가지 않는다.
- B: 새 시험 프로젝트를 콘솔에서 만든 뒤 시험한다(GitHub 저장소 생성과 서명이 더 필요하다. 시간이 더 들지만 실제 프로젝트에 영향이 전혀 없다).

**절차(A 기준).**
1. `policy.yml`을 백업(단계 1에 있음) 후 편집해 허용 항목에 `auto_revise`를 더하고 orchd를 재시작한다(정책은 시작 때 읽는다). 서버 설정 보기에서 "실패 자동 수정"이 `켜짐`(정책 한도)으로 바뀌었는지 본다. **이 시점에도 프로젝트 스위치가 꺼져 있어 아무 일도 안 일어난다**(확인 항목).
2. 사용자가 콘솔 `film-cam` 상세에서 "실패 자동 수정"을 켠다(패스키 서명, 화면의 "게이트에서 실패한 작업을 AI가 고쳐 새 작업으로 자동 제출합니다(작업당 2번까지)…" 문구 확인). 최대 30초 뒤부터 유효하다.
3. **의도적으로 실패하는 작업**을 한 개 낸다. 예: "`<film-cam의 어떤 순수 함수>`의 반환값을 바꿔 **기존 시험 하나가 실패하게** 하라. 시험은 고치지 마라"(에이전트가 요청을 거부하거나 시험을 약화하면 실패가 `behavior_failure`가 아니라 보호 파일 승인으로 가므로 자동 수정이 돌지 않는다. 그러면 요청문을 바꿔 다시 한다).
4. 기대: 작업이 `failed`(`behavior_failure`) → **작업이 하나 더 생기고**(행위자 `system:auto_revise`, 같은 저장소·원래 base) → 둘째도 실패하면 하나 더 → 셋째가 실패하면 **더 만들지 않고** 홈에 "자동 수정이 멈춘 작업 1건" 카드가 7일간 뜬다. 총 작업 3개, 수정 2번.
5. 확인할 것: (a) 새 작업의 요청문 앞부분이 원래 요청문이고 그 뒤에 "Fix round N of 2…"와 구분자로 감싼 실패 정보가 있음(작업 상세), (b) PR·코멘트·로그에 실패 상세가 없음, (c) 시간당·작업당 한도, (d) 스위치를 끈 뒤 **30초 안에** 다음 실패에서 새 작업이 안 생김, (e) 에이전트 실행 시간·구독 한도 사용량이 예상 범위.
6. **중단 기준(하나라도 보이면 즉시 스위치 끄기 → `policy.yml`에서 `auto_revise` 제거):** 작업이 3개를 넘게 늘어남, 같은 실패가 반복되는데 지시문이 이상함, 에이전트 로그인 만료 오류, 구독 한도가 눈에 띄게 줄어듦, 예상 밖의 파일 변경.
7. 시험이 끝나면 **스위치를 끄고 정책 항목은 그대로 두거나 뺀다**(사용자 결정). 시험으로 생긴 작업·PR은 정리한다.

## 5. 롤백 (두 가지를 구분한다)
**자동 수정만 멈추기(서버 작업 없이 즉시).** 콘솔에서 스위치를 끈다(세션만으로 즉시, 최대 30초 늦음). 더 확실하게는 `policy.yml`에서 `auto_revise`를 빼고 orchd를 재시작한다. 이미 만들어진 작업은 평소 작업처럼 끝까지 돌거나 `orch cancel`로 멈춘다.

**A. orchd만 되돌리기(DB 호환, 등록부 불변).**
```
B=/root/backup-autorevise
sudo systemctl stop orchd
for f in orchd orch aigate; do sudo install -o root -g root -m 0755 $B/bin/$f /usr/local/lib/aigate/$f; done
sudo systemctl start orchd; journalctl -u orchd -n 30 --no-pager
```
등록부가 v9인 채로 옛 orchd를 쓰는 것은 안전하다(옛 orchd는 새 필드를 무시한다).

**B. broker까지 되돌리기(등록부를 v8로).** 옛 broker는 v9를 읽지 못하므로 **바이너리와 `registry.json.v8.bak`을 함께** 복원한다(10번 문서 30장):
```
B=/root/backup-autorevise
sudo systemctl stop orchd; sudo systemctl stop orch-broker
sudo cp -a /var/lib/orch-broker/registry.json /root/backup-autorevise/registry.json.v9-$(date +%Y%m%d-%H%M%S)
sudo install -o orch-broker -g orch-broker -m 0600 /var/lib/orch-broker/registry.json.v8.bak /var/lib/orch-broker/registry.json
sudo install -o root -g root -m 0755 $B/bin/orch-broker /usr/local/bin/orch-broker
for f in orchd orch aigate; do sudo install -o root -g root -m 0755 $B/bin/$f /usr/local/lib/aigate/$f; done
sudo systemd-run --wait --pipe -p User=orch-broker -p Group=orch-broker -p SupplementaryGroups=orch -p ProtectSystem=strict -p ProtectHome=yes -p SystemCallFilter=@system-service /usr/local/bin/orch-broker -check -config /etc/orch-broker/broker.json -state-dir /var/lib/orch-broker
sudo systemctl start orch-broker; sudo systemctl start orchd
```
`.v8.bak` 복원은 전환 뒤의 **다른 등록부 변경(프로젝트·제공자 변경, 스위치)도 되돌린다**. 전환 뒤 그런 변경이 있었다면 복원 전에 사본(`registry.json.v9-…`)에서 확인한다. 다시 올리면 새 broker가 v8 → v9를 또 하고, `registry.json.v8.bak`이 이미 있으면 그대로 둔다(새 백업이 필요하면 미리 옮긴다).

## 6. 알려진 한계·미확인
1. 서버 바이너리의 정확한 리비전(0장). 다르면 반영 범위가 넓어진다.
2. 실제 패스키 서명, 실제 에이전트 실행, 실제 홈 카드는 첫 시험 전까지 전부 미확인이다.
3. 스위치를 끈 뒤 최대 30초는 이미 읽은 값이 쓰일 수 있다.
4. `film-cam`에서의 시험은 실제 에이전트 시간과 구독 한도를 쓴다(작업 3개 분).
5. 자동 병합(B3)과 AI 리뷰 지적 기반 수정(B2), DM 알림(B1c)은 이번 반영에 없다.

## 7. 요약표
| 단계 | 누가 | 영향 | 되돌림 |
|---|---|---|---|
| 1 백업 | 허락 후 제가 | 없음 | - |
| 2 빌드·전송 | 제가 | 없음 | 파일 삭제 |
| 3 broker | 허락 후 제가 | AI 계획서·병합 요청 잠깐 불가, 등록부 v9 | 5장 B |
| 4 orchd | 허락 후 제가 | 재시작 동안 작업 접수 불가 | 5장 A |
| 5 확인 | 사용자 | 없음(아무것도 안 켜짐) | - |
| 6 시험 | **별도 허락**, 켜기는 사용자 서명 | 에이전트 시간·구독 한도 | 스위치 끄기(즉시) |

## 8. 실행 기록 (2026-12-12 16:25~16:28 KST, 단계 1~5 완료, **단계 6은 하지 않음**)
- **사전 확인:** 서버 orchd는 `80dd703`(`main` 그대로, 수정 없음), 서버 broker는 `65dbc2f`(11-20)이고 그 이후 `main`에 브로커 쪽 변경이 **없음**을 확인했다(`git diff 65dbc2f main -- internal/broker …` 비어 있음). 즉 이번 반영의 차이는 `impl/auto-revise-b1`의 변경뿐이다. 진행 중 작업 0, 서비스 둘 다 active, `.v8.bak` 없음.
- **단계 2(빌드):** `20d3347`(수정 없음)에서 linux/amd64. sha256: orch-broker `c29d1e73…`, orchd `a7cbb198…`, orch `ba341413…`, aigate `6ba7213a…`. 서버로 전송한 뒤 로컬과 일치.
- **단계 1(백업):** `/root/backup-autorevise`(root 0700)에 옛 바이너리 4개, `var-lib-orch-broker`, `etc-orch-broker`, `policy.yml`, 유닛 두 개, `SHA256SUMS`.
- **단계 3(broker):** 정지 → 설치 → 샌드박스 `-check` 통과(등록부는 아직 v8, `.v8.bak` 없음 확인) → 시작. 등록부 **`"version":9`**(0600, 폴더 0700), **`registry.json.v8.bak`(0600)의 sha256이 단계 1의 사본과 같음**, `auto_revise` 키 0개. broker 소켓 `projects` 읽기: 프로젝트 3개(`toy`, `sample-app`, `film-cam`)와 제공자 2개가 그대로.
- **단계 4(orchd):** 진행 중 작업 0 재확인 → 정지 → 바이너리 세 개 설치 → 시작. `approvals: mode signed (3 signers)`, 허용 목록 `ai_review, base_repair, draft_pr, pr_commands, pr_revise, push_branch`(**`auto_revise` 없음**), 정책 해시 `d4fa97cce82b`(반영 전과 같음), DB schema_version 10, 작업 148개(마지막 번호 148) 그대로. 서버 sha256이 빌드와 일치.
- **단계 5(확인, orchd 소켓 읽기 API):** 세 프로젝트 모두 `switches`가 `pr/review_openai/review_claude/review_codex = true`, **`auto_revise = false`**. 설정 보기 기능 7개 중 `auto_revise` `false`. 빌드 식별 orchd·broker 모두 `20d33479c30c`. 작업 148개 중 `auto_stop`이 있는 것 0개. 웹 정적 파일(`projects.js`, `home.js`)에 새 코드가 서비스됨, HTTP 200.
- **확인하지 못한 것:** 로그인한 브라우저에서의 실제 화면(프로젝트 상세의 "실패 자동 수정" 줄과 "정책에서 허용되지 않음" 표시), 패스키 서명으로 켜기, 자동 수정의 실제 동작은 **사용자 확인과 단계 6이 필요하다.**
- 서버의 임시 폴더 `/tmp/ar`는 지웠다. 롤백 바이너리와 등록부 백업은 `/root/backup-autorevise`에 있다(안정화되면 사용자가 정리).

### 8.1 단계 6 진행 기록 (2026-12-12 16:29 KST)
- **6-1 완료:** `/home/orch/orchd/policy.yml`의 `allowlist`에 `auto_revise` 추가(한 줄 변경, 소유자·모드 `orch:orch 600` 유지, 변경 전 사본 `/root/backup-autorevise/policy.yml.before-enable-<시각>`). 진행 중 작업 0을 확인하고 orchd 재시작: `active`, 로그의 허용 목록에 `auto_revise` 포함, 정책 해시 `d4fa97cce82b` → `57d4ccbdc0cc`. 설정 보기의 "실패 자동 수정"이 `켜짐`(정책 한도). **프로젝트 스위치는 세 프로젝트 모두 여전히 `false`라서 자동 수정은 돌지 않는다.**
- **6-2 대기(사용자):** 콘솔 프로젝트 `film-cam` 상세에서 "실패 자동 수정"을 켠다(패스키 서명). 이 서명은 사용자만 할 수 있다.
- **6-3~7 대기:** 스위치가 켜진 것을 서버 API로 확인한 뒤 의도적으로 실패하는 작업을 한 개 낸다.
- **즉시 되돌리기:** 스위치 끄기(콘솔), 또는 `policy.yml`을 `/root/backup-autorevise/policy.yml.before-enable-*`로 복원하고 orchd 재시작.

### 8.2 단계 6 시험 결과 (2026-12-12 16:43~17:01 KST, 작업 149~151)
- **절차:** 사용자가 패스키로 `film-cam`의 스위치를 켬(broker 로그 `op=set_flag ok`, 등록부 `"auto_revise":true`는 `film-cam`만). 이어서 제가 서버 소켓(`POST /api/v1/tasks`, 행위자 `socket:uid:1000`)으로 **의도적으로 실패하는 작업 149**를 냈다(요청: `formatStamp`의 날짜 형식을 바꾸되 기존 시험은 고치지 말 것).
- **결과(설계대로):** 149 `behavior_failure` → **150 자동 생성**(16:51, 행위자 `system:auto_revise`) `behavior_failure` → **151 자동 생성**(16:56) `behavior_failure` → 더 만들지 않고 `attempts_exhausted`(17:01). 작업 3개, 자동 수정 2번. 작업당 약 5~7분, 합계 약 18분.
- **확인한 것:** (a) 150·151의 요청문은 원 요청문이 맨 앞에 한 번만 있고 "Fix round 1 of 2", "2 of 2"와 구분자로 감싼 실패 정보 블록이 붙는다(구분자는 작업마다 다름, "지시 아님" 문구 있음), (b) 링크 파일 `149.autonext.json`, `150.autonext.json`, `150.autorevise.json`, `151.autorevise.json`이 0600이고 내용이 `{"root":149,"parent":…,"attempt":…}` 뿐, 마지막 작업에만 `151.autostop.json {"code":"attempts_exhausted",…}`, (c) 원장 `auto_revise` 이벤트 3건에 번호와 코드만 있음, (d) orchd 로그·원장·링크 파일에 실패 정보와 지시문 문구 **0건**, (e) `GET /tasks`가 151에만 `auto_stop: attempts_exhausted`를 줌, (f) PR 없음, 서버 `film-cam` 저장소 변경 없음, 진행 중 작업 0.
- **관찰(한계):** 실패 정보 블록이 **얇다**: 위반 상세가 400자에서 잘려 실패한 시험 이름 하나만 담겼다(예: `ViewfinderDecor stamp on…`). 이 시험은 요청이 "시험을 고치지 마라"여서 세 번 다 같은 이유로 실패하는 것이 정상이라 **에이전트가 실패 정보를 받아 실제로 고치는지는 이번에 확인하지 못했다.** 홈 카드가 브라우저에 실제로 뜨는지도 직접 보지 못했다.
- **시험 중 제 실수:** 감시 스크립트가 없는 열(`last_actor`)을 조회해 조용히 실패했고 30분 동안 알림이 없었다(자동 수정 자체는 정상 동작). 직접 조회로 발견했다.
- **스위치 상태:** 시험 뒤에도 `film-cam`의 `auto_revise`는 **켜짐**이고 정책 항목도 있다. 끌지 둘지는 사용자 결정(끄기는 콘솔에서 즉시).
