// weburl-pad.js: docs/59 U-D3 adds a fifth signed field to set_provider (web_url, "" allowed). The Go side
// regenerates the vector fixtures (w3c-vectors.json, w3e-vectors.json) with it; until then a set_provider vector
// of the older shape is checked as the same change with web_url "" filled in (its "nothing" value): the page's
// canonical bytes, with exactly that pair taken out again, must be the fixture's bytes, and the page refuses the
// older shape itself. Once the fixture's set_provider vectors carry web_url, the comparison is exact (the same
// approach as groupdel.test.js for the docs/55-56 fields).
import assert from 'node:assert/strict';

const has = (o, k) => Object.prototype.hasOwnProperty.call(o, k);
export const WEB_URL_PAIR = ',"web_url":""';

// webUrlPad(good): good = the accepted vectors of a fixture (any actions). missing = the fixture was written
// before docs/59 (no accepted set_provider vector carries web_url).
export function webUrlPad(good) {
  const sp = good.filter((v) => v.action === 'set_provider');
  const missing = sp.length > 0 && !sp.some((v) => has(v.fields, 'web_url'));
  const padded = (action, fields) => missing && action === 'set_provider' && !has(fields, 'web_url');
  return {
    missing,
    // the fields as the page signs them now
    fill: (action, fields) => (padded(action, fields) ? { ...fields, web_url: '' } : fields),
    // the page's canonical bytes as the older fixture wrote them (the filled-in pair taken out again)
    strip: (action, fields, canonical) => {
      if (!padded(action, fields)) return canonical;
      // web_url sorts last of the five keys, so the pair is there once, right before the closing brace
      assert.equal(canonical.split(WEB_URL_PAIR).length, 2, canonical + ' carries ' + WEB_URL_PAIR + ' once');
      return canonical.replace(WEB_URL_PAIR, '');
    },
    padded,
  };
}
