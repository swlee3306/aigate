// The agent's last output on the task detail (tasks.agent_tail, masked and cut to 2 KB by the server).
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { findAll, allElements } from './dom-stub.js';
import './fake-ctx.js'; // installs the stub document

const T = await import('../static/views/task.js');
const { renderTask, agentTailBlock, noCommitFailure, TAIL_TITLE, TAIL_NOTE, TAIL_HINT } = T;

const text = (n) => n.textContent;
const section = (root) => findAll(root, (e) => e.attrs && e.attrs.get('data-section') === 'agent-tail')[0];
const base = { id: 7, repo: '/r', base: 'main', prompt: 'p', class: 'docs', agent: 'claude', attempts: 0, created_at: '2026-11-20T01:00:00Z', updated_at: '2026-11-20T01:05:00Z' };
const noCommitSteps = [{ state: 'queued', seconds: 1, note: 'created' }, { state: 'collecting', seconds: 5, note: 'agent finished (rc=0)' }, { state: 'failed', seconds: 0, note: 'agent made no commit' }];
const noCommit = (tail) => ({ task: { ...base, state: 'failed', agent_tail: tail }, steps: noCommitSteps, verify: null });
const done = (tail) => ({ task: { ...base, id: 8, state: 'done', agent_tail: tail }, steps: [{ state: 'done', seconds: 0, note: 'x' }], verify: null });

test('no-commit failure: section open, hint line, fixed note and text', () => {
  const root = renderTask(noCommit('질문이 모호해서 멈췄습니다\n마지막 줄'), {});
  const d = section(root);
  assert.ok(d, 'section present');
  assert.equal(d.tagName, 'DETAILS');
  assert.ok(d.hasAttribute('open'), 'open by default');
  const s = text(d);
  assert.ok(s.startsWith(TAIL_TITLE) && s.includes(TAIL_NOTE), s);
  assert.equal(TAIL_TITLE, '에이전트 마지막 출력');
  assert.equal(TAIL_NOTE, '비밀은 가려서 저장합니다. 최대 2KB.');
  assert.equal(TAIL_HINT, '에이전트가 커밋 없이 끝났습니다. 아래 마지막 출력에서 이유를 확인하세요.');
  assert.ok(text(root).includes(TAIL_HINT));
  const pre = findAll(d, (e) => e.tagName === 'PRE');
  assert.equal(pre.length, 1);
  assert.equal(text(pre[0]), '질문이 모호해서 멈췄습니다\n마지막 줄');
  assert.equal(pre[0].childNodes.length, 1);
  assert.equal(pre[0].childNodes[0].nodeType, 3, 'one text node');
});

test('a succeeded task with a tail: collapsed, no hint', () => {
  const root = renderTask(done('작업 완료했습니다'), {});
  const d = section(root);
  assert.ok(d);
  assert.ok(!d.hasAttribute('open'), 'collapsed');
  assert.ok(!text(root).includes(TAIL_HINT));
  assert.ok(text(d).includes('작업 완료했습니다'));
});

test('another failure with a tail: collapsed and no hint', () => {
  const data = noCommit('x');
  data.steps = [{ state: 'failed', seconds: 0, note: 'agent timeout' }];
  const root = renderTask(data, {});
  assert.ok(section(root) && !section(root).hasAttribute('open'));
  assert.ok(!text(root).includes(TAIL_HINT));
  assert.equal(noCommitFailure(data.task, data.steps), false);
  assert.equal(noCommitFailure({ state: 'done' }, noCommitSteps), false);
  assert.equal(noCommitFailure(null, null), false);
});

test('no tail, empty tail, old server (no field) and a wrong type: section absent', () => {
  for (const v of [undefined, '', null, 5, ['a'], { a: 1 }]) {
    const data = noCommit(v);
    if (v === undefined) delete data.task.agent_tail;
    const root = renderTask(data, {});
    assert.equal(section(root), undefined, String(JSON.stringify(v)));
    assert.ok(!text(root).includes(TAIL_HINT) && !text(root).includes(TAIL_TITLE), String(JSON.stringify(v)));
  }
  assert.equal(agentTailBlock({ state: 'failed' }, noCommitSteps), null);
});

test('hostile text stays text: no elements, no links, no controls', () => {
  const hostile = '<img src=x onerror=alert(1)><script>boom()</script>\n[a](http://evil.example) https://evil.example @admin ‮rtl\x1b[31m\x07 END';
  const root = renderTask(noCommit(hostile), {});
  const d = section(root);
  assert.ok(d);
  for (const e of allElements(d)) {
    assert.ok(['DETAILS', 'SUMMARY', 'P', 'PRE'].includes(e.tagName), 'element ' + e.tagName + ' from data');
  }
  assert.equal(findAll(d, (e) => e.tagName === 'A' || e.tagName === 'IMG' || e.tagName === 'SCRIPT').length, 0);
  const pre = findAll(d, (e) => e.tagName === 'PRE')[0];
  const s = text(pre);
  assert.ok(s.includes('<img src=x onerror=alert(1)><script>boom()</script>'), 'shown literally');
  assert.ok(!s.includes('‮') && !s.includes('\x1b') && !s.includes('\x07'), 'controls and bidi are made visible');
  assert.ok(s.includes('\n') && s.includes('END'));
});

test('a very long string from a wrong server is cut', () => {
  const root = renderTask(noCommit('가'.repeat(100000)), {});
  const pre = findAll(section(root), (e) => e.tagName === 'PRE')[0];
  assert.ok(text(pre).length <= 4096, String(text(pre).length));
});

test('source and css rules', () => {
  const read = (p) => readFileSync(new URL('../static/' + p, import.meta.url), 'utf8');
  const js = read('views/task.js');
  const a = js.indexOf('function agentTailBlock') > 0 ? js.indexOf('export function agentTailBlock') : -1;
  assert.ok(a > 0);
  const fn = js.slice(a, js.indexOf('// --- merge request'));
  assert.doesNotMatch(fn, /innerHTML|outerHTML|insertAdjacentHTML|\.style\b|setAttribute\(\s*['"]style|href/);
  const css = read('style.css');
  const s = css.indexOf('/* ---- agent tail ---- */');
  const e = css.indexOf('/* ---- end agent tail ---- */');
  assert.ok(s > 0 && e > s, 'marked block');
  const afterTail = css.slice(e + '/* ---- end agent tail ---- */'.length).trim();
  assert.ok(afterTail === '' || (afterTail.startsWith('/* ---- task import ---- */') && afterTail.endsWith('/* ---- end task import ---- */')), 'only the task import block may follow');
  const block = css.slice(s, e);
  assert.doesNotMatch(block, /!important|#[0-9a-fA-F]{3,8}\b|rgba?\(/, 'tokens only');
  assert.doesNotMatch(block, /(?<![\w-])(2|3|6|10|20)px\b/, 'no off-grid spacing');
  assert.match(block, /\.ui-tail/);
});
