// chat.js: the read-only AI chat drawer (docs/62 P2). A launcher button `AI에게 묻기` sits at the bottom right of every
// logged-in screen and opens a right drawer (ui.js openDialog variant 'drawer'). The drawer only reads and asks:
// it requests GET /api/v1/chat/status, POST /api/v1/chat/turn, GET /api/v1/chat/conversations,
// GET and DELETE /api/v1/chat/conversations/{id}, and nothing else. Every string from the server is a text node
// (el() never parses HTML); an answer is cut into paragraphs and fenced code blocks of text, never links or images.
// Server error text is never shown: each error code maps to one fixed Korean sentence. Conversation content is kept
// in memory only (no browser storage at all).
// Keep this file free of top-level document/window access (tests stub them).

import { el, clear, sanitize, clip } from '../render.js';
import { openDialog } from '../ui.js';
import { parseRoute, PROJECT_ID_RE } from '../router.js';

export const STATUS_PATH = '/api/v1/chat/status';
export const TURN_PATH = '/api/v1/chat/turn';
export const LIST_PATH = '/api/v1/chat/conversations';
export const MAX_MESSAGE = 4000;
const TURN_TIMEOUT_MS = 100000; // the server stops a question after 90 s
const ID_RE = /^[A-Za-z0-9_-]{1,40}$/;
const NAME_RE = /^[a-z][a-z0-9_]{0,31}$/;
const MAX_ANSWER = 60000;
const MAX_FILES = 100;
const MAX_TOOLS = 40;
const MAX_LIST = 200;
const MAX_MESSAGES = 400;

export const LAUNCH_LABEL = 'AI에게 묻기';
export const NOTICE = '코드와 서버 상태가 AI 서비스(OpenAI)로 전송됩니다. 비밀은 가려서 보냅니다.';
export const OLD_SERVER = '이 서버는 챗봇을 아직 지원하지 않습니다';
export const OFF_TEXT = '챗봇이 꺼져 있습니다. 서버·설정의 설정 보기에서 켤 수 있습니다.';
export const STATUS_FAILED = '챗봇 상태를 불러오지 못했습니다.';
export const EMPTY_TEXT = '무엇이든 물어보세요. 읽기만 하며, 작업이나 설정을 바꾸지 않습니다.';
export const THINKING = '생각 중…';
export const BLOCKED_NOTE = '보안 검사로 일부 내용이 막혔습니다.';
export const TOOL_LIMIT_NOTE = '읽기 한도에 닿아 지금까지 읽은 내용으로 답했습니다.';
export const SUGGESTIONS = [
  { text: '대기 중인 승인이 있나요?', project: false },
  { text: '최근 실패한 작업을 요약해 주세요', project: false },
  { text: '이 프로젝트를 분석해 다음 개발 방향을 제안해 주세요', project: true },
  { text: '이 프로젝트의 구조를 설명해 주세요', project: true },
];
// one fixed sentence per error code (the server's own text is never shown)
export const ERROR_TEXT = {
  disabled: '챗봇이 꺼져 있습니다. 서버·설정의 설정 보기에서 켤 수 있습니다.',
  rate_limited: '질문이 너무 많습니다. 잠시 후 다시 시도하세요.',
  budget_exceeded: '이번 주 AI 사용 한도에 도달했습니다.',
  chat_blocked: '보안 검사에 걸려 이 질문은 AI로 보내지 않았습니다.',
  model_no_tools: '지금 설정된 AI 모델은 도구를 쓸 수 없어 답할 수 없습니다.',
  timeout: '답이 너무 오래 걸려 중단했습니다. 다시 시도하세요.',
  bad_request: '질문 형식이 올바르지 않습니다. 내용을 확인하세요.',
  not_found: '대화나 프로젝트를 찾을 수 없습니다.',
  broker_unavailable: 'AI 연결 서비스가 응답하지 않습니다. 잠시 후 다시 시도하세요.',
  bad_tool_call: 'AI가 허용되지 않은 동작을 요청해 중단했습니다. 아무것도 바꾸지 않았습니다.',
  internal: '서버에서 오류가 났습니다. 잠시 후 다시 시도하세요.',
};
export const ERROR_FALLBACK = '요청을 처리하지 못했습니다. 잠시 후 다시 시도하세요.';

// setHidden toggles the hidden attribute (the CSS block keeps [hidden] stronger than any display rule)
const setHidden = (node, hide) => { if (hide) node.setAttribute('hidden', ''); else node.removeAttribute('hidden'); };
const isObj = (x) => x !== null && typeof x === 'object' && !Array.isArray(x);
const isApiError = (e) => e !== null && typeof e === 'object' && e.name === 'ApiError';

// errorSentence: the one sentence of an error (an ApiError from api.js).
export function errorSentence(err) {
  if (isApiError(err)) {
    if (Object.prototype.hasOwnProperty.call(ERROR_TEXT, err.code)) return ERROR_TEXT[err.code];
    if (err.status === 429) return ERROR_TEXT.rate_limited;
  }
  return ERROR_FALLBACK;
}

// ---- parsing of server data (everything is checked, nothing is trusted) ----

const text = (s, max) => {
  const c = clip(sanitize(typeof s === 'string' ? s : '', { keepNewline: true, keepTab: true }), max);
  return c.text;
};

export function parseStatus(d) {
  if (!isObj(d) || typeof d.enabled !== 'boolean') return null;
  const p = d.remaining_pct;
  const pct = Number.isInteger(p) && p >= 0 && p <= 100 ? p : null;
  return { enabled: d.enabled, remainingPct: pct };
}

export function parseTools(list) {
  const out = [];
  if (!Array.isArray(list)) return out;
  for (const t of list.slice(0, MAX_TOOLS)) {
    if (!isObj(t) || typeof t.name !== 'string' || !NAME_RE.test(t.name)) continue;
    const files = Array.isArray(t.files) ? t.files.filter((f) => typeof f === 'string' && f !== '').slice(0, MAX_FILES).map((f) => text(f, 300).replace(/\n/g, ' ')) : [];
    out.push({ name: t.name, summary: text(t.summary, 300).replace(/\n/g, ' '), files });
  }
  return out;
}

function parseMessage(m) {
  if (!isObj(m) || (m.role !== 'user' && m.role !== 'assistant') || typeof m.content !== 'string') return null;
  return { role: m.role, content: text(m.content, MAX_ANSWER), tools: m.role === 'assistant' ? parseTools(m.tools) : [], masked: 0 };
}

export function parseList(d) {
  // the server answers a bare array; an object {conversations: [...]} is tolerated too
  const rows = Array.isArray(d) ? d : (isObj(d) && Array.isArray(d.conversations) ? d.conversations : null);
  if (rows === null) return [];
  const out = [];
  for (const c of rows.slice(0, MAX_LIST)) {
    if (!isObj(c) || typeof c.id !== 'string' || !ID_RE.test(c.id)) continue;
    out.push({
      id: c.id,
      title: text(c.title, 80).replace(/\s+/g, ' ').trim(),
      updated: typeof c.updated_at === 'string' ? c.updated_at : '',
      count: Number.isInteger(c.message_count) && c.message_count >= 0 ? c.message_count : 0,
    });
  }
  // newest first
  return out.map((c, i) => [c, i]).sort((a, b) => (a[0].updated < b[0].updated ? 1 : a[0].updated > b[0].updated ? -1 : a[1] - b[1])).map((x) => x[0]);
}

// routeChip: the chip of a screen address: the project or the task being looked at, or null.
export function routeChip(hash) {
  const r = parseRoute(typeof hash === 'string' ? hash : '');
  if (r && r.name === 'project' && PROJECT_ID_RE.test(r.params[0])) return { kind: 'project', id: r.params[0] };
  if (r && r.name === 'task' && /^[0-9]{1,15}$/.test(r.params[0])) return { kind: 'task', id: r.params[0] };
  return null;
}
const chipLabel = (c) => (c.kind === 'project' ? '프로젝트 ' + c.id : '작업 #' + c.id);
const sameChip = (a, b) => (a === null && b === null) || (a !== null && b !== null && a.kind === b.kind && a.id === b.id);

// ---- answer text -> blocks of text nodes ----

// splitAnswer cuts an answer into {type:'p'|'code', text} blocks: ``` fences make code blocks, blank lines split
// paragraphs. Nothing is interpreted (no markdown links, images or HTML).
export function splitAnswer(s) {
  const blocks = [];
  let para = [];
  let code = null;
  const flush = () => {
    const t = para.join('\n').trim();
    if (t) blocks.push({ type: 'p', text: t });
    para = [];
  };
  for (const line of String(s).split('\n')) {
    if (/^\s*```/.test(line)) {
      if (code === null) { flush(); code = []; } else { blocks.push({ type: 'code', text: code.join('\n') }); code = null; }
      continue;
    }
    if (code !== null) code.push(line);
    else if (line.trim() === '') flush();
    else para.push(line);
  }
  if (code !== null) blocks.push({ type: 'code', text: code.join('\n') });
  flush();
  return blocks;
}

function renderAnswer(s) {
  return el('div', { class: 'ui-chat-text' }, splitAnswer(s).map((b) => (b.type === 'code'
    ? el('pre', { class: 'ui-chat-pre', tabindex: '0' }, el('code', {}, b.text))
    : el('p', {}, b.text))));
}

function renderTools(tools, masked) {
  const files = [];
  for (const t of tools) for (const f of t.files) if (!files.includes(f)) files.push(f);
  const nodes = [];
  if (tools.length > 0) {
    nodes.push(el('details', { class: 'ui-chat-tools' }, [
      el('summary', {}, files.length > 0 ? '읽은 파일 ' + files.length + '개' : '도구 사용 ' + tools.length + '회'),
      files.length > 0 ? el('ul', { class: 'ui-chat-files', 'aria-label': '읽은 파일' }, files.map((f) => el('li', {}, el('code', { class: 'ui-code', title: f }, f)))) : null,
      el('ul', { class: 'ui-chat-steps', 'aria-label': '도구 사용 내역' }, tools.map((t) => el('li', {}, [el('code', {}, t.name), ' ', t.summary]))),
    ]));
  }
  if (masked > 0) nodes.push(el('p', { class: 'ui-chat-masked' }, '가린 비밀 ' + masked + '개'));
  return nodes;
}

// ---- the chat ----

// mountChat(deps) puts the launcher on the page and returns {unmount, open, close, state}.
// deps: {request(method, path, body, opts) (api.js), getHash() (default: location.hash), parent (default: body)}
export function mountChat(deps) {
  const d = globalThis.document;
  const request = deps.request;
  const getHash = deps.getHash || (() => (globalThis.location ? globalThis.location.hash : ''));
  const parent = deps.parent || d.body;
  const ctl = new AbortController();
  const S = {
    support: 'unknown', // unknown | yes | old | transient
    enabled: false,
    remaining: null,
    list: [],
    convId: '', // '' = a new conversation
    messages: [],
    pending: null, // {text} while a turn is in flight
    chip: null,
    chipOff: false, // the user removed the chip of this new conversation
    draft: '',
    error: '', // a fixed sentence
    confirmDelete: false,
    loading: false,
    view: 'loading', // loading | off | old | failed | ready
  };
  let dlg = null; // openDialog handle while the drawer is open
  let ui = null; // the drawer's nodes while open
  let gone = false;

  const aborted = () => gone || ctl.signal.aborted;
  const ro = { signal: ctl.signal };

  const launcher = el('button', {
    type: 'button', class: 'btn ui-chat-launch', 'aria-haspopup': 'dialog', 'data-chat': 'launcher', hidden: true,
    on: { click: () => open() },
  }, LAUNCH_LABEL);
  parent.appendChild(launcher);

  // The last conversation id is kept in memory only: the web console never uses browser storage
  // (web_test.go forbids it), so a reload starts with a new conversation.
  let lastId = '';
  const remember = (id) => { lastId = id; };
  const recalled = () => lastId;

  function showLauncher(v) {
    setHidden(launcher, !v);
  }

  // fetchStatus: one GET. Returns nothing; it sets S.support, S.enabled, S.remaining, S.view.
  async function fetchStatus() {
    try {
      const st = parseStatus(await request('GET', STATUS_PATH, undefined, ro));
      if (aborted()) return;
      if (st === null) { S.support = 'old'; } else { S.support = 'yes'; S.enabled = st.enabled; S.remaining = st.remainingPct; }
    } catch (err) {
      if (aborted()) return;
      const status = isApiError(err) ? err.status : 0;
      // 404 or a non-JSON answer: an older server; anything else (network, 5xx, 429) may pass
      S.support = status === 404 || (isApiError(err) && err.code === 'bad_response') ? 'old' : 'transient';
    }
    if (S.support === 'old') S.view = 'old';
    else if (S.support === 'transient') S.view = 'failed';
    else S.view = S.enabled ? 'ready' : 'off';
    showLauncher(S.support !== 'old');
  }

  async function fetchList() {
    try {
      S.list = parseList(await request('GET', LIST_PATH, undefined, ro));
    } catch { S.list = []; }
  }

  function snapshotChip() {
    S.chip = routeChip(getHash());
    S.chipOff = false;
  }

  function newConversation() {
    S.convId = '';
    S.messages = [];
    S.error = '';
    S.confirmDelete = false;
    S.draft = ui ? ui.input.value : S.draft;
    remember('');
    snapshotChip();
  }

  async function loadConversation(id) {
    if (!ID_RE.test(id)) return;
    S.error = '';
    S.confirmDelete = false;
    S.loading = true;
    paint();
    try {
      const c = await request('GET', LIST_PATH + '/' + id, undefined, ro);
      if (aborted()) return;
      if (!isObj(c) || c.id !== id || !Array.isArray(c.messages)) throw new Error('bad shape');
      S.convId = id;
      S.messages = c.messages.slice(0, MAX_MESSAGES).map(parseMessage).filter(Boolean);
      S.chip = typeof c.project_id === 'string' && PROJECT_ID_RE.test(c.project_id) ? { kind: 'project', id: c.project_id } : null;
      S.chipOff = false;
      remember(id);
    } catch (err) {
      if (aborted()) return;
      S.error = errorSentence(err);
      if (isApiError(err) && err.code === 'not_found') { S.convId = ''; S.messages = []; remember(''); await fetchList(); }
    }
    S.loading = false;
    paint(true);
  }

  async function deleteConversation() {
    const id = S.convId;
    if (!id || !ID_RE.test(id)) return;
    S.confirmDelete = false;
    try {
      await request('DELETE', LIST_PATH + '/' + id, undefined, ro);
      if (aborted()) return;
      newConversation();
      await fetchList();
    } catch (err) {
      if (aborted()) return;
      S.error = errorSentence(err);
    }
    paint(true);
  }

  async function send(raw) {
    const message = typeof raw === 'string' ? raw : '';
    if (S.pending || S.view !== 'ready') return;
    if (message.trim() === '' || message.length > MAX_MESSAGE) return;
    const body = {};
    if (S.convId) body.conversation_id = S.convId;
    if (!S.chipOff && S.chip) {
      if (S.chip.kind === 'project') body.project_id = S.chip.id; else body.task_id = Number(S.chip.id);
    }
    body.message = message;
    S.pending = { text: message };
    S.error = '';
    paint(true);
    let res = null;
    try {
      res = await request('POST', TURN_PATH, body, { signal: ctl.signal, timeoutMs: TURN_TIMEOUT_MS, noRetry429: true });
    } catch (err) {
      if (aborted()) return;
      S.pending = null;
      S.error = errorSentence(err); // the typed text stays in the box for a retry
      paint(true);
      return;
    }
    if (aborted()) return;
    S.pending = null;
    if (!isObj(res) || typeof res.answer !== 'string' || typeof res.conversation_id !== 'string' || !ID_RE.test(res.conversation_id)) {
      S.error = ERROR_FALLBACK;
      paint(true);
      return;
    }
    S.convId = res.conversation_id;
    remember(S.convId);
    S.draft = '';
    if (ui) ui.input.value = '';
    S.messages.push({ role: 'user', content: text(message, MAX_MESSAGE), tools: [], masked: 0 });
    const masked = Number.isInteger(res.masked) && res.masked > 0 ? Math.min(res.masked, 1e6) : 0;
    S.messages.push({ role: 'assistant', content: text(res.answer, MAX_ANSWER), tools: parseTools(res.tools), masked, blocked: res.blocked === 'tool_limit' ? 'tool_limit' : (typeof res.blocked === 'string' && res.blocked !== '' ? 'blocked' : '') });
    paint(true);
    await Promise.all([fetchList(), refreshRemaining()]);
    if (!aborted()) paint(false);
  }

  async function refreshRemaining() {
    try {
      const st = parseStatus(await request('GET', STATUS_PATH, undefined, ro));
      if (st && !aborted()) { S.remaining = st.remainingPct; S.enabled = st.enabled; }
    } catch { /* the number is only a hint */ }
  }

  // ---- drawer ----

  function close() {
    if (dlg) dlg.close('api');
  }

  async function open() {
    if (dlg || gone) return;
    ui = buildUI();
    dlg = openDialog({
      title: LAUNCH_LABEL,
      variant: 'drawer',
      size: 'lg',
      head: ui.budget,
      body: ui.body,
      foot: ui.foot,
      returnFocusTo: launcher,
      parent,
      onClose: () => {
        if (ui) S.draft = ui.input.value;
        dlg = null;
        ui = null;
      },
    });
    dlg.dialog.setAttribute('class', (dlg.dialog.getAttribute('class') || '') + ' ui-chat-drawer');
    S.view = 'loading';
    paint();
    const first = S.messages.length === 0 && !S.convId;
    if (first) snapshotChip();
    await fetchStatus();
    if (aborted() || !dlg) return;
    if (S.support === 'old') { paint(); return; }
    if (S.view === 'ready') {
      await fetchList();
      if (aborted() || !dlg) return;
      const last = recalled();
      if (first && last && S.list.some((c) => c.id === last)) { await loadConversation(last); return; }
    }
    paint(true);
    if (ui && S.view === 'ready') ui.input.focus();
  }

  function buildUI() {
    const budget = el('span', { class: 'ui-chat-budget', 'data-chat': 'budget' });
    const select = el('select', { class: 'ui-chat-select', 'aria-label': '대화 고르기', 'data-chat': 'select', on: { change: () => { const v = select.value; if (v === '') newConversation(); else if (v !== S.convId) loadConversation(v); paint(true); } } });
    const newBtn = el('button', { type: 'button', class: 'btn', 'data-chat': 'new', on: { click: () => { newConversation(); paint(true); if (ui) ui.input.focus(); } } }, '새 대화');
    const delBtn = el('button', { type: 'button', class: 'btn ui-danger', 'data-chat': 'delete', on: { click: () => { S.confirmDelete = true; paint(); } } }, '대화 삭제');
    const bar = el('div', { class: 'ui-chat-bar' }, [select, newBtn, delBtn]);
    const confirmBox = el('div', { class: 'ui-chat-confirm', role: 'alert', 'data-chat': 'confirm' });
    const notice = el('p', { class: 'ui-chat-notice', 'data-chat': 'notice' }, [NOTICE + ' ', el('a', { href: '#/server', on: { click: () => close() } }, '설정 보기')]);
    const chipRow = el('div', { class: 'ui-chat-chiprow', 'data-chat': 'chip' });
    const log = el('div', { class: 'ui-chat-log', role: 'log', 'aria-live': 'polite', 'aria-label': '대화', 'data-chat': 'log' });
    const errBox = el('div', { class: 'ui-chat-error', 'data-chat': 'error' });
    const sugg = el('div', { class: 'ui-chat-sugg', 'data-chat': 'suggestions' });
    const stateBox = el('div', { class: 'ui-chat-state', 'data-chat': 'state' });
    const chat = el('div', { class: 'ui-chat-main', 'data-chat': 'main' }, [bar, confirmBox, notice, chipRow, log, errBox, sugg]);
    const body = el('div', { class: 'ui-chat-body' }, [stateBox, chat]);

    const counter = el('span', { class: 'ui-chat-count', 'data-chat': 'counter' });
    const input = el('textarea', {
      class: 'ui-chat-input', 'aria-label': '질문', placeholder: '질문을 입력하세요. Enter로 보내고 Shift+Enter로 줄을 바꿉니다.', 'data-chat': 'input',
      on: {
        input: () => { S.draft = input.value; paintComposer(); },
        keydown: (ev) => {
          if (ev.key === 'Enter' && !ev.shiftKey && !ev.isComposing && ev.keyCode !== 229) {
            if (typeof ev.preventDefault === 'function') ev.preventDefault();
            trySend();
          }
        },
      },
    });
    const sendBtn = el('button', { type: 'button', class: 'btn primary', 'data-chat': 'send', on: { click: () => trySend() } }, '보내기');
    input.value = S.draft;
    const foot = [input, el('div', { class: 'ui-chat-compose' }, [counter, sendBtn])];
    return { budget, select, newBtn, delBtn, confirmBox, notice, chipRow, log, errBox, sugg, stateBox, chat, body, input, sendBtn, counter, foot };
  }

  function trySend() {
    if (!ui) return;
    send(ui.input.value);
  }

  function paintComposer() {
    if (!ui) return;
    const n = ui.input.value.length;
    clear(ui.counter).append(n + '/' + MAX_MESSAGE);
    ui.counter.setAttribute('data-over', n > MAX_MESSAGE ? 'true' : 'false');
    const block = S.pending !== null || S.view !== 'ready' || ui.input.value.trim() === '' || n > MAX_MESSAGE;
    if (block) ui.sendBtn.setAttribute('disabled', ''); else ui.sendBtn.removeAttribute('disabled');
    ui.sendBtn.setAttribute('aria-busy', S.pending !== null ? 'true' : 'false');
    if (S.view !== 'ready') ui.input.setAttribute('disabled', ''); else ui.input.removeAttribute('disabled');
  }

  function paint(scroll) {
    if (!ui) return;
    const ready = S.view === 'ready';
    // budget: a percentage only, never money
    clear(ui.budget);
    if (ready && S.remaining !== null) ui.budget.append('이번 주 예산 ' + S.remaining + '% 남음');
    // state pane (loading, off, old server, failed)
    clear(ui.stateBox);
    setHidden(ui.stateBox, ready);
    if (!ready) {
      if (S.view === 'loading') ui.stateBox.append(el('p', { role: 'status' }, '불러오는 중…'));
      else if (S.view === 'off') ui.stateBox.append(el('p', {}, OFF_TEXT), el('a', { class: 'btn', href: '#/server', on: { click: () => close() } }, '설정 보기'));
      else if (S.view === 'old') ui.stateBox.append(el('p', {}, OLD_SERVER));
      else ui.stateBox.append(el('p', { role: 'alert' }, STATUS_FAILED), el('button', { type: 'button', class: 'btn', 'data-chat': 'retry-status', on: { click: () => { S.view = 'loading'; paint(); open2(); } } }, '다시 시도'));
    }
    setHidden(ui.chat, !ready);
    paintComposer();
    setHidden(ui.input, !ready);
    setHidden(ui.counter, !ready);
    setHidden(ui.sendBtn, !ready);
    if (!ready) return;

    // conversation select
    clear(ui.select);
    ui.select.appendChild(el('option', { value: '' }, '새 대화'));
    const ids = new Set();
    for (const c of S.list) {
      ids.add(c.id);
      ui.select.appendChild(el('option', { value: c.id }, (c.title || '제목 없음') + ' (' + c.count + ')'));
    }
    if (S.convId && !ids.has(S.convId)) ui.select.appendChild(el('option', { value: S.convId }, '이 대화'));
    ui.select.value = S.convId;
    if (S.loading || S.pending) ui.select.setAttribute('disabled', ''); else ui.select.removeAttribute('disabled');
    if (S.convId === '' || S.pending) ui.delBtn.setAttribute('disabled', ''); else ui.delBtn.removeAttribute('disabled');
    if (S.pending) ui.newBtn.setAttribute('disabled', ''); else ui.newBtn.removeAttribute('disabled');

    // delete confirm, inside the drawer
    clear(ui.confirmBox);
    setHidden(ui.confirmBox, !S.confirmDelete);
    if (S.confirmDelete) {
      ui.confirmBox.append(
        el('p', {}, '이 대화를 삭제할까요? 삭제하면 되돌릴 수 없습니다.'),
        el('div', { class: 'ui-actions' }, [
          el('button', { type: 'button', class: 'btn ui-danger', 'data-chat': 'delete-yes', on: { click: () => deleteConversation() } }, '삭제 확인'),
          el('button', { type: 'button', class: 'btn', 'data-chat': 'delete-no', on: { click: () => { S.confirmDelete = false; paint(); } } }, '취소'),
        ]),
      );
    }

    // context chip: a snapshot; it never follows the screen by itself
    clear(ui.chipRow);
    const here = routeChip(getHash());
    const shown = S.chipOff ? null : S.chip;
    if (shown) {
      ui.chipRow.append(el('span', { class: 'ui-chat-chip', 'data-chat': 'chip-label' }, [
        el('span', {}, chipLabel(shown)),
        el('button', { type: 'button', class: 'ui-chat-chip-x', 'aria-label': chipLabel(shown) + ' 문맥 빼기', 'data-chat': 'chip-remove', on: { click: () => { S.chipOff = true; S.chip = null; paint(); } } }, '×'),
      ]));
    }
    if (here && !sameChip(here, shown)) {
      ui.chipRow.append(el('button', { type: 'button', class: 'btn ui-chat-switch', 'data-chat': 'chip-switch', on: { click: () => { S.chip = routeChip(getHash()); S.chipOff = false; paint(); } } }, '이 화면으로 바꾸기'));
    }

    // messages
    clear(ui.log);
    if (S.loading) ui.log.append(el('p', { class: 'ui-chat-empty', role: 'status' }, '대화를 불러오는 중…'));
    else if (S.messages.length === 0 && !S.pending) ui.log.append(el('p', { class: 'ui-chat-empty' }, EMPTY_TEXT));
    for (const m of S.messages) {
      if (m.role === 'user') ui.log.append(el('div', { class: 'ui-chat-msg ui-chat-user', 'data-role': 'user' }, el('p', {}, m.content)));
      else {
        ui.log.append(el('div', { class: 'ui-chat-msg ui-chat-bot', 'data-role': 'assistant' }, [
          renderAnswer(m.content),
          m.blocked ? el('p', { class: 'ui-chat-masked' }, m.blocked === 'tool_limit' ? TOOL_LIMIT_NOTE : BLOCKED_NOTE) : null,
          ...renderTools(m.tools, m.masked),
        ]));
      }
    }
    if (S.pending) {
      ui.log.append(
        el('div', { class: 'ui-chat-msg ui-chat-user', 'data-role': 'user', 'data-pending': 'true' }, el('p', {}, text(S.pending.text, MAX_MESSAGE))),
        el('div', { class: 'ui-chat-msg ui-chat-bot ui-chat-wait', 'data-role': 'pending', role: 'status' }, el('p', {}, THINKING)),
      );
    }

    // error: one fixed sentence; retry resends the text still in the box
    clear(ui.errBox);
    setHidden(ui.errBox, S.error === '');
    if (S.error !== '') {
      ui.errBox.append(el('p', { role: 'alert', class: 'note err' }, S.error));
      if (ui.input.value.trim() !== '') ui.errBox.append(el('button', { type: 'button', class: 'btn', 'data-chat': 'retry', on: { click: () => trySend() } }, '다시 시도'));
    }

    // suggestions: fixed sentences on a fresh conversation
    clear(ui.sugg);
    const fresh = S.messages.length === 0 && !S.pending && !S.loading;
    setHidden(ui.sugg, !fresh);
    if (fresh) {
      for (const s of SUGGESTIONS) {
        if (s.project && !(shown && shown.kind === 'project')) continue;
        ui.sugg.append(el('button', { type: 'button', class: 'ui-chat-sug', 'data-chat': 'suggestion', on: { click: () => { ui.input.value = s.text; S.draft = s.text; paintComposer(); trySend(); } } }, s.text));
      }
    }
    if (scroll) {
      const box = ui.body.parentNode;
      try { if (box) box.scrollTop = box.scrollHeight; } catch { /* no layout */ }
    }
  }

  // open2: the status retry of the failed pane
  async function open2() {
    await fetchStatus();
    if (aborted() || !dlg) return;
    if (S.view === 'ready') await fetchList();
    paint(true);
  }

  // The launcher stays hidden until status says the server supports the chat.
  fetchStatus().then(() => { if (!aborted() && S.support === 'old') showLauncher(false); });

  return {
    state: S,
    launcher,
    open,
    close,
    unmount() {
      gone = true;
      ctl.abort();
      if (dlg) dlg.close('unmount');
      if (launcher.parentNode) launcher.parentNode.removeChild(launcher);
    },
  };
}
