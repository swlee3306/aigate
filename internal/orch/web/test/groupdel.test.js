// groupdel.test.js: docs/52 phase 2 and docs/53 (web). The delete_group signing contract against the
// Go vectors (groupdel-vectors.json, written by TestWebFixturesGroupDelVectors from the real
// registrymsg/signing code), the message pattern, the groups panel of the providers screen (a drawer
// with every group, filters, search, tree, pages, 개수 보기, the ⋯ menu), the GitHub owners panel, and
// the inline signed delete of any empty group.
import { test, beforeEach } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { createHash, webcrypto } from 'node:crypto';
import { findAll } from './dom-stub.js';
import { fakeCtx, apiError } from './fake-ctx.js';

const fx = (n) => JSON.parse(readFileSync(new URL('./fixtures/' + n, import.meta.url), 'utf8'));
const wa = await import('../static/webauthn.js');
const P = await import('../static/views/providers.js');

const VEC = fx('groupdel-vectors.json');
const sha = (s) => createHash('sha256').update(s).digest('hex');

beforeEach(() => {
  wa.configure({ subtle: webcrypto.subtle });
});

// ---- the signing contract ------------------------------------------------------

// docs/53 API 3 widens confirm_name to "one name or a whole group path". The Go side moves this one
// refused vector of docs/52 to the good ones; until the fixture is regenerated it is the one refused
// case the page now accepts (and it must be exactly that: a valid group path).
const WIDENED = new Set(['confirm with slash']);

// docs/55 X-D1 adds two signed fields (expected_projects, expected_subgroups) and docs/56 Y-D1 two more
// (expected_registered, registered_sha256). The Go side regenerates groupdel-vectors.json with them; until then
// a vector of an older shape is checked as the same change with the fields its generation lacks filled in with
// their "nothing" value (0 / the hash of the empty input): the page's canonical bytes, with exactly those pairs
// taken out again, must be the fixture's bytes (every other pair unchanged), and the page refuses the older shape
// itself. Once the fixture carries all of them, the comparison is exact.
const EMPTY_HASH = sha('');
const COUNT_FIELDS = ['expected_projects', 'expected_subgroups'];
const REG_FIELDS = ['expected_registered', 'registered_sha256'];
const NOTHING = { expected_projects: '0', expected_subgroups: '0', expected_registered: '0', registered_sha256: EMPTY_HASH };
const hasAll = (f, keys) => keys.every((k) => Object.prototype.hasOwnProperty.call(f, k));
// the fields this fixture's generation lacks (none in a fixture written after docs/56)
const MISSING = [...COUNT_FIELDS, ...REG_FIELDS].filter((k) => !VEC.good.some((g) => Object.prototype.hasOwnProperty.call(g.fields, k)));
// OLD = written before docs/55 (no vector carries the counts)
const OLD = MISSING.includes('expected_projects');
const fill = (f) => {
  const out = { ...f };
  for (const k of MISSING) if (!Object.prototype.hasOwnProperty.call(out, k)) out[k] = NOTHING[k];
  return out;
};
// all seven fields, the four docs/55-56 ones as given or "nothing"
const full7 = (f) => ({ ...NOTHING, ...f });
function strip(canonical) {
  let out = canonical;
  for (const k of MISSING) {
    const pair = ',' + JSON.stringify(k) + ':' + JSON.stringify(NOTHING[k]);
    assert.equal(out.split(pair).length, 2, canonical + ' carries ' + pair + ' once');
    out = out.replace(pair, '');
  }
  return out;
}

test('TestGroupDelVectorsMatchGo', async () => {
  assert.ok(VEC.good.length >= 3 && VEC.refused.length >= 10 && VEC.messages.length === VEC.good.length);
  for (const g of VEC.good) {
    const fields = fill(g.fields);
    const canonical = P.canonicalChange(g.action, g.subject, fields);
    assert.equal(strip(canonical), g.canonical, g.name);
    assert.equal(await P.computeChange(g.action, g.subject, fields), sha(canonical), g.name);
    if (MISSING.length === 0) assert.equal(await P.computeChange(g.action, g.subject, fields), g.change, g.name);
    else assert.throws(() => P.canonicalChange(g.action, g.subject, g.fields), { name: 'ChangeError' }, g.name + ': the older shape is refused');
    // the order the fields arrive in does not matter
    const rev = {};
    for (const k of Object.keys(fields).reverse()) rev[k] = fields[k];
    assert.equal(P.canonicalChange(g.action, g.subject, rev), canonical, g.name + ' (reversed)');
    assert.equal(sha(g.canonical), g.change, g.name);
  }
  for (const r of VEC.refused) {
    // an older-shape vector is refused for its own reason too (not only for the missing fields): only the
    // fields its generation lacks are filled in, so e.g. a missing count of a docs/55 fixture stays missing
    const fields = fill(r.fields);
    if (OLD && WIDENED.has(r.name)) {
      assert.ok(P.validGroupPath(r.fields.confirm_name), r.name);
      assert.equal(sha(P.canonicalChange(r.action, r.subject, fields)), await P.computeChange(r.action, r.subject, fields));
      continue;
    }
    await assert.rejects(async () => P.computeChange(r.action, r.subject, r.fields), { name: 'ChangeError' }, r.name);
    await assert.rejects(async () => P.computeChange(r.action, r.subject, fields), { name: 'ChangeError' }, r.name + ' (filled in)');
  }
  for (const m of VEC.messages) {
    assert.equal(sha(m.text), m.digest, m.name);
    assert.deepEqual(wa.checkRegistryMessage(m.text), { action: 'delete_group', subject: VEC.good.find((g) => g.name === m.name).subject, change: m.change, request: m.request, issued: m.issued });
  }
  // wrong types (JSON cannot carry these in the fixture)
  const ok = fill(VEC.good[0].fields);
  assert.throws(() => P.canonicalChange('delete_group', 'gl', { ...ok, group_id: 7 }), { name: 'ChangeError' });
  assert.throws(() => P.canonicalChange('delete_group', 'gl', { group_path: 'team', group_id: '7' }), { name: 'ChangeError' });
});

// docs/55 X-D1, web side: the two counts are decimal strings 0..99 (regexp ^(0|[1-9][0-9]?)$), both required,
// sorted into the canonical change like every other field
test('TestGroupDelExpectedCountsShape', async () => {
  const base = { group_path: 'team/sub', group_id: '9', confirm_name: 'team/sub', expected_registered: '0', registered_sha256: EMPTY_HASH };
  for (const [p, g] of [['0', '0'], ['3', '2'], ['99', '99'], ['10', '0'], ['0', '7']]) {
    const want = '{"action":"delete_group","fields":{"confirm_name":"team/sub","expected_projects":"' + p + '","expected_registered":"0","expected_subgroups":"' + g +
      '","group_id":"9","group_path":"team/sub","registered_sha256":"' + EMPTY_HASH + '"},"subject":"gl"}';
    const f = { ...base, expected_projects: p, expected_subgroups: g };
    assert.equal(P.canonicalChange('delete_group', 'gl', f), want, p + '/' + g);
    assert.equal(await P.computeChange('delete_group', 'gl', f), sha(want), p + '/' + g);
  }
  for (const bad of ['100', '01', '-1', '', ' 1', '1 ', '+1', '1.0', 'a', '3a', '٣', '0x1', '999']) {
    for (const k of COUNT_FIELDS) {
      assert.throws(() => P.canonicalChange('delete_group', 'gl', { ...base, expected_projects: '0', expected_subgroups: '0', [k]: bad }), { name: 'ChangeError' }, k + '=' + JSON.stringify(bad));
    }
  }
  for (const k of COUNT_FIELDS) {
    // a number, a boolean, or the field missing
    for (const v of [3, true, null]) assert.throws(() => P.canonicalChange('delete_group', 'gl', { ...full7(base), [k]: v }), { name: 'ChangeError' }, k + '=' + v);
    const less = full7(base);
    delete less[k];
    assert.throws(() => P.canonicalChange('delete_group', 'gl', less), { name: 'ChangeError' }, 'without ' + k);
  }
  assert.equal(P.EXPECTED_COUNT_RE.source, '^(0|[1-9][0-9]?)$');
});

// web-side cases of the widened rule (mirrors registrymsg: a single ValidName or a ValidGroupPath)
test('TestGroupDelConfirmNameIsANameOrAWholePath', () => {
  const f = (confirm) => full7({ group_path: 'team/sub/leaf', group_id: '9', confirm_name: confirm });
  for (const good of ['leaf', 'team/sub/leaf', 'team', 'a1/b2/c3/d4', 'ab']) {
    const c = P.canonicalChange('delete_group', 'gl', f(good));
    assert.ok(c.includes('"confirm_name":' + JSON.stringify(good)), good);
  }
  for (const bad of ['', 'Leaf', 'team/', '/team', 'team//sub', 'a1/b2/c3/d4/e5', 'team/../x', 'team/Sub', 'x', 'team sub', 'team/sub/', '1team', 'team\\sub', 'a'.repeat(41)]) {
    assert.throws(() => P.canonicalChange('delete_group', 'gl', f(bad)), { name: 'ChangeError' }, JSON.stringify(bad));
  }
});

test('TestGroupDeleteMessagePattern', () => {
  const base = VEC.messages[0].text;
  // the new action is a registry message
  assert.equal(wa.checkRegistryMessage(base).action, 'delete_group');
  // malformed delete_group messages are refused
  const bad = [
    base.replace('action: delete_group', 'action: delete_groups'),
    base.replace('action: delete_group', 'action: Delete_group'),
    base.replace('subject: gl', 'subject: GL'),
    base.replace('subject: gl', 'subject: '),
    base.replace(/change: [0-9a-f]{64}/, 'change: ' + 'a'.repeat(63)),
    base.replace(/change: [0-9a-f]{64}/, 'change: ' + 'A'.repeat(64)),
    base.replace(/request: [0-9a-f]{32}/, 'request: ' + 'b'.repeat(31)),
    base.replace('issued: 2026-11-18T10:04:05Z', 'issued: 2026-11-18T10:04:05+09:00'),
    base.replace('\nsubject: gl\n', '\n'),
    base.slice(0, -1),
    base + 'x',
    base + 'extra: 1\n',
    'aigate-registry-v2' + base.slice('aigate-registry-v1'.length),
    base.replace('subject: gl', 'subject: gl​'),
  ];
  for (const m of bad) assert.throws(() => wa.checkRegistryMessage(m), JSON.stringify(m));
  // the existing actions behave as before: each still parses, a made-up one does not
  const actions = ['register_project', 'set_flag', 'set_token', 'delete_token', 'set_provider', 'delete_provider', 'create_group', 'create_project',
    'link_project', 'attach_remote', 'remove_project', 'delete_remote_repo', 'remove_deploy_key', 'clear_orphan'];
  for (const a of actions) assert.equal(wa.checkRegistryMessage(base.replace('delete_group', a)).action, a);
  assert.throws(() => wa.checkRegistryMessage(base.replace('delete_group', 'purge_group')));
  // a repair message is still not a registry message, and a delete_group message is not a repair one
  assert.throws(() => wa.checkRegistryMessage(base.replace('delete_group', 'repair_task')));
  assert.throws(() => wa.checkRepairMessage(base));
  // the pinned pattern itself is byte-identical (the Go test TestConstantsAgreeWithWeb/repair pins it too)
  const src = readFileSync(new URL('../static/webauthn.js', import.meta.url), 'utf8');
  assert.ok(src.includes("'action: (register_project|set_flag|set_token|delete_token|set_provider|delete_provider|create_group|create_project|link_project|attach_remote|remove_project|delete_remote_repo|remove_deploy_key|clear_orphan)\\\\n' +"));
  assert.ok(src.includes("'action: (delete_group)\\\\n' +"));
});

// ---- the providers screen ---------------------------------------------------------

const text = (n) => n.textContent;
const norm = (n) => text(n).replace(/\s+/g, ' ').trim();
const byTag = (root, tag) => findAll(root, (e) => e.tagName === tag.toUpperCase());
const byLabel = (root, label) => byTag(root, 'button').filter((b) => norm(b).startsWith(label));
const byId = (root, id) => findAll(root, (e) => e.getAttribute('id') === id)[0];
const byData = (root, k, v) => findAll(root, (e) => (v === undefined ? e.hasAttribute('data-' + k) : e.getAttribute('data-' + k) === v));
const cls = (e) => (e.getAttribute('class') || '').split(/\s+/).filter(Boolean);
const click = (b) => { for (const f of b.listeners.click || []) f({ preventDefault() {} }); };
const fire = (n, ev, e) => { for (const f of n.listeners[ev] || []) f(e || {}); };
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
async function until(cond, what) {
  for (let i = 0; i < 300; i++) {
    if (cond()) return;
    await sleep(2);
  }
  assert.fail('timed out waiting for ' + what);
}
const toAB = (b) => { const x = new Uint8Array(b); return x.buffer.slice(x.byteOffset, x.byteOffset + x.byteLength); };
const CRED = new Uint8Array(32).fill(7);
const SIGNERS = { signers: [{ id: 'phone', credential_id: wa.b64uEncode(CRED), label: 'x' }] };
const SESSION = { principal: 'phone', kind: 'session', expires: '2026-11-11T00:00:00Z' };
const HOSTILE = '<img src=x onerror=alert(1)> SERVER-WORDS';

class Auth {
  constructor(events) { this.gets = []; this.events = events; this.fail = null; }
  async get(opts) {
    this.gets.push(opts);
    this.events.push('sign');
    if (this.fail) throw this.fail;
    return {
      type: 'public-key', rawId: toAB(CRED),
      response: { authenticatorData: toAB([1, 2, 3]), clientDataJSON: toAB([4, 5, 6]), signature: toAB([7, 8, 9]) },
    };
  }
  async create() { throw new Error('not used'); }
}

const PROVIDERS = {
  providers: [
    { id: 'gl', kind: 'gitlab', base_url: 'http://gitlab.example:18082', ssh_url: 'ssh://git@gitlab.example', token_ref: 'gl-admin', in_use: true },
    { id: 'gh', kind: 'github', base_url: 'https://api.github.com', ssh_url: 'ssh://git@github.com', token_ref: 'github-main', in_use: false },
  ],
};
const o = (path, id, tool, reg, name) => ({ path, id, name: name === undefined ? path.slice(path.lastIndexOf('/') + 1) : name, tool_created: tool, registered_projects: reg });
// served out of order on purpose: the page draws the tree order
const ROWS = [
  o('team-x', 21, false, 0),
  o('team/sub', 12, false, 0),
  o('team', 10, false, 2),
  o('team/empty-one', 31, true, 0),
  o('team/sub/deep', 13, false, 0),
  o('team/sub/deep/leaf', 14, false, 0),
  o('old-group', 20, false, 0, 'Old Group'),
  o('gone', 22, false, 0),
  o('full', 23, true, 0),
  ...Array.from({ length: 16 }, (_, i) => o('bulk/g' + String(i + 1).padStart(2, '0'), 100 + i, i % 4 === 0, 0)),
];
const D = (path, over) => {
  const r = ROWS.find((x) => x.path === path);
  return { path, name: r.name, id: r.id, state: 'ok', tool_created: r.tool_created, registered_projects: r.registered_projects, project_count: 0, subgroup_count: 0, capped: false, ...(over || {}) };
};
const DESCRIBE = {
  'team/empty-one': D('team/empty-one'),
  'old-group': D('old-group'),
  'team/sub': D('team/sub', { subgroup_count: 1, subgroups: ['team/sub/deep'] }),
  // two projects registered on this server inside (docs/56: they go with it)
  team: D('team', { project_count: 3, subgroup_count: 2, registered: [{ id: 'test-1', remote_path: 'team/test-1' }, { id: 'test-2', remote_path: 'team/sub/test-2' }], registered_foreign: false }),
  gone: { path: 'gone', state: 'missing', tool_created: false, registered_projects: 0 },
  full: D('full', { project_count: 100, capped: true }),
  'team-x': D('team-x', { project_count: 2, projects: ['team-x/api', 'team-x/web'] }),
};
const STAMP = '서명하면 이 변경이 바로 적용됩니다. 이 서명은 5분 안에 한 번만 쓸 수 있습니다';

let seq = 0;
// regHashOf: docs/56 Y-D1 computed here independently of the page (node's own SHA-256): the ids sorted, "\n"
const regHashOf = (ids) => sha([...ids].sort().join('\n'));
// proposeFor: what orchd answers: the live counts of the group (its describe) signed as expected_* (docs/55 X-D4),
// and the registered projects of its describe as their number and the hash of their ids (docs/56 Y-D4)
async function proposeFor(provider, body, rows, over, desc) {
  const g = rows.find((r) => r.path === body.path);
  const d = (desc && desc[body.path]) || {};
  const d0 = typeof d === 'function' ? d() : d;
  const counts = { project_count: d0.project_count || 0, subgroup_count: d0.subgroup_count || 0 };
  const reg = Array.isArray(d0.registered) ? d0.registered.map((x) => x.id) : [];
  const fields = { group_path: body.path, group_id: String(g.id), confirm_name: body.confirm_name, expected_projects: String(counts.project_count), expected_subgroups: String(counts.subgroup_count),
    expected_registered: String(reg.length), registered_sha256: regHashOf(reg) };
  const change = await P.computeChange('delete_group', provider, fields);
  seq++;
  const request = seq.toString(16).padStart(32, '0');
  const issued = '2026-11-18T03:00:00Z';
  return {
    action: 'delete_group', subject: provider, fields,
    message: 'aigate-registry-v1\naction: delete_group\nsubject: ' + provider + '\nchange: ' + change + '\nrequest: ' + request + '\nissued: ' + issued + '\n',
    change, request, issued,
    preview: ["[중요] 제공자 '" + provider + "'의 GitLab 그룹 '" + body.path + "'(id " + g.id + ')를 삭제합니다. 되돌릴 수 없습니다',
      "지금 프로젝트 0개·하위 그룹 0개로 비어 있습니다. '" + body.confirm_name + "'을 직접 입력해 확인했습니다", STAMP],
    tool_created: g.tool_created,
    group: { ...g, ...counts },
    ...(typeof over === 'function' ? over(fields) : over || {}),
  };
}

const descKey = (path) => '/api/v1/providers/gl/groups/describe?path=' + encodeURIComponent(path);

// mount: the providers screen on a fake ctx. opt.rows the gl overview, opt.describe per path, opt.over route overrides.
async function mount(opt) {
  opt = opt || {};
  // a drawer left by a failed test must not stand in for this one's
  for (const c of [...globalThis.document.body.childNodes]) globalThis.document.body.removeChild(c);
  const events = [];
  const gets = [];
  let rows = structuredClone(opt.rows || ROWS);
  const desc = { ...DESCRIBE, ...(opt.describe || {}) };
  const auth = new Auth(events);
  wa.configure({ credentials: auth, subtle: webcrypto.subtle });
  const routes = {
    '/api/v1/providers': PROVIDERS,
    '/api/v1/settings/tokens': { warn_days: 14, tokens: [] },
    '/api/v1/auth/signers': SIGNERS,
    '/api/v1/providers/gl/groups/overview': (b, o2) => {
      gets.push(o2);
      events.push('overview');
      if (opt.listFail && opt.listFail()) throw apiError(502, 'provider_unreachable', HOSTILE);
      return { provider: 'gl', groups: structuredClone(rows), truncated: !!opt.truncated };
    },
    '/api/v1/providers/gh/groups': (b, o2) => {
      gets.push(o2);
      events.push('owners');
      return { groups: [{ path: 'SampleUser', name: 'SampleUser', kind: 'user' }, { path: 'acme-org', name: 'acme-org', kind: 'org' }, { path: 'bad login!', kind: 'org' }], truncated: false };
    },
    'POST /api/v1/providers/gl/groups/delete/propose': (b) => {
      events.push('propose');
      if (opt.proposeErr) throw opt.proposeErr;
      return proposeFor('gl', b, rows, opt.proposeOver, desc);
    },
    'POST /api/v1/providers/gl/groups/delete/apply': (b) => {
      events.push('apply');
      if (opt.applyErr) throw opt.applyErr;
      rows = rows.filter((r) => r.path !== b.path);
      return { provider: 'gl', group: b.path, state: 'requested', ...(opt.applyOver || {}) };
    },
    ...(opt.over || {}),
  };
  for (const r of opt.rows || ROWS) {
    if (opt.over && opt.over[descKey(r.path)]) continue; // a test's own describe route wins
    routes[descKey(r.path)] = (b, o2) => {
      gets.push(o2);
      events.push('describe');
      if (opt.descFail) throw apiError(502, 'provider_unreachable', HOSTILE);
      const d = desc[r.path];
      if (d === undefined) throw apiError(404, 'not_found', HOSTILE);
      return typeof d === 'function' ? d() : structuredClone(d);
    };
  }
  const ctx = fakeCtx(routes, { session: SESSION });
  ctx.events = events;
  ctx.gets = gets;
  ctx.auth = auth;
  P.providersView(ctx);
  await until(() => byLabel(ctx.root, '제공자 추가').length > 0, 'providers list');
  return ctx;
}
const provRow = (ctx, id) => byTag(ctx.root, 'tr').find((tr) => byData(tr, 'focus-key', 'gv-' + id).length > 0);
const drawer = () => findAll(globalThis.document.body, (e) => cls(e).includes('ui-drawer'))[0];
const panelHost = () => byData(globalThis.document.body, 'gv')[0];
const gvRowNow = (path) => byData(globalThis.document.body, 'gv-row', path)[0];
// gvRow: the row of a path; when it is on another page, the search narrows the list to it first
function gvRow(path) {
  if (!gvRowNow(path) && panelHost()) {
    const s = byId(globalThis.document.body, 'gv-search');
    s.value = path;
    fire(s, 'input');
  }
  return gvRowNow(path);
}
const gvPaths = () => byData(globalThis.document.body, 'gv-row').map((e) => e.getAttribute('data-gv-row'));
async function openGl(ctx) {
  click(byLabel(provRow(ctx, 'gl'), '그룹 보기')[0]);
  await until(() => !!panelHost() && byData(panelHost(), 'gv-row').length > 0, 'groups panel');
}
async function countOf(path) {
  click(byLabel(gvRow(path), '개수 보기')[0]);
  await until(() => byData(gvRow(path), 'gv-count', path).length > 0, 'count of ' + path);
}
function menuOf(path) {
  if (!byData(gvRow(path), 'menu').length) click(byData(gvRow(path), 'focus-key', 'gv-more-' + path)[0]);
  return findAll(gvRow(path), (e) => e.getAttribute('role') === 'menu')[0];
}
const menuBtn = (path, key) => byData(menuOf(path), 'menu', key)[0];
const inlinePanel = (ctx) => byData(ctx.root, 'panel', 'group-delete')[0];
const signBtn = (ctx) => byLabel(inlinePanel(ctx), '패스키로 승인')[0];
function type(ctx, v) {
  const i = byId(ctx.root, 'cg-typed');
  i.value = v;
  fire(i, 'input');
}
// openDelete: the panel, 개수 보기 of path, then 삭제 from its menu (the drawer closes, the inline panel opens)
async function openDelete(ctx, path) {
  await openGl(ctx);
  await countOf(path);
  click(menuBtn(path, 'delete'));
  await until(() => !!inlinePanel(ctx), 'inline panel');
}
const resultText = (ctx) => (byData(ctx.root, 'groups-result', 'gl')[0] ? text(byData(ctx.root, 'groups-result', 'gl')[0]) : null);

test('TestProviderRowsOpenGroupsOrOwnersAndNoSectionBelow', async () => {
  const ctx = await mount();
  // GitLab and GitHub: 그룹 보기 (docs/58: both say 그룹); nothing is read before a press
  assert.equal(byLabel(provRow(ctx, 'gl'), '그룹 보기').length, 1);
  assert.equal(byLabel(provRow(ctx, 'gh'), '그룹 보기').length, 1);
  assert.equal(byLabel(provRow(ctx, 'gh'), '소유자 보기').length, 0);
  assert.ok(!ctx.calls.some((c) => c.includes('/groups') || c.includes('created-groups')));
  // the docs/52 section under the table is gone
  assert.ok(!text(ctx.root).includes('이 도구가 만든 그룹'));
  assert.equal(byData(ctx.root, 'groups').length, 0);
  assert.equal(byTag(ctx.root, 'table').length, 1);
  assert.equal(ctx.pollers.length, 0);
  ctx.leave();
});

test('TestGroupsPanelIsADrawerThatClosesAndKeepsItsList', async () => {
  const ctx = await mount();
  const opener = byLabel(provRow(ctx, 'gl'), '그룹 보기')[0];
  opener.focus();
  await openGl(ctx);
  const d = drawer();
  assert.deepEqual(cls(d), ['ui-dialog', 'ui-drawer', 'is-fallback']);
  assert.equal(d.getAttribute('role'), 'dialog');
  assert.equal(d.getAttribute('aria-modal'), 'true');
  assert.deepEqual(cls(d.parentNode), ['ui-dialog-backdrop', 'ui-drawer-backdrop']);
  // the head: provider name and kind, 새로고침, close
  const title = byId(d, d.getAttribute('aria-labelledby'));
  assert.equal(text(title), '그룹 · gl (GitLab)');
  assert.equal(byLabel(findAll(d, (e) => cls(e).includes('ui-dialog-head'))[0], '새로고침').length, 1);
  // the fixed foot holds 새 그룹 만들기
  assert.equal(byLabel(findAll(d, (e) => cls(e).includes('ui-drawer-foot'))[0], '새 그룹 만들기').length, 1);
  // the list is read once with the long timeout and is not in the view's root
  assert.deepEqual(ctx.events, ['overview']);
  assert.ok(ctx.gets[0].timeoutMs === P.GROUP_OVERVIEW_TIMEOUT_MS && P.GROUP_OVERVIEW_TIMEOUT_MS > 70000);
  assert.ok(!ctx.root.contains(d));
  // ESC closes it and the 그룹 보기 button has the focus again
  fire(d, 'keydown', { key: 'Escape', preventDefault() {} });
  assert.equal(drawer(), undefined);
  assert.equal(globalThis.document.activeElement, byLabel(provRow(ctx, 'gl'), '그룹 보기')[0]);
  // opening again uses the kept list (no new read); 새로고침 reads again
  await openGl(ctx);
  assert.deepEqual(ctx.events, ['overview']);
  click(byLabel(drawer(), '새로고침')[0]);
  await until(() => ctx.events.length === 2, 'reload');
  assert.deepEqual(ctx.events, ['overview', 'overview']);
  // the backdrop closes it too
  await until(() => byData(panelHost(), 'gv-row').length > 0, 'rows again');
  const bd = drawer().parentNode;
  fire(bd, 'click', { target: bd });
  assert.equal(drawer(), undefined);
  // leaving the screen closes an open drawer
  await openGl(ctx);
  ctx.leave();
  assert.equal(drawer(), undefined);
});

test('TestGroupsPanelTreeBadgesFiltersSearchAndPages', async () => {
  const ctx = await mount({ truncated: true });
  await openGl(ctx);
  // tree order (a group's subgroups right under it, before 'team-x'), 20 a page
  const BULK = Array.from({ length: 16 }, (_, i) => 'bulk/g' + String(i + 1).padStart(2, '0'));
  assert.deepEqual(gvPaths(), [...BULK, 'full', 'gone', 'old-group', 'team']);
  // indentation by depth
  assert.ok(cls(gvRow('bulk/g01')).includes('ui-gv-d1'));
  assert.ok(cls(gvRow('team')).includes('ui-gv-d0'));
  // badges
  const badges = (p) => byData(gvRow(p), 'badge').map((b) => [b.getAttribute('data-badge'), text(b)]);
  assert.deepEqual(badges('bulk/g01'), [['tool', '도구가 만듦']]);
  assert.deepEqual(badges('bulk/g02'), [['existing', '기존']]);
  assert.deepEqual(badges('team'), [['projects', '프로젝트 2개 등록']]);
  // the pager: "1–20 / 총 25건", page 2 has the rest
  const pager = findAll(panelHost(), (e) => cls(e).includes('ui-pager'))[0];
  assert.ok(text(pager).includes('1–20 / 총 25건'));
  click(byData(pager, 'focus-key', 'pg-2')[0]);
  await until(() => gvPaths().length === 5, 'page 2');
  assert.deepEqual(gvPaths(), ['team/empty-one', 'team/sub', 'team/sub/deep', 'team/sub/deep/leaf', 'team-x']);
  assert.ok(cls(gvRow('team/sub/deep/leaf')).includes('ui-gv-d3'));
  // the whole path is shown on every row (a subgroup's place is visible without its parent)
  assert.equal(text(byData(gvRow('team/sub/deep/leaf'), 'gv-path', 'team/sub/deep/leaf')[0]), 'team/sub/deep/leaf');
  // a filter goes back to page 1
  const chip = (k) => byData(panelHost(), 'focus-key', 'gv-f-' + k)[0];
  click(chip('tool'));
  assert.equal(chip('tool').getAttribute('aria-pressed'), 'true');
  assert.deepEqual(gvPaths(), ['bulk/g01', 'bulk/g05', 'bulk/g09', 'bulk/g13', 'full', 'team/empty-one']);
  click(chip('projects'));
  assert.deepEqual(gvPaths(), ['team']);
  click(chip('existing'));
  assert.ok(!gvPaths().includes('team') && !gvPaths().includes('full') && gvPaths().includes('old-group'));
  click(chip('all'));
  // search: a part of the path or the name, any case
  const s = byId(globalThis.document.body, 'gv-search');
  s.value = 'OLD gr';
  fire(s, 'input');
  assert.deepEqual(gvPaths(), ['old-group']);
  s.value = 'sub/de';
  fire(s, 'input');
  assert.deepEqual(gvPaths(), ['team/sub/deep', 'team/sub/deep/leaf']);
  s.value = 'nothing-like-this';
  fire(s, 'input');
  assert.equal(text(byData(panelHost(), 'gv-empty', 'gl')[0]), P.GROUP_LIST_NONE);
  // the server said it cut the list
  assert.equal(text(byData(panelHost(), 'gv-truncated', 'gl')[0]), P.GROUP_LIST_TRUNCATED);
  // only the one list read: no describe was made by filtering or paging
  assert.deepEqual(ctx.events, ['overview']);
  ctx.leave();
});

test('TestGroupsPanelReadFailureEmptyAndBadRows', async () => {
  let fail = true;
  let ctx = await mount({ listFail: () => fail });
  click(byLabel(provRow(ctx, 'gl'), '그룹 보기')[0]);
  await until(() => byData(globalThis.document.body, 'gv-error', 'gl').length > 0, 'failure');
  assert.equal(text(byData(panelHost(), 'gv-error', 'gl')[0]), P.GROUP_LIST_FAILED);
  assert.ok(!text(panelHost()).includes('SERVER-WORDS'));
  fail = false;
  click(byLabel(panelHost(), '다시 시도')[0]);
  await until(() => gvPaths().length > 0, 'rows after retry');
  ctx.leave();
  ctx = await mount({ rows: [] });
  await (async () => { click(byLabel(provRow(ctx, 'gl'), '그룹 보기')[0]); await until(() => byData(globalThis.document.body, 'gv-empty', 'gl').length > 0, 'empty'); })();
  assert.equal(text(byData(panelHost(), 'gv-empty', 'gl')[0]), P.GROUP_LIST_EMPTY);
  ctx.leave();
  // a malformed answer is a failure; a bad row is dropped and counted
  ctx = await mount({ over: { '/api/v1/providers/gl/groups/overview': { provider: 'other', groups: [] } } });
  click(byLabel(provRow(ctx, 'gl'), '그룹 보기')[0]);
  await until(() => byData(globalThis.document.body, 'gv-error', 'gl').length > 0, 'malformed');
  ctx.leave();
  ctx = await mount({ rows: [ROWS[0], { ...ROWS[1], path: '../x' }, { ...ROWS[2], id: '10' }, { ...ROWS[3], tool_created: 'yes' }, { ...ROWS[4], registered_projects: -1 }] });
  await openGl(ctx);
  assert.deepEqual(gvPaths(), ['team-x']);
  assert.ok(text(panelHost()).includes('4개는 모양이 맞지 않아'));
  ctx.leave();
});

test('TestGroupCountIsReadOnlyWhenPressedOneAtATime', async () => {
  let release;
  const slow = () => new Promise((r) => { release = () => r(structuredClone(DESCRIBE['team/empty-one'])); });
  const ctx = await mount({ describe: { 'team/empty-one': slow } });
  await openGl(ctx);
  // nothing counted on open, not even for 도구가 만듦 or 프로젝트 있음 rows
  assert.deepEqual(ctx.events, ['overview']);
  click(byLabel(gvRow('team/empty-one'), '개수 보기')[0]);
  await until(() => ctx.events.length === 2, 'describe');
  assert.equal(ctx.calls[ctx.calls.length - 1], descKey('team/empty-one'));
  assert.ok(ctx.gets[1].timeoutMs === P.GROUP_DESCRIBE_TIMEOUT_MS && P.GROUP_DESCRIBE_TIMEOUT_MS > 70000);
  // one at a time: every 개수 보기 is off while one is out
  assert.ok(byLabel(gvRow('old-group'), '개수 보기')[0].hasAttribute('disabled'));
  click(byLabel(gvRow('old-group'), '개수 보기')[0]);
  await sleep(5);
  assert.equal(ctx.events.filter((e) => e === 'describe').length, 1);
  release();
  await until(() => byData(gvRow('team/empty-one'), 'gv-count').length > 0, 'count');
  assert.equal(text(byData(gvRow('team/empty-one'), 'gv-count')[0]), '프로젝트 0개 · 하위 그룹 0개');
  assert.ok(!byLabel(gvRow('old-group'), '개수 보기')[0].hasAttribute('disabled'));
  // the other states
  await countOf('team');
  assert.equal(text(byData(gvRow('team'), 'gv-count')[0]), '프로젝트 3개 · 하위 그룹 2개');
  await countOf('gone');
  assert.equal(text(byData(gvRow('gone'), 'gv-count')[0]), 'GitLab에 없습니다');
  await countOf('full');
  assert.equal(text(byData(gvRow('full'), 'gv-count')[0]), '프로젝트·하위 그룹 100개 이상');
  // an answer for another path or of a bad shape is a failure line
  ctx.leave();
  const c2 = await mount({ describe: { 'old-group': { ...DESCRIBE['old-group'], path: 'team' } } });
  await openGl(c2);
  click(byLabel(gvRow('old-group'), '개수 보기')[0]);
  await until(() => text(gvRow('old-group')).includes('개수를 읽지 못했습니다'), 'bad describe');
  c2.leave();
});

test('TestGroupMenuItemsAndWhyTheyAreOff', async () => {
  const ctx = await mount();
  await openGl(ctx);
  const m = menuOf('old-group');
  assert.equal(byData(gvRow('old-group'), 'focus-key', 'gv-more-old-group')[0].getAttribute('aria-expanded'), 'true');
  assert.deepEqual(findAll(m, (e) => e.getAttribute('role') === 'menuitem').map(norm), ['이 그룹에 프로젝트 만들기', '하위 그룹 만들기', '경로 복사', '그룹 삭제']);
  // 삭제 is off until the count is known, with the reason as its description
  const del = menuBtn('old-group', 'delete');
  assert.ok(del.hasAttribute('disabled'));
  assert.equal(text(byId(m, del.getAttribute('aria-describedby'))), P.GROUP_COUNT_FIRST);
  // ESC closes the menu only (the drawer stays), focus goes back to ⋯
  let stopped = false;
  fire(m, 'keydown', { key: 'Escape', preventDefault() {}, stopPropagation() { stopped = true; }, currentTarget: m });
  assert.ok(stopped);
  assert.equal(findAll(gvRow('old-group'), (e) => e.getAttribute('role') === 'menu').length, 0);
  assert.ok(!!drawer());
  assert.equal(globalThis.document.activeElement, byData(gvRow('old-group'), 'focus-key', 'gv-more-old-group')[0]);
  // after 개수 보기 (docs/55 X-D5 (1)): ok and not capped and nothing of this server inside -> on, empty or not
  await countOf('old-group');
  assert.ok(!menuBtn('old-group', 'delete').hasAttribute('disabled'));
  await countOf('team/sub');
  assert.ok(!menuBtn('team/sub', 'delete').hasAttribute('disabled'), 'subgroups inside: on');
  assert.equal(byData(menuOf('team/sub'), 'why', 'delete').length, 0);
  await countOf('team-x');
  assert.ok(!menuBtn('team-x', 'delete').hasAttribute('disabled'), 'projects inside: on');
  await countOf('full');
  assert.ok(menuBtn('full', 'delete').hasAttribute('disabled'));
  assert.equal(text(byData(menuOf('full'), 'why', 'delete')[0]), '프로젝트나 하위 그룹이 100개 이상이라 지울 수 없습니다');
  await countOf('gone');
  assert.equal(text(byData(menuOf('gone'), 'why', 'delete')[0]), 'GitLab에 그룹이 없습니다');
  // docs/56 Y-D5 (1): a group with projects registered on this server is like any other: count first, then on
  assert.equal(text(byData(menuOf('team'), 'why', 'delete')[0]), P.GROUP_COUNT_FIRST);
  await countOf('team');
  assert.ok(!menuBtn('team', 'delete').hasAttribute('disabled'), 'registered projects inside: on');
  assert.equal(byData(menuOf('team'), 'why', 'delete').length, 0);
  // a fourth-level group has no subgroups
  const s = byId(globalThis.document.body, 'gv-search');
  s.value = 'leaf';
  fire(s, 'input');
  assert.ok(menuBtn('team/sub/deep/leaf', 'subgroup').hasAttribute('disabled'));
  assert.equal(text(byData(menuOf('team/sub/deep/leaf'), 'why', 'subgroup')[0]), '그룹은 4단계까지만 만들 수 있습니다');
  // none of this signed or sent anything
  assert.equal(ctx.posts.length, 0);
  ctx.leave();
});

test('TestGroupMenuLeadsToFilledInFormsAndCopies', async () => {
  // 이 그룹에 프로젝트 만들기: the drawer closes, the address of the filled-in create form
  let ctx = await mount();
  await openGl(ctx);
  click(menuBtn('team/sub', 'project'));
  assert.equal(drawer(), undefined);
  assert.deepEqual(ctx.nav, ['#/projects/add?source=new&provider=gl&group=team%2Fsub']); // docs/58 phase 4: the wizard's address
  ctx.leave();
  // 하위 그룹 만들기
  ctx = await mount();
  await openGl(ctx);
  click(menuBtn('team/sub', 'subgroup'));
  assert.deepEqual(ctx.nav, ['#/projects/add?source=new&provider=gl&parent=team%2Fsub']);
  ctx.leave();
  // the fixed foot: 새 그룹 만들기 (top level)
  ctx = await mount();
  await openGl(ctx);
  click(byLabel(drawer(), '새 그룹 만들기')[0]);
  assert.deepEqual(ctx.nav, ['#/projects/add?source=new&provider=gl&parent=']);
  assert.equal(ctx.posts.length, 0);
  ctx.leave();
  // 경로 복사: the clipboard, else the path is selected and the panel says so
  const had = Object.getOwnPropertyDescriptor(globalThis.navigator, 'clipboard');
  const got = [];
  Object.defineProperty(globalThis.navigator, 'clipboard', { configurable: true, value: { writeText: async (t) => { got.push(t); } } });
  try {
    ctx = await mount();
    await openGl(ctx);
    click(menuBtn('team/sub', 'copy'));
    await until(() => text(panelHost()).includes('경로를 복사했습니다'), 'copied');
    assert.deepEqual(got, ['team/sub']);
    Object.defineProperty(globalThis.navigator, 'clipboard', { configurable: true, value: { writeText: async () => { throw new Error('denied'); } } });
    click(menuBtn('old-group', 'copy'));
    await until(() => text(panelHost()).includes('복사하지 못했습니다'), 'fallback');
    ctx.leave();
  } finally {
    if (had) Object.defineProperty(globalThis.navigator, 'clipboard', had); else delete globalThis.navigator.clipboard;
  }
  // the address helpers refuse anything that is not a checked id and path
  assert.equal(P.newProjectHash('GL', 'team'), null);
  assert.equal(P.newProjectHash('gl', '../x'), null);
  assert.equal(P.newGroupHash('gl', 'a1/b2/c3/d4'), null);
  assert.equal(P.newGroupHash('gl', 'Team'), null);
});

test('TestGitHubOwnersPanelIsReadOnly', async () => {
  const ctx = await mount();
  click(byLabel(provRow(ctx, 'gh'), '그룹 보기')[0]);
  await until(() => !!panelHost() && byData(panelHost(), 'gv-row').length > 0, 'owners');
  assert.equal(text(byId(drawer(), drawer().getAttribute('aria-labelledby'))), '그룹 · gh (GitHub)');
  assert.deepEqual(gvPaths(), ['SampleUser', 'acme-org']);
  assert.ok(text(gvRow('SampleUser')).includes('내 계정') && text(gvRow('acme-org')).includes('조직'));
  assert.ok(text(panelHost()).includes('1개는 모양이 맞지 않아'));
  // no create, no delete, no count, no menu, no foot
  assert.equal(byLabel(drawer(), '새 그룹 만들기').length, 0);
  assert.equal(byLabel(drawer(), '개수 보기').length, 0);
  assert.equal(findAll(drawer(), (e) => e.getAttribute('aria-haspopup') === 'menu').length, 0);
  assert.equal(findAll(drawer(), (e) => cls(e).includes('ui-drawer-foot')).length, 0);
  assert.deepEqual(ctx.events, ['owners']);
  ctx.leave();
});

test('TestGroupDeletePanelIsInlineAndGatedByTheExactConfirmation', async () => {
  // a group this tool created: its last segment
  let ctx = await mount();
  await openDelete(ctx, 'team/empty-one');
  // the drawer closed first; the signed step is inline in the view, no dialog anywhere
  assert.equal(drawer(), undefined);
  assert.equal(findAll(globalThis.document.body, (e) => e.getAttribute('role') === 'dialog' || e.tagName === 'DIALOG').length, 0);
  assert.ok(ctx.root.contains(inlinePanel(ctx)));
  const facts = Object.fromEntries(byData(inlinePanel(ctx), 'field').map((e) => [e.getAttribute('data-field'), text(e)]));
  assert.equal(facts.name, '그룹 이름: empty-one');
  assert.equal(facts.group_path, '경로: team/empty-one');
  assert.equal(facts.group_id, '그룹 번호: 31');
  assert.equal(facts.empty, '내용: 프로젝트 0개 · 하위 그룹 0개');
  assert.ok(text(inlinePanel(ctx)).includes('GitLab은 삭제 요청을 받은 뒤 잠시 뒤에 그룹을 지웁니다'));
  assert.equal(byData(inlinePanel(ctx), 'warn', 'existing').length, 0, 'no warning for a group this tool made');
  const label = findAll(inlinePanel(ctx), (e) => e.tagName === 'LABEL')[0];
  assert.equal(label.getAttribute('for'), 'cg-typed');
  assert.ok(text(label).includes('그룹 이름 empty-one'));
  assert.ok(signBtn(ctx).hasAttribute('disabled'));
  for (const wrong of ['', 'empty', 'Empty-one', 'empty-one ', 'team/empty-one', 'empty-onex']) {
    type(ctx, wrong);
    assert.ok(signBtn(ctx).hasAttribute('disabled'), JSON.stringify(wrong));
  }
  type(ctx, 'empty-one');
  assert.ok(!signBtn(ctx).hasAttribute('disabled'));
  // cancel closes it, nothing was sent, focus goes back to the provider's 그룹 보기
  click(byLabel(inlinePanel(ctx), '취소')[0]);
  assert.equal(inlinePanel(ctx), undefined);
  assert.equal(ctx.posts.length, 0);
  assert.equal(globalThis.document.activeElement, byLabel(provRow(ctx, 'gl'), '그룹 보기')[0]);
  ctx.leave();
  // a group this tool did not create: the whole path, and the red warning
  ctx = await mount();
  await openDelete(ctx, 'old-group');
  const warn = byData(inlinePanel(ctx), 'warn', 'existing')[0];
  assert.equal(text(warn), P.GROUP_DEL_WARN_EXISTING);
  assert.ok(cls(warn).includes('err'));
  assert.ok(text(findAll(inlinePanel(ctx), (e) => e.tagName === 'LABEL')[0]).includes('전체 경로 old-group'));
  assert.equal(text(byData(inlinePanel(ctx), 'field', 'name')[0]), '그룹 이름: Old Group');
  ctx.leave();
});

test('TestGroupDeleteExistingGroupNeedsTheWholePath', async () => {
  const extra = o('team/sub/plain', 40, false, 0);
  const rows = [...ROWS, extra];
  const over = { [descKey('team/sub/plain')]: () => ({ path: 'team/sub/plain', name: 'plain', id: 40, state: 'ok', tool_created: false, registered_projects: 0, project_count: 0, subgroup_count: 0, capped: false }) };
  const ctx = await mount({ rows, over });
  await openGl(ctx);
  const s = byId(globalThis.document.body, 'gv-search');
  s.value = 'plain';
  fire(s, 'input');
  await countOf('team/sub/plain');
  click(menuBtn('team/sub/plain', 'delete'));
  await until(() => !!inlinePanel(ctx), 'inline');
  for (const wrong of ['plain', 'sub/plain', 'Team/sub/plain', 'team/sub/plain/']) {
    type(ctx, wrong);
    assert.ok(signBtn(ctx).hasAttribute('disabled'), wrong);
  }
  type(ctx, 'team/sub/plain');
  assert.ok(!signBtn(ctx).hasAttribute('disabled'));
  click(signBtn(ctx));
  await until(() => resultText(ctx) !== null, 'result');
  const [pp, pa] = ctx.posts;
  assert.deepEqual(pp.body, { path: 'team/sub/plain', confirm_name: 'team/sub/plain' });
  assert.equal(pa.body.confirm_name, 'team/sub/plain');
  assert.equal(pa.body.change, await P.computeChange('delete_group', 'gl', full7({ group_path: 'team/sub/plain', group_id: '40', confirm_name: 'team/sub/plain', expected_projects: '0', expected_subgroups: '0' })));
  assert.equal(resultText(ctx), P.GROUP_DEL_OK);
  ctx.leave();
});

test('TestGroupDeleteFlowOrderAndLongTimeouts', async () => {
  const ctx = await mount();
  await openDelete(ctx, 'team/empty-one');
  type(ctx, 'empty-one');
  click(signBtn(ctx));
  await until(() => resultText(ctx) !== null && ctx.events[ctx.events.length - 1] === 'overview' && ctx.events.length === 6, 'result');
  // list -> count -> propose -> (the browser's check) -> passkey -> apply -> the list is read again
  assert.deepEqual(ctx.events, ['overview', 'describe', 'propose', 'sign', 'apply', 'overview']);
  const [pp, pa] = ctx.posts;
  assert.equal(pp.path, '/api/v1/providers/gl/groups/delete/propose');
  assert.deepEqual(pp.body, { path: 'team/empty-one', confirm_name: 'empty-one' });
  assert.ok(pp.opts.timeoutMs > 70000 && pp.opts.noRetry429 === true);
  assert.equal(pa.path, '/api/v1/providers/gl/groups/delete/apply');
  assert.deepEqual(Object.keys(pa.body).sort(), ['change', 'confirm_name', 'issued', 'path', 'request', 'signature']);
  assert.equal(pa.body.path, 'team/empty-one');
  assert.equal(pa.body.confirm_name, 'empty-one');
  const want = await P.computeChange('delete_group', 'gl', full7({ group_path: 'team/empty-one', group_id: '31', confirm_name: 'empty-one', expected_projects: '0', expected_subgroups: '0' }));
  assert.equal(pa.body.change, want);
  assert.equal(pa.body.signature.signer, 'phone');
  assert.equal(pa.opts.timeoutMs, P.GROUP_DELETE_APPLY_TIMEOUT_MS);
  assert.ok(pa.opts.timeoutMs > 125000 && pa.opts.noRetry429 === true);
  // the passkey signed the SHA-256 of exactly the server's message
  const msg = 'aigate-registry-v1\naction: delete_group\nsubject: gl\nchange: ' + want + '\nrequest: ' + pa.body.request + '\nissued: ' + pa.body.issued + '\n';
  assert.deepEqual(Buffer.from(ctx.auth.gets[0].publicKey.challenge).toString('hex'), sha(msg));
  // the result, with the way back to the groups; the row is gone from the kept list
  assert.equal(resultText(ctx), P.GROUP_DEL_OK);
  assert.equal(inlinePanel(ctx), undefined);
  click(byData(ctx.root, 'focus-key', 'gv-again')[0]);
  await until(() => !!panelHost() && byData(panelHost(), 'gv-empty', 'gl').length > 0, 'panel again');
  // the search typed before is kept; the deleted group is not in the list read again
  assert.equal(text(byData(panelHost(), 'gv-empty', 'gl')[0]), P.GROUP_LIST_NONE);
  assert.equal(byId(globalThis.document.body, 'gv-search').value, 'team/empty-one');
  ctx.leave();
});

test('TestGroupDeleteNeverSignsWhatTheScreenDoesNotSay', async () => {
  const cases = {
    'other id': { fields: full7({ group_path: 'team/empty-one', group_id: '99', confirm_name: 'empty-one', expected_projects: '0', expected_subgroups: '0' }) },
    'other path': { fields: full7({ group_path: 'team/sub', group_id: '31', confirm_name: 'empty-one', expected_projects: '0', expected_subgroups: '0' }) },
    'fields without the counts': { fields: { group_path: 'team/empty-one', group_id: '31', confirm_name: 'empty-one' } },
    'change of other values': { change: 'a'.repeat(64) },
    'other subject': { subject: 'gl2' },
    'other action': { action: 'delete_remote_repo' },
    'message of another action': { message: 'aigate-registry-v1\naction: set_flag\nsubject: gl\nchange: ' + 'a'.repeat(64) + '\nrequest: ' + 'b'.repeat(32) + '\nissued: 2026-11-18T03:00:00Z\n' },
    'other group row': { group: { ...ROWS[1], project_count: 0, subgroup_count: 0 } },
    'preview without the id': { preview: ['그룹을 지웁니다', STAMP] },
    // the server thinks this tool did not make it (so the whole path would have been the confirmation)
    'tool_created differs': { tool_created: false },
    'tool_created said nowhere': { tool_created: undefined, group: { ...ROWS[3], tool_created: undefined } },
    'group says not tool made': { group: { ...ROWS[3], tool_created: false } },
    'group says not tool made, top level missing': { tool_created: undefined, group: { ...ROWS[3], tool_created: false } },
  };
  for (const [name, over] of Object.entries(cases)) {
    const ctx = await mount({ proposeOver: over });
    await openDelete(ctx, 'team/empty-one');
    type(ctx, 'empty-one');
    click(signBtn(ctx));
    await until(() => byData(ctx.root, 'warn', 'mismatch').length > 0, 'mismatch ' + name);
    await sleep(5);
    assert.deepEqual(ctx.events, ['overview', 'describe', 'propose'], name);
    assert.equal(ctx.auth.gets.length, 0, name);
    ctx.leave();
  }
});

test('TestGroupDeleteToolCreatedMaySitOnTheGroupRowOnly', async () => {
  for (const over of [{ tool_created: undefined }, { group: { path: 'team/empty-one', id: 31 } }]) {
    const ctx = await mount({ proposeOver: over });
    await openDelete(ctx, 'team/empty-one');
    type(ctx, 'empty-one');
    click(signBtn(ctx));
    await until(() => resultText(ctx) !== null, 'result');
    assert.equal(resultText(ctx), P.GROUP_DEL_OK, JSON.stringify(over));
    ctx.leave();
  }
});

test('TestGroupDeleteErrorTextsPerCode', async () => {
  const codes = [['remote_changed', 409], ['provider_unreachable', 502], ['group_not_empty', 409], ['confirm_mismatch', 400], ['group_changed', 409], ['group_too_large', 409],
    ['group_in_use', 409], ['change_mismatch', 400], ['not_signed', 400], ['bad_request', 400], ['remove_refused', 502], ['provider_rate_limited', 429],
    ['delete_rate_limited', 429], ['busy', 409], ['project_rate_limited', 429], ['not_supported_for_provider', 400], ['not_found', 404]];
  // each code its own sentence (the two "maybe deleted" codes share the unknown one)
  const seen = new Set();
  for (const [c] of codes) {
    assert.ok(P.GROUP_DEL_TEXT[c], c);
    assert.ok(!seen.has(P.GROUP_DEL_TEXT[c]), c);
    seen.add(P.GROUP_DEL_TEXT[c]);
  }
  for (const [code, status] of codes) {
    const ctx = await mount({ applyErr: apiError(status, code, HOSTILE) });
    await openDelete(ctx, 'team/empty-one');
    type(ctx, 'empty-one');
    click(signBtn(ctx));
    await until(() => resultText(ctx) !== null && ctx.events.length === 6, 'result ' + code);
    assert.equal(resultText(ctx), P.GROUP_DEL_TEXT[code], code);
    assert.ok(!text(ctx.root).includes('SERVER-WORDS'), code);
    assert.equal(ctx.events.filter((e) => e === 'apply').length, 1, code + ': never retried');
    assert.equal(ctx.events[ctx.events.length - 1], 'overview', code + ': list read again');
    ctx.leave();
  }
  // signing codes use the shared sentences; an unknown code the generic one
  const ctx2 = await mount({ applyErr: apiError(403, 'stale_signature', HOSTILE) });
  await openDelete(ctx2, 'team/empty-one');
  type(ctx2, 'empty-one');
  click(signBtn(ctx2));
  await until(() => resultText(ctx2) !== null, 'stale');
  assert.equal(resultText(ctx2), P.ERROR_TEXT.stale_signature);
  ctx2.leave();
  const ctx3 = await mount({ applyErr: apiError(409, 'brand_new_code', HOSTILE) });
  await openDelete(ctx3, 'team/empty-one');
  type(ctx3, 'empty-one');
  click(signBtn(ctx3));
  await until(() => resultText(ctx3) !== null, 'generic');
  assert.equal(resultText(ctx3), P.GROUP_DEL_GENERIC);
  ctx3.leave();
  // refused before signing (propose): said in the panel, nothing signed, the panel stays
  const ctx4 = await mount({ proposeErr: apiError(400, 'confirm_mismatch', HOSTILE) });
  await openDelete(ctx4, 'team/empty-one');
  type(ctx4, 'empty-one');
  click(signBtn(ctx4));
  await until(() => text(inlinePanel(ctx4)).includes(P.GROUP_DEL_TEXT.confirm_mismatch), 'propose refusal');
  assert.equal(ctx4.auth.gets.length, 0);
  assert.ok(!ctx4.events.includes('apply'));
  ctx4.leave();
});

test('TestGroupDeleteUnknownOutcomeSaysCheckTheList', async () => {
  for (const err of [apiError(504, 'delete_group_partial', HOSTILE), apiError(504, 'outcome_unknown', HOSTILE), apiError(0, '', 'timeout'), apiError(502, '', 'proxy')]) {
    const ctx = await mount({ applyErr: err });
    await openDelete(ctx, 'team/empty-one');
    type(ctx, 'empty-one');
    click(signBtn(ctx));
    await until(() => resultText(ctx) !== null && ctx.events.length === 6, 'result');
    const t = resultText(ctx);
    assert.equal(t, P.GROUP_DEL_UNKNOWN, err.code || String(err.status));
    assert.ok(t.includes('알 수 없습니다') && t.includes('목록') && t.includes('다시 시도하지 않았습니다'));
    assert.deepEqual(ctx.events, ['overview', 'describe', 'propose', 'sign', 'apply', 'overview'], 'not retried, list read again');
    ctx.leave();
  }
});

test('TestGroupPanelHostileStringsStayText', async () => {
  const rows = [o('team/empty-one', 31, true, 0, HOSTILE), o('old-group', 20, false, 0, HOSTILE)];
  const ctx = await mount({ rows, describe: { 'team/empty-one': { ...DESCRIBE['team/empty-one'], name: HOSTILE } } });
  await openGl(ctx);
  // the name is plain text in the panel; no element was made from it
  assert.ok(text(gvRow('old-group')).includes(HOSTILE));
  assert.equal(byTag(globalThis.document.body, 'img').length, 0);
  await countOf('team/empty-one');
  click(menuBtn('team/empty-one', 'delete'));
  await until(() => !!inlinePanel(ctx), 'inline');
  assert.ok(text(inlinePanel(ctx)).includes(HOSTILE));
  assert.equal(byTag(ctx.root, 'img').length, 0);
  ctx.leave();
});

test('TestProviderSavedOffersItsGroups', async () => {
  const SET_OK = { provider: { id: 'gl', kind: 'gitlab' } };
  const ctx = await mount({
    over: {
      '/api/v1/settings/tokens': { warn_days: 14, tokens: [{ ref: 'gl-admin', kind: 'gitlab', usable: true, last4: 'abcd', expires: '' }, { ref: 'gl-two', kind: 'gitlab', usable: true, last4: 'efgh', expires: '' }] },
      'POST /api/v1/providers/propose': async (b) => {
        const change = await P.computeChange(b.action, b.subject, b.fields);
        return {
          ...b, change, request: 'c'.repeat(32), issued: '2026-11-18T03:00:00Z',
          message: 'aigate-registry-v1\naction: set_provider\nsubject: gl\nchange: ' + change + '\nrequest: ' + 'c'.repeat(32) + '\nissued: 2026-11-18T03:00:00Z\n',
          preview: ["제공자 'gl': http://gitlab.example:18082 ssh://git@gitlab.example gl-two", STAMP],
        };
      },
      'POST /api/v1/providers/apply': SET_OK,
    },
  });
  click(byLabel(provRow(ctx, 'gl'), '수정')[0]);
  await until(() => !!byId(ctx.root, 'pv-token'), 'form');
  byId(ctx.root, 'pv-token').value = 'gl-two';
  click(byLabel(ctx.root, '변경 내용 확인')[0]);
  await until(() => byLabel(ctx.root, '패스키로 승인').length === 1 && !byLabel(ctx.root, '패스키로 승인')[0].hasAttribute('disabled'), 'confirm');
  click(byLabel(ctx.root, '패스키로 승인')[0]);
  await until(() => byData(ctx.root, 'result', 'ok').length === 1, 'saved');
  const go = byLabel(ctx.root, '그룹 보기')[0];
  assert.ok(go);
  click(go);
  await until(() => !!panelHost() && gvPaths().length > 0, 'panel after save');
  assert.equal(panelHost().getAttribute('data-gv'), 'gl');
  ctx.leave();
});

// ---- docs/55: deleting a group together with its projects and subgroups ----------------------------

// a group this tool created with 25 projects and 2 subgroups (the panel shows 20 projects, then 외 5개)
const BIG_PROJECTS = Array.from({ length: 25 }, (_, i) => 'team/big/' + (i < 1 ? 'sub-a/' : '') + 'p' + String(i + 1).padStart(2, '0'));
const BIG_ROW = o('team/big', 70, true, 0);
const BIG = { path: 'team/big', name: 'big', id: 70, state: 'ok', tool_created: true, registered_projects: 0, project_count: 25, subgroup_count: 2, capped: false,
  projects: BIG_PROJECTS, subgroups: ['team/big/sub-a', 'team/big/sub-b'] };
const mountBig = (opt) => mount({ rows: [...ROWS, BIG_ROW], ...(opt || {}), describe: { 'team/big': (opt && opt.big) || BIG } });
const ack = (ctx) => byId(ctx.root, 'cg-ack');
function tick(ctx, on) {
  const a = ack(ctx);
  a.checked = on;
  fire(a, 'change');
}
const listOf = (ctx, key) => byData(inlinePanel(ctx), 'doomed', key)[0];
const pathsIn = (n) => findAll(n, (e) => cls(e).includes('ui-code')).map(text);

test('TestDescribeResultReadsTheListsOfWhatGoes', () => {
  const ok = { path: 'team', name: 'team', id: 10, state: 'ok', tool_created: false, registered_projects: 0, project_count: 2, subgroup_count: 1, capped: false };
  // the two lists as given
  let d = P.describeResult({ ...ok, projects: ['team/api', 'team/sub/web'], subgroups: ['team/sub'] }, 'team');
  assert.deepEqual([d.projects, d.subgroups, d.incomplete], [['team/api', 'team/sub/web'], ['team/sub'], false]);
  // the server says some could not be listed
  d = P.describeResult({ ...ok, projects: ['team/api', 'team/sub/web'], subgroups: ['team/sub'], inventory_incomplete: true }, 'team');
  assert.equal(d.incomplete, true);
  // what is not a path of this group (wrong shape, hostile, outside, a subgroup that is not direct, a repeat) is left out
  d = P.describeResult({ ...ok, project_count: 6, subgroup_count: 3, projects: ['team/api', HOSTILE, 'other/xy', 'team', 'team/api', 7], subgroups: ['team/sub', 'team/sub/deeper', 'Team/Up'] }, 'team');
  assert.deepEqual([d.projects, d.subgroups, d.incomplete], [['team/api'], ['team/sub'], true]);
  // no lists although there are contents: shown as incomplete, the delete itself is not blocked by it
  d = P.describeResult(ok, 'team');
  assert.deepEqual([d.projects, d.subgroups, d.incomplete], [[], [], true]);
  assert.equal(P.groupDeleteReason(o('team', 10, false, 0), { status: 'ok', data: d }), null);
  // capped: no lists (and 삭제 stays off)
  d = P.describeResult({ ...ok, project_count: 100, capped: true, projects: ['team/a'] }, 'team');
  assert.deepEqual([d.projects, d.subgroups], [[], []]);
  assert.equal(P.groupDeleteReason(o('team', 10, false, 0), { status: 'ok', data: d }), P.GROUP_DEL_TOO_LARGE_WHY);
  // at most 99 of each
  d = P.describeResult({ ...ok, project_count: 99, projects: Array.from({ length: 120 }, (_, i) => 'team/p' + i) }, 'team');
  assert.equal(d.projects.length, 99);
  // empty: 0/0 as before
  d = P.describeResult({ ...ok, project_count: 0, subgroup_count: 0 }, 'team');
  assert.deepEqual([d.projects, d.subgroups, d.incomplete], [[], [], false]);
});

test('TestGroupDeleteEmptyPanelIsUnchanged', async () => {
  const ctx = await mount();
  await openDelete(ctx, 'team/empty-one');
  // no warning block, no list, no box: the last segment as before
  assert.equal(byData(inlinePanel(ctx), 'warn', 'contents').length, 0);
  assert.equal(byData(inlinePanel(ctx), 'doomed').length, 0);
  assert.equal(ack(ctx), undefined);
  assert.equal(text(byData(inlinePanel(ctx), 'field', 'empty')[0]), '내용: 프로젝트 0개 · 하위 그룹 0개');
  type(ctx, 'empty-one');
  assert.ok(!signBtn(ctx).hasAttribute('disabled'));
  click(signBtn(ctx));
  await until(() => resultText(ctx) !== null, 'result');
  assert.equal(resultText(ctx), P.GROUP_DEL_OK);
  assert.equal(ctx.posts[1].body.change, await P.computeChange('delete_group', 'gl', full7({ group_path: 'team/empty-one', group_id: '31', confirm_name: 'empty-one', expected_projects: '0', expected_subgroups: '0' })));
  ctx.leave();
});

test('TestGroupDeleteWithContentsPanel', async () => {
  const ctx = await mountBig();
  await openGl(ctx);
  await countOf('team/big');
  assert.equal(text(byData(gvRow('team/big'), 'gv-count', 'team/big')[0]), '프로젝트 25개 · 하위 그룹 2개');
  click(menuBtn('team/big', 'delete'));
  await until(() => !!inlinePanel(ctx), 'inline panel');
  // inline, never a dialog
  assert.equal(drawer(), undefined);
  assert.equal(findAll(globalThis.document.body, (e) => e.getAttribute('role') === 'dialog' || e.tagName === 'DIALOG').length, 0);
  assert.ok(ctx.root.contains(inlinePanel(ctx)));
  // the red block with the counts
  const warn = byData(inlinePanel(ctx), 'warn', 'contents')[0];
  assert.equal(text(warn), '이 그룹과 안의 프로젝트 25개, 하위 그룹 2개가 모두 삭제됩니다. 저장소의 코드와 기록이 사라지며 되돌릴 수 없습니다');
  assert.ok(cls(warn).includes('ui-gdel-danger'));
  assert.equal(text(byData(inlinePanel(ctx), 'field', 'contents')[0]), '내용: 프로젝트 25개 · 하위 그룹 2개');
  // the list: the first 20 projects, then 외 5개; the subgroups all; every path as code text
  const pr = listOf(ctx, 'projects');
  assert.ok(text(pr).includes('프로젝트 25개'));
  assert.deepEqual(pathsIn(pr), BIG_PROJECTS.slice(0, 20));
  const more = byLabel(pr, '외 5개')[0];
  assert.equal(more.getAttribute('aria-expanded'), 'false');
  assert.deepEqual(pathsIn(listOf(ctx, 'subgroups')), ['team/big/sub-a', 'team/big/sub-b']);
  assert.equal(byLabel(listOf(ctx, 'subgroups'), '외').length, 0);
  click(more);
  assert.deepEqual(pathsIn(listOf(ctx, 'projects')), BIG_PROJECTS);
  const less = byLabel(listOf(ctx, 'projects'), '접기')[0];
  assert.equal(less.getAttribute('aria-expanded'), 'true');
  click(less);
  assert.equal(pathsIn(listOf(ctx, 'projects')).length, 20);
  assert.equal(byData(inlinePanel(ctx), 'warn', 'incomplete').length, 0);
  // a group this tool made, but with contents: the WHOLE path, and the box
  const label = findAll(inlinePanel(ctx), (e) => e.tagName === 'LABEL' && e.getAttribute('for') === 'cg-typed')[0];
  assert.ok(text(label).includes('전체 경로 team/big'));
  assert.equal(byId(ctx.root, 'cg-typed').getAttribute('maxlength'), '200');
  assert.equal(text(findAll(inlinePanel(ctx), (e) => e.tagName === 'LABEL' && e.getAttribute('for') === 'cg-ack')[0]), '위 목록이 모두 삭제되는 것을 이해했습니다');
  assert.equal(ack(ctx).getAttribute('type'), 'checkbox');
  assert.ok(signBtn(ctx).hasAttribute('disabled'));
  type(ctx, 'big');
  tick(ctx, true);
  assert.ok(signBtn(ctx).hasAttribute('disabled'), 'the last segment is not enough');
  tick(ctx, false);
  type(ctx, 'team/big');
  assert.ok(signBtn(ctx).hasAttribute('disabled'), 'the path without the box');
  tick(ctx, true);
  assert.ok(!signBtn(ctx).hasAttribute('disabled'), 'both: on');
  tick(ctx, false);
  assert.ok(signBtn(ctx).hasAttribute('disabled'), 'unticked again: off');
  assert.equal(ctx.posts.length, 0);
  ctx.leave();
});

test('TestGroupDeleteWithContentsFlowSignsTheCountsShown', async () => {
  // the apply answer's deleted_* disagree: the sentence still says what was signed
  const ctx = await mountBig({ applyOver: { deleted_projects: 3, deleted_subgroups: 0 } });
  await openDelete(ctx, 'team/big');
  type(ctx, 'team/big');
  tick(ctx, true);
  click(signBtn(ctx));
  await until(() => resultText(ctx) !== null && ctx.events.length === 6, 'result');
  assert.deepEqual(ctx.events, ['overview', 'describe', 'propose', 'sign', 'apply', 'overview']);
  const [pp, pa] = ctx.posts;
  // the request body is as before: the counts are the server's to put in the message
  assert.deepEqual(pp.body, { path: 'team/big', confirm_name: 'team/big' });
  assert.deepEqual(Object.keys(pa.body).sort(), ['change', 'confirm_name', 'issued', 'path', 'request', 'signature']);
  const want = await P.computeChange('delete_group', 'gl', full7({ group_path: 'team/big', group_id: '70', confirm_name: 'team/big', expected_projects: '25', expected_subgroups: '2' }));
  assert.equal(pa.body.change, want);
  const msg = 'aigate-registry-v1\naction: delete_group\nsubject: gl\nchange: ' + want + '\nrequest: ' + pa.body.request + '\nissued: ' + pa.body.issued + '\n';
  assert.deepEqual(Buffer.from(ctx.auth.gets[0].publicKey.challenge).toString('hex'), sha(msg));
  assert.equal(resultText(ctx), '삭제를 요청했습니다. 안의 프로젝트 25개와 하위 그룹 2개도 GitLab이 지웁니다');
  assert.equal(P.groupDelOkText(25, 2), resultText(ctx));
  assert.equal(P.groupDelOkText(0, 0), P.GROUP_DEL_OK);
  ctx.leave();
});

test('TestGroupDeleteStopsWhenTheCountsChanged', async () => {
  const cases = {
    'one more project': (f) => ({ fields: { ...f, expected_projects: '26' } }),
    'one subgroup less': (f) => ({ fields: { ...f, expected_subgroups: '1' } }),
    'group row says other counts': () => ({ group: { ...BIG_ROW, project_count: 24, subgroup_count: 2 } }),
  };
  for (const [name, over] of Object.entries(cases)) {
    const ctx = await mountBig({ proposeOver: over });
    await openDelete(ctx, 'team/big');
    type(ctx, 'team/big');
    tick(ctx, true);
    click(signBtn(ctx));
    await until(() => byData(ctx.root, 'warn', 'changed').length > 0, 'changed ' + name);
    await sleep(5);
    assert.equal(text(byData(ctx.root, 'warn', 'changed')[0]), '그룹 안의 내용이 바뀌었습니다. 목록을 다시 읽어 주세요.', name);
    assert.equal(byData(ctx.root, 'warn', 'mismatch').length, 0, name + ': its own sentence');
    // nothing signed, nothing applied
    assert.deepEqual(ctx.events, ['overview', 'describe', 'propose'], name);
    assert.equal(ctx.auth.gets.length, 0, name);
    assert.ok(signBtn(ctx).hasAttribute('disabled'), name + ': no second try from what is out of date');
    ctx.leave();
  }
  // 목록 다시 읽기: the panel closes, the groups open and read again; the old count is gone
  const ctx = await mountBig({ proposeOver: (f) => ({ fields: { ...f, expected_projects: '26' } }) });
  await openDelete(ctx, 'team/big');
  type(ctx, 'team/big');
  tick(ctx, true);
  click(signBtn(ctx));
  await until(() => byData(ctx.root, 'warn', 'changed').length > 0, 'changed');
  click(byLabel(inlinePanel(ctx), '목록 다시 읽기')[0]);
  assert.equal(inlinePanel(ctx), undefined);
  await until(() => !!panelHost() && !!gvRow('team/big'), 'panel again');
  assert.equal(byData(gvRow('team/big'), 'gv-count').length, 0, 'count dropped');
  assert.ok(menuBtn('team/big', 'delete').hasAttribute('disabled'), 'count first');
  assert.equal(ctx.auth.gets.length, 0);
  ctx.leave();
});

test('TestGroupDeleteWithContentsListIncompleteAndHostile', async () => {
  const big = { ...BIG, project_count: 3, subgroup_count: 0, projects: ['team/big/ok-one', HOSTILE, 'team/big/' + HOSTILE], subgroups: [], inventory_incomplete: true };
  const ctx = await mountBig({ big, describe: { 'team/big': big } });
  await openDelete(ctx, 'team/big');
  assert.deepEqual(pathsIn(listOf(ctx, 'projects')), ['team/big/ok-one']);
  assert.equal(listOf(ctx, 'subgroups'), undefined, 'no subgroups: no part');
  assert.equal(text(byData(inlinePanel(ctx), 'warn', 'incomplete')[0]), '목록의 일부를 표시하지 못했습니다');
  assert.ok(!text(ctx.root).includes('SERVER-WORDS'));
  assert.equal(byTag(ctx.root, 'img').length, 0);
  // a hostile group name stays text in the warning panel too
  ctx.leave();
  const ctx2 = await mountBig({ big: { ...BIG, name: HOSTILE }, describe: { 'team/big': { ...BIG, name: HOSTILE } } });
  await openDelete(ctx2, 'team/big');
  assert.ok(text(inlinePanel(ctx2)).includes(HOSTILE));
  assert.equal(byTag(ctx2.root, 'img').length, 0);
  ctx2.leave();
});

test('TestGroupDeleteNewErrorTexts', () => {
  assert.equal(P.GROUP_DEL_TEXT.group_changed, '그룹 안의 프로젝트나 하위 그룹 수가 서명한 것과 달라 아무것도 지우지 않았습니다\n그룹 보기에서 목록을 다시 읽어 확인하세요');
  assert.equal(P.GROUP_DEL_TEXT.group_too_large, '그룹 안의 프로젝트나 하위 그룹이 100개 이상이라 아무것도 지우지 않았습니다');
  assert.equal(P.groupDelText(apiError(409, 'group_changed', HOSTILE)), P.GROUP_DEL_TEXT.group_changed);
  assert.equal(P.groupDelText(apiError(409, 'group_too_large', HOSTILE)), P.GROUP_DEL_TEXT.group_too_large);
  // the old ones keep their sentences
  assert.equal(P.groupDelText(apiError(409, 'group_in_use', HOSTILE)), P.GROUP_DEL_TEXT.group_in_use);
  assert.equal(P.groupDelText(apiError(504, 'delete_group_partial', HOSTILE)), P.GROUP_DEL_UNKNOWN);
});

// ---- docs/56: the projects registered on this server go with their group ----------------------------------------

const REG_TWO = [{ id: 'test-1', remote_path: 'reg/two/test-1' }, { id: 'test-2', remote_path: 'reg/two/sub/test-2' }];
const REG_MANY = Array.from({ length: 25 }, (_, i) => ({ id: 'app-' + String(i + 1).padStart(2, '0'), remote_path: 'reg/many/app-' + String(i + 1).padStart(2, '0') }));
const REG_ROWS = [o('reg/two', 80, true, 2), o('reg/many', 81, false, 25), o('reg/foreign', 82, false, 1), o('reg/bad', 83, true, 2)];
const RD = (path, id, tool, reg, over) => ({ path, name: path.slice(4), id, state: 'ok', tool_created: tool, registered_projects: reg, capped: false, ...over });
const REG_DESCRIBE = {
  'reg/two': RD('reg/two', 80, true, 2, { project_count: 3, subgroup_count: 1, projects: ['reg/two/test-1', 'reg/two/sub/test-2', 'reg/two/other'], subgroups: ['reg/two/sub'], registered: REG_TWO, registered_foreign: false }),
  'reg/many': RD('reg/many', 81, false, 25, { project_count: 25, subgroup_count: 0, projects: REG_MANY.map((x) => x.remote_path), subgroups: [], registered: REG_MANY, registered_foreign: false }),
  'reg/foreign': RD('reg/foreign', 82, false, 1, { project_count: 1, subgroup_count: 0, projects: ['reg/foreign/x1'], subgroups: [], registered: [], registered_foreign: true }),
  'reg/bad': RD('reg/bad', 83, true, 2, { project_count: 2, subgroup_count: 0, projects: ['reg/bad/ok-one', 'reg/bad/two'],
    subgroups: [], registered: [{ id: 'ok-one', remote_path: 'reg/bad/ok-one' }, { id: HOSTILE, remote_path: 'reg/bad/two' }], registered_foreign: false }),
};
const mountReg = (opt) => mount({ rows: [...ROWS, ...REG_ROWS], ...(opt || {}), describe: { ...REG_DESCRIBE, ...((opt && opt.describe) || {}) } });
const regFields = (path, id, confirm, p, g, ids) => full7({ group_path: path, group_id: String(id), confirm_name: confirm, expected_projects: String(p), expected_subgroups: String(g),
  expected_registered: String(ids.length), registered_sha256: regHashOf(ids) });
async function signReg(ctx, path) {
  await openDelete(ctx, path);
  type(ctx, path);
  tick(ctx, true);
  click(signBtn(ctx));
}

test('TestGroupDelRegisteredFieldsShape', async () => {
  // the hash: ids sorted in plain code-unit order, joined with "\n", UTF-8, SHA-256, lowercase hex (WebCrypto)
  assert.equal(P.EMPTY_SHA256, sha(''));
  assert.equal(P.EMPTY_SHA256, 'e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855');
  assert.equal(await P.registeredHash([]), P.EMPTY_SHA256, 'no ids: the hash of the empty input');
  assert.equal(await P.registeredHash(['test-2', 'test-1']), sha('test-1\ntest-2'));
  assert.equal(await P.registeredHash(['test-1', 'test-2']), await P.registeredHash(['test-2', 'test-1']), 'any order, one hash');
  // code-unit order: '-' (0x2d) before digits and letters, a prefix first (Go's sort.Strings)
  assert.equal(await P.registeredHash(['ab', 'a-b', 'a', 'a1']), sha('a\na-b\na1\nab'));
  assert.equal(await P.registeredHash(['only']), sha('only'), 'one id: no separator');
  // the page's own list is never re-ordered by it
  const ids = ['b2', 'a1'];
  await P.registeredHash(ids);
  assert.deepEqual(ids, ['b2', 'a1']);
  for (const bad of [[HOSTILE], ['A1'], [''], ['a'.repeat(41)], [7], 'a1', null]) {
    await assert.rejects(async () => P.registeredHash(bad), { name: 'ChangeError' }, JSON.stringify(bad));
  }
  // the signed fields: 0..99 and 64 lowercase hex
  const base = { group_path: 'team/sub', group_id: '9', confirm_name: 'team/sub', expected_projects: '99', expected_subgroups: '0' };
  for (const [n, h] of [['0', P.EMPTY_SHA256], ['2', sha('test-1\ntest-2')], ['99', 'f'.repeat(64)]]) {
    const c = P.canonicalChange('delete_group', 'gl', { ...base, expected_registered: n, registered_sha256: h });
    assert.equal(c, '{"action":"delete_group","fields":{"confirm_name":"team/sub","expected_projects":"99","expected_registered":"' + n + '","expected_subgroups":"0","group_id":"9","group_path":"team/sub","registered_sha256":"' + h + '"},"subject":"gl"}');
  }
  for (const bad of ['100', '01', '-1', '', ' 1', '+1', 'a', '٣']) {
    assert.throws(() => P.canonicalChange('delete_group', 'gl', { ...base, expected_registered: bad, registered_sha256: P.EMPTY_SHA256 }), { name: 'ChangeError' }, 'expected_registered=' + JSON.stringify(bad));
  }
  for (const bad of ['', 'a'.repeat(63), 'a'.repeat(65), 'A'.repeat(64), 'g'.repeat(64), ' ' + 'a'.repeat(63), 'sha256:' + 'a'.repeat(57)]) {
    assert.throws(() => P.canonicalChange('delete_group', 'gl', { ...base, expected_registered: '0', registered_sha256: bad }), { name: 'ChangeError' }, 'registered_sha256=' + JSON.stringify(bad));
  }
  for (const k of REG_FIELDS) {
    const less = { ...base, expected_registered: '0', registered_sha256: P.EMPTY_SHA256 };
    delete less[k];
    assert.throws(() => P.canonicalChange('delete_group', 'gl', less), { name: 'ChangeError' }, 'without ' + k);
    assert.throws(() => P.canonicalChange('delete_group', 'gl', { ...base, expected_registered: '0', registered_sha256: P.EMPTY_SHA256, [k]: 0 }), { name: 'ChangeError' }, k + ' as a number');
  }
});

test('TestDescribeResultReadsTheRegisteredProjects', () => {
  const ok = { path: 'reg/two', name: 'two', id: 80, state: 'ok', tool_created: true, registered_projects: 2, project_count: 3, subgroup_count: 0, capped: false, projects: [], subgroups: [] };
  let d = P.describeResult({ ...ok, registered: REG_TWO, registered_foreign: false }, 'reg/two');
  assert.deepEqual([d.registered, d.registeredBad, d.registered_foreign], [REG_TWO, false, false]);
  // absent (an answer without any registered project): none, nothing wrong
  d = P.describeResult(ok, 'reg/two');
  assert.deepEqual([d.registered, d.registeredBad, d.registered_foreign], [[], false, false]);
  // a remote outside the GitLab path rules (upper case) is not one the page shows
  d = P.describeResult({ ...ok, registered: [{ id: 'x1', remote_path: 'Reg/Two/x1' }] }, 'reg/two');
  assert.deepEqual([d.registered, d.registeredBad], [[], true]);
  // a bad entry is left out and the list is marked: hostile id, id of another shape, outside remote, a repeat, not an object, extra keys dropped
  const bads = [
    [{ id: HOSTILE, remote_path: 'reg/two/a' }], [{ id: 'Ab', remote_path: 'reg/two/a' }], [{ id: 'a1', remote_path: 'reg/other/a' }], [{ id: 'a1', remote_path: 'reg/two' }],
    [{ id: 'a1', remote_path: 'reg/two/a' }, { id: 'a1', remote_path: 'reg/two/b' }], ['a1'], [{ id: 'a1' }], [{ id: 'a1', remote_path: 'reg/two/' + HOSTILE }],
  ];
  for (const reg of bads) {
    d = P.describeResult({ ...ok, registered: reg }, 'reg/two');
    assert.equal(d.registeredBad, true, JSON.stringify(reg));
    assert.ok(d.registered.every((x) => /^[a-z][a-z0-9-]*$/.test(x.id)), JSON.stringify(reg));
  }
  d = P.describeResult({ ...ok, registered: [{ id: 'a1', remote_path: 'reg/two/a1', extra: HOSTILE }] }, 'reg/two');
  assert.deepEqual(d.registered, [{ id: 'a1', remote_path: 'reg/two/a1' }]);
  // more registered than projects, or not a list at all
  d = P.describeResult({ ...ok, project_count: 1, registered: REG_TWO }, 'reg/two');
  assert.equal(d.registeredBad, true);
  d = P.describeResult({ ...ok, registered: 'test-1' }, 'reg/two');
  assert.deepEqual([d.registered, d.registeredBad], [[], true]);
  // registered_foreign must be a boolean when said
  assert.equal(P.describeResult({ ...ok, registered_foreign: 'yes' }, 'reg/two'), null);
  assert.equal(P.describeResult({ ...ok, registered_foreign: true }, 'reg/two').registered_foreign, true);
});

test('TestGroupMenuRegisteredOnForeignOff', async () => {
  const ctx = await mountReg();
  await openGl(ctx);
  for (const path of ['reg/two', 'reg/many', 'reg/bad']) {
    assert.equal(text(byData(menuOf(path), 'why', 'delete')[0]), P.GROUP_COUNT_FIRST, path + ': count first');
    await countOf(path);
    assert.ok(!menuBtn(path, 'delete').hasAttribute('disabled'), path + ': on with registered projects inside');
  }
  await countOf('reg/foreign');
  assert.ok(menuBtn('reg/foreign', 'delete').hasAttribute('disabled'));
  assert.equal(text(byData(menuOf('reg/foreign'), 'why', 'delete')[0]), '다른 제공자에 등록된 프로젝트가 같은 경로에 있습니다');
  // capped stays off whatever else it says
  await countOf('full');
  assert.equal(text(byData(menuOf('full'), 'why', 'delete')[0]), P.GROUP_DEL_TOO_LARGE_WHY);
  assert.equal(P.groupDeleteReason(o('x', 1, false, 3), { status: 'ok', data: { id: 1, state: 'ok', registered_projects: 3, registered_foreign: true, capped: true, project_count: 100, subgroup_count: 0 } }), P.GROUP_DEL_FOREIGN_WHY);
  assert.equal(ctx.posts.length, 0);
  ctx.leave();
});

test('TestGroupDeleteRegisteredWarningAndGates', async () => {
  const ctx = await mountReg();
  await openDelete(ctx, 'reg/two');
  assert.equal(findAll(globalThis.document.body, (e) => e.getAttribute('role') === 'dialog' || e.tagName === 'DIALOG').length, 0, 'inline');
  assert.ok(ctx.root.contains(inlinePanel(ctx)));
  const warn = byData(inlinePanel(ctx), 'warn', 'contents')[0];
  const reg = byData(warn, 'warn', 'registered')[0];
  assert.equal(text(reg), '이 서버에 등록된 프로젝트 2개(test-1, test-2)의 등록 정보와 서버의 클론·키 폴더도 함께 지워집니다. 작업 기록은 남습니다');
  assert.ok(text(warn).startsWith('이 그룹과 안의 프로젝트 3개, 하위 그룹 1개가 모두 삭제됩니다'));
  assert.deepEqual(pathsIn(reg), ['test-1', 'test-2'], 'ids as code text');
  assert.equal(byLabel(reg, '외').length, 0);
  // the whole path and the box (the box text is unchanged: the list includes the registered projects)
  assert.ok(text(findAll(inlinePanel(ctx), (e) => e.tagName === 'LABEL' && e.getAttribute('for') === 'cg-typed')[0]).includes('전체 경로 reg/two'));
  assert.equal(text(findAll(inlinePanel(ctx), (e) => e.tagName === 'LABEL' && e.getAttribute('for') === 'cg-ack')[0]), '위 목록이 모두 삭제되는 것을 이해했습니다');
  type(ctx, 'two');
  tick(ctx, true);
  assert.ok(signBtn(ctx).hasAttribute('disabled'), 'the last segment is not enough, even for a group this tool made');
  type(ctx, 'reg/two');
  tick(ctx, false);
  assert.ok(signBtn(ctx).hasAttribute('disabled'), 'no box');
  tick(ctx, true);
  assert.ok(!signBtn(ctx).hasAttribute('disabled'));
  assert.equal(ctx.posts.length, 0);
  ctx.leave();
  // 25 registered: the first 20 ids, then 외 5개 / 접기
  const c2 = await mountReg();
  await openDelete(c2, 'reg/many');
  const r2 = () => byData(inlinePanel(c2), 'warn', 'registered')[0];
  assert.ok(text(r2()).startsWith('이 서버에 등록된 프로젝트 25개('));
  assert.deepEqual(pathsIn(r2()), REG_MANY.slice(0, 20).map((x) => x.id));
  const more = byLabel(r2(), '외 5개')[0];
  assert.equal(more.getAttribute('aria-expanded'), 'false');
  assert.equal(more.getAttribute('aria-controls'), 'cg-list-registered');
  click(more);
  assert.deepEqual(pathsIn(r2()), REG_MANY.map((x) => x.id));
  assert.equal(byLabel(r2(), '접기')[0].getAttribute('aria-expanded'), 'true');
  click(byLabel(r2(), '접기')[0]);
  assert.equal(pathsIn(r2()).length, 20);
  // the project list of the panel is its own (20 + 외 5개 too)
  assert.ok(byLabel(listOf(c2, 'projects'), '외 5개')[0]);
  c2.leave();
  // no registered projects: the red block is the one sentence as before (no second line)
  const c3 = await mountBig();
  await openDelete(c3, 'team/big');
  assert.equal(byData(inlinePanel(c3), 'warn', 'registered').length, 0);
  c3.leave();
});

test('TestGroupDeleteRegisteredFlowSignsTheListShown', async () => {
  // the describe list arrives in another order than sorted: the hash is the same (the browser sorts)
  const shuffled = { ...REG_DESCRIBE['reg/two'], registered: [REG_TWO[1], REG_TWO[0]] };
  const ctx = await mountReg({ describe: { 'reg/two': shuffled }, applyOver: { removed_registered: ['test-1', 'test-2'], local: { 'test-1': { clone: 'removed', key: 'removed' }, 'test-2': { clone: 'absent', key: 'removed' } } } });
  await signReg(ctx, 'reg/two');
  await until(() => resultText(ctx) !== null && ctx.events.length === 6, 'result');
  // propose -> the browser's check -> passkey -> apply, and the list read again
  assert.deepEqual(ctx.events, ['overview', 'describe', 'propose', 'sign', 'apply', 'overview']);
  const [pp, pa] = ctx.posts;
  assert.deepEqual(pp.body, { path: 'reg/two', confirm_name: 'reg/two' }, 'the request body is as before');
  assert.deepEqual(Object.keys(pa.body).sort(), ['change', 'confirm_name', 'issued', 'path', 'request', 'signature']);
  const want = await P.computeChange('delete_group', 'gl', regFields('reg/two', 80, 'reg/two', 3, 1, ['test-1', 'test-2']));
  assert.equal(pa.body.change, want);
  assert.equal(regFields('reg/two', 80, 'reg/two', 3, 1, ['test-1', 'test-2']).registered_sha256, sha('test-1\ntest-2'));
  const msg = 'aigate-registry-v1\naction: delete_group\nsubject: gl\nchange: ' + want + '\nrequest: ' + pa.body.request + '\nissued: ' + pa.body.issued + '\n';
  assert.deepEqual(Buffer.from(ctx.auth.gets[0].publicKey.challenge).toString('hex'), sha(msg));
  assert.equal(resultText(ctx), '삭제를 요청했습니다. 안의 프로젝트 3개와 하위 그룹 1개도 GitLab이 지웁니다. 이 서버의 등록 프로젝트 2개와 클론도 지웠습니다');
  assert.equal(byData(ctx.root, 'warn', 'local-partial').length, 0, 'everything removed: no second line');
  assert.equal(inlinePanel(ctx), undefined);
  // the sentences: K only when registered projects were signed; 0 keeps the docs/55 and the empty ones
  assert.equal(P.groupDelOkText(3, 1, 2), resultText(ctx));
  assert.equal(P.groupDelOkText(25, 2, 0), '삭제를 요청했습니다. 안의 프로젝트 25개와 하위 그룹 2개도 GitLab이 지웁니다');
  assert.equal(P.groupDelOkText(0, 0, 0), P.GROUP_DEL_OK);
  ctx.leave();
});

test('TestGroupDeleteStopsWhenTheRegisteredProjectsChanged', async () => {
  const cases = {
    'another id hashed': (f) => ({ fields: { ...f, registered_sha256: sha('test-1\ntest-3') } }),
    'one registered more': (f) => ({ fields: { ...f, expected_registered: '3', registered_sha256: sha('test-1\ntest-2\ntest-3') } }),
    'one registered less': (f) => ({ fields: { ...f, expected_registered: '1', registered_sha256: sha('test-1') } }),
    'none registered any more': (f) => ({ fields: { ...f, expected_registered: '0', registered_sha256: P.EMPTY_SHA256 } }),
    'same ids, unsorted join': (f) => ({ fields: { ...f, registered_sha256: sha('test-2\ntest-1') } }),
  };
  for (const [name, over] of Object.entries(cases)) {
    const ctx = await mountReg({ proposeOver: over });
    await signReg(ctx, 'reg/two');
    await until(() => byData(ctx.root, 'warn', 'changed').length > 0, 'changed ' + name);
    await sleep(5);
    assert.equal(text(byData(ctx.root, 'warn', 'changed')[0]), '그룹 안의 내용이 바뀌었습니다. 목록을 다시 읽어 주세요.', name);
    assert.equal(byData(ctx.root, 'warn', 'mismatch').length, 0, name + ': its own sentence');
    assert.deepEqual(ctx.events, ['overview', 'describe', 'propose'], name);
    assert.equal(ctx.auth.gets.length, 0, name + ': no passkey prompt');
    assert.ok(signBtn(ctx).hasAttribute('disabled'), name);
    assert.equal(byLabel(inlinePanel(ctx), '목록 다시 읽기').length, 1, name);
    ctx.leave();
  }
  // a group with nothing registered must be answered with 0 and the empty hash, or nothing is signed
  const ctx = await mountBig({ proposeOver: (f) => ({ fields: { ...f, expected_registered: '1', registered_sha256: sha('ghost') } }) });
  await openDelete(ctx, 'team/big');
  type(ctx, 'team/big');
  tick(ctx, true);
  click(signBtn(ctx));
  await until(() => byData(ctx.root, 'warn', 'changed').length > 0, 'changed (none on screen)');
  assert.equal(ctx.auth.gets.length, 0);
  ctx.leave();
  // an answer without the two fields at all is a mismatch (never signed either)
  const c2 = await mountReg({ proposeOver: (f) => { const g = { ...f }; delete g.expected_registered; delete g.registered_sha256; return { fields: g }; } });
  await signReg(c2, 'reg/two');
  await until(() => byData(c2.root, 'warn', 'mismatch').length > 0, 'mismatch');
  assert.equal(c2.auth.gets.length, 0);
  c2.leave();
});

test('TestGroupDeleteRegisteredListUnreadIsNeverSigned', async () => {
  // docs/56 (decided here): an id the page could not check is left out and the list is marked incomplete; the
  // panel still opens (nothing blocked), but the sign press stops with the generic mismatch, before any propose
  const ctx = await mountReg();
  await openDelete(ctx, 'reg/bad');
  const reg = byData(inlinePanel(ctx), 'warn', 'registered')[0];
  assert.deepEqual(pathsIn(reg), ['ok-one']);
  assert.equal(text(byData(inlinePanel(ctx), 'warn', 'incomplete')[0]), P.GROUP_DEL_INCOMPLETE);
  assert.ok(!text(ctx.root).includes('SERVER-WORDS'));
  assert.equal(byTag(ctx.root, 'img').length, 0);
  type(ctx, 'reg/bad');
  tick(ctx, true);
  assert.ok(!signBtn(ctx).hasAttribute('disabled'));
  click(signBtn(ctx));
  await until(() => text(inlinePanel(ctx)).includes('서명할 수 없습니다'), 'refused');
  await sleep(5);
  assert.deepEqual(ctx.events, ['overview', 'describe'], 'no propose, no passkey, no apply');
  assert.equal(ctx.posts.length, 0);
  assert.equal(ctx.auth.gets.length, 0);
  ctx.leave();
});

test('TestGroupDeleteLocalPartialResult', async () => {
  const partial = { removed_registered: ['test-1', 'test-2'], local_partial: true, remaining: { 'test-2': ['clone', 'key'] },
    local: { 'test-1': { clone: 'removed', key: 'already_gone' }, 'test-2': { clone: 'kept_in_place', key: 'moved_aside' } } };
  const ctx = await mountReg({ applyOver: partial });
  await signReg(ctx, 'reg/two');
  await until(() => resultText(ctx) !== null && ctx.events.length === 6, 'result');
  assert.equal(resultText(ctx), P.groupDelOkText(3, 1, 2), 'the group is deleted: the success sentence first');
  const left = byData(ctx.root, 'warn', 'local-partial')[0];
  assert.equal(text(left), '일부 서버 파일을 지우지 못했습니다: test-2 클론 폴더, test-2 키 폴더');
  assert.equal(left.getAttribute('role'), 'alert');
  // the result stays (with the way back to the groups) after the list is read again
  await sleep(5);
  assert.ok(byData(ctx.root, 'warn', 'local-partial')[0]);
  assert.ok(byData(ctx.root, 'focus-key', 'gv-again')[0]);
  ctx.leave();
  // what the sentence may name: only the signed ids, in fixed words; anything else gives the sentence without a list
  const ids = ['test-1', 'test-2'];
  assert.equal(P.groupDelLocalPartial({ local_partial: false, local: partial.local }, ids), null);
  assert.equal(P.groupDelLocalPartial({ local: partial.local }, ids), null);
  assert.equal(P.groupDelLocalPartial({ local_partial: true, local: { 'test-1': { clone: 'failed', key: 'removed' } } }, ids), '일부 서버 파일을 지우지 못했습니다: test-1 클론 폴더');
  const plain = '일부 서버 파일을 지우지 못했습니다. 어느 파일인지는 서버 기록에서 확인하세요';
  for (const local of [undefined, [], { [HOSTILE]: { clone: 'kept_in_place', key: 'removed' } }, { 'test-9': { clone: 'kept_in_place', key: 'removed' } },
    { 'test-1': { clone: 1, key: 'removed' } }, { 'test-1': 'kept' }, { 'test-1': { clone: 'removed', key: 'removed' } }]) {
    assert.equal(P.groupDelLocalPartial({ local_partial: true, local }, ids), plain, JSON.stringify(local));
  }
  // hostile words in the answer never reach the screen
  const c2 = await mountReg({ applyOver: { ...partial, local: { [HOSTILE]: { clone: HOSTILE, key: HOSTILE } }, remaining: [HOSTILE] } });
  await signReg(c2, 'reg/two');
  await until(() => byData(c2.root, 'warn', 'local-partial').length > 0, 'partial');
  assert.equal(text(byData(c2.root, 'warn', 'local-partial')[0]), plain);
  assert.ok(!text(c2.root).includes('SERVER-WORDS'));
  assert.equal(byTag(c2.root, 'img').length, 0);
  c2.leave();
});

test('TestGroupDeleteRegisteredErrorTexts', async () => {
  assert.equal(P.GROUP_DEL_TEXT.group_in_use, '다른 제공자에 등록된 프로젝트가 같은 경로에 있습니다');
  assert.equal(P.GROUP_DEL_BUSY_REGISTERED, '등록된 프로젝트에 진행 중인 작업이 있습니다. 끝난 뒤 다시 시도하세요');
  assert.equal(P.groupDelProposeText(apiError(409, 'busy', HOSTILE)), P.GROUP_DEL_BUSY_REGISTERED);
  assert.equal(P.groupDelProposeText(apiError(409, 'group_in_use', HOSTILE)), P.GROUP_DEL_TEXT.group_in_use);
  // the other mappings are kept
  assert.equal(P.groupDelText(apiError(409, 'busy', HOSTILE)), '같은 그룹에 다른 변경이 진행 중입니다. 아무것도 지우지 않았습니다\n잠시 후 다시 시도하세요');
  assert.equal(P.groupDelProposeText(apiError(409, 'group_changed', HOSTILE)), P.GROUP_DEL_TEXT.group_changed);
  assert.equal(P.groupDelProposeText(apiError(504, 'outcome_unknown', HOSTILE)), P.GROUP_DEL_UNKNOWN);
  // refused before signing: said in the panel, nothing signed, the panel stays
  for (const [code, want] of [['busy', P.GROUP_DEL_BUSY_REGISTERED], ['group_in_use', P.GROUP_DEL_TEXT.group_in_use]]) {
    const ctx = await mountReg({ proposeErr: apiError(409, code, HOSTILE) });
    await signReg(ctx, 'reg/two');
    await until(() => text(inlinePanel(ctx)).includes(want), 'propose ' + code);
    assert.equal(ctx.auth.gets.length, 0, code);
    assert.ok(!ctx.events.includes('apply'), code);
    assert.ok(!text(ctx.root).includes('SERVER-WORDS'), code);
    ctx.leave();
  }
  // an apply's busy keeps the old sentence
  const ctx = await mountReg({ applyErr: apiError(409, 'busy', HOSTILE) });
  await signReg(ctx, 'reg/two');
  await until(() => resultText(ctx) !== null, 'apply busy');
  assert.equal(resultText(ctx), P.GROUP_DEL_TEXT.busy);
  ctx.leave();
});

test('TestGroupDeleteRegisteredCssBlock', () => {
  const css = readFileSync(new URL('../static/style.css', import.meta.url), 'utf8');
  const at = css.indexOf('/* ---- phase 9: group delete with registered projects ---- */');
  const end = css.indexOf('/* ---- end phase 9 ---- */');
  assert.ok(at > css.indexOf('/* ---- end phase 8 ---- */'), 'phase 9 comes after phase 8 closed');
  assert.ok(end > at);
  const later = css.indexOf('/* ---- phase', at + 1);
  assert.ok(later === -1 || later > end, 'phase 9 ends before the next block');
  const block = css.slice(at, end).replace(/\/\*[^]*?\*\//g, '');
  // tokens only: no colour, no px but the touch size, no movement
  assert.doesNotMatch(block, /#[0-9a-fA-F]{3,8}\b|rgba?\(|hsla?\(/);
  assert.deepEqual([...block.matchAll(/(\d+)px/g)].map((m) => m[0]), ['760px', '44px']);
  assert.doesNotMatch(block, /animation|transition|@keyframes/);
  assert.doesNotMatch(block, /outline:\s*(none|0)/);
  // the classes it styles are used by the page
  const src = readFileSync(new URL('../static/views/providers.js', import.meta.url), 'utf8');
  for (const c of ['ui-gdel-reg', 'ui-gdel-reg-ids', 'ui-gv-partial']) assert.ok(src.includes("'" + c + "'"), c);
  // no inline style anywhere in the page's code (CSP)
  assert.doesNotMatch(src, /style:\s*['"{]|setAttribute\('style'/);
});
