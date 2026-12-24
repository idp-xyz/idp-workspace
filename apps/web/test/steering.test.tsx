// What the member says to a run that is in progress (ADR-0001 D120-D122): where the turn shows it and what became of it, live and in the history, and the
// box it is written in. The page and its client are the real ones; the server is a fetch whose event stream and whose answers the test holds.
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { act, cleanup, fireEvent, render, screen } from '@testing-library/react';
import { Api } from '../src/api.ts';
import { Conversations } from '../src/Conversations.tsx';
import { applyEvent, newAssistantTurn, turnsFromMessages } from '../src/agent/events.ts';
import type { AGUIEvent, AssistantTurn, HostMessage, HostRun, Turn } from '../src/agent/events.ts';
import { sourcesReader } from '../src/sourcesReader.ts';
import type { InstalledApp } from '../src/types.ts';

type Obj = Record<string, unknown>;
const custom = (name: string, value: Obj): AGUIEvent => ({ type: 'CUSTOM', name: `idp.host/${name}`, value });
const received = (messageId: string, content = `words of ${messageId}`) => custom('message.received', { messageId, content, createdAt: '2026-12-24T01:00:00Z' });
const delivered = (messageId: string, step = 2) => custom('message.delivered', { messageId, step });
const STARTED = { type: 'RUN_STARTED' }, STEP = { type: 'STEP_STARTED', stepName: 's' }, FINISHED = { type: 'RUN_FINISHED', outcome: { type: 'success' } };
const says = (messageId: string, text: string): AGUIEvent[] => [{ type: 'TEXT_MESSAGE_START', messageId, role: 'assistant' }, { type: 'TEXT_MESSAGE_CONTENT', messageId, delta: text }, { type: 'TEXT_MESSAGE_END', messageId }];
const calls = (id: string, tool = 'orders__find'): AGUIEvent[] => [{ type: 'TOOL_CALL_START', toolCallId: id, toolCallName: tool }, { type: 'TOOL_CALL_ARGS', toolCallId: id, delta: '{}' }, { type: 'TOOL_CALL_END', toolCallId: id }];
const result = (id: string): AGUIEvent => ({ type: 'TOOL_CALL_RESULT', toolCallId: id, content: 'found' });
const asks = (id: string): AGUIEvent[] => [custom('confirmation.required', { toolCallId: id, tool: 'orders__find', expiresAt: '2027-12-24T01:00:00Z' }),
  { type: 'RUN_FINISHED', outcome: { type: 'interrupt', interrupts: [{ type: 'confirmation', toolCallId: id, tool: 'orders__find', expiresAt: '2027-12-24T01:00:00Z' }] } }];
const play = (events: AGUIEvent[], start: AssistantTurn = newAssistantTurn('r1')) => events.reduce((t, ev, i) => applyEvent(t, ev, String(i + 1)), start);
/** the blocks of a turn and what waits after them, in words: what the member sees from top to bottom */
const shape = (t: Turn | undefined) => (t?.kind !== 'assistant' ? [] : [...t.blocks.map((b) => (b.kind === 'text' || b.kind === 'said' ? `${b.kind}: ${b.text}` : b.kind === 'tool' ? `tool ${b.call.toolCallId}: ${b.call.state}` : b.kind)),
  ...(t.waiting ?? []).map((w) => `waiting: ${w.text}`)]);

describe('the words of the member among the events of a run (D122)', () => {
  it('wait at the end of the turn, and stand where the step began that took them', () => {
    const before = [STARTED, STEP, ...says('m1', 'Looking.'), ...calls('c1'), received('a'), result('c1')];
    expect(shape(play(before))).toEqual(['text: Looking.', 'tool c1: done', 'waiting: words of a']);
    expect(shape(play([...before, received('b'), STEP, delivered('a'), delivered('b'), ...says('m2', 'Then so.'), received('c'), ...says('m3', 'And so.')])))
      .toEqual(['text: Looking.', 'tool c1: done', 'said: words of a', 'said: words of b', 'text: Then so.', 'text: And so.', 'waiting: words of c']);
  });

  it('stand before the first answer when the first step took them, and between two answers when the run went on', () => {
    expect(shape(play([STARTED, received('a'), STEP, delivered('a', 1), ...says('m1', 'Yes.'), FINISHED]))).toEqual(['said: words of a', 'text: Yes.']);
    expect(shape(play([STARTED, STEP, ...says('m1', 'Done.'), received('a'), STEP, delivered('a'), ...says('m2', 'Changed.'), FINISHED]))).toEqual(['text: Done.', 'said: words of a', 'text: Changed.']);
  });

  it('are there once however often they are told of, and an event that names none of them adds nothing', () => {
    const t = play([received('a'), received('a'), STEP, delivered('a'), delivered('a'), received('a'), delivered('x'), custom('message.received', { content: 'no id' }), custom('message.received', {})]);
    expect(shape(t)).toEqual(['said: words of a']);
  });

  it('do not end an interruption, which is not the end of the run either', () => {
    const t = play([STARTED, STEP, ...calls('c1'), ...asks('c1'), received('a')]);
    expect(t.status).toBe('awaiting');
    expect(shape(t)).toEqual(['tool c1: pending', 'waiting: words of a']);
  });

  it('that no step has taken when the run ends still wait: that is how the page knows', () => {
    for (const end of [FINISHED, { type: 'RUN_ERROR', code: 'MODEL_ERROR', message: 'x' }, { type: 'RUN_ERROR', code: 'CANCELED', message: 'x' }]) {
      expect(shape(play([STARTED, STEP, ...says('m1', 'Done.'), received('a'), end]))).toEqual(['text: Done.', 'waiting: words of a']);
    }
  });
});

describe('a run that went on after it had told its sources', () => {
  const told = (n: number) => custom('run.sources', { sources: [{ n, title: `W${n}`, url: 'https://a.example/', cited: true }], unverifiedCitations: [9], unlistedCitations: [] });
  it('has nothing checked until it tells them again, and the last ones count', () => {
    const first = play([STARTED, STEP, ...says('m1', 'See [1].'), received('a'), told(1)]);
    expect([first.evidence?.provisional, first.evidence?.unverified]).toEqual([undefined, [9]]);
    const on = play([STEP, delivered('a')], first);
    expect([on.evidence?.provisional, on.evidence?.sources?.map((s) => [s.n, s.cited]), on.evidence?.unverified]).toEqual([true, [[1, false]], undefined]);
    expect(play([told(2), FINISHED], on).evidence).toMatchObject({ sources: [{ n: 2, cited: true }], unverified: [9] });
    expect(play([custom('run.sources', {}), FINISHED], on).evidence).toBeUndefined();
  });
});

describe('the reader of a run\'s sources', () => {
  it('starts anew when it is asked after it was stopped in the middle of a read, whose answer counts for nothing', async () => {
    vi.useFakeTimers();
    const answers: ((v: string) => void)[] = [], written: string[] = [], over = new AbortController();
    const reader = sourcesReader(() => new Promise<string>((r) => { answers.push(r); }), (v) => written.push(v), over.signal);
    reader.ask();
    await vi.advanceTimersByTimeAsync(300);
    reader.stop();
    reader.ask();
    await vi.advanceTimersByTimeAsync(300);
    expect(answers).toHaveLength(2);
    answers[0]('old');
    answers[1]('new');
    await vi.advanceTimersByTimeAsync(0);
    expect(written).toEqual(['new']);
    over.abort();
    reader.ask();
    await vi.advanceTimersByTimeAsync(5000);
    expect(answers).toHaveLength(2);
  });
});

describe('the calls of a run that has ended', () => {
  it('that have no result were not carried out: live, as after a reload', () => {
    const events = [STARTED, STEP, ...calls('c1'), result('c1'), ...calls('c2'), ...calls('c3'), custom('tool.denied', { toolCallId: 'c4', tool: 't', reason: 'r' }), custom('confirmation.required', { toolCallId: 'c5', tool: 't' }),
      custom('confirmation.required', { toolCallId: 'c6', tool: 't' }), custom('confirmation.decided', { toolCallId: 'c6', decision: 'confirm' })];
    const states = (t: AssistantTurn) => shape(t).map((s) => s.split(': ')[1]);
    expect(states(play(events))).toEqual(['done', 'running', 'running', 'denied', 'pending', 'confirmed']);
    for (const end of [FINISHED, { type: 'RUN_ERROR', code: 'CANCELED', message: 'x' }]) expect(states(play([...events, end]))).toEqual(['done', 'unanswered', 'unanswered', 'denied', 'unanswered', 'unanswered']);
    const call = (id: string) => ({ id, type: 'function', function: { name: 't', arguments: '{}' } });
    const messages = [{ id: 'u1', role: 'user', content: 'q' }, { id: 'a1', role: 'assistant', toolCalls: [call('c1'), call('c2')] }, { id: 't1', role: 'tool', toolCallId: 'c1', content: 'found' }];
    for (const status of ['COMPLETED', 'FAILED', 'CANCELED']) expect(shape(turnsFromMessages(messages, [{ runId: 'r1', status }])[1])).toEqual(['tool c1: done', 'tool c2: unanswered']);
    for (const status of ['RUNNING', 'AWAITING_INPUT']) expect(shape(turnsFromMessages(messages, [{ runId: 'r1', status }])[1])).toEqual(['tool c1: done', 'tool c2: running']);
  });
});

describe('the words of the member in the history of a thread (D122)', () => {
  const u = (id: string, content: string): HostMessage => ({ id, role: 'user', content });
  const i = (id: string, content = `words of ${id}`): HostMessage => ({ id, role: 'user', content, kind: 'interjection' });
  const a = (id: string, content: string): HostMessage => ({ id, role: 'assistant', content });
  const run = (runId: string, more: Partial<HostRun> = {}): HostRun => ({ runId, status: 'COMPLETED', ...more });
  const view = (turns: Turn[]) => turns.map((t) => (t.kind === 'user' ? `user: ${t.text}` : [t.runId, t.status, ...shape(t)].join(' | ')));

  it('open no turn and count for no run: every later question keeps its own', () => {
    expect(view(turnsFromMessages([u('u1', 'one'), a('a1', 'Looking.'), i('x'), i('y'), a('a2', 'So.'), u('u2', 'two'), u('u3', 'three'), a('a3', 'Three.')],
      [run('r1'), run('r2', { status: 'FAILED' }), run('r3', { attachments: [{ position: 1, name: 'f.pdf' }] })])))
      .toEqual(['user: one', 'r1 | done | text: Looking. | said: words of x | said: words of y | text: So.', 'user: two', 'r2 | failed', 'user: three', 'r3 | done | text: Three.']);
  });

  it('that the first step took open the turn of that run, though the run said nothing', () => {
    expect(view(turnsFromMessages([u('u1', 'one'), i('x'), a('a1', 'Yes.'), u('u2', 'two'), i('y'), u('u3', 'three')], [run('r1'), run('r2', { status: 'CANCELED' }), run('r3')])))
      .toEqual(['user: one', 'r1 | done | said: words of x | text: Yes.', 'user: two', 'r2 | canceled | said: words of y', 'user: three', 'r3 | done']);
  });

  it('look the same as they did while the run went on', () => {
    const live = play([STARTED, received('x'), STEP, delivered('x', 1), ...says('m1', 'Done.'), received('y'), received('z'), STEP, delivered('y'), ...says('m2', 'Changed.'), FINISHED]);
    const [, old] = turnsFromMessages([u('u1', 'q'), i('x'), a('m1', 'Done.'), i('y'), a('m2', 'Changed.')], [run('r1', { undeliveredMessages: [{ messageId: 'z', content: 'words of z', createdAt: 'x' }] })]);
    expect(shape(old)).toEqual(shape(live));
  });

  it('that the run did not get come from its record, those that have the shape, once', () => {
    const undeliveredMessages = [{ messageId: 'x', content: 'late' }, { messageId: 'x', content: 'late' }, null, 'x', { messageId: 7, content: 'n' }, { messageId: 'y' }, { messageId: '', content: 'n' }, { messageId: 'z', content: 'later' }];
    expect(view(turnsFromMessages([u('u1', 'one'), u('u2', 'two'), a('a2', 'Two.')], [run('r1', { status: 'FAILED', undeliveredMessages }), run('r2', { undeliveredMessages: 'x' })])))
      .toEqual(['user: one', 'r1 | failed | waiting: late | waiting: later', 'user: two', 'r2 | done | text: Two.']);
  });
});

// ------------------------------------------------------------------------------------------------ the page
const ws = { workspaceId: 'w1', name: 'us-ops', displayName: 'US' };
const app = (file: boolean): InstalledApp[] => [{ installation: { installationId: 'x', app: 'orders', version: '1.0.0' }, digest: 'd', manifest: { name: 'orders', version: '1.0.0', title: 'Orders', publisher: 'p', capabilities: [], actions: [
  { name: 'ask', title: 'Ask', target: { kind: 'host.run', agent: 'a' }, input: { type: 'object', required: ['message'], properties: { message: { type: 'string' }, ...(file ? { f: { type: 'string', format: 'idp-file' } } : {}) } } }] } }];

interface Said { key: string | null; body: Obj; url: string }
type Answer = 'network' | 'hold' | [number, unknown];

function setup(o: { file?: boolean; messages?: HostMessage[]; runs?: Obj[]; open?: string } = {}) {
  const conns: { after: string | null; send(...events: AGUIEvent[]): void; end(): void }[] = [];
  const said: Said[] = [];
  const invoked: Obj[] = [];
  const state = { answers: [] as Answer[], invoke: null as [number, unknown] | null, holdInvoke: false, release: (_: Answer) => {}, started: () => {}, notify: vi.fn(), n: 0 };
  const json = (v: unknown, status = 200) => new Response(typeof v === 'string' ? v : JSON.stringify(v), { status });
  let last = 0;
  const fetcher = (async (url: string, init: RequestInit = {}) => {
    const u = new URL(url, 'http://x');
    const p = u.pathname.replace('/v1/workspaces/us-ops', '');
    if (p === '') return json({ workspace: ws, roles: [], member: true });
    if (p === '/conversations') return json({ conversations: ['thr_1', 'thr_2'].map((threadId) => ({ threadId, app: 'orders', action: 'ask', agent: 'a', runs: 1, firstAt: '2026-12-24T01:00:00Z', lastAt: '2026-12-24T01:00:00Z', lastRunId: 'r' })) });
    if (p === '/actions/invoke') {
      invoked.push(JSON.parse(String(init.body)) as Obj);
      if (state.holdInvoke) await new Promise<void>((r) => { state.started = r; });
      if (state.invoke) return json(state.invoke[1], state.invoke[0]);
      return json({ invocationId: 'i', app: 'orders', action: 'ask', status: 'succeeded', result: { id: `ws_${++state.n}`, threadId: 'thr_1' } }, 201);
    }
    if (p === '/files') return json({ files: [] });
    if (p === '/threads/thr_1/messages') return json({ messages: o.messages ?? [{ id: 'u1', role: 'user', content: 'Is it late?' }] });
    if (p === '/threads/thr_1/runs') return json({ runs: o.runs ?? [] });
    if (p.startsWith('/threads/')) return json({ messages: [{ id: 'v1', role: 'user', content: 'Another' }], runs: [{ runId: 'other', status: 'COMPLETED' }] });
    if (p.endsWith('/decide')) return json({ toolCallId: 'c1', state: 'CONFIRMED' });
    if (/^\/runs\/[^/]+$/.test(p)) return json({ runId: 'r', status: 'RUNNING', sources: [{ n: 5, title: 'W5', url: 'https://a.example/' }] });
    if (p.endsWith('/messages')) {
      said.push({ key: new Headers(init.headers).get('Idempotency-Key'), body: JSON.parse(String(init.body)) as Obj, url: p });
      let answer = state.answers.shift() ?? [202, { messageId: `msg_${said.length}`, runId: 'r', state: 'waiting', createdAt: 'x' }];
      if (answer === 'hold') answer = await new Promise<Answer>((r) => { state.release = r; });
      if (answer === 'network' || answer === 'hold') throw new TypeError('Failed to fetch');
      return typeof answer[1] === 'string' && answer[1].startsWith('=') ? json(answer[1].slice(1), answer[0]) : json(typeof answer[1] === 'string' ? { error: { code: answer[1], message: 'http://idp-host:8450 says no' } } : answer[1], answer[0]);
    }
    if (!p.endsWith('/events')) return json({});
    let c!: ReadableStreamDefaultController<Uint8Array>;
    const body = new ReadableStream<Uint8Array>({ start: (x) => { c = x; } });
    const quietly = (f: () => void) => { try { f(); } catch { /* it has ended */ } };
    init.signal!.addEventListener('abort', () => quietly(() => c.error(new DOMException('aborted', 'AbortError'))));
    conns.push({ after: u.searchParams.get('after'), send: (...events) => c.enqueue(new TextEncoder().encode(events.map((e) => `id: ${++last}\ndata: ${JSON.stringify(e)}\n\n`).join(''))), end: () => quietly(() => c.close()) });
    return new Response(body, { status: 200, headers: { 'Content-Type': 'text/event-stream' } });
  }) as unknown as typeof fetch;
  const api = new Api(fetcher, { getItem: () => 'tok', setItem: () => {}, removeItem: () => {} });
  render(<Conversations api={api} ws={ws} apps={app(o.file ?? false)} notify={state.notify} confirm={async () => true} open={o.open} />);
  return { conns, said, invoked, state };
}
const pass = (ms = 0) => act(async () => { await vi.advanceTimersByTimeAsync(ms); });
const box = () => screen.getByLabelText('消息') as HTMLTextAreaElement;
const button = (name: string) => screen.queryByRole('button', { name }) as HTMLButtonElement | null;
const type = (value: string) => fireEvent.change(box(), { target: { value } });
const enter = async () => { fireEvent.keyDown(box(), { key: 'Enter' }); await pass(10); };
/** what the turns show from top to bottom: the bubbles, the words, the tool cards, with what is said of each */
const shown = () => [...document.querySelectorAll('.turn.user .bubble, .said, .answer .text, .tool-head')].map((e) => (e.matches('.said') ? `${e.querySelector('.bubble')!.textContent} (${e.querySelector('.said-fate span')!.textContent})` : e.textContent));
async function ask(o: Parameters<typeof setup>[0] = {}, ...events: AGUIEvent[]) {
  const s = setup(o);
  await pass(10);
  type('Is it late?');
  await enter();
  expect(s.conns).toHaveLength(1);
  s.conns[0].send(STARTED, ...events);
  await pass();
  return s;
}

beforeEach(() => { vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout', 'setInterval', 'clearInterval', 'Date'] }); });
afterEach(() => { cleanup(); vi.useRealTimers(); sessionStorage.clear(); localStorage.clear(); });

describe('saying something to the run in progress (D121)', () => {
  it('sends the words with a key, empties the box and keeps the focus; the turn shows them and what became of them', async () => {
    const { conns, said, invoked } = await ask({}, STEP, ...calls('c1'));
    box().focus();
    type('  Only the October ones.  ');
    await enter();
    expect(said).toEqual([{ key: expect.stringMatching(/^[0-9a-f-]{36}$/), body: { content: 'Only the October ones.' }, url: '/runs/ws_1/messages' }]);
    expect([box().value, document.activeElement]).toEqual(['', box()]);
    expect(shown()).toEqual(['Is it late?', 'orders · find调用中', 'Only the October ones. (等下一步开始时送达)']);
    // an event that was on its way does not take them off the page; the one that tells of them does not show them twice
    conns[0].send(result('c1'));
    await pass();
    expect(shown().at(-1)).toBe('Only the October ones. (等下一步开始时送达)');
    conns[0].send(received('msg_1', 'Only the October ones.'), STEP, delivered('msg_1'), ...says('m1', 'Two of them.'));
    await pass();
    expect(shown()).toEqual(['Is it late?', 'orders · find完成', 'Only the October ones. (已送达)', 'Two of them.']);
    expect(document.querySelector('.said')!.closest('[role="log"][aria-live="polite"]')).not.toBeNull(); // announced with the rest of the transcript
    expect(invoked).toHaveLength(1);
    // the same words once more are another message
    type('Only the October ones.');
    button('插话')!.focus();
    fireEvent.click(button('插话')!);
    await pass(10);
    expect(said).toHaveLength(2);
    expect(said[1].key).not.toBe(said[0].key);
    expect(document.activeElement).toBe(box());
    conns[0].send(FINISHED);
    await pass();
    expect(button('插话')).toBeNull();
    expect(button('发送')).not.toBeNull();
  });

  it('is not possible before the run has its number, and without words; the box is there to write in', async () => {
    const s = setup();
    await pass(10);
    s.state.holdInvoke = true;
    type('Is it late?');
    await enter();
    type('And hurry.');
    expect([box().disabled, button('插话')!.disabled]).toEqual([false, true]);
    await enter();
    expect(s.said).toHaveLength(0);
    s.state.started();
    await pass(10);
    expect([box().value, button('插话')!.disabled]).toEqual(['And hurry.', false]);
    type('   ');
    expect(button('插话')!.disabled).toBe(true);
    await enter();
    expect(s.said).toHaveLength(0);
  });

  it('keeps the words in the box while they are on their way, and sends them once', async () => {
    const { said, state } = await ask();
    state.answers = ['hold'];
    type('Hurry.');
    await enter();
    await enter();
    expect([said.length, box().value, box().readOnly, button('插话')!.disabled]).toEqual([1, 'Hurry.', true, true]);
    state.release([202, { messageId: 'msg_1', state: 'waiting' }]);
    await pass(10);
    expect([box().value, box().readOnly]).toEqual(['', false]);
  });

  it('files wait for the end of the run, and the page says so', async () => {
    const { conns } = await ask({ file: true });
    const hint = () => document.querySelector('.composer .hint')!.textContent;
    expect([button('附加文件')!.disabled, button('附加文件')!.title, hint()]).toEqual([true, '文件要等这次运行结束再发', 'Enter 插话，Shift+Enter 换行。文件要等这次运行结束再发']);
    conns[0].send(FINISHED);
    await pass();
    expect([button('附加文件')!.disabled, button('附加文件')!.title, hint()]).toEqual([false, '', 'Enter 发送，Shift+Enter 换行']);
  });

  it('says what the words wait for: a confirmation, a sub-agent, the next step', async () => {
    const { conns } = await ask({}, STEP, custom('subagent.started', { toolCallId: 'd1', agent: 'x', runId: 'kid_1' }), custom('subagent.started', { toolCallId: 'd2', agent: 'y', runId: 'kid_2' }), received('a', 'Hurry.'));
    const fate = () => shown().at(-1);
    expect(fate()).toBe('Hurry. (等子智能体结束后送达)');
    conns[0].send(custom('subagent.finished', { runId: 'kid_1', status: 'COMPLETED' }));
    await pass();
    expect(fate()).toBe('Hurry. (等子智能体结束后送达)');
    conns[0].send(custom('subagent.finished', { runId: 'kid_2', status: 'COMPLETED' }));
    await pass();
    expect(fate()).toBe('Hurry. (等下一步开始时送达)');
    conns[0].send(...calls('c1'), ...asks('c1'));
    await pass();
    expect(fate()).toBe('Hurry. (等你处理完上面的确认后送达)');
    expect(button('允许')).not.toBeNull(); // nothing the member said confirms anything
    fireEvent.click(button('允许')!);
    await pass(10);
    expect(fate()).toBe('Hurry. (等下一步开始时送达)');
  });

  it('a hostile text is text', async () => {
    await ask({}, received('a', '<img src=x onerror=alert(1)>'), received('b', '**b**'), STEP, delivered('b'));
    expect(shown().slice(1)).toEqual(['**b** (已送达)', '<img src=x onerror=alert(1)> (等下一步开始时送达)']);
    expect(document.querySelector('.transcript img')).toBeNull();
  });
});

describe('words the run did not take', () => {
  for (const [name, answer, words] of [
    ['RUN_ENDED', [409, 'RUN_ENDED'], '这次运行刚结束，再按一次就作为新消息发出'],
    ['RUN_ENDING', [409, 'RUN_ENDING'], '这次运行正要结束，等它结束后再发'],
    ['MESSAGE_NOT_TAKEN', [409, 'MESSAGE_NOT_TAKEN'], '这个助手运行时不收新消息，请等它结束'],
    ['MESSAGE_LIMIT', [409, 'MESSAGE_LIMIT'], '这次运行里已经插了太多话，请等它结束'],
    ['an idp-host without the route', [404, 'HTTP_404'], '当前版本还不支持在运行中插话，请等它结束再发'],
    ['a run that is not there', [404, 'NOT_FOUND'], '插话失败：找不到对象，它可能已被删除或不属于你'],
    ['words it refuses', [422, 'INVALID'], '这段话发不出去：最多 16,000 个字符，只能是文字'],
    ['an idp-host that is away', [502, 'TARGET_UNAVAILABLE'], '插话失败：目标系统暂时不可用，请稍后再试'],
    ['no answer at all', 'network', '没有连上服务器，请再按一次；已经送到的不会重复'],
  ] as [string, Answer, string][]) {
    it(`stay in the box, with the reason: ${name}`, async () => {
      const { state, invoked } = await ask();
      state.answers = [answer];
      type('Hurry.');
      await enter();
      expect(state.notify.mock.calls).toEqual([[words, 'error']]);
      expect([box().value, shown().length, invoked.length]).toEqual(['Hurry.', 1, 1]); // not shown as said, and not sent as a new question
    });
  }

  it('after RUN_ENDED go as a new question once the page has seen the end, on the member\'s next try', async () => {
    const { conns, state, invoked, said } = await ask();
    state.answers = [[409, 'RUN_ENDED']];
    type('Hurry.');
    await enter();
    conns[0].send(FINISHED);
    await pass();
    expect([box().value, invoked.length]).toEqual(['Hurry.', 1]);
    await enter();
    expect([said.length, invoked.length, (invoked[1].input as Obj).message, box().value]).toEqual([1, 2, 'Hurry.', '']);
  });

  it('go with the same key when they are tried again, and are one message: the first try had arrived', async () => {
    const { conns, said, state } = await ask();
    state.answers = ['network', [502, 'TARGET_UNAVAILABLE'], [200, { messageId: 'msg_1', state: 'delivered', step: 2 }]];
    type('Hurry.');
    await enter();
    await enter();
    await enter();
    expect(said).toHaveLength(3);
    expect(new Set(said.map((s) => s.key)).size).toBe(1);
    conns[0].send(received('msg_1', 'Hurry.'), STEP, delivered('msg_1'));
    await pass();
    expect(shown()).toEqual(['Is it late?', 'Hurry. (已送达)']);
    // other words are another message, with a key of its own
    state.answers = ['network'];
    type('Slowly.');
    await enter();
    type('Slowly, please.');
    await enter();
    expect(new Set(said.map((s) => s.key)).size).toBe(3);
  });

  it('leave the box when the events tell that they had arrived: they cannot go a second time as a new question', async () => {
    const { conns, said, state } = await ask();
    state.answers = ['network'];
    type('Hurry.');
    await enter();
    conns[0].send(received('msg_0', 'of another tab'));
    await pass();
    expect(box().value).toBe('Hurry.');
    state.answers = ['network'];
    await enter();
    expect(said[1].key).toBe(said[0].key); // another's message is not the answer to this one: the key stays
    conns[0].send(received('msg_1', 'Hurry.'), FINISHED);
    await pass();
    expect([box().value, said.length]).toEqual(['', 2]);
    expect(shown()).toEqual(['Is it late?', 'of another tab (没有赶上这次运行)', 'Hurry. (没有赶上这次运行)']);
  });

  it('said to another run are another message, whatever became of the first', async () => {
    const { conns, said, state } = await ask();
    state.answers = ['network'];
    type('Hurry.');
    await enter();
    conns[0].send(FINISHED);
    await pass();
    await enter(); // as a new question
    type('Hurry.');
    await enter();
    expect(said.map((s) => s.url)).toEqual(['/runs/ws_1/messages', '/runs/ws_2/messages']);
    expect(said[1].key).not.toBe(said[0].key);
  });

  it('are not shown under another run when their answer comes late', async () => {
    const { conns, state } = await ask();
    state.answers = ['hold'];
    type('Hurry.');
    await enter();
    conns[0].send(...says('m1', 'Done.'), FINISHED);
    await pass();
    type('And by sea?');
    await enter();
    state.release([202, { messageId: 'msg_1', state: 'waiting' }]);
    await pass(10);
    expect(shown()).toEqual(['Is it late?', 'Done.', 'And by sea?']);
  });

  it('of a conversation that was deleted stay for the new one', async () => {
    const { state } = await ask();
    state.answers = [[410, 'GONE']];
    type('Hurry.');
    await enter();
    expect(state.notify.mock.calls).toEqual([['这个会话已删除', 'info']]);
    expect([box().value, shown()]).toEqual(['Hurry.', []]);
  });

  it('an answer that comes when another conversation is open changes nothing there', async () => {
    const { state } = await ask();
    state.answers = ['hold'];
    type('Hurry.');
    await enter();
    fireEvent.click(screen.getByText('Another', { selector: '.chat-item-title' }));
    await pass(10);
    expect(box().readOnly).toBe(false);
    state.release([202, { messageId: 'msg_1', state: 'waiting' }]);
    await pass(10);
    expect([shown(), box().value]).toEqual([['Another'], '']);
  });

  it('bring a lost connection back when the run has them, or when the server refuses them', async () => {
    const { conns, state } = await ask();
    conns[0].end();
    await pass(10);
    expect(conns).toHaveLength(2); // something new had come: read on at once
    conns[1].end();
    await pass(10);
    expect(conns).toHaveLength(2); // nothing had: it waits before the next try
    state.answers = ['network'];
    type('Hurry.');
    await enter();
    expect(conns).toHaveLength(2); // the server is not there
    await enter();
    expect(conns).toHaveLength(3);
    conns[2].end();
    await pass(10);
    state.answers = [[409, 'RUN_ENDED']];
    type('Slowly.');
    await enter();
    expect(conns).toHaveLength(4); // the end of the run is read now, not at the next try's time
  });
});

describe('words that missed the run', () => {
  const MISSED = '作为新消息发送';
  it('are offered as a new question, which the member asks: once, and without what the box holds', async () => {
    const { conns, invoked } = await ask({}, STEP, received('a', 'Hurry.'), ...says('m1', 'Done.'));
    expect(button(MISSED)).toBeNull();
    conns[0].send(FINISHED);
    await pass(5000);
    expect(shown()).toEqual(['Is it late?', 'Done.', 'Hurry. (没有赶上这次运行)']);
    expect(invoked).toHaveLength(1); // never by itself
    type('something else');
    fireEvent.click(button(MISSED)!);
    await pass(10);
    expect([invoked.length, invoked[1].threadId, (invoked[1].input as Obj).message, box().value]).toEqual([2, 'thr_1', 'Hurry.', 'something else']);
    expect(shown()).toEqual(['Is it late?', 'Done.', 'Hurry. (没有赶上这次运行)', 'Hurry.']);
    expect(button(MISSED)).toBeNull();
  });

  it('do not take the place of a draft when the conversation turns out to be deleted', async () => {
    const { conns, state } = await ask({}, STEP, received('a', 'Hurry.'), FINISHED);
    expect(conns).toHaveLength(1);
    type('something else');
    state.invoke = [410, { error: { code: 'GONE', message: 'x' } }];
    fireEvent.click(button(MISSED)!);
    await pass(10);
    expect([box().value, shown()]).toEqual(['something else', []]);
  });

  it('are there after a reload, with the button; one that was asked since has none, and none can be asked while a run goes on', async () => {
    const messages: HostMessage[] = [{ id: 'u1', role: 'user', content: 'Is it late?' }, { id: 'a1', role: 'assistant', content: 'Done.' }, { id: 'u2', role: 'user', content: 'Hurry.' }, { id: 'a2', role: 'assistant', content: 'Faster.' }];
    const { invoked, conns } = setup({ open: 'thr_1', messages, runs: [{ runId: 'r1', status: 'COMPLETED', createdAt: '2026-12-24T01:00:00Z', undeliveredMessages: [{ messageId: 'a', content: 'Hurry.' }, { messageId: 'b', content: 'And by sea?' }] },
      { runId: 'r2', status: 'COMPLETED', createdAt: '2026-12-24T01:01:00Z' }] });
    await pass(10);
    expect(shown()).toEqual(['Is it late?', 'Done.', 'Hurry. (没有赶上这次运行)', 'And by sea? (没有赶上这次运行)', 'Hurry.', 'Faster.']);
    expect(screen.getAllByRole('button', { name: MISSED })).toHaveLength(1);
    type('Something else');
    await enter();
    expect([conns.length, button(MISSED)!.disabled]).toEqual([1, true]);
    conns[0].send(FINISHED);
    await pass();
    fireEvent.click(button(MISSED)!);
    await pass(10);
    expect((invoked.at(-1)!.input as Obj).message).toBe('And by sea?');
  });
});

describe('a conversation opened, or read on, in the middle of its run', () => {
  it('tells the run from its events: nothing twice, and the words of another tab too', async () => {
    const messages: HostMessage[] = [{ id: 'u1', role: 'user', content: 'Is it late?' }, { id: 'a1', role: 'assistant', content: 'Looking.' }, { id: 'a', role: 'user', content: 'Hurry.', kind: 'interjection' }];
    const { conns } = setup({ open: 'thr_1', messages, runs: [{ runId: 'r1', status: 'RUNNING', createdAt: '2026-12-24T01:00:00Z' }] });
    await pass(10);
    conns[0].send(STARTED, STEP, ...says('a1', 'Looking.'), received('a', 'Hurry.'), STEP, delivered('a'), received('b', 'By sea.'));
    await pass();
    expect(shown()).toEqual(['Is it late?', 'Looking.', 'Hurry. (已送达)', 'By sea. (等下一步开始时送达)']);
    conns[0].end();
    await pass(10);
    expect(conns[1].after).toBe('9');
    conns[1].send(STEP, delivered('b'), ...says('a2', 'So.'), FINISHED);
    await pass();
    expect(shown()).toEqual(['Is it late?', 'Looking.', 'Hurry. (已送达)', 'By sea. (已送达)', 'So.']);
  });

  it('reads the sources again when the run goes on after it told them', async () => {
    const { conns } = await ask({}, STEP, ...says('m1', 'See [1].'), received('a', 'More.'), custom('run.sources', { sources: [{ n: 1, title: 'W1', url: 'https://a.example/', cited: true }] }));
    expect(document.querySelector('.sources summary')!.textContent).toBe('来源（1）');
    conns[0].send(STEP, delivered('a'), ...calls('c1'), result('c1'), ...says('m2', 'And [5].'));
    await pass(350);
    expect(document.querySelector('.sources summary')!.textContent).toBe('来源（1）· 尚未核对');
    expect([...document.querySelectorAll('.md [data-cite]')].map((m) => m.getAttribute('data-cite'))).toEqual(['5']);
  });

  it('shows a call the run never carried out as 未执行', async () => {
    const { conns } = await ask({}, STEP, ...calls('c1'), ...asks('c1'));
    conns.at(-1)!.send({ type: 'RUN_ERROR', code: 'CANCELED', message: 'x' });
    await pass();
    expect(document.querySelector('.tool-state')!.textContent).toBe('未执行');
    expect(button('允许')).toBeNull();
  });
});
