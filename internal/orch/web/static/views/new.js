// new.js: the submit screen (#/tasks/new). The four requirement fields are put into
// a FIXED English template by the browser (no AI), the final prompt is shown
// exactly as it will be sent, and the submit carries a random Idempotency-Key
// so a double click, Enter spam or a retry after a network error never makes
// two tasks. Repositories, their HEADs and the class list come from the
// server (GET /repos, GET /policy); nothing else can be submitted.

import {
  el, clear, inline, idOf, errorPane, findHostile, sanitize,
} from '../render.js';
import { registerView, PROJECT_ID_RE } from '../router.js';
import { replaceContent } from '../shell.js';
import { skeleton, routeQuery } from '../ui.js';
import { parseTaskFile, readTaskFile, ImportError, IMPORT_TEXT, IMPORT_ACCEPT, EXAMPLE_TEXT } from './taskimport.js';

// MaxPromptBytes of the server (api.MaxPromptBytes): UTF-8 bytes, headers included.
export const PROMPT_MAX_BYTES = 64 * 1024;

// A prompt this large tends to need longer than the agent run limit of the policy (limits.agent_timeout,
// 10 to 30 minutes), and a run that is cut off at the limit starts over from the beginning. This is only a
// hint (the submit button stays enabled); the text is fixed and carries no server data.
export const PROMPT_WARN_BYTES = 12 * 1024;
export function sizeWarning(bytes) {
  if (typeof bytes !== 'number' || !Number.isFinite(bytes) || bytes < PROMPT_WARN_BYTES) return '';
  return '요청문이 큽니다(' + Math.round(bytes / 1024) + ' KiB). 에이전트 실행 제한 시간 안에 끝나지 않으면 중간에 끊기고 처음부터 다시 시작합니다. 한 번에 한 가지씩 나눠 제출하는 것을 권합니다.';
}

// The template headers are fixed English text; the agent prompt format does
// not depend on the UI language.
const FIELDS = [
  { key: 'goal', header: 'Goal:', label: '목표', id: 'f-goal', hint: '무엇을 이루려는지 한두 문장으로 적습니다.' },
  { key: 'scope', header: 'Scope:', label: '수정 범위', id: 'f-scope', hint: '고치거나 추가할 파일·디렉터리.' },
  { key: 'done', header: 'Done when:', label: '완료 조건', id: 'f-done', hint: '끝났다고 볼 검증 기준(테스트 통과 등).' },
  { key: 'avoid', header: 'Do not:', label: '하지 말 것', id: 'f-avoid', hint: '건드리면 안 되는 것, 피할 방식.' },
];

const AGENTS = ['claude', 'codex'];
// The same shapes the server enforces (api.go classRe, baseRe); the server
// stays the authority, these only stop an obviously refused submit.
const CLASS_RE = /^[a-z0-9_가-힣-]{1,32}$/;
const BASE_RE = /^[A-Za-z0-9][A-Za-z0-9._/~^@{}+-]{0,199}$/;
const KEY_ALPHABET = 'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789';
const KEY_LEN = 32;

// The plan screen (plan.js) shares these validators.
// (Kept as plain `const` lines: api's constants_agree_test reads them by that spelling.)
export { AGENTS, CLASS_RE, BASE_RE };

export class PromptError extends Error {
  constructor(code, message, extra) {
    super(message);
    this.name = 'PromptError';
    this.code = code; // 'empty' | 'hostile' | 'too_long'
    Object.assign(this, extra || {});
  }
}

const utf8Bytes = (s) => new TextEncoder().encode(s).length;

// assemblePrompt builds the prompt from the four fields: each non-empty field
// (trimmed) becomes `<header> <text>` on its own line, in the order Goal,
// Scope, Done when, Do not; empty fields are omitted. Control, bidi and
// invisible characters (newline and tab excepted) are REJECTED, never
// stripped, so the text the user sees is the text that is sent. The result
// must be non-empty and at most PROMPT_MAX_BYTES UTF-8 bytes.
export function assemblePrompt(fields) {
  fields = fields && typeof fields === 'object' ? fields : {};
  const lines = [];
  for (const f of FIELDS) {
    const raw = typeof fields[f.key] === 'string' ? fields[f.key] : '';
    const bad = findHostile(raw, { allowNewline: true, allowTab: true });
    if (bad) {
      throw new PromptError('hostile', '「' + f.label + '」에 보이지 않는 문자나 제어 문자가 있습니다 (' + bad + '). 지우고 다시 입력하세요.', { field: f.key, char: bad });
    }
    const text = raw.trim();
    if (text !== '') lines.push(f.header + ' ' + text);
  }
  if (lines.length === 0) throw new PromptError('empty', '요구사항을 한 칸 이상 입력하세요.');
  const prompt = lines.join('\n');
  const bytes = utf8Bytes(prompt);
  if (bytes > PROMPT_MAX_BYTES) {
    throw new PromptError('too_long', '요구사항이 64 KiB(' + PROMPT_MAX_BYTES + '바이트)를 넘습니다 (현재 ' + bytes + '바이트). 줄여 주세요.', { bytes });
  }
  return prompt;
}

// newIdempotencyKey: 32 characters of [A-Za-z0-9] from the browser's CSPRNG.
// Bytes >= 248 are redrawn so every character is equally likely (no modulo bias).
export function newIdempotencyKey() {
  const c = globalThis.crypto;
  if (!c || typeof c.getRandomValues !== 'function') throw new Error('crypto.getRandomValues is not available');
  let out = '';
  while (out.length < KEY_LEN) {
    const buf = c.getRandomValues(new Uint8Array(KEY_LEN));
    for (let i = 0; i < buf.length && out.length < KEY_LEN; i++) {
      if (buf[i] < 248) out += KEY_ALPHABET[buf[i] % 62];
    }
  }
  return out;
}

// Fixed texts by error code: the server's message is never shown, with one
// exception: queue_full, whose two fixed sentences (my queue is full / the
// server queue is full) the server owns; they are shown as sanitized text
// before the fixed advice, and the fixed text below is the fallback.
const QUEUE_FULL_ADVICE = '앞의 작업이 진행된 뒤 다시 제출하세요(같은 내용은 중복되지 않습니다)';
const SUBMIT_ERRORS = {
  unknown_class: '정책에 없는 작업 종류입니다. 종류를 다시 고르세요.',
  queue_full: '대기 중인 작업이 가득 찼습니다(queue full)\n앞의 작업이 진행된 뒤 다시 제출하세요(같은 내용은 중복되지 않습니다)',
  bad_request: '요청 형식이 올바르지 않습니다. 저장소, 기준 커밋, 종류, 요구사항을 확인하세요.',
  idempotency_conflict: '같은 제출 키로 다른 내용이 이미 처리되었습니다. 이 화면을 새로 열어 다시 제출하세요.',
  body_too_large: '요구사항이 너무 큽니다(64 KiB 초과). 줄여서 다시 제출하세요.',
  csrf_failed: '보안 확인에 실패했습니다. 다시 로그인한 뒤 제출하세요.',
  unauthenticated: '로그인이 필요합니다.',
};

const QUEUE_FULL_MESSAGE_MAX = 80;

export function submitErrorText(err) {
  const st = err && typeof err.status === 'number' ? err.status : 0;
  const code = err && typeof err.code === 'string' ? err.code : '';
  if (code === 'queue_full' && typeof err.message === 'string') {
    const m = sanitize(err.message).trim().slice(0, QUEUE_FULL_MESSAGE_MAX);
    if (m) return m + '. ' + QUEUE_FULL_ADVICE;
  }
  if (Object.prototype.hasOwnProperty.call(SUBMIT_ERRORS, code)) return SUBMIT_ERRORS[code];
  if (st === 413) return SUBMIT_ERRORS.body_too_large;
  if (st === 429) return '요청이 많아 잠시 쉬는 중입니다. 잠시 후 같은 내용으로 다시 제출하세요.';
  if (st === 0) return '서버에 연결하지 못했습니다. 같은 내용으로 다시 눌러도 중복 제출되지 않습니다.';
  return '서버에서 오류가 발생했습니다. 잠시 후 다시 시도하세요.';
}

// Repository sync (POST /api/v1/repos/sync, docs/36 S-D6): one fixed line per
// status. unsupported says nothing; no status ever blocks the submit.
export const SYNC_TEXT = {
  up_to_date: '저장소와 같은 최신 상태입니다',
  updated: '저장소의 새 커밋을 가져왔습니다',
  ahead: '이 서버에만 있는 커밋이 있어 가져오지 않았습니다',
  diverged: '저장소와 갈라져 있어 가져오지 않았습니다. 관리자가 정리해야 합니다',
  dirty: '작업 폴더에 저장하지 않은 변경이 있어 가져오지 않았습니다',
  busy: '이 저장소의 작업이 진행 중이라 지금은 가져오지 않았습니다',
  detached: 'HEAD가 브랜치에 있지 않아 가져오지 않았습니다',
  failed: '저장소에서 가져오지 못했습니다. 이전 상태로 진행합니다',
};
const SHORT_SHA_RE = /^[0-9a-f]{12}$/;

// syncText is the line shown for a sync answer ('' = nothing). Anything that
// is not a known answer (an error, an unknown status) is the failed line.
export function syncText(res) {
  const status = res && typeof res === 'object' && typeof res.status === 'string' ? res.status : '';
  if (status === 'unsupported') return '';
  if (!Object.prototype.hasOwnProperty.call(SYNC_TEXT, status)) return SYNC_TEXT.failed;
  if (status === 'updated' && SHORT_SHA_RE.test(res.previous) && SHORT_SHA_RE.test(res.head)) {
    return SYNC_TEXT.updated + ' (' + res.previous + ' → ' + res.head + ')';
  }
  return SYNC_TEXT[status];
}

function defaultNavigate(hash) {
  globalThis.location.hash = hash;
}

// usable list entries: shape-checked, repos need a string path.
// REPO_LABEL_MAX: the longest repository label in the select. Paths that
// share a long prefix differ at the END, so a long path keeps its head and
// its tail and drops the middle (two different paths never look the same
// because of a cut at the end).
export const REPO_LABEL_MAX = 120;
export function repoLabel(path, max) {
  max = max || REPO_LABEL_MAX;
  const cps = Array.from(sanitize(path)); // code points: never split a pair
  if (cps.length <= max) return cps.join('');
  const head = Math.floor((max - 1) / 3);
  const tail = max - 1 - head;
  return cps.slice(0, head).join('') + '…' + cps.slice(cps.length - tail).join('');
}

export function cleanRepos(list) {
  return (Array.isArray(list) ? list : []).filter((r) => r && typeof r === 'object' && typeof r.path === 'string' && r.path !== '');
}

// classChoices: the keys of policy.classes that are valid class names,
// sorted; empty means "free text" (the server accepts any regex-valid class).
export function classChoices(policy) {
  const c = policy && typeof policy === 'object' && policy.classes && typeof policy.classes === 'object' && !Array.isArray(policy.classes)
    ? policy.classes : {};
  return Object.keys(c).filter((k) => CLASS_RE.test(k)).sort();
}

// the line next to the class control after an automatic choice
export const CLASS_AUTO_NOTE = '저장소에 맞춰 등급을 정했습니다';
// isProjectAt: a registry row whose folder is this repository path (the match ?project= uses the other way round).
const isProjectAt = (p, path) => !!p && typeof p === 'object' && typeof p.path === 'string' && p.path === path;
// classForProject: the policy class that fits a registry row ('' = no suggestion).
export function classForProject(p) {
  if (!p || typeof p !== 'object') return '';
  if (p.kind === 'registered') return 'registered';
  if (p.kind === 'legacy' && typeof p.id === 'string') return p.id;
  return '';
}

const note = (t, cls) => el('p', { class: cls ? ['note', cls] : 'note' }, t);

// renderNewForm builds the form and wires it. env: {repos, policy, get, post,
// navigate, signal}. All state lives in this closure.
function renderNewForm(env) {
  const repos = cleanRepos(env.repos);
  const classes = classChoices(env.policy);
  const st = {
    busy: false,
    done: false,
    shown: null, // the prompt currently displayed (string) or null
    problem: null, // why the form can not be submitted right now
    keys: new Map(), // content fingerprint -> idempotency key (cleared on success)
    msg: null, // result of the last submit {text, kind}
    syncing: 0, // repository syncs in flight (the submit waits for them)
    syncSeq: 0, // the newest sync; older answers are ignored
  };
  const h = {};

  const repoByPath = (p) => repos.find((r) => r.path === p) || null;
  const headOf = (r) => (r && typeof r.head === 'string' && /^[0-9a-f]{7,64}$/.test(r.head) ? r.head : '');

  // --- controls ---
  h.repo = el('select', { id: 'f-repo', 'data-focus-key': 'repo', on: { change: () => onRepoChange() } },
    repos.map((r) => el('option', { value: r.path }, repoLabel(r.path))));
  h.repo.value = repos[0].path;
  // docs/58 phase 4: #/tasks/new?project=<id> chooses the repository of that project. The project's folder path (from the
  // registry) is the same real path as a repository of the list; when it is not in the list nothing is chosen and the note says so.
  const pre = env.preselect && typeof env.preselect.id === 'string' ? env.preselect : null;
  const preRepo = pre && typeof pre.path === 'string' ? repoByPath(pre.path) : null;
  if (preRepo) h.repo.value = preRepo.path;
  const preNote = pre === null ? null : preRepo
    ? '프로젝트 ' + sanitize(pre.id) + '의 저장소를 골랐습니다'
    : '프로젝트 ' + sanitize(pre.id) + '의 저장소를 이 목록에서 찾지 못했습니다. 직접 고르세요';
  h.base = el('input', {
    type: 'text', id: 'f-base', autocomplete: 'off', spellcheck: 'false', maxlength: '200', class: 'mono',
    'data-focus-key': 'base', on: { input: () => recompute(), change: () => recompute() },
  });
  h.baseChips = el('div', { class: 'row chips', 'aria-label': '기준 커밋 빠른 선택' });
  h.sync = el('p', { class: 'note', id: 'f-sync', role: 'status' });
  h.sync.hidden = true;
  if (classes.length > 0) {
    h.cls = el('select', { id: 'f-class', 'data-focus-key': 'class', on: { change: () => onClassByHand() } },
      classes.map((c) => el('option', { value: c }, c)));
    h.cls.value = classes[0];
  } else {
    h.cls = el('input', {
      type: 'text', id: 'f-class', autocomplete: 'off', spellcheck: 'false', maxlength: '32', placeholder: '예: docs',
      'data-focus-key': 'class', on: { input: () => onClassByHand(), change: () => onClassByHand() },
    });
    h.cls.value = '';
  }
  // the class chosen for the repository (docs/35 W3d1 task class): see autoClass. classTouched: the user (or a file) chose
  // the class, so no automatic choice may replace it; an automatic choice never sets it.
  let classTouched = false;
  let autoValue = null; // the value the last automatic choice put into the control
  h.clsNote = el('small', { class: 'hint', id: 'f-class-note', role: 'status' });
  h.clsNote.hidden = true;
  function showClassNote(on) {
    clear(h.clsNote);
    if (on) h.clsNote.appendChild(globalThis.document.createTextNode(CLASS_AUTO_NOTE));
    h.clsNote.hidden = !on;
  }
  function onClassByHand() { classTouched = true; showClassNote(false); recompute(); }
  h.agent = el('select', { id: 'f-agent', 'data-focus-key': 'agent', on: { change: () => recompute() } },
    AGENTS.map((a) => el('option', { value: a }, a)));
  h.agent.value = AGENTS[0];
  h.fields = {};
  for (const f of FIELDS) {
    h.fields[f.key] = el('textarea', {
      id: f.id, 'data-focus-key': f.id, autocomplete: 'off', spellcheck: 'false',
      'aria-describedby': f.id + '-hint', on: { input: () => recompute(), change: () => recompute() },
    });
    h.fields[f.key].value = '';
  }
  h.preview = el('pre', { id: 'f-preview', class: 'block-pre', 'aria-label': '전송될 프롬프트' });
  h.count = el('p', { class: 'note', id: 'f-count' });
  h.sizeWarn = el('p', { class: ['note', 'warn'], id: 'f-size-warn' });
  h.sizeWarn.hidden = true;
  // A polite live region, rewritten only when the message changes: an
  // alert refilled on every keystroke would interrupt a screen reader each time.
  h.problem = el('p', { class: ['note', 'err'], 'aria-live': 'polite', id: 'f-problem' });
  h.result = el('div', { class: 'form-result', role: 'status' });
  h.submit = el('button', { type: 'button', class: ['btn', 'primary'], id: 'f-submit', 'data-focus-key': 'submit', on: { click: () => onSubmit() } }, '제출');

  // --- state derivation ---
  // the one handler of a repository change: a user's pick and a file import's project go through it
  function onRepoChange() { setBaseFromRepo(); recompute(); syncRepo(); autoClass(); }
  function setBaseFromRepo() {
    const r = repoByPath(h.repo.value);
    h.base.value = headOf(r);
    paintChips(r);
  }
  function paintChips(r) {
    clear(h.baseChips);
    const head = headOf(r);
    const chips = [];
    if (head) {
      chips.push(el('button', { type: 'button', class: 'btn', 'data-base': 'HEAD', 'data-focus-key': 'chip-head',
        on: { click: () => { h.base.value = head; recompute(); } } }, '현재 HEAD ' + head.slice(0, 12)));
    }
    const branches = r && Array.isArray(r.branches) ? r.branches : [];
    let n = 0;
    for (const b of branches) {
      if (typeof b !== 'string' || !BASE_RE.test(b) || n >= 10) continue;
      n++;
      chips.push(el('button', { type: 'button', class: 'btn', 'data-base': b, 'data-focus-key': 'chip-' + n,
        on: { click: () => { h.base.value = b; recompute(); } } }, b));
    }
    chips.forEach((c) => h.baseChips.appendChild(c));
  }

  function showSync(text, kind) {
    clear(h.sync);
    h.sync.setAttribute('class', kind ? 'note ' + kind : 'note');
    if (text) h.sync.appendChild(globalThis.document.createTextNode(text));
    h.sync.hidden = !text;
  }

  // syncRepo asks the server to bring the selected repository up to date with
  // its remote (fast-forward only), then reads the repository list again and
  // puts the new HEAD into the base field, unless the user has changed the
  // repository or the base meanwhile. The submit waits while a sync runs; any
  // answer (an error included) lets it go on with what is there.
  async function syncRepo() {
    const r = repoByPath(h.repo.value);
    if (!r || typeof env.post !== 'function') return;
    const seq = ++st.syncSeq;
    const path = r.path;
    const oldHead = headOf(r);
    st.syncing++;
    syncButton();
    let res = null;
    try {
      res = await env.post('/api/v1/repos/sync', { repo: path });
      if (res && res.status !== 'unsupported' && typeof env.get === 'function') {
        await refreshRepo(path);
      }
    } catch {
      // the line below says "proceeding with the previous state"
    } finally {
      st.syncing--;
    }
    if (env.signal && env.signal.aborted) return;
    if (seq === st.syncSeq) {
      const text = syncText(res);
      const status = res && typeof res.status === 'string' ? res.status : '';
      let kind = '';
      if (status === 'up_to_date' || status === 'updated') kind = 'ok';
      else if (text === SYNC_TEXT.failed || status === 'diverged') kind = 'err';
      showSync(text, kind);
      const now = repoByPath(h.repo.value);
      if (now && now.path === path) {
        const cur = typeof h.base.value === 'string' ? h.base.value.trim() : '';
        if (cur === oldHead || cur === '') h.base.value = headOf(now);
        paintChips(now);
      }
    }
    recompute();
  }
  // refreshRepo copies the server's current HEAD and branches of path into
  // the list the form uses (the list itself keeps its order and entries).
  async function refreshRepo(path) {
    try {
      const fresh = cleanRepos(await env.get('/api/v1/repos')).find((x) => x.path === path);
      const r = repoByPath(path);
      if (fresh && r) {
        r.head = fresh.head;
        r.branches = fresh.branches;
      }
    } catch {
      // keep the cached entry
    }
  }

  // The registry is read lazily, ONCE per form (the ?project= preselect hands over the read it already made); a failed
  // read is cached as "no projects": it never shows an error and never suggests a class.
  let regP = env.registry === undefined ? null : Promise.resolve(Array.isArray(env.registry) ? env.registry : null);
  function registry() {
    if (regP) return regP;
    regP = typeof env.get !== 'function' ? Promise.resolve(null)
      : Promise.resolve().then(() => env.get('/api/v1/projects/registry'))
        .then((reg) => (reg && Array.isArray(reg.projects) ? reg.projects : null), () => null);
    return regP;
  }
  // autoClass: the class that fits the selected repository. A project created by the tool (kind registered) uses the
  // class registered; a legacy folder uses the class named like its project id (toy, sample-app). Only a class that is
  // an option of the control is chosen; in free-text mode only an empty (or still automatic) box is filled.
  async function autoClass() {
    if (classTouched) return;
    const path = h.repo.value;
    const projects = await registry();
    if ((env.signal && env.signal.aborted) || classTouched || h.repo.value !== path) return;
    const want = projects ? classForProject(projects.find((p) => isProjectAt(p, path))) : '';
    let ok = false;
    if (want !== '') {
      if (classes.length > 0) ok = classes.includes(want);
      else ok = CLASS_RE.test(want) && (h.cls.value === '' || h.cls.value === autoValue);
    }
    if (ok) {
      h.cls.value = want;
      autoValue = want;
      recompute();
    }
    showClassNote(ok);
  }

  // current reads the form into a request body, or the reason it can not be sent.
  function current() {
    const repo = repoByPath(h.repo.value);
    if (!repo) return { problem: '저장소 목록에 없는 값입니다. 목록에서 고르세요.' };
    const base = typeof h.base.value === 'string' ? h.base.value.trim() : '';
    if (base === '') return { problem: '이 저장소에는 아직 커밋이 없어 기준 커밋을 정할 수 없습니다.' };
    if (!BASE_RE.test(base)) return { problem: '기준 커밋 형식이 올바르지 않습니다. 영문자·숫자와 . _ / ~ ^ @ { } + - 만 쓸 수 있습니다.' };
    const cls = typeof h.cls.value === 'string' ? h.cls.value : '';
    if (classes.length > 0 ? !classes.includes(cls) : !CLASS_RE.test(cls)) {
      return { problem: classes.length > 0 ? '정책에 없는 작업 종류입니다. 목록에서 고르세요.' : '종류는 소문자·숫자·밑줄·하이픈·한글 1~32자로 적으세요.' };
    }
    const agent = h.agent.value;
    if (!AGENTS.includes(agent)) return { problem: '에이전트는 claude 또는 codex 중에서 고르세요.' };
    const input = {};
    for (const f of FIELDS) input[f.key] = h.fields[f.key].value;
    let prompt;
    try {
      prompt = assemblePrompt(input);
    } catch (err) {
      if (err instanceof PromptError) return { problem: err.message, empty: err.code === 'empty', bytes: err.bytes };
      throw err;
    }
    return { body: { repo: repo.path, base, prompt, class: cls, agent }, prompt };
  }

  // recompute refreshes the preview, the byte count and the button. The
  // preview text is set from the SAME string that submit sends.
  function recompute() {
    const cur = current();
    st.problem = cur.problem || null;
    st.shown = cur.prompt === undefined ? null : cur.prompt;
    clear(h.preview);
    if (st.shown !== null) h.preview.appendChild(globalThis.document.createTextNode(st.shown));
    h.preview.hidden = st.shown === null;
    clear(h.count);
    if (st.shown !== null) h.count.appendChild(globalThis.document.createTextNode(utf8Bytes(st.shown) + ' / ' + PROMPT_MAX_BYTES + ' 바이트'));
    const warnText = st.shown === null ? '' : sizeWarning(utf8Bytes(st.shown));
    if (warnText !== h.sizeWarn.textContent) {
      clear(h.sizeWarn);
      if (warnText) h.sizeWarn.appendChild(globalThis.document.createTextNode(warnText));
    }
    h.sizeWarn.hidden = warnText === '';
    const showProblem = st.problem && !(cur.empty && !touched());
    const want = showProblem ? st.problem : '';
    if (want !== h.problem.textContent) {
      clear(h.problem);
      if (want) h.problem.appendChild(globalThis.document.createTextNode(want));
    }
    h.problem.hidden = !showProblem;
    syncButton();
    return cur;
  }
  const touched = () => FIELDS.some((f) => h.fields[f.key].value !== '');
  // aria-disabled (not disabled) like the task page: a real disabled attribute
  // would throw the keyboard focus off the button the user just pressed.
  // onSubmit guards the same conditions, so a click on it does nothing.
  const blocked = () => st.busy || st.done || st.syncing > 0 || !!st.problem;
  function syncButton() {
    h.submit.setAttribute('aria-disabled', blocked() ? 'true' : 'false');
    h.submit.setAttribute('aria-busy', st.busy || st.syncing > 0 ? 'true' : 'false');
  }
  function showResult(text, kind, extra) {
    clear(h.result);
    if (!text) return;
    h.result.setAttribute('role', kind === 'error' ? 'alert' : 'status');
    h.result.appendChild(el('p', { class: ['note', kind === 'error' ? 'err' : 'ok'], 'data-focus-key': 'result' }, text));
    if (extra) h.result.appendChild(extra);
  }

  const fingerprint = (b) => JSON.stringify([b.repo, b.base, b.prompt, b.class, b.agent]);

  async function onSubmit() {
    if (st.busy || st.done || st.syncing > 0) return; // double click, Enter spam: one request; a sync in flight
    // st.problem is re-derived below (recompute): a stale problem must not
    // block a form the user has just fixed without an input event.
    const before = st.shown;
    const cur = recompute();
    if (cur.problem) return;
    if (cur.prompt !== before) return; // the user has not seen this text yet: show it first
    const body = cur.body;
    const fp = fingerprint(body);
    // The same content keeps its key (a retry after queue_full or a network
    // error is the same submit); changed content is a different submit.
    let key = st.keys.get(fp);
    if (!key) {
      key = newIdempotencyKey();
      st.keys.set(fp, key);
    }
    st.busy = true;
    syncButton();
    showResult('제출하는 중…', 'info');
    try {
      const task = await env.post('/api/v1/tasks', body, { headers: { 'Idempotency-Key': key } });
      if (env.signal && env.signal.aborted) return;
      const id = idOf(task && typeof task === 'object' ? task.id : null);
      st.busy = false;
      st.keys.clear();
      if (!id) {
        st.done = true; // a task may exist: do not offer a second submit
        syncButton();
        showResult('작업이 접수됐지만 작업 번호를 확인할 수 없습니다. 작업 목록에서 확인하세요.', 'error',
          el('a', { href: '#/tasks' }, '작업 목록으로 →'));
        return;
      }
      st.done = true;
      syncButton();
      showResult('작업 #' + id + '을(를) 접수했습니다. 상세 화면으로 이동합니다.', 'ok');
      env.navigate('#/tasks/' + id);
    } catch (err) {
      if (env.signal && env.signal.aborted) return;
      st.busy = false;
      recompute();
      showResult(submitErrorText(err), 'error');
    }
  }

  // --- 파일에서 불러오기 (docs/35 W3d1): the file is read here, nothing is uploaded or submitted ---
  h.impInput = el('input', { type: 'file', id: 'f-import-file', hidden: true, tabindex: '-1', 'aria-label': '불러올 파일 선택', on: { change: () => {
    const files = Array.from(h.impInput.files || []);
    h.impInput.value = '';
    importFiles(files);
  } } });
  h.impInput.setAttribute('accept', IMPORT_ACCEPT);
  h.impBtn = el('button', { type: 'button', class: 'btn', id: 'f-import-btn', 'data-focus-key': 'import', on: { click: () => h.impInput.click() } }, '파일 선택');
  h.impMsg = el('p', { class: 'note ui-import-msg', id: 'f-import-status', role: 'status' });
  h.impMsg.hidden = true;
  h.impConfirm = el('div', { class: 'ui-import-confirm', id: 'f-import-confirm', role: 'group', 'aria-label': '덮어쓰기 확인' });
  h.impConfirm.hidden = true;
  h.impExample = el('details', { class: 'ui-import-example', id: 'f-import-example' }, [
    el('summary', {}, '형식 예시'),
    el('pre', { class: 'block-pre ui-import-code' }, EXAMPLE_TEXT),
  ]);
  const dragOk = (e) => !!(e && e.dataTransfer && (!e.dataTransfer.types || Array.from(e.dataTransfer.types).includes('Files')));
  const over = (on) => h.impZone.setAttribute('class', on ? 'ui-import-drop is-over' : 'ui-import-drop');
  h.impZone = el('div', { class: 'ui-import-drop', id: 'f-import-drop', on: {
    dragenter: (e) => { if (dragOk(e)) { e.preventDefault(); over(true); } },
    dragover: (e) => { if (dragOk(e)) { e.preventDefault(); over(true); } },
    dragleave: (e) => { if (!(e && e.relatedTarget && h.impZone.contains(e.relatedTarget))) over(false); },
    drop: (e) => {
      if (!dragOk(e)) return;
      e.preventDefault();
      over(false);
      importFiles(Array.from((e.dataTransfer && e.dataTransfer.files) || []));
    },
  } }, [
    el('p', { class: 'ui-import-text' }, '.md 또는 .txt 파일을 여기에 놓거나 버튼으로 고르세요. 파일은 이 브라우저에서만 읽고 서버로 올리지 않습니다.'),
    h.impBtn,
    h.impInput,
  ]);
  let impSeq = 0;
  let impPending = null; // an answer waiting for 덮어쓰기/취소
  function showImport(text, kind) {
    clear(h.impMsg);
    h.impMsg.setAttribute('class', kind ? 'note ui-import-msg ' + kind : 'note ui-import-msg');
    if (text) h.impMsg.appendChild(globalThis.document.createTextNode(text));
    h.impMsg.hidden = !text;
  }
  function hideConfirm() {
    impPending = null;
    clear(h.impConfirm);
    h.impConfirm.hidden = true;
  }
  async function importFiles(files) {
    const seq = ++impSeq;
    hideConfirm();
    h.impExample.open = false;
    if (st.busy || st.done) { showImport(IMPORT_TEXT.busy, 'err'); return; }
    if (files.length === 0) return;
    if (files.length > 1) { showImport(IMPORT_TEXT.one, 'err'); return; }
    let parsed;
    try {
      parsed = parseTaskFile(await readTaskFile(files[0]));
    } catch (err) {
      if (seq !== impSeq) return;
      showImport(err instanceof ImportError ? err.message : IMPORT_TEXT.readFail, 'err');
      return;
    }
    if (seq !== impSeq) return;
    if (parsed.recognised === 0) {
      showImport(IMPORT_TEXT.none, 'err');
      h.impExample.open = true;
      return;
    }
    // the assembled prompt must pass the same checks as typing it (merged with the fields the file leaves alone)
    const merged = {};
    for (const f of FIELDS) merged[f.key] = parsed.fields[f.key] !== '' ? parsed.fields[f.key] : h.fields[f.key].value;
    try {
      assemblePrompt(merged);
    } catch (err) {
      if (err instanceof PromptError) { showImport(err.message, 'err'); return; }
      throw err;
    }
    const plan = { parsed, repoPath: null, projectNote: '' };
    if (typeof parsed.project === 'string') {
      plan.repoPath = await projectRepoPath(parsed.project);
      if (seq !== impSeq) return;
      plan.projectNote = plan.repoPath ? '프로젝트 적용' : '프로젝트 무시';
    }
    const targets = FIELDS.filter((f) => parsed.fields[f.key] !== '');
    if (targets.some((f) => h.fields[f.key].value.trim() !== '')) {
      impPending = plan;
      clear(h.impConfirm);
      h.impConfirm.appendChild(el('p', {}, IMPORT_TEXT.overwrite));
      h.impConfirm.appendChild(el('div', { class: 'ui-actions' }, [
        el('button', { type: 'button', class: ['btn', 'primary'], id: 'f-import-yes', 'data-focus-key': 'import-yes', on: { click: () => { const p = impPending; hideConfirm(); if (p) applyImport(p); } } }, '덮어쓰기'),
        el('button', { type: 'button', class: 'btn', id: 'f-import-no', 'data-focus-key': 'import-no', on: { click: () => { hideConfirm(); showImport('', ''); } } }, '취소'),
      ]));
      h.impConfirm.hidden = false;
      showImport('', '');
      return;
    }
    applyImport(plan);
  }
  // projectRepoPath maps a front matter project id to a repository option of THIS form
  // through the registry (a read, like ?project=); anything unknown is null.
  async function projectRepoPath(id) {
    if (!PROJECT_ID_RE.test(id) || typeof env.get !== 'function') return null;
    try {
      const projects = await registry();
      const p = projects ? projects.find((x) => x && typeof x === 'object' && x.id === id) : null;
      const r = p && typeof p.path === 'string' ? repoByPath(p.path) : null;
      return r ? r.path : null;
    } catch {
      return null;
    }
  }
  function applyImport(plan) {
    const { parsed } = plan;
    const filled = [];
    for (const f of FIELDS) {
      if (parsed.fields[f.key] === '') continue;
      h.fields[f.key].value = parsed.fields[f.key];
      filled.push(f.key);
    }
    const notes = [];
    if (plan.projectNote) notes.push(plan.projectNote);
    if (plan.repoPath && h.repo.value !== plan.repoPath) {
      h.repo.value = plan.repoPath;
      onRepoChange(); // the same path as a user's change: base, preview, repository sync
    }
    if (typeof parsed.agent === 'string') {
      if (AGENTS.includes(parsed.agent.toLowerCase())) { h.agent.value = parsed.agent.toLowerCase(); notes.push('에이전트 적용'); } else notes.push('에이전트 무시');
    }
    if (typeof parsed.class === 'string') {
      // the file's class wins over the repository's automatic one (and is never replaced by it later)
      const okClass = classes.length > 0 ? classes.includes(parsed.class) : CLASS_RE.test(parsed.class);
      if (okClass) {
        h.cls.value = parsed.class;
        classTouched = true;
        showClassNote(false);
        notes.push('등급 적용');
      } else notes.push('등급 무시');
    }
    recompute();
    if (parsed.ignored > 0) notes.push('인식하지 못한 부분 ' + parsed.ignored + '개');
    showImport('파일에서 ' + filled.length + '개 항목을 채웠습니다' + (notes.length ? ' (' + notes.join(', ') + ')' : ''), 'ok');
    h.fields[filled[0]].focus();
  }

  // --- layout ---
  const labeled = (id, label, control, hint, extra) => el('div', { class: 'field' }, [
    el('label', { for: id }, label),
    control,
    hint ? el('small', { class: 'hint', id: id + '-hint' }, hint) : null,
    extra || null,
  ]);
  const root = el('div', { class: 'ws' }, [
    el('div', { class: ['panel', 'canvas', 'form', 'ui-form-page'] }, [
      // docs/51 D-4: title and its lines on the left, the other way to start on the right
      el('div', { class: 'ui-page-head' }, [
        el('div', {}, [
          el('h1', { id: 'h-new' }, '새 작업'),
          el('p', { class: 'ui-sub' }, '네 칸을 채우면 고정 템플릿으로 프롬프트를 만듭니다. 아래 미리보기가 그대로 전송됩니다'),
          el('p', { class: ['ui-sub', 'hint'] }, '한 줄만 적으면 AI가 체크리스트 계획서를 만듭니다.'),
        ]),
        el('div', { class: 'ui-actions' }, [el('a', { class: 'btn', href: '#/tasks/new/plan', 'data-focus-key': 'to-plan' }, 'AI로 계획서 만들기')]),
      ]),
      el('div', { class: ['ui-section', 'ui-import'] }, [
        el('h2', {}, '파일에서 불러오기'),
        h.impZone,
        h.impConfirm,
        h.impMsg,
        h.impExample,
      ]),
      el('div', { class: 'ui-section' }, [
        el('h2', {}, '어디에'),
        labeled('f-repo', '저장소', h.repo, preNote),
        el('div', { class: 'field' }, [
          el('label', { for: 'f-base' }, '기준 커밋(base)'),
          h.base,
          h.baseChips,
          h.sync,
          el('small', { class: 'hint' }, '기본값은 저장소의 현재 HEAD입니다. 직접 입력하거나 브랜치를 고를 수 있습니다.'),
        ]),
        el('div', { class: 'row fields2' }, [
          labeled('f-class', '종류', h.cls, classes.length > 0 ? '정책에 있는 종류만 고를 수 있습니다.' : '정책에 종류 목록이 없어 직접 적습니다.', h.clsNote),
          labeled('f-agent', '에이전트', h.agent),
        ]),
      ]),
      el('div', { class: 'ui-section' }, [
        el('h2', {}, '무엇을'),
        ...FIELDS.map((f) => labeled(f.id, f.label, h.fields[f.key], f.hint)),
      ]),
      el('div', { class: 'ui-section' }, [
        el('h2', {}, '전송될 프롬프트'),
        h.preview,
        h.count,
        h.sizeWarn,
        h.problem,
        el('div', { class: 'ui-actions' }, [h.submit, el('a', { class: 'btn', href: '#/tasks' }, '취소')]),
        h.result,
      ]),
    ]),
    el('aside', { class: ['panel', 'insp'], 'aria-label': '안내' }, [
      el('h2', {}, '안내'),
      el('ul', { class: 'rows' }, [
        el('li', {}, [el('span', {}, '프롬프트 상한'), el('span', { class: 'mono' }, '64 KiB')]),
        el('li', {}, [el('span', {}, '중복 제출'), el('span', {}, '같은 내용은 한 번만')]),
      ]),
      el('p', { class: 'note' }, '제출하면 대기열에 들어갑니다. 승인이 필요한 변경은 승인 화면에서 확인합니다'),
    ]),
  ]);
  setBaseFromRepo();
  recompute();
  syncRepo();
  autoClass(); // the initial class fits the default repository too
  return root;
}

export async function newView(ctx) {
  ctx.setCrumb('새 작업');
  const navigate = ctx.navigate || defaultNavigate;
  ctx.root.append(el('div', { class: ['panel', 'canvas'] }, [
    el('div', { class: 'ui-page-head' }, el('div', {}, [el('h1', { id: 'h-new' }, '새 작업'), el('p', { class: 'ui-sub' }, '불러오는 중…')])),
    skeleton(6, '저장소 목록을 불러오는 중'),
  ]));
  let busy = false;
  async function load() {
    if (busy) return;
    busy = true;
    try {
      // docs/58 phase 4: ?project=<id> also reads the registry (a read; a failure only means no preselection)
      const want = routeQuery().get('project');
      const wantId = typeof want === 'string' && PROJECT_ID_RE.test(want) ? want : null;
      const [repos, policy, reg] = await Promise.all([ctx.get('/api/v1/repos'), ctx.get('/api/v1/policy'),
        wantId === null ? null : ctx.get('/api/v1/projects/registry').catch(() => null)]);
      if (ctx.signal && ctx.signal.aborted) return;
      const proj = wantId !== null && reg && Array.isArray(reg.projects) ? reg.projects.find((p) => p && typeof p === 'object' && p.id === wantId) : null;
      const preselect = wantId === null ? null : { id: wantId, path: proj && typeof proj.path === 'string' ? proj.path : null };
      if (cleanRepos(repos).length === 0) {
        replaceContent(ctx.root, el('div', { class: ['panel', 'canvas'] }, [
          el('h1', { id: 'h-new' }, '새 작업'),
          el('p', { class: 'lead', role: 'status' }, '제출할 수 있는 저장소가 없습니다. 서버의 허용 경로 아래에 git 저장소가 있는지 확인하세요.'),
          el('button', { type: 'button', class: 'btn', 'data-focus-key': 'retry', on: { click: load } }, '다시 불러오기'),
        ]));
        return;
      }
      replaceContent(ctx.root, renderNewForm({ repos, policy, preselect, registry: wantId === null ? undefined : (reg && Array.isArray(reg.projects) ? reg.projects : null), get: ctx.get, post: ctx.post, navigate, signal: ctx.signal }));
    } catch (err) {
      if (ctx.signal && ctx.signal.aborted) return;
      const pane = errorPane(err, '#/tasks', '← 작업 목록');
      pane.appendChild(el('button', { type: 'button', class: 'btn', 'data-focus-key': 'retry', on: { click: load } }, '다시 불러오기'));
      replaceContent(ctx.root, pane);
    } finally {
      busy = false;
    }
  }
  await load();
}

registerView('new', newView);
