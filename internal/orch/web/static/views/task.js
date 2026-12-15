// task.js: task detail (#/tasks/ID): header, progress line, cancel/retry
// buttons (with an in-page confirmation step), timeline bars from
// GET /api/v1/tasks/{id}/events, verify timing, links to the diff and the
// approval screen, the saved report as TEXT (loaded on demand) and, for a
// failed task, the base failure diagnosis (GET /api/v1/tasks/{id}/diagnosis).

import {
  el, inline, sanitize, clip, stateChip, idOf, formatTime, formatSeconds, errorPane, errorText, textBlock, chunked,
  STATE_LABELS, stateLabel, safeExternalHref, whyBox,
} from '../render.js';
import { registerView } from '../router.js';
import { autoMergeText } from '../automerge.js';
import { replaceContent } from '../shell.js';
import { progressBar, holdBars, openDialog, openTextDialog } from '../ui.js';
import { makeRepair, repairBlock, repairPanel, repairShown } from './repair.js';

const POLL_MS = 10000;
export const MIN_BAR_PCT = 2; // every stage stays visible
const FINAL = new Set(['done', 'failed', 'cancelled']);
// RUNNING states have a live timer; queued, needs_approval, passed and error
// are waiting (for a worker, a person or a retry), so no growing timer is
// shown for them.
const RUNNING = new Set(['preparing', 'agent_running', 'collecting', 'verifying', 'publishing']);
const HEX_RE = /^[0-9a-f]{7,64}$/;

const num = (x) => (typeof x === 'number' && Number.isFinite(x) && x >= 0 ? x : 0);

// effectiveSeconds: the last step has no end yet; for a task that is not
// finished it is still running, so its elapsed time is shown (opts.now).
function effectiveSeconds(steps, opts) {
  const now = opts && opts.now instanceof Date ? opts.now.getTime() : null;
  return steps.map((s, i) => {
    let sec = num(s && s.seconds);
    if (i === steps.length - 1 && sec === 0 && now !== null && s && RUNNING.has(s.state)) {
      const at = Date.parse(s.at);
      if (Number.isFinite(at) && now > at) sec = (now - at) / 1000;
    }
    return sec;
  });
}

// barWidths: percentage of the TOTAL time per step, never below MIN_BAR_PCT.
export function barWidths(seconds) {
  const total = seconds.reduce((a, b) => a + b, 0);
  return seconds.map((s) => {
    if (total <= 0) return MIN_BAR_PCT;
    return Math.min(100, Math.max(MIN_BAR_PCT, Math.round((100 * s) / total)));
  });
}

export const ACTOR_MAX = 80;

// actorText: who moved the task into a step, as TEXT. "system" (the worker)
// reads "자동", "invalid" (the server could not record a clean actor) reads
// "알 수 없음", an empty or missing value shows nothing, and anything else
// ("kind:id") goes through the sanitizer and the 80-character cap.
export function actorText(a) {
  if (typeof a !== 'string' || a === '') return '';
  if (a === 'system') return '자동';
  if (a === 'invalid') return '알 수 없음';
  const t = inline(a, ACTOR_MAX);
  return t.trim() === '' ? '' : t;
}

// renderTimeline: one row per step (label, bar, duration text). The bars are
// decoration (aria-hidden); the label, the duration text and the actor ("처리:
// who moved it into the step") carry the data.
export function renderTimeline(steps, opts) {
  const list = Array.isArray(steps) ? steps.filter((s) => s && typeof s === 'object') : [];
  if (list.length === 0) return el('p', { class: 'note' }, '기록된 단계가 없습니다.');
  const secs = effectiveSeconds(list, opts);
  const widths = barWidths(secs);
  const lastState = list[list.length - 1].state;
  const lastLive = RUNNING.has(lastState);
  const lastWait = !lastLive && !FINAL.has(lastState);
  const rows = list.map((s, i) => {
    const known = typeof s.state === 'string' && Object.prototype.hasOwnProperty.call(STATE_LABELS, s.state);
    const label = stateLabel(s.state);
    const last = i === list.length - 1;
    const live = last && lastLive;
    const waiting = last && lastWait;
    // ui.js bar with the old class names (same look); its key lets a repaint slide it to the new width
    const bar = progressBar(widths[i], { trackClass: 'bar-t', fillClass: 'bar-f', state: live ? 'running' : waiting ? 'waiting' : null, key: i + '-' + (known ? s.state : 'x') });
    const who = actorText(s.actor);
    return el('li', { class: 'bar-r', 'data-step': known ? s.state : '?' }, [
      el('span', {}, label),
      bar,
      el('span', { class: ['mono', 'ui-num'] }, live ? '진행 중 · ' + formatSeconds(secs[i]) : waiting ? '대기 중' : formatSeconds(secs[i])),
      who ? el('span', { class: 'bar-who' }, '처리: ' + who) : null,
    ]);
  });
  const total = secs.reduce((a, b) => a + b, 0);
  return el('div', {}, [
    el('ul', { class: ['bars', 'ui-list'], 'aria-label': '단계별 소요 시간' }, rows),
    el('p', { class: 'note' }, '합계 ' + formatSeconds(total) + ' · 막대 길이는 전체 시간에 대한 비율입니다.'),
  ]);
}

function renderSteps(steps) {
  const list = Array.isArray(steps) ? steps.filter((s) => s && typeof s === 'object') : [];
  const ol = el('ol', { class: 'rows', 'aria-label': '단계 기록' });
  chunked(ol, list, 30, (s) => el('li', {}, [
    el('span', { class: 'ui-step' }, [stateLabel(s.state) + ' ', el('small', { class: 'ell' }, inline(s.note, 160))]),
    el('span', { class: ['mono', 'ui-time'] }, formatTime(s.at)),
  ]), '기록');
  return ol;
}

function verifyBlock(v) {
  if (!v || typeof v !== 'object') return el('p', { class: 'note' }, '검증 시간 기록이 없습니다.');
  const rows = [
    ['복원', formatSeconds(v.restore_sec)],
    ['검사 합계', formatSeconds(v.gate_sec)],
    ['기준(base)', formatSeconds(v.base_sec)],
    ['변경(head)', formatSeconds(v.head_sec)],
  ];
  if (num(v.base_cache_runs) > 0) rows.push(['base 캐시', num(v.base_cache_hits) + ' / ' + num(v.base_cache_runs) + ' 재사용']);
  return el('dl', { class: 'ui-kv' }, rows.flatMap(([k, val]) => [el('dt', {}, k), el('dd', { class: 'mono' }, val)]));
}

function reportBlock(rep, onLoadArg) {
  const onLoad = typeof onLoadArg === 'function' ? onLoadArg : () => {};
  if (!rep || rep.status === 'idle') {
    return el('button', { type: 'button', class: 'btn', 'data-focus-key': 'report', on: { click: onLoad } }, '보고서 불러오기');
  }
  if (rep.status === 'loading') return el('p', { class: 'note', role: 'status' }, '보고서를 불러오는 중…');
  if (rep.status === 'error') {
    return el('div', {}, [
      el('p', { class: 'note', role: 'alert' }, rep.notFound ? '보고서가 아직 없습니다.' : errorText(rep.err)),
      el('button', { type: 'button', class: 'btn', 'data-focus-key': 'report', on: { click: onLoad } }, '다시 불러오기'),
    ]);
  }
  return textBlock(rep.text, '검증 보고서 (읽기 전용 텍스트)', { chunk: 200 });
}

// --- the agent's last output (tasks.agent_tail: masked and cut to 2 KB by the server) ----

export const TAIL_TITLE = '에이전트 마지막 출력';
export const TAIL_NOTE = '비밀은 가려서 저장합니다. 최대 2KB.';
export const TAIL_HINT = '에이전트가 커밋 없이 끝났습니다. 아래 마지막 출력에서 이유를 확인하세요.';
const TAIL_SHOW_MAX = 4096; // the server keeps 2048 bytes; a longer string from a wrong server is cut here
// which tasks' sections the person opened or closed by hand, by task id (kept across repaints, in memory only)
const tailOpen = new Map();

// noCommitFailure: the task failed because the agent finished without a commit (the timeline's failed step says so).
export function noCommitFailure(t, steps) {
  if (!t || t.state !== 'failed' || !Array.isArray(steps)) return false;
  const last = steps[steps.length - 1];
  return !!last && last.state === 'failed' && last.note === 'agent made no commit';
}

// agentTailBlock: null unless the server sent a non-empty string (an older server has no field). The text is ONE
// text node in a <pre>: never HTML, never links. A failed no-commit task opens it and adds a one-line hint.
export function agentTailBlock(t, steps) {
  if (!t || typeof t.agent_tail !== 'string' || t.agent_tail === '') return null;
  const id = idOf(t.id);
  const noCommit = noCommitFailure(t, steps);
  const text = clip(sanitize(t.agent_tail, { keepNewline: true, keepTab: true }), TAIL_SHOW_MAX).text;
  const isOpen = tailOpen.has(id) ? tailOpen.get(id) : noCommit;
  const d = el('details', { class: 'ui-tail', 'data-section': 'agent-tail', open: isOpen, on: { toggle: () => { if (id) tailOpen.set(id, d.open); } } }, [
    el('summary', {}, TAIL_TITLE),
    el('p', { class: 'note' }, TAIL_NOTE),
    el('pre', { class: 'ui-tail-code', tabindex: '0', 'aria-label': TAIL_TITLE }, text),
  ]);
  return el('div', { class: ['sec', 'ui-section'] }, [
    noCommit ? el('p', { class: ['note', 'ui-tail-hint'], role: 'status' }, TAIL_HINT) : null,
    d,
  ]);
}

// --- dependency staging (docs/63): one read-only line from the prepare step's note ----

// The reason codes the server may name (fixed set; an unknown code is not shown).
const DEPS_CODES = new Set(['no_lockfile', 'unsupported', 'disk', 'build_failed', 'transfer_failed', 'install_failed',
  'integrity', 'optional_missing', 'no_cache', 'hash_mismatch', 'no_node', 'old_wrapper', 'too_large', 'stage_error']);
const DEPS_NOTE_RE = /(?:^|\| )deps: (ok|skipped|failed)(?:\(([a-z_]{1,32})\))?$/;

// depsLine: '의존성 준비: 성공' / '건너뜀(<코드>)' / '실패(<코드>)', or null when the task has no such note (staging
// off, an older server, a task that has not been prepared). The LAST agent_running step with the note wins (a
// retried prepare writes a new one). Text only.
export function depsLine(steps) {
  if (!Array.isArray(steps)) return null;
  for (let i = steps.length - 1; i >= 0; i--) {
    const s = steps[i];
    if (!s || typeof s !== 'object' || s.state !== 'agent_running' || typeof s.note !== 'string' || s.note.length > 300) continue;
    const m = DEPS_NOTE_RE.exec(s.note);
    if (!m) continue;
    const word = m[1] === 'ok' ? '성공' : m[1] === 'skipped' ? '건너뜀' : '실패';
    const code = m[1] !== 'ok' && m[2] && DEPS_CODES.has(m[2]) ? '(' + m[2] + ')' : '';
    return el('p', { class: 'note', 'data-section': 'deps' }, '의존성 준비: ' + word + code);
  }
  return null;
}

// --- merge request (Draft MR on GitLab or Draft PR on GitHub, made by the broker after publish) ----

// Why a merge request failed, by the server's fixed code. Unknown or hostile
// codes get no reason text; the code itself is never shown.
const MR_FAIL_REASONS = {
  upstream_error: 'GitLab·GitHub 호출에 실패했습니다.',
  timeout: '시간이 초과되었습니다.',
  broker_unavailable: '병합 요청 서비스에 연결할 수 없었습니다.',
  bad_request: '요청 값이 맞지 않았습니다.',
  internal_error: '내부 오류가 있었습니다.',
};
// bad_url has its own two lines (state, then what to do) and a retry: after the provider address is fixed a retry
// can succeed, and the broker looks up the open MR/PR first, so a retry never makes a second one.
export const MR_BAD_URL_TEXT = '병합 요청 주소를 확인하지 못해 저장하지 않았습니다. 작업 결과(브랜치)는 그대로입니다\n제공자 주소를 확인한 뒤 다시 시도하세요. 이미 만들어졌을 수 있으니 GitLab·GitHub 화면도 보세요';
// skipped by policy: orchd creates a Draft MR/PR only when its policy allowlist contains draft_pr
export const MR_POLICY_TEXT = '정책에서 병합 요청 만들기를 허용하지 않아 만들지 않았습니다\n허용하려면 정책 파일 허용 목록에 draft_pr를 더하세요';
export const MR_POLICY_WHY = '정책을 바꿔도 이미 끝난 작업에는 자동으로 만들지 않습니다.';
// docs/42: mr_code 'switch' (the project's PR switch was off).
export const MR_SWITCH_TEXT = '이 프로젝트의 PR 만들기가 꺼져 있어 만들지 않았습니다\n켜려면 프로젝트 화면에서 PR 만들기를 누르고 패스키로 승인하세요';
export const MR_SWITCH_WHY = '스위치를 켜도 이미 끝난 작업에는 자동으로 만들지 않습니다.';
export const MR_BAD_URL_WHY = '제공자가 돌려준 주소가 이 화면이 받아들이는 형태가 아니었습니다. 다시 시도하면 서버가 열린 병합 요청을 먼저 찾으므로 두 번 만들어지지 않습니다.';

// mrRetryResult maps a failed POST /tasks/{id}/mr to a FIXED text; the server's
// message and reason are never shown. reload: refetch the task.
export function mrRetryResult(err) {
  const code = err && typeof err.code === 'string' ? err.code : '';
  if (code === 'mr_not_applicable') return { text: '이 작업에는 병합 요청을 다시 만들 수 없습니다\n저장소가 GitLab·GitHub에 연결되어 있는지 확인하세요', reload: true };
  if (code === 'mr_already_created') return { text: '병합 요청이 이미 만들어져 있습니다. 화면을 새로 고쳤습니다.', reload: true };
  if (code === 'upstream_error') return { text: '병합 요청을 만들지 못했습니다. 작업 결과는 그대로입니다\n잠시 후 다시 시도하세요', reload: true };
  if (code === 'bad_url') return { text: MR_BAD_URL_TEXT, reload: true };
  return { text: errorText(err), reload: false };
}

// mrBlock: the merge request area of a task. Only an exact mr_state of
// created / failed / skipped shows anything. The link text is fixed (the
// number is checked), the URL only becomes an href through safeExternalHref.
function mrBlock(t, extras) {
  const state = t && typeof t.mr_state === 'string' ? t.mr_state : '';
  if (state !== 'created' && state !== 'failed' && state !== 'skipped') return null;
  const mr = extras.mr && typeof extras.mr === 'object' ? extras.mr : {};
  const msg = mr.msg ? el('p', {
    class: ['note', mr.msg.kind === 'ok' ? 'ok' : 'err'], role: mr.msg.kind === 'ok' ? 'status' : 'alert', 'data-focus-key': 'mr-msg',
  }, mr.msg.text) : null;
  let body;
  if (state === 'created') {
    const href = safeExternalHref(t.mr_url);
    // the kind only picks fixed words: a GitHub pull request path ends in /pull/<n>, a GitLab one has /merge_requests/<n>
    const gh = href !== null && /\/pull\/[0-9]+\/?$/.test(href);
    const gl = href !== null && /\/merge_requests\/[0-9]+\/?$/.test(href);
    const num = Number.isSafeInteger(t.mr_iid) && t.mr_iid > 0 ? t.mr_iid : 0;
    const label = gh ? 'GitHub에서 병합 요청(PR)' + (num ? ' #' + num : '') : gl ? 'GitLab에서 병합 요청(MR)' + (num ? ' !' + num : '') : '병합 요청' + (num ? ' ' + num : '');
    body = href
      ? [
        el('a', { class: 'btn', href, target: '_blank', rel: 'noopener noreferrer', 'data-focus-key': 'mr-link' }, label + ' 보기 ↗'),
        el('p', { class: 'note' }, '초안(Draft)입니다. 검토와 병합은 ' + (gh ? 'GitHub' : gl ? 'GitLab' : 'GitLab·GitHub') + '에서 사람이 합니다'),
      ]
      : el('p', { class: 'note' }, '병합 요청은 만들어졌지만 주소를 안전하게 표시할 수 없습니다\nGitLab·GitHub 화면에서 확인하세요');
  } else if (state === 'failed') {
    const code = typeof t.mr_code === 'string' ? t.mr_code : '';
    const why = Object.prototype.hasOwnProperty.call(MR_FAIL_REASONS, code) ? ' ' + MR_FAIL_REASONS[code] : '';
    body = [
      code === 'bad_url' ? [el('p', { class: 'note', 'data-mr-code': 'bad_url' }, MR_BAD_URL_TEXT), whyBox(MR_BAD_URL_WHY, null, MR_BAD_URL_TEXT)]
        : el('p', { class: 'note' }, '병합 요청을 만들지 못했습니다.' + why + ' 작업 결과(브랜치)는 그대로입니다'),
      el('button', {
        type: 'button', class: 'btn', 'data-focus-key': 'mr-retry', 'aria-disabled': mr.busy ? 'true' : 'false',
        'aria-busy': mr.busy ? 'true' : 'false', on: { click: () => extras.onRetryMR && extras.onRetryMR() },
      }, mr.busy ? '처리 중…' : '다시 시도'),
    ];
  } else {
    // only the exact code 'policy' (orchd's allowlist has no draft_pr) gets its own words; anything else keeps the old sentence
    body = t.mr_code === 'policy'
      ? [el('p', { class: 'note', 'data-mr-code': 'policy' }, MR_POLICY_TEXT), whyBox(MR_POLICY_WHY, null, MR_POLICY_TEXT)]
      : t.mr_code === 'switch'
        ? [el('p', { class: 'note', 'data-mr-code': 'switch' }, MR_SWITCH_TEXT), whyBox(MR_SWITCH_WHY, null, MR_SWITCH_TEXT)]
        : el('p', { class: 'note' }, '이 저장소는 병합 요청을 만들지 않습니다');
  }
  return el('div', { class: ['sec', 'ui-section'], 'data-section': 'mr' }, [el('h2', {}, '병합 요청'), body, msg]);
}

// autoMergeBlock: what auto merge decided for this task (docs/79), from the fixed code the server stored. Nothing is shown
// for a task without a record or a code of the wrong shape.
function autoMergeBlock(t) {
  const code = t && typeof t.auto_merge === 'string' ? t.auto_merge : '';
  if (!/^[a-z_]{1,32}$/.test(code)) return null;
  const body = code === 'merged' ? '자동으로 병합되었습니다.' : autoMergeText(code);
  return el('div', { class: ['sec', 'ui-section'], 'data-section': 'auto-merge' }, [el('h2', {}, '자동 병합'), el('p', { class: 'note' }, body)]);
}

const isObj = (x) => x !== null && typeof x === 'object' && !Array.isArray(x);

// --- base failure diagnosis (reference only; made by the server after a failed verification) ----

const DIAG_CONFIDENCE = { low: '낮음', medium: '보통', high: '높음' };
export const DIAG_TITLE = '실패 원인 진단 (참고용, 틀릴 수 있음)';
export const DIAG_NO_EVIDENCE = '근거를 확인하지 못함';
export const DIAG_FOOT = '복구는 아직 자동으로 하지 않습니다. 위 방법으로 직접 고친 뒤 작업을 다시 제출하세요';
// docs/47: the foot when the repair button shows under the box.
export const DIAG_FOOT_REPAIR = '아래 단추로 서명한 복구 작업을 만들거나, 직접 고친 뒤 다시 제출하세요';

// diagnosisBlock: shown only for a failed task with a usable diagnosis. Every
// value is sanitized text; the confidence only picks one of three fixed words
// (anything else, or a missing evidence, reads 낮음). No action button.
export function diagnosisBlock(t, dg, repairable) {
  if (!t || t.state !== 'failed' || !isObj(dg) || typeof dg.cause !== 'string' || typeof dg.proposal !== 'string') return null;
  const cause = inline(dg.cause, 300);
  const proposal = inline(dg.proposal, 400);
  if (cause.trim() === '' || proposal.trim() === '') return null;
  const ev = inline(typeof dg.evidence === 'string' ? dg.evidence : '', 120).trim();
  const known = Object.prototype.hasOwnProperty.call(DIAG_CONFIDENCE, dg.confidence);
  const conf = ev && known ? DIAG_CONFIDENCE[dg.confidence] : DIAG_CONFIDENCE.low;
  return el('div', { class: ['sec', 'ui-section'], 'data-section': 'diagnosis' }, [
    el('h2', {}, DIAG_TITLE),
    el('dl', {}, [
      el('dt', {}, '원인'), el('dd', {}, cause),
      el('dt', {}, '근거'), el('dd', {}, ev ? el('code', { class: 'mono' }, ev) : DIAG_NO_EVIDENCE),
      el('dt', {}, '복구 방법'), el('dd', {}, proposal),
      el('dt', {}, '신뢰도'), el('dd', {}, conf),
    ]),
    el('p', { class: 'note' }, repairable ? DIAG_FOOT_REPAIR : DIAG_FOOT),
  ]);
}

// currentProgress: what the task is doing now, from the task state and the
// latest event (the last step's start time): {kind:'running', state, elapsed}
// (elapsed in seconds, null when the start time is unknown), {kind:'waiting',
// state} (queued, needs_approval, passed, error: no timer) or {kind:'none'}
// (final or unknown state).
export function currentProgress(data, now) {
  const t = data && isObj(data.task) ? data.task : {};
  const steps = data && Array.isArray(data.steps) ? data.steps.filter(isObj) : [];
  const lastStep = steps.length ? steps[steps.length - 1] : null;
  const state = typeof t.state === 'string' ? t.state : lastStep && typeof lastStep.state === 'string' ? lastStep.state : '';
  if (!Object.prototype.hasOwnProperty.call(STATE_LABELS, state) || FINAL.has(state)) return { kind: 'none' };
  if (!RUNNING.has(state)) return { kind: 'waiting', state };
  let elapsed = null;
  const at = lastStep && lastStep.state === state ? Date.parse(lastStep.at) : NaN;
  if (now instanceof Date && Number.isFinite(at) && Number.isFinite(now.getTime())) elapsed = Math.max(0, (now.getTime() - at) / 1000);
  return { kind: 'running', state, elapsed };
}

function renderProgress(p) {
  if (p.kind === 'none') return null;
  if (p.kind === 'waiting') {
    return el('p', { class: ['progress', 'wait'] }, [el('b', {}, '대기 중'), ' · ' + stateLabel(p.state)]);
  }
  return el('p', { class: ['progress', 'run'] }, [
    el('b', {}, '진행 중'),
    ' · ' + stateLabel(p.state) + (p.elapsed === null ? '' : ' · ' + formatSeconds(p.elapsed) + ' 경과'),
  ]);
}

// Fixed confirmation texts (the impact of each action). Cancel asks in a
// dialog (docs/51 D-8); retry keeps its in-page confirmation.
const CONFIRM = {
  cancel: {
    title: '이 작업을 취소할까요?',
    impact: (state) => (state === 'queued'
      ? '대기 중인 작업이 취소되며 되돌릴 수 없습니다.'
      : '진행 중인 단계는 끝난 뒤 결과가 버려지며 되돌릴 수 없습니다.'),
    run: '작업 취소',
    open: '작업 취소',
    key: 'act-cancel',
    dialog: true,
  },
  retry: {
    title: '이 작업을 다시 시도할까요?',
    impact: () => '실패한 단계부터 다시 실행합니다. 시도 횟수와 오류는 초기화되고 커밋은 그대로입니다. 인프라 오류로 실패한 작업만, 정해진 횟수까지 가능합니다',
    run: '재시도 실행',
    open: '다시 시도',
    key: 'act-retry',
  },
};

// actionResult maps a failed cancel/retry to a FIXED text. The one server
// sentence shown is the retry `reason` (built by the server from fixed
// templates), as sanitized text. reload: the page should refetch the task.
export function actionResult(kind, err) {
  const code = err && typeof err.code === 'string' ? err.code : '';
  const status = err && typeof err.status === 'number' ? err.status : 0;
  if (code === 'state_changed') {
    return { text: '그 사이 작업 상태가 바뀌었습니다. 화면을 새로 고쳤습니다. 현재 상태를 확인하고 다시 시도하세요.', reload: true };
  }
  if (kind === 'cancel' && code === 'already_final') return { text: '이미 끝난 작업이라 취소할 수 없습니다. 화면을 새로 고쳤습니다.', reload: true };
  if (kind === 'retry' && code === 'not_retryable') {
    const reason = err && typeof err.reason === 'string' ? inline(err.reason, 300) : '';
    return { text: reason ? '다시 시도할 수 없습니다: ' + reason : '다시 시도할 수 없는 작업입니다.', reload: true };
  }
  if (status === 404) return { text: '작업을 찾을 수 없습니다.', reload: false };
  return { text: errorText(err), reload: false };
}

// actionAllowed: the server's flag for kind, honoured only when exactly true.
export function actionAllowed(t, kind) {
  if (!t || typeof t !== 'object') return false;
  return kind === 'cancel' ? t.cancellable === true : kind === 'retry' ? t.retryable === true : false;
}

// actionBlock: the cancel/retry buttons (by the server's exact-true flags)
// and, for retry, instead of its button, its in-page confirmation (cancel
// asks in a dialog, see taskView). act: {open, busy, msg}.
// The "돌아가기" button shares the opener's focus key so focus lands on it
// when the confirmation opens (replaceContent restores focus by key).
function actionBlock(t, extras) {
  const act = extras.act && typeof extras.act === 'object' ? extras.act : {};
  const kinds = ['cancel', 'retry'].filter((k) => actionAllowed(t, k));
  const out = [];
  for (const kind of kinds) {
    const c = CONFIRM[kind];
    if (act.open === kind && !c.dialog) {
      // Escape anywhere in the confirmation is "돌아가기" (nothing is sent).
      const onKey = (ev) => {
        if (!ev || ev.key !== 'Escape') return;
        if (typeof ev.preventDefault === 'function') ev.preventDefault();
        if (extras.onClose) extras.onClose();
      };
      out.push(el('div', { class: 'confirm', role: 'group', 'aria-label': c.title, on: { keydown: onKey } }, [
        el('p', { class: 'q' }, c.title),
        el('p', { class: 'meaning' }, c.impact(t.state)),
        el('div', { class: 'row' }, [
          el('button', {
            type: 'button', class: ['btn', 'primary'], 'data-focus-key': 'confirm-' + kind,
            'aria-disabled': act.busy ? 'true' : 'false', on: { click: () => extras.onRun && extras.onRun(kind) },
          }, act.busy ? '처리 중…' : c.run),
          el('button', {
            type: 'button', class: 'btn', 'data-focus-key': c.key, 'aria-disabled': act.busy ? 'true' : 'false',
            on: { click: () => extras.onClose && extras.onClose() },
          }, '돌아가기'),
        ]),
      ]));
    } else {
      out.push(el('button', {
        type: 'button', class: ['btn', c.dialog ? 'ui-danger' : null], 'data-focus-key': c.key, 'aria-disabled': act.busy ? 'true' : 'false',
        'aria-haspopup': c.dialog ? 'dialog' : null,
        on: { click: (ev) => extras.onOpen && extras.onOpen(kind, ev) },
      }, c.open));
    }
  }
  return out;
}

// The request shows two lines (docs/51 D-5); a longer one (over this many
// characters or more than two lines) gets "전체 보기", the whole text in a
// dialog. The page keeps at most REQUEST_SHOWN characters of it.
export const REQUEST_FULL_AT = 100;
const REQUEST_SHOWN = 600;

export function requestBlock(prompt) {
  if (typeof prompt !== 'string' || prompt === '') return el('p', { class: 'note' }, '(비어 있음)');
  const full = sanitize(prompt, { keepNewline: true, keepTab: true });
  const lines = full.split('\n');
  const long = full.length > REQUEST_FULL_AT || lines.length > 2;
  const shown = lines.slice(0, 3).join('\n');
  return el('div', {}, [
    el('p', { class: ['ui-req', 'ui-clamp-2'] }, shown.length > REQUEST_SHOWN ? clip(shown, REQUEST_SHOWN).text + '…' : shown),
    long ? el('button', {
      type: 'button', class: 'btn', 'data-focus-key': 'req-full', 'aria-haspopup': 'dialog',
      on: { click: (ev) => openTextDialog({ title: '요청 내용', text: full, returnFocusTo: ev && ev.currentTarget }) },
    }, '전체 보기') : null,
  ]);
}

// renderTask: data is the events response {task, steps, verify}. extras:
// {report, approval, now, onLoadReport}.
export function renderTask(data, extras) {
  extras = extras || {};
  const t = data && typeof data.task === 'object' && data.task ? data.task : {};
  const id = idOf(t.id);
  const head = typeof t.head_sha === 'string' && HEX_RE.test(t.head_sha) ? t.head_sha.slice(0, 12) : '';
  const waiting = t.state === 'needs_approval';
  const ap = extras.approval && typeof extras.approval === 'object' ? extras.approval : null;

  const act = extras.act && typeof extras.act === 'object' ? extras.act : {};
  const actionNodes = actionBlock(t, extras);
  const actionBtns = actionNodes.filter((n) => n.tagName === 'BUTTON');
  const isCancel = (n) => n.getAttribute('data-focus-key') === CONFIRM.cancel.key;
  // one row on the body's left edge (D-4): the main action first, the danger action (cancel) last, pushed right
  const actions = el('div', { class: 'ui-actions' }, [
    ...actionBtns.filter((n) => !isCancel(n)),
    id && head ? el('a', { class: 'btn', href: '#/diff/' + id, 'data-focus-key': 'to-diff' }, '변경 내용(diff) 보기') : null,
    !head ? el('span', { class: 'note' }, 'head 커밋이 아직 없어 diff를 볼 수 없습니다.') : null,
    el('a', { class: 'btn', href: '#/tasks' }, '← 목록'),
    ...actionBtns.filter(isCancel),
  ]);

  const approval = waiting
    ? el('div', { class: 'todo', role: 'status' }, [
      el('span', {}, [
        el('b', {}, '사람의 승인을 기다리는 중'),
        ap && typeof ap.reason === 'string' ? ' · ' + inline(ap.reason, 160) : null,
      ]),
      el('a', { href: ap && idOf(ap.id) ? '#/approvals/' + idOf(ap.id) : '#/approvals', 'data-focus-key': 'to-approvals' }, '승인 화면으로 →'),
    ])
    : null;

  const reason = typeof t.error === 'string' && t.error
    ? el('div', { class: ['sec', 'ui-section'] }, [
      el('h2', {}, t.state === 'failed' ? '실패 이유' : '오류'),
      textBlock(t.error, '실패 또는 오류 이유', { chunk: 40 }),
    ])
    : null;

  // docs/47: the repair form or confirmation takes the place of the task
  const repairing = extras.repair && typeof extras.repair.isOpen === 'function' && extras.repair.isOpen();
  const main = repairing ? repairPanel(extras.repair) : el('div', { class: ['panel', 'canvas', 'ui-detail'] }, [
    el('div', { class: 'ui-page-head' }, el('div', {}, [
      el('h1', { id: 'h-task' }, [id ? '작업 #' + id : '작업', ' ', stateChip(t.state)]),
      el('p', { class: 'ui-sub' }, [inline(t.repo, 80), ' · ', inline(t.base, 60)]),
    ])),
    approval,
    renderProgress(currentProgress(data, extras.now)),
    diagnosisBlock(t, extras.diagnosis, repairShown(t, extras.diagnosis, extras.repairStatus)),
    repairBlock(t, extras.diagnosis, extras.repairStatus, extras.onRepairOpen),
    actions,
    ...actionNodes.filter((n) => n.tagName !== 'BUTTON'),
    act.msg ? el('p', { class: ['note', act.msg.kind === 'ok' ? 'ok' : 'err'], role: act.msg.kind === 'ok' ? 'status' : 'alert', 'data-focus-key': 'act-msg' }, act.msg.text) : null,
    mrBlock(t, extras),
    autoMergeBlock(t),
    el('div', { class: ['sec', 'ui-section'] }, [el('h2', {}, '시간 분포'), renderTimeline(data && data.steps, { now: extras.now })]),
    depsLine(data && data.steps),
    reason,
    agentTailBlock(t, data && data.steps),
    el('div', { class: ['sec', 'ui-section'] }, [el('h2', {}, '요청 내용'), requestBlock(t.prompt)]),
    el('div', { class: ['sec', 'ui-section'] }, [el('h2', {}, '검증 보고서'), reportBlock(extras.report, extras.onLoadReport)]),
  ]);

  const info = el('aside', { class: ['panel', 'insp'], 'aria-label': '작업 정보' }, [
    el('div', { class: 'ui-section' }, [el('h2', {}, '정보'), el('dl', { class: 'ui-kv' }, [
      el('dt', {}, '종류'), el('dd', {}, inline(t.class, 40)),
      el('dt', {}, '에이전트'), el('dd', {}, inline(t.agent, 40)),
      el('dt', {}, '시도'), el('dd', {}, Number.isFinite(t.attempts) ? String(t.attempts) : '-'),
      el('dt', {}, '재시도'), el('dd', {}, t.retries === undefined ? '0' : Number.isSafeInteger(t.retries) && t.retries >= 0 ? String(t.retries) : '-'),
      el('dt', {}, '마지막 변경'), el('dd', { class: 'mono' }, typeof t.actor === 'string' && t.actor ? inline(t.actor, 80) : '-'),
      el('dt', {}, 'head'), el('dd', { class: 'mono' }, head || '-'),
      el('dt', {}, '판정'), el('dd', {}, t.verdict ? inline(t.verdict, 40) : '-'),
      el('dt', {}, '만든 때'), el('dd', { class: ['mono', 'ui-time'] }, formatTime(t.created_at)),
      el('dt', {}, '갱신'), el('dd', { class: ['mono', 'ui-time'] }, formatTime(t.updated_at)),
    ])]),
    el('div', { class: ['sec', 'ui-section'] }, [el('h2', {}, '검증 시간 요약'), verifyBlock(data && data.verify)]),
    el('div', { class: ['sec', 'ui-section'] }, [el('h2', {}, '단계 기록'), renderSteps(data && data.steps)]),
  ]);
  return el('div', { class: ['ws', 'ui-split'] }, [main, info]);
}

export function taskView(ctx) {
  const id = idOf(ctx.params && ctx.params[0]);
  ctx.setCrumb(id ? '작업 #' + id : '작업');
  if (!id) {
    ctx.root.append(errorPane({ status: 404 }, '#/tasks', '← 작업 목록'));
    return;
  }
  const st = { data: null, approval: null, diagnosis: null, repairStatus: null, report: { status: 'idle' }, act: { open: null, busy: false, msg: null }, mr: { busy: false, msg: null } };
  // docs/47: the repair flow; after its apply the task and the repair status are read again
  const repair = makeRepair(ctx, id, {
    onChange: () => paint(),
    onDone: async () => {
      st.repairStatus = null;
      try {
        const r = await fetchData();
        if (ctx.signal && ctx.signal.aborted) return;
        st.data = r.data;
        st.approval = r.approval;
        st.diagnosis = r.diagnosis;
        st.repairStatus = r.repairStatus;
        last = keyOf(r);
      } catch { /* the next poll shows it */ }
      paint();
    },
  });
  const openRepair = () => {
    const t = st.data && st.data.task;
    if (t && repairShown(t, st.diagnosis, st.repairStatus)) repair.open(t, st.diagnosis);
  };
  // the time bars start at their previous widths and slide to the new ones once mounted (docs/51 D-7)
  let barsBefore = null;
  const paint = () => {
    const node = renderTask(st.data, {
      report: st.report, approval: st.approval, now: new Date(), onLoadReport: loadReport,
      act: st.act, onOpen: openConfirm, onClose: closeConfirm, onRun: runAction,
      mr: st.mr, onRetryMR: retryMR, diagnosis: st.diagnosis,
      repairStatus: st.repairStatus, onRepairOpen: openRepair, repair,
    });
    const bars = holdBars(node, barsBefore);
    barsBefore = bars.widths;
    replaceContent(ctx.root, node);
    bars.play();
  };
  async function loadReport() {
    st.report = { status: 'loading' };
    paint();
    try {
      const rep = await ctx.get('/api/v1/tasks/' + id + '/report');
      if (ctx.signal && ctx.signal.aborted) return;
      st.report = { status: 'ok', text: JSON.stringify(rep, null, 2) };
    } catch (err) {
      if (ctx.signal && ctx.signal.aborted) return;
      st.report = { status: 'error', err, notFound: err && err.status === 404 };
    }
    paint();
  }

  // fetchData reads the task page data (events and, while waiting, the reason).
  async function fetchData() {
    const data = await ctx.get('/api/v1/tasks/' + id + '/events', { polling: true });
    let approval = null;
    if (data && data.task && data.task.state === 'needs_approval') {
      try {
        const list = await ctx.get('/api/v1/approvals', { polling: true });
        approval = (Array.isArray(list) ? list : []).find((a) => a && String(a.task_id) === id) || null;
      } catch { /* the banner works without the reason */ }
    }
    // a failed task may have a diagnosis; none (404) or any error shows nothing
    let diagnosis = null;
    if (data && data.task && data.task.state === 'failed') {
      try {
        diagnosis = await ctx.get('/api/v1/tasks/' + id + '/diagnosis', { polling: true });
      } catch { diagnosis = null; }
    }
    // docs/47: whether the repair button shows, asked once per diagnosis (not polled)
    let repairStatus = st.repairStatus;
    if (diagnosis && repairStatus === null) {
      try {
        repairStatus = await ctx.get('/api/v1/tasks/' + id + '/repair', { polling: true });
      } catch { repairStatus = null; }
    }
    return { data, approval, diagnosis, repairStatus: diagnosis ? repairStatus : null };
  }
  let last = '';
  const keyOf = ({ data, approval, diagnosis, repairStatus }) => {
    const live = data && Array.isArray(data.steps) && data.steps.length && RUNNING.has(data.steps[data.steps.length - 1].state);
    return JSON.stringify([data, approval, diagnosis, repairStatus, live ? Math.floor(Date.now() / POLL_MS) : 0]);
  };

  // cancel / retry: ask first (nothing is sent), then ONE request; the busy
  // flag is set before the first await so a double click sends once.
  // Cancel asks in a dialog (outside the repainted page, so a poll keeps it
  // open); retry asks in the page.
  let cancelDlg = null;
  const byKey = (node, key) => {
    if (!node || node.nodeType !== 1) return null;
    if (node.getAttribute('data-focus-key') === key) return node;
    for (const c of node.childNodes) {
      const f = byKey(c, key);
      if (f) return f;
    }
    return null;
  };
  function openCancelDialog(ev) {
    if (cancelDlg) return;
    const c = CONFIRM.cancel;
    const t = st.data && st.data.task;
    st.act = { open: 'cancel', busy: false, msg: null };
    paint();
    cancelDlg = openDialog({
      title: c.title,
      size: 'sm',
      body: c.impact(t && t.state),
      returnFocusTo: ev && ev.currentTarget,
      actions: [{ label: '취소' }, { label: c.run, kind: 'danger', onClick: () => { runAction('cancel'); } }],
      onClose: () => {
        cancelDlg = null;
        // closed without running (취소, ESC, backdrop, the flag went away): forget it
        if (st.act.open === 'cancel' && !st.act.busy) st.act = { open: null, busy: false, msg: st.act.msg };
        // the page may have been repainted while it was open: focus the opener as it is now
        const opener = byKey(ctx.root, c.key);
        if (opener && typeof opener.focus === 'function') opener.focus();
      },
    });
  }
  ctx.onLeave(() => { if (cancelDlg) cancelDlg.close('leave'); });
  function openConfirm(kind, ev) {
    if (st.act.busy) return;
    if (CONFIRM[kind] && CONFIRM[kind].dialog) {
      openCancelDialog(ev);
      return;
    }
    st.act = { open: kind, busy: false, msg: null };
    paint();
  }
  function closeConfirm() {
    if (st.act.busy) return;
    st.act = { open: null, busy: false, msg: null };
    paint();
  }
  async function runAction(kind) {
    if (st.act.busy || st.act.open !== kind) return;
    st.act = { open: kind, busy: true, msg: null };
    paint();
    let msg;
    let reload = true;
    try {
      await ctx.post('/api/v1/tasks/' + id + '/' + kind, {});
      msg = { kind: 'ok', text: kind === 'cancel' ? '취소를 요청했습니다. 화면을 새로 고쳤습니다.' : '다시 시도를 요청했습니다. 실패한 단계부터 다시 진행됩니다.' };
    } catch (err) {
      const r = actionResult(kind, err);
      msg = { kind: 'error', text: r.text };
      reload = r.reload;
    }
    if (ctx.signal && ctx.signal.aborted) return;
    st.act = { open: null, busy: false, msg };
    if (reload) {
      try {
        const r = await fetchData();
        if (ctx.signal && ctx.signal.aborted) return;
        st.data = r.data;
        st.approval = r.approval;
        st.diagnosis = r.diagnosis;
        st.repairStatus = r.repairStatus;
        last = keyOf(r);
      } catch { /* the next poll shows the failure */ }
    }
    paint();
  }

  // retryMR: ONE request (the busy flag is set before the first await), then
  // the task is refetched so the new merge request state shows.
  async function retryMR() {
    if (st.mr.busy) return;
    st.mr = { busy: true, msg: null };
    paint();
    let msg;
    let reload = true;
    try {
      await ctx.post('/api/v1/tasks/' + id + '/mr', {}, { noRetry429: true });
      msg = { kind: 'ok', text: '병합 요청을 만들었습니다' };
    } catch (err) {
      const r = mrRetryResult(err);
      msg = { kind: 'error', text: r.text };
      reload = r.reload;
    }
    if (ctx.signal && ctx.signal.aborted) return;
    st.mr = { busy: false, msg };
    if (reload) {
      try {
        const r = await fetchData();
        if (ctx.signal && ctx.signal.aborted) return;
        st.data = r.data;
        st.approval = r.approval;
        st.diagnosis = r.diagnosis;
        st.repairStatus = r.repairStatus;
        last = keyOf(r);
      } catch { /* the next poll shows the failure */ }
    }
    paint();
  }

  ctx.root.append(el('p', { class: 'lead' }, '불러오는 중…'));
  ctx.poll(async () => {
    try {
      const r = await fetchData();
      if (ctx.signal && ctx.signal.aborted) return;
      const key = keyOf(r);
      if (st.data && key === last) return;
      // the repair form or confirmation stays as it is while it is open
      if (repair.isOpen()) return;
      last = key;
      st.data = r.data;
      st.approval = r.approval;
      st.diagnosis = r.diagnosis;
      st.repairStatus = r.repairStatus;
      // The flag went away while the confirmation was open (the task moved
      // on): the confirmation disappears, so forget it too; otherwise it would
      // pop up again if the flag came back later.
      if (st.act.open && !st.act.busy && !actionAllowed(r.data && r.data.task, st.act.open)) {
        if (cancelDlg) cancelDlg.close('gone');
        st.act = { open: null, busy: false, msg: st.act.msg };
      }
      paint();
    } catch (err) {
      if (!(ctx.signal && ctx.signal.aborted) && !st.data) replaceContent(ctx.root, errorPane(err, '#/tasks', '← 작업 목록'));
      throw err;
    }
  }, POLL_MS);
}

registerView('task', taskView);
