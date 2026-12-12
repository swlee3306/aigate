# B1b 계획: 프로젝트별 `auto_revise` 스위치

상태: **구현 완료(impl/auto-revise-b1 브랜치, 미병합·서버 미반영).** 런북은 10번 문서 30장. 전제: `64-DESIGN-auto-revise-merge.md`, `65-PLAN-auto-revise-b1.md`(B1a), `42-PLAN-project-switches.md`(스위치의 기존 방식). 이 문서의 사실은 코드를 직접 읽은 조사(변경 지점 목록)와 확인으로 정했다.

사용자 결정(2026-12-12): B1a(정책이 전역 스위치) 다음에 **프로젝트별 스위치**(문서 64 M-D1: 켜기는 패스키 서명, 끄기는 로그인 세션만으로 즉시, 기본 꺼짐, 정책 ∩ 스위치).

## 코드로 확인한 사실
- 브로커 등록부는 이미 **v8**이다(`internal/broker/registry.go`의 `registryVersion = 8`). 그래서 이 변경은 **v8 → v9**다. 문서 42의 v5→v6 방식(필드 추가 = 버전 증가, 원자적 마이그레이션, `registry.json.v8.bak` 한 번만, 옛 broker는 v9 거부)을 그대로 따른다.
- 기존 스위치(`pr`, `review_*`)는 필드가 없으면 **켜짐**이고(`SwitchOn(v *bool) = v==nil||*v`), 집행은 **브로커**가 한다(`create_mr` 등이 `switched_off`로 거절). `auto_revise`는 **없으면 꺼짐**이고 집행은 **orchd**가 한다(자동 수정은 orchd가 새 작업을 만드는 일이라 브로커를 거치지 않는다).
- orchd의 기존 스위치 조회 `cliReviewSwitchedOff`(`internal/orch/steps/switches.go`)는 조회가 실패하면 **켜짐으로 본다(fail-open)**. `auto_revise`에는 쓸 수 없고 **fail-closed**(조회 실패 = 꺼짐)여야 한다.
- 서명 메시지에는 등록부 버전이 들어 있지 않고 `set_flag`의 모양(`{flag, value}`)이 그대로라서 **서명 메시지 형식과 골든 벡터는 바뀌지 않는다.** 새 브로커 연산은 없다(`set_flag`, `disable_flag` 재사용, 연산 허용 목록 시험 불변).

## 결정 (구현자가 다시 정하지 않는다)
- **S-D1 필드.** `Project.AutoRevise *bool` (`json:"auto_revise,omitempty"`). `nil`(없음) = **꺼짐**, `true`만 켜짐. 새 도우미: `SwitchExplicitOn(v *bool) bool { return v != nil && *v }`(broker와 orch/broker 양쪽). 기존 `SwitchOn`은 바꾸지 않는다.
- **S-D2 마이그레이션 v8 → v9.** 행은 그대로, `version`만 9, `auto_revise`는 쓰지 않는다(= 꺼짐). v8 파일은 `auto_revise` 키가 없는 전용 타입(`projectV8`)으로 엄격하게 읽어서 **v8 파일의 `auto_revise` 키는 알 수 없는 키로 거부**된다(v7의 `registryV7`와 같은 방식). 백업은 `registry.json.v8.bak`(0600, 한 번만, 있으면 덮어쓰지 않음). `writeBackupOnce`의 허용 버전 목록에 `"8"`을 더한다(안 하면 시작 실패). null·대소문자 다른 키·중복 키는 깨진 파일로 거부(기존 `switchKeysStrict` 규칙).
- **S-D3 서명 메시지.** `registrymsg.FlagAutoRevise = "auto_revise"`를 상수와 `SwitchFlags`, `SetFlagNames`에 더한다. `SwitchFlags`에 넣으면 `disable_flag`, 엄격 키 검사, orchd API, 웹 상세 토글이 자동으로 적용된다(한 목록을 따로 만들면 네 곳을 각각 고쳐야 한다). 서명 필드 모양·변경 해시는 불변이다. `switchField`(broker)에 `case FlagAutoRevise: return &p.AutoRevise`만 더하면 `set_flag`, `disable_flag`가 동작한다.
- **S-D4 orchd 읽기·API.** `SwitchesView.AutoRevise bool`(`switchesOf`는 `SwitchExplicitOn` 사용), `switchLabels["auto_revise"] = "실패 자동 수정"`(설정 화면의 기능 이름과 같게), `switchValue`에 case. `projectsDisable`는 `switchValue`가 true면 "결과를 알 수 없음"으로 보므로 꺼짐 기본값이 그대로 반영돼야 한다. **서명 미리보기 문구는 flag별로 분기**한다(기존 문구는 "초안 PR/리뷰 의견이 올라갈 수 있다"라 이 스위치에 맞지 않는다): `auto_revise`는 "게이트에서 실패한 작업을 AI가 고쳐 새 작업으로 자동 제출합니다(작업당 2번까지). 에이전트 실행 시간과 구독 한도를 씁니다." 한 줄(고정 문장).
- **S-D5 웹.** 상수 목록(`SWITCH_FLAGS`, `SET_FLAG_NAMES`, `SWITCH_LABELS`, `SWITCH_DETAIL_LABELS`)에 같은 순서·같은 라벨로 더한다(`web_constants_switches_test.go`가 Go와 비교). 웹의 `switchesOf`는 지금 `sw[f] !== false`(없으면 켜짐)이므로 `auto_revise`만 `=== true`로 분기한다. 요약 줄(`switchSummary`)은 `pr` 아닌 것을 모두 리뷰어로 세므로 **`auto_revise`를 리뷰어 수에서 뺀다**. 켜기 = 서명 `set_flag`, 끄기 = 즉시 `projects/disable` 흐름은 그대로다.
- **S-D6 집행(orchd, fail-closed).** `steps.Config`에 `AutoReviseOn func(ctx context.Context, repo string) bool`을 더한다. `autoReviseAllowed`는 **정책 허용 ∧ 제출기 연결 ∧ `AutoReviseOn(ctx, t.Repo)`**가 모두 참일 때만 참이다. `AutoReviseOn`이 `nil`이면 **꺼짐**이다(B1a의 "정책만으로 켜짐"은 B1b에서 없어진다. 서버에 반영된 적이 없으므로 호환 문제 없음). 배선(`cmd/orchd`): 브로커 `projects` 읽기에서 `Path == repo`이고 `Provider != nil && Remote != nil`인 행을 찾아 `SwitchExplicitOn(row.AutoRevise)`를 돌려주고, **30초 TTL 캐시**(`clone.Resolver`와 같은 패턴), 읽기 실패·행 없음·레거시 행(제공자 없음)은 모두 **꺼짐**. 끄기가 즉시 효과를 내도록 캐시는 최대 30초 늦을 수 있음을 문서에 명시한다.
- **S-D7 런북.** `10-OPERATIONS-orchestrator.md`에 새 장: v8 → v9 반영 순서(broker 바이너리 먼저, 등록부 자동 마이그레이션, 사전 점검: `registry.json.v8.bak` 없음), **롤백**(모든 행에서 `auto_revise` 키 삭제 + `version` 9→8, 또는 `.v8.bak` 복원, 옛 broker로 교체), 시험(`TestRunbookRollbackV9ToV8` 형식은 기존 v6→v5 시험을 따른다).
- **S-D8 하지 않는 것.** 전역 `auto_revise` 스위치(정책이 이미 한도), `auto_merge`(B3), 새 브로커 연산, 서버 반영, 정책 파일 변경, 웹 새 화면(프로젝트 목록·상세의 기존 스위치 표시에 한 항목이 더해질 뿐).

## 같이 고칠 기존 시험(조사 결과)
- 네 플래그를 열거·개수로 단정하는 곳: `registrymsg/switches_test.go`, `broker/switches_test.go`, `broker/switches_rollback_test.go`, `orch/api/switches_test.go`, `orch/api/projects_test.go`, `orch/api/web_constants_switches_test.go`, `orch/web/test/switches.test.js`, `ia_project.test.js`, `rowmenu.test.js`, `orch/web/dev_test.go`.
- 등록부 버전 숫자(8)를 단정하거나 `"version":8`을 쓰는 곳, 그리고 "version 9는 거부" 시험(v9가 유효해지므로 10으로): `broker/registry_test.go`, `registry_v2~v8_test.go`, `switches_test.go`, `adversarial_w3c/w3e/w3h_test.go`, `limits_test.go`, `switches_rollback_test.go`. `registry_v8_test.go`를 본뜬 `registry_v9_test.go`를 더한다.

## 새 시험
- registrymsg: `auto_revise`가 `set_flag`의 허용 이름과 `SwitchFlags`에 있고 서명 모양·변경 해시 벡터는 그대로.
- broker: v8 → v9 마이그레이션(행 불변, `version`만, 백업 한 번, `auto_revise` 키 없음), v8 파일의 `auto_revise` 키 거부, v9 파일의 `auto_revise`가 bool일 때만 통과, `set_flag`로 켜기(서명 필요), `disable_flag`로 끄기(서명 불필요, 켜기 시도 거부), 필드 없음 = 꺼짐(`SwitchExplicitOn`), 다른 스위치는 그대로(없으면 켜짐), 옛 broker 모양(v9 거부).
- orch/api: 읽기 응답에 `switches.auto_revise`(없으면 false), 끄기 흐름, flag별 서명 미리보기 문구.
- steps: 정책 허용 ∧ `AutoReviseOn` 참이어야 자동 수정, `AutoReviseOn == nil`이면 안 함, 거짓이면 안 함(B1a 시험의 기본 설정에 참인 함수를 주도록 고친다), 꺼짐일 때 ledger 한 줄도 없음.
- 배선: 캐시(30초)·행 없음·레거시 행·읽기 실패가 모두 꺼짐, 켜진 행만 참, 경로가 같은 다른 행에 영향 없음.
- 웹: 상수 일치, `=== true` 분기(없으면 꺼짐으로 표시), 리뷰어 수에서 제외, 켜기 서명 흐름 문구, 끄기 즉시.

## 구현 순서(한 번에 하나씩, 매번 해당 패키지 시험)
1. registrymsg + broker 등록부(S-D1~S-D3, v9, 시험 갱신).
2. orch/broker 클라이언트 + orch/api(S-D4).
3. steps + 배선(S-D6).
4. 웹(S-D5).
5. 런북(S-D7), 전체 `-race`·웹 시험, 커밋.

## 구현 결과 (B1b, 2026-12-12)
- 계획대로 구현했다. `SwitchExplicitOn`은 orchd 쪽(`internal/orch/broker`)에만 두었다(브로커는 이 스위치를 집행에 쓰지 않으므로 broker 쪽 도우미는 만들지 않았다).
- 등록부 v9에서 v6~v8 행은 `projectV8`(auto_revise 없음)으로 읽는다. 그래서 v6, v7, v8 파일의 `auto_revise` 키는 모두 알 수 없는 키다.
- 기존 시험 중 **의도적으로 바꾼 것**: 버전 숫자 8을 현재 버전으로 단정하던 시험(→9), "version 9는 깨진 파일" 시험(→10), 스위치 네 개를 열거하던 시험(→다섯 개), 정책 한도·웹 상세 화면의 행 순서, 설정 화면 기능 개수(6→7). 목록은 커밋 메시지에 요약.
- 새 시험: `registry_v9_test.go`(마이그레이션·키 규칙·깊은 복사), orch/api(미리보기 문구, 기본 꺼짐), `steps`(스위치 필요, 등록부 fail-closed·TTL), 웹(기본 꺼짐, 정책 항목별 한도, 서명 흐름은 기존 시험이 그대로 통과).
- 아직 안 한 것: 실서버 반영, 정책 파일 변경, 실제 서명으로 켜기(패스키는 사용자 몫).
