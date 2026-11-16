// docs/43: the base failure diagnosis box on the task detail.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { findAll, allElements } from './dom-stub.js';
import { fakeCtx, apiError } from './fake-ctx.js';

const fx = (n) => JSON.parse(readFileSync(new URL('./fixtures/' + n, import.meta.url), 'utf8'));
const T = await import('../static/views/task.js');
const { renderTask, taskView, diagnosisBlock, DIAG_TITLE, DIAG_NO_EVIDENCE, DIAG_FOOT } = T;

const text = (n) => n.textContent;
const section = (root) => findAll(root, (e) => e.attrs && e.attrs.get('data-section') === 'diagnosis')[0];
const running = fx('events-running.json');
const [, failedTask] = fx('tasks-actions.json');
const failed = () => ({ task: structuredClone(failedTask), steps: [], verify: null });
const diag = (over) => ({
  cause: '병합에서 max_of 함수가 사라져 테스트 수집이 실패했습니다.', evidence: "cannot import name 'max_of'",
  proposal: 'calc/core.py에 max_of를 되살리거나 import를 바꾸세요.', confidence: 'high', created_at: '2026-11-17T01:02:03Z', ...over,
});

test('TestDiagnosisBoxByConfidence', () => {
  for (const [c, word] of [['low', '낮음'], ['medium', '보통'], ['high', '높음']]) {
    const box = section(renderTask(failed(), { diagnosis: diag({ confidence: c }) }));
    assert.ok(box, c);
    const s = text(box);
    assert.ok(s.includes(DIAG_TITLE) && s.includes(DIAG_FOOT));
    assert.ok(s.includes('원인병합에서 max_of 함수가 사라져'), s);
    assert.ok(s.includes('복구 방법calc/core.py에 max_of를'), s);
    assert.ok(s.endsWith('신뢰도' + word + DIAG_FOOT) || s.includes('신뢰도' + word), s);
    const code = findAll(box, (e) => e.tagName === 'CODE');
    assert.equal(code.length, 1);
    assert.equal(text(code[0]), "cannot import name 'max_of'");
  }
  // no evidence: the fixed words, and the confidence reads low whatever was sent
  const none = section(renderTask(failed(), { diagnosis: diag({ evidence: '', confidence: 'high' }) }));
  assert.ok(text(none).includes('근거' + DIAG_NO_EVIDENCE));
  assert.ok(text(none).includes('신뢰도낮음'));
  assert.equal(findAll(none, (e) => e.tagName === 'CODE').length, 0);
  // an unknown confidence is low, never shown as given
  const odd = section(renderTask(failed(), { diagnosis: diag({ confidence: 'certain' }) }));
  assert.ok(text(odd).includes('신뢰도낮음') && !text(odd).includes('certain'));
});

test('TestDiagnosisBoxOnlyForFailedWithUsableDiagnosis', () => {
  assert.equal(section(renderTask(failed(), {})), undefined, 'no diagnosis: nothing');
  assert.equal(section(renderTask(failed(), { diagnosis: null })), undefined);
  assert.equal(section(renderTask(failed(), { diagnosis: [diag()] })), undefined);
  assert.equal(section(renderTask(failed(), { diagnosis: diag({ cause: '' }) })), undefined);
  assert.equal(section(renderTask(failed(), { diagnosis: diag({ proposal: 42 }) })), undefined);
  const done = { task: { ...running.task, state: 'done' }, steps: [] };
  assert.equal(section(renderTask(done, { diagnosis: diag() })), undefined, 'only a failed task');
  assert.equal(diagnosisBlock({ state: 'error' }, diag()), null);
});

test('TestDiagnosisTextNodesOnlyNoButton', () => {
  const hostile = '<img src=x onerror=alert(1)><script>x</script>‮[a](http://evil.example) @admin';
  const root = renderTask(failed(), { diagnosis: diag({ cause: hostile, evidence: hostile, proposal: hostile }) });
  const box = section(root);
  assert.ok(box);
  for (const e of allElements(box)) {
    assert.ok(['DIV', 'H2', 'DL', 'DT', 'DD', 'CODE', 'P'].includes(e.tagName), 'element ' + e.tagName + ' from data');
  }
  assert.ok(!text(box).includes('‮'));
  assert.equal(findAll(box, (e) => e.tagName === 'BUTTON' || e.tagName === 'A').length, 0, 'no action in the box');
  assert.ok(!text(root).includes('복구 실행'));
  // long values are cut
  const long = section(renderTask(failed(), { diagnosis: diag({ cause: '가'.repeat(2000), proposal: '나'.repeat(2000) }) }));
  assert.ok(text(long).length < 1200, String(text(long).length));
  // short fixed copy without internal names
  for (const s of [DIAG_TITLE, DIAG_NO_EVIDENCE, DIAG_FOOT]) {
    assert.ok(s.length <= 60, s);
    assert.ok(!/[a-z]_[a-z]|diagnos|confidence|evidence/i.test(s), s);
  }
});

async function mount(data, routes) {
  const id = data.task.id;
  const ctx = fakeCtx({ [`/api/v1/tasks/${id}/events`]: () => structuredClone(data), '/api/v1/approvals': [], ...(routes || {}) }, { params: [String(id)] });
  taskView(ctx);
  await ctx.settle();
  return ctx;
}

test('TestDiagnosisViewFetchesQuietly', async (t) => {
  // a failed task with a diagnosis: shown
  const c1 = await mount(failed(), { '/api/v1/tasks/42/diagnosis': diag() });
  t.after(() => c1.leave());
  assert.ok(section(c1.root));
  assert.ok(c1.calls.includes('/api/v1/tasks/42/diagnosis'));
  // 404 (the fake answers 404 for a missing route) and other errors: nothing, no error text
  const c2 = await mount(failed());
  t.after(() => c2.leave());
  assert.equal(section(c2.root), undefined);
  assert.ok(!/진단|오류가|찾을 수 없/.test(text(c2.root).replace(/실패 이유|오류/g, '')), text(c2.root));
  const c3 = await mount(failed(), { '/api/v1/tasks/42/diagnosis': () => { throw apiError(500, 'internal', 'boom'); } });
  t.after(() => c3.leave());
  assert.equal(section(c3.root), undefined);
  assert.ok(!text(c3.root).includes('boom'));
  // a task that is not failed never asks
  const c4 = await mount(running, { '/api/v1/tasks/41/diagnosis': diag() });
  t.after(() => c4.leave());
  assert.equal(c4.calls.filter((c) => c.endsWith('/diagnosis')).length, 0);
  assert.equal(section(c4.root), undefined);
});
