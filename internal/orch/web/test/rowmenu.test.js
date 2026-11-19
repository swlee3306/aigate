// docs/44: one ⋯ button per project row. docs/58 phase 4: its menu holds the deletion only (the switches, the AI
// transfer and the repository actions moved to the project screen). The menu's open row lives in the view state,
// so a repaint keeps it.
import { test, beforeEach } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { webcrypto } from 'node:crypto';
import { findAll } from './dom-stub.js';
import { menuTrigger, openMenu } from './menu-helpers.js';
import { fakeCtx, doc } from './fake-ctx.js';
import { listReady } from './project-mounts.js';

const fx = (n) => JSON.parse(readFileSync(new URL('./fixtures/' + n, import.meta.url), 'utf8'));
const wa = await import('../static/webauthn.js');
const P = await import('../static/views/projects.js');

const POLICY = fx('policy-switches.json'); // draft_pr + ai_review, reviewers openai and claude
const PROP = fx('projects-propose-switch.json');

const text = (n) => n.textContent.replace(/\s+/g, ' ').trim();
const buttons = (root) => findAll(root, (e) => e.tagName === 'BUTTON');
const byLabel = (root, label) => buttons(root).filter((b) => text(b).startsWith(label));
const cls = (e) => (e.getAttribute('class') || '').split(/\s+/);
const click = (b, ev) => { for (const f of b.listeners.click || []) f(ev || { preventDefault() {} }); };
const key = (node, k) => { let prevented = false; for (const f of node.listeners.keydown || []) f({ key: k, preventDefault() { prevented = true; } }); return prevented; };
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
async function until(cond, what) {
  for (let i = 0; i < 200; i++) {
    if (cond()) return;
    await sleep(2);
  }
  assert.fail('timed out waiting for ' + what);
}
const menus = (root) => findAll(root, (e) => e.getAttribute('role') === 'menu');
const rowOf = (root, id) => findAll(root, (e) => e.tagName === 'TR' && e.children[0] && text(e.children[0]) === id)[0];
const items = (menu) => findAll(menu, (e) => /^menuitem/.test(e.getAttribute('role') || ''));

const CRED = new Uint8Array(32).fill(7);
const toAB = (b) => { const x = new Uint8Array(b); return x.buffer.slice(x.byteOffset, x.byteOffset + x.byteLength); };
beforeEach(() => {
  wa.configure({
    credentials: { async get() { return { type: 'public-key', rawId: toAB(CRED), response: { authenticatorData: toAB([1]), clientDataJSON: toAB([2]), signature: toAB([3]) } }; }, async create() { throw new Error('x'); } },
    subtle: webcrypto.subtle,
  });
});
const SESSION = { principal: 'phone', kind: 'session', expires: '2026-11-10T00:00:00Z' };
const SIGNERS = { signers: [{ id: 'phone', credential_id: wa.b64uEncode(CRED), label: 'x' }] };

// webapp: provider-linked and cloned (switches, no remote items); plain: no provider (attach);
// lost: provider-linked but not cloned (clone again).
function registry() {
  return {
    projects: [
      { id: 'webapp', path: '/srv/repos/webapp', kind: 'docs', ai_context: false, provider: 'gh', gitlab: { project: 'o/webapp', project_id: 3 },
        auto_merge: { enabled: false }, origin: 'linked', cloned: true, switches: { pr: true, review_openai: true, review_claude: false, review_codex: true } },
      { id: 'plain', path: '/srv/repos/plain', kind: 'docs', ai_context: true, provider: null, gitlab: null, auto_merge: { enabled: false }, origin: 'unknown', cloned: true },
      { id: 'lost', path: '/srv/repos/lost', kind: 'docs', ai_context: false, provider: 'gh', gitlab: { project: 'o/lost', project_id: 4 },
        auto_merge: { enabled: false }, origin: 'linked', cloned: false, switches: { pr: false, review_openai: false, review_claude: false, review_codex: false } },
    ],
    providers: [{ id: 'gh', kind: 'github', base_url: 'https://github.com', ssh_url: 'ssh://git@github.com', token_ref: 'gh', in_use: true }],
    orphans: [],
    auto_merge_global: { enabled: false, max_per_day: 5 },
  };
}

async function mount(over) {
  const routes = {
    '/api/v1/projects/registry': () => registry(),
    '/api/v1/policy': POLICY,
    '/api/v1/auth/signers': SIGNERS,
    'POST /api/v1/projects/propose': () => structuredClone(PROP),
    ...(over || {}),
  };
  const ctx = fakeCtx(routes, { session: SESSION });
  P.projectsView(ctx);
  await until(() => listReady(ctx.root), 'list');
  await ctx.settle();
  return ctx;
}

test('TestRowHasOnlyTheMenuButtonAndASummary', async () => {
  const ctx = await mount();
  for (const id of ['webapp', 'plain', 'lost']) {
    const row = rowOf(ctx.root, id);
    // docs/51 phase 3: besides the ⋯ button a row holds only "show the whole value" cells (no action)
    const all = buttons(row);
    for (const c of all.filter((b) => cls(b).includes('ui-cellbtn'))) assert.equal(c.getAttribute('aria-haspopup'), 'dialog');
    const bs = all.filter((b) => !cls(b).includes('ui-cellbtn'));
    assert.equal(bs.length, 1, id + ': one action button in the row');
    const t = bs[0];
    assert.equal(t, menuTrigger(ctx.root, id));
    assert.equal(t.getAttribute('aria-label'), '관리 (' + id + ')');
    assert.equal(t.getAttribute('title'), '관리');
    assert.equal(t.getAttribute('aria-haspopup'), 'menu');
    assert.equal(t.getAttribute('aria-expanded'), 'false');
    assert.equal(t.getAttribute('aria-controls'), null, 'no reference to a menu that is not drawn');
    assert.ok(!cls(t).includes('btn') && !cls(t).includes('sw'), 'own class, not .btn or the toggle graphic .sw');
    // the icon is decoration only: no text, no emoji, hidden from screen readers
    assert.equal(text(t), '');
    const icon = t.children[0];
    assert.ok(icon && cls(icon).includes('rowmenu-icon') && icon.getAttribute('aria-hidden') === 'true');
  }
  assert.equal(menus(ctx.root).length, 0, 'no menu drawn while closed');
  assert.equal(findAll(ctx.root, (e) => cls(e).includes('swrow')).length, 0, 'no switches row any more');
  // the status summary: provider-linked rows only, the reviewers that are on by name
  const sum = (id) => text(findAll(rowOf(ctx.root, id), (e) => e.getAttribute('data-label') === '병합 요청·AI 리뷰')[0]);
  assert.equal(sum('webapp'), '병합 요청 켜짐 · AI 리뷰 OpenAI, Codex');
  assert.equal(sum('lost'), '병합 요청 꺼짐 · AI 리뷰 없음');
  assert.equal(sum('plain'), '-');
  // the clone cell is a chip only
  assert.equal(text(findAll(rowOf(ctx.root, 'lost'), (e) => e.getAttribute('data-label') === '복제')[0]), '복제 안 됨');
  // docs/58 phase 4: the id is a link to the project screen and a click on the row goes there
  for (const id of ['webapp', 'plain', 'lost']) {
    const a = findAll(rowOf(ctx.root, id), (e) => e.tagName === 'A');
    assert.equal(a.length, 1, id);
    assert.equal(a[0].getAttribute('href'), '#/projects/' + id);
  }
  const before = ctx.nav.length;
  const row = rowOf(ctx.root, 'plain');
  for (const f of row.listeners.click || []) f({ target: findAll(row, (e) => e.tagName === 'TD')[1] });
  assert.deepEqual(ctx.nav.slice(before), ['#/projects/plain'], 'a click on a plain cell opens the project');
  const n = ctx.nav.length;
  for (const f of row.listeners.click || []) f({ target: menuTrigger(ctx.root, 'plain') });
  for (const f of row.listeners.click || []) f({ target: findAll(row, (e) => e.tagName === 'A')[0] });
  assert.equal(ctx.nav.length, n, 'a click on a button or the link itself is not a second navigation');
});

test('TestMenuSectionsOrderAndHiding', async () => {
  const ctx = await mount();
  const heads = (m) => findAll(m, (e) => cls(e).includes('rowmenu-h')).map(text);
  const m1 = openMenu(ctx.root, 'webapp');
  assert.equal(m1.getAttribute('role'), 'menu');
  assert.equal(menuTrigger(ctx.root, 'webapp').getAttribute('aria-expanded'), 'true');
  assert.equal(menuTrigger(ctx.root, 'webapp').getAttribute('aria-controls'), 'rowmenu-webapp');
  // docs/58 phase 4: the deletion only, for every kind of row; no switches, no AI toggle, no attach or clone items
  for (const id of ['webapp', 'plain', 'lost']) {
    const m = openMenu(ctx.root, id);
    assert.deepEqual(heads(m), [], id + ': no section heads');
    assert.deepEqual(items(m).map(text), ['프로젝트 삭제… (' + id + ')'], id);
    const del = items(m)[0];
    assert.equal(del.getAttribute('data-action'), 'delete');
    assert.ok(cls(del).includes('rowmenu-danger'));
    assert.equal(m.getAttribute('aria-label'), '관리 (' + id + ')');
  }
  assert.equal(menus(ctx.root).length, 1, 'one menu at a time');
});

test('TestMenuOpensAndClosesEveryWay', async () => {
  const ctx = await mount();
  const t = () => menuTrigger(ctx.root, 'webapp');
  // the button opens it and moves focus to the first item; the same button closes it
  const ev1 = new Event('click');
  click(t(), ev1);
  doc.dispatchEvent(ev1); // the same click reaching the document is not an outside click
  assert.equal(menus(ctx.root).length, 1);
  assert.equal(doc.activeElement, items(menus(ctx.root)[0])[0], 'focus on the first item');
  const ev2 = new Event('click');
  click(t(), ev2);
  doc.dispatchEvent(ev2);
  assert.equal(menus(ctx.root).length, 0, 'the button closes it');
  // a click outside closes it
  openMenu(ctx.root, 'webapp');
  doc.dispatchEvent(new Event('click'));
  assert.equal(menus(ctx.root).length, 0, 'outside click');
  // a click inside the menu (on its way up through the menu) does not
  const m = openMenu(ctx.root, 'webapp');
  const inside = new Event('click');
  for (const f of m.parentNode.listeners.click || []) f(inside);
  doc.dispatchEvent(inside);
  assert.equal(menus(ctx.root).length, 1, 'inside click keeps it');
  // Escape closes it and gives focus back to its button
  const esc = new Event('keydown');
  esc.key = 'Escape';
  doc.dispatchEvent(esc);
  assert.equal(menus(ctx.root).length, 0, 'Escape');
  assert.equal(doc.activeElement, t(), 'focus back on the button');
  // another row's button closes the first
  openMenu(ctx.root, 'webapp');
  openMenu(ctx.root, 'plain');
  assert.deepEqual(menus(ctx.root).map((e) => e.getAttribute('id')), ['rowmenu-plain']);
  assert.equal(t().getAttribute('aria-expanded'), 'false');
  ctx.leave();
});

test('TestMenuKeyboard', async () => {
  const ctx = await mount();
  const m = openMenu(ctx.root, 'webapp');
  const on = items(m).filter((b) => !b.hasAttribute('disabled'));
  assert.equal(on.length, 1, 'the deletion is the only item');
  assert.ok(on.every((b) => b.getAttribute('tabindex') === '-1'), 'items are reached by arrows, not Tab');
  on[0].focus();
  key(m, 'ArrowUp');
  assert.equal(doc.activeElement, on[on.length - 1], 'ArrowUp wraps to the last');
  key(m, 'Home');
  assert.equal(doc.activeElement, on[0]);
  key(m, 'End');
  assert.equal(doc.activeElement, on[on.length - 1]);
  key(m, 'ArrowDown');
  assert.equal(doc.activeElement, on[0], 'ArrowDown wraps to the first');
  assert.ok(key(m, 'ArrowDown'));
  assert.equal(doc.activeElement, on[0], 'with one item the arrows stay on it');
  // Tab closes the menu; the browser's own Tab then moves on from the button (no preventDefault)
  assert.equal(key(m, 'Tab'), false);
  assert.equal(menus(ctx.root).length, 0);
  assert.equal(doc.activeElement, menuTrigger(ctx.root, 'webapp'));
  // ArrowDown on a closed button opens the menu
  key(menuTrigger(ctx.root, 'webapp'), 'ArrowDown');
  assert.equal(menus(ctx.root).length, 1);
  assert.equal(doc.activeElement, items(menus(ctx.root)[0])[0]);
  ctx.leave();
});

test('TestMenuSurvivesRepaint', async () => {
  const ctx = await mount();
  openMenu(ctx.root, 'webapp');
  // a list reload repaints the page: the same row's menu is still open
  const reads = ctx.calls.filter((c) => c === '/api/v1/projects/registry').length;
  click(byLabel(ctx.root, '목록 새로고침')[0]);
  await until(() => ctx.calls.filter((c) => c === '/api/v1/projects/registry').length > reads, 'reload');
  await ctx.settle();
  assert.deepEqual(menus(ctx.root).map((e) => e.getAttribute('id')), ['rowmenu-webapp'], 'open after the repaint');
  ctx.leave();
});

test('TestMenuClosesWhenTheDeletionStarts', async () => {
  // the delete item opens the deletion screens inline; the menu is gone
  const ctx = await mount({ '/api/v1/projects/webapp/removal-preview': () => { throw new Error('not read here'); } });
  click(byLabel(openMenu(ctx.root, 'webapp'), '프로젝트 삭제…')[0]);
  assert.equal(menus(ctx.root).length, 0, 'closed as the deletion starts');
  assert.equal(findAll(ctx.root, (e) => e.getAttribute('data-choice') === 'local').length, 1, 'the choices are inline');
  ctx.leave();
});

// Seen on the real console (docs/42, 44d8889): a wrapper reused a class the stylesheet draws as a
// 34x20 toggle graphic, and a too-wide table pushed the actions out. The menu has its own classes,
// a stacking order, and on phones it is a block in the card's flow.
test('TestRowMenuCSS', async () => {
  const css = readFileSync(new URL('../static/style.css', import.meta.url), 'utf8');
  const ctx = await mount();
  const m = openMenu(ctx.root, 'webapp');
  const used = new Set(findAll(m.parentNode.parentNode, () => true).flatMap(cls).filter(Boolean));
  for (const graphic of ['sw', 'btn', 'chip', 'bar-t', 'bar-f', 'pswitch', 'pswitches', 'swrow']) assert.ok(!used.has(graphic), 'menu uses .' + graphic);
  for (const c of used) {
    if (['sr', 'note', 'hint', 'on', 'off', 'open'].includes(c)) continue;
    assert.match(c, /^(rowmenu|rowsum)/, 'own class name: ' + c);
    assert.match(css, new RegExp('\\.' + c + '\\b'), 'a rule for .' + c);
  }
  assert.doesNotMatch(css, /\.pswitch|\.swrow|\.swlabel/, 'the old switch row rules are gone');
  assert.match(css, /\.rowmenu \{[^}]*position:\s*fixed[^}]*z-index:\s*\d+/, 'desktop: above the table');
  assert.match(css, /\.rowmenu \{[^}]*min-width:\s*280px/);
  const mob = /\/\* phones: each row is a card[^\n]*\n@media \(max-width: 760px\) \{([^]*?)\n\}/.exec(css);
  assert.ok(mob, 'one phone block for the menu');
  assert.match(mob[1], /\.rowmenu \{[^}]*position:\s*static/, 'phone: in the card flow');
  assert.match(mob[1], /\.rowmenu-trigger \{[^}]*position:\s*absolute[^}]*top:[^}]*right:/, 'phone: the button at the top-right of the card');
  assert.match(css, /@media \(pointer: coarse\) \{[^\n]*\.rowmenu-trigger \{[^}]*width:\s*44px;\s*height:\s*44px[^\n]*\.rowmenu-item \{[^}]*min-height:\s*44px/, 'touch: 44px');
  assert.match(css, /\.rowmenu-trigger \{[^}]*width:\s*32px;\s*height:\s*32px/, 'desktop: 32px');
  assert.match(css, /\.rowmenu-trigger:focus-visible \{[^}]*outline/, 'a visible focus ring');
  assert.match(css, /\.rowmenu-icon \{[^}]*background-color:\s*currentColor[^}]*mask:[^}]*circle/, 'the dots are circles in the text color');
});
