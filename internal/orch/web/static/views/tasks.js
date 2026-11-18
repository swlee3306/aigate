// tasks.js: the task list (#/tasks). A table of tasks from GET /api/v1/tasks,
// a state filter, 20 rows a page (docs/51 D-9), live updates through
// ctx.poll. Every server string is shown as sanitized text; ids become
// hrefs/routes only after ID_RE validation.

import { el, inline, sanitize, stateChip, idOf, formatTime, errorPane, STATE_LABELS } from '../render.js';
import { registerView } from '../router.js';
import { replaceContent } from '../shell.js';
import { paginate, renderPager, skeleton, openTextDialog, PAGE_SIZE } from '../ui.js';

const POLL_MS = 10000;
const ALL = 'all';
const OTHER = '?';
const has = (o, k) => Object.prototype.hasOwnProperty.call(o, k);

// A cell offers "전체 보기" (the whole value in a dialog) when its text is
// longer than what its column shows: the request column clamps to two lines
// (about 80 Korean characters at 1024px), the repository column to one line
// of monospace (about 24 characters at 1024px). The page has no layout in the
// tests, so these lengths decide; a value at or under them is never cut.
export const REQUEST_FULL_AT = 80;
export const REPO_FULL_AT = 24;
const REQUEST_CELL_MAX = 240; // the cell never holds more than this (the dialog has the rest)

// navigate is the only place the hash is written. It refuses anything that
// is not a validated numeric id.
export function taskHash(id) {
  const ok = idOf(id);
  return ok ? '#/tasks/' + ok : null;
}

function defaultNavigate(hash) {
  globalThis.location.hash = hash;
}

// The page and the filter live in the hash query (#/tasks?page=2&state=failed)
// so a reload or the back button keeps them. pushState changes the address
// without a hashchange, so the view is not rebuilt (app.js routes on
// hashchange); going back fires hashchange and the view reads it again.
function defaultSetQuery(hash) {
  const h = globalThis.history;
  const loc = globalThis.location;
  if (loc && loc.hash === hash) return; // the same address twice would make Back look broken
  if (h && typeof h.pushState === 'function') h.pushState(null, '', hash);
}

// parseTasksQuery reads {page, filter} from a #/tasks hash. page is a whole
// number from 1 (anything else: 1; past the last page the list shows the
// last); state is a known state name or "other" (anything else: all).
export function parseTasksQuery(hash) {
  const out = { page: 1, filter: ALL };
  if (typeof hash !== 'string') return out;
  const q = hash.indexOf('?');
  if (q < 0) return out;
  const params = new URLSearchParams(hash.slice(q + 1));
  const p = params.get('page');
  if (p !== null && /^[1-9][0-9]{0,3}$/.test(p)) out.page = Number(p);
  const s = params.get('state');
  if (s === 'other') out.filter = OTHER;
  else if (s !== null && has(STATE_LABELS, s)) out.filter = s;
  return out;
}

// tasksQueryHash is the address for {page, filter}; defaults are left out.
export function tasksQueryHash(q) {
  q = q || {};
  const parts = [];
  if (q.filter === OTHER) parts.push('state=other');
  else if (typeof q.filter === 'string' && has(STATE_LABELS, q.filter)) parts.push('state=' + q.filter);
  if (Number.isSafeInteger(q.page) && q.page > 1) parts.push('page=' + q.page);
  return '#/tasks' + (parts.length ? '?' + parts.join('&') : '');
}

// stateKey: known states keep their name; anything else (including hostile
// text) falls into the single "기타" bucket '?'.
function stateKey(t) {
  return t && typeof t.state === 'string' && has(STATE_LABELS, t.state) ? t.state : OTHER;
}

// shortTime fits the 96px column (D-4): HH:MM for today, MM-DD before. The
// full time is the title.
export function shortTime(iso, now) {
  const full = formatTime(iso);
  if (full === '-') return full;
  const d = new Date(iso);
  const n = now instanceof Date ? now : new Date();
  const today = d.getFullYear() === n.getFullYear() && d.getMonth() === n.getMonth() && d.getDate() === n.getDate();
  return today ? full.slice(6) : full.slice(0, 5);
}

// fullCell: the text of a cut cell as a button that opens the whole value.
function fullCell(shown, full, title, code, key) {
  return el('button', {
    type: 'button', class: 'ui-cellbtn', 'aria-haspopup': 'dialog', 'data-focus-key': key,
    on: { click: (ev) => openTextDialog({ title, text: full, code, returnFocusTo: ev && ev.currentTarget }) },
  }, el('span', { class: code ? 'ui-code' : 'ui-clamp-2' }, shown));
}

function headRow() {
  return el('tr', {}, [
    el('th', { scope: 'col', class: 'ui-col-id' }, '번호'),
    el('th', { scope: 'col', class: 'ui-col-state' }, '상태'),
    el('th', { scope: 'col', class: 'ui-col-repo' }, '저장소'),
    el('th', { scope: 'col', class: 'ui-col-req' }, '요청'),
    el('th', { scope: 'col', class: ['ui-col-meta', 'hide-m'] }, '갱신'),
  ]);
}

function row(t, opts) {
  const id = idOf(t.id);
  const label = id ? '#' + id : '#?';
  const idCell = id
    ? el('button', {
      type: 'button', class: 'rowbtn mono', 'aria-pressed': opts.selectedId === id ? 'true' : 'false',
      'aria-label': '작업 ' + id + ' 열기', 'data-focus-key': 'row-' + id,
      on: { click: () => opts.onPick && opts.onPick(id) },
    }, label)
    : el('span', { class: 'mono' }, label);
  const key = id || 'x';
  const repoFull = sanitize(t.repo);
  const repo = repoFull.length > REPO_FULL_AT
    ? fullCell(inline(t.repo, 120), repoFull, '저장소 경로', true, 'repo-' + key)
    : el('span', { class: 'ui-code' }, repoFull);
  const reqFull = sanitize(t.prompt, { keepNewline: true, keepTab: true });
  const reqShown = inline(t.prompt, REQUEST_CELL_MAX);
  const req = reqFull.length > REQUEST_FULL_AT || reqFull.includes('\n')
    ? fullCell(reqShown, reqFull, '요청 전체', false, 'req-' + key)
    : el('span', { class: 'ui-clamp-2' }, reqShown);
  // data-label names the column: on a phone each row becomes a card (style.css .ttable)
  return el('tr', { 'data-task': id || '' }, [
    el('td', { class: 'ui-col-id', 'data-label': '번호' }, idCell),
    el('td', { class: 'ui-col-state', 'data-label': '상태' }, stateChip(t.state)),
    el('td', { class: 'ui-col-repo', 'data-label': '저장소' }, repo),
    el('td', { class: 'ui-col-req', 'data-label': '요청' }, req),
    el('td', { class: ['ui-col-meta', 'hide-m'], 'data-label': '갱신' },
      el('span', { class: 'ui-time', title: formatTime(t.updated_at) }, shortTime(t.updated_at, opts.now))),
  ]);
}

// renderTasks renders the list. opts: {filter, page, selectedId, loading,
// enter (first paint: rows rise in), now, onFilter(state), onPage(n),
// onPick(id)}; unknown shapes are tolerated (non-array -> empty).
export function renderTasks(tasks, opts) {
  opts = opts || {};
  // docs/58: the 새 작업 button lives here (the menu item is gone)
  const head = (sub) => el('div', { class: 'ui-page-head' }, [
    el('div', {}, [
      el('h1', { id: 'h-tasks' }, '작업'),
      el('p', { class: 'ui-sub' }, sub),
    ]),
    el('div', { class: 'ui-actions' }, [el('a', { class: ['btn', 'primary'], href: '#/tasks/new', 'data-focus-key': 'new-task' }, '새 작업')]),
  ]);
  if (opts.loading) {
    return el('div', { class: ['panel', 'canvas', 'ui-list-page'] }, [
      head('불러오는 중…'),
      skeleton(6, '작업 목록을 불러오는 중'),
    ]);
  }
  const all = Array.isArray(tasks) ? tasks.filter((t) => t && typeof t === 'object') : [];
  const filter = opts.filter || ALL;
  const counts = new Map();
  for (const t of all) counts.set(stateKey(t), (counts.get(stateKey(t)) || 0) + 1);
  const rows = filter === ALL ? all : all.filter((t) => stateKey(t) === filter);
  const pg = paginate(rows, opts.page, PAGE_SIZE);

  const chips = [[ALL, '전체', all.length],
    ...Object.keys(STATE_LABELS).filter((s) => counts.has(s)).map((s) => [s, STATE_LABELS[s], counts.get(s)])];
  if (counts.has(OTHER)) chips.push([OTHER, '기타', counts.get(OTHER)]);
  const filters = el('div', { class: 'ui-toolbar', role: 'group', 'aria-label': '상태로 거르기' }, chips.map(([key, label, n]) =>
    el('button', {
      type: 'button', class: 'btn', 'aria-pressed': filter === key ? 'true' : 'false',
      'data-focus-key': 'f-' + (key === ALL ? 'all' : key === OTHER ? 'other' : key),
      on: { click: () => opts.onFilter && opts.onFilter(key) },
    }, label + ' ' + n)));

  const empty = all.length === 0 ? '작업이 없습니다'
    : rows.length === 0 ? '이 상태의 작업이 없습니다' : null;
  const table = el('div', { class: 'tscroll' }, [
    el('table', { class: ['ttable', 'ui-table'] }, [
      el('caption', { class: 'sr' }, '작업 목록'),
      el('thead', {}, [headRow()]),
      el('tbody', { class: opts.enter ? 'ui-enter' : null }, pg.items.map((t) => row(t, opts))),
    ]),
  ]);

  return el('div', { class: ['panel', 'canvas', 'ui-list-page'] }, [
    head(all.length === 0 ? '제출된 작업이 아직 없습니다.' : '최근 ' + all.length + '건(최대 200건)'),
    filters,
    empty ? el('p', { class: 'note', role: 'status' }, empty) : null,
    rows.length ? table : null,
    rows.length ? renderPager({ ...pg, onPage: (n) => opts.onPage && opts.onPage(n) }) : null,
  ]);
}

// tasksView is the view function; ctx.navigate and ctx.setQuery may be
// injected (tests).
export function tasksView(ctx) {
  ctx.setCrumb('작업');
  const navigate = ctx.navigate || defaultNavigate;
  const setQuery = ctx.setQuery || defaultSetQuery;
  const q = parseTasksQuery(globalThis.location && globalThis.location.hash);
  const st = { filter: q.filter, page: q.page, selected: null, data: null, loaded: false, painted: false };
  const remember = () => setQuery(tasksQueryHash({ page: st.page, filter: st.filter }));
  const paint = () => {
    // rows rise in on the first paint only; a poll or a click repaints in place (D-6)
    const enter = !st.painted;
    st.painted = true;
    replaceContent(ctx.root, renderTasks(st.data, {
      filter: st.filter, page: st.page, selectedId: st.selected, enter,
      onFilter: (f) => { st.filter = f; st.page = 1; remember(); paint(); },
      onPage: (n) => { st.page = n; remember(); paint(); },
      onPick: (id) => {
        const hash = taskHash(id);
        if (!hash) return;
        st.selected = id;
        paint();
        navigate(hash);
      },
    }));
  };
  ctx.root.append(renderTasks(null, { loading: true }));
  let last = '';
  ctx.poll(async () => {
    try {
      const data = await ctx.get('/api/v1/tasks', { polling: true });
      if (ctx.signal && ctx.signal.aborted) return;
      const key = JSON.stringify(data);
      if (st.loaded && key === last) return;
      last = key;
      st.data = data;
      st.loaded = true;
      paint(); // st.page is kept: new data never moves the reader to another page (D-9)
    } catch (err) {
      if (!(ctx.signal && ctx.signal.aborted) && !st.loaded) replaceContent(ctx.root, errorPane(err));
      throw err; // poll backs off and the live pill shows the failure
    }
  }, POLL_MS);
}

registerView('tasks', tasksView);
