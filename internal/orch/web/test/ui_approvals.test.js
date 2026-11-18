// ui_approvals.test.js: docs/51 phase 4 (impl/ui-approvals): the approvals
// list and signing screen, overview, server status, diff, login and repair on
// the shared ui- layout, the shell's status row, and the route-change fade.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { installDocument, findAll, allElements, Text } from './dom-stub.js';
import { fakeCtx } from './fake-ctx.js';

installDocument();
const src = (n) => readFileSync(new URL('../static/' + n, import.meta.url), 'utf8');
const fx = (n) => JSON.parse(readFileSync(new URL('./fixtures/' + n, import.meta.url), 'utf8'));
const A = await import('../static/views/approvals.js');
const { renderOps, opsView } = await import('../static/views/ops.js');
const { renderDiff } = await import('../static/views/diff.js');
const { renderOverview, el } = await import('../static/render.js');
const { startRouteFade, replaceContent, ROUTE_FADE_CLASS } = await import('../static/shell.js');

const CSS = src('style.css');
// the phase 4 block only: from its marker to the next `/* ---- phase` marker (a later phase's
// block is appended after it) or the end of the file
const P4_START = CSS.indexOf('/* ---- phase 4: approvals, overview, ops, diff, login, shell ---- */');
const P4_NEXT = CSS.indexOf('/* ---- phase ', P4_START + 1);
const P4 = CSS.slice(P4_START, P4_NEXT === -1 ? undefined : P4_NEXT);
const cls = (e) => (e.getAttribute('class') || '').split(/\s+/).filter(Boolean);
const byCls = (root, c) => findAll(root, (e) => cls(e).includes(c));
const text = (n) => n.textContent;
const H = '<img src=x onerror=alert(1)> \u001b[31m‮evil';
const noMarkup = (root) => {
  for (const e of allElements(root)) assert.ok(!['IMG', 'SCRIPT', 'SVG', 'IFRAME', 'STYLE', 'DIALOG'].includes(e.tagName), 'element ' + e.tagName);
};

function listOf(items, details) {
  const m = new Map();
  items.forEach((a, i) => m.set(A.keyOf(a), details[i]));
  return A.renderApprovals(items, m);
}

test('TestApprovalCardStructure', () => {
  const d = fx('approval.json');
  const item = fx('approvals.json')[0];
  const root = listOf([item], [{ detail: d }]);
  // page head instead of a bare h1 + lead
  const head = byCls(root, 'ui-page-head')[0];
  assert.ok(head && findAll(head, (e) => e.tagName === 'H1').length === 1);
  const card = byCls(root, 'appr')[0];
  assert.ok(cls(card).includes('ui-panel'), 'each approval is a ui-panel');
  assert.equal(card.tagName, 'ARTICLE');
  const [cardHead, body] = card.children;
  assert.ok(cls(cardHead).includes('ui-appr-head'));
  assert.equal(text(cardHead.children[0]), '승인 #9 · 작업 #38');
  assert.ok(cls(cardHead.children[1]).includes('prot'), 'kind tag on the head line');
  assert.ok(cls(body).includes('ui-appr-body'), 'one body with one gap rule');
  // the blocks, in order: question + meaning, facts, files, diff preview, actions
  const kinds = body.children.map((c) => cls(c).find((x) => x.startsWith('ui-')) || cls(c)[0]);
  assert.deepEqual(kinds, ['ui-appr-ask', 'ui-kv', 'ui-filelist', 'ui-appr-snippet', 'ui-actions']);
  // the repository and the whole diff hash are code, wrapping only inside their box
  const kv = body.children[1];
  const dts = findAll(kv, (e) => e.tagName === 'DT').map(text);
  assert.deepEqual(dts, ['저장소', 'diff 해시']);
  const codes = findAll(kv, (e) => cls(e).includes('ui-code-wrap')).map(text);
  assert.deepEqual(codes, ['/srv/repos/proj', d.hash], 'the full 64-hex hash, not a shortened one');
  // the file list: one li per protected file, each a whole monospace path
  const files = body.children[2];
  assert.ok(cls(files).includes('ui-filelist'));
  assert.deepEqual(files.children.map(text), d.protected_files);
  for (const li of files.children) assert.ok(cls(li).includes('ui-code-wrap') && cls(li).includes('mono'), 'li ' + text(li));
  // the preview keeps its caption; the open button sits in the action row
  assert.ok(byCls(body.children[3], 'ui-appr-caption').some((p) => /처음 12줄만 보입니다/.test(text(p))));
  const open = findAll(body.children[4], (e) => e.tagName === 'A')[0];
  assert.equal(open.getAttribute('href'), '#/approvals/9');
  assert.equal(open.getAttribute('data-focus-key'), 'open-9');
  assert.match(text(open), /열어서 읽고 서명/);
});

test('TestApprovalCardHostileTextStaysText', () => {
  const d = { ...fx('approval.json'), meaning: H, repo: H, protected_files: [H, 'a‮b'], hash: H };
  const item = { id: 9, task_id: 38, kind: H, hash: H, head: 'y', status: 'pending' };
  const root = listOf([item], [{ detail: d }]);
  noMarkup(root);
  assert.ok(text(root).includes('<img src=x onerror=alert(1)>'), 'shown literally');
  assert.doesNotMatch(text(root), /[\u001b‮]/, 'controls neutralised');
  // file names are one text node each
  for (const li of byCls(root, 'ui-filelist')[0].children) {
    assert.equal(li.childNodes.length, 1);
    assert.ok(li.childNodes[0] instanceof Text);
  }
  // a hash that is not 64 hex is never shown as the diff hash
  assert.ok(!findAll(root, (e) => e.tagName === 'DT').some((dt) => text(dt) === 'diff 해시'));
  for (const e of allElements(root)) for (const v of e.attrs.values()) assert.doesNotMatch(v, /onerror|<img/);
});

test('TestSigningScreenCodeAndInlineSign', () => {
  const d = fx('approval.json');
  let clicks = 0;
  const h = {
    checkbox: el('input', { type: 'checkbox', id: 'confirm-read', 'data-focus-key': 'read' }),
    signBtn: el('button', { type: 'button', class: 'btn primary', 'data-focus-key': 'sign', disabled: true, on: { click: () => { clicks++; } } }, '패스키로 서명하고 승인'),
  };
  const st = { detail: d, analysis: A.analyze(d), problem: null, digestChecked: true, signer: { id: 'phone' }, signerNote: null, read: false, busy: false, done: false, msg: null, action: '' };
  const root = A.renderApproval(st, h);
  noMarkup(root);
  assert.ok(cls(root).includes('ui-split'));
  // the facts: a ui-kv whose ids and hash are code that wraps inside its box
  const kv = byCls(root, 'ui-kv')[0];
  const rows = {};
  const kids = kv.children;
  for (let i = 0; i < kids.length; i += 2) rows[text(kids[i])] = kids[i + 1];
  for (const k of ['저장소', '저장소 ID', 'base', 'head', 'diff 해시']) {
    assert.ok(byCls(rows[k], 'ui-code-wrap').length === 1, k + ' is ui-code-wrap');
  }
  assert.equal(text(rows['diff 해시']), d.hash);
  assert.equal(text(rows.base), d.base.slice(0, 12));
  // the digest is shown whole (and short), the whole one wrapping in its own box
  const full = byCls(root, 'full')[0];
  assert.ok(cls(full).includes('ui-code-wrap'));
  assert.equal(text(full), d.digest);
  assert.ok(text(root).includes(d.digest.slice(0, 16) + '…'));
  // the message stays the only <pre>, class "msg" exactly
  const pre = findAll(root, (e) => e.tagName === 'PRE');
  assert.equal(pre.length, 1);
  assert.equal(pre[0].getAttribute('class'), 'msg');
  // the signing step is inline: the confirm box holds the checkbox and the same button, no dialog
  const confirm = byCls(root, 'confirm')[0];
  assert.ok(confirm.contains(h.checkbox) && confirm.contains(h.signBtn));
  assert.equal(byCls(root, 'ui-dialog').length, 0);
  assert.ok(h.signBtn.hasAttribute('disabled'), 'unchanged: disabled until the screen enables it');
  for (const f of h.signBtn.listeners.click) f();
  assert.equal(clicks, 1, 'the same click handler');
  assert.ok(text(root).includes(A.NOT_RECOMPUTED));
  // protected files in the aside use the same list
  assert.deepEqual(byCls(root, 'ui-filelist')[0].children.map(text), d.protected_files);
});

test('TestOverviewAndOpsCardGrid', () => {
  const ov = renderOverview({ total: 3, by_state: { done: 3 }, pending_approvals: 0, todo: [] });
  assert.ok(cls(ov).includes('ws') && cls(ov).includes('ui-split'), 'two cards, 16px apart, stacking when narrow');
  // docs/58 phase 2: the overview is the lower part of the home; the home has the page head (home.test.js)
  assert.equal(byCls(ov, 'ui-page-head').length, 0);
  assert.ok(byCls(ov, 'lead')[0] && cls(byCls(ov, 'lead')[0]).includes('ui-sub'));
  const aside = findAll(ov, (e) => e.tagName === 'ASIDE')[0];
  assert.ok(cls(aside.children[0]).includes('ui-section'), 'the aside title sits on the section rhythm');
  const ops = renderOps(fx('ops.json'));
  assert.ok(cls(ops).includes('ui-split'));
  assert.equal(byCls(ops, 'ui-page-head').length, 1);
  assert.ok(byCls(ops, 'ui-section').length >= 3);
  assert.equal(byCls(ops, 'sec').length, 0, 'every old .sec is a ui-section now');
  for (const dl of findAll(ops, (e) => e.tagName === 'DL')) assert.ok(cls(dl).includes('ui-kv'));
  // CSS: the split grid gap is 16, and both cards stack at the shared 1000px rule
  assert.match(CSS, /\.ws\.ui-split \{ gap: var\(--sp-4\); \}/);
  assert.match(CSS, /@media \(max-width: 1000px\) \{ \.ws \{ grid-template-columns: minmax\(0, 1fr\); \} \}/);
  assert.match(P4, /\.tbranch \{ gap: var\(--sp-4\);/);
});

test('TestOpsQuotaBarIsTheSharedComponentAndSlides', async (t) => {
  const bar = (root) => findAll(root, (e) => cls(e).includes('bar-f'))[0];
  const calm = renderOps(fx('ops.json'));
  const f = bar(calm);
  assert.ok(cls(f).includes('ui-fill'), 'the phase 1 progressBar fill');
  assert.equal(f.getAttribute('data-bar-key'), 'quota-gigabytes');
  assert.equal(f.parentNode.getAttribute('aria-hidden'), 'true');
  assert.ok(cls(f.parentNode).includes('bar-t'));
  const warn = bar(renderOps(fx('ops-quota-warn.json')));
  assert.ok(cls(warn).includes('warn'));
  // live update: a changed quota is painted from its old width, then moved to the new one
  let ops = fx('ops.json');
  const ctx = fakeCtx({ '/api/v1/ops': () => structuredClone(ops) });
  t.after(() => ctx.leave()); // a failed assertion must not leave the poll running
  opsView(ctx);
  assert.equal(byCls(ctx.root, 'ui-skel-group').length, 1, 'skeleton until the first answer');
  await ctx.settle();
  assert.equal(bar(ctx.root).style.width, '70%');
  ops = structuredClone(ops);
  ops.cloud.quota.gigabytes.in_use = 240; // 240 + 30 reserved of 300
  ctx.pollers[0].pause(); ctx.pollers[0].resume();
  await ctx.settle();
  const moved = bar(ctx.root);
  assert.equal(moved.style.width, '90%', 'ends at the new width (holdBars.play ran after mounting)');
  assert.match(src('views/ops.js'), /holdBars\(view, widths\)[^]*replaceContent\(ctx\.root, view\);\s*hold\.play\(\)/);
});

test('TestShellStatusRowSizing', () => {
  // one 32px row: live pill and both buttons, 8px apart
  assert.match(P4, /\.top \.pills \{ gap: var\(--sp-2\); \}/);
  assert.match(P4, /\.top \.pill \{ height: 32px;[^}]*\}/);
  // phones and touch: compact 32px buttons whose tap area still grows past 44px
  const m = /@media \(max-width: 760px\), \(pointer: coarse\) \{([^]*?)\n\}/.exec(P4);
  assert.ok(m, 'a narrow-or-touch block in phase 4');
  assert.match(m[1], /\.top \.pill\.pausebtn \{ min-height: 32px;[^}]*position: relative;/);
  assert.match(m[1], /\.top \.pill\.pausebtn::after \{ content: "";[^}]*inset: calc\(-1 \* var\(--sp-2\)\)/, '32 + 2 × 8 = 48px tall tap area');
  // the menu row stays one line without a visible scrollbar; focus rings stay
  assert.match(CSS, /\.rail nav::-webkit-scrollbar \{ display: none; \}/);
  assert.match(P4, /\.rail nav \{ scrollbar-width: none;/);
  assert.match(CSS, /:focus-visible \{ outline: 2px solid var\(--focus\)/);
  assert.doesNotMatch(P4, /outline:\s*(none|0)/, 'phase 4 never removes a focus ring');
  // the markup the CSS hooks on
  const html = src('index.html');
  for (const id of ['pausebtn', 'logoutbtn']) assert.match(html, new RegExp('class="pill pausebtn" id="' + id + '"'));
});

test('TestRouteFadeOnlyOnRouteChange', () => {
  const win = (reduce) => ({ matchMedia: (q) => ({ matches: reduce && q === '(prefers-reduced-motion: reduce)' }) });
  const main = el('main', { id: 'main', tabindex: '-1' });
  assert.equal(startRouteFade(main, win(false)), true);
  assert.equal(main.getAttribute('class'), ROUTE_FADE_CLASS);
  // a second route change restarts it (still one class, no duplicates)
  assert.equal(startRouteFade(main, win(false)), true);
  assert.deepEqual(cls(main), [ROUTE_FADE_CLASS]);
  // a live repaint goes through replaceContent: it never touches main's class
  main.removeAttribute('class');
  replaceContent(main, el('div', {}, [el('h1', {}, '개요')]));
  replaceContent(main, el('div', {}, [el('h1', {}, '개요')]));
  assert.equal(main.getAttribute('class'), null);
  // reduced motion: no fade, and a class left from before is removed
  startRouteFade(main, win(false));
  assert.equal(startRouteFade(main, win(true)), false);
  assert.equal(main.getAttribute('class'), null);
  // app.js: show() (a route change) starts it right after emptying main; nothing else does
  const app = src('app.js');
  assert.match(app, /async function show\(\) \{[^]*?const main = clear\(\$\('main'\)\);\s*startRouteFade\(main\);/);
  assert.equal((app.match(/startRouteFade\(/g) || []).length, 1);
  assert.doesNotMatch(src('shell.js').slice(src('shell.js').indexOf('export function replaceContent')), /^\s*startRouteFade\(/m);
  // CSS: 150ms, and switched off under reduced motion inside the phase 4 block
  assert.match(P4, /\.ui-route-in \{ animation: ui-route-fade var\(--t-fast\) var\(--ease\) both; \}/);
  assert.match(P4, /@media \(prefers-reduced-motion: reduce\) \{\s*\.ui-route-in \{ animation: none; \}/);
});

test('TestDiffScrollsInsideTheBlockOnly', () => {
  const root = renderDiff(fx('diff.json'), {}, () => {});
  const block = byCls(root, 'ui-diff-block')[0];
  assert.ok(block && cls(block).includes('diff'));
  assert.equal(block.getAttribute('role'), 'region');
  assert.equal(block.getAttribute('tabindex'), '0', 'keyboard can scroll it');
  assert.ok(cls(root).includes('ui-split'));
  assert.equal(byCls(root, 'ui-page-head').length, 1);
  const hash = byCls(root, 'ui-diff-hash')[0];
  assert.ok(cls(hash).includes('ui-code-wrap'));
  // CSS: the block scrolls, its rows keep long lines whole, the page column may shrink
  assert.match(P4, /\.ui-diff-block \{[^}]*overflow: auto;/);
  assert.match(P4, /\.ui-diff-block > \.dl \{ width: max-content; min-width: 100%;/);
  assert.match(CSS, /\.diff div \{[^}]*white-space: pre;/);
  assert.match(CSS, /\.ws > \* \{ min-width: 0; \}/);
});

test('TestLoginAndRepairKeepTheirHooks', async () => {
  const L = src('views/login.js');
  for (const k of ["'data-focus-key': 'login'", "'data-focus-key': 'enroll'", "id: 'enroll-code'", "class: 'ui-page-head'", "class: 'ui-actions'"]) assert.ok(L.includes(k), k);
  const R = src('views/repair.js');
  for (const k of ["'data-section': 'repair'", "'data-focus-key': 'repair-next'", "'data-focus-key': 'repair-cancel'", "id: 'repair-prompt-count'", "class: ['row', 'ui-actions']"]) assert.ok(R.includes(k), k);
  // phase 4 CSS: tokens only (no px spacing literal besides the 32px control height)
  for (const m of P4.matchAll(/(padding|margin|gap)[a-z-]*:\s*([^;]+);/g)) assert.doesNotMatch(m[2], /\d+px/, m[0]);
});
