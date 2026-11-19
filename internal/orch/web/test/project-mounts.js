// project-mounts.js: how the project tests open the three screens of docs/58 phase 4 (the list, the project
// screen, the add wizard) and get to a source's screen. The signed-change screens are the same for all three.
import { findAll } from './dom-stub.js';

const click = (b) => { for (const f of b.listeners.click || []) f({ preventDefault() {} }); };
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
export async function until(cond, what) {
  for (let i = 0; i < 300; i++) {
    if (cond()) return;
    await sleep(2);
  }
  throw new Error('timed out waiting for ' + what);
}
export const byData = (root, k, v) => findAll(root, (e) => (v === undefined ? e.hasAttribute('data-' + k) : e.getAttribute('data-' + k) === v));

const PA = await import('../static/views/projects-add.js');
const PD = await import('../static/views/project.js');

// the list is ready when its 프로젝트 추가 link is there
export const listReady = (root) => findAll(root, (e) => e.tagName === 'A' && e.getAttribute('data-focus-key') === 'add').length > 0;
// the wizard's first step is ready when its three cards are there
export const cardsReady = (root) => byData(root, 'source').filter((e) => e.tagName === 'BUTTON').length === 3;
export const card = (root, source) => byData(root, 'source', source).filter((e) => e.tagName === 'BUTTON')[0];

// mountAdd: the wizard at `hash` (default: the first step); resolves when the first step is drawn.
export async function mountAdd(ctx, hash) {
  globalThis.location._hash = hash || '#/projects/add';
  const setQueries = [];
  ctx.setQuery = (h) => { setQueries.push(h); globalThis.location._hash = h; };
  ctx.setQueries = setQueries;
  const ready = PA.projectsAddView(ctx);
  await until(() => cardsReady(ctx.root) || byData(ctx.root, 'result').length > 0 || ctx.root.textContent.includes('불러오지 못했습니다') || !!findAll(ctx.root, (e) => e.tagName === 'H1' && e.textContent !== '프로젝트 추가')[0], 'the wizard');
  ctx.ready = ready;
  return ctx;
}
// openSource: the card of a source (new | existing | folder).
export function openSource(ctx, source) {
  click(card(ctx.root, source));
}
// mountDetail: the project screen of `id`; resolves when the page (or its not-found note) is drawn.
export async function mountDetail(ctx, id, hash) {
  globalThis.location._hash = hash || '#/projects/' + id;
  ctx.params = [id];
  const ready = PD.projectView(ctx);
  await until(() => byData(ctx.root, 'section', 'danger').length > 0 || byData(ctx.root, 'project-missing').length > 0 || ctx.root.textContent.includes('불러오지 못했습니다'), 'the project screen');
  ctx.ready = ready;
  await ready;
  return ctx;
}
