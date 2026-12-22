// The citation marks while an answer is written (ADR-0001 D84), and what a delta draws again (D85). The page and its client are the real ones; the server
// is a fetch whose event streams, and whose answers about the run, the test holds.
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { act, cleanup, fireEvent, render, screen, within } from '@testing-library/react';
import { Api } from '../src/api.ts';
import { Conversations } from '../src/Conversations.tsx';
import { Markdown } from '../src/agent/markdown.tsx';
import { applyEvent, newAssistantTurn, turnsFromMessages } from '../src/agent/events.ts';
import type { AssistantTurn } from '../src/agent/events.ts';
import { RunSources, citeInfo } from '../src/Sources.tsx';
import type { InstalledApp } from '../src/types.ts';

// what is drawn, counted where the Markdown asks for a mark and where the list asks for a place
const drawn = vi.hoisted(() => ({ marks: [] as number[], places: 0 }));
vi.mock('../src/Sources.tsx', async (original) => {
  const m = await original<typeof import('../src/Sources.tsx')>();
  return { ...m, citeMark: (...a: Parameters<typeof m.citeMark>) => { drawn.marks.push(a[1]); return m.citeMark(...a); } };
});
vi.mock('../src/locator.ts', async (original) => {
  const m = await original<typeof import('../src/locator.ts')>();
  return { ...m, readLocator: (v: unknown) => { drawn.places++; return m.readLocator(v); } };
});

type Obj = Record<string, unknown>;
const ws = { workspaceId: 'w1', name: 'us-ops', displayName: 'US' };
const apps: InstalledApp[] = [{ installation: { installationId: 'x', app: 'orders', version: '1.0.0' }, digest: 'd', manifest: { name: 'orders', version: '1.0.0', title: 'Orders', publisher: 'p', capabilities: [], actions: [
  { name: 'order.review', title: 'Ask', target: { kind: 'host.run', agent: 'a' }, input: { type: 'object', required: ['message'], properties: { message: { type: 'string' } }, additionalProperties: false } }] } }];
const LOST = '和服务器的连接断了，运行可能还在继续。';
const web = (n: number, title = `Web ${n}`, cited = false) => ({ n, title, url: `https://w${n}.example/`, cited });
const kb = (n: number, title = `Policy ${n}`) => ({ n, title, documentId: `d${n}`, where: 'Ch 1', cited: false });

interface Conn { after: string | null; signal: AbortSignal; send(text: string): void; end(): void; fail(): void }
interface Read { signal?: AbortSignal | null; answer(v: Obj | number): void }

/** hold: the reads of the run wait for the test; otherwise each is answered with `run` (a number is a refusal). An answer ignores the signal: it may be on its way when the page gives up */
function setup(o: { runs?: Record<string, Obj[]>; messages?: Record<string, Obj[]>; knowledge?: boolean } = {}) {
  const conns: Conn[] = [];
  const reads: Read[] = [];
  const state = { run: {} as Obj | number, hold: false, holdDecide: false, network: false, decided: () => {}, notify: vi.fn() };
  const json = (v: unknown, status = 200) => new Response(JSON.stringify(v), { status });
  const list = Object.keys(o.runs ?? {}).map((t) => ({ threadId: t, app: 'orders', action: 'order.review', agent: 'a', runs: 1, firstAt: '2026-12-22T01:00:00Z', lastAt: '2026-12-22T01:00:00Z', lastRunId: 'x' }));
  const told = (v: Obj | number) => (typeof v === 'number' ? json({ error: { code: 'TARGET_UNAVAILABLE', message: 'no' } }, v) : json({ runId: 'ws_1', threadId: 'thr_1', status: 'RUNNING', ...v }));
  const fetcher = (async (url: string, init: RequestInit = {}) => {
    const u = new URL(url, 'http://x');
    const p = u.pathname.replace('/v1/workspaces/us-ops', '');
    if (p === '') return json({ workspace: ws, roles: [], member: true });
    if (p === '/conversations') return json({ conversations: list });
    if (p === '/actions/invoke') return json({ invocationId: 'i', app: 'orders', action: 'order.review', status: 'succeeded', result: { id: 'ws_1', threadId: 'thr_1' } }, 201);
    const thread = /^\/threads\/([^/]+)\/(messages|runs)$/.exec(p);
    if (thread) return json({ [thread[2]]: (thread[2] === 'runs' ? o.runs : o.messages)?.[thread[1]] ?? [] });
    if (p.endsWith('/decide')) { if (state.holdDecide) await new Promise<void>((r) => { state.decided = r; }); return json({ toolCallId: 'c1', state: 'CONFIRMED' }); }
    if (/^\/runs\/[^/]+$/.test(p)) {
      if (!state.hold) { reads.push({ signal: init.signal, answer: () => {} }); return told(state.run); }
      return new Promise<Response>((r) => { reads.push({ signal: init.signal, answer: (v) => r(told(v)) }); });
    }
    if (!p.endsWith('/events')) return json({});
    const conn = { after: u.searchParams.get('after'), signal: init.signal! } as Conn;
    conns.push(conn);
    if (state.network) throw new TypeError('Failed to fetch');
    let c!: ReadableStreamDefaultController<Uint8Array>;
    const body = new ReadableStream<Uint8Array>({ start: (x) => { c = x; } });
    const quietly = (f: () => void) => { try { f(); } catch { /* it has ended */ } };
    conn.signal.addEventListener('abort', () => quietly(() => c.error(new DOMException('aborted', 'AbortError'))));
    Object.assign(conn, { send: (t: string) => c.enqueue(new TextEncoder().encode(t)), end: () => quietly(() => c.close()), fail: () => quietly(() => c.error(new TypeError('network error'))) });
    return new Response(body, { status: 200, headers: { 'Content-Type': 'text/event-stream' } });
  }) as unknown as typeof fetch;
  const api = new Api(fetcher, { getItem: () => 'tok', setItem: () => {}, removeItem: () => {} });
  const knowledge = o.knowledge ? { open: () => {}, report: async () => {} } : undefined;
  render(<Conversations api={api} ws={ws} apps={apps} notify={state.notify} confirm={async () => true} knowledge={knowledge} />);
  return { conns, reads, state };
}
const pass = (ms = 0) => act(async () => { await vi.advanceTimersByTimeAsync(ms); });
async function ask(o: Parameters<typeof setup>[0] = {}) {
  const s = setup(o);
  await pass(10);
  fireEvent.change(screen.getByLabelText('消息'), { target: { value: 'How long?' } });
  fireEvent.click(screen.getByLabelText('发送'));
  await pass(10);
  expect(s.conns).toHaveLength(1);
  return s;
}
async function open(title: string) { fireEvent.click(screen.getByText(title, { selector: '.chat-item-title' })); await pass(10); }

let last = 0;
const ev = (e: Obj) => `id: ${++last}\ndata: ${JSON.stringify(e)}\n\n`;
const custom = (name: string, value: Obj) => ev({ type: 'CUSTOM', name: `idp.host/${name}`, value });
const word = (delta: string, messageId = 'm') => ev({ type: 'TEXT_MESSAGE_CONTENT', messageId, delta });
const result = (toolCallId = 'c0') => ev({ type: 'TOOL_CALL_RESULT', toolCallId, content: 'found' });
const checked = (v: Obj) => custom('run.sources', { unverifiedCitations: [], unlistedCitations: [], ...v });
const finished = () => ev({ type: 'RUN_FINISHED', outcome: { type: 'success' } });
const failed = (code = 'MODEL_ERROR') => ev({ type: 'RUN_ERROR', code, message: 'x' });
const interrupt = () => ev({ type: 'RUN_FINISHED', outcome: { type: 'interrupt', interrupts: [{ type: 'confirmation', toolCallId: 'c1', tool: 'sandbox__run', expiresAt: '2027-12-22T01:00:00Z' }] } });
const marks = () => [...document.querySelectorAll('.md [data-cite]')].map((m) => `${m.getAttribute('data-cite')} ${m.getAttribute('data-status')}`);
const words = () => [...document.querySelectorAll('.turn.assistant .text')].map((t) => t.textContent).join('|');
const sources = () => document.querySelector('.sources');
const summary = () => document.querySelector('.sources summary')?.textContent;
const turn = () => document.querySelector('.turn.assistant')!;
const button = (name: string) => screen.queryByRole('button', { name });
const VERDICTS = /回答引用了|回答没有引用|请核对|没有任何来源|不在这次运行/;

beforeEach(() => { last = 0; vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout', 'setInterval', 'clearInterval', 'Date'] }); });
afterEach(() => { cleanup(); vi.useRealTimers(); sessionStorage.clear(); localStorage.clear(); });

describe('the marks while the answer is written (D84)', () => {
  it('P1: a listed number is a mark at once and nothing says it was checked; the end of the run says so', async () => {
    const { conns, state } = await ask();
    // the read that comes just as the run completes: it has the verdicts already
    state.run = { status: 'COMPLETED', sources: [web(1, 'Customs times', true)], knowledgeSources: [kb(2, 'Refund policy')], unverifiedCitations: [9], unlistedCitations: [8] };
    conns[0].send(result() + word('Two days [1], says [2].'));
    await pass(350);
    expect(marks()).toEqual(['1 listed', '2 listed']);
    expect(screen.getByRole('link', { name: '[1] Customs times' })).toBeTruthy();
    expect(screen.getByRole('link', { name: '[2] Refund policy' })).toBeTruthy();
    expect(summary()).toBe('来源（2）· 尚未核对');
    expect(sources()!.textContent).not.toMatch(VERDICTS);
    expect(sources()!.querySelector('.cited, .uncited, .notice')).toBeNull();
    conns[0].send(checked({ sources: [web(1, 'Customs times', true)], knowledgeSources: [kb(2, 'Refund policy')], unverifiedCitations: [9] }) + finished());
    await pass();
    expect(summary()).toBe('来源（2）');
    expect(sources()!.textContent).toMatch(/回答引用了它/);
    expect(sources()!.textContent).toMatch(/回答没有引用/);
    expect(sources()!.textContent).toMatch(/回答引用了 \[9\]/);
  });

  it('P2, item 8: a number that is not listed stays as it was written, group and all, until the check has spoken', async () => {
    const { conns, state } = await ask();
    state.run = { sources: [web(1)] };
    conns[0].send(result() + word('Seen [1], made up [7], both [7, 8], half [1, 7].'));
    await pass(350);
    expect(words()).toBe('Seen [1], made up [7], both [7, 8], half [1][7].');
    expect(marks()).toEqual(['1 listed', '1 listed']);
    conns[0].send(checked({ sources: [web(1, 'Web 1', true)], unverifiedCitations: [7] }) + finished());
    await pass();
    expect(marks()).toEqual(['1 listed', '7 unverified', '7 unverified', '8 unverified', '1 listed', '7 unverified']);
  });

  it('P3: ten tool results in a row make at most three reads, one at a time, and the last of them is read', async () => {
    const { conns, reads, state } = await ask();
    state.hold = true;
    conns[0].send(word('See [1] and [2].'));
    for (let i = 0; i < 10; i++) { conns[0].send(result(`c${i}`)); await pass(100); }
    await pass(350);
    expect(reads).toHaveLength(1);
    conns[0].send(result('c10'));
    await pass(2000);
    expect(reads).toHaveLength(1); // one in flight
    reads[0].answer({ sources: [web(1)] });
    await pass(350);
    expect(marks()).toEqual(['1 listed']);
    expect(reads).toHaveLength(2);
    reads[1].answer({ sources: [web(1), web(2)] });
    await pass(60_000);
    expect(marks()).toEqual(['1 listed', '2 listed']);
    expect(reads.length).toBeLessThanOrEqual(3);
  });

  it('P3, item 4: a read that answers after run.sources writes nothing, and none is made after it', async () => {
    const { conns, reads, state } = await ask();
    state.hold = true;
    conns[0].send(result() + word('See [1] and [7].'));
    await pass(350);
    expect(reads).toHaveLength(1);
    conns[0].send(result('c2') + checked({ sources: [web(1, 'Web 1', true)], unverifiedCitations: [7] }));
    await pass();
    expect(reads[0].signal?.aborted).toBe(true);
    reads[0].answer({ sources: [web(1, 'Late')] });
    await pass(5000);
    expect(summary()).toBe('来源（1）');
    expect(document.body.textContent).not.toContain('Late');
    conns[0].send(finished());
    await pass(5000);
    expect(marks()).toEqual(['1 listed', '7 unverified']);
    expect(reads).toHaveLength(1);
  });

  it('P4, item 5: a read that fails says nothing, and is made again, later each time, without another tool result', async () => {
    const { conns, reads, state } = await ask();
    state.run = 502;
    conns[0].send(result() + word('See [1]'));
    await pass(350);
    expect(reads).toHaveLength(1);
    await pass(1400);
    expect(reads).toHaveLength(1);
    await pass(200);
    expect(reads).toHaveLength(2);
    expect(turn().className).toContain('status-running');
    expect(state.notify).not.toHaveBeenCalled();
    expect(sources()).toBeNull();
    state.run = { sources: [web(1)] };
    await pass(2000);
    expect(reads).toHaveLength(2);
    conns[0].send(word(' and on.'));
    await pass(1500);
    expect(marks()).toEqual(['1 listed']);
    await pass(60_000);
    expect(reads).toHaveLength(3);
  });

  it('item 5: reads that keep failing stop with the budget of a lost run, and go on with the next result', async () => {
    const { conns, reads, state } = await ask();
    state.run = 502;
    conns[0].send(result() + word('See [1]'));
    for (let i = 0; i < 20; i++) { conns[0].send(': keep-alive\n\n'); await pass(30_000); }
    expect(reads).toHaveLength(8);
    state.run = { sources: [web(1)] };
    conns[0].send(result('c2'));
    await pass(350);
    expect(marks()).toEqual(['1 listed']);
  });

  it('P5: a hostile title of a source not yet checked is only text, cleaned and cut in the name', async () => {
    const { conns, state } = await ask();
    state.run = { sources: [web(1, `Pay‮ now\u0000\n⁦ here​ ${'long '.repeat(400)}`), { n: 4, title: 'x', url: 'javascript:alert(1)' }, { n: 'x', title: 'bad', url: 'u' }], knowledgeSources: [kb(3, '"><img src=x onerror=alert(1)>')] };
    conns[0].send(result() + word('[1] [3]'));
    await pass(350);
    const [a, b] = [...document.querySelectorAll('.md [data-cite]')].map((m) => m.getAttribute('aria-label')!);
    expect(a).not.toMatch(/[\p{Cc}\p{Cf}]/u);
    expect(a.startsWith('[1] Pay now here')).toBe(true);
    expect(a.length).toBeLessThan(200);
    expect(b).toBe('[3] "><img src=x onerror=alert(1)>');
    expect(document.querySelector('.turn.assistant img')).toBeNull();
    expect(document.querySelector('a[href^="javascript"]')).toBeNull();
    expect(summary()).toBe('来源（3）· 尚未核对');
  });

  it('P9: what a sub-agent found is listed after its delegation came back, and not asked for before', async () => {
    const { conns, reads, state } = await ask();
    state.run = { sources: [web(1)], knowledgeSources: [kb(2)] };
    conns[0].send(custom('subagent.finished', { status: 'COMPLETED' }) + word('It says [2].'));
    await pass(1000);
    expect(reads).toHaveLength(0);
    conns[0].send(result('delegate'));
    await pass(350);
    expect(marks()).toEqual(['2 listed']);
  });

  it('item 10: a context that gave numbers is read; one that gave none, a package and a numbering are not', async () => {
    const { conns, reads, state } = await ask();
    state.run = { knowledgeSources: [kb(1)] };
    conns[0].send(custom('context.resolved', { items: 2 }) + custom('context.stale', { reason: 'x', numbered: 0 }) + custom('context.package', { numbered: 2 }) + custom('citations.numbered', { numbered: 2 }));
    await pass(1000);
    expect(reads).toHaveLength(0);
    conns[0].send(custom('context.resolved', { items: 2, numbered: 2 }));
    await pass(350);
    expect(reads).toHaveLength(1);
    conns[0].send(custom('context.stale', { reason: 'x', numbered: 1 }));
    await pass(350);
    expect(reads).toHaveLength(2);
  });

  it('item 7: the list stays folded while the answer is written, and one that the member opened stays open', async () => {
    const { conns, state } = await ask();
    state.run = { sources: [1, 2, 3].map((n) => web(n)) };
    conns[0].send(result() + word('[1]'));
    await pass(350);
    const details = () => document.querySelector('.sources details') as HTMLDetailsElement;
    expect(details().open).toBe(false);
    fireEvent.click(document.querySelector('.md .cite')!);
    expect(details().open).toBe(true);
    const el = details();
    state.run = { sources: [1, 2, 3, 4, 5, 6].map((n) => web(n)) };
    conns[0].send(result('c2'));
    await pass(350);
    expect(summary()).toBe('来源（6）· 尚未核对');
    expect(details().open).toBe(true);
    conns[0].send(checked({ sources: [1, 2, 3, 4, 5, 6].map((n) => web(n)) }) + finished());
    await pass();
    expect(details()).toBe(el); // the same list: a form half filled in is kept
    expect(details().open).toBe(true);
  });
});

describe('where a read is written (items 2 to 4)', () => {
  it('the next event does not wipe the sources', async () => {
    const { conns, state } = await ask();
    state.run = { sources: [web(1)] };
    conns[0].send(result() + word('See [1]'));
    await pass(350);
    conns[0].send(word(' and more.'));
    await pass();
    expect(words()).toBe('See [1] and more.');
    expect(marks()).toEqual(['1 listed']);
  });

  it('a late read leaves the mark of a lost connection', async () => {
    const { conns, reads, state } = await ask();
    state.hold = true;
    conns[0].send(result() + word('See [1]'));
    await pass(350);
    state.network = true;
    conns[0].fail();
    await pass(300_000);
    expect(screen.getByText(LOST)).toBeTruthy();
    reads[0]?.answer({ sources: [web(1)] });
    await pass();
    expect(marks()).toEqual(['1 listed']);
    expect(screen.getByText(LOST)).toBeTruthy();
  });

  it('item 5: what is still owed when the connection was lost is read when the member connects again', async () => {
    const { conns, reads, state } = await ask();
    state.run = 502;
    conns[0].send(result() + word('See [1]'));
    await pass(20);
    state.network = true;
    conns[0].fail();
    await pass(300_000);
    expect(reads).toHaveLength(8);
    state.network = false;
    state.run = { sources: [web(1)] };
    fireEvent.click(button('重新连接')!);
    await pass(350);
    expect(marks()).toEqual(['1 listed']);
  });

  async function waiting() {
    const s = await ask();
    s.state.hold = s.state.holdDecide = true;
    s.conns[0].send(result() + word('See [1]') + interrupt());
    s.conns[0].end();
    await pass(350);
    fireEvent.click(button('允许')!);
    await pass();
    return s;
  }
  it('item 3: a decision in flight is shown though a read came in between, and a later read leaves it', async () => {
    const { conns, reads, state } = await waiting();
    reads[0]?.answer({ sources: [web(1)] });
    await pass();
    state.decided();
    await pass();
    expect(button('允许')).toBeNull();
    expect(screen.getByText('已确认')).toBeTruthy();
    expect(marks()).toEqual(['1 listed']);
    expect(conns).toHaveLength(2);
  });
  it('item 3: the same when an event came in between', async () => {
    const { conns, state } = await waiting();
    conns[1].send(custom('model.usage', { inputTokens: 1, outputTokens: 1, model: 'm' }));
    await pass();
    state.decided();
    await pass();
    expect(button('允许')).toBeNull();
    expect(turn().className).toContain('status-running');
  });
  it('item 3: the answer to a decision that comes after the run has ended does not set it going again', async () => {
    const { conns, state } = await waiting();
    conns[1].send(custom('confirmation.decided', { toolCallId: 'c1', decision: 'confirm', state: 'CONFIRMED' }) + finished());
    await pass();
    state.decided();
    await pass();
    expect(turn().className).toContain('status-done');
  });

  it('item 3: nor does it take a call that has its result back to "confirmed"', async () => {
    const { conns, state } = await waiting();
    conns[1].send(custom('confirmation.decided', { toolCallId: 'c1', decision: 'confirm', state: 'CONFIRMED' }) + result('c1'));
    await pass();
    state.decided();
    await pass();
    expect(screen.queryByText('已确认')).toBeNull();
    expect(turn().className).toContain('status-running');
  });

  it('item 4: a read answered after the member went to another conversation writes nothing', async () => {
    const going = { runId: 'ws_1', status: 'RUNNING', createdAt: '2026-12-22T01:00:00Z' };
    const { conns, reads, state } = setup({
      runs: { thr_a: [going], thr_b: [{ ...going, runId: 'ws_2' }] },
      messages: { thr_a: [{ id: 'u1', role: 'user', content: 'Question A' }], thr_b: [{ id: 'u2', role: 'user', content: 'Question B' }] },
    });
    state.hold = true;
    await pass(50);
    await open('Question A');
    conns[0].send(result() + word('A [1]'));
    await pass(350);
    expect(reads).toHaveLength(1);
    await open('Question B');
    expect(reads[0].signal?.aborted).toBe(true);
    conns[1].send(word('B [1]'));
    await pass();
    reads[0].answer({ sources: [web(1, 'Of A')] });
    await pass(5000);
    expect(words()).toBe('B [1]');
    expect(marks()).toEqual([]);
    expect(sources()).toBeNull();
    expect(reads).toHaveLength(1);
  });
});

describe('a run that failed or was canceled (item 1)', () => {
  const SAID = 'See [1] and [7], both [7, 8].';
  const RUN = { sources: [web(1, 'Web 1', true), web(2)], knowledgeSources: [kb(3)], unverifiedCitations: [7], unlistedCitations: [8] };
  const shown = () => [words(), marks(), sources()?.outerHTML];
  for (const [code, status, before] of [['MODEL_ERROR', 'FAILED', ''], ['CANCELED', 'CANCELED', ''], ['MODEL_ERROR', 'FAILED', 'checked']]) {
    it(`${status}${before && ', with run.sources before it'}: shows the same live and after a reload, and nothing as checked`, async () => {
      const { conns, state } = await ask();
      state.run = RUN;
      conns[0].send(result() + word(SAID) + (before ? checked(RUN) : '') + failed(code));
      conns[0].end();
      await pass(350);
      const live = shown();
      expect(live[0]).toBe(SAID);
      expect(live[1]).toEqual(['1 listed']);
      expect(summary()).toBe('来源（3）· 尚未核对');
      expect(sources()!.textContent).not.toMatch(VERDICTS);
      cleanup();
      setup({ runs: { thr_1: [{ runId: 'ws_1', status, createdAt: '2026-12-22T01:00:00Z', failureCode: code, ...RUN }] },
        messages: { thr_1: [{ id: 'u1', role: 'user', content: 'How long?' }, { id: 'a1', role: 'assistant', content: SAID }] } });
      await pass(50);
      await open('How long?');
      expect(turn().className).toContain(`status-${status.toLowerCase()}`);
      expect(shown()).toEqual(live);
    });
  }

  it('item 4: the sources of its last moments are read before it is left, once', async () => {
    const { conns, reads, state } = await ask();
    state.run = { sources: [web(1)] };
    conns[0].send(result() + word('See [1]') + failed());
    conns[0].end();
    await pass(10);
    expect(marks()).toEqual(['1 listed']);
    await pass(60_000);
    expect(reads).toHaveLength(1);
    expect(turn().className).toContain('status-failed');
  });
  it('item 4: a read under way at the failure does not overwrite that last one', async () => {
    const { conns, reads, state } = await ask();
    state.hold = true;
    conns[0].send(result() + word('See [1] and [2]'));
    await pass(350);
    conns[0].send(result('c2') + failed());
    conns[0].end();
    await pass(10);
    expect(reads).toHaveLength(2);
    reads[1].answer({ sources: [web(1), web(2)] });
    await pass();
    reads[0].answer({ sources: [web(1)] });
    await pass(5000);
    expect(marks()).toEqual(['1 listed', '2 listed']);
  });

  it('item 6: what is not checked holds no verdict, wherever it came from; an empty check leaves nothing of it', () => {
    const at = newAssistantTurn('r', 'running');
    const say = (t: AssistantTurn, type: string, more: Obj) => applyEvent(t, { type, ...more });
    const known = say(at, 'CUSTOM', { name: 'idp.host/run.sources', value: RUN });
    expect(known.evidence?.provisional).toBeUndefined();
    const over = say(known, 'RUN_ERROR', { code: 'MODEL_ERROR' }).evidence!;
    expect(over.provisional).toBe(true);
    expect(over.sources!.map((s) => s.cited)).toEqual([false, false]);
    expect([over.unverified ?? [], over.unlisted ?? []]).toEqual([[], []]);
    const [, old] = turnsFromMessages([{ id: 'u', role: 'user', content: 'q' }], [{ runId: 'r', status: 'FAILED', ...RUN }]) as AssistantTurn[];
    expect(old.evidence).toEqual(over);
    expect(say({ ...at, evidence: over }, 'CUSTOM', { name: 'idp.host/run.sources', value: {} }).evidence).toBeUndefined();
    const [, bare] = turnsFromMessages([{ id: 'u', role: 'user', content: 'q' }], [{ runId: 'r', status: 'FAILED', unverifiedCitations: [7] }]) as AssistantTurn[];
    expect(bare.evidence).toBeUndefined();
  });
});

describe('the rules of the marks that are not checked', () => {
  const p = { sources: [web(1), web(4)], knowledgeSources: [kb(4)], provisional: true };
  it('a listed number glued to a word and a number of two sources read as they will at the end', () => {
    const { container } = render(<div><Markdown text={'growth[1] array[3] a[7, 8] [4] [7][1]'} cites={citeInfo('r', p)} /><RunSources {...p} anchor="r" /></div>);
    expect(marks()).toEqual(['1 listed', '4 conflict', '1 listed']);
    expect(container.querySelector('.md')!.textContent).toBe('growth[1] array[3] a[7, 8] [4] [7][1]');
    expect(within(container).getByText('编号冲突')).toBeTruthy();
  });
});

describe('a run that is still going when the page is opened (P7)', () => {
  it('shows what the thread already says of it, and reads once for all the events that are told again', async () => {
    const { conns, reads, state } = setup({ runs: { thr_a: [{ runId: 'ws_1', status: 'RUNNING', createdAt: '2026-12-22T01:00:00Z', sources: [web(1, 'Seed', true)] }] }, messages: { thr_a: [{ id: 'u1', role: 'user', content: 'Question A' }] } });
    await pass(50);
    await open('Question A');
    conns[0].send(word('See [1] and [2].'));
    await pass();
    expect(marks()).toEqual(['1 listed']);
    expect(summary()).toBe('来源（1）· 尚未核对');
    expect(sources()!.textContent).not.toMatch(VERDICTS);
    expect(reads).toHaveLength(0);
    state.run = { sources: [web(1), web(2)] };
    conns[0].send(custom('context.resolved', { numbered: 1 }) + [1, 2, 3, 4, 5].map((i) => result(`c${i}`)).join(''));
    await pass(5000);
    expect(reads).toHaveLength(1);
    expect(marks()).toEqual(['1 listed', '2 listed']);
  });
});

describe('what a delta draws again (D85, P8)', () => {
  it('only the block that grew: not the other turns, not its own earlier block, not the lists; and a block already drawn gets its marks when the sources come', async () => {
    const { conns, state } = setup({ knowledge: true,
      runs: { thr_a: [{ runId: 'ws_0', status: 'COMPLETED', createdAt: '2026-12-21T01:00:00Z', sources: [web(11, 'Old', true)], knowledgeSources: [kb(12)] }, { runId: 'ws_1', status: 'RUNNING', createdAt: '2026-12-22T01:00:00Z' }] },
      messages: { thr_a: [{ id: 'u1', role: 'user', content: 'Question A' }, { id: 'a1', role: 'assistant', content: 'Old [11].' }, { id: 'u2', role: 'user', content: 'And now?' }] } });
    await pass(50);
    await open('Question A');
    state.run = { sources: [web(1), web(2)], knowledgeSources: [kb(3)] };
    conns[0].send(word('First [1].', 'm1') + result());
    await pass();
    expect(marks()).toEqual(['11 listed']);
    await pass(350);
    expect(marks()).toEqual(['11 listed', '1 listed']);
    conns[0].send(word('Then [2]', 'm2'));
    await pass();
    drawn.marks = [];
    drawn.places = 0;
    for (const w of [' one', ' two', ' three']) { conns[0].send(word(w, 'm2')); await pass(); }
    expect(words()).toBe('Old [11].|First [1].|Then [2] one two three');
    expect([...new Set(drawn.marks)]).toEqual([2]);
    expect(drawn.places).toBe(0);
  });
});
