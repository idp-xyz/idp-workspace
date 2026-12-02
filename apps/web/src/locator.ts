import type { KbLocator } from './types.ts';

// The structured place of a knowledge passage (idp.telos.host 1.14.0 SourceLocator, idp-cmi's locator of /v1/context/read and of the outline's
// entries; ADR-0001 D36). Pure functions, no imports of the pages: the conversation layer reads sources with them and so does the document page.
// The strings of a locator are the document's own words: they are kept exactly as given (comparing a cleaned heading with the outline's would
// never match) and shown only as text, after describeLocator has cleaned them.

const KEYS = new Set(['headings', 'page', 'slide', 'sheet', 'range', 'table']);
const RANGE = /^[A-Z]{1,3}[0-9]+:[A-Z]{1,3}[0-9]+$/;
const MAX_PAGE = 2 ** 30;
const HIDDEN = /[\p{Cc}\p{Cf}\u2028\u2029]/gu;

const text = (v: unknown): v is string => typeof v === 'string' && v !== '' && new TextEncoder().encode(v).length <= 500 && !v.includes('\u0000');
const pos = (v: unknown): v is number => typeof v === 'number' && Number.isInteger(v) && v >= 1 && v <= MAX_PAGE;

/** the locator when v is one (the contract's shape and bounds), else undefined: an unknown field, a wrong type or an empty object is not a locator */
export function readLocator(v: unknown): KbLocator | undefined {
  if (!v || typeof v !== 'object' || Array.isArray(v)) return undefined;
  const o = v as Record<string, unknown>;
  const keys = Object.keys(o);
  if (keys.length === 0 || keys.some((k) => !KEYS.has(k))) return undefined;
  const out: KbLocator = {};
  if ('headings' in o) {
    if (!Array.isArray(o.headings) || o.headings.length === 0 || o.headings.length > 16 || !o.headings.every(text)) return undefined;
    out.headings = [...(o.headings as string[])];
  }
  if ('page' in o) { if (!pos(o.page)) return undefined; out.page = o.page; }
  if ('slide' in o) { if (!pos(o.slide)) return undefined; out.slide = o.slide; }
  if ('sheet' in o) { if (!text(o.sheet)) return undefined; out.sheet = o.sheet; }
  if ('range' in o) { if (typeof o.range !== 'string' || !RANGE.test(o.range)) return undefined; out.range = o.range; }
  if ('table' in o) { if (!text(o.table)) return undefined; out.table = o.table; }
  return out;
}

/** whether two locators say the same place: the same fields with the same values (strict about types), the heading path in the same order, the keys in any order */
export function sameLocator(a: unknown, b: unknown): boolean {
  const x = readLocator(a);
  const y = readLocator(b);
  if (!x || !y) return false;
  const kx = Object.keys(x).sort();
  const ky = Object.keys(y).sort();
  if (kx.length !== ky.length || kx.some((k, i) => k !== ky[i])) return false;
  return kx.every((k) => {
    const p = (x as Record<string, unknown>)[k];
    const q = (y as Record<string, unknown>)[k];
    return Array.isArray(p) ? Array.isArray(q) && p.length === q.length && p.every((h, i) => h === q[i]) : p === q;
  });
}

const clean = (s: string) => s.replace(HIDDEN, '').replace(/\s+/g, ' ').trim();

/** a place in a line for a person: "总则 › 适用范围 · 第 3 页"; every string cleaned of control and bidirectional characters, the line cut at 300 characters */
export function describeLocator(l: KbLocator): string {
  const parts: string[] = [];
  if (l.headings?.length) parts.push(l.headings.map(clean).filter(Boolean).join(' › '));
  if (l.page) parts.push(`第 ${l.page} 页`);
  if (l.slide) parts.push(`第 ${l.slide} 张幻灯片`);
  if (l.sheet) parts.push(`工作表 ${clean(l.sheet)}`);
  if (l.range) parts.push(l.range);
  if (l.table) parts.push(`表 ${clean(l.table)}`);
  const line = parts.filter(Boolean).join(' · ');
  const chars = Array.from(line);
  return chars.length <= 300 ? line : chars.slice(0, 299).join('') + '…';
}
