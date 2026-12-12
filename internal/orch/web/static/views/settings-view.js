// settings-view.js: the read-only 설정 보기 section of the server screen (#/server, docs/61 S-D4).
// One GET /api/v1/settings/server per visit, never a write. Every value from the server is a text node and is
// checked against a fixed word list, a name rule or a number range; anything else is shown as UNKNOWN (a value)
// or skipped (a name). A failed or unsupported fetch is one note for this section only.
// The one writable part is the 챗봇 card (docs/62 갱신): GET /api/v1/chat/status and POST /api/v1/chat/switch, no other write.

import { el, formatTime } from '../render.js';
import { ApiError } from '../api.js';

const isApiError = (e) => e instanceof ApiError || (e !== null && typeof e === 'object' && e.name === 'ApiError');

export const SETTINGS_PATH = '/api/v1/settings/server';
export const UNKNOWN = '확인하지 못했습니다';
export const TOP_LINE = '이 화면은 보기 전용입니다. 변경은 서버의 설정 파일에서 합니다';
export const RESTART_NOTE = '서버를 시작할 때 읽은 값입니다. 설정 파일을 고쳤다면 서버를 다시 시작해야 화면에 반영됩니다';
export const OLD_SERVER = '이 서버는 설정 보기를 아직 지원하지 않습니다';
export const LOAD_FAILED = '설정 보기를 불러오지 못했습니다. 아래의 나머지 정보는 정상입니다';

const FEATURES = [
  ['push_branch', '브랜치 올리기'],
  ['draft_pr', 'Draft 병합 요청 만들기'],
  ['ai_review', 'AI 리뷰'],
  ['pr_commands', '병합 요청 댓글 명령 /orch review'],
  ['pr_revise', '/orch revise 수정 작업'],
  ['base_repair', '깨진 기준 복구'],
  ['auto_revise', '실패 자동 수정'],
];
const FEATURE_NAME = new Map(FEATURES);
const REVIEWER_NAME = { openai: 'OpenAI', claude: 'Claude', codex: 'Codex' };
const WORD_RE = /^[a-z][a-z_]{0,31}$/;
const CLASS_RE = /^[a-z][a-z0-9-]{0,39}$/;
const LEVEL_RE = /^L[0-9]{1,2}$/;
const HASH12_RE = /^[0-9a-f]{12}$/;
const BUILD_RE = /^[0-9a-f]{12}(\+dirty)?$/;
const GATE_RE = /^[0-9A-Za-z][0-9A-Za-z.+-]{0,31}$/;
// GitLab access levels of a project member (a fixed table; 0 = the check is off)
const MEMBER_LEVEL = new Map([[0, '꺼짐'], [10, 'Guest 10'], [20, 'Reporter 20'], [30, 'Developer 30'], [40, 'Maintainer 40'], [50, 'Owner 50']]);
const MAX_FEATURES = 24;
const MAX_REVIEWERS = 12;
const MAX_CLASSES = 64;

const isObj = (x) => x !== null && typeof x === 'object' && !Array.isArray(x);
const intIn = (x, lo, hi) => (typeof x === 'number' && Number.isSafeInteger(x) && x >= lo && x <= hi ? x : null);
const str = (x, re) => (typeof x === 'string' && re.test(x) ? x : null);
const code = (s) => el('code', { class: 'ui-code-wrap' }, s);
const unknown = () => el('span', { class: 'ui-set-unknown' }, UNKNOWN);
const valueOr = (v, fmt) => (v === null ? unknown() : fmt(v));

export function formatDuration(sec) {
  if (sec < 60) return sec + '초';
  if (sec % 3600 === 0) return sec / 3600 + '시간';
  if (sec % 60 === 0) return sec / 60 + '분';
  return Math.floor(sec / 60) + '분 ' + (sec % 60) + '초';
}
export function formatBytes(n) {
  const mb = n / 1048576;
  if (n >= 1073741824 && n % 1073741824 === 0) return n / 1073741824 + 'GB';
  return (Number.isInteger(mb) ? mb : Math.round(mb * 10) / 10) + 'MB';
}

const row = (label, value) => [el('dt', {}, label), el('dd', {}, value)];
const card = (title, id, children) => el('article', { class: 'ui-set-card', 'data-card': id }, [el('h3', {}, title), ...children]);

function badge(on) {
  if (on === true) return el('span', { class: ['chip', 'c-done'], 'data-state': 'on' }, '켜짐');
  if (on === false) return el('span', { class: ['chip', 'c-idle'], 'data-state': 'off' }, '꺼짐');
  return unknown();
}

function featureItems(list) {
  const out = [];
  for (const f of (Array.isArray(list) ? list : []).slice(0, MAX_FEATURES)) {
    if (!isObj(f)) continue;
    const id = str(f.id, WORD_RE);
    if (id === null) continue; // not a name: skipped, never shown
    const label = FEATURE_NAME.has(id) ? FEATURE_NAME.get(id) : null;
    const on = typeof f.enabled === 'boolean' ? f.enabled : null;
    out.push(el('li', { class: 'ui-set-feature', 'data-feature': id }, [
      el('span', { class: 'ui-set-name' }, label === null ? code(id) : label),
      badge(on),
    ]));
  }
  return out;
}

function reviewers(list) {
  const names = [];
  for (const w of (Array.isArray(list) ? list : []).slice(0, MAX_REVIEWERS)) {
    const id = str(w, WORD_RE);
    if (id !== null) names.push(Object.prototype.hasOwnProperty.call(REVIEWER_NAME, id) ? REVIEWER_NAME[id] : code(id));
  }
  if (!Array.isArray(list)) return unknown();
  if (names.length === 0) return '없음';
  return el('span', {}, names.flatMap((n, i) => (i === 0 ? [n] : [', ', n])));
}

function classesTable(p) {
  const rows = [];
  for (const c of (Array.isArray(p.classes) ? p.classes : []).slice(0, MAX_CLASSES)) {
    if (!isObj(c)) continue;
    const name = str(c.name, CLASS_RE);
    if (name === null) continue;
    const level = str(c.level, LEVEL_RE);
    rows.push(el('tr', { 'data-class': name }, [el('td', {}, code(name)), el('td', {}, level === null ? unknown() : code(level))]));
  }
  const skipped = intIn(p.classes_skipped, 1, 1000000);
  return [
    rows.length === 0
      ? el('p', { class: 'note' }, Array.isArray(p.classes) ? '등급이 따로 정해진 저장소가 없습니다.' : UNKNOWN)
      : el('table', { class: 'ui-set-table' }, [
        el('caption', {}, '저장소 등급'),
        el('thead', {}, el('tr', {}, [el('th', { scope: 'col' }, '등급 이름'), el('th', { scope: 'col' }, '수준')])),
        el('tbody', {}, rows),
      ]),
    skipped === null ? null : el('p', { class: 'note' }, '이름 규칙에 맞지 않아 건너뛴 등급 ' + skipped + '개'),
  ];
}

function featuresCard(p) {
  const lim = isObj(p.limits) ? p.limits : {};
  const timeout = intIn(lim.agent_timeout_seconds, 1, 31536000);
  const conc = intIn(lim.max_concurrent, 1, 100000);
  const commits = intIn(lim.max_commits, 1, 10000000);
  const fetchB = intIn(lim.max_fetch_bytes, 1, 1099511627776);
  const roots = intIn(p.repo_roots, 0, 1000000);
  const level = str(p.default_level, LEVEL_RE);
  const hash = str(p.hash12, HASH12_RE);
  const feats = featureItems(p.features);
  return card('켜진 기능', 'features', [
    feats.length === 0 ? el('p', { class: 'note' }, UNKNOWN) : el('ul', { class: 'ui-set-list', 'aria-label': '기능' }, feats),
    el('dl', { class: ['ui-kv', 'ui-set-kv'] }, [
      ...row('AI 리뷰어', reviewers(p.ai_reviewers)),
      ...row('작업 시간', valueOr(timeout, (v) => '최대 ' + formatDuration(v))),
      ...row('동시 작업', valueOr(conc, (v) => '동시 ' + v + '개')),
      ...row('커밋', valueOr(commits, (v) => '커밋 최대 ' + v + '개')),
      ...row('가져오기', valueOr(fetchB, (v) => '가져오기 최대 ' + formatBytes(v))),
      ...row('기본 등급', valueOr(level, (v) => code(v))),
      ...row('저장소 루트', valueOr(roots, (v) => v + '개')),
      ...row('정책 해시', valueOr(hash, (v) => code(v))),
    ]),
    ...classesTable(p),
  ]);
}

function commandsCard(c) {
  const syntax = el('ul', { class: 'ui-set-list' }, [
    el('li', {}, ['병합 요청에 ', code('/orch review'), ' 댓글을 달면 AI 리뷰를 요청합니다.']),
    el('li', {}, ['병합 요청에 ', code('/orch revise <지시>'), ' 댓글을 달면 수정 작업을 요청합니다.']),
  ]);
  if (!isObj(c)) return card('병합 요청 댓글 명령', 'commands', [syntax, el('p', { class: 'note', role: 'status' }, UNKNOWN)]);
  const lvl = (x) => { const n = intIn(x, 0, 100); return n !== null && MEMBER_LEVEL.has(n) ? MEMBER_LEVEL.get(n) : null; };
  const n = (x, hi) => intIn(x, 0, hi);
  return card('병합 요청 댓글 명령', 'commands', [
    syntax,
    el('dl', { class: ['ui-kv', 'ui-set-kv'] }, [
      ...row('review 허용 사용자', valueOr(n(c.review_authors, 1000000), (v) => v + '명')),
      ...row('revise 허용 사용자', valueOr(n(c.revise_authors, 1000000), (v) => v + '명')),
      ...row('review 최소 권한', valueOr(lvl(c.member_review_min), (v) => (v === '꺼짐' ? v : 'GitLab 구성원 ' + v))),
      ...row('revise 최소 권한', valueOr(lvl(c.member_revise_min), (v) => (v === '꺼짐' ? v : 'GitLab 구성원 ' + v))),
      ...row('시간당 조회', valueOr(n(c.list_per_hour, 100000000), (v) => '시간당 ' + v + '회')),
    ]),
  ]);
}

function urlsCard(w) {
  const pins = isObj(w) ? intIn(w.pins, 0, 1000000) : null;
  return card('웹 주소 고정', 'web-urls', [
    el('dl', { class: ['ui-kv', 'ui-set-kv'] }, row('서버 설정 파일 예비값', valueOr(pins, (v) => v + '개'))),
    el('p', { class: 'note' }, ['제공자별 웹 주소는 ', el('a', { href: '#/connections/providers' }, '연결 > 제공자'), '에서 봅니다.']),
  ]);
}

function buildCard(b) {
  const o = isObj(b) ? b : {};
  const orchd = typeof o.orchd === 'string' && (o.orchd === 'unknown' || BUILD_RE.test(o.orchd)) ? o.orchd : null;
  const gate = str(o.gate, GATE_RE);
  const broker = typeof o.broker === 'string' && (o.broker === 'unknown' || BUILD_RE.test(o.broker)) ? o.broker : null;
  return card('빌드', 'build', [
    el('dl', { class: ['ui-kv', 'ui-set-kv'] }, [
      ...row('orchd', valueOr(orchd, (v) => code(v))),
      ...row('broker', valueOr(broker, (v) => code(v))),
      ...row('gate', valueOr(gate, (v) => code(v))),
    ]),
  ]);
}

// renderSettings renders the 200 answer (any shape is tolerated) into the cards and the two fixed lines.
export function renderSettings(data) {
  const d = isObj(data) ? data : {};
  const brokerDown = d.broker !== 'ok';
  return [
    el('p', { class: ['note', 'ui-set-top'] }, TOP_LINE),
    el('div', { class: 'ui-set-grid' }, [
      featuresCard(isObj(d.policy) ? d.policy : {}),
      commandsCard(brokerDown ? null : d.commands),
      urlsCard(brokerDown ? null : d.web_urls),
      buildCard(d.build),
    ]),
    el('p', { class: ['note', 'ui-set-restart'] }, RESTART_NOTE),
  ];
}

// ---- the 챗봇 card (docs/62 갱신): the runtime master switch of the dashboard chatbot ----

export const CHAT_STATUS_PATH = '/api/v1/chat/status';
export const CHAT_SWITCH_PATH = '/api/v1/chat/switch';
export const CHAT_CONFIRM_TEXT = '켜면 코드와 서버 상태가 AI 서비스(OpenAI)로 전송됩니다. 비밀은 가려서 보냅니다. 켤까요?';
export const CHAT_LOCKED_TEXT = '서버 설정 파일에서 꺼 두어 여기서는 켤 수 없습니다.';
// one fixed sentence per error code (the server's own text is never shown)
export const CHAT_ERROR_TEXT = {
  rate_limited: '스위치를 너무 자주 바꿨습니다. 잠시 후 다시 시도하세요.',
  chat_hard_off: CHAT_LOCKED_TEXT,
  broker_unavailable: 'AI 연결 서비스에 연결할 수 없어 바꾸지 못했습니다.',
  chat_switch_failed: '상태를 저장하지 못해 바꾸지 않았습니다.',
  outcome_unknown: '바뀌었는지 알 수 없습니다. 상태를 다시 읽었으니 확인하세요.',
  bad_request: '요청 형식이 올바르지 않습니다.',
};
export const CHAT_ERROR_FALLBACK = '챗봇 스위치를 바꾸지 못했습니다. 잠시 후 다시 시도하세요.';
const CHAT_TIME_RE = /^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9:.]{8,12}(Z|[+-][0-9]{2}:[0-9]{2})$/;

// parseChatStatus: null (no card) unless this is a server that has the runtime switch (config_locked is a boolean).
export function parseChatStatus(d) {
  if (!isObj(d) || typeof d.enabled !== 'boolean' || typeof d.config_locked !== 'boolean' || typeof d.changed_at !== 'string') return null;
  const changed = CHAT_TIME_RE.test(d.changed_at) && formatTime(d.changed_at) !== '-' ? d.changed_at : '';
  return { enabled: d.config_locked ? false : d.enabled, locked: d.config_locked, changed };
}

export function chatErrorSentence(err) {
  if (isApiError(err) && Object.prototype.hasOwnProperty.call(CHAT_ERROR_TEXT, err.code)) return CHAT_ERROR_TEXT[err.code];
  if (isApiError(err) && err.status === 429) return CHAT_ERROR_TEXT.rate_limited;
  return CHAT_ERROR_FALLBACK;
}

// chatSwitchSection returns {node, load}: node holds the card (empty until a usable status arrives, and empty
// for good on an older server); load(get, post, signal) fetches the status once and wires the buttons.
export function chatSwitchSection() {
  const node = el('div', { class: 'ui-chatsw-host', 'data-chatsw': 'host' });
  const S = { st: null, phase: 'idle', error: '', focus: '' };
  let get = null;
  let post = null;
  let signal = null;
  const aborted = () => !!(signal && signal.aborted);

  function paint() {
    while (node.firstChild) node.removeChild(node.firstChild);
    if (S.st === null) return;
    const st = S.st;
    const busy = S.phase === 'busy';
    const kids = [
      el('h3', { id: 'h-chatsw' }, '챗봇'),
      el('p', { class: 'ui-chatsw-line' }, [
        badge(st.enabled),
        st.changed === '' ? null : el('span', { class: 'ui-chatsw-when', 'data-chatsw': 'when' }, formatTime(st.changed) + ' 에 바뀜'),
      ]),
    ];
    if (st.locked) {
      kids.push(el('p', { class: 'note', 'data-chatsw': 'locked' }, CHAT_LOCKED_TEXT));
    } else if (S.phase === 'confirm' || (busy && !st.enabled)) {
      kids.push(el('div', { class: 'ui-chatsw-confirm', role: 'group', 'aria-label': '챗봇 켜기 확인', 'data-chatsw': 'confirm' }, [
        el('p', {}, CHAT_CONFIRM_TEXT),
        el('div', { class: 'ui-chatsw-actions' }, [
          el('button', { type: 'button', class: ['btn', 'primary'], 'data-chatsw': 'confirm-yes', disabled: busy, on: { click: () => change(true) } }, '켜기 확인'),
          el('button', { type: 'button', class: 'btn', 'data-chatsw': 'confirm-no', disabled: busy, on: { click: () => { S.phase = 'idle'; S.error = ''; S.focus = 'toggle'; paint(); } } }, '취소'),
        ]),
      ]));
    } else {
      kids.push(el('div', { class: 'ui-chatsw-actions' }, el('button', {
        type: 'button', class: 'btn', 'data-chatsw': 'toggle', disabled: busy,
        on: { click: () => { if (st.enabled) change(false); else { S.phase = 'confirm'; S.error = ''; S.focus = 'confirm-yes'; paint(); } } },
      }, st.enabled ? '끄기' : '켜기')));
    }
    if (S.error !== '') kids.push(el('p', { class: ['note', 'err'], role: 'alert', 'data-chatsw': 'error' }, S.error));
    node.append(el('article', { class: ['ui-set-card', 'ui-chatsw'], 'data-card': 'chat', 'aria-labelledby': 'h-chatsw', 'aria-busy': busy ? 'true' : 'false' }, kids));
    if (S.focus !== '') {
      const t = node.querySelector ? node.querySelector('[data-chatsw="' + S.focus + '"]') : null;
      if (t && t.focus) t.focus();
      S.focus = '';
    }
  }

  async function refresh() {
    try {
      const st = parseChatStatus(await get(CHAT_STATUS_PATH));
      if (aborted()) return;
      S.st = st;
    } catch {
      if (aborted()) return;
      // an older server, or a failed read: no card (the rest of the page is unaffected)
      if (S.st === null) return;
    }
    paint();
  }

  async function change(enable) {
    if (S.phase === 'busy') return;
    S.phase = 'busy';
    S.error = '';
    paint();
    let err = null;
    try {
      await post(CHAT_SWITCH_PATH, { enabled: enable });
    } catch (e) {
      err = e;
    }
    if (aborted()) return;
    S.phase = 'idle';
    S.error = err === null ? '' : chatErrorSentence(err);
    S.focus = 'toggle';
    await refresh(); // the card always shows what the server says now
    if (!aborted() && err !== null) { S.error = chatErrorSentence(err); S.focus = 'toggle'; paint(); }
  }

  async function load(g, p, sig) {
    get = g;
    post = p;
    signal = sig || null;
    await refresh();
  }
  return { node, load };
}

// settingsSection returns {node, load}: node is mounted once by the view (it survives the page's repaints),
// load(get, signal, post) fetches and fills it. A 4xx or a non-JSON answer = an older server without this read.
export function settingsSection() {
  const body = el('div', { class: 'ui-set-body', 'data-state': 'loading' }, el('p', { class: 'note' }, '불러오는 중…'));
  const chatsw = chatSwitchSection();
  const node = el('section', { class: ['ui-section', 'ui-set'], 'aria-labelledby': 'h-settings' }, [el('h2', { id: 'h-settings' }, '설정 보기'), body, chatsw.node]);
  const fill = (state, kids) => {
    while (body.firstChild) body.removeChild(body.firstChild);
    body.setAttribute('data-state', state);
    body.append(...kids);
  };
  async function load(get, signal, post) {
    if (typeof post === 'function') chatsw.load(get, post, signal);
    try {
      const data = await get(SETTINGS_PATH);
      if (signal && signal.aborted) return;
      if (!isObj(data)) throw new ApiError(200, 'bad_response', '');
      fill('ok', renderSettings(data));
    } catch (err) {
      if (signal && signal.aborted) return;
      const st = isApiError(err) && typeof err.status === 'number' ? err.status : 0;
      const old = isApiError(err) && ((st >= 400 && st < 500 && st !== 429) || err.code === 'bad_response');
      fill(old ? 'old' : 'error', [el('p', { class: ['note', old ? '' : 'err'].filter(Boolean), role: 'status' }, old ? OLD_SERVER : LOAD_FAILED)]);
    }
  }
  return { node, load };
}
