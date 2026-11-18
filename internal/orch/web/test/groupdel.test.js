// groupdel.test.js: docs/52 phase 2 (web). The delete_group signing contract against the
// Go vectors (groupdel-vectors.json, written by TestWebFixturesGroupDelVectors from the real
// registrymsg/signing code), the message pattern, and the "이 도구가 만든 그룹" section of
// the providers screen with its inline signed delete flow.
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

test('TestGroupDelVectorsMatchGo', async () => {
  assert.ok(VEC.good.length >= 3 && VEC.refused.length >= 10 && VEC.messages.length === VEC.good.length);
  for (const g of VEC.good) {
    assert.equal(P.canonicalChange(g.action, g.subject, g.fields), g.canonical, g.name);
    assert.equal(await P.computeChange(g.action, g.subject, g.fields), g.change, g.name);
    // the order the fields arrive in does not matter
    const rev = {};
    for (const k of Object.keys(g.fields).reverse()) rev[k] = g.fields[k];
    assert.equal(P.canonicalChange(g.action, g.subject, rev), g.canonical, g.name + ' (reversed)');
    assert.equal(sha(g.canonical), g.change, g.name);
  }
  for (const r of VEC.refused) {
    await assert.rejects(async () => P.computeChange(r.action, r.subject, r.fields), { name: 'ChangeError' }, r.name);
  }
  for (const m of VEC.messages) {
    assert.equal(sha(m.text), m.digest, m.name);
    assert.deepEqual(wa.checkRegistryMessage(m.text), { action: 'delete_group', subject: VEC.good.find((g) => g.name === m.name).subject, change: m.change, request: m.request, issued: m.issued });
  }
  // wrong types (JSON cannot carry these in the fixture)
  const ok = VEC.good[0].fields;
  assert.throws(() => P.canonicalChange('delete_group', 'gl', { ...ok, group_id: 7 }), { name: 'ChangeError' });
  assert.throws(() => P.canonicalChange('delete_group', 'gl', { group_path: 'team', group_id: '7' }), { name: 'ChangeError' });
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

// ---- the providers screen section ----------------------------------------------------

const text = (n) => n.textContent;
const byTag = (root, tag) => findAll(root, (e) => e.tagName === tag.toUpperCase());
const byLabel = (root, label) => byTag(root, 'button').filter((b) => text(b).replace(/\s+/g, ' ').trim().startsWith(label));
const byId = (root, id) => findAll(root, (e) => e.getAttribute('id') === id)[0];
const byData = (root, k, v) => findAll(root, (e) => (v === undefined ? e.hasAttribute('data-' + k) : e.getAttribute('data-' + k) === v));
const click = (b) => { for (const f of b.listeners.click || []) f({ preventDefault() {} }); };
const fire = (n, ev) => { for (const f of n.listeners[ev] || []) f({}); };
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
const row = (path, id, state, pc, sc, capped, name) => ({ path, id, name: name === undefined ? path.slice(path.lastIndexOf('/') + 1) : name, created_at: '2026-11-18T01:02:03Z', state, project_count: pc, subgroup_count: sc, capped });
const ROWS = [
  row('team/empty-one', 31, 'ok', 0, 0, false),
  row('team/with-projects', 32, 'ok', 3, 0, false),
  row('team/with-subgroups', 33, 'ok', 0, 2, false),
  row('old-tools', 34, 'missing', 0, 0, false, ''),
  row('moved', 36, 'changed', 0, 0, false),
  row('flaky', 37, 'unknown', 0, 0, false),
  row('team/full', 35, 'ok', 100, 0, true),
];
const STAMP = '서명하면 이 변경이 바로 적용됩니다. 이 서명은 5분 안에 한 번만 쓸 수 있습니다';

let seq = 0;
async function proposeFor(provider, body, rows, over) {
  const g = rows.find((r) => r.path === body.path);
  const fields = { group_path: body.path, group_id: String(g.id), confirm_name: body.confirm_name };
  const change = await P.computeChange('delete_group', provider, fields);
  seq++;
  const request = seq.toString(16).padStart(32, '0');
  const issued = '2026-11-18T03:00:00Z';
  const last = body.path.slice(body.path.lastIndexOf('/') + 1);
  return {
    action: 'delete_group', subject: provider, fields,
    message: 'aigate-registry-v1\naction: delete_group\nsubject: ' + provider + '\nchange: ' + change + '\nrequest: ' + request + '\nissued: ' + issued + '\n',
    change, request, issued,
    preview: ["[중요] 제공자 '" + provider + "'의 GitLab 그룹 '" + body.path + "'(id " + g.id + ')를 삭제합니다. 되돌릴 수 없습니다',
      "이 도구가 만든 그룹이고, 지금 프로젝트 0개·하위 그룹 0개로 비어 있습니다. 그룹 이름 '" + last + "'을 직접 입력해 확인했습니다",
      'GitLab이 삭제를 받아들이면 이 도구의 그룹 기록도 지웁니다', STAMP],
    group: g,
    ...(over || {}),
  };
}

// mount: the providers screen on a fake ctx; `opt.rows` the gl list (a function = per call), `opt.over` route overrides.
async function mount(opt) {
  opt = opt || {};
  const events = [];
  const gets = [];
  let rows = structuredClone(opt.rows || ROWS);
  const auth = new Auth(events);
  wa.configure({ credentials: auth, subtle: webcrypto.subtle });
  const routes = {
    '/api/v1/providers': PROVIDERS,
    '/api/v1/settings/tokens': { warn_days: 14, tokens: [] },
    '/api/v1/auth/signers': SIGNERS,
    '/api/v1/providers/gl/created-groups': (b, o) => {
      gets.push(o);
      events.push('list');
      if (opt.listFail && opt.listFail()) throw apiError(502, 'provider_unreachable', HOSTILE);
      return { provider: 'gl', groups: structuredClone(rows) };
    },
    'POST /api/v1/providers/gl/created-groups/delete/propose': (b) => {
      events.push('propose');
      if (opt.proposeErr) throw opt.proposeErr;
      return proposeFor('gl', b, rows, opt.proposeOver);
    },
    'POST /api/v1/providers/gl/created-groups/delete/apply': (b) => {
      events.push('apply');
      if (opt.applyErr) throw opt.applyErr;
      rows = rows.filter((r) => r.path !== b.path);
      return { provider: 'gl', group: b.path, state: 'requested' };
    },
    ...(opt.over || {}),
  };
  const ctx = fakeCtx(routes, { session: SESSION });
  ctx.events = events;
  ctx.gets = gets;
  ctx.auth = auth;
  P.providersView(ctx);
  await until(() => byData(ctx.root, 'groups', 'gl').length > 0 && !findAll(ctx.root, (e) => e.getAttribute('aria-busy') === 'true').length, 'groups section');
  return ctx;
}
const section = (ctx) => byData(ctx.root, 'groups', 'gl')[0];
const trOf = (ctx, path) => byData(ctx.root, 'group', path)[0];
const delBtn = (ctx, path) => byLabel(trOf(ctx, path), '삭제')[0];
const panel = (ctx) => byData(ctx.root, 'panel', 'group-delete')[0];
const signBtn = (ctx) => byLabel(panel(ctx), '패스키로 승인')[0];
function type(ctx, v) {
  const i = byId(ctx.root, 'cg-typed');
  i.value = v;
  fire(i, 'input');
}
async function openAndType(ctx, path, name) {
  click(delBtn(ctx, path));
  await until(() => !!panel(ctx), 'panel');
  type(ctx, name);
}
const resultText = (ctx) => (byData(ctx.root, 'groups-result', 'gl')[0] ? text(byData(ctx.root, 'groups-result', 'gl')[0]) : null);

test('TestCreatedGroupsListStatesAndReasons', async () => {
  const ctx = await mount();
  const sec = section(ctx);
  assert.ok(text(sec).includes('이 도구가 만든 그룹'));
  // the table: fixed columns, one row per record
  const table = byTag(sec, 'table')[0];
  assert.ok(table.className.includes('ui-table') && table.className.includes('ui-gtable'));
  assert.deepEqual(byTag(table, 'th').map(text), ['경로', '프로젝트 수', '하위 그룹 수', '만든 시각', '상태', '삭제']);
  assert.equal(byTag(byTag(table, 'tbody')[0], 'tr').length, ROWS.length);
  const why = (p) => { const w = byData(trOf(ctx, p), 'why', 'blocked')[0]; return w ? text(w) : null; };
  const disabled = (p) => delBtn(ctx, p).hasAttribute('disabled');
  assert.equal(disabled('team/empty-one'), false);
  assert.equal(why('team/empty-one'), null);
  const want = {
    'team/with-projects': '프로젝트 3개가 남아 있습니다',
    'team/with-subgroups': '하위 그룹이 남아 있습니다',
    'old-tools': 'GitLab에 그룹이 없습니다',
    moved: '그룹이 바뀌었습니다',
    flaky: '지금 확인할 수 없습니다',
    'team/full': '100개 이상이라 비어 있는지 알 수 없습니다',
  };
  for (const [p, w] of Object.entries(want)) {
    assert.equal(disabled(p), true, p);
    assert.equal(why(p), w, p);
    // the reason is the button's description
    assert.equal(delBtn(ctx, p).getAttribute('aria-describedby'), byData(trOf(ctx, p), 'why', 'blocked')[0].getAttribute('id'));
  }
  // the path is a code cell, the state a chip with the fixed label, counts '-' when not ok and '100+' when capped
  assert.equal(text(findAll(trOf(ctx, 'team/empty-one'), (e) => e.className === 'ui-code')[0]), 'team/empty-one');
  assert.equal(text(byData(trOf(ctx, 'old-tools'), 'state', 'missing')[0]), '없음');
  assert.equal(text(findAll(trOf(ctx, 'old-tools'), (e) => e.getAttribute('data-label') === '프로젝트 수')[0]), '-');
  assert.equal(text(findAll(trOf(ctx, 'team/full'), (e) => e.getAttribute('data-label') === '프로젝트 수')[0]), '100+');
  assert.equal(text(findAll(trOf(ctx, 'team/empty-one'), (e) => e.getAttribute('data-label') === '만든 시각')[0]), '2026-11-18');
  // the note about groups made before this feature
  assert.ok(text(sec).includes(P.GROUP_LIST_NOTE));
  // GitHub providers: nothing, and nothing asked for them
  assert.equal(byData(ctx.root, 'groups', 'gh').length, 0);
  assert.ok(!ctx.calls.some((c) => c.includes('/gh/created-groups')));
  // the list read outwaits orchd (70 s); read once per load (no polling)
  assert.equal(ctx.gets.length, 1);
  assert.ok(ctx.gets[0].timeoutMs > 70000 && ctx.gets[0].timeoutMs === P.CREATED_GROUPS_TIMEOUT_MS);
  assert.equal(ctx.pollers.length, 0);
  ctx.leave();
});

test('TestCreatedGroupsEmptyLoadFailureAndRetry', async () => {
  // empty
  let ctx = await mount({ rows: [] });
  assert.equal(text(byData(ctx.root, 'groups-empty', 'gl')[0]), P.GROUP_LIST_EMPTY);
  assert.equal(byTag(section(ctx), 'table').length, 0);
  ctx.leave();
  // a failed read: one short line and a retry; the provider table above is intact
  let fail = true;
  ctx = await mount({ listFail: () => fail });
  const err = byData(ctx.root, 'groups-error', 'gl')[0];
  assert.equal(text(err), P.GROUP_LIST_FAILED);
  assert.equal(err.getAttribute('role'), 'alert');
  assert.ok(!text(ctx.root).includes('SERVER-WORDS'));
  assert.ok(byTag(ctx.root, 'table').length === 1 && text(byTag(ctx.root, 'table')[0]).includes('gitlab.example'), 'provider table still there');
  assert.ok(byLabel(ctx.root, '제공자 추가').length === 1);
  fail = false;
  click(byLabel(section(ctx), '다시 시도')[0]);
  await until(() => !!trOf(ctx, 'team/empty-one'), 'rows after retry');
  assert.equal(byData(ctx.root, 'groups-error', 'gl').length, 0);
  assert.equal(ctx.gets.length, 2);
  ctx.leave();
  // a malformed answer is a failure too; a bad row is dropped and counted
  ctx = await mount({ over: { '/api/v1/providers/gl/created-groups': { provider: 'other', groups: [] } } });
  assert.equal(text(byData(ctx.root, 'groups-error', 'gl')[0]), P.GROUP_LIST_FAILED);
  ctx.leave();
  ctx = await mount({ rows: [ROWS[0], { ...ROWS[1], path: '../x' }, { ...ROWS[2], id: '33' }, { ...ROWS[3], state: 'gone' }] });
  assert.equal(byTag(byTag(section(ctx), 'tbody')[0], 'tr').length, 1);
  assert.ok(text(section(ctx)).includes('3개는 모양이 맞지 않아'));
  ctx.leave();
});

test('TestGroupDeletePanelIsInlineAndGatedByTheExactName', async () => {
  const ctx = await mount();
  click(delBtn(ctx, 'team/empty-one'));
  await until(() => !!panel(ctx), 'panel');
  const p = panel(ctx);
  // inline, inside the section (no dialog anywhere)
  assert.ok(section(ctx).contains(p));
  assert.equal(findAll(globalThis.document.body, (e) => e.getAttribute('role') === 'dialog' || e.tagName === 'DIALOG').length, 0);
  assert.ok(!readFileSync(new URL('../static/views/providers.js', import.meta.url), 'utf8').includes('openDialog'));
  // the facts
  const facts = Object.fromEntries(byData(p, 'field').map((e) => [e.getAttribute('data-field'), text(e)]));
  assert.equal(facts.name, '그룹 이름: empty-one');
  assert.equal(facts.group_path, '경로: team/empty-one');
  assert.equal(facts.group_id, '그룹 번호: 31');
  assert.equal(facts.empty, '내용: 프로젝트 0개 · 하위 그룹 0개');
  assert.ok(text(p).includes('GitLab은 삭제 요청을 받은 뒤 잠시 뒤에 그룹을 지웁니다'));
  // the label names the exact name to type
  const label = findAll(p, (e) => e.tagName === 'LABEL')[0];
  assert.equal(label.getAttribute('for'), 'cg-typed');
  assert.ok(text(label).includes('empty-one'));
  // disabled until the exact name
  assert.ok(signBtn(ctx).hasAttribute('disabled'));
  for (const wrong of ['', 'empty', 'Empty-one', 'empty-one ', 'team/empty-one', 'empty-onex']) {
    type(ctx, wrong);
    assert.ok(signBtn(ctx).hasAttribute('disabled'), JSON.stringify(wrong));
  }
  type(ctx, 'empty-one');
  assert.ok(!signBtn(ctx).hasAttribute('disabled'));
  type(ctx, 'empty-on');
  assert.ok(signBtn(ctx).hasAttribute('disabled'));
  // pressing a disabled button sends nothing
  click(signBtn(ctx));
  await sleep(5);
  assert.ok(!ctx.events.includes('propose'));
  // the row's own button is off while its panel is open
  assert.ok(delBtn(ctx, 'team/empty-one').hasAttribute('disabled'));
  // cancel closes it and nothing was sent
  click(byLabel(p, '취소')[0]);
  assert.equal(panel(ctx), undefined);
  assert.equal(ctx.posts.length, 0);
  assert.equal(globalThis.document.activeElement, delBtn(ctx, 'team/empty-one'));
  ctx.leave();
});

test('TestGroupDeleteFlowOrderAndLongTimeouts', async () => {
  const ctx = await mount();
  await openAndType(ctx, 'team/empty-one', 'empty-one');
  click(signBtn(ctx));
  await until(() => resultText(ctx) !== null, 'result');
  // propose -> (the browser's check) -> passkey -> apply -> the list is read again
  assert.deepEqual(ctx.events, ['list', 'propose', 'sign', 'apply', 'list']);
  const [pp, pa] = ctx.posts;
  assert.equal(pp.path, '/api/v1/providers/gl/created-groups/delete/propose');
  assert.deepEqual(pp.body, { path: 'team/empty-one', confirm_name: 'empty-one' });
  assert.ok(pp.opts.timeoutMs > 70000 && pp.opts.noRetry429 === true);
  assert.equal(pa.path, '/api/v1/providers/gl/created-groups/delete/apply');
  assert.deepEqual(Object.keys(pa.body).sort(), ['change', 'confirm_name', 'issued', 'path', 'request', 'signature']);
  assert.equal(pa.body.path, 'team/empty-one');
  assert.equal(pa.body.confirm_name, 'empty-one');
  const want = await P.computeChange('delete_group', 'gl', { group_path: 'team/empty-one', group_id: '31', confirm_name: 'empty-one' });
  assert.equal(pa.body.change, want);
  assert.equal(pa.body.signature.signer, 'phone');
  // the apply outwaits orchd (list read up to 70 s + delete up to 55 s), never the 15 s default
  assert.equal(pa.opts.timeoutMs, P.GROUP_DELETE_APPLY_TIMEOUT_MS);
  assert.ok(pa.opts.timeoutMs > 125000 && pa.opts.noRetry429 === true);
  // the passkey signed the SHA-256 of exactly the server's message
  const msg = 'aigate-registry-v1\naction: delete_group\nsubject: gl\nchange: ' + want + '\nrequest: ' + pa.body.request + '\nissued: ' + pa.body.issued + '\n';
  assert.deepEqual(Buffer.from(ctx.auth.gets[0].publicKey.challenge).toString('hex'), sha(msg));
  // the result, and the row is gone after the reload
  assert.equal(resultText(ctx), P.GROUP_DEL_OK);
  assert.equal(P.GROUP_DEL_OK, '삭제를 요청했습니다. GitLab이 잠시 뒤 지웁니다');
  assert.equal(trOf(ctx, 'team/empty-one'), undefined);
  assert.equal(panel(ctx), undefined);
  ctx.leave();
});

test('TestGroupDeleteNeverSignsWhatTheScreenDoesNotSay', async () => {
  const cases = {
    'other id': { fields: { group_path: 'team/empty-one', group_id: '99', confirm_name: 'empty-one' } },
    'other path': { fields: { group_path: 'team/with-projects', group_id: '31', confirm_name: 'empty-one' } },
    'change of other values': { change: 'a'.repeat(64) },
    'other subject': { subject: 'gl2' },
    'other action': { action: 'delete_remote_repo' },
    'message of another action': { message: 'aigate-registry-v1\naction: set_flag\nsubject: gl\nchange: ' + 'a'.repeat(64) + '\nrequest: ' + 'b'.repeat(32) + '\nissued: 2026-11-18T03:00:00Z\n' },
    'other group row': { group: { ...ROWS[1] } },
    'preview without the id': { preview: ['그룹을 지웁니다', STAMP] },
  };
  for (const [name, over] of Object.entries(cases)) {
    const ctx = await mount({ proposeOver: over });
    await openAndType(ctx, 'team/empty-one', 'empty-one');
    click(signBtn(ctx));
    await until(() => byData(ctx.root, 'warn', 'mismatch').length > 0, 'mismatch ' + name);
    await sleep(5);
    assert.deepEqual(ctx.events, ['list', 'propose'], name);
    assert.equal(ctx.auth.gets.length, 0, name);
    ctx.leave();
  }
});

test('TestGroupDeleteErrorTextsPerCode', async () => {
  const codes = [['not_created_by_tool', 409], ['remote_changed', 409], ['provider_unreachable', 502], ['group_not_empty', 409], ['confirm_mismatch', 400],
    ['group_in_use', 409], ['change_mismatch', 400], ['not_signed', 400], ['bad_request', 400], ['remove_refused', 502], ['provider_rate_limited', 429],
    ['delete_rate_limited', 429], ['busy', 409], ['project_rate_limited', 429]];
  // each code its own sentence (the two "maybe deleted" codes share the unknown one)
  const seen = new Set();
  for (const [c] of codes) {
    assert.ok(P.GROUP_DEL_TEXT[c], c);
    assert.ok(!seen.has(P.GROUP_DEL_TEXT[c]), c);
    seen.add(P.GROUP_DEL_TEXT[c]);
  }
  for (const [code, status] of codes) {
    const ctx = await mount({ applyErr: apiError(status, code, HOSTILE) });
    await openAndType(ctx, 'team/empty-one', 'empty-one');
    click(signBtn(ctx));
    await until(() => resultText(ctx) !== null, 'result ' + code);
    assert.equal(resultText(ctx), P.GROUP_DEL_TEXT[code], code);
    assert.ok(!text(ctx.root).includes('SERVER-WORDS'), code);
    assert.equal(ctx.events.filter((e) => e === 'apply').length, 1, code + ': never retried');
    assert.equal(ctx.events[ctx.events.length - 1], 'list', code + ': list read again');
    ctx.leave();
  }
  // signing codes use the shared sentences; an unknown code the generic one
  const ctx2 = await mount({ applyErr: apiError(403, 'stale_signature', HOSTILE) });
  await openAndType(ctx2, 'team/empty-one', 'empty-one');
  click(signBtn(ctx2));
  await until(() => resultText(ctx2) !== null, 'stale');
  assert.equal(resultText(ctx2), P.ERROR_TEXT.stale_signature);
  ctx2.leave();
  const ctx3 = await mount({ applyErr: apiError(409, 'brand_new_code', HOSTILE) });
  await openAndType(ctx3, 'team/empty-one', 'empty-one');
  click(signBtn(ctx3));
  await until(() => resultText(ctx3) !== null, 'generic');
  assert.equal(resultText(ctx3), P.GROUP_DEL_GENERIC);
  ctx3.leave();
  // refused before signing (propose): said in the panel, nothing signed, the panel stays
  const ctx4 = await mount({ proposeErr: apiError(400, 'confirm_mismatch', HOSTILE) });
  await openAndType(ctx4, 'team/empty-one', 'empty-one');
  click(signBtn(ctx4));
  await until(() => text(panel(ctx4)).includes(P.GROUP_DEL_TEXT.confirm_mismatch), 'propose refusal');
  assert.equal(ctx4.auth.gets.length, 0);
  assert.ok(!ctx4.events.includes('apply'));
  ctx4.leave();
});

test('TestGroupDeleteUnknownOutcomeSaysCheckTheList', async () => {
  for (const err of [apiError(504, 'delete_group_partial', HOSTILE), apiError(504, 'outcome_unknown', HOSTILE), apiError(0, '', 'timeout'), apiError(502, '', 'proxy')]) {
    const ctx = await mount({ applyErr: err });
    await openAndType(ctx, 'team/empty-one', 'empty-one');
    click(signBtn(ctx));
    await until(() => resultText(ctx) !== null, 'result');
    const t = resultText(ctx);
    assert.equal(t, P.GROUP_DEL_UNKNOWN, err.code || String(err.status));
    assert.ok(t.includes('알 수 없습니다') && t.includes('목록') && t.includes('다시 시도하지 않았습니다'));
    assert.deepEqual(ctx.events, ['list', 'propose', 'sign', 'apply', 'list'], 'not retried, list read again');
    ctx.leave();
  }
});

test('TestGroupDeleteHostileStringsStayText', async () => {
  const rows = [row('team/empty-one', 31, 'ok', 0, 0, false, HOSTILE), { ...row('team/two', 32, 'ok', 0, 0, false), created_at: HOSTILE }];
  const ctx = await mount({ rows });
  await openAndType(ctx, 'team/empty-one', 'empty-one');
  // the name is shown as plain text in the facts; no element was made from it
  assert.ok(text(panel(ctx)).includes(HOSTILE));
  assert.equal(byTag(ctx.root, 'img').length, 0);
  // a hostile time is not shown (the cell says '-')
  assert.equal(text(findAll(trOf(ctx, 'team/two'), (e) => e.getAttribute('data-label') === '만든 시각')[0]), '-');
  ctx.leave();
});
