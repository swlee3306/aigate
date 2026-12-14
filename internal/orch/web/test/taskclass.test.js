// taskclass.test.js: the task class follows the selected repository (kind registered -> class registered,
// legacy project -> the class named like it) and `class:` in a task file's front matter.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { findAll } from './dom-stub.js';
import { fakeCtx, apiError } from './fake-ctx.js';

const { newView, CLASS_AUTO_NOTE, classForProject } = await import('../static/views/new.js');
const { parseTaskFile, EXAMPLE_TEXT } = await import('../static/views/taskimport.js');

const byId = (root, id) => findAll(root, (e) => e.getAttribute('id') === id)[0];
const fire = (node, ev) => { for (const fn of node.listeners[ev] || []) fn({ target: node, preventDefault() {} }); };
const val = (ctx, id) => byId(ctx.root, id).value;
const hand = (ctx, id, v) => { const n = byId(ctx.root, id); n.value = v; fire(n, 'input'); fire(n, 'change'); };
const noteOf = (ctx) => byId(ctx.root, 'f-class-note');
const noteShown = (ctx) => !noteOf(ctx).hidden && noteOf(ctx).textContent;
const mkFile = (src) => {
  const buf = new TextEncoder().encode(src);
  return { name: 'task.md', size: buf.byteLength, arrayBuffer: async () => buf.buffer.slice(buf.byteOffset, buf.byteOffset + buf.byteLength) };
};
const pick = async (ctx, file) => {
  const inp = byId(ctx.root, 'f-import-file');
  inp.files = [file];
  fire(inp, 'change');
  await ctx.settle();
};
const head = (c) => c.repeat(40);
const REPOS = ['/r/film-cam', '/r/toy', '/r/sample-app', '/r/misc', '/r/legacy-other', '/r/app'].map((path, i) => ({ path, head: head('abcdef'[i]), branch: 'main', branches: ['main'] }));
const REG = { projects: [
  { id: 'film-cam', path: '/r/film-cam', kind: 'registered' },
  { id: 'toy', path: '/r/toy', kind: 'legacy' },
  { id: 'sample-app', path: '/r/sample-app', kind: 'legacy' },
  { id: 'other', path: '/r/legacy-other', kind: 'legacy' },
  { id: 'app', path: '/r/app', kind: 'code' },
] };
const POLICY = { hash: 'x', classes: { toy: 'auto', 'sample-app': 'auto', registered: 'auto' } };

async function mount(over, policy, repos) {
  const ctx = fakeCtx({
    '/api/v1/repos': repos || REPOS,
    '/api/v1/policy': policy || POLICY,
    '/api/v1/projects/registry': REG,
    'POST /api/v1/tasks': () => ({ id: 5 }),
    'POST /api/v1/repos/sync': () => ({ status: 'unsupported' }),
    ...(over || {}),
  });
  await newView(ctx);
  await ctx.settle();
  return ctx;
}
const pickRepo = async (ctx, path) => { hand(ctx, 'f-repo', path); await ctx.settle(); };
const regReads = (ctx) => ctx.calls.filter((c) => c === '/api/v1/projects/registry').length;

test('classForProject: registered, legacy by id, everything else nothing', () => {
  assert.equal(classForProject({ id: 'x', kind: 'registered' }), 'registered');
  assert.equal(classForProject({ id: 'toy', kind: 'legacy' }), 'toy');
  assert.equal(classForProject({ id: 'toy', kind: 'code' }), '');
  assert.equal(classForProject(null), '');
  assert.equal(classForProject({ kind: 'legacy' }), '');
});

test('class: the default is the first option, a registered repository chooses registered and says so', async () => {
  const ctx = await mount({}, null, [REPOS[3], ...REPOS.filter((r) => r !== REPOS[3])]);
  assert.equal(val(ctx, 'f-class'), 'sample-app', 'unmatched default repository: the alphabetic default stays');
  assert.equal(noteShown(ctx), false);
  await pickRepo(ctx, '/r/film-cam');
  assert.equal(val(ctx, 'f-class'), 'registered');
  assert.equal(noteShown(ctx), CLASS_AUTO_NOTE);
  assert.equal(CLASS_AUTO_NOTE, '저장소에 맞춰 등급을 정했습니다');
});

test('class: legacy projects toy and sample-app choose their own class', async () => {
  const ctx = await mount({}, null, [REPOS[3], ...REPOS.filter((r) => r !== REPOS[3])]);
  await pickRepo(ctx, '/r/toy');
  assert.equal(val(ctx, 'f-class'), 'toy');
  assert.equal(noteShown(ctx), CLASS_AUTO_NOTE);
  await pickRepo(ctx, '/r/sample-app');
  assert.equal(val(ctx, 'f-class'), 'sample-app');
  await pickRepo(ctx, '/r/film-cam');
  assert.equal(val(ctx, 'f-class'), 'registered');
});

test('class: unmatched, other-kind and class-less legacy repositories change nothing and show no note', async () => {
  const ctx = await mount();
  assert.equal(val(ctx, 'f-class'), 'registered', 'initial state: the default repository film-cam is registered');
  await pickRepo(ctx, '/r/toy');
  assert.equal(val(ctx, 'f-class'), 'toy');
  for (const p of ['/r/misc', '/r/legacy-other', '/r/app']) {
    await pickRepo(ctx, p);
    assert.equal(val(ctx, 'f-class'), 'toy', p);
    assert.equal(noteShown(ctx), false, p + ': no note when nothing was chosen');
  }
});

test('class: a failed registry read is silent; nothing is suggested and no error appears', async () => {
  const ctx = await mount({ '/api/v1/projects/registry': () => { throw apiError(503, 'x', 'SERVER-WORDS'); } });
  assert.equal(val(ctx, 'f-class'), 'sample-app');
  assert.equal(noteShown(ctx), false);
  await pickRepo(ctx, '/r/toy');
  assert.equal(val(ctx, 'f-class'), 'sample-app');
  assert.equal(regReads(ctx), 1, 'one read per form, a failure is cached');
  assert.ok(!ctx.root.textContent.includes('SERVER-WORDS'));
  assert.equal(byId(ctx.root, 'f-problem').hidden, true);
  // a registry without a list is the same
  const odd = await mount({ '/api/v1/projects/registry': { projects: 'x' } });
  assert.equal(val(odd, 'f-class'), 'sample-app');
});

test('class: the registry is read once per form, however often the repository changes', async () => {
  const ctx = await mount();
  for (const p of ['/r/toy', '/r/film-cam', '/r/sample-app', '/r/misc']) await pickRepo(ctx, p);
  assert.equal(regReads(ctx), 1);
  assert.deepEqual(ctx.posts.map((p) => p.path).filter((p) => p !== '/api/v1/repos/sync'), []);
});

test('class: a class the user chose is never replaced; an automatic choice does not count as touched', async () => {
  const ctx = await mount();
  assert.equal(val(ctx, 'f-class'), 'registered');
  await pickRepo(ctx, '/r/toy'); // the automatic choice is replaced by the next automatic one: it was never touched
  assert.equal(val(ctx, 'f-class'), 'toy');
  await pickRepo(ctx, '/r/sample-app');
  assert.equal(val(ctx, 'f-class'), 'sample-app');
  hand(ctx, 'f-class', 'toy'); // by hand
  assert.equal(noteShown(ctx), false, 'the note is about the automatic choice only');
  await pickRepo(ctx, '/r/film-cam');
  assert.equal(val(ctx, 'f-class'), 'toy', 'the hand choice stays');
  assert.equal(noteShown(ctx), false);
  await pickRepo(ctx, '/r/sample-app');
  assert.equal(val(ctx, 'f-class'), 'toy');
});

test('class: a hand choice made before the registry answers wins over it', async () => {
  let go;
  const gate = new Promise((r) => { go = r; });
  const ctx = fakeCtx({
    '/api/v1/repos': REPOS, '/api/v1/policy': POLICY, '/api/v1/projects/registry': async () => { await gate; return REG; },
    'POST /api/v1/repos/sync': () => ({ status: 'unsupported' }),
  });
  await newView(ctx);
  hand(ctx, 'f-class', 'toy');
  go();
  await ctx.settle();
  assert.equal(val(ctx, 'f-class'), 'toy');
  assert.equal(noteShown(ctx), false);
});

test('class: an answer for a repository that is no longer selected is dropped', async () => {
  let go;
  const gate = new Promise((r) => { go = r; });
  const ctx = fakeCtx({
    '/api/v1/repos': REPOS, '/api/v1/policy': POLICY, '/api/v1/projects/registry': async () => { await gate; return REG; },
    'POST /api/v1/repos/sync': () => ({ status: 'unsupported' }),
  });
  await newView(ctx);
  hand(ctx, 'f-repo', '/r/misc'); // unmatched, chosen while the first answer is pending
  go();
  await ctx.settle();
  assert.equal(val(ctx, 'f-class'), 'sample-app');
  assert.equal(noteShown(ctx), false);
});

test('class: only an existing option is chosen', async () => {
  const ctx = await mount({}, { hash: 'x', classes: { toy: 'auto', docs: 'auto' } });
  assert.equal(val(ctx, 'f-class'), 'docs');
  assert.equal(noteShown(ctx), false, 'registered is not a class of this policy');
  await pickRepo(ctx, '/r/toy');
  assert.equal(val(ctx, 'f-class'), 'toy');
});

test('class: free-text mode fills only an empty box (or one still automatic), never typed text', async () => {
  const policy = { hash: 'x', classes: {} };
  const ctx = await mount({}, policy);
  assert.equal(byId(ctx.root, 'f-class').tagName, 'INPUT');
  assert.equal(val(ctx, 'f-class'), 'registered', 'initial: empty box, registered default repository');
  assert.equal(noteShown(ctx), CLASS_AUTO_NOTE);
  await pickRepo(ctx, '/r/toy');
  assert.equal(val(ctx, 'f-class'), 'toy', 'still the automatic text: replaced');
  hand(ctx, 'f-class', 'mine');
  await pickRepo(ctx, '/r/film-cam');
  assert.equal(val(ctx, 'f-class'), 'mine');
  // typed text present at mount time of the registry answer is kept as well
  const t = await mount({}, policy, [REPOS[3], ...REPOS.filter((r) => r !== REPOS[3])]);
  assert.equal(val(t, 'f-class'), '');
  hand(t, 'f-class', 'docs');
  await pickRepo(t, '/r/toy');
  assert.equal(val(t, 'f-class'), 'docs');
});

test('class: the submitted body carries the selected class, unchanged shape', async () => {
  const ctx = await mount();
  assert.equal(val(ctx, 'f-class'), 'registered');
  hand(ctx, 'f-goal', 'g');
  await ctx.settle();
  fire(byId(ctx.root, 'f-submit'), 'click');
  await ctx.settle();
  const posts = ctx.posts.filter((p) => p.path === '/api/v1/tasks');
  assert.equal(posts.length, 1);
  assert.deepEqual(Object.keys(posts[0].body).sort(), ['agent', 'base', 'class', 'prompt', 'repo']);
  assert.equal(posts[0].body.class, 'registered');
  assert.equal(posts[0].body.repo, '/r/film-cam');
  // a hand choice goes through exactly the same way
  const c2 = await mount();
  hand(c2, 'f-class', 'sample-app');
  hand(c2, 'f-goal', 'g');
  await c2.settle();
  fire(byId(c2.root, 'f-submit'), 'click');
  await c2.settle();
  assert.equal(c2.posts.filter((p) => p.path === '/api/v1/tasks')[0].body.class, 'sample-app');
});

test('class: no request kinds besides the existing ones (registry GET once, sync POST per repository)', async () => {
  const ctx = await mount();
  await pickRepo(ctx, '/r/toy');
  assert.deepEqual([...new Set(ctx.calls)].sort(), ['/api/v1/policy', '/api/v1/projects/registry', '/api/v1/repos']);
  assert.deepEqual([...new Set(ctx.posts.map((p) => p.path))], ['/api/v1/repos/sync']);
});

// ---- the file's class ------------------------------------------------------------------

test('parser: class in the front matter is raw text like project and agent', () => {
  const r = parseTaskFile('---\nproject: docs\nclass: registered\nagent: codex\n---\n# 목표\nA');
  assert.equal(r.class, 'registered');
  assert.equal(r.ignored, 0);
  assert.equal(parseTaskFile('---\nclass: "toy"\n---\nGoal: A').class, 'toy');
  const dup = parseTaskFile('---\nclass: a\nclass: b\n---\nGoal: A');
  assert.equal(dup.class, 'a');
  assert.equal(dup.ignored, 1);
  assert.equal(parseTaskFile('Goal: A').class, undefined);
  assert.ok(EXAMPLE_TEXT.split('\n').includes('class: registered'));
  assert.equal(parseTaskFile(EXAMPLE_TEXT).class, 'registered');
});

test('file: a valid class is applied, reported, and counts as chosen', async () => {
  const ctx = await mount();
  await pick(ctx, mkFile('---\nclass: sample-app\n---\n# 목표\nA'));
  assert.equal(val(ctx, 'f-class'), 'sample-app');
  assert.equal(byId(ctx.root, 'f-import-status').textContent, '파일에서 1개 항목을 채웠습니다 (등급 적용)');
  assert.equal(noteShown(ctx), false);
  await pickRepo(ctx, '/r/toy'); // a later repository change must not override the file's class
  assert.equal(val(ctx, 'f-class'), 'sample-app');
});

test('file: an unknown class is ignored and reported; the automatic choice still works afterwards', async () => {
  const ctx = await mount();
  await pick(ctx, mkFile('---\nclass: nope\n---\n# 목표\nA'));
  assert.equal(val(ctx, 'f-class'), 'registered');
  assert.equal(byId(ctx.root, 'f-import-status').textContent, '파일에서 1개 항목을 채웠습니다 (등급 무시)');
  await pickRepo(ctx, '/r/toy');
  assert.equal(val(ctx, 'f-class'), 'toy', 'an ignored class does not count as chosen');
});

test('file: free-text mode accepts a class that fits CLASS_RE and ignores one that does not', async () => {
  const policy = { hash: 'x', classes: {} };
  const ctx = await mount({}, policy);
  await pick(ctx, mkFile('---\nclass: my-docs\n---\n# 목표\nA'));
  assert.equal(val(ctx, 'f-class'), 'my-docs');
  assert.ok(byId(ctx.root, 'f-import-status').textContent.includes('등급 적용'));
  const bad = await mount({}, policy);
  await pick(bad, mkFile('---\nclass: Bad Class!\n---\n# 목표\nA'));
  assert.equal(val(bad, 'f-class'), 'registered', 'the automatic value stays');
  assert.ok(byId(bad.root, 'f-import-status').textContent.includes('등급 무시'));
});

test('file: project and class together: the project picks the repository (and its class), the file class wins', async () => {
  const ctx = await mount();
  await pick(ctx, mkFile('---\nproject: toy\nclass: sample-app\nagent: codex\n---\n# 목표\nA'));
  assert.equal(val(ctx, 'f-repo'), '/r/toy');
  assert.equal(val(ctx, 'f-class'), 'sample-app', 'not toy: the file wins over the repository');
  assert.equal(val(ctx, 'f-agent'), 'codex');
  assert.equal(byId(ctx.root, 'f-import-status').textContent, '파일에서 1개 항목을 채웠습니다 (프로젝트 적용, 에이전트 적용, 등급 적용)');
  assert.equal(noteShown(ctx), false);
  // a project alone picks the repository's class
  const p = await mount();
  await pick(p, mkFile('---\nproject: toy\n---\n# 목표\nA'));
  assert.equal(val(p, 'f-class'), 'toy');
  assert.equal(noteShown(p), CLASS_AUTO_NOTE);
  assert.equal(regReads(p), 1);
});
