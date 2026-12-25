// What the member is told of a web form before the browser submits it (ADR-0001 D110-D117). The page that wrote the form is hostile, and what is allowed here
// is sent and cannot be taken back. idp-browser and this card keep one table of what the arguments look like (docs/adr/browser-forms-design.md 3.3 of the
// platform), and both keep it to the letter: a form that does not fit it in one place is not shown in the others, it can only be refused. Pure functions;
// FormCard.tsx draws what they say.

import { escaped, opensAddress } from './browse.ts';
import type { Asked } from './browse.ts';

/** whether the member confirms a form when a call of the tool waits for them; by the whole name, as opensAddress */
export const submitsForm = (tool: string): boolean => tool === 'browser__browser_submit';
/** the tools whose card shows what idp-host will carry out, never what the model was heard to write (D105, D110) */
export const hasOwnCard = (tool: string): boolean => opensAddress(tool) || submitsForm(tool);

/** where a value comes from, in words; careful: it has to strike the eye */
export interface Origin { words: string; careful: boolean }
/** a value as the page shows it (a tick has none), what is sent when that is something else, and its origin, which the page's own choices have none of */
export interface Sent { text?: string; sends?: string; origin?: Origin }
export interface Field { label: string; values: Sent[] }

export interface Submission {
  /** as the browser reads the address, in punycode; with the port when it is not the scheme's own */
  host: string;
  /** the arguments themselves */
  address: string;
  page: string;
  /** a GET form: what is filled in goes into the address, after what the card shows of it */
  query: boolean;
  title?: string;
  /** the words of the button, and what it sends of its own, name=value: a button that says 提交 may say delete to the site */
  button?: { label: string; sends?: string };
  /** the run counts as having read internal data */
  read: boolean;
  /** the same content was submitted today, and whether an answer came */
  repeat?: string;
  fields: Field[];
  /** how many of the fields strike the eye */
  careful: number;
  blank: string[];
  /** how many more there are than the names above, here and below */
  blankMore: number;
  preset: Field[];
  added: { name: string; value?: string; length?: number }[];
  addedMore: number;
}

const unclear = (): never => { throw new Error('not a form this card understands'); };
const text = (v: unknown): string => (typeof v === 'string' ? v : unclear());
const word = (v: unknown): string => text(v) || unclear();
const count = (v: unknown): number => (Number.isSafeInteger(v) && (v as number) > 0 ? (v as number) : unclear());
const oneOf = (v: unknown, ...words: string[]): string => (words.includes(v as string) ? (v as string) : unclear());
const list = <T>(v: unknown, read: (v: unknown, i: number) => T, most = Infinity, least = 1): T[] => (
  Array.isArray(v) && v.length >= least && v.length <= most ? v.map(read) : unclear());
const secure = (v: unknown): URL => { const url = new URL(text(v)); return url.protocol === 'https:' ? url : unclear(); };

/** an object with all of these keys, perhaps some of those, and no other: a key that is passed over here, "Value" beside "value", may be the one that counts there */
function keyed(v: unknown, must: string[], may: string[] = []): Record<string, unknown> {
  const names = Object.keys(v as object); // what is no object has not these names, or throws
  return must.every((k) => names.includes(k)) && names.every((k) => must.includes(k) || may.includes(k)) ? (v as Record<string, unknown>) : unclear();
}

/** what a waiting call would submit, or null when anything of it is not understood: then there is nothing the member could allow */
export function readForm(asked: Asked | undefined): Submission | null {
  try { return submission(asked); } catch { return null; }
}

function submission(asked: Asked | undefined): Submission {
  const a = keyed(asked?.arguments, ['session', 'page', 'url', 'form', 'method', 'fields'],
    ['title', 'button', 'blank', 'blankMore', 'preset', 'added', 'addedMore', 'repeat']);
  const read = asked?.internalDataRead !== false;
  const origins = asked?.argumentOrigins as Record<string, unknown> | null | undefined;
  /** reads one that need not be there */
  const maybe = <T>(key: string, as: (v: unknown) => T): T | undefined => (key in a ? as(a[key]) : undefined);

  word(a.session); word(a.form); secure(a.page); // the member is not shown the first two: they are numbers of idp-browser's
  const query = oneOf(a.method, 'GET', 'POST') === 'GET';
  const address = text(a.url);
  const { host } = secure(address);
  if ((query ? /[?#]/ : /#/).test(address)) unclear(); // idp-browser leaves them out, for they are not what is sent

  const fields = list(a.fields, (v, i): Field => {
    const field = readField(v, ['field', 'label', 'kind'], ['text', 'choice', 'choices', 'tick']);
    const at = (key: string, j: number): unknown => origins?.[`/fields/${i}/${key}${field.kind === 'choices' ? `/${j}` : ''}`];
    return { label: field.label, values: field.values.map((value, j): Sent => {
      // as idp-host judges a string: that it stands in internal data comes before all else, and what is sent may, though what the page shows for it does not
      const from = at('sends', j) === 'internal' ? 'internal' : at('value', j);
      // a tick has no value to speak of, but which box is ticked tells the site something too: a run that knew internal data has to be looked at (D114)
      return field.kind === 'tick' && !read && from !== 'internal' ? value : { ...value, origin: originOf(from, read) };
    }) };
  }, Infinity, 0);
  const blank = maybe('blank', (v) => list(v, text, 20)), added = maybe('added', (v) => list(v, readAdded, 40));
  return {
    host, address, page: text(a.page), query, read, fields,
    careful: fields.filter((f) => f.values.some((v) => v.origin?.careful)).length,
    title: maybe('title', word), button: maybe('button', readButton), repeat: maybe('repeat', (v) => oneOf(v, 'answered', 'unknown')),
    blank: blank ?? [], blankMore: maybe('blankMore', (v) => (blank ? count(v) : unclear())) ?? 0,
    preset: maybe('preset', (v) => list(v, (p) => readField(p, ['label', 'kind'], ['choice', 'choices', 'tick']), 20)) ?? [],
    added: added ?? [], addedMore: maybe('addedMore', (v) => (added ? count(v) : unclear())) ?? 0,
  };
}

function readButton(v: unknown): Submission['button'] {
  const b = keyed(v, ['field', 'label'], ['sends']);
  word(b.field);
  return { label: text(b.label), sends: 'sends' in b ? word(b.sends) : undefined };
}

function readAdded(v: unknown): Submission['added'][number] {
  const o = keyed(v, ['name'], ['value', 'length']), name = text(o.name);
  if (('value' in o) === ('length' in o)) unclear();
  if ('length' in o) return { name, length: count(o.length) };
  const value = text(o.value);
  return [...value].length <= 40 ? { name, value } : unclear();
}

/** a field, or a choice of the page's own: its kind says which keys it has; sends is there only when it says something else than the value */
function readField(v: unknown, must: string[], kinds: string[]): Field & { kind: string } {
  const kind = oneOf((v as { kind?: unknown }).kind, ...kinds);
  const f = kind === 'tick' ? keyed(v, [...must, 'sends']) : keyed(v, [...must, 'value'], kind === 'text' ? [] : ['sends']);
  if ('field' in f) word(f.field);
  const strings = (s: unknown): string[] => (kind === 'choices' ? list(s, text) : [text(s)]);
  const shown = 'value' in f ? strings(f.value) : undefined, sends = 'sends' in f ? strings(f.sends) : undefined;
  if (shown && sends && (shown.length !== sends.length || shown.every((s, i) => s === sends[i]))) unclear();
  return { kind, label: text(f.label), values: (shown ?? sends!).map((_, i): Sent => (
    { text: shown?.[i], sends: sends && sends[i] !== shown?.[i] ? sends[i] : undefined })) };
}

const UNKNOWN = ['看不出来历，请当心', '看不出来历，请当心'];
/** by what idp-host says of a string: the words, and those for a run that has read internal data. None says that all is well */
const ORIGINS = new Map<unknown, string[]>([
  ['member', ['你在对话里写过', '你在对话里写过']],
  ['internal', ['内部数据里有', '内部数据里有']],
  ['page', ['网页上有', '网页上有，由智能体在读过内部数据之后挑的']],
  ['agent', ['智能体写的', '智能体写的，可能含有内部数据']],
  ['short', ['太短，看不出来历', '太短，看不出来历，可能是内部数据']],
]);

/** after internal data was read only what the member wrote does not strike the eye: a page can list every number backwards and ask which of them it is */
function originOf(said: unknown, read: boolean): Origin {
  const [plain, after] = ORIGINS.get(said) ?? UNKNOWN;
  return { words: read ? after : plain, careful: read ? said !== 'member' : said === 'internal' || !ORIGINS.has(said) };
}

/** a name of the page as it may stand in the card's quotes: with one of its own it could close them, and go on in what would read as the card's words */
export const quotable = (s: string): string => s.replace(/[\u201c-\u201f\u301d-\u301f\uff02]/g, escaped);

/** a text line by line, a run of empty lines as how many they are: a thousand of them would push what follows out of sight. However a line break is written, the
 * site gets the same one. A line of blanks is not empty: it is sent, and visible() shows what is in it */
export function linesOf(s: string): (string | number)[] {
  const lines: (string | number)[] = [];
  for (const line of s.split(/\r\n?|\n/)) {
    const last = lines.at(-1);
    if (line || typeof last !== 'number') lines.push(line || 1);
    else lines[lines.length - 1] = last + 1;
  }
  return lines;
}
