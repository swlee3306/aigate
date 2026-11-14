// expiry.js: the "tokens that are about to expire" banner, shared by the token
// screen and the project screen. It has no clock: it works from each row's
// `days_left` (counted by the broker in UTC) and the `warn_days` of the same
// answer. Every name is a text node.

import { el, inline } from './render.js';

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

// expiryBanner returns the banner node, or null when nothing is due.
// opts.link adds a link to the token screen (used on the project screen); opts.note === false leaves out
// EXPIRY_NOTE (the token screen, whose footnote says it).
export function expiryBanner(rows, warnDays, opts) {
  const due = expiringRows(rows, warnDays);
  if (due.length === 0) return null;
  const w = warnDaysOf(warnDays);
  const past = due.filter((r) => r.days_left < 0).length;
  const names = due.slice(0, MAX_NAMES).map((r) => inline(r.ref, 40));
  const more = due.length > MAX_NAMES ? ' 외 ' + (due.length - MAX_NAMES) + '개' : '';
  const head = '토큰 ' + due.length + '개가 ' + w + '일 안에 만료됩니다' +
    (past > 0 ? '. 이미 만료일이 지난 토큰이 ' + past + '개 있습니다' : '');
  return el('div', { class: 'expbar', role: 'status', 'data-banner': 'expiry' }, [
    el('p', { class: 'expbar-head' }, head),
    el('p', { class: 'expbar-names mono' }, names.join(', ') + more),
    opts && opts.note === false ? null : el('p', { class: 'note' }, EXPIRY_NOTE),
    opts && opts.link ? el('p', {}, [el('a', { href: '#/tokens', class: 'btn' }, '토큰 화면으로')]) : null,
  ]);
}
