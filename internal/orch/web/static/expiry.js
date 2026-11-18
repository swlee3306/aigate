// expiry.js: the "tokens that are about to expire" banner, shared by the token
// screen and the project screen. It has no clock: it works from each row's
// `days_left` (counted by the broker in UTC) and the `warn_days` of the same
// answer. Every name is a text node.

import { el, inline, clear } from './render.js';

export const WARN_DAYS_DEFAULT = 14;
const WARN_DAYS_MAX = 3650;
const MAX_NAMES = 10;

// warnDaysOf: the server's number when it is a plausible one, else 14.
function warnDaysOf(w) {
  return Number.isInteger(w) && w >= 0 && w <= WARN_DAYS_MAX ? w : WARN_DAYS_DEFAULT;
}

// expiringRows: the rows that are due within warnDays or already past
// (days_left <= warnDays, negative included). A row without a number never counts.
export function expiringRows(rows, warnDays) {
  const w = warnDaysOf(warnDays);
  return (Array.isArray(rows) ? rows : []).filter((r) => r !== null && typeof r === 'object' && Number.isInteger(r.days_left) && r.days_left <= w);
}

// EXPIRY_NOTE: how the days are counted, said once per screen (the token screen says it under its table).
export const EXPIRY_NOTE = '직접 적은 날짜(UTC)라 GitLab·GitHub에 확인하지 않은 값입니다. 실제 만료는 발급 화면에서 보세요';

// foldBanner (docs/51 phase 3): a warning banner reduced to one summary line
// with a toggle; the detail (and its action buttons) sits under it. It starts
// collapsed when it holds more than one item, unless `state.open` says how the
// person left it (the views keep `state` across repaints). The toggle is a
// button with aria-expanded/aria-controls; a collapsed detail is `hidden`, so
// its buttons stay in the page but out of the tab order.
// opts: {cls, attrs, summary, detail: [nodes], count, key (SAFE_TOKEN_RE), state}
export function foldBanner(opts) {
  const st = opts.state && typeof opts.state === 'object' ? opts.state : {};
  const count = Number.isSafeInteger(opts.count) ? opts.count : 1;
  let open = typeof st.open === 'boolean' ? st.open : count <= 1;
  const bodyId = 'fold-' + opts.key;
  // the detail nodes are built once and moved between paints of the fold (their buttons keep their handlers)
  const detail = el('div', { class: 'ui-fold-detail' }, opts.detail);
  // a toggle redraws the fold's own two children through el() (no attribute is ever set by hand)
  let last = null; // the toggle as last drawn: it keeps the focus after a redraw
  const parts = () => {
    const toggle = el('button', {
      type: 'button', class: ['btn', 'ui-fold-toggle'], 'aria-expanded': open ? 'true' : 'false', 'aria-controls': bodyId,
      'data-focus-key': opts.key + '-toggle',
      on: {
        click: () => {
          open = !open;
          st.open = open;
          clear(box);
          box.append(...parts());
          if (typeof last.focus === 'function') last.focus();
        },
      },
    }, [open ? '접기' : '자세히', el('span', { class: 'sr' }, ' (' + count + '개)')]);
    last = toggle;
    return [
      el('div', { class: 'ui-fold-head' }, [el('p', { class: 'ui-fold-sum' }, opts.summary), toggle]),
      el('div', { class: 'ui-fold-body', id: bodyId, hidden: !open }, detail),
    ];
  };
  const box = el('div', { ...(opts.attrs || {}), class: [].concat(opts.cls, 'ui-fold') }, parts());
  return box;
}

// expiryBanner returns the banner node, or null when nothing is due.
// opts.link adds a link to the token screen (used on the project screen); opts.note === false leaves out
// EXPIRY_NOTE (the token screen, whose footnote says it). opts.state keeps the fold open or shut across
// repaints (foldBanner).
export function expiryBanner(rows, warnDays, opts) {
  const due = expiringRows(rows, warnDays);
  if (due.length === 0) return null;
  const w = warnDaysOf(warnDays);
  const past = due.filter((r) => r.days_left < 0).length;
  const names = due.slice(0, MAX_NAMES).map((r) => inline(r.ref, 40));
  const more = due.length > MAX_NAMES ? ' 외 ' + (due.length - MAX_NAMES) + '개' : '';
  const head = '토큰 ' + due.length + '개가 ' + w + '일 안에 만료됩니다' +
    (past > 0 ? '. 이미 만료일이 지난 토큰이 ' + past + '개 있습니다' : '');
  return foldBanner({
    cls: ['expbar', 'ui-banner'],
    attrs: { role: 'status', 'data-banner': 'expiry' },
    summary: el('span', { class: 'expbar-head' }, head),
    count: due.length,
    key: 'expiry',
    state: opts && opts.state,
    detail: [
      el('p', { class: 'expbar-names mono' }, names.join(', ') + more),
      opts && opts.note === false ? null : el('p', { class: 'note' }, EXPIRY_NOTE),
      opts && opts.link ? el('p', {}, [el('a', { href: '#/connections/tokens', class: 'btn' }, '토큰 화면으로')]) : null,
    ],
  });
}
