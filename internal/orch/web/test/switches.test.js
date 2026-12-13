// docs/42: project switches. Off is one confirmation line and POST /projects/disable (no passkey); on is the signed
// set_flag flow; the policy limits are shown. docs/58 phase 4: the switches are buttons of the project screen
// (they were items of the row menu of the list); the flows behind the buttons are the same.
import { test, beforeEach } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { webcrypto } from 'node:crypto';
import { findAll } from './dom-stub.js';
import { mountDetail } from './project-mounts.js';
import { fakeCtx, apiError, doc } from './fake-ctx.js';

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

async function mount(over, reg, opts = {}) {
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
  await mountDetail(ctx, 'webapp');
  await ctx.settle();
  return ctx;
}

// the four switches (not the AI-transfer row) and the button of one
const switchDivs = (root) => findAll(root, (e) => e.tagName === 'LI' && e.getAttribute('data-switch') !== null && e.getAttribute('data-switch') !== 'ai_context');
const swBtn = (ctx, flag) => findAll(ctx.root, (e) => e.tagName === 'BUTTON' && e.getAttribute('data-focus-key') === 'sw-' + flag)[0];
const stateOf = (ctx, flag) => findAll(ctx.root, (e) => e.tagName === 'LI' && e.getAttribute('data-switch') === flag)[0].getAttribute('data-state');

test('TestSwitchesShownWithPolicyLimits', async () => {
  const ctx = await mount();
  const sw = switchDivs(ctx.root);
  assert.deepEqual(sw.map((d) => d.getAttribute('data-switch')), ['pr', 'review_openai', 'review_claude', 'review_codex', 'auto_revise', 'merge_on_pass'], 'only the linked row has switches');
  // docs/66: a row without auto_revise reads it as OFF (the others as on)
  assert.deepEqual(sw.map((d) => d.getAttribute('data-state')), ['off', 'on', 'on', 'on', 'off', 'off']);
  // each row: the name (병합 요청 만들기 on this screen), a state badge and one button; the button says the next state
  assert.deepEqual(sw.map((d) => text(findAll(d, (e) => (e.getAttribute('class') || '') === 'ui-switch-name')[0])), ['병합 요청 만들기', 'AI 리뷰: OpenAI', 'AI 리뷰: Claude', 'AI 리뷰: Codex', '실패 자동 수정', '자동 병합']);
  assert.deepEqual(sw.map((d) => text(findAll(d, (e) => e.tagName === 'SPAN' && (e.getAttribute('class') || '').includes('chip'))[0])), ['꺼짐', '켜짐', '켜짐', '켜짐', '꺼짐', '꺼짐']);
  assert.deepEqual(['pr', 'review_openai', 'review_claude', 'review_codex', 'auto_revise', 'merge_on_pass'].map((f) => text(swBtn(ctx, f)).replace(/\s+/g, ' ').split(':')[0].trim()), ['켜기', '끄기', '끄기', '끄기', '켜기', '켜기']);
  // codex is not in the policy's reviewer list: shown, disabled, one line why
  const codex = swBtn(ctx, 'review_codex');
  assert.ok(codex.hasAttribute('disabled'));
  // this policy has no auto_revise entry either: shown, disabled, one line why
  assert.equal(attr(ctx.root, 'data-policy', 'off').length, 2);
  assert.match(text(sw[3]), /정책에서 허용되지 않음/);
  assert.match(text(sw[4]), /정책에서 허용되지 않음/);
  assert.ok(swBtn(ctx, 'auto_revise').hasAttribute('disabled'));
  assert.ok(!swBtn(ctx, 'pr').hasAttribute('disabled'));
  // the AI-transfer row is next to them, with its own state and button
  assert.equal(text(findAll(ctx.root, (e) => e.tagName === 'LI' && e.getAttribute('data-switch') === 'ai_context')[0]).includes('허용 안 함'), true);
  // no internal field names on screen
  assert.doesNotMatch(text(ctx.root), /review_|draft_pr|ai_review|switches/);
  // a policy without draft_pr: every switch is limited
  const ctx2 = await mount({ '/api/v1/policy': { ...POLICY, allowlist: ['origin'] } });
  assert.equal(attr(ctx2.root, 'data-policy', 'off').length, 6);
  // policy unknown (read fails): nothing is marked or blocked
  const ctx3 = await mount({ '/api/v1/policy': () => { throw apiError(503, 'x'); } });
  assert.equal(attr(ctx3.root, 'data-policy', 'off').length, 0);
  assert.ok(switchDivs(ctx3.root).every((d) => !findAll(d, (e) => e.tagName === 'BUTTON')[0].hasAttribute('disabled')));
  // a project that is not linked to a provider has no switches, only the AI-transfer row, and says how to get them
  const plain = await mountDetail(fakeCtx({ '/api/v1/projects/registry': registry(), '/api/v1/policy': POLICY }, { session: SESSION }), 'plain');
  assert.equal(switchDivs(plain.root).length, 0);
  assert.equal(attr(plain.root, 'data-note', 'no-switches').length, 1);
  // a row from an older server without `switches`: every old switch reads as on, auto_revise (docs/66) as off
  const ctx4 = await mount(null, registry(null));
  assert.deepEqual(switchDivs(ctx4.root).map((d) => d.getAttribute('data-state')), ['on', 'on', 'on', 'on', 'off', 'off']);
});

// docs/51 phase 3 (D-8): turning off signs nothing, so the question is a dialog (not a line in the menu)
const dialogs = () => doc.body.children.filter((c) => (c.getAttribute('class') || '').split(/\s+/).includes('ui-dialog-backdrop'));
const askOf = () => dialogs().flatMap((d) => attr(d, 'data-ask', 'off'));
const inDialog = (label) => dialogs().flatMap((d) => byLabel(d, label));
const keyOn = (node, k) => { for (const f of node.listeners.keydown || []) f({ key: k, preventDefault() {} }); };
const offItem = (ctx, flag) => swBtn(ctx, flag);

test('TestSwitchOffIsImmediateAfterOneLine', async () => {
  const ctx = await mount();
  click(offItem(ctx, 'review_openai'));
  await until(() => askOf().length === 1, 'ask dialog');
  assert.match(text(askOf()[0]), /바로 꺼집니다/);
  assert.equal(posts(ctx, '/api/v1/projects/disable').length, 0, 'nothing sent before the confirmation');
  // the dialog's own 취소 sends nothing
  click(inDialog('취소')[0]);
  await until(() => askOf().length === 0, 'cancelled');
  assert.equal(ctx.posts.length, 0);
  assert.equal(doc.activeElement.getAttribute('data-focus-key'), 'sw-review_openai', 'focus back on the button that asked');
  // ESC sends nothing either
  click(offItem(ctx, 'review_openai'));
  await until(() => askOf().length === 1, 'ask dialog again');
  keyOn(dialogs()[0].children[0], 'Escape');
  await until(() => askOf().length === 0, 'esc');
  assert.equal(ctx.posts.length, 0);
  // confirm: one disable call, no proposal, no passkey
  click(offItem(ctx, 'review_openai'));
  await until(() => askOf().length === 1, 'ask dialog');
  assert.equal(dialogs().length, 1, 'one dialog');
  click(inDialog('끄기')[0]);
  await until(() => posts(ctx, '/api/v1/projects/disable').length === 1, 'disable');
  await ctx.settle();
  await until(() => stateOf(ctx, 'review_openai') === 'off', 'list re-read');
  assert.deepEqual(posts(ctx, '/api/v1/projects/disable').map((p) => p.body), [{ id: 'webapp', flag: 'review_openai' }]);
  assert.equal(posts(ctx, '/api/v1/projects/disable')[0].opts.noRetry429, true);
  assert.deepEqual(auth.events, ['disable']);
  assert.equal(posts(ctx, '/api/v1/projects/propose').length, 0);
  assert.match(text(ctx.root), /'AI 리뷰: OpenAI' 꺼짐 \(webapp\)\. 다시 켜려면 누른 뒤 패스키로 승인하세요/);
  assert.equal(askOf().length, 0);
  assert.equal(attr(ctx.root, 'data-ask', 'off').length, 0, 'never a line in the page');
});

test('TestSwitchOffFailureIsAFixedLine', async () => {
  for (const [err, re] of [
    [apiError(404, 'project_unknown', 'SECRET-SERVER-TEXT'), /등록되지 않은 프로젝트입니다/],
    [apiError(504, 'outcome_unknown', 'SECRET-SERVER-TEXT'), /적용되었는지 알 수 없습니다/],
    [apiError(0, '', 'SECRET-SERVER-TEXT'), /적용되었는지 알 수 없습니다/],
  ]) {
    const ctx = await mount({ 'POST /api/v1/projects/disable': () => { throw err; } });
    const reads = ctx.calls.filter((c) => c === '/api/v1/projects/registry').length;
    click(offItem(ctx, 'review_claude'));
    await until(() => askOf().length === 1, 'ask');
    click(inDialog('끄기')[0]);
    await until(() => re.test(text(ctx.root)), String(re));
    assert.doesNotMatch(text(ctx.root), /SECRET-SERVER-TEXT/);
    await until(() => ctx.calls.filter((c) => c === '/api/v1/projects/registry').length > reads, 'list re-read');
    ctx.leave();
  }
});

test('TestSwitchOffDialogClosesOnLeave', async () => {
  const ctx = await mount();
  click(offItem(ctx, 'review_claude'));
  await until(() => askOf().length === 1, 'ask');
  ctx.leave();
  assert.equal(dialogs().length, 0, 'leaving the screen closes the question');
  assert.equal(ctx.posts.length, 0);
});

test('TestSwitchOnGoesThroughSignature', async () => {
  const ctx = await mount();
  click(swBtn(ctx, 'pr'));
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
    click(swBtn(ctx, 'pr'));
    await until(() => attr(ctx.root, 'data-warn', 'mismatch').length === 1, name);
    assert.equal(byLabel(ctx.root, '패스키로 승인').length, 0, name);
  }
  // Go's own proposal passes
  const ok = await mount();
  click(swBtn(ok, 'pr'));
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
    { pr: true, review_openai: true, review_claude: false, review_codex: false, auto_revise: false, merge_on_pass: true }, 'default reviewers: openai');
  assert.deepEqual(P.policyLimits({ hash: 'h', allowlist: ['ai_review'], ai_review_reviewers: ['openai', 'codex'] }),
    { pr: false, review_openai: false, review_claude: false, review_codex: false, auto_revise: false, merge_on_pass: false }, 'no draft_pr: no PR, so no review');
  assert.deepEqual(P.policyLimits({ hash: 'h', allowlist: ['draft_pr'], ai_review_reviewers: ['claude'] }),
    { pr: true, review_openai: false, review_claude: false, review_codex: false, auto_revise: false, merge_on_pass: false });
  // docs/66: auto_revise follows its own allowlist entry (it needs no PR)
  assert.equal(P.policyLimits({ hash: 'h', allowlist: ['auto_revise'] }).auto_revise, true);
  assert.equal(P.policyLimits({ hash: 'h', allowlist: ['draft_pr', 'ai_review'] }).auto_revise, false);
  // docs/69: merge_on_pass needs draft_pr, ai_review and at least one reviewer; absent in the row = off
  assert.equal(P.policyLimits({ hash: 'h', allowlist: ['draft_pr', 'ai_review'] }).merge_on_pass, true);
  assert.equal(P.policyLimits({ hash: 'h', allowlist: ['draft_pr'] }).merge_on_pass, false);
  assert.equal(P.policyLimits({ hash: 'h', allowlist: ['draft_pr', 'ai_review'], ai_review_reviewers: [] }).merge_on_pass, false);
  assert.equal(P.switchesOf({}).merge_on_pass, false);
  assert.equal(P.switchesOf({ switches: { merge_on_pass: true } }).merge_on_pass, true);
  assert.equal(P.switchesOf({ switches: { merge_on_pass: 'yes' } }).merge_on_pass, false, 'only a real true is on');
});

// docs/66: auto_revise follows its own policy entry; absent in the row = off; the explicit true reads on.
test('TestAutoReviseSwitchFollowsItsOwnPolicyEntry', async () => {
  const allowed = { ...POLICY, allowlist: [...POLICY.allowlist, 'auto_revise'] };
  const ctx = await mount({ '/api/v1/policy': allowed });
  assert.equal(stateOf(ctx, 'auto_revise'), 'off');
  assert.ok(!swBtn(ctx, 'auto_revise').hasAttribute('disabled'), 'the policy allows it: the button works');
  assert.equal(attr(ctx.root, 'data-policy', 'off').length, 1, 'only codex is still limited');
  const on = await mount({ '/api/v1/policy': allowed }, registry({ pr: true, review_openai: true, review_claude: true, review_codex: true, auto_revise: true }));
  assert.equal(stateOf(on, 'auto_revise'), 'on');
  assert.equal(text(swBtn(on, 'auto_revise')).replace(/\s+/g, ' ').split(':')[0].trim(), '끄기');
  // an older server that sends no auto_revise at all: off
  const old = await mount({ '/api/v1/policy': allowed }, registry({ pr: true }));
  assert.equal(stateOf(old, 'auto_revise'), 'off');
  assert.equal(stateOf(old, 'review_codex'), 'on', 'the other switches still read a missing field as on');
});

test('TestSwitchesOfAutoReviseDefaultsOff', () => {
  assert.equal(P.switchesOf({}).auto_revise, false);
  assert.equal(P.switchesOf({ switches: { auto_revise: true } }).auto_revise, true);
  assert.equal(P.switchesOf({ switches: { auto_revise: false } }).auto_revise, false);
  assert.equal(P.switchesOf({ switches: { auto_revise: 'yes' } }).auto_revise, false, 'only a real true is on');
  assert.equal(P.switchesOf({}).pr, true);
});
