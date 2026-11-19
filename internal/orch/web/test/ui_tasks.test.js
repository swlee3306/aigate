// ui_tasks.test.js: docs/51 phase 2 (impl/ui-tasks): the task list (hash
// query, 20 rows a page that a live update never moves, skeleton, one chip
// shape for every state, cut cells that open the whole text in a dialog) and
// the task detail (cancel asks in a dialog, timestamps never wrap, one left
// edge).
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { findAll, allElements } from './dom-stub.js';
import { fakeCtx, doc } from './fake-ctx.js';

const src = (n) => readFileSync(new URL('../static/' + n, import.meta.url), 'utf8');
const fx = (n) => JSON.parse(readFileSync(new URL('./fixtures/' + n, import.meta.url), 'utf8'));
const L = await import('../static/views/tasks.js');
const T = await import('../static/views/task.js');
const ui = await import('../static/ui.js');
const { renderTasks, tasksView, parseTasksQuery, tasksQueryHash, shortTime, REQUEST_FULL_AT, REPO_FULL_AT } = L;

const cls = (e) => (e.getAttribute('class') || '').split(/\s+/).filter(Boolean);
const byCls = (root, c) => findAll(root, (e) => cls(e).includes(c));
const text = (n) => n.textContent;
const buttons = (root) => findAll(root, (e) => e.tagName === 'BUTTON');
const btn = (root, label) => buttons(root).find((b) => text(b) === label);
const click = (node) => { for (const fn of node.listeners.click || []) fn({ currentTarget: node, target: node, preventDefault() {} }); };
const dialogs = () => doc.body.children.filter((c) => cls(c).includes('ui-dialog-backdrop'));
const closeAll = () => { for (const d of dialogs()) { const x = byCls(d, 'ui-dialog-x')[0]; click(x); } };
const bodyRows = (root) => findAll(root, (e) => e.tagName === 'TR' && e.parentNode.tagName === 'TBODY');
const ids = (root) => bodyRows(root).map((tr) => tr.getAttribute('data-task'));
const HOSTILE = '<img src=x onerror=alert(1)>';
const noHostile = (root) => {
  for (const e of allElements(root)) assert.ok(!['IMG', 'SCRIPT', 'SVG', 'IFRAME', 'STYLE'].includes(e.tagName), 'element ' + e.tagName + ' from data');
};

// 45 tasks, newest first: ids 45..1; every third failed
const many = (n, extra) => Array.from({ length: n }, (_, i) => ({
  id: n - i, state: (n - i) % 3 === 0 ? 'failed' : 'done', repo: '/srv/repos/proj', prompt: 'task ' + (n - i),
  updated_at: '2026-11-09T10:03:00Z', attempts: 1, ...(extra || {}),
}));

// ---- hash query ----

test('TestTasksQueryParseAndFallbacks', () => {
  assert.deepEqual(parseTasksQuery('#/tasks'), { page: 1, filter: 'all', project: '', q: '' }); // docs/58 phase 4: the project and the search are part of the query
  assert.deepEqual(parseTasksQuery('#/tasks?page=2&state=failed'), { page: 2, filter: 'failed', project: '', q: '' });
  assert.deepEqual(parseTasksQuery('#/tasks?state=other'), { page: 1, filter: '?', project: '', q: '' });
  assert.deepEqual(parseTasksQuery('#/tasks?state=needs_approval&page=12'), { page: 12, filter: 'needs_approval', project: '', q: '' });
  for (const bad of ['0', '-1', '1.5', '2e3', 'abc', '', ' 2', '02', '99999', '2&page=3x']) {
    assert.equal(parseTasksQuery('#/tasks?page=' + bad).page, bad === '2&page=3x' ? 2 : 1, 'page ' + bad);
  }
  for (const bad of ['FAILED', '?', 'all', '<img>', 'constructor', '__proto__', 'toString', '']) {
    assert.equal(parseTasksQuery('#/tasks?state=' + encodeURIComponent(bad)).filter, 'all', 'state ' + bad);
  }
  for (const h of [null, undefined, 7, {}, '', '#/tasks?']) assert.deepEqual(parseTasksQuery(h), { page: 1, filter: 'all', project: '', q: '' });
});

test('TestTasksQuerySerialize', () => {
  assert.equal(tasksQueryHash({ page: 1, filter: 'all' }), '#/tasks');
  assert.equal(tasksQueryHash({ page: 2, filter: 'all' }), '#/tasks?page=2');
  assert.equal(tasksQueryHash({ page: 2, filter: 'failed' }), '#/tasks?state=failed&page=2');
  assert.equal(tasksQueryHash({ page: 1, filter: '?' }), '#/tasks?state=other');
  // anything else is left out, never written into the address
  assert.equal(tasksQueryHash({ page: 0, filter: '<img>' }), '#/tasks');
  assert.equal(tasksQueryHash({ page: '3', filter: 'constructor' }), '#/tasks');
  assert.equal(tasksQueryHash(null), '#/tasks');
  // round trip
  for (const q of [{ page: 3, filter: 'done' }, { page: 1, filter: '?' }, { page: 7, filter: 'all' }]) {
    assert.deepEqual(parseTasksQuery(tasksQueryHash(q)), { ...q, project: '', q: '' });
  }
});

// ---- pagination ----

test('TestTasksPaginationSlices', () => {
  const tasks = many(45);
  const p1 = renderTasks(tasks, {});
  assert.equal(bodyRows(p1).length, 20);
  assert.equal(ids(p1)[0], '45');
  assert.equal(text(byCls(p1, 'ui-pager-count')[0]), '1–20 / 총 45건');
  const p3 = renderTasks(tasks, { page: 3 });
  assert.deepEqual(ids(p3), ['5', '4', '3', '2', '1']);
  assert.equal(text(byCls(p3, 'ui-pager-count')[0]), '41–45 / 총 45건');
  assert.equal(findAll(p3, (e) => e.getAttribute('aria-current') === 'page').map(text)[0], '3');
  // past the end: the last page
  assert.deepEqual(ids(renderTasks(tasks, { page: 99 })), ids(p3));
  // the filter applies before the page: 15 failed tasks fit one page
  const f = renderTasks(tasks, { filter: 'failed', page: 2 });
  assert.equal(bodyRows(f).length, 15);
  assert.equal(text(byCls(f, 'ui-pager-count')[0]), '1–15 / 총 15건');
  // the pager asks for a page
  let asked = null;
  const r = renderTasks(tasks, { page: 1, onPage: (n) => { asked = n; } });
  click(findAll(r, (e) => e.getAttribute('aria-label') === '2쪽')[0]);
  assert.equal(asked, 2);
});

test('TestTasksPageStableAcrossLiveUpdate', async () => {
  let data = many(45);
  const ctx = fakeCtx({ '/api/v1/tasks': () => structuredClone(data) });
  const queries = [];
  ctx.setQuery = (h) => queries.push(h);
  globalThis.location.hash = '#/tasks?page=2';
  tasksView(ctx);
  // first: skeleton rows while the request is out
  assert.ok(byCls(ctx.root, 'ui-skel').length >= 3, 'skeleton while loading');
  assert.equal(findAll(ctx.root, (e) => e.getAttribute('aria-busy') === 'true').length, 1);
  assert.equal(findAll(ctx.root, (e) => e.tagName === 'H1').length, 1);
  await ctx.settle();
  assert.equal(byCls(ctx.root, 'ui-skel').length, 0);
  assert.equal(ids(ctx.root)[0], '25', 'page 2 from the address');
  const tbody = () => findAll(ctx.root, (e) => e.tagName === 'TBODY')[0];
  assert.ok(cls(tbody()).includes('ui-enter'), 'rows rise in on the first paint');
  // a live update with three new tasks: still page 2, no second entrance
  data = [...many(3, { state: 'queued' }).map((t) => ({ ...t, id: 100 + t.id })), ...data];
  ctx.pollers[0].pause(); ctx.pollers[0].resume();
  await ctx.settle();
  assert.equal(text(byCls(ctx.root, 'ui-pager-count')[0]), '21–40 / 총 48건', 'same page, new total');
  assert.ok(!cls(tbody()).includes('ui-enter'), 'no entrance animation on a live update');
  assert.deepEqual(queries, [], 'a live update does not touch the address');
  // a page click writes the address and keeps the filter
  click(findAll(ctx.root, (e) => e.getAttribute('aria-label') === '3쪽')[0]);
  assert.deepEqual(queries, ['#/tasks?page=3']);
  assert.equal(text(byCls(ctx.root, 'ui-pager-count')[0]), '41–48 / 총 48건');
  assert.ok(!cls(tbody()).includes('ui-enter'));
  // a filter change goes back to page 1
  click(findAll(ctx.root, (e) => e.getAttribute('data-focus-key') === 'f-failed')[0]);
  assert.equal(queries.pop(), '#/tasks?state=failed');
  assert.equal(text(byCls(ctx.root, 'ui-pager-count')[0]), '1–15 / 총 15건');
  assert.equal(findAll(ctx.root, (e) => e.getAttribute('data-focus-key') === 'f-failed')[0].getAttribute('aria-pressed'), 'true');
  ctx.leave();
});

test('TestTasksAddressFilterAndBadValues', async () => {
  const ctx = fakeCtx({ '/api/v1/tasks': many(45) });
  ctx.setQuery = () => {};
  globalThis.location.hash = '#/tasks?state=failed&page=1';
  tasksView(ctx);
  await ctx.settle();
  assert.equal(bodyRows(ctx.root).length, 15);
  ctx.leave();
  const c2 = fakeCtx({ '/api/v1/tasks': many(45) });
  globalThis.location.hash = '#/tasks?state=%3Cimg%3E&page=-4';
  tasksView(c2);
  await c2.settle();
  assert.equal(ids(c2.root)[0], '45', 'bad values: page 1, all states');
  assert.equal(findAll(c2.root, (e) => e.getAttribute('data-focus-key') === 'f-all')[0].getAttribute('aria-pressed'), 'true');
  c2.leave();
});

// ---- cells ----

test('TestTasksStateCellsShareOneChipShape', () => {
  const states = ['queued', 'preparing', 'agent_running', 'needs_approval', 'passed', 'done', 'failed', 'cancelled', 'error', HOSTILE, '', null];
  const root = renderTasks(states.map((state, i) => ({ id: i + 1, state })), {});
  const cells = findAll(root, (e) => e.tagName === 'TD' && e.getAttribute('data-label') === '상태');
  assert.equal(cells.length, states.length);
  for (const td of cells) {
    assert.ok(cls(td).includes('ui-col-state'));
    assert.equal(td.children.length, 1, 'one child');
    const chip = td.children[0];
    assert.equal(chip.tagName, 'SPAN');
    assert.equal(cls(chip)[0], 'chip');
    assert.equal(cls(chip).length, 2, 'chip + one color class');
    assert.match(cls(chip)[1], /^c-(idle|run|wait|done|fail)$/);
  }
  // the labels and colors are the ones from before
  assert.deepEqual(cells.slice(0, 9).map(text), ['대기', '준비', '에이전트', '승인 대기', '통과', '완료', '실패', '취소', '오류']);
  assert.deepEqual(cells.slice(0, 9).map((td) => cls(td.children[0])[1]), ['c-idle', 'c-run', 'c-run', 'c-wait', 'c-done', 'c-done', 'c-fail', 'c-idle', 'c-fail']);
  // the table has fixed column roles
  const ths = findAll(root, (e) => e.tagName === 'TH');
  assert.deepEqual(ths.map((th) => cls(th)[0]), ['ui-col-id', 'ui-col-state', 'ui-col-repo', 'ui-col-req', 'ui-col-meta']);
});

test('TestTasksTimesNeverWrap', () => {
  const root = renderTasks([{ id: 1, state: 'done', updated_at: '2026-11-09T10:03:00Z' }, { id: 2, state: 'done', updated_at: 'garbage' }], {});
  const times = byCls(root, 'ui-time');
  assert.equal(times.length, 2);
  assert.equal(times[0].parentNode.getAttribute('data-label'), '갱신');
  assert.ok(cls(times[0].parentNode).includes('ui-col-meta'));
  assert.match(times[0].getAttribute('title'), /^11-09 \d\d:03$/, 'the full time is the title');
  assert.equal(text(times[1]), '-');
  // the short form fits the 96px column: HH:MM today, MM-DD before
  const now = new Date(2026, 10, 9, 23, 0);
  assert.equal(shortTime(new Date(2026, 10, 9, 8, 5).toISOString(), now), '08:05');
  assert.equal(shortTime(new Date(2026, 10, 8, 8, 5).toISOString(), now), '11-08');
  assert.equal(shortTime('x', now), '-');
  const css = src('style.css');
  assert.match(css, /\.ui-time, \.ui-num \{[^}]*white-space:\s*nowrap/);
});

test('TestTasksCutCellsOpenTheWholeTextAsText', () => {
  closeAll();
  const longReq = 'A'.repeat(REQUEST_FULL_AT) + ' ' + HOSTILE + '\nsecond line';
  const longRepo = '/home/orch/repos/' + 'x'.repeat(REPO_FULL_AT) + HOSTILE;
  const root = renderTasks([
    { id: 1, state: 'done', repo: longRepo, prompt: longReq },
    { id: 2, state: 'done', repo: '/srv/repos/p', prompt: '짧은 요청' },
  ], {});
  noHostile(root);
  // short values are plain text, no button
  const [r1, r2] = bodyRows(root);
  assert.equal(byCls(r2, 'ui-cellbtn').length, 0);
  assert.ok(byCls(r2, 'ui-clamp-2').length === 1 && byCls(r2, 'ui-code').length === 1);
  // long ones: a quiet button around the clamped text
  const [repoBtn, reqBtn] = byCls(r1, 'ui-cellbtn');
  assert.equal(repoBtn.getAttribute('aria-haspopup'), 'dialog');
  assert.ok(cls(repoBtn.children[0]).includes('ui-code'), 'one line, ellipsis');
  assert.ok(cls(reqBtn.children[0]).includes('ui-clamp-2'), 'two lines, ellipsis');
  assert.ok(!text(reqBtn).includes('\n'), 'the cell shows newlines as a symbol');
  // the request dialog: title, the whole text as ONE text node, copy, close
  click(reqBtn);
  assert.equal(dialogs().length, 1);
  const d = dialogs()[0];
  noHostile(d);
  assert.match(text(byCls(d, 'ui-dialog-title')[0]), /요청 전체/);
  const box = byCls(d, 'ui-fulltext')[0];
  assert.equal(text(box), longReq, 'the whole request, newline kept, markup literal');
  assert.ok(box.childNodes.length === 1 && box.childNodes[0].nodeType === 3, 'a text node');
  assert.ok(btn(d, '복사'));
  click(btn(d, '닫기'));
  assert.equal(dialogs().length, 0);
  // the repository dialog is code (monospace, wraps anywhere)
  click(repoBtn);
  const d2 = dialogs()[0];
  const box2 = byCls(d2, 'ui-fulltext')[0];
  assert.ok(cls(box2).includes('ui-code-wrap'));
  assert.equal(text(box2), longRepo);
  closeAll();
  // the hostile list from views.test.js: nothing but text, everywhere
  const evil = renderTasks([HOSTILE, '</script><script>alert(1)</script>', 'a\u0000b\u001b[31m‮x'].map((h, i) => ({ id: 200 + i, state: h, repo: h.repeat(4), prompt: h.repeat(8) })), {});
  noHostile(evil);
  for (const e of allElements(evil)) assert.doesNotMatch(e.className, /alert|onerror|script/i);
  for (const b of byCls(evil, 'ui-cellbtn')) { click(b); noHostile(dialogs()[0]); closeAll(); }
  assert.doesNotMatch(text(evil), /[\u0000-\u0008\u000b-\u001f‪-‮]/);
});

test('TestCopyTextFallback', async () => {
  const had = Object.getOwnPropertyDescriptor(globalThis, 'navigator');
  const set = (v) => Object.defineProperty(globalThis, 'navigator', { value: v, configurable: true, writable: true });
  try {
    const got = [];
    set({ clipboard: { writeText: async (t) => { got.push(t); } } });
    assert.equal(await ui.copyText('a<b>', null), true);
    assert.deepEqual(got, ['a<b>']);
    set({ clipboard: { writeText: async () => { throw new Error('denied'); } } });
    assert.equal(await ui.copyText('x', null), false, 'refused: false, no throw');
    set({});
    assert.equal(await ui.copyText('x', null), false, 'no clipboard: false, no throw');
    // the dialog says what happened, as text
    const d = ui.openTextDialog({ title: 't', text: 'abc' });
    click(btn(d.dialog, '복사'));
    await new Promise((r) => setTimeout(r, 0));
    assert.match(text(byCls(d.dialog, 'ui-copy-status')[0]), /복사하지 못했습니다/);
    d.close();
  } finally {
    if (had) Object.defineProperty(globalThis, 'navigator', had); else delete globalThis.navigator;
  }
  // very long text is capped in the dialog
  const big = ui.openTextDialog({ title: 't', text: 'z'.repeat(ui.FULLTEXT_MAX + 50) });
  assert.equal(text(byCls(big.dialog, 'ui-fulltext')[0]).length, ui.FULLTEXT_MAX);
  assert.match(text(big.dialog), /처음 20000자까지만/);
  big.close();
});

// ---- task detail ----

test('TestTaskDetailLayoutClasses', () => {
  const data = fx('events.json');
  const root = T.renderTask(data, {});
  assert.ok(cls(root).includes('ui-split'), 'the two-column grid');
  const main = root.children[0];
  assert.ok(cls(main).includes('ui-detail'));
  const head = main.children[0];
  assert.ok(cls(head).includes('ui-page-head'));
  assert.equal(findAll(head, (e) => e.tagName === 'H1').length, 1);
  assert.equal(byCls(head, 'chip').length, 1, 'state chip in the title');
  assert.match(text(byCls(head, 'ui-sub')[0]), /\/srv\/repos\/proj · main/);
  // one action row: the danger action last
  const row = byCls(main, 'ui-actions')[0];
  assert.ok(row);
  const last = row.children[row.children.length - 1];
  assert.equal(text(last), '작업 취소');
  assert.ok(cls(last).includes('ui-danger'));
  // the bars list has no browser indent; durations do not wrap
  const bars = byCls(main, 'bars')[0];
  assert.ok(cls(bars).includes('ui-list'));
  for (const r of byCls(bars, 'bar-r')) assert.equal(byCls(r, 'ui-num').length, 1);
  // sections, side card with the 96px label grid
  assert.ok(byCls(main, 'ui-section').length >= 3);
  const side = root.children[1];
  assert.equal(cls(side.children[0])[0], 'ui-section');
  assert.equal(text(side.children[0].children[0]), '정보');
  assert.ok(byCls(side, 'ui-kv').length === 2, '정보 and 검증 시간 요약');
  // the step log: label + note left, time right and never wrapping
  const steps = findAll(side, (e) => e.tagName === 'OL')[0];
  for (const li of steps.children) {
    assert.ok(cls(li.children[0]).includes('ui-step'));
    assert.ok(cls(li.children[1]).includes('ui-time'), 'timestamps carry the no-wrap class');
  }
  const css = src('style.css');
  const block = css.slice(css.indexOf('/* ---- docs/51 phase 2'));
  assert.match(block, /\.rows li > \.ui-time \{ flex: none; \}/);
  assert.match(block, /\.ui-list \{ list-style: none; margin: 0; padding: 0; \}/);
  assert.match(block, /\.ws\.ui-split \{ gap: var\(--sp-4\); \}/);
  assert.match(block, /@media \(max-width: 760px\) \{[^]*?\.ttable\.ui-table tr \{ display: grid;/, 'phones keep the card list');
});

test('TestTaskCancelDialogClosesOnLeave', async () => {
  closeAll();
  const running = fx('events-running.json');
  const ctx = fakeCtx({ '/api/v1/tasks/41/events': running, '/api/v1/approvals': [] }, { params: ['41'] });
  T.taskView(ctx);
  await ctx.settle();
  click(btn(ctx.root, '작업 취소'));
  assert.equal(dialogs().length, 1);
  const d = dialogs()[0];
  assert.equal(text(byCls(d, 'ui-dialog-title')[0]), '이 작업을 취소할까요?');
  assert.equal(findAll(byCls(d, 'ui-dialog-body')[0], (e) => e.tagName === 'P').length, 1, 'one sentence');
  // a second click on the opener does not stack another dialog
  click(btn(ctx.root, '작업 취소'));
  assert.equal(dialogs().length, 1);
  ctx.leave();
  assert.equal(dialogs().length, 0, 'leaving the page closes it');
  assert.equal(ctx.posts.length, 0);
});
