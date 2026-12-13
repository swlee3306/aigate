// projects.js: the project registry (#/projects): the list, "add a project"
// and the AI-transfer switch of a row. Every change is a SIGNED change:
//
//   form -> POST /projects/propose (stores nothing) -> confirmation screen ->
//   passkey signature -> POST /projects/apply -> result
//
// The confirmation screen shows what will change in the browser's own words
// (the fields THIS page sent) next to the server's sentences, and offers the
// signature only when the server's proposal says the same thing: the echoed
// fields equal the ones sent, the server's `change` equals the SHA-256 the
// browser computes itself over the canonical JSON of those fields (the same
// bytes as Go's registrymsg), and the message to sign carries that change.
// Otherwise there is a fixed warning and no sign button.
//
// Every string from the server is a text node (el()); the server's error
// words are never shown, only fixed sentences chosen by code. Nothing is
// stored in the browser, and this view never navigates or reads the clock.
// docs/53 W-D4: the groups panel links open the create form or the new-group form with values chosen
// (nothing is sent; an unknown or wrong-shaped value leaves the plain wizard). docs/58 phase 4: those links
// are #/projects/add?source=new&provider=<id>&group=<path> and ...&parent=<path>; the old
// #/projects?newproject=1&... / ?newgroup=1&... addresses are translated by router.js.
//
// One controller (createProjectsController) holds all the state and the signed-change machinery (propose,
// confirmation, passkey signature, apply, result, the create/link/attach flows, the deletion screens). Three
// screens use it and differ only in what they draw as their home (opts.renderHome): the list (projectsView
// here), the project detail (views/project.js) and the add wizard (views/projects-add.js). The flow screens
// are the same for all three.

import { el, inline, clear, findHostile, errorPane, whyBox, sanitize } from '../render.js';
import { registerView } from '../router.js';
import { replaceContent } from '../shell.js';
import { expiryBanner, foldBanner } from '../expiry.js';
import { skeleton, openDialog, openTextDialog, routeQuery, renderPager, paginate } from '../ui.js';
import {
  signRegistryChange, checkRegistryMessage, sha256Hex, activeSigners, rememberedPasskey, supported, waText,
} from '../webauthn.js';
import {
  PROVIDER_ID_RE, TEMPLATES, PUBLISH_MODES, VISIBILITIES, PROVIDER_KINDS, MAX_GROUP_DEPTH, PARTIAL_STEPS, ORPHAN_ORIGINS, ACTION_CREATE_GROUP, ACTION_CREATE_PROJECT,
  ACTION_LINK_PROJECT, ACTION_ATTACH_REMOTE, validName, validGroupPath, validGitHubOwner, validOwnerForKind, validDescription, validRemotePath, validRemotePathForKind, validBaseUrl,
  makeFlow, confirmPanel, li as factItem, stepStates, stepList, linkStepList, stepLabel, partialInfo, orphanBlock, orphanNotice, hostName, kindOfProvider,
  ERROR_TEXT as W3C_ERROR_TEXT, failureText as w3cFailureText, errorWhy as w3cErrorWhy, isUnknown, cloneText, CLONE_TEXT, CLONE_TIMEOUT_MS, PROVIDER_TIMEOUT_MS, FLOW_TEXT, GROUP_SETTLE_MS,
} from './providers.js';
import { makeDelete, DEL_TEXT } from './delete.js';
import { goTo } from './go.js';

// --- constants shared with the server (TestConstantsAgreeWithWeb compares them) ---

export const SUBJECT_RE = /^[a-z][a-z0-9-]{0,39}$/;
export const KIND_RE = /^[a-z][a-z0-9_-]{0,31}$/;
export const FLAG_RE = /^[a-z][a-z0-9_]{0,31}$/;
// A project path is shown on a signing screen: printable ASCII and Hangul syllables only.
export const PATH_TEXT_RE = /^[\x20-\x7e\uac00-\ud7a3]+$/;
export const MAX_PATH_BYTES = 4096;
export const SUBJECT_MAX = 40;
export const KIND_MAX = 32;
export const ACTION_REGISTER = 'register_project';
export const ACTION_SET_FLAG = 'set_flag';
export const FLAG_AI_CONTEXT = 'ai_context';
// docs/42: the project switches (registrymsg.SwitchFlags) and every name a
// set_flag may carry (registrymsg.SetFlagNames), with their screen labels.
export const SWITCH_FLAGS = ['pr', 'review_openai', 'review_claude', 'review_codex', 'auto_revise', 'merge_on_pass'];
export const SET_FLAG_NAMES = ['ai_context', 'pr', 'review_openai', 'review_claude', 'review_codex', 'auto_revise', 'merge_on_pass'];
export const SWITCH_LABELS = { pr: 'PR 만들기', review_openai: 'AI 리뷰: OpenAI', review_claude: 'AI 리뷰: Claude', review_codex: 'AI 리뷰: Codex', auto_revise: '실패 자동 수정', merge_on_pass: '자동 병합' };
// The detail screen's own names for the switches (docs/58 glossary: 병합 요청). SWITCH_LABELS above keeps the
// server's name (the signed confirmation names the switch the way the server's sentences do).
export const SWITCH_DETAIL_LABELS = { pr: '병합 요청 만들기', review_openai: 'AI 리뷰: OpenAI', review_claude: 'AI 리뷰: Claude', review_codex: 'AI 리뷰: Codex', auto_revise: '실패 자동 수정', merge_on_pass: '자동 병합' };
// Marks of the server's switch sentences (internal/orch/api switchPreview).
export const SWITCH_ON_MARK = '스위치를 켭니다';
export const SWITCH_OFF_MARK = '스위치를 끕니다';

// Marks of the server's two AI sentences (internal/orch/api previewSentences;
// TestConstantsAgreeWithWeb pins them): the preview must say what the browser's
// own AI line says.
export const AI_ON_MARK = '전송될 수 있게 허용합니다';
export const AI_OFF_MARK = 'AI 서비스로 전송되지 않습니다';

const MAX_PREVIEW_LINES = 12;
const MAX_PREVIEW_CHARS = 600;
const MAX_KINDS = 64;
const MAX_GROUPS = 500;
const NAME_MAX_CHARS = 40;
const KEY_PREFIX_CHARS = 64;
const TEMPLATE_TEXT = { basic: 'basic — README, .gitignore, .aigate.yml (검사는 README가 비어 있지 않은지 하나뿐)', go: 'go — Go 모듈, main.go, 시험, .aigate.yml', python: 'python — app.py, pytest 시험, .aigate.yml (표준 라이브러리만)', node: 'node — index.js, 내장 시험(node --test), .aigate.yml (의존성 없음)' , expo: 'expo — React Native(Expo) 앱, jest 시험, GitHub Actions 검사·EAS 빌드 (GitHub 전용)' };
const EXPO_TEMPLATE = 'expo';
const EXPO_SECRET_NOTE = '코드에 고정된 파일들이 첫 커밋으로 들어갑니다. EAS 빌드를 쓰려면 만든 뒤 GitHub 저장소의 Secrets에 EXPO_TOKEN을 직접 넣어야 합니다(이 도구는 토큰 값을 받지 않습니다). 없으면 빌드만 건너뜁니다.';
const PUBLISH_TEXT = { write: '쓰기 — 이 서버가 브랜치를 올릴 수 있음', read: '읽기 — 읽기 전용' };

const utf8Len = (s) => new TextEncoder().encode(s).length;

// --- docs/53 W-D4: a form filled in from the address ------------------------------

export const PREFILL_GROUP_MISSING = '고른 그룹이 이 목록에 없습니다(프로젝트를 만들 권한이 없을 수 있음). 목록에서 고르세요';
export const PREFILL_PARENT_MISSING = '상위 그룹이 이 목록에 없습니다(그룹을 만들 권한이 없을 수 있음). 다시 고르세요';

// parseProjectsQuery: what a #/projects address asks to open (params: URLSearchParams), or null for the
// plain list. {mode: 'project', provider, group} or {mode: 'group', provider, parent ('' = top level)}.
// Only shapes are checked here; the provider and the group must also be in the lists read later.
export function parseProjectsQuery(params) {
  if (!params || typeof params.get !== 'function') return null;
  const np = params.get('newproject');
  const ng = params.get('newgroup');
  const provider = params.get('provider');
  if ((np === '1') === (ng === '1') || typeof provider !== 'string' || !PROVIDER_ID_RE.test(provider)) return null;
  if (np === '1') {
    const group = params.get('group');
    if (typeof group !== 'string' || !(validGroupPath(group) || validGitHubOwner(group))) return null;
    return { mode: 'project', provider, group };
  }
  const parent = params.get('parent');
  if (parent === null || parent === '') return { mode: 'group', provider, parent: '' };
  if (!validGroupPath(parent) || parent.split('/').length >= MAX_GROUP_DEPTH) return null;
  return { mode: 'group', provider, parent };
}

// ADD_SOURCES: the three sources of the add wizard (docs/58 phase 4), in card order.
export const ADD_SOURCES = ['new', 'existing', 'folder'];

// parseAddQuery: what a #/projects/add address asks for (params: URLSearchParams), or null for the plain first step.
// {source: 'new'|'existing'|'folder', provider: id|null, group: string|null, parent: string|null (present, '' = top level), path: string|null}.
// Only shapes are checked here; the provider, the group and the path must also fit the lists and the provider kind read later.
// An unknown source, or none, is the first step (never an error); a value of the wrong shape is dropped.
export function parseAddQuery(params) {
  if (!params || typeof params.get !== 'function') return null;
  const source = params.get('source');
  if (!ADD_SOURCES.includes(source)) return null;
  const pv = params.get('provider');
  const provider = typeof pv === 'string' && PROVIDER_ID_RE.test(pv) ? pv : null;
  const out = { source, provider, group: null, parent: null, path: null };
  if (provider === null) return out;
  if (source === 'new') {
    const g = params.get('group');
    if (typeof g === 'string' && (validGroupPath(g) || validGitHubOwner(g))) out.group = g;
    else if (params.has('parent')) {
      const par = params.get('parent');
      if (par === '' || (validGroupPath(par) && par.split('/').length < MAX_GROUP_DEPTH)) out.parent = par;
    }
  } else if (source === 'existing') {
    const path = params.get('path');
    if (typeof path === 'string' && validRemotePath(path)) out.path = path;
  }
  return out;
}

// --- docs/54 R-D1: 프로젝트 추가 → 제공자 저장소 (a read-only list to pick a repository from) ---------
// GET /api/v1/providers/{id}/repos?search=<s>&page=<n> answers
// {provider, repos: [{path, name, id, private: bool|null, archived: bool|null, added, project}], page, has_more, truncated}
// with at most 50 rows a page (page 1..50). The screen shows 20 rows a page and reads the next server page
// only when the person pages past what is already read. Picking a row opens the EXISTING link form
// (기존 저장소 연결) with the provider and the path filled in: the signed flow after it is unchanged.

// The broker reads the provider (up to 60 s) inside orchd's 70 s: the browser outwaits both, like the group reads.
export const REPO_LIST_TIMEOUT_MS = 80000;
export const REPO_SEARCH_SETTLE_MS = 400;
export const REPO_PAGE_SIZE = 20;
export const REPO_API_PAGE = 50;
export const REPO_API_MAX_PAGE = 50;
// The search the server accepts (R-D2); anything else is refused here and never sent.
export const REPO_SEARCH_RE = /^[A-Za-z0-9 ._/-]{1,100}$/;
export const REPO_TEXT = {
  failed: '저장소 목록을 불러오지 못했습니다',
  empty: '이 토큰으로 볼 수 있는 저장소가 없습니다',
  none: '찾는 저장소가 없습니다',
  badSearch: '검색어는 영문·숫자·공백과 . _ / - 만, 100자까지 쓸 수 있습니다',
  truncated: '일부만 보입니다(GitHub는 500개까지 읽고, 모양이 맞지 않는 경로는 뺌). 찾는 저장소가 없으면 검색하거나 경로를 직접 입력하세요',
  more: '더 있습니다. 다음 쪽을 누르면 이어서 불러옵니다',
  added: '이미 이 서버의 프로젝트입니다',
  archived: '보관된 저장소라 연결할 수 없습니다',
  noProviders: '등록된 제공자가 없습니다. 먼저 제공자를 추가하세요.',
  providersFailed: '제공자 목록을 불러오지 못했습니다',
  badProvider: '제공자를 목록에서 다시 고르세요. 아무것도 보내지 않았습니다',
  badPath: '이 저장소의 경로는 연결할 수 있는 모양이 아닙니다. 아무것도 보내지 않았습니다',
};
const REPO_WHY = {
  provider_unreachable: '제공자에 연결하지 못했습니다. 잠시 후 다시 시도하세요',
  provider_unknown: '등록되지 않은 제공자입니다. 제공자 화면에서 확인하세요',
  provider_rate_limited: '제공자의 요청 한도에 걸렸습니다. 한참 뒤에 다시 시도하세요',
  rate_limited: '요청이 너무 잦습니다. 잠시 후 다시 시도하세요',
  bad_request: '검색어나 쪽 번호가 올바르지 않습니다',
  bad_answer: '서버가 보낸 목록의 모양이 맞지 않습니다',
};

// repoFailWhy: the second line of a failed list read (a fixed sentence, never the server's words).
export function repoFailWhy(err) {
  const code = err && typeof err.code === 'string' ? err.code : '';
  const status = err && typeof err.status === 'number' ? err.status : -1;
  if (Object.prototype.hasOwnProperty.call(REPO_WHY, code)) return REPO_WHY[code];
  if (status === 0) return '서버에 연결하지 못했거나 응답이 늦습니다. 잠시 후 다시 시도하세요';
  if (status === 429) return REPO_WHY.rate_limited;
  if (status === 404) return '서버가 아직 이 목록을 지원하지 않습니다. 경로를 직접 입력하세요';
  return '잠시 후 다시 시도하세요';
}

// repoListPath: the address of one server page of the list. search is '' or a REPO_SEARCH_RE value
// (an empty search sends no key); null for anything else, which is never sent.
export function repoListPath(id, search, page) {
  if (typeof id !== 'string' || !PROVIDER_ID_RE.test(id) || !Number.isSafeInteger(page) || page < 1 || page > REPO_API_MAX_PAGE) return null;
  if (typeof search !== 'string' || (search !== '' && !REPO_SEARCH_RE.test(search))) return null;
  return '/api/v1/providers/' + id + '/repos?' + (search === '' ? '' : 'search=' + encodeURIComponent(search) + '&') + 'page=' + page;
}

// repoRow: a row of the answer as this page may use it, or null. The path goes into the link form, so it
// must already be one the provider's kind accepts (the server skips the others too); every string is only
// ever shown as text. A project id that is not one is not shown.
export function repoRow(x, kind) {
  if (!isObj(x) || !validRemotePathForKind(kind, x.path) || typeof x.name !== 'string' || typeof x.added !== 'boolean') return null;
  const tri = (v) => (v === true || v === false ? v : v === null || v === undefined ? null : undefined);
  const priv = tri(x.private);
  const arch = tri(x.archived);
  if (priv === undefined || arch === undefined) return null;
  const project = x.added && typeof x.project === 'string' && SUBJECT_RE.test(x.project) ? x.project : '';
  return { path: x.path, name: x.name, added: x.added, project, private: priv, archived: arch };
}

// repoPickProblem: why a picked row can not fill the link form (null: it can). The provider must be one of
// the providers this page read and the path one its kind accepts; nothing is sent when it is not.
export function repoPickProblem(providers, id, path) {
  const p = typeof id === 'string' && PROVIDER_ID_RE.test(id) && Array.isArray(providers) ? providers.find((x) => isObj(x) && x.id === id) : null;
  if (!p || !PROVIDER_KINDS.includes(p.kind)) return REPO_TEXT.badProvider;
  if (!validRemotePathForKind(p.kind, path)) return REPO_TEXT.badPath;
  return null;
}

export function isSafeProjectPath(s) {
  return typeof s === 'string' && s.length > 0 && PATH_TEXT_RE.test(s) && utf8Len(s) <= MAX_PATH_BYTES;
}

// The browser waits longer than orchd's worst case for a signed change (the
// broker write limit is 15 s, plus the repository checks): the 15 s default of
// the api layer would let the browser give up first.
const PROJECT_TIMEOUT_MS = 25000;

// --- canonical change (the same bytes as Go's registrymsg.CanonicalChange) ---

export class ChangeError extends Error {
  constructor(why) {
    super(why);
    this.name = 'ChangeError';
  }
}

const SCHEMA = {
  [ACTION_REGISTER]: { path: 's', kind: 's', ai_context: 'b' },
  [ACTION_SET_FLAG]: { flag: 's', value: 'b' },
};

// A string whose canonical JSON could differ between Go and JSON.stringify:
// control characters, DEL, U+2028/9 and lone surrogates.
function checkString(s) {
  for (let i = 0; i < s.length; i++) {
    const c = s.charCodeAt(i);
    if (c < 0x20 || c === 0x7f || c === 0x2028 || c === 0x2029) throw new ChangeError('control character');
    if (c >= 0xd800 && c <= 0xdbff) {
      const d = s.charCodeAt(i + 1);
      if (!(d >= 0xdc00 && d <= 0xdfff)) throw new ChangeError('lone surrogate');
      i++;
    } else if (c >= 0xdc00 && c <= 0xdfff) {
      throw new ChangeError('lone surrogate');
    }
  }
}

// canonicalChange returns {"action":..,"fields":{..sorted..},"subject":..}: no
// whitespace, no HTML escaping, only strings and booleans. It refuses
// whatever registrymsg refuses.
export function canonicalChange(action, subject, fields) {
  if (typeof action !== 'string' || !Object.prototype.hasOwnProperty.call(SCHEMA, action)) throw new ChangeError('unknown action');
  const spec = SCHEMA[action];
  if (typeof subject !== 'string' || !SUBJECT_RE.test(subject)) throw new ChangeError('bad subject');
  if (fields === null || typeof fields !== 'object' || Array.isArray(fields)) throw new ChangeError('bad fields');
  const proto = Object.getPrototypeOf(fields);
  if (proto !== Object.prototype && proto !== null) throw new ChangeError('bad fields');
  const names = Object.keys(fields);
  if (names.length !== Object.keys(spec).length) throw new ChangeError('fields do not match the action');
  for (const name of names) {
    if (!Object.prototype.hasOwnProperty.call(spec, name)) throw new ChangeError('unknown field');
    const v = fields[name];
    if (spec[name] === 'b') {
      if (typeof v !== 'boolean') throw new ChangeError('wrong type');
      continue;
    }
    if (typeof v !== 'string' || v === '') throw new ChangeError('wrong type');
    checkString(v);
    if (name === 'kind' && !KIND_RE.test(v)) throw new ChangeError('bad kind');
    if (name === 'flag' && (!FLAG_RE.test(v) || !SET_FLAG_NAMES.includes(v))) throw new ChangeError('bad flag');
  }
  names.sort();
  const body = names.map((n) => JSON.stringify(n) + ':' + JSON.stringify(fields[n])).join(',');
  return '{"action":' + JSON.stringify(action) + ',"fields":{' + body + '},"subject":' + JSON.stringify(subject) + '}';
}

// computeChange is the `change` hash of a change: lowercase hex SHA-256 of
// canonicalChange. Async because WebCrypto is.
export async function computeChange(action, subject, fields) {
  return sha256Hex(canonicalChange(action, subject, fields));
}

// --- fixed texts -------------------------------------------------------------

// ERROR_TEXT: one fixed sentence per refusal code (D5 plus the orchd ones).
// The server's own words are never shown.
export const ERROR_TEXT = {
  not_signed: '서명이 없는 요청이라 거부되었습니다. 변경은 적용되지 않았습니다.',
  bad_signature: '서명이 올바르지 않아 거부되었습니다. 변경은 적용되지 않았습니다.',
  unknown_signer: '등록되지 않은 서명자의 서명이라 거부되었습니다. 변경은 적용되지 않았습니다.',
  stale_signature: '서명이 만료되었습니다(5분). 변경은 적용되지 않았습니다\n처음부터 다시 진행하세요',
  signers_unavailable: '서버의 서명자 목록을 쓸 수 없습니다. 변경은 적용되지 않았습니다\n관리자에게 알려 주세요',
  request_reused: '이미 사용된 요청이라 거부되었습니다. 변경은 다시 적용되지 않았습니다\n목록을 확인하고 필요하면 새로 시작하세요',
  change_mismatch: '서명한 내용과 서버가 받은 내용이 달라 거부되었습니다. 변경은 적용되지 않았습니다.',
  project_exists: '같은 ID 또는 같은 경로의 프로젝트가 이미 있습니다. 변경은 적용되지 않았습니다.',
  project_unknown: '등록되지 않은 프로젝트입니다. 변경은 적용되지 않았습니다\n목록을 새로 읽어 확인하세요',
  path_not_allowed: '허용된 저장소 폴더 바로 아래의 git 저장소만 등록할 수 있습니다. 변경은 적용되지 않았습니다',
  registry_unavailable: '프로젝트 등록부를 쓸 수 없어 처리하지 못했습니다. 관리자에게 알려 주세요.',
  not_supported: '이 버전에서는 지원하지 않는 변경입니다(AI 전송 허용, PR 만들기, AI 리뷰 스위치만 바꿀 수 있습니다).',
  outcome_unknown: '변경이 적용되었는지 알 수 없습니다. 자동으로 다시 시도하지 않았습니다\n목록을 다시 읽어 확인한 뒤 필요하면 다시 변경하세요',
  project_rate_limited: '프로젝트 변경 요청이 너무 잦습니다. 잠시 후 다시 시도하세요.',
  bad_request: '요청 형식이 올바르지 않아 거부되었습니다. 변경은 적용되지 않았습니다.',
  broker_unavailable: '프로젝트 등록부 서비스에 연결하지 못했습니다. 변경은 적용되지 않았습니다.',
  broker_error: '프로젝트 등록부 서비스가 예상하지 못한 응답을 했습니다\n변경이 적용되었는지 목록에서 확인하세요',
  repos_unavailable: '저장소 목록을 지금 읽을 수 없습니다. 잠시 후 다시 시도하세요.',
};

const has = (o, k) => Object.prototype.hasOwnProperty.call(o, k);

const STATUS_TEXT = {
  403: '이 변경을 할 권한이 없습니다. 변경은 적용되지 않았습니다.',
  404: '찾을 수 없습니다. 변경은 적용되지 않았습니다.',
  429: ERROR_TEXT.project_rate_limited,
};

// checkList: the fixed text for this failure tells the user to look at the list.
export function checkList(err) {
  const code = err && typeof err.code === 'string' ? err.code : '';
  if (code === 'outcome_unknown' || code === 'broker_error' || code === 'project_unknown') return true;
  if (has(ERROR_TEXT, code)) return false;
  const st = err && typeof err.status === 'number' ? err.status : 0;
  return st >= 500;
}

// failureText: the fixed sentence for an ApiError. Unknown codes fall back to
// the HTTP status, never to the server's message.
export function failureText(err) {
  const code = err && typeof err.code === 'string' ? err.code : '';
  if (has(ERROR_TEXT, code)) return ERROR_TEXT[code];
  const st = err && typeof err.status === 'number' ? err.status : 0;
  if (has(STATUS_TEXT, st)) return STATUS_TEXT[st];
  if (st >= 500) return '서버에서 오류가 발생했습니다. 변경이 적용되었는지 목록에서 확인하세요.';
  return '요청을 처리하지 못했습니다. 변경은 적용되지 않았습니다.';
}

const TEXT = {
  mismatch: '서버가 보낸 변경 내용이 화면의 내용과 맞지 않아 서명할 수 없습니다. 아무것도 서명하거나 보내지 않았습니다\n처음부터 다시 하세요. 계속되면 관리자에게 알려 주세요',
  noPasskeySession: '패스키로 로그인한 세션에서만 웹 서명을 할 수 있습니다.',
  noSigner: '로그인한 서명자의 활성 패스키를 찾지 못했습니다.',
  signersFailed: '패스키 목록을 불러오지 못했습니다. 잠시 후 다시 시도하세요.',
  connect: '서버에 연결하지 못했습니다. 아무것도 서명하거나 보내지 않았습니다.',
  unknownOutcome: ERROR_TEXT.outcome_unknown,
  aiOn: 'AI 전송 허용: 예. 이 저장소의 파일 내용이 외부 AI 서비스(OpenAI)로 전송될 수 있습니다.',
};

// --- defaults ----------------------------------------------------------------

// defaultId derives a project id from the folder name of a path.
export function defaultId(path) {
  const base = String(path).split('/').filter(Boolean).pop() || '';
  let id = base.toLowerCase().replace(/[^a-z0-9-]+/g, '-').replace(/^-+|-+$/g, '');
  if (id === '') id = 'project';
  if (!/^[a-z]/.test(id)) id = 'p-' + id;
  return id.slice(0, SUBJECT_MAX);
}

// suggestProjectName is the prefilled project name of a link form, from the repository name
// (registrymsg.SuggestProjectName; TestSuggestProjectNameVectors pins every case from a Go-made file).
// Lower-case A-Z; every run of characters outside [a-z0-9] becomes one `-`; trim `-`; nothing left is
// "project"; not starting with a letter gets "p-"; cut to 40 and trim `-`; one character gets "-x".
// The result is always a valid project name. It is only a suggestion: the person may edit it.
export function suggestProjectName(repo) {
  let s = String(repo).replace(/[A-Z]/g, (c) => String.fromCharCode(c.charCodeAt(0) + 32)).replace(/[^a-z0-9]+/g, '-').replace(/^-+|-+$/g, '');
  if (s === '') s = 'project';
  if (!/^[a-z]/.test(s)) s = 'p-' + s;
  if (s.length > SUBJECT_MAX) s = s.slice(0, SUBJECT_MAX).replace(/-+$/, '');
  if (s.length < 2) s += '-x';
  return s;
}

const NAME_HINT = '소문자로 시작하고 소문자·숫자·하이픈만, 2~40자여야 다음으로 갈 수 있습니다';

const isObj = (x) => x !== null && typeof x === 'object' && !Array.isArray(x);

// --- analysis of a proposal --------------------------------------------------

// analyze checks the server's proposal against what the browser asked for.
// It returns the list of problems (empty = the proposal says what the screen
// says). `sent` is {action, subject, fields}: the page's own values.
async function analyze(sent, resp) {
  const problems = [];
  if (!isObj(resp)) return ['shape'];
  let canon;
  let change;
  try {
    canon = canonicalChange(sent.action, sent.subject, sent.fields);
    change = await computeChange(sent.action, sent.subject, sent.fields);
  } catch {
    return ['own_fields'];
  }
  // the server echoes what was asked, nothing else
  let echoed = '';
  try {
    echoed = canonicalChange(resp.action, resp.subject, resp.fields);
  } catch {
    problems.push('echo');
  }
  if (echoed !== canon) problems.push('echo');
  // its hash is the browser's hash of the fields on screen
  if (resp.change !== change) problems.push('change');
  // the message to sign is canonical and says the same
  let msg = null;
  try {
    msg = checkRegistryMessage(resp.message);
  } catch {
    problems.push('message');
  }
  if (msg) {
    if (msg.action !== sent.action || msg.subject !== sent.subject || msg.change !== change) problems.push('message');
    if (resp.request !== msg.request || resp.issued !== msg.issued) problems.push('message');
  }
  // sentences: a bounded list of plain text
  const pv = resp.preview;
  if (!Array.isArray(pv) || pv.length === 0 || pv.length > MAX_PREVIEW_LINES ||
      pv.some((x) => typeof x !== 'string' || x === '' || x.length > MAX_PREVIEW_CHARS || findHostile(x) !== null)) {
    problems.push('preview');
  }
  const isSwitch = sent.action === ACTION_SET_FLAG && SWITCH_FLAGS.includes(sent.fields.flag);
  const count = (m) => (Array.isArray(pv) ? pv.filter((x) => typeof x === 'string' && x.includes(m)).length : 0);
  if (Array.isArray(pv) && isSwitch) {
    // a switch: exactly one on/off sentence, for the label on screen, and no AI sentence at all
    const want = sent.fields.value ? SWITCH_ON_MARK : SWITCH_OFF_MARK;
    const other = sent.fields.value ? SWITCH_OFF_MARK : SWITCH_ON_MARK;
    const lines = pv.filter((x) => typeof x === 'string' && x.includes(want));
    if (lines.length !== 1 || !lines[0].includes("'" + SWITCH_LABELS[sent.fields.flag] + "'") || count(other) !== 0 ||
        count(AI_ON_MARK) !== 0 || count(AI_OFF_MARK) !== 0) problems.push('preview_switch');
  } else if (Array.isArray(pv)) {
    // the server's AI sentences agree with the browser's own AI line
    const aiNew = sent.action === ACTION_REGISTER ? sent.fields.ai_context : sent.fields.value;
    const on = pv.filter((x) => typeof x === 'string' && x.includes(AI_ON_MARK)).length;
    const off = pv.filter((x) => typeof x === 'string' && x.includes(AI_OFF_MARK)).length;
    if (aiNew ? !(on === 1 && off === 0) : !(off === 1 && on === 0)) problems.push('preview_ai');
  }
  return problems;
}

// --- the view ----------------------------------------------------------------

export const MAX_ORPHANS = 50; // also the home's 중단된 생성·연결 count (views/home.js)
// docs/51 D-5: a path or remote longer than this many characters is cut on its line (about what the
// column holds at 1024px) and opens whole in a dialog; a shorter one is never a button.
export const ID_FULL_AT = 11;
export const PATH_FULL_AT = 16;
export const REMOTE_FULL_AT = 16;
const ORPHAN_AT_RE = /^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$/;

// validOrphan: a half-made project row of the registry list, every member checked
// (they are shown as text, never as markup, and never become an attribute).
export function validOrphan(o) {
  return isObj(o) && typeof o.provider === 'string' && PROVIDER_ID_RE.test(o.provider) && validRemotePath(o.project) &&
    (o.project_id === null || (Number.isSafeInteger(o.project_id) && o.project_id > 0)) && PARTIAL_STEPS.includes(o.step) &&
    typeof o.at === 'string' && ORPHAN_AT_RE.test(o.at);
}

// validCloneResult: the `clone` member of a create answer.
function validCloneResult(c) {
  if (!isObj(c) || typeof c.status !== 'string' || typeof c.code !== 'string' || !/^[a-z_]{1,40}$/.test(c.code)) return { status: 'failed', code: 'other' };
  return { status: c.status, code: c.code };
}

// policyLimits: what the policy (GET /api/v1/policy) allows each switch to do, or null when that
// is not known (no policy file, a failed read, an unexpected shape). The effect of a switch is
// always policy AND switch: a switch the policy does not allow changes nothing.
export function policyLimits(r) {
  if (!isObj(r) || typeof r.hash !== 'string' || r.hash === '' || !Array.isArray(r.allowlist)) return null;
  const allow = r.allowlist.filter((x) => typeof x === 'string');
  // absent: the server's default reviewer list (policy.DefaultReviewers)
  const revs = Array.isArray(r.ai_review_reviewers) ? r.ai_review_reviewers.filter((x) => typeof x === 'string') : ['openai'];
  const pr = allow.includes('draft_pr');
  const review = pr && allow.includes('ai_review');
  return { pr, review_openai: review && revs.includes('openai'), review_claude: review && revs.includes('claude'), review_codex: review && revs.includes('codex'), auto_revise: allow.includes('auto_revise'), merge_on_pass: review && revs.length > 0 };
}

// switchesOf: a row's switches; a row without them (an older server) reads every switch as on, except
// auto_revise (docs/66) and merge_on_pass (docs/69), which are off unless the row says true.
export function switchesOf(p) {
  const sw = isObj(p.switches) ? p.switches : {};
  const out = {};
  for (const f of SWITCH_FLAGS) out[f] = f === 'auto_revise' || f === 'merge_on_pass' ? sw[f] === true : sw[f] !== false;
  return out;
}

// createProjectsController(ctx, opts): the state and the flows of the three project screens.
//   opts.mode        'list' (default) | 'detail' | 'add'
//   opts.renderHome  (ctl) => node: what the screen draws when no flow is open (step 'list'); the list draws its table here
//   opts.renderLoading (ctl) => node, optional
//   opts.setQuery    (hash) => void, add mode: the wizard writes its address (pushState); tests inject
// It returns ctl: the handle the home renderers use; ctl.ready resolves when the first read is done.
export function createProjectsController(ctx, opts) {
  opts = opts || {};
  const mode = opts.mode === 'detail' || opts.mode === 'add' ? opts.mode : 'list';
  ctx.setCrumb('프로젝트');
  const st = {
    step: 'loading', // loading | list | candidates | form | confirm | result
    list: null,
    listFailed: null,
    note: null, // {text, error}
    cands: null,
    kinds: [],
    form: null, // persistent controls of the register form
    sent: null, // {action, subject, fields}: what this page asked for
    view: null, // for a set_flag: {path, old} of the list row it came from
    resp: null,
    problems: [],
    signer: null,
    signerNote: null,
    busy: false,
    result: null, // {error, text}
    orphans: [], // half-made or half-linked repositories the server remembers (shape-checked rows only)
    regProviders: [], // the providers of the registry list: the kind of an orphan's provider
    policy: null, // docs/42: policyLimits() of GET /policy, null while unknown
    offAsk: null, // {id, flag, key}: the switch whose "turn off" dialog is open or running
    offBusy: false,
    menu: null, // docs/44: the id of the row whose ⋯ menu is open
    source: 'folder', // docs/54 R-D1: the tab of 프로젝트 추가 (folder | provider)
    folderNote: null, // {error, text, retry}: the 서버 폴더 tab when there is no form to show
  };
  // docs/54 R-D1: the 제공자 저장소 tab. `query` is what the rows were read for ({id, search}); the select
  // and the search input persist across repaints. Rows of every server page read so far, in order.
  const rp = {
    provStatus: 'idle', // idle | loading | ok | none | failed
    provErr: null,
    status: 'idle', // idle | loading | ok | failed | bad (a search the server would refuse)
    err: null,
    note: null, // a picked row that could not fill the form
    sel: null,
    input: null,
    provider: '',
    search: '',
    query: null,
    rows: [],
    seen: new Set(),
    apiPage: 0,
    hasMore: false,
    truncated: false,
    capped: false,
    dropped: 0,
    page: 1,
    want: 1,
    seq: 0,
    want0: null, // {provider, path} from the address, used once the providers are read
  };
  let repoTimer = null; // the settle timer of the search input and the provider select
  // W3c: a new group or project (providers.js holds the signed-change flow). W3e: `lk` is the
  // link ("기존 저장소 연결") or attach ("저장소 연결") form.
  const cp = { providers: [], f: null, g: null, groups: null, truncated: false, groupsErr: null, groupsSeq: 0, which: 'create', clone: null, cloneBusy: false, pendingGroup: null, keyFailed: false };
  const lk = { mode: 'link', f: null, row: null };
  let groupTimer = null; // the settle timer of the provider select
  // The kind of a provider (gitlab | github) from the lists this page has read; undefined when not known.
  const kindFor = (id) => kindOfProvider(cp.providers, id) || kindOfProvider(st.regProviders, id);
  const flow = makeFlow(ctx, {
    onChange: onFlowChange,
    onResult: onFlowResult,
    prepare: prepareResult,
    kindOf: (sent) => kindFor(sent.action === ACTION_CREATE_GROUP ? sent.subject : sent.fields.provider),
  });
  // W3f: the deletion screens (delete.js) draw themselves into the `del` step.
  const del = makeDelete(ctx, {
    paint: () => { if (del.active) st.step = 'del'; paint(); },
    rows: () => st.list || [],
    providers: () => [...cp.providers, ...st.regProviders],
    reload: () => loadList(),
    toList: () => { toList(); },
  });
  let signerP = null;
  // docs/51 phase 3: how the person left each warning banner (open or shut) survives repaints
  const folds = { expiry: {}, orphans: {} };
  let offDlg = null; // the open "turn this switch off?" dialog
  ctx.onLeave(() => { if (offDlg) offDlg.close('leave'); });
  let expiry = null; // {rows, warn}: the tokens that are due, for the banner on top of the list
  let listSeq = 0; // list loads: a newer load or an apply makes older answers stale
  let propSeq = 0; // proposals: a cancel or a newer proposal makes older answers stale
  const gone = () => !!(ctx.signal && ctx.signal.aborted);
  let triggers = new Map(); // docs/44: row id -> its ⋯ button as last painted
  let menuRefs = null; // {id, trigger, menu, wrap, items} of the open menu as last painted
  let menuEvt = null; // the last click that went through the open menu (not an outside click)
  if (mode === 'list') {
    const d = globalThis.document, w = globalThis.window;
    const opt = ctx.signal ? { signal: ctx.signal } : undefined;
    if (d && typeof d.addEventListener === 'function') {
      d.addEventListener('click', onDocClick, opt);
      d.addEventListener('keydown', onDocKey, opt);
    }
    if (w && typeof w.addEventListener === 'function') {
      w.addEventListener('scroll', () => placeMenu(), { capture: true, passive: true, ...(opt || {}) });
      w.addEventListener('resize', () => placeMenu(), opt);
    }
  }

  function paint() {
    replaceContent(ctx.root, render());
    if (st.step !== 'list') menuRefs = null;
    placeMenu();
  }

  // ---- list ----
  async function loadList() {
    const my = ++listSeq;
    try {
      const r = await ctx.get('/api/v1/projects/registry');
      if (gone() || my !== listSeq) return;
      st.list = r && Array.isArray(r.projects) ? r.projects.filter(isObj) : [];
      st.orphans = r && Array.isArray(r.orphans) ? r.orphans.filter(validOrphan).slice(0, MAX_ORPHANS) : [];
      st.regProviders = r && Array.isArray(r.providers) ? r.providers.filter((x) => isObj(x) && PROVIDER_KINDS.includes(x.kind)).slice(0, 50) : [];
      st.listFailed = null;
    } catch (err) {
      if (gone() || my !== listSeq) return;
      st.listFailed = err;
    }
    if (st.step === 'loading' || st.step === 'list') {
      st.step = 'list';
      paint();
    }
  }

  // loadExpiry reads the token list once per visit for the expiry banner. The
  // banner is a convenience: a failure here is silent and never blocks the page.
  async function loadExpiry() {
    try {
      const r = await ctx.get('/api/v1/settings/tokens');
      if (gone() || !isObj(r) || !Array.isArray(r.tokens)) return;
      expiry = { rows: r.tokens.filter(isObj).slice(0, 200), warn: r.warn_days };
      if (st.step === 'list') paint();
    } catch {
      // no banner
    }
  }

  // loadPolicy reads the policy limits once per visit (docs/42). A failure only hides the
  // "정책에서 허용되지 않음" marks: the server applies policy AND switch whatever this page shows.
  async function loadPolicy() {
    try {
      const r = await ctx.get('/api/v1/policy');
      if (gone()) return;
      st.policy = policyLimits(r);
      if (st.step === 'list') paint();
    } catch {
      // unknown
    }
  }

  // ---- docs/42: project switches ----
  // Turning a switch ON is a signed set_flag (the confirmation screen); OFF is one line here and
  // POST /projects/disable (no signature: it only takes capability away).
  function onSwitch(p, flag, on, key) {
    if (st.busy || st.offBusy) return;
    if (on) {
      askOff(p, flag, key);
      return;
    }
    st.offAsk = null;
    propose({ action: ACTION_SET_FLAG, subject: p.id, fields: { flag, value: true } }, { path: typeof p.path === 'string' ? p.path : '', old: false });
  }

  // askOff (docs/51 D-8): turning a switch off signs nothing, so it is a plain confirmation in a
  // dialog. The menu closes first; closing the dialog any way but "끄기" sends nothing, and focus
  // goes back to the row's ⋯ button.
  function askOff(p, flag, key) {
    if (offDlg) return;
    const label = SWITCH_LABELS[flag];
    st.offAsk = { id: p.id, flag, key };
    st.note = null;
    st.menu = null;
    paint();
    offDlg = openDialog({
      title: "'" + label + "' 스위치를 끌까요?",
      size: 'sm',
      body: el('p', { 'data-ask': 'off' }, [
        el('span', { class: 'mono' }, inline(p.id, 64)), ' 프로젝트에서 바로 꺼집니다. 다시 켜려면 패스키 승인이 필요합니다',
      ]),
      returnFocusTo: triggers.get(key),
      actions: [{ label: '취소' }, { label: '끄기', kind: 'primary', onClick: () => { confirmOff(); } }],
      onClose: () => {
        offDlg = null;
        if (!st.offBusy) st.offAsk = null;
        const t = triggers.get(key);
        if (t && typeof t.focus === 'function' && !gone()) t.focus();
      },
    });
  }

  async function confirmOff() {
    const ask = st.offAsk;
    if (!ask || st.offBusy || st.busy) return;
    st.offBusy = true;
    st.note = null;
    paint();
    const label = SWITCH_LABELS[ask.flag];
    try {
      await ctx.post('/api/v1/projects/disable', { id: ask.id, flag: ask.flag }, { noRetry429: true, timeoutMs: PROJECT_TIMEOUT_MS });
      if (gone()) return;
      st.note = { error: false, text: "'" + label + "' 꺼짐 (" + ask.id + '). 다시 켜려면 누른 뒤 패스키로 승인하세요' };
    } catch (err) {
      if (gone()) return;
      const unknown = (err && err.code === 'outcome_unknown') || (err && err.status === 0);
      st.note = { error: true, text: unknown ? TEXT.unknownOutcome : failureText(err) };
    }
    st.offBusy = false;
    st.offAsk = null;
    paint();
    focusTrigger(ask.key);
    await loadList();
  }

  // backToList is the way out of a result: it always shows a freshly read list.
  async function backToList() {
    toList();
    if (mode === 'add') { // the wizard returns to its first step at once; the list is still read again (the kinds of providers, the added marks)
      await loadList();
      return;
    }
    st.step = 'loading';
    paint();
    await loadList();
  }

  function toList() {
    propSeq++; // a proposal still in flight is for an abandoned change
    flow.reset();
    del.reset();
    cp.f = null;
    cp.g = null;
    lk.f = null;
    lk.row = null;
    cp.groups = null;
    cp.groupsSeq++;
    if (groupTimer !== null) {
      clearTimeout(groupTimer);
      groupTimer = null;
    }
    cp.clone = null;
    resetRepos();
    st.source = 'folder';
    st.folderNote = null;
    st.step = 'list';
    st.note = null;
    st.sent = null;
    st.resp = null;
    st.busy = false;
    st.form = null;
    if (!st.offBusy) st.offAsk = null;
    if (mode === 'add' && typeof opts.setQuery === 'function') opts.setQuery('#/projects/add'); // the first step has no query
    paint();
  }

  // goDetail: a finished add opens the new project (docs/58 phase 4); the id is the one this page sent and passed SUBJECT_RE.
  function goDetail(id) {
    if (typeof id !== 'string' || !SUBJECT_RE.test(id)) return;
    goTo(ctx, '#/projects/' + id + '?added=1');
  }

  // The button that leaves a result screen. The list and the detail reload what they show; the add wizard goes to the new
  // project after a success and back to its first step after a failure.
  function backButton(ok, subject) {
    if (mode === 'add' && ok) {
      return el('p', {}, [el('button', { type: 'button', class: ['btn', 'primary'], 'data-focus-key': 'back', on: { click: () => goDetail(subject) } }, '프로젝트 보기')]);
    }
    const label = mode === 'list' ? '목록으로' : mode === 'detail' ? '프로젝트로 돌아가기' : '처음으로';
    return el('p', {}, [el('button', { type: 'button', class: ['btn', 'primary'], 'data-focus-key': 'back', on: { click: backToList } }, label)]);
  }

  // A finished add with nothing left to look at goes to the new project by itself (docs/58 phase 4). A clone that failed,
  // an attach key that could not be placed or a failed result stays on its screen, with the button above.
  function maybeGoDetail(sent, ok) {
    if (mode !== 'add' || !ok || gone()) return;
    if (sent.action === ACTION_CREATE_GROUP) return;
    if ((sent.action === ACTION_CREATE_PROJECT || sent.action === ACTION_LINK_PROJECT) && !(cp.clone && cp.clone.state === 'ok')) return;
    if (sent.action === ACTION_ATTACH_REMOTE && cp.keyFailed) return;
    goDetail(sent.subject);
  }

  // ---- register: candidates and form ----
  // docs/54 R-D1: the screen opens on the 서버 폴더 tab (the form as before). With nothing to register,
  // or when the folders could not be read, that tab says so in place of the form (it used to go back to the
  // list), so the 제공자 저장소 tab stays one click away. The answer only moves the screen when the person
  // is still waiting on that tab.
  async function startRegister() {
    if (st.busy) return;
    st.busy = true;
    st.note = null;
    st.source = 'folder';
    st.form = null;
    st.folderNote = null;
    st.step = 'candidates';
    paint();
    let r;
    try {
      r = await ctx.get('/api/v1/projects/candidates');
    } catch (err) {
      if (gone()) return;
      st.busy = false;
      st.folderNote = { error: true, text: failureText(err), retry: true };
      if (st.step === 'candidates') st.step = 'form';
      paint();
      return;
    }
    if (gone()) return;
    st.busy = false;
    const cands = r && Array.isArray(r.candidates) ? r.candidates.filter((c) => isObj(c) && isSafeProjectPath(c.path)) : [];
    const kinds = r && Array.isArray(r.kinds) ? r.kinds.filter((k) => typeof k === 'string' && KIND_RE.test(k)).slice(0, MAX_KINDS) : [];
    st.cands = cands;
    st.kinds = kinds;
    if (cands.length === 0 || kinds.length === 0) {
      st.folderNote = {
        error: false,
        text: cands.length === 0 ? '등록할 수 있는 저장소가 없습니다. 허용된 저장소 폴더 바로 아래의 git 저장소만 나타납니다.'
          : '고를 수 있는 종류가 없습니다. 정책에 종류(클래스)가 있어야 합니다.',
      };
    } else {
      st.form = buildForm();
    }
    if (st.step === 'candidates') st.step = 'form';
    paint();
  }

  // ---- docs/54 R-D1: the 제공자 저장소 picker (step 2 of the add wizard, source 'existing') ----
  function showRepos() {
    if (st.source === 'provider' && st.step === 'repos') return;
    st.source = 'provider';
    st.note = null;
    st.step = 'repos';
    paint();
    if (rp.provStatus === 'idle' || rp.provStatus === 'failed') loadRepoProviders();
  }

  function focusKey(key) {
    const find = (n) => {
      if (n.nodeType === 1 && n.getAttribute('data-focus-key') === key) return n;
      for (const c of n.childNodes || []) {
        const f = find(c);
        if (f) return f;
      }
      return null;
    };
    const t = find(ctx.root);
    if (t && typeof t.focus === 'function') t.focus();
  }

  function clearRepoTimer() {
    if (repoTimer !== null) {
      clearTimeout(repoTimer);
      repoTimer = null;
    }
  }

  // resetRepos: leaving 프로젝트 추가 forgets the rows (a link made meanwhile changes what they say); the
  // chosen provider and the typed search are kept for the next visit of the tab.
  function resetRepos() {
    clearRepoTimer();
    rp.seq++;
    Object.assign(rp, {
      provStatus: 'idle', provErr: null, status: 'idle', err: null, note: null, sel: null, input: null, query: null,
      rows: [], seen: new Set(), apiPage: 0, hasMore: false, truncated: false, capped: false, dropped: 0, page: 1, want: 1, want0: null,
    });
  }

  async function loadRepoProviders() {
    const my = ++rp.seq;
    rp.provStatus = 'loading';
    rp.provErr = null;
    paintRepos();
    let r;
    try {
      r = await ctx.get('/api/v1/providers');
    } catch (err) {
      if (gone() || my !== rp.seq) return;
      rp.provStatus = 'failed';
      rp.provErr = err;
      paintRepos();
      return;
    }
    if (gone() || my !== rp.seq) return;
    const provs = r && Array.isArray(r.providers) ? r.providers.filter(usableProvider).slice(0, 50) : [];
    if (provs.length === 0) {
      rp.provStatus = 'none';
      paintRepos();
      return;
    }
    cp.providers = provs;
    rp.provStatus = 'ok';
    rp.sel = el('select', { id: 'rp-provider', 'data-focus-key': 'rp-provider', on: { change: scheduleRepos } },
      provs.map((p) => el('option', { value: p.id }, inline(p.id, 64) + ' — ' + hostName(p.kind) + ' — ' + inline(p.base_url, 80))));
    rp.sel.value = provs.some((p) => p.id === rp.provider) ? rp.provider : provs[0].id;
    rp.input = el('input', {
      type: 'search', id: 'rp-search', class: 'ui-rp-search', autocomplete: 'off', spellcheck: 'false', autocapitalize: 'off', maxlength: '100',
      placeholder: '경로나 이름 일부', 'aria-describedby': 'rp-search-hint', 'data-focus-key': 'rp-search',
      on: { input: scheduleRepos, keydown: onSearchKey },
    });
    rp.input.value = rp.search;
    // an address that named a repository (?source=existing&provider=&path=): the link form opens filled in when both fit
    const want = rp.want0;
    rp.want0 = null;
    if (want) {
      const why = repoPickProblem(cp.providers, want.provider, want.path);
      if (!why) {
        openLinkForm(want.provider, want.path);
        return;
      }
      queryRepos();
      rp.note = why; // after queryRepos (it clears the note): the picker opens with the reason
      paintRepos();
      return;
    }
    queryRepos();
  }

  function onSearchKey(e) {
    if (!e || e.key !== 'Enter') return;
    if (typeof e.preventDefault === 'function') e.preventDefault();
    queryRepos();
  }

  // The provider select fires a change per arrow key and the search one per letter: the read waits until
  // they have been quiet for REPO_SEARCH_SETTLE_MS (Enter reads at once).
  function scheduleRepos() {
    clearRepoTimer();
    repoTimer = setTimeout(() => {
      repoTimer = null;
      if (!gone() && st.step === 'repos') queryRepos();
    }, REPO_SEARCH_SETTLE_MS);
  }

  // queryRepos: read page 1 for the chosen provider and search, unless those rows are already here.
  function queryRepos() {
    clearRepoTimer();
    if (!rp.sel || !rp.input) return;
    const id = rp.sel.value;
    const typed = typeof rp.input.value === 'string' ? rp.input.value : '';
    const search = typed.trim();
    rp.provider = id;
    rp.search = typed;
    rp.note = null;
    if (search !== '' && !REPO_SEARCH_RE.test(search)) {
      rp.seq++; // an answer still on its way is for another search
      rp.query = null;
      rp.status = 'bad';
      paintRepos();
      return;
    }
    if (rp.query && rp.query.id === id && rp.query.search === search && (rp.status === 'ok' || rp.status === 'loading')) {
      paintRepos();
      return;
    }
    rp.query = { id, search };
    Object.assign(rp, { rows: [], seen: new Set(), apiPage: 0, hasMore: false, truncated: false, capped: false, dropped: 0, page: 1, want: 1 });
    fetchRepoPage(1);
  }

  // fetchRepoPage reads server page k of the current query and adds its rows. It goes on to the next
  // server page by itself only while the screen page asked for is not full and the server said there is more.
  async function fetchRepoPage(k) {
    const q = rp.query;
    const kind = q ? kindFor(q.id) : undefined;
    const path = q && kind ? repoListPath(q.id, q.search, k) : null;
    if (path === null) {
      if (q && k > REPO_API_MAX_PAGE) rp.capped = true;
      rp.hasMore = false;
      paintRepos();
      return;
    }
    const my = ++rp.seq;
    rp.status = 'loading';
    rp.err = null;
    paintRepos();
    let r;
    try {
      r = await ctx.get(path, { noRetry429: true, timeoutMs: REPO_LIST_TIMEOUT_MS });
    } catch (err) {
      if (gone() || my !== rp.seq) return;
      rp.status = 'failed';
      rp.err = err;
      paintRepos();
      return;
    }
    if (gone() || my !== rp.seq) return;
    if (!isObj(r) || r.provider !== q.id || r.page !== k || !Array.isArray(r.repos) || typeof r.has_more !== 'boolean' || typeof r.truncated !== 'boolean') {
      rp.status = 'failed';
      rp.err = { code: 'bad_answer' };
      paintRepos();
      return;
    }
    const raw = r.repos.slice(0, REPO_API_PAGE);
    for (const x of raw) {
      const row = repoRow(x, kind);
      if (row === null) rp.dropped++;
      else if (!rp.seen.has(row.path)) { // a row that moved to a later server page between two reads shows once
        rp.seen.add(row.path);
        rp.rows.push(row);
      }
    }
    rp.apiPage = k;
    rp.truncated = rp.truncated || r.truncated || r.repos.length > REPO_API_PAGE;
    rp.hasMore = r.has_more && k < REPO_API_MAX_PAGE;
    rp.capped = r.has_more && k >= REPO_API_MAX_PAGE;
    rp.status = 'ok';
    if (rp.rows.length < rp.want * REPO_PAGE_SIZE && rp.hasMore && raw.length > 0) {
      fetchRepoPage(k + 1);
      return;
    }
    rp.page = Math.min(rp.want, repoPages());
    paintRepos();
  }

  // The screen pages: what is read so far, plus one more while the server has more.
  const repoPages = () => Math.max(1, Math.ceil(rp.rows.length / REPO_PAGE_SIZE)) + (rp.hasMore ? 1 : 0);

  function onRepoPage(n) {
    if (rp.status === 'loading') return;
    rp.want = n;
    rp.note = null;
    if (rp.rows.length >= n * REPO_PAGE_SIZE || !rp.hasMore) {
      rp.page = Math.min(n, repoPages());
      paintRepos();
      return;
    }
    fetchRepoPage(rp.apiPage + 1);
  }

  function retryRepos() {
    if (rp.provStatus !== 'ok') {
      loadRepoProviders();
      return;
    }
    if (!rp.query || rp.apiPage === 0) {
      rp.query = null;
      queryRepos();
      return;
    }
    fetchRepoPage(rp.apiPage + 1);
  }

  // pickRepo: a row was chosen. The provider is the one the rows were read for (not a newer choice in the
  // select). Both values pass the link form's own validators first; then the existing form opens filled in.
  function pickRepo(row) {
    if (flow.busy || st.step !== 'repos' || !rp.query || row.added || row.archived === true) return;
    const why = repoPickProblem(cp.providers, rp.query.id, row.path);
    if (why) {
      rp.note = why;
      paintRepos();
      return;
    }
    clearRepoTimer();
    openLinkForm(rp.query.id, row.path);
  }

  // openLinkForm: the existing link form (기존 저장소 가져오기) with the provider and the path filled in.
  function openLinkForm(providerId, path) {
    lk.mode = 'link';
    lk.row = null;
    lk.f = buildRemoteForm();
    lk.f.provider.value = providerId;
    lk.f.remote.value = path;
    st.note = null;
    st.step = 'lk_form';
    updateDerived(); // the project name: suggested from the repository name, editable
    paint();
  }

  // paintRepos repaints the picker (only while it is on screen) and keeps the caret of the search input.
  function paintRepos() {
    if (st.step !== 'repos') return;
    const d = globalThis.document;
    const a = d ? d.activeElement : null;
    const s = rp.input;
    const range = s && a === s && typeof a.selectionStart === 'number' ? [a.selectionStart, a.selectionEnd] : null;
    paint();
    if (range && typeof s.setSelectionRange === 'function') s.setSelectionRange(range[0], range[1]);
    if (s && a === s && d.activeElement !== s && typeof s.focus === 'function') s.focus();
  }

  function buildForm() {
    const f = {};
    f.cand = el('select', { id: 'p-cand', 'data-focus-key': 'cand', on: { change: () => { f.id.value = defaultId(st.cands[Number(f.cand.value)].path); } } },
      st.cands.map((c, i) => el('option', { value: String(i) }, inline(c.path, 200))));
    f.cand.value = '0';
    f.id = el('input', { type: 'text', id: 'p-id', class: 'mono', autocomplete: 'off', spellcheck: 'false', maxlength: String(SUBJECT_MAX), 'data-focus-key': 'id' });
    f.id.value = defaultId(st.cands[0].path);
    f.kind = el('select', { id: 'p-kind', 'data-focus-key': 'kind' }, st.kinds.map((k, i) => el('option', { value: String(i) }, k)));
    f.kind.value = '0';
    f.ai = el('input', { type: 'checkbox', id: 'p-ai', 'data-focus-key': 'ai' });
    f.ai.checked = false; // default: the repository's contents are NOT sent to an AI service
    f.problem = el('p', { class: ['note', 'err'], role: 'alert' });
    f.problem.hidden = true;
    return f;
  }

  function formProblem(f, text) {
    clear(f.problem);
    if (text) f.problem.append(text);
    f.problem.hidden = !text;
  }

  function submitForm() {
    const f = st.form;
    if (!f || st.busy) return;
    const cand = st.cands[Number(f.cand.value)];
    const kind = st.kinds[Number(f.kind.value)];
    const subject = typeof f.id.value === 'string' ? f.id.value.trim() : '';
    if (!cand || !isSafeProjectPath(cand.path)) return formProblem(f, '저장소를 목록에서 고르세요.');
    if (!SUBJECT_RE.test(subject)) {
      return formProblem(f, '프로젝트 ID는 소문자로 시작하고 소문자·숫자·하이픈만 써서 40자 이내로 적으세요.');
    }
    if (kind === undefined) return formProblem(f, '종류를 목록에서 고르세요.');
    formProblem(f, '');
    propose({ action: ACTION_REGISTER, subject, fields: { path: cand.path, kind, ai_context: f.ai.checked === true } });
  }

  // ---- propose -> confirmation ----
  async function propose(sent, view) {
    if (st.busy) return;
    st.busy = true;
    st.note = null;
    const my = ++propSeq;
    st.view = view || null;
    if (st.step === 'list') paint(); // disables the reload button while the proposal is out
    let resp;
    try {
      resp = await ctx.post('/api/v1/projects/propose', sent, { noRetry429: true, timeoutMs: PROJECT_TIMEOUT_MS });
    } catch (err) {
      if (gone() || my !== propSeq) return; // left or cancelled: toList already cleared busy
      st.busy = false;
      const text = err && err.status === 0 ? TEXT.connect : failureText(err);
      if (st.form && st.step === 'form') {
        formProblem(st.form, text);
        paint();
      } else {
        st.note = { error: true, text };
        paint();
      }
      return;
    }
    if (gone() || my !== propSeq) return;
    st.problems = await analyze(sent, resp);
    if (gone() || my !== propSeq) return;
    st.sent = sent;
    st.resp = resp;
    st.step = 'confirm';
    st.busy = false;
    st.signer = null;
    st.signerNote = null;
    paint();
    if (st.problems.length === 0) await resolveSignerOnce(sent);
  }

  async function resolveSignerOnce(sent) {
    if (!supported()) {
      st.signerNote = waText('unsupported');
    } else {
      try {
        if (!signerP) signerP = resolveSigner(ctx);
        const s = await signerP;
        if (s.error) {
          signerP = null;
          st.signerNote = s.error;
        } else {
          st.signer = s;
          st.signerNote = '승인에 쓸 패스키: ' + inline(s.id, 64);
        }
      } catch {
        signerP = null;
        st.signerNote = TEXT.signersFailed;
      }
    }
    if (gone() || st.sent !== sent || st.step !== 'confirm') return;
    paint();
  }

  const canSign = () => st.step === 'confirm' && !st.busy && st.problems.length === 0 && !!st.signer && !!st.resp && supported();

  async function onSign() {
    if (!canSign()) return; // also a double click: busy is set below, before any await
    const cur = { sent: st.sent, resp: st.resp };
    st.busy = true;
    st.note = { error: false, text: '패스키 확인을 기다리는 중…' };
    paint();
    let signature;
    try {
      signature = await signRegistryChange(cur.resp.message, st.signer);
    } catch (err) {
      if (gone() || st.resp !== cur.resp) return;
      st.busy = false;
      st.note = { error: true, text: err && err.name === 'WebAuthnError' ? waText(err.code) : waText('authenticator_failed') };
      paint();
      return;
    }
    // The user left while the passkey prompt was open: drop the signature, send nothing.
    if (gone() || st.resp !== cur.resp) return;
    const body = {
      action: cur.sent.action, subject: cur.sent.subject, fields: cur.sent.fields,
      change: cur.resp.change, request: cur.resp.request, issued: cur.resp.issued, signature,
    };
    // From here the proposal is spent: whatever the answer, it is never signed or sent again.
    listSeq++; // a list load that started before this change must not paint over the next one
    st.step = 'result';
    st.note = null;
    st.result = { error: false, text: '서버로 변경을 보내는 중…', pending: true };
    paint();
    try {
      await ctx.post('/api/v1/projects/apply', body, { noRetry429: true, timeoutMs: PROJECT_TIMEOUT_MS });
    } catch (err) {
      if (gone()) return;
      const unknown = (err && err.code === 'outcome_unknown') || (err && err.status === 0);
      st.busy = false;
      st.result = { error: true, text: unknown ? TEXT.unknownOutcome : failureText(err) };
      paint();
      // Every fixed text that tells the user to check the list also reads it again.
      if (unknown || checkList(err)) await loadList();
      return;
    }
    if (gone()) return;
    st.busy = false;
    const swFlag = cur.sent.action === ACTION_SET_FLAG && SWITCH_FLAGS.includes(cur.sent.fields.flag) ? cur.sent.fields.flag : null;
    st.result = {
      error: false,
      text: cur.sent.action === ACTION_REGISTER ? '프로젝트를 등록했습니다.'
        : swFlag ? "'" + SWITCH_LABELS[swFlag] + "' " + (cur.sent.fields.value ? '켜짐. 정책이 허용하는 범위에서 다음 작업부터 동작합니다' : '꺼짐')
          : 'AI 전송 허용 설정을 변경했습니다.',
    };
    paint();
    await loadList();
    if (cur.sent.action === ACTION_REGISTER) maybeGoDetail(cur.sent, true);
  }

  // ---- W3c: new project and new group ----
  function onFlowChange() {
    if (st.step === 'x_confirm' && (flow.phase === 'sending' || flow.phase === 'done')) st.step = 'x_result';
    if (st.step === 'x_confirm' || st.step === 'x_result' || st.step === 'cp_form' || st.step === 'cg_form' || st.step === 'lk_form') paint();
  }

  // prepareResult runs BEFORE the result screen is first drawn: what the server answered about the clone
  // (or the attach key) is known by then, so the screen never shows a default while the lists are re-read.
  function prepareResult(result, sent) {
    if (sent.action === ACTION_CREATE_GROUP) return;
    cp.clone = null;
    cp.keyFailed = false;
    if (result.ok && sent.action === ACTION_ATTACH_REMOTE) {
      // an attach has no clone; its answer may say that the key could not be put in place
      const k = isObj(result.data) ? result.data.key : null;
      cp.keyFailed = isObj(k) && k.status === 'failed' && k.code === 'key_unavailable';
    } else if (result.ok) {
      const c = validCloneResult(isObj(result.data) ? result.data.clone : null);
      // the folder was already there: the project exists but what this server holds under that name is unknown
      cp.clone = { state: c.status === 'cloned' ? 'ok' : c.status === 'already_cloned' ? 'check' : 'failed', code: c.code };
    }
  }

  // After a signed change ended, whatever the answer.
  async function onFlowResult(result, sent) {
    if (sent.action === ACTION_CREATE_GROUP) {
      const g = result.ok && isObj(result.data) ? result.data.group : null;
      const made = isObj(g) && validGroupPath(g.path) ? g.path : (sent.fields.parent_path === '' ? '' : sent.fields.parent_path + '/') + sent.fields.path;
      await loadGroups(sent.subject, result.ok ? made : null);
      if (!result.ok && result.unknown) await reloadProviders();
      if (result.ok && st.step === 'x_result') {
        flow.reset();
        st.step = 'cp_form';
        st.note = { error: false, text: '그룹을 만들었습니다.' };
        paint();
      }
      return;
    }
    // a project: the lists are read again (an unknown outcome certainly changed what they say, a half-made project adds an alert)
    const reads = [loadList()];
    if (!result.ok && result.unknown) reads.push(reloadProviders());
    await Promise.all(reads);
    if (!gone() && st.step === 'x_result') paint();
    maybeGoDetail(sent, result.ok);
  }

  async function reloadProviders() {
    try {
      const r = await ctx.get('/api/v1/providers');
      if (!gone() && r && Array.isArray(r.providers)) cp.providers = r.providers.filter(usableProvider).slice(0, 50);
    } catch {
      // the next screen reads them again
    }
  }

  // A provider this page can offer: a known kind and an address of the right shape.
  const usableProvider = (p) => isObj(p) && PROVIDER_ID_RE.test(p.id) && PROVIDER_KINDS.includes(p.kind) && validBaseUrl(p.base_url);

  // readProviders reads the provider list for a form; null (with a note on the list) when there is none to offer.
  async function readProviders() {
    st.busy = true;
    st.note = null;
    paint();
    let r;
    try {
      r = await ctx.get('/api/v1/providers');
    } catch (err) {
      if (gone()) return null;
      st.busy = false;
      st.note = { error: true, text: w3cFailureText(err) };
      paint();
      return null;
    }
    if (gone()) return null;
    st.busy = false;
    const provs = r && Array.isArray(r.providers) ? r.providers.filter(usableProvider).slice(0, 50) : [];
    if (provs.length === 0) {
      st.note = { error: false, text: '등록된 제공자가 없습니다. 먼저 제공자를 추가하세요.', link: '#/connections/providers' };
      paint();
      return null;
    }
    cp.providers = provs;
    return provs;
  }

  async function startCreate(want) {
    if (st.busy || flow.busy) return;
    const provs = await readProviders();
    if (provs === null) return;
    openCreateForm(provs, want);
  }

  // openCreateForm: the create form (새 저장소 만들기) with the provider `want` chosen when it is one of the list.
  function openCreateForm(provs, want) {
    cp.f = buildCreateForm();
    const id = provs.some((p) => p.id === want) ? want : provs[0].id;
    cp.f.provider.value = id;
    st.step = 'cp_form';
    paint();
    loadGroups(id, null);
  }

  function buildCreateForm() {
    const f = {};
    f.provider = el('select', { id: 'cp-provider', 'data-focus-key': 'provider', on: { change: onProviderChange, blur: commitGroups } },
      cp.providers.map((p) => el('option', { value: p.id }, inline(p.id, 64) + ' — ' + hostName(p.kind) + ' — ' + inline(p.base_url, 80))));
    f.provider.value = cp.providers[0].id;
    f.group = el('select', { id: 'cp-group', 'data-focus-key': 'group' }, [el('option', { value: '' }, '그룹을 불러오는 중…')]);
    f.group.value = '';
    // GitHub only: the repository is public or private, and there is NO default: the first option is
    // a placeholder and the propose button stays off until a real choice is made.
    f.visibility = el('select', { id: 'cp-visibility', 'data-focus-key': 'visibility', on: { change: () => { setProblem(f, ''); paint(); } } }, [
      el('option', { value: '' }, '선택하세요(필수)'),
      el('option', { value: 'public' }, '공개(public) — 인터넷의 누구나 읽을 수 있음'),
      el('option', { value: 'private' }, '비공개(private) — 초대받은 사람만'),
    ]);
    f.visibility.value = '';
    f.newGroup = el('button', { type: 'button', class: 'btn', 'data-focus-key': 'newgroup', on: { click: openGroupForm } }, '새 그룹 만들기');
    f.name = el('input', { type: 'text', id: 'cp-name', class: 'mono', autocomplete: 'off', spellcheck: 'false', maxlength: String(NAME_MAX_CHARS), 'data-focus-key': 'name' });
    f.desc = el('input', { type: 'text', id: 'cp-desc', autocomplete: 'off', 'data-focus-key': 'desc' });
    f.template = el('select', { id: 'cp-template', 'data-focus-key': 'template', on: { change: () => { setProblem(f, ''); paint(); } } }, TEMPLATES.map((t) => el('option', { value: t }, TEMPLATE_TEXT[t])));
    f.template.value = TEMPLATES[0];
    f.ai = el('input', { type: 'checkbox', id: 'cp-ai', 'data-focus-key': 'ai' });
    f.ai.checked = false; // default: the repository's contents are NOT sent to an AI service
    f.publish = el('select', { id: 'cp-publish', 'data-focus-key': 'publish' }, PUBLISH_MODES.map((m) => el('option', { value: m }, PUBLISH_TEXT[m])));
    f.publish.value = PUBLISH_MODES[0];
    f.problem = el('p', { class: ['note', 'err'], role: 'alert', 'data-problem': 'form' });
    f.problem.hidden = true;
    return f;
  }

  const setProblem = (f, text) => {
    clear(f.problem);
    if (text) f.problem.append(text);
    f.problem.hidden = !text;
  };

  // The provider select changed: a new provider is a new form, so a visibility chosen for the
  // previous one is never carried over (no default, ever).
  function onProviderChange() {
    if (cp.f) cp.f.visibility.value = '';
    if (cp.f && createKind() !== 'github' && cp.f.template.value === EXPO_TEMPLATE) cp.f.template.value = TEMPLATES[0]; // expo is GitHub-only
    scheduleGroups();
  }

  // The kind of the provider chosen in the create form (gitlab when it is not known).
  const createKind = () => (cp.f && kindFor(cp.f.provider.value)) || 'gitlab';

  // scheduleGroups: the select fired a change (an arrow key fires one each). The old
  // list is dropped at once, the provider call is made once the select is quiet.
  function scheduleGroups() {
    cp.groups = null;
    cp.groupsErr = null;
    cp.groupsSeq++;
    fillGroupSelect(null);
    if (groupTimer !== null) clearTimeout(groupTimer);
    groupTimer = setTimeout(() => {
      groupTimer = null;
      if (!gone() && cp.f) loadGroups(cp.f.provider.value, null);
    }, GROUP_SETTLE_MS);
  }

  function commitGroups() {
    if (groupTimer === null) return;
    clearTimeout(groupTimer);
    groupTimer = null;
    if (cp.f && !gone()) loadGroups(cp.f.provider.value, null);
  }

  function retryGroups() {
    if (!cp.f || !cp.groupsErr) return; // a second click on a button that is already gone
    loadGroups(cp.f.provider.value, null);
  }

  // loadGroups reads the groups of a provider from GitLab (a call that costs a
  // slot of the hourly limit and is never waited out or repeated on its own).
  async function loadGroups(provId, select) {
    if (typeof provId !== 'string' || !PROVIDER_ID_RE.test(provId)) return;
    const my = ++cp.groupsSeq;
    cp.groups = null;
    cp.groupsErr = null;
    cp.truncated = false;
    fillGroupSelect(null);
    let r;
    try {
      r = await ctx.get('/api/v1/providers/' + provId + '/groups', { noRetry429: true, timeoutMs: PROVIDER_TIMEOUT_MS });
    } catch (err) {
      if (gone() || my !== cp.groupsSeq) return;
      cp.groupsErr = err && err.status === 0 ? FLOW_TEXT.connect : w3cFailureText(err);
      fillGroupSelect(null);
      return;
    }
    if (gone() || my !== cp.groupsSeq) return;
    // GitLab rows: a lowercase group path. GitHub rows: one login (case kept) of the account or an organisation.
    const gh = kindFor(provId) === 'github';
    cp.groups = r && Array.isArray(r.groups)
      ? r.groups.filter((g) => isObj(g) && (gh ? validGitHubOwner(g.path) && (g.kind === 'user' || g.kind === 'org') : validGroupPath(g.path)))
        .slice(0, MAX_GROUPS).map((g) => ({ path: g.path, kind: gh ? g.kind : undefined }))
      : [];
    cp.truncated = !!r && r.truncated === true;
    fillGroupSelect(select);
  }

  // fillGroupSelect rebuilds the group choices in place (the control survives repaints).
  function fillGroupSelect(select) {
    const f = cp.f;
    if (!f) return;
    clear(f.group);
    const gh = createKind() === 'github';
    const first = cp.groups === null ? (cp.groupsErr ? '그룹 목록을 읽지 못했습니다' : '그룹을 불러오는 중…') : cp.groups.length === 0 ? '고를 그룹이 없습니다' : '그룹을 고르세요';
    f.group.appendChild(el('option', { value: '' }, first));
    for (const g of cp.groups || []) f.group.appendChild(el('option', { value: g.path }, gh ? g.path + ' — ' + (g.kind === 'user' ? '내 계정' : '조직') : g.path));
    f.group.value = select && (cp.groups || []).some((g) => g.path === select) ? select : '';
    f.newGroup.disabled = cp.groups === null;
    if (st.step === 'cp_form') paint();
  }

  function submitCreate() {
    const f = cp.f;
    if (!f || flow.busy) return;
    const provider = f.provider.value;
    const group = f.group.value;
    const name = typeof f.name.value === 'string' ? f.name.value.trim() : '';
    const desc = typeof f.desc.value === 'string' ? f.desc.value : '';
    if (!validName(name)) return setProblem(f, '프로젝트 이름은 소문자로 시작하고 소문자·숫자·하이픈만, 2~40자로 적으세요');
    if (!PROVIDER_ID_RE.test(provider) || !cp.providers.some((p) => p.id === provider)) return setProblem(f, '제공자를 목록에서 고르세요.');
    const kind = kindFor(provider) || 'gitlab';
    const gh = kind === 'github';
    if (cp.groups === null || group === '' || !cp.groups.some((g) => g.path === group) || !validOwnerForKind(kind, group)) {
      return setProblem(f, gh ? '그룹(내 계정 또는 조직)을 목록에서 고르세요. GitHub에서는 새 조직을 만들 수 없습니다.' : '그룹을 목록에서 고르세요. 그룹이 없으면 "새 그룹 만들기"를 쓰세요.');
    }
    if (gh && !VISIBILITIES.includes(f.visibility.value)) return setProblem(f, '공개(public) 또는 비공개(private)를 반드시 고르세요. 기본값이 없습니다.');
    if (!validDescription(desc)) return setProblem(f, '설명은 200자(글자 수) 이내여야 하고 줄바꿈·제어 문자·보이지 않는 문자·방향 전환 문자를 쓸 수 없습니다.');
    if (!TEMPLATES.includes(f.template.value) || !PUBLISH_MODES.includes(f.publish.value)) return setProblem(f, '템플릿과 게시 권한을 목록에서 고르세요.');
    if (f.template.value === EXPO_TEMPLATE && !gh) return setProblem(f, 'expo 템플릿은 GitHub 제공자에서만 쓸 수 있습니다(GitHub Actions 파일이 들어갑니다).');
    setProblem(f, '');
    const fields = { provider, group_path: group, template: f.template.value, description: desc, ai_context: f.ai.checked === true, publish: f.publish.value };
    if (gh) fields.visibility = f.visibility.value; // GitLab never gets this field (the server refuses it)
    startFlow({ action: ACTION_CREATE_PROJECT, subject: name, fields }, 'create');
  }

  function openGroupForm() {
    if (!cp.f || cp.groups === null) return;
    const g = {};
    g.parent = el('select', { id: 'cg-parent', 'data-focus-key': 'parent' }, [
      el('option', { value: '' }, '(최상위)'),
      ...cp.groups.filter((x) => x.path.split('/').length < MAX_GROUP_DEPTH).map((x) => el('option', { value: x.path }, x.path)),
    ]);
    g.parent.value = '';
    g.pathAuto = true;
    g.name = el('input', {
      type: 'text', id: 'cg-name', class: 'mono', autocomplete: 'off', spellcheck: 'false', maxlength: String(NAME_MAX_CHARS), 'data-focus-key': 'gname',
      on: { input: () => { if (g.pathAuto) g.path.value = g.name.value; } },
    });
    g.path = el('input', {
      type: 'text', id: 'cg-path', class: 'mono', autocomplete: 'off', spellcheck: 'false', maxlength: String(NAME_MAX_CHARS), 'data-focus-key': 'gpath',
      on: { input: () => { g.pathAuto = false; } },
    });
    g.problem = el('p', { class: ['note', 'err'], role: 'alert', 'data-problem': 'group' });
    g.problem.hidden = true;
    cp.g = g;
    st.step = 'cg_form';
    st.note = null;
    paint();
  }

  function submitGroup() {
    const g = cp.g;
    if (!g || flow.busy) return;
    const name = g.name.value.trim();
    const path = g.path.value.trim();
    const parent = g.parent.value;
    if (!validName(name)) return setProblem(g, '그룹 이름은 소문자로 시작하고 소문자·숫자·하이픈만 써서 2자 이상 40자 이내로 적으세요.');
    if (!validName(path)) return setProblem(g, '그룹 경로는 한 마디(슬래시 없이)이고 이름과 같은 규칙입니다: 소문자로 시작, 소문자·숫자·하이픈, 2~40자.');
    if (parent !== '' && !(validGroupPath(parent) && parent.split('/').length < MAX_GROUP_DEPTH && (cp.groups || []).some((x) => x.path === parent))) {
      return setProblem(g, '상위 그룹을 목록에서 고르세요(그룹은 4단계까지만 만들 수 있습니다).');
    }
    setProblem(g, '');
    startFlow({ action: ACTION_CREATE_GROUP, subject: cp.f.provider.value, fields: { name, path, parent_path: parent } }, 'group');
  }

  async function startFlow(sent, which) {
    if (flow.busy) return;
    cp.which = which;
    await flow.propose(sent);
    if (flow.phase === 'idle' && flow.note) {
      const note = flow.note;
      flow.note = null;
      const f = which === 'group' ? cp.g : which === 'create' ? cp.f : lk.f;
      if (f) setProblem(f, note.text);
      paint();
      return;
    }
    if (flow.phase === 'confirm') {
      st.step = 'x_confirm';
      paint();
    }
  }

  function backFromFlow() {
    flow.reset();
    st.step = cp.which === 'group' ? 'cg_form' : cp.which === 'create' ? 'cp_form' : 'lk_form';
    paint();
  }

  // The clone of a registered project that has no folder yet. No signature: it
  // only clones what the registry already says. A timeout is "unknown", never retried.
  const kindOfProject = (id) => {
    const row = (st.list || []).find((x) => isObj(x) && x.id === id);
    return row && typeof row.provider === 'string' ? kindFor(row.provider) : flow.sent && flow.sent.subject === id ? kindFor(flow.sent.fields.provider) : undefined;
  };

  // The sentence of a failed clone: GitHub's words for a GitHub project, else the clone text, else the shared text.
  function cloneFailureText(code, kind) {
    if (kind === 'github' && Object.prototype.hasOwnProperty.call(CLONE_TEXT, code)) return cloneText(code, 'github');
    if (Object.prototype.hasOwnProperty.call(CLONE_TEXT, code)) return CLONE_TEXT[code];
    if (Object.prototype.hasOwnProperty.call(W3C_ERROR_TEXT, code)) return W3C_ERROR_TEXT[code];
    return cloneText(code);
  }

  async function retryClone(id, where) {
    if (cp.cloneBusy || !SUBJECT_RE.test(id)) return;
    const cloneKind = kindOfProject(id);
    cp.cloneBusy = true;
    if (where === 'result') cp.clone = { state: 'busy' };
    paint();
    let outcome; // {ok} | {code} | {unknown}
    try {
      await ctx.post('/api/v1/projects/' + id + '/clone', {}, { noRetry429: true, timeoutMs: CLONE_TIMEOUT_MS });
      outcome = { ok: true };
    } catch (err) {
      outcome = isUnknown(err) ? { unknown: true } : { code: err && typeof err.code === 'string' ? err.code : '', status: err && err.status };
    }
    if (gone()) return;
    cp.cloneBusy = false;
    let text;
    if (outcome.ok) text = '이 서버에 복제했습니다.';
    else if (outcome.unknown) text = CLONE_TEXT.unknown;
    else text = cloneFailureText(outcome.code, cloneKind);
    if (where === 'result') {
      cp.clone = outcome.ok ? { state: 'ok', code: 'ok', text }
        : outcome.code === 'already_cloned' ? { state: 'check', code: outcome.code, text }
          : { state: 'failed', code: outcome.code || 'other', text, unknown: !!outcome.unknown };
    } else {
      st.note = { error: !outcome.ok, text: outcome.ok ? '복제했습니다: ' + id : text };
    }
    paint();
    // A success, an existing folder and an unknown outcome all change what the list says.
    if (outcome.ok || outcome.unknown || outcome.code === 'already_cloned') await loadList();
  }

  // docs/44: the clone cell is a status chip; "다시 복제" is in the row's menu.
  function cloneCell(p) {
    if (typeof p.provider !== 'string') return '-';
    if (p.cloned === true) return el('span', { class: ['chip', 'c-done'] }, '복제됨');
    return el('span', { class: ['chip', 'c-idle'] }, '복제 안 됨');
  }

  // The half-made list (docs/51 phase 3): one summary line with a toggle, shut when there is more
  // than one record; the records and their "기록 지우기" buttons are in the detail.
  function orphansBlock() {
    if (st.orphans.length === 0) return null;
    return foldBanner({
      cls: ['trunc', 'ui-banner'],
      attrs: { role: 'note', 'data-orphans': 'list' },
      summary: '중간에 멈춘 만들기·연결 ' + st.orphans.length + '개 (제공자에 일부가 남았을 수 있음)',
      count: st.orphans.length,
      key: 'orphans',
      state: folds.orphans,
      detail: el('ul', { class: 'ui-fold-list' }, st.orphans.map((o) => {
        const kind = kindFor(o.provider);
        // a missing or unknown origin is never guessed: it says "origin unknown" and does not tell anyone to delete
        const origin = ORPHAN_ORIGINS.includes(o.origin) ? o.origin : 'unknown';
        return el('li', { 'data-origin': origin }, [
          el('div', { class: 'ui-fold-text' }, [
            el('span', { class: 'mono' }, o.project),
            ' (프로젝트 ID ' + (o.project_id === null ? '알 수 없음' : String(o.project_id)) + ', 멈춘 단계: ' + stepLabel(o.step, kind) + ', ' + o.at + ')',
            el('div', { class: 'note' }, orphanNotice(origin, kind)),
          ]),
          el('button', { type: 'button', class: 'btn', 'data-focus-key': 'orphan-' + o.provider + '-' + o.project.replace(/[^A-Za-z0-9_-]/g, '-'), 'data-action': 'clear-orphan', disabled: st.busy || flow.busy || cp.cloneBusy || del.busy, on: { click: () => del.startOrphan(o, kind) } }, ['기록 지우기', el('span', { class: 'sr' }, ' (' + inline(o.project, 120) + ')')]),
        ]);
      })),
    });
  }

  function renderCreateForm() {
    const f = cp.f;
    const kind = createKind();
    const gh = kind === 'github';
    const field = (labelText, id, control, hint) => el('div', { class: 'field' }, [el('label', { for: id }, labelText), control, hint ? el('span', { class: 'hint', id: id + '-hint' }, hint) : null]);
    const needVisibility = gh && !VISIBILITIES.includes(f.visibility.value);
    return el('div', { class: ['panel', 'canvas'] }, [
      el('h1', { id: 'h-projects' }, '새 저장소 만들기'),
      el('p', { class: 'lead' }, gh
        ? 'GitHub에 빈 저장소를 만들어 이 서버에 복제하고 등록합니다(첫 커밋, main 보호, 전용 배포 키)'
        : 'GitLab에 빈 프로젝트를 만들어 이 서버에 복제하고 등록합니다(첫 커밋, main 보호, 배포 키)'),
      el('div', { class: 'form' }, [
        field('제공자', 'cp-provider', f.provider),
        field(gh ? '그룹(내 계정 또는 조직)' : '그룹', 'cp-group', f.group,
          cp.groupsErr ? cp.groupsErr : cp.truncated ? (gh ? '일부만 보입니다. 찾는 그룹이 없으면 GitHub에서 확인하세요' : '일부만 보입니다. 찾는 그룹이 없으면 GitLab에서 확인하세요')
            : gh ? '토큰의 계정과 속한 조직. 새 조직은 만들 수 없습니다' : '프로젝트를 만들 권한이 있는 그룹'),
        el('div', { class: ['row', 'rowgap'] }, [
          gh ? null : f.newGroup, // GitHub has no group creation: the control is not there at all
          cp.groupsErr ? [' ', el('button', { type: 'button', class: 'btn', 'data-focus-key': 'regroups', on: { click: retryGroups } }, '다시 불러오기')] : null,
        ]),
        field('프로젝트 이름', 'cp-name', f.name, gh ? '소문자·숫자·하이픈, 2~40자. 저장소 이름·프로젝트 ID·폴더 이름으로 쓰입니다'
          : '소문자·숫자·하이픈, 2~40자. 프로젝트 이름·ID·폴더 이름으로 쓰입니다(예약된 이름은 GitLab이 거부)'),
        gh ? field('공개 여부(필수)', 'cp-visibility', f.visibility, '공개: 누구나 코드를 읽음. 비공개: 초대받은 사람만. 기본값 없음') : null,
        field('설명(선택)', 'cp-desc', f.desc, '200자 이내.'),
        field('템플릿', 'cp-template', f.template, f.template.value === EXPO_TEMPLATE ? EXPO_SECRET_NOTE : '코드에 고정된 파일들이 첫 커밋으로 들어갑니다.'),
        el('div', { class: 'field' }, [
          el('div', { class: 'row' }, [f.ai, ' ', el('label', { for: 'cp-ai' }, 'AI 전송 허용 (기본: 꺼짐)')]),
          el('span', { class: 'hint' }, '켜면 AI 계획 기능이 파일 일부를 OpenAI로 보낼 수 있습니다'),
        ]),
        field('게시 권한', 'cp-publish', f.publish, '쓰기: 이 서버가 브랜치를 올릴 수 있음. 읽기: 읽기 전용'),
        f.problem,
        noteNode(),
        el('div', { class: 'row' }, [
          el('button', { type: 'button', class: ['btn', 'primary'], 'data-focus-key': 'confirm', disabled: flow.busy || needVisibility, 'aria-describedby': needVisibility ? 'cp-visibility-hint' : null, on: { click: submitCreate } }, '변경 내용 확인'),
          ' ',
          el('button', { type: 'button', class: 'btn', 'data-focus-key': 'cancel', on: { click: toList } }, '취소'),
        ]),
      ]),
    ]);
  }

  function renderGroupForm() {
    const g = cp.g;
    const field = (labelText, id, control, hint) => el('div', { class: 'field' }, [el('label', { for: id }, labelText), control, hint ? el('span', { class: 'hint' }, hint) : null]);
    return el('div', { class: ['panel', 'canvas'] }, [
      el('h1', { id: 'h-projects' }, '새 그룹 만들기'),
      el('p', { class: 'lead' }, 'GitLab에 비공개 그룹을 만듭니다(서명 따로). 빈 그룹은 제공자 화면의 그룹 보기에서 지울 수 있습니다'),
      el('div', { class: 'form' }, [
        field('상위 그룹', 'cg-parent', g.parent, '그룹은 4단계까지'),
        field('그룹 이름', 'cg-name', g.name, '소문자·숫자·하이픈, 2~40자'),
        field('그룹 경로', 'cg-path', g.path, '주소에 쓰이는 한 마디(기본: 이름과 같음)'),
        g.problem,
        el('div', { class: 'row' }, [
          el('button', { type: 'button', class: ['btn', 'primary'], 'data-focus-key': 'confirm', disabled: flow.busy, on: { click: submitGroup } }, '변경 내용 확인'),
          ' ',
          el('button', { type: 'button', class: 'btn', 'data-focus-key': 'cancel', on: { click: () => { cp.which = 'create'; st.step = 'cp_form'; paint(); } } }, '취소'),
        ]),
      ]),
    ]);
  }

  // The provider's GitLab address from this page's own provider list (not from the server's proposal).
  function providerUrlFact(id) {
    const prov = cp.providers.find((p) => p.id === id);
    const label = prov && prov.kind === 'github' ? '제공자 GitHub API 주소 (제공자 목록 기준)' : '제공자 GitLab 주소 (제공자 목록 기준)';
    return factItem(label, prov ? inline(prov.base_url, 200) : '(목록에 없음)', { 'data-field': 'provider_url' });
  }

  function renderXConfirm() {
    const s = flow.sent;
    if (s.action === ACTION_CREATE_GROUP) {
      return confirmPanel(flow, {
        title: '변경 내용 확인',
        lead: '서명하면 GitLab에 그룹을 바로 만듭니다',
        facts: [
          factItem('제공자', s.subject, { 'data-field': 'provider' }),
          providerUrlFact(s.subject),
          factItem('그룹 이름', s.fields.name, { 'data-field': 'name' }),
          factItem('그룹 경로', s.fields.path, { 'data-field': 'path' }),
          factItem('상위 그룹', s.fields.parent_path === '' ? '(최상위)' : s.fields.parent_path, { 'data-field': 'parent_path' }),
        ],
        onSign: () => flow.sign(),
        onCancel: backFromFlow,
      });
    }
    if (s.action === ACTION_LINK_PROJECT || s.action === ACTION_ATTACH_REMOTE) return renderRemoteConfirm(s);
    const f = flow.full || s.fields; // a refused proposal shows only what this page itself sent
    const key = flow.key;
    const yn = (b) => (b ? '예' : '아니오');
    const gh = kindFor(s.fields.provider) === 'github';
    const repoName = repoNameOf(String(s.fields.remote_path));
    const factsList = [
      factItem('제공자', s.fields.provider, { 'data-field': 'provider' }),
      providerUrlFact(s.fields.provider),
      factItem(gh ? '그룹' : '그룹 경로', s.fields.group_path, { 'data-field': 'group_path' }),
      factItem('프로젝트 이름', s.subject, { 'data-field': 'name' }),
    ];
    if (has(s.fields, 'visibility')) factsList.push(visibilityFact(s.fields.visibility));
    factsList.push(
      factItem('템플릿', f.template, { 'data-field': 'template' }),
      factItem('설명', f.description === '' ? '(없음)' : f.description, { 'data-field': 'description' }),
      factItem('AI 전송 허용', yn(f.ai_context), { 'data-field': 'ai_context' }),
      factItem('게시 권한', f.publish === 'write' ? '쓰기 — 이 서버가 브랜치를 올릴 수 있는 배포 키' : '읽기 — 읽기 전용 배포 키', { 'data-field': 'publish' }),
    );
    if (key) keyFacts(factsList, key);
    return confirmPanel(flow, {
      title: '변경 내용 확인',
      lead: gh ? '서명하면 GitHub에 저장소를 바로 만듭니다. 나중에 지울 수는 있지만 만든 것은 되돌릴 수 없습니다'
        : '서명하면 GitLab에 프로젝트를 바로 만듭니다. 나중에 지울 수는 있지만 만든 것은 되돌릴 수 없습니다',
      facts: factsList,
      extra: [
        // a create has no remote_path (the repository is named after the project): there is nothing that could differ
        typeof s.fields.remote_path === 'string' && repoName.toLowerCase() !== s.subject ? el('div', { class: 'trunc', role: 'note', 'data-note': 'name-differs' },
          '프로젝트 이름(' + inline(s.subject, 64) + ')과 저장소 이름(' + inline(repoName, 110) + ')이 다릅니다. 괜찮습니다\n서버 폴더는 프로젝트 이름, 저장소는 위 경로를 씁니다') : null,
        key ? keyHint(gh) : null,
        s.fields.visibility === 'public' ? publicWarning() : null,
        f.ai_context ? el('div', { class: 'trunc', 'data-emph': 'ai-on', role: 'note' }, '[중요] AI 전송 허용: 예. 파일 내용이 OpenAI로 전송될 수 있습니다') : null,
      ],
      onSign: () => flow.sign(),
      onCancel: backFromFlow,
    });
  }

  // The deploy key as the browser verified it: fingerprint (computed here), the front of the line, its comment, the signed hash.
  function keyFacts(list, key) {
    list.push(
      factItem('배포 키 지문(ssh-keygen -l 형식)', key.fingerprint, { 'data-field': 'fingerprint' }),
      factItem('공개 키(.pub) 앞부분', key.line.slice(0, KEY_PREFIX_CHARS) + '…', { 'data-field': 'key_prefix' }),
      factItem('공개 키(.pub) 주석', key.line.split(' ').slice(2).join(' ') || '(없음)', { 'data-field': 'key_comment' }),
      factItem('서명에 묶이는 키 해시(앞 16자)', key.hash.slice(0, 16) + '…', { 'data-field': 'key_hash' }),
    );
  }

  function keyHint(gh) {
    return [el('p', { class: 'note', 'data-hint': 'fingerprint' }, gh
      ? '이 저장소 전용 키입니다. 만든 뒤 GitHub의 Settings → Deploy keys에 같은 지문이 있어야 합니다'
      : '이 지문이 서버의 배포 키와 같은지 서버에서 ssh-keygen -l -f <.pub 파일 경로> 로 확인하세요'),
    whyBox(gh ? '제안할 때마다 서버가 새로 만들며 다른 저장소에는 쓰이지 않습니다. 이 화면은 서버가 보낸 공개 키에서 지문을 스스로 계산했습니다.'
      : '이 화면은 서버가 보낸 공개 키에서 지문을 스스로 계산했습니다.')];
  }

  // The visibility of a new GitHub repository, in bold plain text (never colour alone).
  function visibilityFact(v) {
    return el('li', { 'data-field': 'visibility' }, [el('b', {}, '공개 여부'), ': ',
      el('strong', {}, v === 'public' ? '공개(public) — 인터넷의 누구나 읽을 수 있음' : '비공개(private) — 초대받은 사람만')]);
  }

  function publicWarning() {
    return el('div', { class: 'trunc', 'data-emph': 'public-warning', role: 'note' },
      ['[중요] 공개 저장소: 로그인하지 않아도 누구나 코드를 읽을 수 있습니다\n이 도구는 비공개로 바꾸지 못합니다(지울 수는 있음). 비밀 값을 넣지 마세요']);
  }

  // The confirmation of a link or an attach: a repository that already exists gets this server's deploy key.
  function renderRemoteConfirm(s) {
    const f = flow.full || s.fields;
    const key = flow.key;
    const link = s.action === ACTION_LINK_PROJECT;
    const gh = kindFor(s.fields.provider) === 'github';
    const repoName = repoNameOf(String(s.fields.remote_path));
    const factsList = [
      factItem('제공자', s.fields.provider, { 'data-field': 'provider' }),
      providerUrlFact(s.fields.provider),
      factItem('저장소 경로', s.fields.remote_path, { 'data-field': 'remote_path' }),
      factItem('저장소 이름', repoName, { 'data-field': 'repo_name' }),
      factItem(link ? '새 프로젝트 이름(서버 폴더·키 폴더 이름)' : '연결할 프로젝트 이름(서버 폴더·키 폴더 이름)', s.subject, { 'data-field': 'id' }),
    ];
    if (link) factsList.push(factItem('AI 전송 허용', f.ai_context ? '예' : '아니오', { 'data-field': 'ai_context' }));
    factsList.push(factItem('게시 권한', f.publish === 'write' ? '쓰기 — 이 서버가 브랜치를 올릴 수 있는 배포 키' : '읽기 — 읽기 전용 배포 키', { 'data-field': 'publish' }));
    if (key) keyFacts(factsList, key);
    return confirmPanel(flow, {
      title: '변경 내용 확인',
      lead: link ? '서명하면 이미 있는 저장소를 이 서버의 새 프로젝트로 등록하고 복제합니다'
        : '서명하면 이 프로젝트의 게시와 복제가 이 저장소를 씁니다',
      warn: el('div', { class: 'trunc', role: 'note', 'data-warn': 'key-on-existing' },
        '[중요] 이미 있는 저장소의 Deploy keys에 이 서버의 배포 키가 등록됩니다\n저장소의 다른 설정은 바꾸지 않습니다. 키는 "배포 키만 떼기"로 뗄 수 있습니다'),
      facts: factsList,
      extra: [
        repoName.toLowerCase() !== s.subject ? el('div', { class: 'trunc', role: 'note', 'data-note': 'name-differs' },
          '프로젝트 이름(' + inline(s.subject, 64) + ')과 저장소 이름(' + inline(repoName, 110) + ')이 다릅니다. 괜찮습니다\n서버 폴더는 프로젝트 이름, 저장소는 위 경로를 씁니다') : null,
        key ? keyHint(gh) : null,
        link && f.ai_context ? el('div', { class: 'trunc', 'data-emph': 'ai-on', role: 'note' }, '[중요] AI 전송 허용: 예. 파일 내용이 OpenAI로 전송될 수 있습니다') : null,
      ],
      onSign: () => flow.sign(),
      onCancel: backFromFlow,
    });
  }

  function renderXResult() {
    const r = flow.result;
    const s = flow.sent;
    if (s.action === ACTION_CREATE_GROUP) {
      const kind = r === null ? 'pending' : r.ok ? 'ok' : 'error';
      const body = r === null ? '서버로 변경을 보내는 중…' : r.ok ? '그룹을 만들었습니다. 그룹 목록을 다시 읽는 중…'
        : r.unknown ? W3C_ERROR_TEXT.outcome_unknown : w3cFailureText(r.err, kindFor(s.subject));
      return el('div', { class: ['panel', 'canvas'] }, [
        el('h1', { id: 'h-projects' }, r === null ? '만드는 중' : r.ok ? '완료' : '그룹을 만들지 못했습니다'),
        el('p', { class: kind === 'error' ? ['note', 'err'] : ['note', 'ok'], role: kind === 'error' ? 'alert' : 'status', 'data-result': kind }, body),
        kind === 'error' && !r.unknown ? whyBox(w3cErrorWhy(r.err, kindFor(s.subject))) : null,
        kind === 'error' ? el('p', {}, [el('button', { type: 'button', class: ['btn', 'primary'], 'data-focus-key': 'back', on: { click: backFromFlow } }, '돌아가기')]) : null,
      ]);
    }
    if (s.action === ACTION_LINK_PROJECT || s.action === ACTION_ATTACH_REMOTE) return renderRemoteResult(r, s);
    const kind = kindFor(s.fields.provider);
    const host = hostName(kind);
    if (r === null) {
      return el('div', { class: ['panel', 'canvas'] }, [
        el('h1', { id: 'h-projects' }, '만드는 중'),
        el('p', { class: ['note', 'ok'], role: 'status', 'data-result': 'pending' }, host + '에 ' + (kind === 'github' ? '저장소' : '프로젝트') + '를 만드는 중입니다(최대 약 90초)\n이 화면을 닫아도 서버 작업은 계속됩니다'),
      ]);
    }
    if (r.ok) {
      const c = cp.clone || { state: 'checking', code: 'other' };
      const cloneDone = c.state === 'ok';
      const cloneLine = cloneDone ? '이 서버에 복제했습니다'
        : c.state === 'check' ? CLONE_TEXT.check
        : c.state === 'checking' ? '복제 결과를 확인하는 중…' : c.state === 'busy' ? '복제하는 중입니다(최대 2분)…' : (c.text || cloneText(c.code, kind));
      return el('div', { class: ['panel', 'canvas'] }, [
        el('h1', { id: 'h-projects' }, '완료'),
        el('p', { class: ['note', 'ok'], role: 'status', 'data-result': 'ok' }, kind === 'github' ? '저장소를 만들고 등록했습니다.' : '프로젝트를 만들고 등록했습니다.'),
        stepList(stepStates('ok', null, cloneDone), kind),
        el('p', { class: cloneDone ? ['note', 'ok'] : c.state === 'busy' || c.state === 'checking' ? ['note'] : ['note', 'err'], role: 'status', 'data-clone': c.state }, cloneLine),
        c.state === 'failed'
          ? el('p', {}, [el('button', { type: 'button', class: 'btn', 'data-focus-key': 'reclone', disabled: cp.cloneBusy, on: { click: () => retryClone(s.subject, 'result') } }, '다시 복제'), ' ',
            el('span', { class: 'note' }, '서명 없이 복제만 다시 합니다')])
          : null,
        backButton(true, s.subject),
      ]);
    }
    // a failure
    const partial = r.err && r.err.code === 'create_partial';
    const info = partial ? partialInfo(r.err, s) : null;
    return el('div', { class: ['panel', 'canvas'] }, [
      el('h1', { id: 'h-projects' }, '프로젝트를 만들지 못했습니다'),
      el('p', { class: ['note', 'err'], role: 'alert', 'data-result': 'error' }, r.unknown ? W3C_ERROR_TEXT.outcome_unknown : w3cFailureText(r.err, kind)),
      whyBox(r.unknown ? null : w3cErrorWhy(r.err, kind)),
      (partial || r.unknown) && has(s.fields, 'visibility') ? el('p', { class: 'note', 'data-field': 'visibility' }, [el('strong', {}, '공개 여부: '),
        s.fields.visibility === 'public' ? '공개로 만들려던 저장소가 이미 만들어졌을 수 있습니다(누구나 읽을 수 있음)\nGitHub에서 바로 확인하세요'
          : '비공개로 만들려던 저장소입니다(초대받은 사람만 볼 수 있음)']) : null,
      partial && info.step !== null ? stepList(stepStates('partial', info.step, false), kind) : null,
      partial ? orphanBlock(info, kind) : null,
      partial && info.step === null ? el('p', { class: 'note' }, '멈춘 단계를 알 수 없습니다. ' + host + '에서 위 경로를 확인하세요') : null,
      r.unknown ? el('p', { class: 'note' }, '다시 만들기 전에 ' + host + '에 같은 이름의 ' + (kind === 'github' ? '저장소' : '프로젝트') + '가 생겼는지, 목록의 알림을 확인하세요') : null,
      backButton(false),
    ]);
  }

  // The result of a link or an attach. Nothing here is the server's word: the id and the remote path
  // are the ones this page sent, the sentences are fixed by code.
  function renderRemoteResult(r, s) {
    const kind = kindFor(s.fields.provider);
    const host = hostName(kind);
    const link = s.action === ACTION_LINK_PROJECT;
    if (r === null) {
      return el('div', { class: ['panel', 'canvas'] }, [
        el('h1', { id: 'h-projects' }, link ? '연결하는 중' : '저장소를 연결하는 중'),
        el('p', { class: ['note', 'ok'], role: 'status', 'data-result': 'pending' }, host + ' 저장소를 확인하고 배포 키를 등록하는 중입니다(최대 약 2분)\n이 화면을 닫아도 서버 작업은 계속됩니다'),
      ]);
    }
    if (r.ok) {
      const c = cp.clone || { state: 'checking', code: 'other' };
      const cloneDone = c.state === 'ok';
      const cloneLine = cloneDone ? '이 서버에 복제했습니다' : c.state === 'check' ? CLONE_TEXT.check
        : c.state === 'checking' ? '복제 결과를 확인하는 중…' : c.state === 'busy' ? '복제하는 중입니다(최대 2분)…' : (c.text || cloneText(c.code, kind));
      return el('div', { class: ['panel', 'canvas'] }, [
        el('h1', { id: 'h-projects' }, '완료'),
        el('p', { class: ['note', 'ok'], role: 'status', 'data-result': 'ok' }, link ? '이미 있는 저장소를 프로젝트로 등록했습니다' : '프로젝트에 저장소를 연결했습니다'),
        el('ul', { class: 'pfacts', 'aria-label': '연결 결과' }, [
          factItem('프로젝트 ID', s.subject, { 'data-field': 'id' }),
          factItem('저장소', s.fields.remote_path, { 'data-field': 'remote_path' }),
        ]),
        link ? el('p', { class: cloneDone ? ['note', 'ok'] : c.state === 'busy' || c.state === 'checking' ? ['note'] : ['note', 'err'], role: 'status', 'data-clone': c.state }, cloneLine) : null,
        !link && cp.keyFailed ? el('p', { class: ['note', 'err'], role: 'alert', 'data-note': 'key' }, W3C_ERROR_TEXT.key_unavailable) : null,
        link && c.state === 'failed'
          ? el('p', {}, [el('button', { type: 'button', class: 'btn', 'data-focus-key': 'reclone', disabled: cp.cloneBusy, on: { click: () => retryClone(s.subject, 'result') } }, '다시 복제'), ' ',
            el('span', { class: 'note' }, '서명 없이 복제만 다시 합니다')])
          : null,
        backButton(true, s.subject),
      ]);
    }
    const partial = r.err && r.err.code === 'link_partial';
    const info = partial ? partialInfo(r.err, s) : null;
    return el('div', { class: ['panel', 'canvas'] }, [
      el('h1', { id: 'h-projects' }, link ? '연결하지 못했습니다' : '저장소를 연결하지 못했습니다'),
      el('p', { class: ['note', 'err'], role: 'alert', 'data-result': 'error' }, r.unknown ? W3C_ERROR_TEXT.outcome_unknown : w3cFailureText(r.err, kind)),
      whyBox(r.unknown ? null : w3cErrorWhy(r.err, kind)),
      partial && info.step !== null ? linkStepList(info.step) : null,
      partial ? orphanBlock(info, kind) : null,
      partial && info.step === null ? el('p', { class: 'note' }, '멈춘 단계를 알 수 없습니다. ' + host + '에서 위 저장소의 배포 키를 확인하세요') : null,
      r.unknown ? el('p', { class: 'note' }, host + ' 저장소의 Deploy keys에 이 서버의 배포 키(제목 orchd…)가 붙었는지 확인하세요\n확인하기 전에는 같은 저장소를 다시 연결하지 마세요') : null,
      backButton(false),
    ]);
  }

  // ---- link ("기존 저장소 가져오기") and attach ("저장소 연결") ----
  async function startRemote(mode, row) {
    if (st.busy || flow.busy) return;
    const provs = await readProviders();
    if (provs === null) return;
    lk.mode = mode;
    lk.row = row || null;
    lk.f = buildRemoteForm();
    st.step = 'lk_form';
    paint();
  }

  const repoNameOf = (remote) => remote.slice(remote.lastIndexOf('/') + 1);

  // remoteCheck: what the typed path (and, for a link, the typed project name) means for the chosen
  // provider: {id} when it can be signed, else {why}. The project id is the person's choice and has
  // nothing to do with the repository name (an attach keeps the id of the project it started from).
  function remoteCheck() {
    const f = lk.f;
    const kind = kindFor(f.provider.value) || 'gitlab';
    const remote = f.remote.value.trim();
    if (!validRemotePathForKind(kind, remote)) return { why: 'path', kind };
    if (lk.mode === 'attach') return { id: lk.row.id, kind, remote };
    const id = f.name.value.trim();
    return validName(id) ? { id, kind, remote } : { why: 'id', id, kind };
  }

  // A bad project name blocks the propose button with a fixed hint (what submitRemote would refuse
  // anyway). An invalid PATH is reported on click, as before, so the button is not blocked while the
  // path is the problem: only a link whose name is empty or invalid while the path is fine (or the name
  // was typed) is blocked.
  function nameBlocked() {
    const f = lk.f;
    if (lk.mode !== 'link' || !f || !f.name) return false;
    const kind = kindFor(f.provider.value) || 'gitlab';
    const name = f.name.value.trim();
    return !validName(name) && (name !== '' || validRemotePathForKind(kind, f.remote.value.trim()));
  }

  // The name field follows the repository name until the person edits it. The button state is part of
  // the render, so a repaint happens only when the blocked state changes (the inputs are kept).
  function updateDerived() {
    const f = lk.f;
    if (!f || !f.name) return;
    const kind = kindFor(f.provider.value) || 'gitlab';
    const remote = f.remote.value.trim();
    if (!f.nameTouched) f.name.value = validRemotePathForKind(kind, remote) ? suggestProjectName(repoNameOf(remote)) : '';
    const blocked = nameBlocked();
    f.nameHint.hidden = !blocked;
    if (blocked !== f.blocked) {
      f.blocked = blocked;
      paint();
    }
  }

  function buildRemoteForm() {
    const f = {};
    const link = lk.mode === 'link';
    f.provider = el('select', { id: 'lk-provider', 'data-focus-key': 'provider', on: { change: () => { setProblem(f, ''); updateDerived(); paint(); } } },
      cp.providers.map((p) => el('option', { value: p.id }, inline(p.id, 64) + ' — ' + hostName(p.kind) + ' — ' + inline(p.base_url, 80))));
    f.provider.value = cp.providers[0].id;
    f.remote = el('input', { type: 'text', id: 'lk-remote', class: 'mono', autocomplete: 'off', spellcheck: 'false', maxlength: '255', 'data-focus-key': 'remote', on: { input: updateDerived } });
    f.remote.value = '';
    f.nameTouched = false;
    f.blocked = false;
    if (link) {
      f.name = el('input', { type: 'text', id: 'lk-name', class: 'mono', autocomplete: 'off', spellcheck: 'false', maxlength: String(SUBJECT_MAX), 'data-focus-key': 'name',
        on: { input: () => { f.nameTouched = true; setProblem(f, ''); updateDerived(); } } });
      f.name.value = '';
      f.nameHint = el('span', { class: ['hint', 'err'], id: 'lk-name-hint', role: 'alert', 'data-hint': 'name' }, NAME_HINT);
      f.nameHint.hidden = true;
      f.ai = el('input', { type: 'checkbox', id: 'lk-ai', 'data-focus-key': 'ai' });
      f.ai.checked = false; // default: the repository's contents are NOT sent to an AI service
    }
    f.publish = el('select', { id: 'lk-publish', 'data-focus-key': 'publish' }, PUBLISH_MODES.map((m) => el('option', { value: m }, PUBLISH_TEXT[m])));
    f.publish.value = 'read'; // an existing repository gets the least right unless the person asks for more
    f.problem = el('p', { class: ['note', 'err'], role: 'alert', 'data-problem': 'form' });
    f.problem.hidden = true;
    return f;
  }

  function submitRemote() {
    const f = lk.f;
    if (!f || flow.busy) return;
    const c = remoteCheck();
    if (c.why === 'path') {
      return setProblem(f, c.kind === 'github' ? '저장소 경로는 그룹/저장소 형태여야 합니다(예: octo/Hello-World)\n점 경로, .git 끝, % 기호, 한글은 쓸 수 없습니다'
        : '저장소 경로는 그룹/하위그룹/프로젝트 형태여야 합니다(예: team/sub/app-one)\n이름은 소문자·숫자·하이픈. 점 경로, .git 끝, % 기호는 쓸 수 없습니다');
    }
    if (c.why === 'id') return setProblem(f, NAME_HINT);
    if (!PUBLISH_MODES.includes(f.publish.value)) return setProblem(f, '게시 권한을 목록에서 고르세요.');
    setProblem(f, '');
    const provider = f.provider.value;
    if (lk.mode === 'link') {
      startFlow({ action: ACTION_LINK_PROJECT, subject: c.id, fields: { provider, remote_path: c.remote, ai_context: f.ai.checked === true, publish: f.publish.value } }, 'link');
    } else {
      startFlow({ action: ACTION_ATTACH_REMOTE, subject: c.id, fields: { provider, remote_path: c.remote, publish: f.publish.value } }, 'attach');
    }
  }

  function renderRemoteForm() {
    const f = lk.f;
    const link = lk.mode === 'link';
    const kind = kindFor(f.provider.value) || 'gitlab';
    const field = (labelText, id, control, hint) => el('div', { class: 'field' }, [el('label', { for: id }, labelText), control, hint ? el('span', { class: 'hint' }, hint) : null]);
    const blocked = nameBlocked();
    f.blocked = blocked;
    f.nameHint && (f.nameHint.hidden = !blocked);
    const confirmBtn = el('button', { type: 'button', class: ['btn', 'primary'], 'data-focus-key': 'confirm', disabled: flow.busy || blocked,
      'aria-describedby': blocked ? 'lk-name-hint' : null, on: { click: submitRemote } }, '변경 내용 확인');
    return el('div', { class: ['panel', 'canvas'] }, [
      el('h1', { id: 'h-projects' }, link ? '기존 저장소 가져오기' : '저장소 연결'),
      el('p', { class: 'lead' }, link
        ? '이미 있는 저장소를 새 프로젝트로 가져옵니다. 저장소에는 배포 키만 등록합니다'
        : '등록된 프로젝트에 저장소를 연결합니다. 저장소에는 배포 키만 등록합니다'),
      el('div', { class: 'form' }, [
        link ? null : el('div', { class: 'field', 'data-field': 'subject' }, [el('div', {}, [el('b', {}, '연결할 프로젝트'), ': ', el('span', { class: 'mono' }, inline(lk.row.id, 64))]),
          el('span', { class: 'hint' }, '이미 저장소가 연결되었거나 서버 설정에 원격이 정해진 프로젝트는 연결할 수 없습니다')]),
        field('제공자', 'lk-provider', f.provider),
        field('저장소 경로', 'lk-remote', f.remote, kind === 'github' ? '그룹/저장소, 예: octo/Hello-World' : '그룹/하위그룹/프로젝트, 예: team/sub/app-one'),
        link ? el('div', { class: 'field', 'data-field': 'project-name' }, [el('label', { for: 'lk-name' }, '프로젝트 이름'), f.name,
          el('span', { class: 'hint' }, '서버 폴더 이름으로 쓰입니다. 소문자·숫자·하이픈, 2~40자. 저장소 이름과 달라도 됩니다'),
          f.nameHint]) : null,
        link ? el('div', { class: 'field' }, [
          el('div', { class: 'row' }, [f.ai, ' ', el('label', { for: 'lk-ai' }, 'AI 전송 허용 (기본: 꺼짐)')]),
          el('span', { class: 'hint' }, '켜면 AI 계획 기능이 파일 일부를 OpenAI로 보낼 수 있습니다'),
        ]) : null,
        field('게시 권한', 'lk-publish', f.publish, '기본은 읽기. 쓰기: 이 서버가 브랜치를 올릴 수 있음'),
        f.problem,
        noteNode(),
        el('div', { class: 'row' }, [
          confirmBtn,
          ' ',
          el('button', { type: 'button', class: 'btn', 'data-focus-key': 'cancel', on: { click: toList } }, '취소'),
        ]),
      ]),
    ]);
  }

  // ---- rendering ----
  function noteNode() {
    return st.note ? el('p', { class: st.note.error ? ['note', 'err'] : ['note', 'ok'], role: st.note.error ? 'alert' : 'status' }, [
      st.note.text, st.note.link ? [' ', el('a', { href: st.note.link }, '제공자 화면')] : null,
    ]) : null;
  }

  function render() {
    switch (st.step) {
      case 'candidates':
        return addPage([el('p', { class: 'note', role: 'status' }, '저장소 목록을 불러오는 중…')]);
      case 'form':
        return renderForm();
      case 'repos':
        return renderRepos();
      case 'confirm':
        return renderConfirm();
      case 'result':
        return renderResult();
      case 'cp_form':
        return renderCreateForm();
      case 'cg_form':
        return renderGroupForm();
      case 'lk_form':
        return renderRemoteForm();
      case 'x_confirm':
        return renderXConfirm();
      case 'x_result':
        return renderXResult();
      case 'del':
        return del.render();
      case 'list':
        return opts.renderHome ? opts.renderHome(ctl) : renderList();
      default:
        return opts.renderLoading ? opts.renderLoading(ctl) : renderLoading();
    }
  }

  // The page head (docs/51 D-4): title and one line under it, the lead action on the right.
  function pageHead(sub, action) {
    return el('div', { class: 'ui-page-head' }, [
      el('div', {}, [el('h1', { id: 'h-projects' }, '프로젝트'), el('p', { class: 'ui-sub' }, sub)]),
      action ? el('div', { class: 'ui-actions' }, [action]) : null,
    ]);
  }

  // First paint and every re-read from a result: a skeleton under the same head (D-6).
  function renderLoading() {
    return el('div', { class: ['panel', 'canvas', 'ui-list-page'] }, [
      pageHead('불러오는 중…', null),
      skeleton(5, '프로젝트 목록을 불러오는 중'),
    ]);
  }

  function renderList() {
    if (st.list === null) return errorPane(st.listFailed, '#/home', '← 홈');
    triggers = new Map();
    menuRefs = null;
    const rows = st.list.map((p, i) => projectRow(p, i));
    // docs/51 D-4: a fixed table that fits 1024px without a sideways scroll. The clone state rides
    // under the remote, every long value is cut to one line and opens whole in a dialog.
    const th = (c, label) => el('th', { scope: 'col', class: c }, label);
    const table = el('div', { class: 'tscroll' }, [
      el('table', { class: ['ptable', 'ui-table', 'ui-ptable'] }, [
        el('caption', { class: 'sr' }, '등록된 프로젝트'),
        el('thead', {}, [el('tr', {}, [
          th('ui-pc-id', 'ID'), th('ui-pc-path', '경로'), th('ui-pc-kind', '종류'),
          th('ui-pc-ai', 'AI 전송 허용'), th('ui-pc-remote', '저장소 연결 · 복제'),
          th('ui-pc-merge', '자동 병합'), th('ui-pc-sw', '병합 요청·AI 리뷰'), th('ui-pc-menu', el('span', { class: 'sr' }, '관리')),
        ])]),
        el('tbody', {}, rows),
      ]),
    ]);
    return el('div', { class: ['panel', 'canvas', 'ui-list-page'] }, [
      pageHead(st.list.length === 0 ? '등록된 프로젝트가 없습니다.'
        : st.list.length + '개 · 행을 누르면 프로젝트 화면이 열립니다',
      el('a', { class: ['btn', 'primary'], href: '#/projects/add', 'data-focus-key': 'add' }, '프로젝트 추가')),
      expiry ? expiryBanner(expiry.rows, expiry.warn, { link: true, state: folds.expiry }) : null,
      orphansBlock(),
      el('div', { class: 'ui-toolbar', role: 'group', 'aria-label': '프로젝트 목록 동작' }, [
        el('div', { class: 'ui-toolbar-end' }, [
          el('button', { type: 'button', class: 'btn', 'data-focus-key': 'reload', disabled: st.busy, on: { click: reload } }, '목록 새로고침'),
        ]),
      ]),
      noteNode(),
      st.list.length > 0 ? table : null,
      el('p', { class: 'note' }, '스위치와 AI 전송 변경, 저장소 연결은 프로젝트 화면에서 합니다. 자동 병합은 여기서 바꾸지 않습니다'),
    ]);
  }

  async function reload() {
    if (st.busy) return;
    st.note = null;
    await loadList();
  }

  // docs/44: a row holds facts only; every action of the row is in its ⋯ menu. docs/51 D-5: a value
  // longer than its column is one cut line that opens whole in a dialog (the only other buttons).
  function projectRow(p, i) {
    const idOk = typeof p.id === 'string' && SUBJECT_RE.test(p.id);
    const ai = p.ai_context === true;
    const gl = isObj(p.gitlab) && typeof p.gitlab.project === 'string' ? codeCell(p.gitlab.project, 120, REMOTE_FULL_AT, '저장소', 'remote-' + i, false) : '연결 없음';
    const clone = cloneCell(p);
    return el('tr', idOk ? { class: 'ui-row-link', 'data-project': p.id, on: { click: (ev) => rowClick(ev, p.id) } } : {}, [
      el('td', { class: 'mono', 'data-label': 'ID' }, idOk ? idLink(p.id, i) : codeCell(p.id, 64, ID_FULL_AT, '프로젝트 ID', 'id-' + i, false)),
      el('td', { 'data-label': '경로' }, codeCell(p.path, MAX_PATH_BYTES, PATH_FULL_AT, '프로젝트 경로', 'path-' + i, true)),
      el('td', { 'data-label': '종류' }, el('span', { class: 'ui-code' }, inline(p.kind, 64))),
      el('td', { 'data-label': 'AI 전송 허용' }, el('span', { class: ['chip', ai ? 'c-wait' : 'c-idle'] }, ai ? '예' : '아니오')),
      el('td', { 'data-label': '저장소 연결' }, [
        el('div', { class: 'ui-pc-line' }, gl),
        clone === '-' ? null : el('div', { class: 'ui-pc-line', 'data-label': '복제' }, clone),
      ]),
      el('td', { 'data-label': '자동 병합' }, isObj(p.auto_merge) && p.auto_merge.enabled === true ? '켜짐' : '꺼짐'),
      el('td', { 'data-label': '병합 요청·AI 리뷰', 'data-summary': 'switches' }, switchSummary(p, idOk)),
      el('td', { class: 'rowmenu-cell' }, idOk ? rowMenu(p, i) : el('span', { class: 'note' }, '-')),
    ]);
  }

  // The id is a real link to the project screen (keyboard and screen readers); a click anywhere else on the row goes there
  // too, except on a button or link of the row (the long-value dialogs, the ⋯ menu).
  function idLink(id, i) {
    return el('a', { class: ['ui-code', 'ui-idlink'], href: '#/projects/' + id, 'data-focus-key': 'open-' + i, 'aria-label': '프로젝트 ' + inline(id, 64) + ' 열기' }, inline(id, 64));
  }
  function rowClick(ev, id) {
    let n = ev && ev.target;
    while (n && n.nodeType === 1) {
      const t = n.tagName;
      if (t === 'A' || t === 'BUTTON' || t === 'INPUT' || t === 'SELECT') return;
      if (n.getAttribute && n.getAttribute('data-project') === id) break;
      n = n.parentNode;
    }
    goTo(ctx, '#/projects/' + id);
  }

  // codeCell: a path-like value on one line (ui-code). Longer than `at` characters it is a quiet
  // button that shows the whole value in a dialog (a text node; sanitize() drops control and bidi
  // characters exactly like inline()). `tail` cuts a path at its start, so the folder name shows
  // (…/repos/docs): the box runs right to left, the text inside stays an isolated left-to-right run.
  function codeCell(v, max, at, title, key, tail) {
    const text = inline(v, max);
    const code = () => (tail ? el('span', { class: ['ui-code', 'ui-code-tail'] }, el('span', {}, text)) : el('span', { class: 'ui-code' }, text));
    if (text.length <= at) return code();
    const full = sanitize(v).slice(0, max);
    return el('button', {
      type: 'button', class: 'ui-cellbtn', 'aria-haspopup': 'dialog', 'data-focus-key': key,
      on: { click: (ev) => openTextDialog({ title, text: full, code: true, returnFocusTo: ev && ev.currentTarget }) },
    }, code());
  }

  // A provider-linked row: the switches in one line ("PR 켜짐 · AI 리뷰 OpenAI, Claude"); others '-'.
  const linked = (p, idOk) => idOk && typeof p.provider === 'string' && isObj(p.gitlab);
  function switchSummary(p, idOk) {
    if (!linked(p, idOk)) return '-';
    const sw = switchesOf(p);
    const revs = SWITCH_FLAGS.filter((f) => f !== 'pr' && f !== 'auto_revise' && f !== 'merge_on_pass' && sw[f]).map((f) => SWITCH_LABELS[f].replace('AI 리뷰: ', ''));
    // unbreakable parts, so a narrow column breaks only between them (never inside "PR 켜짐")
    return [el('span', { class: 'rowsum-part' }, '병합 요청 ' + (sw.pr ? '켜짐' : '꺼짐') + ' ·'), ' ',
      el('span', { class: 'rowsum-part' }, 'AI 리뷰'), ' ',
      revs.length ? revs.map((r, k) => [k ? ' ' : null, el('span', { class: 'rowsum-part' }, r + (k < revs.length - 1 ? ',' : ''))]) : el('span', { class: 'rowsum-part' }, '없음')];
  }

  // ---- docs/44: the row menu (⋯) ----
  // st.menu is the id of the row whose menu is open, so the menu survives a repaint. menuRefs are the
  // nodes of that menu as last painted (keyboard moves, outside clicks, placement).
  function rowMenu(p, i) {
    const open = st.menu === p.id;
    const menuId = 'rowmenu-' + p.id;
    const trigger = el('button', {
      type: 'button', class: 'rowmenu-trigger', 'data-focus-key': 'menu-' + p.id, title: '관리',
      'aria-label': '관리 (' + inline(p.id, 64) + ')', 'aria-haspopup': 'menu', 'aria-expanded': open ? 'true' : 'false',
      'aria-controls': open ? menuId : null,
      on: { click: (e) => { menuEvt = e; toggleMenu(p.id); }, keydown: (e) => onTriggerKey(e, p.id) },
    }, dotsIcon());
    triggers.set(p.id, trigger);
    if (!open) return el('div', { class: 'rowmenu-wrap' }, [trigger]);
    const items = [];
    const menu = el('div', {
      class: 'rowmenu', id: menuId, role: 'menu', 'aria-label': '관리 (' + inline(p.id, 64) + ')',
      on: { keydown: onMenuKey },
    }, menuSections(p, i, items));
    const wrap = el('div', { class: ['rowmenu-wrap', 'open'], on: { click: (e) => { menuEvt = e; } } }, [trigger, menu]);
    menuRefs = { id: p.id, trigger, menu, wrap, items };
    return wrap;
  }

  // The ⋯ icon: style.css paints three circles (an SVG mask in the text color) on this empty span.
  // No SVG nodes here: el() builds HTML only and this view never calls setAttribute itself.
  const dotsIcon = () => el('span', { class: 'rowmenu-icon', 'aria-hidden': 'true' });

  // menuSections: the ⋯ menu holds the deletion only (docs/58 phase 4: the switches, AI transfer and the repository
  // actions are on the project screen). `items` collects the focusable entries in order (↑↓ Home End).
  function menuSections(p, i, items) {
    const item = (attrs, children) => {
      const b = el('button', { type: 'button', role: 'menuitem', tabindex: '-1', ...attrs, class: ['rowmenu-item', attrs.class] }, children);
      items.push(b);
      return b;
    };
    const out = [];
    out.push(el('div', { class: 'rowmenu-sec', role: 'group', 'aria-label': '프로젝트 삭제' }, deleteItem(p, item)));
    return out;
  }

  // W3f: "프로젝트 삭제…" opens the deletion screens (delete.js). It is off while anything else of this page runs.
  function deleteItem(p, item) {
    const off = st.busy || flow.busy || cp.cloneBusy || del.busy;
    return [item({
      class: 'rowmenu-danger', 'data-focus-key': 'delete-' + p.id, 'data-action': 'delete', disabled: off, 'aria-describedby': off ? 'del-busy-hint-' + p.id : null,
      on: { click: closeThen(() => { if (!(st.busy || flow.busy || cp.cloneBusy || del.busy)) del.start(p); }) },
    }, [DEL_TEXT.menu, el('span', { class: 'sr' }, ' (' + inline(p.id, 64) + ')')]),
    off ? el('span', { class: ['hint', 'sr'], id: 'del-busy-hint-' + p.id }, DEL_TEXT.menuBusy) : null];
  }

  // closeThen: an item that starts a flow (signature, deletion, attach, clone) closes the menu first;
  // focus goes back to the row's ⋯ button, so a flow that stays on the list keeps it there.
  function closeThen(fn) {
    return () => {
      const id = st.menu;
      st.menu = null;
      if (!st.offBusy) st.offAsk = null;
      paint();
      if (id !== null) focusTrigger(id);
      fn();
    };
  }

  function focusTrigger(id) {
    const t = triggers.get(id);
    if (t && typeof t.focus === 'function') t.focus();
  }

  function enabledItems() {
    return menuRefs ? menuRefs.items.filter((b) => !b.hasAttribute('disabled')) : [];
  }

  function toggleMenu(id) {
    if (st.menu === id) { closeMenu(false); return; }
    st.menu = id;
    if (!st.offBusy) st.offAsk = null;
    paint();
    const first = enabledItems()[0];
    if (first) first.focus();
  }

  // closeMenu: the ⋯ button again, a click outside, Escape (focus back to the button) or Tab.
  function closeMenu(focus) {
    if (st.menu === null) return;
    const id = st.menu;
    st.menu = null;
    if (!st.offBusy) st.offAsk = null;
    paint();
    if (focus) focusTrigger(id);
  }

  function onTriggerKey(e, id) {
    if ((e.key === 'ArrowDown' || e.key === 'ArrowUp') && st.menu !== id) {
      if (typeof e.preventDefault === 'function') e.preventDefault();
      toggleMenu(id);
      if (e.key === 'ArrowUp') { const all = enabledItems(); if (all.length) all[all.length - 1].focus(); }
    }
  }

  function onMenuKey(e) {
    const all = enabledItems();
    if (all.length === 0) return;
    const at = all.indexOf(globalThis.document.activeElement);
    let next = null;
    if (e.key === 'ArrowDown') next = all[(at + 1) % all.length];
    else if (e.key === 'ArrowUp') next = all[at <= 0 ? all.length - 1 : at - 1];
    else if (e.key === 'Home') next = all[0];
    else if (e.key === 'End') next = all[all.length - 1];
    else if (e.key === 'Tab') {
      // the menu closes and the browser's Tab moves on from the ⋯ button (no preventDefault)
      const id = st.menu;
      st.menu = null;
      if (!st.offBusy) st.offAsk = null;
      paint();
      focusTrigger(id);
      return;
    }
    if (next) {
      if (typeof e.preventDefault === 'function') e.preventDefault();
      next.focus();
    }
  }

  // Outside clicks and Escape, for the life of this view. A click inside the open menu (or on its
  // button) was marked by the menu's wrapper on the way up, even when its handler repainted.
  function onDocClick(e) {
    if (st.menu === null || e === menuEvt) return;
    closeMenu(false);
  }
  function onDocKey(e) {
    if (st.menu === null || e.key !== 'Escape') return;
    if (typeof e.preventDefault === 'function') e.preventDefault();
    closeMenu(true);
  }

  // placeMenu (desktop): the menu is position: fixed under its button, right-aligned to it, so the
  // table's scroll box and the card never clip it; upward when there is more room above. Phones
  // (≤760px) draw it in the card's flow and need nothing here.
  function placeMenu() {
    const r = menuRefs;
    const w = globalThis.window;
    if (!r || st.menu !== r.id || !w || typeof r.trigger.getBoundingClientRect !== 'function') return;
    const m = r.menu;
    m.style.top = ''; m.style.left = ''; m.style.maxHeight = '';
    if (typeof w.matchMedia === 'function' && w.matchMedia('(max-width: 760px)').matches) return;
    const b = r.trigger.getBoundingClientRect();
    const gap = 4, edge = 8;
    const vh = w.innerHeight;
    const vw = (globalThis.document.documentElement && globalThis.document.documentElement.clientWidth) || w.innerWidth;
    const mh = m.scrollHeight, mw = m.offsetWidth;
    const below = vh - b.bottom - gap - edge, above = b.top - gap - edge;
    const up = mh > below && above > below;
    const room = Math.max(120, up ? above : below);
    const h = Math.min(mh, room);
    if (mh > room) m.style.maxHeight = room + 'px';
    m.style.top = Math.round(up ? b.top - gap - h : b.bottom + gap) + 'px';
    m.style.left = Math.round(Math.max(edge, Math.min(b.right - mw, vw - mw - edge))) + 'px';
  }

  // addPage: step 2 of the add wizard for the sources that list things (서버 폴더 등록, 기존 저장소 가져오기). The first step
  // (three cards) is views/projects-add.js; `취소` in the content goes back to it.
  function addPage(content) {
    const folder = st.source !== 'provider';
    return el('div', { class: ['panel', 'canvas'] }, [
      el('h1', { id: 'h-projects' }, folder ? '서버 폴더 등록' : '기존 저장소 가져오기'),
      el('p', { class: 'ui-sub' }, '프로젝트 추가 · 2단계'),
      el('p', { class: 'lead' }, folder ? '허용된 폴더 안의 저장소를 프로젝트로 등록합니다'
        : '제공자(GitLab·GitHub)에 있는 저장소를 골라 프로젝트로 가져옵니다. 목록에 없으면 경로를 직접 입력하세요'),
      el('div', { class: 'ui-rp-panel', id: 'rp-panel' }, content),
    ]);
  }

  // The 제공자 저장소 screen: provider and search on top, then the rows of one screen page, the pager and the
  // notes. Every server string is a text node; the path is also the title of its one-line code box.
  function renderRepos() {
    const tail = el('div', { class: ['ui-actions', 'ui-rp-foot'] }, [
      el('button', { type: 'button', class: 'btn', 'data-focus-key': 'rp-direct', disabled: st.busy || flow.busy, on: { click: () => startRemote('link', null) } }, '경로 직접 입력'),
      el('button', { type: 'button', class: 'btn', 'data-focus-key': 'cancel', on: { click: toList } }, '취소'),
    ]);
    if (rp.provStatus === 'idle' || rp.provStatus === 'loading') return addPage([skeleton(6, '제공자 목록을 불러오는 중'), tail]);
    if (rp.provStatus === 'failed') {
      return addPage([el('div', { class: ['ui-actions', 'ui-rp-fail'] }, [
        el('p', { class: ['note', 'err'], role: 'alert', 'data-rp-error': 'providers' }, REPO_TEXT.providersFailed),
        el('button', { type: 'button', class: 'btn', 'data-focus-key': 'rp-retry', on: { click: retryRepos } }, '다시 시도'),
      ]), tail]);
    }
    if (rp.provStatus === 'none') {
      return addPage([el('p', { class: 'note', role: 'status' }, [REPO_TEXT.noProviders, ' ', el('a', { href: '#/connections/providers' }, '제공자 화면')]), tail]);
    }
    const q = rp.query;
    const kind = q ? kindFor(q.id) : undefined;
    const loadingFirst = rp.status === 'loading' && rp.rows.length === 0;
    const pg = paginate(rp.rows, rp.page, REPO_PAGE_SIZE);
    const pages = repoPages();
    let body;
    if (rp.status === 'bad') body = [el('p', { class: ['note', 'err'], role: 'alert', 'data-rp-error': 'search' }, REPO_TEXT.badSearch)];
    else if (loadingFirst || (rp.status === 'idle' && !q)) body = [skeleton(6, '저장소 목록을 불러오는 중')];
    else {
      body = [
        rp.status === 'failed' ? el('div', { class: ['ui-actions', 'ui-rp-fail'] }, [
          el('p', { class: ['note', 'err'], role: 'alert', 'data-rp-error': 'list' }, [REPO_TEXT.failed, el('br'), repoFailWhy(rp.err)]),
          el('button', { type: 'button', class: 'btn', 'data-focus-key': 'rp-retry', on: { click: retryRepos } }, '다시 시도'),
        ]) : null,
        rp.status === 'loading' ? el('p', { class: ['note', 'ui-rp-status'], role: 'status' }, '더 불러오는 중…') : null,
        rp.rows.length === 0 && rp.status === 'ok'
          ? el('p', { class: 'note', 'data-rp-empty': '' }, q && q.search !== '' ? REPO_TEXT.none : REPO_TEXT.empty) : null,
        rp.rows.length > 0 ? el('ul', { class: 'ui-rp-list', 'aria-label': '저장소' }, pg.items.map((r, i) => repoItem(r, pg.from - 1 + i, kind))) : null,
        rp.rows.length > 0 ? renderPager({ ...pg, pages, more: rp.hasMore, onPage: onRepoPage }) : null,
        rp.hasMore && rp.rows.length > 0 ? el('p', { class: ['note', 'ui-rp-more'] }, REPO_TEXT.more) : null,
        rp.truncated || rp.capped ? el('p', { class: 'note', 'data-rp-truncated': '' }, REPO_TEXT.truncated) : null,
        rp.dropped > 0 ? el('p', { class: 'note' }, '서버가 보낸 항목 ' + rp.dropped + '개는 모양이 맞지 않아 보이지 않습니다') : null,
      ];
    }
    return addPage([
      el('div', { class: ['form', 'ui-rp-tools'] }, [
        el('div', { class: 'field' }, [el('label', { for: 'rp-provider' }, '제공자'), rp.sel]),
        el('div', { class: 'field' }, [el('label', { for: 'rp-search' }, '찾기'), rp.input,
          el('span', { class: 'hint', id: 'rp-search-hint' }, '경로·이름 일부. 입력을 멈추거나 Enter를 누르면 찾습니다')]),
      ]),
      rp.note ? el('p', { class: ['note', 'err'], role: 'alert', 'data-rp-error': 'pick' }, rp.note) : null,
      ...body,
      tail,
    ]);
  }

  // repoItem: one repository. A row that can be linked is one button (the whole row); a row that can not
  // (already a project here, or archived on GitHub) is a disabled button with the reason as text under it.
  function repoItem(r, i, kind) {
    const why = r.added ? REPO_TEXT.added : r.archived === true ? REPO_TEXT.archived : null;
    const badges = [];
    if (r.added) badges.push(el('span', { class: ['chip', 'c-done', 'ui-rp-badge'], 'data-badge': 'added' }, r.project ? '이미 추가됨 · ' + r.project : '이미 추가됨'));
    if (kind === 'github' && r.private === true) badges.push(el('span', { class: ['chip', 'c-idle', 'ui-rp-badge'], 'data-badge': 'private' }, '비공개'));
    if (kind === 'github' && r.private === false) badges.push(el('span', { class: ['chip', 'c-run', 'ui-rp-badge'], 'data-badge': 'public' }, '공개'));
    if (kind === 'github' && r.archived === true) badges.push(el('span', { class: ['chip', 'c-wait', 'ui-rp-badge'], 'data-badge': 'archived' }, '보관됨'));
    const name = inline(r.name, 200);
    return el('li', { class: ['ui-rp-row', why ? 'is-off' : null], 'data-rp-row': r.path }, [
      el('button', {
        type: 'button', class: 'ui-rp-pick', disabled: !!why || flow.busy, 'aria-describedby': why ? 'rp-why-' + i : null, 'data-focus-key': 'rp-row-' + i,
        on: { click: () => pickRepo(r) },
      }, [
        el('span', { class: 'ui-rp-main' }, [
          el('span', { class: 'ui-code', title: r.path }, r.path),
          name !== '' ? el('span', { class: 'ui-rp-name' }, name) : null,
        ]),
        badges.length ? el('span', { class: 'ui-rp-badges' }, badges) : null,
      ]),
      why ? el('p', { class: 'ui-rp-why', id: 'rp-why-' + i }, why) : null,
    ]);
  }

  function renderForm() {
    const f = st.form;
    if (!f) {
      // nothing to register here, or the folders could not be read (docs/54: the tabs stay)
      const n = st.folderNote || { error: false, text: '' };
      return addPage([
        el('p', { class: n.error ? ['note', 'err'] : 'note', role: n.error ? 'alert' : 'status', 'data-folder-note': n.error ? 'error' : 'empty' }, n.text),
        el('div', { class: 'ui-actions' }, [
          n.retry ? el('button', { type: 'button', class: 'btn', 'data-focus-key': 'folder-retry', disabled: st.busy, on: { click: startRegister } }, '다시 시도') : null,
          el('button', { type: 'button', class: 'btn', 'data-focus-key': 'cancel', on: { click: toList } }, '취소'),
        ]),
      ]);
    }
    const field = (labelText, id, control, hint) => el('div', { class: 'field' }, [
      el('label', { for: id }, labelText), control, hint ? el('span', { class: 'hint' }, hint) : null,
    ]);
    return addPage([
      el('div', { class: 'form' }, [
        field('저장소', 'p-cand', f.cand, '아직 등록되지 않은 저장소만 나옵니다.'),
        field('프로젝트 ID', 'p-id', f.id, '소문자·숫자·하이픈, 40자 이내'),
        field('종류(정책 클래스)', 'p-kind', f.kind),
        el('div', { class: 'field' }, [
          el('div', { class: 'row' }, [f.ai, ' ', el('label', { for: 'p-ai' }, 'AI 전송 허용 (기본: 꺼짐)')]),
          el('span', { class: 'hint' }, '켜면 AI 계획 기능이 파일 일부를 OpenAI로 보낼 수 있습니다'),
        ]),
        f.problem,
        noteNode(),
        el('div', { class: 'row' }, [
          el('button', { type: 'button', class: ['btn', 'primary'], 'data-focus-key': 'confirm', disabled: st.busy, on: { click: submitForm } }, '변경 내용 확인'),
          ' ',
          el('button', { type: 'button', class: 'btn', 'data-focus-key': 'cancel', on: { click: toList } }, '취소'),
        ]),
      ]),
    ]);
  }

  function renderConfirm() {
    const s = st.sent;
    const isSwitch = s.action === ACTION_SET_FLAG && SWITCH_FLAGS.includes(s.fields.flag);
    const aiNew = isSwitch ? false : s.action === ACTION_REGISTER ? s.fields.ai_context : s.fields.value;
    const li = (k, v, attrs) => el('li', attrs || {}, [el('b', {}, k), ': ', el('span', { class: 'mono' }, v)]);
    let facts;
    if (isSwitch) {
      // docs/42: project / the item that changes / before -> after
      const oo = (b) => (b ? '켜짐' : '꺼짐');
      const old = st.view ? st.view.old : !s.fields.value;
      facts = [li('프로젝트', s.subject), li('바뀌는 항목', SWITCH_LABELS[s.fields.flag], { 'data-field': 'flag' }),
        li('이전 → 이후', oo(old) + ' → ' + oo(s.fields.value), { 'data-field': 'value' })];
    } else {
      facts = [li('프로젝트 ID', s.subject)];
      if (s.action === ACTION_REGISTER) {
        facts.push(li('경로', s.fields.path), li('종류', s.fields.kind));
      } else {
        facts.push(li('바꿀 설정', 'AI 전송 허용'));
        if (st.view && st.view.path) facts.push(li('경로', inline(st.view.path, MAX_PATH_BYTES)));
      }
      const yn = (b) => (b ? '예' : '아니오');
      const aiValue = s.action === ACTION_SET_FLAG && st.view ? yn(st.view.old) + ' → ' + yn(aiNew) : yn(aiNew);
      facts.push(li('AI 전송 허용', aiValue, { 'data-field': 'ai_context' }));
    }

    let controls;
    if (st.problems.length > 0) {
      controls = el('div', { class: 'trunc', role: 'alert', 'data-warn': 'mismatch' }, TEXT.mismatch);
    } else {
      controls = el('div', { class: 'confirm' }, [
        st.signerNote ? el('p', { class: 'note' }, st.signerNote) : null,
        st.signer && supported()
          ? el('button', {
            type: 'button', class: ['btn', 'primary'], 'data-focus-key': 'sign', disabled: st.busy, on: { click: onSign },
          }, '패스키로 승인')
          : null,
      ]);
    }
    const msgText = st.problems.length === 0 ? st.resp.message : '';
    return el('div', { class: ['panel', 'canvas'] }, [
      el('h1', { id: 'h-projects' }, '변경 내용 확인'),
      el('p', { class: 'lead' }, '아래 내용이 전부입니다. 서명하면 바로 적용됩니다.'),
      el('ul', { class: 'pfacts', 'aria-label': '바뀌는 내용' }, facts),
      aiNew ? el('div', { class: 'trunc', 'data-emph': 'ai-on', role: 'note' }, TEXT.aiOn) : null,
      st.problems.length === 0
        ? el('section', { class: 'sec', 'aria-labelledby': 'h-says' }, [
          el('h2', { id: 'h-says' }, '서버의 설명'),
          el('ul', {}, st.resp.preview.map((x) => el('li', { 'data-preview': 'item' }, x))),
        ])
        : null,
      msgText
        ? el('section', { class: 'sec', 'aria-labelledby': 'h-msg' }, [
          el('h2', { id: 'h-msg' }, '서명할 메시지 (서버가 만든 원문)'),
          el('pre', { class: 'msg', role: 'region', tabindex: '0', 'aria-label': '서명할 메시지' }, msgText),
          el('p', { class: 'note' }, '5분 안에 서명하세요. 서명 단추는 이 화면이 다시 계산한 해시가 서버 값과 같을 때만 나옵니다'),
        ])
        : null,
      controls,
      noteNode(),
      el('p', {}, [el('button', { type: 'button', class: 'btn', 'data-focus-key': 'cancel', on: { click: toList } }, '취소')]),
    ]);
  }

  function renderResult() {
    const r = st.result;
    return el('div', { class: ['panel', 'canvas'] }, [
      el('h1', { id: 'h-projects' }, r.pending ? '적용하는 중' : r.error ? '변경하지 못했습니다' : '완료'),
      el('p', { class: r.error ? ['note', 'err'] : ['note', 'ok'], role: r.error ? 'alert' : 'status', 'data-result': r.error ? 'error' : r.pending ? 'pending' : 'ok' }, r.text),
      r.pending ? null : backButton(!r.error, st.sent ? st.sent.subject : ''),
    ]);
  }

  // docs/53 W-D4: the form the address asks for, once the list is there. Nothing is submitted.
  async function applyPrefill(pre) {
    if (gone() || st.step !== 'list' || st.busy || flow.busy) return;
    const provs = await readProviders();
    if (provs === null || gone() || st.step !== 'list') return;
    const p = provs.find((x) => x.id === pre.provider);
    const fits = !!p && (pre.mode === 'project' ? validOwnerForKind(p.kind, pre.group) : p.kind === 'gitlab');
    if (!fits) {
      // an unknown provider or a value of the wrong kind: the plain create form (the wizard) or the list
      if (mode === 'add') openCreateForm(provs, pre.provider);
      else paint();
      return;
    }
    cp.f = buildCreateForm();
    cp.f.provider.value = p.id;
    st.step = 'cp_form';
    paint();
    await loadGroups(p.id, pre.mode === 'project' ? pre.group : null);
    const f = cp.f;
    if (gone() || st.step !== 'cp_form' || !f || f.provider.value !== p.id || cp.groups === null) return; // a failed read says so on the form
    if (pre.mode === 'project') {
      if (f.group.value !== pre.group) {
        setProblem(f, PREFILL_GROUP_MISSING);
        paint();
      }
      return;
    }
    if (pre.parent !== '' && !cp.groups.some((g) => g.path === pre.parent)) {
      setProblem(f, PREFILL_PARENT_MISSING);
      paint();
      return;
    }
    openGroupForm();
    if (cp.g) cp.g.parent.value = pre.parent;
    paint();
  }

  // ---- the add wizard: choosing a source (docs/58 phase 4) ----
  // startSource opens the screen of a source. q is what parseAddQuery gives (or {source} from a card).
  async function startSource(q) {
    if (!q || !ADD_SOURCES.includes(q.source) || st.busy || flow.busy) return;
    if (q.source === 'folder') return startRegister();
    if (q.source === 'new') {
      if (q.provider && q.group) return applyPrefill({ mode: 'project', provider: q.provider, group: q.group });
      if (q.provider && q.parent !== null && q.parent !== undefined) return applyPrefill({ mode: 'group', provider: q.provider, parent: q.parent });
      return startCreate(q.provider || undefined);
    }
    if (q.provider) rp.provider = q.provider;
    rp.want0 = q.provider && q.path ? { provider: q.provider, path: q.path } : null;
    showRepos();
  }

  // chooseSource: a card was pressed. The address follows (pushState: Back goes to the first step), then the source opens.
  function chooseSource(source) {
    if (!ADD_SOURCES.includes(source) || st.busy || flow.busy) return Promise.resolve();
    if (typeof opts.setQuery === 'function') opts.setQuery('#/projects/add?source=' + source);
    return startSource({ source, provider: null, group: null, parent: null, path: null });
  }

  const ctl = {
    mode,
    ctx,
    st,
    cp,
    flow,
    del,
    ready: null,
    get policy() { return st.policy; },
    get busy() { return st.busy || st.offBusy || flow.busy || cp.cloneBusy || del.busy; },
    paint: () => paint(),
    gone,
    loadList,
    reload,
    toHome: () => toList(),
    onSwitch,
    propose,
    startRemote,
    retryClone,
    startCreate,
    startRegister,
    chooseSource,
    startSource,
    noteNode,
    resetTriggers: () => { triggers = new Map(); },
    setTrigger: (key, node) => { triggers.set(key, node); },
    focusTrigger,
    renderList,
    renderLoading,
    kindFor,
    ACTION_SET_FLAG,
    FLAG_AI_CONTEXT,
  };

  // One read per visit and after each change: the page never polls, so a refresh can not wipe a confirmation.
  if (mode === 'add') {
    st.step = 'list'; // the first step (the cards) is drawn at once; the registry is read in the background
    ctx.root.append(render());
    const q = parseAddQuery(routeQuery());
    ctl.ready = loadList().then(() => (q ? startSource(q) : undefined));
    return ctl;
  }
  ctx.root.append(render());
  if (mode === 'list') loadExpiry();
  loadPolicy();
  ctl.ready = loadList();
  return ctl;
}

// projectsView: the list (#/projects). It returns the promise of its first read.
export function projectsView(ctx) {
  const ctl = createProjectsController(ctx, { mode: 'list' });
  return ctl.ready;
}

// resolveSigner: the passkey of the logged-in principal (this tab's login, or
// GET /auth/signers once per page load).
export async function resolveSigner(ctx) {
  const s = ctx.session;
  if (!s || s.kind !== 'session' || typeof s.principal !== 'string') return { error: TEXT.noPasskeySession };
  const rem = rememberedPasskey();
  if (rem && rem.signer === s.principal) return { id: rem.signer, credentialId: rem.credentialId, rpId: rem.rpId };
  const list = await activeSigners({ get: ctx.get });
  const found = list.find((x) => x.id === s.principal);
  if (!found) return { error: TEXT.noSigner };
  return { id: found.id, credentialId: found.credential_id };
}

registerView('projects', projectsView);
