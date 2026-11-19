// providers.js: GitLab and GitHub providers (#/connections/providers) and the machinery of the
// other signed changes of the provider screens (a new group, a new project, a
// link to an existing repository, a remote attached to a project). Every change is SIGNED:
//
//   form -> POST .../propose (stores nothing) -> confirmation screen ->
//   passkey signature -> POST .../apply -> result
//
// The confirmation screen shows what will change in the browser's own words
// (the fields THIS page sent) next to the server's sentences, and offers the
// signature only when the server's proposal says the same thing: the echoed
// fields equal the ones sent, the server's `change` equals the SHA-256 the
// browser computes itself over the canonical JSON of those fields (the same
// bytes as Go's registrymsg), the message to sign carries that change, and
// for a new project, a link or an attach the deploy key line hashes to the signed
// deploy_key_sha256 and its fingerprint (computed here from the key blob, as
// ssh-keygen -l does) is the one the server shows, and for a GitHub project the
// chosen visibility is the one the proposal says. Otherwise there is a fixed
// warning and no sign button.
//
// There is NO secret input on these screens: a provider points at a token by
// NAME (token_ref) chosen from the token list of the token screen.
//
// Every string from the server is a text node (el()); the server's error words
// are never shown, only fixed sentences chosen by code. Nothing is stored in
// the browser, and this file never reads the clock. Its only navigation is the
// groups panel's way to a filled-in form of the projects screen (docs/53 W-D4),
// to an address built from a checked provider id and group path.

import { el, inline, sanitize, clear, findHostile, whyBox } from '../render.js';
import { registerView } from '../router.js';
import { withConnectionTabs } from './connections.js';
import { replaceContent } from '../shell.js';
import { skeleton, openDialog, openTextDialog, renderPager, paginate, copyText, goToRoute } from '../ui.js';
import {
  signRegistryChange, checkRegistryMessage, sha256Hex, sha256HexBytes, hexToBytes, activeSigners, rememberedPasskey, supported, waText,
} from '../webauthn.js';

// --- constants shared with the server (TestConstantsAgreeWithWeb compares them) ---

export const PROVIDER_ID_RE = /^[a-z][a-z0-9-]{0,39}$/;
export const TOKEN_REF_RE = /^[a-z][a-z0-9-]{0,39}$/;
export const NAME_RE = /^[a-z][a-z0-9-]{1,39}$/;
export const HASH_RE = /^[0-9a-f]{64}$/;
export const DEPLOY_KEY_RE = /^(ssh-ed25519|ssh-rsa|ecdsa-sha2-nistp(?:256|384|521)|sk-ssh-ed25519@openssh\.com) [A-Za-z0-9+/]{16,1000}={0,2}(?: [!-~]{1,100})?$/;
export const NAME_MAX = 40;
export const MAX_GROUP_DEPTH = 4;
export const MAX_DESCRIPTION_RUNES = 200;
export const URL_MAX = 200;
export const TEMPLATES = ['basic', 'go', 'python', 'node', 'expo'];
export const PUBLISH_MODES = ['write', 'read'];
// How an orphan record came to be: a half-made repository ('created') or an existing
// one that may hold this server's deploy key ('linked'). Absent = created (older server).
export const ORPHAN_ORIGINS = ['created', 'linked'];
export const PARTIAL_STEPS = ['project', 'first_commit', 'default_branch', 'protect', 'deploy_key', 'register'];
// The only string fields that may be "" (registrymsg's emptyOK).
// docs/59 U-D3: set_provider.web_url too (empty = no web address of its own).
export const EMPTY_OK = ['create_group.parent_path', 'create_project.description', 'set_provider.web_url'];
export const ACTION_SET_PROVIDER = 'set_provider';
export const ACTION_DELETE_PROVIDER = 'delete_provider';
export const ACTION_CREATE_GROUP = 'create_group';
export const ACTION_CREATE_PROJECT = 'create_project';
export const ACTION_LINK_PROJECT = 'link_project';
export const ACTION_ATTACH_REMOTE = 'attach_remote';
// W3f: the four signed deletion actions (registrymsg.Action*). TestConstantsAgreeWithWeb compares them.
export const ACTION_REMOVE_PROJECT = 'remove_project';
export const ACTION_DELETE_REMOTE_REPO = 'delete_remote_repo';
export const ACTION_REMOVE_DEPLOY_KEY = 'remove_deploy_key';
export const ACTION_CLEAR_ORPHAN = 'clear_orphan';
// docs/52: deleting a GitLab group this tool created (registrymsg.ActionDeleteGroup; TestConstantsAgreeWithWeb).
export const ACTION_DELETE_GROUP = 'delete_group';
export const DELETE_ACTIONS = [ACTION_REMOVE_PROJECT, ACTION_DELETE_REMOTE_REPO, ACTION_REMOVE_DEPLOY_KEY, ACTION_CLEAR_ORPHAN];
// remote_id of delete_remote_repo: 1 to 15 digits, no leading zero (registrymsg.ValidRemoteID).
export const REMOTE_ID_RE = /^[1-9][0-9]{0,14}$/;
// docs/55 X-D1: the signed counts of a group delete (what the person saw): a decimal 0..99.
export const EXPECTED_COUNT_RE = /^(0|[1-9][0-9]?)$/;
// docs/56 Y-D1: registered_sha256 of a group delete without projects registered on this server (the SHA-256 of
// the empty input), and the project id rule of the registry (broker projectIDRE) the listed ids must match.
export const EMPTY_SHA256 = 'e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855';
export const PROJECT_ID_RE = /^[a-z][a-z0-9-]{0,39}$/;
// W3e: provider kinds (set_provider.kind), the visibility of a new GitHub repository
// (signed, no default), the GitHub address defaults and the name rules of a GitHub
// owner / repository. TestConstantsAgreeWithWeb compares all of them with registrymsg.
export const PROVIDER_KINDS = ['gitlab', 'github'];
export const VISIBILITIES = ['public', 'private'];
export const OPTIONAL_CREATE_FIELDS = ['visibility'];
export const GITHUB_API_URL = 'https://api.github.com';
export const GITHUB_SSH_URL = 'ssh://git@github.com';
export const GITHUB_LOGIN_RE = /^[A-Za-z0-9][A-Za-z0-9_-]{0,38}$/;
export const GITHUB_REPO_RE = /^[A-Za-z0-9._-]{1,100}$/;
export const MAX_REMOTE_SEGMENTS = 5;
export const MAX_REMOTE_SEGMENT_LEN = 100;
export const MAX_REMOTE_PATH_LEN = 255;

// Timeouts (ms). The server may take about 25 s for a provider or group write and
// about 90 s for a create (GitLab calls plus the automatic clone); a clone alone
// is limited to 120 s there. The browser must outwait all of them: if it gave up
// first, a call that succeeded would look like a failure. A timeout is never a
// "no": it is "unknown" and nothing is sent again.
export const PROPOSE_TIMEOUT_MS = 25000;
export const PROVIDER_TIMEOUT_MS = 30000;
export const CREATE_APPLY_TIMEOUT_MS = 130000;
export const CLONE_TIMEOUT_MS = 130000;
// A link or an attach reads the registry through the broker already while proposing (up to
// 15 s) and again when applying, and a link then clones: they outwait orchd like a create.
export const LINK_PROPOSE_TIMEOUT_MS = 30000;
export const LINK_APPLY_TIMEOUT_MS = 130000;
// W3f: the delete applies outwait orchd (broker op up to 70 s plus the local removal); the removal preview
// runs git and a size walk on the server (budget 25 s) and the signed proposals read the broker.
export const DELETE_APPLY_TIMEOUT_MS = 130000;
export const DELETE_PROPOSE_TIMEOUT_MS = 30000;
export const REMOVAL_PREVIEW_TIMEOUT_MS = 30000;
export const ATTACH_APPLY_TIMEOUT_MS = 130000;
// docs/52/53: the group reads (the overview of every group and the live describe of one) wait for the
// broker's GitLab reads (orchd up to 70 s); the propose reads the group again, and the apply reads it and
// then waits for the delete (orchd up to 70 s + 55 s). The browser outwaits all of them.
export const GROUP_OVERVIEW_TIMEOUT_MS = 80000;
export const GROUP_DESCRIBE_TIMEOUT_MS = 80000;
export const GROUP_DELETE_PROPOSE_TIMEOUT_MS = 80000;
export const GROUP_DELETE_APPLY_TIMEOUT_MS = 130000;

const MAX_PREVIEW_LINES = 14;
const MAX_PREVIEW_CHARS = 600;
const MAX_KEY_LINE = 1300;
const MAX_ROWS = 200;
const KEY_PREFIX_CHARS = 48;

// The server's FIXED preview lines (internal/orch/api createPreview), compared whole:
// a description that happens to contain such words is on its own "설명:" line and
// can neither fake nor break the gate. TestConstantsAgreeWithWeb pins them.
export const PREVIEW_AI_ON = '[중요] 이 프로젝트의 파일 내용이 외부 AI 서비스(OpenAI)로 전송될 수 있게 허용합니다. AI 계획 기능을 쓰면 요구사항과 저장소의 일부 파일 내용이 서비스 밖으로 나갑니다';
export const PREVIEW_AI_OFF = '이 프로젝트의 파일 내용은 AI 서비스로 전송되지 않습니다(전송 허용 꺼짐)';
export const PREVIEW_PUBLISH_WRITE = '게시 권한 — 쓰기: 이 서버가 브랜치를 올릴 수 있는 배포 키로 등록합니다';
export const PREVIEW_PUBLISH_READ = '게시 권한 — 읽기: 배포 키는 읽기 전용으로 등록합니다(이 서버는 브랜치를 올리지 못합니다)';
// The provider select fires a change per arrow key: the group list (a GitLab call
// with an hourly limit) is read once the select has been quiet this long, or on blur.
export const GROUP_SETTLE_MS = 400;
// The fixed preview lines of the W3e proposals (internal/orch/api createPreview, remotePreview),
// compared whole like the AI lines: a proposal for a public repository must say so exactly once.
export const PREVIEW_VIS_PUBLIC = '[중요] 공개 저장소로 만듭니다: 인터넷의 누구나 이 저장소의 코드를 읽을 수 있습니다';
export const PREVIEW_VIS_PRIVATE = '비공개 저장소로 만듭니다: 초대받은 사람만 볼 수 있습니다';
export const PREVIEW_ATTACH_PUSH_WARN = '[중요] 게시 권한이 쓰기입니다: 이 프로젝트의 로컬 저장소 기록(커밋 이력)이 이 원격으로 올라갈 수 있습니다. 원격이 공개 저장소라면 누구나 그 기록을 읽을 수 있습니다';
export const PREVIEW_KEY_WARN = '[중요] 이미 있는 저장소의 설정에 이 서버의 배포 키가 등록됩니다. 이 도구는 저장소를 만들거나 지우거나 다른 설정을 바꾸지 않습니다. 연결한 저장소는 이 도구로 지울 수 없고, 등록한 키는 삭제 화면의 "배포 키만 떼기"로 뗄 수 있습니다';

// W3f: marks of the server's fixed deletion lines (internal/orch/api deletePreview; TestConstantsAgreeWithWeb pins them).
export const PREVIEW_DEL_LEGACY_MARK = '처음부터 있던(legacy) 프로젝트입니다';
export const PREVIEW_DEL_IRREVERSIBLE_MARK = '[중요] 되돌릴 수 없습니다';
export const PREVIEW_DEL_REMOTE_MARK = '[중요] 원격 저장소 ';
export const PREVIEW_DEL_ALSO_MARK = '원격 삭제가 끝나면 이 서버의 복제본 폴더(';

const has = (o, k) => Object.prototype.hasOwnProperty.call(o, k);
const isObj = (x) => x !== null && typeof x === 'object' && !Array.isArray(x);
const SCHEMA = {
  [ACTION_SET_PROVIDER]: { kind: 's', base_url: 's', ssh_url: 's', token_ref: 's', web_url: 's' },
  [ACTION_DELETE_PROVIDER]: {},
  [ACTION_CREATE_GROUP]: { name: 's', path: 's', parent_path: 's' },
  [ACTION_CREATE_PROJECT]: { provider: 's', group_path: 's', template: 's', description: 's', ai_context: 'b', publish: 's', deploy_key_sha256: 's' },
  [ACTION_LINK_PROJECT]: { provider: 's', remote_path: 's', ai_context: 'b', publish: 's', deploy_key_sha256: 's' },
  [ACTION_ATTACH_REMOTE]: { provider: 's', remote_path: 's', publish: 's', deploy_key_sha256: 's' },
  [ACTION_REMOVE_PROJECT]: { scope: 's', legacy_ack: 'b', detach_key: 'b' },
  [ACTION_DELETE_REMOTE_REPO]: { remote_path: 's', remote_id: 's', confirm_name: 's', also_local: 'b' },
  [ACTION_REMOVE_DEPLOY_KEY]: { remote_path: 's' },
  [ACTION_CLEAR_ORPHAN]: { project: 's' },
  [ACTION_DELETE_GROUP]: { group_path: 's', group_id: 's', confirm_name: 's', expected_projects: 's', expected_subgroups: 's', expected_registered: 's', registered_sha256: 's' },
};
// Fields that may be present or absent (registrymsg's optionalFields): `visibility` of a GitHub
// create. Whether it must be there is the server's call per provider kind; this page sends it
// for a GitHub provider and never for GitLab.
const OPTIONAL = { [ACTION_CREATE_PROJECT]: { visibility: 's' } };

// --- shape validators (ports of internal/registrymsg/names.go) ----------------
// The server is the authority. These only keep a bad value from costing a
// proposal; where this page is stricter than the server (IPv6 address
// literals are not offered) a proposal is simply not made.

export const validName = (s) => typeof s === 'string' && NAME_RE.test(s);

export function validGroupPath(s) {
  if (typeof s !== 'string') return false;
  const segs = s.split('/');
  return segs.length >= 1 && segs.length <= MAX_GROUP_DEPTH && segs.every(validName);
}

// validOwnerField: the SIGNED owner field of create_project (port of registrymsg.ValidOwnerField):
// a superset of a GitLab group path and a GitHub login. Which of them a provider
// accepts is the server's call (the broker op checks it before the signature).
export function validOwnerField(s) {
  if (typeof s !== 'string' || s.length < 1 || s.length > 100) return false;
  const segs = s.split('/');
  return segs.length <= MAX_GROUP_DEPTH + 1 && segs.every((g) => g !== '' && g !== '.' && g !== '..' && /^[A-Za-z0-9._-]+$/.test(g));
}

// validGitHubOwner: the signed owner of a GitHub create (port of registrymsg.ValidGitHubOwner):
// one login, case kept, no trailing hyphen.
export const validGitHubOwner = (s) => typeof s === 'string' && GITHUB_LOGIN_RE.test(s) && !s.endsWith('-');

// validGitHubRepoName: a GitHub repository name (port of registrymsg.ValidGitHubRepoName).
export function validGitHubRepoName(s) {
  if (typeof s !== 'string' || !GITHUB_REPO_RE.test(s) || s === '.' || s === '..') return false;
  return !(s.length >= 4 && s.slice(-4).toLowerCase() === '.git');
}

// validRemotePath: a remote repository path (port of registrymsg.ValidRemotePath): 2 to 5
// segments of [A-Za-z0-9._-], none empty, "." or "..", none ending in ".git", each at most 100
// bytes, the whole at most 255. Case is kept; per provider kind see validRemotePathForKind.
export function validRemotePath(s) {
  if (typeof s !== 'string' || s.length > MAX_REMOTE_PATH_LEN) return false;
  const segs = s.split('/');
  if (segs.length < 2 || segs.length > MAX_REMOTE_SEGMENTS) return false;
  return segs.every((g) => g !== '' && g !== '.' && g !== '..' && g.length <= MAX_REMOTE_SEGMENT_LEN && /^[A-Za-z0-9._-]+$/.test(g) && g.slice(-4).toLowerCase() !== '.git');
}

// validRemotePathForKind: the remote path a provider's client accepts (registrymsg.ValidRemotePathForKind).
export function validRemotePathForKind(kind, s) {
  if (!validRemotePath(s)) return false;
  const i = s.lastIndexOf('/');
  if (kind === 'github') return s.split('/').length === 2 && validGitHubLogin(s.slice(0, i)) && validGitHubRepoName(s.slice(i + 1));
  if (kind === 'gitlab') return i > 0 && validGroupPath(s.slice(0, i)) && validName(s.slice(i + 1));
  return false;
}
const validGitHubLogin = (s) => typeof s === 'string' && GITHUB_LOGIN_RE.test(s);

// validOwnerForKind: the provider-specific rule of the signed owner field (registrymsg.ValidOwnerForKind).
export function validOwnerForKind(kind, s) {
  if (kind === 'gitlab') return validGroupPath(s);
  if (kind === 'github') return validGitHubOwner(s);
  return false;
}

// validConfirmName: the typed repository name of a remote deletion (registrymsg.ValidConfirmName):
// one remote-path segment, case kept.
export function validConfirmName(s) {
  return typeof s === 'string' && s !== '' && s.length <= MAX_REMOTE_SEGMENT_LEN && !s.includes('/') && validRemotePath('x/' + s);
}

// validOrphanProject (registrymsg.ValidOrphanProject): a GitLab project (lowercase group path plus name)
// or any remote path.
export function validOrphanProject(s) {
  if (typeof s !== 'string') return false;
  const i = s.lastIndexOf('/');
  const gitlabShape = i >= 0 && validGroupPath(s.slice(0, i)) && validName(s.slice(i + 1)) && s.split('/').length <= MAX_GROUP_DEPTH + 1;
  return gitlabShape || validRemotePath(s);
}

// A project path as the registry holds it: 2 to 5 names (a group path and the project name).
export function validProjectPath(s) {
  if (typeof s !== 'string') return false;
  const segs = s.split('/');
  return segs.length >= 2 && segs.length <= MAX_GROUP_DEPTH + 1 && segs.every(validName);
}

const BAD_DESC_CHAR = /[\p{Cc}\p{Cf}\p{Zl}\p{Zp}\p{Co}\p{Cs}�]/u;

// validDescription: "" or at most 200 CODE POINTS (not UTF-16 units) without
// control, format (bidi, zero-width), line/paragraph separator or private-use characters.
export function validDescription(s) {
  if (typeof s !== 'string') return false;
  if ([...s].length > MAX_DESCRIPTION_RUNES) return false;
  // Also what this page itself refuses to show on a signing screen (variation selectors,
  // Hangul fillers, combining grapheme joiner, ...): Go is looser here, the page is stricter,
  // so the form never makes a proposal whose own preview the page would then reject.
  return !BAD_DESC_CHAR.test(s) && findHostile(s) === null;
}

const HOST_LABEL_RE = /^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$/;
const IPV4_RE = /^(0|[1-9][0-9]{0,2})(\.(0|[1-9][0-9]{0,2})){3}$/;

function validPort(p) {
  if (p === '' || p.length > 5 || p[0] === '0' || !/^[0-9]+$/.test(p)) return false;
  const n = Number(p);
  return n >= 1 && n <= 65535;
}

function validHostname(h) {
  if (h === '' || h.length > 253) return false;
  const labels = h.split('.');
  if (!labels.every((l) => HOST_LABEL_RE.test(l))) return false;
  // a name whose last label is all digits can only be a canonical dotted quad
  if (/^[0-9]+$/.test(labels[labels.length - 1])) {
    return IPV4_RE.test(h) && h.split('.').every((x) => Number(x) <= 255);
  }
  return true;
}

function validAuthority(a) {
  if (a === '' || a.startsWith('[')) return false;
  let host = a;
  const i = a.indexOf(':');
  if (i >= 0) {
    host = a.slice(0, i);
    if (!validPort(a.slice(i + 1))) return false;
  }
  return validHostname(host);
}

export function validBaseUrl(s) {
  if (typeof s !== 'string' || s.length > URL_MAX) return false;
  if (s.startsWith('http://')) return validAuthority(s.slice(7));
  if (s.startsWith('https://')) return validAuthority(s.slice(8));
  return false;
}

// githubBaseUrlProblem: null when s can be the API address of a GitHub provider, else why not:
// 'shape' (not http(s)://host[:port]), 'web_host' (github.com is the web site, the API of
// github.com is api.github.com), 'http' (plain http only for an address literal of a private or
// tailnet GitHub Enterprise Server: the server decides which). Like the broker's rule.
export function githubBaseUrlProblem(s) {
  if (!validBaseUrl(s)) return 'shape';
  const host = s.replace(/^https?:\/\//, '').split(':')[0];
  if (host === 'github.com' || host === 'www.github.com') return 'web_host';
  if (s.startsWith('http://') && !IPV4_RE.test(host)) return 'http';
  return null;
}

// validWebUrl: the web address of a GitLab provider (docs/59 U-D2, registrymsg.ValidProviderWebURL): "" or
// http(s)://host[:port] (no path, query, fragment, user information or trailing '/', printable ASCII, at most
// 200 bytes). The page uses the base_url rule for it, which is a subset of Go's (lowercase host names,
// canonical IPv4, port 1..65535, no IPv6 literals): a value the page refuses is simply not proposed.
export const validWebUrl = (s) => s === '' || validBaseUrl(s);

export function validSshUrl(s) {
  if (typeof s !== 'string' || s.length > URL_MAX || !s.startsWith('ssh://git@')) return false;
  return validAuthority(s.slice(10));
}

// --- canonical change (the same bytes as Go's registrymsg.CanonicalChange) ----

export class ChangeError extends Error {
  constructor(why) {
    super(why);
    this.name = 'ChangeError';
  }
}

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

function checkField(action, name, v) {
  const ok = (cond) => { if (!cond) throw new ChangeError('bad ' + name); };
  switch (action + '.' + name) {
    case ACTION_SET_PROVIDER + '.kind': return ok(v === 'gitlab' || v === 'github');
    case ACTION_SET_PROVIDER + '.base_url': return ok(validBaseUrl(v));
    case ACTION_SET_PROVIDER + '.ssh_url': return ok(validSshUrl(v));
    case ACTION_SET_PROVIDER + '.token_ref': return ok(TOKEN_REF_RE.test(v));
    case ACTION_SET_PROVIDER + '.web_url': return ok(validWebUrl(v));
    case ACTION_CREATE_GROUP + '.name': case ACTION_CREATE_GROUP + '.path': return ok(validName(v));
    case ACTION_CREATE_GROUP + '.parent_path': return ok(v === '' || (validGroupPath(v) && v.split('/').length < MAX_GROUP_DEPTH));
    case ACTION_CREATE_PROJECT + '.provider': return ok(PROVIDER_ID_RE.test(v));
    case ACTION_CREATE_PROJECT + '.group_path': return ok(validOwnerField(v));
    case ACTION_CREATE_PROJECT + '.template': return ok(TEMPLATES.includes(v));
    case ACTION_CREATE_PROJECT + '.description': return ok(validDescription(v));
    case ACTION_CREATE_PROJECT + '.publish': return ok(PUBLISH_MODES.includes(v));
    case ACTION_CREATE_PROJECT + '.deploy_key_sha256': return ok(HASH_RE.test(v));
    case ACTION_CREATE_PROJECT + '.visibility': return ok(VISIBILITIES.includes(v));
    case ACTION_LINK_PROJECT + '.provider': case ACTION_ATTACH_REMOTE + '.provider': return ok(PROVIDER_ID_RE.test(v));
    case ACTION_LINK_PROJECT + '.remote_path': case ACTION_ATTACH_REMOTE + '.remote_path': return ok(validRemotePath(v));
    case ACTION_LINK_PROJECT + '.publish': case ACTION_ATTACH_REMOTE + '.publish': return ok(PUBLISH_MODES.includes(v));
    case ACTION_LINK_PROJECT + '.deploy_key_sha256': case ACTION_ATTACH_REMOTE + '.deploy_key_sha256': return ok(HASH_RE.test(v));
    case ACTION_REMOVE_PROJECT + '.scope': return ok(v === 'local');
    case ACTION_DELETE_REMOTE_REPO + '.remote_path': case ACTION_REMOVE_DEPLOY_KEY + '.remote_path': return ok(validRemotePath(v));
    case ACTION_DELETE_REMOTE_REPO + '.remote_id': return ok(REMOTE_ID_RE.test(v));
    case ACTION_DELETE_REMOTE_REPO + '.confirm_name': return ok(validConfirmName(v));
    case ACTION_CLEAR_ORPHAN + '.project': return ok(validOrphanProject(v));
    // docs/52 G-D4 (registrymsg: ValidGroupPath, ValidRemoteID, ValidName)
    case ACTION_DELETE_GROUP + '.group_path': return ok(validGroupPath(v));
    case ACTION_DELETE_GROUP + '.group_id': return ok(REMOTE_ID_RE.test(v));
    // docs/53 API 3: the typed confirmation is one name (a group this tool created: its last segment) or a
    // whole group path (any other group); a single segment is already a valid group path
    case ACTION_DELETE_GROUP + '.confirm_name': return ok(validGroupPath(v));
    // docs/55 X-D1: the project and subgroup counts the person saw, signed (0..99, no leading zero)
    case ACTION_DELETE_GROUP + '.expected_projects': case ACTION_DELETE_GROUP + '.expected_subgroups': return ok(EXPECTED_COUNT_RE.test(v));
    // docs/56 Y-D1: how many projects registered on this server go with it (0..99) and the hash of their ids
    case ACTION_DELETE_GROUP + '.expected_registered': return ok(EXPECTED_COUNT_RE.test(v));
    case ACTION_DELETE_GROUP + '.registered_sha256': return ok(HASH_RE.test(v));
    default: return ok(false);
  }
}

// canonicalChange returns {"action":..,"fields":{..sorted..},"subject":..}: no
// whitespace, no HTML escaping, only strings and booleans. It refuses
// whatever registrymsg refuses.
export function canonicalChange(action, subject, fields) {
  if (typeof action !== 'string' || !has(SCHEMA, action)) throw new ChangeError('unknown action');
  const spec = SCHEMA[action];
  const subjectOk = action === ACTION_CREATE_PROJECT || action === ACTION_LINK_PROJECT ? validName(subject) : typeof subject === 'string' && PROVIDER_ID_RE.test(subject);
  if (!subjectOk) throw new ChangeError('bad subject');
  if (fields === null || typeof fields !== 'object' || Array.isArray(fields)) throw new ChangeError('bad fields');
  const proto = Object.getPrototypeOf(fields);
  if (proto !== Object.prototype && proto !== null) throw new ChangeError('bad fields');
  const names = Object.keys(fields);
  const optional = has(OPTIONAL, action) ? OPTIONAL[action] : {};
  const given = names.filter((n) => has(optional, n)).length;
  // every required field exactly once, the optional ones as given, nothing else
  if (names.length - given !== Object.keys(spec).length) throw new ChangeError('fields do not match the action');
  for (const name of names) {
    if (!has(spec, name) && !has(optional, name)) throw new ChangeError('unknown field');
    const v = fields[name];
    if (has(spec, name) && spec[name] === 'b') {
      if (typeof v !== 'boolean') throw new ChangeError('wrong type');
      continue;
    }
    if (typeof v !== 'string' || (v === '' && !EMPTY_OK.includes(action + '.' + name))) throw new ChangeError('wrong type');
    checkString(v);
    checkField(action, name, v);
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

// registeredHash: registered_sha256 of docs/56 Y-D1, computed in the browser from the ids it listed: the
// project ids sorted (plain code-unit order; the ids match PROJECT_ID_RE, ASCII, so this is Go's sort.Strings),
// joined with "\n", UTF-8, SHA-256 (WebCrypto), lowercase hex. No ids: the hash of the empty input.
export async function registeredHash(ids) {
  if (!Array.isArray(ids) || ids.some((x) => typeof x !== 'string' || !PROJECT_ID_RE.test(x))) throw new ChangeError('bad registered ids');
  return sha256Hex(ids.slice().sort().join('\n'));
}

// --- the deploy key: the signed hash and the fingerprint shown -----------------

// deployKeyHash is what the server signs for the key: lowercase hex SHA-256 of
// the UTF-8 text of the one-line public key, exactly as the server hashes it.
export const deployKeyHash = (line) => sha256Hex(line);

// sshFingerprint is `ssh-keygen -l` form: "SHA256:" and the unpadded base64 of
// the SHA-256 of the key blob (the decoded second field of the line). null when
// the line has no strictly valid blob.
export async function sshFingerprint(line) {
  if (typeof line !== 'string') return null;
  const parts = line.split(' ');
  if (parts.length < 2 || !/^[A-Za-z0-9+/]{16,1000}={0,2}$/.test(parts[1])) return null;
  let bin;
  try {
    bin = atob(parts[1]);
  } catch {
    return null;
  }
  if (btoa(bin) !== parts[1]) return null; // no stray bits: the blob re-encodes to the same text
  const blob = new Uint8Array(bin.length);
  for (let i = 0; i < bin.length; i++) blob[i] = bin.charCodeAt(i);
  const digest = hexToBytes(await sha256HexBytes(blob));
  let s = '';
  for (const b of digest) s += String.fromCharCode(b);
  return 'SHA256:' + btoa(s).replace(/=+$/, '');
}

// --- fixed texts -------------------------------------------------------------

// ERROR_TEXT: one fixed sentence per code the W3c endpoints can answer
// (w3c-error-codes.json is generated from the server's source). The server's
// own words are never shown.
export const ERROR_TEXT = {
  bad_request: '요청 형식이 올바르지 않아 거부되었습니다. 변경은 적용되지 않았습니다',
  not_signed: '서명이 없는 요청이라 거부되었습니다. 변경은 적용되지 않았습니다',
  bad_signature: '서명이 올바르지 않아 거부되었습니다. 변경은 적용되지 않았습니다',
  unknown_signer: '등록되지 않은 서명자의 서명이라 거부되었습니다. 변경은 적용되지 않았습니다',
  stale_signature: '서명이 만료되었습니다(5분). 변경은 적용되지 않았습니다\n처음부터 다시 진행하세요',
  signers_unavailable: '서버의 서명자 목록을 쓸 수 없습니다. 변경은 적용되지 않았습니다\n관리자에게 알려 주세요',
  request_reused: '이미 사용된 요청이라 거부되었습니다. 변경은 다시 적용되지 않았습니다\n목록을 확인하고 필요하면 새로 시작하세요',
  change_mismatch: '서명한 내용과 서버가 받은 내용이 다릅니다. 변경은 적용되지 않았습니다',
  path_not_allowed: '이 위치에는 프로젝트 폴더를 만들 수 없습니다. 변경은 적용되지 않았습니다\n관리자가 저장소 폴더 설정을 확인해야 합니다',
  project_exists: '같은 ID나 경로의 프로젝트가 이미 등록되어 있습니다. 변경은 적용되지 않았습니다',
  project_unknown: '등록되지 않은 프로젝트입니다\n목록을 새로 읽어 확인하세요',
  project_rate_limited: '요청이 너무 잦아 시간당 한도에 걸렸습니다\n잠시 후 다시 시도하세요',
  broker_rate_limited: '서버 전체의 시간당 생성 한도를 넘었습니다\n잠시 후 다시 시도하세요',
  registry_unavailable: '프로젝트 등록부를 쓸 수 없어 처리하지 못했습니다\n관리자에게 알려 주세요',
  tokens_unavailable: '토큰 저장소를 쓸 수 없어 처리하지 못했습니다\n관리자에게 알려 주세요',
  broker_unavailable: '등록부 서비스에 연결하지 못했습니다. 변경은 적용되지 않았습니다\n잠시 후 다시 시도하세요',
  broker_error: '등록부 서비스가 예상하지 못한 응답을 했습니다\n변경이 적용되었는지 목록에서 확인하세요',
  provider_unknown: '등록되지 않은 제공자입니다. 변경은 적용되지 않았습니다\n목록을 새로 읽어 확인하세요',
  provider_exists: '같은 id의 제공자가 이미 있습니다. 변경은 적용되지 않았습니다',
  provider_in_use: '이 제공자를 쓰는 프로젝트가 있어 삭제하거나 주소를 바꿀 수 없습니다. 변경은 적용되지 않았습니다',
  bad_url: '서버가 이 제공자 주소를 허용하지 않았습니다. 변경은 적용되지 않았습니다',
  token_ref_unknown: '제공자가 쓸 토큰을 쓸 수 없습니다. 변경은 적용되지 않았습니다\n토큰 화면에서 확인하세요',
  provider_unreachable: '제공자(GitLab/GitHub)에 연결하지 못했습니다\n잠시 후 다시 시도하세요. 만드는 중이었다면 목록의 알림도 확인하세요',
  gitlab_refused: 'GitLab이 요청을 거부했습니다\n토큰 권한과 GitLab 설정을 확인하세요. 만드는 중이었다면 목록의 알림도 확인하세요',
  group_unknown: '제공자에 그런 그룹이 없습니다. 변경은 적용되지 않았습니다\n목록을 다시 읽어 고르세요',
  group_exists: '같은 경로의 그룹이 이미 있습니다. 변경은 적용되지 않았습니다',
  project_name_taken: '같은 이름의 프로젝트가 이미 있습니다. 변경은 적용되지 않았습니다\n기존 저장소는 "기존 저장소 연결"로 가져오세요',
  template_unknown: '알 수 없는 템플릿입니다. 변경은 적용되지 않았습니다',
  path_exists: '서버에 같은 이름의 폴더가 있어 만들지 않았습니다. 변경은 적용되지 않았습니다\n관리자가 그 폴더를 확인해야 합니다',
  deploy_key_mismatch: '서명한 배포 키와 지금 서버의 배포 키가 다릅니다. 변경은 적용되지 않았습니다\n처음부터 다시 시작해 새로 서명하세요',
  deploy_key_unavailable: '서버의 배포 키 공개 키 파일(.pub)을 읽을 수 없습니다. 변경은 적용되지 않았습니다\n관리자가 확인해야 합니다',
  policy_class_missing: '서버 정책에 registered 클래스가 없어 만들 수 없습니다. 변경은 적용되지 않았습니다\n관리자가 정책에 한 번 추가해야 합니다',
  create_partial: '제공자(GitLab/GitHub)에 일부만 만들어졌습니다. 이 도구는 지우지 않습니다\n제공자 사이트에서 직접 정리한 뒤 다시 만드세요',
  outcome_unknown: '변경이 적용되었는지 알 수 없습니다. 자동으로 다시 시도하지 않았습니다\n목록을 확인한 뒤 필요하면 다시 변경하세요',
  not_clonable: '제공자 연결이 없어 복제할 주소를 만들 수 없습니다',
  host_not_pinned: '제공자 서버의 호스트 키가 고정되어 있지 않아 복제하지 않았습니다\n관리자가 확인해야 합니다',
  already_cloned: '프로젝트 폴더가 이미 있어 복제하지 않았습니다',
  clone_in_progress: '이미 복제하는 중입니다\n잠시 뒤 목록을 새로 읽어 확인하세요',
  clone_timeout: '복제 시간이 초과되었습니다. 만들다 만 폴더는 지웠습니다\n다시 복제할 수 있습니다',
  clone_failed: '복제에 실패했습니다. 만들다 만 폴더는 지웠습니다\n배포 키 권한과 제공자 연결을 확인한 뒤 다시 복제하세요',
  clone_unavailable: '서버에 복제 설정(배포 키와 known_hosts)이 없어 복제할 수 없습니다\n관리자가 확인해야 합니다',
  git_missing: '서버에 git이 없어 복제할 수 없습니다\n관리자가 확인해야 합니다',
  ssh_missing: '서버에 ssh가 없어 복제할 수 없습니다\n관리자가 확인해야 합니다',
  // W3e: GitHub, link and attach (every code orchd can answer on those paths; sentences are
  // fixed and never carry the broker's or the provider's words)
  github_refused: 'GitHub이 요청을 거부했습니다\n토큰 권한(저장소 만들기·배포 키)을 확인하세요. 만드는 중이었다면 목록의 알림도 확인하세요',
  provider_rate_limited: '제공자(GitHub/GitLab)의 요청 한도에 걸렸습니다. 자동으로 다시 시도하지 않았습니다\n한참 뒤에 다시 시도하세요',
  not_supported_for_provider: '이 제공자 종류에서는 지원하지 않는 작업입니다. 변경은 적용되지 않았습니다',
  visibility_required: 'GitHub 저장소는 공개 또는 비공개를 골라야 합니다. 변경은 적용되지 않았습니다',
  visibility_not_allowed: 'GitLab 프로젝트는 공개 여부를 정할 수 없습니다(항상 비공개). 변경은 적용되지 않았습니다',
  repo_not_found: '연결하려는 저장소를 찾지 못했습니다. 변경은 적용되지 않았습니다\n경로와 토큰의 접근 권한을 확인하세요',
  already_linked: '이 프로젝트에 이미 저장소가 연결되었거나 그 저장소가 다른 프로젝트에 연결되어 있습니다. 변경은 적용되지 않았습니다',
  static_remote_wins: '서버 설정(--git-remote-for)의 원격이 우선이라 연결하지 않았습니다',
  key_expired: '제안 때 만든 배포 키가 만료되었습니다(15분). 변경은 적용되지 않았습니다\n처음부터 다시 제안하세요',
  key_staging_failed: '서버가 이 저장소의 배포 키를 준비하지 못했습니다. 변경은 적용되지 않았습니다\n관리자가 확인해야 합니다',
  key_unavailable: '배포 키 파일을 쓸 수 없어 복제와 게시를 할 수 없습니다. 프로젝트는 이미 등록되었을 수 있습니다\n관리자가 확인해야 합니다',
  // W3f: deletion (every code orchd's delete endpoints answer; fixed sentences, never the server's words)
  project_busy: '진행 중인 작업이 있어 지울 수 없습니다. 변경은 적용되지 않았습니다\n작업이 끝나거나 취소된 뒤 다시 시도하세요',
  busy_check_failed: '진행 중인 작업을 확인하지 못해 지우지 않았습니다. 변경은 적용되지 않았습니다\n잠시 후 다시 시도하세요',
  local_unsafe: '복제본 폴더가 지울 수 있는 모양이 아니라 아무것도 지우지 않았습니다\n서버 관리자가 확인해야 합니다',
  key_unavailable_for_removal: '배포 키를 읽지 못해 이 도구로 뗄 수 없습니다. 변경은 적용되지 않았습니다\n저장소의 Deploy keys에서 orchd로 시작하는 키를 직접 지우세요',
  no_remote: '연결된 저장소가 없어 뗄 배포 키가 없습니다. 변경은 적용되지 않았습니다',
  delete_partial_local: '서버의 파일을 일부만 지웠습니다. 자동으로 다시 시도하지 않았습니다\n항목별 상태를 확인하세요',
  delete_rate_limited: '서버의 삭제 횟수 한도(시간당·하루)에 걸렸습니다. 변경은 적용되지 않았습니다\n나중에 다시 시도하세요',
  busy: '같은 프로젝트나 저장소에 다른 변경이 진행 중입니다. 변경은 적용되지 않았습니다\n잠시 후 다시 시도하세요',
  orphan_unknown: '그런 고아 기록이 없습니다(이미 지워졌을 수 있음). 변경은 적용되지 않았습니다\n목록을 다시 읽어 확인하세요',
  repo_being_removed: '서버 폴더를 지우는 중이라 지금은 작업을 내거나 복제할 수 없습니다\n잠시 후 다시 시도하세요',
  legacy_ack_required: '처음부터 있던(legacy) 프로젝트는 두 번째 확인이 필요합니다. 변경은 적용되지 않았습니다\n처음부터 다시 진행하세요',
  origin_unknown: '이 도구가 만든 저장소인지 알 수 없어 저장소를 지울 수 없습니다. 변경은 적용되지 않았습니다\n필요하면 GitHub·GitLab에서 직접 지우세요',
  not_created_by_tool: '연결만 한 저장소라 이 도구로 지울 수 없습니다. 변경은 적용되지 않았습니다\n배포 키만 뗄 수 있습니다',
  remote_changed: '저장소 정보가 등록과 다릅니다. 변경은 적용되지 않았습니다\n목록을 다시 읽어 확인하세요',
  confirm_mismatch: '입력한 저장소 이름이 대소문자까지 같지 않습니다. 변경은 적용되지 않았습니다',
  delete_partial: '저장소가 지워졌는지 알 수 없습니다. 복제본은 지우지 않았습니다\nGitHub·GitLab에서 확인해 아직 있으면 "저장소 지우기", 이미 없으면 "작업 폴더와 목록 항목 지우기"',
  key_not_found: '저장소에서 이 서버의 배포 키를 찾지 못했습니다(이미 지워졌을 수 있음). 변경은 적용되지 않았습니다',
  remove_refused: '제공자가 삭제를 거부해 아무것도 지우지 않았습니다\n토큰 권한과 제공자 화면을 확인하세요',
  link_partial: '이미 있던 저장소에 이 서버의 배포 키가 붙었을 수 있습니다. 저장소는 지우지 마세요\n배포 키(제목 orchd…)만 직접 지운 뒤 다시 시도하세요',
};

// ERROR_WHY: the causes and background of an ERROR_TEXT sentence, by code (render.js whyBox).
export const ERROR_WHY = {
  path_not_allowed: '프로젝트 폴더는 허용된 저장소 폴더 바로 아래에만 만들 수 있습니다.',
  provider_in_use: 'API 주소와 ssh 주소는 이 제공자를 쓰는 프로젝트가 없을 때만 바꿀 수 있습니다.',
  bad_url: '접속 대상이 서버의 허용 범위 밖이거나 주소가 맞지 않습니다.',
  token_ref_unknown: '토큰이 없거나, 제공자와 종류가 맞지 않거나, 쓸 수 없는 상태입니다.',
  provider_unreachable: '프로젝트를 만드는 중에 끊겼다면 제공자에 일부만 만들어졌을 수 있고, 목록의 알림에 남습니다.',
  project_name_taken: '같은 이름이 이 서버에 이미 등록되어 있거나 제공자에 있습니다. 이 화면은 기존 저장소를 가져오지 않습니다.',
  create_partial: '일부만 만들어진 것은 등록되지 않아 삭제 화면으로 지울 수 없습니다.',
  outcome_unknown: '목록은 방금 다시 읽었습니다. 프로젝트라면 제공자 사이트(GitLab/GitHub)와 목록의 알림도 확인하세요.',
  host_not_pinned: '서버의 known_hosts에 이 제공자의 호스트 키가 없습니다.',
  not_supported_for_provider: '예: GitHub에서는 새 그룹을 만들 수 없고 기존 계정이나 조직을 고릅니다.',
  static_remote_wins: '이 프로젝트는 서버 설정(--git-remote-for)에 원격이 이미 정해져 있어 여기서 연결해도 효과가 없습니다.',
  key_expired: '제안할 때 만든 저장소 전용 배포 키는 15분 뒤 또는 서버가 다시 시작되면 사라집니다. 오래된 내용으로는 서명하지 않습니다.',
  key_staging_failed: '같은 이름의 키 폴더가 이미 있거나 서버 설정 문제입니다.',
  key_unavailable: '저장소 전용 배포 키 파일이 없거나, 권한이 맞지 않거나, 옮기지 못했습니다.',
  project_busy: '대기·실행 중이거나 게시·승인 대기 중인 작업이 있습니다.',
  local_unsafe: '심볼릭 링크이거나, .git 폴더가 없거나, 허용된 위치 밖에 있는 경우입니다.',
  key_unavailable_for_removal: '이 프로젝트의 배포 키 공개 키를 서버에서 읽을 수 없습니다.',
  remote_changed: '등록된 저장소 정보와 요청이 다르거나, 제공자의 저장소가 바뀌었거나, 이미 연결된 저장소가 없습니다.',
  delete_partial: '일부만 처리되었거나 결과를 알 수 없습니다. 자동으로 다시 시도하지 않았습니다. 다시 지울 때는 새 서명이 필요하고 서버가 저장소 번호와 이름을 다시 확인합니다.',
  key_not_found: "찾는 키: GitHub은 제목 'orchd <프로젝트>'와 공개 키가 둘 다 같은 것, GitLab은 공개 키가 같은 것.",
  remove_refused: '제공자가 요청을 받아들이지 않았거나, 지울 대상이 하나로 정해지지 않았습니다.',
  link_partial: '연결이 중간에 멈췄습니다. 제공자 사이트의 저장소 설정(Deploy keys)에서 제목이 orchd로 시작하는 키만 지우면 됩니다.',
};

// GITHUB_TEXT: the sentences that name the provider, in GitHub's words. Used where the screen
// knows the provider is a GitHub one (ERROR_TEXT is the provider-neutral baseline, which is also
// what GitLab screens show).
export const GITHUB_TEXT = {
  provider_in_use: ERROR_TEXT.provider_in_use,
  bad_url: '서버가 이 GitHub API 주소를 허용하지 않았습니다. 변경은 적용되지 않았습니다',
  provider_unreachable: 'GitHub에 연결하지 못했습니다\n잠시 후 다시 시도하세요. 서버 방화벽이 GitHub을 허용하는지도 확인하세요',
  group_unknown: 'GitHub에 그런 그룹(계정 또는 조직)이 없습니다. 변경은 적용되지 않았습니다\n그룹 목록을 다시 읽어 고르세요',
  project_name_taken: '같은 이름의 저장소가 이미 있습니다(GitHub 또는 이 서버). 변경은 적용되지 않았습니다\n기존 저장소는 "기존 저장소 연결"로 가져오세요',
  create_partial: 'GitHub에 일부만 만들어졌습니다. 이 도구는 지우지 않습니다\nGitHub에서 직접 정리한 뒤 다시 만드세요',
  host_not_pinned: 'github.com의 호스트 키가 서버에 고정되어 있지 않아 복제하지 않았습니다\n관리자가 GitHub의 공식 지문과 비교해 넣어야 합니다',
  clone_failed: '복제에 실패했습니다. 만들다 만 폴더는 지웠습니다\n저장소 전용 배포 키와 GitHub 연결(방화벽 포함)을 확인한 뒤 다시 복제하세요',
};
export const GITHUB_WHY = {
  bad_url: '접속 대상이 서버의 허용 범위 밖이거나 주소가 맞지 않습니다.',
  provider_unreachable: '저장소를 만드는 중에 끊겼다면 GitHub에 일부만 만들어졌을 수 있고, 목록의 알림에 남습니다.',
  project_name_taken: '이 화면은 기존 저장소를 가져오지 않습니다.',
  create_partial: '일부만 만들어진 저장소는 등록되지 않아 삭제 화면으로 지울 수 없습니다.',
  host_not_pinned: '서버의 known_hosts에 github.com의 호스트 키가 없습니다.',
};

const STATUS_TEXT = {
  403: '이 변경을 할 권한이 없습니다.',
  404: '찾을 수 없습니다. 목록을 새로 읽어 확인하세요.',
  429: ERROR_TEXT.project_rate_limited,
};

// failureText: the fixed sentence for an ApiError (kind: the provider kind of the screen, when it
// is known, picks GitHub's words). Unknown codes fall back to the HTTP status, never to the
// server's message.
// errorWhy: the background of failureText's sentence for the same error (null when there is none);
// shown behind a closed '자세히' disclosure, never as the only statement of what happened.
export function errorWhy(err, kind) {
  const code = err && typeof err.code === 'string' ? err.code : '';
  if (kind === 'github' && has(GITHUB_WHY, code)) return GITHUB_WHY[code];
  return has(ERROR_WHY, code) ? ERROR_WHY[code] : null;
}

export function failureText(err, kind) {
  const code = err && typeof err.code === 'string' ? err.code : '';
  if (kind === 'github' && has(GITHUB_TEXT, code)) return GITHUB_TEXT[code];
  if (has(ERROR_TEXT, code)) return ERROR_TEXT[code];
  const st = err && typeof err.status === 'number' ? err.status : 0;
  if (has(STATUS_TEXT, st)) return STATUS_TEXT[st];
  if (st >= 500) return '서버에서 오류가 발생했습니다. 변경이 적용되었는지 목록에서 확인하세요.';
  return '요청을 처리하지 못했습니다. 목록을 새로 읽어 확인하세요.';
}

// isUnknown: the call may or may not have changed something: a timeout or network
// failure (status 0), the server's outcome_unknown, or a server/gateway error
// (5xx) that carries no code of the table (a proxy answered, not orchd). Never
// retried, never signed again; the page re-reads its lists and claims nothing.
export const isUnknown = (err) => {
  if (!err) return false;
  if (err.status === 0 || err.code === 'outcome_unknown') return true;
  const code = typeof err.code === 'string' ? err.code : '';
  return typeof err.status === 'number' && err.status >= 500 && !has(ERROR_TEXT, code);
};

// CLONE_TEXT: what a clone result or a failed clone call says, by code.
export const CLONE_TEXT = {
  host_not_pinned: ERROR_TEXT.host_not_pinned,
  clone_failed: ERROR_TEXT.clone_failed,
  clone_timeout: ERROR_TEXT.clone_timeout,
  clone_unavailable: ERROR_TEXT.clone_unavailable,
  not_clonable: ERROR_TEXT.not_clonable,
  path_not_allowed: '프로젝트 폴더가 허용된 저장소 폴더 바로 아래가 아니라 복제하지 않았습니다\n관리자가 확인해야 합니다',
  clone_in_progress: ERROR_TEXT.clone_in_progress,
  registry_unavailable: ERROR_TEXT.registry_unavailable,
  broker_unavailable: ERROR_TEXT.broker_unavailable,
  git_missing: ERROR_TEXT.git_missing,
  ssh_missing: ERROR_TEXT.ssh_missing,
  already_cloned: ERROR_TEXT.already_cloned,
  check: '프로젝트는 만들었지만 같은 이름의 폴더가 있어 복제하지 않았습니다\n관리자가 그 폴더가 이 프로젝트의 것인지 확인해야 합니다',
  unknown: '복제 결과를 알 수 없습니다. 자동으로 다시 시도하지 않았습니다\n목록을 다시 읽어 확인하세요',
  other: '복제하지 못했습니다\n잠시 후 다시 복제하거나 관리자에게 알려 주세요',
};

export function cloneText(code, kind) {
  if (kind === 'github' && typeof code === 'string' && has(GITHUB_TEXT, code) && has(CLONE_TEXT, code)) return GITHUB_TEXT[code];
  return typeof code === 'string' && has(CLONE_TEXT, code) && code !== 'unknown' ? CLONE_TEXT[code] : CLONE_TEXT.other;
}

const TEXT = {
  mismatch: '서버가 보낸 변경 내용이 화면의 내용과 맞지 않아 서명할 수 없습니다. 아무것도 서명하거나 보내지 않았습니다\n처음부터 다시 하세요. 계속되면 관리자에게 알려 주세요',
  noPasskeySession: '패스키로 로그인한 세션에서만 웹 서명을 할 수 있습니다.',
  noSigner: '로그인한 서명자의 활성 패스키를 찾지 못했습니다.',
  signersFailed: '패스키 목록을 불러오지 못했습니다. 잠시 후 다시 시도하세요.',
  connect: '서버에 연결하지 못했습니다. 아무것도 서명하거나 보내지 않았습니다.',
  proposeFailed: '변경 내용을 만들지 못했습니다. 아무것도 서명하거나 보내지 않았습니다\n잠시 후 다시 시도하세요',
  aiOn: 'AI 전송 허용: 예. 이 프로젝트의 파일 내용이 외부 AI 서비스(OpenAI)로 전송될 수 있습니다.',
  waiting: '패스키 확인을 기다리는 중…',
  sending: '서버로 변경을 보내는 중…',
};

// --- step list of a project creation (fixed words, never the server's) ---------

const STEP_ORDER = ['group', 'project', 'first_commit', 'protect', 'deploy_key', 'register', 'clone'];
const STEP_LABEL = {
  group: '그룹 확인', project: '프로젝트 만들기', first_commit: '첫 커밋과 기본 브랜치', protect: 'main 브랜치 보호',
  deploy_key: '배포 키 등록', register: '이 서버에 등록', clone: '이 서버에 복제',
};
// A GitHub create says "repository" (and that the protection depends on the plan); the owner is a 그룹 too.
const STEP_LABEL_GITHUB = {
  ...STEP_LABEL, project: '저장소 만들기', protect: 'main 브랜치 보호(공개 저장소 또는 유료 요금제)', deploy_key: '저장소 전용 배포 키 등록',
};
const STATUS_LABEL = { done: '완료', failed: '실패', skipped: '실행 안 됨' };
// A broker step name to the row it belongs to (the default-branch check follows the first commit).
const STEP_ROW = { project: 'project', first_commit: 'first_commit', default_branch: 'first_commit', protect: 'protect', deploy_key: 'deploy_key', register: 'register' };

// stepStates: {row: 'done'|'failed'|'skipped'} for the seven rows.
// kind 'ok' (all done, the clone as given) or 'partial' (stopped at `step`).
export function stepStates(kind, step, cloneOk) {
  const out = {};
  if (kind === 'ok') {
    for (const k of STEP_ORDER) out[k] = 'done';
    out.clone = cloneOk ? 'done' : 'failed';
    return out;
  }
  const at = STEP_ORDER.indexOf(STEP_ROW[step]);
  for (let i = 0; i < STEP_ORDER.length; i++) {
    out[STEP_ORDER[i]] = i < at || (i === 0 && at >= 1) ? 'done' : i === at ? 'failed' : 'skipped';
  }
  return out;
}

// stepLabel: the fixed words of the row a broker step belongs to.
export function stepLabel(step, kind) {
  return has(STEP_ROW, step) ? (kind === 'github' ? STEP_LABEL_GITHUB : STEP_LABEL)[STEP_ROW[step]] : '알 수 없는 단계';
}

export function stepList(states, kind) {
  const labels = kind === 'github' ? STEP_LABEL_GITHUB : STEP_LABEL;
  return el('ol', { class: 'steps', 'aria-label': '만들기 단계' }, STEP_ORDER.map((k) => el('li', { 'data-step': k, 'data-status': states[k] }, [
    el('b', {}, labels[k]), ' — ', STATUS_LABEL[states[k]],
  ])));
}

// linkStepList: the two steps of a link or an attach (only these two can stop it half way).
export function linkStepList(step) {
  const rows = [['deploy_key', '배포 키 등록'], ['register', '이 서버에 등록']];
  const at = step === 'register' ? 1 : 0;
  return el('ol', { class: 'steps', 'aria-label': '연결 단계' }, rows.map(([k, label], i) => {
    const status = i < at ? 'done' : i === at ? 'failed' : 'skipped';
    return el('li', { 'data-step': k, 'data-status': status }, [el('b', {}, label), ' — ', STATUS_LABEL[status]]);
  }));
}

// hostName: how a provider kind is called on screen ("GitLab/GitHub" when the kind is not known).
export const hostName = (kind) => (kind === 'github' ? 'GitHub' : kind === 'gitlab' ? 'GitLab' : 'GitLab/GitHub');

// kindOfProvider: the kind of a provider id from a list of provider rows (undefined when unknown).
export const kindOfProvider = (list, id) => {
  const p = Array.isArray(list) ? list.find((x) => isObj(x) && x.id === id) : undefined;
  return p && PROVIDER_KINDS.includes(p.kind) ? p.kind : undefined;
};

// partialInfo: what to show of a create_partial or link_partial refusal. Every member of the
// server's `detail` is checked; if anything is off the page shows what it sent itself (the
// owner/group path and the name, or the remote path of a link) and says it cannot tell the step.
export function partialInfo(err, sent) {
  const own = sent.action === ACTION_CREATE_PROJECT ? sent.fields.group_path + '/' + sent.subject : sent.fields.remote_path;
  // a link or an attach never made the repository: its screen always says "linked", whatever origin the server names
  const origin = sent.action === ACTION_CREATE_PROJECT ? 'created' : 'linked';
  const fallback = { provider: sent.fields.provider, project: own, projectId: null, step: null, recorded: null, dropped: false, origin, valid: false };
  const d = err && err.detail;
  if (!isObj(d)) return fallback;
  const idOk = d.project_id === null || (Number.isSafeInteger(d.project_id) && d.project_id > 0);
  if (typeof d.provider !== 'string' || !PROVIDER_ID_RE.test(d.provider) || typeof d.project !== 'string' || !validRemotePath(d.project) ||
      !idOk || typeof d.step !== 'string' || !PARTIAL_STEPS.includes(d.step) || typeof d.orphan_recorded !== 'boolean' || typeof d.orphan_dropped !== 'boolean' ||
      (d.origin !== undefined && !ORPHAN_ORIGINS.includes(d.origin))) {
    return fallback;
  }
  return { provider: d.provider, project: d.project, projectId: d.project_id, step: d.step, recorded: d.orphan_recorded, dropped: d.orphan_dropped, origin, valid: true };
}

// orphanNotice: what to do with a half-made or half-linked repository, by where it came from.
// `created`: this tool made it, the person removes it. `linked`: it was there before; only the
// deploy key of this server may sit in it, and only that is removed.
export const ORPHAN_UNKNOWN_NOTICE = '출처 불명: 지우기 전에 확인하세요 — 이 도구는 제공자에서 아무것도 지우지 않습니다';
export function orphanNotice(origin, kind) {
  const host = hostName(kind);
  if (origin !== 'linked' && origin !== 'created') return ORPHAN_UNKNOWN_NOTICE;
  if (origin === 'linked') {
    return '원래 있던 저장소입니다. 지우지 마세요. 배포 키만 직접 떼세요: ' + host + ' 저장소의 Deploy keys에서 제목이 orchd로 시작하는 키. 이 도구는 이 저장소를 지우지 않습니다';
  }
  return '이 도구가 만든 것: ' + host + '에서 직접 지우세요(등록되지 않아 이 도구는 지우지 않습니다)\n같은 이름으로 다시 만들려면 먼저 그 ' + (kind === 'github' ? '저장소' : '프로젝트') + '를 정리하세요';
}
export const ORPHAN_NOTICE = orphanNotice('created', 'gitlab');

// orphanBlock shows one half-made project: the path and id as plain text.
export const NOT_LISTED_NOTICE = '이 목록에 남지 않았습니다. 아래 경로를 직접 기록해 두세요.';
export const DETAIL_INVALID_NOTICE = '서버가 알려 준 위치를 확인할 수 없어 이 화면이 보낸 값을 보여 줍니다\n실제 위치는 제공자 사이트에서 확인하세요';

export function orphanBlock(info, kind) {
  const notListed = info.valid && (info.recorded === false || info.dropped === true);
  const host = hostName(kind);
  return el('div', { class: 'trunc', role: 'note', 'data-orphan': 'block' }, [
    notListed ? el('p', { 'data-orphan': 'not-listed' }, NOT_LISTED_NOTICE) : null,
    info.valid ? null : el('p', { 'data-orphan': 'invalid' }, DETAIL_INVALID_NOTICE),
    el('p', {}, [
      info.origin === 'linked' ? '이 저장소에 이 서버의 배포 키가 붙었을 수 있습니다(연결이 중간에 멈췄습니다): ' : '이 프로젝트가 ' + host + '에 만들어졌을 수 있습니다(일부만): ',
      el('span', { class: 'mono', 'data-orphan': 'project' }, info.project),
    ]),
    el('p', {}, [
      '프로젝트 ID: ',
      el('span', { class: 'mono', 'data-orphan': 'project_id' }, info.projectId !== null ? String(info.projectId) : info.valid ? '알 수 없음(' + host + '이 프로젝트 ID를 확인해 주지 않았습니다)' : '알 수 없음(서버가 알려 준 정보를 확인할 수 없었습니다)'),
    ]),
    el('p', { 'data-orphan': 'notice' }, orphanNotice(info.origin, kind)),
  ]);
}

// --- analysis of a proposal --------------------------------------------------

function mentions(sent, full, key) {
  const f = full;
  switch (sent.action) {
    case ACTION_SET_PROVIDER: return [sent.subject, f.base_url, f.ssh_url, f.token_ref];
    case ACTION_DELETE_PROVIDER: return [sent.subject];
    case ACTION_CREATE_GROUP: return [sent.subject, f.name, f.path, f.parent_path === '' ? '(최상위)' : f.parent_path];
    case ACTION_LINK_PROJECT: case ACTION_ATTACH_REMOTE: return [f.provider, f.remote_path, sent.subject, key ? key.fingerprint : ''];
    case ACTION_REMOVE_PROJECT: return [sent.subject];
    case ACTION_DELETE_REMOTE_REPO: return [f.remote_path, f.confirm_name];
    case ACTION_REMOVE_DEPLOY_KEY: return [sent.subject, f.remote_path];
    case ACTION_CLEAR_ORPHAN: return [sent.subject, f.project];
    case ACTION_DELETE_GROUP: return [sent.subject, f.group_path, f.group_id, f.confirm_name];
    default: return [f.provider, f.group_path, sent.subject, f.template, f.description === '' ? '(없음)' : f.description, key ? key.fingerprint : ''];
  }
}

// The actions whose proposal carries a deploy key (and whose change signs its hash).
const KEY_ACTIONS = [ACTION_CREATE_PROJECT, ACTION_LINK_PROJECT, ACTION_ATTACH_REMOTE];

// analyze checks the server's proposal against what the browser asked for.
// It returns {problems, full, key}: problems empty = the proposal says what the
// screen says. `full` are the exact fields to send with the apply (for a new
// project they carry the deploy key hash the BROWSER computed), `key` the
// deploy key as verified. `sent` is {action, subject, fields}: the page's own values.
async function analyze(sent, resp, expect) {
  const problems = [];
  if (!isObj(resp)) return { problems: ['shape'] };
  let full = sent.fields;
  let key = null;
  if (KEY_ACTIONS.includes(sent.action)) {
    const dk = resp.deploy_key;
    if (!isObj(dk) || typeof dk.public_key !== 'string' || dk.public_key.length > MAX_KEY_LINE || !DEPLOY_KEY_RE.test(dk.public_key) ||
        findHostile(dk.public_key) !== null || typeof dk.fingerprint !== 'string') {
      return { problems: ['deploy_key'] };
    }
    const hash = await deployKeyHash(dk.public_key);
    const fp = await sshFingerprint(dk.public_key);
    if (fp === null || fp !== dk.fingerprint) problems.push('fingerprint');
    full = { ...sent.fields, deploy_key_sha256: hash };
    key = { line: dk.public_key, fingerprint: fp, hash };
  }
  let canon;
  let change;
  try {
    canon = canonicalChange(sent.action, sent.subject, full);
    change = await computeChange(sent.action, sent.subject, full);
  } catch {
    return { problems: ['own_fields'] };
  }
  // the server echoes what was asked (and, for a project, the hash of the key it shows), nothing else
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
  // sentences: a bounded list of plain text that mentions every value the screen shows
  const pv = resp.preview;
  if (!Array.isArray(pv) || pv.length === 0 || pv.length > MAX_PREVIEW_LINES ||
      pv.some((x) => typeof x !== 'string' || x === '' || x.length > MAX_PREVIEW_CHARS || findHostile(x) !== null)) {
    problems.push('preview');
  } else {
    if (!mentions(sent, full, key).every((needle) => needle !== '' && pv.some((x) => x.includes(needle)))) problems.push('preview_values');
    const count = (line) => pv.filter((x) => x === line).length;
    const marks = (mark) => pv.filter((x) => x.includes(mark)).length;
    if (sent.action === ACTION_CREATE_PROJECT || sent.action === ACTION_LINK_PROJECT) {
      const on = count(PREVIEW_AI_ON);
      const off = count(PREVIEW_AI_OFF);
      if (full.ai_context ? !(on === 1 && off === 0) : !(off === 1 && on === 0)) problems.push('preview_ai');
    }
    if (KEY_ACTIONS.includes(sent.action)) {
      const w = count(PREVIEW_PUBLISH_WRITE);
      const r = count(PREVIEW_PUBLISH_READ);
      if (full.publish === 'write' ? !(w === 1 && r === 0) : !(r === 1 && w === 0)) problems.push('preview_publish');
    }
    // a GitHub create says, exactly once, whether the repository is public; a GitLab create never does
    if (sent.action === ACTION_CREATE_PROJECT) {
      const pub = count(PREVIEW_VIS_PUBLIC);
      const priv = count(PREVIEW_VIS_PRIVATE);
      const want = !has(full, 'visibility') ? [0, 0] : full.visibility === 'public' ? [1, 0] : [0, 1];
      if (pub !== want[0] || priv !== want[1]) problems.push('preview_visibility');
    }
    // W3f: a deletion proposal's preview is EXACTLY the lines this page rebuilt from its own values
    // (expect(resp) -> the lines, or null when the answer lacks what the lines need): nothing added, dropped or reordered.
    if (typeof expect === 'function') {
      const want = expect(resp);
      if (!Array.isArray(want) || want.length !== pv.length || want.some((x, i) => x !== pv[i])) problems.push('preview_exact');
    }
    // W3f: the fixed lines that say what a deletion does, exactly once or never (never the server's word for it)
    if (sent.action === ACTION_REMOVE_PROJECT) {
      if (marks(PREVIEW_DEL_LEGACY_MARK) !== (full.legacy_ack ? 1 : 0)) problems.push('preview_legacy');
      if (marks(PREVIEW_DEL_IRREVERSIBLE_MARK) !== 1) problems.push('preview_irreversible');
    }
    if (sent.action === ACTION_DELETE_REMOTE_REPO) {
      if (marks(PREVIEW_DEL_REMOTE_MARK) !== 1) problems.push('preview_remote');
      if (marks(PREVIEW_DEL_ALSO_MARK) !== (full.also_local ? 1 : 0)) problems.push('preview_also_local');
    }
    // a link or an attach adds this server's key to an existing repository: the server says so, once
    if (sent.action === ACTION_LINK_PROJECT || sent.action === ACTION_ATTACH_REMOTE) {
      if (count(PREVIEW_KEY_WARN) !== 1) problems.push('preview_key_warning');
    }
    // an attach with write permission says, exactly once, that local history may be pushed to the remote; never otherwise
    if (sent.action === ACTION_ATTACH_REMOTE) {
      if (count(PREVIEW_ATTACH_PUSH_WARN) !== (full.publish === 'write' ? 1 : 0)) problems.push('preview_attach_push');
    }
  }
  return { problems, full, key };
}

// --- the signed-change flow -----------------------------------------------------

// resolveSigner: the passkey of the logged-in principal (this tab's login, or
// GET /auth/signers once per page load).
async function resolveSigner(ctx) {
  const s = ctx.session;
  if (!s || s.kind !== 'session' || typeof s.principal !== 'string') return { error: TEXT.noPasskeySession };
  const rem = rememberedPasskey();
  if (rem && rem.signer === s.principal) return { id: rem.signer, credentialId: rem.credentialId, rpId: rem.rpId };
  const list = await activeSigners({ get: ctx.get });
  const found = list.find((x) => x.id === s.principal);
  if (!found) return { error: TEXT.noSigner };
  return { id: found.id, credentialId: found.credential_id };
}

const PROJECT_PATH = { [ACTION_CREATE_PROJECT]: 'create', [ACTION_LINK_PROJECT]: 'link', [ACTION_ATTACH_REMOTE]: 'attach' };
// W3f: the deletion endpoints (the orphan one lives under /orphans).
const DELETE_PATH = {
  [ACTION_REMOVE_PROJECT]: '/api/v1/projects/remove', [ACTION_DELETE_REMOTE_REPO]: '/api/v1/projects/delete-remote',
  [ACTION_REMOVE_DEPLOY_KEY]: '/api/v1/projects/remove-key', [ACTION_CLEAR_ORPHAN]: '/api/v1/orphans/clear',
};
const proposePath = (action) => (has(DELETE_PATH, action) ? DELETE_PATH[action] + '/propose' : has(PROJECT_PATH, action) ? '/api/v1/projects/' + PROJECT_PATH[action] + '/propose' : '/api/v1/providers/propose');
const applyPath = (action) => (has(DELETE_PATH, action) ? DELETE_PATH[action] + '/apply' : has(PROJECT_PATH, action) ? '/api/v1/projects/' + PROJECT_PATH[action] + '/apply' : '/api/v1/providers/apply');
// A link or an attach reads the registry through the broker while proposing: longer than a create's propose.
const proposeTimeout = (action) => (DELETE_ACTIONS.includes(action) ? DELETE_PROPOSE_TIMEOUT_MS : action === ACTION_LINK_PROJECT || action === ACTION_ATTACH_REMOTE ? LINK_PROPOSE_TIMEOUT_MS : PROPOSE_TIMEOUT_MS);
const applyTimeout = (action) => (DELETE_ACTIONS.includes(action) ? DELETE_APPLY_TIMEOUT_MS : action === ACTION_CREATE_PROJECT ? CREATE_APPLY_TIMEOUT_MS : action === ACTION_LINK_PROJECT ? LINK_APPLY_TIMEOUT_MS
  : action === ACTION_ATTACH_REMOTE ? ATTACH_APPLY_TIMEOUT_MS : PROVIDER_TIMEOUT_MS);

// makeFlow runs ONE signed change at a time for a view: propose -> check ->
// passkey -> apply. The view paints from `flow` (phase, sent, resp, problems,
// signer, note, result) and is told by cfg.onChange() after every step, and by
// cfg.onResult(result) once the apply has ended (the view then re-reads its lists). cfg.prepare(result, sent),
// when given, runs synchronously before the first paint of the result.
//   phase: idle | proposing | confirm | sending | done
//   result: {ok: true, data} | {ok: false, err, unknown}
// A proposal is spent when the signature is made: whatever the answer, it is
// never signed or sent again.
export function makeFlow(ctx, cfg) {
  const f = {
    phase: 'idle', sent: null, resp: null, full: null, key: null, problems: [], signer: null, signerNote: null, note: null, result: null, busy: false,
  };
  let propSeq = 0;
  let signerP = null;
  const gone = () => !!(ctx.signal && ctx.signal.aborted);
  const changed = () => { if (!gone()) cfg.onChange(); };
  // cfg.requestFor(phase, sent, signed): {path, body, timeoutMs} of the propose ('propose') or the apply
  // ('apply', signed = {change, request, issued, signature}) for an endpoint whose body is not the
  // generic {action, subject, fields} one (docs/52 group delete). Absent: the generic endpoints.
  const req = (phase, sent, signed) => (cfg.requestFor ? cfg.requestFor(phase, sent, signed) : null);

  f.reset = () => {
    propSeq++; // an answer still in flight is for an abandoned change
    Object.assign(f, { phase: 'idle', sent: null, resp: null, full: null, key: null, problems: [], signer: null, signerNote: null, note: null, result: null, busy: false });
  };

  async function resolveSignerOnce(sent) {
    if (!supported()) {
      f.signerNote = waText('unsupported');
    } else {
      try {
        if (!signerP) signerP = resolveSigner(ctx);
        const s = await signerP;
        if (s.error) {
          signerP = null;
          f.signerNote = s.error;
        } else {
          f.signer = s;
          f.signerNote = '승인에 쓸 패스키: ' + inline(s.id, 64);
        }
      } catch {
        signerP = null;
        f.signerNote = TEXT.signersFailed;
      }
    }
  }

  // propose: false when a proposal is already out (a double click); the view
  // shows f.note (a fixed text) when the phase is back to idle.
  f.propose = async (sent, expect) => {
    if (f.busy) return;
    f.busy = true;
    f.note = null;
    const my = ++propSeq;
    f.phase = 'proposing';
    changed();
    let resp;
    try {
      const r = req('propose', sent, null);
      resp = r ? await ctx.post(r.path, r.body, { noRetry429: true, timeoutMs: r.timeoutMs })
        : await ctx.post(proposePath(sent.action), sent, { noRetry429: true, timeoutMs: proposeTimeout(sent.action) });
    } catch (err) {
      if (gone() || my !== propSeq) return;
      f.busy = false;
      f.phase = 'idle';
      const code = err && typeof err.code === 'string' ? err.code : '';
      const kind = cfg.kindOf ? cfg.kindOf(sent) : undefined;
      const custom = cfg.failText ? cfg.failText(err, sent) : null;
      const why = custom ? (cfg.failWhy ? cfg.failWhy(err, sent) : null) : err && err.status !== 0 && has(ERROR_TEXT, code) ? errorWhy(err, kind) : null;
      f.note = { error: true, text: custom || (err && err.status === 0 ? TEXT.connect : has(ERROR_TEXT, code) ? failureText(err, kind) : TEXT.proposeFailed), why };
      changed();
      return;
    }
    if (gone() || my !== propSeq) return;
    const a = await analyze(sent, resp, expect);
    if (gone() || my !== propSeq) return;
    f.problems = a.problems;
    f.full = a.full || null;
    f.key = a.key || null;
    f.sent = sent;
    f.resp = resp;
    f.phase = 'confirm';
    f.signer = null;
    f.signerNote = null;
    if (f.problems.length > 0) {
      f.busy = false;
      changed();
      return;
    }
    // busy stays set until the signer is resolved too: no second proposal in between
    changed();
    await resolveSignerOnce(sent);
    if (gone() || my !== propSeq) return;
    f.busy = false;
    changed();
  };

  f.canSign = () => f.phase === 'confirm' && !f.busy && f.problems.length === 0 && !!f.signer && !!f.resp && supported();

  f.sign = async () => {
    if (!f.canSign()) return; // also a double click: busy is set below, before any await
    const cur = { sent: f.sent, resp: f.resp, full: f.full };
    f.busy = true;
    f.note = { error: false, text: TEXT.waiting };
    changed();
    let signature;
    try {
      signature = await signRegistryChange(cur.resp.message, f.signer);
    } catch (err) {
      if (gone() || f.resp !== cur.resp) return;
      f.busy = false;
      f.note = { error: true, text: err && err.name === 'WebAuthnError' ? waText(err.code) : waText('authenticator_failed') };
      changed();
      return;
    }
    // The user left while the passkey prompt was open: drop the signature, send nothing.
    if (gone() || f.resp !== cur.resp) return;
    const body = {
      action: cur.sent.action, subject: cur.sent.subject, fields: cur.full,
      change: cur.resp.change, request: cur.resp.request, issued: cur.resp.issued, signature,
    };
    // From here the proposal is spent.
    f.phase = 'sending';
    f.note = null;
    f.result = null;
    changed();
    const r = req('apply', cur.sent, { change: body.change, request: body.request, issued: body.issued, signature });
    const timeoutMs = r ? r.timeoutMs : applyTimeout(cur.sent.action);
    let data;
    try {
      data = await ctx.post(r ? r.path : applyPath(cur.sent.action), r ? r.body : body, { noRetry429: true, timeoutMs });
    } catch (err) {
      if (gone()) return;
      f.busy = false;
      f.phase = 'done';
      f.result = { ok: false, err, unknown: isUnknown(err) };
      if (cfg.prepare) cfg.prepare(f.result, cur.sent);
      changed();
      await cfg.onResult(f.result, cur.sent);
      return;
    }
    if (gone()) return;
    f.busy = false;
    f.phase = 'done';
    f.result = { ok: true, data };
    if (cfg.prepare) cfg.prepare(f.result, cur.sent); // what the result screen needs is ready BEFORE it is drawn
    changed();
    await cfg.onResult(f.result, cur.sent);
  };
  return f;
}

// --- shared rendering --------------------------------------------------------

export const li = (k, v, attrs) => el('li', attrs || {}, [el('b', {}, k), ': ', el('span', { class: 'mono' }, v)]);

export function noteNode(note) {
  return note ? [el('p', { class: note.error ? ['note', 'err'] : ['note', 'ok'], role: note.error ? 'alert' : 'status' }, note.text), whyBox(note.why, null, note.text)] : null;
}

// confirmPanel draws the confirmation screen of a flow in the `confirm` phase.
// opts: {title, lead, facts: [li...], extra: [nodes], warn: node|null, onSign, onCancel}
export function confirmPanel(flow, opts) {
  let controls;
  if (flow.problems.length > 0) {
    controls = el('div', { class: 'trunc', role: 'alert', 'data-warn': 'mismatch' }, TEXT.mismatch);
  } else {
    controls = el('div', { class: 'confirm' }, [
      flow.signerNote ? el('p', { class: 'note' }, flow.signerNote) : null,
      flow.signer && supported()
        ? el('button', { type: 'button', class: ['btn', 'primary'], 'data-focus-key': 'sign', disabled: flow.busy, on: { click: opts.onSign } }, '패스키로 승인')
        : null,
      flow.signer && supported() ? el('p', { class: 'hint' }, '5분 안에 한 번만 승인할 수 있습니다') : null,
    ]);
  }
  const msgText = flow.problems.length === 0 ? flow.resp.message : '';
  return el('div', { class: ['panel', 'canvas'] }, [
    el('h1', { id: 'h-confirm' }, opts.title),
    el('p', { class: 'lead' }, opts.lead),
    opts.warn || null,
    el('ul', { class: ['pfacts', 'cfacts'], 'aria-label': '바뀌는 내용' }, opts.facts),
    ...(opts.extra || []),
    controls,
    noteNode(flow.note),
    flow.problems.length === 0
      ? el('details', { class: 'proof' }, [
        el('summary', {}, '서명 내용 자세히 보기'),
        el('section', { class: 'sec', 'aria-labelledby': 'h-says' }, [
          el('h2', { id: 'h-says' }, '서버의 설명'),
          el('ul', {}, flow.resp.preview.map((x) => el('li', { 'data-preview': 'item' }, x))),
        ]),
        msgText
          ? el('section', { class: 'sec', 'aria-labelledby': 'h-msg' }, [
            el('h2', { id: 'h-msg' }, '서명할 메시지 (서버가 만든 원문)'),
            el('pre', { class: 'msg', role: 'region', tabindex: '0', 'aria-label': '서명할 메시지' }, msgText),
          ])
          : null,
      ])
      : null,
    el('p', {}, [el('button', { type: 'button', class: 'btn', 'data-focus-key': 'cancel', on: { click: opts.onCancel } }, '취소')]),
  ]);
}

export { TEXT as FLOW_TEXT };

// docs/59 U-D6: the web address of a GitLab provider (the address GitLab writes in its links; compared, never
// dialed). The form's help text, the empty value's words on the confirmation and in the table, and where the
// address the server compares with comes from (GET /providers web_url_source; 'default' is not shown).
export const WEB_URL_LABEL = '웹 주소(선택)';
export const WEB_URL_HINT = 'GitLab이 링크에 쓰는 주소가 위 주소와 다를 때 입력합니다(병합 요청 링크가 다른 주소로 나올 때). 비워 두면 위 주소와 같다고 봅니다.';
export const WEB_URL_CONFIG_HINT = ['서버 설정 파일에서 ', '가 쓰이고 있습니다. 여기에 입력하면 그 값이 우선합니다'];
export const WEB_URL_EMPTY = '기본값(위 주소와 같음)';
// an edit of a provider whose address now comes from the server's config file, left empty: that value stays in use
export const WEB_URL_EMPTY_CONFIG = '기본값(서버 설정 파일의 값)';
export const WEB_URL_SOURCES = { provider: '제공자 설정', config: '서버 설정 파일' };

// webUrlInfo: {value, source} of a provider row whose compared web address is not the default one, else null
// (an older server answer without the fields, 'default', or anything of another shape: nothing is shown).
export function webUrlInfo(p) {
  if (!isObj(p) || typeof p.web_url_source !== 'string' || !has(WEB_URL_SOURCES, p.web_url_source)) return null;
  if (typeof p.web_url_effective !== 'string' || p.web_url_effective === '') return null;
  return { value: p.web_url_effective, source: p.web_url_source };
}

export const EDIT_WARNING = '서명하면 이 제공자를 쓰는 모든 프로젝트의 만들기·복제·게시에 바로 적용됩니다\n토큰을 바꾸면 새 토큰의 권한이 적용됩니다. 사용 중인 제공자는 주소를 바꿀 수 없습니다';

// --- docs/53: the groups panel of a provider (and the signed delete of any empty group) ----------
// `그룹 보기` on a GitLab row opens a drawer (ui.js openDialog variant 'drawer') with every group the
// provider's token can see (GET .../groups/overview); `그룹 보기` on a GitHub row shows the account and
// organisations (GET .../groups) read-only. The drawer only looks and picks: the signed delete runs
// INLINE on the providers screen (docs/51 D-8: a step with a passkey signature is never a dialog), after
// the drawer has closed. One press of the sign button runs propose -> the same checks as every signed
// change (analyze: the echoed fields, the browser's own change hash, the message) -> passkey -> apply.

export const GROUP_STATES = ['ok', 'missing', 'changed', 'unknown'];
const GROUP_COUNT_MAX = 1000;
// The overview is at most 5 pages of 100 on the server; anything past that is not drawn.
export const GROUP_OVERVIEW_MAX = 500;
export const GROUP_PAGE_SIZE = 20;
export const GROUP_DEL_OK = '삭제를 요청했습니다. GitLab이 잠시 뒤 지웁니다';
export const GROUP_DEL_UNKNOWN = '그룹이 지워졌는지 알 수 없습니다(결과 불명). 자동으로 다시 시도하지 않았습니다\n목록을 다시 읽었습니다. 그룹이 아직 있는지 그룹 보기와 GitLab에서 확인하세요';
export const GROUP_DEL_GENERIC = '그룹을 지우지 못했습니다\n그룹 보기에서 다시 확인하세요';
export const GROUP_LIST_FAILED = '그룹 목록을 불러오지 못했습니다';
export const GROUP_LIST_EMPTY = '이 토큰으로 볼 수 있는 그룹이 없습니다';
export const GROUP_LIST_NONE = '조건에 맞는 그룹이 없습니다';
export const GROUP_LIST_TRUNCATED = '일부만 보입니다(500개까지, 또는 모양이 맞지 않는 경로는 뺌). 찾는 그룹이 없으면 GitLab에서 확인하세요';
export const OWNER_LIST_EMPTY = '고를 수 있는 그룹이 없습니다';
// docs/53 원칙 (c): shown in red on the delete panel of a group this tool did not create.
export const GROUP_DEL_WARN_EXISTING = '이 도구가 만들지 않은 그룹입니다. 다른 사람이 만든 그룹일 수 있고 삭제하면 되돌릴 수 없습니다';
export const GROUP_COUNT_FIRST = '먼저 개수 보기를 누르세요';
// docs/55 X-D5: deleting a group with its contents (projects and subgroups go with it).
export const GROUP_DEL_TOO_LARGE_WHY = '프로젝트나 하위 그룹이 100개 이상이라 지울 수 없습니다';
// (docs/55's rule "registered projects inside: off" is gone with docs/56; kept for older callers only)
export const groupRegisteredWhy = (n) => '이 서버에 등록된 프로젝트 ' + n + '개가 안에 있습니다. 먼저 정리하세요';
// docs/56 Y-D5 (1): a registry row of another provider has a remote under the same path (the server refuses it)
export const GROUP_DEL_FOREIGN_WHY = '다른 제공자에 등록된 프로젝트가 같은 경로에 있습니다';
// docs/56 Y-D5 (2): the line the red warning adds when projects registered on this server go with the group
// (built in the panel around the ids, as code text: groupRegisteredWarn gives the two fixed parts)
export const groupRegisteredWarn = (n) => ['이 서버에 등록된 프로젝트 ' + n + '개(', ')의 등록 정보와 서버의 클론·키 폴더도 함께 지워집니다. 작업 기록은 남습니다'];
// docs/56 Y-D5 (4): some local files of the removed registered projects were left (the group is deleted already)
export const GROUP_DEL_LOCAL_PARTIAL = '일부 서버 파일을 지우지 못했습니다';
// the states of a local item that mean it is gone (anything else in `local` is what was left)
const LOCAL_DONE = ['removed', 'absent', 'already_gone', 'not_managed'];
export const groupContentsWarn = (p, g) => '이 그룹과 안의 프로젝트 ' + p + '개, 하위 그룹 ' + g + '개가 모두 삭제됩니다. 저장소의 코드와 기록이 사라지며 되돌릴 수 없습니다';
export const GROUP_DEL_ACK = '위 목록이 모두 삭제되는 것을 이해했습니다';
export const GROUP_DEL_INCOMPLETE = '목록의 일부를 표시하지 못했습니다';
// the pre-sign stop when the server's counts are not the ones on screen (nothing is signed)
export const GROUP_DEL_CHANGED = '그룹 안의 내용이 바뀌었습니다. 목록을 다시 읽어 주세요.';
// how many paths of each list the delete panel shows before 외 N개
export const GROUP_DEL_LIST_SHOWN = 20;
// the most paths of each list a describe answer carries (a full page of 100 is `capped`)
export const GROUP_CONTENT_MAX = 99;
// groupDelOkText: the success sentence, with the counts that were SIGNED (0/0 keeps the old sentence; no
// registered projects keeps the docs/55 one).
export function groupDelOkText(projects, subgroups, registered) {
  if (projects === 0 && subgroups === 0 && !registered) return GROUP_DEL_OK;
  const s = '삭제를 요청했습니다. 안의 프로젝트 ' + projects + '개와 하위 그룹 ' + subgroups + '개도 GitLab이 지웁니다';
  return registered > 0 ? s + '. 이 서버의 등록 프로젝트 ' + registered + '개와 클론도 지웠습니다' : s;
}

// groupDelLocalPartial: the fixed sentence of an apply answer with local_partial (docs/56 Y-D4), or null when
// the answer does not say so. What was left is read from `local` ({id: {clone, key}}) for the ids that were
// SIGNED only, each named in fixed words; when `local` does not have that shape the sentence has no list.
export function groupDelLocalPartial(data, signedIds) {
  if (!isObj(data) || data.local_partial !== true) return null;
  const local = data.local;
  const left = [];
  if (isObj(local) && Object.keys(local).every((id) => PROJECT_ID_RE.test(id) && signedIds.includes(id) && isObj(local[id]) &&
      typeof local[id].clone === 'string' && typeof local[id].key === 'string')) {
    for (const id of signedIds.slice().sort()) {
      if (!has(local, id)) continue;
      if (!LOCAL_DONE.includes(local[id].clone)) left.push(id + ' 클론 폴더');
      if (!LOCAL_DONE.includes(local[id].key)) left.push(id + ' 키 폴더');
    }
  }
  return left.length > 0 ? GROUP_DEL_LOCAL_PARTIAL + ': ' + left.join(', ') : GROUP_DEL_LOCAL_PARTIAL + '. 어느 파일인지는 서버 기록에서 확인하세요';
}

// GROUP_DEL_TEXT: one fixed sentence per code the group delete endpoints answer (never the server's words).
// Signing codes not listed here use ERROR_TEXT (the same sentences as every other signed change).
export const GROUP_DEL_TEXT = {
  not_created_by_tool: '이 도구가 만든 그룹이라는 기록이 없어 지울 수 없습니다. 아무것도 지우지 않았습니다\n서버가 아직 기존 그룹 삭제를 지원하지 않습니다',
  remote_changed: 'GitLab의 그룹이 화면과 다릅니다(이미 지워졌거나 경로·번호가 바뀜). 아무것도 지우지 않았습니다\n그룹 보기에서 다시 확인하세요',
  provider_unreachable: 'GitLab에서 그룹의 지금 상태를 읽지 못했습니다. 아무것도 지우지 않았습니다\n잠시 후 다시 시도하세요',
  group_not_empty: '그룹 안에 프로젝트나 하위 그룹이 있어 지울 수 없습니다. 아무것도 지우지 않았습니다',
  confirm_mismatch: '입력한 값이 확인할 이름(또는 전체 경로)과 글자 그대로 같지 않습니다. 아무것도 지우지 않았습니다',
  // docs/56 Y-D2: the only registered rows that still refuse a delete are another provider's
  group_in_use: GROUP_DEL_FOREIGN_WHY,
  change_mismatch: '서명한 내용과 서버가 지금 계산한 내용이 다릅니다. 아무것도 지우지 않았습니다\n그룹 보기에서 다시 확인하고 처음부터 하세요',
  not_signed: '서명이 없는 요청이라 거부되었습니다. 아무것도 지우지 않았습니다',
  bad_request: '요청 형식이 올바르지 않아 거부되었습니다. 아무것도 지우지 않았습니다',
  delete_group_partial: GROUP_DEL_UNKNOWN,
  outcome_unknown: GROUP_DEL_UNKNOWN,
  remove_refused: 'GitLab이 그룹 삭제를 받아들이지 않아 아무것도 지우지 않았습니다\n토큰 권한과 GitLab 설정을 확인하세요',
  provider_rate_limited: 'GitLab의 요청 한도에 걸려 아무것도 지우지 않았습니다. 자동으로 다시 시도하지 않았습니다\n한참 뒤에 다시 시도하세요',
  delete_rate_limited: '서버 전체의 그룹 삭제 횟수 한도(시간당)에 걸렸습니다. 아무것도 지우지 않았습니다\n나중에 다시 시도하세요',
  busy: '같은 그룹에 다른 변경이 진행 중입니다. 아무것도 지우지 않았습니다\n잠시 후 다시 시도하세요',
  project_rate_limited: '요청이 너무 잦아 시간당 한도에 걸렸습니다. 아무것도 지우지 않았습니다\n잠시 후 다시 시도하세요',
  not_supported_for_provider: 'GitLab 제공자에서만 그룹을 지울 수 있습니다. 아무것도 지우지 않았습니다',
  not_found: 'GitLab에 그 그룹이 없습니다(이미 지워졌을 수 있음). 아무것도 지우지 않았습니다',
  // docs/55 X-D2/X-D4
  group_changed: '그룹 안의 프로젝트나 하위 그룹 수가 서명한 것과 달라 아무것도 지우지 않았습니다\n그룹 보기에서 목록을 다시 읽어 확인하세요',
  group_too_large: '그룹 안의 프로젝트나 하위 그룹이 100개 이상이라 아무것도 지우지 않았습니다',
};
// docs/56 Y-D4: orchd refuses a delete PROPOSE with busy when a registered project inside has work going on
// (an apply's busy keeps the sentence above: another change of the same group).
export const GROUP_DEL_BUSY_REGISTERED = '등록된 프로젝트에 진행 중인 작업이 있습니다. 끝난 뒤 다시 시도하세요';
export const groupDelProposeText = (err) => (err && err.code === 'busy' ? GROUP_DEL_BUSY_REGISTERED : groupDelText(err));
// The two answers that mean "it may have been deleted": never retried, the list is read again.
const GROUP_DEL_UNKNOWN_CODES = ['delete_group_partial', 'outcome_unknown'];

// groupDelUnknown: the delete may or may not have happened (a timeout, a gateway answer, or the two codes above).
export const groupDelUnknown = (err) => !!err && (GROUP_DEL_UNKNOWN_CODES.includes(err.code) || isUnknown(err));

// groupDelText: the fixed sentence of a failed propose or apply.
export function groupDelText(err) {
  const code = err && typeof err.code === 'string' ? err.code : '';
  if (has(GROUP_DEL_TEXT, code)) return GROUP_DEL_TEXT[code];
  if (has(ERROR_TEXT, code)) return ERROR_TEXT[code];
  if (groupDelUnknown(err)) return GROUP_DEL_UNKNOWN;
  return GROUP_DEL_GENERIC;
}

const countOk = (n) => Number.isSafeInteger(n) && n >= 0 && n <= GROUP_COUNT_MAX;
const idOk = (n) => Number.isSafeInteger(n) && REMOTE_ID_RE.test(String(n));

// overviewRow: a row of GET .../groups/overview as this page may use it, or null. The path and the id go
// into requests, addresses and the signed fields, so they must have the exact shape the server enforces.
export function overviewRow(g) {
  if (!isObj(g) || !validGroupPath(g.path) || !idOk(g.id) || typeof g.name !== 'string' || typeof g.tool_created !== 'boolean' || !countOk(g.registered_projects)) return null;
  return { path: g.path, id: g.id, name: g.name, tool_created: g.tool_created, registered_projects: g.registered_projects };
}

// describeResult: the answer of GET .../groups/describe?path= for `path`, or null when it is not one.
// The counts and the name only mean something when the state is ok. docs/55 X-D3: an ok, not capped answer
// also lists what a delete takes with it (`projects`: project paths, `subgroups`: direct subgroup paths);
// an entry that is not a path of the right shape is left out and the list is marked incomplete.
// docs/56 Y-D3: `registered` lists the projects registered on this server that go with it ({id, remote_path});
// an entry that is not a checked id with a remote under this group, a repeat, more than 99 or more than the
// project count makes `registeredBad` (shown as incomplete; the panel then never signs: see submitGroupDelete).
// `registered_foreign` says another provider's registry row sits under the same path (absent = false).
export function describeResult(d, path) {
  if (!isObj(d) || d.path !== path || !GROUP_STATES.includes(d.state) || typeof d.tool_created !== 'boolean' || !countOk(d.registered_projects)) return null;
  if (d.state !== 'ok') return { path, state: d.state, tool_created: d.tool_created, registered_projects: d.registered_projects };
  if (!idOk(d.id) || typeof d.name !== 'string' || !countOk(d.project_count) || !countOk(d.subgroup_count) || typeof d.capped !== 'boolean') return null;
  if (d.registered_foreign !== undefined && typeof d.registered_foreign !== 'boolean') return null;
  const out = { path, id: d.id, name: d.name, state: 'ok', tool_created: d.tool_created, registered_projects: d.registered_projects, project_count: d.project_count, subgroup_count: d.subgroup_count, capped: d.capped,
    projects: [], subgroups: [], incomplete: false, registered: [], registeredBad: false, registered_foreign: d.registered_foreign === true };
  if (d.capped) return out;
  const under = (x) => x.startsWith(path + '/');
  const list = (raw, count, valid) => {
    if (!Array.isArray(raw)) return { items: [], bad: count > 0 };
    const seen = new Set();
    const items = raw.slice(0, GROUP_CONTENT_MAX).filter((x) => typeof x === 'string' && valid(x) && under(x) && !seen.has(x) && (seen.add(x), true));
    return { items, bad: items.length !== raw.length || items.length !== count };
  };
  const pr = list(d.projects, d.project_count, (x) => validRemotePathForKind('gitlab', x));
  const sg = list(d.subgroups, d.subgroup_count, (x) => validGroupPath(x) && x.split('/').length === path.split('/').length + 1);
  out.projects = pr.items;
  out.subgroups = sg.items;
  out.incomplete = d.inventory_incomplete === true || pr.bad || sg.bad;
  const rg = registeredList(d.registered, path, d.project_count);
  out.registered = rg.items;
  out.registeredBad = rg.bad;
  return out;
}

// registeredList: the checked entries of a describe answer's `registered` (absent = none) and whether any was
// left out. The remote is compared in lower case, as the broker folds it (docs/56 Y-D2).
function registeredList(raw, path, projectCount) {
  if (raw === undefined) return { items: [], bad: false };
  if (!Array.isArray(raw)) return { items: [], bad: true };
  const seen = new Set();
  const under = path.toLowerCase() + '/';
  const items = raw.slice(0, GROUP_CONTENT_MAX).filter((x) => isObj(x) && typeof x.id === 'string' && PROJECT_ID_RE.test(x.id) &&
    typeof x.remote_path === 'string' && validRemotePathForKind('gitlab', x.remote_path) && x.remote_path.toLowerCase().startsWith(under) &&
    !seen.has(x.id) && (seen.add(x.id), true)).map((x) => ({ id: x.id, remote_path: x.remote_path }));
  return { items, bad: items.length !== raw.length || items.length > projectCount };
}

// comparePaths orders group paths segment by segment, so a group's subgroups follow it directly
// ("team", "team/sub", "team-x"; a plain string order would put "team-x" between them).
export function comparePaths(a, b) {
  const x = a.split('/');
  const y = b.split('/');
  for (let i = 0; i < Math.min(x.length, y.length); i++) {
    if (x[i] !== y[i]) return x[i] < y[i] ? -1 : 1;
  }
  return x.length - y.length;
}

// groupBadges: the badges of an overview row (W-D3): 도구가 만듦, 프로젝트 N개 등록, or else 기존.
export function groupBadges(r) {
  const out = [];
  if (r.tool_created) out.push(['tool', '도구가 만듦']);
  if (r.registered_projects > 0) out.push(['projects', '프로젝트 ' + r.registered_projects + '개 등록']);
  if (out.length === 0) out.push(['existing', '기존']);
  return out;
}

// The filter chips: every chip keeps the rows that carry its badge.
export const GROUP_FILTERS = [['all', '전체'], ['tool', '도구가 만듦'], ['projects', '프로젝트 있음'], ['existing', '기존']];

// filterGroups: the rows of a filter and a search (part of the path or the name, any case).
export function filterGroups(rows, filter, query) {
  const q = typeof query === 'string' ? query.trim().toLowerCase() : '';
  return rows.filter((r) => (filter === 'all' || groupBadges(r).some(([k]) => k === filter)) &&
    (q === '' || r.path.toLowerCase().includes(q) || r.name.toLowerCase().includes(q)));
}

// groupDeleteReason: why `그룹 삭제` of a row is off (null: it is on). docs/55 X-D5 (1): it is on after a 개수 보기
// answer (`count`) that says ok and not capped; a group that is not empty is deleted together with its contents
// (the panel lists them and asks for more). docs/56 Y-D5 (1): projects registered on this server inside no
// longer turn it off (they are removed with it); only another provider's row under the same path does.
export function groupDeleteReason(r, count) {
  if (!count || count.status !== 'ok') return GROUP_COUNT_FIRST;
  const d = count.data;
  if (d.state === 'missing') return 'GitLab에 그룹이 없습니다';
  if (d.state === 'changed') return '그룹이 기록과 다릅니다';
  if (d.state !== 'ok') return '지금 확인할 수 없습니다';
  if (d.id !== r.id) return '그룹 번호가 목록과 다릅니다. 새로고침하세요';
  if (d.registered_foreign === true) return GROUP_DEL_FOREIGN_WHY;
  if (d.capped || d.project_count > GROUP_CONTENT_MAX || d.subgroup_count > GROUP_CONTENT_MAX) return GROUP_DEL_TOO_LARGE_WHY;
  return null;
}

// groupHasContents: whether a delete takes projects or subgroups with it.
export const groupHasContents = (row) => (row.project_count || 0) + (row.subgroup_count || 0) + (Array.isArray(row.registered) ? row.registered.length : 0) > 0;

// groupLastName: the last segment of a path.
export const groupLastName = (path) => path.slice(path.lastIndexOf('/') + 1);

// groupConfirmText: what the person types to confirm a delete (docs/53 API 3): the last segment for an empty
// group this tool created, the whole path for any other (docs/55: always the whole path when it is not empty).
export const groupConfirmText = (row) => (row.tool_created && !groupHasContents(row) ? groupLastName(row.path) : row.path);

// groupDelRequest: the propose/apply requests of a group delete (makeFlow cfg.requestFor). The
// provider id was checked (PROVIDER_ID_RE) before the flow started; it is checked again here.
export function groupDelRequest(phase, sent, signed) {
  if (!PROVIDER_ID_RE.test(sent.subject)) throw new ChangeError('bad subject');
  const base = '/api/v1/providers/' + sent.subject + '/groups/delete/';
  const own = { path: sent.fields.group_path, confirm_name: sent.fields.confirm_name };
  if (phase === 'propose') return { path: base + 'propose', body: own, timeoutMs: GROUP_DELETE_PROPOSE_TIMEOUT_MS };
  return { path: base + 'apply', body: { ...own, change: signed.change, request: signed.request, issued: signed.issued, signature: signed.signature }, timeoutMs: GROUP_DELETE_APPLY_TIMEOUT_MS };
}

// The addresses of the add wizard that open a form already filled in (docs/53 W-D4, docs/58 phase 4; projects.js
// reads them with parseAddQuery). Built only from a checked provider id and group path; null otherwise.
// (The old #/projects?newproject=1&... addresses are translated to these by router.js.)
export function newProjectHash(provider, group) {
  if (!PROVIDER_ID_RE.test(provider) || !validOwnerField(group)) return null;
  return '#/projects/add?source=new&provider=' + encodeURIComponent(provider) + '&group=' + encodeURIComponent(group);
}
export function newGroupHash(provider, parent) {
  if (!PROVIDER_ID_RE.test(provider)) return null;
  if (parent === undefined || parent === '') return '#/projects/add?source=new&provider=' + encodeURIComponent(provider) + '&parent=';
  if (!validGroupPath(parent) || parent.split('/').length >= MAX_GROUP_DEPTH) return null;
  return '#/projects/add?source=new&provider=' + encodeURIComponent(provider) + '&parent=' + encodeURIComponent(parent);
}

// countText: what a 개수 보기 answer says on its row.
export function countText(d) {
  if (d.state === 'missing') return 'GitLab에 없습니다';
  if (d.state === 'changed') return '기록과 다릅니다';
  if (d.state !== 'ok') return '지금 확인할 수 없습니다';
  if (d.capped) return '프로젝트·하위 그룹 100개 이상';
  return '프로젝트 ' + d.project_count + '개 · 하위 그룹 ' + d.subgroup_count + '개';
}

// --- the providers screen ----------------------------------------------------

const ok = (b) => (b ? '예' : '아니오');

function providerRows(r) {
  return r && Array.isArray(r.providers) ? r.providers.filter((p) => isObj(p)).slice(0, MAX_ROWS) : [];
}

// A provider this page may act on: every value has the shape the server enforces.
const actionable = (p) => typeof p.id === 'string' && PROVIDER_ID_RE.test(p.id) && PROVIDER_KINDS.includes(p.kind) && validBaseUrl(p.base_url) && validSshUrl(p.ssh_url) &&
  typeof p.token_ref === 'string' && TOKEN_REF_RE.test(p.token_ref);

// usableTokensOfKind: the only tokens a provider of that kind may point at (usable ones of the
// SAME kind; never a value, only names).
export function usableTokensOfKind(list, kind) {
  if (!isObj(list) || !Array.isArray(list.tokens)) return [];
  return list.tokens.filter((t) => isObj(t) && t.kind === kind && t.usable === true && typeof t.ref === 'string' && TOKEN_REF_RE.test(t.ref)).slice(0, MAX_ROWS);
}
export const usableGitlabTokens = (list) => usableTokensOfKind(list, 'gitlab');

export function providersView(ctx) {
  ctx.setCrumb('제공자');
  const st = {
    step: 'loading', // loading | list | form | confirm | result
    list: null,
    listFailed: null,
    tokens: null, // the token list as read, or null (the token columns say so)
    note: null,
    form: null,
    edit: null, // the provider row an edit started from
    view: null,
    result: null,
    groupNote: null, // docs/53: {provider, note} the answer of the last group delete, above the table
  };
  let listSeq = 0;
  let gd = null; // docs/53: the open inline group delete panel {provider, row: {path, id, name, tool_created}, input, ok, note}
  const gone = () => !!(ctx.signal && ctx.signal.aborted);
  const flow = makeFlow(ctx, {
    onChange: () => {
      if (st.step === 'confirm' && (flow.phase === 'sending' || flow.phase === 'done')) st.step = 'result';
      if (st.step === 'confirm' || st.step === 'result' || st.step === 'form') paint();
    },
    onResult,
    kindOf: (sent) => (sent.action === ACTION_SET_PROVIDER ? sent.fields.kind : st.view && st.view.row ? st.view.row.kind : undefined),
  });

  function paint() {
    replaceContent(ctx.root, render());
  }

  async function loadAll() {
    const my = ++listSeq;
    const [pr, tk] = await Promise.allSettled([ctx.get('/api/v1/providers'), ctx.get('/api/v1/settings/tokens')]);
    if (gone() || my !== listSeq) return;
    if (pr.status === 'fulfilled') {
      st.list = providerRows(pr.value);
      st.listFailed = null;
    } else {
      st.listFailed = pr.reason;
    }
    st.tokens = tk.status === 'fulfilled' && isObj(tk.value) && Array.isArray(tk.value.tokens) ? tk.value : null;
    if (st.step === 'loading' || st.step === 'list') {
      st.step = 'list';
      paint();
    }
    // docs/53: a provider that is gone takes its group panel, its kept list and its delete panel with it
    if (pr.status === 'fulfilled') {
      const ids = new Set(st.list.filter(actionable).map((p) => p.id));
      for (const id of Object.keys(panels)) if (!ids.has(id) || providerOf(id).kind !== panels[id].kind) delete panels[id];
      if (dlg && !panels[dlg.id]) dlg.api.close('gone');
      if (gd && !ids.has(gd.provider) && !gflow.busy && gflow.phase !== 'sending') {
        closeGroupDelete();
        if (st.step === 'list') paint();
      }
    }
  }

  // ---- docs/53: the groups panel (a drawer) and the inline signed delete ----
  // panels[id]: what the drawer of a provider read, kept while this screen is open (새로고침 reads again):
  // {kind, status: loading|ok|failed, rows, truncated, dropped, seq, filter, query, page, counts, countBusy, menu, note}
  // counts[path]: {status: loading|ok|failed, data} of a 개수 보기 (only ever asked by a press, one at a time).
  const panels = {};
  let dlg = null; // the open drawer {id, api, host, refresh, search}
  ctx.onLeave(() => { if (dlg) dlg.api.close('leave'); });

  const providerOf = (id) => (st.list || []).find((p) => actionable(p) && p.id === id) || null;

  function panelState(id, kind) {
    if (!panels[id]) {
      panels[id] = { kind, status: 'idle', rows: [], truncated: false, dropped: 0, seq: 0, filter: 'all', query: '', page: 1, counts: {}, countBusy: null, menu: null, note: null };
    }
    return panels[id];
  }

  async function loadPanel(id) {
    const ps = panels[id];
    if (!ps || !PROVIDER_ID_RE.test(id) || ps.status === 'loading') return;
    const my = ++ps.seq;
    ps.status = 'loading';
    ps.menu = null;
    ps.note = null;
    paintPanel();
    let body;
    let failed = false;
    try {
      body = ps.kind === 'github'
        ? await ctx.get('/api/v1/providers/' + id + '/groups', { noRetry429: true, timeoutMs: PROVIDER_TIMEOUT_MS })
        : await ctx.get('/api/v1/providers/' + id + '/groups/overview', { noRetry429: true, timeoutMs: GROUP_OVERVIEW_TIMEOUT_MS });
    } catch {
      failed = true;
    }
    if (gone() || panels[id] !== ps || ps.seq !== my) return;
    if (ps.kind === 'github') {
      if (failed || !isObj(body) || !Array.isArray(body.groups)) {
        Object.assign(ps, { status: 'failed', rows: [] });
      } else {
        const raw = body.groups.slice(0, MAX_ROWS);
        const rows = raw.filter((g) => isObj(g) && validGitHubOwner(g.path) && (g.kind === 'user' || g.kind === 'org')).map((g) => ({ path: g.path, kind: g.kind }));
        Object.assign(ps, { status: 'ok', rows, truncated: body.truncated === true, dropped: raw.length - rows.length });
      }
    } else if (failed || !isObj(body) || body.provider !== id || !Array.isArray(body.groups)) {
      Object.assign(ps, { status: 'failed', rows: [] });
    } else {
      const raw = body.groups.slice(0, GROUP_OVERVIEW_MAX);
      const rows = raw.map(overviewRow).filter((x) => x !== null);
      // one row per path (the first one wins), in tree order
      const seen = new Set();
      const uniq = rows.filter((r) => (seen.has(r.path) ? false : (seen.add(r.path), true))).sort((a, b) => comparePaths(a.path, b.path));
      Object.assign(ps, { status: 'ok', rows: uniq, truncated: body.truncated === true || body.groups.length > GROUP_OVERVIEW_MAX, dropped: raw.length - uniq.length, counts: {}, countBusy: null });
    }
    paintPanel();
  }

  // openPanel: the drawer of a provider row (GitLab: every group; GitHub: the owners, read-only).
  function openPanel(id) {
    const p = providerOf(id);
    if (!p) return;
    if (dlg) dlg.api.close('replace');
    const ps = panelState(id, p.kind);
    ps.kind = p.kind;
    ps.menu = null;
    const gh = p.kind === 'github';
    const host = el('div', { class: 'ui-gv', 'data-gv': id });
    const refresh = el('button', { type: 'button', class: ['btn', 'ui-gv-refresh'], 'data-focus-key': 'gv-refresh', on: { click: () => loadPanel(id) } }, '새로고침');
    const search = el('input', {
      type: 'search', id: 'gv-search', class: 'ui-gv-search', autocomplete: 'off', spellcheck: 'false', autocapitalize: 'off', maxlength: '100',
      placeholder: gh ? '그룹 찾기' : '경로나 이름으로 찾기', 'aria-label': '그룹 찾기', 'data-focus-key': 'gv-search',
      on: { input: () => { ps.query = search.value; ps.page = 1; ps.menu = null; paintPanelKeep(); } },
    });
    search.value = ps.query;
    const foot = gh ? null : el('button', { type: 'button', class: ['btn', 'primary'], 'data-focus-key': 'gv-newgroup', on: { click: () => go(newGroupHash(id)) } }, '새 그룹 만들기');
    const back = { focus: () => { const b = findKey(ctx.root, 'gv-' + id); if (b && typeof b.focus === 'function') b.focus(); } };
    const mine = { id, host, refresh, search, api: null };
    dlg = mine;
    mine.api = openDialog({
      variant: 'drawer',
      title: '그룹 · ' + id + ' (' + hostName(p.kind) + ')',
      head: refresh,
      body: host,
      foot,
      returnFocusTo: back,
      onClose: () => { if (dlg === mine) dlg = null; if (panels[id]) panels[id].menu = null; },
    });
    if (ps.status === 'idle' || ps.status === 'failed') loadPanel(id);
    else paintPanel();
  }

  // go: leave for a filled-in form of the projects screen (the drawer closes first; nothing is sent).
  function go(hash) {
    if (typeof hash !== 'string') return;
    if (dlg) dlg.api.close('navigate');
    goToRoute(hash);
  }

  function paintPanel() {
    if (!dlg) return;
    const ps = panels[dlg.id];
    if (!ps) return;
    dlg.refresh.disabled = ps.status === 'loading'; // the head is not repainted: the property, not el()
    replaceContent(dlg.host, renderPanel(dlg.id, ps));
  }

  // paintPanelKeep: a repaint that keeps the caret of the search input (the input element itself is kept).
  function paintPanelKeep() {
    const doc = globalThis.document;
    const a = doc ? doc.activeElement : null;
    const s = dlg ? dlg.search : null;
    const range = s && a === s && typeof a.selectionStart === 'number' ? [a.selectionStart, a.selectionEnd] : null;
    paintPanel();
    if (range && typeof s.setSelectionRange === 'function') s.setSelectionRange(range[0], range[1]);
    if (s && a === s && doc.activeElement !== s && typeof s.focus === 'function') s.focus();
  }

  // 개수 보기: one live read of one group, only when pressed, one at a time.
  async function loadCount(id, path) {
    const ps = panels[id];
    if (!ps || ps.countBusy !== null || !validGroupPath(path) || !PROVIDER_ID_RE.test(id)) return;
    const seq = ps.seq;
    ps.countBusy = path;
    ps.counts[path] = { status: 'loading' };
    ps.menu = null;
    ps.note = null;
    paintPanel();
    let d = null;
    try {
      d = describeResult(await ctx.get('/api/v1/providers/' + id + '/groups/describe?path=' + encodeURIComponent(path), { noRetry429: true, timeoutMs: GROUP_DESCRIBE_TIMEOUT_MS }), path);
    } catch {
      d = null;
    }
    if (gone() || panels[id] !== ps) return;
    ps.countBusy = null;
    if (ps.seq !== seq) return; // the list was read again meanwhile: this answer is for the old one
    ps.counts[path] = d ? { status: 'ok', data: d } : { status: 'failed' };
    paintPanel();
  }

  function toggleMenu(id, path) {
    const ps = panels[id];
    if (!ps) return;
    ps.menu = ps.menu === path ? null : path;
    ps.note = null;
    paintPanel();
    if (ps.menu !== null && dlg) {
      const first = findAll1(dlg.host, (e) => e.getAttribute('role') === 'menuitem' && !e.hasAttribute('disabled'));
      if (first && typeof first.focus === 'function') first.focus();
      // the whole menu in view (it opens under its row, which may sit at the bottom of the scrolled body)
      const menu = findAll1(dlg.host, (e) => e.getAttribute('role') === 'menu');
      if (menu && typeof menu.scrollIntoView === 'function') menu.scrollIntoView({ block: 'nearest' });
    }
  }

  function closeMenu(id, focusPath) {
    const ps = panels[id];
    if (!ps || ps.menu === null) return;
    ps.menu = null;
    paintPanel();
    if (focusPath !== undefined && dlg) {
      const t = findKey(dlg.host, 'gv-more-' + focusPath);
      if (t && typeof t.focus === 'function') t.focus();
    }
  }

  async function copyPath(id, path, target) {
    const ps = panels[id];
    if (!ps) return;
    ps.menu = null;
    paintPanel();
    const okc = await copyText(path, target && target.parentNode ? target : null);
    if (gone() || panels[id] !== ps) return;
    ps.note = { path, text: okc ? '경로를 복사했습니다' : '복사하지 못했습니다. 경로를 선택해 두었으니 직접 복사하세요' };
    paintPanel();
  }

  // startDeleteFromPanel: the drawer closes, then the inline delete panel opens on the providers screen.
  function startDeleteFromPanel(id, r) {
    const ps = panels[id];
    const c = ps && ps.counts[r.path];
    if (!ps || groupDeleteReason(r, c) !== null) return;
    const d = c.data;
    if (dlg) dlg.api.close('delete');
    openGroupDelete(id, {
      path: r.path, id: d.id, name: d.name, tool_created: d.tool_created,
      project_count: d.project_count, subgroup_count: d.subgroup_count, projects: d.projects, subgroups: d.subgroups, incomplete: d.incomplete,
      registered: d.registered, registeredBad: d.registeredBad,
    });
  }

  // ---- the inline delete (a signed step) ----
  const gflow = makeFlow(ctx, {
    onChange: () => { if (st.step === 'list') paintKeep(); },
    onResult: onGroupResult,
    kindOf: () => 'gitlab',
    // a propose's busy is docs/56's (a registered project inside has work going on); an apply's keeps its own
    failText: (err) => groupDelProposeText(err),
    failWhy: () => null,
    requestFor: groupDelRequest,
  });

  // paintKeep: a repaint that keeps the caret of the confirm input (the input element itself is kept).
  function paintKeep() {
    const doc = globalThis.document;
    const a = doc ? doc.activeElement : null;
    const range = gd && a === gd.input && typeof a.selectionStart === 'number' ? [a.selectionStart, a.selectionEnd] : null;
    paint();
    if (range && typeof gd.input.setSelectionRange === 'function') gd.input.setSelectionRange(range[0], range[1]);
  }

  // the sign button: the exact confirmation, and for a group with contents also the ticked box (docs/55 X-D5 (2))
  const typedOk = () => !!gd && gd.input.value === groupConfirmText(gd.row) && validGroupPath(gd.input.value) && (!groupHasContents(gd.row) || gd.ack.checked === true);

  function openGroupDelete(id, row) {
    if (gflow.busy || gflow.phase === 'sending' || !PROVIDER_ID_RE.test(id) || !validGroupPath(row.path) || !idOk(row.id) || st.step !== 'list') return;
    if (!countOk(row.project_count) || !countOk(row.subgroup_count) || row.project_count > GROUP_CONTENT_MAX || row.subgroup_count > GROUP_CONTENT_MAX) return;
    if (!Array.isArray(row.registered) || row.registered.length > GROUP_CONTENT_MAX || row.registered.some((x) => !isObj(x) || !PROJECT_ID_RE.test(x.id))) return;
    gflow.reset();
    const recheck = () => { const now = typedOk(); if (now !== gd.ok) { gd.ok = now; paintKeep(); } };
    const lastOnly = groupConfirmText(row) !== row.path;
    const input = el('input', {
      type: 'text', id: 'cg-typed', class: 'mono', autocomplete: 'off', spellcheck: 'false', autocapitalize: 'off', maxlength: String(lastOnly ? NAME_MAX : 200), 'data-focus-key': 'cg-typed',
      on: { input: recheck },
    });
    input.value = '';
    // kept across repaints like the input (its checked state is the element's own)
    const ack = el('input', { type: 'checkbox', id: 'cg-ack', 'data-focus-key': 'cg-ack', on: { change: recheck } });
    ack.checked = false;
    gd = { provider: id, row, input, ack, ok: false, note: null, more: { projects: false, subgroups: false, registered: false } };
    st.groupNote = null;
    paint();
    if (typeof input.focus === 'function') input.focus();
  }

  function closeGroupDelete() {
    gflow.reset();
    gd = null;
  }

  function cancelGroupDelete() {
    if (gflow.phase === 'sending') return; // the signed change is out: its answer is awaited
    const key = gd ? 'gv-' + gd.provider : null;
    closeGroupDelete();
    paint();
    if (key) {
      const b = findKey(ctx.root, key);
      if (b && typeof b.focus === 'function') b.focus();
    }
  }

  // submitGroupDelete: one press = propose -> check -> passkey -> apply.
  async function submitGroupDelete() {
    if (!gd || gflow.busy || gflow.phase === 'sending' || !typedOk()) return;
    const mine = gd;
    mine.note = null;
    const row = mine.row;
    // docs/56: a registered list the browser could not read whole is never signed (its hash would be computed over
    // fewer ids than the server removes): the generic mismatch, nothing proposed
    if (row.registeredBad) {
      mine.note = { error: true, text: TEXT.mismatch };
      paintKeep();
      return;
    }
    // the counts on screen are signed (docs/55 X-D1): the server signs what it counts live, the browser compares;
    // docs/56 Y-D1: so are the registered projects listed on screen, as their number and the hash of their ids
    let regHash;
    try {
      regHash = await registeredHash(row.registered.map((x) => x.id));
    } catch {
      mine.note = { error: true, text: TEXT.mismatch };
      paintKeep();
      return;
    }
    if (gone() || gd !== mine) return;
    const sent = { action: ACTION_DELETE_GROUP, subject: mine.provider, fields: {
      group_path: row.path, group_id: String(row.id), confirm_name: mine.input.value,
      expected_projects: String(row.project_count), expected_subgroups: String(row.subgroup_count),
      expected_registered: String(row.registered.length), registered_sha256: regHash,
    } };
    try {
      canonicalChange(sent.action, sent.subject, sent.fields);
    } catch {
      return;
    }
    await gflow.propose(sent);
    if (gone() || gd !== mine) return;
    if (gflow.phase === 'idle') {
      // refused before anything was signed
      mine.note = gflow.note;
      gflow.note = null;
      paintKeep();
      return;
    }
    // the server's group is the row on screen (its path and number) and it agrees whether this tool made it
    // (that decides what had to be typed), or nothing is signed
    const resp = gflow.resp || {};
    const g = resp.group;
    // docs/55 X-D5 (3): the counts the server will sign are the counts on screen (its fields and, when it
    // says them, its group row); anything else stops here with its own sentence, before any passkey prompt
    // (an answer without the counts at all is not a change of contents: it fails the echo check as a mismatch)
    const rf = isObj(resp.fields) ? resp.fields : {};
    const differs = (said, shown) => said !== undefined && said !== shown;
    if (differs(rf.expected_projects, sent.fields.expected_projects) || differs(rf.expected_subgroups, sent.fields.expected_subgroups) ||
        differs(rf.expected_registered, sent.fields.expected_registered) || differs(rf.registered_sha256, sent.fields.registered_sha256) ||
        (isObj(g) && (differs(g.project_count, row.project_count) || differs(g.subgroup_count, row.subgroup_count)))) {
      gflow.problems.push('counts');
    }
    if (gflow.problems.length === 0) {
      if (g !== undefined && (!isObj(g) || g.path !== row.path || g.id !== row.id)) gflow.problems.push('group');
      // whether this tool made it is said at least once (on the answer or on its group row), and wherever it is said it agrees
      const said = [resp.tool_created, isObj(g) ? g.tool_created : undefined].filter((x) => x !== undefined);
      if (said.length === 0 || said.some((x) => x !== row.tool_created)) gflow.problems.push('tool_created');
    }
    if (!gflow.canSign()) {
      paintKeep();
      return;
    }
    await gflow.sign();
  }

  async function onGroupResult(result, sent) {
    const id = gd ? gd.provider : null;
    const path = gd ? gd.row.path : null;
    if (!id) return;
    let note;
    // the counts in the sentence are the SIGNED ones (the answer's deleted_* never override them)
    if (result.ok) {
      // docs/56: the registered number is the signed one too; the ids the local sentence may name are the signed ones
      const signedIds = gd ? gd.row.registered.map((x) => x.id) : [];
      note = { error: false, text: groupDelOkText(Number(sent.fields.expected_projects), Number(sent.fields.expected_subgroups), Number(sent.fields.expected_registered)),
        partial: groupDelLocalPartial(result.data, signedIds) };
    } else note = { error: true, text: groupDelUnknown(result.err) ? GROUP_DEL_UNKNOWN : groupDelText(result.err) };
    closeGroupDelete();
    st.groupNote = { provider: id, note };
    if (st.step === 'list') paint();
    // whatever the answer, the group list is read again (a refusal may mean it changed, an unknown outcome surely may have)
    const ps = panels[id];
    if (ps) {
      delete ps.counts[path];
      await loadPanel(id);
    }
    if (st.step === 'list') paint();
  }

  function findAll1(n, pred) {
    if (!n || n.nodeType !== 1) return null;
    if (pred(n)) return n;
    for (const c of n.childNodes) {
      const f = findAll1(c, pred);
      if (f) return f;
    }
    return null;
  }

  function findKey(n, key) {
    if (!n || n.nodeType !== 1) return null;
    if (n.getAttribute('data-focus-key') === key) return n;
    for (const c of n.childNodes) {
      const f = findKey(c, key);
      if (f) return f;
    }
    return null;
  }

  async function onResult(result) {
    // Whatever the answer, the list is read again: a refusal may mean it changed meanwhile, an unknown outcome certainly does.
    await loadAll();
  }

  function toList() {
    flow.reset();
    st.step = 'list';
    st.note = null;
    st.form = null;
    st.edit = null;
    st.view = null;
    paint();
  }

  async function backToList() {
    toList();
    st.step = 'loading';
    paint();
    await loadAll();
  }

  // groupsAfterSave: the list again, then the drawer of the provider just saved (when it is there).
  async function groupsAfterSave(id) {
    await backToList();
    if (!gone() && st.step === 'list' && providerOf(id)) openPanel(id);
  }

  // ---- form ----
  function tokenInfo(ref, kind) {
    if (st.tokens === null) return null;
    return st.tokens.tokens.find((t) => isObj(t) && t.ref === ref && t.kind === kind) || false;
  }

  // tokenLabel: the text of one token choice, `이름 · 종류 · 끝 4자 xxxx · 만료 날짜` (docs/58 phase 3). Text only; the
  // value that is signed is the option's value, the token name, as before.
  function tokenLabel(t) {
    const parts = [t.ref, t.kind];
    if (typeof t.last4 === 'string' && t.last4 !== '') parts.push('끝 4자 ' + inline(t.last4, 8));
    if (typeof t.expires === 'string' && t.expires !== '') parts.push('만료 ' + inline(t.expires, 12));
    return parts.join(' · ');
  }

  // fillTokens: the token choices of the chosen kind (usable ones only), keeping a choice that is still valid.
  function fillTokens(f, keep) {
    const toks = usableTokensOfKind(st.tokens, f.kind.value);
    clear(f.token);
    for (const t of toks) {
      f.token.appendChild(el('option', { value: t.ref }, tokenLabel(t)));
    }
    f.token.value = keep && toks.some((t) => t.ref === keep) ? keep : (toks[0] ? toks[0].ref : '');
    f.noTokens = toks.length === 0;
  }

  // The kind select of a NEW provider: the address defaults of that kind are filled in when the
  // address fields are empty or still hold the other kind's default (a typed address is never replaced).
  function onKind() {
    const f = st.form;
    const gh = f.kind.value === 'github';
    const baseDefault = (v) => v === '' || v === GITHUB_API_URL;
    const sshDefault = (v) => v === '' || v === GITHUB_SSH_URL;
    if (baseDefault(f.base.value.trim())) f.base.value = gh ? GITHUB_API_URL : '';
    if (sshDefault(f.ssh.value.trim())) f.ssh.value = gh ? GITHUB_SSH_URL : '';
    fillTokens(f, null);
    paint();
  }

  function openForm(row) {
    const f = {};
    f.kind = el('select', { id: 'pv-kind', 'data-focus-key': 'kind', disabled: !!row, on: { change: onKind } },
      PROVIDER_KINDS.map((k) => el('option', { value: k }, hostName(k))));
    f.kind.value = row ? row.kind : 'gitlab';
    f.id = el('input', { type: 'text', id: 'pv-id', class: 'mono', autocomplete: 'off', spellcheck: 'false', maxlength: '40', readonly: !!row, 'data-focus-key': 'id' });
    f.id.value = row ? row.id : '';
    f.base = el('input', { type: 'text', id: 'pv-base', class: 'mono', autocomplete: 'off', spellcheck: 'false', maxlength: String(URL_MAX), 'data-focus-key': 'base' });
    f.base.value = row ? row.base_url : '';
    f.ssh = el('input', { type: 'text', id: 'pv-ssh', class: 'mono', autocomplete: 'off', spellcheck: 'false', maxlength: String(URL_MAX), 'data-focus-key': 'ssh' });
    f.ssh.value = row ? row.ssh_url : '';
    // docs/59 U-D6: the registry's own value (never the effective one: a config-file value stays out of the input)
    f.web = el('input', { type: 'text', id: 'pv-web', class: 'mono', autocomplete: 'off', spellcheck: 'false', maxlength: String(URL_MAX), 'data-focus-key': 'web' });
    f.web.value = row && typeof row.web_url === 'string' ? row.web_url : '';
    f.token = el('select', { id: 'pv-token', 'data-focus-key': 'token' });
    fillTokens(f, row ? row.token_ref : null);
    f.problem = el('p', { class: ['note', 'err'], role: 'alert', 'data-problem': 'form' });
    f.problem.hidden = true;
    st.form = f;
    st.edit = row || null;
    st.step = 'form';
    st.note = null;
    paint();
  }

  function formProblem(text) {
    const f = st.form;
    clear(f.problem);
    if (text) f.problem.append(text);
    f.problem.hidden = !text;
  }

  function submitForm() {
    const f = st.form;
    if (!f || flow.busy) return;
    const id = f.id.value.trim();
    const base = f.base.value.trim();
    const ssh = f.ssh.value.trim();
    const tokenRef = f.token.value;
    const kind = f.kind.value;
    // docs/59 U-D3: only a GitLab provider has a web address; a GitHub one always signs ""
    const web = kind === 'gitlab' ? f.web.value.trim() : '';
    if (!PROVIDER_KINDS.includes(kind)) return formProblem('제공자 종류를 목록에서 고르세요.');
    const gh = kind === 'github';
    if (!PROVIDER_ID_RE.test(id)) return formProblem('제공자 id는 소문자로 시작하고 소문자·숫자·하이픈만, 40자 이내로 적으세요');
    if (!st.edit && st.list && st.list.some((p) => p.id === id)) return formProblem('같은 id의 제공자가 이미 있습니다. 목록의 "수정"을 쓰세요.');
    if (gh) {
      const why = githubBaseUrlProblem(base);
      if (why === 'web_host') return formProblem('github.com은 웹 주소입니다. API 주소는 https://api.github.com 입니다');
      if (why === 'http') return formProblem('GitHub API 주소는 https:// 로 시작해야 합니다(http는 사설 Enterprise Server만)');
      if (why !== null) return formProblem('GitHub API 주소는 https://호스트[:포트] 형태여야 합니다. 예: https://api.github.com');
    } else if (!validBaseUrl(base)) {
      return formProblem('GitLab 주소는 http(s)://호스트[:포트] 형태여야 합니다. 예: http://gitlab.example:18082');
    }
    if (!validSshUrl(ssh)) return formProblem('ssh 주소는 ssh://git@호스트 또는 ssh://git@호스트:포트 형태여야 합니다(경로 없음).');
    if (!validWebUrl(web)) return formProblem('웹 주소는 비워 두거나 http(s)://호스트[:포트] 형태로 적으세요(경로·끝 / 없음). 예: http://192.168.0.100:18082');
    if (st.tokens === null) return formProblem('토큰 목록을 읽지 못했습니다\n목록으로 돌아가 "목록 새로고침" 뒤 다시 시도하세요');
    if (!usableTokensOfKind(st.tokens, kind).some((t) => t.ref === tokenRef)) {
      return formProblem('토큰을 목록에서 고르세요. 쓸 수 있는 ' + kind + ' 종류 토큰만 나옵니다. 없으면 토큰 화면에서 먼저 등록하세요.');
    }
    if (st.edit) {
      if (st.edit.in_use === true && (base !== st.edit.base_url || ssh !== st.edit.ssh_url)) {
        return formProblem('이 제공자를 쓰는 프로젝트가 있어(사용 중) ' + (gh ? 'API' : 'GitLab') + ' 주소와 ssh 주소는 바꿀 수 없습니다. 토큰만 바꿀 수 있습니다.');
      }
      const oldWeb = typeof st.edit.web_url === 'string' ? st.edit.web_url : '';
      if (base === st.edit.base_url && ssh === st.edit.ssh_url && tokenRef === st.edit.token_ref && web === oldWeb) return formProblem('바뀐 값이 없습니다.');
    }
    formProblem('');
    start({ action: ACTION_SET_PROVIDER, subject: id, fields: { kind, base_url: base, ssh_url: ssh, token_ref: tokenRef, web_url: web } }, st.edit ? { old: st.edit } : null);
  }

  async function start(sent, view) {
    if (flow.busy) return;
    st.view = view;
    await flow.propose(sent);
    if (flow.phase === 'idle' && flow.note) {
      // refused before anything was signed: said where the person is
      if (st.step === 'form') formProblem(flow.note.text);
      else st.note = flow.note;
      flow.note = null;
      paint();
      return;
    }
    if (flow.phase === 'confirm') {
      st.step = 'confirm';
      paint();
    }
  }

  function startDelete(row) {
    if (flow.busy || !actionable(row) || row.in_use === true) return;
    start({ action: ACTION_DELETE_PROVIDER, subject: row.id, fields: {} }, { row });
  }

  // ---- rendering ----
  function render() {
    switch (st.step) {
      case 'form':
        return renderForm();
      case 'confirm':
        return renderConfirm();
      case 'result':
        return renderResult();
      case 'list':
        return renderList();
      default:
        return renderLoading();
    }
  }

  // docs/51 D-4: the page head (title, one line, the lead action on the right)
  function pageHead(sub, action) {
    return el('div', { class: 'ui-page-head' }, [
      el('div', {}, [el('h1', { id: 'h-providers' }, '제공자'), el('p', { class: 'ui-sub' }, sub)]),
      action ? el('div', { class: 'ui-actions' }, [action]) : null,
    ]);
  }

  function renderLoading() {
    return el('div', { class: ['panel', 'canvas', 'ui-list-page'] }, [pageHead('불러오는 중…', null), skeleton(3, '제공자 목록을 불러오는 중')]);
  }

  function providerRow(p) {
    const can = actionable(p);
    const inUse = p.in_use === true;
    const t = tokenInfo(p.token_ref, p.kind);
    const last4 = t ? inline(t.last4, 8) : t === null ? '-' : '목록에 없음';
    const expires = t ? (typeof t.expires === 'string' && t.expires !== '' ? inline(t.expires, 12) : '없음') : '-';
    let actions;
    if (can) {
      actions = [
        el('div', { class: 'ui-actions' }, [
          // docs/53 W-D1: the provider's groups (GitLab) or owners (GitHub, read-only) in a drawer
          el('button', { type: 'button', class: ['btn', 'ui-gv-open'], 'data-focus-key': 'gv-' + p.id, on: { click: () => openPanel(p.id) } },
            ['그룹 보기', el('span', { class: 'sr' }, ' (' + p.id + ')')]),
          el('button', { type: 'button', class: 'btn', 'data-focus-key': 'edit-' + p.id, on: { click: () => openForm(p) } }, ['수정', el('span', { class: 'sr' }, ' (' + inline(p.id, 64) + ')')]),
          el('button', {
            type: 'button', class: 'btn', 'data-focus-key': 'del-' + p.id, disabled: inUse, on: { click: () => startDelete(p) },
          }, ['제공자 삭제', el('span', { class: 'sr' }, ' (' + inline(p.id, 64) + ')')]),
        ]),
        inUse ? el('div', { class: 'note' }, '사용 중이라 삭제할 수 없습니다') : null,
      ];
    } else {
      actions = el('span', { class: 'note' }, '-');
    }
    // addresses wrap inside their own column (code only, D-5); the table never scrolls sideways at 1024px
    return el('tr', {}, [
      el('td', { 'data-label': 'ID' }, el('span', { class: 'ui-code-wrap' }, inline(p.id, 64))),
      el('td', { 'data-label': '종류' }, PROVIDER_KINDS.includes(p.kind) ? hostName(p.kind) : inline(p.kind, 32)),
      el('td', { 'data-label': 'API 주소' }, [el('span', { class: 'ui-code-wrap' }, inline(p.base_url, 200)), webUrlLine(p, can ? 'wu-' + p.id : null)]),
      el('td', { 'data-label': 'ssh 주소' }, el('span', { class: 'ui-code-wrap' }, inline(p.ssh_url, 200))),
      el('td', { 'data-label': '토큰' }, [
        el('div', { class: 'ui-code-wrap' }, inline(p.token_ref, 64)),
        el('small', { class: 'note' }, '끝 4자 ' + last4 + ' · 만료 ' + expires),
      ]),
      el('td', { 'data-label': '사용 중' }, ok(inUse)),
      el('td', {}, actions),
    ]);
  }

  // docs/59 U-D6: one line under the address, `웹 주소: <value> (출처)`; the value is cut to one line and a
  // press shows all of it (a text node in the dialog). Nothing for the default address or an older answer.
  function webUrlLine(p, key) {
    const w = webUrlInfo(p);
    if (!w) return null;
    const full = sanitize(w.value).slice(0, URL_MAX);
    return el('div', { class: 'ui-wu-line', 'data-web-url': w.source }, [
      el('span', { class: 'ui-wu-k' }, '웹 주소:'), ' ',
      el('button', {
        type: 'button', class: ['ui-cellbtn', 'ui-wu-v'], 'aria-haspopup': 'dialog', 'data-focus-key': key,
        on: { click: (ev) => openTextDialog({ title: '웹 주소', text: full, code: true, returnFocusTo: ev && ev.currentTarget }) },
      }, el('span', { class: 'ui-code' }, inline(w.value, URL_MAX))), ' ',
      el('span', { class: 'ui-wu-src' }, '(' + WEB_URL_SOURCES[w.source] + ')'),
    ]);
  }

  function renderList() {
    if (st.list === null) {
      return el('div', { class: ['panel', 'canvas'] }, [
        el('h1', { 'data-focus-key': 'err' }, '불러오지 못했습니다'),
        el('p', { class: 'lead', role: 'alert' }, failureText(st.listFailed)),
        el('p', {}, [el('button', { type: 'button', class: 'btn', 'data-focus-key': 'reload', on: { click: () => loadAll() } }, '다시 시도')]),
      ]);
    }
    const rows = st.list.map(providerRow);
    const cols = [['ui-vc-id', 'ID'], ['ui-vc-kind', '종류'], ['ui-vc-url', 'API 주소'], ['ui-vc-url', 'ssh 주소'], ['ui-vc-token', '토큰'], ['ui-vc-use', '사용 중'], ['ui-vc-act', '변경']];
    return el('div', { class: ['panel', 'canvas', 'ui-list-page'] }, [
      pageHead(st.list.length === 0 ? '등록된 제공자가 없습니다.'
        : st.list.length + '개 · 변경은 패스키 서명이 필요합니다. 토큰은 이름으로 고릅니다',
      el('button', { type: 'button', class: ['btn', 'primary'], 'data-focus-key': 'add', disabled: flow.busy, on: { click: () => openForm(null) } }, '제공자 추가')),
      el('div', { class: 'ui-toolbar', role: 'group', 'aria-label': '제공자 목록 동작' }, [
        el('a', { href: '#/connections/tokens', class: 'btn' }, '토큰 화면'),
        el('div', { class: 'ui-toolbar-end' }, [
          el('button', { type: 'button', class: 'btn', 'data-focus-key': 'reload', disabled: flow.busy, on: { click: () => { st.note = null; loadAll(); } } }, '목록 새로고침'),
        ]),
      ]),
      noteNode(st.note),
      st.list.length > 0
        ? el('div', { class: 'tscroll' }, [el('table', { class: ['ptable', 'ui-table', 'ui-vtable'] }, [
          el('caption', { class: 'sr' }, '등록된 제공자'),
          el('thead', {}, [el('tr', {}, cols.map(([c, h]) => el('th', { scope: 'col', class: c }, h)))]),
          el('tbody', {}, rows),
        ])])
        : null,
      groupNoteNode(),
      gd ? renderGroupDelete() : null,
      el('p', { class: 'note' }, '연결이 되는지는 여기서 확인하지 않습니다. 토큰은 토큰 화면에서 등록합니다'),
    ]);
  }

  // ---- docs/53: rendering of the groups panel ----
  function renderPanel(id, ps) {
    const gh = ps.kind === 'github';
    if (ps.status === 'loading' && ps.rows.length === 0) return el('div', { class: 'ui-gv-body' }, [skeleton(6, '그룹 목록을 불러오는 중')]);
    if (ps.status === 'failed') {
      return el('div', { class: 'ui-gv-body' }, [
        el('div', { class: ['ui-actions', 'ui-gv-fail'] }, [
          el('p', { class: ['note', 'err'], role: 'alert', 'data-gv-error': id }, GROUP_LIST_FAILED),
          el('button', { type: 'button', class: 'btn', 'data-focus-key': 'gv-retry', on: { click: () => loadPanel(id) } }, '다시 시도'),
        ]),
      ]);
    }
    return gh ? renderOwners(id, ps) : renderGroups(id, ps);
  }

  function panelTools(id, ps, chips) {
    return el('div', { class: 'ui-gv-tools' }, [
      dlg ? dlg.search : null,
      chips ? el('div', { class: 'ui-gv-chips', role: 'group', 'aria-label': '그룹 거르기' }, GROUP_FILTERS.map(([k, label]) => el('button', {
        type: 'button', class: ['ui-gv-chip', ps.filter === k ? 'is-on' : null], 'aria-pressed': ps.filter === k ? 'true' : 'false', 'data-focus-key': 'gv-f-' + k,
        on: { click: () => { if (ps.filter !== k) { ps.filter = k; ps.page = 1; ps.menu = null; paintPanel(); } } },
      }, label))) : null,
    ]);
  }

  function renderOwners(id, ps) {
    const q = ps.query.trim().toLowerCase();
    const rows = ps.rows.filter((r) => q === '' || r.path.toLowerCase().includes(q));
    const pg = paginate(rows, ps.page, GROUP_PAGE_SIZE);
    return el('div', { class: 'ui-gv-body' }, [
      panelTools(id, ps, false),
      el('p', { class: ['note', 'ui-gv-lead'] }, '보기만 합니다. GitHub에서는 그룹(계정·조직)을 만들거나 지우지 않습니다'),
      ps.rows.length === 0 ? el('p', { class: 'note', 'data-gv-empty': id }, OWNER_LIST_EMPTY)
        : rows.length === 0 ? el('p', { class: 'note', 'data-gv-empty': id }, '찾는 그룹이 없습니다')
          : el('ul', { class: 'ui-gv-list', 'aria-label': '그룹' }, pg.items.map((r) => el('li', { class: 'ui-gv-row', 'data-gv-row': r.path }, [
            el('div', { class: 'ui-gv-main' }, [
              el('div', { class: 'ui-gv-name' }, [
                el('span', { class: 'ui-code', title: r.path }, r.path),
                el('span', { class: ['chip', 'c-idle', 'ui-gv-badge'] }, r.kind === 'user' ? '내 계정' : '조직'),
              ]),
            ]),
          ]))),
      rows.length > GROUP_PAGE_SIZE ? renderPager({ ...pg, onPage: (n) => { ps.page = n; paintPanel(); } }) : null,
      ps.truncated ? el('p', { class: 'note' }, '일부만 보입니다. 찾는 그룹이 없으면 GitHub에서 확인하세요') : null,
      ps.dropped > 0 ? el('p', { class: 'note' }, '서버가 보낸 항목 ' + ps.dropped + '개는 모양이 맞지 않아 보이지 않습니다') : null,
    ]);
  }

  function renderGroups(id, ps) {
    const rows = filterGroups(ps.rows, ps.filter, ps.query);
    const pg = paginate(rows, ps.page, GROUP_PAGE_SIZE);
    ps.page = pg.page;
    return el('div', { class: 'ui-gv-body' }, [
      panelTools(id, ps, true),
      ps.note ? el('p', { class: ['note', 'ok', 'ui-gv-status'], role: 'status' }, ps.note.text) : null,
      ps.status === 'loading' ? el('p', { class: ['note', 'ui-gv-status'], role: 'status' }, '다시 읽는 중…') : null,
      ps.rows.length === 0 ? el('p', { class: 'note', 'data-gv-empty': id }, GROUP_LIST_EMPTY)
        : rows.length === 0 ? el('p', { class: 'note', 'data-gv-empty': id }, GROUP_LIST_NONE)
          : el('ul', { class: 'ui-gv-list', 'aria-label': '그룹' }, pg.items.map((r) => groupItem(id, ps, r))),
      rows.length > 0 ? renderPager({ ...pg, onPage: (n) => { ps.page = n; ps.menu = null; paintPanel(); } }) : null,
      ps.truncated ? el('p', { class: 'note', 'data-gv-truncated': id }, GROUP_LIST_TRUNCATED) : null,
      ps.dropped > 0 ? el('p', { class: 'note' }, '서버가 보낸 항목 ' + ps.dropped + '개는 모양이 맞지 않아 보이지 않습니다') : null,
    ]);
  }

  function groupItem(id, ps, r) {
    const depth = r.path.split('/').length;
    const i = ps.rows.indexOf(r); // a stable, safe token for ids (a path has slashes)
    const c = ps.counts[r.path];
    const busy = ps.countBusy !== null;
    let count = null;
    if (c && c.status === 'loading') count = el('span', { class: 'note', role: 'status' }, '개수를 읽는 중…');
    else if (c && c.status === 'failed') count = el('span', { class: ['note', 'err'] }, '개수를 읽지 못했습니다');
    else if (c && c.status === 'ok') count = el('span', { class: ['note', 'ui-num'], 'data-gv-count': r.path }, countText(c.data));
    const name = r.name !== '' ? inline(r.name, 200) : groupLastName(r.path);
    return el('li', { class: ['ui-gv-row', 'ui-gv-d' + Math.min(depth - 1, 3)], 'data-gv-row': r.path, 'data-depth': String(depth) }, [
      el('div', { class: 'ui-gv-main' }, [
        el('div', { class: 'ui-gv-name' }, [
          el('b', { class: 'ui-gv-title' }, name),
          ...groupBadges(r).map(([k, label]) => el('span', { class: ['chip', k === 'tool' ? 'c-done' : k === 'projects' ? 'c-run' : 'c-idle', 'ui-gv-badge'], 'data-badge': k }, label)),
        ]),
        // the whole path always: it shows where a subgroup sits even when its parent is not in the list
        el('span', { class: 'ui-code', title: r.path, 'data-gv-path': r.path }, r.path),
        count,
      ]),
      el('div', { class: 'ui-gv-acts' }, [
        el('button', {
          type: 'button', class: ['btn', 'ui-gv-count'], 'data-focus-key': 'gv-count-' + r.path, disabled: busy,
          on: { click: () => loadCount(id, r.path) },
        }, [c && c.status === 'ok' ? '다시 보기' : '개수 보기', el('span', { class: 'sr' }, ' (' + r.path + ')')]),
        el('button', {
          type: 'button', class: ['btn', 'ui-gv-more'], 'aria-haspopup': 'menu', 'aria-expanded': ps.menu === r.path ? 'true' : 'false', 'aria-controls': ps.menu === r.path ? 'gv-menu-' + i : null,
          'aria-label': '그룹 동작: ' + r.path, 'data-focus-key': 'gv-more-' + r.path, on: { click: () => toggleMenu(id, r.path) },
        }, '⋯'),
      ]),
      ps.menu === r.path ? groupMenu(id, ps, r, i) : null,
    ]);
  }

  function groupMenu(id, ps, r, i) {
    const depth = r.path.split('/').length;
    const delWhy = groupDeleteReason(r, ps.counts[r.path]);
    const subWhy = depth >= MAX_GROUP_DEPTH ? '그룹은 4단계까지만 만들 수 있습니다' : null;
    const item = (key, label, why, act) => el('div', { class: 'ui-gv-mi' }, [
      el('button', {
        type: 'button', role: 'menuitem', class: ['ui-gv-mbtn', key === 'delete' ? 'ui-danger' : null], 'data-menu': key, disabled: why !== null,
        'aria-describedby': why !== null ? 'gv-why-' + key + '-' + i : null, on: { click: act },
      }, label),
      why !== null ? el('span', { class: ['note', 'ui-gv-why'], id: 'gv-why-' + key + '-' + i, 'data-why': key }, why) : null,
    ]);
    const pathNode = () => (dlg ? findAll1(dlg.host, (e) => e.getAttribute('data-gv-path') === r.path) : null);
    return el('div', {
      class: 'ui-gv-menu', role: 'menu', id: 'gv-menu-' + i, 'aria-label': '그룹 동작',
      on: { keydown: (e) => onMenuKey(e, id, r.path) },
    }, [
      item('project', '이 그룹에 프로젝트 만들기', null, () => go(newProjectHash(id, r.path))),
      item('subgroup', '하위 그룹 만들기', subWhy, () => go(newGroupHash(id, r.path))),
      item('copy', '경로 복사', null, () => copyPath(id, r.path, pathNode())),
      item('delete', '그룹 삭제', delWhy, () => startDeleteFromPanel(id, r)),
    ]);
  }

  // the menu's keys: arrows move between its enabled items, Escape closes the menu only (not the drawer)
  function onMenuKey(e, id, path) {
    if (e.key === 'Escape') {
      if (typeof e.preventDefault === 'function') e.preventDefault();
      if (typeof e.stopPropagation === 'function') e.stopPropagation();
      closeMenu(id, path);
      return;
    }
    if (e.key !== 'ArrowDown' && e.key !== 'ArrowUp') return;
    const menu = e.currentTarget;
    if (!menu || !menu.childNodes) return;
    const items = [];
    for (const mi of menu.childNodes) for (const b of mi.childNodes) if (b.getAttribute && b.getAttribute('role') === 'menuitem' && !b.hasAttribute('disabled')) items.push(b);
    if (items.length === 0) return;
    if (typeof e.preventDefault === 'function') e.preventDefault();
    const at = items.indexOf(globalThis.document.activeElement);
    const next = e.key === 'ArrowDown' ? (at + 1) % items.length : (at - 1 + items.length) % items.length;
    items[next].focus();
  }

  // the inline delete panel (a signed step: never a dialog, docs/51 D-8)
  function renderGroupDelete() {
    const row = gd.row;
    const want = groupConfirmText(row);
    const full = groupHasContents(row);
    const sending = gflow.phase === 'sending';
    const changedStop = gflow.phase === 'confirm' && gflow.problems.includes('counts');
    let status = null;
    if (gflow.phase === 'proposing') status = el('p', { class: 'note', role: 'status' }, '서버에 삭제 내용을 확인하는 중…');
    else if (sending) status = el('p', { class: 'note', role: 'status' }, TEXT.sending);
    else if (changedStop) {
      status = el('div', { class: ['ui-actions', 'ui-gdel-changed'] }, [
        el('p', { class: ['note', 'err'], role: 'alert', 'data-warn': 'changed' }, GROUP_DEL_CHANGED),
        el('button', { type: 'button', class: 'btn', 'data-focus-key': 'cg-reread', on: { click: rereadAfterChange } }, '목록 다시 읽기'),
      ]);
    } else if (gflow.phase === 'confirm' && gflow.problems.length > 0) status = el('div', { class: 'trunc', role: 'alert', 'data-warn': 'mismatch' }, TEXT.mismatch);
    else if (gflow.phase === 'confirm' && !gflow.signer && gflow.signerNote) status = el('p', { class: ['note', 'err'], role: 'alert' }, gflow.signerNote);
    else if (gflow.phase === 'confirm' && !supported()) status = el('p', { class: ['note', 'err'], role: 'alert' }, waText('unsupported'));
    const note = gd.note || gflow.note;
    return el('div', { class: ['ui-panel', 'ui-gdel', 'form'], role: 'region', 'aria-labelledby': 'h-cg-del', 'data-panel': 'group-delete', 'data-provider': gd.provider }, [
      el('h3', { id: 'h-cg-del' }, ['그룹 삭제 확인 · ', el('span', { class: 'mono' }, gd.provider)]),
      el('ul', { class: ['pfacts', 'cfacts'], 'aria-label': '지울 그룹' }, [
        li('그룹 이름', inline(row.name, 200), { 'data-field': 'name' }),
        li('경로', row.path, { 'data-field': 'group_path' }),
        li('그룹 번호', String(row.id), { 'data-field': 'group_id' }),
        li('내용', '프로젝트 ' + row.project_count + '개 · 하위 그룹 ' + row.subgroup_count + '개', { 'data-field': full ? 'contents' : 'empty' }),
        li('만든 곳', row.tool_created ? '이 도구가 만든 그룹' : '이 도구가 만들지 않은 그룹', { 'data-field': 'origin' }),
      ]),
      full ? el('div', { class: 'ui-gdel-danger', role: 'note', 'data-warn': 'contents' }, row.registered.length > 0
        ? [el('p', {}, groupContentsWarn(row.project_count, row.subgroup_count)), renderRegistered(row.registered)]
        : groupContentsWarn(row.project_count, row.subgroup_count)) : null,
      row.tool_created ? null : el('p', { class: ['note', 'err', 'ui-gdel-warn'], role: 'note', 'data-warn': 'existing' }, GROUP_DEL_WARN_EXISTING),
      full ? renderDoomed(row) : null,
      el('p', { class: 'hint' }, 'GitLab은 삭제 요청을 받은 뒤 잠시 뒤에 그룹을 지웁니다. 되돌릴 수 없습니다'),
      el('div', { class: 'field' }, [
        el('label', { for: 'cg-typed' }, want !== row.path
          ? ['확인을 위해 그룹 이름 ', el('b', { class: 'mono' }, want), ' 을(를) 글자 그대로 입력하세요']
          : ['확인을 위해 전체 경로 ', el('b', { class: 'mono' }, want), ' 을(를) 글자 그대로 입력하세요']),
        gd.input,
      ]),
      full ? el('div', { class: 'ui-gdel-ack' }, [gd.ack, el('label', { for: 'cg-ack' }, GROUP_DEL_ACK)]) : null,
      status,
      note ? noteNode(note) : null,
      el('div', { class: 'ui-actions' }, [
        el('button', {
          // after the content-changed stop the only way on is 목록 다시 읽기 (or 취소): what was shown is out of date
          type: 'button', class: ['btn', 'primary'], 'data-focus-key': 'cg-sign', disabled: !gd.ok || gflow.busy || sending || changedStop, on: { click: () => submitGroupDelete() },
        }, '패스키로 승인'),
        el('button', { type: 'button', class: 'btn', 'data-focus-key': 'cg-cancel', disabled: sending, on: { click: cancelGroupDelete } }, '취소'),
      ]),
    ]);
  }

  // the list of what goes with the group (docs/55 X-D5 (2)): paths as text, the first 20 of each list, then 외 N개
  function renderDoomed(row) {
    const part = (key, title, items, count) => {
      if (count === 0) return null;
      const open = gd.more[key];
      const shown = open ? items : items.slice(0, GROUP_DEL_LIST_SHOWN);
      const rest = items.length - GROUP_DEL_LIST_SHOWN;
      const listId = 'cg-list-' + key;
      return el('div', { class: 'ui-gdel-part', 'data-doomed': key }, [
        el('h4', {}, title + ' ' + count + '개'),
        items.length === 0 ? null : el('ul', { class: 'ui-gdel-list', id: listId, 'aria-label': title }, shown.map((x) => el('li', {}, el('span', { class: 'ui-code', title: x }, x)))),
        rest > 0 ? el('button', {
          type: 'button', class: ['btn', 'ui-gdel-more'], 'aria-expanded': open ? 'true' : 'false', 'aria-controls': listId, 'data-focus-key': 'cg-more-' + key,
          on: { click: () => { gd.more[key] = !gd.more[key]; paintKeep(); } },
        }, open ? '접기' : '외 ' + rest + '개') : null,
      ]);
    };
    return el('section', { class: 'ui-gdel-doomed', 'aria-label': '함께 삭제되는 것' }, [
      part('projects', '프로젝트', row.projects || [], row.project_count),
      part('subgroups', '하위 그룹', row.subgroups || [], row.subgroup_count),
      row.incomplete || row.registeredBad ? el('p', { class: 'note', 'data-warn': 'incomplete' }, GROUP_DEL_INCOMPLETE) : null,
    ]);
  }

  // docs/56 Y-D5 (2): the line of the red warning about the projects registered on this server that go with the
  // group: their ids as code text, the first 20, then 외 N개
  function renderRegistered(list) {
    const open = gd.more.registered;
    const ids = list.map((x) => x.id);
    const shown = open ? ids : ids.slice(0, GROUP_DEL_LIST_SHOWN);
    const rest = ids.length - GROUP_DEL_LIST_SHOWN;
    const [head, tail] = groupRegisteredWarn(ids.length);
    const parts = [];
    shown.forEach((id, i) => {
      if (i > 0) parts.push(', ');
      parts.push(el('span', { class: 'ui-code', title: id }, id));
    });
    return el('p', { class: 'ui-gdel-reg', 'data-warn': 'registered' }, [
      head,
      el('span', { class: 'ui-gdel-reg-ids', id: 'cg-list-registered' }, parts),
      rest > 0 ? [' ', el('button', {
        type: 'button', class: ['btn', 'ui-gdel-more'], 'aria-expanded': open ? 'true' : 'false', 'aria-controls': 'cg-list-registered', 'data-focus-key': 'cg-more-registered',
        on: { click: () => { gd.more.registered = !gd.more.registered; paintKeep(); } },
      }, open ? '접기' : '외 ' + rest + '개')] : null,
      tail,
    ]);
  }

  // 목록 다시 읽기 after the content-changed stop: the panel closes (nothing was signed), the old count of that
  // group is dropped and the groups panel opens to read it again
  function rereadAfterChange() {
    if (!gd || gflow.phase === 'sending' || gflow.busy) return;
    const id = gd.provider;
    const path = gd.row.path;
    closeGroupDelete();
    if (panels[id]) delete panels[id].counts[path];
    paint();
    openPanel(id);
  }

  // the answer of the last group delete, with the way back to that provider's groups
  function groupNoteNode() {
    const g = st.groupNote;
    if (!g) return null;
    const p = providerOf(g.provider);
    return [
      el('div', { class: ['ui-actions', 'ui-gv-result'] }, [
        el('p', { class: ['note', g.note.error ? 'err' : 'ok'], role: g.note.error ? 'alert' : 'status', 'data-groups-result': g.provider }, g.note.text),
        p ? el('button', { type: 'button', class: 'btn', 'data-focus-key': 'gv-again', on: { click: () => openPanel(g.provider) } }, '그룹 보기') : null,
      ]),
      // docs/56 Y-D5 (4): the group is deleted, but some server files of its registered projects are left (its own line)
      g.note.partial ? el('p', { class: ['note', 'err', 'ui-gv-partial'], role: 'alert', 'data-warn': 'local-partial' }, g.note.partial) : null,
    ];
  }

  // the help text of the web address: the plan's sentence, and for a provider whose compared address comes from
  // the server's config file, which value that is (as code text) and that a typed one wins
  function webHint() {
    const e = st.edit;
    if (e && e.web_url_source === 'config' && typeof e.web_url_effective === 'string' && e.web_url_effective !== '') {
      return [WEB_URL_HINT, el('span', { class: 'ui-wu-cfg', 'data-web-hint': 'config' }, [
        WEB_URL_CONFIG_HINT[0], el('span', { class: 'ui-code' }, inline(e.web_url_effective, URL_MAX)), WEB_URL_CONFIG_HINT[1],
      ])];
    }
    return WEB_URL_HINT;
  }

  function renderForm() {
    const f = st.form;
    const gh = f.kind.value === 'github';
    const field = (labelText, id, control, hint) => el('div', { class: 'field' }, [el('label', { for: id }, labelText), control, hint ? el('span', { class: 'hint' }, hint) : null]);
    return el('div', { class: ['panel', 'canvas'] }, [
      el('h1', { id: 'h-providers' }, st.edit ? '제공자 수정' : '제공자 추가'),
      el('p', { class: 'lead' }, 'GitLab 서버나 GitHub을 제공자로 등록합니다'),
      st.edit ? el('div', { class: 'trunc', role: 'note', 'data-warn': 'edit' }, EDIT_WARNING) : null,
      el('div', { class: 'form' }, [
        field('제공자 종류', 'pv-kind', f.kind, st.edit ? '종류는 바꿀 수 없습니다(지우고 다시 추가)' : 'GitHub을 고르면 주소 기본값이 채워집니다'),
        field('제공자 id', 'pv-id', f.id, st.edit ? 'id는 바꿀 수 없습니다' : '소문자·숫자·하이픈, 40자 이내'),
        field(gh ? 'GitHub API 주소' : 'GitLab 주소', 'pv-base', f.base, gh ? 'https://api.github.com (Enterprise Server는 그 서버의 https 주소)'
          : 'http(s)://호스트[:포트], 경로 없음. 루프백·링크 로컬 주소는 거부됩니다'),
        field('ssh 주소', 'pv-ssh', f.ssh, gh ? 'ssh://git@github.com — 복제와 게시용(호스트 키는 관리자가 미리 등록)' : 'ssh://git@호스트[:포트] — 복제와 게시용'),
        gh ? null : field(WEB_URL_LABEL, 'pv-web', f.web, webHint()),
        field('사용할 토큰(이름)', 'pv-token', f.token, st.tokens === null ? '토큰 목록을 읽지 못했습니다. 목록에서 "목록 새로고침"을 누르세요' : f.noTokens ? '쓸 수 있는 ' + f.kind.value + ' 토큰이 없습니다. 연결 > 토큰에서 먼저 등록하세요'
          : gh ? '저장소를 만들고 배포 키를 등록할 권한이 있는 토큰' : '그룹·프로젝트를 만들 권한이 있는 관리자 토큰'),
        // docs/58 phase 3: no usable token of this kind: a shortcut to the token tab (nothing typed here is lost: there is no secret on this form)
        f.noTokens && st.tokens !== null
          ? el('p', { class: 'ui-actions', 'data-note': 'no-tokens' }, [el('a', { class: ['btn', 'primary'], href: '#/connections/tokens', 'data-focus-key': 'add-token' }, '토큰 추가')]) : null,
        f.problem,
        noteNode(st.note),
        el('div', { class: 'row' }, [
          el('button', { type: 'button', class: ['btn', 'primary'], 'data-focus-key': 'confirm', disabled: flow.busy, on: { click: submitForm } }, '변경 내용 확인'),
          ' ',
          el('button', { type: 'button', class: 'btn', 'data-focus-key': 'cancel', on: { click: toList } }, '취소'),
        ]),
      ]),
    ]);
  }

  // the words of a web address on the confirmation: the value, or what an empty one means
  function webWords(old, v) {
    if (v !== '') return v;
    return old && old.web_url_source === 'config' && typeof old.web_url_effective === 'string' && old.web_url_effective !== '' ? WEB_URL_EMPTY_CONFIG : WEB_URL_EMPTY;
  }

  function renderConfirm() {
    const s = flow.sent;
    let factsList;
    if (s.action === ACTION_SET_PROVIDER) {
      const old = st.view && st.view.old;
      const change = (k, oldV, newV) => (old && oldV !== newV ? oldV + ' → ' + newV : newV);
      factsList = [
        li('제공자 id', s.subject, { 'data-field': 'id' }),
        li('종류', s.fields.kind, { 'data-field': 'kind' }),
        li(s.fields.kind === 'github' ? 'GitHub API 주소' : 'GitLab 주소', change('base_url', old && old.base_url, s.fields.base_url), { 'data-field': 'base_url' }),
        li('ssh 주소', change('ssh_url', old && old.ssh_url, s.fields.ssh_url), { 'data-field': 'ssh_url' }),
        li('사용할 토큰', change('token_ref', old && old.token_ref, s.fields.token_ref), { 'data-field': 'token_ref' }),
        li('웹 주소', change('web_url', webWords(old, old && typeof old.web_url === 'string' ? old.web_url : ''), webWords(old, s.fields.web_url)), { 'data-field': 'web_url' }),
      ];
    } else {
      const row = (st.view && st.view.row) || {};
      factsList = [
        li('삭제할 제공자 id', s.subject, { 'data-field': 'id' }),
        li((row.kind === 'github' ? 'GitHub API' : 'GitLab') + ' 주소(목록 기준)', inline(row.base_url, 200), { 'data-field': 'base_url' }),
        li('ssh 주소(목록 기준)', inline(row.ssh_url, 200), { 'data-field': 'ssh_url' }),
      ];
    }
    return confirmPanel(flow, {
      title: '변경 내용 확인',
      lead: '아래 내용이 전부입니다. 서명하면 바로 적용됩니다.',
      facts: factsList,
      warn: s.action === ACTION_SET_PROVIDER && st.edit ? el('div', { class: 'trunc', role: 'note', 'data-warn': 'edit' }, EDIT_WARNING) : null,
      onSign: () => flow.sign(),
      onCancel: toList,
    });
  }

  function renderResult() {
    const r = flow.result;
    const s = flow.sent;
    let title;
    let body;
    let kind;
    if (r === null) {
      title = '적용하는 중';
      body = TEXT.sending;
      kind = 'pending';
    } else if (r.ok) {
      title = '완료';
      body = s.action === ACTION_DELETE_PROVIDER ? '제공자를 삭제했습니다.' : '제공자를 저장했습니다.';
      kind = 'ok';
    } else {
      title = '변경하지 못했습니다';
      const pk = s.action === ACTION_SET_PROVIDER ? s.fields.kind : st.view && st.view.row ? st.view.row.kind : undefined;
      body = r.unknown ? failureText({ code: 'outcome_unknown' }, pk) : failureText(r.err, pk);
      kind = 'error';
    }
    const next = kind === 'ok' && s.action === ACTION_SET_PROVIDER && PROVIDER_ID_RE.test(s.subject) && PROVIDER_KINDS.includes(s.fields.kind);
    return el('div', { class: ['panel', 'canvas'] }, [
      el('h1', { id: 'h-providers' }, title),
      el('p', { class: kind === 'error' ? ['note', 'err'] : ['note', 'ok'], role: kind === 'error' ? 'alert' : 'status', 'data-result': kind }, body),
      // docs/58 phase 3: the next step of the setup after a provider was saved
      next ? el('p', { class: 'note', 'data-next': 'projects' }, '다음: 그룹을 확인하거나, 이 제공자의 저장소로 프로젝트를 추가합니다.') : null,
      kind === 'pending' ? null : el('p', { class: 'ui-actions' }, [
        el('button', { type: 'button', class: next ? 'btn' : ['btn', 'primary'], 'data-focus-key': 'back', on: { click: backToList } }, '목록으로'),
        // docs/53 W-D5: straight to the groups of the provider just added or changed
        next
          ? el('button', { type: 'button', class: ['btn', 'primary'], 'data-focus-key': 'gv-after', on: { click: () => groupsAfterSave(s.subject) } }, '그룹 보기')
          : null,
        next ? el('a', { class: 'btn', href: '#/projects/add', 'data-focus-key': 'next-project' }, '프로젝트 추가') : null,
      ]),
    ]);
  }

  ctx.root.append(renderLoading());
  return loadAll();
}

registerView('providers', (ctx) => withConnectionTabs(ctx, 'providers', providersView)); // docs/58: a tab of the 연결 screen
