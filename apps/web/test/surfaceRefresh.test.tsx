// Refreshing a surface and setting its parameter (platform docs/adr/surface-refresh-design.md 2.4, attack rows F15 to F18, F20, F21; ADR-0001 D53 to D57).
// The page is the real one, with the real client: only the network is a double, and it records every request.
import { StrictMode } from 'react';
import { readFileSync } from 'node:fs';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { Conversations } from '../src/Conversations.tsx';
import { Api } from '../src/api.ts';
import { applyEvent, newAssistantTurn } from '../src/agent/events.ts';
import type { AGUIEvent, Block } from '../src/agent/events.ts';
import { boundOf } from '../src/surface/check.ts';
import type { InstalledApp } from '../src/types.ts';
import { SID, all, bind, clone, column, content, data, node, rows, snapshot } from './surfaceFixtures.ts';
import type { Obj } from './surfaceFixtures.ts';

const INPUTS = [{ path: '/targetPct', kind: 'int', min: 0, max: 50 }];
const bound = (inputs: unknown[] | undefined = INPUTS): Obj => ({ sources: [{ source: 'shipment_profit', params: { target: 'default' }, rows: 2 }], ms: 5, ...(inputs ? { inputs, refresh: true } : {}) });
const READ_ONLY = { sources: [], ms: 5 };
const ENDED = '2026-12-22T01:02:03Z', LATER = '2026-12-22T05:06:07Z';
const at = (iso: string) => new Date(iso).toLocaleString('zh-CN', { year: 'numeric', month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', second: '2-digit', hourCycle: 'h23' });
const view = (value: Obj, more: Obj = {}) => ({ snapshot: snapshot(content(all, value)), bound: bound(), asOf: LATER, ...more });
const refusal = (status: number, code: string) => ({ status, body: { error: { code, message: 'IDP-HOST-WORDS' } } });
/** what the workspace says of a surface that was never refreshed */
const NEVER = { status: 204, body: null };
type Answer = { status: number; body: unknown } | Obj | Error | Promise<Obj>;

const ws = { workspaceId: 'w1', name: 'us-ops', displayName: 'US' };
const apps: InstalledApp[] = [{ installation: { installationId: 'x', app: 'orders', version: '1.0.0' }, digest: 'd', manifest: { name: 'orders', version: '1.0.0', title: 'Orders', publisher: 'p', capabilities: [], actions: [
  { name: 'order.review', title: 'Ask', target: { kind: 'host.run', agent: 'a' }, input: { type: 'object', required: ['message'], properties: { message: { type: 'string' } }, additionalProperties: false } }] } }];

interface Setup { bound?: unknown; event?: AGUIEvent; stored?: Answer; threads?: Record<string, string>; strict?: boolean }
/** a page with a conversation whose one run left a surface; answers.push(...) says what the next refreshes get */
function setup({ bound: b = bound(), event = snapshot() as AGUIEvent, stored = NEVER, threads = { thr_a: 'ws_1' }, strict = false }: Setup = {}) {
  const log: string[] = [], refusals: string[] = [], answers: Answer[] = [], reads: Answer[] = [stored], signals: AbortSignal[] = [];
  const json = (body: unknown, status = 200) => new Response(status === 204 ? null : JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } });
  const give = async (a: Answer | undefined) => {
    if (a instanceof Error) throw a;
    const v = (await a) as { status?: number; body?: unknown };
    return typeof v.status === 'number' ? json(v.body, v.status) : json(v);
  };
  const network = async (input: RequestInfo | URL, init: RequestInit = {}) => {
    const path = String(input);
    log.push([init.method ?? 'GET', path, init.body].filter(Boolean).join(' '));
    if (path.endsWith('/surface/refresh')) { signals.push(init.signal!); return give(answers.shift()); }
    if (path.endsWith('/surface')) return give(reads.length > 1 ? reads.shift() : reads[0]);
    if (path.endsWith('/events')) {
      const events = [{ type: 'RUN_STARTED' }, event, { type: 'CUSTOM', name: 'idp.host/surface.bound', value: b }, { type: 'RUN_FINISHED', outcome: { type: 'success' }, timestamp: Date.parse(ENDED) }];
      return new Response(events.map((e, i) => `id: ${i + 1}\ndata: ${JSON.stringify(e)}\n\n`).join(''), { headers: { 'Content-Type': 'text/event-stream' } });
    }
    const thread = Object.keys(threads).find((t) => path.includes(`/threads/${t}/`));
    if (thread && path.endsWith('/messages')) return json({ messages: [{ id: 'u1', role: 'user', content: `${thread} question` }, { id: `act_${threads[thread]}`, role: 'assistant', kind: 'activity', activityType: 'a2ui-surface', content: '{}' }] });
    if (thread && path.endsWith('/runs')) return json({ runs: [{ runId: threads[thread], status: 'COMPLETED', createdAt: ENDED, finishedAt: ENDED }] });
    if (path.includes('/conversations')) return json({ conversations: Object.keys(threads).map((threadId) => ({ threadId, app: 'orders', action: 'order.review', agent: 'a', runs: 1, firstAt: ENDED, lastAt: ENDED, lastRunId: threads[threadId] })), deletions: [] });
    if (path.endsWith('/files') || path.includes('/files?')) return json({ files: [] });
    if (path === '/v1/workspaces/us-ops') return json({ workspace: ws, roles: [], member: true });
    if (path.endsWith('/actions/invoke')) return json({ invocationId: 'i', app: 'orders', action: 'order.review', status: 'succeeded', result: { id: 'ws_new', threadId: 'thr_new' } });
    throw new Error(`unexpected request ${path}`);
  };
  const fetcher = async (...a: Parameters<typeof network>) => { const r = await network(...a); if (!r.ok) refusals.push(`${r.status} ${String(a[0])}`); return r; };
  const api = new Api(fetcher as typeof fetch, { getItem: () => 'tok', setItem: () => {}, removeItem: () => {} });
  const page = <Conversations api={api} ws={ws} apps={apps} notify={vi.fn()} confirm={async () => true} />;
  const it = render(strict ? <StrictMode>{page}</StrictMode> : page);
  return { log, refusals, answers, reads, signals, unmount: it.unmount };
}
const POST = 'POST /v1/workspaces/us-ops/runs/ws_1/surface/refresh ';
const GET = 'GET /v1/workspaces/us-ops/runs/ws_1/surface';

const group = () => screen.getByRole('group', { name: '界面' });
const status = () => within(group()).getAllByRole('status').map((s) => s.textContent);
const open = async (thread = 'thr_a') => {
  fireEvent.click(await screen.findByText(`${thread} question`, { selector: '.chat-item-title' }));
  await waitFor(() => expect(status()).toEqual(['界面已显示']));
};
const start = async (o?: Setup) => { const s = setup(o); await open(); return s; };
const button = (name: string | RegExp) => within(group()).getByRole('button', { name });
const refresh = () => button(/刷新/);
const slider = () => within(group()).getByRole('slider') as HTMLInputElement;
const field = () => within(group()).getByRole('spinbutton') as HTMLInputElement;
const target = () => within(group()).getByRole('group', { name: '目标：目标毛利率' });
const applyTarget = () => within(target()).getByRole('button', { name: /^应用/ });
const off = (b: HTMLElement) => b.getAttribute('aria-disabled') === 'true';
const drag = (v: number) => fireEvent.change(slider(), { target: { value: String(v) } });
const revenue = () => screen.getByRole('group', { name: '金额：总收入' }).querySelector('.sf-value')!.textContent;
const asOf = () => group().querySelector('.surface-asof')!.textContent;
const alerts = () => within(group()).queryAllByRole('alert').map((a) => a.textContent);
const settled = () => waitFor(() => expect(off(refresh())).toBe(false));
const sleep = () => act(async () => { await new Promise((r) => setTimeout(r, 20)); });

const outside = vi.fn();
beforeEach(() => {
  vi.stubGlobal('fetch', outside);
  vi.spyOn(XMLHttpRequest.prototype, 'open').mockImplementation(outside);
  Object.defineProperty(navigator, 'sendBeacon', { value: outside, configurable: true });
});
afterEach(() => { expect(outside).not.toHaveBeenCalled(); outside.mockReset(); vi.unstubAllGlobals(); vi.restoreAllMocks(); });

describe('what the host says of a surface', () => {
  const play = (events: AGUIEvent[]) => events.reduce((t, ev) => applyEvent(t, ev), newAssistantTurn('ws_1')).blocks.filter((b): b is Extract<Block, { kind: 'surface' }> => b.kind === 'surface');
  const said = (value: unknown): AGUIEvent => ({ type: 'CUSTOM', name: 'idp.host/surface.bound', value });
  it('is read into the block of the surface before it, and a new snapshot does not keep it', () => {
    expect(play([snapshot(), said(bound())])[0].bound).toEqual(bound());
    expect(play([snapshot(), said(bound()), snapshot()])[0].bound).toBeUndefined();
    expect(play([said(bound())])).toEqual([]);
  });
  it('offers what has exactly the shape of an integer input of the catalog, within the catalog\'s own range', () => {
    const one = (more: Obj) => boundOf(bound([{ ...INPUTS[0], ...more }]));
    expect([...boundOf(bound())!]).toEqual([['/targetPct', { min: 0, max: 50 }]]);
    expect([...one({ min: 10, max: 30 })!]).toEqual([['/targetPct', { min: 10, max: 30 }]]);
    expect([...one({ min: -10, max: 300 })!]).toEqual([['/targetPct', { min: 0, max: 50 }]]);
    for (const more of [{ min: undefined }, { max: '30' }, { min: 1.5 }, { min: 30, max: 20 }, { min: 60, max: 70 }, { kind: 'enum' }, { kind: 'bool' }, { path: '/revenueCents' }, { path: '/shipments' }, { path: '/constructor' }, { path: 7 }]) {
      expect([...one(more)!], JSON.stringify(more)).toEqual([]);
    }
    expect([...boundOf(bound([]))!]).toEqual([]);
  });
  it('is no offer at all without both fields', () => {
    for (const b of [undefined, null, 'x', [], READ_ONLY, { ...READ_ONLY, refresh: true }, { ...READ_ONLY, inputs: INPUTS }, { ...bound(), refresh: 'true' }, { ...bound(), inputs: {} }]) expect(boundOf(b), JSON.stringify(b)).toBeNull();
  });
  it('is read as idp-host\'s pinned contract publishes it', () => {
    const published = JSON.parse(readFileSync(`${import.meta.dirname}/../../../tests/contracts/idp.telos.host/1.21.0/examples.json`, 'utf8')) as { examples: { definition: string; value: { bound: unknown } }[] };
    const views = published.examples.filter((e) => e.definition === 'SurfaceView');
    expect(views.length).toBeGreaterThan(0);
    for (const v of views) expect([...boundOf(v.value.bound)!]).toEqual([['/targetPct', { min: 0, max: 50 }]]);
  });
});

describe('what leaves the browser (F15)', () => {
  it('is one request for an apply and one for a refresh, and nothing for anything else', async () => {
    const s = await start();
    const before = s.log.length;
    fireEvent.click(within(screen.getByRole('table', { name: '全部运单' })).getByRole('button', { name: '毛利' }));
    fireEvent.click(button('SH-1'));
    fireEvent.click(button('切换成表格：毛利图'));
    fireEvent.click(button('切换成图表：毛利图'));
    fireEvent.click(applyTarget()); // nothing set yet
    fireEvent.click(button('复核'));
    for (const v of [23, 30, 41]) drag(v);
    await sleep();
    expect(s.log.slice(before)).toEqual([]);
    s.answers.push(view({ ...data, targetPct: 41 }), view({ ...data, targetPct: 41, revenueCents: 7 }));
    fireEvent.click(applyTarget());
    await waitFor(() => expect(asOf()).toBe(`数据截至 ${at(LATER)}`));
    fireEvent.click(refresh());
    await waitFor(() => expect(revenue()).toBe('CNY 0.07'));
    await sleep();
    expect(s.log.slice(before)).toEqual([`${POST}{"set":{"/targetPct":41}}`, `${POST}{"set":{}}`]);
  });
  it('a refresh with a value not yet applied leaves it behind; the preview button applies it, and refreshes when there is none', async () => {
    const s = await start();
    const before = s.log.length;
    s.answers.push(view(data), view({ ...data, targetPct: 30 }), view({ ...data, targetPct: 30 }));
    drag(30);
    for (const press of [refresh, () => button('预览目标'), () => button('预览目标')]) { fireEvent.click(press()); await sleep(); await settled(); }
    expect(s.log.slice(before)).toEqual([`${POST}{"set":{}}`, `${POST}{"set":{"/targetPct":30}}`, `${POST}{"set":{}}`]);
  });
  it('a value the host answered otherwise is not sent again', async () => {
    const s = await start();
    const before = s.log.length;
    s.answers.push(view({ ...data, targetPct: 40 }), view({ ...data, targetPct: 40 }));
    drag(41);
    fireEvent.click(applyTarget());
    await waitFor(() => expect(target().textContent).toContain('目标：40%'));
    fireEvent.click(button('预览目标'));
    await sleep();
    expect(s.log.slice(before)).toEqual([`${POST}{"set":{"/targetPct":41}}`, `${POST}{"set":{}}`]);
  });
  it('a second press while one is under way sends nothing', async () => {
    const s = await start();
    let answer!: (v: Obj) => void;
    s.answers.push(new Promise<Obj>((r) => { answer = r; }));
    const before = s.log.length;
    drag(12);
    for (const b of [refresh(), refresh(), applyTarget(), button('预览目标')]) fireEvent.click(b);
    await sleep();
    expect(s.log.length - before).toBe(1);
    expect([refresh(), applyTarget(), button('预览目标')].map(off)).toEqual([true, true, true]);
    expect(refresh().getAttribute('aria-busy')).toBe('true');
    // the surface can be read and used meanwhile
    fireEvent.click(button('SH-2'));
    drag(13);
    expect(screen.getByRole('group', { name: '明细：运单明细' }).textContent).toContain('SH-2');
    await act(async () => { answer(view(data)); });
    await settled();
    expect(slider().value).toBe('13');
  });
});

describe('going back to what was chosen for the member', () => {
  const mine = (origin = 'member'): Obj => ({ ...bound(), sources: [{ source: 'shipment_profit', params: { target: origin, order: 'default' }, rows: 2 }] });
  const back = () => within(target()).queryByRole('button', { name: '还原：目标毛利率' });
  it('is offered once the member\'s value was applied, sends null for its path, and is gone afterwards', async () => {
    const s = await start();
    const before = s.log.length;
    expect(back()).toBeNull();
    drag(41);
    expect(back()).toBeNull(); // not applied yet
    s.answers.push(view({ ...data, targetPct: 41 }, { bound: mine() }), view(data));
    fireEvent.click(applyTarget());
    await waitFor(() => expect(back()).toBeTruthy());
    await settled();
    drag(30); // a value not applied goes with it
    back()!.focus();
    fireEvent.click(back()!);
    await waitFor(() => expect(back()).toBeNull());
    await settled();
    expect(slider().value).toBe('22');
    expect(status()[0]).toMatch(/^数据已更新/);
    expect(document.activeElement).toBe(slider());
    await sleep();
    expect(s.log.slice(before)).toEqual([`${POST}{"set":{"/targetPct":41}}`, `${POST}{"set":{"/targetPct":null}}`]);
  });
  it('is offered on reopening when the stored refresh used the member\'s value, and not for any other origin', async () => {
    const s = await start({ stored: view({ ...data, targetPct: 41 }, { bound: mine() }) });
    expect(within(group()).getAllByRole('button', { name: /^还原/ })).toHaveLength(2);
    s.answers.push(view(data, { bound: mine('session') }));
    fireEvent.click(refresh());
    await waitFor(() => expect(back()).toBeNull());
  });
  it('a failure keeps the surface and the way back; a refusal is not said of the value in the control', async () => {
    const s = await start({ stored: view({ ...data, targetPct: 41 }, { bound: mine() }) });
    let answer!: (v: Obj) => void;
    s.answers.push(new Promise<Obj>((r) => { answer = r; }), refusal(422, 'surface.set_invalid'));
    fireEvent.click(back()!);
    expect([back()!.getAttribute('aria-busy'), applyTarget().getAttribute('aria-busy')]).toEqual(['true', 'false']);
    await act(async () => { answer(refusal(502, 'surface.fetch_failed')); });
    await settled();
    expect(alerts()).toEqual([`刷新失败，显示的仍是 ${at(LATER)} 的数据`]);
    fireEvent.click(back()!);
    await sleep();
    expect(alerts()).toEqual([`刷新失败，显示的仍是 ${at(LATER)} 的数据`]);
    expect(slider().value).toBe('41');
    expect(back()).toBeTruthy();
  });
});

describe('a refresh that fails leaves the surface (F16)', () => {
  const FAILED = `刷新失败，显示的仍是 ${at(ENDED)} 的数据`, CLOSED = '这个界面已不能刷新，请重新提问', GATE = '你已不能通过这个应用刷新数据', BUSY = '刷新得太频繁，请稍后再试';
  const bad = view(data); (bad.snapshot.content as Obj).extra = 1;
  const cases: [string, Answer, string][] = [
    ['the data could not be fetched', refusal(502, 'surface.fetch_failed'), FAILED], ['the workspace gave up waiting', refusal(502, 'TARGET_UNAVAILABLE'), FAILED],
    ['the network failed', new TypeError('Failed to fetch'), FAILED], ['the delegation was refused', refusal(403, 'DELEGATION_REFUSED'), FAILED], ['the conversation is gone', refusal(410, 'GONE'), FAILED],
    ['the app is no longer published', refusal(409, 'APP_REVOKED'), GATE], ['the app is no longer installed', refusal(404, 'APP_NOT_INSTALLED'), GATE], ['the action is gone', refusal(404, 'ACTION_NOT_FOUND'), GATE],
    ['the member lost the role', refusal(403, 'FORBIDDEN'), GATE], ['the member is erased', refusal(409, 'SUBJECT_ERASED'), GATE], ['the run is not found', refusal(404, 'NOT_FOUND'), FAILED],
    ['the surface can no longer be refreshed', refusal(409, 'surface.refresh_unavailable'), CLOSED], ['a source cannot be used', refusal(409, 'surface.source_unusable'), CLOSED], ['too many', refusal(429, 'QUOTA_EXCEEDED'), BUSY],
    ['the answer is not a view', {}, FAILED], ['the answer is null', { status: 200, body: null }, FAILED],
    ['F21: its snapshot has another id', view(data, { snapshot: { ...snapshot(content(all, { ...data, revenueCents: 9 })), messageId: SID.replace('0', 'f') } }), FAILED],
    ['F21: its snapshot is another surface throughout', view(data, { snapshot: JSON.parse(JSON.stringify(snapshot(content(all, { ...data, revenueCents: 9 }))).replaceAll(SID, SID.replace('0', 'f'))) }), FAILED],
    ['F21: its snapshot does not pass the validation', bad, FAILED],
    ['F21: its snapshot takes the surface away', view(data, { snapshot: snapshot({ a2ui_operations: [{ version: '1.0', deleteSurface: { surfaceId: SID } }] }) }), FAILED],
    ['its time is no time', view({ ...data, revenueCents: 9 }, { asOf: 'soon' }), FAILED],
  ];
  for (const [name, answer, words] of cases) {
    it(`${name}: "${words.slice(0, 12)}…"`, async () => {
      const s = await start();
      s.answers.push(answer, view({ ...data, revenueCents: 100 }));
      fireEvent.click(refresh());
      await waitFor(() => expect(alerts()).toEqual([words]));
      expect(revenue()).toBe('CNY 1,151,316.13');
      expect(asOf()).toBe(`数据截至 ${at(ENDED)}`);
      expect(status()).toEqual(['界面已显示']);
      expect(group().textContent).not.toContain('IDP-HOST-WORDS');
      expect(off(refresh())).toBe(false);
      fireEvent.click(refresh());
      await waitFor(() => expect(revenue()).toBe('CNY 1.00'));
      expect(alerts()).toEqual([]);
    });
  }
  it('a value the host refuses is said beside its control, and is kept to be changed', async () => {
    const s = await start();
    s.answers.push(refusal(422, 'surface.set_invalid'));
    drag(44);
    fireEvent.click(applyTarget());
    await waitFor(() => expect(alerts()).toEqual(['这个值不能用']));
    expect(within(target()).getByRole('alert')).toBeTruthy();
    expect(slider().getAttribute('aria-invalid')).toBe('true');
    expect(document.getElementById(slider().getAttribute('aria-describedby')!)!.textContent).toBe('这个值不能用');
    expect(slider().value).toBe('44');
    expect(off(applyTarget())).toBe(false);
    drag(43);
    expect(alerts()).toEqual([]);
  });
  it('a newer refresh elsewhere is not a failure: what is stored is read and shown', async () => {
    const s = await start();
    s.answers.push(refusal(409, 'superseded'));
    s.reads.push(view({ ...data, revenueCents: 500 }));
    const before = s.log.length;
    s.reads.shift();
    fireEvent.click(refresh());
    await waitFor(() => expect(revenue()).toBe('CNY 5.00'));
    expect(alerts()).toEqual([]);
    expect(asOf()).toBe(`数据截至 ${at(LATER)}`);
    expect(s.log.slice(before)).toEqual([`${POST}{"set":{}}`, GET]);
  });
  it('and when what is stored is what is shown, it is not told as new', async () => {
    const s = await start({ stored: view({ ...data, revenueCents: 500 }) });
    s.answers.push(refusal(409, 'superseded'));
    fireEvent.click(refresh());
    await waitFor(() => expect(s.log.at(-1)).toBe(GET));
    await settled();
    expect([status(), alerts(), revenue()]).toEqual([['界面已显示'], [], 'CNY 5.00']);
  });
  it('and when nothing is stored yet, nothing is said and nothing changes', async () => {
    const s = await start();
    s.answers.push(refusal(409, 'superseded'));
    fireEvent.click(refresh());
    await sleep();
    await settled();
    expect(alerts()).toEqual([]);
    expect(revenue()).toBe('CNY 1,151,316.13');
  });
});

describe('what the member was doing survives a refresh (F17)', () => {
  const grid = () => screen.getByRole('table', { name: '全部运单' });
  const firstRow = () => within(grid()).getAllByRole('row')[1].textContent!;
  async function busy() {
    const s = await start();
    fireEvent.click(within(grid()).getByRole('button', { name: '毛利' }));
    fireEvent.click(within(grid()).getByRole('button', { name: '毛利' })); // descending: SH-2 first
    fireEvent.click(within(grid()).getByRole('button', { name: 'SH-1' }));
    fireEvent.click(button('切换成表格：毛利图'));
    drag(41);
    return s;
  }
  it('the sort, the selected row, the chart shown as a table and a value not applied', async () => {
    const s = await busy();
    s.answers.push(view({ ...data, revenueCents: 100 }));
    fireEvent.click(refresh());
    await waitFor(() => expect(revenue()).toBe('CNY 1.00'));
    expect(within(grid()).getByRole('columnheader', { name: '毛利' }).getAttribute('aria-sort')).toBe('descending');
    expect(firstRow()).toContain('SH-2');
    expect(within(grid()).getByRole('button', { name: 'SH-1' }).getAttribute('aria-pressed')).toBe('true');
    expect(screen.getByRole('group', { name: '明细：运单明细' }).textContent).toContain('SH-1');
    expect(screen.getByRole('table', { name: '毛利图' })).toBeTruthy();
    expect(slider().value).toBe('41');
    expect(off(applyTarget())).toBe(false);
  });
  it('a selected row that is gone is no longer selected, not even when it comes back', async () => {
    const s = await busy();
    s.answers.push(view({ ...data, revenueCents: 1, shipments: [rows[1]] }), view({ ...data, revenueCents: 2 }));
    fireEvent.click(refresh());
    await waitFor(() => expect(revenue()).toBe('CNY 0.01'));
    expect(screen.getByRole('group', { name: '明细：运单明细' }).textContent).toContain('请先选择运单。');
    expect(alerts()).toEqual([]);
    await settled();
    fireEvent.click(refresh());
    await waitFor(() => expect(revenue()).toBe('CNY 0.02'));
    expect(screen.getByRole('group', { name: '明细：运单明细' }).textContent).toContain('请先选择运单。');
  });
  it('a value that is now the shown one is no longer waiting', async () => {
    const s = await busy();
    s.answers.push(view({ ...data, targetPct: 41 }), view({ ...data, targetPct: 12 }));
    fireEvent.click(refresh());
    await waitFor(() => expect(asOf()).toContain(at(LATER)));
    expect(off(applyTarget())).toBe(true);
    await settled();
    fireEvent.click(refresh());
    await waitFor(() => expect(target().textContent).toContain('目标：12%'));
    expect(slider().value).toBe('12');
  });
  it('the keyboard stays where it was, on the control that asked and on any other', async () => {
    const s = await start();
    s.answers.push(view({ ...data, targetPct: 41 }), view({ ...data, targetPct: 41, revenueCents: 2 }), view({ ...data, targetPct: 41, revenueCents: 3 }), view({ ...data, targetPct: 41, revenueCents: 4 }));
    drag(41);
    const where: (() => HTMLElement)[] = [applyTarget, () => button('预览目标'), refresh, () => within(grid()).getByRole('button', { name: 'SH-2' })];
    for (const [i, el] of where.entries()) {
      el().focus();
      fireEvent.click(i === 3 ? refresh() : el());
      await waitFor(() => expect(s.answers).toHaveLength(3 - i));
      await settled();
      expect(document.activeElement).toBe(el());
    }
  });
});

describe('reopening a conversation (F18)', () => {
  it('shows the last refresh with its time, and does not read the events', async () => {
    const s = await start({ stored: view({ ...data, targetPct: 41, revenueCents: 300 }) });
    expect(revenue()).toBe('CNY 3.00');
    expect(asOf()).toBe(`数据截至 ${at(LATER)}`);
    expect(slider().value).toBe('41');
    expect(s.log.filter((l) => /\/events|\/surface/.test(l))).toEqual([GET]);
  });
  it('shows the run\'s own surface when it was never refreshed, and it can be refreshed', async () => {
    const s = await start();
    expect(asOf()).toBe(`数据截至 ${at(ENDED)}`);
    expect(slider().value).toBe('22');
    expect(refresh()).toBeTruthy();
    expect(s.log.filter((l) => /\/events|\/surface/.test(l))).toEqual([GET, 'GET /v1/workspaces/us-ops/runs/ws_1/events']);
    expect(s.refusals).toEqual([]); // the browser's console names every failed request
  });
  for (const [name, o] of [['its events', { bound: READ_ONLY }], ['its last refresh', { stored: view(data, { bound: READ_ONLY }) }]] as [string, Setup][]) {
    it(`is read-only when ${name} offer nothing`, async () => {
      await start(o);
      expect(within(group()).queryByRole('button', { name: /刷新/ })).toBeNull();
      expect(within(group()).queryByRole('slider')).toBeNull();
    });
  }
});

describe('what is offered (F20)', () => {
  const marks = () => [...group().querySelectorAll('*')].map((e) => `${e.localName} ${e.getAttribute('class')} ${e.getAttribute('aria-label')}`);
  it('without inputs and refresh it is drawn exactly as before: read-only values, disabled buttons, no refresh', async () => {
    await start({ bound: READ_ONLY });
    expect(group().querySelector('input, select, textarea')).toBeNull();
    expect(screen.getAllByText('调整将在后续版本提供')).toHaveLength(2);
    expect(screen.getAllByText('操作将在后续版本提供')).toHaveLength(2);
    expect((button('预览目标') as HTMLButtonElement).disabled).toBe(true);
    expect(group().lastElementChild!.className).toBe('surface-asof');
    expect(marks().filter((m) => /刷新|应用|sf-(range|foot|set)/.test(m))).toEqual([]);
  });
  it('with a pinned parameter it can be refreshed and nothing can be set', async () => {
    const s = await start({ bound: bound([]) });
    expect(group().querySelector('input')).toBeNull();
    expect((button('预览目标') as HTMLButtonElement).disabled).toBe(true);
    s.answers.push(view({ ...data, revenueCents: 100 }, { bound: bound([]) }));
    fireEvent.click(refresh());
    await waitFor(() => expect(revenue()).toBe('CNY 1.00'));
  });
  it('an input of another path leaves the control read-only', async () => {
    await start({ bound: bound([{ path: '/marginPct', kind: 'int', min: 0, max: 50 }]) });
    expect(group().querySelector('input')).toBeNull();
    expect(refresh()).toBeTruthy();
  });
  it('a narrower range than the catalog\'s is the control\'s', async () => {
    await start({ bound: bound([{ path: '/targetPct', kind: 'int', min: 10, max: 30 }]) });
    expect([slider().min, slider().max, slider().step, field().min, field().max]).toEqual(['10', '30', '1', '10', '30']);
    expect(target().textContent).toContain('10%');
    fireEvent.change(field(), { target: { value: '31' } });
    expect(off(within(group()).getByRole('button', { name: '应用：调整目标' }))).toBe(true);
  });
  it('the approval\'s button stays disabled, with its note', async () => {
    await start();
    expect((button('复核') as HTMLButtonElement).disabled).toBe(true);
    expect(screen.getAllByText('操作将在后续版本提供')).toHaveLength(1);
  });
  it('what a refresh answers decides anew', async () => {
    const s = await start();
    s.answers.push(view(data, { bound: bound([{ path: '/targetPct', kind: 'int', min: 5, max: 25 }]) }), view(data, { bound: READ_ONLY }));
    fireEvent.click(refresh());
    await waitFor(() => expect(slider().max).toBe('25'));
    await settled();
    fireEvent.click(refresh());
    await waitFor(() => expect(group().querySelector('input')).toBeNull());
  });
  it('a surface that is still being made cannot be refreshed yet', async () => {
    let finish!: () => void;
    const s = setup();
    await screen.findByText('thr_a question', { selector: '.chat-item-title' });
    vi.spyOn(Api.prototype, 'runEvents').mockImplementation(async (_w, _r, _a, on) => {
      on(snapshot() as AGUIEvent, '1'); on({ type: 'CUSTOM', name: 'idp.host/surface.bound', value: bound() }, '2');
      await new Promise<void>((r) => { finish = r; });
      on({ type: 'RUN_FINISHED', outcome: { type: 'success' }, timestamp: Date.parse(ENDED) }, '3');
      return '3';
    });
    fireEvent.change(screen.getByLabelText('消息'), { target: { value: 'show me' } });
    fireEvent.click(screen.getByLabelText('发送'));
    await waitFor(() => expect(status()).toEqual(['界面已显示']));
    expect(within(group()).queryByRole('button', { name: /刷新/ })).toBeNull();
    expect(within(group()).queryByRole('slider')).toBeNull();
    await act(async () => { finish(); });
    await waitFor(() => expect(refresh()).toBeTruthy());
    s.answers.push(view({ ...data, revenueCents: 100 }));
    fireEvent.click(refresh());
    await waitFor(() => expect(revenue()).toBe('CNY 1.00'));
    expect(s.log.at(-1)).toBe('POST /v1/workspaces/us-ops/runs/ws_new/surface/refresh {"set":{}}');
  });
});

describe('leaving the conversation', () => {
  it('ends the refresh, and its late answer changes nothing', async () => {
    const s = setup({ threads: { thr_a: 'ws_1', thr_b: 'ws_2' } });
    await open();
    let answer!: (v: Obj) => void;
    s.answers.push(new Promise<Obj>((r) => { answer = r; }));
    fireEvent.click(refresh());
    expect(s.signals[0].aborted).toBe(false);
    await open('thr_b');
    expect(s.signals[0].aborted).toBe(true);
    await act(async () => { answer(view({ ...data, revenueCents: 999900 })); });
    await sleep();
    expect(screen.getAllByRole('group', { name: '界面' })).toHaveLength(1);
    expect(revenue()).toBe('CNY 1,151,316.13');
    expect(off(refresh())).toBe(false);
  });
});

describe('the controls', () => {
  it('have names of the workspace\'s words and the label, a range and a value that are announced', async () => {
    await start();
    const s = within(group()).getByRole('slider', { name: '调整目标：目标毛利率' }) as HTMLInputElement;
    expect([s.type, s.min, s.max, s.value, s.getAttribute('aria-valuetext')]).toEqual(['range', '0', '50', '22', '22%']);
    const f = within(group()).getByRole('spinbutton', { name: '填写目标：调整目标' }) as HTMLInputElement;
    expect([f.type, f.min, f.max, f.value]).toEqual(['number', '0', '50', '22']);
    drag(41);
    expect(s.getAttribute('aria-valuetext')).toBe('41%');
    expect(f.value).toBe('41'); // both are the one parameter
    expect(target().textContent).toContain('目标：41%');
    expect(target().textContent).toContain('当前数据按 22%');
  });
  it('a label with characters that are not shown is left out of the names', async () => {
    const bad = `a${String.fromCodePoint(0x202e)}b`;
    await start({ event: snapshot(content(column(node('s', 'MarginSlider', { label: bad, value: bind('/targetPct') })))) as AGUIEvent });
    expect(within(group()).getByRole('slider', { name: '调整目标' })).toBeTruthy();
    expect(within(group()).getByRole('button', { name: '应用' })).toBeTruthy();
  });
  it('the field takes whole numbers of the range only; anything else is not applied and withdraws what was set', async () => {
    const s = await start();
    const before = s.log.length;
    const apply = () => within(group()).getByRole('button', { name: '应用：调整目标' });
    fireEvent.change(field(), { target: { value: '41' } });
    expect(off(apply())).toBe(false);
    for (const v of ['51', '-1', '4.5', '4e1', '']) {
      fireEvent.change(field(), { target: { value: '41' } });
      fireEvent.change(field(), { target: { value: v } });
      expect(field().value, v).toBe(v);
      expect(off(apply()), v).toBe(true);
      expect(field().getAttribute('aria-invalid'), v).toBe('true');
      expect(within(group()).getByText('请填 0 到 50 的整数'), v).toBeTruthy();
    }
    fireEvent.keyDown(field(), { key: 'Enter' });
    await sleep();
    expect(s.log.length).toBe(before);
    fireEvent.change(field(), { target: { value: '22' } }); // the shown one
    expect([off(apply()), field().getAttribute('aria-invalid')]).toEqual([true, null]);
    fireEvent.change(field(), { target: { value: '7' } });
    s.answers.push(view({ ...data, targetPct: 7 }));
    fireEvent.keyDown(field(), { key: 'Enter' });
    await waitFor(() => expect(slider().value).toBe('7'));
    expect(s.log.slice(before)).toEqual([`${POST}{"set":{"/targetPct":7}}`]);
  });
  it('a refresh is heard once: the one status line says so, and a failure is one alert', async () => {
    const s = await start();
    const heard: string[] = [];
    const live = '[role="status"], [role="alert"]';
    const watch = new MutationObserver((ms) => {
      const texts = ms.flatMap((m) => [m.target.parentElement?.closest(live), (m.target as Element).closest?.(live), ...[...m.addedNodes].map((n) => (n as Element).closest?.(live))]).filter((e) => e?.isConnected).map((e) => e!.textContent!);
      heard.push(...new Set(texts)); // one turn of the page is one hearing
    });
    watch.observe(group(), { subtree: true, childList: true, characterData: true });
    s.answers.push(view(data), refusal(502, 'surface.fetch_failed'), view(data, { asOf: '2026-12-22T06:00:00Z' }));
    for (let i = 0; i < 3; i++) { fireEvent.click(refresh()); await waitFor(() => expect(s.answers).toHaveLength(2 - i)); await settled(); await sleep(); }
    watch.disconnect();
    expect(heard).toEqual([`数据已更新，截至 ${at(LATER)}`, `刷新失败，显示的仍是 ${at(LATER)} 的数据`, `数据已更新，截至 ${at('2026-12-22T06:00:00Z')}`]);
  });
  it('work the same under StrictMode, as the shell is rendered', async () => {
    const s = await start({ strict: true });
    s.answers.push(view({ ...data, targetPct: 41 }));
    drag(41);
    fireEvent.click(applyTarget());
    await waitFor(() => expect(asOf()).toContain(at(LATER)));
    expect(slider().value).toBe('41');
    expect(s.log.filter((l) => l.startsWith('POST'))).toEqual([`${POST}{"set":{"/targetPct":41}}`]);
  });
  it('the data stays in memory after a refresh: no storage and no console holds it', async () => {
    const seen: string[] = [];
    for (const m of ['log', 'info', 'warn', 'error', 'debug'] as const) vi.spyOn(console, m).mockImplementation((...a: unknown[]) => { seen.push(a.map(String).join(' ')); });
    const s = await start();
    s.answers.push(view({ ...clone(data), shipments: [{ id: 'SECRET-JOB', route: 'r', revenueCents: 424242, costCents: 1 }] }), refusal(502, 'surface.fetch_failed'));
    fireEvent.click(refresh());
    await waitFor(() => expect(group().textContent).toContain('SECRET-JOB'));
    await settled();
    fireEvent.click(refresh());
    await waitFor(() => expect(alerts()).toHaveLength(1));
    expect(JSON.stringify({ ...localStorage }) + JSON.stringify({ ...sessionStorage }) + seen.join()).not.toMatch(/SECRET|424242|4,242\.42/);
  });
});
