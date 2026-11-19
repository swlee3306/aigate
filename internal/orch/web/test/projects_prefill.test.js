// projects_prefill.test.js: docs/53 W-D4. The groups panel leads to #/projects with a query that opens the
// create form (provider and group chosen) or the new-group form (parent chosen). Nothing is sent; an
// unknown or malformed value leaves the normal list.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { findAll } from './dom-stub.js';
import { fakeCtx } from './fake-ctx.js';
import { mountAdd, cardsReady } from './project-mounts.js';

const PR = await import('../static/views/projects.js');
const ui = await import('../static/ui.js');

const text = (n) => n.textContent;
const byTag = (root, tag) => findAll(root, (e) => e.tagName === tag.toUpperCase());
const byLabel = (root, label) => byTag(root, 'button').filter((b) => text(b).replace(/\s+/g, ' ').trim().startsWith(label));
const byId = (root, id) => findAll(root, (e) => e.getAttribute('id') === id)[0];
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
async function until(cond, what) {
  for (let i = 0; i < 300; i++) {
    if (cond()) return;
    await sleep(2);
  }
  assert.fail('timed out waiting for ' + what);
}

const PROVIDERS = {
  providers: [
    { id: 'gl', kind: 'gitlab', base_url: 'http://gitlab.example:18082', ssh_url: 'ssh://git@gitlab.example', token_ref: 'gl-admin' },
    { id: 'gl2', kind: 'gitlab', base_url: 'https://git.example', ssh_url: 'ssh://git@git.example:2222', token_ref: 'gl2-admin' },
    { id: 'gh', kind: 'github', base_url: 'https://api.github.com', ssh_url: 'ssh://git@github.com', token_ref: 'github-main' },
  ],
};
const GROUPS = { groups: [{ path: 'team', name: 'team' }, { path: 'team/sub', name: 'sub' }, { path: 'a1/b2/c3', name: 'c3' }], truncated: false };

// mount: the projects screen at `hash` (set after fakeCtx, which resets the address)
async function mount(hash) {
  const reads = [];
  const routes = {
    '/api/v1/projects/registry': { projects: [], orphans: [], providers: PROVIDERS.providers },
    '/api/v1/settings/tokens': { warn_days: 14, tokens: [] },
    '/api/v1/policy': { hash: 'x', allowlist: [] },
    '/api/v1/providers': PROVIDERS,
  };
  for (const id of ['gl', 'gl2']) routes['/api/v1/providers/' + id + '/groups'] = () => { reads.push(id); return structuredClone(GROUPS); };
  routes['/api/v1/providers/gh/groups'] = () => { reads.push('gh'); return { groups: [{ path: 'SampleUser', kind: 'user' }], truncated: false }; };
  const ctx = fakeCtx(routes, {});
  ctx.reads = reads;
  // docs/58 phase 4: the address of the add wizard (the old ?newproject=1 / ?newgroup=1 queries are translated by router.js)
  await mountAdd(ctx, hash);
  return ctx;
}
const settled = async (ctx) => { await ctx.settle(); await sleep(5); await ctx.settle(); };

test('TestParseProjectsQuery', () => {
  const q = (s) => PR.parseProjectsQuery(new URLSearchParams(s));
  assert.deepEqual(q('newproject=1&provider=gl&group=team%2Fsub'), { mode: 'project', provider: 'gl', group: 'team/sub' });
  assert.deepEqual(q('newproject=1&provider=gh&group=SampleUser'), { mode: 'project', provider: 'gh', group: 'SampleUser' });
  assert.deepEqual(q('newgroup=1&provider=gl&parent=team'), { mode: 'group', provider: 'gl', parent: 'team' });
  assert.deepEqual(q('newgroup=1&provider=gl'), { mode: 'group', provider: 'gl', parent: '' });
  for (const bad of ['', 'newproject=1&provider=gl', 'newproject=2&provider=gl&group=team', 'newproject=1&provider=GL&group=team',
    'newproject=1&provider=gl&group=..%2Fx', 'newproject=1&provider=gl&group=%3Cimg%3E', 'newproject=1&newgroup=1&provider=gl&group=team',
    'newgroup=1&provider=gl&parent=a1%2Fb2%2Fc3%2Fd4', 'newgroup=1&provider=gl&parent=Team', 'newgroup=1&provider=gl&parent=team%2F',
    'newgroup=1&provider=&parent=team', 'newgroup=yes&provider=gl']) {
    assert.equal(q(bad), null, bad);
  }
  assert.equal(PR.parseProjectsQuery(null), null);
  // the reader of the address: the query only
  globalThis.location.hash = '#/projects?newgroup=1&provider=gl';
  assert.equal(ui.routeQuery().get('provider'), 'gl');
  globalThis.location.hash = '#/projects';
  assert.equal([...ui.routeQuery().keys()].length, 0);
});

test('TestNewProjectFormIsFilledFromTheAddress', async () => {
  const ctx = await mount('#/projects/add?source=new&provider=gl2&group=team%2Fsub');
  await until(() => !!byId(ctx.root, 'cp-provider') && byId(ctx.root, 'cp-group').value === 'team/sub', 'filled form');
  assert.equal(byId(ctx.root, 'cp-provider').value, 'gl2');
  assert.deepEqual(ctx.reads, ['gl2'], 'the groups of that provider only');
  assert.ok(!byId(ctx.root, 'cp-name').value, 'nothing else is filled');
  // nothing was proposed or sent
  await settled(ctx);
  assert.equal(ctx.posts.length, 0);
  ctx.leave();
  // a group the list does not have: the form, no group chosen, and why
  const c2 = await mount('#/projects/add?source=new&provider=gl&group=other');
  await until(() => text(c2.root).includes(PR.PREFILL_GROUP_MISSING), 'missing group note');
  assert.equal(byId(c2.root, 'cp-group').value, '');
  assert.equal(c2.posts.length, 0);
  c2.leave();
  // GitHub: an owner
  const c3 = await mount('#/projects/add?source=new&provider=gh&group=SampleUser');
  await until(() => !!byId(c3.root, 'cp-group') && byId(c3.root, 'cp-group').value === 'SampleUser', 'owner');
  c3.leave();
});

test('TestNewGroupFormIsFilledFromTheAddress', async () => {
  const ctx = await mount('#/projects/add?source=new&provider=gl&parent=team%2Fsub');
  await until(() => !!byId(ctx.root, 'cg-parent'), 'group form');
  assert.equal(byId(ctx.root, 'cg-parent').value, 'team/sub');
  assert.ok(!byId(ctx.root, 'cg-name').value);
  assert.ok(text(ctx.root).includes('새 그룹 만들기'));
  await settled(ctx);
  assert.equal(ctx.posts.length, 0);
  ctx.leave();
  // top level
  const c2 = await mount('#/projects/add?source=new&provider=gl&parent=');
  await until(() => !!byId(c2.root, 'cg-parent'), 'group form');
  assert.equal(byId(c2.root, 'cg-parent').value, '');
  c2.leave();
  // a parent the list does not have: the create form says why, no group form
  const c3 = await mount('#/projects/add?source=new&provider=gl&parent=nope');
  await until(() => text(c3.root).includes(PR.PREFILL_PARENT_MISSING), 'missing parent');
  assert.equal(byId(c3.root, 'cg-parent'), undefined);
  c3.leave();
});

test('TestBadOrUnknownPrefillShowsTheFirstStepOrThePlainForm', async () => {
  // no source, an unknown source or a source of nothing useful: the first step, nothing read or sent
  for (const h of ['#/projects/add', '#/projects/add?x=1', '#/projects/add?source=other&provider=gl', '#/projects/add?source=&provider=gl']) {
    const ctx = await mount(h);
    await settled(ctx);
    assert.ok(cardsReady(ctx.root), h);
    assert.equal(byId(ctx.root, 'cp-provider'), undefined, h);
    assert.equal(byId(ctx.root, 'cg-parent'), undefined, h);
    assert.deepEqual(ctx.reads, [], h + ': no group list read');
    assert.equal(ctx.posts.length, 0);
    ctx.leave();
  }
  // a provider or a group that does not fit: the plain create form (never a group form), no group chosen
  for (const h of ['#/projects/add?source=new&provider=nobody&group=team', '#/projects/add?source=new&provider=gl&group=SampleUser%21',
    '#/projects/add?source=new&provider=gh&group=team%2Fsub', '#/projects/add?source=new&provider=gl&parent=..', '#/projects/add?source=new&provider=GL&group=team']) {
    const ctx = await mount(h);
    await until(() => !!byId(ctx.root, 'cp-provider'), h + ': the create form');
    await settled(ctx);
    assert.equal(byId(ctx.root, 'cg-parent'), undefined, h);
    assert.equal(byId(ctx.root, 'cp-group').value, '', h + ': no group chosen');
    assert.equal(ctx.posts.length, 0);
    ctx.leave();
  }
});

test('TestOldQueriesAreTranslatedByTheRouterToTheWizard', async () => {
  const { canonicalHash, parseRoute } = await import('../static/router.js');
  const pairs = [
    ['#/projects?newproject=1&provider=gl2&group=team%2Fsub', '#/projects/add?source=new&provider=gl2&group=team%2Fsub'],
    ['#/projects?newproject=1&provider=gh&group=SampleUser', '#/projects/add?source=new&provider=gh&group=SampleUser'],
    ['#/projects?newgroup=1&provider=gl&parent=team%2Fsub', '#/projects/add?source=new&provider=gl&parent=team%2Fsub'],
    ['#/projects?newgroup=1&provider=gl', '#/projects/add?source=new&provider=gl&parent='],
  ];
  for (const [old, now] of pairs) {
    assert.equal(canonicalHash(old), now, old);
    assert.deepEqual(parseRoute(now), { name: 'projects-add', params: [] });
    // the translated address opens the very same form the old one did
    const ctx = await mount(now);
    await until(() => !!byId(ctx.root, old.includes('newgroup') ? 'cg-parent' : 'cp-provider'), now);
    ctx.leave();
  }
  // a query that is not one of these keeps the list
  for (const h of ['#/projects?x=1', '#/projects?newproject=1', '#/projects?newproject=1&provider=gl', '#/projects?newgroup=1&newproject=1&provider=gl&group=a', '#/projects']) {
    assert.equal(canonicalHash(h), null, h);
  }
});

test('TestParseAddQuery', () => {
  const q = (s) => PR.parseAddQuery(new URLSearchParams(s));
  assert.deepEqual(q('source=new&provider=gl&group=team%2Fsub'), { source: 'new', provider: 'gl', group: 'team/sub', parent: null, path: null });
  assert.deepEqual(q('source=new&provider=gh&group=SampleUser'), { source: 'new', provider: 'gh', group: 'SampleUser', parent: null, path: null });
  assert.deepEqual(q('source=new&provider=gl&parent=team'), { source: 'new', provider: 'gl', group: null, parent: 'team', path: null });
  assert.deepEqual(q('source=new&provider=gl&parent='), { source: 'new', provider: 'gl', group: null, parent: '', path: null });
  assert.deepEqual(q('source=existing&provider=gl&path=team%2Fsub%2Fapp'), { source: 'existing', provider: 'gl', group: null, parent: null, path: 'team/sub/app' });
  assert.deepEqual(q('source=folder'), { source: 'folder', provider: null, group: null, parent: null, path: null });
  assert.deepEqual(q('source=new'), { source: 'new', provider: null, group: null, parent: null, path: null });
  // wrong shapes are dropped value by value; an unknown or missing source is the first step (null)
  assert.equal(q('source=other&provider=gl'), null);
  assert.equal(q('provider=gl'), null);
  assert.equal(q(''), null);
  assert.equal(PR.parseAddQuery(null), null);
  assert.equal(q('source=new&provider=GL&group=team').provider, null);
  assert.equal(q('source=new&provider=gl&group=..%2Fx').group, null);
  assert.equal(q('source=new&provider=gl&parent=a1%2Fb2%2Fc3%2Fd4').parent, null);
  assert.equal(q('source=existing&provider=gl&path=..%2Fx').path, null);
  assert.equal(q('source=existing&provider=gl&path=%3Cimg%3E').path, null);
  assert.equal(q('source=existing&path=team%2Fapp').path, null, 'a path without a provider is dropped');
});
