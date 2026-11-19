import { test, beforeEach } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync, readdirSync } from 'node:fs';
import { createHash, webcrypto } from 'node:crypto';
import { findAll } from './dom-stub.js';
import { menuItem } from './menu-helpers.js';
import { fakeCtx, apiError } from './fake-ctx.js';
import { mountAdd, openSource, mountDetail, listReady } from './project-mounts.js';

// W3e (Task E5): the GitHub provider kind, the owner select, the visibility choice,
// the per-repository deploy key, "기존 저장소 연결" (link_project) and "저장소 연결"
// (attach_remote). The golden facts come from Go (fixtures/w3e-vectors.json and the
// other fixtures written by TestWebFixturesW3e*); the helpers are copies of the W3c
// ones (providers.test.js) on purpose: that file stays untouched.

const fx = (n) => JSON.parse(readFileSync(new URL('./fixtures/' + n, import.meta.url), 'utf8'));
const src = (n) => readFileSync(new URL('../static/' + n, import.meta.url), 'utf8');
const wa = await import('../static/webauthn.js');
const P = await import('../static/views/providers.js');
const PR = await import('../static/views/projects.js');
const { findHostile } = await import('../static/render.js');
const { webUrlPad } = await import('./weburl-pad.js');

const VEC = fx('w3e-vectors.json');
const W3C = fx('w3c-vectors.json');
const CODES = fx('w3c-error-codes.json').codes;
const PROVIDERS_E = fx('providers-w3e.json');
const OWNERS = fx('provider-owners-github.json');
const GROUPS = fx('provider-groups.json');
const REG_E = fx('registry-w3e.json');
const CREATE_GH_OK = fx('project-create-github-ok.json');
const LINK_OK = fx('project-link-ok.json');
const ATTACH_OK = fx('project-attach-ok.json');
const ATTACH_KEY_FAILED = fx('project-attach-key-failed.json');
const LINK_PARTIAL = fx('project-link-partial.json');
const CREATE_GH_PARTIAL = fx('project-create-github-partial.json');
const CLONE_OK = fx('project-clone-ok.json');
const TOKEN_LIST = fx('tokens-list.json');
const KEY = VEC.deploy_keys[0];
const KEY2 = VEC.deploy_keys[1];
const SECRET = '<img src=x onerror=alert(1)> javascript:alert(1) SERVER-WORDS';
const SESSION = { principal: 'phone', kind: 'session', expires: '2026-11-11T00:00:00Z' };

// ---- helpers ------------------------------------------------------------------

const text = (n) => n.textContent;
const byTag = (root, tag) => findAll(root, (e) => e.tagName === tag.toUpperCase());
const byLabel = (root, label) => byTag(root, 'button').filter((b) => text(b).replace(/\s+/g, ' ').trim().startsWith(label));
const byId = (root, id) => findAll(root, (e) => e.getAttribute('id') === id)[0];
const byData = (root, k, v) => findAll(root, (e) => (v === undefined ? e.hasAttribute('data-' + k) : e.getAttribute('data-' + k) === v));
const click = (b) => { for (const f of b.listeners.click || []) f({ preventDefault() {} }); };
const fire = (n, ev) => { for (const f of n.listeners[ev] || []) f({}); };
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
async function until(cond, what) {
  for (let i = 0; i < 300; i++) {
    if (cond()) return;
    await sleep(2);
  }
  assert.fail('timed out waiting for ' + what);
}
const u8 = (b) => new Uint8Array(b);
const toAB = (b) => { const x = u8(b); return x.buffer.slice(x.byteOffset, x.byteOffset + x.byteLength); };
const CRED = new Uint8Array(32).fill(7);
const SIGNERS = { signers: [{ id: 'phone', credential_id: wa.b64uEncode(CRED), label: 'x' }] };

class Auth {
  constructor() { this.gets = []; }
  async get(opts) {
    this.gets.push(opts);
    return {
      type: 'public-key',
      rawId: toAB(CRED),
      response: { authenticatorData: toAB([1, 2, 3]), clientDataJSON: toAB([4, 5, 6]), signature: toAB([7, 8, 9]) },
    };
  }
  async create() { throw new Error('not used'); }
}
let auth;
beforeEach(() => {
  auth = new Auth();
  wa.configure({ credentials: auth, subtle: webcrypto.subtle });
});

const TOKENS = {
  warn_days: 14,
  tokens: [
    ...TOKEN_LIST.tokens,
    { ref: 'gl-admin', kind: 'gitlab', last4: 'Ab12', expires: '2027-03-01', set_at: '2026-10-01T09:00:00Z', source: 'store', days_left: 111, usable: true },
    { ref: 'github-main', kind: 'github', last4: 'Gh77', expires: '2027-02-01', set_at: '2026-10-01T09:00:00Z', source: 'store', days_left: 80, usable: true },
  ],
};

// The JS copy of the server's fixed sentences for the W3e proposals (createPreview with
// visibility, remotePreview, providerPreview for github). TestChangeVectorsMatchGoW3e pins it to Go.
const STAMP = '서명하면 이 변경이 바로 적용됩니다. 이 서명은 5분 안에 한 번만 쓸 수 있습니다';
const AI_ON = '[중요] 이 프로젝트의 파일 내용이 외부 AI 서비스(OpenAI)로 전송될 수 있게 허용합니다. AI 계획 기능을 쓰면 요구사항과 저장소의 일부 파일 내용이 서비스 밖으로 나갑니다';
const AI_OFF = '이 프로젝트의 파일 내용은 AI 서비스로 전송되지 않습니다(전송 허용 꺼짐)';
const VIS_PUBLIC = '[중요] 공개 저장소로 만듭니다: 인터넷의 누구나 이 저장소의 코드를 읽을 수 있습니다';
const VIS_PRIVATE = '비공개 저장소로 만듭니다: 초대받은 사람만 볼 수 있습니다';
const ATTACH_PUSH_WARN = P.PREVIEW_ATTACH_PUSH_WARN;
const KEY_WARN = '[중요] 이미 있는 저장소의 설정에 이 서버의 배포 키가 등록됩니다. 이 도구는 저장소를 만들거나 지우거나 다른 설정을 바꾸지 않습니다. 연결한 저장소는 이 도구로 지울 수 없고, 등록한 키는 삭제 화면의 "배포 키만 떼기"로 뗄 수 있습니다';
const kindOfProvider = (id) => (id === 'gh' ? 'github' : 'gitlab');
function previewFor(action, subject, f, fingerprint) {
  const str = (k) => f[k];
  const pub = f.publish === 'read' ? '읽기: 배포 키는 읽기 전용으로 등록합니다(이 서버는 브랜치를 올리지 못합니다)' : '쓰기: 이 서버가 브랜치를 올릴 수 있는 배포 키로 등록합니다';
  if (action === 'set_provider') {
    if (f.kind === 'github') {
      return ["제공자 '" + subject + "'를 저장합니다(종류: github). 같은 id가 있으면 이 값으로 바뀝니다", 'GitHub API 주소: ' + f.base_url, 'ssh 주소: ' + f.ssh_url,
        '사용할 토큰 이름: ' + f.token_ref + ' (토큰 값은 이 화면에 나오지 않습니다)', '[중요] 이 토큰의 권한으로 위 주소의 GitHub에 저장소를 만들고 저장소별 배포 키를 등록합니다',
        '이 제공자를 쓰는 프로젝트가 있으면 주소는 바꿀 수 없습니다', STAMP];
    }
    return ["제공자 '" + subject + "'를 저장합니다(종류: " + f.kind + '). 같은 id가 있으면 이 값으로 바뀝니다', 'GitLab 주소: ' + f.base_url, 'ssh 주소: ' + f.ssh_url,
      '사용할 토큰 이름: ' + f.token_ref + ' (토큰 값은 이 화면에 나오지 않습니다)', '[중요] 이 토큰의 권한으로 위 주소의 GitLab에 그룹과 프로젝트를 만듭니다',
      '이 제공자를 쓰는 프로젝트가 있으면 주소는 바꿀 수 없습니다', STAMP];
  }
  if (action === 'delete_provider') {
    return ["제공자 '" + subject + "'를 삭제합니다", '이 제공자를 쓰는 프로젝트가 있으면 삭제되지 않습니다', 'GitLab의 그룹과 프로젝트는 지워지지 않습니다', STAMP];
  }
  const keyLine = kindOfProvider(f.provider) === 'github'
    ? '저장소 전용 배포 키 지문(SHA-256): ' + fingerprint + ' (이 저장소 하나를 위해 지금 새로 만든 키입니다)'
    : '배포 키 지문(SHA-256): ' + fingerprint + ' (이 서버의 공용 배포 키 공개 키 파일 기준)';
  if (action === 'attach_remote') {
    return ["등록된 프로젝트 '" + subject + "'에 제공자 '" + f.provider + "'의 저장소 '" + f.remote_path + "'를 연결합니다",
      '연결한 뒤 이 프로젝트의 게시(push)와 복제는 이 원격을 씁니다. 프로젝트의 파일과 AI 전송 설정은 바뀌지 않습니다', '게시 권한 — ' + pub, ...(f.publish === 'write' ? [ATTACH_PUSH_WARN] : []), keyLine, KEY_WARN, STAMP];
  }
  if (action === 'link_project') {
    return ["제공자 '" + f.provider + "'에 이미 있는 저장소 '" + f.remote_path + "'를 새 프로젝트 '" + subject + "'로 가져옵니다", f.ai_context ? AI_ON : AI_OFF, '게시 권한 — ' + pub, keyLine, KEY_WARN,
      '등록 후 정책 종류(kind)는 registered 입니다', '가져온 뒤 이 서버에 자동으로 한 번 복제합니다', STAMP];
  }
  const desc = f.description === '' ? '(없음)' : f.description;
  if (has(f, 'visibility')) {
    return ["GitHub 제공자 '" + f.provider + "'의 소유자 '" + str('group_path') + "'에 새 저장소 '" + subject + "'를 만듭니다", f.visibility === 'public' ? VIS_PUBLIC : VIS_PRIVATE,
      '템플릿: ' + f.template + ' (코드에 고정된 파일들이 첫 커밋으로 들어갑니다)', '설명: ' + desc, f.ai_context ? AI_ON : AI_OFF, '게시 권한 — ' + pub, keyLine,
      '등록 후 정책 종류(kind)는 registered 입니다',
      '브랜치 보호는 공개 저장소이거나 유료 요금제일 때만 켜집니다(안 되면 일부만 만들어진 것으로 알려 줍니다). 만든 뒤 이 도구로 이 저장소를 지울 수 있지만(삭제 화면에서 서명, 되돌릴 수 없습니다) 연결한 저장소와 달리 만든 저장소만 대상입니다',
      '만든 뒤 이 서버에 자동으로 한 번 복제합니다', STAMP];
  }
  return ["GitLab 제공자 '" + f.provider + "'의 그룹 '" + f.group_path + "'에 새 프로젝트 '" + subject + "'를 만듭니다",
    '템플릿: ' + f.template + ' (코드에 고정된 파일들이 첫 커밋으로 들어갑니다)', '설명: ' + desc, f.ai_context ? AI_ON : AI_OFF, '게시 권한 — ' + pub, keyLine,
    '등록 후 정책 종류(kind)는 registered 입니다', 'GitLab 프로젝트는 비공개로 만들어지고, 만든 뒤 삭제 화면에서 서명하면 이 도구가 지울 수 있습니다(되돌릴 수 없습니다)', '만든 뒤 이 서버에 자동으로 한 번 복제합니다', STAMP];
}
const has = (o, k) => Object.prototype.hasOwnProperty.call(o, k);

let seq = 0;
async function proposeFor(body, over) {
  let fields = body.fields;
  let extra = {};
  if (['create_project', 'link_project', 'attach_remote'].includes(body.action)) {
    fields = { ...body.fields, deploy_key_sha256: KEY.line_sha256 };
    extra = { deploy_key: { public_key: KEY.line, fingerprint: KEY.fingerprint } };
  }
  const change = await P.computeChange(body.action, body.subject, fields);
  seq++;
  const request = seq.toString(16).padStart(32, '0');
  const issued = '2026-11-12T03:00:00Z';
  return {
    action: body.action, subject: body.subject, fields,
    message: 'aigate-registry-v1\naction: ' + body.action + '\nsubject: ' + body.subject + '\nchange: ' + change + '\nrequest: ' + request + '\nissued: ' + issued + '\n',
    change, request, issued, preview: previewFor(body.action, body.subject, fields, KEY.fingerprint), ...extra, ...(over || {}),
  };
}
// retarget rewrites a proposal so that it is consistent again (change and message follow the new fields)
async function retarget(b, mutate) {
  const r = await proposeFor(b);
  const fields = mutate({ ...r.fields });
  const change = await P.computeChange(b.action, b.subject, fields);
  return { ...r, fields, change, message: r.message.replace(r.change, change), preview: previewFor(b.action, b.subject, fields, KEY.fingerprint) };
}

function routesFor(over) {
  const wire = [];
  const rec = (name, fn) => (body, opts) => {
    wire.push({ name, json: JSON.stringify(body) });
    return fn(body, opts);
  };
  const routes = {
    '/api/v1/providers': PROVIDERS_E,
    '/api/v1/providers/gl/groups': GROUPS,
    '/api/v1/providers/gh/groups': OWNERS,
    '/api/v1/settings/tokens': TOKENS,
    '/api/v1/auth/signers': SIGNERS,
    '/api/v1/projects/registry': REG_E,
    'POST /api/v1/providers/propose': rec('pp', (b) => proposeFor(b)),
    'POST /api/v1/providers/apply': rec('pa', (b) => ({ provider: { id: b.subject, ...b.fields } })),
    'POST /api/v1/projects/create/propose': rec('cp', (b) => proposeFor(b)),
    'POST /api/v1/projects/create/apply': rec('ca', (b) => ({ ...CREATE_GH_OK, project: { ...CREATE_GH_OK.project, id: b.subject } })),
    'POST /api/v1/projects/link/propose': rec('lp', (b) => proposeFor(b)),
    'POST /api/v1/projects/link/apply': rec('la', (b) => ({ ...LINK_OK, project: { ...LINK_OK.project, id: b.subject } })),
    'POST /api/v1/projects/attach/propose': rec('ap', (b) => proposeFor(b)),
    'POST /api/v1/projects/attach/apply': rec('aa', () => ATTACH_OK),
    'POST /api/v1/projects/hello-world/clone': rec('clone', () => CLONE_OK),
    ...(over || {}),
  };
  return { routes, wire };
}
function ctxFor(over) {
  const { routes, wire } = routesFor(over);
  const ctx = fakeCtx(routes, { session: SESSION });
  ctx.wire = wire;
  return ctx;
}
const posts = (ctx, path) => ctx.posts.filter((p) => p.path === path);
const signBtn = (ctx) => byLabel(ctx.root, '패스키로 승인')[0];
const waitSignable = (ctx) => until(() => !!signBtn(ctx), 'sign button');
const facts = (ctx) => Object.fromEntries(byData(ctx.root, 'field').map((e) => [e.getAttribute('data-field'), text(e)]));
const rowOf = (ctx, needle) => findAll(ctx.root, (e) => e.tagName === 'TR' && text(e).includes(needle))[0];
const bodyOf = (ctx, path) => JSON.parse(JSON.stringify(posts(ctx, path)[0].body));

async function mountProviders(over) {
  const ctx = ctxFor(over);
  P.providersView(ctx);
  await until(() => byLabel(ctx.root, '제공자 추가').length > 0 || text(ctx.root).includes('불러오지 못했습니다'), 'providers list');
  return ctx;
}
// docs/58 phase 4: the flows start on different screens now (create and link: the add wizard; attach: the project
// screen; the orphan block and the rows: the list). mountProjects is lazy: the screen is mounted by the helper that
// opens a flow (openCreateForm, openLinkForm, openAttachForm); mountProjectsList mounts the list at once.
async function mountProjects(over) {
  const ctx = ctxFor(over);
  ctx.hostKind = null;
  return ctx;
}
async function mountProjectsList(over) {
  const ctx = ctxFor(over);
  PR.projectsView(ctx);
  ctx.hostKind = 'list';
  await until(() => listReady(ctx.root) || text(ctx.root).includes('불러오지 못했습니다'), 'projects list');
  return ctx;
}
async function ensureWizard(ctx) {
  assert.ok(ctx.hostKind === null || ctx.hostKind === 'wizard', 'a ctx is one screen: ' + ctx.hostKind);
  if (ctx.hostKind === 'wizard') return;
  ctx.hostKind = 'wizard';
  await mountAdd(ctx);
}
const dz = (ctx, key) => findAll(ctx.root, (e) => e.tagName === 'BUTTON' && e.getAttribute('data-focus-key') === key)[0];

// provider form
async function openProviderForm(ctx) {
  click(byLabel(ctx.root, '제공자 추가')[0]);
  await until(() => byId(ctx.root, 'pv-id'), 'provider form');
}
const setKind = (ctx, kind) => { const k = byId(ctx.root, 'pv-kind'); k.value = kind; fire(k, 'change'); };
const optionValues = (sel) => byTag(sel, 'option').map((o) => o.getAttribute('value'));
function fillProvider(ctx, o) {
  if (o.id !== undefined) byId(ctx.root, 'pv-id').value = o.id;
  if (o.base !== undefined) byId(ctx.root, 'pv-base').value = o.base;
  if (o.ssh !== undefined) byId(ctx.root, 'pv-ssh').value = o.ssh;
  if (o.token !== undefined) byId(ctx.root, 'pv-token').value = o.token;
}
const problemText = (ctx, what) => text(byData(ctx.root, 'problem', what || 'form')[0]);

// create form
async function openCreateForm(ctx) {
  await ensureWizard(ctx);
  openSource(ctx, 'new');
  await until(() => byId(ctx.root, 'cp-name'), 'create form');
  await until(() => byTag(byId(ctx.root, 'cp-group'), 'option').length > 1, 'groups');
}
async function pickProvider(ctx, id) {
  const sel = byId(ctx.root, 'cp-provider');
  sel.value = id;
  fire(sel, 'change');
  fire(sel, 'blur');
  await until(() => ctx.calls.includes('/api/v1/providers/' + id + '/groups'), 'groups call of ' + id);
  await until(() => byTag(byId(ctx.root, 'cp-group'), 'option').length > 1 || byTag(byId(ctx.root, 'cp-group'), 'option')[0].textContent.includes('없습니다'), 'groups of ' + id);
}
function fillCreate(ctx, o) {
  const set = (id, v) => { byId(ctx.root, id).value = v; fire(byId(ctx.root, id), 'change'); };
  if (o.group !== undefined) set('cp-group', o.group);
  if (o.name !== undefined) byId(ctx.root, 'cp-name').value = o.name;
  if (o.desc !== undefined) byId(ctx.root, 'cp-desc').value = o.desc;
  if (o.template !== undefined) set('cp-template', o.template);
  if (o.publish !== undefined) set('cp-publish', o.publish);
  if (o.visibility !== undefined) set('cp-visibility', o.visibility);
  if (o.ai !== undefined) byId(ctx.root, 'cp-ai').checked = o.ai;
}
const GH_CREATE = { group: 'SampleUser', name: 'hello-gh', desc: '', template: 'go', publish: 'write', ai: false, visibility: 'private' };
const GL_CREATE = { group: 'team/sub', name: 'app-two', desc: '두 번째', template: 'go', publish: 'write', ai: false };
const proposeBtn = (ctx) => byLabel(ctx.root, '변경 내용 확인')[0];
async function toCreateConfirm(ctx, provider, vals) {
  await openCreateForm(ctx);
  if (provider !== 'gl') await pickProvider(ctx, provider);
  fillCreate(ctx, vals);
  click(proposeBtn(ctx));
  await until(() => byData(ctx.root, 'warn', 'mismatch').length > 0 || !!signBtn(ctx) || byData(ctx.root, 'problem', 'form').some((e) => text(e) !== ''), 'confirm');
}

// link / attach forms
async function openLinkForm(ctx) {
  await ensureWizard(ctx);
  openSource(ctx, 'existing');
  await until(() => !!dz(ctx, 'rp-direct'), 'the repository picker');
  click(dz(ctx, 'rp-direct')); // 경로 직접 입력
  await until(() => byId(ctx.root, 'lk-remote'), 'link form');
}
function fillRemote(ctx, o) {
  const set = (id, v) => { byId(ctx.root, id).value = v; fire(byId(ctx.root, id), 'change'); };
  if (o.provider !== undefined) { set('lk-provider', o.provider); fire(byId(ctx.root, 'lk-provider'), 'blur'); }
  if (o.remote !== undefined) { byId(ctx.root, 'lk-remote').value = o.remote; fire(byId(ctx.root, 'lk-remote'), 'input'); }
  if (o.publish !== undefined) set('lk-publish', o.publish);
  if (o.ai !== undefined && byId(ctx.root, 'lk-ai')) byId(ctx.root, 'lk-ai').checked = o.ai;
}
async function toLinkConfirm(ctx, vals) {
  await openLinkForm(ctx);
  fillRemote(ctx, vals);
  click(proposeBtn(ctx));
  await until(() => byData(ctx.root, 'warn', 'mismatch').length > 0 || !!signBtn(ctx) || byData(ctx.root, 'problem', 'form').some((e) => text(e) !== ''), 'link confirm');
}
async function openAttachForm(ctx, id) {
  assert.equal(ctx.hostKind, null, 'a ctx is one screen');
  ctx.hostKind = 'detail';
  await mountDetail(ctx, id);
  click(dz(ctx, 'attach')); // 저장소 연결 on the project screen
  await until(() => byId(ctx.root, 'lk-remote'), 'attach form');
}
async function toAttachConfirm(ctx, id, vals) {
  await openAttachForm(ctx, id);
  fillRemote(ctx, vals);
  click(proposeBtn(ctx));
  await until(() => byData(ctx.root, 'warn', 'mismatch').length > 0 || !!signBtn(ctx) || byData(ctx.root, 'problem', 'form').some((e) => text(e) !== ''), 'attach confirm');
}

// ---- the tests named in the brief ------------------------------------------------

test('TestProviderKindGitHubFormDefaults', async () => {
  const ctx = await mountProviders();
  await openProviderForm(ctx);
  const kind = byId(ctx.root, 'pv-kind');
  assert.deepEqual(optionValues(kind), ['gitlab', 'github']);
  assert.equal(kind.value, 'gitlab', 'the form starts as the W3c form did');
  assert.equal(byId(ctx.root, 'pv-base').value, '');
  assert.deepEqual(optionValues(byId(ctx.root, 'pv-token')).sort(), ['gitlab-docs', 'gitlab-main', 'gl-admin'], 'only usable gitlab tokens');
  // choosing github fills the github defaults and lists only usable github tokens (never values)
  setKind(ctx, 'github');
  assert.equal(P.GITHUB_API_URL, 'https://api.github.com');
  assert.equal(P.GITHUB_SSH_URL, 'ssh://git@github.com');
  assert.equal(byId(ctx.root, 'pv-base').value, 'https://api.github.com');
  assert.equal(byId(ctx.root, 'pv-ssh').value, 'ssh://git@github.com');
  const toks = optionValues(byId(ctx.root, 'pv-token')).sort();
  assert.deepEqual(toks, ['github-main', 'github-old'], 'usable github tokens only: not github-lost (unusable), not gitlab, not openai');
  // docs/58 phase 3: the label shows the last 4 characters (text only), never more of the value
  assert.ok(text(byId(ctx.root, 'pv-token')).includes('끝 4자 Gh77'), 'the label names the last 4');
  // back to gitlab: the github defaults are not left behind
  setKind(ctx, 'gitlab');
  assert.equal(byId(ctx.root, 'pv-base').value, '');
  assert.equal(byId(ctx.root, 'pv-ssh').value, '');
  assert.deepEqual(optionValues(byId(ctx.root, 'pv-token')).sort(), ['gitlab-docs', 'gitlab-main', 'gl-admin']);
  // a value the person typed survives a kind change
  setKind(ctx, 'github');
  byId(ctx.root, 'pv-base').value = 'https://ghe.example.com';
  setKind(ctx, 'gitlab');
  assert.equal(byId(ctx.root, 'pv-base').value, 'https://ghe.example.com');
  setKind(ctx, 'github');
  // validated like Go (https, not the github.com web host, shapes of registrymsg)
  const go = () => click(proposeBtn(ctx));
  for (const [bad, expect] of [
    [{ id: 'gh2', base: 'https://github.com', ssh: 'ssh://git@github.com', token: 'github-main' }, /api\.github\.com/],
    [{ id: 'gh2', base: 'https://www.github.com', ssh: 'ssh://git@github.com', token: 'github-main' }, /api\.github\.com/],
    [{ id: 'gh2', base: 'http://api.github.com', ssh: 'ssh://git@github.com', token: 'github-main' }, /https/],
    [{ id: 'gh2', base: 'https://api.github.com/user', ssh: 'ssh://git@github.com', token: 'github-main' }, /GitHub API 주소/],
    [{ id: 'gh2', base: 'https://api.github.com', ssh: 'ssh://root@github.com', token: 'github-main' }, /ssh 주소/],
    [{ id: 'GH', base: 'https://api.github.com', ssh: 'ssh://git@github.com', token: 'github-main' }, /id/],
  ]) {
    fillProvider(ctx, bad);
    go();
    assert.match(problemText(ctx), expect, JSON.stringify(bad));
    assert.equal(posts(ctx, '/api/v1/providers/propose').length, 0);
  }
  // a GitHub Enterprise host is accepted (the server decides about reachability)
  fillProvider(ctx, { id: 'ghe', base: 'https://ghe.example.com', ssh: 'ssh://git@ghe.example.com', token: 'github-main' });
  go();
  await waitSignable(ctx);
  assert.deepEqual(bodyOf(ctx, '/api/v1/providers/propose'), {
    action: 'set_provider', subject: 'ghe', fields: { kind: 'github', base_url: 'https://ghe.example.com', ssh_url: 'ssh://git@ghe.example.com', token_ref: 'github-main', web_url: '' },
  });
  const f = facts(ctx);
  assert.match(f.kind, /github/);
  assert.ok(f.base_url.includes('https://ghe.example.com'));
  click(signBtn(ctx));
  await until(() => byData(ctx.root, 'result', 'ok').length === 1, 'saved');
  assert.equal(posts(ctx, '/api/v1/providers/apply')[0].body.fields.kind, 'github');
  // a token of the wrong kind is never sent: a gitlab token for a github provider
  const c2 = await mountProviders();
  await openProviderForm(c2);
  setKind(c2, 'github');
  fillProvider(c2, { id: 'gh3', token: 'gitlab-main' });
  click(proposeBtn(c2));
  assert.match(problemText(c2), /github/);
  assert.equal(posts(c2, '/api/v1/providers/propose').length, 0);
  // edit and delete: the W3c warnings stay; delete is off for a provider in use; the kind of an existing provider is fixed
  const c3 = await mountProviders({ '/api/v1/providers': { providers: [PROVIDERS_E.providers[0], { ...PROVIDERS_E.providers[1], in_use: true }] } });
  const ghRow = rowOf(c3, 'github-main');
  assert.ok(ghRow, 'the github provider is listed');
  assert.ok(text(ghRow).includes('github'), 'its kind is shown');
  assert.ok(byLabel(ghRow, '제공자 삭제')[0].hasAttribute('disabled'), 'delete is off while in use');
  click(byLabel(ghRow, '수정')[0]);
  await until(() => byId(c3.root, 'pv-id'), 'edit form');
  assert.ok(byData(c3.root, 'warn', 'edit').length === 1, 'the edit warning is shown');
  assert.ok(byId(c3.root, 'pv-kind').hasAttribute('disabled'), 'the kind of an existing provider cannot be changed');
  assert.equal(byId(c3.root, 'pv-kind').value, 'github');
  assert.deepEqual(optionValues(byId(c3.root, 'pv-token')).sort(), ['github-main', 'github-old']);
  // a free github provider can be deleted
  const c4 = await mountProviders();
  assert.ok(!byLabel(rowOf(c4, 'github-main'), '제공자 삭제')[0].hasAttribute('disabled'));
});

test('TestOwnerSelectNoGroupCreationForGitHub', async () => {
  const ctx = await mountProjects();
  await openCreateForm(ctx);
  assert.equal(byLabel(ctx.root, '새 그룹 만들기').length, 1, 'gitlab: the control is there');
  assert.ok(!byId(ctx.root, 'cp-visibility'), 'gitlab: no visibility choice');
  await pickProvider(ctx, 'gh');
  assert.equal(byLabel(ctx.root, '새 그룹 만들기').length, 0, 'github: no group creation control at all');
  assert.ok(!text(ctx.root).includes('새 그룹 만들기'));
  const sel = byId(ctx.root, 'cp-group');
  assert.deepEqual(optionValues(sel), ['', 'SampleUser', 'acme-org']);
  const label = findAll(ctx.root, (e) => e.tagName === 'LABEL' && e.getAttribute('for') === 'cp-group')[0];
  assert.match(text(label), /그룹\(내 계정 또는 조직\)/);
  // the owner rows say what they are (the account and organisations)
  const optText = byTag(sel, 'option').map(text);
  assert.ok(optText[1].includes('SampleUser') && optText[1].includes('내 계정'), optText[1]);
  assert.ok(optText[2].includes('acme-org') && optText[2].includes('조직'), optText[2]);
  // back to gitlab: the control returns and the gitlab group list is read
  await pickProvider(ctx, 'gl');
  assert.equal(byLabel(ctx.root, '새 그룹 만들기').length, 1);
  assert.deepEqual(optionValues(byId(ctx.root, 'cp-group')), ['', 'team', 'team/sub']);
  assert.ok(!byId(ctx.root, 'cp-visibility'));
  // hostile / wrong owner rows are dropped (a path with slashes, a bad kind, a bad login)
  const evil = { groups: [{ path: 'ok-owner', name: 'x', kind: 'user' }, { path: 'a/b', name: 'x', kind: 'org' }, { path: 'neither', name: 'x', kind: 'robot' },
    { path: '<img src=x onerror=alert(1)>', name: 'x', kind: 'org' }, { path: 'trailing-', name: 'x', kind: 'org' }, { path: 'A'.repeat(40), name: 'x', kind: 'org' }, { path: 'Corp_User', name: 'x', kind: 'org' }], truncated: false };
  const c2 = await mountProjects({ '/api/v1/providers/gh/groups': evil });
  await openCreateForm(c2);
  await pickProvider(c2, 'gh');
  assert.deepEqual(optionValues(byId(c2.root, 'cp-group')), ['', 'ok-owner', 'Corp_User']);
  // github can never be asked to create a group: no group form can be reached
  assert.equal(byLabel(c2.root, '새 그룹 만들기').length, 0);
  // the owner pre-validation mirrors Go
  assert.equal(P.validGitHubOwner('SampleUser'), true);
  assert.equal(P.validGitHubOwner('a/b'), false);
  assert.equal(P.validOwnerForKind('github', 'Corp_User'), true);
  assert.equal(P.validOwnerForKind('gitlab', 'Corp_User'), false);
  assert.equal(P.validOwnerForKind('gitlab', 'team/sub'), true);
  assert.equal(P.validOwnerForKind('github', 'team/sub'), false);
});

test('TestVisibilityRequiredNoDefault', async () => {
  const ctx = await mountProjects();
  await openCreateForm(ctx);
  await pickProvider(ctx, 'gh');
  const vis = byId(ctx.root, 'cp-visibility');
  assert.ok(vis, 'github: the visibility select exists');
  assert.equal(vis.value, '', 'no default');
  assert.deepEqual(optionValues(vis), ['', 'public', 'private']);
  assert.equal(P.VISIBILITIES.length, 2);
  fillCreate(ctx, { group: 'SampleUser', name: 'hello-gh' });
  assert.ok(proposeBtn(ctx).hasAttribute('disabled'), 'the propose button is disabled until a choice is made');
  // a click that reaches the handler anyway (no browser would deliver it) is refused too
  click(proposeBtn(ctx));
  assert.match(problemText(ctx), /공개|비공개/);
  assert.equal(posts(ctx, '/api/v1/projects/create/propose').length, 0, 'nothing is proposed without a choice');
  fillCreate(ctx, { visibility: 'public' });
  assert.ok(!proposeBtn(ctx).hasAttribute('disabled'), 'enabled once chosen');
  // going back to the placeholder disables it again
  fillCreate(ctx, { visibility: '' });
  assert.ok(proposeBtn(ctx).hasAttribute('disabled'));
  // switching provider never carries a choice over
  fillCreate(ctx, { visibility: 'private' });
  await pickProvider(ctx, 'gl');
  await pickProvider(ctx, 'gh');
  assert.equal(byId(ctx.root, 'cp-visibility').value, '', 'a new github form has no choice');
  assert.ok(proposeBtn(ctx).hasAttribute('disabled'));
  // gitlab: the field is not offered and never sent
  const gl = await mountProjects();
  await toCreateConfirm(gl, 'gl', GL_CREATE);
  await waitSignable(gl);
  assert.ok(!has(bodyOf(gl, '/api/v1/projects/create/propose').fields, 'visibility'), 'gitlab: no visibility key on the wire');
  // github: the chosen value goes on the wire as the signed field
  const gh = await mountProjects();
  await toCreateConfirm(gh, 'gh', { ...GH_CREATE, visibility: 'public' });
  await waitSignable(gh);
  assert.deepEqual(bodyOf(gh, '/api/v1/projects/create/propose'), {
    action: 'create_project', subject: 'hello-gh',
    fields: { provider: 'gh', group_path: 'SampleUser', template: 'go', description: '', ai_context: false, publish: 'write', visibility: 'public' },
  });
});

test('TestVisibilityNoDefaultWhenGitHubIsTheFirstProviderW3e', async () => {
  // a form that OPENS on a github provider has no choice either (not only after a provider switch)
  const ghFirst = { providers: [PROVIDERS_E.providers[1], PROVIDERS_E.providers[0]] };
  const ctx = await mountProjects({ '/api/v1/providers': ghFirst });
  await ensureWizard(ctx);
  openSource(ctx, 'new');
  await until(() => byId(ctx.root, 'cp-visibility'), 'github form');
  assert.equal(byId(ctx.root, 'cp-visibility').value, '');
  await until(() => byTag(byId(ctx.root, 'cp-group'), 'option').length > 1, 'owners');
  fillCreate(ctx, { group: 'SampleUser', name: 'first-gh' });
  assert.ok(proposeBtn(ctx).hasAttribute('disabled'));
  click(proposeBtn(ctx));
  assert.equal(posts(ctx, '/api/v1/projects/create/propose').length, 0);
});

test('TestPublicConfirmationBold', async () => {
  const pub = await mountProjects();
  await toCreateConfirm(pub, 'gh', { ...GH_CREATE, visibility: 'public' });
  await waitSignable(pub);
  const v = byData(pub.root, 'field', 'visibility')[0];
  assert.ok(v, 'the visibility fact is shown');
  const bold = findAll(v, (e) => e.tagName === 'STRONG').filter((e) => text(e).includes('공개'));
  assert.ok(bold.length >= 1, 'in bold');
  assert.ok(text(v).includes('공개') && !text(v).includes('비공개'));
  const warn = byData(pub.root, 'emph', 'public-warning');
  assert.equal(warn.length, 1, 'an explicit warning for a public repository');
  assert.match(text(warn[0]), /누구나/);
  assert.match(text(warn[0]), /읽을 수 있/);
  // the warning is text of this page, bold text carries no server words
  assert.equal(findAll(pub.root, (e) => e.tagName === 'IMG' || e.tagName === 'SCRIPT').length, 0);
  // private: bold, no public warning
  const priv = await mountProjects();
  await toCreateConfirm(priv, 'gh', { ...GH_CREATE, visibility: 'private' });
  await waitSignable(priv);
  const pv = byData(priv.root, 'field', 'visibility')[0];
  assert.ok(findAll(pv, (e) => e.tagName === 'STRONG').some((e) => text(e).includes('비공개')));
  assert.equal(byData(priv.root, 'emph', 'public-warning').length, 0);
  // gitlab: no visibility fact, no warning
  const gl = await mountProjects();
  await toCreateConfirm(gl, 'gl', GL_CREATE);
  await waitSignable(gl);
  assert.equal(byData(gl.root, 'field', 'visibility').length, 0);
  assert.equal(byData(gl.root, 'emph', 'public-warning').length, 0);
  // nothing public is applied without the person pressing the button
  assert.equal(posts(pub, '/api/v1/projects/create/apply').length, 0);
  assert.equal(auth.gets.length, 0);
  // the server's own public line is required: a proposal for a public repository whose
  // explanation says private (or says nothing) is not signable
  for (const [name, fn] of Object.entries({
    'public chosen, preview says private': async (b) => ({ ...(await proposeFor(b)), preview: previewFor(b.action, b.subject, { ...b.fields, visibility: 'private', deploy_key_sha256: KEY.line_sha256 }, KEY.fingerprint) }),
    'public chosen, preview without a visibility line': async (b) => { const r = await proposeFor(b); return { ...r, preview: r.preview.filter((x) => x !== VIS_PUBLIC) }; },
    'both visibility lines': async (b) => { const r = await proposeFor(b); return { ...r, preview: [...r.preview, VIS_PRIVATE] }; },
    'the server says private in the fields': async (b) => retarget(b, (f) => ({ ...f, visibility: 'private' })),
  })) {
    const c = await mountProjects({ 'POST /api/v1/projects/create/propose': fn });
    await toCreateConfirm(c, 'gh', { ...GH_CREATE, visibility: 'public' });
    assert.equal(byData(c.root, 'warn', 'mismatch').length, 1, name);
    assert.equal(byLabel(c.root, '패스키로 승인').length, 0, name);
  }
});

test('TestCreateConfirmationShowsPerRepoKeyFingerprint', async () => {
  const ctx = await mountProjects();
  await toCreateConfirm(ctx, 'gh', GH_CREATE);
  await waitSignable(ctx);
  const f = facts(ctx);
  assert.ok(f.fingerprint.includes(KEY.fingerprint), 'fingerprint computed by the browser from the public key line');
  assert.ok(f.key_prefix.includes(KEY.line.slice(0, 40)) && !f.key_prefix.includes(KEY.line), 'the front of the .pub line, not the whole key');
  assert.ok(f.key_comment.includes('orchd-deploy'));
  assert.ok(f.key_hash.includes(KEY.line_sha256.slice(0, 16)));
  assert.ok(f.group_path.includes('SampleUser') || (f.owner || '').includes('SampleUser'), 'the owner');
  const hint = byData(ctx.root, 'hint', 'fingerprint')[0];
  assert.match(text(hint), /이 저장소 전용/);
  assert.ok(f.provider_url.includes('https://api.github.com'));
  // the browser never sends the hash; the apply carries the browser's own hash and the visibility
  assert.ok(!has(bodyOf(ctx, '/api/v1/projects/create/propose').fields, 'deploy_key_sha256'));
  click(signBtn(ctx));
  await until(() => byData(ctx.root, 'result', 'ok').length === 1, 'created');
  const applied = bodyOf(ctx, '/api/v1/projects/create/apply');
  assert.equal(applied.fields.deploy_key_sha256, KEY.line_sha256);
  assert.equal(applied.fields.visibility, 'private');
  assert.equal(applied.change, await P.computeChange('create_project', 'hello-gh', applied.fields));
  assert.equal(createHash('sha256').update(KEY.line).digest('hex'), applied.fields.deploy_key_sha256, 'the hash of the TEXT of the line, as Go hashes it');
  // gitlab: the shared key, said so
  const gl = await mountProjects();
  await toCreateConfirm(gl, 'gl', GL_CREATE);
  await waitSignable(gl);
  assert.match(text(byData(gl.root, 'hint', 'fingerprint')[0]), /공용|서버의 배포 키/);
  // P2: a create has no remote path, so no "names differ" note (it used to compare with 'undefined')
  assert.equal(byData(gl.root, 'note', 'name-differs').length, 0);
  assert.ok(!text(gl.root).includes('undefined'), text(gl.root));
  assert.ok(!text(byData(gl.root, 'hint', 'fingerprint')[0]).includes('이 저장소 전용'));
  // the steps of a github create use github words
  assert.ok(text(ctx.root).includes('저장소를 만들고 등록했습니다') || text(ctx.root).includes('프로젝트를 만들고 등록했습니다'));
});

test('TestSignOnlyWhenChangeMatchesW3e', async () => {
  const flip = (s) => (s[0] === 'a' ? 'b' : 'a') + s.slice(1);
  const common = {
    'wrong change': async (b) => ({ ...(await proposeFor(b)), change: '0'.repeat(64) }),
    'message with another change': async (b) => { const r = await proposeFor(b); return { ...r, message: r.message.replace(r.change, '1'.repeat(64)) }; },
    'message for another subject': async (b) => { const r = await proposeFor(b); return { ...r, message: r.message.replace('subject: ' + b.subject, 'subject: other-one') }; },
    'message for another action': async (b) => { const r = await proposeFor(b); return { ...r, message: r.message.replace(b.action, b.action === 'attach_remote' ? 'link_project' : 'attach_remote') }; },
    'message not canonical': async (b) => { const r = await proposeFor(b); return { ...r, message: r.message + '\n' }; },
    'deploy key hash of another key (change recomputed to match)': async (b) => {
      const r = await proposeFor(b);
      const f = { ...r.fields, deploy_key_sha256: flip(r.fields.deploy_key_sha256) };
      const change = await P.computeChange(b.action, b.subject, f);
      return { ...r, fields: f, change, message: r.message.replace(r.change, change) };
    },
    'deploy key line of another key': async (b) => { const r = await proposeFor(b); return { ...r, deploy_key: { ...r.deploy_key, public_key: KEY2.line } }; },
    'fingerprint of another key': async (b) => { const r = await proposeFor(b); return { ...r, deploy_key: { ...r.deploy_key, fingerprint: KEY2.fingerprint } }; },
    'deploy key missing': async (b) => { const r = await proposeFor(b); delete r.deploy_key; return r; },
    'preview of another fingerprint': async (b) => { const r = await proposeFor(b); return { ...r, preview: previewFor(b.action, b.subject, r.fields, KEY2.fingerprint) }; },
    'publish switched by the server': async (b) => retarget(b, (f) => ({ ...f, publish: f.publish === 'read' ? 'write' : 'read' })),
    'provider switched by the server': async (b) => retarget(b, (f) => ({ ...f, provider: f.provider === 'gh' ? 'gl' : 'gh' })),
    'hostile preview': async (b) => ({ ...(await proposeFor(b)), preview: ['ok‮evil'] }),
    'empty preview': async (b) => ({ ...(await proposeFor(b)), preview: [] }),
    'not an object': async () => 'nope',
  };
  const cases = {
    create: {
      path: 'create', mount: async (over) => { const c = await mountProjects(over); await toCreateConfirm(c, 'gh', { ...GH_CREATE, visibility: 'public' }); return c; },
      extra: {
        'visibility switched by the server': async (b) => retarget(b, (f) => ({ ...f, visibility: 'private' })),
        'visibility dropped by the server': async (b) => retarget(b, (f) => { delete f.visibility; return f; }),
        'owner switched by the server': async (b) => retarget(b, (f) => ({ ...f, group_path: 'acme-org' })),
        'ai switched on by the server': async (b) => retarget(b, (f) => ({ ...f, ai_context: true })),
      },
    },
    link: {
      path: 'link', mount: async (over) => { const c = await mountProjects(over); await toLinkConfirm(c, { provider: 'gh', remote: 'octo/Hello-World', ai: false, publish: 'read' }); return c; },
      extra: {
        'remote path switched by the server': async (b) => retarget(b, (f) => ({ ...f, remote_path: 'octo/Other-Repo' })),
        'ai switched on by the server': async (b) => retarget(b, (f) => ({ ...f, ai_context: true })),
        'preview without the key warning': async (b) => { const r = await proposeFor(b); return { ...r, preview: r.preview.filter((x) => x !== KEY_WARN) }; },
      },
    },
    attach: {
      path: 'attach', mount: async (over) => { const c = await mountProjects(over); await toAttachConfirm(c, 'plain-app', { provider: 'gh', remote: 'octo/Plain-App', publish: 'write' }); return c; },
      extra: {
        'remote path switched by the server': async (b) => retarget(b, (f) => ({ ...f, remote_path: 'octo/Other-Repo' })),
        'preview without the key warning': async (b) => { const r = await proposeFor(b); return { ...r, preview: r.preview.filter((x) => x !== KEY_WARN) }; },
      },
    },
  };
  for (const [kind, c] of Object.entries(cases)) {
    // control: the untampered proposal is signable
    const ok = await c.mount();
    await waitSignable(ok);
    assert.equal(byData(ok.root, 'warn', 'mismatch').length, 0, kind);
    for (const [name, fn] of Object.entries({ ...common, ...c.extra })) {
      const ctx = await c.mount({ ['POST /api/v1/projects/' + c.path + '/propose']: fn });
      assert.equal(byData(ctx.root, 'warn', 'mismatch').length, 1, kind + ' / ' + name + ': warning shown');
      assert.equal(byLabel(ctx.root, '패스키로 승인').length, 0, kind + ' / ' + name + ': no sign button');
      assert.equal(auth.gets.length, 0, kind + ' / ' + name + ': nothing signed');
      assert.equal(posts(ctx, '/api/v1/projects/' + c.path + '/apply').length, 0, kind + ' / ' + name);
    }
  }
  // the github provider proposal too
  for (const [name, fn] of Object.entries({
    'provider: wrong change': async (b) => ({ ...(await proposeFor(b)), change: '0'.repeat(64) }),
    'provider: kind switched': async (b) => retarget(b, (f) => ({ ...f, kind: 'gitlab' })),
    'provider: another address': async (b) => retarget(b, (f) => ({ ...f, base_url: 'https://evil.example' })),
  })) {
    const ctx = await mountProviders({ 'POST /api/v1/providers/propose': fn });
    await openProviderForm(ctx);
    setKind(ctx, 'github');
    fillProvider(ctx, { id: 'gh2', token: 'github-main' });
    click(proposeBtn(ctx));
    await until(() => byData(ctx.root, 'warn', 'mismatch').length === 1, name);
    assert.equal(byLabel(ctx.root, '패스키로 승인').length, 0, name);
  }
  // Go's own previews and messages are accepted for the new actions
  for (const [name, mk] of Object.entries({
    'create_project public': async (over) => { const c = await mountProjects(over); await toCreateConfirm(c, 'gh', { ...GH_CREATE, name: 'hello', group: 'SampleUser', visibility: 'public' }); return c; },
  })) {
    void name;
    const real = await mk({
      'POST /api/v1/projects/create/propose': async (b) => {
        const r = await proposeFor(b);
        return { ...r, preview: previewFor(b.action, b.subject, r.fields, KEY.fingerprint) };
      },
    });
    await waitSignable(real);
  }
});

test('TestLinkProjectFlow', async () => {
  const ctx = await mountProjects();
  await openLinkForm(ctx);
  // the form: provider, remote path, ai (off), publish (explicit), and the editable project name
  assert.deepEqual(optionValues(byId(ctx.root, 'lk-provider')), ['gl', 'gh']);
  assert.equal(byId(ctx.root, 'lk-ai').checked, false, 'AI transfer is off by default');
  assert.equal(byId(ctx.root, 'lk-publish').value, 'read');
  fillRemote(ctx, { provider: 'gh', remote: 'octo/Hello-World' });
  assert.equal(byId(ctx.root, 'lk-name').value, 'hello-world', 'the project name is suggested from the repository name');
  fillRemote(ctx, { provider: 'gl', remote: 'team/sub/app-two' });
  assert.equal(byId(ctx.root, 'lk-name').value, 'app-two');
  // refused before any proposal (W3f F1b: the name may differ from the repository name, so `_`, `.`,
  // capitals and one letter are no longer refusals; only the path rules and the project name rules are)
  const refuse = (provider, remote, re) => {
    fillRemote(ctx, { provider, remote });
    click(proposeBtn(ctx));
    assert.match(problemText(ctx), re, provider + ' ' + remote);
    assert.equal(posts(ctx, '/api/v1/projects/link/propose').length, 0, remote);
  };
  refuse('gh', 'solo', /경로/);
  refuse('gh', 'a/b/c', /경로/); // github is owner/repo
  refuse('gh', 'octo/repo.git', /경로/);
  refuse('gh', 'octo/../x', /경로/);
  refuse('gh', 'octo/re%2fpo', /경로/);
  refuse('gh', 'octo/저장소', /경로/);
  refuse('gh', 'octo/' + 'a'.repeat(101), /경로/);
  refuse('gl', 'Team/app-two', /경로/);
  refuse('gl', 'team/App-Two', /경로/); // GitLab keeps its lower-case name rule (the broker's GitLab client)
  refuse('gl', 'team/my_repo', /경로/);
  refuse('gl', 'a/b/c/d/e/f', /경로/);
  refuse('gh', '', /경로/);
  for (const ok of ['octo/my_repo', 'octo/Repo.js', 'octo/x', 'octo/9lives']) {
    fillRemote(ctx, { provider: 'gh', remote: ok });
    assert.equal(proposeBtn(ctx).hasAttribute('disabled'), false, ok + ': a repository name with _ . capitals or one letter can be linked');
    assert.ok(P.validName(byId(ctx.root, 'lk-name').value), ok);
  }
  // a good one: nothing is sent before the button
  fillRemote(ctx, { provider: 'gh', remote: 'octo/Hello-World', publish: 'read' });
  click(proposeBtn(ctx));
  await waitSignable(ctx);
  assert.deepEqual(bodyOf(ctx, '/api/v1/projects/link/propose'), {
    action: 'link_project', subject: 'hello-world', fields: { provider: 'gh', remote_path: 'octo/Hello-World', ai_context: false, publish: 'read' },
  }, 'the browser sends neither deploy_key_sha256 nor anything else');
  const f = facts(ctx);
  assert.ok(f.remote_path.includes('octo/Hello-World'));
  assert.ok(f.id.includes('hello-world'));
  assert.ok(f.repo_name.includes('Hello-World'));
  assert.match(f.publish, /읽기/);
  assert.match(f.ai_context, /아니오/);
  assert.ok(f.fingerprint.includes(KEY.fingerprint));
  assert.ok(f.provider_url.includes('https://api.github.com'));
  assert.equal(byData(ctx.root, 'warn', 'key-on-existing').length, 1, 'the key is added to an EXISTING repository: said in the page\'s own words');
  assert.equal(auth.gets.length, 0);
  assert.equal(posts(ctx, '/api/v1/projects/link/apply').length, 0);
  assert.ok(posts(ctx, '/api/v1/projects/link/propose')[0].opts.timeoutMs > 15000, 'the propose reads the broker (up to 15 s)');
  assert.equal(posts(ctx, '/api/v1/projects/link/propose')[0].opts.noRetry429, true);
  const regBefore = ctx.calls.filter((c) => c === '/api/v1/projects/registry').length;
  click(signBtn(ctx));
  await until(() => byData(ctx.root, 'result', 'ok').length === 1, 'linked');
  const applied = bodyOf(ctx, '/api/v1/projects/link/apply');
  assert.deepEqual(applied.fields, { provider: 'gh', remote_path: 'octo/Hello-World', ai_context: false, publish: 'read', deploy_key_sha256: KEY.line_sha256 });
  assert.equal(applied.change, await P.computeChange('link_project', 'hello-world', applied.fields));
  const ao = posts(ctx, '/api/v1/projects/link/apply')[0].opts;
  assert.ok(ao.timeoutMs >= 130000 && ao.noRetry429 === true);
  assert.equal(P.LINK_APPLY_TIMEOUT_MS, ao.timeoutMs);
  assert.ok(text(ctx.root).includes('hello-world'));
  assert.ok(byData(ctx.root, 'clone', 'ok').length === 1, 'the clone result is shown');
  await until(() => ctx.calls.filter((c) => c === '/api/v1/projects/registry').length > regBefore, 'list re-read');
  assert.equal(auth.gets.length, 1);
  // AI on and publish write are said as such; the clone failing offers the signature-less retry
  const c2 = await mountProjects({ 'POST /api/v1/projects/link/apply': () => ({ ...LINK_OK, clone: { status: 'failed', code: 'host_not_pinned' } }) });
  await toLinkConfirm(c2, { provider: 'gh', remote: 'octo/Hello-World', ai: true, publish: 'write' });
  await waitSignable(c2);
  assert.match(facts(c2).ai_context, /예/);
  assert.equal(byData(c2.root, 'emph', 'ai-on').length, 1);
  assert.match(facts(c2).publish, /쓰기/);
  click(signBtn(c2));
  await until(() => byLabel(c2.root, '다시 복제').length === 1, 'clone retry');
  click(byLabel(c2.root, '다시 복제')[0]);
  await until(() => posts(c2, '/api/v1/projects/hello-world/clone').length === 1, 'clone call');
  assert.equal(auth.gets.length, 2, 'the retry needs no signature');
  // a partial link: the repository existed; the notice says do NOT delete it
  const c3 = await mountProjects({ 'POST /api/v1/projects/link/apply': () => { throw apiError(502, 'link_partial', SECRET, { detail: LINK_PARTIAL.error.detail }); } });
  await toLinkConfirm(c3, { provider: 'gh', remote: 'octo/Hello-World', publish: 'read' });
  await waitSignable(c3);
  click(signBtn(c3));
  await until(() => byData(c3.root, 'result', 'error').length === 1, 'link_partial');
  assert.ok(text(c3.root).includes(P.ERROR_TEXT.link_partial));
  assert.match(text(byData(c3.root, 'orphan', 'notice')[0]), /원래 있던 저장소입니다\. 지우지 마세요\. 배포 키만 직접 떼세요/);
  assert.match(text(byData(c3.root, 'orphan', 'notice')[0]), /이 도구는 이 저장소를 지우지 않습니다/, 'fix round 1: says the tool never deletes it');
  assert.ok(!text(c3.root).includes('이 도구가 만든 것'));
  assert.equal(text(byData(c3.root, 'orphan', 'project')[0]).trim(), 'octo/Hello-World');
  assert.ok(!text(c3.root).includes('SERVER-WORDS'));
  assert.equal(posts(c3, '/api/v1/projects/link/apply').length, 1);
});

test('TestAttachRemoteFlow', async () => {
  // docs/58 phase 4: the button is on the project screen, only for a project without a remote; the list has none
  const list = await mountProjectsList();
  assert.equal(byLabel(rowOf(list, 'plain-app'), '저장소 연결').length, 0);
  assert.equal(menuItem(list.root, 'plain-app', '저장소 연결'), undefined, 'not in the row menu any more');
  list.leave();
  for (const id of ['hello-world', 'app-one']) {
    const d = await mountDetail(ctxFor(), id);
    assert.equal(dz(d, 'attach'), undefined, id + ': a linked project has no 저장소 연결 button');
  }
  const ctx = await mountProjects();
  await openAttachForm(ctx, 'plain-app');
  assert.ok(text(byData(ctx.root, 'field', 'subject')[0]).includes('plain-app'), 'the project is fixed, not typed');
  assert.ok(!byId(ctx.root, 'lk-ai'), 'attach does not touch the AI setting: no such control');
  // path rules only: the repository name no longer has to carry the project id (W3f F1b)
  const refuse = (remote, re, provider) => {
    fillRemote(ctx, { provider: provider || 'gh', remote });
    click(proposeBtn(ctx));
    assert.match(problemText(ctx), re, remote);
    assert.equal(posts(ctx, '/api/v1/projects/attach/propose').length, 0, remote);
  };
  refuse('solo', /경로/);
  refuse('a/b/c', /경로/);
  refuse('team/Plain-App', /경로/, 'gl');
  fillRemote(ctx, { provider: 'gh', remote: 'octo/Plain-App', publish: 'write' });
  click(proposeBtn(ctx));
  await waitSignable(ctx);
  assert.deepEqual(bodyOf(ctx, '/api/v1/projects/attach/propose'), {
    action: 'attach_remote', subject: 'plain-app', fields: { provider: 'gh', remote_path: 'octo/Plain-App', publish: 'write' },
  });
  assert.ok(posts(ctx, '/api/v1/projects/attach/propose')[0].opts.timeoutMs > 15000);
  const f = facts(ctx);
  assert.ok(f.remote_path.includes('octo/Plain-App') && f.id.includes('plain-app'));
  assert.ok(!has(f, 'ai_context'));
  assert.equal(byData(ctx.root, 'warn', 'key-on-existing').length, 1);
  click(signBtn(ctx));
  await until(() => byData(ctx.root, 'result', 'ok').length === 1, 'attached');
  const applied = bodyOf(ctx, '/api/v1/projects/attach/apply');
  assert.deepEqual(applied.fields, { provider: 'gh', remote_path: 'octo/Plain-App', publish: 'write', deploy_key_sha256: KEY.line_sha256 });
  assert.ok(posts(ctx, '/api/v1/projects/attach/apply')[0].opts.timeoutMs >= 130000);
  assert.equal(P.ATTACH_APPLY_TIMEOUT_MS, posts(ctx, '/api/v1/projects/attach/apply')[0].opts.timeoutMs);
  // the key could not be moved: the page says so (fixed text), the project is attached
  const k = await mountProjects({ 'POST /api/v1/projects/attach/apply': () => ATTACH_KEY_FAILED });
  await toAttachConfirm(k, 'plain-app', { provider: 'gh', remote: 'octo/Plain-App', publish: 'write' });
  await waitSignable(k);
  click(signBtn(k));
  await until(() => byData(k.root, 'result', 'ok').length === 1, 'attached with key note');
  assert.ok(text(k.root).includes(P.ERROR_TEXT.key_unavailable));
  // the refusals: static remote and already linked, in FIXED texts, at propose and at apply time
  for (const code of ['static_remote_wins', 'already_linked', 'repo_not_found', 'project_unknown']) {
    const atPropose = await mountProjects({ 'POST /api/v1/projects/attach/propose': () => { throw apiError(409, code, SECRET); } });
    await openAttachForm(atPropose, 'plain-app');
    fillRemote(atPropose, { provider: 'gh', remote: 'octo/Plain-App' });
    click(proposeBtn(atPropose));
    await until(() => problemText(atPropose).includes(P.failureText(apiError(409, code), 'github')), code + ' at propose');
    assert.ok(!text(atPropose.root).includes('SERVER-WORDS'));
    assert.equal(byLabel(atPropose.root, '패스키로 승인').length, 0);
    const atApply = await mountProjects({ 'POST /api/v1/projects/attach/apply': () => { throw apiError(409, code, SECRET); } });
    await toAttachConfirm(atApply, 'plain-app', { provider: 'gh', remote: 'octo/Plain-App' });
    await waitSignable(atApply);
    click(signBtn(atApply));
    await until(() => byData(atApply.root, 'result', 'error').length === 1, code + ' at apply');
    assert.ok(text(atApply.root).includes(P.failureText(apiError(409, code), 'github')), code);
    assert.ok(!text(atApply.root).includes('SERVER-WORDS'));
    assert.equal(byLabel(atApply.root, '패스키로 승인').length, 0, 'a refused change is never signed again');
    assert.equal(posts(atApply, '/api/v1/projects/attach/apply').length, 1);
  }
  assert.match(P.ERROR_TEXT.static_remote_wins, /--git-remote-for|서버 설정/);
});

test('TestAllNewErrorCodesFixedTextsW3e', async () => {
  const NEW = ['repo_not_found', 'already_linked', 'project_exists', 'project_unknown', 'static_remote_wins', 'key_expired', 'key_staging_failed',
    'key_unavailable', 'github_refused', 'provider_rate_limited', 'not_supported_for_provider', 'visibility_required', 'visibility_not_allowed', 'link_partial'];
  for (const c of NEW) assert.ok(CODES.includes(c), c + ' is in the generated list');
  assert.ok(CODES.length >= 46);
  for (const code of CODES) {
    assert.ok(has(P.ERROR_TEXT, code), 'no fixed text for ' + code);
    const t = P.ERROR_TEXT[code];
    assert.ok(typeof t === 'string' && t.length > 8 && !t.includes('SERVER'), code);
    assert.equal(P.failureText(apiError(400, code, SECRET)), t, code);
  }
  const texts = CODES.filter((c) => c !== 'broker_error').map((c) => P.ERROR_TEXT[c]);
  assert.equal(new Set(texts).size, texts.length, 'every code has its own sentence');
  // unknown codes fall back to fixed text (status), never to the server's words
  for (const st of [400, 409, 429, 502, 503]) assert.ok(!P.failureText(apiError(st, 'something_new_w3e', SECRET)).includes('SERVER'), String(st));
  // provider-neutral baseline, kind-aware wording where the screen knows the kind
  for (const code of ['provider_unreachable', 'bad_url', 'group_unknown', 'project_name_taken', 'create_partial']) {
    assert.ok(!/GitLab/.test(P.ERROR_TEXT[code]) || /GitHub/.test(P.ERROR_TEXT[code]), code + ': the baseline does not claim GitLab only');
    const g = P.failureText(apiError(502, code, SECRET), 'github');
    assert.ok(/GitHub/.test(g) && !/GitLab/.test(g), code + ' (github): ' + g);
  }
  assert.ok(/GitHub/.test(P.ERROR_TEXT.github_refused) && !/GitLab/.test(P.ERROR_TEXT.github_refused));
  assert.ok(/다시 제안/.test(P.ERROR_TEXT.key_expired), 'key_expired says: propose again');
  assert.ok(/삭제|지우/.test(P.ERROR_TEXT.link_partial) && /배포 키/.test(P.ERROR_TEXT.link_partial));
  // each of the codes, as the real screens show them (apply of create, link and attach)
  const screens = {
    create: async (code) => {
      const c = await mountProjects({ 'POST /api/v1/projects/create/apply': () => { throw apiError(409, code, SECRET); } });
      await toCreateConfirm(c, 'gh', GH_CREATE);
      return c;
    },
    link: async (code) => {
      const c = await mountProjects({ 'POST /api/v1/projects/link/apply': () => { throw apiError(409, code, SECRET); } });
      await toLinkConfirm(c, { provider: 'gh', remote: 'octo/Hello-World' });
      return c;
    },
  };
  for (const code of ['repo_not_found', 'already_linked', 'project_exists', 'static_remote_wins', 'key_expired', 'key_staging_failed', 'key_unavailable',
    'github_refused', 'provider_rate_limited', 'not_supported_for_provider', 'visibility_required', 'visibility_not_allowed']) {
    for (const [name, mk] of Object.entries(screens)) {
      const c = await mk(code);
      await waitSignable(c);
      click(signBtn(c));
      await until(() => byData(c.root, 'result', 'error').length === 1, name + ' ' + code);
      const shown = text(c.root);
      const want = P.failureText(apiError(0, code), 'github'); // both screens use a github provider
      assert.ok(shown.includes(want), name + ' ' + code);
      assert.ok(!shown.includes('SERVER-WORDS'), name + ' ' + code);
      assert.equal(byLabel(c.root, '패스키로 승인').length, 0, name + ' ' + code + ': spent, not signable again');
    }
  }
  // key_expired at propose-time or apply-time: the screen says to propose again and offers a new start, no re-sign
  const keSigned = auth.gets.length;
  const ke = await screens.link('key_expired');
  await waitSignable(ke);
  click(signBtn(ke));
  await until(() => byData(ke.root, 'result', 'error').length === 1, 'key_expired');
  assert.match(text(ke.root), /다시 제안/);
  assert.ok(byLabel(ke.root, '처음으로').length === 1); // docs/58 phase 4: a failed add goes back to the wizard's first step
  assert.equal(auth.gets.length, keSigned + 1, 'one signature, never reused on the stale data');
  // github create: the 502 github_refused shows the github wording; a gateway error without a code is unknown, not a refusal
  const gr = await mountProjects({ 'POST /api/v1/projects/create/apply': () => { throw apiError(502, 'github_refused', SECRET); } });
  await toCreateConfirm(gr, 'gh', GH_CREATE);
  await waitSignable(gr);
  click(signBtn(gr));
  await until(() => byData(gr.root, 'result', 'error').length === 1, 'github_refused');
  assert.ok(text(gr.root).includes(P.ERROR_TEXT.github_refused));
  assert.equal(P.isUnknown(apiError(502, 'github_refused')), false);
  assert.equal(P.isUnknown(apiError(503, 'key_staging_failed')), false);
  assert.equal(P.isUnknown(apiError(502, 'link_partial')), false);
  assert.equal(P.isUnknown(apiError(502, 'some_proxy_thing')), true);
});

test('TestOutcomeUnknownNoAutoRetryW3e', async () => {
  const flows = {
    'link timeout': { path: 'link', err: () => apiError(0, 'timeout', SECRET), mount: async (over) => { const c = await mountProjects(over); await toLinkConfirm(c, { provider: 'gh', remote: 'octo/Hello-World' }); return c; } },
    'link outcome_unknown': { path: 'link', err: () => apiError(504, 'outcome_unknown', SECRET), mount: async (over) => { const c = await mountProjects(over); await toLinkConfirm(c, { provider: 'gh', remote: 'octo/Hello-World' }); return c; } },
    'link gateway 502 without a code': { path: 'link', err: () => apiError(502, '', SECRET), mount: async (over) => { const c = await mountProjects(over); await toLinkConfirm(c, { provider: 'gl', remote: 'team/app-two' }); return c; } },
    'attach network failure': { path: 'attach', err: () => apiError(0, 'network', SECRET), mount: async (over) => { const c = await mountProjects(over); await toAttachConfirm(c, 'plain-app', { provider: 'gh', remote: 'octo/Plain-App' }); return c; } },
    'attach outcome_unknown': { path: 'attach', err: () => apiError(504, 'outcome_unknown', SECRET), mount: async (over) => { const c = await mountProjects(over); await toAttachConfirm(c, 'plain-app', { provider: 'gh', remote: 'octo/Plain-App' }); return c; } },
    'github create timeout': { path: 'create', err: () => apiError(0, 'timeout', SECRET), mount: async (over) => { const c = await mountProjects(over); await toCreateConfirm(c, 'gh', GH_CREATE); return c; } },
    'github create 504 outcome_unknown': { path: 'create', err: () => apiError(504, 'outcome_unknown', SECRET), mount: async (over) => { const c = await mountProjects(over); await toCreateConfirm(c, 'gh', GH_CREATE); return c; } },
  };
  for (const [name, fl] of Object.entries(flows)) {
    const ctx = await fl.mount({ ['POST /api/v1/projects/' + fl.path + '/apply']: () => { throw fl.err(); } });
    await waitSignable(ctx);
    const signedBefore = auth.gets.length;
    const regBefore = ctx.calls.filter((c) => c === '/api/v1/projects/registry').length;
    const provBefore = ctx.calls.filter((c) => c === '/api/v1/providers').length;
    click(signBtn(ctx));
    await until(() => byData(ctx.root, 'result', 'error').length === 1, name);
    assert.ok(text(ctx.root).includes(P.ERROR_TEXT.outcome_unknown), name);
    assert.ok(!text(ctx.root).includes('SERVER-WORDS'), name);
    if (fl.path !== 'create') assert.match(text(ctx.root), /배포 키/, name + ': a deploy key may be attached: check the provider');
    await until(() => ctx.calls.filter((c) => c === '/api/v1/projects/registry').length > regBefore, name + ': registry re-read');
    await until(() => ctx.calls.filter((c) => c === '/api/v1/providers').length > provBefore, name + ': providers re-read');
    await sleep(40);
    assert.equal(posts(ctx, '/api/v1/projects/' + fl.path + '/apply').length, 1, name + ': never retried');
    assert.equal(posts(ctx, '/api/v1/projects/' + fl.path + '/propose').length, 1, name + ': never proposed again');
    assert.equal(auth.gets.length, signedBefore + 1, name + ': never signed again');
    assert.equal(byLabel(ctx.root, '패스키로 승인').length, 0, name);
    assert.equal(byLabel(ctx.root, '다시 복제').length, 0, name);
    assert.ok(!text(ctx.root).includes('변경은 적용되지 않았습니다'), name + ': claims nothing about "not applied"');
  }
  // 429: the page never waits it out or repeats the call
  for (const [path, mk] of Object.entries({
    link: async (over) => { const c = await mountProjects(over); await toLinkConfirm(c, { provider: 'gh', remote: 'octo/Hello-World' }); return c; },
    attach: async (over) => { const c = await mountProjects(over); await toAttachConfirm(c, 'plain-app', { provider: 'gh', remote: 'octo/Plain-App' }); return c; },
  })) {
    const c = await mk({ ['POST /api/v1/projects/' + path + '/apply']: () => { throw apiError(429, 'project_rate_limited', SECRET); } });
    await waitSignable(c);
    click(signBtn(c));
    await until(() => byData(c.root, 'result', 'error').length === 1, '429 ' + path);
    assert.ok(text(c.root).includes(P.ERROR_TEXT.project_rate_limited));
    assert.equal(posts(c, '/api/v1/projects/' + path + '/apply')[0].opts.noRetry429, true);
    await sleep(30);
    assert.equal(posts(c, '/api/v1/projects/' + path + '/apply').length, 1);
  }
  // the GitHub owner list is a provider call: no wait on 429, fixed text, not repeated
  const o = await mountProjects({ '/api/v1/providers/gh/groups': () => { throw apiError(429, 'provider_rate_limited', SECRET); } });
  await openCreateForm(o);
  const sel = byId(o.root, 'cp-provider');
  sel.value = 'gh';
  fire(sel, 'change');
  fire(sel, 'blur');
  await until(() => text(o.root).includes(P.ERROR_TEXT.provider_rate_limited), 'owner 429');
  assert.equal(o.calls.filter((c) => c === '/api/v1/providers/gh/groups').length, 1);
  // double submit: the second click on the sign button signs nothing more
  const d = await mountProjects();
  await toLinkConfirm(d, { provider: 'gh', remote: 'octo/Hello-World' });
  await waitSignable(d);
  const dSigned = auth.gets.length;
  const sb = signBtn(d);
  click(sb);
  click(sb);
  click(sb);
  await until(() => byData(d.root, 'result', 'ok').length === 1, 'once');
  assert.equal(auth.gets.length, dSigned + 1);
  assert.equal(posts(d, '/api/v1/projects/link/apply').length, 1);
});

test('TestChangeVectorsMatchGoW3e', async () => {
  assert.ok(VEC.good.length >= 6 && VEC.refused.length >= 15 && VEC.messages.length === VEC.good.length);
  // docs/59: set_provider vectors written before web_url are checked with web_url "" filled in (weburl-pad.js)
  const pad = webUrlPad(VEC.good);
  for (const c of VEC.good) {
    const fields = pad.fill(c.action, c.fields);
    const canonical = P.canonicalChange(c.action, c.subject, fields);
    assert.equal(pad.strip(c.action, c.fields, canonical), c.canonical, c.name);
    assert.equal(await P.computeChange(c.action, c.subject, fields), createHash('sha256').update(canonical).digest('hex'), c.name);
    if (pad.padded(c.action, c.fields)) assert.throws(() => P.canonicalChange(c.action, c.subject, c.fields), { name: 'ChangeError' }, c.name + ': the older shape is refused');
    else assert.equal(await P.computeChange(c.action, c.subject, c.fields), c.change, c.name);
    const rev = {};
    for (const k of Object.keys(fields).reverse()) rev[k] = fields[k];
    assert.equal(P.canonicalChange(c.action, c.subject, rev), canonical, c.name + ' (reversed)');
    assert.equal(createHash('sha256').update(c.canonical).digest('hex'), c.change, c.name);
  }
  for (const r of VEC.refused) {
    await assert.rejects(async () => P.computeChange(r.action, r.subject, r.fields), { name: 'ChangeError' }, r.name);
    await assert.rejects(async () => P.computeChange(r.action, r.subject, pad.fill(r.action, r.fields)), { name: 'ChangeError' }, r.name + ' (filled in)');
  }
  // visibility is optional exactly where Go says: with or without it, no other field may be added
  const cp = VEC.good.find((c) => c.name === 'create_project private');
  const { visibility, ...without } = cp.fields;
  assert.equal(visibility, 'private');
  assert.doesNotThrow(() => P.canonicalChange('create_project', 'hello', without));
  assert.throws(() => P.canonicalChange('create_project', 'hello', { ...cp.fields, extra: 'x' }), { name: 'ChangeError' });
  assert.throws(() => P.canonicalChange('create_project', 'hello', { ...cp.fields, visibility: undefined }), { name: 'ChangeError' });
  assert.throws(() => P.canonicalChange('link_project', 'hello', { ...VEC.good.find((c) => c.name === 'link_project github').fields, remote_path: 'octo/a\ud800b' }), { name: 'ChangeError' });
  assert.deepEqual(P.OPTIONAL_CREATE_FIELDS, ['visibility']);
  // golden messages: the browser's message check accepts exactly Go's text for each action, including the two new ones
  for (const m of VEC.messages) {
    assert.equal(createHash('sha256').update(m.text).digest('hex'), m.digest, m.name);
    assert.deepEqual(wa.checkRegistryMessage(m.text), { action: m.action, subject: m.subject, change: m.change, request: m.request, issued: m.issued }, m.name);
  }
  assert.ok(VEC.messages.some((m) => m.action === 'link_project') && VEC.messages.some((m) => m.action === 'attach_remote'));
  // the preview helper of these tests is Go's text
  for (const c of VEC.good) {
    assert.deepEqual(previewFor(c.action, c.subject, c.fields, KEY.fingerprint), VEC.previews[c.name], c.name);
  }
  // the page's own constants are the lines Go says
  const pubPrev = VEC.previews['create_project public'];
  const privPrev = VEC.previews['create_project private'];
  assert.ok(pubPrev.includes(P.PREVIEW_VIS_PUBLIC) && !pubPrev.includes(P.PREVIEW_VIS_PRIVATE));
  assert.ok(privPrev.includes(P.PREVIEW_VIS_PRIVATE) && !privPrev.includes(P.PREVIEW_VIS_PUBLIC));
  assert.ok(VEC.previews.attach_remote.includes(P.PREVIEW_KEY_WARN) && VEC.previews['link_project github'].includes(P.PREVIEW_KEY_WARN));
  // deploy keys: the hash of the line's text, the fingerprint of its blob
  for (const k of VEC.deploy_keys) {
    assert.equal(await P.deployKeyHash(k.line), k.line_sha256, k.name);
    assert.equal(await P.sshFingerprint(k.line), k.fingerprint, k.name);
    assert.match(k.line, P.DEPLOY_KEY_RE);
  }
  // the name rules agree with registrymsg on every vector
  const agree = (fn, set, what) => {
    assert.ok(set.length >= 5 && set.some((v) => v.ok) && set.some((v) => !v.ok), what);
    for (const v of set) assert.equal(fn(v.value), v.ok, what + ': ' + JSON.stringify(v.value));
  };
  agree(P.validGitHubOwner, VEC.github_owners, 'github owner');
  agree(P.validGitHubRepoName, VEC.github_repos, 'github repo');
  agree(P.validRemotePath, VEC.remote_paths, 'remote path');
  agree((s) => P.validRemotePathForKind('github', s), VEC.remote_paths_github, 'remote path (github)');
  agree((s) => P.validRemotePathForKind('gitlab', s), VEC.remote_paths_gitlab, 'remote path (gitlab)');
  agree((s) => P.validOwnerForKind('github', s), VEC.owner_github, 'owner (github)');
  agree((s) => P.validOwnerForKind('gitlab', s), VEC.owner_gitlab, 'owner (gitlab)');
  // and the W3c vectors still hold (GitLab is unchanged)
  const w3cPad = webUrlPad(W3C.change);
  for (const c of W3C.change) {
    const fields = w3cPad.fill(c.action, c.fields);
    assert.equal(w3cPad.strip(c.action, c.fields, P.canonicalChange(c.action, c.subject, fields)), c.canonical, c.name);
  }
  for (const r of W3C.refused.filter((x) => x.action !== 'set_provider' || x.name !== 'provider kind github')) {
    await assert.rejects(async () => P.computeChange(r.action, r.subject, w3cPad.fill(r.action, r.fields)), { name: 'ChangeError' }, r.name);
  }
});

test('TestNoPasswordLikeMarkupW3e', async () => {
  // no secret input anywhere in the new screens: no password type, no masking, no credential autocomplete
  const dir = new URL('../static/', import.meta.url);
  const walk = (u) => readdirSync(u, { withFileTypes: true }).flatMap((d) => (d.isDirectory() ? walk(new URL(d.name + '/', u)) : [new URL(d.name, u)]));
  for (const f of walk(dir)) {
    if (!/\.(js|css|html)$/.test(f.pathname)) continue;
    const t = readFileSync(f, 'utf8');
    assert.ok(!/text-?security/i.test(t) && !/type\s*[:=]\s*['"`]?password/i.test(t) && !/autocomplete['"]?\s*[:=]\s*['"](?:new-password|current-password|username)/i.test(t), f.pathname);
  }
  // the static bans cover the code the E5 flows live in
  for (const name of ['views/providers.js', 'views/projects.js', 'webauthn.js']) {
    const c = src(name);
    for (const bad of ['localStorage', 'sessionStorage', 'indexedDB', 'document.cookie', 'caches.', 'history.pushState', 'history.replaceState', 'navigator.storage', 'ctx.navigate',
      'navigate(', 'location.hash', 'confirm(', 'alert(', 'innerHTML', 'outerHTML', 'insertAdjacentHTML', 'Date.now', 'new Date', 'eval(', 'new Function', 'document.write']) {
      assert.ok(!c.includes(bad), name + ' uses ' + bad);
    }
    assert.ok(!/\.setAttribute\(/.test(c), name + ': attributes go through el()');
  }
  // the new inputs are plain, named text fields
  const pj = src('views/projects.js');
  assert.ok(/id: 'lk-remote'[^}]*autocomplete: 'off'/.test(pj), 'the remote path input is plain text');
  // hostile server text on the new screens never reaches an attribute and never becomes an element
  const evil = SECRET + '‮\u0000';
  const hostileReg = { ...REG_E, projects: [...REG_E.projects, { id: 'ev', path: '/home/orch/repos/ev', kind: 'registered', ai_context: false, provider: null, gitlab: null, auto_merge: { enabled: false }, cloned: true }],
    orphans: [...REG_E.orphans, { provider: 'gh', project: 'octo/' + evil, project_id: null, step: 'protect', at: '2026-11-12T12:00:00Z', origin: 'created' }, { provider: 'gh', project: 'octo/ok', project_id: null, step: 'protect', at: '2026-11-12T12:00:00Z', origin: 'bogus' }] };
  const over = {
    '/api/v1/projects/registry': hostileReg,
    '/api/v1/providers/gh/groups': { groups: [{ path: evil, name: evil, kind: 'user' }, { path: 'fine', name: evil, kind: 'org' }], truncated: true },
    'POST /api/v1/projects/link/apply': () => { throw apiError(502, 'link_partial', evil, { detail: { ...LINK_PARTIAL.error.detail, project: 'octo/<img src=x onerror=alert(1)>' }, ...{} }); },
  };
  // docs/58 phase 4: the orphan block is on the list; the create and link forms are on the add wizard (same routes)
  let ctx = await mountProjectsList(over);
  const scan = () => {
    assert.equal(findAll(ctx.root, (e) => ['IMG', 'SCRIPT', 'IFRAME', 'B'].includes(e.tagName) && text(e).includes('<')).length, 0);
    for (const e of findAll(ctx.root, () => true)) {
      for (const [k, v] of e.attrs) {
        assert.ok(!/onerror|javascript:|<img|SERVER-WORDS|<script/.test(k + '=' + v), 'attribute ' + k + ' carries server text: ' + v);
        assert.ok(!k.startsWith('on'), k);
      }
    }
  };
  scan();
  assert.ok(!text(ctx.root).includes('SERVER-WORDS'), 'a row whose path is hostile is dropped, not shown');
  // a row with an unknown origin is NOT dropped: it is shown with the fixed "origin unknown" sentence
  const okRow = findAll(byData(ctx.root, 'orphans', 'list')[0], (e) => e.tagName === 'LI' && text(e).includes('octo/ok'))[0];
  assert.ok(okRow, 'unknown origin: row kept');
  assert.ok(text(okRow).includes(P.ORPHAN_UNKNOWN_NOTICE) && !/직접 지우세요/.test(text(okRow)));
  ctx.leave();
  ctx = await mountProjects(over);
  await openCreateForm(ctx);
  await pickProvider(ctx, 'gh');
  assert.deepEqual(optionValues(byId(ctx.root, 'cp-group')), ['', 'fine']);
  scan();
  click(byLabel(ctx.root, '취소')[0]);
  await until(() => byData(ctx.root, 'source').length === 3, 'the first step');
  await toLinkConfirm(ctx, { provider: 'gh', remote: 'octo/Hello-World' });
  await waitSignable(ctx);
  click(signBtn(ctx));
  await until(() => byData(ctx.root, 'result', 'error').length === 1, 'result');
  scan();
  assert.ok(!text(ctx.root).includes('<img'), 'an invalid detail is not displayed');
  assert.ok(text(ctx.root).includes('octo/Hello-World'), 'the page falls back to what it sent itself');
  assert.equal(findHostile(text(byData(ctx.root, 'orphan', 'project')[0])), null);
});

// ---- the rest of the E5 contract ----------------------------------------------------

test('TestOrphanOriginsRenderDifferentlyW3e', async () => {
  const ctx = await mountProjectsList();
  const box = byData(ctx.root, 'orphans', 'list')[0];
  assert.ok(box, 'the orphan block');
  const items = findAll(box, (e) => e.tagName === 'LI');
  assert.equal(items.length, 2);
  const created = items.find((li) => text(li).includes('SampleUser/half-made'));
  const linked = items.find((li) => text(li).includes('octo/Existing-Repo'));
  assert.match(text(created), /이 도구가 만든 것/);
  assert.match(text(created), /GitHub에서 직접 지우세요/);
  assert.ok(!/지우지 마세요/.test(text(created)));
  assert.match(text(linked), /원래 있던 저장소입니다\. 지우지 마세요\. 배포 키만 직접 떼세요/);
  assert.ok(!/직접 지우세요/.test(text(linked)), 'a linked repository is never described as something to delete');
  // the create_partial screen of a github create: created wording, steps in github words
  const c = await mountProjects({ 'POST /api/v1/projects/create/apply': () => { throw apiError(502, 'create_partial', SECRET, { detail: CREATE_GH_PARTIAL.error.detail }); } });
  await toCreateConfirm(c, 'gh', GH_CREATE);
  await waitSignable(c);
  click(signBtn(c));
  await until(() => byData(c.root, 'result', 'error').length === 1, 'create_partial');
  assert.match(text(byData(c.root, 'orphan', 'notice')[0]), /이 도구가 만든 것: GitHub에서 직접 지우세요/);
  assert.ok(text(c.root).includes('SampleUser/hello'));
  assert.ok(text(c.root).includes(P.failureText(apiError(502, 'create_partial'), 'github')));
  // an origin that is not one of the two falls back to what this page sent, never to a guess
  const bad = await mountProjects({ 'POST /api/v1/projects/create/apply': () => { throw apiError(502, 'create_partial', SECRET, { detail: { ...CREATE_GH_PARTIAL.error.detail, origin: 'bogus' } }); } });
  await toCreateConfirm(bad, 'gh', GH_CREATE);
  await waitSignable(bad);
  click(signBtn(bad));
  await until(() => byData(bad.root, 'result', 'error').length === 1, 'bad origin');
  assert.equal(byData(bad.root, 'orphan', 'invalid').length, 1);
  // a GitLab created partial still says "GitLab에서 직접"
  const gl = await mountProjects({ 'POST /api/v1/projects/create/apply': () => { throw apiError(502, 'create_partial', SECRET, { detail: fx('project-create-partial.json').error.detail }); } });
  await toCreateConfirm(gl, 'gl', GL_CREATE);
  await waitSignable(gl);
  click(signBtn(gl));
  await until(() => byData(gl.root, 'result', 'error').length === 1, 'gitlab partial');
  assert.ok(text(gl.root).includes('GitLab에서 직접'));
});

test('TestRealApiLayerKeepsLinkPartialDetailW3e', async () => {
  // found by the visual check: the fake ctx of the tests bypasses api.js, which dropped the detail of link_partial
  const api = await import('../static/api.js');
  try {
    api.configure({ fetch: async () => new Response(JSON.stringify({ error: { code: 'link_partial', message: 'm', detail: LINK_PARTIAL.error.detail, secret: 'x' } }), { status: 502 }) });
    await assert.rejects(() => api.post('/api/v1/projects/link/apply', {}), (e) => e.code === 'link_partial' && e.detail && e.detail.origin === 'linked' && e.secret === undefined);
    api.configure({ fetch: async () => new Response(JSON.stringify({ error: { code: 'already_linked', message: 'm', detail: { project: 'a/b' } } }), { status: 409 }) });
    await assert.rejects(() => api.post('/api/v1/projects/link/apply', {}), (e) => e.code === 'already_linked' && e.detail === undefined);
  } finally {
    api.configure();
  }
});

test('TestTimeoutsAndConstantsW3e', async () => {
  assert.ok(P.CREATE_APPLY_TIMEOUT_MS >= 130000 && P.LINK_APPLY_TIMEOUT_MS >= 130000 && P.ATTACH_APPLY_TIMEOUT_MS >= 130000);
  assert.ok(P.LINK_PROPOSE_TIMEOUT_MS > 15000);
  const ctx = await mountProjects();
  await toCreateConfirm(ctx, 'gh', GH_CREATE);
  await waitSignable(ctx);
  click(signBtn(ctx));
  await until(() => posts(ctx, '/api/v1/projects/create/apply').length === 1, 'apply');
  assert.ok(posts(ctx, '/api/v1/projects/create/apply')[0].opts.timeoutMs >= 130000);
  assert.equal(posts(ctx, '/api/v1/projects/create/propose')[0].opts.noRetry429, true);
  assert.equal(posts(ctx, '/api/v1/projects/create/apply')[0].opts.noRetry429, true);
  assert.deepEqual(P.PROVIDER_KINDS, ['gitlab', 'github']);
  assert.deepEqual(P.VISIBILITIES, ['public', 'private']);
  assert.equal(P.ACTION_LINK_PROJECT, 'link_project');
  assert.equal(P.ACTION_ATTACH_REMOTE, 'attach_remote');
  assert.equal(P.MAX_REMOTE_SEGMENTS, 5);
  assert.equal(P.MAX_REMOTE_SEGMENT_LEN, 100);
  assert.equal(P.MAX_REMOTE_PATH_LEN, 255);
  // the page's own flow never touches the clock or the storage; the only address it writes is the new project's
  // (docs/58 phase 4: a finished add opens the project), once the create is done
  await until(() => ctx.nav.length === 1, 'the new project opens');
  assert.deepEqual(ctx.nav, ['#/projects/hello-gh?added=1']);
});

test('TestGitHubOwnerWithUppercaseAndPublishDefaultsW3e', async () => {
  // a real personal account has capitals: the owner select, the signed field and the project path accept it
  const ctx = await mountProjects();
  await toCreateConfirm(ctx, 'gh', { ...GH_CREATE, group: 'SampleUser' });
  await waitSignable(ctx);
  assert.equal(bodyOf(ctx, '/api/v1/projects/create/propose').fields.group_path, 'SampleUser');
  click(signBtn(ctx));
  await until(() => byData(ctx.root, 'result', 'ok').length === 1, 'created');
  assert.ok(byData(ctx.root, 'clone', 'ok').length === 1 || text(ctx.root).includes('복제'));
  assert.equal(P.validRemotePath('SampleUser/hello'), true);
});
const gone = () => {};
void gone;

// ---- fix round 1 (E5 review) ----------------------------------------------------------

test('TestNoFalseCloneSuccessWhileTheListIsReReadW3e', async () => {
  for (const kind of ['link', 'create']) {
    let release;
    const gate = new Promise((r) => { release = r; });
    let reads = 0;
    const over = {
      '/api/v1/projects/registry': async () => { reads++; if (reads > 1) await gate; return REG_E; },
      'POST /api/v1/projects/link/apply': () => ({ ...LINK_OK, clone: { status: 'failed', code: 'host_not_pinned' } }),
      'POST /api/v1/projects/create/apply': () => ({ ...CREATE_GH_OK, clone: { status: 'failed', code: 'host_not_pinned' } }),
    };
    const c = await mountProjects(over);
    if (kind === 'link') await toLinkConfirm(c, { provider: 'gh', remote: 'octo/Hello-World' });
    else await toCreateConfirm(c, 'gh', GH_CREATE);
    await waitSignable(c);
    click(signBtn(c));
    await until(() => byData(c.root, 'result', 'ok').length === 1, kind + ' result');
    assert.ok(reads >= 2 && posts(c, '/api/v1/projects/' + kind + '/apply').length === 1);
    // the re-read is still pending: the screen must already say what the server answered, never "복제했습니다"
    assert.ok(!text(c.root).includes('이 서버에 복제했습니다'), kind + ': no false clone success while the re-read is pending');
    assert.ok(text(c.root).includes(P.CLONE_TEXT.host_not_pinned) || byData(c.root, 'clone', 'failed').length === 1, kind + ': the real answer');
    release();
    await c.settle();
  }
  // attach: the key note is there at once
  let release2;
  const gate2 = new Promise((r) => { release2 = r; });
  let n = 0;
  const a = await mountProjects({ '/api/v1/projects/registry': async () => { n++; if (n > 1) await gate2; return REG_E; }, 'POST /api/v1/projects/attach/apply': () => ATTACH_KEY_FAILED });
  await toAttachConfirm(a, 'plain-app', { provider: 'gh', remote: 'octo/Plain-App' });
  await waitSignable(a);
  click(signBtn(a));
  await until(() => byData(a.root, 'result', 'ok').length === 1, 'attach result');
  assert.equal(byData(a.root, 'note', 'key').length, 1, 'the key-failed note is shown before the re-read ends');
  release2();
  await a.settle();
  // a result whose clone block is missing is not "cloned" either
  const m = await mountProjects({ 'POST /api/v1/projects/link/apply': () => ({ project: LINK_OK.project }) });
  await toLinkConfirm(m, { provider: 'gh', remote: 'octo/Hello-World' });
  await waitSignable(m);
  click(signBtn(m));
  await until(() => byData(m.root, 'result', 'ok').length === 1, 'no clone block');
  assert.ok(!text(m.root).includes('이 서버에 복제했습니다'));
});

test('TestOrphanOriginSafeDefaultsW3e', async () => {
  // link/attach result screens always use the "linked" wording, whatever origin the server names
  for (const origin of ['created', 'bogus', undefined]) {
    const detail = { ...LINK_PARTIAL.error.detail };
    if (origin === undefined) delete detail.origin; else detail.origin = origin;
    const c = await mountProjects({ 'POST /api/v1/projects/link/apply': () => { throw apiError(502, 'link_partial', SECRET, { detail }); } });
    await toLinkConfirm(c, { provider: 'gh', remote: 'octo/Hello-World' });
    await waitSignable(c);
    click(signBtn(c));
    await until(() => byData(c.root, 'result', 'error').length === 1, String(origin));
    const notice = text(byData(c.root, 'orphan', 'notice')[0]);
    assert.match(notice, /원래 있던 저장소입니다\. 지우지 마세요/, String(origin));
    assert.ok(!/직접 지우세요/.test(notice), String(origin));
  }
  // list rows: missing or unknown origin is kept and says "unknown"; only an explicit `created` says delete by hand
  const rows = [
    { provider: 'gh', project: 'octo/no-origin', project_id: null, step: 'protect', at: '2026-11-12T12:00:00Z' },
    { provider: 'gh', project: 'octo/odd-origin', project_id: null, step: 'protect', at: '2026-11-12T12:00:00Z', origin: 'weird' },
    { provider: 'gh', project: 'octo/made-here', project_id: null, step: 'protect', at: '2026-11-12T12:00:00Z', origin: 'created' },
  ];
  const ctx = await mountProjectsList({ '/api/v1/projects/registry': { ...REG_E, orphans: rows } });
  const li = (n) => findAll(byData(ctx.root, 'orphans', 'list')[0], (e) => e.tagName === 'LI' && text(e).includes(n))[0];
  for (const n of ['octo/no-origin', 'octo/odd-origin']) {
    assert.ok(li(n), n + ' is kept');
    assert.ok(text(li(n)).includes('출처 불명: 지우기 전에 확인하세요 — 이 도구는 제공자에서 아무것도 지우지 않습니다'), n);
    assert.ok(!/직접 지우세요/.test(text(li(n))), n);
  }
  assert.match(text(li('octo/made-here')), /GitHub에서 직접 지우세요/);
});

test('TestFormHintsAndAccessibilityW3e', async () => {
  const ctx = await mountProjects();
  await openCreateForm(ctx);
  await pickProvider(ctx, 'gh');
  const btn = proposeBtn(ctx);
  assert.ok(btn.hasAttribute('disabled'));
  const id = btn.getAttribute('aria-describedby');
  assert.ok(id, 'the disabled button points at the reason');
  const hint = findAll(ctx.root, (e) => e.getAttribute('id') === id)[0];
  assert.ok(hint && /공개|비공개/.test(text(hint)), 'the hint says why');
  fillCreate(ctx, { visibility: 'public' });
  assert.ok(!proposeBtn(ctx).hasAttribute('aria-describedby'), 'enabled: no pointer needed');
  // 100-character names cannot widen the page: the css lets the project name field and the hints wrap anywhere
  const css = src('style.css');
  assert.match(css, /\.field[^{]*\{[^}]*overflow-wrap:\s*anywhere/, 'field content wraps');
  const long = 'a' + 'b'.repeat(99);
  const l = await mountProjects();
  await openLinkForm(l);
  fillRemote(l, { provider: 'gh', remote: 'octo/' + long });
  assert.equal(byId(l.root, 'lk-name').value.length, 40, 'a 100-character repository name suggests a 40-character project name');
  assert.ok(P.validName(byId(l.root, 'lk-name').value));
});

test('TestPartialAndUnknownShowIntendedVisibilityW3e', async () => {
  const cases = [
    ['public', 'partial', () => { throw apiError(502, 'create_partial', SECRET, { detail: CREATE_GH_PARTIAL.error.detail }); }],
    ['public', 'unknown', () => { throw apiError(504, 'outcome_unknown', SECRET); }],
    ['private', 'partial', () => { throw apiError(502, 'create_partial', SECRET, { detail: CREATE_GH_PARTIAL.error.detail }); }],
    ['private', 'unknown', () => { throw apiError(0, 'timeout', SECRET); }],
  ];
  for (const [vis, what, fn] of cases) {
    const c = await mountProjects({ 'POST /api/v1/projects/create/apply': fn });
    await toCreateConfirm(c, 'gh', { ...GH_CREATE, visibility: vis });
    await waitSignable(c);
    click(signBtn(c));
    await until(() => byData(c.root, 'result', 'error').length === 1, vis + what);
    const v = byData(c.root, 'field', 'visibility')[0];
    assert.ok(v, vis + ' ' + what + ': visibility is shown');
    if (vis === 'public') assert.match(text(v), /공개로 만들려던 저장소가 이미 만들어졌을 수 있습니다/);
    else assert.match(text(v), /비공개로 만들려던/);
    assert.equal(findAll(v, (e) => e.tagName === 'IMG').length, 0);
  }
  // gitlab: no visibility line
  const g = await mountProjects({ 'POST /api/v1/projects/create/apply': () => { throw apiError(504, 'outcome_unknown', SECRET); } });
  await toCreateConfirm(g, 'gl', GL_CREATE);
  await waitSignable(g);
  click(signBtn(g));
  await until(() => byData(g.root, 'result', 'error').length === 1, 'gl');
  assert.equal(byData(g.root, 'field', 'visibility').length, 0);
});

test('TestWordingFixesW3e', async () => {
  // a failed token-list read says so; it does not tell the person to register a token
  const ctx = await mountProviders({ '/api/v1/settings/tokens': () => { throw apiError(503, 'tokens_unavailable', SECRET); } });
  await openProviderForm(ctx);
  const hint = text(byId(ctx.root, 'pv-token').parentNode);
  assert.match(hint, /읽지 못했/);
  assert.ok(!/먼저 등록/.test(hint));
  fillProvider(ctx, { id: 'gh9', base: 'https://api.github.com', ssh: 'ssh://git@github.com' });
  click(proposeBtn(ctx));
  assert.match(problemText(ctx), /읽지 못/);
  assert.ok(!/먼저 등록/.test(problemText(ctx)));
  // with a readable list and no usable token the old advice stays
  const none = await mountProviders({ '/api/v1/settings/tokens': { warn_days: 14, tokens: [] } });
  await openProviderForm(none);
  assert.match(text(byId(none.root, 'pv-token').parentNode), /먼저 등록/);
});

// ---- E6 adversarial additions (names say the property) ----------------------------------

test('TestAdversarialApplySendsOnlyWhatWasConfirmedW3e', async () => {
  const cases = {
    create: { path: 'create', go: async () => { const c = await mountProjects(); await toCreateConfirm(c, 'gh', { ...GH_CREATE, name: 'hello-gh', visibility: 'public' }); return c; } },
    link: { path: 'link', go: async () => { const c = await mountProjects(); await toLinkConfirm(c, { provider: 'gh', remote: 'octo/Hello-World', ai: false, publish: 'read' }); return c; } },
    attach: { path: 'attach', go: async () => { const c = await mountProjects(); await toAttachConfirm(c, 'plain-app', { provider: 'gh', remote: 'octo/Plain-App', publish: 'write' }); return c; } },
  };
  for (const [kind, c] of Object.entries(cases)) {
    const ctx = await c.go();
    await waitSignable(ctx);
    const prop = await proposeFor(bodyOf(ctx, '/api/v1/projects/' + c.path + '/propose'));
    click(signBtn(ctx));
    await until(() => posts(ctx, '/api/v1/projects/' + c.path + '/apply').length === 1, kind + ' apply');
    const sent = posts(ctx, '/api/v1/projects/' + c.path + '/apply')[0].body;
    assert.deepEqual(Object.keys(sent).sort(), ['action', 'change', 'fields', 'issued', 'request', 'signature', 'subject'], kind + ': no key beyond the signed ones');
    assert.deepEqual(sent.fields, prop.fields, kind + ': the fields on the wire are the ones that were confirmed');
    assert.equal(sent.fields.deploy_key_sha256, KEY.line_sha256, kind);
    assert.equal(sent.change, await P.computeChange(sent.action, sent.subject, sent.fields), kind + ': the change is the browser\'s own');
    assert.ok(!JSON.stringify(sent).includes('PRIVATE'), kind);
    if (kind === 'create') assert.equal(sent.fields.visibility, 'public');
  }
});

test('TestAdversarialServerCannotAddOrDropFieldsW3e', async () => {
  // a GitLab proposal that carries visibility, an owner the user did not choose, or no publish: refused, nothing signable
  const mutations = {
    'visibility added to a gitlab proposal': (f) => ({ ...f, visibility: 'public' }),
    'extra field added': (f) => ({ ...f, owner: 'victim' }),
    'publish dropped': (f) => { const g = { ...f }; delete g.publish; return g; },
    'group switched': (f) => ({ ...f, group_path: 'other/group' }),
  };
  for (const [name, mut] of Object.entries(mutations)) {
    const ctx = await mountProjects({ 'POST /api/v1/projects/create/propose': async (b) => retarget(b, mut) });
    await toCreateConfirm(ctx, 'gl', GL_CREATE);
    // either the mismatch warning or the form's own refusal; never a sign button
    const refused = byData(ctx.root, 'warn', 'mismatch').length === 1 || byData(ctx.root, 'problem', 'form').some((e) => text(e) !== '');
    assert.ok(refused, name + ': refused visibly');
    assert.equal(byLabel(ctx.root, '패스키로 승인').length, 0, name);
    assert.equal(auth.gets.length, 0, name);
    assert.equal(posts(ctx, '/api/v1/projects/create/apply').length, 0, name);
  }
  // github: a dropped or switched visibility, a switched owner
  for (const [name, mut] of Object.entries({
    'visibility dropped': (f) => { const g = { ...f }; delete g.visibility; return g; },
    'visibility private for a public choice': (f) => ({ ...f, visibility: 'private' }),
    'visibility internal': (f) => ({ ...f, visibility: 'internal' }),
    'owner switched': (f) => ({ ...f, group_path: 'acme-org' }),
  })) {
    const ctx = await mountProjects({ 'POST /api/v1/projects/create/propose': async (b) => retarget(b, mut) });
    await toCreateConfirm(ctx, 'gh', { ...GH_CREATE, visibility: 'public' });
    const refused = byData(ctx.root, 'warn', 'mismatch').length === 1 || byData(ctx.root, 'problem', 'form').some((e) => text(e) !== '');
    assert.ok(refused, name + ': refused visibly');
    assert.equal(byLabel(ctx.root, '패스키로 승인').length, 0, name);
    assert.equal(auth.gets.length, 0, name);
  }
});

test('TestAdversarialOrphanWithUnknownOriginNeverDroppedNorCalledCreatedW3e', async () => {
  const base = { provider: 'gh', project: 'octo/odd', project_id: null, step: 'protect', at: '2026-11-12T12:00:00Z' };
  for (const [name, origin] of Object.entries({ null: null, empty: '', number: 7, markup: '<b>created</b>', upper: 'CREATED', object: { a: 1 } })) {
    const ctx = await mountProjectsList({ '/api/v1/projects/registry': { ...REG_E, orphans: [{ ...base, origin }] } });
    const li = findAll(byData(ctx.root, 'orphans', 'list')[0], (e) => e.tagName === 'LI' && text(e).includes('octo/odd'))[0];
    assert.ok(li, name + ': kept');
    assert.ok(text(li).includes('출처 불명'), name + ': says unknown');
    assert.ok(!/직접 지우세요/.test(text(li)), name + ': never tells the person to delete');
  }
});

test('TestAttachWriteWarnsThatLocalHistoryMayBePushedW3e', async () => {
  const WARN = '[중요] 게시 권한이 쓰기입니다: 이 프로젝트의 로컬 저장소 기록(커밋 이력)이 이 원격으로 올라갈 수 있습니다. 원격이 공개 저장소라면 누구나 그 기록을 읽을 수 있습니다';
  assert.equal(P.PREVIEW_ATTACH_PUSH_WARN, WARN);
  const mount = async (publish, over) => {
    const c = await mountProjects(over);
    await toAttachConfirm(c, 'plain-app', { provider: 'gh', remote: 'octo/Plain-App', publish });
    return c;
  };
  // write: the warning is on the screen (the server's own preview carries it exactly once) and signable
  const w = await mount('write');
  await waitSignable(w);
  assert.equal(text(w.root).split(WARN).length - 1, 1, 'shown once');
  // read: no warning, signable
  const r = await mount('read');
  await waitSignable(r);
  assert.ok(!text(r.root).includes(WARN));
  // write but the server leaves the warning out, or says it twice, or says it for a read: no signature
  const drop = async (b) => { const q = await proposeFor(b); return { ...q, preview: q.preview.filter((x) => x !== WARN) }; };
  const twice = async (b) => { const q = await proposeFor(b); return { ...q, preview: [...q.preview, WARN] }; };
  for (const [name, fn] of Object.entries({ drop, twice })) {
    const c = await mount('write', { 'POST /api/v1/projects/attach/propose': fn });
    assert.equal(byData(c.root, 'warn', 'mismatch').length, 1, name);
    assert.equal(byLabel(c.root, '패스키로 승인').length, 0, name);
  }
  const forRead = async (b) => { const q = await proposeFor(b); return { ...q, preview: [q.preview[0], q.preview[1], q.preview[2], WARN, ...q.preview.slice(3)] }; };
  const c3 = await mount('read', { 'POST /api/v1/projects/attach/propose': forRead });
  assert.equal(byData(c3.root, 'warn', 'mismatch').length, 1, 'warning for a read');
  assert.equal(byLabel(c3.root, '패스키로 승인').length, 0);
  // a link never carries it
  const l = await mountProjects();
  await toLinkConfirm(l, { provider: 'gh', remote: 'octo/Hello-World', publish: 'write' });
  await waitSignable(l);
  assert.ok(!text(l.root).includes(WARN));
});

// ---- W3f F1b: the project name is the person's, independent of the repository name ----------------

const setName = (ctx, v) => { byId(ctx.root, 'lk-name').value = v; fire(byId(ctx.root, 'lk-name'), 'input'); };
const isDisabled = (b) => b.hasAttribute('disabled');

test('TestSuggestProjectNameVectors', () => {
  const NAMES = fx('w3f-names.json').suggestions;
  assert.ok(NAMES.length >= 30);
  for (const v of NAMES) assert.equal(PR.suggestProjectName(v.repo), v.name, JSON.stringify(v.repo));
  // the cases the plan names, written out (the Go file is the authority; these keep the file honest)
  for (const [repo, name] of [['sulee_portfolio', 'sulee-portfolio'], ['Repo.js', 'repo-js'], ['9lives', 'p-9lives'], ['a', 'a-x'], ['9', 'p-9'], ['...', 'project'],
    ['a'.repeat(60), 'a'.repeat(40)], ['a'.repeat(39) + '_b', 'a'.repeat(39)]]) {
    assert.ok(NAMES.some((v) => v.repo === repo && v.name === name), repo.slice(0, 20) + ' is a Go vector');
    assert.equal(PR.suggestProjectName(repo), name);
  }
  // total and always valid, whatever the input
  for (const repo of ['', '-', '___', 'é', '😀x', 'a b', 'A'.repeat(300), '9'.repeat(300), 'a-'.repeat(100), '\u0000', 'x\ud800y']) {
    const n = PR.suggestProjectName(repo);
    assert.ok(P.validName(n) && n.length <= 40, JSON.stringify(repo) + ' -> ' + n);
  }
});

test('TestLinkFormSuggestsProjectNameAndAllowsEdit', async () => {
  const ctx = await mountProjects();
  await openLinkForm(ctx);
  const name = () => byId(ctx.root, 'lk-name').value;
  assert.equal(name(), '', 'nothing is suggested before a path is typed');
  assert.equal(isDisabled(proposeBtn(ctx)), false, 'an empty form is refused on click with the path message, as before');
  fillRemote(ctx, { provider: 'gh', remote: 'swlee3306/Sulee_Portfolio' });
  assert.equal(name(), 'sulee-portfolio');
  assert.equal(byLabel(ctx.root, '프로젝트 이름').length, 0, 'a label, not a button');
  assert.ok(byTag(ctx.root, 'label').some((l) => text(l) === '프로젝트 이름' && l.getAttribute('for') === 'lk-name'));
  // the suggestion follows the repository until the person edits it
  fillRemote(ctx, { remote: 'swlee3306/Other.Repo' });
  assert.equal(name(), 'other-repo');
  setName(ctx, 'my-site');
  fillRemote(ctx, { remote: 'swlee3306/Third_One' });
  assert.equal(name(), 'my-site', 'an edited name is kept');
  // a bad name blocks the button with a fixed hint the button points at
  for (const bad of ['My-Site', 'my_site', '9site', 'a', '', 'x'.repeat(41), 'my site', 'é-é', '-a']) {
    setName(ctx, bad);
    const btn = proposeBtn(ctx);
    assert.equal(isDisabled(btn), true, JSON.stringify(bad) + ' blocks the propose button');
    const hint = byId(ctx.root, 'lk-name-hint');
    assert.ok(hint && hint.hidden !== true && /소문자로 시작하고 소문자·숫자·하이픈만/.test(text(hint)) && /2~40자/.test(text(hint)), 'fixed hint');
    assert.equal(btn.getAttribute('aria-describedby'), 'lk-name-hint');
    assert.equal(findHostile(text(hint)), null);
  }
  assert.equal(posts(ctx, '/api/v1/projects/link/propose').length, 0, 'nothing was sent');
  // a good name unblocks it; the signed subject is the name, the remote path is the repository's
  setName(ctx, 'my-site');
  assert.equal(isDisabled(proposeBtn(ctx)), false);
  assert.equal(proposeBtn(ctx).hasAttribute('aria-describedby'), false);
  assert.equal(byId(ctx.root, 'lk-name-hint').hidden, true);
  click(proposeBtn(ctx));
  await waitSignable(ctx);
  assert.deepEqual(bodyOf(ctx, '/api/v1/projects/link/propose'), {
    action: 'link_project', subject: 'my-site', fields: { provider: 'gh', remote_path: 'swlee3306/Third_One', ai_context: false, publish: 'read' },
  });
  click(signBtn(ctx));
  await until(() => byData(ctx.root, 'result', 'ok').length === 1, 'linked');
  const applied = bodyOf(ctx, '/api/v1/projects/link/apply');
  assert.equal(applied.subject, 'my-site');
  assert.equal(applied.fields.remote_path, 'swlee3306/Third_One');
  assert.equal(applied.change, await P.computeChange('link_project', 'my-site', applied.fields), 'the change hash is the unchanged W3e rule');
  // the path stays the problem when it is: an invalid path with a typed name is still a path message, unblocked
  const c2 = await mountProjects();
  await openLinkForm(c2);
  fillRemote(c2, { provider: 'gh', remote: 'solo' });
  setName(c2, 'fine-name');
  assert.equal(isDisabled(proposeBtn(c2)), false);
  click(proposeBtn(c2));
  assert.match(problemText(c2), /경로/);
  // an attach has no name field: the project exists and keeps its id
  const a = await mountProjects();
  await openAttachForm(a, 'plain-app');
  assert.equal(byId(a.root, 'lk-name'), undefined);
  fillRemote(a, { provider: 'gh', remote: 'octo/Totally_Other.Name' });
  assert.equal(isDisabled(proposeBtn(a)), false);
  click(proposeBtn(a));
  await waitSignable(a);
  assert.equal(bodyOf(a, '/api/v1/projects/attach/propose').subject, 'plain-app');
  assert.equal(bodyOf(a, '/api/v1/projects/attach/propose').fields.remote_path, 'octo/Totally_Other.Name');
});

test('TestLinkConfirmationShowsBothNames', async () => {
  const ctx = await mountProjects();
  await openLinkForm(ctx);
  fillRemote(ctx, { provider: 'gh', remote: 'swlee3306/Sulee_Portfolio' });
  click(proposeBtn(ctx));
  await waitSignable(ctx);
  const f = facts(ctx);
  assert.ok(f.id.includes('sulee-portfolio') && f.repo_name.includes('Sulee_Portfolio') && f.remote_path.includes('swlee3306/Sulee_Portfolio'));
  const note = byData(ctx.root, 'note', 'name-differs');
  assert.equal(note.length, 1, 'the names differ: said so');
  assert.ok(text(note[0]).includes('sulee-portfolio') && text(note[0]).includes('Sulee_Portfolio') && /다릅니다/.test(text(note[0])));
  // same names: no note
  const same = await mountProjects();
  await openLinkForm(same);
  fillRemote(same, { provider: 'gl', remote: 'team/sub/app-two' });
  click(proposeBtn(same));
  await waitSignable(same);
  assert.equal(byData(same.root, 'note', 'name-differs').length, 0);
  assert.ok(facts(same).repo_name.includes('app-two'));
  // attach: the existing project and a repository with another name
  const a = await mountProjects();
  await openAttachForm(a, 'plain-app');
  fillRemote(a, { provider: 'gh', remote: 'octo/Other_Name' });
  click(proposeBtn(a));
  await waitSignable(a);
  assert.equal(byData(a.root, 'note', 'name-differs').length, 1);
  assert.ok(facts(a).id.includes('plain-app') && facts(a).repo_name.includes('Other_Name'));
  // a hostile repository name stays text
  assert.equal(findAll(note[0], (e) => e.tagName === 'IMG').length, 0);
});

test('TestRemoteNameMismatchCodeGone', () => {
  assert.equal(CODES.includes('remote_name_mismatch'), false, 'not in the generated code list');
  assert.equal(has(P.ERROR_TEXT, 'remote_name_mismatch'), false);
  assert.equal(has(P.GITHUB_TEXT, 'remote_name_mismatch'), false);
  for (const f of ['views/projects.js', 'views/providers.js']) assert.ok(!src(f).includes('remote_name_mismatch'), f);
  assert.ok(!/같아야 합니다/.test(src('views/projects.js')), 'no sentence that demands equal names');
});

test('TestNameDiffersNoteIsCaseInsensitiveBehaviourW3f', async () => {
  // a GitHub repository whose name differs from the project name only by case gets no "names differ" note;
  // a real difference (the suggestion for Repo.js is repo-js) does
  const ctx = await mountProjects();
  await toLinkConfirm(ctx, { provider: 'gh', remote: 'octo/Hello-World', publish: 'read', ai: false });
  await waitSignable(ctx);
  assert.equal(byId(ctx.root, 'lk-name'), undefined, 'on the confirmation screen');
  assert.equal(byData(ctx.root, 'note', 'name-differs').length, 0, 'Hello-World vs hello-world is the same name');
  const c2 = await mountProjects();
  await toLinkConfirm(c2, { provider: 'gh', remote: 'octo/Repo.js', publish: 'read', ai: false });
  await waitSignable(c2);
  assert.equal(byData(c2.root, 'note', 'name-differs').length, 1, 'Repo.js vs repo-js differs');
});

// expo (docs/60): GitHub only, and the secret note is shown when it is chosen
test('TestExpoTemplateGitHubOnly', async () => {
  const gl = await mountProjects();
  await openCreateForm(gl);
  fillCreate(gl, { group: 'team/sub', name: 'app-two', template: 'expo', publish: 'write' });
  click(proposeBtn(gl));
  assert.match(problemText(gl), /GitHub 제공자에서만/);
  assert.equal(posts(gl, '/api/v1/projects/create/propose').length, 0, 'nothing is proposed for gitlab + expo');
  // switching to github keeps nothing selected that github cannot use, and the note appears
  const gh = await mountProjects();
  await openCreateForm(gh);
  await pickProvider(gh, 'gh');
  fillCreate(gh, { template: 'expo' });
  assert.match(text(gh.root), /EXPO_TOKEN/);
  // switching back to gitlab resets expo to the first template
  await pickProvider(gh, 'gl');
  assert.equal(byId(gh.root, 'cp-template').value, P.TEMPLATES[0]);
  // github + expo goes on the wire
  const ok = await mountProjects();
  await toCreateConfirm(ok, 'gh', { ...GH_CREATE, template: 'expo', visibility: 'private' });
  await waitSignable(ok);
  assert.equal(bodyOf(ok, '/api/v1/projects/create/propose').fields.template, 'expo');
});
