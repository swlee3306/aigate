// chat.test.js: docs/62 P2, the read-only AI chat drawer (views/chat.js): launcher, drawer, context chips,
// suggestions, the turn request, text-only rendering, fixed error sentences, conversations, and the CSS block.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { installDocument, findAll, allElements } from './dom-stub.js';

const doc = installDocument();
const loc = { hash: '#/home' };
globalThis.location = loc;
const C = await import('../static/views/chat.js');
const read = (rel) => readFileSync(new URL('../static/' + rel, import.meta.url), 'utf8');

const apiError = (status, code, message) => Object.assign(new Error(message || code), { name: 'ApiError', status, code });
const flush = async () => { for (let i = 0; i < 12; i++) await new Promise((r) => setTimeout(r, 0)); };
const tx = (n) => (n.nodeType === 3 ? n.data : ' ' + n.childNodes.map(tx).join('') + ' ');
const text = (n) => tx(n).replace(/\s+/g, ' ').trim();
const fire = (node, ev, e) => { for (const f of node.listeners[ev] || []) f(e || {}); };
const by = (key) => findAll(doc.body, (e) => e.getAttribute('data-chat') === key);
const one = (key) => { const r = by(key); assert.equal(r.length, 1, key + ' x' + r.length); return r[0]; };
const FORBIDDEN = ['IMG', 'SCRIPT', 'SVG', 'IFRAME', 'STYLE'];

const ST_ON = { enabled: true, remaining_pct: 72, per_user_hour: 30 };
const ANSWER = { conversation_id: 'c0123456789abcdef', message_id: 7, answer: '첫 문단입니다.\n\n```go\nfunc main() {}\n```\n\n끝.', tools: [{ name: 'read_file', summary: '파일 2개를 읽었습니다', files: ['src/a.ts', 'src/b.ts'] }], usage: { tokens: 10, hops: 2 }, masked: 2, blocked: '' };
const LIST = [
  { id: 'cOld', title: '오래된 대화', project_id: '', updated_at: '2026-11-01T00:00:00Z', message_count: 2 },
  { id: 'cNew', title: '새 대화 제목', project_id: 'aigate', updated_at: '2026-11-19T00:00:00Z', message_count: 4 },
];
const CONV = { id: 'cNew', title: '새 대화 제목', project_id: 'aigate', messages: [
  { id: 1, role: 'user', content: '질문입니다', tools: [], created_at: '2026-11-19T00:00:00Z' },
  { id: 2, role: 'assistant', content: '답입니다', tools: [{ name: 'list_tasks', summary: '작업 3건', files: ['x/y.go'] }], created_at: '2026-11-19T00:00:01Z' },
] };

let current = null;
// env: the requests are recorded; routes: {'GET /path': value | (body) => value}
async function setup(routes, opts) {
  opts = opts || {};
  while (doc.body.childNodes.length) doc.body.removeChild(doc.body.childNodes[0]);
  const calls = [];
  const table = { 'GET /api/v1/chat/status': ST_ON, 'GET /api/v1/chat/conversations': LIST, 'POST /api/v1/chat/turn': ANSWER, ...routes };
  const request = async (method, path, body, o) => {
    calls.push({ method, path, body, opts: o });
    if (opts.gate && path === '/api/v1/chat/turn') await opts.gate;
    const r = table[method + ' ' + path];
    if (r === undefined) throw apiError(404, 'http_404', 'nope');
    const v = typeof r === 'function' ? r(body) : r;
    if (v instanceof Error) throw v;
    return structuredClone(v);
  };
  loc.hash = opts.hash || '#/home';
  if (current) current.unmount();
  const chat = C.mountChat({ request, getHash: () => loc.hash });
  current = chat;
  await flush();
  return { chat, calls, table };
}
const launcher = () => by('launcher')[0];
const typeIn = (s) => { const ta = one('input'); ta.value = s; fire(ta, 'input'); return ta; };
const enter = (shift) => { let prevented = false; fire(one('input'), 'keydown', { key: 'Enter', shiftKey: !!shift, preventDefault() { prevented = true; } }); return prevented; };
const sendBtn = () => one('send');
const turnCalls = (calls) => calls.filter((c) => c.path === '/api/v1/chat/turn');
const openDrawer = async () => { fire(launcher(), 'click'); await flush(); };
const logText = () => text(one('log'));

test('TestChatLauncherShownOnlyWhenSupported', async () => {
  let s = await setup({});
  assert.ok(launcher(), 'launcher exists');
  assert.equal(launcher().hasAttribute('hidden'), false, 'supported: visible');
  assert.equal(text(launcher()), 'AI에게 묻기');
  assert.equal(launcher().getAttribute('aria-haspopup'), 'dialog');
  s = await setup({ 'GET /api/v1/chat/status': apiError(404, 'http_404', 'x') });
  assert.equal(launcher().hasAttribute('hidden'), true, '404: hidden');
  s = await setup({ 'GET /api/v1/chat/status': apiError(200, 'bad_response', 'not json') });
  assert.equal(launcher().hasAttribute('hidden'), true, 'non-JSON: hidden');
  s = await setup({ 'GET /api/v1/chat/status': { enabled: false, remaining_pct: null, per_user_hour: 30 } });
  assert.equal(launcher().hasAttribute('hidden'), false, 'disabled still shows the launcher (the drawer explains)');
  s = await setup({ 'GET /api/v1/chat/status': apiError(0, 'network', 'down') });
  assert.equal(launcher().hasAttribute('hidden'), false, 'a transient failure does not hide it');
  s.chat.unmount();
  assert.equal(by('launcher').length, 0, 'unmount removes the launcher (logout)');
  current = null;
});

test('TestChatDrawerOpenCloseFocusEscTrap', async () => {
  const { chat } = await setup({});
  launcher().focus();
  await openDrawer();
  const dlg = findAll(doc.body, (e) => e.getAttribute('role') === 'dialog')[0];
  assert.ok(dlg, 'a dialog');
  assert.equal(dlg.getAttribute('aria-modal'), 'true');
  assert.ok(dlg.getAttribute('aria-labelledby'));
  assert.match(dlg.getAttribute('class'), /ui-drawer/);
  assert.match(dlg.getAttribute('class'), /ui-chat-drawer/);
  assert.equal(text(dlg).includes('AI에게 묻기'), true);
  assert.equal(doc.activeElement, one('input'), 'the question box has focus');
  // focus trap: Tab on the last control wraps to the first, Shift+Tab on the first wraps to the last
  const f = findAll(dlg, (e) => !e.hasAttribute('hidden') && !e.hasAttribute('disabled') && ['BUTTON', 'SELECT', 'TEXTAREA'].includes(e.tagName) || (e.tagName === 'A' && e.hasAttribute('href')));
  const last = f[f.length - 1];
  last.focus();
  let prevented = false;
  fire(dlg, 'keydown', { key: 'Tab', shiftKey: false, preventDefault() { prevented = true; } });
  assert.ok(prevented, 'Tab wrapped');
  assert.notEqual(doc.activeElement, last);
  fire(dlg, 'keydown', { key: 'Escape', preventDefault() {} });
  assert.equal(findAll(doc.body, (e) => e.getAttribute('role') === 'dialog').length, 0, 'Esc closes');
  assert.equal(doc.activeElement, launcher(), 'focus returns to the launcher');
  await openDrawer();
  fire(findAll(doc.body, (e) => e.getAttribute('aria-label') === '닫기')[0], 'click');
  assert.equal(doc.activeElement, launcher());
  chat.close();
});

test('TestChatDisabledAndOldServerStates', async () => {
  await setup({ 'GET /api/v1/chat/status': { enabled: false, remaining_pct: null, per_user_hour: 30 } });
  await openDrawer();
  const st = one('state');
  assert.equal(st.hasAttribute('hidden'), false);
  assert.match(text(st), /챗봇이 꺼져 있습니다\. 서버·설정의 설정 보기에서 켤 수 있습니다\./);
  const a = findAll(st, (e) => e.tagName === 'A')[0];
  assert.equal(a.getAttribute('href'), '#/server');
  assert.equal(text(a), '설정 보기');
  assert.equal(one('main').hasAttribute('hidden'), true, 'no composer or log');
  assert.equal(one('input').hasAttribute('hidden'), true);
  // an old server answers the status with a 404 after the drawer was opened: the message, no launcher
  let n = 0;
  const s = await setup({ 'GET /api/v1/chat/status': () => (++n === 1 ? ST_ON : apiError(404, 'http_404', 'x')) });
  assert.equal(launcher().hasAttribute('hidden'), false);
  await openDrawer();
  assert.match(text(one('state')), /이 서버는 챗봇을 아직 지원하지 않습니다/);
  assert.equal(launcher().hasAttribute('hidden'), true);
  s.chat.close();
});

test('TestChatTransientStatusFailureOffersRetry', async () => {
  let n = 0;
  await setup({ 'GET /api/v1/chat/status': () => (++n === 1 ? ST_ON : n === 2 ? apiError(0, 'network', 'down') : ST_ON) });
  await openDrawer();
  assert.match(text(one('state')), /챗봇 상태를 불러오지 못했습니다/);
  fire(one('retry-status'), 'click');
  await flush();
  assert.equal(one('main').hasAttribute('hidden'), false, 'ready after the retry');
});

test('TestChatContextChipsFromRoutes', async () => {
  const s = await setup({}, { hash: '#/projects/aigate' });
  await openDrawer();
  assert.equal(text(one('chip-label')), '프로젝트 aigate ×');
  assert.equal(by('suggestion').length, 4, 'both project suggestions with a project chip');
  assert.equal(by('chip-switch').length, 0);
  typeIn('질문');
  enter();
  await flush();
  assert.deepEqual(turnCalls(s.calls)[0].body, { project_id: 'aigate', message: '질문' });
  s.chat.close();
  const t = await setup({}, { hash: '#/tasks/38' });
  await openDrawer();
  assert.equal(text(one('chip-label')), '작업 #38 ×');
  assert.equal(by('suggestion').length, 2, 'project-only suggestions need a project chip');
  typeIn('이 작업은?');
  enter();
  await flush();
  assert.deepEqual(turnCalls(t.calls)[0].body, { task_id: 38, message: '이 작업은?' }, 'task_id is a number');
  t.chat.close();
  const h = await setup({}, { hash: '#/tasks' });
  await openDrawer();
  assert.equal(by('chip-label').length, 0, 'no chip on a list screen');
  assert.deepEqual(by('suggestion').map(text), ['대기 중인 승인이 있나요?', '최근 실패한 작업을 요약해 주세요']);
  h.chat.close();
});

test('TestChatChipRemovableAndNeverFollowsTheScreen', async () => {
  const s = await setup({}, { hash: '#/projects/aigate' });
  await openDrawer();
  fire(one('chip-remove'), 'click');
  assert.equal(by('chip-label').length, 0, 'removed');
  assert.equal(by('suggestion').length, 2);
  assert.equal(text(one('chip-switch')), '이 화면으로 바꾸기', 'the screen can be attached again by hand');
  typeIn('칩 없이');
  enter();
  await flush();
  assert.deepEqual(turnCalls(s.calls)[0].body, { message: '칩 없이' }, 'no project_id after removal');
  s.chat.close();
  // a snapshot: moving to another screen while the drawer is closed does not change a started conversation
  const t = await setup({}, { hash: '#/projects/aigate' });
  await openDrawer();
  typeIn('시작');
  enter();
  await flush();
  t.chat.close();
  loc.hash = '#/projects/other';
  await openDrawer();
  assert.equal(text(one('chip-label')), '프로젝트 aigate ×', 'still the old project');
  assert.equal(text(one('chip-switch')), '이 화면으로 바꾸기');
  fire(one('chip-switch'), 'click');
  assert.equal(text(one('chip-label')), '프로젝트 other ×');
  assert.equal(by('chip-switch').length, 0);
  typeIn('다음');
  enter();
  await flush();
  assert.deepEqual(turnCalls(t.calls)[1].body, { conversation_id: 'c0123456789abcdef', project_id: 'other', message: '다음' });
  t.chat.close();
});

test('TestChatSuggestionsFillAndSend', async () => {
  const s = await setup({}, { hash: '#/projects/aigate' });
  await openDrawer();
  assert.deepEqual(by('suggestion').map(text), C.SUGGESTIONS.map((x) => x.text));
  fire(by('suggestion')[2], 'click');
  await flush();
  assert.equal(turnCalls(s.calls).length, 1);
  assert.equal(turnCalls(s.calls)[0].body.message, '이 프로젝트를 분석해 다음 개발 방향을 제안해 주세요');
  assert.equal(by('suggestion').length, 0, 'gone once the conversation has messages');
  s.chat.close();
});

test('TestChatTurnBodyShapeAndAnswerRenderedAsText', async () => {
  const s = await setup({});
  await openDrawer();
  assert.match(text(one('notice')), /코드와 서버 상태가 AI 서비스\(OpenAI\)로 전송됩니다\. 비밀은 가려서 보냅니다\./);
  assert.equal(findAll(one('notice'), (e) => e.tagName === 'A')[0].getAttribute('href'), '#/server');
  assert.equal(text(one('budget')), '이번 주 예산 72% 남음');
  typeIn('  안녕  ');
  enter();
  await flush();
  const turn = turnCalls(s.calls)[0];
  assert.deepEqual(turn.body, { message: '  안녕  ' }, 'exact body: only the keys that apply');
  assert.equal(turn.method, 'POST');
  const log = one('log');
  assert.equal(log.getAttribute('role'), 'log');
  assert.equal(log.getAttribute('aria-live'), 'polite');
  const bot = findAll(log, (e) => e.getAttribute('data-role') === 'assistant')[0];
  assert.deepEqual(findAll(bot, (e) => e.tagName === 'P' && !e.className.includes('masked')).map(text).slice(0, 2), ['첫 문단입니다.', '끝.']);
  const pre = findAll(bot, (e) => e.tagName === 'PRE')[0];
  assert.equal(pre.textContent, 'func main() {}');
  assert.equal(findAll(pre, (e) => e.tagName === 'CODE').length, 1);
  assert.equal(findAll(log, (e) => e.getAttribute('data-role') === 'user').length, 1);
  assert.equal(one('input').value, '', 'the box is cleared after an answer');
  // the tools region: collapsed, with the files and the summaries; the masked notice
  const det = findAll(bot, (e) => e.tagName === 'DETAILS')[0];
  assert.equal(det.hasAttribute('open'), false, 'collapsed');
  assert.equal(text(findAll(det, (e) => e.tagName === 'SUMMARY')[0]), '읽은 파일 2개');
  assert.deepEqual(findAll(det, (e) => e.className.includes('ui-code')).map(text), ['src/a.ts', 'src/b.ts']);
  assert.match(text(det), /파일 2개를 읽었습니다/);
  assert.match(text(bot), /가린 비밀 2개/);
  // the conversation id is kept for the next question; the list refreshes
  typeIn('또');
  enter();
  await flush();
  assert.equal(turnCalls(s.calls)[1].body.conversation_id, 'c0123456789abcdef');
  assert.ok(turnCalls(s.calls)[0].opts.timeoutMs >= 90000, 'a long timeout for a slow answer');
  assert.equal(turnCalls(s.calls)[0].opts.noRetry429, true);
  s.chat.close();
});

test('TestChatHostileStringsStayText', async () => {
  const H = '<img src=x onerror=alert(1)> <script>alert(2)</script> [x](javascript:alert(3)) ![i](http://e/x.png) ‮\u001b[31m';
  const hostileAnswer = { ...ANSWER, answer: H + '\n\n```\n' + H + '\n```\n\n' + H, tools: [{ name: 'read_file', summary: H, files: [H] }], masked: 0 };
  const s = await setup({ 'POST /api/v1/chat/turn': hostileAnswer, 'GET /api/v1/chat/conversations': [{ id: 'cX', title: H, updated_at: H, message_count: 1 }, { id: '../../x', title: 'bad', updated_at: '', message_count: 1 }] });
  await openDrawer();
  typeIn('x');
  enter();
  await flush();
  const root = findAll(doc.body, (e) => e.getAttribute('role') === 'dialog')[0];
  for (const e of allElements(root)) {
    assert.ok(!FORBIDDEN.includes(e.tagName), 'element ' + e.tagName + ' created from data');
    assert.equal(e.hasAttribute('style'), false);
    for (const [k, v] of e.attrs) { assert.doesNotMatch(k, /^on/); if (k !== 'title') assert.doesNotMatch(String(v), /onerror|<img/, k); } // a title holds the literal text of a path, never markup
  }
  assert.deepEqual(findAll(one('log'), (e) => e.tagName === 'A' || e.tagName === 'IMG'), [], 'no anchors or images in the log');
  assert.ok(logText().includes('<img src=x onerror=alert(1)>'), 'shown literally');
  assert.ok(logText().includes('![i](http://e/x.png)'));
  assert.ok(!logText().includes('‮') && !logText().includes('\u001b'), 'control and bidi characters are made visible');
  assert.deepEqual(findAll(one('select'), (e) => e.tagName === 'OPTION').map((o) => o.getAttribute('value')), ['', 'cX', 'c0123456789abcdef'], 'the path-like id is ignored');
  s.chat.close();
});

test('TestChatEachErrorCodeHasOneFixedSentenceAndKeepsTheText', async () => {
  for (const code of Object.keys(C.ERROR_TEXT)) {
    let fail = true;
    const s = await setup({ 'POST /api/v1/chat/turn': () => (fail ? apiError(code === 'rate_limited' ? 429 : 500, code, 'SERVER SECRET <b>text</b> $12.50') : ANSWER) });
    await openDrawer();
    typeIn('내 질문');
    enter();
    await flush();
    const err = one('error');
    assert.equal(text(err).startsWith(C.ERROR_TEXT[code]), true, code);
    assert.ok(!text(err).includes('SERVER SECRET'), 'server text is never shown');
    assert.equal(findAll(err, (e) => e.getAttribute('role') === 'alert').length, 1);
    assert.equal(one('input').value, '내 질문', 'typed text kept: ' + code);
    assert.equal(sendBtn().hasAttribute('disabled'), false, 'sending is possible again');
    assert.equal(findAll(one('log'), (e) => e.getAttribute('data-role') === 'user').length, 0, 'no stray bubble');
    fail = false;
    fire(one('retry'), 'click');
    await flush();
    assert.equal(turnCalls(s.calls).length, 2, 'retry resends');
    assert.equal(turnCalls(s.calls)[1].body.message, '내 질문');
    assert.equal(one('error').hasAttribute('hidden'), true, 'the error is gone after a success');
    s.chat.close();
  }
  // an unknown code, a network error and a 429 without a known code use the fallback or the rate sentence
  assert.equal(C.errorSentence(apiError(500, 'weird', 'x')), C.ERROR_FALLBACK);
  assert.equal(C.errorSentence(apiError(0, 'network', 'x')), C.ERROR_FALLBACK);
  assert.equal(C.errorSentence(new Error('boom')), C.ERROR_FALLBACK);
  assert.equal(C.errorSentence(apiError(429, 'http_429', 'x')), C.ERROR_TEXT.rate_limited);
});

test('TestChatSendDisabledInFlightAndInputRules', async () => {
  let release;
  const gate = new Promise((r) => { release = r; });
  const s = await setup({}, { gate });
  await openDrawer();
  assert.equal(sendBtn().hasAttribute('disabled'), true, 'empty: disabled');
  typeIn('   \n ');
  assert.equal(sendBtn().hasAttribute('disabled'), true, 'whitespace only: disabled');
  enter();
  await flush();
  assert.equal(turnCalls(s.calls).length, 0, 'whitespace is never sent');
  assert.equal(enter(true), false, 'Shift+Enter is not intercepted (a newline)');
  assert.equal(turnCalls(s.calls).length, 0);
  typeIn('첫 질문');
  assert.equal(sendBtn().hasAttribute('disabled'), false);
  assert.equal(enter(), true, 'Enter sends and is intercepted');
  await flush();
  assert.equal(sendBtn().hasAttribute('disabled'), true, 'disabled while in flight');
  assert.match(logText(), /생각 중…/);
  const wait = findAll(one('log'), (e) => e.getAttribute('data-role') === 'pending')[0];
  assert.equal(wait.getAttribute('role'), 'status');
  assert.equal(findAll(one('log'), (e) => e.tagName === 'DETAILS').length, 0, 'tool summaries only after the answer');
  enter();
  fire(sendBtn(), 'click');
  await flush();
  assert.equal(turnCalls(s.calls).length, 1, 'a second send while in flight is ignored');
  release();
  await flush();
  assert.equal(turnCalls(s.calls).length, 1);
  assert.doesNotMatch(logText(), /생각 중…/);
  assert.equal(findAll(one('log'), (e) => e.tagName === 'DETAILS').length, 1);
  // an IME composition's Enter does not send
  typeIn('조합 중');
  fire(one('input'), 'keydown', { key: 'Enter', shiftKey: false, isComposing: true, preventDefault() {} });
  await flush();
  assert.equal(turnCalls(s.calls).length, 1);
  s.chat.close();
});

test('TestChatFourThousandLimitAndCounter', async () => {
  const s = await setup({});
  await openDrawer();
  typeIn('가'.repeat(4000));
  assert.equal(text(one('counter')), '4000/4000');
  assert.equal(sendBtn().hasAttribute('disabled'), false, '4000 is allowed');
  typeIn('가'.repeat(4001));
  assert.equal(text(one('counter')), '4001/4000');
  assert.equal(one('counter').getAttribute('data-over'), 'true');
  assert.equal(sendBtn().hasAttribute('disabled'), true, '4001 is blocked');
  enter();
  await flush();
  assert.equal(turnCalls(s.calls).length, 0);
  typeIn('가'.repeat(4000));
  enter();
  await flush();
  assert.equal(turnCalls(s.calls).length, 1);
  s.chat.close();
});

test('TestChatConversationListSelectNewAndDelete', async () => {
  let list = structuredClone(LIST);
  const s = await setup({
    'GET /api/v1/chat/conversations': () => list,
    'GET /api/v1/chat/conversations/cNew': CONV,
    'DELETE /api/v1/chat/conversations/cNew': () => { list = list.filter((c) => c.id !== 'cNew'); return { deleted: true }; },
  });
  await openDrawer();
  const opts = findAll(one('select'), (e) => e.tagName === 'OPTION');
  assert.deepEqual(opts.map((o) => o.getAttribute('value')), ['', 'cNew', 'cOld'], 'new first, then newest first');
  assert.equal(one('delete').hasAttribute('disabled'), true, 'nothing to delete in a new conversation');
  // select
  one('select').value = 'cNew';
  fire(one('select'), 'change');
  await flush();
  assert.match(logText(), /질문입니다/);
  assert.match(logText(), /답입니다/);
  assert.equal(text(one('chip-label')), '프로젝트 aigate ×', 'the conversation project becomes the chip');
  assert.equal(one('select').value, 'cNew');
  assert.ok(s.calls.some((c) => c.method === 'GET' && c.path === '/api/v1/chat/conversations/cNew'));
  // delete needs the confirm step first
  fire(one('delete'), 'click');
  assert.equal(s.calls.some((c) => c.method === 'DELETE'), false, 'no DELETE before the confirmation');
  assert.match(text(one('confirm')), /삭제할까요/);
  fire(one('delete-no'), 'click');
  assert.equal(one('confirm').hasAttribute('hidden'), true);
  fire(one('delete'), 'click');
  fire(one('delete-yes'), 'click');
  await flush();
  const del = s.calls.filter((c) => c.method === 'DELETE');
  assert.deepEqual(del.map((c) => c.path), ['/api/v1/chat/conversations/cNew']);
  assert.equal(one('select').value, '', 'back to a new conversation');
  assert.deepEqual(findAll(one('select'), (e) => e.tagName === 'OPTION').map((o) => o.getAttribute('value')), ['', 'cOld']);
  assert.match(logText(), /무엇이든 물어보세요/);
  // new conversation
  one('select').value = 'cOld';
  s.calls.length = 0;
  fire(one('new'), 'click');
  assert.equal(one('select').value, '');
  s.chat.close();
});

test('TestChatOnlyAllowedEndpointsAndMethods', async () => {
  const s = await setup({
    'GET /api/v1/chat/conversations/cNew': CONV,
    'DELETE /api/v1/chat/conversations/cNew': { deleted: true },
  }, { hash: '#/projects/aigate' });
  await openDrawer();
  typeIn('q'); enter(); await flush();
  one('select').value = 'cNew'; fire(one('select'), 'change'); await flush();
  fire(one('delete'), 'click'); fire(one('delete-yes'), 'click'); await flush();
  fire(one('new'), 'click');
  const allowed = [/^GET \/api\/v1\/chat\/status$/, /^POST \/api\/v1\/chat\/turn$/, /^GET \/api\/v1\/chat\/conversations$/, /^GET \/api\/v1\/chat\/conversations\/[A-Za-z0-9_-]{1,40}$/, /^DELETE \/api\/v1\/chat\/conversations\/[A-Za-z0-9_-]{1,40}$/];
  assert.ok(s.calls.length > 5);
  for (const c of s.calls) assert.ok(allowed.some((re) => re.test(c.method + ' ' + c.path)), 'unexpected request ' + c.method + ' ' + c.path);
  assert.deepEqual([...new Set(s.calls.map((c) => c.method))].sort(), ['DELETE', 'GET', 'POST']);
  // the source can write only through those paths
  const src = read('views/chat.js');
  assert.doesNotMatch(src, /fetch\(|XMLHttpRequest|innerHTML|outerHTML|insertAdjacentHTML|localStorage|setAttribute\('style|\.style\.|\.post\(|ctx\.post|document\.write/);
  assert.deepEqual([...src.matchAll(/'(\/api\/v1\/[^']*)'/g)].map((m) => m[1]).sort(), ['/api/v1/chat/conversations', '/api/v1/chat/status', '/api/v1/chat/turn']);
  s.chat.close();
});

test('TestChatNoMoneyAmountsAndNoBrowserStorage', async () => {
  const s = await setup({ 'GET /api/v1/chat/status': { enabled: true, remaining_pct: 41, per_user_hour: 30 } });
  await openDrawer();
  typeIn('질문'); enter(); await flush();
  const root = findAll(doc.body, (e) => e.getAttribute('role') === 'dialog')[0];
  assert.match(text(one('budget')), /41%/);
  assert.doesNotMatch(text(root), /[$₩]|USD|달러|\d+\s*원/, 'a percentage only');
  assert.doesNotMatch(read('views/chat.js'), /localStorage|sessionStorage|indexedDB|document\.cookie/, 'no browser storage');
  // the draft survives closing and reopening the drawer (memory only)
  typeIn('쓰던 글');
  s.chat.close();
  await openDrawer();
  assert.equal(one('input').value, '쓰던 글');
  s.chat.close();
});

test('TestChatParsersAreStrict', () => {
  assert.equal(C.parseStatus({ enabled: 'yes' }), null);
  assert.deepEqual(C.parseStatus({ enabled: true, remaining_pct: 150 }), { enabled: true, remainingPct: null });
  assert.deepEqual(C.parseStatus({ enabled: true, remaining_pct: 0 }), { enabled: true, remainingPct: 0 });
  assert.deepEqual(C.splitAnswer('a\nb\n\n```\nx\n\ny\n```\nz'), [{ type: 'p', text: 'a\nb' }, { type: 'code', text: 'x\n\ny' }, { type: 'p', text: 'z' }]);
  assert.deepEqual(C.splitAnswer('```\nopen'), [{ type: 'code', text: 'open' }], 'an unterminated fence is code');
  assert.deepEqual(C.routeChip('#/projects/aigate'), { kind: 'project', id: 'aigate' });
  assert.equal(C.routeChip('#/projects/add'), null);
  assert.equal(C.routeChip('#/tasks/new'), null);
  assert.equal(C.routeChip('#/tasks/12'.replace('12', 'x')), null);
  assert.equal(C.parseTools([{ name: 'Bad Name', summary: 's' }, { name: 'ok_tool', summary: 5, files: ['a', 3] }]).length, 1);
});

test('TestChatGlossaryAndCssBlock', () => {
  const src = read('views/chat.js');
  const lits = [...src.matchAll(/'((?:[^'\\]|\\.)*)'/g)].map((m) => m[1]).filter((s) => /[가-힣]/.test(s));
  assert.ok(lits.length > 30);
  for (const s of lits) {
    assert.doesNotMatch(s, /원격|소유자|단계/, s);
    assert.doesNotMatch(s, /(^|[^A-Za-z_])(PR|MR)([^A-Za-z_]|$)/, s);
  }
  const css = read('style.css');
  const a = css.indexOf('/* ---- docs/62 chat drawer ---- */');
  const b = css.indexOf('/* ---- end docs/62 chat drawer ---- */');
  assert.ok(a > 0 && b > a, 'the marked block');
  // the drawer block was the end of the file until the chat switch block (docs/62 갱신) was appended after it
  const tail = css.slice(b).trim();
  assert.ok(tail.startsWith('/* ---- end docs/62 chat drawer ---- */'), 'the drawer block ends here');
  const rest = tail.slice('/* ---- end docs/62 chat drawer ---- */'.length).trim();
  // the chat switch block follows, then at most the agent tail block (appended last), to the end of the file
  const endSw = '/* ---- end docs/62 chat switch ---- */';
  const afterSw = rest.slice(rest.indexOf(endSw) + endSw.length).trim();
  assert.ok(rest.startsWith('/* ---- docs/62 chat switch ---- */') && rest.includes(endSw), 'the chat switch block follows');
  assert.ok(afterSw === '' || (afterSw.startsWith('/* ---- agent tail ---- */') && (afterSw.endsWith('/* ---- end agent tail ---- */') || afterSw.endsWith('/* ---- end task import ---- */'))), 'only the agent tail block (and then the task import block) may follow, to the end of the file');
  assert.equal(css.split('/* ---- docs/62 chat drawer ---- */').length, 2, 'one block');
  const block = css.slice(a, b);
  assert.doesNotMatch(block, /#[0-9a-fA-F]{3,8}\b|rgba?\(/, 'tokens only, no raw colors');
  assert.doesNotMatch(block, /(?<![\w-])(2|3|6|10|20)px\b/, 'no off-grid spacing');
  assert.match(block, /@media \(max-width: 639px\)[^]*\.ui-dialog\.ui-chat-drawer \{[^}]*width: 100%/, 'full width on a phone');
  assert.match(block, /@media \(prefers-reduced-motion: reduce\)/);
  assert.match(block, /\.ui-chat-log/);
  assert.doesNotMatch(src, /style=|\.style\b/);
  const app = read('app.js');
  assert.match(app, /mountChat/);
  assert.match(app, /stopChat\(\);\s*\n\s*setAuthUI\(false\)/, 'the launcher is removed whenever the login screen shows');
});

// the real server's shapes (docs/62 P1 report): a bare list array, string ids, blocked "tool_limit", two more error codes
test('TestChatRealServerShapes', async () => {
  const row = { id: 'c0123456789abcdef', title: 't', project_id: null, updated_at: '2026-11-20T09:00:00Z', message_count: 2 };
  assert.equal(C.parseList([row]).length, 1, 'a bare array is the server shape');
  assert.equal(C.parseList({ conversations: [row] }).length, 1, 'the object form is tolerated');
  assert.equal(C.parseList({}).length, 0);
  assert.equal(C.parseList('x').length, 0);
  assert.equal(C.errorSentence(apiError(502, 'bad_tool_call')), C.ERROR_TEXT.bad_tool_call);
  assert.equal(C.errorSentence(apiError(500, 'internal')), C.ERROR_TEXT.internal);
  assert.ok(C.TOOL_LIMIT_NOTE !== C.BLOCKED_NOTE);
});
