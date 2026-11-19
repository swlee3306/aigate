// ui.js: shared console components (docs/51 phase 1): the progress bar that
// animates in place (D-7), the modal dialog (D-8), the pager (D-9) and the
// loading skeleton (D-6). Every string reaches the page as a text node (el()).
// Keep this file free of top-level document/window access (tests stub them).

import { el } from './render.js';

const doc = () => globalThis.document;

// --- progress bar (D-7) -------------------------------------------------

const BAR_STATES = new Set(['running', 'waiting']);

// barValue clamps a percentage into [0, 100]; anything that is not a finite
// number is 0.
export function barValue(v) {
  const n = typeof v === 'number' ? v : Number.NaN;
  if (!Number.isFinite(n) || n <= 0) return 0;
  return Math.min(100, n);
}

function fillOf(track) {
  for (const c of track.childNodes) if (c.nodeType === 1) return c;
  return null;
}

// progressBar builds a track with one fill. opts: {state: 'running'|'waiting',
// trackClass, fillClass, key}. The track is decoration (aria-hidden): the
// value must also be written as text next to it. key (data-bar-key) lets
// holdBars() find the same bar again after a repaint.
export function progressBar(value, opts) {
  opts = opts || {};
  const fill = el('div', { class: [opts.fillClass || 'ui-bar-f', 'ui-fill'], 'data-bar-key': opts.key || null });
  const track = el('div', { class: opts.trackClass || 'ui-bar', 'aria-hidden': 'true' }, fill);
  updateProgress(track, value, opts);
  return track;
}

// updateProgress changes an EXISTING bar in place: the same fill element gets
// the new width (CSSOM, never a style attribute) and state, so the CSS
// transition shows the change. Returns the fill (null when track has none).
export function updateProgress(track, value, opts) {
  const fill = track ? fillOf(track) : null;
  if (!fill) return null;
  const v = barValue(value);
  fill.style.width = v + '%'; // CSSOM: CSP forbids style attributes, not this
  const state = opts && BAR_STATES.has(opts.state) ? opts.state : null;
  if (state) fill.setAttribute('data-state', state);
  else fill.removeAttribute('data-state');
  if (v === 0) fill.setAttribute('data-empty', 'true');
  else fill.removeAttribute('data-empty');
  return fill;
}

function walk(node, pred, out) {
  if (node.nodeType === 1 && pred(node)) out.push(node);
  for (const c of node.childNodes || []) walk(c, pred, out);
  return out;
}

// holdBars: a view that repaints by rebuilding its tree calls this on the NEW
// tree before mounting it, with the widths it got from the previous call.
// Every bar whose key was there before starts at its old width; play(),
// called once the tree is in the document, moves those same (now mounted)
// elements to their new widths in place, so the change animates instead of
// jumping. widths is what to pass next time.
export function holdBars(root, prev) {
  const widths = new Map();
  const moves = [];
  for (const f of walk(root, (e) => e.getAttribute('data-bar-key') !== null, [])) {
    const key = f.getAttribute('data-bar-key');
    const target = f.style.width;
    widths.set(key, target);
    if (prev instanceof Map && prev.has(key) && prev.get(key) !== target) {
      f.style.width = prev.get(key);
      moves.push([f, target]);
    }
  }
  return {
    widths,
    play() {
      // reading the layout once makes the browser settle the old width first;
      // without it the new width would be the first one it ever sees
      if (moves.length && typeof moves[0][0].getBoundingClientRect === 'function') moves[0][0].getBoundingClientRect();
      for (const [f, w] of moves) f.style.width = w;
      return moves.length;
    },
  };
}

// --- dialog (D-8) ---------------------------------------------------------

let dialogSeq = 0;
const FOCUSABLE = new Set(['BUTTON', 'INPUT', 'SELECT', 'TEXTAREA']);

function focusables(root) {
  return walk(root, (e) => {
    if (e.hasAttribute('disabled') || e.hasAttribute('hidden')) return false;
    const ti = e.getAttribute('tabindex');
    if (ti !== null) return Number(ti) >= 0;
    return FOCUSABLE.has(e.tagName) || (e.tagName === 'A' && e.hasAttribute('href'));
  }, []);
}

function bodyNodes(body) {
  if (body === null || body === undefined) return [];
  if (typeof body === 'string') return [el('p', {}, body)];
  return [body];
}

// openDialog shows a modal. opts: {title, body (a node; a string becomes one
// text paragraph), actions: [{label, kind: 'primary'|'danger', onClick, keepOpen}],
// size: 'sm'|'md'|'lg', onClose(reason), returnFocusTo, parent, variant, head,
// foot}. variant 'drawer' (docs/53 W-D2) pins it to the right edge at full
// height (a bottom sheet on phones) instead of a centred box; head (a node) sits
// before the close button, foot (a node) is a fixed row under the body. Without
// these three the dialog is exactly the plain one. ESC, a click
// on the backdrop, the close button and every action (unless keepOpen or its
// onClick returns false) close it; focus then goes back to returnFocusTo (or
// whatever had it before). A browser with <dialog> gets showModal() (its own
// focus trap); otherwise a div[role=dialog][aria-modal] with a manual one.
// Returns {root, dialog, native, close(reason)}.
export function openDialog(opts) {
  opts = opts || {};
  const d = doc();
  const parent = opts.parent || d.body;
  const back = opts.returnFocusTo || d.activeElement || null;
  const size = ['sm', 'md', 'lg'].includes(opts.size) ? opts.size : 'md';
  const drawer = opts.variant === 'drawer';
  const titleId = 'ui-dlg-' + (++dialogSeq);
  let closed = false;
  let api = null;

  const list = Array.isArray(opts.actions) ? opts.actions.filter((a) => a && typeof a.label === 'string') : [];
  // the main action sits rightmost (D-8): the others keep their order before it
  const ordered = [...list.filter((a) => a.kind !== 'primary'), ...list.filter((a) => a.kind === 'primary')];
  const buttons = ordered.map((a) => el('button', {
    type: 'button',
    class: ['btn', a.kind === 'primary' ? 'primary' : null, a.kind === 'danger' ? 'ui-danger' : null],
    on: {
      click: () => {
        const r = typeof a.onClick === 'function' ? a.onClick(api) : undefined;
        if (r !== false && !a.keepOpen) api.close('action');
      },
    },
  }, a.label));
  const closeBtn = el('button', { type: 'button', class: 'ui-dialog-x', 'aria-label': '닫기', on: { click: () => api.close('button') } }, '×');
  const box = el('div', { class: 'ui-dialog-box' }, [
    el('div', { class: 'ui-dialog-head' }, [el('h2', { id: titleId, class: 'ui-dialog-title' }, String(opts.title === undefined ? '' : opts.title)), opts.head || null, closeBtn]),
    el('div', { class: 'ui-dialog-body' }, bodyNodes(opts.body)),
    buttons.length ? el('div', { class: 'ui-dialog-foot' }, buttons) : null,
    opts.foot ? el('div', { class: ['ui-dialog-foot', 'ui-drawer-foot'] }, opts.foot) : null,
  ]);

  const probe = d.createElement('dialog');
  const native = typeof probe.showModal === 'function';
  let root;
  let dialog;
  if (native) {
    dialog = probe;
    dialog.setAttribute('class', drawer ? 'ui-dialog ui-drawer' : 'ui-dialog ui-dialog-' + size);
    dialog.setAttribute('aria-labelledby', titleId);
    dialog.appendChild(box);
    root = dialog;
    // ESC: the browser fires cancel; the close event covers every other way it closes
    dialog.addEventListener('cancel', (ev) => { ev.preventDefault(); api.close('esc'); });
    dialog.addEventListener('close', () => api.close('close'));
    // the box fills the dialog, so a click on the dialog itself is on the backdrop
    dialog.addEventListener('click', (ev) => { if (ev.target === dialog) api.close('backdrop'); });
  } else {
    dialog = el('div', { class: ['ui-dialog', drawer ? 'ui-drawer' : 'ui-dialog-' + size, 'is-fallback'], role: 'dialog', 'aria-modal': 'true', 'aria-labelledby': titleId, tabindex: '-1' }, box);
    root = el('div', { class: drawer ? ['ui-dialog-backdrop', 'ui-drawer-backdrop'] : 'ui-dialog-backdrop' }, dialog);
    root.addEventListener('click', (ev) => { if (ev.target === root) api.close('backdrop'); });
    dialog.addEventListener('keydown', (ev) => {
      if (ev.key === 'Escape') {
        ev.preventDefault();
        api.close('esc');
        return;
      }
      if (ev.key !== 'Tab') return;
      // manual focus trap: Tab past the last control wraps to the first and back
      const f = focusables(dialog);
      if (f.length === 0) {
        ev.preventDefault();
        dialog.focus();
        return;
      }
      const first = f[0];
      const last = f[f.length - 1];
      const cur = d.activeElement;
      if (ev.shiftKey && (cur === first || cur === dialog || !dialog.contains(cur))) {
        ev.preventDefault();
        last.focus();
      } else if (!ev.shiftKey && (cur === last || !dialog.contains(cur))) {
        ev.preventDefault();
        first.focus();
      }
    });
  }

  api = {
    root,
    dialog,
    native,
    close(reason) {
      if (closed) return;
      closed = true;
      if (native && dialog.open && typeof dialog.close === 'function') dialog.close();
      if (root.parentNode) root.parentNode.removeChild(root);
      if (back && typeof back.focus === 'function') back.focus();
      if (typeof opts.onClose === 'function') opts.onClose(reason || 'close');
    },
  };

  parent.appendChild(root);
  if (native) {
    dialog.showModal();
  } else {
    const f = focusables(box);
    (f[0] || dialog).focus();
  }
  return api;
}

// --- full text in a dialog (D-5) ------------------------------------------

export const FULLTEXT_MAX = 20000;

// copyText writes text to the clipboard. Without a clipboard (or when the
// browser refuses) it selects target's text instead, so Cmd/Ctrl+C still
// works. Resolves to true when the clipboard took it.
export async function copyText(text, target) {
  const c = globalThis.navigator && globalThis.navigator.clipboard;
  try {
    if (!c || typeof c.writeText !== 'function') throw new Error('no clipboard');
    await c.writeText(text);
    return true;
  } catch {
    const sel = typeof globalThis.getSelection === 'function' ? globalThis.getSelection() : null;
    const d = doc();
    if (sel && target && d && typeof d.createRange === 'function') {
      try {
        const r = d.createRange();
        r.selectNodeContents(target);
        sel.removeAllRanges();
        sel.addRange(r);
      } catch { /* nothing selectable: the status line still says what happened */ }
    }
    return false;
  }
}

// openTextDialog shows a long value in full (docs/51 D-5): text that the page
// cut to two lines or one, with a copy button. text must already be sanitized
// (sanitize() with keepNewline); it is capped at FULLTEXT_MAX and only ever
// placed as a text node. opts: {title, text, code (monospace, wraps
// anywhere), returnFocusTo}. Returns openDialog's handle.
export function openTextDialog(opts) {
  opts = opts || {};
  const all = typeof opts.text === 'string' ? opts.text : '';
  const cut = all.length > FULLTEXT_MAX;
  const shown = cut ? all.slice(0, FULLTEXT_MAX) : all;
  const box = el('div', { class: opts.code ? ['ui-fulltext', 'ui-code-wrap'] : 'ui-fulltext', tabindex: '0' }, shown);
  const status = el('p', { class: 'ui-copy-status', role: 'status' });
  const copy = el('button', {
    type: 'button', class: 'btn',
    on: {
      click: async () => {
        const ok = await copyText(shown, box);
        while (status.firstChild) status.removeChild(status.firstChild);
        status.append(ok ? '복사했습니다' : '복사하지 못했습니다. 글을 선택해 두었으니 직접 복사하세요');
      },
    },
  }, '복사');
  return openDialog({
    title: opts.title,
    size: 'md',
    returnFocusTo: opts.returnFocusTo,
    body: el('div', { class: 'ui-fulltext-wrap' }, [
      box,
      cut ? el('p', { class: 'note' }, '너무 길어 처음 ' + FULLTEXT_MAX + '자까지만 보여 줍니다.') : null,
      el('div', { class: 'ui-actions' }, [copy, status]),
    ]),
    actions: [{ label: '닫기', kind: 'primary' }],
  });
}

// --- pagination (D-9) -----------------------------------------------------

export const PAGE_SIZE = 20;

// paginate cuts one page out of items. page is clamped into [1, pages] (a
// value that is not a whole number reads as 1); an empty list is one empty
// page. from/to are 1-based positions for "21–40 / 총 72건" (0 when empty).
export function paginate(items, page, size) {
  const all = Array.isArray(items) ? items : [];
  const per = Number.isSafeInteger(size) && size > 0 ? size : PAGE_SIZE;
  const total = all.length;
  const pages = Math.max(1, Math.ceil(total / per));
  let p = Number.isSafeInteger(page) ? page : 1;
  p = Math.min(pages, Math.max(1, p));
  const start = (p - 1) * per;
  const slice = all.slice(start, start + per);
  return { items: slice, page: p, pages, from: total ? start + 1 : 0, to: start + slice.length, total };
}

export const ELLIPSIS = '…';

// pageItems: the numbered buttons to show. Up to 7 pages all show; beyond
// that the first and last page, the current one and its neighbours, with an
// ellipsis for each gap (near either end five numbers show in a row).
export function pageItems(page, pages) {
  const n = Number.isSafeInteger(pages) && pages > 0 ? pages : 1;
  const p = Math.min(n, Math.max(1, Number.isSafeInteger(page) ? page : 1));
  if (n <= 7) return Array.from({ length: n }, (_, i) => i + 1);
  const keep = new Set([1, n, p - 1, p, p + 1]);
  if (p <= 4) for (let i = 2; i <= 5; i++) keep.add(i);
  if (p >= n - 3) for (let i = n - 4; i < n; i++) keep.add(i);
  const nums = [...keep].filter((i) => i >= 1 && i <= n).sort((a, b) => a - b);
  const out = [];
  nums.forEach((x, i) => {
    if (i > 0 && x - nums[i - 1] === 2) out.push(x - 1); // one hidden page: show it, not "…"
    else if (i > 0 && x - nums[i - 1] > 2) out.push(ELLIPSIS);
    out.push(x);
  });
  return out;
}

// renderPager: «  ‹  1 2 3 … N  ›  » and "21–40 / 총 72건" ("총 72건 이상" with more: true). The current page
// has aria-current="page"; ends are disabled at the bounds; onPage(n) gets
// the page asked for. Buttons carry data-focus-key so a repaint keeps focus.
export function renderPager(st) {
  st = st || {};
  const pages = Number.isSafeInteger(st.pages) && st.pages > 0 ? st.pages : 1;
  const page = Math.min(pages, Math.max(1, Number.isSafeInteger(st.page) ? st.page : 1));
  const total = Number.isSafeInteger(st.total) && st.total >= 0 ? st.total : 0;
  const go = (n) => { if (n !== page && n >= 1 && n <= pages && typeof st.onPage === 'function') st.onPage(n); };
  const end = (label, n, aria, key, off) => el('button', {
    type: 'button', class: ['ui-pager-btn', 'ui-pager-end'], 'aria-label': aria, 'data-focus-key': key, disabled: off,
    on: { click: () => go(n) },
  }, label);
  // more (docs/54): the list is read a page at a time and there is more to read, so the total is a floor
  const count = el('p', { class: 'ui-pager-count' }, total === 0 ? '0건' : st.from + '–' + st.to + ' / 총 ' + total + (st.more === true ? '건 이상' : '건'));
  if (pages <= 1) return el('nav', { class: 'ui-pager', 'aria-label': '쪽 이동' }, count);
  const nums = pageItems(page, pages).map((x) => (x === ELLIPSIS
    ? el('span', { class: 'ui-pager-gap', 'aria-hidden': 'true' }, ELLIPSIS)
    : el('button', {
      type: 'button',
      class: 'ui-pager-btn',
      'aria-label': x + '쪽',
      'aria-current': x === page ? 'page' : null,
      'data-focus-key': 'pg-' + x,
      on: { click: () => go(x) },
    }, String(x))));
  return el('nav', { class: 'ui-pager', 'aria-label': '쪽 이동' }, [
    count,
    el('div', { class: 'ui-pager-btns' }, [
      end('«', 1, '첫 쪽', 'pg-first', page === 1),
      end('‹', page - 1, '이전 쪽', 'pg-prev', page === 1),
      ...nums,
      // phones show this instead of the numbers (style.css): five 44px targets fit on one row
      el('span', { class: 'ui-pager-pos' }, page + ' / ' + pages + '쪽'),
      end('›', page + 1, '다음 쪽', 'pg-next', page === pages),
      end('»', pages, '마지막 쪽', 'pg-last', page === pages),
    ]),
  ]);
}

// --- skeleton (D-6) -------------------------------------------------------

// skeleton: grey lines with a slow passing light while something loads. The
// lines are decoration; the status text says what is happening.
export function skeleton(lines, label) {
  const n = Number.isSafeInteger(lines) && lines > 0 ? Math.min(lines, 12) : 3;
  const rows = Array.from({ length: n }, (_, i) => el('span', { class: ['ui-skel', 'ui-skel-w' + ((i % 3) + 1)], 'aria-hidden': 'true' }));
  return el('div', { class: 'ui-skel-group', role: 'status', 'aria-busy': 'true' }, [
    el('span', { class: 'sr' }, typeof label === 'string' && label ? label : '불러오는 중'),
    ...rows,
  ]);
}

// --- addresses with a query (docs/53 W-D4) ----------------------------------
// The one place a view reads the query of its own address or moves to another
// screen with one: the groups panel leads to a filled-in form of the projects
// screen. Nothing is submitted by either; the address only preselects.

const ROUTE_HASH_RE = /^#\/[a-z]{1,32}(\/[a-z][a-z0-9-]{0,39})?(\?[A-Za-z0-9=&%._-]{1,600})?$/; // #/name, #/name/sub (#/projects/add), each with a query

// routeQuery: the query of the current address (#/projects?a=1&b=2) as
// URLSearchParams; empty when there is none. Values are still unchecked text.
export function routeQuery() {
  const loc = globalThis.location;
  const h = loc && typeof loc.hash === 'string' ? loc.hash : '';
  const q = h.indexOf('?');
  return new URLSearchParams(q >= 0 ? h.slice(q + 1) : '');
}

// goToRoute: go to a console address (#/name or #/name?query of encoded
// values). Anything else is refused (false) and nothing happens.
export function goToRoute(hash) {
  if (typeof hash !== 'string' || !ROUTE_HASH_RE.test(hash)) return false;
  globalThis.location.hash = hash;
  return true;
}
