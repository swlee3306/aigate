// plans.js: the plan chain screens, part 1 (docs/71, docs/72): the list of plans (#/tasks/plans) and the form that
// starts one (#/tasks/plans/new). The document screen is planview.js.
//
// Everything the server returns is hostile text: it is cut, made visible with inline()/sanitize() and put on the
// page as text nodes, never as markup. A plan id becomes an address only when it has the server's exact shape.
// Nothing leaves the browser for the AI before the person has seen the file preview and pressed the button that
// names what will be sent (the same rule as the single-task AI plan, views/plan.js).

import { el, clear, inline, errorPane } from '../render.js';
import { registerView, PLAN_ID_RE } from '../router.js';
import { replaceContent } from '../shell.js';
import { cleanRepos, repoLabel } from './new.js';

export const PLAN_STATE_LABEL = {
  drafting: '초안을 만드는 중',
  reviewing: '검토 중',
  approved: '승인됨',
  running: '실행 중',
  paused: '멈춤',
  done: '끝남',
  cancelled: '취소됨',
  draft_failed: '초안 만들기에 실패',
};
export const PLAN_MAX_ROUNDS = 6;
// docs/75: finished slices out of all (only after approval)
const progress = (p) => (Number.isSafeInteger(p.slices_total) && p.slices_total > 0 && Number.isSafeInteger(p.slices_done) && p.slices_done >= 0 && p.slices_done <= p.slices_total
  ? ' · 진행 ' + p.slices_done + '/' + p.slices_total : '');
export const planStateText = (s) => (Object.prototype.hasOwnProperty.call(PLAN_STATE_LABEL, s) ? PLAN_STATE_LABEL[s] : '알 수 없음');

// docs/77: who made the plan, and for a plan shared with the caller, what the caller may do with it
const SHARED_ROLE_TEXT = { viewer: '공유받음 (조회만)', editor: '공유받음 (수정 가능)', approver: '공유받음 (승인 가능)' };
function creatorText(p) {
  const name = inline(String(typeof p.owner === 'string' ? p.owner : '').replace(/^(session|token|socket):/, ''), 64) || '알 수 없음';
  return Object.prototype.hasOwnProperty.call(SHARED_ROLE_TEXT, p.role) ? name + ' · ' + SHARED_ROLE_TEXT[p.role] : name;
}

const REQUIREMENT_MAX = 2000; // code points, like the single-task plan
const PREVIEW_TIMEOUT_MS = 25000;
const CREATE_TIMEOUT_MS = 90000; // the broker's own limit is 70 s
const LISTED = 100;
const defaultNavigate = (hash) => { globalThis.location.hash = hash; };
const when = (s) => inline(typeof s === 'string' ? s.slice(0, 16).replace('T', ' ') : '', 20);
const msgOf = (err) => inline(err && typeof err.message === 'string' && err.message ? err.message : '알 수 없는 오류가 발생했습니다.', 300);

// --- the list ------------------------------------------------------------

export async function plansView(ctx) {
  ctx.setCrumb('계획서');
  ctx.root.append(el('p', { class: 'lead' }, '불러오는 중…'));
  const alive = () => !(ctx.signal && ctx.signal.aborted);
  let busy = false;
  async function load() {
    if (busy) return;
    busy = true;
    try {
      const data = await ctx.get('/api/v1/plans');
      if (!alive()) return;
      replaceContent(ctx.root, buildList(data, load));
    } catch (err) {
      if (!alive()) return;
      const pane = errorPane(err, '#/tasks', '← 작업');
      pane.appendChild(el('button', { type: 'button', class: 'btn', 'data-focus-key': 'retry', on: { click: load } }, '다시 불러오기'));
      replaceContent(ctx.root, pane);
    } finally {
      busy = false;
    }
  }
  await load();
}

function buildList(data, reload) {
  const enabled = !!data && data.enabled === true;
  const plans = (data && Array.isArray(data.plans) ? data.plans : []).filter((p) => p && typeof p === 'object').slice(0, LISTED);
  const head = el('div', { class: 'ui-page-head' }, [
    el('div', {}, [
      el('h1', { id: 'h-plans' }, '계획서'),
      el('p', { class: 'ui-sub' }, '한 줄 요구를 AI가 여러 조각의 계획서로 나눕니다. 사람이 고치고 승인한 뒤에만 다음 단계로 갑니다.'),
    ]),
    enabled ? el('a', { class: ['btn', 'primary'], href: '#/tasks/plans/new', 'data-focus-key': 'plans-new' }, '새 계획서') : null,
  ]);
  const body = [head];
  if (!enabled) {
    body.push(el('p', { class: 'lead', role: 'status' }, '계획서 기능이 꺼져 있습니다. 서버 정책에서 plan을 허용하면 사용할 수 있습니다.'));
  } else if (plans.length === 0) {
    body.push(el('p', { class: 'lead', role: 'status' }, '아직 계획서가 없습니다. 「새 계획서」로 시작하세요.'));
  } else {
    body.push(el('table', { class: ['ui-table', 'ui-plans-table'] }, [
      el('thead', {}, el('tr', {}, ['요구', '저장소', '만든 사람', '상태', '수정'].map((h) => el('th', { scope: 'col' }, h)))),
      el('tbody', {}, plans.map((p) => {
        const id = typeof p.id === 'string' && PLAN_ID_RE.test(p.id) ? p.id : null;
        const req = inline(p.requirement, 100) || '(요구 없음)';
        const round = Number.isSafeInteger(p.round) && p.round > 0 ? ' · 다듬기 ' + p.round + '/' + PLAN_MAX_ROUNDS : '';
        return el('tr', {}, [
          el('td', {}, id ? el('a', { href: '#/tasks/plans/' + id }, req) : req),
          el('td', {}, repoLabel(typeof p.project === 'string' ? p.project : '')),
          el('td', {}, creatorText(p)),
          el('td', {}, planStateText(p.state) + round + progress(p)),
          el('td', {}, when(p.updated_at)),
        ]);
      })),
    ]));
  }
  body.push(el('div', { class: ['ui-actions', 'ui-foot'] }, [el('button', { type: 'button', class: 'btn', 'data-focus-key': 'plans-reload', on: { click: reload } }, '새로 고침')]));
  return el('div', { class: ['panel', 'canvas'] }, body);
}

// --- the new-plan form ---------------------------------------------------

export async function plansNewView(ctx) {
  ctx.setCrumb('새 계획서');
  ctx.root.append(el('p', { class: 'lead' }, '불러오는 중…'));
  const alive = () => !(ctx.signal && ctx.signal.aborted);
  async function load() {
    try {
      const repos = cleanRepos(await ctx.get('/api/v1/repos'));
      if (!alive()) return;
      if (repos.length === 0) {
        replaceContent(ctx.root, el('div', { class: ['panel', 'canvas'] }, [
          el('h1', { id: 'h-plans-new' }, '새 계획서'),
          el('p', { class: 'lead', role: 'status' }, '계획서를 만들 수 있는 저장소가 없습니다. 서버의 허용 경로 아래에 git 저장소가 있는지 확인하세요.'),
          el('a', { class: 'btn', href: '#/tasks/plans' }, '← 계획서'),
        ]));
        return;
      }
      renderForm(ctx, repos);
    } catch (err) {
      if (!alive()) return;
      const pane = errorPane(err, '#/tasks/plans', '← 계획서');
      pane.appendChild(el('button', { type: 'button', class: 'btn', 'data-focus-key': 'retry', on: { click: load } }, '다시 불러오기'));
      replaceContent(ctx.root, pane);
    }
  }
  await load();
}

function renderForm(ctx, repos) {
  const navigate = ctx.navigate || defaultNavigate;
  const alive = () => !(ctx.signal && ctx.signal.aborted);
  const st = { repo: repos[0].path, text: '', preview: null, busy: false, message: null };
  const h = {};

  h.repo = el('select', { id: 'pn-repo', 'data-focus-key': 'pn-repo', on: { change: () => { st.repo = h.repo.value; drop(); } } },
    repos.map((r) => el('option', { value: r.path }, repoLabel(r.path))));
  h.repo.value = st.repo;
  h.text = el('input', {
    type: 'text', id: 'pn-text', autocomplete: 'off', spellcheck: 'false', maxlength: String(REQUIREMENT_MAX),
    'data-focus-key': 'pn-text', 'aria-describedby': 'pn-hint',
    on: { input: () => { st.text = h.text.value; drop(); } },
  });
  h.text.value = st.text;
  h.msg = el('p', { class: 'lead', role: 'status', hidden: true });
  h.pv = el('div', {});

  // the selection belongs to the exact repository and text it was made for: a change drops it
  function drop() {
    if (st.preview) { st.preview = null; paintPreview(); }
  }
  function say(text, kind) {
    st.message = text ? { text, kind } : null;
    clear(h.msg);
    if (!text) { h.msg.setAttribute('hidden', ''); return; }
    h.msg.removeAttribute('hidden');
    h.msg.setAttribute('role', kind === 'error' ? 'alert' : 'status');
    h.msg.appendChild(doc().createTextNode(text));
  }
  const doc = () => globalThis.document;

  function paintPreview() {
    clear(h.pv);
    const pv = st.preview;
    if (!pv) return;
    h.pv.appendChild(el('h2', {}, 'AI로 보낼 파일'));
    h.pv.appendChild(el('p', { class: 'lead' }, '아래 ' + pv.files.length + '개 파일(' + pv.total + ' bytes)의 내용이 AI로 전송됩니다. 확인한 뒤에만 보냅니다.'));
    h.pv.appendChild(el('ul', {}, pv.files.slice(0, LISTED).map((f) => el('li', {}, [el('code', {}, inline(f && f.path, 200)), ' ', inline(String(f && Number.isSafeInteger(f.bytes) ? f.bytes + ' bytes' : ''), 30)]))));
    h.pv.appendChild(el('button', {
      type: 'button', class: ['btn', 'primary'], id: 'pn-create', 'data-focus-key': 'pn-create', on: { click: onCreate },
    }, '이 파일들을 AI로 보내 계획서 만들기'));
  }

  async function onPreview() {
    if (st.busy) return;
    const text = h.text.value;
    st.text = text;
    if (text.trim() === '') { say('요구를 한 줄로 적어 주세요.', 'error'); return; }
    st.busy = true;
    say('보낼 파일을 확인하는 중…', 'info');
    try {
      const pv = await ctx.post('/api/v1/refine/preview', { repo: st.repo, text }, { timeoutMs: PREVIEW_TIMEOUT_MS, noRetry429: true });
      if (!alive()) return;
      if (!pv || pv.allowed !== true || typeof pv.selection_id !== 'string' || pv.selection_id === '') {
        st.preview = null;
        paintPreview();
        say('이 저장소는 AI로 보내도록 허용되어 있지 않습니다. 서버 정책을 확인하세요.', 'error');
        return;
      }
      st.preview = {
        selectionId: pv.selection_id,
        files: (Array.isArray(pv.files) ? pv.files : []).filter((f) => f && typeof f === 'object'),
        total: Number.isSafeInteger(pv.total_bytes) && pv.total_bytes >= 0 ? pv.total_bytes : 0,
      };
      st.previewText = text;
      st.previewRepo = st.repo;
      say('', 'info');
      paintPreview();
    } catch (err) {
      if (!alive()) return;
      say(msgOf(err), 'error');
    } finally {
      st.busy = false;
    }
  }

  async function onCreate() {
    if (st.busy || !st.preview) return;
    st.busy = true;
    say('AI가 계획서 초안을 만드는 중입니다. 최대 1분 정도 걸립니다…', 'info');
    try {
      const out = await ctx.post('/api/v1/plans',
        { project: st.previewRepo, text: st.previewText, selection_id: st.preview.selectionId },
        { timeoutMs: CREATE_TIMEOUT_MS, noRetry429: true });
      if (!alive()) return;
      const id = out && typeof out.id === 'string' && PLAN_ID_RE.test(out.id) ? out.id : null;
      if (!id) { say('계획서는 만들어졌지만 주소를 알 수 없습니다. 목록에서 확인하세요.', 'error'); return; }
      navigate('#/tasks/plans/' + id);
    } catch (err) {
      if (!alive()) return;
      say(msgOf(err), 'error');
    } finally {
      st.busy = false;
    }
  }

  replaceContent(ctx.root, el('div', { class: ['panel', 'canvas', 'form', 'ui-form-page'] }, [
    el('div', { class: 'ui-page-head' }, el('div', {}, [
      el('h1', { id: 'h-plans-new' }, '새 계획서'),
      el('p', { class: 'ui-sub' }, '한 줄 요구를 적으면 AI가 여러 조각으로 나눈 계획서를 만듭니다. 파일은 미리 보여 드린 것만 AI로 갑니다.'),
    ])),
    el('div', { class: 'field' }, [el('label', { for: 'pn-repo' }, '저장소'), h.repo]),
    el('div', { class: 'field' }, [
      el('label', { for: 'pn-text' }, '요구 (한 줄)'), h.text,
      el('p', { class: 'hint', id: 'pn-hint' }, '예: 헬스체크 엔드포인트를 추가하고 문서를 갱신한다'),
    ]),
    el('button', { type: 'button', class: 'btn', id: 'pn-preview', 'data-focus-key': 'pn-preview', on: { click: onPreview } }, '보낼 파일 미리보기'),
    h.msg,
    h.pv,
  ]));
}

registerView('plans', plansView);
registerView('plans-new', plansNewView);
