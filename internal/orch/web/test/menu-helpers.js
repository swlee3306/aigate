// menu-helpers.js: docs/44 moved every row action of the projects list into the row's ⋯ menu,
// which is drawn only while open. The flow tests open the row's menu first, then find the item there.
import { findAll } from './dom-stub.js';

const click = (b) => { for (const f of b.listeners.click || []) f({ preventDefault() {} }); };

// menuTrigger: the ⋯ button of a row, by its accessible name.
export const menuTrigger = (root, id) => findAll(root, (e) => e.tagName === 'BUTTON' && e.getAttribute('aria-label') === '관리 (' + id + ')')[0];

// openMenu: opens the row's menu (a click only when it is closed) and returns the menu element.
export function openMenu(root, id) {
  const t = menuTrigger(root, id);
  if (!t) return null;
  if (t.getAttribute('aria-expanded') !== 'true') click(t);
  return findAll(root, (e) => e.getAttribute('id') === 'rowmenu-' + id)[0] || null;
}

// menuItem: the item of a row's menu whose text starts with `label` (opening the menu if needed).
export function menuItem(root, id, label) {
  const m = openMenu(root, id);
  if (!m) return undefined;
  return findAll(m, (e) => e.tagName === 'BUTTON' && e.textContent.replace(/\s+/g, ' ').trim().startsWith(label))[0];
}
