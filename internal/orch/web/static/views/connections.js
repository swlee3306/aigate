// views/connections.js: the 연결 screen (docs/58 phase 3). It is the frame of two tabs, 토큰 and 제공자
// (#/connections/tokens, #/connections/providers): a one-line guide with a shortcut per step, the tab bar, and the
// existing token or provider screen unchanged inside the tab. The tabs are plain links to hash routes, so the
// existing leave guard (a token value typed, a signature in progress) holds on a tab change too.
// No top-level document access; every string reaches the page as a text node (el()).

import { el } from '../render.js';

export const TAB_HASH = { tokens: '#/connections/tokens', providers: '#/connections/providers' };
export const TABS = [['tokens', '토큰'], ['providers', '제공자']];

// GUIDE: the four setup steps in order, each a shortcut. Step 3 opens the provider tab (the 그룹 보기 panel of a
// provider row is there); step 4 is the project list.
export const GUIDE = [
  ['① 토큰을 등록하고', TAB_HASH.tokens],
  ['② 제공자에 연결한 뒤', TAB_HASH.providers],
  ['③ 그룹을 확인하고', TAB_HASH.providers],
  ['④ 프로젝트를 추가합니다', '#/projects/add'],
];

// connectionHead: the guide line and the tab bar for the active tab.
export function connectionHead(active) {
  const guide = el('p', { class: 'ui-conn-guide', 'data-conn': 'guide' }, GUIDE.flatMap(([text, href], i) => {
    const a = el('a', { href }, text);
    return i === 0 ? [a] : [' ', a];
  }));
  const tabs = el('nav', { class: 'ui-tabs', 'aria-label': '연결', 'data-conn': 'tabs' }, TABS.map(([key, label]) => {
    const on = key === active;
    return el('a', { class: on ? ['ui-tab', 'on'] : 'ui-tab', href: TAB_HASH[key], 'aria-current': on ? 'page' : null, 'data-tab': key }, label);
  }));
  return el('div', { class: 'ui-conn-head' }, [guide, tabs]);
}

// withConnectionTabs renders the head, then runs the screen (tokensView or providersView) with a context whose
// root is the tab's body. The context is the real one with only `root` replaced, so guards, polling and
// cleanup stay with the route.
export function withConnectionTabs(ctx, active, view) {
  const body = el('div', { class: 'ui-conn-body' });
  ctx.root.append(connectionHead(active), body);
  const sub = Object.create(ctx);
  sub.root = body;
  return view(sub);
}
