// What the member is told of an address before the browser may open it (ADR-0001 D105-D109). A page the agent has read may have talked it into putting data
// into that address, and for a run that has read internal data the address is the one way out through the browser: the member's look at it is the control.
// So everything here comes from what idp-host will carry out, nothing is shortened or made to look better, and what is not known counts as what needs the
// most care. Pure functions; BrowseCard.tsx draws what they say.

const TOOLS = ['browser__browser_open', 'browser__browser_navigate'];
/** whether the member confirms an address when a call of the tool waits for them; by the whole name, any other tool keeps the card it has */
export const opensAddress = (tool: string): boolean => TOOLS.includes(tool);

/** what idp-host said when it asked, as it came: the value of confirmation.required, or the interrupt that stands in for it and says less */
export interface Asked { arguments?: unknown; internalDataRead?: unknown; addressOrigin?: unknown; argumentOrigins?: unknown }

/** a part of the address, decoded: where it stands, the name when it is a parameter, and what it says (absent for a parameter without a =) */
export interface Part { where: string; name?: string; text?: string }

export interface Opening {
  /** as the browser reads the address, in punycode; with the port when it is not the scheme's own */
  host: string;
  /** the argument itself */
  address: string;
  encrypted: boolean;
  /** the run counts as having read internal data: the browser opens this page and goes no further */
  read: boolean;
  /** a page gave the address and the agent chose it after that: which of a page's addresses is opened tells the site something as well */
  chosen?: true;
  /** every part, the host among them, when the agent wrote the address or took it from internal data after that */
  parts?: Part[];
}

/** what a waiting call would open, or null when that cannot be told: then there is nothing the member could allow */
export function readOpening(asked: Asked | undefined): Opening | null {
  // what is no object has no such name; "url" and "URL" in one: one would be read here and the other opened
  const named = Object.entries((asked?.arguments ?? {}) as object).filter(([name]) => name.toLowerCase() === 'url');
  const [name, address] = named[0] ?? [];
  if (named.length !== 1 || name !== 'url' || typeof address !== 'string') return null;
  let url: URL;
  try { url = new URL(address); } catch { return null; }
  if (url.protocol !== 'https:' && url.protocol !== 'http:') return null;
  const read = asked?.internalDataRead !== false;
  const from = read && asked?.addressOrigin !== 'member' ? (asked?.addressOrigin === 'page' ? { chosen: true as const } : { parts: partsOf(url) }) : {};
  return { host: url.host, address, encrypted: url.protocol === 'https:', read, ...from };
}

function partsOf(url: URL): Part[] {
  const parts: Part[] = [{ where: '网站', text: url.host }]; // first: a subdomain carries data as well as a path does
  if (url.username || url.password) parts.push({ where: '用户信息', text: decoded(url.username + (url.password && `:${url.password}`)) });
  const path = url.pathname.slice(1).split('/');
  if (path.at(-1) === '') path.pop(); // the / at the end is no segment; an empty one before it is
  path.forEach((s, i) => parts.push({ where: `路径 ${i + 1}`, text: decoded(s) }));
  if (url.search) url.search.slice(1).split('&').forEach((s, i) => {
    const at = s.indexOf('=');
    parts.push({ where: `参数 ${i + 1}`, name: decoded(at < 0 ? s : s.slice(0, at)), ...(at < 0 ? {} : { text: decoded(s.slice(at + 1)) }) });
  });
  if (url.hash) parts.push({ where: '片段', text: decoded(url.hash.slice(1)) });
  return parts;
}

/** how many characters the parts say */
export const lengthOf = (parts: Part[]): number => parts.reduce((n, p) => n + [...(p.name ?? '') + (p.text ?? '')].length, 0);

/** percent-encoding undone once, one character at a time: a byte that belongs to none stays as it is, and does not keep the rest from being read. A + stays a +.
 * Only the usual way to write a character is undone: %6e for an n, or %e4%B8%8a for 上, is a choice, and data can stand in many of them, so they stay in sight */
export const decoded = (s: string): string => s.replace(/%[0-7][\da-f]|%[cd][\da-f]%[89ab][\da-f]|%e[\da-f](?:%[89ab][\da-f]){2}|%f[\da-f](?:%[89ab][\da-f]){3}/gi, (c) => {
  try { const d = decodeURIComponent(c); return encodeURIComponent(d) === c || c === '%27' ? d : c; } catch { return c; } });

// What has no picture of its own, or changes how its neighbours look: control, format, private and unassigned characters, those a font leaves out, every
// blank but a plain space between two words, and a mark on top of three others.
const UNSEEN = /[\p{C}\p{Zl}\p{Zp}\p{Default_Ignorable_Code_Point}\u2800]|(?! )\p{Zs}|^ | $| (?= )|(?<= ) |(?<=\p{M}{3})\p{M}/gu;

/** \u{202E} for the character */
export const escaped = (c: string): string => `\\u{${c.codePointAt(0)!.toString(16).toUpperCase()}}`;
/** the text with an escape for every character that would not be seen or would do something instead of standing there */
export const visible = (s: string): string => s.replace(UNSEEN, escaped);
