import { test } from 'node:test';
import assert from 'node:assert/strict';

const { parseRoute, shouldRoute, registerView, getView, navItem } = await import('../static/router.js');

test('parseRoute', () => {
  const eq = (h, name, params = []) => assert.deepEqual(parseRoute(h), { name, params }, h);
  eq('', 'home'); eq('#', 'home'); eq('#/', 'home');
  eq('#/home', 'home'); eq('#/home/', 'home'); eq('#/home/x', 'notfound');
  // docs/58 phase 2: the old name is an alias of the home
  eq('#/overview', 'home'); eq('#/overview/', 'home'); eq('#/overview/x', 'notfound');
  eq('#/tasks', 'tasks'); eq('#/tasks/38', 'task', ['38']);
  eq('#/approvals', 'approvals'); eq('#/diff/38', 'diff', ['38']); eq('#/diff/38/main.go', 'notfound'); eq('#/diff/38/x', 'notfound');
  eq('#/tasks/abc', 'notfound'); eq('#/tasks/1/2', 'notfound'); eq('#/nope', 'notfound');
  eq('#/diff/38/..', 'notfound'); eq('#/diff/38/a%2Fb', 'notfound'); eq('#/tasks/38?x=1', 'task', ['38']);
  eq('#/tasks/' + '9'.repeat(30), 'notfound'); eq(undefined, 'home');
  eq('#/tasks/new', 'new'); eq('#/tasks/new/plan', 'plan'); eq('#/tasks/new/plan/', 'plan'); eq('#/tasks/new/other', 'notfound'); eq('#/tasks/new/plan/x', 'notfound');
  assert.equal(navItem('task'), 'tasks');
  assert.equal(navItem('plan'), 'tasks'); // docs/58 phase 3: no 새 작업 menu item; the tasks item stays lit
});

test('registerView', () => {
  const f = () => {};
  registerView('login', f);
  assert.equal(getView('login'), f);
  assert.equal(getView('nothing'), null);
  assert.throws(() => registerView('Bad Name', f));
  assert.throws(() => registerView('x', 'not a function'));
});

test('non-route fragments are never routes and never notfound', () => {
  for (const h of ['#main', '#content', 'tasks', '#x/y']) {
    assert.equal(parseRoute(h), null, h);
    assert.equal(shouldRoute(h), false, h);
  }
  for (const h of ['#', '', undefined, null]) assert.equal(shouldRoute(h), false, String(h));
  assert.equal(shouldRoute('#/nope'), true);
  assert.deepEqual(parseRoute('#/nope'), { name: 'notfound', params: [] }, 'a real unknown route still is notfound');
  assert.deepEqual(parseRoute('#/tasks/abc'), { name: 'notfound', params: [] });
});
