// layout.test.js: the page chrome and narrow-screen markup (polish pass 2,
// P1). What is checkable without a browser: the shell's markup, the one main
// heading per screen, the task list's card labels and the iOS-specific CSS.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { installDocument, findAll } from './dom-stub.js';

installDocument();
const src = (n) => readFileSync(new URL('../static/' + n, import.meta.url), 'utf8');
const fx = (n) => JSON.parse(readFileSync(new URL('./fixtures/' + n, import.meta.url), 'utf8'));
const { renderTasks } = await import('../static/views/tasks.js');

test('TestViewportMetaForIOS', () => {
  const html = src('index.html');
  const vp = /<meta name="viewport" content="([^"]*)">/.exec(html);
  assert.ok(vp, 'viewport meta present');
  const parts = vp[1].split(',').map((s) => s.trim());
  for (const need of ['width=device-width', 'initial-scale=1', 'viewport-fit=cover']) assert.ok(parts.includes(need), need);
  assert.ok(!/user-scalable|maximum-scale/.test(vp[1]), 'pinch zoom is never disabled');
  assert.match(html, /<meta name="theme-color" content="#[0-9a-f]{6}">/);
  assert.doesNotMatch(html, /apple-touch-icon|<link rel="(icon|manifest)"/, 'no link to an asset that is not embedded');
});

test('TestShellHasOneMenuAndNoDuplicateTitle', () => {
  const html = src('index.html');
  assert.equal((html.match(/<nav aria-label="주 메뉴"/g) || []).length, 1, 'one main menu');
  assert.doesNotMatch(html, /<h1\b/, 'the shell has no heading: each view brings its one h1');
  assert.doesNotMatch(html, /id="crumb"/, 'the top bar no longer repeats the page title');
  // the top bar keeps the landmark and carries only status and actions
  const top = /<header class="top panel"[^>]*>([^]*?)<\/header>/.exec(html);
  assert.ok(top, 'top bar header present');
  assert.match(top[1], /id="livepill"/);
  assert.match(top[1], /id="pausebtn"/);
  assert.match(top[1], /id="logoutbtn"/);
  const app = src('app.js');
  assert.doesNotMatch(app, /\$\('crumb'\)/, 'nothing writes into a removed element');
  assert.match(app, /setCrumb: \(s\) => \{[^}]*document\.title/, 'the screen name goes to the tab title');
});

test('TestTasksListIsOneHeadingAndCardReady', () => {
  const tasks = fx('tasks.json');
  const root = renderTasks(tasks, {});
  assert.equal(findAll(root, (e) => e.tagName === 'H1').length, 1, 'exactly one h1');
  const table = findAll(root, (e) => e.tagName === 'TABLE')[0];
  assert.match(table.className, /\bttable\b/, 'the narrow-screen card layout hooks on .ttable');
  const heads = findAll(table, (e) => e.tagName === 'TH').map((th) => th.textContent);
  // docs/51 D-4: five columns by role (시도 is on the task page only)
  assert.deepEqual(heads, ['번호', '상태', '저장소', '요청', '갱신']);
  assert.match(table.className, /\bui-table\b/);
  const rows = findAll(table, (e) => e.tagName === 'TR' && e.parentNode.tagName === 'TBODY');
  assert.equal(rows.length, tasks.length);
  for (const tr of rows) {
    const cells = tr.children;
    assert.equal(cells.length, heads.length);
    // each cell is labelled with its column name so a card can show it
    cells.forEach((td, i) => assert.equal(td.getAttribute('data-label'), heads[i]));
    // the request text is shown in the card (only the time is dropped on a phone)
    const req = cells[heads.indexOf('요청')];
    assert.doesNotMatch(req.className, /\bhide-m\b/);
    assert.match(cells[heads.indexOf('갱신')].className, /\bhide-m\b/);
  }
});

test('TestIOSLayoutCSS', () => {
  const css = src('style.css');
  assert.match(css, /-webkit-text-size-adjust:\s*100%/);
  // dvh with a 100vh fallback declared first, in the same rule
  assert.match(css, /min-height:\s*100vh;\s*min-height:\s*100dvh/);
  for (const side of ['top', 'left', 'right', 'bottom']) assert.match(css, new RegExp('env\\(safe-area-inset-' + side), side);
  // inputs at 16px on narrow or touch screens so iOS Safari does not zoom on focus
  const m = /@media \(max-width: 760px\), \(pointer: coarse\) \{([^]*?)\n\}/.exec(css);
  assert.ok(m, 'one narrow-or-touch block');
  assert.match(m[1], /select[^{]*textarea[^{]*\{[^}]*font-size:\s*16px/);
  assert.match(m[1], /min-height:\s*44px/);
  // the token mask overlays its input: both move to 16px together
  assert.match(m[1], /\.ovlbox \.ovlmask[^{]*\{[^}]*font-size:\s*16px/);
});

test('TestCompactStatusRow', () => {
  // markup: the header landmark keeps the live pill, pause, the live region and
  // logout in this order (focus order: pause before logout)
  const html = src('index.html');
  const top = /<header class="top panel"[^>]*>([^]*?)<\/header>/.exec(html)[1];
  const order = ['livepill', 'pausebtn', 'livestatus', 'logoutbtn'].map((id) => top.indexOf('id="' + id + '"'));
  assert.ok(order.every((i, k) => i >= 0 && (k === 0 || i > order[k - 1])), 'status row order ' + order);
  assert.match(top, /role="status"[^>]*id="livestatus"/, 'the status text stays a live region');
  const css = src('style.css');
  // the bar no longer paints an empty panel: status left, actions right, no padding around them
  const block = /\/\* ---- polish pass 3: compact status row ---- \*\/([^]*?)\/\* ---- end status row ---- \*\//.exec(css);
  assert.ok(block, 'one status-row block');
  const b = block[1];
  assert.match(b, /\.top\.panel \{[^}]*background:\s*none[^}]*padding:\s*0[^}]*\}/, 'no panel fill, no padding');
  assert.match(b, /\.top \.pills \{[^}]*flex:\s*1[^}]*\}/, 'the pills span the bar');
  assert.match(b, /#livepill \{[^}]*margin-right:\s*auto[^}]*\}/, 'live status on the left, actions pushed right');
  assert.match(b, /\.shell\.unauth #livepill \{\s*display:\s*none/, 'no idle pill on the login screen');
  assert.doesNotMatch(b, /\.top[^{]*\{[^}]*display:\s*none/, 'the header landmark is never hidden');
  // phones: one row, nothing pushes the chips right or wraps them under each other
  assert.match(b, /@media \(max-width: 760px\) \{[^]*\.top \.pills \{[^}]*flex-wrap:\s*nowrap/);
  // touch targets are still 44px on narrow or touch screens
  const m = /@media \(max-width: 760px\), \(pointer: coarse\) \{([^]*?)\n\}/.exec(css);
  assert.match(m[1], /\.pausebtn[^{]*\{[^}]*min-height:\s*44px/);
});

// polish pass 4: on very wide screens the app (rail + content) is capped and centered,
// instead of stretching tables across a 5000px window. Narrow screens are unaffected.
test('TestWideScreenWidthCap', () => {
  const css = src('style.css');
  const m = css.match(/\/\* ---- polish pass 4[^*]*\*\/\s*\.shell\s*\{([^}]*)\}/);
  assert.ok(m, 'a polish pass 4 rule for .shell exists');
  const w = m[1].match(/max-width:\s*(\d+)px/);
  assert.ok(w, 'max-width in px');
  assert.ok(Number(w[1]) >= 1600 && Number(w[1]) <= 1920, 'cap is between 1600 and 1920px: ' + w[1]);
  assert.match(m[1], /margin-inline:\s*auto|margin:\s*0 auto/, 'centered');
  // it must be a plain top-level rule (not inside a media query that would skip wide screens)
  const before = css.slice(0, css.indexOf('polish pass 4'));
  const opens = (before.match(/\{/g) || []).length, closes = (before.match(/\}/g) || []).length;
  assert.equal(opens, closes, 'the rule is at the top level');
});
