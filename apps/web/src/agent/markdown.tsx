import { memo, useState } from 'react';
import type { ReactNode } from 'react';
import { Bracketed, citeMark, entryId, focusEntry } from '../Sources.tsx';
import type { CiteInfo } from '../Sources.tsx';

// The Markdown an agent writes, rendered as React elements - never as HTML strings, so nothing the model
// or a tool returned can become script or markup (the shell's CSP forbids inline script anyway). Covers
// what answers use: paragraphs, headings, lists, quotes, fenced code (with a copy button), tables, rules,
// and inline code, emphasis, strikethrough and http(s) links.

/** `cites`: the run's citation info (D34); without it a [n] is only text. Drawn again only when one of the two changes (D85): a delta changes one block of a conversation */
export const Markdown = memo(function Markdown({ text, cites }: { text: string; cites?: CiteInfo | null }) {
  return <div className="md">{renderBlocks(text, cites ?? undefined)}</div>;
});

const FENCE = /^\s*(```|~~~)\s*([\w+-]*)\s*$/;
const HEADING = /^(#{1,6})\s+(.+?)\s*#*\s*$/;
const RULE = /^\s*([-*_])(\s*\1){2,}\s*$/;
const ITEM = /^(\s*)([-*+]|\d+[.)])\s+(.*)$/;
const QUOTE = /^\s*>\s?(.*)$/;
const TABLE_SEP = /^\s*\|?\s*:?-{2,}:?\s*(\|\s*:?-{2,}:?\s*)*\|?\s*$/;

export function renderBlocks(text: string, cites?: CiteInfo): ReactNode[] {
  const lines = text.replace(/\r\n?/g, '\n').split('\n');
  const out: ReactNode[] = [];
  let i = 0;
  let key = 0;
  const k = () => `b${key++}`;
  while (i < lines.length) {
    const line = lines[i];
    if (line.trim() === '') { i++; continue; }
    const fence = FENCE.exec(line);
    if (fence) {
      const code: string[] = [];
      i++;
      while (i < lines.length && !(lines[i].trim().startsWith(fence[1]) && lines[i].trim().length <= fence[1].length + 1)) code.push(lines[i++]);
      i++; // the closing fence (or the end)
      out.push(<CodeBlock key={k()} lang={fence[2]} code={code.join('\n')} />);
      continue;
    }
    const h = HEADING.exec(line);
    if (h) {
      const level = Math.min(h[1].length + 2, 6); // an answer's title is a section of the page, not of the document
      out.push(createHeading(level, k(), inline(h[2], cites)));
      i++;
      continue;
    }
    if (RULE.test(line)) { out.push(<hr key={k()} />); i++; continue; }
    if (QUOTE.test(line)) {
      const q: string[] = [];
      while (i < lines.length && QUOTE.test(lines[i])) q.push(QUOTE.exec(lines[i++])![1]);
      out.push(<blockquote key={k()}>{renderBlocks(q.join('\n'), cites)}</blockquote>);
      continue;
    }
    if (ITEM.test(line)) {
      const items: { indent: number; ordered: boolean; text: string }[] = [];
      while (i < lines.length && (ITEM.test(lines[i]) || (items.length && /^\s{2,}\S/.test(lines[i]) && !FENCE.test(lines[i])))) {
        const m = ITEM.exec(lines[i]);
        if (m) items.push({ indent: m[1].length, ordered: /\d/.test(m[2]), text: m[3] });
        else items[items.length - 1].text += '\n' + lines[i].trim(); // a continuation line
        i++;
      }
      out.push(renderList(items, 0, k, cites));
      continue;
    }
    if (line.includes('|') && i + 1 < lines.length && TABLE_SEP.test(lines[i + 1])) {
      const rows: string[][] = [cells(line)];
      i += 2;
      while (i < lines.length && lines[i].includes('|') && lines[i].trim() !== '') rows.push(cells(lines[i++]));
      const [head, ...body] = rows;
      // a column is set to the right when all it holds is numbers
      const right = head.map((_, j) => { const held = body.map((row) => row[j] ?? '').filter((c) => !NO_VALUE.test(c)); return held.length > 0 && held.every(isNumber); });
      const cell = (c: string, j: number) => `${isNumber(c) ? 'md-num' : ''} ${right[j] ? 'md-right' : ''}`.trim() || undefined;
      out.push(
        <div key={k()} className="md-table">
          <table>
            <thead><tr>{head.map((c, j) => <th key={j} className={cell(c, j)}>{inline(c, cites)}</th>)}</tr></thead>
            <tbody>{body.map((r, ri) => <tr key={ri}>{r.map((c, j) => <td key={j} className={cell(c, j)}>{inline(c, cites)}</td>)}</tr>)}</tbody>
          </table>
        </div>,
      );
      continue;
    }
    const p: string[] = [];
    while (i < lines.length && lines[i].trim() !== '' && !FENCE.test(lines[i]) && !HEADING.test(lines[i]) && !ITEM.test(lines[i]) && !QUOTE.test(lines[i]) && !RULE.test(lines[i])) p.push(lines[i++]);
    out.push(<p key={k()}>{p.flatMap((l, j) => (j ? [<br key={`br${j}`} />, ...inline(l, cites)] : inline(l, cites)))}</p>);
  }
  return out;
}

function createHeading(level: number, key: string, children: ReactNode[]) {
  switch (level) {
    case 3: return <h3 key={key}>{children}</h3>;
    case 4: return <h4 key={key}>{children}</h4>;
    case 5: return <h5 key={key}>{children}</h5>;
    default: return <h6 key={key}>{children}</h6>;
  }
}

function cells(row: string): string[] {
  const t = row.trim().replace(/^\|/, '').replace(/\|$/, '');
  return t.split(/(?<!\\)\|/).map((c) => c.trim().replace(/\\\|/g, '|'));
}

// A cell is a number (D63) when, without emphasis around it and citation marks after it, it is at most 24 characters: a sign, a currency (a symbol or one
// of these codes), digits with , and . between them, and a percent sign, 万, 亿, 元 or a currency after them; accountants' brackets may stand around it.
// The answer chooses between two classes of this file and gives neither.
const CODE = '(?:CNY|RMB|USD|EUR|GBP|JPY|HKD|TWD|KRW|SGD|AUD|CAD|CHF|INR|THB|VND|AED|(?:US|HK)?[$€£¥￥₩₹])';
const NUMBER = new RegExp(`^\\(?[+\\-−±]?\\s?${CODE}?\\s?[+\\-−]?\\d[\\d,.]*\\s?(?:[%‰]|[万亿]?元?|${CODE})\\)?$`);
const NO_VALUE = /^(?:[-–—/]*|n\/a)$/i;
function isNumber(cell: string): boolean {
  const t = cell.replace(/(?:\s*\[[\d, ]+\])+$/, '').replace(/^(?:\*\*|__|[*`])|(?:\*\*|__|[*`])$/g, '').trim();
  return t.length <= 24 && NUMBER.test(t);
}

function renderList(items: { indent: number; ordered: boolean; text: string }[], from: number, k: () => string, cites?: CiteInfo): ReactNode {
  const base = items[from].indent;
  const ordered = items[from].ordered;
  const children: ReactNode[] = [];
  let i = from;
  while (i < items.length && items[i].indent >= base) {
    const item = items[i];
    const nested: typeof items = [];
    let j = i + 1;
    while (j < items.length && items[j].indent > base) nested.push(items[j++]);
    children.push(
      <li key={k()}>
        {inline(item.text, cites)}
        {nested.length > 0 && renderList(nested, 0, k, cites)}
      </li>,
    );
    i = j;
  }
  return ordered ? <ol key={k()}>{children}</ol> : <ul key={k()}>{children}</ul>;
}

const INLINE = /(`[^`\n]+`|\*\*[^*\n]+\*\*|__[^_\n]+__|~~[^~\n]+~~|\*[^*\s][^*\n]*\*|\[[^\]\n]+\]\(https?:\/\/[^)\s]+\)|https?:\/\/[^\s<>()]+[^\s<>().,;:!?'"])/g;

/** inline Markdown of one line, as React nodes (text nodes carry the model's words verbatim) */
export function inline(text: string, cites?: CiteInfo): ReactNode[] {
  const out: ReactNode[] = [];
  let last = 0;
  let n = 0;
  for (const m of text.matchAll(INLINE)) {
    const s = m[0];
    const at = m.index ?? 0;
    if (at > last) out.push(...withMarks(text.slice(last, at), cites, `t${n}`));
    last = at + s.length;
    const key = `i${n++}`;
    if (s.startsWith('`')) out.push(<code key={key}>{s.slice(1, -1)}</code>);
    else if (s.startsWith('**') || s.startsWith('__')) out.push(<strong key={key}>{inline(s.slice(2, -2), cites)}</strong>);
    else if (s.startsWith('~~')) out.push(<del key={key}>{inline(s.slice(2, -2), cites)}</del>);
    else if (s.startsWith('*')) out.push(<em key={key}>{inline(s.slice(1, -1), cites)}</em>);
    else if (s.startsWith('[')) {
      const close = s.indexOf('](');
      out.push(<a key={key} href={s.slice(close + 2, -1)} target="_blank" rel="noopener noreferrer">{inline(s.slice(1, close))}</a>);
    } else out.push(<a key={key} href={s} target="_blank" rel="noopener noreferrer">{s}</a>);
  }
  if (last < text.length) out.push(...withMarks(text.slice(last), cites, 'te'));
  return out;
}

// A group of numbers in square brackets, as idp-host reads it (D49): [3], [1, 2]; no leading zero, at most six digits.
const MARK = /\[([1-9][0-9]{0,5}(?:[ \t]*,[ \t]*[1-9][0-9]{0,5})*)\]/g;
const MARK_ALONE = /^\[([1-9][0-9]{0,5}(?:[ \t]*,[ \t]*[1-9][0-9]{0,5})*)\]$/;

/** the "]" at start-1 closes a group of numbers ([1][2]), not a text in brackets ([see][1] is a reference link) */
function followsNumericMark(text: string, start: number): boolean {
  const open = text.lastIndexOf('[', start - 2);
  return open >= 0 && MARK_ALONE.test(text.slice(open, start));
}

/**
 * One stretch of plain words: each [n] that the D49 grammar counts becomes a mark (a link to the run's entry, or, for a number the
 * lists do not explain, a plain element that says so and links nowhere); everything else stays the text it was. A number glued to an
 * ASCII letter, digit or underscore (array[3]) counts only when the run's lists hold it; one glued to CJK text counts as any other.
 */
function withMarks(text: string, cites: CiteInfo | undefined, key: string): ReactNode[] {
  if (!cites || !text.includes('[')) return [text];
  const out: ReactNode[] = [];
  let last = 0;
  let prevEnd = -1;
  let prevGlued = false;
  let m = 0;
  const flush = (to: number) => { if (to > last) out.push(text.slice(last, to)); };
  for (const hit of text.matchAll(MARK)) {
    const start = hit.index ?? 0;
    const end = start + hit[0].length;
    if (text[end] === '(') continue; // a Markdown link
    let glued = false;
    if (start > 0) {
      const prev = text[start - 1];
      if (prev === ']') {
        if (!followsNumericMark(text, start)) continue; // [text][1]
        glued = start === prevEnd && prevGlued; // growth[1][2]: the second goes with the first
      } else if (/[A-Za-z0-9_]/.test(prev)) glued = true;
    }
    prevEnd = end;
    prevGlued = glued;
    const ns = hit[1].split(',').map(Number);
    if (cites.provisional && !ns.some((n) => cites.byN.has(n))) continue; // not a word on it yet: as it was written (D84)
    flush(start);
    last = end;
    for (const n of ns) {
      const mark = citeMark(cites, n, glued);
      if (!mark) { out.push(`[${n}]`); continue; }
      const id = entryId(cites.runId, n);
      const k = `${key}m${m++}`;
      if (mark.status === 'listed' || mark.status === 'conflict') {
        out.push(
          <a key={k} className={`cite cite-${mark.status}`} data-cite={String(n)} data-status={mark.status} href={`#${id}`} aria-label={mark.label}
            onClick={(e) => { e.preventDefault(); focusEntry(id); }}><Bracketed n={n} /></a>,
        );
      } else {
        out.push(<span key={k} className={`cite cite-${mark.status}`} data-cite={String(n)} data-status={mark.status} role="note" aria-label={mark.label}><Bracketed n={n} /></span>);
      }
    }
  }
  flush(text.length);
  return out;
}

export function CodeBlock({ lang, code }: { lang?: string; code: string }) {
  const [copied, setCopied] = useState(false);
  const copy = async () => {
    try {
      await navigator.clipboard.writeText(code);
      setCopied(true);
      setTimeout(() => setCopied(false), 1500);
    } catch { /* no clipboard: the text is still selectable */ }
  };
  return (
    <div className="codeblock">
      <div className="codeblock-head">
        <span className="mono">{lang || 'text'}</span>
        <button type="button" className="ghost" onClick={copy} aria-label="复制代码">{copied ? '已复制' : '复制'}</button>
      </div>
      <pre><code>{code}</code></pre>
    </div>
  );
}
