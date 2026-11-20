// taskimport.test.js: "파일에서 불러오기" on the new-task screen: the pure parser (views/taskimport.js)
// and the form wiring (views/new.js). Nothing is uploaded and nothing is submitted by an import.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { findAll, allElements } from './dom-stub.js';
import { fakeCtx } from './fake-ctx.js';

const fx = (n) => JSON.parse(readFileSync(new URL('./fixtures/' + n, import.meta.url), 'utf8'));
const T = await import('../static/views/taskimport.js');
const { parseTaskFile, readTaskFile, checkText, ImportError, IMPORT_TEXT, EXAMPLE_TEXT, IMPORT_MAX_BYTES } = T;
const { assemblePrompt, newView } = await import('../static/views/new.js');

const E = { goal: '', scope: '', done: '', avoid: '' };
const f = (o) => ({ ...E, ...o });

// ---- parser ---------------------------------------------------------------

test('parser: markdown headings in Korean and English, case, colon, levels', () => {
  const cases = [
    ['# 목표\nA\n## 수정 범위\nB\n### 완료 조건\nC\n# 하지 말 것\nD', f({ goal: 'A', scope: 'B', done: 'C', avoid: 'D' })],
    ['# Goal\nA\n# Scope\nB\n# Done when\nC\n# Do not\nD', f({ goal: 'A', scope: 'B', done: 'C', avoid: 'D' })],
    ['# GOAL:\nA\n## sCoPe:\nB\n## DONE WHEN:\nC\n## do   not\nD', f({ goal: 'A', scope: 'B', done: 'C', avoid: 'D' })],
    ['## 목표:\nA\n## 수정범위\nB', f({ goal: 'A', scope: 'B' })],
    ['# 목표 #\nA', f({ goal: 'A' })],
    ['# Goal\n\n  A line\n  second\n\n', f({ goal: 'A line\n  second' })],
  ];
  for (const [src, want] of cases) {
    const r = parseTaskFile(src);
    assert.deepEqual(r.fields, want, src);
    assert.equal(r.ignored, 0, src);
  }
});

test('parser: line prefixes, Korean labels, text continues to the next label', () => {
  const r = parseTaskFile('Goal: 첫 줄\n이어지는 줄\nScope: a.go\nDone when: 통과\n\n둘째 문단\nDo not: 건드리지 않는다');
  assert.deepEqual(r.fields, f({ goal: '첫 줄\n이어지는 줄', scope: 'a.go', done: '통과\n\n둘째 문단', avoid: '건드리지 않는다' }));
  const k = parseTaskFile('목표: A\n수정 범위: B\n완료 조건: C\n하지 말 것: D\n목표：전각');
  assert.deepEqual(k.fields, f({ goal: 'A\n\n전각', scope: 'B', done: 'C', avoid: 'D' }));
  assert.equal(parseTaskFile('goal: x').fields.goal, 'x');
  assert.equal(parseTaskFile('GOAL:x').fields.goal, 'x');
});

test('parser: the first style that yields a field wins; no mixing', () => {
  const r = parseTaskFile('# 목표\nA\nScope: not a field here\n# 완료 조건\nC');
  assert.deepEqual(r.fields, f({ goal: 'A\nScope: not a field here', done: 'C' }));
  // headings that are all unknown yield nothing: the prefix style is then tried
  const p = parseTaskFile('# 메모\nGoal: from prefix');
  assert.deepEqual(p.fields, f({ goal: 'from prefix' }));
  assert.equal(p.ignored, 1, 'the unknown heading');
});

test('parser: front matter', () => {
  const r = parseTaskFile('---\nproject: docs\nagent: codex\n---\n# 목표\nA');
  assert.equal(r.project, 'docs');
  assert.equal(r.agent, 'codex');
  assert.equal(r.ignored, 0);
  assert.deepEqual(r.fields, f({ goal: 'A' }));
  const q = parseTaskFile('---\nproject: "docs"\nagent: Claude\nowner: me\nfoo\n---\nGoal: A');
  assert.equal(q.project, 'docs');
  assert.equal(q.agent, 'Claude', 'raw: the form decides');
  assert.equal(q.ignored, 2, 'unknown front matter lines are counted');
  // not at the very top: not front matter
  const n = parseTaskFile('\n---\nproject: docs\n---\n# 목표\nA');
  assert.equal(n.project, undefined);
  assert.ok(n.ignored >= 3);
  // never closed: not front matter, its lines are ignored text
  const u = parseTaskFile('---\nproject: docs\n# 목표\nA');
  assert.equal(u.project, undefined);
  assert.deepEqual(u.fields, f({ goal: 'A' }));
  assert.equal(u.ignored, 2);
  assert.equal(parseTaskFile('---\nproject: a\nproject: b\n---\nGoal: x').project, 'a', 'first wins');
  assert.equal(parseTaskFile('---\nproject: ' + 'x'.repeat(500) + '\n---\nGoal: x').project.length, 100);
});

test('parser: code fences are kept as text and never interpreted', () => {
  const r = parseTaskFile('# 목표\n```sh\n# 수정 범위\nGoal: x\n```\nafter\n# 수정 범위\nB');
  assert.deepEqual(r.fields, f({ goal: '```sh\n# 수정 범위\nGoal: x\n```\nafter', scope: 'B' }));
  const t = parseTaskFile('Goal:\n~~~\nScope: no\n~~~');
  assert.equal(t.fields.goal, '~~~\nScope: no\n~~~');
  assert.equal(parseTaskFile('# 목표\n```\nunclosed\n# 수정 범위\nB').fields.scope, '');
});

test('parser: CRLF, BOM, empty fields, one field, trimming', () => {
  const r = parseTaskFile('﻿# 목표\r\nA\r\n\r\n# 수정 범위\r\n   \r\n# 완료 조건\r\nC\r\n');
  assert.deepEqual(r.fields, f({ goal: 'A', done: 'C' }));
  assert.equal(r.recognised, 2);
  assert.equal(r.fields.goal.includes('\r'), false);
  assert.equal(parseTaskFile('Do not: only this').recognised, 1);
  assert.equal(parseTaskFile('# 목표\n\n\n  \t A \t\n\n').fields.goal, 'A');
});

test('parser: nothing recognised, text before the first heading, unknown headings', () => {
  for (const src of ['', '   ', 'hello world', '# Title\ntext', '---\nproject: docs\n---\n']) {
    const r = parseTaskFile(src);
    assert.equal(r.recognised, 0, JSON.stringify(src));
    assert.deepEqual(r.fields, E);
  }
  const r = parseTaskFile('intro line\nsecond\n\n# 목표\nA\n## 메모\nnote 1\nnote 2\n# 수정 범위\nB');
  assert.deepEqual(r.fields, f({ goal: 'A', scope: 'B' }));
  assert.equal(r.ignored, 5, 'intro 2 + unknown heading 1 + its 2 lines');
  assert.equal(typeof r.ignored, 'number');
});

test('parser: duplicates APPEND after a blank line', () => {
  assert.equal(parseTaskFile('# 목표\nA\n# 수정 범위\nB\n# Goal\nC').fields.goal, 'A\n\nC');
  assert.equal(parseTaskFile('Goal: A\nScope: B\nGoal: C').fields.goal, 'A\n\nC');
  assert.equal(parseTaskFile('# 목표\n# 목표\nA').fields.goal, 'A');
});

test('parser: hostile html and long lines stay plain strings', () => {
  const evil = '<img src=x onerror=alert(1)><script>alert(1)</script>'.repeat(50);
  const r = parseTaskFile('# 목표\n' + evil + '\n# 수정 범위\n' + 'x'.repeat(50000));
  assert.equal(r.fields.goal, evil.trim());
  assert.equal(r.fields.scope.length, 50000);
});

test('checkText and readTaskFile: size, encoding, hostile characters', async () => {
  const bytes = (s) => new TextEncoder().encode(s);
  const file = (name, buf, size) => ({ name, size: size === undefined ? buf.byteLength : size, arrayBuffer: async () => buf.buffer.slice(buf.byteOffset, buf.byteOffset + buf.byteLength) });
  const bad = async (fl, msg) => assert.rejects(readTaskFile(fl), (e) => e instanceof ImportError && (msg instanceof RegExp ? msg.test(e.message) : e.message === msg));
  assert.equal(await readTaskFile(file('a.md', bytes('# 목표\nA\n'))), '# 목표\nA\n');
  assert.equal(await readTaskFile(file('a.TXT', bytes('Goal: A\r\n'))), 'Goal: A\r\n', 'CRLF is fine');
  assert.equal((await readTaskFile(file('a.md', Uint8Array.from([0xef, 0xbb, 0xbf, 0x47])))).length, 2, 'BOM is read; the parser drops it');
  // size is judged from file.size BEFORE anything is read
  let read = false;
  await bad({ name: 'a.md', size: IMPORT_MAX_BYTES + 1, arrayBuffer: async () => { read = true; return new ArrayBuffer(1); } }, IMPORT_TEXT.tooBig);
  assert.equal(read, false);
  await bad(file('a.md', new Uint8Array(IMPORT_MAX_BYTES + 1), 1), IMPORT_TEXT.tooBig); // a lying size: the bytes decide
  assert.equal((await readTaskFile(file('a.md', new Uint8Array(IMPORT_MAX_BYTES).fill(0x61)))).length, IMPORT_MAX_BYTES);
  await bad(file('a.md', Uint8Array.from([0x47, 0xff, 0xfe])), IMPORT_TEXT.badText); // not UTF-8
  await bad(file('a.md', bytes('a\u0000b')), IMPORT_TEXT.badText);
  await bad(file('a.md', bytes('a�b')), IMPORT_TEXT.badText);
  await bad(file('a.png', bytes('x')), IMPORT_TEXT.badName);
  await bad(file('a.md.exe', bytes('x')), IMPORT_TEXT.badName);
  await bad(file('a.md', bytes('a\u001b[31mb')), /U\+001B/);
  await bad(file('a.md', bytes('a‮b')), /U\+202E/);
  await bad(file('a.md', bytes('a\rb')), /U\+000D/);
  await bad({ name: 'a.md', size: 3, arrayBuffer: async () => { throw new Error('boom'); } }, IMPORT_TEXT.readFail);
  assert.doesNotThrow(() => checkText('tab\tand\nnewline ok 한글 😀'));
});

// ---- the form -------------------------------------------------------------

const byId = (root, id) => findAll(root, (e) => e.getAttribute('id') === id)[0];
const text = (n) => n.textContent;
const fire = (node, ev, extra) => { for (const fn of node.listeners[ev] || []) fn({ target: node, preventDefault() {}, ...(extra || {}) }); };
const click = (node) => fire(node, 'click');
const setField = (root, id, v) => { const n = byId(root, id); n.value = v; fire(n, 'input'); fire(n, 'change'); return n; };
const mkFile = (src, name) => {
  const buf = typeof src === 'string' ? new TextEncoder().encode(src) : src;
  return { name: name || 'task.md', size: buf.byteLength, arrayBuffer: async () => buf.buffer.slice(buf.byteOffset, buf.byteOffset + buf.byteLength) };
};
const REGISTRY = { projects: [{ id: 'docs', path: '/srv/repos/docs' }, { id: 'calc', path: '/srv/repos/calc' }, { id: 'gone', path: '/srv/repos/not-listed' }] };

async function mount() {
  const ctx = fakeCtx({
    '/api/v1/repos': fx('repos.json'),
    '/api/v1/policy': fx('policy.json'),
    '/api/v1/projects/registry': REGISTRY,
    'POST /api/v1/tasks': () => ({ id: 77 }),
    'POST /api/v1/repos/sync': () => ({ status: 'unsupported', head: '' }),
  });
  await newView(ctx);
  await ctx.settle();
  return ctx;
}
const syncs = (ctx) => ctx.posts.filter((p) => p.path === '/api/v1/repos/sync').length;
const submits = (ctx) => ctx.posts.filter((p) => p.path === '/api/v1/tasks').length;
const pick = async (ctx, file) => {
  const inp = byId(ctx.root, 'f-import-file');
  inp.files = [file];
  fire(inp, 'change');
  await ctx.settle();
};
const status = (ctx) => text(byId(ctx.root, 'f-import-status'));
const val = (ctx, id) => byId(ctx.root, id).value;

test('import area: a real button, a file input limited to .md/.txt, a status region, the fixed example', async () => {
  const ctx = await mount();
  const btn = byId(ctx.root, 'f-import-btn');
  assert.equal(btn.tagName, 'BUTTON');
  assert.equal(btn.getAttribute('type'), 'button');
  assert.equal(text(btn), '파일 선택');
  const inp = byId(ctx.root, 'f-import-file');
  assert.equal(inp.tagName, 'INPUT');
  assert.equal(inp.getAttribute('type'), 'file');
  assert.equal(inp.getAttribute('accept'), '.md,.txt,text/markdown,text/plain');
  assert.ok(inp.getAttribute('aria-label'));
  assert.equal(byId(ctx.root, 'f-import-status').getAttribute('role'), 'status');
  assert.equal(byId(ctx.root, 'f-import-drop').getAttribute('class'), 'ui-import-drop');
  const ex = byId(ctx.root, 'f-import-example');
  assert.equal(ex.tagName, 'DETAILS');
  assert.equal(ex.open, undefined === ex.open ? undefined : false, 'collapsed');
  assert.equal(text(findAll(ex, (e) => e.tagName === 'PRE')[0]), EXAMPLE_TEXT);
  // the button opens the picker
  let opened = 0;
  inp.click = () => { opened++; };
  click(btn);
  assert.equal(opened, 1);
  // importing needs no request: the set of requests is what mounting made (repos, policy, one sync)
  // (plus the form's one lazy registry read, for the class suggestion)
  assert.deepEqual(ctx.calls.slice().sort(), ['/api/v1/policy', '/api/v1/projects/registry', '/api/v1/repos']);
  assert.equal(syncs(ctx), 1);
});

test('the example file itself parses into the four fields and a project', () => {
  const r = parseTaskFile(EXAMPLE_TEXT);
  assert.equal(r.recognised, 4);
  assert.equal(r.ignored, 0);
  assert.equal(r.project, 'docs');
  assert.equal(r.agent, 'claude');
  assert.doesNotThrow(() => assemblePrompt(r.fields));
});

test('a successful fill: values, one status line, focus, nothing sent, same prompt as typing', async () => {
  const src = '인사말\n# 목표\n오타를 고친다\n# 수정 범위\nREADME.md\n# 하지 말 것\n다른 파일';
  const ctx = await mount();
  const callsBefore = ctx.calls.length;
  const postsBefore = ctx.posts.length;
  await pick(ctx, mkFile(src));
  assert.equal(val(ctx, 'f-goal'), '오타를 고친다');
  assert.equal(val(ctx, 'f-scope'), 'README.md');
  assert.equal(val(ctx, 'f-done'), '');
  assert.equal(val(ctx, 'f-avoid'), '다른 파일');
  assert.equal(status(ctx), '파일에서 3개 항목을 채웠습니다 (인식하지 못한 부분 1개)');
  assert.equal(byId(ctx.root, 'f-import-status').hidden, false);
  assert.equal(globalThis.document.activeElement, byId(ctx.root, 'f-goal'));
  assert.equal(ctx.calls.length, callsBefore, 'no request at all (no project in the file)');
  assert.equal(ctx.posts.length, postsBefore);
  assert.equal(submits(ctx), 0, 'never submitted');
  const preview = text(byId(ctx.root, 'f-preview'));
  assert.equal(preview, assemblePrompt({ goal: '오타를 고친다', scope: 'README.md', avoid: '다른 파일' }));
  // typing the same text gives the same preview and the same submit body
  const typed = await mount();
  setField(typed.root, 'f-goal', '오타를 고친다');
  setField(typed.root, 'f-scope', 'README.md');
  setField(typed.root, 'f-avoid', '다른 파일');
  assert.equal(text(byId(typed.root, 'f-preview')), preview);
  click(byId(ctx.root, 'f-submit')); click(byId(typed.root, 'f-submit'));
  await ctx.settle(); await typed.settle();
  const a = ctx.posts.find((p) => p.path === '/api/v1/tasks');
  const b = typed.posts.find((p) => p.path === '/api/v1/tasks');
  assert.deepEqual(a.body, b.body);
});

test('other plain forms: a clean file reports no ignored part; the input is reset for the next pick', async () => {
  const ctx = await mount();
  const inp = byId(ctx.root, 'f-import-file');
  await pick(ctx, mkFile('Goal: A\nDone when: B'));
  assert.equal(status(ctx), '파일에서 2개 항목을 채웠습니다');
  assert.equal(inp.value, '');
  assert.equal(globalThis.document.activeElement, byId(ctx.root, 'f-goal'));
});

test('overwrite prompt: shown once inline, cancel leaves everything, overwrite replaces', async () => {
  const ctx = await mount();
  setField(ctx.root, 'f-goal', '내가 쓴 목표');
  setField(ctx.root, 'f-avoid', '내가 쓴 금지');
  const file = mkFile('# 목표\n새 목표\n# 수정 범위\n새 범위');
  await pick(ctx, file);
  const box = byId(ctx.root, 'f-import-confirm');
  assert.equal(box.hidden, false);
  assert.ok(text(box).includes('이미 입력한 내용이 있습니다. 덮어쓸까요?'));
  assert.deepEqual(findAll(box, (e) => e.tagName === 'BUTTON').map(text), ['덮어쓰기', '취소']);
  assert.equal(val(ctx, 'f-goal'), '내가 쓴 목표', 'nothing changed yet');
  assert.equal(val(ctx, 'f-scope'), '');
  click(byId(ctx.root, 'f-import-no'));
  assert.equal(box.hidden, true);
  assert.equal(val(ctx, 'f-goal'), '내가 쓴 목표');
  assert.equal(val(ctx, 'f-scope'), '');
  assert.equal(status(ctx), '');
  await pick(ctx, file);
  assert.equal(byId(ctx.root, 'f-import-confirm').hidden, false);
  click(byId(ctx.root, 'f-import-yes'));
  assert.equal(byId(ctx.root, 'f-import-confirm').hidden, true);
  assert.equal(val(ctx, 'f-goal'), '새 목표');
  assert.equal(val(ctx, 'f-scope'), '새 범위');
  assert.equal(val(ctx, 'f-avoid'), '내가 쓴 금지', 'a field the file does not have stays');
  assert.equal(status(ctx), '파일에서 2개 항목을 채웠습니다');
  // text only in a field the file does not fill: no question
  const c2 = await mount();
  setField(c2.root, 'f-avoid', 'x');
  await pick(c2, mkFile('Goal: A'));
  assert.equal(byId(c2.root, 'f-import-confirm').hidden, true);
  assert.equal(val(c2, 'f-goal'), 'A');
  assert.equal(val(c2, 'f-avoid'), 'x');
});

test('nothing recognised: nothing is put in the form, the example opens', async () => {
  const ctx = await mount();
  setField(ctx.root, 'f-goal', 'keep');
  await pick(ctx, mkFile('그냥 메모입니다\n# 제목\n내용'));
  assert.equal(status(ctx), '인식한 항목이 없습니다. 형식 예시를 확인하세요');
  assert.equal(byId(ctx.root, 'f-import-example').open, true);
  assert.equal(byId(ctx.root, 'f-import-confirm').hidden, true, 'no overwrite question when nothing would be written');
  assert.equal(val(ctx, 'f-goal'), 'keep');
  for (const id of ['f-scope', 'f-done', 'f-avoid']) assert.equal(val(ctx, id), '');
  assert.ok(!text(byId(ctx.root, 'f-import-status')).includes('메모'), 'file text is never echoed');
});

test('rejected files: fixed sentences, nothing in the form', async () => {
  const ctx = await mount();
  const expectErr = async (file, want) => {
    await pick(ctx, file);
    const m = status(ctx);
    assert.ok(want instanceof RegExp ? want.test(m) : m === want, m);
    assert.equal(byId(ctx.root, 'f-import-status').getAttribute('class'), 'note ui-import-msg err');
    for (const id of ['f-goal', 'f-scope', 'f-done', 'f-avoid']) assert.equal(val(ctx, id), '');
  };
  await expectErr({ name: 'a.md', size: IMPORT_MAX_BYTES + 1, arrayBuffer: async () => { throw new Error('must not read'); } }, IMPORT_TEXT.tooBig);
  await expectErr(mkFile('Goal: a‮b'), /^「파일」에 보이지 않는 문자나 제어 문자가 있습니다 \(U\+202E\)\. 지우고 다시 입력하세요\.$/);
  await expectErr(mkFile('Goal: a\u0000b'), IMPORT_TEXT.badText);
  await expectErr(mkFile(Uint8Array.from([0x47, 0x6f, 0xff])), IMPORT_TEXT.badText);
  await expectErr(mkFile('Goal: x', 'x.pdf'), IMPORT_TEXT.badName);
  // the prompt limit still holds: 64 KiB with the headers
  await expectErr(mkFile('Goal: ' + 'a'.repeat(40000) + '\nScope: ' + 'b'.repeat(26000)), /64 KiB/);
  assert.equal(submits(ctx), 0);
});

test('project in the front matter: same change path as a user pick; unknown project/agent are reported', async () => {
  const ctx = await mount();
  assert.equal(val(ctx, 'f-repo'), '/srv/repos/calc');
  const n0 = syncs(ctx);
  await pick(ctx, mkFile('---\nproject: docs\nagent: codex\n---\n# 목표\nA'));
  assert.equal(val(ctx, 'f-repo'), '/srv/repos/docs');
  assert.equal(val(ctx, 'f-agent'), 'codex');
  assert.equal(syncs(ctx) - n0, 1, 'the repository sync ran once, as for a user change');
  assert.equal(ctx.posts.filter((p) => p.path === '/api/v1/repos/sync').pop().body.repo, '/srv/repos/docs');
  assert.equal(val(ctx, 'f-base'), '89abcdef0123456789abcdef0123456789abcdef', 'base follows the repository');
  assert.equal(status(ctx), '파일에서 1개 항목을 채웠습니다 (프로젝트 적용, 에이전트 적용)');
  assert.ok(ctx.calls.includes('/api/v1/projects/registry'));
  assert.equal(submits(ctx), 0);

  const bad = await mount();
  const m0 = syncs(bad);
  await pick(bad, mkFile('---\nproject: nope\nagent: gpt\n---\n# 목표\nA'));
  assert.equal(val(bad, 'f-repo'), '/srv/repos/calc');
  assert.equal(val(bad, 'f-agent'), 'claude');
  assert.equal(syncs(bad), m0);
  assert.equal(status(bad), '파일에서 1개 항목을 채웠습니다 (프로젝트 무시, 에이전트 무시)');
  // a registry project whose folder is not a repository of this form, and a malformed id
  const gone = await mount();
  await pick(gone, mkFile('---\nproject: gone\n---\nGoal: A'));
  assert.equal(val(gone, 'f-repo'), '/srv/repos/calc');
  assert.ok(status(gone).includes('프로젝트 무시'));
  const ugly = await mount();
  await pick(ugly, mkFile('---\nproject: ../etc\n---\nGoal: A'));
  assert.ok(status(ugly).includes('프로젝트 무시'));
  // the form reads the registry once at mount (class suggestion); a malformed id adds no lookup
  assert.equal(ugly.calls.filter((c) => c === '/api/v1/projects/registry').length, 1, 'a malformed id is not looked up');
  // already on that project's repository: nothing to change, no extra sync
  const same = await mount();
  const s0 = syncs(same);
  await pick(same, mkFile('---\nproject: calc\n---\nGoal: A'));
  assert.equal(syncs(same), s0);
  assert.ok(status(same).includes('프로젝트 적용'));
  // the registry read failing only means "ignored"
  const down = fakeCtx({ '/api/v1/repos': fx('repos.json'), '/api/v1/policy': fx('policy.json'), 'POST /api/v1/repos/sync': () => ({ status: 'unsupported' }) });
  await newView(down);
  await down.settle();
  await pick(down, mkFile('---\nproject: docs\n---\nGoal: A'));
  assert.ok(status(down).includes('프로젝트 무시'));
  assert.equal(val(down, 'f-goal'), 'A');
});

test('drag and drop: drag-over state, drop fills, several files and wrong types are refused', async () => {
  const ctx = await mount();
  const zone = byId(ctx.root, 'f-import-drop');
  const dt = (files) => ({ dataTransfer: { types: ['Files'], files } });
  fire(zone, 'dragover', dt([]));
  assert.equal(zone.getAttribute('class'), 'ui-import-drop is-over');
  fire(zone, 'dragleave', { relatedTarget: null });
  assert.equal(zone.getAttribute('class'), 'ui-import-drop');
  // dragging text (not files) is not ours
  let prevented = false;
  fire(zone, 'dragover', { dataTransfer: { types: ['text/plain'], files: [] }, preventDefault() { prevented = true; } });
  assert.equal(prevented, false);
  assert.equal(zone.getAttribute('class'), 'ui-import-drop');
  fire(zone, 'dragenter', dt([]));
  fire(zone, 'drop', dt([mkFile('# 목표\n끌어다 놓음')]));
  await ctx.settle();
  assert.equal(zone.getAttribute('class'), 'ui-import-drop', 'drag state cleared by the drop');
  assert.equal(val(ctx, 'f-goal'), '끌어다 놓음');
  assert.equal(status(ctx), '파일에서 1개 항목을 채웠습니다');
  fire(zone, 'drop', dt([mkFile('Goal: x'), mkFile('Goal: y')]));
  await ctx.settle();
  assert.equal(status(ctx), IMPORT_TEXT.one);
  assert.equal(val(ctx, 'f-goal'), '끌어다 놓음');
  fire(zone, 'drop', dt([mkFile('Goal: x', 'pic.png')]));
  await ctx.settle();
  assert.equal(status(ctx), IMPORT_TEXT.badName);
});

test('hostile file text never creates elements and never appears in a message', async () => {
  const ctx = await mount();
  const evil = '<img src=x onerror=alert(1)><script>alert(1)</script><b>bold</b>';
  const before = allElements(ctx.root).length;
  await pick(ctx, mkFile('# 목표\n' + evil + '\n# 수정 범위\n' + 'x'.repeat(30000) + '\n# ' + evil + '\n' + evil));
  assert.equal(val(ctx, 'f-goal'), evil);
  const els = allElements(ctx.root);
  for (const e of els) assert.ok(!['IMG', 'SCRIPT', 'SVG', 'IFRAME', 'STYLE', 'B'].includes(e.tagName), e.tagName);
  assert.ok(els.length >= before);
  assert.equal(status(ctx), '파일에서 2개 항목을 채웠습니다 (인식하지 못한 부분 2개)');
  assert.ok(!text(byId(ctx.root, 'f-import-status')).includes('<'));
  // the preview shows it as text too
  assert.ok(text(byId(ctx.root, 'f-preview')).includes(evil));
  assert.equal(findAll(byId(ctx.root, 'f-preview'), (e) => true).length, 1, 'the pre has only text inside');
});

test('importing is blocked while a submit is running or done', async () => {
  const ctx = await mount();
  await pick(ctx, mkFile('Goal: A'));
  click(byId(ctx.root, 'f-submit'));
  await pick(ctx, mkFile('Goal: B'));
  assert.equal(val(ctx, 'f-goal'), 'A');
  assert.equal(status(ctx), IMPORT_TEXT.busy);
});

test('source and css rules: no innerHTML or inline style, tokens only, marked end block', () => {
  const read = (p) => readFileSync(new URL('../static/' + p, import.meta.url), 'utf8');
  for (const p of ['views/taskimport.js', 'views/new.js']) {
    assert.doesNotMatch(read(p), /innerHTML|outerHTML|insertAdjacentHTML|\.style\b|setAttribute\(\s*['"]style|fetch\(|XMLHttpRequest|FormData/, p);
  }
  assert.doesNotMatch(read('views/plan.js'), /taskimport/, 'not on the AI plan screen');
  const css = read('style.css');
  const s = css.indexOf('/* ---- task import ---- */');
  const e = css.indexOf('/* ---- end task import ---- */');
  assert.ok(s > 0 && e > s);
  assert.equal(css.slice(e).trim(), '/* ---- end task import ---- */', 'the block ends the file');
  const block = css.slice(s, e);
  assert.doesNotMatch(block, /!important|#[0-9a-fA-F]{3,8}\b|rgba?\(/, 'tokens only');
  assert.doesNotMatch(block, /(?<![\w-])(2|3|6|10|20)px\b/, 'no off-grid spacing');
});
