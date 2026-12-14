// views/home.js: the home (docs/58 phase 2), #/home; the old #/overview and the empty address lead here.
//
// From the top: the page title, 시작하기 (a four-line checklist: 토큰 등록, 제공자 등록, 프로젝트 추가,
// 첫 작업 제출), 해야 할 일 (cards: 승인 대기, 자동 수정이 멈춘 작업, 복구할 수 있는 실패, 토큰 만료 임박·만료, 중단된 생성·연결,
// 진행 중인 작업), then the overview as before (renderOverview: the 작업 N건 중 … sentence, the pipeline with
// its average times and the 상태별 건수 card).
//
// Everything is computed in the browser from read endpoints the console already uses (no new server API):
//   GET /api/v1/overview, /approvals, /tasks, /settings/tokens, /providers, /projects/registry
//     read together on every poll tick (10 s); each one may fail on its own: its line or card says
//     "확인하지 못했습니다" and the rest of the page is drawn. A source that answered once keeps its last
//     answer when a later read fails.
//   GET /api/v1/tasks/{id}/repair
//     only for failed tasks (state "failed"), the newest REPAIR_MAX of them, at most REPAIR_CONCURRENCY at a
//     time, when the home opens and then at most once every REPAIR_EVERY_MS. A failed call skips that task.
// The page shows counts and fixed sentences only: no name, path or text from the server is drawn (a task is
// named by its number, checked with idOf). The 시작하기 open/shut choice lives in this closure only (no
// storage): it is forgotten when the person leaves the screen.

import { el, idOf, renderOverview } from '../render.js';
import { replaceContent } from '../shell.js';
import { skeleton } from '../ui.js';
import { expiringRows, WARN_DAYS_DEFAULT } from '../expiry.js';
import { TOKEN_REF_RE, PLAN_ID_RE } from '../router.js';
import { validOrphan, MAX_ORPHANS } from './projects.js';

export const HOME_POLL_MS = 10000;
export const REPAIR_MAX = 10;
export const REPAIR_CONCURRENCY = 3;
export const REPAIR_EVERY_MS = 60000;

// the reads of one poll tick: [key, path]
export const HOME_SOURCES = [
  ['overview', '/api/v1/overview'],
  ['approvals', '/api/v1/approvals'],
  ['tasks', '/api/v1/tasks'],
  ['tokens', '/api/v1/settings/tokens'],
  ['providers', '/api/v1/providers'],
  ['registry', '/api/v1/projects/registry'],
  ['plans', '/api/v1/plans'], // docs/75: the 멈춘 계획서 card
];

// auto_stop (docs/65): the fixed codes the task list may carry on a FAILED task whose automatic retry stopped
// (the server shows it for 7 days). Anything else is ignored, and no text from the server is drawn.
export const AUTO_STOP_CODES = ['attempts_exhausted', 'rerun_used', 'rate_limited', 'queue_full', 'invalid', 'failed'];

// autoStopRows: the failed tasks with a known auto_stop code.
export function autoStopRows(tasks) {
  return (Array.isArray(tasks) ? tasks : []).filter((t) => isObj(t) && t.state === 'failed' && AUTO_STOP_CODES.includes(t.auto_stop));
}

// task states counted as 진행 중 (waiting for a person, passed-and-done or ended states are not)
export const RUNNING_STATES = ['queued', 'preparing', 'agent_running', 'collecting', 'verifying', 'publishing'];

const isObj = (x) => x !== null && typeof x === 'object' && !Array.isArray(x);

// ---- shapes: each returns the usable rows, or null for an answer of the wrong shape (= not known) ----

function tokensOf(r) { return isObj(r) && Array.isArray(r.tokens) ? r.tokens.filter(isObj).slice(0, 200) : null; }
function providersOf(r) { return isObj(r) && Array.isArray(r.providers) ? r.providers.filter(isObj) : null; }
function projectsOf(r) { return isObj(r) && Array.isArray(r.projects) ? r.projects.filter(isObj) : null; }
function tasksOf(r) { return Array.isArray(r) ? r.filter((t) => isObj(t) && idOf(t.id) !== null) : null; }
function approvalsOf(r) { return Array.isArray(r) ? r.filter((a) => isObj(a) && idOf(a.id) !== null) : null; }

const SHAPES = {
  overview: (r) => (isObj(r) ? r : null),
  approvals: approvalsOf,
  tasks: tasksOf,
  tokens: tokensOf,
  providers: providersOf,
  registry: projectsOf,
  plans: (r) => (isObj(r) && Array.isArray(r.plans) ? r.plans.filter(isObj) : null),
};

// data: the rows of a source that answered with the right shape, else null
function data(src, key) {
  const s = src[key];
  return s && s.ok ? SHAPES[key](s.data) : null;
}
// state of a source: 'loading' (no answer yet) | 'ok' | 'failed' (an error or a wrong shape)
function stateOf(src, key) {
  const s = src[key];
  if (s === undefined) return 'loading';
  return s.ok && SHAPES[key](s.data) !== null ? 'ok' : 'failed';
}

// hasRepository: a project connected to a repository at GitLab/GitHub (a provider, or the older gitlab field)
// whose repository was not deleted by this tool.
export function hasRepository(p) {
  if (!isObj(p) || (typeof p.remote_deleted_at === 'string' && p.remote_deleted_at !== '')) return false;
  if (typeof p.provider === 'string' && p.provider !== '') return true;
  return isObj(p.gitlab) && typeof p.gitlab.project === 'string' && p.gitlab.project !== '';
}

// ---- 시작하기 ----

export const CHECK_STEPS = [
  { key: 'tokens', src: 'tokens', name: '토큰 등록', text: 'GitLab·GitHub 토큰을 이 서버에 등록합니다', href: '#/connections/tokens', go: '토큰 화면으로' },
  { key: 'providers', src: 'providers', name: '제공자 등록', text: '등록한 토큰으로 GitLab·GitHub 연결(제공자)을 만듭니다', href: '#/connections/providers', go: '제공자 화면으로' },
  { key: 'projects', src: 'registry', name: '프로젝트 추가', text: '제공자의 저장소를 이 서버의 프로젝트로 추가합니다', href: '#/projects/add', go: '프로젝트 추가하기' },
  { key: 'tasks', src: 'tasks', name: '첫 작업 제출', text: '프로젝트에 첫 작업을 제출합니다', href: '#/tasks/new', go: '새 작업 만들기' },
];

// checklist: the status of each line, 'done' | 'todo' | 'failed' | 'loading'.
export function checklist(src) {
  const test = {
    tokens: (rows) => rows.length >= 1,
    providers: (rows) => rows.length >= 1,
    projects: (rows) => rows.some(hasRepository),
    tasks: (rows) => rows.length >= 1,
  };
  return CHECK_STEPS.map((s) => {
    const st = stateOf(src, s.src);
    return { ...s, status: st === 'ok' ? (test[s.key](data(src, s.src)) ? 'done' : 'todo') : st };
  });
}

// ---- 해야 할 일 ----

function timeOf(t) {
  const ms = typeof t.updated_at === 'string' ? Date.parse(t.updated_at) : NaN;
  return Number.isFinite(ms) ? ms : -Infinity;
}

// failedIds: the newest REPAIR_MAX failed tasks (by updated_at, then number), as checked id strings.
export function failedIds(tasks) {
  const rows = (tasksOf(tasks) || []).filter((t) => t.state === 'failed');
  rows.sort((a, b) => (timeOf(b) - timeOf(a)) || (Number(idOf(b.id)) - Number(idOf(a.id))));
  return rows.slice(0, REPAIR_MAX).map((t) => idOf(t.id));
}

// checkRepairs asks GET /tasks/{id}/repair for each id, at most REPAIR_CONCURRENCY at a time. The answer is a
// Map id -> available (true only for available === true); a call that fails leaves its id out. It stops
// asking when `signal` is aborted.
export async function checkRepairs(ids, get, signal) {
  const out = new Map();
  const list = (Array.isArray(ids) ? ids : []).map(idOf).filter((x) => x !== null).slice(0, REPAIR_MAX);
  let next = 0;
  const worker = async () => {
    while (next < list.length) {
      if (signal && signal.aborted) return;
      const id = list[next++];
      try {
        const r = await get('/api/v1/tasks/' + id + '/repair', { polling: true });
        out.set(id, isObj(r) && r.available === true);
      } catch {
        // this task is skipped; the others are still asked
      }
    }
  };
  await Promise.all(Array.from({ length: Math.min(REPAIR_CONCURRENCY, list.length) }, worker));
  return out;
}

// oldestId: the smallest checked number of a list of rows ({id}); null when no row has a good number.
export function oldestId(rows) {
  let best = null;
  for (const r of Array.isArray(rows) ? rows : []) {
    const id = r !== null && typeof r === 'object' ? idOf(r.id) : null;
    if (id !== null && (best === null || Number(id) < Number(best))) best = id;
  }
  return best;
}

// urgentRef: the name (checked with TOKEN_REF_RE, so it is safe in an address) of the token that expires first: the
// fewest days left (a negative number, already expired, comes first); the first one listed on a tie. null when none has a good name.
export function urgentRef(rows) {
  let best = null;
  for (const r of Array.isArray(rows) ? rows : []) {
    if (r === null || typeof r !== 'object' || typeof r.ref !== 'string' || !TOKEN_REF_RE.test(r.ref) || !Number.isInteger(r.days_left)) continue;
    if (best === null || r.days_left < best.days_left) best = r;
  }
  return best === null ? null : best.ref;
}

// newestId: the checked number of the most recently updated row (ties and rows without a time: the highest number).
export function newestId(rows) {
  let best = null;
  for (const r of Array.isArray(rows) ? rows : []) {
    const id = r !== null && typeof r === 'object' ? idOf(r.id) : null;
    if (id === null) continue;
    if (best === null || timeOf(r) > timeOf(best.row) || (timeOf(r) === timeOf(best.row) && Number(id) > Number(best.id))) best = { id, row: r };
  }
  return best === null ? null : best.id;
}

// todoCards: the cards with a count above 0, the labels of the cards that could not be checked, and whether
// some card is still being checked. `repairs` is a Map id -> available, or null while not checked yet.
export function todoCards(src, repairs) {
  const cards = [];
  const failed = [];
  let pending = false;
  // `more` is the second link of a card that stands for several items (the list), set only when the main link
  // goes to one item: {href, go}.
  const add = (key, count, text, desc, href, go, more) => { if (count > 0) cards.push({ key, count, text, desc, href, go, more: more || null }); };

  // 승인 대기: the approvals list; when it cannot be read, the overview's count
  const ap = data(src, 'approvals');
  const ov = data(src, 'overview');
  let apN = null;
  if (ap !== null) apN = ap.length;
  else if (ov !== null && Number.isSafeInteger(ov.pending_approvals) && ov.pending_approvals >= 0) apN = ov.pending_approvals;
  if (apN !== null) {
    // the oldest waiting one (smallest checked number); without a readable list the card goes to the list
    const first = ap !== null ? oldestId(ap) : null;
    if (first !== null) add('approvals', apN, '승인 대기 ' + apN + '건', '사람이 승인해야 다음으로 넘어갑니다', '#/approvals/' + first, '승인 #' + first + ' 보기', apN > 1 ? { href: '#/approvals', go: '승인 ' + apN + '건 모두 보기' } : null);
    else add('approvals', apN, '승인 대기 ' + apN + '건', '사람이 승인해야 다음으로 넘어갑니다', '#/approvals', '승인 보기');
  }
  else if (stateOf(src, 'approvals') === 'loading' || stateOf(src, 'overview') === 'loading') pending = true;
  else failed.push('승인 대기');

  // 복구할 수 있는 실패 and 진행 중인 작업: the task list
  const tasks = data(src, 'tasks');
  if (tasks !== null) {
    const ids = failedIds(tasks);
    if (ids.length > 0 && repairs === null) pending = true;
    else if (ids.length > 0) {
      const ok = ids.filter((id) => repairs.get(id) === true); // newest first
      if (ok.length > 0) add('repair', ok.length, '복구할 수 있는 실패 ' + ok.length + '건', '최근 실패한 작업 중 복구 작업을 만들 수 있는 것입니다', '#/tasks/' + ok[0], '작업 #' + ok[0] + ' 보기', ok.length > 1 ? { href: '#/tasks', go: '작업 목록 보기' } : null);
    }
  } else if (stateOf(src, 'tasks') === 'loading') pending = true;
  else failed.push('복구할 수 있는 실패', '진행 중인 작업');

  // 토큰 만료 임박·만료: the same rule as the token and project screens (expiry.js)
  const tokens = data(src, 'tokens');
  if (tokens !== null) {
    const warn = src.tokens.data.warn_days;
    const rows = expiringRows(tokens, warn);
    const n = rows.length;
    const w = Number.isInteger(warn) && warn >= 0 && warn <= 3650 ? warn : WARN_DAYS_DEFAULT;
    // the one that expires first, on the token screen with its row marked; no name is drawn on the card (fixed words)
    const first = urgentRef(rows);
    if (first !== null) add('expiry', n, '토큰 만료 임박·만료 ' + n + '개', w + '일 안에 만료되거나 이미 만료된 토큰입니다', '#/connections/tokens/' + first, '가장 급한 토큰 보기', n > 1 ? { href: '#/connections/tokens', go: '토큰 ' + n + '개 모두 보기' } : null);
    else add('expiry', n, '토큰 만료 임박·만료 ' + n + '개', w + '일 안에 만료되거나 이미 만료된 토큰입니다', '#/connections/tokens', '토큰 보기');
  } else if (stateOf(src, 'tokens') === 'loading') pending = true;
  else failed.push('토큰 만료');

  // 중단된 생성·연결: the orphan records the project screen lists (same check, same cap)
  const reg = data(src, 'registry') !== null ? src.registry.data : null;
  if (reg !== null) {
    const n = (Array.isArray(reg.orphans) ? reg.orphans.filter(validOrphan) : []).slice(0, MAX_ORPHANS).length;
    add('orphans', n, '중단된 생성·연결 ' + n + '건', '만들기·연결이 중간에 멈춰 기록만 남은 것입니다', '#/projects', '프로젝트 보기');
  } else if (stateOf(src, 'registry') === 'loading') pending = true;
  else failed.push('중단된 생성·연결');

  if (tasks !== null) {
    const running = tasks.filter((t) => RUNNING_STATES.includes(t.state));
    const n = running.length;
    // the most recently updated one (then the highest number), by its checked number
    const newest = newestId(running);
    if (newest !== null) add('running', n, '진행 중인 작업 ' + n + '건', '처리 중이거나 차례를 기다리는 작업입니다', '#/tasks/' + newest, '작업 #' + newest + ' 보기', n > 1 ? { href: '#/tasks', go: '진행 중인 작업 ' + n + '건 모두 보기' } : null);
    else add('running', n, '진행 중인 작업 ' + n + '건', '처리 중이거나 차례를 기다리는 작업입니다', '#/tasks', '작업 보기');
  }
  // 자동 수정이 멈춘 작업: failed tasks the list marks with a known auto_stop code (no reason text is drawn)
  if (tasks !== null) {
    const stopped = autoStopRows(tasks);
    const n = stopped.length;
    const newest = newestId(stopped);
    if (newest !== null) add('autostop', n, '자동 수정이 멈춘 작업 ' + n + '건', '자동 수정이 한도에 닿았거나 새 작업을 만들지 못해 사람이 봐야 하는 실패입니다', '#/tasks/' + newest, '작업 #' + newest + ' 보기', n > 1 ? { href: '#/tasks', go: '작업 목록 보기' } : null);
  }
  // 멈춘 계획서 (docs/75): plan chains waiting for a person; only the fixed words and the plan's checked id are drawn
  const plans = data(src, 'plans');
  if (plans !== null) {
    const paused = plans.filter((p) => p.state === 'paused' && typeof p.id === 'string' && PLAN_ID_RE.test(p.id));
    const first = paused.slice().sort((a, b) => (typeof b.updated_at === 'string' ? b.updated_at : '').localeCompare(typeof a.updated_at === 'string' ? a.updated_at : ''))[0];
    if (first) add('plans', paused.length, '멈춘 계획서 ' + paused.length + '건', '체인이 멈춰 사람의 선택을 기다리는 계획서입니다', '#/tasks/plans/' + first.id, '계획서 보기', paused.length > 1 ? { href: '#/tasks/plans', go: '계획서 목록 보기' } : null);
  }
  // the cards keep a fixed order whatever answered first
  const order = ['approvals', 'autostop', 'plans', 'repair', 'expiry', 'orphans', 'running'];
  cards.sort((a, b) => order.indexOf(a.key) - order.indexOf(b.key));
  return { cards, failed, pending };
}

// ---- drawing ----

const STATUS_TEXT = { done: '완료', todo: '아직 안 함', failed: '확인하지 못했습니다', loading: '확인하는 중' };
const STATUS_MARK = { done: '✓', todo: '○', failed: '!', loading: '…' };

// renderChecklist: `ui.open` is the person's choice once all four are done (null: shut).
export function renderChecklist(src, ui, onToggle) {
  const steps = checklist(src);
  if (steps.every((s) => s.status === 'loading')) {
    return el('section', { class: ['ui-section', 'ui-home-start'], 'aria-labelledby': 'h-home-start' }, [
      el('div', { class: 'ui-home-head' }, [el('h2', { id: 'h-home-start' }, '시작하기')]),
      skeleton(4, '시작하기 상태를 확인하는 중…'),
    ]);
  }
  const done = steps.filter((s) => s.status === 'done').length;
  const all = done === steps.length;
  const open = all ? ui.open === true : true;
  const toggle = all
    ? el('button', {
      type: 'button', class: ['btn', 'ui-home-toggle'], 'aria-expanded': open ? 'true' : 'false', 'aria-controls': 'home-steps',
      'data-focus-key': 'home-start-toggle', on: { click: () => onToggle(!open) },
    }, open ? '접기' : '펼치기')
    : null;
  const title = all && !open ? '시작하기를 마쳤습니다' : '시작하기 (' + done + ' / ' + steps.length + ' 완료)';
  return el('section', { class: ['ui-section', 'ui-home-start'], 'aria-labelledby': 'h-home-start', 'data-done': all ? 'all' : String(done) }, [
    el('div', { class: 'ui-home-head' }, [el('h2', { id: 'h-home-start' }, title), toggle]),
    el('ol', { class: 'ui-home-steps', id: 'home-steps', hidden: !open }, steps.map((s) =>
      el('li', { class: 'ui-home-step', 'data-step': s.key, 'data-status': s.status }, [
        el('span', { class: 'ui-home-mark', 'aria-hidden': 'true' }, STATUS_MARK[s.status]),
        el('div', { class: 'ui-home-step-body' }, [
          el('p', { class: 'ui-home-step-name' }, [
            el('strong', {}, s.name),
            el('span', { class: 'ui-home-state' }, STATUS_TEXT[s.status]),
          ]),
          el('p', { class: 'note' }, s.text),
        ]),
        s.status === 'done' || s.status === 'loading' ? null
          : el('a', { class: 'btn', href: s.href, 'data-focus-key': 'home-step-' + s.key }, [s.go, el('span', { class: 'sr' }, ' (' + s.name + ')')]),
      ]))),
  ]);
}

export function renderTodos(src, repairs) {
  const head = el('h2', { id: 'h-home-todo' }, '해야 할 일');
  const sec = (body) => el('section', { class: ['ui-section', 'ui-home-todo'], 'aria-labelledby': 'h-home-todo' }, [head, ...body]);
  const r = todoCards(src, repairs);
  if (r.cards.length === 0 && r.failed.length === 0 && r.pending) return sec([skeleton(3, '해야 할 일을 확인하는 중…')]);
  const body = [];
  if (r.cards.length > 0) {
    body.push(el('ul', { class: 'ui-home-cards' }, r.cards.map((c) =>
      el('li', { class: 'ui-home-card', 'data-card': c.key }, [
        el('span', { class: ['ui-home-num', 'ui-num'], 'aria-hidden': 'true' }, String(c.count)),
        el('div', { class: 'ui-home-card-body' }, [
          el('p', { class: 'ui-home-card-title' }, c.text),
          el('p', { class: 'note' }, c.desc),
        ]),
        el('a', { class: 'btn', href: c.href, 'data-focus-key': 'home-card-' + c.key }, c.go),
        // after the main link: the tab order and the reading order keep "the action" first
        c.more ? el('a', { class: 'ui-home-more', href: c.more.href, 'data-focus-key': 'home-card-' + c.key + '-more' }, c.more.go) : null,
      ]))));
  } else if (r.failed.length === 0 && !r.pending) {
    body.push(el('p', { class: ['note', 'ui-home-empty'], 'data-empty': 'todo' }, '지금 할 일이 없습니다'));
  }
  if (r.failed.length > 0) body.push(el('p', { class: ['note', 'ui-home-failed'], 'data-failed': 'todo' }, '확인하지 못했습니다: ' + r.failed.join(', ')));
  return sec(body);
}

function renderOverviewPart(src) {
  const ov = data(src, 'overview');
  if (ov !== null) return renderOverview(ov);
  const st = stateOf(src, 'overview');
  return el('section', { class: ['panel', 'canvas', 'ui-overview'], 'aria-labelledby': 'h-overview' }, [
    el('div', { class: 'ui-home-ovhead' }, [el('h2', { id: 'h-overview' }, '작업 현황')]),
    st === 'loading' ? skeleton(5, '작업 현황을 불러오는 중…') : el('p', { class: 'note', 'data-failed': 'overview' }, '작업 현황을 불러오지 못했습니다. 다시 시도합니다'),
  ]);
}

// renderHome: the whole page from the sources ({key: {ok, data}} or missing while loading).
export function renderHome(src, repairs, ui, onToggle) {
  return el('div', { class: 'ui-home' }, [
    el('div', { class: ['panel', 'canvas', 'ui-home-top'] }, [
      el('div', { class: 'ui-page-head' }, [
        el('div', {}, [
          el('h1', { id: 'h-home' }, '홈'),
          el('p', { class: 'ui-sub' }, '지금 할 일과 전체 상태를 한눈에 봅니다'),
        ]),
      ]),
      renderChecklist(src, ui, onToggle),
      renderTodos(src, repairs),
    ]),
    renderOverviewPart(src),
  ]);
}

// ---- the view ----

// homeView(ctx, opts): opts.onOverview(ov) after each good overview read (the approvals badge, clearing the
// banner), opts.onOverviewError(err) after a failed one (the banner), opts.now() for the repair throttle.
export function homeView(ctx, opts) {
  opts = opts || {};
  const now = typeof opts.now === 'function' ? opts.now : () => Date.now();
  ctx.setCrumb('홈');
  const src = {};
  const ui = { open: null };
  const rep = { results: null, at: null, busy: false };
  const gone = () => !!(ctx.signal && ctx.signal.aborted);
  let last = '';

  const paint = (force) => {
    const key = JSON.stringify([src, rep.results ? [...rep.results] : null, ui.open]);
    if (!force && key === last) return; // unchanged: no repaint, nothing re-announced
    last = key;
    replaceContent(ctx.root, renderHome(src, rep.results, ui, (open) => { ui.open = open; paint(); }));
  };

  async function repairs() {
    if (rep.busy || data(src, 'tasks') === null) return;
    if (rep.at !== null && now() - rep.at < REPAIR_EVERY_MS) return;
    rep.busy = true;
    rep.at = now();
    try {
      const res = await checkRepairs(failedIds(src.tasks.data), ctx.get, ctx.signal);
      if (gone()) return;
      rep.results = res;
    } finally {
      rep.busy = false;
    }
    paint();
  }

  ctx.root.append(renderHome(src, null, ui, () => {}));
  ctx.poll(async () => {
    const res = await Promise.allSettled(HOME_SOURCES.map(([, path]) => ctx.get(path, { polling: true })));
    if (gone()) return;
    res.forEach((r, i) => {
      const key = HOME_SOURCES[i][0];
      if (r.status === 'fulfilled' && SHAPES[key](r.value) !== null) src[key] = { ok: true, data: r.value };
      else if (!(src[key] && src[key].ok)) src[key] = { ok: false }; // a later failure keeps the last good answer
    });
    const ov = res[0];
    if (ov.status === 'fulfilled' && SHAPES.overview(ov.value) !== null && typeof opts.onOverview === 'function') opts.onOverview(ov.value);
    paint();
    await repairs();
    if (gone()) return;
    if (ov.status === 'rejected') {
      if (typeof opts.onOverviewError === 'function') opts.onOverviewError(ov.reason);
      throw ov.reason; // poll backs off, as the overview always did
    }
  }, HOME_POLL_MS);
}
