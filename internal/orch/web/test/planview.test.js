// planview.test.js: docs/72 task 7: the plan document screen (#/tasks/plans/<id>): hostile text, the round that
// carries the person's edits, the read-only final sentence of each slice, large-slice warning, approval and its
// read-only state, the round counter, the leave guard and the drafting state.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { findAll, allElements } from './dom-stub.js';
import { fakeCtx, apiError } from './fake-ctx.js';

const V = await import('../static/views/planview.js');

const PID = 'p_0123456789abcdef';
const text = (n) => n.textContent.replace(/\s+/g, ' ').trim();
const byId = (root, id) => findAll(root, (e) => e.getAttribute('id') === id)[0];
const fire = (node, ev) => { for (const fn of node.listeners[ev] || []) fn({ target: node, preventDefault() {} }); };
const setField = (root, id, v) => { const n = byId(root, id); assert.ok(n, 'no element ' + id); n.value = v; fire(n, 'input'); fire(n, 'change'); return n; };
const setCheck = (root, id, v) => { const n = byId(root, id); assert.ok(n, 'no element ' + id); n.checked = v; fire(n, 'change'); return n; };
const click = (node) => { assert.ok(node, 'click: no node'); for (const fn of node.listeners.click || []) fn({ target: node, preventDefault() {} }); };
const buttons = (root) => findAll(root, (e) => e.tagName === 'BUTTON');
const btn = (root, label) => buttons(root).find((b) => text(b) === label);
const dis = (n) => n.hasAttribute('disabled');
const BAD_TAGS = ['IMG', 'SCRIPT', 'SVG', 'IFRAME', 'STYLE'];

const docOf = () => ({
  summary: '헬스체크를 추가한다',
  items: [
    { id: 'i1', title: '핸들러', description: 'GET /healthz', files: ['main.go'], checked: true, edited: false, comment: '' },
    { id: 'i2', title: '문서', description: '', files: [], checked: true, edited: false, comment: '' },
  ],
  questions: [{ id: 'q1', text: '경로는?', answer: '' }],
  out_of_scope: ['인증'],
  slices: [
    { id: 's1', title: '핸들러 추가', instruction: 'add the handler', depends_on: [], est_files: 2, est_lines: 30, notes: '', edited: false },
    { id: 's2', title: '문서 갱신', instruction: 'update the docs', depends_on: ['s1'], est_files: 1, est_lines: 10, notes: '', edited: false },
  ],
});
const viewOf = (over) => Object.assign({
  id: PID, project: '/srv/repos/calc', branch: 'main', class: 'registered', agent: 'claude', requirement: '헬스체크 추가',
  state: 'reviewing', ai_mode: 'api', round: 1, max_rounds: 6, doc: docOf(), approved_hash: '', slices: [], events: [],
  created_at: '2026-12-14T10:00:00Z', updated_at: '2026-12-14T10:00:00Z',
}, over || {});

async function mount(over, routes) {
  const state = { plan: viewOf(over) };
  const r = Object.assign({
    ['/api/v1/plans/' + PID]: () => structuredClone(state.plan),
    'POST /api/v1/refine/preview': () => ({ allowed: true, selection_id: 'sel-9', files: [{ path: 'main.go', bytes: 5 }], excluded: [], total_bytes: 5 }),
  }, routes || {});
  const ctx = fakeCtx(r, { params: [PID] });
  await V.planDocView(ctx);
  await ctx.settle();
  return { ctx, state };
}

test('TestPlanViewRendersHostileTextAsText', async () => {
  const evil = '<img src=x onerror=alert(1)> javascript:alert(2)';
  const d = docOf();
  d.summary = evil;
  d.items[0].title = evil;
  d.slices[0].instruction = evil;
  d.out_of_scope = [evil];
  const { ctx } = await mount({ doc: d, requirement: evil });
  for (const e of allElements(ctx.root)) assert.ok(!BAD_TAGS.includes(e.tagName), e.tagName);
  assert.equal(findAll(ctx.root, (e) => e.tagName === 'A' && /javascript/i.test(e.getAttribute('href') || '')).length, 0);
  assert.match(text(ctx.root), /<img src=x onerror/);
});

test('TestPlanViewQuestionsAndEditsSentOnRound', async () => {
  const { ctx, state } = await mount(undefined, {
    ['POST /api/v1/plans/' + PID + '/round']: () => { const p = viewOf({ round: 2 }); state.plan = p; return structuredClone(p); },
  });
  setField(ctx.root, 'pv-item-i1-title', '핸들러 (내 표현)');
  setCheck(ctx.root, 'pv-item-i2-checked', false);
  setField(ctx.root, 'pv-q-q1', '/healthz');
  setField(ctx.root, 'pv-note', '작게 나눠 줘');
  click(btn(ctx.root, '다시 다듬기'));
  await ctx.settle();
  const pre = ctx.posts.find((p) => p.path === '/api/v1/refine/preview');
  assert.deepEqual(pre.body, { repo: '/srv/repos/calc', text: '헬스체크 추가' }, 'the round re-previews the same project and requirement');
  const round = ctx.posts.find((p) => p.path === '/api/v1/plans/' + PID + '/round');
  assert.equal(round.body.selection_id, 'sel-9');
  assert.equal(round.body.note, '작게 나눠 줘');
  assert.deepEqual(round.body.edits.items, [{ id: 'i1', title: '핸들러 (내 표현)' }, { id: 'i2', checked: false }]);
  assert.deepEqual(round.body.edits.questions, [{ id: 'q1', answer: '/healthz' }]);
  assert.equal(round.opts.noRetry429, true);
  assert.match(text(ctx.root), /다듬기 2\/6/);
  assert.equal(ctx.guard && ctx.guard(), false, 'nothing unsaved after the round');
});

test('TestPlanViewSaveSendsOnlyChanges', async () => {
  const { ctx, state } = await mount(undefined, {
    ['PUT /api/v1/plans/' + PID + '/doc']: () => structuredClone(state.plan),
  });
  setField(ctx.root, 'pv-slice-s2-instruction', 'update the docs and the readme');
  click(btn(ctx.root, '저장'));
  await ctx.settle();
  assert.equal(ctx.puts.length, 1);
  assert.deepEqual(ctx.puts[0].body, { edits: { slices: [{ id: 's2', instruction: 'update the docs and the readme' }] } });
  assert.equal(ctx.posts.filter((p) => p.path.includes('/round')).length, 0, 'saving costs no AI call');
});

test('TestPlanViewApproveShowsFinalSentencePerSlice', async () => {
  const { ctx, state } = await mount(undefined, {
    ['/api/v1/plans/' + PID + '/slices/s2/instruction']: { instruction: 'FRAME\nupdate the docs', large: false },
    ['POST /api/v1/plans/' + PID + '/approve']: () => { state.plan = viewOf({ state: 'approved', approved_hash: 'a'.repeat(64) }); return structuredClone(state.plan); },
  });
  const show = findAll(ctx.root, (e) => e.tagName === 'BUTTON' && text(e) === '최종 문장 보기');
  assert.equal(show.length, 2, 'one per slice');
  click(show[1]);
  await ctx.settle();
  assert.ok(ctx.calls.includes('/api/v1/plans/' + PID + '/slices/s2/instruction'));
  const pre = findAll(ctx.root, (e) => e.tagName === 'PRE');
  assert.ok(pre.some((p) => /update the docs/.test(p.textContent)), 'the final sentence is shown');
  assert.equal(findAll(pre[0], (e) => e.tagName === 'TEXTAREA' || e.tagName === 'INPUT').length, 0, 'read-only');
  click(btn(ctx.root, '승인'));
  await ctx.settle();
  assert.ok(ctx.posts.some((p) => p.path === '/api/v1/plans/' + PID + '/approve'));
  assert.match(text(ctx.root), /승인됨/);
});

test('TestPlanViewLargeSliceWarnsButAllowsApprove', async () => {
  const d = docOf();
  d.slices[0].est_files = 9;
  const { ctx } = await mount({ doc: d });
  assert.match(text(ctx.root), /큰 조각/);
  const approve = btn(ctx.root, '승인');
  assert.ok(approve && !dis(approve), 'a large slice is a warning, not a block');
});

test('TestPlanViewApprovedIsReadOnlyUntilUnapprove', async () => {
  const slices = [
    { id: 's1', title: '핸들러 추가', ord: 0, depends_on: [], est_files: 2, est_lines: 30, large: false, state: 'waiting' },
    { id: 's2', title: '문서 갱신', ord: 1, depends_on: ['s1'], est_files: 1, est_lines: 10, large: false, state: 'waiting' },
  ];
  const { ctx, state } = await mount({ state: 'approved', approved_hash: 'b'.repeat(64), slices }, {
    ['POST /api/v1/plans/' + PID + '/unapprove']: () => { state.plan = viewOf(); return structuredClone(state.plan); },
  });
  assert.equal(findAll(ctx.root, (e) => e.tagName === 'INPUT' || e.tagName === 'TEXTAREA').length, 0, 'no editable field while approved');
  assert.equal(btn(ctx.root, '다시 다듬기'), undefined);
  assert.equal(btn(ctx.root, '저장'), undefined);
  assert.match(text(ctx.root), /승인됨/);
  assert.ok(btn(ctx.root, '시작'), 'docs/75: an approved plan can be started (nothing runs before the person presses it)');
  click(btn(ctx.root, '승인 해제'));
  await ctx.settle();
  assert.ok(ctx.posts.some((p) => p.path === '/api/v1/plans/' + PID + '/unapprove'));
  assert.ok(findAll(ctx.root, (e) => e.tagName === 'TEXTAREA' || e.tagName === 'INPUT').length > 0, 'editable again');
});

test('TestPlanViewRoundCounterAndLimit', async () => {
  const { ctx } = await mount({ round: 6 });
  assert.match(text(ctx.root), /다듬기 6\/6/);
  const again = btn(ctx.root, '다시 다듬기');
  assert.ok(again && dis(again), 'no round beyond the limit');
  assert.match(text(ctx.root), /더 다듬을 수 없습니다/);
  assert.ok(btn(ctx.root, '승인') && !dis(btn(ctx.root, '승인')), 'approving is still possible');
});

test('TestPlanViewLeaveGuardWhenUnsavedEdits', async () => {
  const { ctx } = await mount();
  assert.equal(ctx.guard && ctx.guard(), false, 'a fresh screen holds nothing');
  setField(ctx.root, 'pv-item-i1-title', '바꾼 제목');
  assert.equal(ctx.guard(), true, 'an unsaved edit guards the screen');
  setField(ctx.root, 'pv-item-i1-title', '핸들러'); // back to the saved value
  assert.equal(ctx.guard(), false, 'no difference, no guard');
  ctx.leave();
  assert.equal(ctx.guard, null);
});

test('TestPlanViewApproveWaitsForUnsavedEdits', async () => {
  const { ctx } = await mount();
  setField(ctx.root, 'pv-item-i1-title', '바꾼 제목');
  const approve = btn(ctx.root, '승인');
  assert.ok(dis(approve), 'approving a document that differs from the screen would approve something else');
  assert.match(text(ctx.root), /먼저 저장/);
});

test('TestPlanViewDraftingStateBlocksEditsAndPolls', async () => {
  const { ctx } = await mount({ state: 'drafting' });
  assert.equal(findAll(ctx.root, (e) => e.tagName === 'INPUT' || e.tagName === 'TEXTAREA').length, 0, 'no edit while the AI works');
  assert.equal(btn(ctx.root, '다시 다듬기'), undefined);
  assert.match(text(ctx.root), /초안을 만드는 중/);
  assert.ok(ctx.pollers.length > 0, 'the screen refreshes itself while drafting');
  ctx.leave();
});

test('TestPlanViewErrorsAreShownAndKeepEdits', async () => {
  const { ctx } = await mount(undefined, {
    ['POST /api/v1/plans/' + PID + '/round']: () => { throw apiError(502, 'bad_plan', 'AI 응답이 계획서 형식을 지키지 않았습니다'); },
  });
  setField(ctx.root, 'pv-item-i1-title', '내 제목');
  click(btn(ctx.root, '다시 다듬기'));
  await ctx.settle();
  assert.match(text(ctx.root), /계획서 형식을 지키지 않았습니다/);
  assert.equal(byId(ctx.root, 'pv-item-i1-title').value, '내 제목', 'the person\'s text survives a failed round');
});

test('TestPlanViewDraftFailedAndCancelled', async () => {
  const { ctx } = await mount({ state: 'draft_failed', doc: null });
  assert.match(text(ctx.root), /초안 만들기에 실패/);
  assert.equal(btn(ctx.root, '다시 다듬기'), undefined);
  const c = await mount({ state: 'cancelled' });
  assert.match(text(c.ctx.root), /취소됨/);
  assert.equal(btn(c.ctx.root, '승인'), undefined);
});

// ---- docs/75: the chain ------------------------------------------------------------------------

const sliceRows = (states) => states.map((s, i) => Object.assign({
  id: 's' + (i + 1), title: 'T' + (i + 1), ord: i + 1, depends_on: i ? ['s' + i] : [], est_files: 1, est_lines: 10, large: false,
  state: 'waiting', task_id: 0, pr_iid: 0, attempts: 0,
}, typeof s === 'string' ? { state: s } : s));

test('TestPlanViewStartButtonOnlyWhenApproved', async () => {
  for (const state of ['reviewing', 'running', 'paused', 'done', 'cancelled']) {
    const { ctx } = await mount({ state, approved_hash: 'a'.repeat(64), slices: sliceRows(['waiting', 'waiting']), paused_kind: 'user', paused_reason: 'user' });
    assert.ok(!btn(ctx.root, '시작'), state + ' must not offer 시작');
    ctx.leave();
  }
  const { ctx, state } = await mount({ state: 'approved', approved_hash: 'a'.repeat(64), slices: sliceRows(['waiting', 'waiting']) }, {
    ['POST /api/v1/plans/' + PID + '/start']: () => { state.plan = viewOf({ state: 'running', approved_hash: 'a'.repeat(64), slices: sliceRows(['waiting', 'waiting']) }); return structuredClone(state.plan); },
  });
  assert.ok(btn(ctx.root, '시작'));
  click(btn(ctx.root, '시작'));
  await ctx.settle();
  assert.ok(ctx.posts.some((p) => p.path === '/api/v1/plans/' + PID + '/start'));
  assert.match(text(ctx.root), /실행 중/);
  ctx.leave();
  void state;
});

test('TestPlanViewShowsProgressChips', async () => {
  const { ctx } = await mount({ state: 'running', approved_hash: 'a'.repeat(64), slices: sliceRows([{ state: 'merged', pr_iid: 72, task_id: 150 }, { state: 'submitted', task_id: 160 }, 'waiting']) });
  const chain = byId(ctx.root, 'pv-chain');
  assert.ok(chain);
  assert.equal(text(chain), '1 ✔ 병합됨 #72 · 2 ▶ 작업 중 작업 #160 · 3 · 대기');
  assert.ok(findAll(ctx.root, (e) => e.tagName === 'A' && e.getAttribute('href') === '#/tasks/160').length >= 1);
  assert.ok(btn(ctx.root, '계획서 일시정지'), 'the chain pause says what it pauses (the top bar has its own 일시정지)');
  assert.ok(!btn(ctx.root, '재개'));
  ctx.leave();
});

test('TestPlanViewPausedShowsReasonAndRetrySkipEdit', async () => {
  const slices = sliceRows([{ state: 'merged', pr_iid: 72, task_id: 150, attempts: 1 }, { state: 'failed', task_id: 160, attempts: 1 }, 'waiting']);
  const { ctx } = await mount({ state: 'paused', approved_hash: 'a'.repeat(64), slices, paused_kind: 'failure', paused_reason: 'failed' }, {
    ['POST /api/v1/plans/' + PID + '/slices/s2/retry']: () => viewOf({ state: 'running', slices: sliceRows(['merged', 'waiting', 'waiting']) }),
  });
  assert.match(text(byId(ctx.root, 'pv-paused')), /멈춤 · 조각 실패 \(failed\)/);
  assert.ok(dis(btn(ctx.root, '재개')), 'resume waits for the failed slice to be retried or skipped');
  assert.ok(btn(ctx.root, '수정'));
  assert.ok(btn(ctx.root, '조각 s2 건너뛰기'));
  click(btn(ctx.root, '조각 s2 재시도 (1/3)'));
  await ctx.settle();
  assert.ok(ctx.posts.some((p) => p.path === '/api/v1/plans/' + PID + '/slices/s2/retry'));
});

test('TestPlanViewRetryDisabledAfterThreeAttempts', async () => {
  const { ctx } = await mount({ state: 'paused', approved_hash: 'a'.repeat(64), slices: sliceRows([{ state: 'failed', attempts: 3 }]), paused_kind: 'failure', paused_reason: 'failed' });
  assert.ok(dis(btn(ctx.root, '조각 s1 재시도 (3/3)')));
});

test('TestPlanViewSkipAsksConfirmationWhenDependentsExist', async () => {
  const slices = sliceRows([{ state: 'failed', attempts: 1 }, 'waiting']);
  const { ctx } = await mount({ state: 'paused', approved_hash: 'a'.repeat(64), slices, paused_kind: 'failure', paused_reason: 'failed' }, {
    ['POST /api/v1/plans/' + PID + '/slices/s1/skip']: () => viewOf({ state: 'paused', slices: sliceRows(['skipped', 'skipped']), paused_kind: 'failure' }),
  });
  click(btn(ctx.root, '조각 s1 건너뛰기'));
  await ctx.settle();
  assert.equal(ctx.posts.filter((p) => p.path.endsWith('/skip')).length, 0, 'the first click only asks');
  const second = btn(ctx.root, '이 조각에 의존하는 조각도 함께 건너뛰기');
  assert.ok(second);
  click(second);
  await ctx.settle();
  const post = ctx.posts.find((p) => p.path.endsWith('/skip'));
  assert.deepEqual(post.body, { confirm_dependents: true });
});

test('TestPlanViewSkipWithoutDependentsPostsAtOnce', async () => {
  const { ctx } = await mount({ state: 'paused', approved_hash: 'a'.repeat(64), slices: sliceRows([{ state: 'merged' }, { state: 'failed', attempts: 1 }]), paused_kind: 'failure', paused_reason: 'failed' }, {
    ['POST /api/v1/plans/' + PID + '/slices/s2/skip']: () => viewOf({ state: 'running', slices: sliceRows(['merged', 'skipped']) }),
  });
  click(btn(ctx.root, '조각 s2 건너뛰기'));
  await ctx.settle();
  assert.deepEqual(ctx.posts.find((p) => p.path.endsWith('/skip')).body, { confirm_dependents: false });
});

test('TestPlanViewChainTextsAreTextOnly', async () => {
  const evil = '<img src=x onerror=alert(1)>';
  const { ctx } = await mount({ state: 'paused', approved_hash: 'a'.repeat(64), slices: sliceRows([{ state: 'failed', task_id: 5, attempts: 1 }]), paused_kind: evil, paused_reason: evil });
  for (const e of allElements(ctx.root)) assert.ok(!BAD_TAGS.includes(e.tagName), e.tagName);
  assert.match(text(byId(ctx.root, 'pv-paused')), /^멈춤 · 멈춤/, 'an unknown kind shows the fixed word');
});

test('TestPlanViewPollsWhileRunningAndStopsWhenPaused', async () => {
  let calls = 0;
  const running = () => viewOf({ state: 'running', approved_hash: 'a'.repeat(64), slices: sliceRows(['submitted', 'waiting']) });
  const paused = () => viewOf({ state: 'paused', approved_hash: 'a'.repeat(64), slices: sliceRows(['failed', 'waiting']), paused_kind: 'failure', paused_reason: 'failed' });
  const ctx = fakeCtx({ ['/api/v1/plans/' + PID]: () => (calls++ === 0 ? running() : paused()) }, { params: [PID] });
  await V.planDocView(ctx);
  assert.deepEqual(ctx.pollMs, [5000], 'a running chain refreshes itself every 5 s');
  await ctx.settle(); // the poll's first read finds the chain paused and redraws
  assert.match(text(ctx.root), /멈춤 · 조각 실패/);
  assert.equal(ctx.pollers[0].state, 'stopped', 'no polling once the chain is not running');
});

test('TestPlanViewDoesNotPollWhenNotRunning', async () => {
  for (const state of ['approved', 'paused', 'done', 'reviewing']) {
    const { ctx } = await mount({ state, approved_hash: 'a'.repeat(64), slices: sliceRows(['waiting']), paused_kind: 'user' });
    assert.deepEqual(ctx.pollMs, [], state);
    ctx.leave();
  }
});

test('TestPlanViewEditFormUsesTheSharedFormStyle', async () => {
  const { ctx } = await mount();
  const root = findAll(ctx.root, (e) => e.className.split(/\s+/).includes('canvas'))[0];
  assert.ok(root && root.className.split(/\s+/).includes('form'), 'the plan document screen carries the form class');
});

test('TestPlanViewFoldsALongOutOfScopeList', async () => {
  const d = docOf();
  d.out_of_scope = Array.from({ length: 9 }, (_, i) => '하지 않을 일 ' + (i + 1));
  const { ctx } = await mount({ state: 'approved', approved_hash: 'a'.repeat(64), slices: sliceRows(['waiting', 'waiting']), doc: d });
  const det = findAll(ctx.root, (e) => e.tagName === 'DETAILS').find((e) => /9개 보기/.test(text(e)));
  assert.ok(det, 'nine items are folded behind a summary that says how many');
  const short = docOf(); // one item stays open
  const m2 = await mount({ state: 'approved', approved_hash: 'a'.repeat(64), slices: sliceRows(['waiting']), doc: short });
  assert.ok(!findAll(m2.ctx.root, (e) => e.tagName === 'DETAILS').some((e) => /개 보기/.test(text(e))));
});

// ---- docs/77: who made it, who may do what, sharing ---------------------------------------------------------------
const shared = (role, over) => Object.assign({ owner: 'session:home-passkey', my_role: role, shares: undefined }, over || {});
const barLabels = (root) => {
  const bar = findAll(root, (e) => e.tagName === 'DIV' && (e.getAttribute('class') || '').includes('ui-actions') && findAll(e, (x) => x.tagName === 'BUTTON').length > 0)[0];
  return bar ? Array.from(bar.children || []).map((c) => text(c)) : [];
};

test('TestPlanViewOwnerButtonOrderPutsApproveFirstAndCancelAtTheEnd', async () => {
  const { ctx } = await mount(shared('owner'));
  assert.deepEqual(barLabels(ctx.root), ['승인', '저장', '다시 다듬기', '계획서 취소'], 'the main action first, the destructive one last');
  assert.ok((btn(ctx.root, '계획서 취소').getAttribute('class') || '').includes('ui-danger'), 'cancel is pushed to the far end');
  assert.ok(findAll(ctx.root, (e) => e.tagName === 'A' && text(e) === '← 계획서 목록').length === 1, 'the way back is still there');
});

test('TestPlanViewShowsTheCreatorAndTheCallersRole', async () => {
  for (const [role, want] of [['owner', /만든 사람 home-passkey · 내 계획서/], ['editor', /만든 사람 home-passkey · 공유받음 \(수정 가능\)/], ['viewer', /만든 사람 home-passkey · 공유받음 \(조회만\)/]]) {
    const { ctx } = await mount(shared(role));
    assert.match(text(ctx.root), want, role);
  }
});

test('TestPlanViewViewerSeesTheDocumentButHasNoControls', async () => {
  const { ctx } = await mount(shared('viewer'));
  assert.match(text(ctx.root), /헬스체크를 추가한다/);
  assert.match(text(ctx.root), /핸들러/);
  assert.equal(byId(ctx.root, 'pv-item-i1-title'), undefined, 'no edit field for a viewer');
  assert.equal(byId(ctx.root, 'pv-note'), undefined);
  for (const label of ['저장', '다시 다듬기', '승인', '계획서 취소']) assert.equal(btn(ctx.root, label), undefined, label);
  assert.match(text(ctx.root), /조회 권한/);
  assert.ok(btn(ctx.root, '최종 문장 보기'), 'reading the final sentence stays possible');
});

test('TestPlanViewEditorEditsAndRefinesButCannotDecide', async () => {
  const { ctx, state } = await mount(shared('editor'), { ['PUT /api/v1/plans/' + PID + '/doc']: () => structuredClone(state.plan) });
  assert.ok(byId(ctx.root, 'pv-item-i1-title'), 'the editor gets the edit fields');
  assert.deepEqual(barLabels(ctx.root), ['저장', '다시 다듬기']);
  assert.equal(byId(ctx.root, 'pv-share'), undefined, 'only the owner manages sharing');
  setField(ctx.root, 'pv-slice-s2-instruction', 'update the docs and the readme');
  click(btn(ctx.root, '저장'));
  await ctx.settle();
  assert.equal(ctx.puts.length, 1);
});

test('TestPlanViewNonOwnerHasNoChainControls', async () => {
  const slices = [{ id: 's1', title: 'a', ord: 1, depends_on: [], state: 'failed', task_id: 7, pr_iid: 0, attempts: 1, est_files: 1, est_lines: 1, large: false }];
  for (const state of ['approved', 'running', 'paused']) {
    const { ctx } = await mount(shared('editor', { state, approved_hash: 'a'.repeat(64), slices, paused_reason: 'cancelled', paused_kind: 'failure' }));
    for (const label of ['시작', '승인 해제', '계획서 일시정지', '재개', '수정', '계획서 취소', '조각 s1 재시도 (1/3)', '조각 s1 건너뛰기']) {
      assert.equal(btn(ctx.root, label), undefined, state + ': ' + label);
    }
    assert.ok(findAll(ctx.root, (e) => e.tagName === 'A' && text(e) === '← 계획서 목록').length === 1);
    ctx.leave();
  }
});

test('TestPlanViewOwnerSharesRemovesAndChangesRoles', async () => {
  const withShares = shared('owner', { shares: [{ principal: 'session:mac-passkey', role: 'viewer', granted_by: 'session:home-passkey', at: '2026-12-15T01:00:00Z' }] });
  const calls = [];
  const { ctx, state } = await mount(withShares, {
    ['/api/v1/plans/' + PID + '/shares']: () => ({ shares: state.plan.shares || [], candidates: [{ principal: 'session:mac-passkey', label: 'Mac' }, { principal: 'session:third', label: 'Third' }] }),
    ['PUT /api/v1/plans/' + PID + '/shares']: (body) => { calls.push(['put', body]); state.plan = viewOf(Object.assign({}, withShares, { shares: [{ principal: body.principal, role: body.role, granted_by: 'session:home-passkey', at: '2026-12-15T01:01:00Z' }] })); return structuredClone(state.plan); },
    ['POST /api/v1/plans/' + PID + '/shares/remove']: (body) => { calls.push(['remove', body]); state.plan = viewOf(Object.assign({}, withShares, { shares: undefined })); return structuredClone(state.plan); },
  });
  assert.ok(byId(ctx.root, 'pv-share'), 'the owner has a share panel');
  assert.match(text(byId(ctx.root, 'pv-share')), /mac-passkey/);
  assert.match(text(byId(ctx.root, 'pv-share')), /조회만/);
  // add a new account as an editor
  const det = findAll(ctx.root, (e) => e.tagName === 'DETAILS' && e.getAttribute('id') === 'pv-share')[0];
  fire(det, 'toggle');
  await ctx.settle();
  setField(ctx.root, 'pv-share-who', 'session:third');
  setField(ctx.root, 'pv-share-role', 'editor');
  click(btn(ctx.root, '공유'));
  await ctx.settle();
  assert.deepEqual(calls.shift(), ['put', { principal: 'session:third', role: 'editor' }]);
  // change an existing share's role
  setField(ctx.root, 'pv-share-role-0', 'viewer');
  await ctx.settle();
  assert.deepEqual(calls.shift(), ['put', { principal: 'session:third', role: 'viewer' }]);
  // remove it
  click(btn(ctx.root, '해제'));
  await ctx.settle();
  assert.deepEqual(calls.shift(), ['remove', { principal: 'session:third' }]);
});

test('TestPlanViewShareTextIsHostileSafe', async () => {
  const evil = 'session:<img src=x onerror=alert(1)>';
  const { ctx } = await mount(shared('owner', { owner: evil, shares: [{ principal: evil, role: 'viewer', granted_by: evil, at: '' }] }));
  for (const e of allElements(ctx.root)) assert.ok(!BAD_TAGS.includes(e.tagName), e.tagName);
});

test('TestPlanViewApproverDecidesButCannotCancelOrShare', async () => {
  const { ctx } = await mount(shared('approver'));
  assert.match(text(ctx.root), /만든 사람 home-passkey · 공유받음 \(승인 가능\)/);
  assert.deepEqual(barLabels(ctx.root), ['승인', '저장', '다시 다듬기'], 'the approver approves, saves and refines; there is no cancel');
  assert.equal(byId(ctx.root, 'pv-share'), undefined, 'only the owner manages sharing');
  const slices = [{ id: 's1', title: 'a', ord: 1, depends_on: [], state: 'failed', task_id: 7, pr_iid: 0, attempts: 1, est_files: 1, est_lines: 1, large: false }];
  const want = { approved: ['시작', '승인 해제'], running: ['계획서 일시정지'], paused: ['재개', '수정', '조각 s1 재시도 (1/3)', '조각 s1 건너뛰기'] };
  for (const state of Object.keys(want)) {
    const m = await mount(shared('approver', { state, approved_hash: 'a'.repeat(64), slices, paused_reason: 'cancelled', paused_kind: 'failure' }));
    for (const label of want[state]) assert.ok(btn(m.ctx.root, label), state + ': ' + label);
    assert.equal(btn(m.ctx.root, '계획서 취소'), undefined, state + ': no cancel for an approver');
    m.ctx.leave();
  }
});

test('TestPlanViewShareRolesIncludeApprover', async () => {
  const { ctx } = await mount(shared('owner', { shares: [{ principal: 'session:mac-passkey', role: 'approver', granted_by: 'session:home-passkey', at: '' }] }));
  assert.match(text(byId(ctx.root, 'pv-share')), /승인 가능/);
  const opts = findAll(byId(ctx.root, 'pv-share'), (e) => e.tagName === 'OPTION').map((o) => o.getAttribute('value'));
  assert.ok(opts.includes('approver') && opts.includes('editor') && opts.includes('viewer'), opts.join(','));
});

test('TestPlanViewStopsPollingWhenThePauseButtonMovesTheChain', async () => {
  let paused = false;
  const running = () => viewOf({ state: 'running', approved_hash: 'a'.repeat(64), slices: sliceRows(['submitted', 'waiting']) });
  const pausedView = () => viewOf({ state: 'paused', approved_hash: 'a'.repeat(64), slices: sliceRows(['submitted', 'waiting']), paused_kind: 'user', paused_reason: 'user' });
  const ctx = fakeCtx({
    ['/api/v1/plans/' + PID]: () => (paused ? pausedView() : running()),
    ['POST /api/v1/plans/' + PID + '/pause']: () => { paused = true; return pausedView(); },
  }, { params: [PID] });
  await V.planDocView(ctx);
  await ctx.settle();
  assert.equal(ctx.pollers[0].state, 'running');
  fire(btn(ctx.root, '계획서 일시정지'), 'click');
  await ctx.settle();
  assert.match(text(ctx.root), /멈춤/);
  assert.ok(ctx.pollers.every((p) => p.state === 'stopped'), 'no polling once the pause button moved the chain');
  ctx.leave();
});

test('TestPlanViewTellsWhatAMergeWaitNeeds', async () => {
  const { ctx } = await mount({ state: 'running', approved_hash: 'a'.repeat(64), slices: sliceRows(['waiting_merge', 'waiting']) });
  assert.match(text(ctx.root), /병합을 기다리는 중[^]*직접 병합/);
  ctx.leave();
  const m = await mount({ state: 'running', approved_hash: 'a'.repeat(64), slices: sliceRows(['submitted', 'waiting']) });
  assert.doesNotMatch(text(m.ctx.root), /직접 병합/);
  m.ctx.leave();
});

test('TestPlanViewSaysWhyAutoMergeDidNotMerge', async () => {
  const cases = {
    cap_reached: /하루 자동 병합 상한/,
    review_warn: /경고/,
    too_large: /너무 커서/,
    review_incomplete: /리뷰가 끝나지 않/,
    approval_history: /승인이 필요했던/,
    not_mergeable: /병합할 수 없는 상태/,
    some_new_code: /사유 코드 some_new_code/,
  };
  for (const [code, want] of Object.entries(cases)) {
    const { ctx } = await mount({ state: 'running', approved_hash: 'a'.repeat(64), slices: sliceRows([{ state: 'waiting_merge', task_id: 5, pr_iid: 7, auto_merge: code }, 'waiting']) });
    assert.match(text(ctx.root), want, code);
    assert.match(text(ctx.root), /직접 병합/, code + ': says what to do');
    ctx.leave();
  }
  // a code that is not a fixed word is never shown; a merged one needs no note; no code keeps the general hint
  for (const code of ['<img src=x onerror=1>', 'Bad Code']) {
    const { ctx } = await mount({ state: 'running', approved_hash: 'a'.repeat(64), slices: sliceRows([{ state: 'waiting_merge', task_id: 5, pr_iid: 7, auto_merge: code }]) });
    assert.doesNotMatch(text(ctx.root), /img|Bad Code|사유 코드/, code);
    ctx.leave();
  }
  const merged = await mount({ state: 'running', approved_hash: 'a'.repeat(64), slices: sliceRows([{ state: 'waiting_merge', task_id: 5, pr_iid: 7, auto_merge: 'merged' }]) });
  assert.doesNotMatch(text(merged.ctx.root), /직접 병합/, 'merged: the chain moves on by itself');
  merged.ctx.leave();
  const none = await mount({ state: 'running', approved_hash: 'a'.repeat(64), slices: sliceRows([{ state: 'waiting_merge', task_id: 5, pr_iid: 7 }]) });
  assert.match(text(none.ctx.root), /병합을 기다리는 중[^]*직접 병합/);
  none.ctx.leave();
});
