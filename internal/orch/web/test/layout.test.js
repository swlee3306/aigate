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
  const rows = findAll(table, (e) => e.tagName === 'TR' && e.parentNode.tagName === 'TBODY');
  assert.equal(rows.length, tasks.length);
  for (const tr of rows) {
    const cells = tr.children;
    assert.equal(cells.length, heads.length);
    // each cell is labelled with its column name so a card can show it
    cells.forEach((td, i) => assert.equal(td.getAttribute('data-label'), heads[i]));
    // the request text is shown in the card (only time and attempts are dropped on a phone)
    const req = cells[heads.indexOf('요청')];
    assert.doesNotMatch(req.className, /\bhide-m\b/);
    assert.match(cells[heads.indexOf('갱신')].className, /\bhide-m\b/);
    assert.match(cells[heads.indexOf('시도')].className, /\bhide-m\b/);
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
