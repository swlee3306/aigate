// docs/63: the one read-only line on the task detail that says how the agent's dependency preparation went.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { findAll, allElements } from './dom-stub.js';
import './fake-ctx.js'; // installs the stub document

const T = await import('../static/views/task.js');
const { renderTask, depsLine } = T;

const text = (n) => n.textContent;
const base = { id: 9, repo: '/r', base: 'main', prompt: 'p', class: 'registered', agent: 'claude', attempts: 0, state: 'done', created_at: '2026-11-23T01:00:00Z', updated_at: '2026-11-23T01:05:00Z' };
const steps = (note) => [
  { state: 'queued', seconds: 1, note: 'created' },
  { state: 'preparing', seconds: 1, note: 'started' },
  { state: 'agent_running', seconds: 30, note },
  { state: 'done', seconds: 0, note: 'x' },
];
const line = (root) => findAll(root, (e) => e.attrs && e.attrs.get('data-section') === 'deps')[0];
const render = (note) => renderTask({ task: base, steps: steps(note), verify: null }, {});

test('ok, skipped and failed notes become one fixed line', () => {
  assert.equal(text(line(render('agent vm prepared | deps: ok'))), '의존성 준비: 성공');
  assert.equal(text(line(render('agent vm prepared | deps: skipped(no_lockfile)'))), '의존성 준비: 건너뜀(no_lockfile)');
  assert.equal(text(line(render('agent vm prepared | deps: failed(install_failed)'))), '의존성 준비: 실패(install_failed)');
  for (const code of ['unsupported', 'disk', 'build_failed', 'transfer_failed', 'integrity', 'optional_missing', 'no_cache', 'hash_mismatch', 'no_node', 'old_wrapper', 'too_large', 'stage_error']) {
    assert.equal(text(line(render('agent vm prepared | deps: failed(' + code + ')'))), '의존성 준비: 실패(' + code + ')');
  }
});

test('no line without the note: staging off, an older server, other steps', () => {
  assert.equal(line(render('agent vm prepared')), undefined);
  assert.equal(depsLine(undefined), null);
  assert.equal(depsLine(null), null);
  assert.equal(depsLine([]), null);
  assert.equal(depsLine([null, 5, 'x', { state: 'agent_running' }, { state: 'agent_running', note: 7 }]), null);
  // the note on another step does not count
  assert.equal(depsLine([{ state: 'collecting', note: 'x | deps: ok' }]), null);
  assert.ok(!text(render('agent vm prepared')).includes('의존성 준비'));
});

test('malformed or hostile notes: nothing is guessed, no code outside the fixed set is shown', () => {
  assert.equal(line(render('agent vm prepared | deps: ok extra')), undefined);
  assert.equal(line(render('deps: ok | agent vm prepared')), undefined);
  assert.equal(line(render('agent vm prepared | deps: mystery(x)')), undefined);
  assert.equal(line(render('agent vm prepared | deps: ok' + 'x'.repeat(400))), undefined);
  const unknown = line(render('agent vm prepared | deps: failed(<img_src_x>)'));
  assert.equal(unknown, undefined);
  const odd = line(render('agent vm prepared | deps: failed(npm_secret_token)'));
  assert.equal(text(odd), '의존성 준비: 실패', 'an unknown code is dropped, the failure stays visible');
  assert.ok(!text(odd).includes('npm_secret_token'));
  const root = render('agent vm prepared | deps: failed(<b>x</b>)');
  assert.equal(line(root), undefined);
});

test('the last prepared step wins (a retried prepare writes a new note)', () => {
  const s = [
    { state: 'agent_running', seconds: 1, note: 'agent vm prepared | deps: failed(build_failed)' },
    { state: 'error', seconds: 1, note: 'x' },
    { state: 'agent_running', seconds: 1, note: 'agent vm prepared | deps: ok' },
  ];
  assert.equal(text(depsLine(s)), '의존성 준비: 성공');
});

test('the line is a plain paragraph with one text node', () => {
  const root = render('agent vm prepared | deps: skipped(unsupported)');
  const p = line(root);
  assert.equal(p.tagName, 'P');
  assert.equal(p.childNodes.length, 1);
  assert.equal(p.childNodes[0].nodeType, 3);
  assert.equal(allElements(p).filter((e) => e !== p).length, 0);
});

test('source rule: the block builds text nodes only', () => {
  const js = readFileSync(new URL('../static/views/task.js', import.meta.url), 'utf8');
  const a = js.indexOf('export function depsLine');
  assert.ok(a > 0);
  const fn = js.slice(a, js.indexOf('// --- merge request'));
  assert.doesNotMatch(fn, /innerHTML|outerHTML|insertAdjacentHTML|\.style\b|setAttribute\(\s*['"]style|href/);
});
