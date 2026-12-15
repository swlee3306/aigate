// plans.test.js: docs/72 task 7: the plan list (#/tasks/plans) and the new-plan form (#/tasks/plans/new), the
// routes of the three plan screens, and the rule that nothing leaves before a preview.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { findAll, allElements } from './dom-stub.js';
import { fakeCtx, apiError } from './fake-ctx.js';

const { parseRoute, navItem, getView } = await import('../static/router.js');
const P = await import('../static/views/plans.js');
await import('../static/views/planview.js');

const PID = 'p_0123456789abcdef';
const text = (n) => n.textContent.replace(/\s+/g, ' ').trim();
const byId = (root, id) => findAll(root, (e) => e.getAttribute('id') === id)[0];
const fire = (node, ev) => { for (const fn of node.listeners[ev] || []) fn({ target: node, preventDefault() {} }); };
const setField = (root, id, v) => { const n = byId(root, id); assert.ok(n, 'no element ' + id); n.value = v; fire(n, 'input'); fire(n, 'change'); return n; };
const click = (node) => { assert.ok(node, 'click: no node'); for (const fn of node.listeners.click || []) fn({ target: node, preventDefault() {} }); };
const BAD_TAGS = ['IMG', 'SCRIPT', 'SVG', 'IFRAME', 'STYLE'];

test('the three plan screens have routes under plans and light the plans menu item', () => {
  assert.deepEqual(parseRoute('#/plans'), { name: 'plans', params: [] });
  assert.deepEqual(parseRoute('#/plans/'), { name: 'plans', params: [] });
  assert.deepEqual(parseRoute('#/plans/new'), { name: 'plans-new', params: [] });
  assert.deepEqual(parseRoute('#/plans/' + PID), { name: 'plan-doc', params: [PID] });
  for (const bad of ['#/plans/x', '#/plans/p_123', '#/plans/' + PID + '/x', '#/plans/new/x', '#/plans/P_0123456789abcdef', '#/tasks/plans/x']) {
    assert.equal(parseRoute(bad).name, 'notfound', bad);
  }
  assert.deepEqual(parseRoute('#/tasks/38'), { name: 'task', params: ['38'] });
  for (const n of ['plans', 'plans-new', 'plan-doc']) assert.equal(navItem(n), 'plans');
  assert.equal(getView('plans'), P.plansView);
  assert.equal(getView('plans-new'), P.plansNewView);
  assert.ok(getView('plan-doc'));
});

test('TestPlansListShowsStateAndProgress', async () => {
  const ctx = fakeCtx({
    '/api/v1/plans': {
      enabled: true,
      plans: [
        { id: PID, project: '/srv/repos/calc', requirement: '헬스체크 추가', state: 'reviewing', round: 2, updated_at: '2026-12-14T10:00:00Z' },
        { id: 'p_fedcba9876543210', project: '/srv/repos/calc', requirement: '문서 정리', state: 'approved', round: 0, updated_at: '2026-12-13T10:00:00Z' },
        { id: '../evil', project: '/x', requirement: 'bad id', state: 'reviewing', round: 0, updated_at: '2026-12-13T10:00:00Z' },
      ],
    },
  });
  await P.plansView(ctx);
  await ctx.settle();
  const links = findAll(ctx.root, (e) => e.tagName === 'A' && (e.getAttribute('href') || '').startsWith('#/plans/p_'));
  assert.deepEqual(links.map((a) => a.getAttribute('href')), ['#/plans/' + PID, '#/plans/p_fedcba9876543210'], 'a plan with a malformed id gets no link');
  const t = text(ctx.root);
  assert.match(t, /검토 중/);
  assert.match(t, /다듬기 2\/6/);
  assert.match(t, /승인됨/);
  assert.ok(findAll(ctx.root, (e) => e.tagName === 'A' && e.getAttribute('href') === '#/plans/new').length === 1, 'a link to a new plan');
});

test('TestPlansDisabledShowsOffNote', async () => {
  const ctx = fakeCtx({ '/api/v1/plans': { enabled: false, plans: [] } });
  await P.plansView(ctx);
  await ctx.settle();
  assert.match(text(ctx.root), /꺼져 있습니다/);
  assert.equal(findAll(ctx.root, (e) => e.tagName === 'A' && e.getAttribute('href') === '#/plans/new').length, 0, 'no way to start while off');
});

test('TestPlansListHostileTextStaysText', async () => {
  const ctx = fakeCtx({ '/api/v1/plans': { enabled: true, plans: [{ id: PID, project: '/p', requirement: '<img src=x onerror=alert(1)> 요구', state: 'reviewing', round: 0, updated_at: '2026-12-14T10:00:00Z' }] } });
  await P.plansView(ctx);
  await ctx.settle();
  for (const e of allElements(ctx.root)) assert.ok(!BAD_TAGS.includes(e.tagName), e.tagName);
  assert.match(text(ctx.root), /<img src=x/);
});

const preview = { allowed: true, selection_id: 'sel-1', files: [{ path: 'main.go', bytes: 12 }, { path: 'README.md', bytes: 7 }], excluded: [], total_bytes: 19 };
function newRoutes(over) {
  return Object.assign({
    '/api/v1/repos': [{ path: '/srv/repos/calc', head: 'main' }],
    'POST /api/v1/refine/preview': () => structuredClone(preview),
    'POST /api/v1/plans': () => ({ id: PID, state: 'reviewing' }),
  }, over || {});
}

test('TestPlansNewRequiresPreviewBeforeCreate', async () => {
  const ctx = fakeCtx(newRoutes());
  await P.plansNewView(ctx);
  await ctx.settle();
  assert.equal(ctx.posts.length, 0, 'opening the form sends nothing');
  assert.equal(byId(ctx.root, 'pn-create'), undefined, 'no create button before a preview');
  click(byId(ctx.root, 'pn-preview')); // empty text: nothing happens
  await ctx.settle();
  assert.equal(ctx.posts.length, 0);
  setField(ctx.root, 'pn-text', '헬스체크 추가');
  click(byId(ctx.root, 'pn-preview'));
  await ctx.settle();
  assert.equal(ctx.posts.length, 1);
  assert.equal(ctx.posts[0].path, '/api/v1/refine/preview');
  assert.deepEqual(ctx.posts[0].body, { repo: '/srv/repos/calc', text: '헬스체크 추가' });
  const t = text(ctx.root);
  assert.match(t, /main\.go/);
  assert.match(t, /README\.md/);
  assert.ok(byId(ctx.root, 'pn-create'), 'the create button appears after the preview');
  assert.equal(ctx.posts.filter((p) => p.path === '/api/v1/plans').length, 0, 'the preview alone creates nothing');
});

test('TestPlansNewSendsSelectionID', async () => {
  const ctx = fakeCtx(newRoutes());
  await P.plansNewView(ctx);
  await ctx.settle();
  setField(ctx.root, 'pn-text', '헬스체크 추가');
  click(byId(ctx.root, 'pn-preview'));
  await ctx.settle();
  click(byId(ctx.root, 'pn-create'));
  await ctx.settle();
  const create = ctx.posts.find((p) => p.path === '/api/v1/plans');
  assert.deepEqual(create.body, { project: '/srv/repos/calc', text: '헬스체크 추가', selection_id: 'sel-1' });
  assert.equal(create.opts.noRetry429, true, 'a call that costs money is not retried');
  assert.deepEqual(ctx.nav, ['#/plans/' + PID]);
});

test('TestPlansNewTextChangeAfterPreviewForcesANewPreview', async () => {
  const ctx = fakeCtx(newRoutes());
  await P.plansNewView(ctx);
  await ctx.settle();
  setField(ctx.root, 'pn-text', '헬스체크 추가');
  click(byId(ctx.root, 'pn-preview'));
  await ctx.settle();
  setField(ctx.root, 'pn-text', '다른 요구'); // the selection belongs to the old text
  assert.equal(byId(ctx.root, 'pn-create'), undefined, 'editing the text drops the preview');
});

test('TestPlansNewNotAllowedRepoAndErrors', async () => {
  const ctx = fakeCtx(newRoutes({ 'POST /api/v1/refine/preview': () => ({ allowed: false, selection_id: '', files: [], excluded: [], total_bytes: 0 }) }));
  await P.plansNewView(ctx);
  await ctx.settle();
  setField(ctx.root, 'pn-text', '요구');
  click(byId(ctx.root, 'pn-preview'));
  await ctx.settle();
  assert.match(text(ctx.root), /허용되어 있지 않습니다/);
  assert.equal(byId(ctx.root, 'pn-create'), undefined);

  const ctx2 = fakeCtx(newRoutes({ 'POST /api/v1/plans': () => { throw apiError(502, 'bad_plan', 'AI 응답이 계획서 형식을 지키지 않았습니다'); } }));
  await P.plansNewView(ctx2);
  await ctx2.settle();
  setField(ctx2.root, 'pn-text', '요구');
  click(byId(ctx2.root, 'pn-preview'));
  await ctx2.settle();
  click(byId(ctx2.root, 'pn-create'));
  await ctx2.settle();
  assert.match(text(ctx2.root), /계획서 형식을 지키지 않았습니다/);
  assert.deepEqual(ctx2.nav, [], 'a failed create stays on the form');
});

test('TestTaskListNoLongerCarriesThePlansLink', async () => {
  const { renderTasks } = await import('../static/views/tasks.js');
  const root = renderTasks([], { projects: [] });
  assert.equal(findAll(root, (e) => e.tagName === 'A' && /#\/(tasks\/)?plans/.test(e.getAttribute('href') || '')).length, 0, 'plans is a menu item now');
});

test('TestPlansListShowsProgress', async () => {
  const ctx = fakeCtx({ '/api/v1/plans': () => ({ enabled: true, plans: [
    { id: 'p_0123456789abcdef', project: '/srv/repos/calc', requirement: 'r', state: 'running', round: 1, updated_at: '2026-12-14T10:00:00Z', slices_done: 1, slices_total: 3 },
    { id: 'p_0123456789abcde0', project: '/srv/repos/calc', requirement: 's', state: 'reviewing', round: 1, updated_at: '2026-12-14T10:00:00Z', slices_done: 0, slices_total: 0 },
    { id: 'p_0123456789abcde1', project: '/srv/repos/calc', requirement: 't', state: 'running', round: 1, updated_at: '2026-12-14T10:00:00Z', slices_done: 9, slices_total: 3 },
  ] }) });
  await P.plansView(ctx);
  await ctx.settle();
  const t = ctx.root.textContent.replace(/\s+/g, ' ');
  assert.match(t, /실행 중 · 다듬기 1\/6 · 진행 1\/3/);
  assert.equal((t.match(/진행 \d+\/\d+/g) || []).length, 1, 'no progress for an unapproved plan or an impossible count');
});

// The form controls get their look from the `.form` rule (as on the new-task screen); without it they are native widgets.
test('TestPlansNewFormUsesTheSharedFormStyle', async () => {
  const ctx = fakeCtx(newRoutes());
  await P.plansNewView(ctx);
  await ctx.settle();
  const root = findAll(ctx.root, (e) => e.className.split(/\s+/).includes('canvas'))[0];
  assert.ok(root && root.className.split(/\s+/).includes('form'), 'the new-plan screen carries the form class');
});

test('TestPlansListShowsTheCreatorAndSharedRole', async () => {
  const evil = 'session:<img src=x onerror=alert(1)>';
  const ctx = fakeCtx({
    '/api/v1/plans': {
      enabled: true,
      plans: [
        { id: PID, owner: 'session:mac-passkey', role: 'owner', project: '/srv/repos/calc', requirement: '내 계획서', state: 'reviewing', round: 0, updated_at: '2026-12-14T10:00:00Z' },
        { id: 'p_fedcba9876543210', owner: 'session:home-passkey', role: 'viewer', project: '/srv/repos/calc', requirement: '받은 계획서', state: 'approved', round: 0, updated_at: '2026-12-13T10:00:00Z' },
        { id: 'p_aaaaaaaaaaaaaaaa', owner: evil, role: 'editor', project: '/srv/repos/calc', requirement: '수정 가능', state: 'reviewing', round: 0, updated_at: '2026-12-13T09:00:00Z' },
      ],
    },
  });
  await P.plansView(ctx);
  await ctx.settle();
  const heads = findAll(ctx.root, (e) => e.tagName === 'TH').map(text);
  assert.deepEqual(heads, ['요구', '저장소', '만든 사람', '상태', '수정']);
  const rows = findAll(ctx.root, (e) => e.tagName === 'TR').slice(1).map(text);
  assert.match(rows[0], /mac-passkey/);
  assert.doesNotMatch(rows[0], /공유받음/);
  assert.match(rows[1], /home-passkey/);
  assert.match(rows[1], /공유받음 \(조회만\)/);
  assert.match(rows[2], /공유받음 \(수정 가능\)/);
  for (const e of allElements(ctx.root)) assert.ok(!BAD_TAGS.includes(e.tagName), e.tagName);
});

test('TestPlansAreATopLevelMenuAndOldAddressesStillOpen', () => {
  for (const [old, name, params] of [['#/tasks/plans', 'plans', []], ['#/tasks/plans/new', 'plans-new', []], ['#/tasks/plans/' + PID, 'plan-doc', [PID]]]) {
    assert.deepEqual(parseRoute(old), { name, params }, old);
    assert.deepEqual(parseRoute(old.replace('#/tasks/plans', '#/plans')), { name, params }, 'new address of ' + old);
  }
  for (const n of ['plans', 'plans-new', 'plan-doc']) assert.equal(navItem(n), 'plans', n);
  assert.equal(navItem('task'), 'tasks');
});
