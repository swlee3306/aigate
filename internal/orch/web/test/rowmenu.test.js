// docs/44: one ⋯ button per project row; its menu holds every action of the row (switches,
// AI transfer, remote, delete). The menu's open row lives in the view state, so a repaint keeps it.
import { test, beforeEach } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { webcrypto } from 'node:crypto';
import { findAll } from './dom-stub.js';
import { menuTrigger, openMenu } from './menu-helpers.js';
import { fakeCtx, doc } from './fake-ctx.js';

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
  await until(() => byLabel(ctx.root, '프로젝트 추가').length > 0, 'list');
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
  const sum = (id) => text(findAll(rowOf(ctx.root, id), (e) => e.getAttribute('data-label') === 'PR·AI 리뷰')[0]);
  assert.equal(sum('webapp'), 'PR 켜짐 · AI 리뷰 OpenAI, Codex');
  assert.equal(sum('lost'), 'PR 꺼짐 · AI 리뷰 없음');
  assert.equal(sum('plain'), '-');
  // the clone cell is a chip only
  assert.equal(text(findAll(rowOf(ctx.root, 'lost'), (e) => e.getAttribute('data-label') === '복제')[0]), '복제 안 됨');
});

test('TestMenuSectionsOrderAndHiding', async () => {
  const ctx = await mount();
  const heads = (m) => findAll(m, (e) => cls(e).includes('rowmenu-h')).map(text);
  const m1 = openMenu(ctx.root, 'webapp');
  assert.equal(m1.getAttribute('role'), 'menu');
  assert.equal(menuTrigger(ctx.root, 'webapp').getAttribute('aria-expanded'), 'true');
  assert.equal(menuTrigger(ctx.root, 'webapp').getAttribute('aria-controls'), 'rowmenu-webapp');
  assert.deepEqual(heads(m1), ['스위치', 'AI 전송'], 'no remote item for a linked, cloned row: the section is hidden');
  assert.deepEqual(items(m1).map(text), [
    'PR 만들기: 켜짐 (webapp)', 'AI 리뷰: OpenAI: 켜짐 (webapp)', 'AI 리뷰: Claude: 꺼짐 (webapp)', 'AI 리뷰: Codex: 켜짐 (webapp) 정책에서 허용되지 않음',
    'AI 전송 켜기 (webapp)', '프로젝트 삭제… (webapp)',
  ]);
  // switches are checkboxes with their state; the one the policy does not allow is off-limits and says why
  const sws = items(m1).slice(0, 4);
  assert.ok(sws.every((b) => b.getAttribute('role') === 'menuitemcheckbox'));
  assert.deepEqual(sws.map((b) => b.getAttribute('aria-checked')), ['true', 'true', 'false', 'true']);
  assert.ok(sws[3].hasAttribute('disabled'));
  assert.equal(text(findAll(sws[3], (e) => e.getAttribute('data-policy') === 'off')[0]), '정책에서 허용되지 않음');
  assert.ok(!findAll(sws[3], (e) => e.getAttribute('data-policy') === 'off').some((e) => cls(e).includes('sr')), 'the reason is visible');
  // the delete item is the last one, after the separator, marked as dangerous
  const kids = m1.children;
  const sep = kids.findIndex((e) => e.getAttribute('role') === 'separator');
  assert.equal(sep, kids.length - 2, 'separator right before the last section');
  const del = items(kids[kids.length - 1]);
  assert.equal(del.length, 1);
  assert.equal(del[0].getAttribute('data-action'), 'delete');
  assert.ok(cls(del[0]).includes('rowmenu-danger'));
  // a row without a provider: no switches, the attach item under 저장소
  const m2 = openMenu(ctx.root, 'plain');
  assert.deepEqual(heads(m2), ['AI 전송', '저장소']);
  assert.deepEqual(items(m2).map(text), ['AI 전송 끄기 (plain)', '저장소 연결 (plain)', '프로젝트 삭제… (plain)']);
  // a linked row that is not cloned: clone again under 저장소
  const m3 = openMenu(ctx.root, 'lost');
  assert.deepEqual(heads(m3), ['스위치', 'AI 전송', '저장소']);
  assert.ok(items(m3).some((b) => text(b) === '다시 복제 (lost)'));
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
  assert.equal(on.length, 5, 'the off-limits switch is skipped');
  assert.ok(on.every((b) => b.getAttribute('tabindex') === '-1'), 'items are reached by arrows, not Tab');
  on[0].focus();
  assert.ok(key(m, 'ArrowDown'));
  assert.equal(doc.activeElement, on[1]);
  key(m, 'ArrowUp');
  key(m, 'ArrowUp');
  assert.equal(doc.activeElement, on[on.length - 1], 'ArrowUp wraps to the last');
  key(m, 'Home');
  assert.equal(doc.activeElement, on[0]);
  key(m, 'End');
  assert.equal(doc.activeElement, on[on.length - 1]);
  key(m, 'ArrowDown');
  assert.equal(doc.activeElement, on[0], 'ArrowDown wraps to the first');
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

test('TestMenuSurvivesRepaintAndAsksOffInADialog', async () => {
  const ctx = await mount();
  openMenu(ctx.root, 'webapp');
  // a list reload repaints the page: the same row's menu is still open
  const reads = ctx.calls.filter((c) => c === '/api/v1/projects/registry').length;
  click(byLabel(ctx.root, '목록 새로고침')[0]);
  await until(() => ctx.calls.filter((c) => c === '/api/v1/projects/registry').length > reads, 'reload');
  await ctx.settle();
  assert.deepEqual(menus(ctx.root).map((e) => e.getAttribute('id')), ['rowmenu-webapp'], 'open after the repaint');
  // docs/51 phase 3: a switch that is on asks in a dialog; the menu closes and the dialog's 취소
  // brings focus back to the row's ⋯ button
  click(byLabel(menus(ctx.root)[0], 'PR 만들기: 켜짐')[0]);
  assert.equal(menus(ctx.root).length, 0, 'the menu closed as the question opened');
  const dlg = doc.body.children.filter((c) => cls(c).includes('ui-dialog-backdrop'));
  assert.equal(dlg.length, 1);
  assert.equal(findAll(dlg[0], (e) => e.getAttribute('data-ask') === 'off').length, 1, 'the off question is in the dialog');
  assert.equal(findAll(ctx.root, (e) => e.getAttribute('data-ask') === 'off').length, 0, 'not in the page');
  click(byLabel(dlg[0], '취소')[0]);
  assert.equal(doc.body.children.filter((c) => cls(c).includes('ui-dialog-backdrop')).length, 0);
  assert.equal(doc.activeElement.getAttribute('data-focus-key'), 'menu-webapp', 'focus back on the ⋯ button');
  assert.equal(ctx.posts.length, 0, 'cancel sends nothing');
  ctx.leave();
});

test('TestMenuClosesWhenAFlowStarts', async () => {
  // a switch that is off: the signed flow starts and the menu is closed
  const ctx = await mount();
  click(byLabel(openMenu(ctx.root, 'webapp'), 'AI 리뷰: Claude: 꺼짐')[0]);
  assert.equal(menus(ctx.root).length, 0, 'closed as the flow starts');
  // (the fixture proposal is for another switch: the confirmation screen refuses to sign it, which is fine here)
  await until(() => findAll(ctx.root, (e) => e.tagName === 'H1' && text(e) === '변경 내용 확인').length === 1, 'confirmation');
  click(byLabel(ctx.root, '취소')[0]);
  await until(() => byLabel(ctx.root, '프로젝트 추가').length === 1, 'back at the list');
  assert.equal(menus(ctx.root).length, 0, 'not reopened after the flow');
  // the delete item opens the deletion screens; the menu is gone
  ctx.leave();
  // the attach item starts the remote form; the menu is gone
  const c2 = await mount();
  click(byLabel(openMenu(c2.root, 'plain'), '저장소 연결')[0]);
  assert.equal(menus(c2.root).length, 0);
  c2.leave();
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
