// ia_nav.test.js: docs/58 phase 3 (내비게이션 재배치 + 연결 묶음): route aliases, the six menu items and their
// highlight, the 새 작업 button of the task list, the 연결 tabs and guide, the 사용하는 제공자 column of the token
// table. (The provider token select, its empty case and the unchanged proposed body are in providers.test.js; the
// "다음" guidance after a token or a provider is saved is in tokens.test.js and providers.test.js.)
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync, readdirSync } from "node:fs";
import { findAll } from './dom-stub.js';
import { fakeCtx } from './fake-ctx.js';
import { parseRoute, canonicalHash, navItem, ALIASES } from '../static/router.js';

const fx = (n) => JSON.parse(readFileSync(new URL('./fixtures/' + n, import.meta.url), 'utf8'));
const html = readFileSync(new URL('../static/index.html', import.meta.url), 'utf8');
const text = (n) => n.textContent.replace(/\s+/g, ' ').trim();
const SESSION = { principal: 'phone', kind: 'session', expires: '2026-11-10T00:00:00Z' };
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
async function until(cond, what) {
  for (let i = 0; i < 200; i++) {
    if (cond()) return;
    await sleep(2);
  }
  assert.fail('timed out waiting for ' + what);
}

test('TestNavAliasTable', () => {
  assert.deepEqual(ALIASES, {
    overview: 'home', new: 'tasks/new', tokens: 'connections/tokens', providers: 'connections/providers', ops: 'server',
  });
  const eq = (h, name) => assert.equal(parseRoute(h).name, name, h);
  // old and new addresses lead to the same view
  eq('#/new', 'new'); eq('#/tasks/new', 'new');
  eq('#/new/plan', 'plan'); eq('#/tasks/new/plan', 'plan');
  eq('#/tokens', 'tokens'); eq('#/connections/tokens', 'tokens'); eq('#/connections', 'tokens');
  eq('#/providers', 'providers'); eq('#/connections/providers', 'providers');
  eq('#/ops', 'ops'); eq('#/server', 'ops');
  eq('#/overview', 'home');
  // unknown values are not routes of ours
  for (const h of ['#/connections/other', '#/connections/tokens/x/y', '#/connections/tokens/A', '#/providers/x', '#/ops/1', '#/server/x', '#/new/other', '#/new/plan/x',
    '#/tasks/new/other', '#/tasks/new/plan/x', '#/constructor', '#/__proto__', '#/toString/x']) eq(h, 'notfound');
  // a task id is still a task, `new` is not one
  assert.deepEqual(parseRoute('#/tasks/38'), { name: 'task', params: ['38'] });
});

test('TestCanonicalHashRewritesAliasesAndKeepsQueries', () => {
  const c = canonicalHash;
  assert.equal(c('#/new'), '#/tasks/new');
  assert.equal(c('#/new/plan'), '#/tasks/new/plan');
  assert.equal(c('#/tokens'), '#/connections/tokens');
  assert.equal(c('#/providers'), '#/connections/providers');
  assert.equal(c('#/ops'), '#/server');
  assert.equal(c('#/connections'), '#/connections/tokens');
  assert.equal(c('#/tokens/'), '#/connections/tokens');
  // the query string is kept as it is
  assert.equal(c('#/new?project=7'), '#/tasks/new?project=7');
  assert.equal(c('#/new/plan?project=7&x=%20'), '#/tasks/new/plan?project=7&x=%20');
  assert.equal(c('#/providers?a=1'), '#/connections/providers?a=1');
  assert.equal(c('#/ops?x'), '#/server?x');
  assert.equal(c('#/tokens/x'), '#/connections/tokens/x');
  // already canonical, unknown, or not a route: left alone
  for (const h of ['#/tasks/new', '#/tasks/new?project=7', '#/connections/tokens', '#/connections/tokens/x', '#/connections/providers?a=1', '#/server', '#/tasks?state=failed',
    '#/projects?newproject=1&provider=gl', '#/nope', '#main', 'tokens']) assert.equal(c(h), null, h);
  // the old projects queries are not touched by this phase
  assert.equal(parseRoute('#/projects?newproject=1&provider=gl&group=a').name, 'projects');
});

test('TestNavSevenItemsInOrderAndHighlight', () => {
  const items = [...html.matchAll(/<a class="nav" href="([^"]+)" data-nav="([^"]+)">[^]*?<span class="lb">([^<]+)<\/span>/g)].map((m) => [m[1], m[2], m[3]]);
  assert.deepEqual(items, [
    ['#/home', 'home', '홈'], ['#/tasks', 'tasks', '작업'], ['#/plans', 'plans', '계획서'], ['#/projects', 'projects', '프로젝트'],
    ['#/connections', 'connections', '연결'], ['#/approvals', 'approvals', '승인'], ['#/server', 'server', '서버·설정'],
  ]);
  assert.ok(!html.includes('새 작업') && !html.includes('>제공자<') && !html.includes('>토큰<') && !html.includes('서버 상태'));
  // every route highlights one of the seven items
  const lit = new Set(items.map((i) => i[1]));
  const lights = {
    '#/home': 'home', '#/tasks': 'tasks', '#/tasks/38': 'tasks', '#/tasks/new': 'tasks', '#/tasks/new/plan': 'tasks', '#/new': 'tasks',
    '#/diff/38': 'tasks', '#/plans': 'plans', '#/plans/new': 'plans', '#/tasks/plans': 'plans', '#/projects': 'projects', '#/connections': 'connections', '#/connections/tokens': 'connections',
    '#/connections/providers': 'connections', '#/tokens': 'connections', '#/providers': 'connections', '#/approvals': 'approvals',
    '#/approvals/38': 'approvals', '#/server': 'server', '#/ops': 'server', '#/overview': 'home',
  };
  for (const [h, want] of Object.entries(lights)) {
    const item = navItem(parseRoute(h).name);
    assert.equal(item, want, h);
    assert.ok(lit.has(item), h + ' lights an existing item');
  }
});

test('TestTaskListHeadHasNewTaskButton', async () => {
  const V = await import('../static/views/tasks.js');
  const ctx = fakeCtx({ '/api/v1/tasks': [] }, { session: SESSION });
  V.tasksView(ctx);
  await until(() => findAll(ctx.root, (e) => e.tagName === 'A' && text(e) === '새 작업').length === 1, 'task list');
  const a = findAll(ctx.root, (e) => e.tagName === 'A' && text(e) === '새 작업')[0];
  assert.equal(a.getAttribute('href'), '#/tasks/new');
  ctx.leave();
});

async function mountTab(name, routes) {
  await import('../static/views/tokens.js');
  await import('../static/views/providers.js');
  const { getView } = await import('../static/router.js');
  const ctx = fakeCtx(routes, { session: SESSION });
  getView(name)(ctx);
  await until(() => findAll(ctx.root, (e) => e.tagName === 'BUTTON' && text(e).startsWith(name === 'tokens' ? '토큰 추가' : '제공자 추가')).length === 1, name + ' list');
  return ctx;
}
const ROUTES = () => ({ '/api/v1/providers': fx('providers.json'), '/api/v1/settings/tokens': fx('tokens-list.json'), '/api/v1/auth/signers': { signers: [] } });

test('TestConnectionsTabsAndGuide', async () => {
  for (const [active, other] of [['tokens', 'providers'], ['providers', 'tokens']]) {
    const ctx = await mountTab(active, ROUTES());
    const nav = findAll(ctx.root, (e) => e.tagName === 'NAV' && e.getAttribute('aria-label') === '연결')[0];
    assert.ok(nav, 'the tab bar');
    const tabs = findAll(nav, (e) => e.tagName === 'A');
    assert.deepEqual(tabs.map((a) => [text(a), a.getAttribute('href')]), [['토큰', '#/connections/tokens'], ['제공자', '#/connections/providers']]);
    const cur = (k) => tabs.find((a) => a.getAttribute('data-tab') === k).getAttribute('aria-current');
    assert.equal(cur(active), 'page');
    assert.equal(cur(other), null);
    // the guide: one line, each step a shortcut
    const guide = findAll(ctx.root, (e) => e.getAttribute('data-conn') === 'guide')[0];
    assert.equal(text(guide), '① 토큰을 등록하고 ② 제공자에 연결한 뒤 ③ 그룹을 확인하고 ④ 프로젝트를 추가합니다');
    assert.deepEqual(findAll(guide, (e) => e.tagName === 'A').map((a) => a.getAttribute('href')),
      ['#/connections/tokens', '#/connections/providers', '#/connections/providers', '#/projects/add']);
    // the existing screen is inside the tab, with its own heading and add button
    assert.equal(findAll(ctx.root, (e) => e.tagName === 'H1').map(text).join(), active === 'tokens' ? '토큰' : '제공자');
    ctx.leave();
  }
});

test('TestConnectionsGroupsStayAPanelNotATab', async () => {
  const ctx = await mountTab('providers', ROUTES());
  const labels = findAll(ctx.root, (e) => e.getAttribute('aria-label') === '연결')[0];
  assert.equal(findAll(labels, (e) => e.tagName === 'A').length, 2, 'two tabs only');
  assert.ok(findAll(ctx.root, (e) => e.tagName === 'BUTTON' && text(e).startsWith('그룹 보기')).length >= 1);
  ctx.leave();
});

test('TestTokenTableUsedByProvidersColumn', async () => {
  const providers = { providers: [
    { id: 'gl', kind: 'gitlab', token_ref: 'gitlab-main', base_url: 'http://x', ssh_url: 'ssh://git@x' },
    { id: 'gl2', kind: 'gitlab', token_ref: 'gitlab-main', base_url: 'http://y', ssh_url: 'ssh://git@y' },
    { id: '<img src=x onerror=alert(1)>', kind: 'github', token_ref: 'github-old', base_url: 'https://api.github.com', ssh_url: 'ssh://git@github.com' },
  ] };
  const ctx = await mountTab('tokens', { ...ROUTES(), '/api/v1/providers': providers });
  const ths = findAll(ctx.root, (e) => e.tagName === 'TH').map(text);
  assert.ok(ths.includes('사용하는 제공자'), ths.join());
  const cell = (ref) => {
    const tr = findAll(ctx.root, (e) => e.tagName === 'TR' && findAll(e, (td) => td.tagName === 'TD' && text(td).startsWith(ref)).length > 0)[0];
    return text(findAll(tr, (e) => e.tagName === 'TD' && e.getAttribute('data-label') === '사용하는 제공자')[0]);
  };
  assert.equal(cell('gitlab-main'), 'gl, gl2');
  assert.equal(cell('github-old'), '<img src=x onerror=alert(1)>', 'hostile text stays text');
  assert.equal(findAll(ctx.root, (e) => ['IMG', 'SCRIPT', 'IFRAME'].includes(e.tagName)).length, 0);
  assert.equal(cell('openai'), '-', 'none: a dash');
  ctx.leave();
});

test('TestTokenTableUsedByColumnWhenProvidersCannotBeRead', async () => {
  const r = ROUTES();
  delete r['/api/v1/providers']; // a 404 in the fake
  const ctx = await mountTab('tokens', r);
  const tr = findAll(ctx.root, (e) => e.tagName === 'TR' && text(e).startsWith('openai'))[0];
  assert.equal(text(findAll(tr, (e) => e.getAttribute('data-label') === '사용하는 제공자')[0]), '확인 못 함', 'unknown is not "none"');
  assert.ok(findAll(ctx.root, (e) => e.tagName === 'TR' && text(e).startsWith('gitlab-main')).length === 1, 'the tokens still show');
  ctx.leave();
});

test('TestNoOldAddressesInLinks', () => {
  // no link written by the console points at an old address any more (the alias table in router.js is the one place)
  const S = new URL('../static/', import.meta.url);
  const files = [...readdirSync(S).filter((n) => n.endsWith('.js') || n.endsWith('.html')).map((n) => n),
    ...readdirSync(new URL('views/', S)).map((n) => 'views/' + n)];
  for (const f of files) {
    if (f === 'router.js') continue;
    const s = readFileSync(new URL(f, S), 'utf8');
    for (const old of ['#/tokens', '#/providers', '#/new', '#/ops', '#/overview']) {
      const bad = s.split('\n').filter((l) => !l.trim().startsWith('//') && !l.trim().startsWith('*') && !l.trim().startsWith('/*') && l.includes(old + "'") );
      assert.deepEqual(bad, [], f + ' still links ' + old);
    }
  }
});