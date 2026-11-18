// repair.js: the signed repair task of a failed task (docs/47 R-D9). Shown on
// the task detail, under the base failure diagnosis, only when the server
// says the task can be repaired (GET /api/v1/tasks/{id}/repair):
//
//   button -> instruction form (the diagnosis' proposal, editable) ->
//   POST .../repair/propose -> confirmation (passkey) -> POST .../repair/apply
//
// The confirmation offers the signature only when the server's proposal says
// what the screen says: the task number and the red base are the task's, the
// signed prompt hash is the SHA-256 the browser computes itself over the
// instruction on screen, the change is the browser's own hash of the
// canonical repair_task change (the same bytes as Go's registrymsg), and the
// message to sign carries that change. The instruction is shown only as text
// nodes, never as markup, and is never stored in the browser.

import { el, inline, clear, findHostile } from '../render.js';
import { checkRepairMessage, signRepairChange, sha256Hex, supported, waText } from '../webauthn.js';
import { confirmPanel, li as factItem } from './providers.js';
import { resolveSigner } from './projects.js';

// --- constants shared with the server (TestConstantsAgreeWithWeb compares them) ---

export const ACTION_REPAIR_TASK = 'repair_task';
export const REPAIR_SUBJECT_RE = /^[a-z][a-z0-9-]{0,39}$/;
export const REPAIR_TASK_RE = /^[1-9][0-9]{0,8}$/;
export const REPAIR_BASE_RE = /^[0-9a-f]{40}$/;
export const REPAIR_HASH_RE = /^[0-9a-f]{64}$/;
export const PROMPT_MAX_RUNES = 800;
export const REPAIR_MAX_FILES = 5;
export const REPAIR_MAX_LINES = 150;

const SCHEMA = {
  [ACTION_REPAIR_TASK]: { task: 's', base: 's', prompt_sha256: 's' },
};

const has = (o, k) => Object.prototype.hasOwnProperty.call(o, k);
const isObj = (x) => x !== null && typeof x === 'object' && !Array.isArray(x);

export class RepairChangeError extends Error {
  constructor(why) {
    super(why);
    this.name = 'RepairChangeError';
  }
}

// canonicalRepair returns {"action":"repair_task","fields":{..sorted..},"subject":..}
// with no whitespace and no HTML escaping. It refuses what registrymsg refuses.
export function canonicalRepair(subject, fields) {
  const spec = SCHEMA[ACTION_REPAIR_TASK];
  if (typeof subject !== 'string' || !REPAIR_SUBJECT_RE.test(subject)) throw new RepairChangeError('bad subject');
  if (!isObj(fields)) throw new RepairChangeError('bad fields');
  const proto = Object.getPrototypeOf(fields);
  if (proto !== Object.prototype && proto !== null) throw new RepairChangeError('bad fields');
  const names = Object.keys(fields);
  if (names.length !== Object.keys(spec).length) throw new RepairChangeError('fields do not match the action');
  for (const name of names) {
    if (!has(spec, name)) throw new RepairChangeError('unknown field');
    const v = fields[name];
    if (typeof v !== 'string') throw new RepairChangeError('wrong type');
    const re = name === 'task' ? REPAIR_TASK_RE : name === 'base' ? REPAIR_BASE_RE : REPAIR_HASH_RE;
    if (!re.test(v)) throw new RepairChangeError('bad ' + name);
  }
  names.sort();
  const body = names.map((n) => JSON.stringify(n) + ':' + JSON.stringify(fields[n])).join(',');
  return '{"action":' + JSON.stringify(ACTION_REPAIR_TASK) + ',"fields":{' + body + '},"subject":' + JSON.stringify(subject) + '}';
}

export async function computeRepairChange(subject, fields) {
  return sha256Hex(canonicalRepair(subject, fields));
}

// --- the instruction -----------------------------------------------------------

const runes = (s) => Array.from(s).length;

// oneLine: the textarea's text as the server takes it: line breaks and tabs
// become spaces (a signed instruction is one line), nothing else changes.
export const oneLine = (s) => String(s).replace(/\r\n|[\r\n\t]/g, ' ');

// promptProblem: null when the trimmed instruction can be proposed, else a
// fixed sentence. The server checks again (and also scans for secrets).
export function promptProblem(s) {
  const t = typeof s === 'string' ? s.trim() : '';
  if (t === '') return REPAIR_TEXT.empty;
  if (runes(t) > PROMPT_MAX_RUNES) return REPAIR_TEXT.tooLong;
  if (findHostile(t) !== null) return REPAIR_TEXT.hostile;
  return null;
}

// --- fixed texts -----------------------------------------------------------------

export const REPAIR_TEXT = {
  button: '복구 작업 만들기',
  title: '복구 작업 만들기',
  confirmTitle: '복구 작업 승인',
  label: '지시문 (AI 제안, 고칠 수 있음)',
  hint: '한 줄로 씁니다. 에이전트는 서명한 이 글만 받습니다',
  rule: '서명하면 이 base의 빨간 상태를 허용하고 결과가 초록일 때만 통과합니다(변경 5개 파일·150줄 이내)',
  next: '확인',
  cancel: '취소',
  close: '작업으로 돌아가기',
  empty: '지시문을 적어 주세요',
  tooLong: '지시문은 800자까지 쓸 수 있습니다',
  hostile: '지시문에 보이지 않는 문자나 제어 문자가 있어 쓸 수 없습니다',
  proposing: '서명할 내용을 만드는 중…',
  waiting: '패스키 확인을 기다리는 중…',
  sending: '복구 작업을 만드는 중…',
  mismatch: '서버가 보낸 내용이 화면의 내용과 맞지 않아 서명할 수 없습니다. 아무것도 서명하거나 보내지 않았습니다\n처음부터 다시 하세요. 계속되면 관리자에게 알려 주세요',
  connect: '서버에 연결하지 못했습니다. 아무것도 서명하거나 보내지 않았습니다.',
  proposeFailed: '서명할 내용을 만들지 못했습니다. 아무것도 서명하거나 보내지 않았습니다\n잠시 후 다시 시도하세요',
  already: '이 base에는 이미 복구 작업이 있습니다',
  done: '복구 작업을 만들었습니다',
};

// Refusals by code: one fixed sentence each (the server's words are never shown).
export const REPAIR_ERROR_TEXT = {
  policy_off: '정책에서 복구 작업을 허용하지 않습니다. 아무것도 만들지 않았습니다',
  not_repairable: '이 작업은 복구 작업 대상이 아닙니다. 아무것도 만들지 않았습니다',
  diagnosis_missing: '실패 원인 진단이 없어 복구 작업을 만들 수 없습니다',
  already_repaired: '이 base에는 이미 복구 작업이 있습니다. 아무것도 만들지 않았습니다',
  rate_limited: '복구 작업은 한 시간에 3번까지 시작할 수 있습니다\n잠시 후 다시 시도하세요',
  bad_prompt: '지시문은 한 줄, 800자 이내여야 하고 앞뒤 공백이나 제어 문자가 없어야 합니다',
  looks_like_secret: '지시문에 비밀 값처럼 보이는 내용이 있어 쓸 수 없습니다\n그 부분을 지우고 다시 하세요',
  submit_refused: '작업 제출 검사에서 거부되어 복구 작업을 만들지 않았습니다\n정책의 작업 종류와 저장소를 확인하세요',
  repair_failed: '복구 작업을 만들지 못했습니다. 서명은 사용되었습니다\n작업 목록을 확인한 뒤 필요하면 처음부터 다시 하세요',
  queue_full: '대기 중인 복구 작업이 가득 찼습니다. 아무것도 만들지 않았습니다\n앞의 작업이 끝난 뒤 다시 하세요',
  change_mismatch: '서명한 내용과 서버가 받은 내용이 달라 거부되었습니다. 아무것도 만들지 않았습니다',
  not_signed: '서명이 없는 요청이라 거부되었습니다. 아무것도 만들지 않았습니다',
  bad_signature: '서명이 올바르지 않아 거부되었습니다. 아무것도 만들지 않았습니다',
  unknown_signer: '등록되지 않은 서명자의 서명이라 거부되었습니다. 아무것도 만들지 않았습니다',
  stale_signature: '서명이 만료되었습니다(5분). 아무것도 만들지 않았습니다\n처음부터 다시 하세요',
  request_reused: '이미 사용된 서명이라 거부되었습니다. 아무것도 만들지 않았습니다\n처음부터 다시 하세요',
  signers_unavailable: '서버의 서명자 목록을 쓸 수 없습니다. 아무것도 만들지 않았습니다\n관리자에게 알려 주세요',
  project_unknown: '이 저장소가 프로젝트로 등록되어 있지 않아 서명할 수 없습니다',
  registry_unavailable: '프로젝트 등록부를 쓸 수 없어 처리하지 못했습니다. 관리자에게 알려 주세요',
  broker_unavailable: '서명 확인 서비스에 연결하지 못했습니다. 아무것도 만들지 않았습니다',
  broker_error: '서명 확인 서비스가 예상하지 못한 응답을 했습니다. 아무것도 만들지 않았습니다',
  project_rate_limited: '요청이 너무 잦습니다. 잠시 후 다시 시도하세요',
  bad_request: '요청 형식이 올바르지 않아 거부되었습니다. 아무것도 만들지 않았습니다',
};

export function repairErrorText(err) {
  const code = err && typeof err.code === 'string' ? err.code : '';
  if (err && err.status === 0) return REPAIR_TEXT.connect;
  if (has(REPAIR_ERROR_TEXT, code)) return REPAIR_ERROR_TEXT[code];
  return '요청을 처리하지 못했습니다. 작업 목록에서 복구 작업이 만들어졌는지 확인하세요';
}

// --- when the button shows -------------------------------------------------------

// repairShown: the task is failed with verification_incomplete, the diagnosis
// box shows (cause and proposal), and the server said available === true.
export function repairShown(t, dg, status) {
  return !!t && t.state === 'failed' && t.verdict === 'verification_incomplete' &&
    isObj(dg) && typeof dg.cause === 'string' && typeof dg.proposal === 'string' && dg.cause.trim() !== '' && dg.proposal.trim() !== '' &&
    isObj(status) && status.available === true;
}

// --- the proposal check ----------------------------------------------------------

// analyzeRepair returns the problems of a proposal (empty: it says what the
// screen says). own = {task: number, base: sha, prompt: the trimmed text}.
export async function analyzeRepair(own, resp) {
  if (!isObj(resp)) return ['shape'];
  const problems = [];
  let fields;
  let change;
  try {
    fields = { task: String(own.task), base: own.base, prompt_sha256: await sha256Hex(own.prompt) };
    change = await computeRepairChange(resp.subject, fields);
  } catch {
    return ['own_fields'];
  }
  if (resp.action !== ACTION_REPAIR_TASK) problems.push('action');
  // the server's fields are exactly the browser's
  let echoed = '';
  try {
    echoed = canonicalRepair(resp.subject, resp.fields);
  } catch {
    problems.push('echo');
  }
  if (echoed !== canonicalRepair(resp.subject, fields)) problems.push('echo');
  if (resp.change !== change) problems.push('change');
  let msg = null;
  try {
    msg = checkRepairMessage(resp.message);
  } catch {
    problems.push('message');
  }
  if (msg && (msg.action !== ACTION_REPAIR_TASK || msg.subject !== resp.subject || msg.change !== change ||
      resp.request !== msg.request || resp.issued !== msg.issued)) problems.push('message');
  const pv = resp.preview;
  if (!Array.isArray(pv) || pv.length === 0 || pv.length > 8 ||
      pv.some((x) => typeof x !== 'string' || x === '' || x.length > 400 || findHostile(x) !== null)) problems.push('preview');
  return problems;
}

// --- the flow --------------------------------------------------------------------

// makeRepair runs ONE repair of task id at a time:
//   phase: closed | edit | proposing | confirm | sending | done
// The view paints from it after cfg.onChange(); cfg.onDone() runs once the
// apply has ended (the view re-reads the task). The textarea is one node kept
// across paints, so typing never loses the caret.
export function makeRepair(ctx, id, cfg) {
  const f = {
    phase: 'closed', task: null, diag: null, prompt: '', resp: null, problems: [], signer: null, signerNote: null,
    note: null, result: null, busy: false, signing: false, input: null, count: null,
  };
  let seq = 0;
  const gone = () => !!(ctx.signal && ctx.signal.aborted);
  const changed = () => { if (!gone()) cfg.onChange(); };

  f.isOpen = () => f.phase !== 'closed';
  f.problem = () => promptProblem(f.prompt);

  function counterText() {
    const n = runes(f.prompt.trim());
    return n + ' / ' + PROMPT_MAX_RUNES + '자';
  }
  function syncCount() {
    if (!f.count) return;
    clear(f.count);
    f.count.appendChild(globalThis.document.createTextNode(counterText()));
    if (runes(f.prompt.trim()) > PROMPT_MAX_RUNES) f.count.setAttribute('data-over', 'true');
    else f.count.removeAttribute('data-over');
  }

  f.open = (t, dg) => {
    if (locked()) return;
    seq++;
    f.task = t;
    f.diag = dg;
    f.prompt = oneLine(typeof dg.proposal === 'string' ? dg.proposal : '').trim();
    f.input = el('textarea', {
      id: 'repair-prompt', 'data-focus-key': 'repair-prompt', autocomplete: 'off', spellcheck: 'false',
      'aria-describedby': 'repair-prompt-hint repair-prompt-count',
      on: {
        input: () => {
          const v = oneLine(f.input.value);
          if (v !== f.input.value) f.input.value = v;
          f.prompt = v;
          syncCount();
        },
      },
    });
    f.input.value = f.prompt;
    f.count = el('span', { id: 'repair-prompt-count', 'aria-live': 'polite' }, counterText());
    Object.assign(f, { phase: 'edit', resp: null, problems: [], signer: null, signerNote: null, note: null, result: null });
    changed();
  };

  // Leaving is refused only while a signature or the apply is under way; a
  // proposal or signer lookup in flight is abandoned (seq).
  const locked = () => f.phase === 'sending' || (f.phase === 'confirm' && f.busy && f.signing);

  f.close = () => {
    if (locked()) return;
    seq++;
    Object.assign(f, { phase: 'closed', resp: null, problems: [], note: null, result: null, input: null, count: null, busy: false });
    changed();
  };

  // back: from the confirmation to the form (the proposal is dropped).
  f.back = () => {
    if (locked()) return;
    seq++;
    Object.assign(f, { phase: 'edit', resp: null, problems: [], signer: null, signerNote: null, note: null, busy: false });
    changed();
  };

  f.propose = async () => {
    if (f.busy || f.phase !== 'edit') return;
    const prompt = f.prompt.trim();
    const bad = promptProblem(prompt);
    if (bad) {
      f.note = { error: true, text: bad };
      changed();
      return;
    }
    f.busy = true;
    f.note = { error: false, text: REPAIR_TEXT.proposing };
    const my = ++seq;
    f.phase = 'proposing';
    changed();
    let resp;
    try {
      resp = await ctx.post('/api/v1/tasks/' + id + '/repair/propose', { prompt }, { noRetry429: true, timeoutMs: 25000 });
    } catch (err) {
      if (gone() || my !== seq) return;
      f.busy = false;
      f.phase = 'edit';
      f.note = { error: true, text: err && err.status === 0 ? REPAIR_TEXT.connect : has(REPAIR_ERROR_TEXT, err && err.code) ? repairErrorText(err) : REPAIR_TEXT.proposeFailed };
      changed();
      return;
    }
    if (gone() || my !== seq) return;
    const problems = await analyzeRepair({ task: id, base: f.task && f.task.base, prompt }, resp);
    if (gone() || my !== seq) return;
    Object.assign(f, { phase: 'confirm', resp, problems, signer: null, signerNote: null, note: null, sent: prompt });
    if (problems.length > 0) {
      f.busy = false;
      changed();
      return;
    }
    changed();
    if (!supported()) {
      f.signerNote = waText('unsupported');
    } else {
      try {
        const s = await resolveSigner(ctx);
        if (s.error) f.signerNote = s.error;
        else {
          f.signer = s;
          f.signerNote = '승인에 쓸 패스키: ' + inline(s.id, 64);
        }
      } catch {
        f.signerNote = '패스키 목록을 불러오지 못했습니다. 잠시 후 다시 시도하세요.';
      }
    }
    if (gone() || my !== seq) return;
    f.busy = false;
    changed();
  };

  f.canSign = () => f.phase === 'confirm' && !f.busy && f.problems.length === 0 && !!f.signer && !!f.resp && supported();

  f.sign = async () => {
    if (!f.canSign()) return; // also a double click: busy is set before any await
    const cur = { resp: f.resp, prompt: f.sent };
    f.busy = true;
    f.signing = true;
    f.note = { error: false, text: REPAIR_TEXT.waiting };
    changed();
    let signature;
    try {
      signature = await signRepairChange(cur.resp.message, f.signer);
    } catch (err) {
      if (gone() || f.resp !== cur.resp) return;
      f.busy = false;
      f.signing = false;
      f.note = { error: true, text: err && err.name === 'WebAuthnError' ? waText(err.code) : waText('authenticator_failed') };
      changed();
      return;
    }
    if (gone() || f.resp !== cur.resp) return;
    // From here the proposal is spent: whatever the answer, it is never sent again.
    f.phase = 'sending';
    f.note = { error: false, text: REPAIR_TEXT.sending };
    changed();
    let data;
    try {
      data = await ctx.post('/api/v1/tasks/' + id + '/repair/apply', {
        prompt: cur.prompt, change: cur.resp.change, request: cur.resp.request, issued: cur.resp.issued, signature,
      }, { noRetry429: true, timeoutMs: 40000 });
    } catch (err) {
      if (gone()) return;
      Object.assign(f, { busy: false, signing: false, phase: 'done', note: null, result: { ok: false, text: repairErrorText(err) } });
      changed();
      if (cfg.onDone) await cfg.onDone();
      return;
    }
    if (gone()) return;
    const newId = isObj(data) && Number.isSafeInteger(data.task) && data.task > 0 ? data.task : 0;
    Object.assign(f, { busy: false, signing: false, phase: 'done', note: null, result: { ok: true, task: newId } });
    changed();
    if (cfg.onDone) await cfg.onDone();
  };
  return f;
}

// --- rendering -----------------------------------------------------------------

const noteNode = (note) => (note ? el('p', { class: note.error ? ['note', 'err'] : ['note', 'ok'], role: note.error ? 'alert' : 'status' }, note.text) : null);

// repairBlock: the button under the diagnosis (or a short note when the base
// already has a repair task). Nothing else, and nothing at all otherwise.
export function repairBlock(t, dg, status, onOpen) {
  if (repairShown(t, dg, status)) {
    return el('div', { class: ['sec', 'ui-repair-open'], 'data-section': 'repair' }, [
      el('button', { type: 'button', class: ['btn', 'primary'], 'data-focus-key': 'repair-open', on: { click: () => onOpen && onOpen() } }, REPAIR_TEXT.button),
      el('p', { class: 'note' }, '서명한 지시문으로 이 base를 고치는 작업을 하나 만듭니다'),
    ]);
  }
  if (t && t.state === 'failed' && isObj(status) && status.code === 'already_repaired') {
    const n = Number.isSafeInteger(status.repair_task) && status.repair_task > 0 ? status.repair_task : 0;
    return el('div', { class: ['sec', 'ui-repair-open'], 'data-section': 'repair' }, [
      el('p', { class: 'note' }, REPAIR_TEXT.already),
      n ? el('a', { class: 'btn', href: '#/tasks/' + n, 'data-focus-key': 'repair-task' }, '복구 작업 #' + n + ' 보기') : null,
    ]);
  }
  return null;
}

function facts(f) {
  const t = f.task || {};
  const base = typeof t.base === 'string' && REPAIR_BASE_RE.test(t.base) ? t.base.slice(0, 8) : '-';
  const cause = f.diag && typeof f.diag.cause === 'string' ? inline(f.diag.cause, 200) : '-';
  const out = [
    factItem('대상 작업', '#' + String(t.id), { 'data-field': 'task' }),
    factItem('빨간 base', base, { 'data-field': 'base' }),
    factItem('원인', cause, { 'data-field': 'cause' }),
  ];
  if (f.resp && typeof f.resp.subject === 'string' && REPAIR_SUBJECT_RE.test(f.resp.subject)) {
    out.push(factItem('프로젝트', f.resp.subject, { 'data-field': 'project' }));
  }
  return out;
}

// repairPanel: the form, the confirmation or the result, in place of the task.
export function repairPanel(f) {
  if (f.phase === 'confirm') {
    return confirmPanel(f, {
      title: REPAIR_TEXT.confirmTitle,
      lead: REPAIR_TEXT.rule,
      facts: facts(f),
      extra: [
        el('section', { class: ['sec', 'ui-section'], 'aria-labelledby': 'h-repair-prompt' }, [
          el('h2', { id: 'h-repair-prompt' }, '서명할 지시문'),
          el('pre', { class: 'block-pre', 'data-field': 'prompt' }, f.sent),
        ]),
      ],
      onSign: () => f.sign(),
      onCancel: () => f.back(),
    });
  }
  if (f.phase === 'sending' || f.phase === 'done') {
    const r = f.result;
    return el('div', { class: ['panel', 'canvas', 'ui-repair'] }, [
      el('h1', { id: 'h-repair' }, REPAIR_TEXT.title),
      f.phase === 'sending' ? noteNode(f.note) : null,
      r && r.ok ? el('p', { class: ['note', 'ok'], role: 'status' }, REPAIR_TEXT.done + (r.task ? ' (작업 #' + r.task + ')' : '')) : null,
      r && !r.ok ? el('p', { class: ['note', 'err'], role: 'alert' }, r.text) : null,
      el('div', { class: ['row', 'ui-actions'] }, [
        r && r.ok && r.task ? el('a', { class: ['btn', 'primary'], href: '#/tasks/' + r.task, 'data-focus-key': 'repair-new' }, '복구 작업 #' + r.task + ' 보기') : null,
        f.phase === 'done' ? el('button', { type: 'button', class: 'btn', 'data-focus-key': 'repair-close', on: { click: () => f.close() } }, REPAIR_TEXT.close) : null,
      ]),
    ]);
  }
  // edit / proposing
  const busy = f.phase === 'proposing';
  return el('div', { class: ['panel', 'canvas', 'form', 'ui-repair'] }, [
    el('h1', { id: 'h-repair' }, REPAIR_TEXT.title),
    el('p', { class: 'lead' }, '작업 #' + String(f.task && f.task.id) + '의 빨간 base를 고치는 작업을 하나 만듭니다'),
    el('ul', { class: ['pfacts', 'cfacts'], 'aria-label': '복구 대상' }, facts(f)),
    el('div', { class: 'field' }, [
      el('label', { for: 'repair-prompt' }, REPAIR_TEXT.label),
      f.input,
      el('p', { class: 'hint' }, [el('span', { id: 'repair-prompt-hint' }, REPAIR_TEXT.hint), ' · ', f.count]),
    ]),
    noteNode(f.note),
    el('div', { class: 'confirm' }, [
      el('p', { class: 'hint' }, REPAIR_TEXT.rule),
      el('div', { class: ['row', 'ui-actions'] }, [
      el('button', {
        type: 'button', class: ['btn', 'primary'], 'data-focus-key': 'repair-next', 'aria-disabled': busy ? 'true' : 'false', 'aria-busy': busy ? 'true' : 'false',
        on: { click: () => f.propose() },
      }, busy ? '확인 중…' : REPAIR_TEXT.next),
        el('button', { type: 'button', class: 'btn', 'data-focus-key': 'repair-cancel', on: { click: () => f.close() } }, REPAIR_TEXT.cancel),
      ]),
    ]),
  ]);
}
