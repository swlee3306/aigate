// chat_switch.test.js: docs/62 갱신, the 챗봇 card of the settings view (#/server): states, the inline confirm,
// fixed error sentences, text-only rendering and the exact requests.
import { test, afterEach } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { findAll, allElements } from './dom-stub.js';
import { fakeCtx, apiError } from './fake-ctx.js';

const S = await import('../static/views/settings-view.js');
const { opsView } = await import('../static/views/ops.js');
const fx = (n) => JSON.parse(readFileSync(new URL('./fixtures/' + n, import.meta.url), 'utf8'));
const tx = (n) => (n.nodeType === 3 ? n.data : ' ' + n.childNodes.map(tx).join('') + ' ');
const text = (n) => tx(n).replace(/\s+/g, ' ').trim();
const fire = (node, ev, e) => { for (const f of node.listeners[ev] || []) f(e || {}); };
const FORBIDDEN = ['IMG', 'SCRIPT', 'SVG', 'IFRAME', 'STYLE'];
const read = (rel) => readFileSync(new URL('../static/' + rel, import.meta.url), 'utf8');

const ON = { enabled: true, remaining_pct: 80, per_user_hour: 30, config_locked: false, changed_at: '2026-11-20T01:02:03Z' };
const OFF = { enabled: false, remaining_pct: 80, per_user_hour: 30, config_locked: false, changed_at: '' };
const LOCKED = { enabled: false, remaining_pct: 80, per_user_hour: 30, config_locked: true, changed_at: '2026-11-19T00:00:00Z' };

// state: a mutable server model; POST flips it (or fails with err)
function server(initial, opts = {}) {
  const m = { st: { ...initial }, fail: opts.fail || null };
  const routes = {
    '/api/v1/ops': fx('ops.json'),
    '/api/v1/chat/status': () => structuredClone(m.st),
    'POST /api/v1/chat/switch': (body) => {
      if (m.fail) throw m.fail;
      m.st = { ...m.st, enabled: body.enabled, changed_at: '2026-11-20T05:06:07Z' };
      return { enabled: body.enabled, config_locked: false, changed_at: m.st.changed_at };
    },
  };
  if (opts.noStatus) delete routes['/api/v1/chat/status'];
  return { m, routes };
}
const mounted = [];
afterEach(() => { while (mounted.length) mounted.pop().leave(); }); // stops the polling timers so the process can exit
async function mount(routes) {
  const ctx = fakeCtx(routes);
  mounted.push(ctx);
  opsView(ctx);
  await ctx.settle();
  return ctx;
}
const sw = (root, key) => findAll(root, (e) => e.getAttribute('data-chatsw') === key);
const cardOf = (root) => findAll(root, (e) => e.getAttribute('data-card') === 'chat')[0];
const btn = (root, key) => { const r = sw(root, key); assert.equal(r.length, 1, key + ' x' + r.length); return r[0]; };
const clean = (root) => {
  for (const e of allElements(root)) {
    assert.ok(!FORBIDDEN.includes(e.tagName), 'element ' + e.tagName);
    assert.equal(e.hasAttribute('style'), false);
    for (const v of e.attrs.values()) assert.doesNotMatch(v, /onerror|<img/);
  }
};

test('TestChatCardAbsentOnOlderServer', async () => {
  // no status endpoint at all
  let ctx = await mount(server(OFF, { noStatus: true }).routes);
  assert.equal(cardOf(ctx.root), undefined);
  assert.match(text(ctx.root), /설정 보기/, 'the rest of the page stays');
  // a P1/P2 server: status without the switch fields
  ctx = await mount({ '/api/v1/ops': fx('ops.json'), '/api/v1/chat/status': { enabled: true, remaining_pct: 5, per_user_hour: 30 } });
  assert.equal(cardOf(ctx.root), undefined);
  // a failing status read
  ctx = await mount({ '/api/v1/ops': fx('ops.json'), '/api/v1/chat/status': () => { throw apiError(500, 'internal'); } });
  assert.equal(cardOf(ctx.root), undefined);
  assert.deepEqual(ctx.posts, []);
});

test('TestChatCardOffShowsBadgeAndEnableButton', async () => {
  const ctx = await mount(server(OFF).routes);
  const c = cardOf(ctx.root);
  assert.match(text(c), /챗봇/);
  assert.equal(findAll(c, (e) => e.getAttribute('data-state') === 'off').length, 1);
  assert.match(text(c), /꺼짐/);
  assert.equal(sw(c, 'when').length, 0, 'no time when there was no change');
  assert.equal(text(btn(c, 'toggle')), '켜기');
  assert.equal(sw(c, 'confirm').length, 0, 'the confirm panel is not open');
  assert.equal(findAll(ctx.root, (e) => e.getAttribute('role') === 'dialog').length, 0);
  assert.equal(ctx.posts.length, 0);
});

test('TestChatCardEnableNeedsInlineConfirmThenPosts', async () => {
  const srv = server(OFF);
  const ctx = await mount(srv.routes);
  fire(btn(cardOf(ctx.root), 'toggle'), 'click');
  let c = cardOf(ctx.root);
  const panel = btn(c, 'confirm');
  assert.equal(panel.getAttribute('role'), 'group', 'inline panel, not a dialog');
  assert.equal(findAll(ctx.root, (e) => e.tagName === 'DIALOG' || e.getAttribute('role') === 'dialog').length, 0);
  assert.equal(text(panel.childNodes[0]), '켜면 코드와 서버 상태가 AI 서비스(OpenAI)로 전송됩니다. 비밀은 가려서 보냅니다. 켤까요?');
  assert.equal(text(btn(c, 'confirm-yes')), '켜기 확인');
  assert.equal(text(btn(c, 'confirm-no')), '취소');
  assert.equal(ctx.posts.length, 0, 'opening the panel sends nothing');
  // cancel closes it and sends nothing
  fire(btn(c, 'confirm-no'), 'click');
  c = cardOf(ctx.root);
  assert.equal(sw(c, 'confirm').length, 0);
  assert.equal(ctx.posts.length, 0);
  // confirm
  fire(btn(c, 'toggle'), 'click');
  fire(btn(cardOf(ctx.root), 'confirm-yes'), 'click');
  await ctx.settle();
  assert.deepEqual(ctx.posts.map((p) => [p.path, p.body]), [['/api/v1/chat/switch', { enabled: true }]]);
  c = cardOf(ctx.root);
  assert.equal(findAll(c, (e) => e.getAttribute('data-state') === 'on').length, 1);
  assert.match(text(c), /켜짐/);
  assert.match(text(btn(c, 'when')), /^\d\d-\d\d \d\d:\d\d 에 바뀜$/);
  assert.equal(text(btn(c, 'toggle')), '끄기');
  assert.equal(sw(c, 'confirm').length, 0);
  assert.equal(sw(c, 'error').length, 0);
  // the card re-read the status after the change
  assert.equal(ctx.calls.filter((p) => p === '/api/v1/chat/status').length, 2);
  clean(ctx.root);
});

test('TestChatCardDisableIsOneClick', async () => {
  const srv = server(ON);
  const ctx = await mount(srv.routes);
  const c = cardOf(ctx.root);
  assert.match(text(btn(c, 'when')), /에 바뀜$/);
  assert.equal(text(btn(c, 'toggle')), '끄기');
  fire(btn(c, 'toggle'), 'click');
  assert.equal(sw(cardOf(ctx.root), 'confirm').length, 0, 'no confirm for turning off');
  await ctx.settle();
  assert.deepEqual(ctx.posts.map((p) => [p.path, p.body]), [['/api/v1/chat/switch', { enabled: false }]]);
  const c2 = cardOf(ctx.root);
  assert.equal(findAll(c2, (e) => e.getAttribute('data-state') === 'off').length, 1);
  assert.equal(text(btn(c2, 'toggle')), '켜기');
});

test('TestChatCardLockedHasNoButton', async () => {
  for (const st of [LOCKED, { ...LOCKED, enabled: true }]) { // locked + enabled is inconsistent: shown off
    const ctx = await mount(server(st).routes);
    const c = cardOf(ctx.root);
    assert.equal(sw(c, 'toggle').length, 0);
    assert.equal(findAll(c, (e) => e.tagName === 'BUTTON').length, 0);
    assert.equal(text(btn(c, 'locked')), '서버 설정 파일에서 꺼 두어 여기서는 켤 수 없습니다.');
    assert.equal(findAll(c, (e) => e.getAttribute('data-state') === 'off').length, 1);
    assert.equal(ctx.posts.length, 0);
  }
});

test('TestChatCardFixedErrorSentences', async () => {
  const cases = {
    rate_limited: '스위치를 너무 자주 바꿨습니다. 잠시 후 다시 시도하세요.',
    chat_hard_off: '서버 설정 파일에서 꺼 두어 여기서는 켤 수 없습니다.',
    broker_unavailable: 'AI 연결 서비스에 연결할 수 없어 바꾸지 못했습니다.',
    chat_switch_failed: '상태를 저장하지 못해 바꾸지 않았습니다.',
    outcome_unknown: '바뀌었는지 알 수 없습니다. 상태를 다시 읽었으니 확인하세요.',
    weird_code: '챗봇 스위치를 바꾸지 못했습니다. 잠시 후 다시 시도하세요.',
    csrf_failed: '챗봇 스위치를 바꾸지 못했습니다. 잠시 후 다시 시도하세요.',
  };
  for (const [code, sentence] of Object.entries(cases)) {
    const hostile = '<img src=x onerror=alert(1)> /etc/passwd';
    const ctx = await mount(server(ON, { fail: apiError(code === 'rate_limited' ? 429 : 503, code, hostile) }).routes);
    fire(btn(cardOf(ctx.root), 'toggle'), 'click');
    await ctx.settle();
    const c = cardOf(ctx.root);
    assert.equal(text(btn(c, 'error')), sentence, code);
    assert.doesNotMatch(text(ctx.root), /onerror|passwd/, 'server text is never shown');
    assert.equal(btn(c, 'error').getAttribute('role'), 'alert');
    // the state shown is the one the server reports (unchanged here) and the button is usable again
    assert.equal(text(btn(c, 'toggle')), '끄기');
    assert.equal(btn(c, 'toggle').hasAttribute('disabled'), false);
    clean(ctx.root);
  }
  // a 429 with an unknown code still reads as the rate sentence
  const ctx = await mount(server(ON, { fail: apiError(429, 'whatever', 'x') }).routes);
  fire(btn(cardOf(ctx.root), 'toggle'), 'click');
  await ctx.settle();
  assert.equal(text(btn(cardOf(ctx.root), 'error')), cases.rate_limited);
});

test('TestChatCardEnableErrorKeepsOffAndClosesConfirm', async () => {
  const ctx = await mount(server(OFF, { fail: apiError(409, 'chat_hard_off', 'x') }).routes);
  fire(btn(cardOf(ctx.root), 'toggle'), 'click');
  fire(btn(cardOf(ctx.root), 'confirm-yes'), 'click');
  await ctx.settle();
  const c = cardOf(ctx.root);
  assert.equal(findAll(c, (e) => e.getAttribute('data-state') === 'off').length, 1, 'never shows on after a failed enable');
  assert.equal(text(btn(c, 'error')), '서버 설정 파일에서 꺼 두어 여기서는 켤 수 없습니다.');
  assert.equal(sw(c, 'confirm').length, 0);
});

test('TestChatCardDoubleClickSendsOnePost', async () => {
  let release;
  const gate = new Promise((r) => { release = r; });
  const srv = server(ON);
  srv.routes['POST /api/v1/chat/switch'] = async (b) => { await gate; srv.m.st = { ...srv.m.st, enabled: b.enabled }; return { enabled: b.enabled, config_locked: false, changed_at: '' }; };
  const ctx = await mount(srv.routes);
  const b = btn(cardOf(ctx.root), 'toggle');
  fire(b, 'click');
  fire(b, 'click');
  fire(btn(cardOf(ctx.root), 'toggle'), 'click');
  assert.equal(btn(cardOf(ctx.root), 'toggle').hasAttribute('disabled'), true, 'disabled while busy');
  assert.equal(cardOf(ctx.root).getAttribute('aria-busy'), 'true');
  release();
  await ctx.settle();
  assert.equal(ctx.posts.length, 1);
});

test('TestChatCardHostileStatusIsTextOrDropped', async () => {
  const hostile = { ...ON, changed_at: '<img src=x onerror=alert(1)>', extra: '<script>x</script>' };
  const ctx = await mount(server(hostile).routes);
  const c = cardOf(ctx.root);
  assert.ok(c, 'the card still shows');
  assert.equal(sw(c, 'when').length, 0, 'a malformed time is not shown');
  assert.doesNotMatch(text(ctx.root), /onerror|script/);
  clean(ctx.root);
  // wrong types read as an older server: no card
  for (const bad of [{ ...ON, enabled: 'true' }, { ...ON, config_locked: 'no' }, { ...ON, changed_at: 5 }, { ...ON, enabled: undefined }]) {
    assert.equal(S.parseChatStatus(bad), null);
  }
  assert.equal(S.parseChatStatus(null), null);
  assert.equal(S.parseChatStatus([]), null);
});

test('TestChatCardOnlyExpectedRequests', async () => {
  const srv = server(OFF);
  const ctx = await mount(srv.routes);
  fire(btn(cardOf(ctx.root), 'toggle'), 'click');
  fire(btn(cardOf(ctx.root), 'confirm-yes'), 'click');
  await ctx.settle();
  fire(btn(cardOf(ctx.root), 'toggle'), 'click');
  await ctx.settle();
  const gets = new Set(ctx.calls);
  for (const g of gets) assert.ok(['/api/v1/ops', '/api/v1/settings/server', '/api/v1/chat/status'].includes(g), 'GET ' + g);
  assert.ok(ctx.posts.length === 2 && ctx.posts.every((p) => p.path === '/api/v1/chat/switch' && Object.keys(p.body).join() === 'enabled' && typeof p.body.enabled === 'boolean'));
});

test('TestChatSwitchSourceAndCssRules', () => {
  const js = read('views/settings-view.js');
  assert.doesNotMatch(js, /innerHTML|outerHTML|insertAdjacentHTML|\.style\b|setAttribute\(\s*['"]style/);
  assert.doesNotMatch(js, /localStorage|sessionStorage|document\.cookie/);
  const css = read('style.css');
  const a = css.indexOf('/* ---- docs/62 chat switch ---- */');
  const b = css.indexOf('/* ---- end docs/62 chat switch ---- */');
  assert.ok(a > 0 && b > a, 'marked block');
  const block = css.slice(a, b);
  assert.doesNotMatch(block, /!important|#[0-9a-fA-F]{3,8}\b|rgba?\(/, 'tokens only');
  assert.match(block, /ui-chatsw/);
  // the drawer's off text names the way to turn it on
  const chat = read('views/chat.js');
  assert.match(chat, /서버·설정의 설정 보기에서 켤 수 있습니다\./);
});
