// router.js: hash routes and the view registry. It has no DOM access so views
// (loaded by app.js) can import it without a cycle with app.js.
//
// Routes (docs/58 phases 3-4): #/home  #/tasks  #/tasks/ID  #/tasks/new  #/tasks/new/plan  #/projects  #/projects/add
// #/projects/ID  #/connections/tokens #/connections/tokens/NAME #/connections/providers  #/server  #/approvals  #/approvals/ID  #/diff/ID.
// Old addresses (ALIASES below, and the old projects queries translated by translateProjectsQuery) still parse.
// View names: home, tasks, task, new, plan, plans, plans-new, plan-doc (#/plans[/new|/<id>], docs/72, 78; the old #/tasks/plans still opens), projects, project, projects-add, providers, tokens, ops, approvals, approval, diff, login (and notfound).
// tokens and providers are the two tabs of the 연결 screen; ops is the 서버·설정 screen.

import { ID_RE } from './render.js';

const views = new Map();
const NAME_RE = /^[a-z][a-z-]{0,31}$/;
// A project id (the same pattern as SUBJECT_RE in views/projects.js; a test pins that they agree). "add" fits it
// and is the wizard, not a project: the wizard is matched first and a project can never be called "add" here.
export const PROJECT_ID_RE = /^[a-z][a-z0-9-]{0,39}$/;
// A token's name in an address: the same rule as TOKEN_REF_RE of views/tokens.js (test/ia_nav.test.js pins that they agree).
export const TOKEN_REF_RE = /^[a-z][a-z0-9-]{0,39}$/;
// A plan's id in an address: the server's planIDRe (internal/orch/api/plans.go).
export const PLAN_ID_RE = /^p_[0-9a-f]{16}$/;

// registerView(name, fn): fn(ctx) renders into ctx.root (see app.js for ctx).
// Registering again replaces the earlier view.
export function registerView(name, fn) {
  if (typeof name !== 'string' || !NAME_RE.test(name)) throw new Error('registerView: bad name');
  if (typeof fn !== 'function') throw new Error('registerView: fn must be a function');
  views.set(name, fn);
}

export function getView(name) {
  return views.get(name) || null;
}

// shouldRoute: only `#/...` hashes are routes. Other fragments (`#main` from
// the skip link, `#`, empty) must never change the view.
export function shouldRoute(hash) {
  return typeof hash === 'string' && hash.startsWith('#/');
}

// parseRoute maps location.hash to {name, params}. An empty hash (or `#`) is
// the home, and so is the old `#/overview` (docs/58: old addresses keep working); a `#/...` hash that is malformed or unknown is
// {name: 'notfound'}; any other fragment is not a route: null.
export function parseRoute(hash) {
  let h = typeof hash === 'string' ? hash : '';
  const q = h.indexOf('?');
  if (q >= 0) h = h.slice(0, q);
  if (h === '' || h === '#' || h === '#/') return { name: 'home', params: [] };
  if (!h.startsWith('#/')) return null;
  const segs = h.slice(2).split('/');
  if (segs[segs.length - 1] === '') segs.pop();
  const [head0, ...rest0] = segs;
  const bad = { name: 'notfound', params: [] };
  // docs/58: an old head is read as its new address (ALIASES), so every old link keeps working.
  const alias = Object.prototype.hasOwnProperty.call(ALIASES, head0) ? ALIASES[head0].split('/') : null;
  const [head, ...rest] = alias ? [...alias, ...rest0] : segs;
  switch (head) {
    case 'home':
      return rest.length === 0 ? { name: 'home', params: [] } : bad;
    case 'approvals':
      if (rest.length === 0) return { name: 'approvals', params: [] };
      return rest.length === 1 && ID_RE.test(rest[0]) ? { name: 'approval', params: [rest[0]] } : bad;
    case 'plans':
      return planRoute(rest) || bad;
    case 'tasks':
      if (rest.length === 0) return { name: 'tasks', params: [] };
      // the plan screens used to live under #/tasks/plans; the old address keeps working
      if (rest[0] === 'plans') return planRoute(rest.slice(1)) || bad;
      if (rest[0] === 'new') {
        if (rest.length === 1) return { name: 'new', params: [] };
        return rest.length === 2 && rest[1] === 'plan' ? { name: 'plan', params: [] } : bad;
      }
      return rest.length === 1 && ID_RE.test(rest[0]) ? { name: 'task', params: [rest[0]] } : bad;
    case 'connections':
      // #/connections alone opens the first tab (the first step of the setup order)
      if (rest.length === 0) return { name: 'tokens', params: [] };
      // #/connections/tokens/<name>: the token screen with that token's row marked (the home's 토큰 만료 card opens it)
      if (rest.length === 2 && rest[0] === 'tokens') return TOKEN_REF_RE.test(rest[1]) ? { name: 'tokens', params: [rest[1]] } : bad;
      return rest.length === 1 && (rest[0] === 'tokens' || rest[0] === 'providers') ? { name: rest[0], params: [] } : bad;
    case 'server':
      return rest.length === 0 ? { name: 'ops', params: [] } : bad;
    case 'projects':
      if (rest.length === 0) return { name: 'projects', params: [] };
      if (rest.length !== 1) return bad;
      if (rest[0] === 'add') return { name: 'projects-add', params: [] };
      return PROJECT_ID_RE.test(rest[0]) ? { name: 'project', params: [rest[0]] } : bad;
    case 'diff':
      // The file shown is view state (a button), never part of the URL.
      return rest.length === 1 && ID_RE.test(rest[0]) ? { name: 'diff', params: rest } : bad;
    default:
      return bad;
  }
}

// planRoute: the plan screens (docs/72, docs/78): #/plans, #/plans/new, #/plans/<id> (p_ + 16 hex); null when it is none of them.
function planRoute(rest) {
  if (rest.length === 0) return { name: 'plans', params: [] };
  if (rest.length !== 1) return null;
  if (rest[0] === 'new') return { name: 'plans-new', params: [] };
  return PLAN_ID_RE.test(rest[0]) ? { name: 'plan-doc', params: [rest[0]] } : null;
}

// ALIASES: the old first segment of an address -> the segments that replace it. Pinned by test/router.test.js.
export const ALIASES = {
  overview: 'home',
  new: 'tasks/new', // #/new -> #/tasks/new, #/new/plan -> #/tasks/new/plan
  tokens: 'connections/tokens',
  providers: 'connections/providers',
  ops: 'server',
};

// HOME_HASH is the address of the home. canonicalHash returns the address an
// old, empty or tidy-able address is rewritten to (with history.replaceState,
// so the back button does not land on the old one), or null when the hash is
// already the canonical one, not a known route, or not a route at all. The
// query string is kept as it is (the old projects/tasks queries keep working),
// except on the home, which takes none. #/connections alone becomes its first tab.
export const HOME_HASH = '#/home';
export function canonicalHash(hash) {
  if (typeof hash !== 'string') hash = '';
  const r = parseRoute(hash);
  if (!r || r.name === 'notfound') return null;
  if (r.name === 'home') return hash === HOME_HASH ? null : HOME_HASH;
  const q = hash.indexOf('?');
  let query = q >= 0 ? hash.slice(q) : '';
  if (r.name === 'projects') {
    // docs/58 phase 4: #/projects?newproject=1&... and ?newgroup=1&... are the wizard's addresses now
    const t = translateProjectsQuery(query);
    if (t !== null) return '#/projects/add' + t;
  }
  let segs = (q >= 0 ? hash.slice(0, q) : hash).slice(2).split('/');
  if (segs[segs.length - 1] === '') segs.pop();
  if (Object.prototype.hasOwnProperty.call(ALIASES, segs[0])) segs = [...ALIASES[segs[0]].split('/'), ...segs.slice(1)];
  if (segs.length === 1 && segs[0] === 'connections') segs = ['connections', 'tokens'];
  const out = '#/' + segs.join('/') + query;
  return out === hash ? null : out;
}

// translateProjectsQuery turns the query of the old groups-panel links into the query of the wizard:
//   ?newproject=1&provider=P&group=G   -> ?source=new&provider=P&group=G
//   ?newgroup=1&provider=P[&parent=X]  -> ?source=new&provider=P&parent=X   (parent present, empty = top level: the new-group form)
// Returns the new query string ('?...'), or null when the query is not one of these (the list keeps its address).
// Only the shape is read here; the wizard checks every value against its own validators and ignores a bad one.
export function translateProjectsQuery(query) {
  if (typeof query !== 'string' || !query.startsWith('?')) return null;
  let p;
  try { p = new URLSearchParams(query.slice(1)); } catch { return null; }
  const np = p.get('newproject');
  const ng = p.get('newgroup');
  const provider = p.get('provider');
  if ((np === '1') === (ng === '1') || !provider) return null;
  const out = new URLSearchParams();
  out.set('source', 'new');
  out.set('provider', provider);
  if (np === '1') {
    const group = p.get('group');
    if (!group) return null;
    out.set('group', group);
  } else {
    out.set('parent', p.get('parent') || '');
  }
  return '?' + out.toString();
}

// navItem is the main-menu entry a view name highlights.
export function navItem(name) {
  return {
    task: 'tasks', diff: 'tasks', new: 'tasks', plan: 'tasks', plans: 'plans', 'plans-new': 'plans', 'plan-doc': 'plans', approval: 'approvals', project: 'projects', 'projects-add': 'projects',
    tokens: 'connections', providers: 'connections', ops: 'server',
  }[name] || name;
}
