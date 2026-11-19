// go.js: the one place the project screens write the address. A hash is written only when it has the shape of a
// console route (fixed parts and ids that passed their patterns); anything else is refused and nothing happens.
// (ctx.navigate exists only in tests; the real app context has none and the hash is written.)

const ROUTE_RE = /^#\/[a-z]{1,32}(\/[A-Za-z0-9_-]{1,64}){0,2}(\?[A-Za-z0-9=&%._-]{1,600})?$/;

export function goTo(ctx, hash) {
  if (typeof hash !== 'string' || !ROUTE_RE.test(hash)) return false;
  if (ctx && typeof ctx.navigate === 'function') ctx.navigate(hash);
  else globalThis.location.hash = hash;
  return true;
}
