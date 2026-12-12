// settings_view.test.js: docs/61 S-D4, the read-only 설정 보기 section of #/server.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { findAll, allElements } from './dom-stub.js';
import { fakeCtx, apiError } from './fake-ctx.js';

const S = await import('../static/views/settings-view.js');
const { opsView } = await import('../static/views/ops.js');
const fx = (n) => JSON.parse(readFileSync(new URL('./fixtures/' + n, import.meta.url), 'utf8'));
// elements are separated by a space (dt/dd and td cells are not glued together), text nodes are not
const tx = (n) => (n.nodeType === 3 ? n.data : ' ' + n.childNodes.map(tx).join('') + ' ');
const text = (n) => tx(n).replace(/\s+/g, ' ').trim();
const FORBIDDEN = ['IMG', 'SCRIPT', 'SVG', 'IFRAME', 'STYLE'];

// golden sample: the contract of GET /api/v1/settings/server
const GOLDEN = {
  policy: {
    features: [
      { id: 'push_branch', enabled: true }, { id: 'draft_pr', enabled: true }, { id: 'ai_review', enabled: true },
      { id: 'pr_commands', enabled: true }, { id: 'pr_revise', enabled: false }, { id: 'base_repair', enabled: true },
      { id: 'auto_revise', enabled: false },
    ],
    ai_reviewers: ['openai', 'claude', 'codex'],
    limits: { agent_timeout_seconds: 600, max_concurrent: 1, max_commits: 50, max_fetch_bytes: 20971520 },
    default_level: 'L0',
    classes: [{ name: 'toy', level: 'L1' }],
    classes_skipped: 0,
    repo_roots: 1,
    hash12: '2a98350fe9c6',
  },
  commands: { review_authors: 2, revise_authors: 1, member_review_min: 30, member_revise_min: 40, list_per_hour: 60 },
  web_urls: { pins: 1 },
  build: { orchd: '555defbc1234+dirty', gate: '0.1.0', broker: '0a1b2c3d4e5f' },
  broker: 'ok',
};
const clone = (o) => structuredClone(o);

async function mount(settings) {
  const routes = { '/api/v1/ops': fx('ops.json') };
  routes[S.SETTINGS_PATH] = typeof settings === 'function' ? settings : settings;
  const ctx = fakeCtx(routes);
  opsView(ctx);
  await ctx.settle();
  return ctx;
}
const card = (root, id) => findAll(root, (e) => e.getAttribute('data-card') === id)[0];
const feature = (root, id) => findAll(root, (e) => e.getAttribute('data-feature') === id)[0];
const clean = (root) => {
  for (const e of allElements(root)) {
    assert.ok(!FORBIDDEN.includes(e.tagName), 'element ' + e.tagName + ' from data');
    assert.equal(e.hasAttribute('style'), false);
    for (const v of e.attrs.values()) assert.doesNotMatch(v, /onerror|<img/);
  }
};

test('TestSettingsViewRendersFourCards', async () => {
  const ctx = await mount(GOLDEN);
  const root = ctx.root;
  const t = text(root);
  assert.match(t, /설정 보기/);
  assert.match(t, /이 화면은 보기 전용입니다\. 변경은 서버의 설정 파일에서 합니다/);
  assert.match(t, /서버를 시작할 때 읽은 값입니다\. 설정 파일을 고쳤다면 서버를 다시 시작해야 화면에 반영됩니다/);
  assert.match(t, /rev-abc123/, 'the existing server page stays');
  for (const id of ['features', 'commands', 'web-urls', 'build']) assert.ok(card(root, id), id);
  // 1: features with badges
  const names = { push_branch: '브랜치 올리기', draft_pr: 'Draft 병합 요청 만들기', ai_review: 'AI 리뷰', pr_commands: '/orch review', pr_revise: '/orch revise 수정 작업', base_repair: '깨진 기준 복구', auto_revise: '실패 자동 수정' };
  for (const [id, name] of Object.entries(names)) assert.match(text(feature(root, id)), new RegExp(name.replace(/[/]/g, '\\/')), id);
  for (const id of ['push_branch', 'draft_pr', 'ai_review', 'pr_commands', 'base_repair']) assert.match(text(feature(root, id)), /켜짐$/, id);
  assert.match(text(feature(root, 'pr_revise')), /꺼짐$/);
  assert.match(text(feature(root, 'auto_revise')), /꺼짐$/);
  const f = text(card(root, 'features'));
  assert.match(f, /OpenAI, Claude, Codex/);
  assert.match(f, /최대 10분/);
  assert.match(f, /동시 1개/);
  assert.match(f, /커밋 최대 50개/);
  assert.match(f, /가져오기 최대 20MB/);
  assert.match(f, /2a98350fe9c6/);
  const hash = findAll(card(root, 'features'), (e) => e.tagName === 'CODE' && text(e) === '2a98350fe9c6');
  assert.equal(hash.length, 1, 'policy hash prefix is a code span');
  const row = findAll(card(root, 'features'), (e) => e.getAttribute('data-class') === 'toy')[0];
  assert.match(text(row), /toy L1/);
  // 2: commands
  const c = text(card(root, 'commands'));
  assert.match(c, /\/orch review/);
  assert.match(c, /\/orch revise <지시>/);
  assert.match(c, /review 허용 사용자 2명/);
  assert.match(c, /revise 허용 사용자 1명/);
  assert.match(c, /review 최소 권한 GitLab 구성원 Developer 30/);
  assert.match(c, /revise 최소 권한 GitLab 구성원 Maintainer 40/);
  assert.match(c, /시간당 60회/);
  // 3: web urls
  const w = card(root, 'web-urls');
  assert.match(text(w), /서버 설정 파일 예비값 1개/);
  const link = findAll(w, (e) => e.tagName === 'A')[0];
  assert.equal(link.getAttribute('href'), '#/connections/providers');
  // 4: build
  const b = card(root, 'build');
  for (const v of ['555defbc1234+dirty', '0.1.0', '0a1b2c3d4e5f']) assert.ok(findAll(b, (e) => e.tagName === 'CODE' && text(e) === v).length === 1, v);
  clean(root);
  ctx.leave();
});

test('TestSettingsViewMemberLevelNames', async () => {
  for (const [n, name] of [[30, 'Developer 30'], [20, 'Reporter 20'], [40, 'Maintainer 40'], [10, 'Guest 10'], [50, 'Owner 50'], [0, '꺼짐']]) {
    const d = clone(GOLDEN);
    d.commands.member_review_min = n;
    const ctx = await mount(d);
    assert.match(text(card(ctx.root, 'commands')), new RegExp('review 최소 권한 ' + (n === 0 ? '' : 'GitLab 구성원 ') + name), String(n));
    ctx.leave();
  }
});

test('TestSettingsViewBadgesOnAndOff', async () => {
  const d = clone(GOLDEN);
  d.policy.features.forEach((x) => { x.enabled = false; });
  d.policy.features[2].enabled = true;
  const ctx = await mount(d);
  const on = findAll(ctx.root, (e) => e.getAttribute('data-state') === 'on');
  const off = findAll(ctx.root, (e) => e.getAttribute('data-state') === 'off');
  assert.equal(on.length, 1);
  assert.equal(off.length, 6);
  assert.match(text(feature(ctx.root, 'ai_review')), /AI 리뷰 켜짐/);
  ctx.leave();
});

test('TestSettingsViewNoBroker', async () => {
  const d = clone(GOLDEN);
  d.commands = null; d.web_urls = null; d.broker = 'unavailable'; d.build.broker = '';
  const ctx = await mount(d);
  const c = text(card(ctx.root, 'commands'));
  assert.match(c, /확인하지 못했습니다/);
  assert.match(c, /\/orch review/, 'the fixed syntax lines stay');
  assert.doesNotMatch(c, /허용 사용자/);
  assert.match(text(card(ctx.root, 'web-urls')), /확인하지 못했습니다/);
  assert.match(text(card(ctx.root, 'build')), /broker 확인하지 못했습니다/);
  assert.match(text(card(ctx.root, 'features')), /켜짐/, 'the policy cards are unaffected');
  assert.match(text(card(ctx.root, 'build')), /555defbc1234/);
  ctx.leave();
});

test('TestSettingsViewOldServerAndFailures', async () => {
  // an older server: 404 (html), or a 200 that is not JSON (bad_response), or a JSON that is not an object
  for (const thrower of [() => { throw apiError(404, 'http_404', 'x'); }, () => { throw apiError(200, 'bad_response', 'x'); }, () => 'html', () => null, () => [1]]) {
    const ctx = await mount(thrower);
    const t = text(ctx.root);
    assert.match(t, /설정 보기/);
    assert.match(t, /이 서버는 설정 보기를 아직 지원하지 않습니다/);
    assert.equal(findAll(ctx.root, (e) => e.hasAttribute('data-card')).length, 0);
    assert.match(t, /rev-abc123/, 'the rest of the page is unchanged');
    ctx.leave();
  }
  // a failed fetch: one error note, the page stays
  for (const [st, code] of [[500, 'internal'], [0, 'network'], [429, 'rate_limited']]) {
    const ctx = await mount(() => { throw apiError(st, code, 'SECRETWORD'); });
    const t = text(ctx.root);
    assert.match(t, /설정 보기를 불러오지 못했습니다/, String(st));
    assert.doesNotMatch(t, /SECRETWORD|아직 지원하지 않습니다/);
    assert.match(t, /rev-abc123/);
    ctx.leave();
  }
});

test('TestSettingsViewHostileStaysText', async () => {
  const H = '<img src=x onerror=alert(1)>‮\u001b[31m\u0000';
  const d = {
    policy: {
      features: [{ id: H, enabled: true }, { id: 'draft_pr', enabled: H }, { id: 'future_thing', enabled: true }, { id: 'x'.repeat(40), enabled: true }, 'str', null],
      ai_reviewers: [H, 'claude', 'mystery_ai', 7, null],
      limits: { agent_timeout_seconds: H, max_concurrent: -3, max_commits: 1e30, max_fetch_bytes: 1.5 },
      default_level: H,
      classes: [{ name: H, level: 'L1' }, { name: 'ok-class', level: H }, { name: 'toy', level: 'L2' }, 5],
      classes_skipped: 3, repo_roots: H, hash12: H,
    },
    commands: { review_authors: H, revise_authors: -1, member_review_min: 35, member_revise_min: 0, list_per_hour: 1e30 },
    web_urls: { pins: H },
    build: { orchd: H, gate: H, broker: H },
    broker: 'ok',
  };
  const ctx = await mount(d);
  const root = ctx.root;
  clean(root);
  const t = text(root);
  assert.doesNotMatch(t, /onerror|<img|undefined|NaN|\[object|Infinity/);
  assert.doesNotMatch(root.textContent, /[‮\u001b\u0000]/);
  // names matching the rule are shown as code, anything else is skipped
  assert.ok(feature(root, 'future_thing'));
  assert.match(text(feature(root, 'future_thing')), /future_thing 켜짐/);
  assert.equal(findAll(root, (e) => e.hasAttribute('data-feature')).length, 2, 'draft_pr + future_thing; the rest skipped');
  assert.match(text(feature(root, 'draft_pr')), /확인하지 못했습니다/, 'a non-boolean enabled is unknown');
  assert.match(text(card(root, 'features')), /Claude, mystery_ai/);
  assert.match(text(card(root, 'features')), /toy L2/);
  assert.match(text(card(root, 'features')), /ok-class 확인하지 못했습니다/);
  assert.match(text(card(root, 'features')), /이름 규칙에 맞지 않아 건너뛴 등급 3개/);
  assert.equal(findAll(card(root, 'features'), (e) => e.hasAttribute('data-class')).length, 2);
  // values out of range or of the wrong type: UNKNOWN, never raw
  const f = text(card(root, 'features'));
  for (const label of ['작업 시간', '동시 작업', '커밋', '가져오기', '기본 등급', '저장소 루트', '정책 해시']) assert.match(f, new RegExp(label + ' 확인하지 못했습니다'), label);
  const c = text(card(root, 'commands'));
  for (const label of ['review 허용 사용자', 'revise 허용 사용자', 'review 최소 권한', '시간당 조회']) assert.match(c, new RegExp(label + ' 확인하지 못했습니다'), label);
  assert.match(c, /revise 최소 권한 꺼짐/);
  assert.match(text(card(root, 'web-urls')), /예비값 확인하지 못했습니다/);
  assert.match(text(card(root, 'build')), /orchd 확인하지 못했습니다 broker 확인하지 못했습니다 gate 확인하지 못했습니다/);
  ctx.leave();
  // wrong container types everywhere
  for (const junk of [{}, { policy: 5, commands: 'x', web_urls: [], build: null, broker: 'ok' }, { policy: { features: 'x', classes: {}, limits: [] }, broker: 7 }]) {
    const c2 = await mount(junk);
    clean(c2.root);
    assert.doesNotMatch(text(c2.root), /undefined|NaN|\[object/);
    c2.leave();
  }
});

test('TestSettingsViewUnitFormats', () => {
  assert.equal(S.formatDuration(45), '45초');
  assert.equal(S.formatDuration(600), '10분');
  assert.equal(S.formatDuration(3600), '1시간');
  assert.equal(S.formatDuration(90), '1분 30초');
  assert.equal(S.formatBytes(20971520), '20MB');
  assert.equal(S.formatBytes(1572864), '1.5MB');
  assert.equal(S.formatBytes(1073741824), '1GB');
});

test('TestSettingsViewOnlyGetRequests', async () => {
  const ctx = await mount(GOLDEN);
  ctx.pollers[0].pause(); ctx.pollers[0].resume();
  await ctx.settle();
  assert.deepEqual(ctx.posts, [], 'no write request');
  assert.equal(ctx.calls.filter((p) => p === S.SETTINGS_PATH).length, 1, 'fetched once per visit, not on the poll tick');
  ctx.leave();
  const src = readFileSync(new URL('../static/views/settings-view.js', import.meta.url), 'utf8');
  assert.doesNotMatch(src, /\.post\(|fetch\(|XMLHttpRequest|innerHTML|localStorage|sessionStorage|setAttribute\('style|\.style\./);
  assert.match(src, /get\(SETTINGS_PATH\)/);
});

test('TestSettingsViewSurvivesRepaint', async () => {
  let n = 0;
  const ctx = fakeCtx({ '/api/v1/ops': () => { n++; return { ...fx('ops.json'), build: 'rev-' + n }; }, [S.SETTINGS_PATH]: GOLDEN });
  opsView(ctx);
  await ctx.settle();
  ctx.pollers[0].pause(); ctx.pollers[0].resume();
  await ctx.settle();
  assert.match(text(ctx.root), /rev-2/, 'the page repainted');
  assert.ok(card(ctx.root, 'features'), 'the section is still there after a repaint');
  assert.equal(findAll(ctx.root, (e) => e.getAttribute('data-card') === 'features').length, 1);
  ctx.leave();
});

test('TestSettingsViewGlossaryAndCss', () => {
  const src = readFileSync(new URL('../static/views/settings-view.js', import.meta.url), 'utf8');
  const lits = [...src.matchAll(/'((?:[^'\\]|\\.)*)'/g)].map((m) => m[1]).filter((s) => /[가-힣]/.test(s));
  assert.ok(lits.length > 20);
  for (const s of lits) {
    assert.doesNotMatch(s, /원격|소유자|단계/, s);
    assert.doesNotMatch(s, /(^|[^A-Za-z_])(PR|MR)([^A-Za-z_]|$)/, s);
  }
  assert.match(lits.join('\n'), /병합 요청/);
  assert.match(lits.join('\n'), /저장소 등급/);
  const css = readFileSync(new URL('../static/style.css', import.meta.url), 'utf8');
  const a = css.indexOf('/* ---- docs/61 settings view ---- */');
  const b = css.indexOf('/* ---- end docs/61 settings view ---- */');
  assert.ok(a > 0 && b > a, 'the marked block');
  const rest = css.slice(b + '/* ---- end docs/61 settings view ---- */'.length).trim();
  assert.ok(rest === '' || rest.startsWith('/* ---- docs/62 chat drawer ---- */'), 'the block ends the file, or only the docs/62 block follows');
  const block = css.slice(a, b);
  assert.doesNotMatch(block, /#[0-9a-fA-F]{3,8}\b|rgba?\(/, 'tokens only, no raw colors');
  assert.match(block, /@media \(max-width: 760px\)/);
  assert.match(block, /prefers-reduced-motion/);
  assert.doesNotMatch(src, /style=|\.style\b/);
});
