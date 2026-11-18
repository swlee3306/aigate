// groupdel.test.js: docs/52 phase 2 (web). The delete_group signing contract against the
// Go vectors (groupdel-vectors.json, written by TestWebFixturesGroupDelVectors from the real
// registrymsg/signing code), the message pattern, and the "이 도구가 만든 그룹" section of
// the providers screen with its inline signed delete flow.
import { test, beforeEach } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { createHash, webcrypto } from 'node:crypto';
import { findAll } from './dom-stub.js';
import { fakeCtx, apiError } from './fake-ctx.js';

const fx = (n) => JSON.parse(readFileSync(new URL('./fixtures/' + n, import.meta.url), 'utf8'));
const wa = await import('../static/webauthn.js');
const P = await import('../static/views/providers.js');

const VEC = fx('groupdel-vectors.json');
const sha = (s) => createHash('sha256').update(s).digest('hex');

beforeEach(() => {
  wa.configure({ subtle: webcrypto.subtle });
});

// ---- the signing contract ------------------------------------------------------

test('TestGroupDelVectorsMatchGo', async () => {
  assert.ok(VEC.good.length >= 3 && VEC.refused.length >= 10 && VEC.messages.length === VEC.good.length);
  for (const g of VEC.good) {
    assert.equal(P.canonicalChange(g.action, g.subject, g.fields), g.canonical, g.name);
    assert.equal(await P.computeChange(g.action, g.subject, g.fields), g.change, g.name);
    // the order the fields arrive in does not matter
    const rev = {};
    for (const k of Object.keys(g.fields).reverse()) rev[k] = g.fields[k];
    assert.equal(P.canonicalChange(g.action, g.subject, rev), g.canonical, g.name + ' (reversed)');
    assert.equal(sha(g.canonical), g.change, g.name);
  }
  for (const r of VEC.refused) {
    await assert.rejects(async () => P.computeChange(r.action, r.subject, r.fields), { name: 'ChangeError' }, r.name);
  }
  for (const m of VEC.messages) {
    assert.equal(sha(m.text), m.digest, m.name);
    assert.deepEqual(wa.checkRegistryMessage(m.text), { action: 'delete_group', subject: VEC.good.find((g) => g.name === m.name).subject, change: m.change, request: m.request, issued: m.issued });
  }
  // wrong types (JSON cannot carry these in the fixture)
  const ok = VEC.good[0].fields;
  assert.throws(() => P.canonicalChange('delete_group', 'gl', { ...ok, group_id: 7 }), { name: 'ChangeError' });
  assert.throws(() => P.canonicalChange('delete_group', 'gl', { group_path: 'team', group_id: '7' }), { name: 'ChangeError' });
});

test('TestGroupDeleteMessagePattern', () => {
  const base = VEC.messages[0].text;
  // the new action is a registry message
  assert.equal(wa.checkRegistryMessage(base).action, 'delete_group');
  // malformed delete_group messages are refused
  const bad = [
    base.replace('action: delete_group', 'action: delete_groups'),
    base.replace('action: delete_group', 'action: Delete_group'),
    base.replace('subject: gl', 'subject: GL'),
    base.replace('subject: gl', 'subject: '),
    base.replace(/change: [0-9a-f]{64}/, 'change: ' + 'a'.repeat(63)),
    base.replace(/change: [0-9a-f]{64}/, 'change: ' + 'A'.repeat(64)),
    base.replace(/request: [0-9a-f]{32}/, 'request: ' + 'b'.repeat(31)),
    base.replace('issued: 2026-11-18T10:04:05Z', 'issued: 2026-11-18T10:04:05+09:00'),
    base.replace('\nsubject: gl\n', '\n'),
    base.slice(0, -1),
    base + 'x',
    base + 'extra: 1\n',
    'aigate-registry-v2' + base.slice('aigate-registry-v1'.length),
    base.replace('subject: gl', 'subject: gl​'),
  ];
  for (const m of bad) assert.throws(() => wa.checkRegistryMessage(m), JSON.stringify(m));
  // the existing actions behave as before: each still parses, a made-up one does not
  const actions = ['register_project', 'set_flag', 'set_token', 'delete_token', 'set_provider', 'delete_provider', 'create_group', 'create_project',
    'link_project', 'attach_remote', 'remove_project', 'delete_remote_repo', 'remove_deploy_key', 'clear_orphan'];
  for (const a of actions) assert.equal(wa.checkRegistryMessage(base.replace('delete_group', a)).action, a);
  assert.throws(() => wa.checkRegistryMessage(base.replace('delete_group', 'purge_group')));
  // a repair message is still not a registry message, and a delete_group message is not a repair one
  assert.throws(() => wa.checkRegistryMessage(base.replace('delete_group', 'repair_task')));
  assert.throws(() => wa.checkRepairMessage(base));
  // the pinned pattern itself is byte-identical (the Go test TestConstantsAgreeWithWeb/repair pins it too)
  const src = readFileSync(new URL('../static/webauthn.js', import.meta.url), 'utf8');
  assert.ok(src.includes("'action: (register_project|set_flag|set_token|delete_token|set_provider|delete_provider|create_group|create_project|link_project|attach_remote|remove_project|delete_remote_repo|remove_deploy_key|clear_orphan)\\\\n' +"));
  assert.ok(src.includes("'action: (delete_group)\\\\n' +"));
});
