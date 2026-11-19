// ui_projects.test.js: docs/51 phase 3 (impl/ui-projects): the projects, providers, tokens and
// new-task screens on the shared layout. Warning banners fold to one line (aria-expanded, shut with
// more than one item), the projects table has fixed role columns with long values cut and shown
// whole in a dialog (as text), lists show a skeleton while loading, and every SIGNED flow is still
// drawn inline in the page (only plain confirmations moved into dialogs).
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { findAll, allElements } from './dom-stub.js';
import { fakeCtx, doc, apiError } from './fake-ctx.js';
import { listReady, mountDetail } from './project-mounts.js';

const fx = (n) => JSON.parse(readFileSync(new URL('./fixtures/' + n, import.meta.url), 'utf8'));
const src = (n) => readFileSync(new URL('../static/' + n, import.meta.url), 'utf8');
const E = await import('../static/expiry.js');
const P = await import('../static/views/projects.js');
const V = await import('../static/views/providers.js');
const T = await import('../static/views/tokens.js');
const N = await import('../static/views/new.js');
const { openMenu } = await import('./menu-helpers.js');

const cls = (e) => (e.getAttribute('class') || '').split(/\s+/).filter(Boolean);
const byCls = (root, c) => findAll(root, (e) => cls(e).includes(c));
const text = (n) => n.textContent;
const buttons = (root) => findAll(root, (e) => e.tagName === 'BUTTON');
const byLabel = (root, label) => buttons(root).filter((b) => text(b).replace(/\s+/g, ' ').trim().startsWith(label));
const click = (b) => { for (const f of b.listeners.click || []) f({ currentTarget: b, target: b, preventDefault() {} }); };
const dialogs = () => doc.body.children.filter((c) => cls(c).includes('ui-dialog-backdrop'));
const closeAll = () => { for (const d of dialogs()) click(byCls(d, 'ui-dialog-x')[0]); };
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
async function until(cond, what) {
  for (let i = 0; i < 200; i++) {
    if (cond()) return;
    await sleep(2);
  }
  assert.fail('timed out waiting for ' + what);
}
const HOSTILE = '<img src=x onerror=alert(1)>';
const SESSION = { principal: 'phone', kind: 'session', expires: '2026-11-10T00:00:00Z' };
const REG = fx('projects-registry.json');
const TOKENS = fx('tokens-list.json');
const ORPHANS = [
  { provider: 'gh', project: 'octo/one', project_id: null, step: 'protect', at: '2026-11-12T12:00:00Z', origin: 'created' },
  { provider: 'gh', project: 'octo/two', project_id: 7, step: 'protect', at: '2026-11-12T13:00:00Z', origin: 'linked' },
];

async function mountProjects(over) {
  const ctx = fakeCtx({
    '/api/v1/projects/registry': REG,
    '/api/v1/settings/tokens': TOKENS,
    '/api/v1/auth/signers': { signers: [] },
    ...(over || {}),
  }, { session: SESSION });
  P.projectsView(ctx);
  await until(() => listReady(ctx.root), 'list'); // docs/58 phase 4: 프로젝트 추가 is a link of the list head
  await ctx.settle();
  return ctx;
}
const toggleOf = (root) => byCls(root, 'ui-fold-toggle')[0];
const bodyOf = (root) => byCls(root, 'ui-fold-body')[0];

// ---- folded banners ----

test('TestBannerFoldsWhenMoreThanOneItem', () => {
  const two = E.expiryBanner(TOKENS.tokens, TOKENS.warn_days, { link: true });
  const t = toggleOf(two);
  assert.equal(t.getAttribute('aria-expanded'), 'false', 'two tokens: shut by default');
  assert.equal(t.getAttribute('aria-controls'), bodyOf(two).getAttribute('id'));
  assert.ok(bodyOf(two).hasAttribute('hidden'));
  // the one-line summary carries the count; the detail (names, link) is still in the page
  assert.match(text(byCls(two, 'ui-fold-sum')[0]), /토큰 2개가 14일 안에 만료됩니다/);
  assert.ok(text(two).includes('gitlab-main') && findAll(two, (e) => e.tagName === 'A').length === 1);
  assert.equal(two.getAttribute('role'), 'status');
  assert.equal(two.getAttribute('data-banner'), 'expiry');
  // open, then shut again: the same banner element, its state in the caller's object
  const state = {};
  const b = E.expiryBanner(TOKENS.tokens, TOKENS.warn_days, { state });
  click(toggleOf(b));
  assert.equal(toggleOf(b).getAttribute('aria-expanded'), 'true');
  assert.equal(bodyOf(b).hasAttribute('hidden'), false);
  assert.equal(state.open, true);
  assert.equal(doc.activeElement, toggleOf(b), 'focus stays on the toggle');
  // a repaint with the same state keeps it open
  assert.equal(toggleOf(E.expiryBanner(TOKENS.tokens, TOKENS.warn_days, { state })).getAttribute('aria-expanded'), 'true');
  click(toggleOf(b));
  assert.equal(toggleOf(b).getAttribute('aria-expanded'), 'false');
  assert.ok(bodyOf(b).hasAttribute('hidden'));
  // one item: open by default
  const one = E.expiryBanner([{ ref: HOSTILE, days_left: 1 }], 14);
  assert.equal(toggleOf(one).getAttribute('aria-expanded'), 'true');
  assert.equal(findAll(one, (e) => e.tagName === 'IMG').length, 0);
  assert.ok(text(one).includes(HOSTILE));
});

test('TestProjectsBannersFoldAndKeepTheirButtons', async () => {
  const ctx = await mountProjects({ '/api/v1/projects/registry': { ...REG, orphans: ORPHANS, providers: [{ id: 'gh', kind: 'github' }] } });
  const exp = findAll(ctx.root, (e) => e.getAttribute('data-banner') === 'expiry')[0];
  const orph = findAll(ctx.root, (e) => e.getAttribute('data-orphans') === 'list')[0];
  assert.ok(exp && orph);
  for (const b of [exp, orph]) assert.equal(toggleOf(b).getAttribute('aria-expanded'), 'false', 'shut: more than one item');
  assert.match(text(byCls(orph, 'ui-fold-sum')[0]), /중간에 멈춘 만들기·연결 2개/);
  assert.equal(byLabel(orph, '기록 지우기').length, 2, 'the record buttons are in the detail');
  // open the orphan list; a repaint (list reload) keeps it open, the expiry banner stays shut
  click(toggleOf(orph));
  click(byLabel(ctx.root, '목록 새로고침')[0]);
  await ctx.settle();
  const orph2 = findAll(ctx.root, (e) => e.getAttribute('data-orphans') === 'list')[0];
  assert.notEqual(orph2, orph, 'repainted');
  assert.equal(toggleOf(orph2).getAttribute('aria-expanded'), 'true');
  assert.equal(toggleOf(findAll(ctx.root, (e) => e.getAttribute('data-banner') === 'expiry')[0]).getAttribute('aria-expanded'), 'false');
  // order on the page: head, banners, toolbar, table
  const page = ctx.root.children[0];
  const order = page.children.map((c) => (cls(c).includes('ui-page-head') ? 'head' : c.getAttribute('data-banner') ? 'expiry'
    : c.getAttribute('data-orphans') ? 'orphans' : cls(c).includes('ui-toolbar') ? 'toolbar' : cls(c).includes('tscroll') ? 'table' : 'other'));
  assert.deepEqual(order.filter((x) => x !== 'other'), ['head', 'expiry', 'orphans', 'toolbar', 'table']);
  // docs/58 phase 4: the head holds one 프로젝트 추가 link to the wizard, and the toolbar only the reload button
  const addLinks = findAll(page.children[0], (e) => e.tagName === 'A');
  assert.deepEqual(addLinks.map((a) => [text(a), a.getAttribute('href')]), [['프로젝트 추가', '#/projects/add']]);
  assert.deepEqual(buttons(findAll(ctx.root, (e) => cls(e).includes('ui-toolbar'))[0]).map(text), ['목록 새로고침']);
  ctx.leave();
});

// ---- the projects table ----

test('TestProjectsTableColumns', async () => {
  const long = '/home/orch/repos/' + 'a'.repeat(60);
  const reg = structuredClone(REG);
  reg.projects[0].path = long;
  reg.projects[1].path = '/home/orch/repos/' + HOSTILE;
  reg.projects.push({ ...structuredClone(reg.projects[1]), id: 'shorty', path: '/r/shorty' });
  const ctx = await mountProjects({ '/api/v1/projects/registry': reg });
  const table = findAll(ctx.root, (e) => e.tagName === 'TABLE')[0];
  for (const c of ['ptable', 'ui-table', 'ui-ptable']) assert.ok(cls(table).includes(c), c);
  const heads = findAll(table, (e) => e.tagName === 'TH').map(text);
  assert.deepEqual(heads, ['ID', '경로', '종류', 'AI 전송 허용', '저장소 연결 · 복제', '자동 병합', '병합 요청·AI 리뷰', '관리']);
  const ths = findAll(table, (e) => e.tagName === 'TH');
  assert.ok(ths.every((th) => cls(th).some((c) => c.startsWith('ui-pc-'))), 'every column has a role width');
  const rows = findAll(table, (e) => e.tagName === 'TR' && e.parentNode.tagName === 'TBODY');
  assert.equal(rows.length, reg.projects.length);
  for (const tr of rows) {
    assert.equal(tr.children.length, heads.length);
    assert.ok(cls(tr.children.at(-1)).includes('rowmenu-cell'), 'the ⋯ menu stays the last cell');
  }
  // the long path is a cut line (start cut) that opens whole, as text, in a dialog
  const pathCell = findAll(rows[0], (e) => e.getAttribute('data-label') === '경로')[0];
  const b = buttons(pathCell)[0];
  assert.ok(b && cls(b).includes('ui-cellbtn'));
  assert.equal(b.getAttribute('aria-haspopup'), 'dialog');
  assert.ok(byCls(pathCell, 'ui-code-tail').length === 1);
  click(b);
  assert.equal(dialogs().length, 1);
  assert.ok(text(byCls(dialogs()[0], 'ui-fulltext')[0]) === long);
  closeAll();
  // a hostile path is text in the cell and in the dialog
  const evil = findAll(rows[1], (e) => e.getAttribute('data-label') === '경로')[0];
  click(buttons(evil)[0]);
  assert.ok(text(dialogs()[0]).includes(HOSTILE));
  for (const n of [ctx.root, dialogs()[0]]) assert.equal(allElements(n).filter((e) => ['IMG', 'SCRIPT'].includes(e.tagName)).length, 0);
  closeAll();
  // a short path is not a button
  const short = findAll(rows[2], (e) => e.getAttribute('data-label') === '경로')[0];
  assert.equal(buttons(short).length, 0);
  assert.equal(text(short), '/r/shorty');
  // the clone state rides under the remote and keeps its own label
  const css = src('style.css');
  assert.match(css, /\.ui-table \{[^}]*table-layout:\s*fixed/);
  const p3 = css.indexOf('/* ---- phase 3: projects, providers, tokens, new task ---- */');
  const p3next = css.indexOf('/* ---- phase ', p3 + 1);
  const block = css.slice(p3, p3next === -1 ? undefined : p3next);
  for (const c of ['ui-pc-id', 'ui-pc-ai', 'ui-pc-menu', 'ui-pc-sw']) assert.match(block, new RegExp('\\.' + c + ' \\{ width:'), c);
  ctx.leave();
});

// ---- loading ----

test('TestListsShowASkeletonWhileLoading', async () => {
  const never = () => new Promise(() => {});
  for (const [view, routes] of [
    [P.projectsView, { '/api/v1/projects/registry': never, '/api/v1/settings/tokens': never, '/api/v1/policy': never }],
    [V.providersView, { '/api/v1/providers': never, '/api/v1/settings/tokens': never }],
    [T.tokensView, { '/api/v1/settings/tokens': never }],
    [N.newView, { '/api/v1/repos': never, '/api/v1/policy': never }],
  ]) {
    const ctx = fakeCtx(routes, { session: SESSION });
    view(ctx);
    const sk = byCls(ctx.root, 'ui-skel-group');
    assert.equal(sk.length, 1, view.name);
    assert.equal(sk[0].getAttribute('aria-busy'), 'true');
    assert.equal(findAll(ctx.root, (e) => e.tagName === 'H1').length, 1, view.name + ': the title is there while loading');
    ctx.leave();
  }
});

// ---- signed flows stay inline ----

test('TestSignedFlowsStayInline', async () => {
  // AI transfer (a signed set_flag, a button of the project screen): the confirmation screen is the page itself, no dialog
  const ctx = await mountDetail(fakeCtx({ '/api/v1/projects/registry': REG, '/api/v1/auth/signers': { signers: [] }, 'POST /api/v1/projects/propose': () => fx('projects-propose-register.json') }, { session: SESSION }), 'docs');
  click(findAll(ctx.root, (e) => e.tagName === 'BUTTON' && e.getAttribute('data-focus-key') === 'toggle-ai')[0]);
  await until(() => findAll(ctx.root, (e) => e.tagName === 'H1' && text(e) === '변경 내용 확인').length === 1, 'inline confirmation');
  assert.equal(dialogs().length, 0);
  assert.equal(findAll(ctx.root, (e) => cls(e).includes('pfacts')).length, 1, 'the fact lines are in the page');
  ctx.leave();
  // delete (signed): the deletion screens are drawn in the page
  const c2 = await mountProjects({ '/api/v1/projects/docs/removal-preview': () => new Promise(() => {}) });
  click(byLabel(openMenu(c2.root, 'docs'), '프로젝트 삭제')[0]);
  await until(() => findAll(c2.root, (e) => e.tagName === 'H1' && /삭제/.test(text(e))).length === 1, 'inline delete');
  assert.equal(dialogs().length, 0);
  c2.leave();
  // token delete (typed name, then a signature): an inline form
  const c3 = fakeCtx({ '/api/v1/settings/tokens': TOKENS }, { session: SESSION });
  T.tokensView(c3);
  await until(() => byLabel(c3.root, '토큰 추가').length === 1, 'tokens');
  click(byLabel(findAll(c3.root, (e) => e.tagName === 'TR' && text(e).includes('gitlab-main'))[0], '토큰 삭제')[0]);
  await until(() => findAll(c3.root, (e) => e.getAttribute('id') === 't-confirm-ref').length === 1, 'inline token delete');
  assert.equal(dialogs().length, 0);
  c3.leave();
  // provider delete (signed): proposes and shows the confirmation in the page
  const c4 = fakeCtx({ '/api/v1/providers': fx('providers.json'), '/api/v1/settings/tokens': TOKENS, 'POST /api/v1/providers/delete/propose': () => { throw apiError(503, 'broker_unavailable'); }, 'POST /api/v1/providers/propose': () => { throw apiError(503, 'broker_unavailable'); } }, { session: SESSION });
  V.providersView(c4);
  await until(() => byLabel(c4.root, '제공자 추가').length === 1, 'providers');
  const free = buttons(c4.root).filter((b) => text(b).startsWith('제공자 삭제') && !b.hasAttribute('disabled'));
  assert.ok(free.length > 0, 'a provider not in use can be deleted');
  click(free[0]);
  await c4.settle();
  assert.equal(dialogs().length, 0, 'provider delete never asks in a dialog');
  assert.equal(c4.posts.filter((x) => /propose$/.test(x.path)).length, 1, 'it went straight to the signed proposal');
  c4.leave();
});
