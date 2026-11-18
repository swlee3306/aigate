// ui_foundation.test.js: docs/51 phase 1 (impl/ui-foundation): the tokens in
// style.css, the shared ui- classes, and the ui.js components (progress bar
// that slides in place, dialog, pager, skeleton).
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { installDocument, findAll, Element, Text } from './dom-stub.js';

const doc = installDocument();
const src = (n) => readFileSync(new URL('../static/' + n, import.meta.url), 'utf8');
const fx = (n) => JSON.parse(readFileSync(new URL('./fixtures/' + n, import.meta.url), 'utf8'));
const ui = await import('../static/ui.js');
const { el } = await import('../static/render.js');
const { renderTimeline } = await import('../static/views/task.js');

const CSS = src('style.css');
const NOCOMMENT = CSS.replace(/\/\*[^]*?\*\//g, '');
const cls = (e) => (e.getAttribute('class') || '').split(/\s+/).filter(Boolean);
const text = (n) => n.textContent.replace(/\s+/g, ' ').trim();
const byCls = (root, c) => findAll(root, (e) => cls(e).includes(c));
const fire = (node, ev, e) => { for (const f of node.listeners[ev] || []) f(e); };

// innermost rules as [selector, body] (media blocks contribute their inner rules)
function rules(css) {
  const out = [];
  for (const m of css.matchAll(/([^{}]+)\{([^{}]*)\}/g)) out.push([m[1].trim(), m[2]]);
  return out;
}
const rootBody = /:root\s*\{([^}]*)\}/.exec(NOCOMMENT)[1];

// ---- tokens (D-1, D-2, D-3, D-6) ----

test('TestSpacingTypeMotionTokensExist', () => {
  const want = {
    '--sp-1': '4px', '--sp-2': '8px', '--sp-3': '12px', '--sp-4': '16px', '--sp-5': '24px', '--sp-6': '32px',
    '--fs-xs': '12px', '--fs-sm': '13px', '--fs-md': '14px', '--fs-lg': '16px', '--fs-xl': '20px',
    '--r-sm': '8px', '--r-md': '12px', '--r-lg': '16px',
    '--t-fast': '150ms', '--t-base': '250ms', '--ease': 'cubic-bezier(.2,.8,.2,1)',
  };
  for (const [k, v] of Object.entries(want)) {
    const m = new RegExp(k + ':\\s*([^;]+);').exec(rootBody);
    assert.ok(m, k + ' is defined in :root');
    assert.equal(m[1].trim(), v, k);
  }
});

// D-2: no spacing value off the 4px grid, except these 1px corrections, which
// are spelled out here so a new one cannot slip in. (The half-step tokens
// --sp-0h/1h/2h/4h hold the old 2/6/10/20px values; see the next test.)
const OFFGRID_ALLOWED = [
  ['.pill', 'padding', '3px 12px'], // the pill's inner chip padding (D-2: "칩 안쪽")
  ['.ptable td', 'padding', '3px 0'], // phone project card: line spacing between facts
  ['.rail nav', 'padding', '3px 0'], // phone menu: room for the focus ring inside a clipping scroller
];
test('TestNoOffGridSpacingLiterals', () => {
  const found = [];
  for (const [sel, body] of rules(NOCOMMENT)) {
    for (const d of body.matchAll(/(?:^|;)\s*((?:padding|margin|gap|row-gap|column-gap)[a-z-]*)\s*:\s*([^;]+)/g)) {
      if (/(^|[\s(,])(2|3|6|10|20)px\b/.test(d[2])) found.push([sel, d[1], d[2].trim()]);
    }
  }
  const allowed = (f) => OFFGRID_ALLOWED.some(([s, p, v]) => f[0] === s && f[1] === p && f[2] === v);
  const bad = found.filter((f) => !allowed(f));
  assert.deepEqual(bad, [], 'off-grid spacing (2, 3, 6, 10, 20px): use --sp-1..6 tokens');
  // every exception still exists (a fixed one is taken off the list)
  for (const a of OFFGRID_ALLOWED) assert.ok(found.some((f) => f[0] === a[0] && f[1] === a[1] && f[2] === a[2]), 'stale exception ' + a.join(' '));
});

// The half-step tokens keep phase 1 pixel-identical. Later phases move their
// uses onto the grid: the count may only go down.
const HALF_STEP_MAX = 30;
test('TestHalfStepSpacingOnlyShrinks', () => {
  assert.match(rootBody, /--sp-0h:\s*2px;\s*--sp-1h:\s*6px;\s*--sp-2h:\s*10px;\s*--sp-4h:\s*20px;/);
  const uses = (NOCOMMENT.match(/var\(--sp-[0-9]h\)/g) || []).length;
  assert.ok(uses <= HALF_STEP_MAX, 'half-step uses grew: ' + uses + ' > ' + HALF_STEP_MAX);
  assert.ok(!/\.ui-[^{]*\{[^}]*--sp-[0-9]h/.test(NOCOMMENT), 'new ui- rules use the grid only');
});

test('TestColorsAreTokensOutsideRoot', () => {
  const rest = NOCOMMENT.replace(/:root\s*\{[^}]*\}/, '');
  // the row menu's SVG mask is a data: URL with no color in it
  const noData = rest.replace(/url\("data:[^"]*"\)/g, '');
  assert.deepEqual(noData.match(/#[0-9a-fA-F]{3,8}\b|rgba?\([^)]*\)|hsla?\([^)]*\)/g) || [], [], 'hard-coded colors outside :root');
  // the named colors keep their old values (D-1: nothing on screen changes)
  for (const [k, v] of [['--btn-hover', '#243434'], ['--btn-pressed', '#2a4a3a'], ['--on-accent', '#04120a'], ['--code-text', '#cfe6e2'], ['--add-text', '#c6f3d9'], ['--banner-text', '#c3dcff']]) {
    assert.match(rootBody, new RegExp(k + ':\\s*' + v + ';'), k);
  }
});

// ---- shared classes (D-4, D-5) ----

test('TestSharedUiClassesAreOwnAndResponsive', () => {
  const head = CSS.slice(0, CSS.indexOf('/* ---- docs/51 phase 1'));
  assert.ok(head.length > 0 && head.length < CSS.length, 'one phase-1 block');
  assert.doesNotMatch(head, /\.ui-/, 'no ui- class before the phase-1 block (no collision with older rules)');
  for (const c of ['ui-page-head', 'ui-toolbar', 'ui-panel', 'ui-section', 'ui-kv', 'ui-actions', 'ui-table', 'ui-code', 'ui-clamp-2', 'ui-skel', 'ui-bar', 'ui-bar-f', 'ui-fill', 'ui-dialog', 'ui-pager']) {
    assert.match(CSS, new RegExp('\\.' + c + '\\b[^{]*\\{'), 'a rule for .' + c);
  }
  assert.match(CSS, /\.ui-kv \{[^}]*grid-template-columns:\s*96px minmax\(0, 1fr\)/, 'label column 96px');
  assert.match(CSS, /\.ui-table \{[^}]*table-layout:\s*fixed/);
  assert.match(CSS, /\.ui-clamp-2 \{[^}]*-webkit-line-clamp:\s*2[^}]*overflow:\s*hidden/, 'two lines then ellipsis');
  assert.match(CSS, /\.ui-code \{[^}]*text-overflow:\s*ellipsis[^}]*white-space:\s*nowrap/);
  assert.match(CSS, /\.ui-time, \.ui-num \{[^}]*white-space:\s*nowrap[^}]*tabular-nums/, 'times never wrap');
  const block = CSS.slice(CSS.indexOf('/* ---- docs/51 phase 1'));
  assert.match(block, /@media \(max-width: 760px\) \{[^]*?\.ui-table thead \{ display: none; \}/, 'phones: table rows become cards');
  assert.match(block, /@media \(max-width: 639px\) \{[^]*?\.ui-dialog[^{]*\{[^}]*margin: auto 0 0/, 'phones: the dialog is a bottom sheet');
  // anywhere-wrapping is for code only (D-5)
  for (const [sel, body] of rules(block.replace(/\/\*[^]*?\*\//g, ''))) {
    if (/overflow-wrap:\s*anywhere/.test(body)) assert.match(sel, /code/, sel + ' wraps anywhere');
  }
});

// D-6/D-7: every new movement is switched off for reduced motion
test('TestReducedMotionCoversNewAnimations', () => {
  const block = CSS.slice(CSS.indexOf('/* ---- docs/51 phase 1'));
  // every later phase may add its own reduced-motion block next to its rules (phase 4 appends one)
  const rms = [...block.matchAll(/@media \(prefers-reduced-motion: reduce\) \{([^]*?)\n\}/g)];
  assert.ok(rms.length >= 1, 'a reduced-motion block for the ui- rules');
  const rm = rms[0];
  assert.match(rm[1], /transition:\s*none;\s*animation:\s*none/);
  const off = rms.map((m) => m[1]).join('\n');
  const animated = rules(rms.reduce((css, m) => css.replace(m[0], ''), block).replace(/\/\*[^]*?\*\//g, ''))
    .filter(([sel, body]) => !sel.startsWith('@keyframes') && !/^(from|to|\d+%)/.test(sel) && /(^|;)\s*(animation|transition)(-name)?\s*:/.test(body))
    .flatMap(([sel]) => sel.replace(/^@media[^{]*\{/, '').split(',').map((s) => s.trim()));
  assert.ok(animated.length >= 8, 'found the animated rules: ' + animated.length);
  for (const s of animated) {
    const base = s.replace(/:nth-child\([^)]*\)/, '').replace(/:hover.*$/, '');
    assert.ok(off.includes(base), 'reduced motion misses ' + s);
  }
  // the old catch-all rule is still there too
  assert.match(CSS, /@media \(prefers-reduced-motion: reduce\) \{\s*\*, \*::before, \*::after \{[^}]*transition-duration:[^}]*animation-duration:/);
});

// ---- progress bar (D-7) ----

test('TestProgressBarBuildsTrackAndFill', () => {
  const t = ui.progressBar(42.5, { state: 'running', key: 'a' });
  assert.equal(t.tagName, 'DIV');
  assert.deepEqual(cls(t), ['ui-bar']);
  assert.equal(t.getAttribute('aria-hidden'), 'true', 'decoration: the value is written as text elsewhere');
  const f = t.children[0];
  assert.deepEqual(cls(f), ['ui-bar-f', 'ui-fill']);
  assert.equal(f.style.width, '42.5%');
  assert.equal(f.hasAttribute('style'), false, 'CSSOM only: CSP forbids style attributes');
  assert.equal(f.getAttribute('data-state'), 'running');
  assert.equal(f.getAttribute('data-bar-key'), 'a');
  // legacy class names for the task view, clamping
  const old = ui.progressBar(150, { trackClass: 'bar-t', fillClass: 'bar-f' });
  assert.deepEqual(cls(old), ['bar-t']);
  assert.deepEqual(cls(old.children[0]), ['bar-f', 'ui-fill']);
  assert.equal(old.children[0].style.width, '100%');
  assert.equal(old.children[0].hasAttribute('data-bar-key'), false);
  for (const [v, w] of [[-5, '0%'], [Number.NaN, '0%'], ['50', '0%'], [undefined, '0%'], [Infinity, '0%'], [0, '0%'], [7, '7%']]) {
    assert.equal(ui.progressBar(v).children[0].style.width, w, String(v));
  }
  assert.equal(ui.progressBar(0).children[0].getAttribute('data-empty'), 'true', 'zero has no 4px minimum');
  assert.equal(ui.progressBar(1).children[0].hasAttribute('data-empty'), false);
  assert.equal(ui.progressBar(10, { state: 'bogus' }).children[0].hasAttribute('data-state'), false);
});

test('TestUpdateProgressReusesTheElement', () => {
  const t = ui.progressBar(10, { state: 'waiting' });
  const f = t.children[0];
  const got = ui.updateProgress(t, 64, { state: 'running' });
  assert.equal(got, f, 'the same fill element');
  assert.equal(t.children.length, 1, 'nothing was added');
  assert.equal(t.children[0], f);
  assert.equal(f.style.width, '64%');
  assert.equal(f.getAttribute('data-state'), 'running');
  ui.updateProgress(t, 0);
  assert.equal(f.style.width, '0%');
  assert.equal(f.hasAttribute('data-state'), false, 'no state: no animation');
  assert.equal(f.getAttribute('data-empty'), 'true');
  assert.equal(ui.updateProgress(el('div'), 5), null, 'a track without a fill');
  assert.equal(ui.updateProgress(null, 5), null);
  // the fill transition and the minimum width are in the CSS
  assert.match(CSS, /\.ui-fill \{[^}]*transition:\s*width \.4s var\(--ease\)/);
  assert.match(CSS, /\.ui-bar \{[^}]*height:\s*8px/);
  assert.match(CSS, /\.ui-bar-f \{[^}]*min-width:\s*4px/);
  assert.match(CSS, /\.ui-bar-f\[data-empty="true"\] \{\s*min-width:\s*0/);
  assert.match(CSS, /\.ui-fill\[data-state="running"\]::after \{[^}]*animation:\s*ui-flow 1\.6s linear infinite/);
  assert.match(CSS, /\.ui-fill\[data-state="waiting"\] \{[^}]*animation:\s*ui-pulse/);
});

test('TestHoldBarsSlidesTheMountedElement', () => {
  const tree = (a, b) => el('div', {}, [ui.progressBar(a, { key: 'x' }), ui.progressBar(b, { key: 'y' }), ui.progressBar(5)]);
  const one = tree(10, 50);
  const h1 = ui.holdBars(one, null);
  assert.deepEqual([...h1.widths], [['x', '10%'], ['y', '50%']], 'only keyed bars are remembered');
  assert.equal(h1.play(), 0, 'first paint: nothing to slide');

  const two = tree(30, 50);
  const fx2 = byCls(two, 'ui-bar-f');
  let measured = 0;
  fx2[0].getBoundingClientRect = () => { measured++; return {}; };
  const h2 = ui.holdBars(two, h1.widths);
  assert.equal(fx2[0].style.width, '10%', 'starts at the old width');
  assert.equal(fx2[1].style.width, '50%', 'unchanged bar untouched');
  assert.deepEqual([...h2.widths], [['x', '30%'], ['y', '50%']], 'next time compares with the new widths');
  assert.equal(h2.play(), 1);
  assert.equal(measured, 1, 'the old width is settled before the change');
  assert.equal(byCls(two, 'ui-bar-f')[0], fx2[0], 'the same element moves');
  assert.equal(fx2[0].style.width, '30%');
  assert.equal(fx2[0].hasAttribute('style'), false);
});

test('TestTaskTimelineUsesTheBarComponent', () => {
  const steps = fx('events-running.json').steps;
  const now = new Date(Date.parse(steps[2].at) + 95000);
  const root = renderTimeline(steps, { now });
  const fills = byCls(root, 'bar-f');
  assert.equal(fills.length, 3);
  // the old look: same classes on track and fill, decoration only
  for (const f of fills) {
    assert.ok(cls(f).includes('ui-fill'), 'the fill animates');
    assert.ok(cls(f.parentNode).includes('bar-t'));
    assert.equal(f.parentNode.getAttribute('aria-hidden'), 'true');
    assert.match(f.style.width, /^\d+%$/);
  }
  assert.deepEqual(fills.map((f) => f.getAttribute('data-bar-key')), ['0-queued', '1-preparing', '2-agent_running']);
  assert.deepEqual(fills.map((f) => f.getAttribute('data-state')), [null, null, 'running'], 'only the live step flows');
  // a later repaint of the same task slides the live bar
  const h1 = ui.holdBars(root, null);
  const later = renderTimeline(steps, { now: new Date(now.getTime() - 60000) });
  const h2 = ui.holdBars(later, h1.widths);
  const live = byCls(later, 'bar-f')[2];
  const target = h2.widths.get('2-agent_running');
  assert.equal(live.style.width, h1.widths.get('2-agent_running'));
  h2.play();
  assert.equal(live.style.width, target);
  // a waiting task's last step pulses
  const wait = renderTimeline([{ state: 'queued', seconds: 0, at: steps[0].at }], { now });
  assert.equal(byCls(wait, 'bar-f')[0].getAttribute('data-state'), 'waiting');
});

// ---- dialog (D-8) ----

function opener() {
  const b = el('button', { type: 'button' }, '열기');
  b.focus();
  return b;
}
const tab = (dlg, shift) => { let prevented = false; fire(dlg, 'keydown', { key: 'Tab', shiftKey: !!shift, preventDefault() { prevented = true; } }); return prevented; };

test('TestDialogFallbackOpensAsModalWithTextOnly', () => {
  const parent = el('div');
  const back = opener();
  const evil = '<img src=x onerror=alert(1)>';
  const d = ui.openDialog({ title: evil, body: '본문 ' + evil, parent, size: 'sm' });
  assert.equal(d.native, false, 'the stub has no showModal');
  assert.equal(d.root.parentNode, parent);
  assert.deepEqual(cls(d.root), ['ui-dialog-backdrop']);
  const dlg = d.dialog;
  assert.equal(dlg.getAttribute('role'), 'dialog');
  assert.equal(dlg.getAttribute('aria-modal'), 'true');
  assert.deepEqual(cls(dlg), ['ui-dialog', 'ui-dialog-sm', 'is-fallback']);
  const h = findAll(dlg, (e) => e.getAttribute('id') === dlg.getAttribute('aria-labelledby'));
  assert.equal(h.length, 1, 'aria-labelledby points at the title');
  assert.equal(h[0].tagName, 'H2');
  assert.equal(text(h[0]), evil, 'markup stays text');
  assert.ok(h[0].childNodes.every((c) => c instanceof Text));
  assert.ok(findAll(dlg, (e) => e.tagName === 'IMG').length === 0);
  assert.equal(text(byCls(dlg, 'ui-dialog-body')[0]), '본문 ' + evil);
  // focus moves into the dialog (its first control: the close button)
  assert.equal(doc.activeElement, byCls(dlg, 'ui-dialog-x')[0]);
  assert.equal(byCls(dlg, 'ui-dialog-x')[0].getAttribute('aria-label'), '닫기');
  d.close();
  assert.equal(doc.activeElement, back, 'focus returns to the opener');
  // unique title ids
  const a = ui.openDialog({ title: 'a', parent });
  const b = ui.openDialog({ title: 'b', parent });
  assert.notEqual(a.dialog.getAttribute('aria-labelledby'), b.dialog.getAttribute('aria-labelledby'));
  assert.match(a.dialog.getAttribute('aria-labelledby'), /^ui-dlg-\d+$/);
  assert.deepEqual(cls(ui.openDialog({ title: 'c', parent, size: 'huge' }).dialog).slice(0, 2), ['ui-dialog', 'ui-dialog-md'], 'unknown size: md');
});

test('TestDialogFallbackEscBackdropAndFocusReturn', () => {
  const parent = el('div');
  const reasons = [];
  // ESC
  let back = opener();
  let d = ui.openDialog({ title: 't', body: el('p', {}, 'x'), parent, onClose: (r) => reasons.push(r) });
  let prevented = false;
  fire(d.dialog, 'keydown', { key: 'Escape', preventDefault() { prevented = true; } });
  assert.ok(prevented);
  assert.equal(d.root.parentNode, null, 'removed');
  assert.equal(doc.activeElement, back);
  fire(d.dialog, 'keydown', { key: 'Escape', preventDefault() {} });
  assert.deepEqual(reasons, ['esc'], 'closing twice reports once');
  // a click inside the box is not a backdrop click
  back = opener();
  const other = el('button', { type: 'button' }, '다른 곳');
  d = ui.openDialog({ title: 't', parent, returnFocusTo: other, onClose: (r) => reasons.push(r) });
  fire(d.root, 'click', { target: d.dialog });
  assert.equal(d.root.parentNode, parent, 'still open');
  fire(d.root, 'click', { target: d.root });
  assert.equal(d.root.parentNode, null);
  assert.equal(doc.activeElement, other, 'returnFocusTo wins over the opener');
  // the close button
  d = ui.openDialog({ title: 't', parent, onClose: (r) => reasons.push(r) });
  fire(byCls(d.dialog, 'ui-dialog-x')[0], 'click', {});
  assert.deepEqual(reasons, ['esc', 'backdrop', 'button']);
});

test('TestDialogFallbackTrapsFocus', () => {
  const parent = el('div');
  const input = el('input', { type: 'text' });
  const d = ui.openDialog({ title: 't', body: el('div', {}, [input, el('button', { type: 'button', disabled: true }, '꺼짐')]), parent, actions: [{ label: '확인', kind: 'primary' }, { label: '취소' }] });
  const x = byCls(d.dialog, 'ui-dialog-x')[0];
  const btns = findAll(byCls(d.dialog, 'ui-dialog-foot')[0], (e) => e.tagName === 'BUTTON');
  const last = btns[btns.length - 1];
  assert.equal(doc.activeElement, x);
  assert.equal(tab(d.dialog, true), true, 'shift+Tab on the first control wraps');
  assert.equal(doc.activeElement, last);
  assert.equal(tab(d.dialog, false), true, 'Tab on the last control wraps');
  assert.equal(doc.activeElement, x);
  input.focus();
  assert.equal(tab(d.dialog, false), false, 'inside: the browser moves focus');
  // focus that escaped is pulled back in
  el('button', { type: 'button' }).focus();
  assert.equal(tab(d.dialog, false), true);
  assert.equal(doc.activeElement, x);
  fire(d.dialog, 'keydown', { key: 'a', preventDefault() { throw new Error('other keys pass'); } });
});

test('TestDialogActionsOrderAndClose', () => {
  const parent = el('div');
  const calls = [];
  const d = ui.openDialog({
    title: '삭제할까요?', parent,
    actions: [
      { label: '삭제', kind: 'primary', onClick: () => calls.push('del') },
      { label: '취소' },
      { label: '그대로', keepOpen: true, onClick: () => calls.push('keep') },
      { label: '아니', onClick: () => { calls.push('no'); return false; } },
      { label: 5 }, null,
    ],
  });
  const foot = byCls(d.dialog, 'ui-dialog-foot')[0];
  const btns = foot.children;
  assert.deepEqual(btns.map(text), ['취소', '그대로', '아니', '삭제'], 'main action rightmost; bad entries dropped');
  assert.ok(btns.every((b) => b.getAttribute('type') === 'button'));
  assert.deepEqual(cls(btns[3]), ['btn', 'primary']);
  fire(btns[1], 'click', {});
  fire(btns[2], 'click', {});
  assert.equal(d.root.parentNode, parent, 'keepOpen and false keep it open');
  fire(btns[3], 'click', {});
  assert.deepEqual(calls, ['keep', 'no', 'del']);
  assert.equal(d.root.parentNode, null);
  const plain = ui.openDialog({ title: 'x', parent });
  assert.equal(byCls(plain.dialog, 'ui-dialog-foot').length, 0, 'no actions: no button row');
  const danger = ui.openDialog({ title: 'x', parent, actions: [{ label: '지우기', kind: 'danger' }] });
  assert.ok(cls(byCls(danger.dialog, 'ui-dialog-foot')[0].children[0]).includes('ui-danger'));
});

test('TestDialogNativeUsesShowModal', () => {
  const real = doc.createElement;
  const made = [];
  doc.createElement = (tag) => {
    const e = new Element(tag);
    if (tag === 'dialog') {
      e.open = false;
      e.calls = [];
      e.showModal = () => { e.calls.push('showModal'); e.open = true; };
      e.close = () => { e.calls.push('close'); e.open = false; };
      made.push(e);
    }
    return e;
  };
  try {
    const parent = el('div');
    const reasons = [];
    let back = opener();
    let d = ui.openDialog({ title: '<b>제목</b>', body: '내용', parent, size: 'lg', onClose: (r) => reasons.push(r) });
    assert.equal(d.native, true);
    const dlg = d.dialog;
    assert.equal(dlg.tagName, 'DIALOG');
    assert.equal(d.root, dlg);
    assert.deepEqual(dlg.calls, ['showModal']);
    assert.deepEqual(cls(dlg), ['ui-dialog', 'ui-dialog-lg']);
    assert.equal(dlg.hasAttribute('role'), false, '<dialog> has its own role');
    assert.equal(text(findAll(dlg, (e) => e.getAttribute('id') === dlg.getAttribute('aria-labelledby'))[0]), '<b>제목</b>');
    // ESC: the browser's cancel event
    let prevented = false;
    fire(dlg, 'cancel', { preventDefault() { prevented = true; } });
    assert.ok(prevented);
    assert.deepEqual(dlg.calls, ['showModal', 'close']);
    assert.equal(dlg.parentNode, null);
    assert.equal(doc.activeElement, back);
    fire(dlg, 'close', {});
    assert.deepEqual(reasons, ['esc'], 'the close event after our close is ignored');
    // backdrop: a click whose target is the dialog itself (the box fills it)
    back = opener();
    d = ui.openDialog({ title: 't', parent, onClose: (r) => reasons.push(r) });
    fire(d.dialog, 'click', { target: byCls(d.dialog, 'ui-dialog-box')[0] });
    assert.equal(d.dialog.parentNode, parent, 'a click in the box does not close');
    fire(d.dialog, 'click', { target: d.dialog });
    assert.equal(d.dialog.parentNode, null);
    assert.equal(doc.activeElement, back);
    // closed some other way (the close event alone)
    d = ui.openDialog({ title: 't', parent, onClose: (r) => reasons.push(r) });
    d.dialog.open = false;
    fire(d.dialog, 'close', {});
    assert.equal(d.dialog.parentNode, null);
    assert.deepEqual(reasons, ['esc', 'backdrop', 'close']);
    assert.equal(made.length >= 3, true);
  } finally {
    doc.createElement = real;
  }
});

// ---- pagination (D-9) ----

test('TestPaginateBounds', () => {
  const items = Array.from({ length: 72 }, (_, i) => i + 1);
  assert.deepEqual({ ...ui.paginate(items, 2), items: undefined }, { items: undefined, page: 2, pages: 4, from: 21, to: 40, total: 72 });
  assert.deepEqual(ui.paginate(items, 2).items, items.slice(20, 40));
  const last = ui.paginate(items, 99);
  assert.equal(last.page, 4, 'clamped to the last page');
  assert.equal(last.from, 61);
  assert.equal(last.to, 72);
  assert.equal(last.items.length, 12);
  for (const p of [0, -3, 1.5, '2', null, undefined, Number.NaN]) assert.equal(ui.paginate(items, p).page, 1, String(p));
  assert.deepEqual(ui.paginate([], 3), { items: [], page: 1, pages: 1, from: 0, to: 0, total: 0 });
  assert.deepEqual(ui.paginate(null, 1), { items: [], page: 1, pages: 1, from: 0, to: 0, total: 0 });
  assert.equal(ui.paginate(items, 1).items.length, 20, 'default size 20');
  assert.equal(ui.PAGE_SIZE, 20);
  assert.deepEqual(ui.paginate(items, 3, 30), { items: items.slice(60), page: 3, pages: 3, from: 61, to: 72, total: 72 });
  assert.equal(ui.paginate(items, 1, 0).pages, 4, 'a bad size falls back to 20');
  assert.equal(ui.paginate(Array(20).fill(0), 2).page, 1, 'exactly one page');
});

test('TestPageItemsEllipsis', () => {
  const E = ui.ELLIPSIS;
  const cases = [
    [1, 1, [1]],
    [1, 2, [1, 2]], [2, 2, [1, 2]],
    [3, 5, [1, 2, 3, 4, 5]],
    [1, 7, [1, 2, 3, 4, 5, 6, 7]],
    [1, 9, [1, 2, 3, 4, 5, E, 9]],
    [5, 9, [1, E, 4, 5, 6, E, 9]],
    [9, 9, [1, E, 5, 6, 7, 8, 9]],
    [4, 9, [1, 2, 3, 4, 5, E, 9]],
    [6, 9, [1, E, 5, 6, 7, 8, 9]],
    [1, 20, [1, 2, 3, 4, 5, E, 20]],
    [10, 20, [1, E, 9, 10, 11, E, 20]],
    [20, 20, [1, E, 16, 17, 18, 19, 20]],
    [5, 20, [1, E, 4, 5, 6, E, 20]],
    [16, 20, [1, E, 15, 16, 17, E, 20]],
    [99, 20, [1, E, 16, 17, 18, 19, 20]],
    [0, 20, [1, 2, 3, 4, 5, E, 20]],
  ];
  for (const [p, n, want] of cases) assert.deepEqual(ui.pageItems(p, n), want, p + '/' + n);
  // never more than 7 slots, never two ellipses in a row, always first and last
  for (let n = 1; n <= 40; n++) {
    for (let p = 1; p <= n; p++) {
      const it = ui.pageItems(p, n);
      assert.ok(it.length <= 7, p + '/' + n);
      assert.equal(it[0], 1);
      assert.equal(it[it.length - 1], n);
      assert.ok(it.includes(p));
      it.forEach((x, i) => { if (x === E) assert.notEqual(it[i + 1], E); });
    }
  }
});

test('TestRenderPager', () => {
  const asked = [];
  const nav = ui.renderPager({ page: 2, pages: 4, from: 21, to: 40, total: 72, onPage: (n) => asked.push(n) });
  assert.equal(nav.tagName, 'NAV');
  assert.equal(nav.getAttribute('aria-label'), '쪽 이동');
  assert.equal(text(byCls(nav, 'ui-pager-count')[0]), '21–40 / 총 72건');
  const btns = findAll(nav, (e) => e.tagName === 'BUTTON');
  assert.deepEqual(btns.map(text), ['«', '‹', '1', '2', '3', '4', '›', '»']);
  assert.deepEqual(btns.map((b) => b.getAttribute('aria-label')), ['첫 쪽', '이전 쪽', '1쪽', '2쪽', '3쪽', '4쪽', '다음 쪽', '마지막 쪽']);
  assert.ok(btns.every((b) => b.getAttribute('type') === 'button'), 'real buttons: Tab, Enter and Space work');
  assert.ok(btns.every((b) => b.getAttribute('data-focus-key')), 'focus survives a repaint');
  assert.deepEqual(btns.filter((b) => b.getAttribute('aria-current') === 'page').map(text), ['2']);
  assert.ok(btns.every((b) => !b.hasAttribute('disabled')), 'page 2 of 4: every end works');
  // phones: « ‹ 2 / 4쪽 › » on one row instead of the numbers
  assert.equal(text(byCls(nav, 'ui-pager-pos')[0]), '2 / 4쪽');
  assert.match(CSS, /@media \(max-width: 760px\) \{ \.ui-pager-btns > \.ui-pager-btn:not\(\.ui-pager-end\), \.ui-pager-gap \{ display: none; \} \.ui-pager-pos \{ display: inline; \} \}/);
  for (const b of btns) fire(b, 'click', {});
  assert.deepEqual(asked, [1, 1, 1, 3, 4, 3, 4], 'the current page asks nothing');
  // first and last page: ends disabled
  const first = ui.renderPager({ page: 1, pages: 9, from: 1, to: 20, total: 170, onPage: (n) => asked.push(n) });
  const fb = findAll(first, (e) => e.tagName === 'BUTTON');
  assert.deepEqual(fb.filter((b) => b.hasAttribute('disabled')).map((b) => b.getAttribute('aria-label')), ['첫 쪽', '이전 쪽']);
  const gaps = byCls(first, 'ui-pager-gap');
  assert.equal(gaps.length, 1);
  assert.equal(gaps[0].getAttribute('aria-hidden'), 'true');
  assert.equal(gaps[0].tagName, 'SPAN', 'the ellipsis is not a button');
  const lastNav = ui.renderPager({ page: 9, pages: 9, from: 161, to: 170, total: 170 });
  const lb = findAll(lastNav, (e) => e.tagName === 'BUTTON');
  assert.deepEqual(lb.filter((b) => b.hasAttribute('disabled')).map((b) => b.getAttribute('aria-label')), ['다음 쪽', '마지막 쪽']);
  fire(lb[0], 'click', {}); // no onPage: nothing happens
  // one page: only the count
  const one = ui.renderPager({ page: 1, pages: 1, from: 1, to: 3, total: 3 });
  assert.equal(findAll(one, (e) => e.tagName === 'BUTTON').length, 0);
  assert.equal(text(one), '1–3 / 총 3건');
  assert.equal(text(ui.renderPager({ page: 1, pages: 1, from: 0, to: 0, total: 0 })), '0건');
  // a bad page is clamped
  const odd = ui.renderPager({ page: 50, pages: 3, from: 41, to: 50, total: 50 });
  assert.deepEqual(findAll(odd, (e) => e.getAttribute('aria-current') === 'page').map(text), ['3']);
});

// ---- skeleton (D-6) ----

test('TestSkeleton', () => {
  const s = ui.skeleton(4);
  assert.equal(s.getAttribute('role'), 'status');
  assert.equal(s.getAttribute('aria-busy'), 'true');
  assert.equal(text(byCls(s, 'sr')[0]), '불러오는 중');
  const lines = byCls(s, 'ui-skel');
  assert.equal(lines.length, 4);
  assert.ok(lines.every((l) => l.getAttribute('aria-hidden') === 'true'));
  assert.equal(byCls(ui.skeleton(0), 'ui-skel').length, 3, 'default 3 lines');
  assert.equal(byCls(ui.skeleton(999), 'ui-skel').length, 12, 'capped');
  assert.equal(text(byCls(ui.skeleton(2, '작업을 불러오는 중'), 'sr')[0]), '작업을 불러오는 중');
  assert.match(CSS, /\.ui-skel \{[^}]*animation:\s*ui-shimmer 1\.4s/, 'a slow passing light');
});

test('TestUiModuleIsSafe', () => {
  const code = src('ui.js');
  for (const bad of ['innerHTML', 'outerHTML', 'insertAdjacentHTML', 'setAttribute(\'style\'', '.style.cssText', 'document.', 'window.']) {
    assert.ok(!code.includes(bad), 'ui.js contains ' + bad);
  }
  assert.match(code, /^import \{ el \} from '\.\/render\.js';$/m, 'builds through el()');
});

// ---- docs/53 W-D2: the drawer variant of openDialog ----

test('TestDrawerVariantFallback', () => {
  const parent = el('div');
  const reasons = [];
  const back = opener();
  const head = el('button', { type: 'button' }, '새로고침');
  const foot = el('button', { type: 'button' }, '새 그룹 만들기');
  const evil = '<img src=x onerror=alert(1)>';
  const d = ui.openDialog({ variant: 'drawer', title: evil, body: el('p', {}, '본문'), head, foot, parent, size: 'lg', onClose: (r) => reasons.push(r) });
  // the size is not a drawer's business; the classes say drawer
  assert.deepEqual(cls(d.dialog), ['ui-dialog', 'ui-drawer', 'is-fallback']);
  assert.deepEqual(cls(d.root), ['ui-dialog-backdrop', 'ui-drawer-backdrop']);
  assert.equal(d.dialog.getAttribute('role'), 'dialog');
  assert.equal(d.dialog.getAttribute('aria-modal'), 'true');
  assert.equal(text(findAll(d.dialog, (e) => e.getAttribute('id') === d.dialog.getAttribute('aria-labelledby'))[0]), evil);
  assert.equal(findAll(d.dialog, (e) => e.tagName === 'IMG').length, 0);
  // head: title, the extra control, then the close button; foot: its own fixed row after the body
  const headEl = byCls(d.dialog, 'ui-dialog-head')[0];
  assert.deepEqual(headEl.children.map((c) => c.tagName + ':' + text(c)), ['H2:' + evil, 'BUTTON:새로고침', 'BUTTON:×']);
  const box = byCls(d.dialog, 'ui-dialog-box')[0];
  assert.deepEqual(box.children.map((c) => cls(c).join(' ')), ['ui-dialog-head', 'ui-dialog-body', 'ui-dialog-foot ui-drawer-foot']);
  assert.equal(box.children[2].children[0], foot);
  // focus goes in (first control: the head's own), the trap wraps over head, body and foot
  assert.equal(doc.activeElement, head);
  foot.focus();
  assert.ok(tab(d.dialog));
  assert.equal(doc.activeElement, head, 'Tab past the foot wraps to the first control');
  assert.ok(tab(d.dialog, true));
  assert.equal(doc.activeElement, foot);
  // ESC closes, focus returns
  fire(d.dialog, 'keydown', { key: 'Escape', preventDefault() {} });
  assert.equal(d.root.parentNode, null);
  assert.equal(doc.activeElement, back);
  // the backdrop and the close button
  let d2 = ui.openDialog({ variant: 'drawer', title: 't', parent, onClose: (r) => reasons.push(r) });
  fire(d2.root, 'click', { target: d2.dialog });
  assert.equal(d2.root.parentNode, parent);
  fire(d2.root, 'click', { target: d2.root });
  d2 = ui.openDialog({ variant: 'drawer', title: 't', parent, onClose: (r) => reasons.push(r) });
  fire(byCls(d2.dialog, 'ui-dialog-x')[0], 'click', {});
  assert.deepEqual(reasons, ['esc', 'backdrop', 'button']);
  // a returnFocusTo that is only something with focus() (a view finds its button again after a repaint)
  let asked = 0;
  const d3 = ui.openDialog({ variant: 'drawer', title: 't', parent, returnFocusTo: { focus: () => { asked++; } } });
  d3.close();
  assert.equal(asked, 1);
  // an unknown variant is the plain dialog, and without head/foot nothing is added
  const plain = ui.openDialog({ variant: 'side', title: 't', parent });
  assert.deepEqual(cls(plain.dialog), ['ui-dialog', 'ui-dialog-md', 'is-fallback']);
  assert.deepEqual(cls(plain.root), ['ui-dialog-backdrop']);
  assert.deepEqual(byCls(plain.dialog, 'ui-dialog-head')[0].children.map((c) => c.tagName), ['H2', 'BUTTON']);
  assert.equal(byCls(plain.dialog, 'ui-dialog-foot').length, 0);
});

test('TestDrawerVariantNative', () => {
  const real = doc.createElement;
  doc.createElement = (tag) => {
    const e = new Element(tag);
    if (tag === 'dialog') {
      e.open = false;
      e.showModal = () => { e.open = true; };
      e.close = () => { e.open = false; };
    }
    return e;
  };
  try {
    const parent = el('div');
    const d = ui.openDialog({ variant: 'drawer', title: 't', parent });
    assert.equal(d.native, true);
    assert.deepEqual(cls(d.dialog), ['ui-dialog', 'ui-drawer']);
    let prevented = false;
    fire(d.dialog, 'cancel', { preventDefault() { prevented = true; } });
    assert.ok(prevented);
    assert.equal(d.dialog.parentNode, null);
  } finally {
    doc.createElement = real;
  }
});

test('TestDrawerCss', () => {
  const block = CSS.slice(CSS.indexOf('/* ---- phase 6: groups panel ---- */'));
  assert.ok(CSS.indexOf('/* ---- phase 6: groups panel ---- */') > CSS.indexOf('/* ---- phase 5'), 'the phase-6 block is the last one');
  // a right-edge panel 480px wide and full height from 640px; under that the phase-1 bottom sheet applies
  assert.match(block, /@media \(min-width: 640px\) \{[^]*?\.ui-dialog\.ui-drawer \{[^}]*width: min\(480px, 100vw\)[^}]*height: 100%/);
  assert.match(block, /\.ui-drawer \.ui-dialog-body \{[^}]*flex: 1 1 auto[^}]*overflow: auto/, 'only the body scrolls');
  assert.match(block, /@media \(prefers-reduced-motion: reduce\) \{[^]*\.ui-dialog\.ui-drawer/, 'the slide stops for reduced motion');
});
