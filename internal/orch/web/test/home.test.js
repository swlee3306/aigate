// home.test.js: docs/58 phase 2, the home (#/home, old #/overview): the route alias and the nav item, the
// 시작하기 checklist, the 해야 할 일 cards, the repair checks (at most 10 failed tasks, 3 at a time, every 60 s),
// failure tolerance of every source, hostile strings, no storage, the loading skeleton and the CSS block.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync, readdirSync } from 'node:fs';
import { findAll } from './dom-stub.js';
import { fakeCtx, apiError } from './fake-ctx.js';

const H = await import('../static/views/home.js');
const { parseRoute, canonicalHash, HOME_HASH, navItem } = await import('../static/router.js');

const STATIC = new URL('../static/', import.meta.url);
const read = (rel) => readFileSync(new URL(rel, STATIC), 'utf8');
const cls = (e) => (e.getAttribute('class') || '').split(/\s+/);
const byCls = (root, c) => findAll(root, (e) => cls(e).includes(c));
const byData = (root, k, v) => findAll(root, (e) => e.getAttribute('data-' + k) === v);
const text = (n) => (n ? n.textContent : '');
const click = (b) => { for (const f of b.listeners.click || []) f({ preventDefault() {} }); };

// ---- fixtures ----------------------------------------------------------------------------------

const HOSTILE = '<img src=x onerror=alert(1)> ‮evil';
const OV = { total: 5, by_state: { done: 2, failed: 2, queued: 1 }, pending_approvals: 2, stage_avg: { queued: 0.2, agent_running: 25 }, todo: [{ text: HOSTILE }] };
const task = (id, state, at) => ({ id, repo: HOSTILE, base: 'main', prompt: HOSTILE, state, updated_at: at || '2026-11-09T10:00:00Z' });
const TOKENS = { tokens: [{ ref: HOSTILE, kind: 'gitlab', days_left: 3 }, { ref: 'old', kind: 'github', days_left: -2 }, { ref: 'fine', kind: 'openai', days_left: 200 }, { ref: 'nodate', kind: 'gitlab' }], warn_days: 14 };
const PROVIDERS = { providers: [{ id: 'gl', kind: 'gitlab', base_url: 'https://x', token_ref: HOSTILE }] };
const ORPHAN = { provider: 'gl', project: 'team/half', project_id: null, step: 'deploy_key', at: '2026-11-09T10:00:00Z' };
const REGISTRY = { projects: [{ id: 'billing', path: '/srv/b', kind: 'registered', provider: 'gl', gitlab: { project: 'team/b', project_id: 7 } }], orphans: [ORPHAN, { provider: HOSTILE }], providers: [] };
const APPROVALS = [{ id: 9, task_id: 38, status: 'pending', reason: HOSTILE }, { id: 10, task_id: 38, status: 'pending' }];

function routes(over) {
  return {
    '/api/v1/overview': OV,
    '/api/v1/approvals': APPROVALS,
    '/api/v1/tasks': [task(51, 'failed', '2026-11-09T12:00:00Z'), task(50, 'failed', '2026-11-09T11:00:00Z'), task(49, 'agent_running'), task(48, 'queued'), task(47, 'done'), task(46, 'needs_approval')],
    '/api/v1/settings/tokens': TOKENS,
    '/api/v1/providers': PROVIDERS,
    '/api/v1/projects/registry': REGISTRY,
    '/api/v1/plans': { enabled: true, plans: [] },
    '/api/v1/tasks/51/repair': { available: true, code: '' },
    '/api/v1/tasks/50/repair': { available: false, code: 'not_failed_base' },
    ...(over || {}),
  };
}
const fail = (status) => () => { throw apiError(status || 500, 'internal_error', HOSTILE); };
const ok = (data) => ({ ok: true, data });

async function mount(over, opts) {
  const ctx = fakeCtx(routes(over));
  const seen = { ov: [], err: [] };
  H.homeView(ctx, { onOverview: (o) => seen.ov.push(o), onOverviewError: (e) => seen.err.push(e), ...(opts || {}) });
  await ctx.settle();
  ctx.seen = seen;
  return ctx;
}
const card = (root, k) => byData(root, 'card', k)[0];
const step = (root, k) => byData(root, 'step', k)[0];
const link = (n) => findAll(n, (e) => e.tagName === 'A')[0];

// ---- route and nav ------------------------------------------------------------------------------

test('TestHomeRouteAndOverviewAlias', () => {
  for (const h of ['', '#', '#/', '#/home', '#/home/', '#/overview', '#/overview/', undefined]) assert.deepEqual(parseRoute(h), { name: 'home', params: [] }, String(h));
  assert.equal(HOME_HASH, '#/home');
  // the address is rewritten to #/home for the old and empty ones, left alone when canonical or another route
  for (const h of ['', '#', '#/', '#/overview', '#/overview/', '#/home/', '#/overview?x=1']) assert.equal(canonicalHash(h), '#/home', h);
  for (const h of ['#/home', '#/tasks', '#/overview/x', '#main', '#/nope']) assert.equal(canonicalHash(h), null, h);
  // app.js: show() rewrites with history.replaceState (back never lands on the old address), enter() goes to the home
  const app = read('app.js');
  assert.match(app, /const canon = state\.session !== null \? canonicalHash\(location\.hash\) : null;\s*if \(canon\) history\.replaceState\(null, '', canon\);\s*state\.hash = location\.hash;/);
  assert.match(app, /history\.replaceState\(null, '', HOME_HASH\)/);
  assert.match(app, /parseRoute\(location\.hash\) \|\| \{ name: 'home', params: \[\] \}/);
  assert.match(app, /registerView\('home', \(ctx\) => homeView\(ctx,/);
  assert.ok(!app.includes("registerView('overview'"), 'no second view under the old name');
});

test('TestHomeNavItemAndHighlight', () => {
  const html = read('index.html');
  assert.match(html, /<a class="nav" href="#\/home" data-nav="home"><svg[^>]*>[^]*?<\/svg><span class="lb">홈<\/span><\/a>/);
  assert.ok(!html.includes('data-nav="overview"') && !html.includes('>개요<'));
  // the highlight: both addresses are the view `home`, whose menu item is data-nav="home"
  assert.equal(navItem(parseRoute('#/overview').name), 'home');
  assert.equal(navItem(parseRoute('#/home').name), 'home');
  assert.match(read('app.js'), /a\.getAttribute\('data-nav'\) === item/);
  // no link inside the console points at the old address or the old name
  const files = [...readdirSync(STATIC).filter((n) => n.endsWith('.js') || n.endsWith('.html')), ...readdirSync(new URL('views/', STATIC)).map((n) => 'views/' + n)];
  for (const f of files) {
    if (f === 'router.js') continue; // the alias itself
    const s = read(f);
    assert.ok(!s.includes("'#/overview'") && !s.includes('"#/overview"') && !s.includes('← 개요'), f);
  }
  assert.match(read('guard.js'), /env\.current\(\) \|\| '#\/home'/);
});

// ---- 시작하기 ----------------------------------------------------------------------------------

test('TestChecklistEveryCombination', () => {
  const yes = {
    tokens: ok({ tokens: [{ ref: 'a' }] }), providers: ok({ providers: [{ id: 'gl' }] }),
    registry: ok({ projects: [{ id: 'p', provider: 'gl' }] }), tasks: ok([task(1, 'done')]),
  };
  const no = { tokens: ok({ tokens: [] }), providers: ok({ providers: [] }), registry: ok({ projects: [{ id: 'local', provider: null, gitlab: null }] }), tasks: ok([]) };
  const keys = ['tokens', 'providers', 'registry', 'tasks'];
  const steps = ['tokens', 'providers', 'projects', 'tasks'];
  const hrefs = { tokens: '#/connections/tokens', providers: '#/connections/providers', projects: '#/projects/add', tasks: '#/tasks/new' }; // docs/58 phase 4: 프로젝트 추가 is the wizard
  for (let m = 0; m < 16; m++) {
    const src = {};
    keys.forEach((k, i) => { src[k] = (m >> i) & 1 ? yes[k] : no[k]; });
    const st = H.checklist(src);
    const n = st.filter((s) => s.status === 'done').length;
    steps.forEach((k, i) => assert.equal(st[i].status, (m >> i) & 1 ? 'done' : 'todo', m + ' ' + k));
    const root = H.renderChecklist(src, { open: null }, () => {});
    if (n === 4) {
      assert.equal(text(findAll(root, (e) => e.tagName === 'H2')[0]), '시작하기를 마쳤습니다');
      continue;
    }
    assert.equal(text(findAll(root, (e) => e.tagName === 'H2')[0]), '시작하기 (' + n + ' / 4 완료)', String(m));
    assert.equal(byCls(root, 'ui-home-toggle').length, 0, 'no toggle before all four are done');
    for (const k of steps) {
      const li = step(root, k);
      const a = link(li);
      // a mark with words, not colour only
      assert.ok(text(li).includes(li.getAttribute('data-status') === 'done' ? '완료' : '아직 안 함'), k);
      if (li.getAttribute('data-status') === 'done') assert.equal(a, undefined, k + ': no button once done');
      else assert.equal(a.getAttribute('href'), hrefs[k], k);
    }
  }
});

test('TestChecklistProjectNeedsARepository', () => {
  const st = (projects) => H.checklist({ registry: ok({ projects }) })[2].status;
  assert.equal(st([]), 'todo');
  assert.equal(st([{ id: 'a', provider: null, gitlab: null }]), 'todo', 'a server folder only');
  assert.equal(st([{ id: 'a', provider: 'gl', remote_deleted_at: '2026-11-13T01:02:03Z', gitlab: null }]), 'todo', 'its repository was deleted');
  assert.equal(st([{ id: 'a', provider: 'gh' }]), 'done');
  assert.equal(st([{ id: 'a', provider: null, gitlab: { project: 'team/docs', project_id: null } }]), 'done', 'an older row with the gitlab field');
  assert.equal(H.hasRepository(null), false);
});

test('TestChecklistCollapseAndExpandStaysWhileOpen', async () => {
  const ctx = await mount({
    '/api/v1/settings/tokens': { tokens: [{ ref: 'a', days_left: 300 }], warn_days: 14 },
    '/api/v1/approvals': [], '/api/v1/overview': { ...OV, pending_approvals: 0 },
  });
  const sec = () => byCls(ctx.root, 'ui-home-start')[0];
  const toggle = () => byCls(ctx.root, 'ui-home-toggle')[0];
  const list = () => byCls(ctx.root, 'ui-home-steps')[0];
  assert.equal(text(findAll(sec(), (e) => e.tagName === 'H2')[0]), '시작하기를 마쳤습니다');
  assert.equal(toggle().getAttribute('aria-expanded'), 'false');
  assert.equal(text(toggle()), '펼치기');
  assert.equal(toggle().getAttribute('aria-controls'), 'home-steps');
  assert.equal(list().getAttribute('id'), 'home-steps');
  assert.ok(list().hasAttribute('hidden'), 'one line when all four are done');
  click(toggle());
  assert.equal(toggle().getAttribute('aria-expanded'), 'true');
  assert.equal(text(toggle()), '접기');
  assert.ok(!list().hasAttribute('hidden'));
  assert.equal(text(findAll(sec(), (e) => e.tagName === 'H2')[0]), '시작하기 (4 / 4 완료)');
  // the choice survives a poll repaint while the screen is open
  ctx.pollers[0].pause(); ctx.pollers[0].resume();
  await ctx.settle();
  assert.equal(toggle().getAttribute('aria-expanded'), 'true');
  click(toggle());
  assert.ok(list().hasAttribute('hidden'));
  ctx.leave();
  // a new visit starts shut again: nothing was stored
  const again = await mount({ '/api/v1/settings/tokens': { tokens: [{ ref: 'a', days_left: 300 }], warn_days: 14 } });
  assert.equal(byCls(again.root, 'ui-home-toggle')[0].getAttribute('aria-expanded'), 'false');
  again.leave();
});

test('TestHomeUsesNoStorage', async () => {
  const src = read('views/home.js');
  assert.doesNotMatch(src, /localStorage|sessionStorage|indexedDB|document\.cookie/);
  const trap = new Proxy({}, { get() { throw new Error('storage touched'); } });
  const saved = [globalThis.localStorage, globalThis.sessionStorage];
  globalThis.localStorage = trap; globalThis.sessionStorage = trap;
  try {
    const ctx = await mount();
    click(byCls(ctx.root, 'ui-home-toggle')[0] || { listeners: {} });
    ctx.leave();
  } finally {
    [globalThis.localStorage, globalThis.sessionStorage] = saved;
  }
});

// ---- 해야 할 일 ----------------------------------------------------------------------------------

test('TestTodoCardsCountsAndLinks', async () => {
  const ctx = await mount();
  const want = {
    approvals: ['2', '승인 대기 2건', '#/approvals/9'], // the oldest waiting one (9 before 10), not the list
    repair: ['1', '복구할 수 있는 실패 1건', '#/tasks/51'],
    expiry: ['2', '토큰 만료 임박·만료 2개', '#/connections/tokens/old'], // the one that expires first
    orphans: ['1', '중단된 생성·연결 1건', '#/projects'],
    running: ['2', '진행 중인 작업 2건', '#/tasks/49'], // the newest running task (49 and 48 share a time: the higher number)
  };
  assert.deepEqual(byCls(ctx.root, 'ui-home-card').map((c) => c.getAttribute('data-card')), Object.keys(want), 'fixed order');
  for (const [k, [n, t, href]] of Object.entries(want)) {
    const c = card(ctx.root, k);
    assert.equal(text(byCls(c, 'ui-home-num')[0]), n, k);
    assert.equal(byCls(c, 'ui-home-num')[0].getAttribute('aria-hidden'), 'true', 'the number is said in the line');
    assert.equal(text(byCls(c, 'ui-home-card-title')[0]), t, k);
    assert.equal(link(c).getAttribute('href'), href, k);
    assert.ok(cls(link(c)).includes('btn'), k);
  }
  assert.equal(text(link(card(ctx.root, 'repair'))), '작업 #51 보기');
  // a card that stands for several items names the one it opens and keeps a second link to the whole list
  assert.equal(text(link(card(ctx.root, 'approvals'))), '승인 #9 보기');
  assert.equal(text(link(card(ctx.root, 'running'))), '작업 #49 보기');
  const more = (k) => byCls(card(ctx.root, k), 'ui-home-more')[0];
  assert.equal(more('approvals').getAttribute('href'), '#/approvals');
  assert.equal(text(more('approvals')), '승인 2건 모두 보기');
  assert.equal(more('running').getAttribute('href'), '#/tasks');
  assert.equal(text(more('running')), '진행 중인 작업 2건 모두 보기');
  assert.equal(more('repair'), undefined, 'one repairable failure: the main link is the whole answer');
  assert.equal(text(link(card(ctx.root, 'expiry'))), '가장 급한 토큰 보기');
  assert.equal(more('expiry').getAttribute('href'), '#/connections/tokens');
  assert.equal(text(more('expiry')), '토큰 2개 모두 보기');
  assert.equal(more('orphans'), undefined);
  assert.equal(byData(ctx.root, 'empty', 'todo').length, 0);
  // the old 사람이 볼 것 bar is gone; the approvals card replaces it
  assert.equal(byCls(ctx.root, 'todo').length, 0);
  assert.ok(!text(ctx.root).includes('사람이 볼 것'));
  ctx.leave();
});

test('TestTodoZeroCountCardsHiddenAndEmptySentence', async () => {
  const ctx = await mount({
    '/api/v1/approvals': [],
    '/api/v1/overview': { ...OV, pending_approvals: 0 },
    '/api/v1/tasks': [task(5, 'done'), task(6, 'cancelled'), task(7, 'needs_approval')],
    '/api/v1/settings/tokens': { tokens: [{ ref: 'a', days_left: 100 }], warn_days: 14 },
    '/api/v1/projects/registry': { projects: [], orphans: [] },
  });
  assert.equal(byCls(ctx.root, 'ui-home-card').length, 0);
  const empty = byData(ctx.root, 'empty', 'todo');
  assert.equal(empty.length, 1);
  assert.equal(text(empty[0]), '지금 할 일이 없습니다');
  assert.ok(!ctx.calls.some((c) => /\/repair$/.test(c)), 'no failed task: no repair call');
  // one card above zero: only that one shows
  const { cards } = H.todoCards({ tasks: ok([task(1, 'verifying')]), approvals: ok([]), tokens: ok({ tokens: [] }), registry: ok({ projects: [], orphans: [] }) }, new Map());
  assert.deepEqual(cards.map((c) => [c.key, c.count]), [['running', 1]]);
  ctx.leave();
});

test('TestTodoCountRules', () => {
  const base = { tasks: ok([]), approvals: ok([]), tokens: ok({ tokens: [] }), registry: ok({ projects: [], orphans: [] }) };
  const count = (over, rep) => Object.fromEntries(H.todoCards({ ...base, ...over }, rep === undefined ? new Map() : rep).cards.map((c) => [c.key, c.count]));
  // approvals: rows with a valid id; the overview count stands in when the list cannot be read
  assert.deepEqual(count({ approvals: ok([{ id: 1 }, { id: 'x' }, null, { id: 2 }]) }), { approvals: 2 });
  assert.deepEqual(count({ approvals: { ok: false }, overview: ok({ pending_approvals: 3 }) }), { approvals: 3 });
  // expiry: the expiry.js rule (days_left <= warn_days, past included, no date never), with the server's warn_days
  assert.deepEqual(count({ tokens: ok({ tokens: [{ days_left: 30 }, { days_left: 31 }, { days_left: -1 }, {}], warn_days: 30 }) }), { expiry: 2 });
  assert.deepEqual(count({ tokens: ok({ tokens: [{ days_left: 14 }, { days_left: 15 }], warn_days: 'x' }) }), { expiry: 1 }, 'default 14');
  // orphans: the project screen's own check (validOrphan), capped like that screen (50)
  assert.deepEqual(count({ registry: ok({ projects: [], orphans: [ORPHAN, { provider: 'gl' }, 'x'] }) }), { orphans: 1 });
  assert.deepEqual(count({ registry: ok({ projects: [], orphans: Array.from({ length: 70 }, () => ORPHAN) }) }), { orphans: 50 });
  // running: these states only
  const states = ['queued', 'preparing', 'agent_running', 'collecting', 'verifying', 'publishing', 'needs_approval', 'passed', 'done', 'failed', 'error', 'cancelled'];
  assert.deepEqual(count({ tasks: ok(states.map((s, i) => task(i + 1, s))) }, new Map()), { running: 6 });
  // repair: only failed ones the check said available, newest first for the link
  const rep = new Map([['3', true], ['2', false], ['1', true]]);
  const r = H.todoCards({ ...base, tasks: ok([task(1, 'failed', '2026-11-09T09:00:00Z'), task(2, 'failed', '2026-11-09T10:00:00Z'), task(3, 'failed', '2026-11-09T11:00:00Z')]) }, rep);
  assert.deepEqual(r.cards.map((c) => [c.key, c.count, c.href]), [['repair', 2, '#/tasks/3']]);
  // a repair answer for a task that is no longer failed is not counted
  assert.deepEqual(count({ tasks: ok([task(3, 'queued')]) }, rep), { running: 1 });
  // failed tasks not checked yet: pending, no card yet
  const p = H.todoCards({ ...base, tasks: ok([task(1, 'failed')]) }, null);
  assert.equal(p.pending, true);
  assert.equal(p.cards.length, 0);
});

// ---- repair checks ------------------------------------------------------------------------------

test('TestRepairChecksNewestTenThreeAtATimeAndSkipFailures', async () => {
  const tasks = [];
  for (let i = 1; i <= 15; i++) tasks.push(task(100 + i, 'failed', '2026-11-09T' + String(i).padStart(2, '0') + ':00:00Z'));
  tasks.push(task(200, 'error'), task(201, 'done'), task(202, 'queued'), { id: '../x', state: 'failed' }, { id: HOSTILE, state: 'failed' });
  const ids = H.failedIds(tasks);
  assert.deepEqual(ids, ['115', '114', '113', '112', '111', '110', '109', '108', '107', '106'], 'the newest 10 failed, checked ids only');
  let inflight = 0, max = 0;
  const asked = [];
  const get = async (path) => {
    asked.push(path);
    inflight++; max = Math.max(max, inflight);
    await new Promise((r) => setTimeout(r, 2));
    inflight--;
    if (path === '/api/v1/tasks/112/repair') throw apiError(500, 'internal_error', 'x');
    return { available: Number(path.split('/')[4]) % 2 === 1 };
  };
  const res = await H.checkRepairs(ids, get);
  assert.ok(max <= 3 && max >= 2, 'at most 3 at a time: ' + max);
  assert.equal(asked.length, 10);
  for (const p of asked) assert.match(p, /^\/api\/v1\/tasks\/1(0[6-9]|1[0-5])\/repair$/);
  assert.equal(res.has('112'), false, 'a failed call skips that task only');
  assert.equal(res.size, 9);
  assert.deepEqual([...res].filter(([, v]) => v).map(([k]) => k).sort(), ['107', '109', '111', '113', '115']);
  // an aborted page stops asking
  const ctl = new AbortController();
  ctl.abort();
  const none = [];
  await H.checkRepairs(ids, async (p) => { none.push(p); return {}; }, ctl.signal);
  assert.deepEqual(none, []);
});

test('TestRepairNeverAskedForOtherTasksAndToleratesErrors', async () => {
  const ctx = await mount({
    '/api/v1/tasks': [task(51, 'failed', '2026-11-09T12:00:00Z'), task(50, 'failed', '2026-11-09T11:00:00Z'), task(52, 'error'), task(53, 'done'), task(54, 'queued')],
    '/api/v1/tasks/50/repair': fail(500),
  });
  const asked = ctx.calls.filter((c) => c.endsWith('/repair')).sort();
  assert.deepEqual(asked, ['/api/v1/tasks/50/repair', '/api/v1/tasks/51/repair']);
  assert.equal(text(byCls(card(ctx.root, 'repair'), 'ui-home-num')[0]), '1');
  ctx.leave();
});

test('TestRepairChecksAtMostEverySixtySeconds', async () => {
  let t = 1_000_000;
  const ctx = await mount({}, { now: () => t });
  const reps = () => ctx.calls.filter((c) => c.endsWith('/repair')).length;
  const reads = () => ctx.calls.filter((c) => c === '/api/v1/tasks').length;
  assert.equal(reps(), 2, 'asked when the home opens');
  assert.equal(reads(), 1);
  const tick = async () => { ctx.pollers[0].pause(); ctx.pollers[0].resume(); await ctx.settle(); };
  t += 10_000; await tick();
  t += 30_000; await tick();
  assert.equal(reads(), 3, 'the cheap reads go on every tick');
  assert.equal(reps(), 2, 'no repair check within 60 seconds');
  t += 20_001; await tick();
  assert.equal(reps(), 4, 'asked again after 60 seconds');
  // the poll runs every 10 s
  assert.deepEqual(ctx.pollMs, [H.HOME_POLL_MS]);
  assert.equal(H.HOME_POLL_MS, 10000);
  assert.equal(H.REPAIR_EVERY_MS, 60000);
  ctx.leave();
});

// ---- failures, hostile strings, loading ---------------------------------------------------------

test('TestEverySourceMayFailAlone', async () => {
  const lines = { '/api/v1/settings/tokens': 'tokens', '/api/v1/providers': 'providers', '/api/v1/projects/registry': 'projects', '/api/v1/tasks': 'tasks' };
  for (const [, path] of H.HOME_SOURCES) {
    for (const bad of [fail(500), 'not the right shape']) {
      const ctx = await mount({ [path]: bad });
      const s = text(ctx.root);
      assert.equal(findAll(ctx.root, (e) => e.tagName === 'H1').length, 1, path);
      // the checklist line of that source says so; the others are still decided
      for (const [p, k] of Object.entries(lines)) {
        const li = step(ctx.root, k);
        assert.ok(li, path + ' ' + k);
        assert.equal(li.getAttribute('data-status'), p === path ? 'failed' : 'done', path + ' -> ' + k);
        if (p === path) assert.ok(text(li).includes('확인하지 못했습니다'));
      }
      if (path === '/api/v1/overview') {
        assert.equal(byData(ctx.root, 'failed', 'overview').length, 1);
        assert.equal(byCls(ctx.root, 'tree').length, 0);
        assert.ok(card(ctx.root, 'approvals'), 'the approvals card still comes from the list');
      } else {
        // the old overview content is still there
        assert.equal(byCls(ctx.root, 'tree').length, 1, path);
        assert.ok(s.includes('작업 5건 중 2건 완료, 2건 실패.'), path);
        assert.ok(byCls(ctx.root, 'insp').length === 1 && s.includes('상태별 건수'), path);
      }
      if (path !== '/api/v1/overview' && path !== '/api/v1/providers') {
        assert.equal(byData(ctx.root, 'failed', 'todo').length, path === '/api/v1/approvals' || path === '/api/v1/plans' ? 0 : 1, path + ': the cards that could not be checked are named (the plans card is optional and says nothing when its read fails)');
      }
      ctx.leave();
    }
  }
});

test('TestOverviewFailureKeepsOldBehaviour', async () => {
  const ctx = await mount({ '/api/v1/overview': fail(503) });
  assert.equal(ctx.seen.err.length, 1, 'the banner is told');
  assert.equal(ctx.seen.ov.length, 0);
  assert.equal(ctx.pollers[0].failures, 1, 'the tick failed: poll backs off');
  ctx.leave();
  // every new read fails: the overview part is still drawn
  const all = await mount({
    '/api/v1/approvals': fail(), '/api/v1/tasks': fail(), '/api/v1/settings/tokens': fail(), '/api/v1/providers': fail(), '/api/v1/projects/registry': fail(),
  });
  assert.equal(byCls(all.root, 'tree').length, 1);
  assert.equal(all.seen.ov.length, 1);
  assert.ok(text(byCls(card(all.root, 'approvals'), 'ui-home-card-title')[0]) === '승인 대기 2건', 'from the overview count');
  assert.equal(text(byData(all.root, 'failed', 'todo')[0]), '확인하지 못했습니다: 복구할 수 있는 실패, 진행 중인 작업, 토큰 만료, 중단된 생성·연결');
  assert.equal(byData(all.root, 'empty', 'todo').length, 0, 'no "nothing to do" when something could not be checked');
  all.leave();
});

test('TestLaterFailureKeepsLastGoodAnswer', async () => {
  let down = false;
  const ctx = await mount({ '/api/v1/settings/tokens': () => { if (down) throw apiError(500, 'x', 'x'); return TOKENS; } });
  assert.ok(card(ctx.root, 'expiry'));
  down = true;
  ctx.pollers[0].pause(); ctx.pollers[0].resume();
  await ctx.settle();
  assert.ok(card(ctx.root, 'expiry'), 'still shown');
  assert.equal(step(ctx.root, 'tokens').getAttribute('data-status'), 'done');
  ctx.leave();
});

test('TestHomeHostileStringsStayText', async () => {
  const ctx = await mount({ '/api/v1/overview': { ...OV, by_state: { done: 1 } } });
  const s = text(ctx.root);
  assert.equal(findAll(ctx.root, (e) => !['MAIN', 'DIV', 'SECTION', 'ASIDE', 'H1', 'H2', 'P', 'SPAN', 'STRONG', 'OL', 'UL', 'LI', 'A', 'BUTTON'].includes(e.tagName)).length, 0);
  assert.ok(!s.includes('onerror') && !s.includes('‮'), 'no server text is drawn: counts and fixed words only');
  // every link goes to a fixed route or a checked task number
  for (const a of findAll(ctx.root, (e) => e.tagName === 'A')) assert.match(a.getAttribute('href'), /^#\/(approvals(\/\d+)?|tasks(\/\d+|\/new)?|connections\/(tokens(\/[a-z][a-z0-9-]{0,39})?|providers)|projects)$/);
  ctx.leave();
});

test('TestHomeSkeletonWhileLoading', async () => {
  const ctx = fakeCtx(routes());
  const hold = new Promise(() => {}); // nothing answers
  ctx.get = () => hold;
  H.homeView(ctx, {});
  const sk = byCls(ctx.root, 'ui-skel-group');
  assert.equal(sk.length, 3, 'checklist, cards and overview');
  for (const g of sk) assert.equal(g.getAttribute('aria-busy'), 'true');
  assert.equal(findAll(ctx.root, (e) => e.tagName === 'H1')[0].textContent, '홈');
  assert.equal(text(byCls(ctx.root, 'ui-sub')[0]), '지금 할 일과 전체 상태를 한눈에 봅니다');
  assert.equal(byData(ctx.root, 'empty', 'todo').length, 0);
  ctx.leave();
});

test('TestHomeOrderAndNoRepaintWhenUnchanged', async () => {
  const ctx = await mount();
  const top = byCls(ctx.root, 'ui-home-top')[0];
  const parts = top.children.map((c) => cls(c).find((x) => x.startsWith('ui-')));
  assert.deepEqual(parts, ['ui-page-head', 'ui-section', 'ui-section']);
  assert.ok(cls(top.children[1]).includes('ui-home-start') && cls(top.children[2]).includes('ui-home-todo'), '시작하기, then 해야 할 일');
  assert.ok(cls(byCls(ctx.root, 'ui-home')[0].children[1]).includes('ui-split'), 'the overview below');
  const before = ctx.root.children[0];
  ctx.pollers[0].pause(); ctx.pollers[0].resume();
  await ctx.settle();
  assert.equal(ctx.root.children[0], before, 'unchanged answers: the page is not rebuilt');
  ctx.leave();
});

// ---- CSS ---------------------------------------------------------------------------------------

test('TestHomeCssBlock', () => {
  const css = read('style.css');
  const at = css.indexOf('/* ---- phase 10: home ---- */');
  const end = css.indexOf('/* ---- end phase 10 ---- */');
  assert.ok(at > css.indexOf('/* ---- end phase 9 ---- */') && end > at, 'after phase 9');
  assert.equal(css.indexOf('/* ---- phase', at + 1), -1, 'the last block');
  const block = css.slice(at, end).replace(/\/\*[^]*?\*\//g, '');
  assert.doesNotMatch(block, /#[0-9a-fA-F]{3,8}\b|rgba?\(|hsla?\(/, 'colour tokens only');
  assert.deepEqual([...new Set([...block.matchAll(/(\d+)px/g)].map((m) => m[0]))].sort(), ['240px', '24px', '44px', '760px']);
  assert.doesNotMatch(block, /animation|transition|@keyframes/, 'no movement: nothing for reduced motion to switch off');
  assert.doesNotMatch(block, /outline:\s*(none|0)/);
  // every class it styles is the home's own (ui-home-), used by the page, and not styled before this block
  const src = read('views/home.js');
  const own = [...new Set([...block.matchAll(/\.(ui-home[a-z-]*)/g)].map((m) => m[1]))];
  assert.ok(own.length >= 15);
  for (const c of own) {
    assert.ok(src.includes("'" + c + "'") || read('render.js').includes("'" + c + "'"), c);
    assert.ok(!css.slice(0, at).includes('.' + c), c + ' collides with an older rule');
  }
  assert.doesNotMatch(src, /style:\s*['"{]|setAttribute\('style'|\.style\./, 'no inline style (CSP)');
});


// ---- cards open the item itself, not only the category ----------------------------------------------

test('TestTodoApprovalCardOpensTheOldestApproval', async () => {
  // one waiting approval: its page, and no second link
  let ctx = await mount({ '/api/v1/approvals': [{ id: 12, task_id: 3, status: 'pending' }] });
  assert.equal(link(card(ctx.root, 'approvals')).getAttribute('href'), '#/approvals/12');
  assert.equal(text(link(card(ctx.root, 'approvals'))), '승인 #12 보기');
  assert.equal(byCls(card(ctx.root, 'approvals'), 'ui-home-more').length, 0);
  ctx.leave();
  // several, in any order: the smallest checked number; a bad number is skipped (never put into an address)
  ctx = await mount({ '/api/v1/approvals': [{ id: 30 }, { id: '../x' }, { id: 11 }, { id: -4 }, { id: 20 }] });
  assert.equal(link(card(ctx.root, 'approvals')).getAttribute('href'), '#/approvals/11');
  assert.equal(byCls(card(ctx.root, 'approvals'), 'ui-home-more')[0].getAttribute('href'), '#/approvals');
  ctx.leave();
  // rows without a good number are dropped when the list is read, so nothing hostile can reach an address:
  // with none left there is no card at all (as before this change)
  ctx = await mount({ '/api/v1/approvals': [{ id: HOSTILE }, { id: null }] });
  assert.equal(card(ctx.root, 'approvals'), undefined);
  ctx.leave();
  // the list cannot be read: the overview's count, and the list (there is no number to open)
  ctx = await mount({ '/api/v1/approvals': fail(500) });
  assert.equal(link(card(ctx.root, 'approvals')).getAttribute('href'), '#/approvals');
  assert.equal(text(byCls(card(ctx.root, 'approvals'), 'ui-home-card-title')[0]), '승인 대기 2건');
  ctx.leave();
});

test('TestTodoRunningCardOpensTheNewestRunningTask', async () => {
  const run = (id, state, at) => task(id, state, at);
  let ctx = await mount({ '/api/v1/tasks': [run(61, 'agent_running', '2026-11-09T09:00:00Z'), run(62, 'queued', '2026-11-09T12:00:00Z'), run(63, 'done', '2026-11-09T13:00:00Z')] });
  // 62 was updated last among the running ones (63 is done and does not count)
  assert.equal(link(card(ctx.root, 'running')).getAttribute('href'), '#/tasks/62');
  assert.equal(text(link(card(ctx.root, 'running'))), '작업 #62 보기');
  assert.equal(byCls(card(ctx.root, 'running'), 'ui-home-more')[0].getAttribute('href'), '#/tasks');
  ctx.leave();
  // one running task: its page, no second link
  ctx = await mount({ '/api/v1/tasks': [run(70, 'verifying'), run(69, 'done')] });
  assert.equal(link(card(ctx.root, 'running')).getAttribute('href'), '#/tasks/70');
  assert.equal(byCls(card(ctx.root, 'running'), 'ui-home-more').length, 0);
  ctx.leave();
  // a running task without a usable number is dropped when the list is read: no card, no address built from it
  ctx = await mount({ '/api/v1/tasks': [{ id: HOSTILE, state: 'queued', updated_at: '2026-11-09T09:00:00Z' }] });
  assert.equal(card(ctx.root, 'running'), undefined);
  ctx.leave();
});

test('TestTodoRepairCardKeepsListLinkWhenSeveral', () => {
  const ok = (d) => ({ ok: true, data: d });
  const src = {
    approvals: ok([]), overview: ok({ pending_approvals: 0 }),
    tasks: ok([task(5, 'failed', '2026-11-09T12:00:00Z'), task(4, 'failed', '2026-11-09T11:00:00Z')]),
    tokens: ok({ tokens: [], warn_days: 14 }), registry: ok({ orphans: [] }),
  };
  const r = H.todoCards(src, new Map([['5', true], ['4', true]]));
  const c = r.cards.find((x) => x.key === 'repair');
  assert.equal(c.href, '#/tasks/5');
  assert.deepEqual(c.more, { href: '#/tasks', go: '작업 목록 보기' });
  const one = H.todoCards(src, new Map([['5', true], ['4', false]])).cards.find((x) => x.key === 'repair');
  assert.equal(one.more, null);
});

test('TestOldestAndNewestIdIgnoreBadRows', () => {
  assert.equal(H.oldestId([{ id: 9 }, { id: 10 }]), '9');
  assert.equal(H.oldestId([null, 'x', { id: 0 }, { id: -1 }, { id: '7' }]), '7');
  assert.equal(H.oldestId('nope'), null);
  assert.equal(H.oldestId([]), null);
  const t = (id, at) => ({ id, updated_at: at });
  assert.equal(H.newestId([t(1, '2026-11-09T10:00:00Z'), t(2, '2026-11-09T11:00:00Z')]), '2');
  assert.equal(H.newestId([t(8, '2026-11-09T10:00:00Z'), t(9, '2026-11-09T10:00:00Z')]), '9', 'a tie: the higher number');
  assert.equal(H.newestId([t(3, undefined), t(4, '2026-11-09T10:00:00Z')]), '4', 'a row without a time is the oldest');
  assert.equal(H.newestId([t(5, undefined), t(6, undefined)]), '6');
  assert.equal(H.newestId([null, { id: 'x' }]), null);
  assert.equal(H.newestId(undefined), null);
});

test('TestUrgentRefPicksTheSoonestWellNamedToken', () => {
  return import('../static/views/home.js').then(({ urgentRef }) => {
    assert.equal(urgentRef([{ ref: 'a', days_left: 5 }, { ref: 'b', days_left: -2 }, { ref: 'c', days_left: 1 }]), 'b', 'past comes first');
    assert.equal(urgentRef([{ ref: 'a', days_left: 3 }, { ref: 'b', days_left: 3 }]), 'a', 'a tie: the first listed');
    assert.equal(urgentRef([{ ref: 'Bad/../x', days_left: -9 }, { ref: 'ok-1', days_left: 4 }]), 'ok-1', 'a hostile name is never an address');
    assert.equal(urgentRef([{ ref: 'a' }, { ref: 'b', days_left: 1.5 }, null, 7, { ref: 5, days_left: 1 }]), null, 'nothing usable');
    assert.equal(urgentRef('x'), null);
    assert.equal(urgentRef([]), null);
  });
});

// ---- docs/65: the 자동 수정이 멈춘 작업 card ----------------------------------------------------------

test('TestHomeAutoStopCard', () => {
  const base = { approvals: ok([]), tokens: ok({ tokens: [] }), registry: ok({ projects: [], orphans: [] }) };
  const withStop = (id, state, code, at) => ({ ...task(id, state, at), auto_stop: code });
  const tasks = ok([
    withStop(7, 'failed', 'attempts_exhausted', '2026-11-09T10:00:00Z'),
    withStop(9, 'failed', 'rate_limited', '2026-11-09T12:00:00Z'),
    withStop(8, 'failed', '<script>alert(1)</script>', '2026-11-09T13:00:00Z'), // unknown code: ignored
    withStop(6, 'done', 'attempts_exhausted'), // not failed: ignored
    task(5, 'failed'), // no auto_stop
  ]);
  const r = H.todoCards({ ...base, tasks }, new Map());
  const c = r.cards.find((x) => x.key === 'autostop');
  assert.ok(c, 'the card is there');
  assert.equal(c.count, 2);
  assert.equal(c.text, '자동 수정이 멈춘 작업 2건');
  assert.equal(c.href, '#/tasks/9', 'the most recently updated one');
  assert.equal(c.go, '작업 #9 보기');
  assert.deepEqual(c.more, { href: '#/tasks', go: '작업 목록 보기' });
  assert.ok(!JSON.stringify(c).includes('script'), 'no server text on the card');
  // one task: no second link; none: no card
  const one = H.todoCards({ ...base, tasks: ok([withStop(3, 'failed', 'invalid')]) }, new Map()).cards.find((x) => x.key === 'autostop');
  assert.equal(one.count, 1);
  assert.equal(one.more, null);
  assert.equal(H.todoCards({ ...base, tasks: ok([task(1, 'failed')]) }, new Map()).cards.some((x) => x.key === 'autostop'), false);
  // order: right after 승인 대기, before 복구
  const all = H.todoCards({ ...base, approvals: ok([{ id: 1 }]), tasks }, new Map([['9', true]])).cards.map((x) => x.key);
  assert.deepEqual(all.slice(0, 3), ['approvals', 'autostop', 'repair']);
});

test('TestHomeAutoStopCodesAreTheServers', () => {
  // the codes the web accepts are exactly the ones steps.autoStopCodes can write
  const go = readFileSync(new URL('../../steps/auto_revise.go', import.meta.url), 'utf8');
  for (const code of H.AUTO_STOP_CODES) {
    const lit = { attempts_exhausted: 'AutoExhausted', rerun_used: 'AutoRerunUsed', rate_limited: 'AutoRate', queue_full: 'ReviseQueueFull', invalid: 'ReviseInvalid', failed: 'CommandFailed' }[code];
    assert.ok(lit && go.includes(lit + ': true'), code + ' is an accepted stop code on the server');
  }
  assert.equal(H.AUTO_STOP_CODES.length, 6);
});

// ---- docs/75: the 멈춘 계획서 card ----------------------------------------------------------------

const PLAN = (id, state, at) => ({ id, project: '/srv/b', requirement: HOSTILE, state, round: 1, updated_at: at, slices_done: 1, slices_total: 3 });

test('TestHomeCardListsPausedPlansOnly', async () => {
  const ctx = await mount({ '/api/v1/plans': { enabled: true, plans: [
    PLAN('p_0123456789abcdef', 'paused', '2026-12-14T10:00:00Z'),
    PLAN('p_0123456789abcde0', 'paused', '2026-12-14T11:00:00Z'),
    PLAN('p_0123456789abcde1', 'running', '2026-12-14T12:00:00Z'),
    PLAN('bad id', 'paused', '2026-12-14T13:00:00Z'),
  ] } });
  const c = card(ctx.root, 'plans');
  assert.ok(c, 'a card for the paused plans');
  assert.equal(text(byCls(c, 'ui-home-card-title')[0]), '멈춘 계획서 2건', 'running plans and a malformed id are not counted');
  const hrefs = findAll(c, (e) => e.tagName === 'A').map((a) => a.getAttribute('href'));
  assert.ok(hrefs.includes('#/tasks/plans/p_0123456789abcde0'), 'the most recently changed paused plan');
  assert.ok(hrefs.includes('#/tasks/plans'));
  assert.ok(!text(c).includes('onerror'), 'no plan text is drawn on the card');
  ctx.leave();
});

test('TestHomeCardAbsentWithoutPausedPlans', async () => {
  const ctx = await mount({ '/api/v1/plans': { enabled: true, plans: [PLAN('p_0123456789abcdef', 'running', '2026-12-14T10:00:00Z')] } });
  assert.equal(card(ctx.root, 'plans'), undefined);
  ctx.leave();
});
