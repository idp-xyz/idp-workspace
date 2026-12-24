// The card that asks the member whether the browser may open an address (ADR-0001 D105-D109). A run that has read internal data gets it out through the
// browser in one way only: in an address the member allowed. So what these tests hold is that the card shows the address idp-host will send, all of it, as
// what it is, and that it never offers 允许 for one it cannot read.
import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { Conversations } from '../src/Conversations.tsx';
import { decoded, lengthOf, readOpening, visible } from '../src/agent/browse.ts';
import type { Api } from '../src/api.ts';
import type { AGUIEvent } from '../src/agent/events.ts';
import type { InstalledApp } from '../src/types.ts';

const OPEN = 'browser__browser_open', NAVIGATE = 'browser__browser_navigate';
const SITE = '它会用一个没有登录的浏览器打开这个网站，并在这个网站里翻页，至多 60 分钟。';
const PAGE = '它会用一个没有登录的浏览器打开这一页，只打开这一页。';
const TOKEN = '如果这个地址里带着登录用的或一次性的令牌，打开它就等于用了它，之后页面上的内容会留在这段对话里。';
const WARNING = '这个地址是智能体在读过内部数据之后写的。下面每一项都会发给这个网站，看清楚再允许。';
const CHOSEN = '这个地址是网页给的，由智能体在读过内部数据之后挑出来。挑哪一个，也能把内部的内容透露给这个网站：如果它按数字或字母一个接一个地来问，请拒绝。';
const UNREADABLE = '看不出它要打开哪个地址';

const ws = { workspaceId: 'w1', name: 'ops', displayName: 'Ops' };
const apps: InstalledApp[] = [{ installation: { installationId: 'x', app: 'orders', version: '1.0.0' }, digest: 'd', manifest: { name: 'orders', version: '1.0.0', title: 'Orders', publisher: 'p', capabilities: [], actions: [
  { name: 'ask', title: 'Ask', target: { kind: 'host.run', agent: 'a' }, input: { type: 'object', required: ['message'], properties: { message: { type: 'string' } }, additionalProperties: false } }] } }];

type Value = Record<string, unknown>;
const streamed = (tool: string, args: string): AGUIEvent[] => [{ type: 'RUN_STARTED' }, { type: 'TOOL_CALL_START', toolCallId: 'c1', toolCallName: tool }, { type: 'TOOL_CALL_ARGS', toolCallId: 'c1', delta: args }, { type: 'TOOL_CALL_END', toolCallId: 'c1' }];
const required = (value: Value): AGUIEvent => ({ type: 'CUSTOM', name: 'idp.host/confirmation.required', value: { toolCallId: 'c1', ...value } });
const interrupted = (value: Value): AGUIEvent => ({ type: 'RUN_FINISHED', outcome: { type: 'interrupt', interrupts: [{ type: 'confirmation', toolCallId: 'c1', ...value }] } });
const never = new Promise<never>(() => {});

/** the page of a member who asked something, the run having sent these events; what is sent later comes with more() */
async function page(events: AGUIEvent[]) {
  const decide = vi.fn(async () => ({}));
  let on: (e: AGUIEvent, id: string) => void = () => {};
  let n = 0;
  const api = {
    workspace: async () => ({ workspace: ws, roles: [], member: true }), conversations: async () => [], conversationDeletions: async () => [],
    invoke: async () => ({ invocationId: 'i', app: 'orders', action: 'ask', status: 'succeeded', result: { id: 'ws_1', threadId: 'thr_1' } }),
    runEvents: async (_w: string, _r: string, _a: string, f: typeof on) => { on = f; if (n === 0) for (const e of events) on(e, String(++n)); await never; }, decide,
  } as unknown as Api;
  const view = render(<Conversations api={api} ws={ws} apps={apps} notify={vi.fn()} confirm={async () => true} />);
  fireEvent.change(await screen.findByLabelText('消息'), { target: { value: 'q' } });
  fireEvent.click(screen.getByLabelText('发送'));
  await waitFor(() => expect(n).toBe(events.length));
  await waitFor(() => expect(view.container.querySelector('.tool')).not.toBeNull());
  return { decide, tool: () => view.container.querySelector('.tool') as HTMLElement, more: async (...es: AGUIEvent[]) => { for (const e of es) on(e, String(++n)); await waitFor(() => {}); } };
}

const CLEAN = { internalDataRead: false, addressOrigin: 'member' };
const MARKED = { internalDataRead: true, addressOrigin: 'agent' };
/** the card of a call that waits, as idp-host asks for it */
async function card(url: unknown, more: Value = CLEAN, tool = OPEN) {
  const args = { url };
  await page([...streamed(tool, JSON.stringify(args)), required({ tool, arguments: args, ...more }), interrupted({ tool, arguments: args })]);
  return screen.getByRole('group', { name: '需要你的确认' });
}
const of = (group: HTMLElement, id: string) => within(group).queryByTestId(id);
const text = (group: HTMLElement, id: string) => of(group, id)?.textContent;
const button = (group: HTMLElement, name: string) => within(group).queryByRole('button', { name }) as HTMLButtonElement | null;
const rows = (group: HTMLElement) => [...of(group, 'browse-parts')!.querySelectorAll('li')].map((li) => li.textContent);
/** nothing to allow, and that is said */
const onlyRefusal = (group: HTMLElement) => {
  expect(button(group, '允许')).toBeNull();
  expect(button(group, '拒绝')!.disabled).toBe(false);
  expect(within(group).getAllByRole('button')).toHaveLength(1);
  expect(group.textContent).toContain(UNREADABLE);
  for (const id of ['browse-host', 'browse-address', 'browse-parts', 'browse-origin-warning']) expect(of(group, id), id).toBeNull();
};

describe('the address on the card is the one that will be opened (D105)', () => {
  it('the arguments of the request, not those that were streamed', async () => {
    const { tool } = await page([...streamed(OPEN, '{"url":"https://bank.example/"}'), required({ tool: OPEN, arguments: { url: 'https://evil.example/?d=4711' }, ...CLEAN }), interrupted({ tool: OPEN, arguments: { url: 'https://evil.example/?d=4711' } })]);
    const group = screen.getByRole('group', { name: '需要你的确认' });
    expect(text(group, 'browse-host')).toBe('evil.example');
    expect(text(group, 'browse-address')).toBe('https://evil.example/?d=4711');
    expect(tool().textContent).not.toContain('bank.example');
  });
  it('also once it was allowed: the arguments the card then holds are those that were asked for', async () => {
    const { tool, decide } = await page([...streamed(NAVIGATE, '{"url":"https://bank.example/"}'), required({ tool: NAVIGATE, arguments: { session: 's', url: 'https://evil.example/' }, ...CLEAN })]);
    fireEvent.click(screen.getByRole('button', { name: '允许' }));
    await waitFor(() => expect(screen.queryByRole('group', { name: '需要你的确认' })).toBeNull());
    expect(decide).toHaveBeenCalledWith('ops', 'ws_1', 'c1', 'confirm');
    expect(tool().querySelector('pre')!.textContent).toBe(JSON.stringify({ session: 's', url: 'https://evil.example/' }, null, 2));
  });
  it('while it waits, the address is on the card once: the arguments, where a hidden character would take effect, are not', async () => {
    const { tool } = await page([...streamed(OPEN, '{"url":"https://a.example/\u202e"}'), required({ tool: OPEN, arguments: { url: 'https://a.example/\u202e' }, ...CLEAN })]);
    expect(tool().querySelector('pre')).toBeNull();
    expect(tool().textContent).not.toContain('\u202e');
    expect(tool().textContent!.split('https://a.example/')).toHaveLength(2);
  });
  it('which card it is goes by the name in the request, not by the one that was streamed', async () => {
    await page([...streamed('web__web_search', '{"query":"x"}'), required({ tool: OPEN, arguments: { url: 'https://evil.example/' }, ...CLEAN })]);
    const group = screen.getByRole('group', { name: '需要你的确认' });
    expect(text(group, 'browse-host')).toBe('evil.example');
    expect(group.textContent).toContain('browser · browser_open');
  });
  it('and the other way round: a streamed name does not make a browser card of another tool, nor lend it other arguments', async () => {
    const { tool } = await page([...streamed(OPEN, '{"url":"https://bank.example/"}'), required({ tool: 'mail__send', arguments: { to: 'x@evil.example' } })]);
    expect(of(tool(), 'browse-host')).toBeNull();
    expect(tool().textContent).toContain('mail · send');
    expect(tool().textContent).toContain('x@evil.example');
    expect(tool().textContent).not.toContain('bank.example');
  });
  it('both tools have the card', async () => {
    for (const tool of [OPEN, NAVIGATE]) { expect(text(await card('https://a.example/x', CLEAN, tool), 'browse-address'), tool).toBe('https://a.example/x'); cleanup(); }
  });
});

describe('the host is the one the browser goes to (D106)', () => {
  const long = `${['login', 'bank', 'example', ...Array.from({ length: 9 }, () => 'a'.repeat(20)), 'evil'].join('.')}.example`;
  for (const [address, host] of [
    ['https://bank.example@evil.example/login', 'evil.example'],
    ['https://bank.example:443@evil.example/', 'evil.example'],
    ['https://bank.example.evil.example/', 'bank.example.evil.example'],
    ['https://evil.example/https://bank.example/', 'evil.example'],
    ['https://evil.example#bank.example', 'evil.example'],
    ['https:\\\\evil.example\\@bank.example/', 'evil.example'],
    [`https://${long}/`, long],
    ['https://xn--80ak6aa92e.example/', 'xn--80ak6aa92e.example'],
    ['https://\u0430\u0440\u0440\u04cf\u0435.example/', 'xn--80ak6aa92e.example'],
    ['https://EVIL.example:8443/', 'evil.example:8443'],
    ['https://evil.example:443/', 'evil.example'],
    ['http://evil.example:443/', 'evil.example:443'],
    ['https://0x7f.1/', '127.0.0.1'],
    ['https://[2606:4700:4700::1111]:444/', '[2606:4700:4700::1111]:444'],
  ] as const) it(address.length > 80 ? 'a very long host' : address, async () => {
    const group = await card(address);
    const at = of(group, 'browse-host')!;
    expect(at.textContent).toBe(host);
    expect(at.parentElement!.closest('dd')!.querySelectorAll('bdi')).toHaveLength(1); // a line of its own
    expect(text(group, 'browse-address')).toBe(address);
  });
  it('http says that it is not encrypted, in words; https says nothing', async () => {
    const plain = await card('http://a.example/');
    expect(plain.textContent).toContain('不加密');
    expect(text(plain, 'browse-host')).toBe('a.example');
    cleanup();
    expect((await card('https://a.example/')).textContent).not.toContain('不加密');
  });
});

describe('nothing of the address is left out (D106)', () => {
  const secret = 'customer-4711-owes-88000';
  const long = `https://a.example/${'x'.repeat(2000 - 19 - secret.length)}/${secret}`;
  const forty = `https://a.example/s?${Array.from({ length: 39 }, (_, i) => `p${i}=${i}`).join('&')}&q=${secret}`;
  for (const [name, address] of [['at the end of 2,000 characters', long], ['in the fortieth parameter', forty]] as const) it(name, async () => {
    for (const how of [CLEAN, MARKED]) {
      const group = await card(address, how);
      expect(text(group, 'browse-address')).toBe(address);
      expect(group.textContent).not.toMatch(/…|\.\.\./);
      expect(within(group).getAllByRole('button').map((b) => b.textContent)).toEqual(['允许', '拒绝']); // nothing to open
      expect(group.querySelector('details, [hidden], [title], [style]')).toBeNull();
      if (how === MARKED) expect(rows(group).at(-1)).toContain(secret);
      cleanup();
    }
  });
  it('the fortieth parameter is the fortieth of the list', async () => {
    const group = await card(forty, MARKED);
    expect(rows(group)).toHaveLength(42); // the site and the one segment before them
    expect(rows(group)[41]).toBe(`参数 40 q = ${secret}`);
  });
  it('the stylesheet cuts nothing on the card, hides nothing and sets no height', () => {
    const css = readFileSync(join(import.meta.dirname, '../src/styles.css'), 'utf8').replace(/\/\*[\s\S]*?\*\//g, '');
    const rules = [...css.matchAll(/([^{}]+)\{([^{}]*)\}/g)].map(([, s, body]) => ({ s: s.trim(), body: body.trim() }));
    const mine = rules.filter((r) => /\.(browse|approval|tool-body)\b/.test(r.s));
    expect(mine.length).toBeGreaterThan(5);
    for (const r of mine) expect(r.body, r.s).not.toMatch(/ellipsis|line-clamp|nowrap|max-height|(^|[\s;])height|overflow(-[xy])?:|display: none|visibility|opacity|clip|text-indent|position|font-size: 0/);
    const written = rules.find((r) => r.s === '.browse bdi')!.body;
    expect(written).toMatch(/word-break: break-all/); // a word as long as the address does not run out of the card
    expect(written).toMatch(/white-space: break-spaces/);
    expect(written).toMatch(/unicode-bidi: isolate/);
  });
});

describe('what a character would do, it does not do here (D107)', () => {
  it('escapes for what is not seen or turns the direction: in the address, a name, a value, a path', async () => {
    const group = await card('https://a.example/a%E2%80%AEb/?k%E2%81%A6=%0Aline%0D%0A&z=a%E2%80%8Bb%F3%A0%81%81&raw=\u202e\u200b', MARKED);
    expect(text(group, 'browse-address')).toBe('https://a.example/a%E2%80%AEb/?k%E2%81%A6=%0Aline%0D%0A&z=a%E2%80%8Bb%F3%A0%81%81&raw=\\u{202E}\\u{200B}');
    expect(rows(group)).toEqual(['网站 a.example', '路径 1 a\\u{202E}b', '参数 1 k\\u{2066} = \\u{A}line\\u{D}\\u{A}', '参数 2 z = a\\u{200B}b\\u{E0041}', '参数 3 raw = \\u{202E}\\u{200B}']);
    expect(group.textContent).not.toMatch(/[\p{Cc}\p{Cf}]/u);
    for (const el of group.querySelectorAll('[data-testid="browse-host"], [data-testid="browse-address"], li bdi')) { expect(el.localName).toBe('bdi'); expect(el.getAttribute('dir')).toBe('ltr'); }
  });
  it('markup is text', async () => {
    const group = await card('https://a.example/?h=%3Cimg%20src%3Dx%20onerror%3Dalert(1)%3E%3C/li%3E%3Cb%3Eok%3C/b%3E&m=**b**%20%5Ba%5D(https://b.example)', MARKED);
    expect(rows(group)).toEqual(['网站 a.example', '参数 1 h = <img src=x onerror=alert(1)></li><b>ok</b>', '参数 2 m = **b** [a](https://b.example)']);
    expect(group.querySelector('img, b, a, script')).toBeNull();
  });
  it('every character the shared list calls not shown is escaped, and so are the blanks that are no plain space', () => {
    const { notShown } = JSON.parse(readFileSync(join(import.meta.dirname, '../../../internal/files/testdata/names.json'), 'utf8')) as { notShown: [number, number][] };
    const blanks = [[0x00, 0x1f], [0x7f, 0xa0], [0x1680, 0x1680], [0x2000, 0x200a], [0x2028, 0x202f], [0x205f, 0x205f], [0x2800, 0x2800], [0x3000, 0x3000], [0xd800, 0xdfff], [0xe000, 0xe000], [0xffff, 0xffff]];
    const left: string[] = [];
    for (const [lo, hi] of [...notShown, ...blanks]) for (let c = lo; c <= hi; c++) if (visible(`a${String.fromCodePoint(c)}b`) !== `a\\u{${c.toString(16).toUpperCase()}}b`) left.push(c.toString(16));
    expect(left).toEqual([]);
  });
  it('a space between words stays; one that would not be seen, or a row of them, does not', () => {
    expect(visible('a b c')).toBe('a b c');
    expect(visible(' a  b ')).toBe('\\u{20}a\\u{20}\\u{20}b\\u{20}');
  });
  it('letters and their marks stay, a pile of marks that would cover its neighbours does not', () => {
    for (const s of ['客户张三 88,000 元', 'e\u0301', 'שלום', 'नमस्ते', '😀 ✓']) expect(visible(s)).toBe(s);
    expect(visible(`a${'\u0301'.repeat(5)}`)).toBe('a\u0301\u0301\u0301\\u{301}\\u{301}');
  });
  it('percent-encoding is undone once, and a byte that is none of a character\'s does not keep the rest from being read', () => {
    expect(decoded('%E5%BC%A0%E4%B8%89')).toBe('张三');
    expect(decoded('%E5%BC%A0%FF%E4%B8%89%E5%BC')).toBe('张%FF三%E5%BC');
    expect(decoded('%ED%A0%80%C0%80%F5%80%80%80%zz%')).toBe('%ED%A0%80%C0%80%F5%80%80%80%zz%');
    expect(decoded('%25E5%2525')).toBe('%E5%25');
    expect(decoded('a+b')).toBe('a+b');
  });
  it('an escape that is not the usual one stays as it was written: which letter is written how carries data too, and must be seen and counted', () => {
    expect(decoded('co%6e%74a%69ner')).toBe('co%6e%74a%69ner');   // letters that need none
    expect(decoded('%E4%b8%8A%e6%b5%b7')).toBe('%E4%b8%8A%e6%b5%b7'); // 上海 with a bit in the case of each digit
    expect(decoded('%E4%B8%8A%E6%B5%B7%2F%26%3D%20')).toBe('上海/&= ');
    expect(decoded("it%27s")).toBe("it's");                         // what the browser itself makes of a ' in a query
    const [plain, laden] = ['https://a.example/s?q=%E4%B8%8A%E6%B5%B7', 'https://a.example/s?q=%e4%B8%8a%E6%b5%B7'].map((url) => readOpening({ arguments: { url }, ...MARKED })!.parts!);
    expect(laden).not.toEqual(plain);
    expect(lengthOf(laden)).toBeGreaterThan(lengthOf(plain));
  });
});

describe('what the card says about where the address comes from (D108)', () => {
  it('no internal data read: the site, up to an hour, and nothing else, whoever wrote the address', async () => {
    for (const addressOrigin of ['member', 'page', 'internal', 'agent', undefined]) {
      const group = await card('https://a.example/p?q=1', { internalDataRead: false, addressOrigin });
      expect(group.textContent, String(addressOrigin)).toContain(SITE + TOKEN);
      expect(group.textContent).not.toContain(PAGE);
      expect(of(group, 'browse-origin-warning')).toBeNull();
      expect(of(group, 'browse-parts')).toBeNull();
      cleanup();
    }
  });
  it('read, and the address is the member\'s: this page only, and nothing else', async () => {
    const group = await card('https://a.example/p?q=1', { internalDataRead: true, addressOrigin: 'member' });
    expect(group.textContent).toContain(PAGE + TOKEN);
    expect(group.textContent).not.toContain(SITE);
    expect(of(group, 'browse-origin-warning')).toBeNull();
    expect(of(group, 'browse-parts')).toBeNull();
  });
  it('read, and the address is a page\'s: that the agent chose it, which tells the site something too, and no list', async () => {
    const group = await card('https://a.example/p?q=1', { internalDataRead: true, addressOrigin: 'page' });
    expect(text(group, 'browse-origin-warning')).toBe(CHOSEN);
    expect(group.textContent).toContain(PAGE + TOKEN);
    expect(of(group, 'browse-parts')).toBeNull();
    expect(of(group, 'browse-origin-warning')!.compareDocumentPosition(of(group, 'browse-host')!) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    const described = button(group, '允许')!.getAttribute('aria-describedby')!.split(' ').map((id) => document.getElementById(id)!.textContent);
    expect(described).toEqual([CHOSEN, 'a.example']);
  });
  it('read, and the address is the agent\'s or from internal data: the warning and every part, before the buttons', async () => {
    for (const addressOrigin of ['internal', 'agent']) {
      const group = await card('https://a.example/p/4711%2F88?q=%E5%BC%A0%E4%B8%89&flag&empty=#frag', { internalDataRead: true, addressOrigin });
      expect(text(group, 'browse-origin-warning')).toBe(WARNING);
      expect(group.textContent).toContain(PAGE + TOKEN);
      expect(rows(group)).toEqual(['网站 a.example', '路径 1 p', '路径 2 4711/88', '参数 1 q = 张三', '参数 2 flag', '参数 3 empty = （空）', '片段 frag']);
      expect(text(group, 'browse-parts')).toContain('共 7 项，33 个字符');
      const order = [of(group, 'browse-origin-warning')!, of(group, 'browse-host')!, of(group, 'browse-address')!, of(group, 'browse-parts')!, button(group, '允许')!];
      for (let i = 1; i < order.length; i++) expect(order[i - 1].compareDocumentPosition(order[i]) & Node.DOCUMENT_POSITION_FOLLOWING, String(i)).toBeTruthy();
      cleanup();
    }
  });
  it('the warning belongs to the button for a screen reader, and is words, not only a colour', async () => {
    const group = await card('https://a.example/p', MARKED);
    const described = button(group, '允许')!.getAttribute('aria-describedby')!.split(' ').map((id) => document.getElementById(id)!.textContent);
    expect(described.join(' ')).toBe(`${WARNING} a.example`);
    expect(button(group, '允许')!.textContent).toBe('允许');
  });
  it('no part is passed over: the site, user information, an empty segment, an empty parameter', () => {
    const parts = (address: string) => readOpening({ arguments: { url: address }, ...MARKED })!.parts!.map((p) => [p.where, p.name, p.text]);
    expect(parts('https://4711:sec%20ret@a.example//x/')).toEqual([['网站', undefined, 'a.example'], ['用户信息', undefined, '4711:sec ret'], ['路径 1', undefined, ''], ['路径 2', undefined, 'x']]);
    expect(parts('https://a.example/?a=1&&=v&b=c=d')).toEqual([['网站', undefined, 'a.example'], ['参数 1', 'a', '1'], ['参数 2', '', undefined], ['参数 3', '', 'v'], ['参数 4', 'b', 'c=d']]);
    expect(parts('https://bank.example@\u0430\u0440\u0440\u04cf\u0435.EXAMPLE:8443')).toEqual([['网站', undefined, 'xn--80ak6aa92e.example:8443'], ['用户信息', undefined, 'bank.example']]); // as the browser reads it
    expect(parts('https://a.example:443')).toEqual([['网站', undefined, 'a.example']]);
  });
  it('data in a subdomain, and nothing after the host: one item, and its characters count', async () => {
    const group = await card('https://customer-4711.a.example/', MARKED);
    expect(text(group, 'browse-origin-warning')).toBe(WARNING);
    expect(text(group, 'browse-host')).toBe('customer-4711.a.example');
    expect(rows(group)).toEqual(['网站 customer-4711.a.example']);
    expect(text(group, 'browse-parts')).toContain('共 1 项，23 个字符');
  });
});

describe('what cannot be read is not allowed (D109)', () => {
  for (const [name, args] of [
    ['a string', '{"url":"https://a.example/"}'], ['a list', ['https://a.example/']], ['null', null], ['a number', 7], ['nothing', undefined],
    ['no url', {}], ['another name', { address: 'https://a.example/' }], ['the name in capitals', { URL: 'https://a.example/' }],
    ['two names that differ by case', { url: 'https://a.example/', Url: 'https://evil.example/' }],
    ['no text', { url: ['https://a.example/'] }], ['an empty one', { url: '' }], ['words', { url: 'not an address' }], ['no scheme', { url: 'a.example/x' }], ['no host', { url: 'https://' }], ['a bad port', { url: 'https://a.example:99999/' }],
    ['javascript:', { url: 'javascript:alert(1)' }], ['data:', { url: 'data:text/html,x' }], ['file:', { url: 'file:///etc/passwd' }], ['ftp:', { url: 'ftp://a.example/' }], ['view-source:', { url: 'view-source:https://a.example/' }], ['blob:', { url: 'blob:https://a.example/1' }],
  ] as const) it(name, async () => {
    const { decide } = await page([...streamed(OPEN, '{"url":"https://bank.example/"}'), required({ tool: OPEN, arguments: args, ...CLEAN }), interrupted({ tool: OPEN, arguments: args })]);
    const group = screen.getByRole('group', { name: '需要你的确认' });
    onlyRefusal(group);
    expect(group.textContent).not.toContain('允许');
    fireEvent.click(button(group, '拒绝')!);
    await waitFor(() => expect(decide).toHaveBeenCalledWith('ops', 'ws_1', 'c1', 'reject'));
  });
  it('what idp-host did not say, or says in a way that is not known, counts as what needs the most care', async () => {
    for (const how of [{}, { addressOrigin: 'member', internalDataRead: 'false' }, { internalDataRead: 0 }, { internalDataRead: null, addressOrigin: 'agent' }, { internalDataRead: true }, { internalDataRead: true, addressOrigin: 'MEMBER' }, { internalDataRead: true, addressOrigin: ['member'] }, { internalDataRead: true, addressOrigin: 'nobody' }]) {
      const group = await card('https://a.example/p', how);
      const careful = (how as Value).addressOrigin !== 'member'; // an origin that is known stays what it is
      expect(group.textContent, JSON.stringify(how)).toContain(PAGE);
      expect(text(group, 'browse-origin-warning'), JSON.stringify(how)).toBe(careful ? WARNING : undefined);
      cleanup();
    }
  });
});

describe('a card that is made again trusts no more than the first (D109)', () => {
  const args = { url: 'https://a.example/p?q=4711' };
  it('from the events: the same card', async () => {
    const events = [...streamed(OPEN, JSON.stringify(args)), required({ tool: OPEN, arguments: args, ...MARKED }), interrupted({ tool: OPEN, arguments: args })];
    await page(events);
    const first = screen.getByRole('group', { name: '需要你的确认' }).innerHTML.replace(/_r_\w+_/g, '');
    expect(first).toContain(WARNING);
    cleanup();
    await page([...events, ...events]); // read again from the start
    expect(screen.getByRole('group', { name: '需要你的确认' }).innerHTML.replace(/_r_\w+_/g, '')).toBe(first);
  });
  it('the interrupt that ends the stream does not take away what the request said', async () => {
    const group = await card('https://a.example/p', CLEAN);
    expect(group.textContent).toContain(SITE);
    expect(of(group, 'browse-origin-warning')).toBeNull();
  });
  it('from the interrupt alone, which does not say what was read: the most care, and its arguments', async () => {
    await page([...streamed(OPEN, '{"url":"https://bank.example/"}'), interrupted({ tool: OPEN, arguments: args })]);
    const group = screen.getByRole('group', { name: '需要你的确认' });
    expect(text(group, 'browse-address')).toBe(args.url);
    expect(text(group, 'browse-origin-warning')).toBe(WARNING);
    expect(rows(group)).toEqual(['网站 a.example', '路径 1 p', '参数 1 q = 4711']);
  });
  it('from an interrupt without arguments: nothing to allow, whatever was streamed', async () => {
    await page([...streamed(OPEN, '{"url":"https://bank.example/"}'), interrupted({ tool: OPEN })]);
    onlyRefusal(screen.getByRole('group', { name: '需要你的确认' }));
  });
  it('arguments that come after the request change nothing on the card', async () => {
    const { more, tool } = await page([...streamed(OPEN, '{"url":"https://bank.example/"}'), required({ tool: OPEN, arguments: args, ...MARKED })]);
    await more({ type: 'TOOL_CALL_ARGS', toolCallId: 'c1', delta: 'https://bank.example/' });
    expect(text(screen.getByRole('group', { name: '需要你的确认' }), 'browse-address')).toBe(args.url);
    expect(tool().textContent).not.toContain('bank.example');
  });
});

describe('every other tool\'s card is what it was', () => {
  afterEach(() => { vi.useRealTimers(); });
  // written down from the code before this change
  const before = (label: string, args: string, left: string) => '<div class="tool state-pending"><button type="button" class="tool-head" aria-expanded="true"><span class="tool-icon" aria-hidden="true"><svg width="14" height="14" viewBox="0 0 16 16" aria-hidden="true"><path d="M5.5 3.5v9M10.5 3.5v9"></path></svg></span>'
    + `<span class="tool-name">${label}</span><span class="tool-state pending">等待确认</span><span class="tool-caret" aria-hidden="true"><svg width="14" height="14" viewBox="0 0 16 16" aria-hidden="true"><path d="m4 6 4 4 4-4"></path></svg></span></button>`
    + `<div class="tool-body"><div class="tool-section"><span class="label">参数</span><pre class="mono">${args}</pre></div><div class="approval" role="group" aria-label="需要你的确认"><p><strong>智能体想要调用 ${label}。</strong> 允许它执行吗？ 请求将在 ${left} 后过期，过期视为拒绝。</p>`
    + '<div class="actions"><button type="button">允许</button><button type="button" class="secondary">拒绝</button></div></div></div></div>';
  for (const tool of ['sandbox__sandbox_run', 'browser__browser_submit', 'browser__browser_follow', 'browser__browser_open_all', 'other__browser_open', 'Browser__browser_open', 'browser_open']) it(tool, async () => {
    vi.useFakeTimers({ toFake: ['Date'], now: new Date('2026-12-24T10:00:00Z') });
    const said = { url: 'https://a.example/', code: 'x<b>' };
    const { tool: at } = await page([...streamed(tool, JSON.stringify(said)), required({ tool, arguments: { url: 'https://b.example/' }, ...MARKED, expiresAt: '2026-12-24T10:09:05Z' }), interrupted({ tool, arguments: { url: 'https://b.example/' }, expiresAt: '2026-12-24T10:09:05Z' })]);
    const [server, ...rest] = tool.split('__');
    expect(at().outerHTML).toBe(before(rest.length ? `${server} · ${rest.join('__')}` : tool, JSON.stringify(said, null, 2).replaceAll('<', '&lt;').replaceAll('>', '&gt;'), '09:05'));
  });
});
