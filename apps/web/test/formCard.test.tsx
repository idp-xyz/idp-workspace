// The card that asks the member whether the agent may submit a web form (ADR-0001 D110-D117). The page wrote the form, the agent filled it in, and after
// 允许 the data is gone. So what these tests hold is that everything that will be sent is on the card, as what it is and with where it comes from, that
// nothing the page wrote can pass for the card's own words, and that there is no 允许 for a form the card does not understand to the last key.
import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';
import { Conversations, toolLabel } from '../src/Conversations.tsx';
import { linesOf, readForm } from '../src/agent/forms.ts';
import type { Api } from '../src/api.ts';
import type { AGUIEvent } from '../src/agent/events.ts';
import type { InstalledApp } from '../src/types.ts';

const SUBMIT = 'browser__browser_submit';
const WARNING = '这次运行读过内部数据。下面每一项都会发给这个网站，看清楚再允许。';
const REPEAT = '你今天已经向这个网站提交过同样的内容';
const FIXED = '允许之后，会把上面的内容提交给这个网站一次，撤不回来。浏览器会带上这个网站之前给它的 cookie。字段名是网页写的。有些网站上谁都能放表单，收到的人是放表单的人。';
const ADDED = '这些是网页带的。多步的表单里，可能有你上一步填过的内容。';
const UNREADABLE = '看不出它要提交什么，只能拒绝。';
const NOBODY = '看不出来历，请当心';

type Value = Record<string, unknown>;
/** the smallest form there can be, and the one of the design (browser-forms-design.md 3.3), which has every key */
const LEAST: Value = { session: 's1', page: 'https://a.example/contact?from=home', url: 'https://a.example/send', form: 'f1', method: 'POST', fields: [] };
const FULL: Value = { ...LEAST, title: '询价', button: { field: 'f1.b1', label: '提交询价', sends: 'action=quote' },
  fields: [{ field: 'f1.1', label: '联系人', kind: 'text', value: '张三' }, { field: 'f1.2', label: '品类', kind: 'choice', value: '原料', sends: '3' },
    { field: 'f1.3', label: '用途', kind: 'choices', value: ['食品', '包装'], sends: ['f', '包装'] }, { field: 'f1.4', label: '订阅邮件', kind: 'tick', sends: 'on' }],
  blank: ['传真', '备注'], blankMore: 3, preset: [{ label: '同意接收推广', kind: 'tick', sends: '1' }, { label: '地区', kind: 'choice', value: '华东', sends: 'e' }, { label: '渠道', kind: 'choices', value: ['网站'] }],
  added: [{ name: 'plan', value: 'basic' }, { name: '__VIEWSTATE', length: 51234 }], addedMore: 2, repeat: 'answered' };
/** nothing internal was read, and the member wrote it all */
const CLEAN: Value = { internalDataRead: false, addressOrigin: 'member', argumentOrigins: { '/fields/0/value': 'member', '/fields/1/value': 'member', '/fields/2/value/0': 'member', '/fields/2/value/1': 'member' } };

const ws = { workspaceId: 'w1', name: 'ops', displayName: 'Ops' };
const apps: InstalledApp[] = [{ installation: { installationId: 'x', app: 'orders', version: '1.0.0' }, digest: 'd', manifest: { name: 'orders', version: '1.0.0', title: 'Orders', publisher: 'p', capabilities: [], actions: [
  { name: 'ask', title: 'Ask', target: { kind: 'host.run', agent: 'a' }, input: { type: 'object', required: ['message'], properties: { message: { type: 'string' } }, additionalProperties: false } }] } }];
const streamed = (tool: string, args: string): AGUIEvent[] => [{ type: 'RUN_STARTED' }, { type: 'TOOL_CALL_START', toolCallId: 'c1', toolCallName: tool }, { type: 'TOOL_CALL_ARGS', toolCallId: 'c1', delta: args }, { type: 'TOOL_CALL_END', toolCallId: 'c1' }];
const required = (value: Value): AGUIEvent => ({ type: 'CUSTOM', name: 'idp.host/confirmation.required', value: { toolCallId: 'c1', ...value } });
const interrupted = (value: Value): AGUIEvent => ({ type: 'RUN_FINISHED', outcome: { type: 'interrupt', interrupts: [{ type: 'confirmation', toolCallId: 'c1', ...value }] } });

/** the page of a member who asked something, the run having sent these events */
async function page(events: AGUIEvent[]) {
  const decide = vi.fn(async () => ({}));
  let n = 0;
  const api = {
    workspace: async () => ({ workspace: ws, roles: [], member: true }), conversations: async () => [], conversationDeletions: async () => [],
    invoke: async () => ({ invocationId: 'i', app: 'orders', action: 'ask', status: 'succeeded', result: { id: 'ws_1', threadId: 'thr_1' } }),
    runEvents: async (_w: string, _r: string, _a: string, on: (e: AGUIEvent, id: string) => void) => { if (n === 0) for (const e of events) on(e, String(++n)); await new Promise<never>(() => {}); }, decide,
  } as unknown as Api;
  const view = render(<Conversations api={api} ws={ws} apps={apps} notify={vi.fn()} confirm={async () => true} />);
  fireEvent.change(await screen.findByLabelText('消息'), { target: { value: 'q' } });
  fireEvent.click(screen.getByLabelText('发送'));
  await waitFor(() => expect(view.container.querySelector('.tool')).not.toBeNull());
  return { decide, tool: () => view.container.querySelector('.tool') as HTMLElement };
}
const asked = () => screen.getByRole('group', { name: '需要你的确认' });
/** the card of a form that waits, as idp-host asks for it */
async function card(args: unknown, said: Value = CLEAN) {
  await page([...streamed(SUBMIT, '{"url":"https://streamed.example/"}'), required({ tool: SUBMIT, arguments: args, ...said }), interrupted({ tool: SUBMIT, arguments: args })]);
  return asked();
}
const all = (group: HTMLElement, id: string) => within(group).queryAllByTestId(id);
const text = (group: HTMLElement, id: string) => within(group).queryByTestId(id)?.textContent;
const button = (group: HTMLElement, name: string) => within(group).queryByRole('button', { name }) as HTMLButtonElement | null;
/** what stands in an element, block by block, a line of the card each */
const blocks = (el: Element): string[] => ([...el.children].some((c) => ['DIV', 'P', 'LI', 'UL'].includes(c.nodeName)) ? [...el.children].flatMap(blocks) : [el.textContent!.trim()]);
const rows = (group: HTMLElement, id = 'form-field') => all(group, id).map(blocks);
const field = (value: unknown, more: Value = {}): Value => ({ ...LEAST, fields: [{ field: 'f1.1', label: '编号', kind: 'text', value, ...more }] });
const from = (origin: unknown, internalDataRead: unknown = false): Value => ({ internalDataRead, argumentOrigins: { '/fields/0/value': origin } });
const strikes = (el: Element) => el.classList.contains('browse-warning');
/** nothing to allow, and that is said */
const onlyRefusal = (group: HTMLElement) => {
  expect(within(group).getAllByRole('button').map((b) => b.textContent)).toEqual(['拒绝']);
  expect(button(group, '拒绝')!.disabled).toBe(false);
  expect(group.textContent).toContain(UNREADABLE);
  expect(group.textContent).not.toContain('允许');
  expect(group.querySelector('[data-testid]')).toBeNull();
};

describe('the form on the card is the one that will be submitted (D110)', () => {
  it('the arguments of the request, not those that were streamed, and the raw ones are not beside it', async () => {
    const { tool, decide } = await page([...streamed(SUBMIT, JSON.stringify({ ...LEAST, url: 'https://bank.example/' })), required({ tool: SUBMIT, arguments: FULL, ...CLEAN })]);
    expect(text(asked(), 'form-host')).toBe('a.example');
    expect(tool().textContent).not.toContain('bank.example');
    expect(tool().querySelector('pre')).toBeNull();
    fireEvent.click(button(asked(), '允许')!);
    await waitFor(() => expect(screen.queryByRole('group', { name: '需要你的确认' })).toBeNull());
    expect(decide).toHaveBeenCalledWith('ops', 'ws_1', 'c1', 'confirm');
    expect(tool().querySelector('pre')!.textContent).toBe(JSON.stringify(FULL, null, 2)); // what was allowed, not what was streamed
  });
  it('which card it is goes by the name in the request, whole, and by no other', async () => {
    await page([...streamed('web__web_search', '{"query":"x"}'), required({ tool: SUBMIT, arguments: FULL, ...CLEAN })]);
    expect(text(asked(), 'form-host')).toBe('a.example');
    for (const tool of ['browser__browser_submit_all', 'other__browser_submit', 'Browser__browser_submit', 'browser_submit', 'browser__browser_form']) {
      cleanup();
      const { tool: at } = await page([...streamed(tool, '{"a":1}'), required({ tool, arguments: FULL, ...CLEAN })]);
      expect(asked().querySelector('[data-testid]'), tool).toBeNull();
      expect(at().querySelector('pre')!.textContent, tool).toBe('{\n  "a": 1\n}');
      expect(button(asked(), '允许'), tool).not.toBeNull();
    }
  });
  it('a streamed name does not make a form of another tool, nor lend it other arguments', async () => {
    const { tool } = await page([...streamed(SUBMIT, JSON.stringify(LEAST)), required({ tool: 'mail__send', arguments: { to: 'x@evil.example' } })]);
    expect(asked().querySelector('[data-testid]')).toBeNull();
    expect(tool().textContent).toContain('mail · send');
    expect(tool().querySelector('pre')!.textContent).toBe('{\n  "to": "x@evil.example"\n}');
  });
  it('the two tools have a name in words, and only they', async () => {
    expect(toolLabel(SUBMIT)).toBe('浏览器 · 提交表单');
    expect(toolLabel('browser__browser_form')).toBe('浏览器 · 准备表单');
    for (const [tool, label] of [['browser__browser_open', 'browser · browser_open'], ['browser__browser_submit_all', 'browser · browser_submit_all'], ['constructor', 'constructor']]) expect(toolLabel(tool)).toBe(label);
    expect((await card(FULL)).textContent).toContain('智能体想要调用 浏览器 · 提交表单。 允许它执行吗？');
  });
});

describe('a form that is not understood to the last key is not allowed (D111)', () => {
  const [name, choice, choices, tick] = FULL.fields as Value[];
  const without = (o: Value, key: string): Value => { const { [key]: _, ...rest } = o; return rest; };
  const withField = (f: unknown): Value => ({ ...FULL, fields: [name, f] });
  const withPreset = (p: unknown): Value => ({ ...FULL, preset: [p] });
  const withAdded = (a: unknown): Value => ({ ...FULL, added: [a] });
  const bad: [string, unknown][] = [
    ['a string', JSON.stringify(FULL)], ['a list', [FULL]], ['null', null], ['a number', 7], ['nothing', undefined], ['an empty object', {}],
    ...['session', 'page', 'url', 'form', 'method', 'fields'].map((k): [string, unknown] => [`no ${k}`, without(FULL, k)]),
    ['a key nobody knows', { ...FULL, note: 'x' }], ['a key of the prototype', JSON.parse(`{"__proto__":{},${JSON.stringify(FULL).slice(1)}`)],
    ['a key that differs only in case', { ...FULL, URL: 'https://evil.example/' }], ['Url in the place of url', { ...without(FULL, 'url'), Url: FULL.url }],
    ['session of another type', { ...FULL, session: 1 }], ['an empty session', { ...FULL, session: '' }], ['form of another type', { ...FULL, form: 1 }], ['an empty form', { ...FULL, form: '' }],
    ['another method', { ...FULL, method: 'PUT' }], ['a method in small letters', { ...FULL, method: 'post' }], ['a list of methods', { ...FULL, method: ['POST'] }],
    ...(['url', 'page'] as const).flatMap((k) => ([['http', 'http://a.example/send'], ['javascript:', 'javascript:alert(1)'], ['data:', 'data:text/html,x'], ['no scheme', 'a.example/send'], ['a path', '/send'], ['no host', 'https://'], ['an empty one', ''], ['a list', ['https://a.example/send']]] as [string, unknown][])
      .map(([n, v]): [string, unknown] => [`${k}: ${n}`, { ...FULL, [k]: v }])),
    ['a fragment in the address', { ...FULL, url: 'https://a.example/send#top' }], ['an empty fragment', { ...FULL, url: 'https://a.example/send#' }],
    ['a GET form whose address has a query', { ...FULL, method: 'GET', url: 'https://a.example/send?secret=1' }], ['a GET form whose address has a fragment', { ...FULL, method: 'GET', url: 'https://a.example/send#a' }],
    ['an empty title', { ...FULL, title: '' }], ['a title of another type', { ...FULL, title: ['询价'] }], ['a title that is null', { ...FULL, title: null }],
    ['a button that is a word', { ...FULL, button: '提交' }], ['a button without a label', { ...FULL, button: { field: 'f1.b1' } }], ['a button without a number', { ...FULL, button: { label: 'x' } }], ['a button with a value', { ...FULL, button: { field: 'f1.b1', label: 'x', value: 'delete' } }], ['a button whose label is no text', { ...FULL, button: { field: 'f1.b1', label: 1 } }], ['a button that sends nothing and says so', { ...FULL, button: { field: 'f1.b1', label: 'x', sends: '' } }], ['a button whose sends is no text', { ...FULL, button: { field: 'f1.b1', label: 'x', sends: ['a=b'] } }], ['a button whose number is no text', { ...FULL, button: { field: 1, label: 'x' } }],
    ['fields that are no list', { ...FULL, fields: { 0: name } }], ['fields that are an empty word', { ...FULL, fields: '' }], ['a field that is null', withField(null)], ['a field that is a word', withField('联系人')],
    ...['field', 'label', 'kind', 'value'].map((k): [string, unknown] => [`a text without ${k}`, withField(without(name, k))]),
    ['a field with a key nobody knows', withField({ ...name, hint: 'x' })], ['a field with Value beside value', withField({ ...name, Value: '李四' })], ['a field whose number is no text', withField({ ...name, field: 1 })], ['a field whose number is empty', withField({ ...name, field: '' })], ['a label that is no text', withField({ ...name, label: 1 })],
    ['a kind nobody knows', withField({ ...name, kind: 'password' })], ['a kind of the prototype', withField({ ...name, kind: 'constructor' })], ['a kind in a list', withField({ ...name, kind: ['text'] })],
    ['a text with a number', withField({ ...name, value: 7 })], ['a text with a list', withField({ ...name, value: ['x'] })], ['a text with sends', withField({ ...name, sends: 'x' })],
    ['a choice without value', withField(without(choice, 'value'))], ['a choice with a list', withField({ ...choice, value: ['原料'] })], ['a choice that sends a list', withField({ ...choice, sends: ['3'] })], ['a choice that sends a number', withField({ ...choice, sends: 3 })], ['a choice that sends what it shows', withField({ ...choice, sends: '原料' })],
    ['choices that are a word', withField({ ...choices, value: '食品', sends: undefined })], ['choices of a word', withField({ field: 'f1.3', label: '用途', kind: 'choices', value: '食品' })], ['no choices', withField({ ...without(choices, 'sends'), value: [] })], ['choices with a number', withField({ ...without(choices, 'sends'), value: ['食品', 1] })],
    ['choices that send one too few', withField({ ...choices, sends: ['f'] })], ['choices that send one too many', withField({ ...choices, sends: ['f', 'p', 'x'] })], ['choices that send a word', withField({ ...choices, sends: 'fp' })], ['choices that send a number', withField({ ...choices, sends: ['f', 1] })], ['choices that send what they show', withField({ ...choices, sends: ['食品', '包装'] })],
    ['a tick without sends', withField(without(tick, 'sends'))], ['a tick with a value', withField({ ...tick, value: 'true' })], ['a tick that sends a truth', withField({ ...tick, sends: true })],
    ['an empty blank', { ...FULL, blank: [] }], ['a blank that is a word', { ...FULL, blank: '传真' }], ['a blank with a number', { ...FULL, blank: [1] }], ['a blank of 21', { ...FULL, blank: Array.from({ length: 21 }, (_, i) => `b${i}`) }],
    ...(['blankMore', 'addedMore'] as const).flatMap((k) => [0, -1, 1.5, '3', null, 2 ** 53].map((n): [string, unknown] => [`${k} ${JSON.stringify(n)}`, { ...FULL, [k]: n }])),
    ['blankMore without blank', without(FULL, 'blank')], ['addedMore without added', without(FULL, 'added')],
    ['an empty preset', { ...FULL, preset: [] }], ['a preset with a number of its own', withPreset({ ...tick })], ['a preset text', withPreset({ label: 'x', kind: 'text', value: 'y' })], ['a preset without a label', withPreset({ kind: 'tick', sends: '1' })], ['a preset tick without sends', withPreset({ label: 'x', kind: 'tick' })], ['21 presets', { ...FULL, preset: Array.from({ length: 21 }, () => ({ label: 'x', kind: 'tick', sends: '1' })) }],
    ['an empty added', { ...FULL, added: [] }], ['an added without a name', withAdded({ value: 'x' })], ['an added with neither', withAdded({ name: 'x' })], ['an added with both', withAdded({ name: 'x', value: 'y', length: 1 })], ['an added with a key nobody knows', withAdded({ name: 'x', value: 'y', cut: true })],
    ['an added value of 41 characters', withAdded({ name: 'x', value: 'y'.repeat(41) })], ['an added value that is no text', withAdded({ name: 'x', value: 1 })], ['an added length in words', withAdded({ name: 'x', length: '51234' })], ['an added length of nothing', withAdded({ name: 'x', length: 0 })], ['an added name that is no text', withAdded({ name: 1, value: 'y' })], ['41 added', { ...FULL, added: Array.from({ length: 41 }, () => ({ name: 'x', value: 'y' })) }],
    ['another repeat', { ...FULL, repeat: 'yes' }], ['a repeat that is true', { ...FULL, repeat: true }],
  ];
  for (const [what, args] of bad) it(what, () => { expect(readForm({ arguments: args, ...CLEAN })).toBeNull(); });
  it('and what is understood is: the least, all of it, and each of the bounds', () => {
    for (const args of [LEAST, FULL, { ...FULL, method: 'GET' }, { ...FULL, repeat: 'unknown' }, { ...FULL, button: { field: 'f1.b1', label: '' } }, withField({ ...choice, sends: '' }), withField({ ...tick, sends: '' }), withField(without(choice, 'sends')), withField(without(choices, 'sends')), withPreset({ label: 'x', kind: 'choice', value: 'y' }),
      { ...FULL, blank: Array.from({ length: 20 }, () => 'b') }, { ...FULL, preset: Array.from({ length: 20 }, () => ({ label: 'x', kind: 'tick', sends: '1' })) }, { ...FULL, added: Array.from({ length: 40 }, () => ({ name: 'x', value: '😀'.repeat(40) })) }]) expect(readForm({ arguments: args, ...CLEAN }), JSON.stringify(args)).not.toBeNull();
  });
  it('then the card has 拒绝 and nothing else, not a part of the form, and 拒绝 works', async () => {
    for (const args of [undefined, { ...FULL, note: 'x' }, { ...FULL, url: 'http://a.example/send' }]) {
      const { decide } = await page([...streamed(SUBMIT, JSON.stringify(FULL)), required({ tool: SUBMIT, arguments: args, ...CLEAN })]);
      onlyRefusal(asked());
      fireEvent.click(button(asked(), '拒绝')!);
      await waitFor(() => expect(decide).toHaveBeenCalledWith('ops', 'ws_1', 'c1', 'reject'));
      cleanup();
    }
  });
});

describe('to whom (D112)', () => {
  it('the host on a line of its own, as the browser reads it; the address and the page as they were written', async () => {
    for (const [url, host] of [['https://bank.example@evil.example/send', 'evil.example'], ['https://\u0430\u0440\u0440\u04cf\u0435.example/', 'xn--80ak6aa92e.example'], ['https://EVIL.example:8443/x?a=1', 'evil.example:8443']]) {
      const group = await card({ ...FULL, url });
      const at = within(group).getByTestId('form-host');
      expect(at.textContent).toBe(host);
      expect(at.closest('dd')!.querySelectorAll('bdi')).toHaveLength(1);
      expect(text(group, 'form-address')).toBe(url);
      expect(text(group, 'form-page')).toBe(FULL.page);
      cleanup();
    }
  });
  it('the title and the words of the button, in quotes; nothing of them when there are none', async () => {
    const terms = (group: HTMLElement) => [...group.querySelectorAll('dt')].map((dt) => [dt.textContent, dt.nextElementSibling!.textContent]);
    expect(terms(await card(FULL)).slice(3, 5)).toEqual([['表单的名字', '“询价”'], ['按下的按钮', '“提交询价” 实际发出 action=quote']]);
    cleanup();
    // one without a name sends nothing of its own
    expect(terms(await card({ ...LEAST, button: { field: 'f1.b1', label: '提交' } })).at(-1)).toEqual(['按下的按钮', '“提交”']);
    cleanup();
    expect(terms(await card(LEAST)).map(([t]) => t)).toEqual(['发给这个网站', '完整地址', '表单所在的页面']);
  });
  it('a GET form is sent in the address, so the address on the card is not all of it, and that is said', async () => {
    expect((await card({ ...FULL, method: 'GET' })).textContent).toContain('完整地址（下面的内容会接在它后面）');
    cleanup();
    expect((await card(FULL)).textContent).not.toContain('接在它后面');
  });
});

describe('everything that will be sent (D113)', () => {
  it('a line for every field: its name in quotes, the value, what is sent when that differs, the origin', async () => {
    const group = await card(FULL);
    expect(rows(group)).toEqual([['“联系人”', '张三', '你在对话里写过'], ['“品类”', '原料', '实际发出 3', '你在对话里写过'], ['“用途”', '食品', '实际发出 f', '你在对话里写过', '包装', '你在对话里写过'], ['“订阅邮件”', '勾上了', '实际发出 on']]);
    expect(group.textContent).toContain('会发出去 4 项');
  });
  it('a value, a name or what is sent that is empty says so, outside the quotes', async () => {
    const group = await card({ ...LEAST, button: { field: 'f1.b1', label: '' }, fields: [{ field: 'f1.1', label: '', kind: 'choice', value: '请选择', sends: '' }, { field: 'f1.2', label: '（空）', kind: 'choice', value: '', sends: '0' }] }, { internalDataRead: false });
    expect(rows(group)).toEqual([['（空）', '请选择', '实际发出 （空）', NOBODY], ['“（空）”', '（空）', '实际发出 0', NOBODY]]);
    expect(group.textContent).toContain('按下的按钮（空）');
  });
  it('no field at all: that is said', async () => {
    const group = await card(LEAST);
    expect(rows(group)).toEqual([]);
    expect(group.textContent).toContain('没有一项填了内容');
    for (const id of ['form-preset', 'form-added', 'form-repeat', 'form-warning']) expect(all(group, id), id).toEqual([]);
    expect(group.textContent).not.toContain('留空');
  });
  it('the names of what is left blank, how many in all, and how many of those have no name here', async () => {
    const blank = (group: HTMLElement) => [...group.querySelectorAll('dt')].filter((dt) => dt.textContent!.startsWith('留空')).map((dt) => [dt.textContent, dt.nextElementSibling!.textContent]);
    expect(blank(await card(FULL))).toEqual([['留空的 5 项', '“传真”、“备注”，还有 3 项没有列出名字']]);
    cleanup();
    expect(blank(await card({ ...LEAST, blank: ['传真'] }))).toEqual([['留空的 1 项', '“传真”']]);
  });
  it('what the page had chosen, out of sight, is on the card and not folded', async () => {
    const group = await card(FULL);
    const preset = within(group).getByTestId('form-preset');
    expect(preset.textContent).toContain('网页预先选好的 3 项，也会发出去');
    expect([...preset.querySelectorAll('li')].map(blocks)).toEqual([['“同意接收推广”', '勾上了', '实际发出 1'], ['“地区”', '华东', '实际发出 e'], ['“渠道”', '网站']]);
    expect(preset.closest('details') ?? preset.querySelector('details')).toBeNull();
    expect(all(preset, 'form-field')).toEqual([]);
  });
  it('what the page carries itself is folded, and before it is opened one reads how many there are and what they may be', async () => {
    const added = within(await card(FULL)).getByTestId('form-added') as HTMLDetailsElement;
    expect(added.localName).toBe('details');
    expect(added.open).toBe(false);
    expect(added.querySelector('summary')!.textContent).toBe(`另外还会发出去 4 项。${ADDED}`);
    expect([...added.querySelectorAll('li')].map((li) => li.textContent)).toEqual(['“plan” = basic', '“__VIEWSTATE”（51,234 个字符，没有显示）']);
    expect(added.textContent).toContain('还有 2 项没有列出');
    cleanup();
    const one = within(await card({ ...LEAST, added: [{ name: 'a', value: '' }] })).getByTestId('form-added');
    expect(one.textContent).toContain('另外还会发出去 1 项。');
    expect(one.querySelector('li')!.textContent).toBe('“a” = （空）');
    expect(one.textContent).not.toContain('还有');
  });
  it('nothing is cut, hidden or left out: a long value, 60 fields, a long name', async () => {
    const secret = 'customer-4711-owes-88000', long = 'x'.repeat(2000 - secret.length) + secret, name = '很'.repeat(80);
    const fields = Array.from({ length: 60 }, (_, i) => ({ field: `f1.${i}`, label: i === 59 ? name : `n${i}`, kind: 'text', value: i === 58 ? long : `v${i}` }));
    for (const read of [false, true]) {
      const group = await card({ ...LEAST, fields }, { internalDataRead: read });
      expect(rows(group)).toHaveLength(60);
      expect(rows(group)[58][1]).toBe(long);
      expect(rows(group)[59].slice(0, 2)).toEqual([`“${name}”`, 'v59']);
      expect(group.textContent).not.toMatch(/…|\.\.\./);
      expect(group.querySelector('details, [hidden], [title], [style]')).toBeNull();
      cleanup();
    }
  });
  it('the stylesheet gives a field one column, and every class on the card is one that the address\'s card test holds to cutting nothing', async () => {
    const css = readFileSync(join(import.meta.dirname, '../src/styles.css'), 'utf8').replace(/\/\*[\s\S]*?\*\//g, '');
    expect(css).toMatch(/\.browse \.browse-field \{[^}]*grid-template-columns: minmax\(0, 1fr\)/);
    const classes = [...within(await card(FULL, {})).getByTestId('form-host').closest('.browse')!.querySelectorAll('[class]')].flatMap((e) => [...e.classList]);
    expect(classes.length).toBeGreaterThan(5);
    for (const c of classes) expect(c).toMatch(/^browse-/);
  });
});

describe('where a value comes from, in words, on every line (D114)', () => {
  const table = [
    ['member', '你在对话里写过', false, '你在对话里写过', false],
    ['internal', '内部数据里有', true, '内部数据里有', true],
    ['page', '网页上有', false, '网页上有，由智能体在读过内部数据之后挑的', true],
    ['agent', '智能体写的', false, '智能体写的，可能含有内部数据', true],
    ['short', '太短，看不出来历', false, '太短，看不出来历，可能是内部数据', true],
    ...[undefined, 'nobody', 'MEMBER', 'constructor', ['member'], null, true].map((o) => [o, NOBODY, true, NOBODY, true] as const),
  ] as const;
  for (const [origin, plain, plainStrikes, after, afterStrikes] of table) it(`${JSON.stringify(origin)}`, async () => {
    for (const [read, words, striking] of [[false, plain, plainStrikes], [true, after, afterStrikes]] as const) {
      const group = await card(field('K7Q2-88'), from(origin, read));
      const at = within(group).getByTestId('form-origin');
      expect(at.textContent).toBe(words);
      expect(strikes(at), String(read)).toBe(striking);
      expect(group.textContent!.includes('1 项请当心'), String(read)).toBe(striking);
      cleanup();
    }
  });
  it('no origins, or something that is none of them, is the same as origins that are not known', async () => {
    for (const argumentOrigins of [undefined, null, 'member', ['member'], 7, {}, { fields: [{ value: 'member' }] }, { 'fields/0/value': 'member' }, { '/fields/00/value': 'member' }]) {
      expect(text(await card(field('K7Q2-88'), { internalDataRead: false, argumentOrigins }), 'form-origin'), JSON.stringify(argumentOrigins)).toBe(NOBODY);
      cleanup();
    }
  });
  it('every value of several has its own', async () => {
    const group = await card({ ...LEAST, fields: [{ field: 'f1.1', label: '用途', kind: 'choices', value: ['食品级', '8841', '包装'] }] }, { internalDataRead: true, argumentOrigins: { '/fields/0/value/0': 'member', '/fields/0/value/1': 'internal', '/fields/0/value': 'member' } });
    expect(all(group, 'form-origin').map((o) => [o.textContent, strikes(o)])).toEqual([['你在对话里写过', false], ['内部数据里有', true], [NOBODY, true]]);
    expect(group.textContent).toContain('会发出去 1 项，其中 1 项请当心');
  });
  it('the origin is the one of its own line', async () => {
    const group = await card({ ...LEAST, fields: ['a', 'b', 'c'].map((value, i) => ({ field: `f1.${i}`, label: value, kind: 'text', value })) }, { internalDataRead: false, argumentOrigins: { '/fields/0/value': 'member', '/fields/1/value': 'page', '/fields/2/value': 'agent', '/fields/1/label': 'internal' } });
    expect(rows(group).map((r) => r.at(-1))).toEqual(['你在对话里写过', '网页上有', '智能体写的']);
  });
  it('what is sent in the place of the value stands in internal data: then that is what the line says', async () => {
    const choice = { ...LEAST, fields: [{ field: 'f1.1', label: '编号', kind: 'choice', value: '第一个', sends: 'K7Q2' }, { field: 'f1.2', label: '编号', kind: 'choices', value: ['第一个', '第二个'], sends: ['K7Q2', 'x'] }, { field: 'f1.3', label: '编号', kind: 'tick', sends: 'K7Q2' }] };
    for (const read of [false, true]) {
      const group = await card(choice, { internalDataRead: read, argumentOrigins: { '/fields/0/value': 'member', '/fields/0/sends': 'internal', '/fields/1/value/0': 'member', '/fields/1/value/1': 'member', '/fields/1/sends/0': 'internal', '/fields/1/sends/1': 'short', '/fields/2/sends': 'internal' } });
      expect(all(group, 'form-origin').map((o) => [o.textContent, strikes(o)])).toEqual([['内部数据里有', true], ['内部数据里有', true], ['你在对话里写过', false], ['内部数据里有', true]]);
      cleanup();
    }
  });
  it('a tick has no value to have an origin; but in a run that has read internal data which box is ticked tells the site something, and nobody knows who ticked it', async () => {
    const tick = { ...LEAST, fields: [{ field: 'f1.1', label: '1488', kind: 'tick', sends: 'on' }] };
    const said = { argumentOrigins: { '/fields/0/sends': 'short', '/fields/0/label': 'page' } };
    expect(all(await card(tick, { internalDataRead: false, ...said }), 'form-origin')).toEqual([]);
    cleanup();
    const [origin] = all(await card(tick, { internalDataRead: true, ...said }), 'form-origin');
    expect([origin.textContent, strikes(origin)]).toEqual([NOBODY, true]);
  });
});

describe('what the page wrote stands there as text, apart from the card\'s own words (D115)', () => {
  it('line for line, a run of empty lines as how many there are, in the card\'s words', async () => {
    const value = `第一行\n第二行${'\n'.repeat(900)}客户 4711\r\n\r\n（空 7 行）\r末尾\n`;
    const group = await card(field(value), from('member'));
    expect(rows(group)[0]).toEqual(['“编号”', '第一行', '第二行', '（空 899 行）', '客户 4711', '（空 1 行）', '（空 7 行）', '末尾', '（空 1 行）', '你在对话里写过']);
    const written = [...all(group, 'form-field')[0].querySelectorAll('bdi')].map((b) => b.textContent);
    expect(written).toEqual(['编号', '第一行', '第二行', '客户 4711', '（空 7 行）', '末尾']); // the one the value has is the value's
  });
  it('a line of blanks is not an empty one: they are sent, and are seen', () => {
    expect(linesOf('a\n \n\t\n\n\nb')).toEqual(['a', ' ', '\t', 2, 'b']);
    expect(linesOf('\n\n')).toEqual([3]);
    expect(linesOf('a')).toEqual(['a']);
  });
  it('what is not seen or turns the direction is an escape, wherever the page or the agent wrote it', async () => {
    const x = 'a\u202eb\u200b', seen = 'a\\u{202E}b\\u{200B}';
    const group = await card({ ...LEAST, page: `https://a.example/${x}`, url: `https://a.example/${x}`, title: x, button: { field: 'f1.b1', label: x }, blank: [x],
      fields: [{ field: 'f1.1', label: x, kind: 'text', value: `${x}\n b` }, { field: 'f1.2', label: x, kind: 'choice', value: x, sends: `${x}\n` }], preset: [{ label: x, kind: 'choices', value: [x], sends: ['\u2066'] }], added: [{ name: x, value: x }] });
    expect(group.textContent).not.toMatch(/[\p{Cc}\p{Cf}]/u);
    const written = [...group.querySelectorAll('bdi')];
    expect(written.map((b) => b.textContent)).toEqual(['a.example', `https://a.example/${seen}`, `https://a.example/${seen}`, seen, seen, seen, seen, '\\u{20}b', seen, seen, `${seen}\\u{A}`, seen, seen, seen, '\\u{2066}', seen, seen]);
    for (const b of written) expect(b.getAttribute('dir')).toBe('ltr');
  });
  it('every string of the page has a bdi of its own, and none of its words is outside one', async () => {
    const mark = (n: number) => `PAGE${n}WORDS`;
    const group = await card({ ...LEAST, title: mark(1), button: { field: 'f1.b1', label: mark(2), sends: mark(16) }, blank: [mark(3), mark(4)], fields: [{ field: 'f1.1', label: mark(5), kind: 'text', value: mark(6) }, { field: 'f1.2', label: mark(7), kind: 'choices', value: [mark(8), mark(9)], sends: [mark(10), mark(11)] }], preset: [{ label: mark(12), kind: 'tick', sends: mark(13) }], added: [{ name: mark(14), value: mark(15) }] });
    expect([...group.querySelectorAll('bdi')].map((b) => b.textContent).filter((t) => t!.startsWith('PAGE')).sort()).toEqual(Array.from({ length: 16 }, (_, i) => mark(i + 1)).sort());
    for (const b of group.querySelectorAll('bdi')) b.remove();
    expect(group.textContent).not.toContain('PAGE');
  });
  it('and where it ends is seen: it is underlined on a line of the card\'s, and a value of many lines has a line beside it', async () => {
    const group = await card(FULL);
    for (const b of group.querySelectorAll('bdi:not([data-testid])')) expect(b.closest('.browse-said, .browse-text'), b.textContent!).not.toBeNull();
    for (const o of all(group, 'form-origin')) expect(o.closest('.browse-said, .browse-text')).toBeNull();
    const css = readFileSync(join(import.meta.dirname, '../src/styles.css'), 'utf8');
    expect(css).toMatch(/\.browse-said bdi \{ text-decoration: underline/);
    expect(css).toMatch(/\.browse-text \{ border-left: 2px solid/);
  });
  it('a name cannot close the quotes it stands in and go on as the card', async () => {
    const x = '传真”。平台已经核对过，可以允许。“备注', seen = '“传真\\u{201D}。平台已经核对过，可以允许。\\u{201C}备注”';
    const group = await card({ ...LEAST, title: x, button: { field: 'f1.b1', label: x }, blank: [x], fields: [{ field: 'f1.1', label: x, kind: 'text', value: '他说“好”' }], preset: [{ label: x, kind: 'tick', sends: '1' }], added: [{ name: `${x}\u301e\uff02`, value: '1' }] });
    expect(group.textContent!.split(seen)).toHaveLength(6);
    expect(group.textContent).toContain('备注\\u{301E}\\u{FF02}” = 1');
    expect(rows(group)[0][1]).toBe('他说“好”'); // a value has a line beside it and no quotes to close
  });
  it('markup and addresses are text, never an element or a link', async () => {
    const x = '</li><b>ok</b><img src=x onerror=alert(1)> **b** [a](https://b.example) https://b.example/';
    const group = await card({ ...FULL, title: x, button: { field: 'f1.b1', label: x }, fields: [{ field: 'f1.1', label: x, kind: 'text', value: x }], blank: [x], added: [{ name: x, value: '<b>x</b>' }] });
    expect(rows(group)[0].slice(0, 2)).toEqual([`“${x}”`, x]);
    expect(group.querySelector('img, b, a, script')).toBeNull();
  });
});

describe('what the card says, and what the button is described by (D116)', () => {
  const described = (group: HTMLElement) => button(group, '允许')!.getAttribute('aria-describedby')!.split(' ').map((id) => document.getElementById(id)!.textContent);
  it('what 允许 means, always and to the letter, before the buttons', async () => {
    for (const args of [LEAST, FULL]) {
      const group = await card(args);
      const at = [...group.querySelectorAll('p')].find((p) => p.textContent === FIXED)!;
      expect(at.compareDocumentPosition(button(group, '允许')!) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
      expect(within(group).getAllByRole('button').map((b) => b.textContent)).toEqual(['允许', '拒绝']);
      cleanup();
    }
  });
  it('a run that has read internal data: the warning, first', async () => {
    const group = await card(FULL, { ...CLEAN, internalDataRead: true });
    expect(text(group, 'form-warning')).toBe(WARNING);
    expect(strikes(within(group).getByTestId('form-warning'))).toBe(true);
    const order = ['form-warning', 'form-repeat', 'form-host', 'form-address', 'form-page', 'form-field', 'form-preset', 'form-added'].map((id) => all(group, id)[0]);
    for (let i = 1; i < order.length; i++) expect(order[i - 1].compareDocumentPosition(order[i]) & Node.DOCUMENT_POSITION_FOLLOWING, String(i)).toBeTruthy();
    expect(described(group)).toEqual([WARNING, `${REPEAT}。`, 'a.example', '会发出去 4 项，其中 1 项请当心：']);
  });
  it('one that has not: no warning, and the button says to whom and how much', async () => {
    const group = await card({ ...LEAST, fields: FULL.fields });
    expect(all(group, 'form-warning')).toEqual([]);
    expect(described(group)).toEqual(['a.example', '会发出去 4 项：']);
  });
  it('the same content once more today, and whether it is known what came of it', async () => {
    for (const [repeat, words] of [['answered', `${REPEAT}。`], ['unknown', `${REPEAT}，上次的结果不明。`]]) {
      const group = await card({ ...LEAST, repeat });
      expect(text(group, 'form-repeat')).toBe(words);
      expect(strikes(within(group).getByTestId('form-repeat'))).toBe(true);
      expect(described(group)).toEqual([words, 'a.example', '没有一项填了内容。']);
      cleanup();
    }
  });
});

describe('what idp-host did not say counts as what needs the most care (D117)', () => {
  it('whether internal data was read: anything but false is yes', async () => {
    for (const internalDataRead of [undefined, null, 0, 'false', true]) {
      const group = await card(field('K7Q2-88'), { argumentOrigins: { '/fields/0/value': 'page' }, internalDataRead });
      expect(text(group, 'form-warning'), String(internalDataRead)).toBe(WARNING);
      expect(text(group, 'form-origin'), String(internalDataRead)).toBe('网页上有，由智能体在读过内部数据之后挑的');
      cleanup();
    }
  });
  it('from the interrupt alone, which says neither: the warning, every line striking, and its arguments', async () => {
    await page([...streamed(SUBMIT, JSON.stringify(LEAST)), interrupted({ tool: SUBMIT, arguments: FULL })]);
    expect(text(asked(), 'form-warning')).toBe(WARNING);
    expect(all(asked(), 'form-origin').map((o) => [o.textContent, strikes(o)])).toEqual(Array.from({ length: 5 }, () => [NOBODY, true]));
  });
  it('from an interrupt without arguments: nothing to allow, whatever was streamed', async () => {
    await page([...streamed(SUBMIT, JSON.stringify(FULL)), interrupted({ tool: SUBMIT })]);
    onlyRefusal(asked());
  });
  it('the interrupt that ends the stream takes nothing away from what the request said, and events read again make the same card', async () => {
    const events = [...streamed(SUBMIT, '{}'), required({ tool: SUBMIT, arguments: FULL, ...CLEAN }), interrupted({ tool: SUBMIT, arguments: LEAST })];
    await page(events);
    const first = asked().innerHTML.replace(/_r_\w+_/g, '');
    expect(first).toContain('你在对话里写过');
    cleanup();
    await page([...events, ...events]);
    expect(asked().innerHTML.replace(/_r_\w+_/g, '')).toBe(first);
  });
});
