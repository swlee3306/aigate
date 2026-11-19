// project.js: the project screen (#/projects/<id>, docs/58 phase 4). One project on one page: its recent tasks,
// the feature switches, the repository and the danger zone. Every change here is the SAME signed change the
// projects list used to start from its row menu: this file draws the buttons and hands the click to the shared
// controller (createProjectsController in projects.js), which owns propose -> facts -> passkey signature -> apply,
// the switch-off confirmation, the attach (저장소 연결) and clone flows and the deletion screens. Those screens
// replace this page inline and come back to it. Nothing is signed or sent from here directly.
//
// Every string from the server is a text node (el() / inline()); ids become links only after a pattern check.

import { el, inline, sanitize, stateChip, idOf, formatTime, errorPane } from '../render.js';
import { registerView } from '../router.js';
import { skeleton, openTextDialog, routeQuery } from '../ui.js';
import {
  createProjectsController, SUBJECT_RE, SWITCH_FLAGS, SWITCH_DETAIL_LABELS, switchesOf, MAX_PATH_BYTES, FLAG_AI_CONTEXT, ACTION_SET_FLAG,
} from './projects.js';
import { deleteOptions, DEL_TEXT } from './delete.js';
import { goTo } from './go.js';
import { ACTION_REMOVE_PROJECT, ACTION_DELETE_REMOTE_REPO } from './providers.js';

export const RECENT_MAX = 10; // docs/58: the recent tasks of a project, at most this many
export const PATH_FULL_AT = 40;

const isObj = (x) => x !== null && typeof x === 'object' && !Array.isArray(x);

// The text of the empty state is fixed by docs/58.
export const EMPTY_TASKS = ['아직 작업이 없습니다. ', '작업 만들기', '로 시작하세요'];

// projectTasks: the tasks of one project, newest first, at most RECENT_MAX. A task belongs to the project whose
// folder it ran in (the task's repo is that folder's real path). `all` is every shape-checked task of the list.
export function projectTasks(tasks, path) {
  if (!Array.isArray(tasks) || typeof path !== 'string' || path === '') return { rows: [], total: 0 };
  const mine = tasks.filter((t) => isObj(t) && t.repo === path);
  mine.sort((a, b) => (Number(b.id) || 0) - (Number(a.id) || 0));
  return { rows: mine.slice(0, RECENT_MAX), total: mine.length };
}

// newTaskHash: where 작업 만들기 goes (the new-task form preselects this project's repository).
export function newTaskHash(id) {
  return '#/tasks/new?project=' + id;
}
// tasksOfHash: the task list filtered to one project.
export function tasksOfHash(id) {
  return '#/tasks?project=' + id;
}

function codeLine(value, max, title, key) {
  const text = inline(value, max);
  if (text.length <= PATH_FULL_AT) return el('span', { class: 'ui-code' }, text);
  const full = sanitize(value).slice(0, max);
  return el('button', {
    type: 'button', class: 'ui-cellbtn', 'aria-haspopup': 'dialog', 'data-focus-key': key,
    on: { click: (ev) => openTextDialog({ title, text: full, code: true, returnFocusTo: ev && ev.currentTarget }) },
  }, el('span', { class: 'ui-code' }, text));
}

// ---- the page ----

function head(id, p, ctl) {
  const provider = p && typeof p.provider === 'string' ? p.provider : null;
  const gl = p && isObj(p.gitlab) && typeof p.gitlab.project === 'string' ? p.gitlab.project : null;
  const where = provider !== null
    ? ['제공자 ', el('span', { class: 'mono' }, inline(provider, 64)), gl !== null ? [' · 저장소 ', el('span', { class: 'ui-code' }, inline(gl, 120))] : null]
    : p && typeof p.path === 'string' ? ['서버 폴더 ', el('span', { class: 'ui-code' }, inline(p.path, MAX_PATH_BYTES))] : '';
  return el('div', { class: 'ui-page-head' }, [
    el('div', {}, [
      el('p', { class: 'ui-crumb' }, [el('a', { href: '#/projects', 'data-focus-key': 'to-list' }, '프로젝트'), ' / ']),
      el('h1', { id: 'h-project' }, inline(id, 64)),
      p ? el('p', { class: 'ui-sub', 'data-project-where': '' }, where) : null,
    ]),
    p && SUBJECT_RE.test(id)
      ? el('div', { class: 'ui-actions' }, [el('button', { type: 'button', class: ['btn', 'primary'], 'data-focus-key': 'new-task', 'data-href': newTaskHash(id), on: { click: () => goTo(ctl.ctx, newTaskHash(id)) } }, '작업 만들기')])
      : null,
  ]);
}

function recentTasks(p, tasks, ctl) {
  const body = [];
  if (tasks.state === 'loading') {
    body.push(skeleton(3, '최근 작업을 불러오는 중'));
  } else if (tasks.state === 'failed') {
    body.push(el('p', { class: ['note', 'err'], role: 'alert', 'data-tasks': 'failed' }, '작업을 불러오지 못했습니다. 잠시 후 화면을 다시 여세요'));
  } else {
    const t = projectTasks(tasks.rows, p.path);
    if (t.rows.length === 0) {
      body.push(el('p', { class: 'note', 'data-tasks': 'empty' }, [EMPTY_TASKS[0], el('strong', {}, EMPTY_TASKS[1]), EMPTY_TASKS[2]]));
    } else {
      body.push(el('ul', { class: 'ui-ptasks', 'aria-label': '최근 작업' }, t.rows.map((x) => {
        const tid = idOf(x.id);
        return el('li', { class: 'ui-ptask', 'data-task': tid || '' }, [
          tid ? el('a', { class: 'mono', href: '#/tasks/' + tid, 'aria-label': '작업 ' + tid + ' 열기' }, '#' + tid) : el('span', { class: 'mono' }, '#?'),
          stateChip(x.state),
          el('span', { class: 'ui-clamp-1 ui-ptask-text' }, inline(x.prompt, 200)),
          el('span', { class: 'ui-time', title: formatTime(x.updated_at) }, formatTime(x.updated_at).slice(0, 5)),
        ]);
      })));
      body.push(el('p', {}, [el('button', { type: 'button', class: 'ui-linkbtn', 'data-focus-key': 'all-tasks', 'data-href': tasksOfHash(p.id), on: { click: () => goTo(ctl.ctx, tasksOfHash(p.id)) } }, '작업 목록에서 전체 보기'),
        t.total > t.rows.length ? ' (' + t.total + '건)' : null]));
    }
  }
  return el('section', { class: 'ui-section', 'aria-labelledby': 'h-recent', 'data-section': 'tasks' }, [el('h2', { id: 'h-recent' }, '최근 작업'), body]);
}

// stateBadge: the current state of a switch as text in a chip (never colour alone).
const stateBadge = (on, onText, offText) => el('span', { class: ['chip', on ? 'c-done' : 'c-idle'], 'data-state': on ? 'on' : 'off' }, on ? onText : offText);

function switches(p, ctl) {
  const id = p.id;
  const sr = () => el('span', { class: 'sr' }, ' (' + inline(id, 64) + ')');
  const linked = typeof p.provider === 'string' && isObj(p.gitlab);
  const rows = [];
  if (linked) {
    const sw = switchesOf(p);
    for (const f of SWITCH_FLAGS) {
      const on = sw[f];
      const allowed = ctl.policy ? ctl.policy[f] === true : null;
      const key = 'sw-' + f;
      const btn = el('button', {
        type: 'button', class: 'btn', 'data-focus-key': key, 'data-action': on ? 'switch-off' : 'switch-on',
        disabled: ctl.busy || allowed === false,
        on: { click: () => ctl.onSwitch(p, f, on, key) },
      }, [on ? '끄기' : '켜기', el('span', { class: 'sr' }, ': ' + SWITCH_DETAIL_LABELS[f]), sr()]);
      ctl.setTrigger(key, btn);
      rows.push(el('li', { class: 'ui-switch', 'data-switch': f, 'data-state': on ? 'on' : 'off' }, [
        el('span', { class: 'ui-switch-name' }, SWITCH_DETAIL_LABELS[f]),
        stateBadge(on, '켜짐', '꺼짐'),
        allowed === false ? el('span', { class: 'note ui-switch-why', 'data-policy': 'off' }, '정책에서 허용되지 않음') : null,
        el('span', { class: 'ui-switch-btn' }, btn),
      ]));
    }
  }
  const ai = p.ai_context === true;
  const aiKey = 'toggle-ai';
  const aiBtn = el('button', {
    type: 'button', class: 'btn', 'data-focus-key': aiKey, 'data-action': 'ai-toggle', disabled: ctl.busy,
    on: {
      click: () => {
        if (ctl.busy) return;
        ctl.propose({ action: ACTION_SET_FLAG, subject: id, fields: { flag: FLAG_AI_CONTEXT, value: !ai } }, { path: typeof p.path === 'string' ? p.path : '', old: ai });
      },
    },
  }, [ai ? 'AI 전송 끄기' : 'AI 전송 켜기', sr()]);
  ctl.setTrigger(aiKey, aiBtn);
  rows.push(el('li', { class: 'ui-switch', 'data-switch': 'ai_context', 'data-state': ai ? 'on' : 'off' }, [
    el('span', { class: 'ui-switch-name' }, 'AI 전송'),
    stateBadge(ai, '허용', '허용 안 함'),
    el('span', { class: 'ui-switch-btn' }, aiBtn),
  ]));
  return el('section', { class: 'ui-section', 'aria-labelledby': 'h-switches', 'data-section': 'switches' }, [
    el('h2', { id: 'h-switches' }, '기능 스위치'),
    el('ul', { class: 'ui-switches', 'aria-label': '기능 스위치' }, rows),
    linked ? null : el('p', { class: 'note', 'data-note': 'no-switches' }, '저장소가 연결된 프로젝트에서만 병합 요청과 AI 리뷰 스위치를 쓸 수 있습니다. 아래 저장소에서 연결하세요'),
    el('p', { class: 'note' }, '켜기와 AI 전송 변경은 패스키 서명이 필요하고, 스위치 끄기는 확인 뒤 바로 적용됩니다'),
  ]);
}

function repository(p, ctl) {
  const id = p.id;
  const sr = () => el('span', { class: 'sr' }, ' (' + inline(id, 64) + ')');
  const provider = typeof p.provider === 'string' ? p.provider : null;
  const gl = isObj(p.gitlab) && typeof p.gitlab.project === 'string' ? p.gitlab.project : null;
  const cloned = p.cloned === true;
  const kv = [
    el('dt', {}, '제공자'), el('dd', {}, provider !== null ? el('span', { class: 'mono' }, inline(provider, 64)) : '연결 없음'),
    el('dt', {}, '저장소'), el('dd', {}, gl !== null ? codeLine(gl, 120, '저장소 경로', 'remote-full') : '연결 없음'),
    el('dt', {}, '서버 폴더'), el('dd', {}, typeof p.path === 'string' ? codeLine(p.path, MAX_PATH_BYTES, '프로젝트 경로', 'path-full') : '-'),
    provider !== null ? [el('dt', {}, '복제'), el('dd', {}, el('span', { class: ['chip', cloned ? 'c-done' : 'c-idle'], 'data-clone': cloned ? 'ok' : 'none' }, cloned ? '복제됨' : '복제 안 됨'))] : null,
  ];
  const actions = [];
  // a project with no remote of its own can get one (a static --git-remote-for entry is invisible here: the server refuses it)
  if (!isObj(p.gitlab) && (p.provider === null || p.provider === undefined)) {
    actions.push(el('button', {
      type: 'button', class: ['btn', 'primary'], 'data-focus-key': 'attach', 'data-action': 'attach', disabled: ctl.busy,
      on: { click: () => ctl.startRemote('attach', { id }) },
    }, ['저장소 연결', sr()]));
  }
  if (provider !== null && !cloned) {
    actions.push(el('button', {
      type: 'button', class: 'btn', 'data-focus-key': 'clone', 'data-action': 'clone', disabled: ctl.busy,
      on: { click: () => ctl.retryClone(id, 'list') },
    }, ['다시 복제', sr()]));
  }
  return el('section', { class: 'ui-section', 'aria-labelledby': 'h-repo', 'data-section': 'repo' }, [
    el('h2', { id: 'h-repo' }, '저장소'),
    el('dl', { class: 'ui-kv' }, kv),
    actions.length ? el('div', { class: ['ui-actions', 'ui-repo-actions'] }, actions) : null,
    actions.length ? el('p', { class: 'note' }, [
      !isObj(p.gitlab) && (p.provider === null || p.provider === undefined) ? '저장소 연결은 패스키 서명이 필요합니다. ' : null,
      provider !== null && !cloned ? '다시 복제는 서명 없이 복제만 다시 합니다' : null,
    ]) : null,
  ]);
}

function danger(p, ctl) {
  const id = p.id;
  const busy = ctl.busy;
  const o = deleteOptions(p);
  const sr = () => el('span', { class: 'sr' }, ' (' + inline(id, 64) + ')');
  const btn = (key, action, label, onClick) => el('button', {
    type: 'button', class: ['btn', 'ui-danger'], 'data-focus-key': key, 'data-action': action, disabled: busy,
    'aria-describedby': busy ? 'del-busy-hint' : null, on: { click: () => { if (!ctl.busy) onClick(); } },
  }, [label, sr()]);
  return el('section', { class: ['ui-section', 'ui-danger-zone'], 'aria-labelledby': 'h-danger', 'data-section': 'danger' }, [
    el('h2', { id: 'h-danger' }, '위험 구역'),
    el('div', { class: 'ui-actions' }, [
      btn('delete', 'delete', '프로젝트 삭제…', () => ctl.del.start(p)),
      btn('delete-local', 'delete-local', '등록 정보만 지우기…', () => ctl.del.startWith(p, ACTION_REMOVE_PROJECT)),
      o.remoteOffered ? btn('delete-remote', 'delete-remote', '저장소 삭제…', () => ctl.del.startWith(p, ACTION_DELETE_REMOTE_REPO)) : null,
    ]),
    busy ? el('p', { class: 'note', id: 'del-busy-hint' }, DEL_TEXT.menuBusy) : null,
    o.remoteOffered ? null : el('p', { class: 'note', 'data-note': 'no-remote-delete' }, ['저장소 삭제 없음: ', DEL_TEXT.noRemoteDelete[o.remoteWhy]]),
    el('p', { class: 'note' }, '모두 지우기 전에 무엇이 지워지는지 먼저 보여 주고, 패스키 서명이 있어야 실행됩니다. 되돌릴 수 없습니다'),
  ]);
}

// renderDetail: the home of the project screen (no flow open). ctl is the shared controller; tasks is
// {state: 'loading'|'ok'|'failed', rows} filled by projectView.
export function renderDetail(ctl, id, tasks) {
  const st = ctl.st;
  if (st.list === null) return errorPane(st.listFailed, '#/projects', '← 프로젝트 목록');
  const p = st.list.find((x) => isObj(x) && x.id === id) || null;
  ctl.resetTriggers();
  if (p === null) {
    return el('div', { class: ['panel', 'canvas', 'ui-detail'] }, [
      head(id, null, ctl),
      el('p', { class: 'note', role: 'status', 'data-project-missing': '' }, '이 프로젝트를 찾을 수 없습니다. 이미 지워졌거나 주소가 맞지 않습니다'),
      el('p', {}, [el('a', { class: 'btn', href: '#/projects' }, '← 프로젝트 목록')]),
    ]);
  }
  const added = routeQuery().get('added') === '1';
  return el('div', { class: ['panel', 'canvas', 'ui-detail', 'ui-project'] }, [
    head(id, p, ctl),
    added ? el('div', { class: 'ui-panel ui-added', role: 'status', 'data-added': '' }, [
      el('p', {}, ['프로젝트를 추가했습니다. 이 프로젝트에 ', el('strong', {}, '작업 만들기'), '로 첫 작업을 시작하세요']),
    ]) : null,
    ctl.noteNode(),
    recentTasks(p, tasks, ctl),
    switches(p, ctl),
    repository(p, ctl),
    danger(p, ctl),
  ]);
}

function loading(id) {
  return el('div', { class: ['panel', 'canvas', 'ui-detail'] }, [
    el('div', { class: 'ui-page-head' }, el('div', {}, [el('h1', { id: 'h-project' }, inline(id, 64)), el('p', { class: 'ui-sub' }, '불러오는 중…')])),
    skeleton(5, '프로젝트를 불러오는 중'),
  ]);
}

export function projectView(ctx) {
  const id = ctx.params && typeof ctx.params[0] === 'string' ? ctx.params[0] : '';
  const tasks = { state: 'loading', rows: [] };
  const ctl = createProjectsController(ctx, {
    mode: 'detail',
    renderHome: (c) => renderDetail(c, id, tasks),
    renderLoading: () => loading(id),
  });
  // the recent tasks are read once per visit (they are context, not state: a failure only says so in its section)
  const gone = () => !!(ctx.signal && ctx.signal.aborted);
  const read = ctx.get('/api/v1/tasks').then((r) => {
    if (gone()) return;
    tasks.rows = Array.isArray(r) ? r : [];
    tasks.state = 'ok';
  }, () => {
    if (gone()) return;
    tasks.state = 'failed';
  }).then(() => {
    if (!gone() && ctl.st.step === 'list') ctl.paint();
  });
  return Promise.all([ctl.ready, read]).then(() => undefined);
}

registerView('project', projectView);
