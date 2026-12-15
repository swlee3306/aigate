// planview.js: the plan document screen (#/plans/<id>), docs/71 and docs/72.
//
// States: drafting (the AI is working: read-only, the screen refreshes itself), reviewing (the person edits, answers,
// asks for another round, approves), approved (frozen: read-only until 승인 해제), draft_failed and cancelled
// (read-only). The person's edits live in this closure until 저장 or 다시 다듬기 sends them; an unsaved edit guards
// the screen against leaving, and 승인 is refused while the screen differs from the saved document, so what is
// approved is exactly what the person saw.
//
// Everything the AI or the server returns is hostile text: cut, made visible with sanitize() and put on the page as
// text nodes or input values, never as markup or links. Element ids are used only when they have the server's shape.

import { el, clear, inline, clip, sanitize, errorPane } from '../render.js';
import { registerView, PLAN_ID_RE } from '../router.js';
import { replaceContent } from '../shell.js';
import { planStateText, PLAN_MAX_ROUNDS } from './plans.js';

const ITEM_ID = /^[a-z][0-9]{1,3}$/; // i1, q1, s1 (internal/plandoc)
const L = { summary: 600, title: 120, description: 800, sliceTitle: 80, instruction: 1500, comment: 300, answer: 500, note: 2000, text: 300, file: 200, shown: 20000, events: 10 };
const LARGE_FILES = 5;
const LARGE_LINES = 150;
const PREVIEW_TIMEOUT_MS = 25000;
const ROUND_TIMEOUT_MS = 90000; // the broker's own limit is 70 s
const DRAFT_POLL_MS = 3000;
const OOS_OPEN_MAX = 5; // more items than this are folded
const CHAIN_POLL_MS = 5000; // docs/75: a running chain refreshes itself
const SLICE_ATTEMPTS_MAX = 3;
// docs/75: fixed words for a slice's state and for why a chain is paused (the server sends codes, never text we draw)
const SLICE_STATE_TEXT = { waiting: '대기', submitted: '작업 중', waiting_merge: '병합 대기', merged: '병합됨', skipped: '건너뜀', failed: '멈춤(실패)', cancelled: '취소됨' };
const SLICE_MARK = { waiting: '·', submitted: '▶', waiting_merge: '⏳', merged: '✔', skipped: '↷', failed: '✖', cancelled: '–' };
// AUTO_MERGE_WHY: what the fixed codes auto merge records mean for a slice waiting on its merge (docs/79).
const AUTO_MERGE_ACT = ' 확인한 뒤 병합 요청을 직접 병합하세요.';
const AUTO_MERGE_WHY = {
  cap_reached: '하루 자동 병합 상한에 걸려 자동으로 병합되지 않았습니다. 병합 요청을 직접 병합하세요.',
  review_warn: '자동 리뷰에 경고가 있어 자동 병합하지 않았습니다.' + AUTO_MERGE_ACT,
  too_large: '변경이 너무 커서(파일 5개·150줄 초과) 자동 병합하지 않았습니다.' + AUTO_MERGE_ACT,
  review_incomplete: '자동 리뷰가 끝나지 않아 자동 병합하지 않았습니다.' + AUTO_MERGE_ACT,
  nothing_to_review: '리뷰할 변경이 없어 자동 병합하지 않았습니다.' + AUTO_MERGE_ACT,
  approval_history: '승인이 필요했던 작업이라 자동 병합하지 않았습니다.' + AUTO_MERGE_ACT,
  linked_task: '수정·복구 작업이라 자동 병합하지 않았습니다.' + AUTO_MERGE_ACT,
  not_ok: '검사 결과가 통과가 아니라 자동 병합하지 않았습니다.' + AUTO_MERGE_ACT,
  size_unknown: '변경 크기를 읽지 못해 자동 병합하지 않았습니다.' + AUTO_MERGE_ACT,
  check_failed: '검사를 끝내지 못해 자동 병합하지 않았습니다.' + AUTO_MERGE_ACT,
  unsupported: '자동 병합 기능이 연결되어 있지 않아 병합하지 않았습니다. 병합 요청을 직접 병합하세요.',
  not_open: '병합 요청이 열려 있지 않아 자동 병합하지 않았습니다.' + AUTO_MERGE_ACT,
  draft: '병합 요청이 초안 상태라 자동 병합하지 않았습니다.' + AUTO_MERGE_ACT,
  sha_mismatch: '검사한 뒤 내용이 바뀌어 자동 병합하지 않았습니다.' + AUTO_MERGE_ACT,
  not_mergeable: '병합할 수 없는 상태(충돌 등)라 자동 병합이 되지 않았습니다. 해결한 뒤 병합 요청을 직접 병합하세요.',
  forbidden: '병합 권한이 없어 자동 병합하지 않았습니다. 병합 요청을 직접 병합하세요.',
  api_error: '서버가 오류를 돌려줘 자동 병합하지 못했습니다.' + AUTO_MERGE_ACT,
  unknown: '병합이 되었는지 확인하지 못했습니다.' + AUTO_MERGE_ACT,
  internal_error: '내부 오류로 자동 병합하지 못했습니다.' + AUTO_MERGE_ACT,
};
const AUTO_MERGE_CODE = /^[a-z_]{1,32}$/;
// mergeWaitNote: the sentence for the first slice waiting on its merge, or '' when none waits (or auto merge just merged it).
function mergeWaitNote(slices) {
  const w = slices.find((x) => x && x.state === 'waiting_merge');
  if (!w) return '';
  const code = typeof w.auto_merge === 'string' && AUTO_MERGE_CODE.test(w.auto_merge) ? w.auto_merge : '';
  if (code === 'merged') return '';
  if (code && AUTO_MERGE_WHY[code]) return AUTO_MERGE_WHY[code];
  if (code) return '자동 병합이 되지 않았습니다(사유 코드 ' + code + '). 병합 요청을 직접 병합하세요.';
  return '병합을 기다리는 중입니다. 프로젝트의 자동 병합이 꺼져 있거나 하루 상한에 걸렸다면 병합 요청을 직접 병합해야 다음 조각으로 넘어갑니다.';
}

const PAUSED_KIND_TEXT = { human_wait: '사람 확인 대기', cap_wait: '자동 병합 상한 대기', stalled: '24시간 넘게 병합을 기다림', policy_off: '정책이 꺼져 있음', failure: '조각 실패', queue_blocked: '대기열이 가득 참', user: '사용자가 멈춤' };
const safeInt = (n) => (Number.isSafeInteger(n) && n > 0 ? n : 0);
const has = (o, k) => Object.prototype.hasOwnProperty.call(o, k);
const str = (x) => (typeof x === 'string' ? x : '');
const arr = (x) => (Array.isArray(x) ? x : []);
const obj = (x) => (x && typeof x === 'object' && !Array.isArray(x) ? x : {});
// show: text from outside made safe and bounded (cut first so a huge string is never sanitized whole)
function show(s, max, newline) {
  const pre = clip(str(s), max + 64).text;
  return clip(sanitize(pre, { keepNewline: !!newline }), max).text;
}
// whoText: an actor string ("session:home-passkey") as the account name, safe to show
const whoText = (a) => inline(str(a).replace(/^(session|token|socket):/, ''), 64) || '알 수 없음';
const msgOf = (err) => inline(err && typeof err.message === 'string' && err.message ? err.message : '알 수 없는 오류가 발생했습니다.', 300);
const when = (s) => inline(str(s).slice(0, 16).replace('T', ' '), 20);

export async function planDocView(ctx) {
  const id = ctx.params && ctx.params[0];
  ctx.setCrumb('계획서');
  if (typeof id !== 'string' || !PLAN_ID_RE.test(id)) {
    ctx.root.append(errorPane({ status: 404 }, '#/plans', '← 계획서'));
    return;
  }
  ctx.root.append(el('p', { class: 'lead' }, '불러오는 중…'));
  const base = '/api/v1/plans/' + id;
  const alive = () => !(ctx.signal && ctx.signal.aborted);
  const navigate = ctx.navigate || ((hash) => { globalThis.location.hash = hash; });

  const S = {
    view: null, // the last server view
    loc: null, // the person's local edits {items, questions, slices}
    note: '',
    message: null,
    busy: false,
    cancelArmed: false,
    skipArmed: null,
    opened: new Map(), // slice id -> {text, large} while its final sentence is open
    cands: null, // docs/77: the accounts the plan could be shared with (loaded when the share panel is opened)
    shareOpen: false,
  };
  let h = {};
  let poller = null;
  let pollerFor = '';
  let armed = false;

  // ---- local edit model ----------------------------------------------------
  const docOf = () => (S.view && S.view.doc && typeof S.view.doc === 'object' ? S.view.doc : null);
  // docs/77: the caller's role. A missing field (an older server) means the owner, as before.
  const roleOf = () => (S.view && ['owner', 'approver', 'editor', 'viewer'].includes(S.view.my_role) ? S.view.my_role : 'owner');
  const isOwner = () => roleOf() === 'owner';
  const canDecide = () => roleOf() === 'owner' || roleOf() === 'approver'; // approve, run, pause, retry, skip
  const canEdit = () => roleOf() !== 'viewer';
  const editable = () => !!S.view && S.view.state === 'reviewing' && !!docOf() && canEdit();
  const items = () => arr(docOf() && docOf().items).filter((x) => x && ITEM_ID.test(str(x.id)));
  const questions = () => arr(docOf() && docOf().questions).filter((x) => x && ITEM_ID.test(str(x.id)));
  const slices = () => arr(docOf() && docOf().slices).filter((x) => x && ITEM_ID.test(str(x.id)));

  function resetLocal() {
    S.loc = { items: {}, questions: {}, slices: {} };
    for (const x of items()) S.loc.items[x.id] = { title: show(x.title, L.title), description: show(x.description, L.description, true), checked: x.checked === true, comment: show(x.comment, L.comment, true) };
    for (const x of questions()) S.loc.questions[x.id] = { answer: show(x.answer, L.answer, true) };
    for (const x of slices()) S.loc.slices[x.id] = { title: show(x.title, L.sliceTitle), instruction: show(x.instruction, L.instruction, true) };
    S.note = '';
  }

  // diff: only what differs from the saved document, in document order; a category with no change is left out
  function diff() {
    const e = {};
    const it = [];
    for (const x of items()) {
      const a = S.loc.items[x.id];
      const o = { id: x.id };
      if (a.title !== show(x.title, L.title)) o.title = a.title;
      if (a.description !== show(x.description, L.description, true)) o.description = a.description;
      if (a.checked !== (x.checked === true)) o.checked = a.checked;
      if (a.comment !== show(x.comment, L.comment, true)) o.comment = a.comment;
      if (Object.keys(o).length > 1) it.push(o);
    }
    if (it.length) e.items = it;
    const qs = [];
    for (const x of questions()) {
      if (S.loc.questions[x.id].answer !== show(x.answer, L.answer, true)) qs.push({ id: x.id, answer: S.loc.questions[x.id].answer });
    }
    if (qs.length) e.questions = qs;
    const sl = [];
    for (const x of slices()) {
      const a = S.loc.slices[x.id];
      const o = { id: x.id };
      if (a.title !== show(x.title, L.sliceTitle)) o.title = a.title;
      if (a.instruction !== show(x.instruction, L.instruction, true)) o.instruction = a.instruction;
      if (Object.keys(o).length > 1) sl.push(o);
    }
    if (sl.length) e.slices = sl;
    return e;
  }
  const dirty = () => editable() && (Object.keys(diff()).length > 0 || S.note.trim() !== '');
  const unsavedEdits = () => editable() && Object.keys(diff()).length > 0;

  // ---- leave guard -----------------------------------------------------------
  const onUnload = (ev) => {
    if (!dirty()) return;
    if (ev && typeof ev.preventDefault === 'function') ev.preventDefault();
    if (ev) ev.returnValue = '';
  };
  const win = () => (typeof globalThis.addEventListener === 'function' ? globalThis : null);
  function syncGuard() {
    const want = dirty();
    if (want && !armed && win()) { win().addEventListener('beforeunload', onUnload); armed = true; }
    if (!want && armed) { win().removeEventListener('beforeunload', onUnload); armed = false; }
  }
  if (ctx.setLeaveGuard) ctx.setLeaveGuard(dirty);
  ctx.onLeave(() => {
    if (armed && win()) { win().removeEventListener('beforeunload', onUnload); armed = false; }
    if (poller) { poller.stop(); poller = null; }
    if (ctx.setLeaveGuard) ctx.setLeaveGuard(null);
  });

  // ---- actions ---------------------------------------------------------------
  function say(text, kind) {
    S.message = text ? { text, kind: kind || 'info' } : null;
    if (!h.msg) return;
    clear(h.msg);
    if (!S.message) { h.msg.setAttribute('hidden', ''); return; }
    h.msg.removeAttribute('hidden');
    h.msg.setAttribute('role', S.message.kind === 'error' ? 'alert' : 'status');
    h.msg.appendChild(globalThis.document.createTextNode(S.message.text));
  }
  function adopt(v) {
    S.view = v && typeof v === 'object' ? v : S.view;
    S.opened = new Map();
    S.cancelArmed = false;
    S.skipArmed = null;
    resetLocal();
    paint();
  }
  async function run(label, fn) {
    if (S.busy) return;
    S.busy = true;
    if (label) say(label, 'info');
    try {
      await fn();
    } catch (err) {
      if (!alive()) return;
      say(msgOf(err), 'error');
    } finally {
      S.busy = false;
    }
  }

  const onSave = () => run('저장하는 중…', async () => {
    const edits = diff();
    if (Object.keys(edits).length === 0) { say('저장할 변경이 없습니다.', 'info'); return; }
    const v = await ctx.put(base + '/doc', { edits });
    if (alive()) adopt(v);
  });

  const onRound = () => run('보낼 파일을 확인하는 중…', async () => {
    if (S.view.round >= (S.view.max_rounds || PLAN_MAX_ROUNDS)) { say('더 다듬을 수 없습니다.', 'error'); return; }
    const pv = await ctx.post('/api/v1/refine/preview', { repo: S.view.project, text: S.view.requirement }, { timeoutMs: PREVIEW_TIMEOUT_MS, noRetry429: true });
    if (!alive()) return;
    if (!pv || pv.allowed !== true || typeof pv.selection_id !== 'string' || pv.selection_id === '') {
      say('이 저장소는 AI로 보내도록 허용되어 있지 않습니다. 서버 정책을 확인하세요.', 'error');
      return;
    }
    say('AI가 계획서를 다시 다듬는 중입니다. 최대 1분 정도 걸립니다…', 'info');
    const v = await ctx.post(base + '/round', { selection_id: pv.selection_id, edits: diff(), note: S.note }, { timeoutMs: ROUND_TIMEOUT_MS, noRetry429: true });
    if (alive()) adopt(v);
  });

  const onApprove = () => run('승인하는 중…', async () => {
    if (unsavedEdits()) { say('고친 내용을 먼저 저장하세요.', 'error'); return; }
    const v = await ctx.post(base + '/approve', {});
    if (alive()) adopt(v);
  });
  const onUnapprove = () => run('승인을 해제하는 중…', async () => {
    const v = await ctx.post(base + '/unapprove', {});
    if (alive()) adopt(v);
  });
  // ---- the chain (docs/75) ---------------------------------------------------
  const chainCall = (label, path, body) => run(label, async () => {
    const v = await ctx.post(base + path, body || {});
    if (alive()) adopt(v);
  });
  const onStart = () => chainCall('시작하는 중…', '/start');
  const onPause = () => chainCall('일시정지하는 중…', '/pause');
  const onResume = () => chainCall('다시 시작하는 중…', '/resume');
  const onRetry = (sid) => chainCall('조각을 다시 시도하는 중…', '/slices/' + sid + '/retry');
  const hasDependents = (sid) => arr(S.view.slices).some((x) => x && ITEM_ID.test(str(x.id)) && arr(x.depends_on).includes(sid) && (x.state === 'waiting' || x.state === 'failed'));
  const onSkip = (sid, button) => {
    if (hasDependents(sid) && S.skipArmed !== sid) {
      S.skipArmed = sid;
      clear(button);
      button.appendChild(globalThis.document.createTextNode('이 조각에 의존하는 조각도 함께 건너뛰기'));
      return;
    }
    const confirm = hasDependents(sid);
    S.skipArmed = null;
    chainCall('건너뛰는 중…', '/slices/' + sid + '/skip', { confirm_dependents: confirm });
  };
  function chainBlock(v) {
    const rows = arr(v.slices).filter((x) => x && ITEM_ID.test(str(x.id)));
    if (rows.length === 0) return [];
    const chips = rows.map((x, i) => {
      const st = has(SLICE_STATE_TEXT, x.state) ? x.state : 'waiting';
      const task = safeInt(x.task_id);
      const pr = safeInt(x.pr_iid);
      return (i + 1) + ' ' + SLICE_MARK[st] + ' ' + SLICE_STATE_TEXT[st] + (pr ? ' #' + pr : '') + (task && st === 'submitted' ? ' 작업 #' + task : '');
    });
    const out = [el('p', { class: 'lead', role: 'status', id: 'pv-chain' }, chips.join(' · '))];
    const taskLinks = rows.filter((x) => safeInt(x.task_id) > 0 && x.state !== 'waiting');
    if (taskLinks.length) {
      out.push(el('div', { class: 'ui-actions' }, taskLinks.map((x) => el('a', { href: '#/tasks/' + safeInt(x.task_id), class: 'btn' }, '조각 ' + str(x.id) + ' 작업 #' + safeInt(x.task_id)))));
    }
    if (v.state === 'paused') {
      const kind = has(PAUSED_KIND_TEXT, v.paused_kind) ? PAUSED_KIND_TEXT[v.paused_kind] : '멈춤';
      out.push(el('p', { class: 'lead', role: 'alert', id: 'pv-paused' }, '멈춤 · ' + kind + (str(v.paused_reason) ? ' (' + inline(v.paused_reason, 32) + ')' : '')));
      for (const x of canDecide() ? rows.filter((y) => y.state === 'failed') : []) {
        const exhausted = Number.isSafeInteger(x.attempts) && x.attempts >= SLICE_ATTEMPTS_MAX;
        const retry = el('button', { type: 'button', class: 'btn', 'data-focus-key': 'pv-retry-' + x.id, on: { click: () => onRetry(x.id) } }, '조각 ' + str(x.id) + ' 재시도 (' + (Number.isSafeInteger(x.attempts) ? x.attempts : 0) + '/' + SLICE_ATTEMPTS_MAX + ')');
        if (exhausted) retry.setAttribute('disabled', '');
        const skip = el('button', { type: 'button', class: 'btn', 'data-focus-key': 'pv-skip-' + x.id }, '조각 ' + str(x.id) + ' 건너뛰기');
        skip.addEventListener('click', () => onSkip(x.id, skip));
        out.push(el('div', { class: 'ui-actions' }, [retry, skip]));
      }
    }
    return [section('진행', out)];
  }

  const onCancel = () => {
    if (!S.cancelArmed) { S.cancelArmed = true; if (h.cancel) { clear(h.cancel); h.cancel.appendChild(globalThis.document.createTextNode('정말 취소하기')); } return; }
    run('취소하는 중…', async () => {
      const v = await ctx.post(base + '/cancel', {});
      if (alive()) adopt(v);
    });
  };

  async function toggleSentence(sid, box, button) {
    if (S.opened.has(sid)) {
      S.opened.delete(sid);
      clear(box);
      clear(button); button.appendChild(globalThis.document.createTextNode('최종 문장 보기'));
      return;
    }
    await run('', async () => {
      const r = await ctx.get(base + '/slices/' + sid + '/instruction');
      if (!alive()) return;
      S.opened.set(sid, { text: show(obj(r).instruction, L.shown, true), large: obj(r).large === true });
      paintSentence(sid, box, button);
    });
  }
  function paintSentence(sid, box, button) {
    const o = S.opened.get(sid);
    clear(box);
    clear(button); button.appendChild(globalThis.document.createTextNode('최종 문장 닫기'));
    if (!o) return;
    box.appendChild(el('p', { class: 'ui-sub' }, '에이전트가 받을 문장입니다(저장된 내용 기준, 고칠 수 없습니다).'));
    box.appendChild(el('pre', {}, o.text));
  }

  // ---- rendering ---------------------------------------------------------------
  const sizeOf = (s) => {
    const f = Number.isSafeInteger(s.est_files) ? s.est_files : 0;
    const l = Number.isSafeInteger(s.est_lines) ? s.est_lines : 0;
    return { f, l, large: s.large === true || f > LARGE_FILES || l > LARGE_LINES };
  };
  const sizeText = (z) => '파일 약 ' + z.f + '개 · 약 ' + z.l + '줄';
  const hint = (t) => el('p', { class: 'ui-sub' }, t);

  // "이번에 하지 않을 것": a long list is folded so it does not push the working parts of the screen down
  function oosBlock(oos) {
    const ul = el('ul', { class: 'plan-oos' }, oos.map((o) => el('li', {}, show(o, 200))));
    if (oos.length <= OOS_OPEN_MAX) return section('이번에 하지 않을 것', [ul]);
    return section('이번에 하지 않을 것', [el('details', {}, [el('summary', {}, oos.length + '개 보기'), ul])]);
  }
  function section(title, children) {
    return el('div', { class: 'ui-section' }, [el('h2', {}, title), ...children]);
  }
  function field(idv, label, node) {
    return el('div', { class: 'field' }, [el('label', { for: idv }, label), node]);
  }
  function textInput(idv, value, max, onInput) {
    const n = el('input', { type: 'text', id: idv, autocomplete: 'off', spellcheck: 'false', maxlength: String(max), 'data-focus-key': idv, on: { input: () => { onInput(n.value); refresh(); } } });
    n.value = value;
    return n;
  }
  function area(idv, value, max, onInput) {
    const n = el('textarea', { id: idv, spellcheck: 'false', maxlength: String(max), 'data-focus-key': idv, on: { input: () => { onInput(n.value); refresh(); } } });
    n.value = value;
    return n;
  }
  function setDisabled(node, on) {
    if (!node) return;
    if (on) node.setAttribute('disabled', ''); else node.removeAttribute('disabled');
  }
  // refresh: after any input, no repaint (focus must stay): only the buttons, the hint and the guard follow
  function refresh() {
    const d = unsavedEdits();
    setDisabled(h.save, !d || S.busy);
    setDisabled(h.approve, d);
    if (h.dirtyHint) { if (d) h.dirtyHint.removeAttribute('hidden'); else h.dirtyHint.setAttribute('hidden', ''); }
    syncGuard();
  }

  function itemsBlock() {
    const out = [];
    for (const x of items()) {
      const a = S.loc.items[x.id];
      const cb = el('input', { type: 'checkbox', id: 'pv-item-' + x.id + '-checked', 'data-focus-key': 'pv-item-' + x.id + '-checked', on: { change: () => { a.checked = cb.checked; refresh(); } } });
      cb.checked = a.checked;
      out.push(el('div', { class: 'plan-item' }, [
        el('div', { class: 'plan-check' }, [cb, el('label', { for: 'pv-item-' + x.id + '-checked' }, '포함')]),
        field('pv-item-' + x.id + '-title', '제목', textInput('pv-item-' + x.id + '-title', a.title, L.title, (v) => { a.title = v; })),
        field('pv-item-' + x.id + '-description', '설명', area('pv-item-' + x.id + '-description', a.description, L.description, (v) => { a.description = v; })),
        field('pv-item-' + x.id + '-comment', '내 의견', area('pv-item-' + x.id + '-comment', a.comment, L.comment, (v) => { a.comment = v; })),
        arr(x.files).length ? el('div', { class: 'plan-files' }, [el('span', { class: 'hint' }, '관련 파일'), el('div', { class: 'files-list' }, arr(x.files).slice(0, 10).map((f) => el('code', {}, show(f, L.file))))]) : null,
      ]));
    }
    return [section('요구사항 항목', out)];
  }
  function questionsBlock() {
    const qs = questions();
    if (!qs.length) return [];
    const out = [];
    for (const x of qs) {
      const a = S.loc.questions[x.id];
      out.push(field('pv-q-' + x.id, show(x.text, L.text), area('pv-q-' + x.id, a.answer, L.answer, (v) => { a.answer = v; })));
    }
    return [section('AI의 질문', out)];
  }
  function slicesBlock() {
    const out = [];
    for (const x of slices()) {
      const a = S.loc.slices[x.id];
      const z = sizeOf(x);
      const box = el('div', {});
      const btn = el('button', { type: 'button', class: 'btn', 'data-focus-key': 'pv-show-' + x.id }, '최종 문장 보기');
      btn.addEventListener('click', () => toggleSentence(x.id, box, btn));
      const deps = arr(x.depends_on).filter((d) => ITEM_ID.test(str(d)));
      out.push(el('div', { class: 'plan-item' }, [
        field('pv-slice-' + x.id + '-title', '조각 ' + x.id + ' 제목', textInput('pv-slice-' + x.id + '-title', a.title, L.sliceTitle, (v) => { a.title = v; })),
        field('pv-slice-' + x.id + '-instruction', '에이전트에게 줄 지시', area('pv-slice-' + x.id + '-instruction', a.instruction, L.instruction, (v) => { a.instruction = v; })),
        hint(sizeText(z) + (deps.length ? ' · 먼저 끝나야 할 조각: ' + deps.join(', ') : '')),
        z.large ? el('p', { class: 'lead', role: 'status' }, '큰 조각입니다(파일 ' + LARGE_FILES + '개 또는 ' + LARGE_LINES + '줄 초과). 막지는 않지만 더 잘게 나누면 안전합니다.') : null,
        btn, box,
      ]));
    }
    return [section('조각 (작업 단위)', out)];
  }
  function readOnlyBlocks(v) {
    const d = docOf();
    const out = [];
    if (d) {
      out.push(section('요구사항 항목', [el('ul', { class: 'plan-oos' }, items().map((x) => el('li', {}, (x.checked === true ? '포함 · ' : '제외 · ') + show(x.title, L.title) + (str(x.description) ? ' — ' + show(x.description, L.description) : ''))))]));
    }
    const sv = arr(v.slices).filter((s) => s && ITEM_ID.test(str(s.id)));
    const docSl = slices();
    const rows = sv.length ? sv : docSl;
    if (rows.length) {
      const cards = [];
      for (const x of rows) {
        const z = sizeOf(x);
        const box = el('div', {});
        const btn = el('button', { type: 'button', class: 'btn', 'data-focus-key': 'pv-show-' + x.id }, '최종 문장 보기');
        btn.addEventListener('click', () => toggleSentence(x.id, box, btn));
        cards.push(el('div', { class: 'plan-item' }, [
          el('p', {}, [el('strong', {}, show(x.id, 8) + ' · ' + show(x.title, L.sliceTitle))]),
          hint(sizeText(z) + (has(x, 'state') && has(SLICE_STATE_TEXT, x.state) ? ' · ' + SLICE_STATE_TEXT[x.state] : '')),
          z.large ? el('p', { class: 'lead', role: 'status' }, '큰 조각입니다.') : null,
          btn, box,
        ]));
      }
      out.push(section('조각 (작업 단위)', cards));
    }
    return out;
  }

  // ---- sharing (docs/77, owner only) -----------------------------------------------------------------------------
  const ROLE_TEXT = { viewer: '조회만', editor: '수정 가능', approver: '승인 가능' };
  const sharesOf = () => arr(S.view && S.view.shares).filter((x) => x && typeof x === 'object' && typeof x.principal === 'string' && has(ROLE_TEXT, x.role));
  const shareCall = (label, fn) => run(label, async () => {
    const v = await fn();
    if (alive()) adopt(v);
  });
  const onShare = (principal, role) => shareCall('공유하는 중…', () => ctx.put(base + '/shares', { principal, role }));
  const onUnshare = (principal) => shareCall('공유를 해제하는 중…', () => ctx.post(base + '/shares/remove', { principal }));
  async function loadCandidates() {
    if (S.cands) return;
    try {
      const r = await ctx.get(base + '/shares');
      if (!alive()) return;
      S.cands = arr(obj(r).candidates).filter((c) => c && typeof c.principal === 'string').map((c) => ({ principal: c.principal, label: str(c.label) }));
      paint();
    } catch (err) {
      if (alive()) say(msgOf(err), 'error');
    }
  }
  function sharePanel(v) {
    const rows = sharesOf();
    const taken = new Set(rows.map((x) => x.principal));
    const free = (S.cands || []).filter((c) => !taken.has(c.principal));
    const list = rows.map((x, i) => {
      const sel = el('select', { id: 'pv-share-role-' + i, 'data-focus-key': 'pv-share-role-' + i, 'aria-label': whoText(x.principal) + '의 권한', on: { change: () => { if (sel.value !== x.role) onShare(x.principal, sel.value); } } },
        Object.keys(ROLE_TEXT).map((r) => el('option', { value: r }, ROLE_TEXT[r])));
      sel.value = x.role;
      return el('li', { class: 'plan-share-row' }, [el('span', {}, whoText(x.principal)), sel,
        el('button', { type: 'button', class: 'btn', 'data-focus-key': 'pv-unshare-' + i, 'aria-label': whoText(x.principal) + ' 공유 해제', on: { click: () => onUnshare(x.principal) } }, '해제')]);
    });
    const who = el('select', { id: 'pv-share-who', 'data-focus-key': 'pv-share-who', 'aria-label': '공유할 계정' },
      free.map((c) => el('option', { value: c.principal }, (c.label ? show(c.label, 40) + ' · ' : '') + whoText(c.principal))));
    if (free.length) who.value = free[0].principal;
    const role = el('select', { id: 'pv-share-role', 'data-focus-key': 'pv-share-role', 'aria-label': '권한' },
      Object.keys(ROLE_TEXT).map((r) => el('option', { value: r }, ROLE_TEXT[r])));
    role.value = 'viewer';
    const add = el('button', { type: 'button', class: 'btn', 'data-focus-key': 'pv-share-add', on: { click: () => { if (who.value) onShare(who.value, role.value); } } }, '공유');
    if (!free.length) add.setAttribute('disabled', '');
    const det = el('details', { id: 'pv-share', class: 'plan-share', on: { toggle: () => { S.shareOpen = det.open === true || det.hasAttribute('open'); loadCandidates(); } } }, [
      el('summary', {}, '공유 설정 · ' + rows.length + '명'),
      list.length ? el('ul', { class: 'plan-share-list' }, list) : el('p', { class: 'ui-sub' }, '아직 아무와도 공유하지 않았습니다. 공유하지 않으면 만든 사람만 볼 수 있습니다.'),
      el('div', { class: 'ui-actions' }, [who, role, add]),
      el('p', { class: 'ui-sub' }, '조회만: 보기만 · 수정 가능: 내용 고치기와 다시 다듬기까지 · 승인 가능: 승인·시작·일시정지·재시도·건너뛰기까지. 취소와 공유 설정은 만든 사람만 할 수 있습니다.'),
    ]);
    if (S.shareOpen) det.setAttribute('open', '');
    return det;
  }

  function buildContent() {
    const v = S.view;
    const d = docOf();
    const state = str(v.state);
    const round = Number.isSafeInteger(v.round) ? v.round : 0;
    const max = Number.isSafeInteger(v.max_rounds) && v.max_rounds > 0 ? v.max_rounds : PLAN_MAX_ROUNDS;
    const body = [];
    const roleText = { owner: '내 계획서', approver: '공유받음 (승인 가능)', editor: '공유받음 (수정 가능)', viewer: '공유받음 (조회만)' }[roleOf()];
    body.push(el('div', { class: 'ui-page-head' }, [el('div', {}, [
      el('h1', { id: 'h-plan-doc' }, inline(v.requirement, 100) || '계획서'),
      el('p', { class: 'ui-sub', role: 'status' }, planStateText(state) + ' · 다듬기 ' + round + '/' + max + ' · ' + inline(v.project, 120) + ' (' + inline(v.branch, 60) + ')'),
      el('p', { class: 'ui-sub' }, '만든 사람 ' + whoText(v.owner) + ' · ' + roleText),
    ]), el('div', { class: 'ui-actions' }, [el('a', { class: 'btn', href: '#/plans' }, '← 계획서 목록')])]));
    h.msg = el('p', { class: 'lead', role: 'status', hidden: true });
    body.push(h.msg);

    if (state === 'drafting') {
      body.push(el('p', { class: 'lead', role: 'status' }, 'AI가 초안을 만드는 중입니다. 끝나면 화면이 저절로 바뀝니다.'));
    } else if (state === 'draft_failed') {
      body.push(el('p', { class: 'lead', role: 'alert' }, '초안 만들기에 실패했습니다. 목록으로 돌아가 새 계획서를 만드세요.'));
    } else if (state === 'cancelled') {
      body.push(el('p', { class: 'lead', role: 'status' }, '취소된 계획서입니다.'));
    }
    if (d) {
      if (str(d.summary)) body.push(el('p', { class: 'plan-summary' }, show(d.summary, L.summary, true)));
      const oos = arr(d.out_of_scope).slice(0, 15);
      if (state === 'reviewing' && canEdit()) {
        body.push(...itemsBlock(), ...questionsBlock());
        if (oos.length) body.push(oosBlock(oos));
        body.push(...slicesBlock());
        h.noteArea = area('pv-note', S.note, L.note, (x) => { S.note = x; });
        body.push(section('다음 다듬기에 전하는 말', [field('pv-note', '선택 사항', h.noteArea)]));
      } else {
        if (state === 'reviewing') body.push(el('p', { class: 'lead', role: 'status' }, '조회 권한으로 보고 있습니다. 고치려면 만든 사람에게 수정 권한을 요청하세요.'));
        if (['approved', 'running', 'paused', 'done', 'cancelled'].includes(state)) body.push(...chainBlock(v));
        if (oos.length) body.push(oosBlock(oos));
        body.push(...readOnlyBlocks(v));
      }
    }

    // buttons: the main action first, the rest after it, the destructive one alone at the far end
    const bar = [];
    const owner = isOwner();
    const decide = canDecide();
    if (state === 'reviewing' && d && canEdit()) {
      h.save = el('button', { type: 'button', class: 'btn', id: 'pv-save', 'data-focus-key': 'pv-save', on: { click: onSave } }, '저장');
      const atLimit = round >= max;
      h.round = el('button', { type: 'button', class: 'btn', id: 'pv-round', 'data-focus-key': 'pv-round', on: { click: onRound } }, '다시 다듬기');
      if (atLimit) h.round.setAttribute('disabled', '');
      if (decide) {
        h.approve = el('button', { type: 'button', class: ['btn', 'primary'], id: 'pv-approve', 'data-focus-key': 'pv-approve', on: { click: onApprove } }, '승인');
        bar.push(h.approve);
      }
      bar.push(h.save, h.round);
      h.dirtyHint = el('p', { class: 'ui-sub', role: 'status', hidden: true }, decide ? '고친 내용이 있습니다. 먼저 저장해야 승인할 수 있습니다.' : '고친 내용이 있습니다. 저장해야 만든 사람이 볼 수 있습니다.');
      body.push(h.dirtyHint);
      if (atLimit) body.push(el('p', { class: 'lead', role: 'status' }, '다듬기를 ' + max + '번 모두 썼습니다. 더 다듬을 수 없습니다. 직접 고쳐서 승인하세요.'));
    }
    if (state === 'approved') {
      body.push(el('p', { class: 'lead', role: 'status' }, '승인됨 · 지문 ' + inline(str(v.approved_hash).slice(0, 12), 12) + ' — 이 문서는 고정되었습니다. ' + (decide ? '「시작」을 눌러야 조각이 한 번에 하나씩 제출됩니다. 고치려면 승인을 해제하세요.' : '승인 권한이 있는 사람이 시작하면 조각이 한 번에 하나씩 제출됩니다.')));
      if (decide) {
        bar.push(el('button', { type: 'button', class: ['btn', 'primary'], id: 'pv-start', 'data-focus-key': 'pv-start', on: { click: onStart } }, '시작'));
        bar.push(el('button', { type: 'button', class: 'btn', id: 'pv-unapprove', 'data-focus-key': 'pv-unapprove', on: { click: onUnapprove } }, '승인 해제'));
      }
    }
    if (state === 'running' || state === 'paused') {
      const note = mergeWaitNote(arr(v.slices));
      if (note) body.push(el('p', { class: 'ui-sub', role: 'status' }, note));
    }
    if (state === 'running' && decide) {
      bar.push(el('button', { type: 'button', class: 'btn', id: 'pv-pause', 'data-focus-key': 'pv-pause', on: { click: onPause } }, '계획서 일시정지'));
    }
    if (state === 'paused' && decide) {
      const failed = arr(v.slices).some((x) => x && x.state === 'failed');
      const resume = el('button', { type: 'button', class: ['btn', 'primary'], id: 'pv-resume', 'data-focus-key': 'pv-resume', on: { click: onResume } }, '재개');
      if (failed) resume.setAttribute('disabled', '');
      bar.push(resume);
      bar.push(el('button', { type: 'button', class: 'btn', id: 'pv-edit', 'data-focus-key': 'pv-edit', on: { click: onUnapprove } }, '수정'));
    }
    if (owner && ['reviewing', 'approved', 'drafting', 'running', 'paused'].includes(state)) {
      h.cancel = el('button', { type: 'button', class: ['btn', 'ui-danger'], id: 'pv-cancel', 'data-focus-key': 'pv-cancel', on: { click: onCancel } }, '계획서 취소');
      bar.push(h.cancel);
    }
    if (bar.length) body.push(el('div', { class: 'ui-actions' }, bar));
    if (owner) body.push(sharePanel(v));

    const ev = arr(v.events).filter((e) => e && typeof e === 'object').slice(-L.events);
    if (ev.length) body.push(el('details', {}, [el('summary', {}, '기록'), el('ul', {}, ev.map((e) => el('li', {}, when(e.at) + ' · ' + inline(e.kind, 30))))]));
    return el('div', { class: ['panel', 'canvas', 'form'] }, body);
  }

  function paint() {
    h = {};
    // a poller belongs to one state; once the state moved on (the pause button, a resume) it stops
    if (poller && S.view.state !== pollerFor) { poller.stop(); poller = null; }
    replaceContent(ctx.root, buildContent());
    if (S.message) say(S.message.text, S.message.kind);
    refresh();
    // a running chain refreshes itself; the screen is redrawn only when something changed
    if (S.view.state === 'running' && !poller) {
      pollerFor = 'running';
      poller = ctx.poll(async () => {
        const v = await ctx.get(base);
        if (!alive() || S.busy) return;
        const same = JSON.stringify([obj(v).state, obj(v).slices, obj(v).paused_reason]) === JSON.stringify([S.view.state, S.view.slices, S.view.paused_reason]);
        if (same) return;
        if (obj(v).state !== 'running') { if (poller) { poller.stop(); poller = null; } adopt(v); } else { adopt(v); }
      }, CHAIN_POLL_MS);
    }
    // a plan being drafted refreshes itself until the AI is done
    if (S.view.state === 'drafting' && !poller) {
      pollerFor = 'drafting';
      poller = ctx.poll(async () => {
        const v = await ctx.get(base);
        if (!alive()) return;
        if (obj(v).state !== 'drafting') { if (poller) { poller.stop(); poller = null; } adopt(v); } else { S.view = v; }
      }, DRAFT_POLL_MS);
    }
  }

  try {
    const v = await ctx.get(base);
    if (!alive()) return;
    S.view = v;
    resetLocal();
    paint();
  } catch (err) {
    if (!alive()) return;
    const pane = errorPane(err, '#/plans', '← 계획서');
    replaceContent(ctx.root, pane);
  }
}

registerView('plan-doc', planDocView);
