// projects-add.js: the add wizard (#/projects/add, docs/58 phase 4).
//   step 1: three cards for the source: 새 저장소 만들기, 기존 저장소 가져오기, 서버 폴더 등록
//   step 2: the screen that source already had (create form / provider repository picker with the
//           "경로 직접 입력" button / server folder list), drawn by the shared controller in projects.js
//   then:   the signed change (facts, passkey signature, result: the same screens as before) and, when it
//           worked, the new project's screen with a 작업 만들기 hint.
// The address carries the step (#/projects/add?source=new|existing|folder&provider=&group=&path=), so Back and
// a reload keep it; nothing in it is sent anywhere. This file draws step 1 only.

import { el } from '../render.js';
import { registerView } from '../router.js';
import { createProjectsController } from './projects.js';

// SOURCE_CARDS: what a card says (docs/58: a name and a one-line description each), in order.
export const SOURCE_CARDS = [
  { source: 'new', title: '새 저장소 만들기', text: 'GitLab·GitHub에 빈 저장소를 만들어 이 서버에 복제하고 등록합니다' },
  { source: 'existing', title: '기존 저장소 가져오기', text: '제공자에 이미 있는 저장소를 골라 프로젝트로 가져옵니다' },
  { source: 'folder', title: '서버 폴더 등록', text: '이 서버의 허용된 폴더에 있는 저장소를 등록합니다' },
];

// defaultSetQuery writes the wizard's address without a hashchange (the view is not rebuilt); Back fires one.
function defaultSetQuery(hash) {
  const h = globalThis.history;
  const loc = globalThis.location;
  if (loc && loc.hash === hash) return;
  if (h && typeof h.pushState === 'function') h.pushState(null, '', hash);
}

export function renderChoose(ctl) {
  const busy = ctl.busy;
  return el('div', { class: ['panel', 'canvas', 'ui-wizard'] }, [
    el('div', { class: 'ui-page-head' }, el('div', {}, [
      el('h1', { id: 'h-add' }, '프로젝트 추가'),
      el('p', { class: 'ui-sub' }, '1단계 · 어디의 저장소를 프로젝트로 쓸지 고르세요'),
    ])),
    ctl.noteNode(),
    el('ul', { class: 'ui-source-cards', 'aria-label': '저장소 출처' }, SOURCE_CARDS.map((c) => el('li', {}, el('button', {
      type: 'button', class: 'ui-source-card', 'data-source': c.source, 'data-focus-key': 'source-' + c.source, disabled: busy,
      on: { click: () => ctl.chooseSource(c.source) },
    }, [
      el('span', { class: 'ui-source-title' }, c.title),
      el('span', { class: 'ui-source-text' }, c.text),
    ])))),
    el('p', {}, [el('a', { href: '#/projects', 'data-focus-key': 'to-list' }, '← 프로젝트 목록')]),
  ]);
}

export function projectsAddView(ctx) {
  const ctl = createProjectsController(ctx, {
    mode: 'add',
    renderHome: renderChoose,
    setQuery: ctx.setQuery || defaultSetQuery,
  });
  return ctl.ready;
}

registerView('projects-add', projectsAddView);
