// ia_project.test.js: docs/58 phase 4 (프로젝트 상세 + 프로젝트 추가 마법사).
// (a) routes: #/projects/<id> and #/projects/add, the menu highlight, the old queries translated;
// (b) the project screen: head, recent tasks (that project's only, at most 10), the switches (existing flows, same
//     bodies), the repository, the danger zone, the empty state, hostile strings;
// (c) the add wizard: its steps, the address, a finished add opening the project with a hint;
// (d) the task list: project filter, search, the ?project= address; the new-task form preselecting a repository;
// (e) the CSS block and the no-inline-style rule for the new files.
// The signed flows themselves (facts before signing, hash re-check, inline signing screen, no value leakage) are the
// ones tested in projects.test.js, w3e.test.js, delete.test.js and switches.test.js, which mount these same screens.
import { test, beforeEach, after } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { webcrypto } from 'node:crypto';
import { findAll } from './dom-stub.js';
import { fakeCtx, apiError, doc } from './fake-ctx.js';
import { mountAdd, openSource, mountDetail, cardsReady, listReady, until, byData } from './project-mounts.js';

const fx = (n) => JSON.parse(readFileSync(new URL('./fixtures/' + n, import.meta.url), 'utf8'));
const src = (n) => readFileSync(new URL('../static/' + n, import.meta.url), 'utf8');
const wa = await import('../static/webauthn.js');
const R = await import('../static/router.js');
const PRJ = await import('../static/views/projects.js');
const PD = await import('../static/views/project.js');
const TK = await import('../static/views/tasks.js');
const NEW = await import('../static/views/new.js');

const text = (n) => n.textContent.replace(/\s+/g, ' ').trim();
const buttons = (root) => findAll(root, (e) => e.tagName === 'BUTTON');
const byLabel = (root, label) => buttons(root).filter((b) => text(b).startsWith(label));
const byKey = (root, k) => findAll(root, (e) => e.getAttribute('data-focus-key') === k)[0];
const byId = (root, id) => findAll(root, (e) => e.getAttribute('id') === id)[0];
const click = (b) => { for (const f of b.listeners.click || []) f({ target: b, preventDefault() {} }); };
const fire = (n, ev, extra) => { for (const f of n.listeners[ev] || []) f({ target: n, preventDefault() {}, ...(extra || {}) }); };
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const made = [];
const track = (c) => { made.push(c); return c; };
after(() => { for (const c of made) c.leave(); }); // pollers and timers end with the test file
const SECRET = '<img src=x onerror=alert(1)> javascript:alert(1) SERVER-WORDS';
const SESSION = { principal: 'phone', kind: 'session', expires: '2026-11-10T00:00:00Z' };
const CRED = new Uint8Array(32).fill(7);
const toAB = (b) => { const x = new Uint8Array(b); return x.buffer.slice(x.byteOffset, x.byteOffset + x.byteLength); };
beforeEach(() => {
  wa.configure({
    credentials: { async get() { return { type: 'public-key', rawId: toAB(CRED), response: { authenticatorData: toAB([1]), clientDataJSON: toAB([2]), signature: toAB([3]) } }; }, async create() { throw new Error('x'); } },
    subtle: webcrypto.subtle,
  });
});

// ---- fixtures -----------------------------------------------------------------------

const PROVIDERS = [{ id: 'gh', kind: 'github', base_url: 'https://github.com', ssh_url: 'ssh://git@github.com', token_ref: 'gh', in_use: true }];
const row = (id, over) => ({ id, path: '/srv/repos/' + id, kind: 'docs', ai_context: false, provider: null, gitlab: null, auto_merge: { enabled: false }, origin: 'unknown', cloned: true, ...over });
const SW = { pr: true, review_openai: true, review_claude: false, review_codex: false };
const PROJECTS = [
  row('webapp', { provider: 'gh', gitlab: { project: 'octo/webapp', project_id: 3 }, origin: 'created', switches: SW }),
  row('plain'), // no repository: 저장소 연결
  row('lost', { provider: 'gh', gitlab: { project: 'octo/lost', project_id: 4 }, origin: 'linked', cloned: false, switches: { pr: false, review_openai: false, review_claude: false, review_codex: false } }),
  row('odd-one', { path: '/srv/repos/<img src=x onerror=alert(1)>', kind: '<b>kind</b>', ai_context: true, provider: 'gh', gitlab: { project: 'octo/<script>x</script>', project_id: 9 }, origin: 'linked', switches: SW }),
];
const REG = (over) => ({ projects: PROJECTS, providers: PROVIDERS, orphans: [], auto_merge_global: { enabled: false, max_per_day: 5 }, ...(over || {}) });
const POLICY = fx('policy-switches.json');
const task = (id, repo, state, prompt) => ({ id, repo, base: 'main', prompt: prompt || 'task ' + id, class: 'docs', agent: 'claude', state: state || 'done', attempts: 1, created_at: '2026-11-18T09:00:00Z', updated_at: '2026-11-18T10:' + String(id % 60).padStart(2, '0') + ':00Z' });
const TASKS = [
  ...Array.from({ length: 12 }, (_, i) => task(i + 1, '/srv/repos/webapp', i % 3 === 0 ? 'failed' : 'done', i === 4 ? SECRET : 'webapp 작업 ' + (i + 1))),
  task(20, '/srv/repos/lost', 'running', 'lost 작업'),
  task(21, '/srv/elsewhere/other', 'done', 'other 작업'),
];

function ctxOf(over, extra) {
  return track(fakeCtx({
    '/api/v1/projects/registry': () => REG(),
    '/api/v1/policy': POLICY,
    '/api/v1/providers': { providers: PROVIDERS },
    '/api/v1/tasks': () => TASKS,
    '/api/v1/auth/signers': { signers: [{ id: 'phone', credential_id: wa.b64uEncode(CRED), label: 'x' }] },
    ...(over || {}),
  }, { session: SESSION, ...(extra || {}) }));
}

// ---- (a) routes ---------------------------------------------------------------------

test('TestProjectRoutesAndHighlight', () => {
  assert.deepEqual(R.parseRoute('#/projects'), { name: 'projects', params: [] });
  assert.deepEqual(R.parseRoute('#/projects/add'), { name: 'projects-add', params: [] });
  assert.deepEqual(R.parseRoute('#/projects/add?source=new&provider=gl'), { name: 'projects-add', params: [] });
  assert.deepEqual(R.parseRoute('#/projects/webapp'), { name: 'project', params: ['webapp'] });
  assert.deepEqual(R.parseRoute('#/projects/a-b-9?added=1'), { name: 'project', params: ['a-b-9'] });
  assert.deepEqual(R.parseRoute('#/projects/webapp/'), { name: 'project', params: ['webapp'] });
  for (const bad of ['#/projects/Webapp', '#/projects/9a', '#/projects/a_b', '#/projects/a.b', '#/projects/' + 'a'.repeat(41), '#/projects/a/b', '#/projects/add/x',
    '#/projects/%3Cimg%3E', '#/projects/..', '#/projects//x']) {
    assert.deepEqual(R.parseRoute(bad), { name: 'notfound', params: [] }, bad);
  }
  assert.ok(R.parseRoute('#/projects/' + 'a'.repeat(40)).name === 'project');
  // the menu item lit for the three screens is 프로젝트
  for (const n of ['projects', 'project', 'projects-add']) assert.equal(R.navItem(n), 'projects', n);
  // the id pattern is the one of the registry (a test pins that the router's copy agrees with projects.js)
  assert.equal(R.PROJECT_ID_RE.source, PRJ.SUBJECT_RE.source);
  // the new addresses are canonical (nothing to rewrite), and every old query keeps its address
  for (const h of ['#/projects', '#/projects/add', '#/projects/add?source=existing', '#/projects/webapp', '#/projects/webapp?added=1']) assert.equal(R.canonicalHash(h), null, h);
  assert.equal(R.canonicalHash('#/projects/'), '#/projects');
  assert.equal(R.canonicalHash('#/projects/Webapp'), null, 'an unknown address is left alone');
});

// ---- (b) the project screen ---------------------------------------------------------

test('TestProjectScreenHeadAndSections', async () => {
  const ctx = await mountDetail(ctxOf(), 'webapp');
  assert.equal(text(findAll(ctx.root, (e) => e.tagName === 'H1')[0]), 'webapp');
  assert.match(text(findAll(ctx.root, (e) => e.getAttribute('data-project-where') !== null)[0]), /^제공자 gh · 저장소 octo\/webapp$/);
  // the head's button starts a task in this project; the address carries the id
  const nt = byKey(ctx.root, 'new-task');
  assert.equal(text(nt), '작업 만들기');
  click(nt);
  assert.deepEqual(ctx.nav, ['#/tasks/new?project=webapp']);
  // the sections, in order, each with its own heading
  const heads = findAll(ctx.root, (e) => e.tagName === 'H2').map(text);
  assert.deepEqual(heads, ['최근 작업', '기능 스위치', '저장소', '위험 구역']);
  assert.deepEqual(findAll(ctx.root, (e) => e.tagName === 'SECTION').map((e) => e.getAttribute('data-section')), ['tasks', 'switches', 'repo', 'danger']);
  for (const s of findAll(ctx.root, (e) => e.tagName === 'SECTION')) assert.ok(byId(ctx.root, s.getAttribute('aria-labelledby')), 'labelled by its heading');
  // a project that does not exist: a fixed sentence and the way back
  const none = await mountDetail(ctxOf(), 'nobody');
  assert.equal(byData(none.root, 'project-missing').length, 1);
  assert.equal(findAll(none.root, (e) => e.tagName === 'A' && e.getAttribute('href') === '#/projects').length > 0, true);
  assert.equal(byData(none.root, 'section').length, 0, 'no sections for a missing project');
  // the registry could not be read: the shared error pane (fixed words, never the server's)
  const bad = track(fakeCtx({ '/api/v1/projects/registry': () => { throw apiError(502, 'broker_error', SECRET); } }, { session: SESSION }));
  await mountDetail(bad, 'webapp');
  assert.ok(text(bad.root).includes('불러오지 못했습니다'));
  assert.ok(!text(bad.root).includes('SERVER-WORDS'));
});

test('TestProjectScreenRecentTasks', async () => {
  const ctx = await mountDetail(ctxOf(), 'webapp');
  const items = findAll(ctx.root, (e) => e.tagName === 'LI' && e.getAttribute('data-task') !== null);
  // only this project's tasks (12 of them), newest first, at most 10; the others (lost, elsewhere) are not here
  assert.equal(PD.RECENT_MAX, 10);
  assert.deepEqual(items.map((li) => li.getAttribute('data-task')), ['12', '11', '10', '9', '8', '7', '6', '5', '4', '3']);
  assert.ok(items.every((li) => /^#\d+/.test(text(li))));
  assert.ok(!text(ctx.root).includes('lost 작업') && !text(ctx.root).includes('other 작업'));
  // every task is a link to its page, the fixed address of a checked id
  const links = findAll(ctx.root, (e) => e.tagName === 'A' && /^#\/tasks\/\d+$/.test(e.getAttribute('href') || ''));
  assert.equal(links.length, 10);
  assert.equal(links[0].getAttribute('href'), '#/tasks/12');
  // the way to the whole list: the task list filtered by this project, with the count when there are more
  const all = byKey(ctx.root, 'all-tasks');
  assert.equal(text(all), '작업 목록에서 전체 보기');
  assert.ok(text(all.parentNode).includes('(12건)'));
  click(all);
  assert.deepEqual(ctx.nav, ['#/tasks?project=webapp']);
  // hostile task text stays text
  assert.ok(text(ctx.root).includes('<img src=x onerror=alert(1)>'));
  assert.equal(findAll(ctx.root, (e) => ['IMG', 'SCRIPT', 'IFRAME'].includes(e.tagName)).length, 0);
  // the read is made once per visit, not polled
  assert.equal(ctx.calls.filter((c) => c === '/api/v1/tasks').length, 1);
  assert.equal(ctx.pollers.length, 0);
  // projectTasks keeps the rule in one place
  assert.deepEqual(PD.projectTasks(TASKS, '/srv/repos/lost').rows.map((t) => t.id), [20]);
  assert.deepEqual(PD.projectTasks(TASKS, '').rows, []);
  assert.deepEqual(PD.projectTasks(null, '/x'), { rows: [], total: 0 });
  assert.equal(PD.projectTasks(TASKS, '/srv/repos/webapp').total, 12);
});

test('TestProjectScreenEmptyStateAndTaskFailure', async () => {
  // no task ran in this folder: the fixed sentence, 작업 만들기 named in bold, and no link to an empty list
  const ctx = await mountDetail(ctxOf(), 'plain');
  const empty = byData(ctx.root, 'tasks', 'empty')[0];
  assert.equal(text(empty), '아직 작업이 없습니다. 작업 만들기로 시작하세요');
  assert.equal(text(findAll(empty, (e) => e.tagName === 'STRONG')[0]), '작업 만들기');
  assert.equal(byKey(ctx.root, 'all-tasks'), undefined);
  assert.equal(findAll(ctx.root, (e) => e.tagName === 'LI' && e.getAttribute('data-task') !== null).length, 0);
  assert.equal(text(byKey(ctx.root, 'new-task')), '작업 만들기', 'the head button is still there');
  // the task list could not be read: said in its section, the rest of the page works
  const f = await mountDetail(ctxOf({ '/api/v1/tasks': () => { throw apiError(503, 'x', SECRET); } }), 'webapp');
  assert.equal(byData(f.root, 'tasks', 'failed').length, 1);
  assert.ok(!text(f.root).includes('SERVER-WORDS'));
  assert.deepEqual(findAll(f.root, (e) => e.tagName === 'H2').map(text), ['최근 작업', '기능 스위치', '저장소', '위험 구역']);
  // a non-list answer reads as "no tasks"
  const odd = await mountDetail(ctxOf({ '/api/v1/tasks': () => ({ nope: 1 }) }), 'webapp');
  assert.equal(byData(odd.root, 'tasks', 'empty').length, 1);
});

test('TestProjectScreenSwitchesUseTheExistingFlows', async () => {
  const ctx = await mountDetail(ctxOf({ 'POST /api/v1/projects/propose': () => { throw apiError(503, 'broker_unavailable'); } }), 'webapp');
  const li = (f) => findAll(ctx.root, (e) => e.tagName === 'LI' && e.getAttribute('data-switch') === f)[0];
  assert.deepEqual(findAll(ctx.root, (e) => e.tagName === 'LI' && e.getAttribute('data-switch') !== null).map((e) => e.getAttribute('data-switch')),
    ['pr', 'review_openai', 'review_claude', 'review_codex', 'auto_revise', 'merge_on_pass', 'ai_context']);
  // 병합 요청 만들기 on this screen; the signed confirmation keeps the server's name (SWITCH_LABELS)
  assert.ok(text(li('pr')).includes('병합 요청 만들기') && li('pr').getAttribute('data-state') === 'on');
  assert.equal(PRJ.SWITCH_LABELS.pr, 'PR 만들기');
  assert.equal(PRJ.SWITCH_DETAIL_LABELS.pr, '병합 요청 만들기');
  assert.deepEqual(Object.keys(PRJ.SWITCH_DETAIL_LABELS), PRJ.SWITCH_FLAGS);
  // turning one ON proposes the very body the list's menu proposed (set_flag, the flag, value true)
  click(byKey(ctx.root, 'sw-review_claude'));
  await until(() => ctx.posts.length === 1, 'propose');
  assert.deepEqual(ctx.posts[0].path, '/api/v1/projects/propose');
  assert.deepEqual(ctx.posts[0].body, { action: 'set_flag', subject: 'webapp', fields: { flag: 'review_claude', value: true } });
  assert.equal(ctx.posts[0].opts.noRetry429, true);
  // the AI transfer toggle proposes ai_context with the opposite value (both ways are signed)
  await ctx.settle();
  click(byKey(ctx.root, 'toggle-ai'));
  await until(() => ctx.posts.length === 2, 'propose ai');
  assert.deepEqual(ctx.posts[1].body, { action: 'set_flag', subject: 'webapp', fields: { flag: 'ai_context', value: true } });
  // turning one OFF asks first and sends nothing until the question is answered (the existing confirmation)
  await ctx.settle();
  click(byKey(ctx.root, 'sw-pr'));
  assert.equal(ctx.posts.length, 2);
  const dlgs = doc.body.children.filter((c) => (c.getAttribute('class') || '').includes('ui-dialog-backdrop'));
  assert.equal(dlgs.length, 1);
  ctx.leave();
  assert.equal(doc.body.children.filter((c) => (c.getAttribute('class') || '').includes('ui-dialog-backdrop')).length, 0, 'leaving closes the question');
});

test('TestProjectScreenRepositoryAndAttach', async () => {
  // a linked, cloned project: the facts, no attach button, no clone button
  const linked = await mountDetail(ctxOf(), 'webapp');
  const sec = byData(linked.root, 'section', 'repo')[0];
  assert.ok(text(sec).includes('octo/webapp') && text(sec).includes('/srv/repos/webapp'));
  assert.equal(byData(sec, 'clone', 'ok').length, 1);
  assert.equal(byKey(linked.root, 'attach'), undefined);
  assert.equal(byKey(linked.root, 'clone'), undefined);
  // linked but not cloned: the clone button (no signature) is here
  const lost = await mountDetail(ctxOf(), 'lost');
  assert.equal(byData(lost.root, 'clone', 'none').length, 1);
  assert.ok(byKey(lost.root, 'clone'));
  // not linked to a provider: 저장소 연결 opens the existing attach form on this screen; cancel comes back here
  const plain = await mountDetail(ctxOf(), 'plain');
  assert.equal(byData(plain.root, 'section', 'switches').length, 1);
  assert.equal(byData(plain.root, 'note', 'no-switches').length, 1);
  click(byKey(plain.root, 'attach'));
  await until(() => !!byId(plain.root, 'lk-remote'), 'attach form');
  assert.equal(findAll(plain.root, (e) => e.tagName === 'H1')[0].textContent, '저장소 연결');
  click(byLabel(plain.root, '취소')[0]);
  await until(() => byData(plain.root, 'section', 'repo').length === 1, 'back on the project screen');
  assert.equal(findAll(plain.root, (e) => e.tagName === 'H1')[0].textContent, 'plain');
});

test('TestProjectScreenDangerZoneNamedButtons', async () => {
  const pv = (id, over) => ({
    id, origin: 'created', legacy: false, has_remote: true, remote_key_may_remain: true, remote_deleted_at: null, static_remote: false, busy: false, busy_unknown: false,
    folder_exists: true, is_git_repo: true, local_removable: true, key_dir_exists: true, size_bytes: 1024, size_known: true, unpushed_commits: 0, unpushed_known: true,
    changed_files: 0, changed_known: true, detach_key_available: false, deploy_key_title: null, deploy_key_fingerprint: null, deploy_key_shared: false, ...(over || {}),
  });
  const reg = REG({ projects: [row('mine', { provider: 'gh', gitlab: { project: 'octo/mine', project_id: 5 }, origin: 'created', cloned: true }), row('toy', { origin: 'legacy' })] });
  const routes = { '/api/v1/projects/registry': () => reg, '/api/v1/projects/mine/removal-preview': () => pv('mine'), '/api/v1/projects/toy/removal-preview': () => pv('toy', { origin: 'legacy', legacy: true, has_remote: false }) };
  const label = (b) => text(b);
  // the three buttons, each named for what it removes (never a bare 삭제)
  const c = await mountDetail(ctxOf(routes), 'mine');
  const zone = byData(c.root, 'section', 'danger')[0];
  assert.deepEqual(buttons(zone).map(label), ['프로젝트 삭제… (mine)', '등록 정보만 지우기… (mine)', '저장소 삭제… (mine)']);
  // 프로젝트 삭제…: the existing choices, inline
  click(byKey(c.root, 'delete'));
  await until(() => byData(c.root, 'choice').length >= 2, 'choices');
  assert.ok(byKey(c.root, 'choice-local') && byKey(c.root, 'choice-remote'));
  assert.equal(c.calls.filter((x) => /removal-preview/.test(x)).length, 0, 'the choices read nothing yet');
  // 등록 정보만 지우기…: straight to the preview of the local removal (the same screen, facts, signature)
  const c2 = await mountDetail(ctxOf(routes), 'mine');
  click(byKey(c2.root, 'delete-local'));
  await until(() => !!byKey(c2.root, 'propose'), 'local preview');
  assert.equal(byKey(c2.root, 'propose').getAttribute('data-action'), 'remove_project');
  assert.equal(c2.calls.filter((x) => x === '/api/v1/projects/mine/removal-preview').length, 1);
  assert.equal(c2.posts.length, 0, 'nothing proposed or signed by opening it');
  // 저장소 삭제…: straight to the remote deletion preview
  const c3 = await mountDetail(ctxOf(routes), 'mine');
  click(byKey(c3.root, 'delete-remote'));
  await until(() => !!byKey(c3.root, 'propose'), 'remote preview');
  assert.equal(byKey(c3.root, 'propose').getAttribute('data-action'), 'delete_remote_repo');
  assert.equal(c3.posts.length, 0);
  // a project that came from the start has no 저장소 삭제 button: the reason is the existing sentence
  const c4 = await mountDetail(ctxOf(routes), 'toy');
  assert.deepEqual(buttons(byData(c4.root, 'section', 'danger')[0]).map(label), ['프로젝트 삭제… (toy)', '등록 정보만 지우기… (toy)']);
  assert.match(text(byData(c4.root, 'note', 'no-remote-delete')[0]), /저장소 삭제 없음: 처음부터 있던 프로젝트입니다/);
  // busy (a clone is running): all three are off with the one fixed reason
  let release;
  const gate = new Promise((r) => { release = r; });
  const c5 = await mountDetail(ctxOf({ ...routes, '/api/v1/projects/registry': () => REG({ projects: [row('mine', { provider: 'gh', gitlab: { project: 'octo/mine', project_id: 5 }, origin: 'created', cloned: false })] }),
    'POST /api/v1/projects/mine/clone': async () => { await gate; return {}; } }), 'mine');
  click(byKey(c5.root, 'clone'));
  await until(() => byKey(c5.root, 'delete').hasAttribute('disabled'), 'disabled');
  for (const k of ['delete', 'delete-local', 'delete-remote']) assert.ok(byKey(c5.root, k).hasAttribute('disabled'), k);
  assert.equal(byData(c5.root, 'note', 'no-remote-delete').length, 0);
  release();
});

test('TestProjectScreenHostileStringsAreText', async () => {
  const ctx = await mountDetail(ctxOf(), 'odd-one');
  const all = findAll(ctx.root, () => true);
  assert.equal(all.filter((e) => ['IMG', 'SCRIPT', 'IFRAME', 'B'].includes(e.tagName)).length, 0, 'no element from data');
  assert.ok(text(ctx.root).includes('<img src=x onerror=alert(1)>'), 'the path is shown as text');
  assert.ok(text(ctx.root).includes('octo/<script>x</script>'));
  for (const e of all) {
    for (const [k, v] of e.attrs) {
      assert.ok(!/onerror|<img|<script/.test(k + '=' + v), 'attribute ' + k + '=' + v);
      assert.ok(!k.startsWith('on'), k);
    }
  }
  // links are fixed addresses
  for (const a of findAll(ctx.root, (e) => e.tagName === 'A')) assert.match(a.getAttribute('href'), /^#\/(projects|tasks\/\d+)$/);
  // a project id that is not an id gets no screen at all (the router says notfound; the view itself shows nothing about it)
  const weird = await mountDetail(ctxOf(), 'X<b>');
  assert.equal(byData(weird.root, 'section').length, 0);
  assert.equal(byKey(weird.root, 'new-task'), undefined, 'no 작업 만들기 for a bad id');
  assert.equal(findAll(weird.root, (e) => e.tagName === 'B').length, 0);
});

test('TestProjectScreenAddedHint', async () => {
  const ctx = await mountDetail(ctxOf(), 'webapp', '#/projects/webapp?added=1');
  const hint = byData(ctx.root, 'added')[0];
  assert.ok(hint);
  assert.equal(text(hint), '프로젝트를 추가했습니다. 이 프로젝트에 작업 만들기로 첫 작업을 시작하세요');
  assert.equal(text(findAll(hint, (e) => e.tagName === 'STRONG')[0]), '작업 만들기');
  const plain = await mountDetail(ctxOf(), 'webapp');
  assert.equal(byData(plain.root, 'added').length, 0, 'no hint without the query');
  const wrong = await mountDetail(ctxOf(), 'webapp', '#/projects/webapp?added=yes');
  assert.equal(byData(wrong.root, 'added').length, 0);
});

test('TestProjectScreenFlowReturnsHere', async () => {
  // a signed change started here ends here: the facts screen, cancel, the same project screen again
  const ctx = await mountDetail(ctxOf({ 'POST /api/v1/projects/propose': async (body) => {
    const change = await PRJ.computeChange(body.action, body.subject, body.fields);
    const base = fx(body.fields.value ? 'projects-propose-setflag.json' : 'projects-propose-setflag-off.json');
    return { action: body.action, subject: body.subject, fields: structuredClone(body.fields), change, request: base.request, issued: base.issued,
      message: 'aigate-registry-v1\naction: ' + body.action + '\nsubject: ' + body.subject + '\nchange: ' + change + '\nrequest: ' + base.request + '\nissued: ' + base.issued + '\n', preview: base.preview.slice() };
  } }), 'webapp');
  click(byKey(ctx.root, 'toggle-ai'));
  await until(() => byLabel(ctx.root, '패스키로 승인').length === 1, 'the facts screen');
  assert.equal(findAll(ctx.root, (e) => e.tagName === 'H1')[0].textContent, '변경 내용 확인');
  click(byLabel(ctx.root, '취소')[0]);
  await until(() => byData(ctx.root, 'section', 'danger').length === 1, 'the project screen again');
  assert.equal(findAll(ctx.root, (e) => e.tagName === 'H1')[0].textContent, 'webapp');
  assert.equal(ctx.posts.filter((p) => p.path === '/api/v1/projects/apply').length, 0, 'nothing applied');
});

// ---- (c) the add wizard -------------------------------------------------------------

const wizardCtx = (over) => ctxOf({
  '/api/v1/providers': { providers: PROVIDERS },
  '/api/v1/providers/gh/groups': { groups: [{ path: 'SampleUser', kind: 'user' }, { path: 'acme-org', kind: 'org' }], truncated: false },
  '/api/v1/providers/gh/repos?page=1': () => ({ provider: 'gh', repos: [{ path: 'octo/Hello-World', name: 'Hello-World', id: 1, private: false, archived: false, added: false, project: '' }], page: 1, has_more: false, truncated: false }),
  '/api/v1/projects/candidates': fx('projects-candidates.json'),
  ...(over || {}),
});

test('TestWizardFirstStepThreeCards', async () => {
  const ctx = await mountAdd(wizardCtx());
  assert.equal(text(findAll(ctx.root, (e) => e.tagName === 'H1')[0]), '프로젝트 추가');
  const cards = byData(ctx.root, 'source').filter((e) => e.tagName === 'BUTTON');
  assert.deepEqual(cards.map((c) => c.getAttribute('data-source')), ['new', 'existing', 'folder']);
  assert.deepEqual(cards.map((c) => text(c)), [
    '새 저장소 만들기GitLab·GitHub에 빈 저장소를 만들어 이 서버에 복제하고 등록합니다',
    '기존 저장소 가져오기제공자에 이미 있는 저장소를 골라 프로젝트로 가져옵니다',
    '서버 폴더 등록이 서버의 허용된 폴더에 있는 저장소를 등록합니다',
  ]);
  // the old names are gone from the screen (glossary): nothing says 새 프로젝트 만들기 or 기존 저장소 연결
  assert.ok(!/새 프로젝트 만들기|기존 저장소 연결/.test(text(ctx.root)));
  // nothing is read for a card until it is pressed
  assert.equal(ctx.posts.length, 0);
  assert.equal(ctx.calls.filter((c) => c !== '/api/v1/projects/registry').length, 0);
  // a link back to the list
  assert.equal(byKey(ctx.root, 'to-list').getAttribute('href'), '#/projects');
  // each card opens its own screen (new: the create form; existing: the picker; folder: the folder form)
  for (const [source, ready, h1] of [
    ['new', (c) => !!byId(c.root, 'cp-name'), '새 저장소 만들기'],
    ['existing', (c) => byData(c.root, 'rp-row').length > 0, '기존 저장소 가져오기'],
    ['folder', (c) => !!byId(c.root, 'p-cand'), '서버 폴더 등록'],
  ]) {
    const c = await mountAdd(wizardCtx());
    openSource(c, source);
    await until(() => ready(c), source);
    assert.equal(text(findAll(c.root, (e) => e.tagName === 'H1')[0]), h1, source);
    assert.deepEqual(c.setQueries, ['#/projects/add?source=' + source], 'the address follows the card');
    c.leave();
  }
  ctx.leave();
});

test('TestWizardAddressOpensASourceAndUnknownValuesAreTheFirstStep', async () => {
  // source=folder / existing / new from the address; nothing is sent
  const f = await mountAdd(wizardCtx(), '#/projects/add?source=folder');
  await until(() => !!byId(f.root, 'p-cand'), 'folder');
  assert.equal(f.posts.length, 0);
  assert.deepEqual(f.setQueries, [], 'reading the address does not write it');
  const e = await mountAdd(wizardCtx(), '#/projects/add?source=existing&provider=gh');
  await until(() => byData(e.root, 'rp-row').length === 1, 'repos');
  assert.equal(byId(e.root, 'rp-provider').value, 'gh', 'the provider from the address is chosen');
  // existing + provider + path: the link form opens filled in (provider and path validated against the list read)
  const p = await mountAdd(wizardCtx(), '#/projects/add?source=existing&provider=gh&path=octo%2FHello-World');
  await until(() => !!byId(p.root, 'lk-remote'), 'link form');
  assert.equal(byId(p.root, 'lk-provider').value, 'gh');
  assert.equal(byId(p.root, 'lk-remote').value, 'octo/Hello-World');
  assert.equal(byId(p.root, 'lk-name').value, 'hello-world');
  assert.equal(p.posts.length, 0, 'nothing is proposed by the address');
  assert.equal(text(findAll(p.root, (x) => x.tagName === 'H1')[0]), '기존 저장소 가져오기');
  // a path that does not fit the provider's kind is not filled in: the picker, with the fixed reason
  const bad = await mountAdd(wizardCtx(), '#/projects/add?source=existing&provider=gh&path=a%2Fb%2Fc');
  await until(() => byData(bad.root, 'rp-row').length === 1, 'picker');
  assert.equal(byId(bad.root, 'lk-remote'), undefined);
  assert.equal(text(byData(bad.root, 'rp-error', 'pick')[0]), PRJ.REPO_TEXT.badPath);
  // an unknown source, no source or nonsense: the first step, nothing read
  for (const h of ['#/projects/add?source=other', '#/projects/add?source=', '#/projects/add?provider=gh', '#/projects/add?source=NEW']) {
    const c = await mountAdd(wizardCtx(), h);
    await c.ready;
    assert.ok(cardsReady(c.root), h);
    assert.equal(c.calls.filter((x) => x !== '/api/v1/projects/registry').length, 0, h);
    c.leave();
  }
});

test('TestWizardFinishedAddOpensTheProjectWithAHint', async () => {
  // a folder registered: the result says so, and the new project's screen is opened (a fixed address with the id this page sent)
  const reg = fx('projects-propose-register.json');
  const ctx = await mountAdd(ctxOf({
    '/api/v1/projects/candidates': fx('projects-candidates.json'),
    'POST /api/v1/projects/propose': async (body) => {
      const change = await PRJ.computeChange(body.action, body.subject, body.fields);
      return { action: body.action, subject: body.subject, fields: structuredClone(body.fields), change, request: reg.request, issued: reg.issued,
        message: 'aigate-registry-v1\naction: ' + body.action + '\nsubject: ' + body.subject + '\nchange: ' + change + '\nrequest: ' + reg.request + '\nissued: ' + reg.issued + '\n', preview: reg.preview.slice() };
    },
    'POST /api/v1/projects/apply': () => fx('projects-apply-ok.json'),
  }));
  openSource(ctx, 'folder');
  await until(() => !!byId(ctx.root, 'p-cand'), 'folder form');
  assert.deepEqual(ctx.nav, []);
  click(byLabel(ctx.root, '변경 내용 확인')[0]);
  await until(() => byLabel(ctx.root, '패스키로 승인').length === 1, 'sign');
  assert.deepEqual(ctx.nav, [], 'nothing opens before the change is applied');
  click(byLabel(ctx.root, '패스키로 승인')[0]);
  await until(() => ctx.nav.length === 1, 'the project opens');
  assert.deepEqual(ctx.nav, ['#/projects/notes?added=1']);
  // the result screen's own button goes to the same place
  assert.ok(text(ctx.root).includes('프로젝트를 등록했습니다'));
  const btn = byLabel(ctx.root, '프로젝트 보기')[0];
  assert.ok(btn);
  click(btn);
  assert.deepEqual(ctx.nav, ['#/projects/notes?added=1', '#/projects/notes?added=1']);
  // and that screen shows the hint
  const d = await mountDetail(ctxOf(), 'webapp', '#/projects/webapp?added=1');
  assert.equal(byData(d.root, 'added').length, 1);
  ctx.leave();
});

// ---- (d) the task list and the new-task form ----------------------------------------

async function mountTasks(hash, over, extra) {
  const routes = { '/api/v1/projects/registry': () => REG(), '/api/v1/tasks': () => TASKS, ...(over || {}) };
  const ctx = track(fakeCtx(routes, { session: SESSION, ...(extra || {}) }));
  globalThis.location._hash = hash;
  ctx.setQueries = [];
  ctx.setQuery = (h, replace) => { ctx.setQueries.push([h, replace === true]); globalThis.location._hash = h; };
  TK.tasksView(ctx);
  await until(() => findAll(ctx.root, (e) => e.tagName === 'TABLE').length > 0 || findAll(ctx.root, (e) => e.tagName === 'P' && e.getAttribute('role') === 'status').length > 0, 'tasks');
  await ctx.settle();
  return ctx;
}
const taskIds = (ctx) => findAll(ctx.root, (e) => e.tagName === 'TR' && e.getAttribute('data-task') !== null).map((r) => r.getAttribute('data-task'));
const chipTexts = (ctx) => buttons(findAll(ctx.root, (e) => e.getAttribute('aria-label') === '상태로 거르기')[0]).map(text);

test('TestTaskListProjectFilterFromTheAddress', async () => {
  const all = await mountTasks('#/tasks');
  assert.equal(taskIds(all).length, 14 > 20 ? 20 : 14);
  // the project select sits next to the state chips: 모든 프로젝트 and each project of the registry
  const sel = byId(all.root, 'f-project');
  assert.ok(sel);
  assert.equal(sel.getAttribute('aria-label'), '프로젝트로 거르기');
  assert.deepEqual(findAll(sel, (e) => e.tagName === 'OPTION').map(text), ['모든 프로젝트', 'webapp', 'plain', 'lost', 'odd-one']);
  assert.equal(sel.value, '');
  const toolbar = findAll(all.root, (e) => (e.getAttribute('class') || '').includes('ui-toolbar'))[0];
  assert.ok(findAll(toolbar, (e) => e === sel).length === 1 && findAll(toolbar, (e) => e.getAttribute('aria-label') === '상태로 거르기').length === 1, 'select and chips share the toolbar');
  // ?project=webapp: only that project's tasks; the select shows it; the chips count what is left
  const ctx = await mountTasks('#/tasks?project=webapp');
  assert.deepEqual(taskIds(ctx).sort((a, b) => a - b), Array.from({ length: 12 }, (_, i) => String(i + 1)).sort((a, b) => a - b));
  assert.equal(byId(ctx.root, 'f-project').value, 'webapp');
  assert.deepEqual(chipTexts(ctx).slice(0, 1), ['전체 12']);
  assert.match(text(findAll(ctx.root, (e) => e.getAttribute('class') === 'ui-sub')[0]), /^프로젝트 webapp · 12건 \(최근 14건 중\)$/);
  // a project with no task: the list says so, the filter stays
  const none = await mountTasks('#/tasks?project=plain');
  assert.equal(taskIds(none).length, 0);
  assert.ok(text(none.root).includes('조건에 맞는 작업이 없습니다'));
  // the select changes the filter, the page goes back to 1 and the address follows
  const c = await mountTasks('#/tasks');
  const s = byId(c.root, 'f-project');
  s.value = 'lost';
  fire(s, 'change');
  assert.deepEqual(taskIds(c), ['20']);
  assert.deepEqual(c.setQueries.at(-1), ['#/tasks?project=lost', false]);
  const s2 = byId(c.root, 'f-project');
  s2.value = '';
  fire(s2, 'change');
  assert.equal(taskIds(c).length, 14);
  assert.deepEqual(c.setQueries.at(-1), ['#/tasks', false]);
  // 새 작업 starts in the chosen project
  const nt = await mountTasks('#/tasks?project=webapp');
  const nb = byKey(nt.root, 'new-task');
  assert.equal(nb.tagName, 'BUTTON');
  click(nb);
  assert.deepEqual(nt.nav, ['#/tasks/new?project=webapp']);
  assert.equal(byKey(all.root, 'new-task').tagName, 'A', 'without a project it stays the plain link');
  assert.equal(byKey(all.root, 'new-task').getAttribute('href'), '#/tasks/new');
});

test('TestTaskListProjectFilterEdges', async () => {
  // a project id that is not in the registry: all tasks, and a note
  const unk = await mountTasks('#/tasks?project=nobody');
  assert.equal(taskIds(unk).length, 14);
  assert.match(text(byData(unk.root, 'project-note')[0]), /등록되지 않은 프로젝트/);
  // the registry could not be read: all tasks, a note, no select, the list never waits for it
  const f = await mountTasks('#/tasks?project=webapp', { '/api/v1/projects/registry': () => { throw apiError(503, 'x', 'ERRWORDS-XYZ'); } });
  assert.equal(taskIds(f).length, 14);
  assert.match(text(byData(f.root, 'project-note')[0]), /프로젝트 정보를 읽지 못해/);
  assert.equal(byId(f.root, 'f-project'), undefined);
  assert.ok(!text(f.root).includes('ERRWORDS-XYZ'));
  // a bad id in the address is dropped (never written back)
  for (const bad of ['Webapp', 'a_b', '..', '%3Cimg%3E']) {
    const q = TK.parseTasksQuery('#/tasks?project=' + bad);
    assert.equal(q.project, '', bad);
  }
  assert.equal(TK.tasksQueryHash({ page: 1, filter: 'all', project: 'webapp' }), '#/tasks?project=webapp');
  assert.equal(TK.tasksQueryHash({ page: 1, filter: 'all', project: '<img>' }), '#/tasks');
  assert.equal(TK.tasksQueryHash({ page: 2, filter: 'failed', project: 'webapp', q: '오류' }), '#/tasks?project=webapp&state=failed&q=' + encodeURIComponent('오류') + '&page=2');
  // the registry is one read per visit (not polled), and a hostile project row is dropped
  const r = await mountTasks('#/tasks', { '/api/v1/projects/registry': () => ({ projects: [{ id: 'Bad', path: '/x' }, { id: 'ok-one', path: '/srv/repos/ok' }, { id: 'nopath' }, null, 3] }) });
  assert.deepEqual(findAll(byId(r.root, 'f-project'), (e) => e.tagName === 'OPTION').map(text), ['모든 프로젝트', 'ok-one']);
  assert.equal(r.calls.filter((c) => c === '/api/v1/projects/registry').length, 1);
  assert.deepEqual(TK.cleanProjects('nope'), []);
});

test('TestTaskListSearchMatchesPathAndRequest', async () => {
  const ctx = await mountTasks('#/tasks');
  const input = byId(ctx.root, 'f-search');
  assert.ok(input && input.getAttribute('type') === 'search');
  assert.equal(input.getAttribute('maxlength'), '100');
  assert.ok(input.getAttribute('aria-label'));
  const type = (v) => { input.value = v; fire(input, 'input'); };
  // the request
  type('lost 작업');
  assert.deepEqual(taskIds(ctx), ['20']);
  // the path, any case
  type('SRV/ELSEWHERE');
  assert.deepEqual(taskIds(ctx), ['21']);
  // typing replaces the address (one history step is not one letter) and goes back to page 1
  assert.deepEqual(ctx.setQueries.at(-1), ['#/tasks?q=' + encodeURIComponent('SRV/ELSEWHERE'), true]);
  // no match: the fixed sentence
  type('nothing-like-this');
  assert.deepEqual(taskIds(ctx), []);
  assert.ok(text(ctx.root).includes('조건에 맞는 작업이 없습니다'));
  // the control is the same element after every repaint (the caret and the focus stay)
  assert.equal(byId(ctx.root, 'f-search'), input);
  // empty again: everything
  type('');
  assert.equal(taskIds(ctx).length, 14);
  assert.deepEqual(ctx.setQueries.at(-1), ['#/tasks', true]);
  // the search and the state chips together; chips count within the search
  type('webapp');
  assert.equal(taskIds(ctx).length, 12);
  assert.equal(chipTexts(ctx)[0], '전체 12');
  const failedChip = byLabel(findAll(ctx.root, (e) => e.getAttribute('aria-label') === '상태로 거르기')[0], '실패')[0];
  assert.ok(failedChip);
  click(failedChip);
  assert.ok(taskIds(ctx).length > 0 && taskIds(ctx).length < 12);
  // the search from the address; the project and the search together
  const a = await mountTasks('#/tasks?q=' + encodeURIComponent('other'));
  assert.deepEqual(taskIds(a), ['21']);
  assert.equal(byId(a.root, 'f-search').value, 'other');
  const both = await mountTasks('#/tasks?project=webapp&q=' + encodeURIComponent('작업 3'));
  assert.deepEqual(taskIds(both), ['3']);
  // control characters and bidi marks are dropped, the length is cut, markup stays text
  assert.equal(TK.searchText('a\u0000b‮c'), 'abc');
  assert.equal(TK.searchText('x'.repeat(300)).length, 100);
  assert.equal(TK.searchText(null), '');
  assert.equal(TK.matchTask({ repo: '/a/B', prompt: '<img src=x>' }, 'img src'), true);
  assert.equal(TK.matchTask({ repo: '/a/B', prompt: 'x' }, '   '), true, 'a blank search matches everything');
  const hostile = await mountTasks('#/tasks?q=' + encodeURIComponent('<img src=x onerror=alert(1)>'));
  assert.equal(findAll(hostile.root, (e) => ['IMG', 'SCRIPT'].includes(e.tagName)).length, 0);
  assert.ok(byId(hostile.root, 'f-search').value.includes('<img'), 'the typed text is a value, not markup');
});

test('TestTaskListSearchSurvivesALiveUpdate', async () => {
  let n = 0;
  const ctx = await mountTasks('#/tasks', { '/api/v1/tasks': () => (++n === 1 ? TASKS : [...TASKS, task(99, '/srv/repos/lost', 'done', 'lost 두 번째')]) });
  const input = byId(ctx.root, 'f-search');
  input.value = 'lost';
  fire(input, 'input');
  assert.deepEqual(taskIds(ctx), ['20']);
  const writes = ctx.setQueries.length;
  ctx.pollers[0].pause(); ctx.pollers[0].resume(); // a live update with one more matching task
  await ctx.settle();
  assert.deepEqual(taskIds(ctx).sort(), ['20', '99'], 'the new task shows through the same search');
  assert.equal(byId(ctx.root, 'f-search'), input, 'the same control');
  assert.equal(input.value, 'lost');
  assert.equal(ctx.setQueries.length, writes, 'a live update does not touch the address');
});

test('TestNewTaskPreselectsTheProjectsRepository', async () => {
  const repos = [{ path: '/srv/repos/calc', head: 'a'.repeat(40), branch: 'main', branches: ['main'] }, { path: '/srv/repos/webapp', head: 'b'.repeat(40), branch: 'main', branches: ['main'] }];
  const mount = async (hash, over) => {
    const ctx = track(fakeCtx({ '/api/v1/repos': repos, '/api/v1/policy': fx('policy.json'), '/api/v1/projects/registry': () => REG(), '/api/v1/repos/sync': () => ({ status: 'unsupported' }), ...(over || {}) }, { session: SESSION }));
    globalThis.location._hash = hash;
    await NEW.newView(ctx);
    return ctx;
  };
  // the project's folder is a repository of the list: it is chosen, and the form says so
  const ok = await mount('#/tasks/new?project=webapp');
  assert.equal(byId(ok.root, 'f-repo').value, '/srv/repos/webapp');
  assert.ok(text(ok.root).includes('프로젝트 webapp의 저장소를 골랐습니다'));
  assert.ok(ok.calls.includes('/api/v1/projects/registry'));
  assert.equal(ok.calls.filter((c) => c === '/api/v1/projects/registry').length, 1, 'the read of the preselect is reused, not repeated');
  // without the query: the first repository as before; the page makes no registry read, the form reads it once (class suggestion)
  const plain = await mount('#/tasks/new');
  assert.equal(byId(plain.root, 'f-repo').value, '/srv/repos/calc');
  assert.equal(plain.calls.filter((c) => c === '/api/v1/projects/registry').length, 1);
  // the project's folder is not in the list: nothing is chosen for it and the note says so
  const miss = await mount('#/tasks/new?project=plain');
  assert.equal(byId(miss.root, 'f-repo').value, '/srv/repos/calc');
  assert.ok(text(miss.root).includes('프로젝트 plain의 저장소를 이 목록에서 찾지 못했습니다'));
  // an unknown project, a registry that cannot be read, a bad id: the form still opens on the first repository
  const unk = await mount('#/tasks/new?project=nobody');
  assert.equal(byId(unk.root, 'f-repo').value, '/srv/repos/calc');
  assert.ok(text(unk.root).includes('프로젝트 nobody의 저장소를 이 목록에서 찾지 못했습니다'));
  const fail = await mount('#/tasks/new?project=webapp', { '/api/v1/projects/registry': () => { throw apiError(503, 'x', SECRET); } });
  assert.equal(byId(fail.root, 'f-repo').value, '/srv/repos/calc');
  assert.ok(!text(fail.root).includes('SERVER-WORDS'));
  const bad = await mount('#/tasks/new?project=Bad%3Cb%3E');
  assert.equal(byId(bad.root, 'f-repo').value, '/srv/repos/calc');
  // a bad id is not looked up by the page; the only registry read is the form's own (class suggestion)
  assert.equal(bad.calls.filter((c) => c === '/api/v1/projects/registry').length, 1, 'a bad id is not even looked up');
  assert.ok(!text(bad.root).includes('Bad'));
  // nothing is submitted by preselecting
  assert.equal(ok.posts.filter((p) => p.path === '/api/v1/tasks').length, 0);
});

// ---- (e) CSS and the no-inline-style rule -------------------------------------------

test('TestPhase4CssBlockAndNoInlineStyles', () => {
  const css = src('style.css');
  const at = css.indexOf('/* ---- docs/58 phase 4:');
  const end = css.indexOf('/* ---- end docs/58 phase 4 ---- */');
  assert.ok(at > css.indexOf('/* ---- end docs/58 phase 3 ---- */') && end > at, 'a new block after phase 3');
  // later blocks may follow (docs/61 settings view is appended after it)
  const next = css.indexOf('/* ---- ', end + 1);
  assert.ok(next === -1 || css.startsWith('/* ---- docs/61 settings view ---- */', next), 'only the docs/61 block comes after');
  const block = css.slice(at, end).replace(/\/\*[^]*?\*\//g, '');
  assert.doesNotMatch(block, /#[0-9a-fA-F]{3,8}\b|rgba?\(|hsla?\(/, 'colour tokens only');
  // every px value is on the 4px grid or a documented size (columns, targets, breakpoint)
  const px = [...new Set([...block.matchAll(/(\d+)px/g)].map((m) => Number(m[1])))].sort((a, b) => a - b);
  for (const v of px) assert.ok(v % 4 === 0 || v === 1, v + 'px is off the grid');
  assert.doesNotMatch(block, /(padding|margin|gap)[a-z-]*:[^;]*\b(2|3|6|10|20)px/, 'no off-grid spacing');
  assert.doesNotMatch(block, /var\(--sp-\dh\)/, 'the grid tokens only');
  assert.doesNotMatch(block, /outline:\s*(none|0)/);
  assert.match(block, /@media \(prefers-reduced-motion: reduce\)[^}]*\.ui-source-card \{ transition: none; \}/, 'the only movement is switched off for reduced motion');
  assert.match(block, /@media \(max-width: 760px\), \(pointer: coarse\) \{[^}]*min-height: 44px/, 'touch targets');
  // every class it styles is used by the new screens or already existed; the new ones are not styled before the block
  const used = ['views/project.js', 'views/projects-add.js', 'views/projects.js', 'views/tasks.js'].map(src).join('\n');
  const own = [...new Set([...block.matchAll(/\.(ui-[a-z0-9-]+)/g)].map((m) => m[1]))];
  assert.ok(own.length >= 20);
  for (const c of own) assert.ok(used.includes(c + "'") || used.includes(c + ' ') || used.includes("'" + c), c + ' is used by a view');
  const before = css.slice(0, at);
  for (const c of ['ui-ptask', 'ui-ptasks', 'ui-switch', 'ui-switches', 'ui-source-card', 'ui-source-cards', 'ui-chips', 'ui-filters', 'ui-filter-select', 'ui-filter-search', 'ui-danger-zone', 'ui-idlink', 'ui-row-link', 'ui-linkbtn', 'ui-crumb']) {
    assert.ok(!new RegExp('\\.' + c + '\\b').test(before), c + ' collides with an older rule');
  }
  // CSP: no inline style anywhere in the new or changed views
  for (const f of ['views/project.js', 'views/projects-add.js', 'views/go.js', 'views/tasks.js', 'views/projects.js']) {
    const s = src(f);
    assert.doesNotMatch(s, /style:\s*['"{]|setAttribute\('style'|\.style\.(?!top|left|maxHeight)|cssText/, f + ': no inline style (CSP)');
  }
  assert.doesNotMatch(src('views/project.js') + src('views/projects-add.js') + src('views/go.js'), /localStorage|sessionStorage|innerHTML|Date\.now|new Date/);
  assert.doesNotMatch(src('views/project.js'), /location\.hash|history\.(push|replace)State|navigate\(/, 'the project screen writes the address only through go.js');
});
