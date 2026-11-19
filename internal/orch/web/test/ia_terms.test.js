// ia_terms.test.js: docs/58 phase 1 (용어 통일 + "단계" 블록 삭제).
// (a) a terminology guard over every string literal of the console's own files: the old names removed in
//     phase 1 never come back, and every remaining 원격 / PR / MR is on an allow list with its reason;
// (b) the sidebar stage block is gone (markup, code, CSS, the /api/v1/stages fetch);
// (c) the renamed buttons on real screens: 제공자 삭제, 토큰 삭제, 프로젝트 삭제…, 저장소 연결, and 그룹 보기
//     for a GitHub provider too.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync, readdirSync } from 'node:fs';
import { findAll } from './dom-stub.js';
import { fakeCtx } from './fake-ctx.js';

const fx = (n) => JSON.parse(readFileSync(new URL('./fixtures/' + n, import.meta.url), 'utf8'));
const STATIC = new URL('../static/', import.meta.url);
const read = (rel) => readFileSync(new URL(rel, STATIC), 'utf8');
const FILES = [
  ...readdirSync(STATIC).filter((n) => n.endsWith('.js') || n === 'index.html'),
  ...readdirSync(new URL('views/', STATIC)).filter((n) => n.endsWith('.js')).map((n) => 'views/' + n),
];

// literals: every '…' and "…" string on a line that is not a comment line (a template has no `…` strings
// here); index.html is taken whole (its text and attribute values).
function literals(rel) {
  const src = read(rel);
  if (rel.endsWith('.html')) return src.split('\n').map((line, i) => ({ rel, line: i + 1, s: line }));
  const out = [];
  src.split('\n').forEach((line, i) => {
    const t = line.trim();
    if (t.startsWith('//') || t.startsWith('*') || t.startsWith('/*')) return;
    for (const m of line.matchAll(/'((?:[^'\\]|\\.)*)'|"((?:[^"\\]|\\.)*)"/g)) out.push({ rel, line: i + 1, s: m[1] !== undefined ? m[1] : m[2] });
  });
  return out;
}
const ALL = FILES.flatMap(literals);

test('TestIATermsOldNamesNeverComeBack', () => {
  assert.ok(FILES.length > 20 && ALL.length > 1000, 'the scan sees the console files');
  // exact old visible strings removed in phase 1
  const exact = ['삭제', '삭제…', '소유자 보기', '이 제공자의 소유자 보기', '원격 연결', '원격 연결 · 복제', '원격', '단계', '단계 메뉴', '작업 단계',
    '소유자 · ', '소유자 찾기', '찾는 소유자가 없습니다', '고를 수 있는 소유자가 없습니다', '원격을 연결하는 중', '원격을 연결하지 못했습니다',
    '원격 저장소 지우기…', '원격 저장소 다시 지우기…', '원격 저장소까지 지우기'];
  // the one exception: the data-target key '원격' of the deletion target list (an attribute value, never shown)
  const hits = ALL.filter((x) => exact.includes(x.s) && !(x.rel === 'views/delete.js' && x.s === '원격' && allowed(ALLOW_WONGYEOK, x)));
  assert.deepEqual(hits, [], 'an old name is back');
  // words that never appear in a visible string any more
  for (const word of ['소유자', 'MR/PR', '원격 저장소 경로']) assert.deepEqual(ALL.filter((x) => x.s.includes(word)), [], word);
});

// Every remaining literal with 원격, and why it stays (docs/35 "콘솔 개선 1단계" lists the same).
const ALLOW_WONGYEOK = [
  // server-mirrored text: compared byte for byte with the Go server's preview lines (TestConstantsAgreeWithWeb)
  ['views/providers.js', '이 원격으로 올라갈 수 있습니다', 'PREVIEW_ATTACH_PUSH_WARN = the server attach preview line'],
  ['views/providers.js', '[중요] 원격 저장소 ', 'PREVIEW_DEL_REMOTE_MARK = a mark of the server delete preview'],
  ['views/providers.js', '원격 삭제가 끝나면 이 서버의 복제본 폴더(', 'PREVIEW_DEL_ALSO_MARK = a mark of the server delete preview'],
  ['views/delete.js', '원격 저장소는 지워지지 않고 그대로 남습니다', 'DEL_LINES.rp2 = the signed server line'],
  ['views/delete.js', "먼저 원격 저장소 '{remote}'", 'DEL_LINES.rpDetach = the signed server line'],
  ['views/delete.js', '원격에 올라가지 않은 커밋과 저장하지 않은 변경', 'DEL_LINES.rp3 = the signed server line'],
  ['views/delete.js', "[중요] 원격 저장소 '{remote}'를 제공자에서 삭제합니다", 'DEL_LINES.dr1 = the signed server line'],
  ['views/delete.js', '원격 삭제가 끝나면 이 서버의 복제본 폴더({path})', 'DEL_LINES.drAlso1 = the signed server line'],
  ['views/delete.js', '[중요] 원격이 지워지면', 'DEL_LINES.drAlso2 = the signed server line'],
  ['views/delete.js', '원격 삭제가 끝나면 프로젝트 등록도', 'DEL_LINES.drAlso3 = the signed server line'],
  ['views/approvals.js', '작업 브랜치를 원격 저장소로 push', 'mirrors the server grant meaning (api/grant.go) shown on the same signing screen'],
  // 원격 = the --git-remote-for server setting (a configured connection, not the repository)
  ['views/providers.js', '서버 설정(--git-remote-for)의 원격이 우선', '--git-remote-for setting'],
  ['views/providers.js', '서버 설정(--git-remote-for)에 원격이 이미 정해져', '--git-remote-for setting'],
  ['views/projects.js', '서버 설정에 원격이 정해진 프로젝트', '--git-remote-for setting'],
  ['views/delete.js', '서버 설정(--git-remote-for)에 정해진 원격', '--git-remote-for setting (also DEL_LINES.rpStatic)'],
  // 원격 = the registration state "no repository connected" (the signed DEL_LINES.drKeep says '원격 없음')
  ['views/delete.js', '원격 없음', "the registration state named by the signed line DEL_LINES.drKeep"],
  // not visible: data-target keys of the deletion target list (attribute values, hooks)
  ['views/delete.js', '원격 키', 'data-target key, not shown'],
  ['views/delete.js', '원격', 'data-target key, not shown'],
];
const ALLOW_PRMR = [
  ['views/projects.js', 'PR 만들기', 'SWITCH_LABELS.pr = the Go switchLabels name of the switch (pinned by TestConstantsAgreeWithWeb)'],
  ['views/task.js', 'PR 만들기', 'names the switch (MR_SWITCH_TEXT)'],
  ['views/task.js', 'GitHub에서 병합 요청(PR)', 'provider-specific link label'],
  ['views/task.js', 'GitLab에서 병합 요청(MR)', 'provider-specific link label'],
  ['views/approvals.js', '초안 PR 만들기', 'mirrors the server grant meaning (api/grant.go draft_pr)'],
];

// a fragment of 3 characters or fewer must be the whole literal (e.g. 'PR '), a longer one is found inside it
const hit = (s, frag) => (frag.length <= 3 ? s === frag : s.includes(frag));
const allowed = (list, x) => list.some(([rel, frag]) => x.rel === rel && hit(x.s, frag));

test('TestIATermsEveryRemaining원격IsAllowed', () => {
  const left = ALL.filter((x) => x.s.includes('원격') && !allowed(ALLOW_WONGYEOK, x));
  assert.deepEqual(left, [], '원격 for the repository: say 저장소 (docs/58), or add it to the allow list with a reason');
  // every allow entry is still used (no stale exceptions)
  for (const [rel, frag] of ALLOW_WONGYEOK) assert.ok(ALL.some((x) => x.rel === rel && hit(x.s, frag) && x.s.includes('원격')), rel + ': ' + frag);
});

test('TestIATermsEveryRemainingPRorMRIsAllowed', () => {
  const left = ALL.filter((x) => /(^|[^A-Za-z_])(PR|MR)([^A-Za-z_]|$)/.test(x.s) && !allowed(ALLOW_PRMR, x));
  assert.deepEqual(left, [], 'provider-neutral sentences say 병합 요청; PR/MR only next to the provider or as the switch name');
  for (const [rel, frag] of ALLOW_PRMR) assert.ok(ALL.some((x) => x.rel === rel && hit(x.s, frag)), rel + ': ' + frag);
});

// ---- (b) the stage block is gone ----------------------------------------------------------------

test('TestIAStageBlockGone', async () => {
  const html = read('index.html');
  assert.ok(!html.includes('stagenav') && !html.includes('단계 메뉴') && !html.includes('rail-sep'), 'no stage nav in the shell');
  assert.ok(html.includes('<div class="rail-foot">Tailscale 안에서만 접속됩니다</div>'), 'the footer stays');
  const css = read('style.css');
  assert.ok(!/stagenav|\.stg\b|\.stg-|a\.stg/.test(css), 'no stage CSS');
  for (const rel of FILES) {
    const s = read(rel);
    assert.ok(!s.includes('stagenav') && !s.includes('renderStageMenu') && !s.includes('stg-'), rel);
  }
  assert.ok(!read('app.js').includes('/api/v1/stages'), 'the overview no longer reads the stages');
  const R = await import('../static/render.js');
  assert.equal(R.renderStageMenu, undefined);
  assert.equal(R.STAGE_ROUTES, undefined);
});

// ---- (c) the renamed buttons on the screens ------------------------------------------------------

const text = (n) => n.textContent.replace(/\s+/g, ' ').trim();
const buttons = (root) => findAll(root, (e) => e.tagName === 'BUTTON');
const byLabel = (root, label) => buttons(root).filter((b) => text(b).startsWith(label));
const provRow = (root, id) => findAll(root, (e) => e.tagName === 'TR' && findAll(e, (b) => b.getAttribute('data-focus-key') === 'gv-' + id).length > 0)[0];
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
async function until(cond, what) {
  for (let i = 0; i < 200; i++) {
    if (cond()) return;
    await sleep(2);
  }
  assert.fail('timed out waiting for ' + what);
}
const SESSION = { principal: 'phone', kind: 'session', expires: '2026-11-10T00:00:00Z' };

test('TestIAProviderRowsSay그룹보기And제공자삭제', async () => {
  const V = await import('../static/views/providers.js');
  const ctx = fakeCtx({ '/api/v1/providers': fx('providers-w3e.json'), '/api/v1/settings/tokens': fx('tokens-list.json') }, { session: SESSION });
  V.providersView(ctx);
  await until(() => byLabel(ctx.root, '제공자 추가').length === 1, 'providers');
  for (const id of ['gl', 'gh']) {
    const row = provRow(ctx.root, id);
    assert.equal(byLabel(row, '그룹 보기').length, 1, id + ': 그룹 보기 (GitHub too)');
    assert.equal(byLabel(row, '제공자 삭제').length, 1, id + ': the delete button names the provider');
    assert.ok(!text(row).includes('소유자'), id);
  }
  assert.equal(buttons(ctx.root).filter((b) => /^삭제/.test(text(b))).length, 0, 'no bare 삭제');
  ctx.leave();
});

test('TestIATokenRowsSay토큰삭제', async () => {
  const T = await import('../static/views/tokens.js');
  const ctx = fakeCtx({ '/api/v1/settings/tokens': fx('tokens-list.json') }, { session: SESSION });
  T.tokensView(ctx);
  await until(() => byLabel(ctx.root, '토큰 추가').length === 1, 'tokens');
  assert.ok(byLabel(ctx.root, '토큰 삭제').length >= 1);
  assert.equal(buttons(ctx.root).filter((b) => /^삭제/.test(text(b))).length, 0, 'no bare 삭제');
  ctx.leave();
});

test('TestIAProjectScreenAndRowMenuSay프로젝트삭제And저장소연결', async () => {
  const P = await import('../static/views/projects.js');
  const { openMenu, menuItem } = await import('./menu-helpers.js');
  const ctx = fakeCtx({ '/api/v1/projects/registry': fx('projects-registry.json'), '/api/v1/settings/tokens': fx('tokens-list.json'), '/api/v1/auth/signers': { signers: [] } }, { session: SESSION });
  P.projectsView(ctx);
  await until(() => findAll(ctx.root, (e) => e.tagName === 'A' && e.getAttribute('data-focus-key') === 'add').length > 0, 'projects');
  await ctx.settle();
  // docs/58 phase 4: the row menu holds the deletion only, and the delete item names the project
  assert.ok(menuItem(ctx.root, 'calc', '프로젝트 삭제…'));
  assert.equal(menuItem(ctx.root, 'calc', '저장소 연결'), undefined, '저장소 연결 moved to the project screen');
  const m = openMenu(ctx.root, 'calc');
  const groups = findAll(m, (e) => e.getAttribute('role') === 'group').map((g) => g.getAttribute('aria-label'));
  assert.ok(groups.includes('프로젝트 삭제') && !groups.includes('삭제'), groups.join('|'));
  assert.ok(!text(m).includes('원격'), text(m));
  ctx.leave();
  // calc has no repository: its project screen has 저장소 연결, and the danger zone names the project
  const { mountDetail } = await import('./project-mounts.js');
  const d = await mountDetail(fakeCtx({ '/api/v1/projects/registry': fx('projects-registry.json') }, { session: SESSION }), 'calc');
  const names = findAll(d.root, (e) => e.tagName === 'BUTTON').map((b) => b.textContent.replace(/\s+/g, ' ').trim());
  assert.ok(names.includes('저장소 연결 (calc)'), names.join('|'));
  assert.ok(names.includes('프로젝트 삭제… (calc)') && names.includes('등록 정보만 지우기… (calc)'), names.join('|'));
  assert.ok(!findAll(d.root, (e) => e.tagName === 'BUTTON').some((b) => /^삭제/.test(b.textContent.trim())), 'no bare 삭제');
  d.leave();
});
