// repopicker.test.js: docs/54 R-D1 (impl/repopicker-web). 프로젝트 추가 has two source tabs: 서버 폴더 (the
// form as before, the default) and 제공자 저장소 (every repository the provider's token can see, read from
// GET /api/v1/providers/{id}/repos?search=&page= 50 at a time and shown 20 a page). Picking a row opens the
// EXISTING link form (기존 저장소 연결) filled in; the signed flow after it is the one of the direct entry.
import { test, beforeEach } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { webcrypto } from 'node:crypto';
import { findAll } from './dom-stub.js';
import { fakeCtx, apiError, doc } from './fake-ctx.js';
import { mountAdd, openSource, cardsReady, byData as dataOf } from './project-mounts.js';

const fx = (n) => JSON.parse(readFileSync(new URL('./fixtures/' + n, import.meta.url), 'utf8'));
const src = (n) => readFileSync(new URL('../static/' + n, import.meta.url), 'utf8');
const wa = await import('../static/webauthn.js');
const P = await import('../static/views/providers.js');
const PR = await import('../static/views/projects.js');

const PROVIDERS = fx('providers-w3e.json'); // gl (gitlab), gh (github)
const CANDS = fx('projects-candidates.json');
const LINK_OK = fx('project-link-ok.json');
const KEY = fx('w3e-vectors.json').deploy_keys[0];
const SECRET = '<img src=x onerror=alert(1)> javascript:alert(1) SERVER-WORDS';
const SESSION = { principal: 'phone', kind: 'session', expires: '2026-11-11T00:00:00Z' };

// ---- helpers ------------------------------------------------------------------

const text = (n) => n.textContent;
const cls = (e) => (e.getAttribute('class') || '').split(/\s+/);
const byTag = (root, tag) => findAll(root, (e) => e.tagName === tag.toUpperCase());
const byLabel = (root, label) => byTag(root, 'button').filter((b) => text(b).replace(/\s+/g, ' ').trim().startsWith(label));
const byId = (root, id) => findAll(root, (e) => e.getAttribute('id') === id)[0];
const byData = (root, k, v) => findAll(root, (e) => (v === undefined ? e.hasAttribute('data-' + k) : e.getAttribute('data-' + k) === v));
const click = (b) => { for (const f of b.listeners.click || []) f({ preventDefault() {} }); };
const fire = (n, ev, e) => { for (const f of n.listeners[ev] || []) f(e || {}); };
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const dialogs = () => doc.body.children.filter((c) => cls(c).includes('ui-dialog-backdrop'));
async function until(cond, what) {
  for (let i = 0; i < 300; i++) {
    if (cond()) return;
    await sleep(2);
  }
  assert.fail('timed out waiting for ' + what);
}

const u8 = (b) => new Uint8Array(b);
const toAB = (b) => { const x = u8(b); return x.buffer.slice(x.byteOffset, x.byteOffset + x.byteLength); };
const CRED = new Uint8Array(32).fill(7);
const SIGNERS = { signers: [{ id: 'phone', credential_id: wa.b64uEncode(CRED), label: 'x' }] };
class Auth {
  constructor() { this.gets = []; }
  async get(opts) {
    this.gets.push(opts);
    return { type: 'public-key', rawId: toAB(CRED), response: { authenticatorData: toAB([1, 2, 3]), clientDataJSON: toAB([4, 5, 6]), signature: toAB([7, 8, 9]) } };
  }
  async create() { throw new Error('not used'); }
}
let auth;
beforeEach(() => {
  auth = new Auth();
  wa.configure({ credentials: auth, subtle: webcrypto.subtle });
});

// The server's fixed sentences of a link proposal (internal/orch/api remotePreview; w3e.test.js pins them to Go).
const STAMP = '서명하면 이 변경이 바로 적용됩니다. 이 서명은 5분 안에 한 번만 쓸 수 있습니다';
const AI_OFF = '이 프로젝트의 파일 내용은 AI 서비스로 전송되지 않습니다(전송 허용 꺼짐)';
const KEY_WARN = '[중요] 이미 있는 저장소의 설정에 이 서버의 배포 키가 등록됩니다. 이 도구는 저장소를 만들거나 지우거나 다른 설정을 바꾸지 않습니다. 연결한 저장소는 이 도구로 지울 수 없고, 등록한 키는 삭제 화면의 "배포 키만 떼기"로 뗄 수 있습니다';
let seq = 0;
async function linkProposal(body) {
  const fields = { ...body.fields, deploy_key_sha256: KEY.line_sha256 };
  const change = await P.computeChange(body.action, body.subject, fields);
  const request = (++seq).toString(16).padStart(32, '0');
  const issued = '2026-11-18T03:00:00Z';
  const keyLine = fields.provider === 'gh'
    ? '저장소 전용 배포 키 지문(SHA-256): ' + KEY.fingerprint + ' (이 저장소 하나를 위해 지금 새로 만든 키입니다)'
    : '배포 키 지문(SHA-256): ' + KEY.fingerprint + ' (이 서버의 공용 배포 키 공개 키 파일 기준)';
  return {
    action: body.action, subject: body.subject, fields, change, request, issued,
    message: 'aigate-registry-v1\naction: ' + body.action + '\nsubject: ' + body.subject + '\nchange: ' + change + '\nrequest: ' + request + '\nissued: ' + issued + '\n',
    preview: ["제공자 '" + fields.provider + "'에 이미 있는 저장소 '" + fields.remote_path + "'를 새 프로젝트 '" + body.subject + "'로 가져옵니다", AI_OFF,
      '게시 권한 — 읽기: 배포 키는 읽기 전용으로 등록합니다(이 서버는 브랜치를 올리지 못합니다)', keyLine, KEY_WARN, '등록 후 정책 종류(kind)는 registered 입니다', '가져온 뒤 이 서버에 자동으로 한 번 복제합니다', STAMP],
    deploy_key: { public_key: KEY.line, fingerprint: KEY.fingerprint },
  };
}

// A GitLab provider with `n` repositories (path order) served like the broker: 50 a page, has_more when full.
function glRepos(n) {
  const rows = [];
  for (let i = 0; i < n; i++) rows.push({ path: 'team/sub/app-' + String(i).padStart(3, '0'), name: 'App ' + i, id: 100 + i, private: null, archived: null, added: false, project: '' });
  return rows;
}
const GL = [
  { path: 'team/billing', name: 'billing', id: 1, private: null, archived: null, added: true, project: 'billing' },
  { path: 'team/sub/app-two', name: 'App Two', id: 2, private: null, archived: null, added: false, project: '' },
  { path: 'qa/odd-name', name: SECRET, id: 3, private: null, archived: null, added: false, project: '' },
];
const GH = [
  { path: 'SampleUser/Hello-World', name: 'Hello-World', id: 11, private: false, archived: false, added: false, project: '' },
  { path: 'SampleUser/dotfiles', name: 'dotfiles', id: 12, private: true, archived: false, added: false, project: '' },
  { path: 'acme-org/legacy-site', name: 'legacy-site', id: 13, private: false, archived: true, added: false, project: '' },
  { path: 'octo/Existing', name: 'Existing', id: 14, private: true, archived: false, added: true, project: 'existing' },
];
// serve(list, kind): the answer of one page like the broker (GitLab: server-side pages; GitHub: filter then cut).
function serve(id, list, q) {
  const search = q.get('search') || '';
  const page = Number(q.get('page'));
  const rows = list.filter((r) => search === '' || r.path.toLowerCase().includes(search.toLowerCase()));
  const cut = rows.slice((page - 1) * 50, page * 50);
  return { provider: id, repos: structuredClone(cut), page, has_more: rows.length > page * 50, truncated: false };
}

// routes: a Proxy so every /repos?… address is answered by `repos(id, query)`; the calls are recorded.
function ctxFor(over, repos) {
  const repoCalls = [];
  const base = {
    '/api/v1/projects/registry': { projects: [], orphans: [], providers: PROVIDERS.providers },
    '/api/v1/settings/tokens': { warn_days: 14, tokens: [] },
    '/api/v1/policy': { hash: 'x', allowlist: [] },
    '/api/v1/projects/candidates': CANDS,
    '/api/v1/providers': PROVIDERS,
    '/api/v1/auth/signers': SIGNERS,
    'POST /api/v1/projects/link/propose': (b) => linkProposal(b),
    'POST /api/v1/projects/link/apply': (b) => ({ ...LINK_OK, project: { ...LINK_OK.project, id: b.subject } }),
    ...(over || {}),
  };
  const answer = repos || ((id, q) => serve(id, id === 'gh' ? GH : GL, q));
  const routes = new Proxy(base, {
    get(t, key) {
      const m = typeof key === 'string' ? /^\/api\/v1\/providers\/([a-z0-9-]+)\/repos\?(.*)$/.exec(key) : null;
      if (!m) return t[key];
      return (body, opts) => {
        repoCalls.push({ path: key, opts });
        return answer(m[1], new URLSearchParams(m[2]), key);
      };
    },
  });
  const ctx = fakeCtx(routes, { session: SESSION });
  ctx.repoCalls = repoCalls;
  return ctx;
}
// docs/58 phase 4: the sources are the cards of the add wizard (they were two tabs of the add screen on the list)
async function mount(over, repos) {
  return mountAdd(ctxFor(over, repos));
}
async function openAdd(ctx, source) {
  openSource(ctx, source || 'folder');
  if (source === 'existing') return;
  await until(() => !!byId(ctx.root, 'p-cand') || byData(ctx.root, 'folder-note').length > 0, 'folder screen');
}
const rowsShown = (ctx) => byData(ctx.root, 'rp-row');
async function openRepos(ctx, n) {
  await openAdd(ctx, 'existing');
  await until(() => rowsShown(ctx).length > 0 || byData(ctx.root, 'rp-error').length > 0 || byData(ctx.root, 'rp-empty').length > 0, 'repo rows');
  if (n !== undefined) assert.equal(ctx.repoCalls.length, n);
}
// chooseProvider: change the select and press Enter in the search (reads at once, no settle wait)
async function chooseProvider(ctx, id) {
  const before = ctx.repoCalls.length;
  const sel = byId(ctx.root, 'rp-provider');
  sel.value = id;
  fire(sel, 'change');
  fire(byId(ctx.root, 'rp-search'), 'keydown', { key: 'Enter', preventDefault() {} });
  await until(() => ctx.repoCalls.length > before && rowsShown(ctx).some((r) => r.getAttribute('data-rp-row').includes(id === 'gh' ? 'SampleUser' : 'team')), 'rows of ' + id);
}
const posts = (ctx, path) => ctx.posts.filter((p) => p.path === path);

// ---- tests ------------------------------------------------------------------------

test('TestAddScreenHasSourceTabsFolderFirst', async () => {
  // docs/58 phase 4: no tabs. The first step has three cards (a name and one line each); each opens its own screen,
  // and cancelling a screen returns to the first step
  const ctx = await mount();
  assert.equal(findAll(ctx.root, (e) => e.getAttribute('role') === 'tab' || e.getAttribute('role') === 'tablist').length, 0, 'no tabs');
  const cards = dataOf(ctx.root, 'source').filter((e) => e.tagName === 'BUTTON');
  assert.deepEqual(cards.map((c) => c.getAttribute('data-source')), ['new', 'existing', 'folder']);
  assert.deepEqual(cards.map((c) => text(findAll(c, (e) => e.getAttribute('class') === 'ui-source-title')[0])), ['새 저장소 만들기', '기존 저장소 가져오기', '서버 폴더 등록']);
  for (const c of cards) assert.ok(text(findAll(c, (e) => e.getAttribute('class') === 'ui-source-text')[0]).length > 10, 'one line of description');
  assert.equal(ctx.repoCalls.length, 0, 'nothing is read from the provider until the card is chosen');
  assert.equal(ctx.calls.filter((c) => c === '/api/v1/providers').length, 0);
  assert.equal(ctx.calls.filter((c) => c === '/api/v1/projects/candidates').length, 0);
  // the folder card: the folder form as before; the address follows
  openSource(ctx, 'folder');
  await until(() => !!byId(ctx.root, 'p-cand'), 'folder form');
  assert.deepEqual(ctx.setQueries, ['#/projects/add?source=folder']);
  assert.equal(findAll(ctx.root, (e) => e.tagName === 'H1')[0].textContent, '서버 폴더 등록');
  assert.equal(ctx.calls.filter((c) => c === '/api/v1/projects/candidates').length, 1);
  // cancel leaves for the first step; the repository card opens the picker
  click(byLabel(ctx.root, '취소')[0]);
  await until(() => cardsReady(ctx.root), 'first step');
  assert.equal(ctx.setQueries[ctx.setQueries.length - 1], '#/projects/add', 'the first step has no query');
  openSource(ctx, 'existing');
  await until(() => rowsShown(ctx).length > 0, 'rows');
  assert.equal(findAll(ctx.root, (e) => e.tagName === 'H1')[0].textContent, '기존 저장소 가져오기');
  assert.equal(byLabel(ctx.root, '경로 직접 입력').length, 1, 'the direct entry is a secondary button');
  assert.deepEqual(ctx.setQueries.slice(-1), ['#/projects/add?source=existing']);
  ctx.leave();
});

test('TestFolderTabWithNothingKeepsTheProviderTab', async () => {
  for (const [name, route, re] of [
    ['empty', { candidates: [], kinds: ['docs'] }, /등록할 수 있는 저장소가 없습니다/],
    ['no kinds', { candidates: CANDS.candidates, kinds: [] }, /고를 수 있는 종류가 없습니다/],
    ['failed', () => { throw apiError(503, 'broker_unavailable', SECRET); }, /./],
  ]) {
    const ctx = await mount({ '/api/v1/projects/candidates': route });
    await openAdd(ctx);
    assert.match(text(byData(ctx.root, 'folder-note')[0]), re, name);
    assert.equal(byLabel(ctx.root, '변경 내용 확인').length, 0, name);
    assert.ok(!text(ctx.root).includes('SERVER-WORDS'), name);
    assert.equal(byLabel(ctx.root, '다시 시도').length, name === 'failed' ? 1 : 0, name);
    click(byLabel(ctx.root, '취소')[0]);
    await until(() => cardsReady(ctx.root), name + ': the first step');
    openSource(ctx, 'existing');
    await until(() => rowsShown(ctx).length > 0, name + ': the provider source works');
    ctx.leave();
  }
});

test('TestRepoListReadsPageOneWithLongTimeoutAndShowsASkeleton', async () => {
  let release;
  const gate = new Promise((r) => { release = r; });
  const ctx = await mount(null, async (id, q) => { await gate; return serve(id, id === 'gh' ? GH : GL, q); });
  await openAdd(ctx, 'existing');
  await until(() => ctx.repoCalls.length === 1, 'first read');
  assert.equal(ctx.repoCalls[0].path, '/api/v1/providers/gl/repos?page=1', 'an empty search sends no key');
  assert.equal(ctx.repoCalls[0].opts.noRetry429, true);
  assert.equal(ctx.repoCalls[0].opts.timeoutMs, 80000);
  assert.equal(PR.REPO_LIST_TIMEOUT_MS, 80000);
  assert.equal(findAll(ctx.root, (e) => cls(e).includes('ui-skel-group')).length, 1, 'skeleton on the first load');
  assert.deepEqual(findAll(byId(ctx.root, 'rp-provider'), (e) => e.tagName === 'OPTION').map((o) => o.getAttribute('value')), ['gl', 'gh'], 'every registered provider');
  release();
  await until(() => rowsShown(ctx).length === 3, 'rows');
  assert.equal(findAll(ctx.root, (e) => cls(e).includes('ui-skel-group')).length, 0);
  ctx.leave();
});

test('TestRepoRowsBadgesAndDisabledRowsGitLabAndGitHub', async () => {
  const ctx = await mount();
  await openRepos(ctx, 1);
  // GitLab: no visibility badges (private/archived are null), the added row is off with its reason
  const gl = Object.fromEntries(rowsShown(ctx).map((r) => [r.getAttribute('data-rp-row'), r]));
  assert.deepEqual(Object.keys(gl), ['team/billing', 'team/sub/app-two', 'qa/odd-name']);
  const billing = byTag(gl['team/billing'], 'button')[0];
  assert.ok(billing.hasAttribute('disabled'));
  assert.equal(text(byData(gl['team/billing'], 'badge', 'added')[0]), '이미 추가됨 · billing', 'the project id is shown');
  const why = byId(ctx.root, billing.getAttribute('aria-describedby'));
  assert.equal(text(why), PR.REPO_TEXT.added, 'the reason is text, tied to the row');
  assert.equal(byData(ctx.root, 'badge', 'public').length + byData(ctx.root, 'badge', 'private').length, 0, 'no 공개/비공개 on GitLab');
  assert.ok(!byTag(gl['team/sub/app-two'], 'button')[0].hasAttribute('disabled'));
  // the path is a one-line code box with the whole path as its title
  const code = findAll(gl['team/sub/app-two'], (e) => cls(e).includes('ui-code'))[0];
  assert.equal(text(code), 'team/sub/app-two');
  assert.equal(code.getAttribute('title'), 'team/sub/app-two');
  // a hostile name is a text node, never markup
  const odd = gl['qa/odd-name'];
  assert.ok(text(odd).includes('<img src=x onerror=alert(1)>'));
  assert.equal(findAll(ctx.root, (e) => ['IMG', 'SCRIPT', 'A'].includes(e.tagName) && !e.hasAttribute('href')).length, 0);
  for (const e of findAll(ctx.root, () => true)) for (const [k, v] of e.attrs) assert.ok(!/onerror|javascript:/.test(v), k + '=' + v);
  // GitHub: 공개/비공개, 보관됨 (off with its reason), 이미 추가됨
  await chooseProvider(ctx, 'gh');
  const gh = Object.fromEntries(rowsShown(ctx).map((r) => [r.getAttribute('data-rp-row'), r]));
  assert.equal(text(byData(gh['SampleUser/Hello-World'], 'badge', 'public')[0]), '공개');
  assert.equal(text(byData(gh['SampleUser/dotfiles'], 'badge', 'private')[0]), '비공개');
  assert.equal(text(byData(gh['acme-org/legacy-site'], 'badge', 'archived')[0]), '보관됨');
  assert.ok(byTag(gh['acme-org/legacy-site'], 'button')[0].hasAttribute('disabled'));
  assert.ok(text(gh['acme-org/legacy-site']).includes(PR.REPO_TEXT.archived));
  assert.ok(byTag(gh['octo/Existing'], 'button')[0].hasAttribute('disabled'));
  assert.equal(text(byData(gh['octo/Existing'], 'badge', 'added')[0]), '이미 추가됨 · existing');
  assert.ok(!byTag(gh['SampleUser/dotfiles'], 'button')[0].hasAttribute('disabled'), 'a private repository can be linked');
  // a click on an off row does nothing
  click(byTag(gh['acme-org/legacy-site'], 'button')[0]);
  await ctx.settle();
  assert.equal(byId(ctx.root, 'lk-remote'), undefined);
  ctx.leave();
});

test('TestRepoPagingReadsTheNextServerPageOnlyWhenNeeded', async () => {
  const all = glRepos(120);
  const ctx = await mount(null, (id, q) => serve(id, all, q));
  await openRepos(ctx, 1);
  assert.equal(rowsShown(ctx).length, 20, '20 a page');
  const count = () => text(findAll(ctx.root, (e) => cls(e).includes('ui-pager-count'))[0]);
  assert.equal(count(), '1–20 / 총 50건 이상', 'the total is a floor while the server has more');
  assert.ok(text(ctx.root).includes(PR.REPO_TEXT.more));
  const page = (n) => byLabel(ctx.root, '').find((b) => b.getAttribute('aria-label') === n + '쪽');
  assert.ok(page(4), 'one page past what is read');
  assert.equal(page(5), undefined);
  click(page(2));
  await ctx.settle();
  assert.equal(ctx.repoCalls.length, 1, 'rows 21–40 are already here');
  assert.equal(rowsShown(ctx)[0].getAttribute('data-rp-row'), 'team/sub/app-020');
  click(page(3));
  await until(() => ctx.repoCalls.length === 2, 'server page 2');
  assert.equal(ctx.repoCalls[1].path, '/api/v1/providers/gl/repos?page=2');
  await until(() => rowsShown(ctx)[0].getAttribute('data-rp-row') === 'team/sub/app-040', 'page 3');
  assert.equal(rowsShown(ctx).length, 20);
  assert.equal(count(), '41–60 / 총 100건 이상');
  // the last screen page: server page 3 has 20 rows and no more
  click(byLabel(ctx.root, '').find((b) => b.getAttribute('aria-label') === '마지막 쪽'));
  await until(() => ctx.repoCalls.length === 3, 'server page 3');
  await until(() => count() === '101–120 / 총 120건', 'exact total');
  assert.ok(!text(ctx.root).includes(PR.REPO_TEXT.more));
  assert.equal(byLabel(ctx.root, '').filter((b) => /^\d+쪽$/.test(b.getAttribute('aria-label') || '')).pop().getAttribute('aria-label'), '6쪽');
  // going back reads nothing
  click(page(1));
  await ctx.settle();
  assert.equal(ctx.repoCalls.length, 3);
  // never past server page 50
  assert.equal(PR.repoListPath('gl', '', 51), null);
  assert.equal(PR.repoListPath('gl', '', 0), null);
  assert.equal(PR.repoListPath('gl', '', 50), '/api/v1/providers/gl/repos?page=50');
  ctx.leave();
});

test('TestRepoSearchSettlesEnterAndRefusesBadInput', async () => {
  const ctx = await mount();
  await openRepos(ctx, 1);
  const input = byId(ctx.root, 'rp-search');
  input.value = 'app';
  fire(input, 'input');
  await sleep(50);
  assert.equal(ctx.repoCalls.length, 1, 'no read while typing');
  await sleep(PR.REPO_SEARCH_SETTLE_MS + 50);
  await until(() => ctx.repoCalls.length === 2, 'settled read');
  assert.equal(ctx.repoCalls[1].path, '/api/v1/providers/gl/repos?search=app&page=1');
  await until(() => rowsShown(ctx).length === 1, 'filtered');
  // Enter reads at once; a space and a slash are encoded
  input.value = ' sub/app two ';
  fire(input, 'keydown', { key: 'Enter', preventDefault() {} });
  await until(() => ctx.repoCalls.length === 3, 'enter');
  assert.equal(ctx.repoCalls[2].path, '/api/v1/providers/gl/repos?search=sub%2Fapp%20two&page=1');
  await until(() => byData(ctx.root, 'rp-empty').length === 1, 'nothing found');
  assert.equal(text(byData(ctx.root, 'rp-empty')[0]), PR.REPO_TEXT.none);
  // a search the server would refuse is never sent
  for (const bad of ['저장소', 'a?b', 'a&page=2', 'x'.repeat(101), 'a%2f']) {
    input.value = bad;
    fire(input, 'keydown', { key: 'Enter', preventDefault() {} });
    await ctx.settle();
    assert.equal(ctx.repoCalls.length, 3, bad);
    assert.equal(text(byData(ctx.root, 'rp-error', 'search')[0]), PR.REPO_TEXT.badSearch, bad);
  }
  // the same search twice is one read
  input.value = '';
  fire(input, 'keydown', { key: 'Enter', preventDefault() {} });
  await until(() => rowsShown(ctx).length === 3, 'all again');
  fire(input, 'keydown', { key: 'Enter', preventDefault() {} });
  await ctx.settle();
  assert.equal(ctx.repoCalls.length, 4);
  ctx.leave();
});

test('TestRepoListFailureRetryAndBadAnswers', async () => {
  let mode = 'fail';
  const ctx = await mount(null, (id, q) => {
    if (mode === 'fail') throw apiError(502, 'provider_unreachable', SECRET);
    if (mode === 'other') return { ...serve(id, GL, q), provider: 'gh' };
    if (mode === 'page') return { ...serve(id, GL, q), page: 2 };
    return serve(id, GL, q);
  });
  await openRepos(ctx, 1);
  const err = byData(ctx.root, 'rp-error', 'list')[0];
  assert.ok(text(err).startsWith(PR.REPO_TEXT.failed));
  assert.ok(text(err).includes('제공자에 연결하지 못했습니다'));
  assert.equal(err.getAttribute('role'), 'alert');
  assert.ok(!text(ctx.root).includes('SERVER-WORDS'), 'never the server words');
  mode = 'ok';
  click(byLabel(ctx.root, '다시 시도')[0]);
  await until(() => rowsShown(ctx).length === 3, 'retry');
  assert.equal(ctx.repoCalls.length, 2);
  // an answer for another provider or another page is a failure, not rows
  for (const m of ['other', 'page']) {
    mode = m;
    const sel = byId(ctx.root, 'rp-search');
    sel.value = m;
    fire(sel, 'keydown', { key: 'Enter', preventDefault() {} });
    await until(() => byData(ctx.root, 'rp-error', 'list').length === 1, m);
    assert.equal(rowsShown(ctx).length, 0, m);
  }
  // timeouts and unknown codes have fixed words
  assert.match(PR.repoFailWhy({ status: 0 }), /연결하지 못했거나/);
  assert.match(PR.repoFailWhy({ status: 404, code: 'not_found' }), /지원하지 않습니다/);
  assert.equal(PR.repoFailWhy({ status: 500, code: SECRET }), '잠시 후 다시 시도하세요');
  // the providers read failing has its own retry
  const c2 = await mount({ '/api/v1/providers': () => { throw apiError(503, 'x', SECRET); } });
  await openAdd(c2, 'existing');
  await until(() => byData(c2.root, 'rp-error', 'providers').length === 1, 'providers failed');
  assert.equal(byLabel(c2.root, '다시 시도').length, 1);
  c2.leave();
  ctx.leave();
});

test('TestRepoTruncatedAndDroppedNotes', async () => {
  const ctx = await mount(null, (id, q) => ({
    ...serve(id, GL, q),
    truncated: true,
    repos: [...structuredClone(GL), { path: 'Team/Bad Path', name: 'x', added: false, project: '' }, { path: 'team/x', name: 1, added: false, project: '' },
      { path: 'team/y', name: 'y', added: 'yes', project: '' }, { path: 'team/z', name: 'z', added: false, project: '', private: 'no' }],
  }));
  await openRepos(ctx, 1);
  assert.equal(rowsShown(ctx).length, 3);
  assert.equal(text(byData(ctx.root, 'rp-truncated')[0]), PR.REPO_TEXT.truncated);
  assert.ok(text(ctx.root).includes('서버가 보낸 항목 4개는 모양이 맞지 않아 보이지 않습니다'));
  ctx.leave();
});

test('TestPickOpensTheExistingLinkFormFilledIn', async () => {
  const ctx = await mount();
  await openRepos(ctx, 1);
  click(byTag(byData(ctx.root, 'rp-row', 'team/sub/app-two')[0], 'button')[0]);
  await until(() => !!byId(ctx.root, 'lk-remote'), 'link form');
  assert.equal(findAll(ctx.root, (e) => e.tagName === 'H1')[0].textContent, '기존 저장소 가져오기', 'the existing form (absorbed by the wizard source)');
  assert.equal(byId(ctx.root, 'lk-provider').value, 'gl');
  assert.equal(byId(ctx.root, 'lk-remote').value, 'team/sub/app-two');
  assert.equal(byId(ctx.root, 'lk-name').value, 'app-two', 'a suggested project name');
  assert.equal(byId(ctx.root, 'lk-ai').checked, false, 'AI transfer off by default');
  assert.equal(byId(ctx.root, 'lk-publish').value, 'read');
  assert.equal(posts(ctx, '/api/v1/projects/link/propose').length, 0, 'nothing sent by the pick');
  // the name can be edited; the propose is the one of the direct entry
  byId(ctx.root, 'lk-name').value = 'my-app';
  fire(byId(ctx.root, 'lk-name'), 'input');
  click(byLabel(ctx.root, '변경 내용 확인')[0]);
  await until(() => byLabel(ctx.root, '패스키로 승인').length === 1, 'sign button');
  assert.deepEqual(JSON.parse(JSON.stringify(posts(ctx, '/api/v1/projects/link/propose')[0].body)),
    { action: 'link_project', subject: 'my-app', fields: { provider: 'gl', remote_path: 'team/sub/app-two', ai_context: false, publish: 'read' } });
  assert.equal(dialogs().length, 0, 'the signed step is inline');
  click(byLabel(ctx.root, '패스키로 승인')[0]);
  await until(() => byData(ctx.root, 'result', 'ok').length === 1, 'linked');
  assert.deepEqual(posts(ctx, '/api/v1/projects/link/apply')[0].body.fields,
    { provider: 'gl', remote_path: 'team/sub/app-two', ai_context: false, publish: 'read', deploy_key_sha256: KEY.line_sha256 });
  assert.equal(auth.gets.length, 1);
  ctx.leave();
});

test('TestPickedAndTypedLinkProposalsAreTheSame', async () => {
  const bodyOf = async (how) => {
    const ctx = await mount();
    if (how === 'pick') {
      await openRepos(ctx);
      await chooseProvider(ctx, 'gh');
      click(byTag(byData(ctx.root, 'rp-row', 'SampleUser/Hello-World')[0], 'button')[0]);
      await until(() => !!byId(ctx.root, 'lk-remote'), 'link form');
    } else {
      openSource(ctx, 'existing');
      await until(() => byLabel(ctx.root, '경로 직접 입력').length === 1, 'the picker');
      click(byLabel(ctx.root, '경로 직접 입력')[0]);
      await until(() => !!byId(ctx.root, 'lk-remote'), 'link form');
      const sel = byId(ctx.root, 'lk-provider');
      sel.value = 'gh';
      fire(sel, 'change');
      byId(ctx.root, 'lk-remote').value = 'SampleUser/Hello-World';
      fire(byId(ctx.root, 'lk-remote'), 'input');
    }
    click(byLabel(ctx.root, '변경 내용 확인')[0]);
    await until(() => byLabel(ctx.root, '패스키로 승인').length === 1, how + ' sign button');
    const b = JSON.parse(JSON.stringify(posts(ctx, '/api/v1/projects/link/propose')[0]));
    ctx.leave();
    return b;
  };
  const picked = await bodyOf('pick');
  const typed = await bodyOf('type');
  assert.deepEqual(picked.body, typed.body);
  assert.deepEqual(picked.body.subject, 'hello-world');
  assert.deepEqual(picked.opts, typed.opts, 'same timeout and retry rule');
});

test('TestPickRefusesValuesTheFormWouldRefuse', async () => {
  const provs = PROVIDERS.providers;
  assert.equal(PR.repoPickProblem(provs, 'gl', 'team/sub/app-two'), null);
  assert.equal(PR.repoPickProblem(provs, 'gh', 'octo/My_Repo.js'), null);
  assert.equal(PR.repoPickProblem(provs, 'nope', 'team/app'), PR.REPO_TEXT.badProvider, 'a provider this page did not read');
  assert.equal(PR.repoPickProblem(provs, 'GL', 'team/app'), PR.REPO_TEXT.badProvider);
  assert.equal(PR.repoPickProblem(provs, 'gl', 'Team/App'), PR.REPO_TEXT.badPath, 'GitLab keeps its lower-case rule');
  assert.equal(PR.repoPickProblem(provs, 'gh', 'a/b/c'), PR.REPO_TEXT.badPath, 'GitHub is owner/repo');
  for (const bad of ['', 'solo', 'octo/repo.git', 'octo/../x', 'octo/re%2fpo', 'octo/<img>', 'octo/저장소', null, 7]) {
    assert.equal(PR.repoPickProblem(provs, 'gh', bad), PR.REPO_TEXT.badPath, String(bad));
  }
  // rows of a wrong shape never reach the screen
  assert.equal(PR.repoRow({ path: 'team/app', name: 'a', added: false, project: '', private: null, archived: null }, 'gitlab').path, 'team/app');
  assert.equal(PR.repoRow({ path: 'team/app', name: 'a', added: false, project: '' }, 'gitlab').private, null, 'absent flags read as unknown');
  assert.equal(PR.repoRow({ path: 'team/app', name: 'a', added: true, project: '<b>x</b>' }, 'gitlab').project, '', 'a project id that is not one is not shown');
  for (const bad of [null, [], { path: 'Team/A', name: 'a', added: false }, { path: 'team/app', added: false }, { path: 'team/app', name: 'a' }, { path: 'team/app', name: 'a', added: false, archived: 1 }]) {
    assert.equal(PR.repoRow(bad, 'gitlab'), null, JSON.stringify(bad));
  }
  // the direct entry stays one click away from the picker
  const ctx = await mount();
  await openRepos(ctx, 1);
  click(byLabel(ctx.root, '경로 직접 입력')[0]);
  await until(() => !!byId(ctx.root, 'lk-remote'), 'direct form');
  assert.equal(byId(ctx.root, 'lk-remote').value, '', 'nothing filled in');
  click(byLabel(ctx.root, '취소')[0]);
  await until(() => cardsReady(ctx.root), 'first step');
  ctx.leave();
});

test('TestRepoPickerCss', () => {
  const css = src('style.css');
  const at = css.indexOf('/* ---- phase 7: repo picker ---- */');
  assert.ok(at > css.indexOf('/* ---- end phase 6 ---- */'), 'the phase-7 block comes after phase 6');
  const block = css.slice(at, css.indexOf('/* ---- end phase 7 ---- */'));
  // phase 7 is closed before any later block starts (docs/55 adds phase 8 after it)
  const later = css.indexOf('/* ---- phase ', at + 1);
  assert.ok(later === -1 || later > css.indexOf('/* ---- end phase 7 ---- */'), 'phase 7 ends before the next block');
  const bare = block.replace(/\/\*[^]*?\*\//g, '');
  assert.doesNotMatch(bare, /animation|transition/, 'no new movement');
  assert.doesNotMatch(bare, /#[0-9a-fA-F]{3,8}\b|rgba?\(/, 'colors are tokens');
  for (const c of ['ui-rp-list', 'ui-rp-pick', 'ui-rp-why', 'ui-rp-search']) assert.match(block, new RegExp('\\.' + c + '\\b[^{]*\\{'), c);
  assert.equal(css.slice(0, at).includes('.ui-rp-'), false, 'the ui-rp- prefix is new');
  assert.doesNotMatch(block, /ui-rp-tab/, 'the tabs are gone (docs/58 phase 4: the wizard has cards)');
});
