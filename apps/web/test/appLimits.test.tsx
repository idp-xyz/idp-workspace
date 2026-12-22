// What a framed app may ask of the member's attention (ADR-0001 D70). The whole way: the message of the app's window, the bridge (packages/bridge),
// shellHandlers, App's notify and confirm, what stands on the page. Only the network, the frame's page and window.confirm are stand-ins.
import { act, fireEvent, render, screen } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { Api } from '../src/api.ts';
import { App } from '../src/App.tsx';
import type { InboxItem, InstalledApp } from '../src/types.ts';

const ws = { workspaceId: 'w1', name: 'ops', displayName: 'Ops' };
const AT = '2026-12-22T03:47:14Z';
const framed = (name: string, title: string): InstalledApp => ({ installation: { installationId: name, app: name, version: '1.0.0' }, digest: 'd', origin: `https://${name}.example`, manifest: { name, version: '1.0.0', title, publisher: 'p',
  entry: { url: `https://${name}.example/` }, capabilities: ['ui.notify', 'actions.invoke'], actions: [{ name: 'pay', title: '付款', target: { kind: 'webhook', url: 'https://x.example/' }, input: { type: 'object' }, confirm: true }] } });
const item: InboxItem = { itemId: 'i1', workspaceId: 'w1', producer: 'p', externalRef: 'e', kind: 'task', title: '一件事', ref: { system: 'eer', kind: 'k', id: '1' }, priority: 'normal', actions: [{ app: 'gone', action: 'x', label: '处理' }], entities: [], status: 'open', version: 1, createdAt: AT, updatedAt: AT };

let invoked = 0;
let confirm: ReturnType<typeof vi.fn<(q?: string) => boolean>>;
beforeEach(() => {
  invoked = 0;
  confirm = vi.fn(() => true);
  vi.stubGlobal('confirm', confirm);
  vi.useFakeTimers({ shouldAdvanceTime: true });
});
afterEach(() => { vi.useRealTimers(); vi.unstubAllGlobals(); localStorage.clear(); });

function shell() {
  const fetcher = (async (url: string) => {
    const json = (v: unknown) => new Response(JSON.stringify(v), { status: 200 });
    if (url === '/shell-config.json') return json({ devMode: true, version: 't' });
    if (url === '/v1/me') return json({ subject: 's', tenant: 't', roles: [] });
    if (url === '/v1/workspaces') return json({ workspaces: [ws] });
    if (url.endsWith('/apps')) return json({ apps: [framed('desk', 'Desk'), framed('till', 'Till')] });
    if (/\/inbox(\?|$)/.test(url)) return json({ items: [item] });
    if (url.endsWith('/actions/invoke')) { invoked++; return json({ invocationId: 'v', app: 'desk', action: 'pay', status: 'succeeded' }); }
    return new Promise<Response>(() => {});
  }) as unknown as typeof fetch;
  const store = new Map<string, string>([['idp-workspace.token', 'tok']]);
  return render(<App api={new Api(fetcher, { getItem: (k) => store.get(k) ?? null, setItem: (k, v) => void store.set(k, v), removeItem: (k) => void store.delete(k) })} />).container;
}

/** opens the app's page; the answers it gets are kept by request id */
async function open(title: string) {
  fireEvent.click(await screen.findByRole('button', { name: title }));
  const win = document.querySelector<HTMLIFrameElement>('iframe.app-frame')!.contentWindow!;
  const answers = new Map<string, string>();
  vi.spyOn(win, 'postMessage').mockImplementation(((m: { id: string; error?: { code: string } }) => void answers.set(m.id, m.error?.code ?? 'ok')) as never);
  let n = 0;
  const post = (method: string, params: unknown) => { const id = `r${++n}`; fireEvent(window, new MessageEvent('message', { origin: `https://${title.toLowerCase()}.example`, source: win, data: { protocol: 'idp.bridge/v1', type: 'request', id, method, params } })); return id; };
  const settle = () => act(async () => { await vi.advanceTimersByTimeAsync(20); });
  const pay = (times: number) => Array.from({ length: times }, () => post('actions.invoke', { action: 'pay', input: {} }));
  return {
    send: pay, answered: (ids: string[]) => ids.map((id) => answers.get(id)),
    notify: async (...messages: string[]) => { const ids = messages.map((message) => post('ui.notify', { message, level: 'info' })); await settle(); return ids.map((id) => answers.get(id)); },
    pay: async (times = 1) => { const ids = pay(times); await settle(); return ids.map((id) => answers.get(id)); },
  };
}
const toasts = () => [...document.querySelectorAll('.toasts > *')].map((t) => t.textContent);
const pass = (ms: number) => act(async () => { await vi.advanceTimersByTimeAsync(ms); });
const words = (n: number, from = 1) => Array.from({ length: n }, (_, i) => `m${i + from}`);

describe('the notifications of a framed app', () => {
  it('ten in a row: three are taken, the last two of them are on the page, the other calls are told RATE_LIMITED', async () => {
    shell();
    const desk = await open('Desk');
    expect(await desk.notify(...words(10))).toEqual(['ok', 'ok', 'ok', ...Array(7).fill('RATE_LIMITED')]);
    expect(toasts()).toEqual(['Desk: m2', 'Desk: m3']);
    await pass(9_000);
    expect(await desk.notify('early')).toEqual(['RATE_LIMITED']);
    await pass(1_000);
    expect(await desk.notify('again')).toEqual(['ok']); // refused calls do not push the wait further
  });
  it('the shell still says its own', async () => {
    shell();
    const desk = await open('Desk');
    await desk.notify(...words(10));
    fireEvent.click(screen.getByRole('button', { name: /^收件箱/ }));
    for (let i = 0; i < 3; i++) fireEvent.click(await screen.findByRole('button', { name: '处理' }));
    const own = 'gone/x 不可用（应用未安装或已撤销）';
    expect(toasts()).toEqual(['Desk: m3', own, own, own]); // four at most, and it is the app's that goes
    fireEvent.click(screen.getByRole('button', { name: '处理' }));
    fireEvent.click(screen.getByRole('button', { name: '处理' }));
    expect(toasts()).toEqual([own, own, own, own]);
    await pass(5_000);
    expect(toasts()).toEqual([]);
  });
  it('an app does not push the shell\'s own off the page', async () => {
    shell();
    for (let i = 0; i < 3; i++) fireEvent.click(await screen.findByRole('button', { name: '处理' }));
    await (await open('Desk')).notify(...words(3));
    expect(toasts()).toEqual([...Array(3).fill('gone/x 不可用（应用未安装或已撤销）'), 'Desk: m3']);
  });
  it('are counted across a new frame, another page and another theme, and for each app by itself', async () => {
    shell();
    await (await open('Desk')).notify(...words(3));
    fireEvent.click(screen.getByRole('button', { name: /^切换到/ }));
    expect(await (await open('Desk')).notify('after the theme')).toEqual(['RATE_LIMITED']);
    fireEvent.click(screen.getByRole('button', { name: /^收件箱/ }));
    expect(document.querySelector('iframe')).toBeNull();
    expect(await (await open('Desk')).notify('after leaving')).toEqual(['RATE_LIMITED']);
    expect(await (await open('Till')).notify('another app')).toEqual(['ok']);
    expect(await (await open('Desk')).notify('back again')).toEqual(['RATE_LIMITED']);
  });
});

describe('the confirmations a framed app causes', () => {
  it('one at a time: while one is asked, a second call is refused and opens no dialog', async () => {
    shell();
    const desk = await open('Desk');
    expect(await desk.pay(5)).toEqual(['ok', ...Array(4).fill('RATE_LIMITED')]);
    expect(confirm).toHaveBeenCalledTimes(1);
    expect(invoked).toBe(1);
    expect(await desk.pay()).toEqual(['ok']); // the member agreed: the next one is asked
    expect(confirm).toHaveBeenCalledTimes(2);
  });
  it('after a refusal the app is not heard for ten seconds, whatever happens to its frame; then the member is asked again', async () => {
    shell();
    confirm.mockReturnValue(false);
    let desk = await open('Desk');
    expect(await desk.pay()).toEqual(['DECLINED']);
    expect(await desk.pay(3)).toEqual(Array(3).fill('RATE_LIMITED'));
    fireEvent.click(screen.getByRole('button', { name: /^切换到/ }));
    fireEvent.click(screen.getByRole('button', { name: /^收件箱/ }));
    desk = await open('Desk');
    await pass(9_000);
    expect(await desk.pay()).toEqual(['RATE_LIMITED']);
    expect(confirm).toHaveBeenCalledTimes(1);
    expect(invoked).toBe(0);
    await pass(1_000);
    confirm.mockReturnValue(true);
    expect(await desk.pay()).toEqual(['ok']);
    expect(confirm).toHaveBeenCalledTimes(2);
  });
  it('what the app sent while the dialog stood is refused too, though the browser delivers it afterwards', async () => {
    shell();
    const desk = await open('Desk');
    // window.confirm stops the page: what is sent meanwhile are tasks of their own, run when the page goes on
    let late: string[] = [];
    confirm.mockImplementationOnce(() => { setTimeout(() => { late = desk.send(3); }, 0); return true; });
    expect(await desk.pay()).toEqual(['ok']);
    expect(desk.answered(late)).toEqual(Array(3).fill('RATE_LIMITED'));
    expect(confirm).toHaveBeenCalledTimes(1);
  });
});
