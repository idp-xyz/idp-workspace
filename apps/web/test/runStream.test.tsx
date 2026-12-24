// A conversation whose connection fails (ADR-0001 D76): the page reads on from the last event it understood, says at last that the connection is lost,
// and never takes a lost connection for a failed run. The page and its client are the real ones; the server is a fetch whose streams the test holds.
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { Mock } from 'vitest';
import { act, fireEvent, render, screen } from '@testing-library/react';
import { Api } from '../src/api.ts';
import { Conversations } from '../src/Conversations.tsx';
import type { InstalledApp } from '../src/types.ts';

const ws = { workspaceId: 'w1', name: 'us-ops', displayName: 'US' };
const apps: InstalledApp[] = [{ installation: { installationId: 'x', app: 'orders', version: '1.0.0' }, digest: 'd', manifest: { name: 'orders', version: '1.0.0', title: 'Orders', publisher: 'p', capabilities: [], actions: [
  { name: 'order.review', title: 'Ask', target: { kind: 'host.run', agent: 'a' }, input: { type: 'object', required: ['message'], properties: { message: { type: 'string' } }, additionalProperties: false } }] } }];
const LOST = '和服务器的连接断了，运行可能还在继续。';

interface Conn { after: string | null; lastEventId?: string; signal: AbortSignal; send(text: string): void; end(): void; fail(): void }
type Answer = 'open' | 'network' | number;

function setup() {
  const conns: Conn[] = [];
  const calls = { invoke: 0, cancel: 0, decide: 0 };
  const state: { answer: Answer; listed: boolean; notify: Mock<(message: string, level: string) => void> } = { answer: 'open', listed: false, notify: vi.fn() };
  const json = (v: unknown, status = 200) => new Response(JSON.stringify(v), { status });
  const fetcher = (async (url: string, init: RequestInit = {}) => {
    const u = new URL(url, 'http://x');
    const p = u.pathname.replace('/v1/workspaces/us-ops', '');
    if (p === '') return json({ workspace: ws, roles: [], member: true });
    if (p === '/conversations') return json({ conversations: state.listed ? [{ threadId: 'thr_1', app: 'orders', action: 'order.review', agent: 'a', runs: 1, firstAt: '2026-12-22T01:00:00Z', lastAt: '2026-12-22T01:00:00Z', lastRunId: 'ws_1' }] : [] });
    if (p === '/actions/invoke') { calls.invoke++; state.listed = true; return json({ invocationId: 'i', app: 'orders', action: 'order.review', status: 'succeeded', result: { id: 'ws_1', threadId: 'thr_1' } }, 201); }
    if (p.endsWith('/messages')) return json({ messages: [{ id: 'u1', role: 'user', content: 'Is it late?' }] });
    if (p.endsWith('/threads/thr_1/runs')) return json({ runs: [{ runId: 'ws_1', status: 'RUNNING', createdAt: '2026-12-22T01:00:00Z' }] });
    if (p.endsWith('/cancel')) { calls.cancel++; return json({ runId: 'ws_1' }); }
    if (p.endsWith('/decide')) { calls.decide++; return json({ toolCallId: 'c1', state: 'CONFIRMED' }); }
    if (!p.endsWith('/events')) return json({});
    const conn = { after: u.searchParams.get('after'), lastEventId: (init.headers as Record<string, string>)['Last-Event-ID'], signal: init.signal! } as Conn;
    conns.push(conn);
    if (state.answer === 'network') throw new TypeError('Failed to fetch');
    if (typeof state.answer === 'number') return json({ error: { code: { 401: 'UNAUTHENTICATED', 403: 'FORBIDDEN', 404: 'NOT_FOUND', 410: 'GONE' }[state.answer] ?? 'TARGET_UNAVAILABLE', message: 'http://idp-host:8450 said no' } }, state.answer);
    let c!: ReadableStreamDefaultController<Uint8Array>;
    const body = new ReadableStream<Uint8Array>({ start: (x) => { c = x; } });
    const quietly = (f: () => void) => { try { f(); } catch { /* it has ended */ } };
    conn.signal.addEventListener('abort', () => quietly(() => c.error(new DOMException('aborted', 'AbortError'))));
    Object.assign(conn, { send: (t: string) => c.enqueue(new TextEncoder().encode(t)), end: () => quietly(() => c.close()), fail: () => quietly(() => c.error(new TypeError('network error'))) });
    return new Response(body, { status: 200, headers: { 'Content-Type': 'text/event-stream' } });
  }) as unknown as typeof fetch;
  const api = new Api(fetcher, { getItem: () => 'tok', setItem: () => {}, removeItem: () => {} });
  render(<Conversations api={api} ws={ws} apps={apps} notify={state.notify} confirm={async () => true} />);
  return { conns, calls, state };
}
const pass = (ms = 0) => act(async () => { await vi.advanceTimersByTimeAsync(ms); });
async function ask() {
  const s = setup();
  await pass(10);
  fireEvent.change(screen.getByLabelText('消息'), { target: { value: 'Is it late?' } });
  fireEvent.click(screen.getByLabelText('发送'));
  await pass(10);
  expect(s.conns).toHaveLength(1);
  return s;
}
const ev = (id: number, e: Record<string, unknown>) => `id: ${id}\ndata: ${JSON.stringify(e)}\n\n`;
const word = (id: number, delta: string) => ev(id, { type: 'TEXT_MESSAGE_CONTENT', messageId: 'm', delta });
const finished = (id: number) => ev(id, { type: 'RUN_FINISHED', outcome: { type: 'success' } });
const interrupt = (id: number) => ev(id, { type: 'RUN_FINISHED', outcome: { type: 'interrupt', interrupts: [{ type: 'confirmation', toolCallId: 'c1', tool: 'sandbox__run', expiresAt: '2027-12-22T01:00:00Z' }] } });
const answer = () => document.querySelector('.turn.assistant .text')?.textContent ?? '';
const turn = () => document.querySelector('.turn.assistant')!;
const button = (name: string) => screen.queryByRole('button', { name });
/** the end of a connection that brought nothing, and the wait until the next one: the milliseconds it took, or -1 when none came in two minutes */
async function waited(conns: Conn[]): Promise<number> {
  const n = conns.length;
  for (let ms = 0; ms <= 120_000; ms += 500) { if (conns.length > n) return ms; await pass(500); }
  return -1;
}

beforeEach(() => { vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout', 'setInterval', 'clearInterval', 'Date'] }); });
afterEach(() => { vi.useRealTimers(); sessionStorage.clear(); localStorage.clear(); });

describe('reading a run on after the connection broke', () => {
  it('N1: goes on after the last event, and repeats no words', async () => {
    const { conns } = await ask();
    conns[0].send(word(1, 'One ') + word(2, 'two '));
    await pass();
    conns[0].send(word(3, 'three '));
    await pass();
    conns[0].fail();
    await pass(2000);
    expect(conns).toHaveLength(2);
    expect([conns[1].after, conns[1].lastEventId]).toEqual(['3', '3']);
    conns[1].send(word(4, 'four.') + finished(5));
    conns[1].end();
    await pass();
    expect(answer()).toBe('One two three four.');
    expect(turn().className).toContain('status-done');
  });

  it('N2: reads an event again whole that was cut in the middle of its data', async () => {
    const { conns } = await ask();
    const second = word(2, 'two.');
    conns[0].send(word(1, 'One ') + second.slice(0, second.length - 9));
    await pass();
    conns[0].fail();
    await pass(2000);
    expect(conns[1]?.after).toBe('1');
    conns[1].send(second + finished(3));
    await pass();
    expect(answer()).toBe('One two.');
  });

  it('N2: does not count an event it could not read, though its lines were whole', async () => {
    const { conns } = await ask();
    conns[0].send(word(1, 'One ') + 'id: 2\ndata: {"type":"TEXT_MESS\n\n');
    await pass();
    conns[0].end();
    await pass(2000);
    expect(conns[1]?.after).toBe('1');
  });

  it('N3: a run that has ended stays ended whatever happens to the connection, and is not read again', async () => {
    const { conns } = await ask();
    conns[0].send(word(1, 'Done.') + finished(2));
    await pass();
    conns[0].fail();
    await pass(60_000);
    expect(turn().className).toContain('status-done');
    expect(conns).toHaveLength(1);
    expect(button('重试')).toBeNull();
  });

  it('N4: waits longer each time, starts over after a new event, and after eight times in a row says that the connection is lost', async () => {
    const { conns, state, calls } = await ask();
    conns[0].send(word(1, 'One '));
    await pass();
    state.answer = 'network';
    conns[0].fail();
    await pass();
    const first = [await waited(conns), await waited(conns), await waited(conns)];
    expect(first).toEqual([1500, 3000, 6000]);
    state.answer = 'open';
    expect(await waited(conns)).toBe(12000);
    conns.at(-1)!.send(word(2, 'two'));
    await pass();
    state.answer = 502;
    conns.at(-1)!.fail(); // the first of the eight
    await pass();
    const second: number[] = [];
    for (let i = 0; i < 7; i++) { expect(screen.queryByText(LOST)).toBeNull(); second.push(await waited(conns)); }
    expect(second).toEqual([1500, 3000, 6000, 12000, 24000, 30000, 30000]);
    await pass();
    expect(screen.getByText(LOST)).toBeTruthy();
    expect(await waited(conns)).toBe(-1);
    expect(calls.invoke).toBe(1);
    expect(document.body.textContent).not.toMatch(/STREAM|HTTP_|TARGET_|idp-host/);
  });

  it('N4: a stream that ends clean with something new is read on at once; one that brought nothing counts', async () => {
    const { conns } = await ask();
    conns[0].send(word(1, 'One '));
    await pass();
    conns[0].end();
    await pass(20);
    expect(conns).toHaveLength(2);
    conns[1].end();
    await pass();
    expect(await waited(conns)).toBe(1500);
    conns[2].end();
    await pass();
    expect(await waited(conns)).toBe(3000);
  });

  it('6.3: a quiet run does not use the budget up: connections that carried keep-alives for a minute start it over', async () => {
    const { conns } = await ask();
    for (let i = 0; i < 10; i++) {
      for (let k = 0; k < 6; k++) { conns.at(-1)!.send(': keep-alive\n\n'); await pass(15_000); }
      conns.at(-1)!.end(); // the token's expiry
      await pass();
      expect(await waited(conns)).toBe(1500);
    }
    expect(screen.queryByText(LOST)).toBeNull();
    expect(screen.getByText('运行中')).toBeTruthy();
  });

  it('N7: a connection that carries no byte for 45 s is given up and made again', async () => {
    const { conns } = await ask();
    await pass(30_000);
    conns[0].send(': keep-alive\n\n');
    await pass(44_000);
    expect(conns[0].signal.aborted).toBe(false);
    await pass(1500);
    expect(conns[0].signal.aborted).toBe(true);
    await pass(1500);
    expect(conns).toHaveLength(2);
    expect(turn().className).toContain('status-running');
  });

  it('N8: a stream that ends with the token is read on with nothing lost and nothing twice', async () => {
    const { conns } = await ask();
    conns[0].send(word(1, 'One '));
    await pass();
    conns[0].end();
    await pass(20);
    conns[1]?.send(word(2, 'two.') + finished(3));
    await pass();
    expect(answer()).toBe('One two.');
  });
});

describe('the lost connection (N5)', () => {
  async function lose(before = '') {
    const s = await ask();
    if (before) { s.conns[0].send(before); await pass(); }
    s.state.answer = 'network';
    s.conns[0].fail();
    await pass(300_000);
    s.state.answer = 'open';
    return s;
  }

  it('offers to connect again, which reads on and does not ask the question again', async () => {
    const { conns, calls } = await lose(word(1, 'One '));
    const n = conns.length;
    expect(screen.getByText(LOST)).toBeTruthy();
    expect(button('重试')).toBeNull();
    expect(screen.queryByText('运行中')).toBeNull();
    expect(document.querySelector('.spinner')).toBeNull();
    expect(screen.queryByLabelText('发送')).toBeNull(); // the run may still go on: no new question (D121: what is typed is said to the run)
    expect((screen.getByLabelText('插话') as HTMLButtonElement).disabled).toBe(true);
    fireEvent.click(button('重新连接')!);
    await pass(10);
    expect(conns).toHaveLength(n + 1);
    expect(conns.at(-1)!.after).toBe('1');
    expect(screen.queryByText(LOST)).toBeNull();
    expect(screen.getByText('运行中')).toBeTruthy();
    conns.at(-1)!.send(word(2, 'two.') + finished(3));
    await pass();
    expect(answer()).toBe('One two.');
    expect(calls.invoke).toBe(1);
  });

  it('has a whole budget again after that', async () => {
    const { conns, state } = await lose();
    state.answer = 'network';
    fireEvent.click(button('重新连接')!);
    await pass(10);
    expect(await waited(conns)).toBe(1500);
    expect(screen.queryByText(LOST)).toBeNull();
  });

  it('can still be stopped, and then connects by itself', async () => {
    const { conns, calls } = await lose();
    const n = conns.length;
    fireEvent.click(screen.getAllByRole('button', { name: '停止' })[0]);
    await pass(10);
    expect(calls.cancel).toBe(1);
    expect(conns).toHaveLength(n + 1);
    conns.at(-1)!.send(ev(1, { type: 'RUN_ERROR', code: 'CANCELED', message: 'x' }));
    await pass();
    expect(turn().className).toContain('status-canceled');
  });

  it('a decision made in it is sent, shown and followed', async () => {
    const { conns, calls } = await lose(interrupt(1));
    fireEvent.click(button('允许')!);
    await pass(10);
    expect(calls.decide).toBe(1);
    expect(conns.at(-1)!.after).toBe('1');
    expect(screen.queryByText(LOST)).toBeNull();
    expect(button('允许')).toBeNull();
  });

  it('says that the sign-in is over when that is what the last answer was', async () => {
    const { conns, state } = await ask();
    state.answer = 401;
    conns[0].fail();
    await pass(300_000);
    expect(screen.getByText('登录已失效，请重新登录')).toBeTruthy();
    expect(button('重新连接')).toBeTruthy();
    expect(button('重试')).toBeNull();
  });
});

describe('what is not worth another try (N6)', () => {
  for (const [status, words] of [[403, '你没有权限执行这个操作'], [404, '找不到对象，它可能已被删除或不属于你']] as const) {
    it(`${status} fails at once, in the member's words`, async () => {
      const { conns, state } = await ask();
      state.answer = status;
      conns[0].fail();
      await pass(120_000);
      expect(conns).toHaveLength(2);
      expect(document.querySelector('.run-end.failed span')?.textContent).toBe(words);
    });
  }

  it('410 is a conversation that was deleted', async () => {
    const { conns, state } = await ask();
    expect(document.querySelectorAll('.chat-item')).toHaveLength(1);
    state.answer = 410;
    state.listed = false;
    conns[0].fail();
    await pass(60_000);
    expect(state.notify).toHaveBeenCalledWith('这个会话已删除', 'info');
    expect(document.querySelectorAll('.chat-item')).toHaveLength(0);
    expect(document.querySelector('.turn')).toBeNull();
    expect(conns).toHaveLength(2);
  });

  it('so is the stream\'s RUN_ERROR ERASED', async () => {
    const { conns, state } = await ask();
    state.listed = false;
    conns[0].send(word(1, 'One') + `data: ${JSON.stringify({ type: 'RUN_ERROR', code: 'ERASED', message: 'the conversation was deleted' })}\n\n`);
    conns[0].end();
    await pass(60_000);
    expect(state.notify).toHaveBeenCalledWith('这个会话已删除', 'info');
    expect(document.querySelector('.turn')).toBeNull();
    expect(conns).toHaveLength(1);
  });
});

describe('a run that waits for a decision (6.2)', () => {
  it('is read on at once after the interruption, and what is decided elsewhere arrives', async () => {
    const { conns } = await ask();
    conns[0].send(interrupt(1));
    conns[0].end();
    await pass(20);
    expect(button('允许')).toBeTruthy();
    expect(conns).toHaveLength(2);
    expect(conns[1].after).toBe('1');
    for (let i = 0; i < 8; i++) { conns[1].send(': keep-alive\n\n'); await pass(15_000); } // it waits as long as it takes
    expect(conns).toHaveLength(2);
    conns[1].send(ev(2, { type: 'CUSTOM', name: 'idp.host/confirmation.decided', value: { toolCallId: 'c1', decision: 'confirm', state: 'CONFIRMED' } }) + word(3, 'Ran.') + finished(4));
    await pass();
    expect(answer()).toBe('Ran.');
    expect(button('允许')).toBeNull();
  });
});
