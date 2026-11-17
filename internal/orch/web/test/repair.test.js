// docs/47: the signed repair task on the task detail (repair.js). Golden facts
// come from Go (fixtures/repair-vectors.json, written from the real code).
import { test, beforeEach } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { createHash, webcrypto } from 'node:crypto';
import { findAll, allElements } from './dom-stub.js';
import { fakeCtx, apiError } from './fake-ctx.js';

const fx = (n) => JSON.parse(readFileSync(new URL('./fixtures/' + n, import.meta.url), 'utf8'));
const wa = await import('../static/webauthn.js');
const R = await import('../static/views/repair.js');
const T = await import('../static/views/task.js');
const VEC = fx('repair-vectors.json');

const text = (n) => n.textContent;
const byTag = (root, tag) => findAll(root, (e) => e.tagName === tag.toUpperCase());
const btn = (root, label) => byTag(root, 'button').find((b) => text(b).trim() === label);
const click = (b) => { for (const f of b.listeners.click || []) f({ preventDefault() {} }); };
const fire = (n, ev) => { for (const f of n.listeners[ev] || []) f({}); };
const section = (root, name) => findAll(root, (e) => e.getAttribute && e.getAttribute('data-section') === name)[0];
const sha = (s) => createHash('sha256').update(s).digest('hex');
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
async function until(cond, what) {
  for (let i = 0; i < 400; i++) {
    if (cond()) return;
    await sleep(2);
  }
  assert.fail('timed out waiting for ' + what);
}

const u8 = (b) => new Uint8Array(b);
const toAB = (b) => { const x = u8(b); return x.buffer.slice(x.byteOffset, x.byteOffset + x.byteLength); };
const CRED = new Uint8Array(32).fill(9);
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

const BASE = '0123456789abcdef0123456789abcdef01234567';
const TASK = { id: 42, state: 'failed', verdict: 'verification_incomplete', repo: '/home/orch/repos/calc', base: BASE, prompt: '원래 작업', class: 'docs', agent: 'codex',
  attempts: 1, error: 'verification_incomplete: base_not_green', created_at: '2026-11-17T01:00:00Z', updated_at: '2026-11-17T01:05:00Z', head_sha: 'a'.repeat(40) };
const DIAG = { cause: '병합에서 max_of 함수가 사라져 테스트 수집이 실패했습니다.', evidence: "cannot import name 'max_of'",
  proposal: 'calc/core.py에 max_of를 되살리거나 import를 바꾸세요.', confidence: 'high', created_at: '2026-11-17T01:02:03Z' };
const data = (over) => ({ task: { ...TASK, ...(over || {}) }, steps: [], verify: null });
const SESSION = { principal: 'phone', kind: 'session', expires: '2026-11-18T00:00:00Z' };
const SIGNERS = { signers: [{ id: 'phone', credential_id: wa.b64uEncode(CRED), label: 'x' }] };

// --- golden vectors --------------------------------------------------------------

test('TestRepairVectorsMatchGo', async () => {
  for (const g of VEC.good) {
    assert.equal(R.canonicalRepair(g.subject, g.fields), g.canonical, g.name);
    assert.equal(await R.computeRepairChange(g.subject, g.fields), g.change, g.name);
  }
  for (const r of VEC.refused) {
    assert.throws(() => R.canonicalRepair(r.subject, r.fields), R.RepairChangeError, r.name);
  }
  for (const m of VEC.messages) {
    const got = wa.checkRepairMessage(m.text);
    assert.deepEqual(got, { action: 'repair_task', subject: m.subject, change: m.change, request: m.request, issued: m.issued });
    assert.equal(sha(m.text), m.digest);
    // the registry screens never accept a repair message, and the repair screen nothing else
    assert.throws(() => wa.checkRegistryMessage(m.text));
    assert.throws(() => wa.checkRepairMessage(m.text.replace('action: repair_task', 'action: set_flag')));
    assert.throws(() => wa.checkRepairMessage(m.text + 'x'));
  }
  for (const p of VEC.prompts) {
    assert.equal(await wa.sha256Hex(p.prompt), p.sha256, p.prompt.slice(0, 20));
  }
  assert.ok(VEC.good.length >= 3 && VEC.refused.length >= 10 && VEC.prompts.length >= 5);
});

// --- when the button shows -------------------------------------------------------

test('TestRepairButtonConditions', () => {
  const ok = { available: true, code: '' };
  const btnOf = (root) => btn(root, R.REPAIR_TEXT.button);
  assert.ok(btnOf(T.renderTask(data(), { diagnosis: DIAG, repairStatus: ok })), 'eligible');
  // the diagnosis foot says what the button does
  assert.ok(text(section(T.renderTask(data(), { diagnosis: DIAG, repairStatus: ok }), 'diagnosis')).includes(T.DIAG_FOOT_REPAIR));
  // policy off, no diagnosis, unknown status, another state or verdict: no button
  for (const [name, d, st, over] of [
    ['policy off', DIAG, { available: false, code: 'policy_off' }, null],
    ['no diagnosis', null, ok, null],
    ['diagnosis without proposal', { ...DIAG, proposal: '' }, ok, null],
    ['status unknown', DIAG, null, null],
    ['available not exactly true', DIAG, { available: 'true' }, null],
    ['done task', DIAG, ok, { state: 'done' }],
    ['behavior failure', DIAG, ok, { verdict: 'behavior_failure' }],
  ]) {
    const root = T.renderTask(data(over), { diagnosis: d, repairStatus: st });
    assert.equal(btnOf(root), undefined, name);
    const box = section(root, 'diagnosis');
    if (box) assert.ok(text(box).includes(T.DIAG_FOOT), name);
  }
  // already repaired: a note and the link to that task, no button
  const done = T.renderTask(data(), { diagnosis: DIAG, repairStatus: { available: false, code: 'already_repaired', repair_task: 57 } });
  assert.equal(btnOf(done), undefined);
  const sec = section(done, 'repair');
  assert.ok(text(sec).includes(R.REPAIR_TEXT.already));
  assert.equal(byTag(sec, 'a')[0].getAttribute('href'), '#/tasks/57');
  const odd = T.renderTask(data(), { diagnosis: DIAG, repairStatus: { available: false, code: 'already_repaired', repair_task: '57"><img>' } });
  assert.equal(byTag(section(odd, 'repair'), 'a').length, 0);
});

// --- the whole flow --------------------------------------------------------------

function routes(over) {
  const seen = { propose: [], apply: [] };
  const r = {
    '/api/v1/tasks/42/events': () => data(),
    '/api/v1/approvals': [],
    '/api/v1/tasks/42/diagnosis': DIAG,
    '/api/v1/tasks/42/repair': { available: true, code: '' },
    '/api/v1/auth/signers': SIGNERS,
    'POST /api/v1/tasks/42/repair/propose': async (body) => {
      seen.propose.push(body);
      const fields = { task: '42', base: BASE, prompt_sha256: sha(body.prompt) };
      const change = await R.computeRepairChange('calc', fields);
      const resp = {
        action: 'repair_task', subject: 'calc', fields, change, request: 'ab'.repeat(16), issued: '2026-11-17T02:00:00Z',
        message: 'aigate-registry-v1\naction: repair_task\nsubject: calc\nchange: ' + change + '\nrequest: ' + 'ab'.repeat(16) + '\nissued: 2026-11-17T02:00:00Z\n',
        preview: ['작업 42의 빨간 base(01234567)를 고치는 복구 작업을 하나 만듭니다', '서명하면 이 base의 빨간 상태를 허용하고 결과가 초록일 때만 통과합니다(변경 5개 파일·150줄 이내)'],
        suggested_prompt: DIAG.proposal,
      };
      return over && over.propose ? over.propose(resp, body) : resp;
    },
    'POST /api/v1/tasks/42/repair/apply': (body) => {
      seen.apply.push(body);
      if (over && over.apply) return over.apply(body);
      return { task: 58 };
    },
  };
  return { r, seen };
}

async function mountRepair(over) {
  const { r, seen } = routes(over);
  const ctx = fakeCtx({ ...r, ...(over && over.routes ? over.routes : {}) }, { params: ['42'], session: SESSION });
  T.taskView(ctx);
  await ctx.settle();
  return { ctx, seen };
}

const textarea = (root) => byTag(root, 'textarea')[0];

test('TestRepairFlowSignsTheTextOnScreen', async (t) => {
  const { ctx, seen } = await mountRepair();
  t.after(() => ctx.leave());
  // the status is asked once, not polled
  assert.equal(ctx.calls.filter((c) => c === '/api/v1/tasks/42/repair').length, 1);
  click(btn(ctx.root, R.REPAIR_TEXT.button));
  // the form: facts, the field filled with the diagnosis' proposal, the counter, the rule
  const ta = textarea(ctx.root);
  assert.ok(ta, 'the instruction field');
  assert.equal(ta.value, DIAG.proposal);
  const s = text(ctx.root);
  assert.ok(s.includes('#42') && s.includes('01234567') && s.includes('max_of 함수가 사라져'), s);
  assert.ok(s.includes(Array.from(DIAG.proposal).length + ' / 800자'), s);
  assert.ok(s.includes(R.REPAIR_TEXT.rule));
  assert.ok(!s.includes(BASE), 'the full base is not shown, only 8 characters');
  // the person edits it (a line break becomes a space)
  ta.value = '  calc/core.py에 max_of를 되살리세요.\n그리고 import를 고치세요  ';
  fire(ta, 'input');
  assert.equal(ta.value, '  calc/core.py에 max_of를 되살리세요. 그리고 import를 고치세요  ');
  const want = 'calc/core.py에 max_of를 되살리세요. 그리고 import를 고치세요';
  click(btn(ctx.root, R.REPAIR_TEXT.next));
  await until(() => btn(ctx.root, '패스키로 승인'), 'the sign button');
  assert.deepEqual(seen.propose, [{ prompt: want }]);
  // the confirmation: facts, the exact text as a <pre>, the project, the rule
  const pre = findAll(ctx.root, (e) => e.getAttribute && e.getAttribute('data-field') === 'prompt')[0];
  assert.equal(text(pre), want);
  assert.ok(text(ctx.root).includes('calc'));
  // the poll does not repaint over an open repair
  await ctx.pollers[0].tick?.();
  click(btn(ctx.root, '패스키로 승인'));
  await until(() => seen.apply.length === 1, 'apply');
  const a = seen.apply[0];
  assert.equal(a.prompt, want);
  assert.equal(a.change, await R.computeRepairChange('calc', { task: '42', base: BASE, prompt_sha256: sha(want) }));
  assert.equal(a.request, 'ab'.repeat(16));
  assert.equal(a.signature.alg, 'webauthn-es256');
  assert.equal(auth.gets.length, 1);
  // the challenge is the SHA-256 of the message
  const msg = 'aigate-registry-v1\naction: repair_task\nsubject: calc\nchange: ' + a.change + '\nrequest: ' + 'ab'.repeat(16) + '\nissued: 2026-11-17T02:00:00Z\n';
  assert.equal(Buffer.from(auth.gets[0].publicKey.challenge).toString('hex'), sha(msg));
  await until(() => text(ctx.root).includes(R.REPAIR_TEXT.done), 'the result');
  const link = byTag(ctx.root, 'a').find((x) => x.getAttribute('href') === '#/tasks/58');
  assert.ok(link, 'a link to the new task');
});

test('TestRepairNoSignatureWhenTheServerSaysOtherwise', async (t) => {
  for (const [name, mut] of [
    ['hash of another prompt', async (resp) => {
      const fields = { ...resp.fields, prompt_sha256: sha('delete the tests') };
      const change = await R.computeRepairChange('calc', fields);
      return { ...resp, fields, change, message: resp.message.replace(resp.change, change) };
    }],
    ['another base', async (resp) => {
      const fields = { ...resp.fields, base: 'f'.repeat(40) };
      const change = await R.computeRepairChange('calc', fields);
      return { ...resp, fields, change, message: resp.message.replace(resp.change, change) };
    }],
    ['another task', async (resp) => {
      const fields = { ...resp.fields, task: '41' };
      const change = await R.computeRepairChange('calc', fields);
      return { ...resp, fields, change, message: resp.message.replace(resp.change, change) };
    }],
    ['change not of the fields', (resp) => ({ ...resp, change: 'c'.repeat(64), message: resp.message.replace(resp.change, 'c'.repeat(64)) })],
    ['message of another action', (resp) => ({ ...resp, message: resp.message.replace('repair_task', 'set_flag') })],
    ['message subject differs', (resp) => ({ ...resp, message: resp.message.replace('subject: calc', 'subject: other') })],
    ['hostile preview', (resp) => ({ ...resp, preview: ['a‮b'] })],
  ]) {
    const { ctx, seen } = await mountRepair({ propose: mut });
    t.after(() => ctx.leave());
    click(btn(ctx.root, R.REPAIR_TEXT.button));
    click(btn(ctx.root, R.REPAIR_TEXT.next));
    await until(() => findAll(ctx.root, (e) => e.getAttribute && e.getAttribute('data-warn') === 'mismatch').length === 1, name);
    assert.equal(btn(ctx.root, '패스키로 승인'), undefined, name);
    assert.equal(seen.apply.length, 0, name);
    assert.equal(auth.gets.length, 0, name);
  }
});

test('TestRepairInstructionIsTextOnly', async (t) => {
  const hostile = '<img src=x onerror=alert(1)><script>x</script> [a](http://evil.example) @admin';
  const { ctx, seen } = await mountRepair({ routes: { '/api/v1/tasks/42/diagnosis': { ...DIAG, cause: hostile, proposal: hostile } } });
  t.after(() => ctx.leave());
  click(btn(ctx.root, R.REPAIR_TEXT.button));
  assert.equal(textarea(ctx.root).value, hostile);
  click(btn(ctx.root, R.REPAIR_TEXT.next));
  await until(() => btn(ctx.root, '패스키로 승인'), 'confirm');
  for (const e of allElements(ctx.root)) assert.ok(!['IMG', 'SCRIPT', 'IFRAME', 'SVG', 'STYLE'].includes(e.tagName), e.tagName);
  assert.equal(seen.propose[0].prompt, hostile);
});

test('TestRepairFormRefusesBeforeSending', async (t) => {
  const { ctx, seen } = await mountRepair();
  t.after(() => ctx.leave());
  click(btn(ctx.root, R.REPAIR_TEXT.button));
  const ta = textarea(ctx.root);
  for (const [v, msg] of [['   ', R.REPAIR_TEXT.empty], ['가'.repeat(801), R.REPAIR_TEXT.tooLong], ['fix ​ it', R.REPAIR_TEXT.hostile]]) {
    ta.value = v;
    fire(ta, 'input');
    click(btn(ctx.root, R.REPAIR_TEXT.next));
    assert.ok(text(ctx.root).includes(msg), msg);
  }
  ta.value = '가'.repeat(801);
  fire(ta, 'input');
  assert.ok(text(ctx.root).includes('801 / 800자'));
  assert.equal(seen.propose.length, 0);
  // 800 is fine
  ta.value = '가'.repeat(800);
  fire(ta, 'input');
  click(btn(ctx.root, R.REPAIR_TEXT.next));
  await until(() => seen.propose.length === 1, 'propose');
  // 취소 on the confirmation goes back to the form with the same text
  await until(() => btn(ctx.root, '패스키로 승인'), 'confirm');
  click(btn(ctx.root, '취소'));
  assert.equal(textarea(ctx.root).value, '가'.repeat(800));
  click(btn(ctx.root, R.REPAIR_TEXT.cancel));
  assert.ok(btn(ctx.root, R.REPAIR_TEXT.button), 'back on the task');
});

test('TestRepairRefusalsShowFixedText', async (t) => {
  // propose refused: the fixed sentence, never the server's words
  const { ctx } = await mountRepair({ propose: () => { throw apiError(429, 'rate_limited', 'SERVER WORDS sk-live'); } });
  t.after(() => ctx.leave());
  click(btn(ctx.root, R.REPAIR_TEXT.button));
  click(btn(ctx.root, R.REPAIR_TEXT.next));
  await until(() => text(ctx.root).includes(R.REPAIR_ERROR_TEXT.rate_limited.split('\n')[0]), 'refusal');
  assert.ok(!text(ctx.root).includes('SERVER WORDS'));
  // apply refused after the signature: the fixed sentence and the way back
  const m2 = await mountRepair({ apply: () => { throw apiError(409, 'already_repaired', 'SERVER WORDS'); } });
  t.after(() => m2.ctx.leave());
  click(btn(m2.ctx.root, R.REPAIR_TEXT.button));
  click(btn(m2.ctx.root, R.REPAIR_TEXT.next));
  await until(() => btn(m2.ctx.root, '패스키로 승인'), 'confirm');
  click(btn(m2.ctx.root, '패스키로 승인'));
  await until(() => text(m2.ctx.root).includes(R.REPAIR_ERROR_TEXT.already_repaired), 'apply refusal');
  assert.ok(!text(m2.ctx.root).includes('SERVER WORDS'));
  assert.ok(btn(m2.ctx.root, R.REPAIR_TEXT.close));
});

test('TestRepairCopyRules', () => {
  for (const [k, s] of Object.entries(R.REPAIR_TEXT)) {
    for (const line of s.split('\n')) assert.ok(line.length <= 80, k + ': ' + line);
    assert.ok(!/[a-z]_[a-z]|base_repair|repair_task|diagnos|prompt|sha256|verdict/i.test(s), k + ': ' + s);
  }
  for (const [k, s] of Object.entries(R.REPAIR_ERROR_TEXT)) {
    for (const line of s.split('\n')) assert.ok(line.length <= 80, k + ': ' + line);
    assert.ok(!/[a-z]_[a-z]|repair_task|sha256/i.test(s), k + ': ' + s);
  }
  assert.ok(R.REPAIR_TEXT.rule.includes('변경 5개 파일·150줄 이내'));
  assert.ok(T.DIAG_FOOT_REPAIR.length <= 60);
});
