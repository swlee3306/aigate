// docs/79: the auto merge result on the task detail, and the sentences shared with the plan screen.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { findAll } from './dom-stub.js';
import './fake-ctx.js'; // installs the stub document

const { renderTask } = await import('../static/views/task.js');
const { autoMergeText, AUTO_MERGE_WHY } = await import('../static/automerge.js');

const text = (n) => n.textContent;
const base = { id: 7, repo: '/r', base: 'main', prompt: 'p', class: 'docs', agent: 'claude', attempts: 0, created_at: '2026-12-15T01:00:00Z', updated_at: '2026-12-15T01:05:00Z', state: 'done', mr_state: 'created', mr_iid: 3, mr_url: 'https://github.com/o/r/pull/3' };
const view = (extra) => ({ task: { ...base, ...extra }, steps: [{ state: 'done', seconds: 0, note: 'x' }], verify: null });
const sec = (root) => findAll(root, (e) => e.attrs && e.attrs.get('data-section') === 'auto-merge')[0];

test('TestTaskDetailShowsWhyAutoMergeDidNotMerge', () => {
  for (const [code, want] of [['cap_reached', /하루 자동 병합 상한/], ['review_warn', /경고/], ['too_large', /너무 커서/], ['x_new_code', /사유 코드 x_new_code/]]) {
    const s = sec(renderTask(view({ auto_merge: code }), {}));
    assert.ok(s, code + ': section');
    assert.match(text(s), /자동 병합/);
    assert.match(text(s), want, code);
  }
});

test('TestTaskDetailAutoMergeMergedAndMissing', () => {
  assert.match(text(sec(renderTask(view({ auto_merge: 'merged' }), {}))), /자동으로 병합되었습니다/);
  assert.equal(sec(renderTask(view({}), {})), undefined, 'no record: no section');
  for (const bad of ['<img src=x onerror=1>', 'Bad Code', '', 7, null]) {
    assert.equal(sec(renderTask(view({ auto_merge: bad }), {})), undefined, String(bad));
  }
});

test('TestAutoMergeTextIsSharedAndSafe', () => {
  assert.equal(autoMergeText('merged'), '');
  assert.equal(autoMergeText(''), '');
  assert.equal(autoMergeText('Bad'), '');
  assert.equal(autoMergeText('cap_reached'), AUTO_MERGE_WHY.cap_reached);
  assert.match(autoMergeText('brand_new'), /사유 코드 brand_new/);
});
