// taskimport.js: the pure part of "파일에서 불러오기" on the new-task screen.
// A .md/.txt file is read in the browser (nothing is uploaded) and cut into the
// four requirement fields. This module has no DOM and no network: it only
// reads text and answers numbers and strings. File text is never put into a
// message; the form puts it into inputs as values.
//
// Formats (both are described to the user in docs/10 and in EXAMPLE_TEXT):
//  a) markdown headings: `# 목표`, `## Goal:` ... (Korean or English, case-insensitive,
//     optional trailing colon); the text up to the next heading is the field;
//  b) line labels: `Goal: ...`, `목표: ...`; the text continues until the next label.
// The first style that yields at least one non-empty field wins. A duplicate
// heading/label APPENDS (blank line between), so nothing a person wrote is lost.
// Lines inside a ``` / ~~~ fence are body text, never headings or labels.
// Optional front matter (--- ... ---) at the very top: only `project`, `agent` and `class`.
//
// `ignored` counts the NON-BLANK lines that belong to no field (text before the
// first heading, unknown headings and the text under them, unknown front matter
// lines, an unclosed front matter block).
import { findHostile } from '../render.js';

export const IMPORT_MAX_BYTES = 64 * 1024;
export const IMPORT_ACCEPT = '.md,.txt,text/markdown,text/plain';
export const IMPORT_EXT_RE = /\.(md|txt)$/i;

export const KEYS = ['goal', 'scope', 'done', 'avoid'];

// label (lowercased, single-spaced) -> field key
const LABELS = new Map([
  ['목표', 'goal'], ['goal', 'goal'],
  ['수정 범위', 'scope'], ['수정범위', 'scope'], ['scope', 'scope'],
  ['완료 조건', 'done'], ['완료조건', 'done'], ['done when', 'done'],
  ['하지 말 것', 'avoid'], ['하지말것', 'avoid'], ['do not', 'avoid'],
]);
const labelKey = (s) => LABELS.get(s.trim().toLowerCase().replace(/\s+/g, ' ')) || null;

const HEADING_RE = /^ {0,3}#{1,6}[ \t]+(.*?)[ \t]*#*[ \t]*$/;
const PREFIX_RE = /^(goal|scope|done when|do not|목표|수정 ?범위|완료 ?조건|하지 ?말 ?것)[ \t]*[:：][ \t]?(.*)$/i;
const FENCE_RE = /^ {0,3}(```|~~~)/;
const VALUE_MAX = 100;

// frontMatter reads a leading `---` block. Returns {end, values, ignored} or null.
function frontMatter(lines) {
  if (lines.length === 0 || lines[0].trimEnd() !== '---') return null;
  for (let i = 1; i < lines.length; i++) {
    if (lines[i].trimEnd() !== '---') continue;
    const values = {};
    let ignored = 0;
    for (const ln of lines.slice(1, i)) {
      if (ln.trim() === '') continue;
      const m = /^(project|agent|class)[ \t]*:[ \t]*(.*)$/.exec(ln);
      if (!m || Object.prototype.hasOwnProperty.call(values, m[1])) { ignored++; continue; }
      let v = m[2].trim();
      if (v.length >= 2 && (v[0] === '"' || v[0] === "'") && v[v.length - 1] === v[0]) v = v.slice(1, -1).trim();
      values[m[1]] = v.slice(0, VALUE_MAX);
    }
    return { end: i, values, ignored };
  }
  return null; // never closed: it is not front matter
}

// split walks body lines with one style. pick(line) returns {key, rest} for a
// recognised start, {key: null} for an unknown heading (ignored section), or null.
function split(lines, pick) {
  const out = { goal: [], scope: [], done: [], avoid: [] };
  const seen = { goal: false, scope: false, done: false, avoid: false };
  let cur = null; // key of the section being filled; undefined = ignored section
  let ignored = 0;
  let fence = null;
  for (const line of lines) {
    if (fence !== null) {
      if (line.trimStart().startsWith(fence)) fence = null;
      if (cur) out[cur].push(line); else if (line.trim() !== '') ignored++;
      continue;
    }
    const f = FENCE_RE.exec(line);
    const hit = f ? null : pick(line);
    if (hit) {
      if (hit.key) {
        cur = hit.key;
        if (seen[cur] && out[cur].length > 0) out[cur].push(''); // duplicate: append after a blank line
        seen[cur] = true;
        if (hit.rest !== undefined) out[cur].push(hit.rest);
      } else {
        cur = null;
        ignored++;
      }
      continue;
    }
    if (f) fence = f[1];
    if (cur) out[cur].push(line); else if (line.trim() !== '') ignored++;
  }
  const fields = {};
  let recognised = 0;
  for (const k of KEYS) {
    fields[k] = out[k].join('\n').trim();
    if (fields[k] !== '') recognised++;
  }
  return { fields, recognised, ignored };
}

const pickHeading = (line) => {
  const m = HEADING_RE.exec(line);
  if (!m) return null;
  return { key: labelKey(m[1].replace(/[:：]$/, '')) };
};
const pickPrefix = (line) => {
  const m = PREFIX_RE.exec(line);
  if (!m) return null;
  return { key: labelKey(m[1]), rest: m[2] };
};

// parseTaskFile(text) -> {fields:{goal,scope,done,avoid}, project?, agent?, class?, ignored, recognised}
// project, agent and class are the RAW front matter strings (at most 100 characters); the caller
// decides whether they exist in the form.
export function parseTaskFile(text) {
  let s = typeof text === 'string' ? text : '';
  if (s.charCodeAt(0) === 0xfeff) s = s.slice(1);
  const lines = s.replace(/\r\n/g, '\n').split('\n');
  const fm = frontMatter(lines);
  const body = fm ? lines.slice(fm.end + 1) : lines;
  let res = split(body, pickHeading);
  if (res.recognised === 0) res = split(body, pickPrefix);
  const out = { fields: res.fields, ignored: res.ignored + (fm ? fm.ignored : 0), recognised: res.recognised };
  if (fm && fm.values.project !== undefined) out.project = fm.values.project;
  if (fm && fm.values.agent !== undefined) out.agent = fm.values.agent;
  if (fm && fm.values.class !== undefined) out.class = fm.values.class;
  return out;
}

// ---- reading a file --------------------------------------------------------

export const IMPORT_TEXT = {
  tooBig: '파일이 64 KiB(65536바이트)를 넘습니다. 줄여서 다시 올리세요.',
  badName: '.md 또는 .txt 파일만 올릴 수 있습니다.',
  badText: 'UTF-8 텍스트 파일만 올릴 수 있습니다.',
  one: '파일은 하나만 올릴 수 있습니다.',
  readFail: '파일을 읽지 못했습니다.',
  none: '인식한 항목이 없습니다. 형식 예시를 확인하세요',
  overwrite: '이미 입력한 내용이 있습니다. 덮어쓸까요?',
  busy: '제출하는 중에는 파일을 불러올 수 없습니다.',
};

export class ImportError extends Error {
  constructor(message) {
    super(message);
    this.name = 'ImportError';
  }
}

// hostileMessage: the form's own sentence for a hidden/control character (same text as
// assemblePrompt's), naming the file instead of a field. Only the code point is shown.
export const hostileMessage = (cp) => '「파일」에 보이지 않는 문자나 제어 문자가 있습니다 (' + cp + '). 지우고 다시 입력하세요.';

// checkText: throws ImportError for text that must never reach the form.
export function checkText(text) {
  if (text.includes('\u0000')) throw new ImportError(IMPORT_TEXT.badText);
  if (text.includes('�')) throw new ImportError(IMPORT_TEXT.badText);
  const bad = findHostile(text.charCodeAt(0) === 0xfeff ? text.slice(1) : text, { allowNewline: true, allowTab: true });
  // a CRLF pair is a line ending, not a stray CR
  const cr = bad === 'U+000D' ? findHostile(text.replace(/\r\n/g, '\n').replace(/^﻿/, ''), { allowNewline: true, allowTab: true }) : bad;
  if (cr) throw new ImportError(hostileMessage(cr));
}

// readTaskFile(file) -> text. Size is checked from file.size BEFORE reading and again on the bytes read.
export async function readTaskFile(file) {
  if (!file || typeof file !== 'object') throw new ImportError(IMPORT_TEXT.readFail);
  const name = typeof file.name === 'string' ? file.name : '';
  if (!IMPORT_EXT_RE.test(name)) throw new ImportError(IMPORT_TEXT.badName);
  if (typeof file.size === 'number' && file.size > IMPORT_MAX_BYTES) throw new ImportError(IMPORT_TEXT.tooBig);
  let text;
  try {
    if (typeof file.arrayBuffer === 'function') {
      const buf = await file.arrayBuffer();
      if (buf.byteLength > IMPORT_MAX_BYTES) throw new ImportError(IMPORT_TEXT.tooBig);
      try {
        text = new TextDecoder('utf-8', { fatal: true, ignoreBOM: true }).decode(buf);
      } catch {
        throw new ImportError(IMPORT_TEXT.badText);
      }
    } else if (typeof file.text === 'function') {
      text = await file.text();
    } else {
      throw new ImportError(IMPORT_TEXT.readFail);
    }
  } catch (err) {
    if (err instanceof ImportError) throw err;
    throw new ImportError(IMPORT_TEXT.readFail);
  }
  if (typeof text !== 'string') throw new ImportError(IMPORT_TEXT.readFail);
  if (new TextEncoder().encode(text).length > IMPORT_MAX_BYTES) throw new ImportError(IMPORT_TEXT.tooBig);
  checkText(text);
  return text;
}

// The example the user sees (collapsed 형식 예시 on the screen and docs/10 section 27): fixed text.
export const EXAMPLE_TEXT = [
  '---',
  'project: docs',
  'agent: claude',
  'class: registered',
  '---',
  '',
  '# 목표',
  '설치 안내 문서의 오타를 고친다.',
  '',
  '# 수정 범위',
  'README.md, docs/install.md',
  '',
  '# 완료 조건',
  '링크 검사 테스트가 통과한다.',
  '',
  '# 하지 말 것',
  '다른 문서의 문장은 바꾸지 않는다.',
  '',
].join('\n');
