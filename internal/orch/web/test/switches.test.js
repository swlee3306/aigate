// docs/42: project switches on the projects screen. Off is one confirmation line and
// POST /projects/disable (no passkey); on is the signed set_flag flow; the policy limits are shown.
import { test, beforeEach } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { webcrypto } from 'node:crypto';
import { findAll } from './dom-stub.js';
import { fakeCtx, apiError } from './fake-ctx.js';

const fx = (n) => JSON.parse(readFileSync(new URL('./fixtures/' + n, import.meta.url), 'utf8'));
const wa = await import('../static/webauthn.js');
const P = await import('../static/views/projects.js');

const POLICY = fx('policy-switches.json'); // draft_pr + ai_review, reviewers openai and claude
const PROP = fx('projects-propose-switch.json'); // Go's own proposal for webapp pr=true

const text = (n) => n.textContent;
const buttons = (root) => findAll(root, (e) => e.tagName === 'BUTTON');
const byLabel = (root, label) => buttons(root).filter((b) => text(b).replace(/\s+/g, ' ').trim().startsWith(label));
const attr = (root, k, v) => findAll(root, (e) => e.getAttribute(k) === v);
const click = (b) => { for (const f of b.listeners.click || []) f({ preventDefault() {} }); };
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
async function until(cond, what) {
  for (let i = 0; i < 200; i++) {
    if (cond()) return;
    await sleep(2);
  }
  assert.fail('timed out waiting for ' + what);
}
const posts = (ctx, path) => ctx.posts.filter((p) => p.path === path);

const CRED = new Uint8Array(32).fill(7);
const u8 = (b) => new Uint8Array(b);
const toAB = (b) => { const x = u8(b); return x.buffer.slice(x.byteOffset, x.byteOffset + x.byteLength); };
class Auth {
  constructor() { this.events = []; }
  async get() {
    this.events.push('get');
    return { type: 'public-key', rawId: toAB(CRED), response: { authenticatorData: toAB([1, 2, 3]), clientDataJSON: toAB([4, 5, 6]), signature: toAB([7, 8, 9]) } };
  }
  async create() { throw new Error('not used'); }
}
let auth;
beforeEach(() => {
  auth = new Auth();
  wa.configure({ credentials: auth, subtle: webcrypto.subtle });
});

const SESSION = { principal: 'phone', kind: 'session', expires: '2026-11-10T00:00:00Z' };
const SIGNERS = { signers: [{ id: 'phone', credential_id: wa.b64uEncode(CRED), label: 'x' }] };

// A provider-linked row with PR off, and a row without a provider (no switches to show).
function registry(sw) {
  return {
    projects: [
      { id: 'webapp', path: '/srv/repos/webapp', kind: 'docs', ai_context: false, provider: 'gh', gitlab: { project: 'o/webapp', project_id: 3 },
        auto_merge: { enabled: false }, origin: 'linked', cloned: true,
        switches: sw === undefined ? { pr: false, review_openai: true, review_claude: true, review_codex: true } : sw },
      { id: 'plain', path: '/srv/repos/plain', kind: 'docs', ai_context: false, provider: null, gitlab: null, auto_merge: { enabled: false }, origin: 'unknown', cloned: true,
        switches: { pr: true, review_openai: true, review_claude: true, review_codex: true } },
    ],
    providers: [{ id: 'gh', kind: 'github', base_url: 'https://github.com', ssh_url: 'ssh://git@github.com', token_ref: 'gh', in_use: true }],
    orphans: [],
    auto_merge_global: { enabled: false, max_per_day: 5 },
  };
}

async function mount(over, reg) {
  const state = { reg: reg || registry() };
  const routes = {
    '/api/v1/projects/registry': () => structuredClone(state.reg),
    '/api/v1/policy': POLICY,
    '/api/v1/auth/signers': SIGNERS,
    'POST /api/v1/projects/propose': () => { auth.events.push('propose'); return structuredClone(PROP); },
    'POST /api/v1/projects/apply': () => { auth.events.push('apply'); return {}; },
    'POST /api/v1/projects/disable': (body) => {
      auth.events.push('disable');
      state.reg.projects[0].switches[body.flag] = false;
      return state.reg.projects[0];
    },
    ...(over || {}),
  };
  const ctx = fakeCtx(routes, { session: SESSION });
  ctx.state = state;
  P.projectsView(ctx);
  await until(() => byLabel(ctx.root, '프로젝트 추가').length > 0, 'list');
  await ctx.settle();
  return ctx;
}

const switchDivs = (root) => findAll(root, (e) => e.getAttribute('data-switch') !== null && e.tagName === 'DIV');

test('TestSwitchesShownWithPolicyLimits', async () => {
  const ctx = await mount();
  const sw = switchDivs(ctx.root);
  assert.deepEqual(sw.map((d) => d.getAttribute('data-switch')), ['pr', 'review_openai', 'review_claude', 'review_codex'], 'only the linked row has switches');
  assert.deepEqual(sw.map((d) => d.getAttribute('data-state')), ['off', 'on', 'on', 'on']);
  assert.equal(byLabel(ctx.root, 'PR 만들기: 꺼짐').length, 1);
  assert.equal(byLabel(ctx.root, 'AI 리뷰: OpenAI: 켜짐').length, 1);
  assert.equal(byLabel(ctx.root, 'AI 리뷰: Claude: 켜짐').length, 1);
  // codex is not in the policy's reviewer list: shown, disabled, one line why
  const codex = byLabel(ctx.root, 'AI 리뷰: Codex: 켜짐')[0];
  assert.ok(codex.hasAttribute('disabled'));
  assert.equal(attr(ctx.root, 'data-policy', 'off').length, 1);
  assert.match(text(sw[3]), /정책에서 허용되지 않음/);
  assert.ok(!byLabel(ctx.root, 'PR 만들기: 꺼짐')[0].hasAttribute('disabled'));
  // no internal field names on screen
  assert.doesNotMatch(text(ctx.root), /review_|draft_pr|ai_review|switches/);
  // a policy without draft_pr: every switch is limited
  const ctx2 = await mount({ '/api/v1/policy': { ...POLICY, allowlist: ['origin'] } });
  assert.equal(attr(ctx2.root, 'data-policy', 'off').length, 4);
  // policy unknown (read fails): nothing is marked or blocked
  const ctx3 = await mount({ '/api/v1/policy': () => { throw apiError(503, 'x'); } });
  assert.equal(attr(ctx3.root, 'data-policy', 'off').length, 0);
  assert.ok(switchDivs(ctx3.root).every((d) => !findAll(d, (e) => e.tagName === 'BUTTON')[0].hasAttribute('disabled')));
  // a row from an older server without `switches`: every switch reads as on
  const ctx4 = await mount(null, registry(null));
  assert.deepEqual(switchDivs(ctx4.root).map((d) => d.getAttribute('data-state')), ['on', 'on', 'on', 'on']);
});

test('TestSwitchOffIsImmediateAfterOneLine', async () => {
  const ctx = await mount();
  click(byLabel(ctx.root, 'AI 리뷰: OpenAI: 켜짐')[0]);
  await until(() => attr(ctx.root, 'data-ask', 'off').length === 1, 'ask line');
  assert.match(text(attr(ctx.root, 'data-ask', 'off')[0]), /바로 꺼집니다/);
  assert.equal(posts(ctx, '/api/v1/projects/disable').length, 0, 'nothing sent before the confirmation');
  // cancel sends nothing
  click(byLabel(ctx.root, '취소')[0]);
  await until(() => attr(ctx.root, 'data-ask', 'off').length === 0, 'cancelled');
  assert.equal(ctx.posts.length, 0);
  // confirm: one disable call, no proposal, no passkey
  click(byLabel(ctx.root, 'AI 리뷰: OpenAI: 켜짐')[0]);
  await until(() => attr(ctx.root, 'data-ask', 'off').length === 1, 'ask line');
  click(byLabel(ctx.root, '끄기')[0]);
  await until(() => byLabel(ctx.root, 'AI 리뷰: OpenAI: 꺼짐').length === 1, 'list re-read');
  assert.deepEqual(posts(ctx, '/api/v1/projects/disable').map((p) => p.body), [{ id: 'webapp', flag: 'review_openai' }]);
  assert.equal(posts(ctx, '/api/v1/projects/disable')[0].opts.noRetry429, true);
  assert.deepEqual(auth.events, ['disable']);
  assert.equal(posts(ctx, '/api/v1/projects/propose').length, 0);
  assert.match(text(ctx.root), /'AI 리뷰: OpenAI' 꺼짐 \(webapp\)\. 다시 켜려면 누른 뒤 패스키로 승인하세요/);
  assert.equal(attr(ctx.root, 'data-ask', 'off').length, 0);
});

test('TestSwitchOffFailureIsAFixedLine', async () => {
  for (const [err, re] of [
    [apiError(404, 'project_unknown', 'SECRET-SERVER-TEXT'), /등록되지 않은 프로젝트입니다/],
    [apiError(504, 'outcome_unknown', 'SECRET-SERVER-TEXT'), /적용되었는지 알 수 없습니다/],
    [apiError(0, '', 'SECRET-SERVER-TEXT'), /적용되었는지 알 수 없습니다/],
  ]) {
    const ctx = await mount({ 'POST /api/v1/projects/disable': () => { throw err; } });
    const reads = ctx.calls.filter((c) => c === '/api/v1/projects/registry').length;
    click(byLabel(ctx.root, 'AI 리뷰: Claude: 켜짐')[0]);
    await until(() => attr(ctx.root, 'data-ask', 'off').length === 1, 'ask');
    click(byLabel(ctx.root, '끄기')[0]);
    await until(() => re.test(text(ctx.root)), String(re));
    assert.doesNotMatch(text(ctx.root), /SECRET-SERVER-TEXT/);
    await until(() => ctx.calls.filter((c) => c === '/api/v1/projects/registry').length > reads, 'list re-read');
  }
});

test('TestSwitchOnGoesThroughSignature', async () => {
  const ctx = await mount();
  click(byLabel(ctx.root, 'PR 만들기: 꺼짐')[0]);
  await until(() => byLabel(ctx.root, '패스키로 승인').length === 1, 'sign button');
  assert.deepEqual(posts(ctx, '/api/v1/projects/propose')[0].body, { action: 'set_flag', subject: 'webapp', fields: { flag: 'pr', value: true } });
  const t = text(ctx.root);
  assert.match(t, /프로젝트: webapp/);
  assert.match(t, /바뀌는 항목: PR 만들기/);
  assert.match(t, /이전 → 이후: 꺼짐 → 켜짐/);
  assert.doesNotMatch(t, /AI 전송 허용: /, 'no AI transfer fact for a switch');
  assert.equal(attr(ctx.root, 'data-emph', 'ai-on').length, 0);
  assert.equal(posts(ctx, '/api/v1/projects/apply').length, 0, 'not applied before the signature');
  click(byLabel(ctx.root, '패스키로 승인')[0]);
  await until(() => posts(ctx, '/api/v1/projects/apply').length === 1, 'apply');
  assert.deepEqual(auth.events, ['propose', 'get', 'apply']);
  const b = posts(ctx, '/api/v1/projects/apply')[0].body;
  assert.deepEqual(b.fields, { flag: 'pr', value: true });
  assert.equal(b.change, PROP.change);
  assert.equal(b.change, await P.computeChange('set_flag', 'webapp', { flag: 'pr', value: true }), 'the browser hash is Go\'s');
  assert.ok(b.signature && b.signature.sig);
  await until(() => /'PR 만들기' 켜짐/.test(text(ctx.root)), 'result');
  assert.equal(posts(ctx, '/api/v1/projects/disable').length, 0);
});

test('TestSwitchPreviewMustSayTheSwitch', async () => {
  const [line, scope, sign] = PROP.preview.slice(0, 1).concat(PROP.preview.slice(2));
  const AI_ON = '[중요] 이 저장소의 파일 내용이 외부 AI 서비스(OpenAI)로 전송될 수 있게 허용합니다';
  for (const [name, preview] of [
    ['off sentence', [line.replace(P.SWITCH_ON_MARK, P.SWITCH_OFF_MARK), scope, sign]],
    ['wrong label', [line.replace('PR 만들기', 'AI 리뷰: Codex'), scope, sign]],
    ['both marks', [line, line.replace(P.SWITCH_ON_MARK, P.SWITCH_OFF_MARK), sign]],
    ['twice', [line, line, sign]],
    ['an AI sentence', [line, AI_ON, sign]],
    ['none', [scope, sign]],
  ]) {
    const ctx = await mount({ 'POST /api/v1/projects/propose': () => ({ ...structuredClone(PROP), preview }) });
    click(byLabel(ctx.root, 'PR 만들기: 꺼짐')[0]);
    await until(() => attr(ctx.root, 'data-warn', 'mismatch').length === 1, name);
    assert.equal(byLabel(ctx.root, '패스키로 승인').length, 0, name);
  }
  // Go's own proposal passes
  const ok = await mount();
  click(byLabel(ok.root, 'PR 만들기: 꺼짐')[0]);
  await until(() => byLabel(ok.root, '패스키로 승인').length === 1, 'go proposal');
});

test('TestCanonicalChangeKnowsOnlySetFlagNames', () => {
  for (const f of ['ai_context', 'pr', 'review_openai', 'review_claude', 'review_codex']) {
    assert.equal(P.canonicalChange('set_flag', 'a', { flag: f, value: true }), '{"action":"set_flag","fields":{"flag":"' + f + '","value":true},"subject":"a"}');
  }
  for (const f of ['auto_merge', 'a', 'review_gemini', 'PR', 'pr ']) {
    assert.throws(() => P.canonicalChange('set_flag', 'a', { flag: f, value: true }), /bad flag/, f);
  }
});

test('TestPolicyLimits', () => {
  assert.equal(P.policyLimits(null), null);
  assert.equal(P.policyLimits({ hash: '', allowlist: ['draft_pr'] }), null, 'no policy file: unknown');
  assert.equal(P.policyLimits({ hash: 'h' }), null);
  assert.deepEqual(P.policyLimits({ hash: 'h', allowlist: ['draft_pr', 'ai_review'], ai_review_reviewers: null }),
    { pr: true, review_openai: true, review_claude: false, review_codex: false }, 'default reviewers: openai');
  assert.deepEqual(P.policyLimits({ hash: 'h', allowlist: ['ai_review'], ai_review_reviewers: ['openai', 'codex'] }),
    { pr: false, review_openai: false, review_claude: false, review_codex: false }, 'no draft_pr: no PR, so no review');
  assert.deepEqual(P.policyLimits({ hash: 'h', allowlist: ['draft_pr'], ai_review_reviewers: ['claude'] }),
    { pr: true, review_openai: false, review_claude: false, review_codex: false });
});

// Seen on the real console: the switches were a table column, and their wrapper reused a CSS class
// that draws a 34x20px toggle graphic (.sw), so they overlapped and pushed the last column out.
// They live on a row of their own under the project's row and never use a class the stylesheet draws as a graphic.
test('TestSwitchesLiveOnTheirOwnRowAndReuseNoGraphicClass', async () => {
  const ctx = await mount();
  const rows = findAll(ctx.root, (e) => e.tagName === 'TR' && (e.getAttribute('class') || '').split(/\s+/).includes('swrow'));
  assert.equal(rows.length, 1, 'one switches row, under the one provider-linked project');
  assert.equal(switchDivs(rows[0]).length, 4);
  assert.ok(findAll(ctx.root, (e) => e.tagName === 'TH').every((th) => !/PR·AI/.test(text(th))), 'not a table column');
  for (const d of switchDivs(ctx.root)) {
    assert.ok(!(d.getAttribute('class') || '').split(/\s+/).includes('sw'), 'the toggle-graphic class .sw is not for these');
  }
  const css = readFileSync(new URL('../static/style.css', import.meta.url), 'utf8');
  assert.match(css, /\.pswitch\s*\{[^}]*display:\s*inline-flex/, 'the wrapper class has its own layout rule');
});
