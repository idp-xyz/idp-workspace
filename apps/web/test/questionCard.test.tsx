// The agent asks the member (ADR-0001 D126, D127; docs/adr/member-questions-design.md of the platform, sections 3 and 6): what the page reads of the
// events and of the history, the card, and the box as the short way to answer. The page and its client are the real ones; the server is a fetch whose event
// stream and whose answers the test holds, in the words of idp.telos.host 1.27.0.
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { act, cleanup, fireEvent, render, screen, within } from '@testing-library/react';
import { Api } from '../src/api.ts';
import { Conversations } from '../src/Conversations.tsx';
import '../src/QuestionCard.tsx'; // read before the clock is the test's: the page loads it when it shows the first question
import { applyEvent, newAssistantTurn, turnsFromMessages } from '../src/agent/events.ts';
import type { AGUIEvent, AssistantTurn, HostMessage } from '../src/agent/events.ts';
import { checkAnswer, readOutcome, readQuestions } from '../src/agent/questions.ts';
import type { Given } from '../src/agent/questions.ts';
import type { InstalledApp } from '../src/types.ts';

type Obj = Record<string, unknown>;
const ASK = 'member__ask', UNTIL = '2026-12-24T01:10:00Z';
const WARNING = '问题是智能体写的。不要在这里填密码、验证码、银行卡或证件号码。';
const KIND = { question: '按哪个口径算？', type: 'choice', options: [{ label: '下单日', description: '合同签下的那天' }, { label: '发货日' }] };
const LANES = { question: '算哪几条航线？', type: 'choices', options: [{ label: '上海' }, { label: '宁波' }, { label: '深圳' }], optional: true };
const NOTE = { question: '还有什么要说明的？', type: 'text', optional: true };
const COUNT = { question: '预算是多少？', type: 'number' }, DAY = { question: '从哪天起？', type: 'date' };

const custom = (name: string, value: Obj): AGUIEvent => ({ type: 'CUSTOM', name: `idp.host/${name}`, value });
const STARTED = { type: 'RUN_STARTED' }, STEP = { type: 'STEP_STARTED', stepName: 's' }, FINISHED = { type: 'RUN_FINISHED', outcome: { type: 'success' } };
const calls = (id: string, args: string, tool = ASK): AGUIEvent[] => [{ type: 'TOOL_CALL_START', toolCallId: id, toolCallName: tool }, { type: 'TOOL_CALL_ARGS', toolCallId: id, delta: args }, { type: 'TOOL_CALL_END', toolCallId: id }];
const asked = (questions: unknown, id = 'q1'): AGUIEvent => custom('question.asked', { toolCallId: id, tool: ASK, questions, expiresAt: UNTIL });
const stops = (...interrupts: Obj[]): AGUIEvent => ({ type: 'RUN_FINISHED', outcome: { type: 'interrupt', interrupts } });
const question = (questions: unknown, id = 'q1') => ({ type: 'question', toolCallId: id, tool: ASK, questions, expiresAt: UNTIL });
const confirmation = (id = 'c1') => ({ type: 'confirmation', toolCallId: id, tool: 'orders__hold', arguments: {}, expiresAt: UNTIL });
/** what idp-host sends when the agent asks: the call as the model wrote it, what is asked, and the end of the stream */
const asks = (questions: unknown, ...others: Obj[]): AGUIEvent[] => [...calls('q1', JSON.stringify({ questions })), asked(questions), ...(others.length ? [custom('confirmation.required', others[0])] : []), stops(question(questions), ...others)];
const answered = (outcome: string, id = 'q1') => custom('question.answered', { toolCallId: id, tool: ASK, outcome });
const result = (content: unknown, id = 'q1'): AGUIEvent => ({ type: 'TOOL_CALL_RESULT', toolCallId: id, messageId: 'm', role: 'tool', content: JSON.stringify(content) });
const GIVEN = { outcome: 'answered', answers: [{ question: KIND.question, selected: ['发货日'], text: '' }] };

const play = (events: AGUIEvent[], start: AssistantTurn = newAssistantTurn('r1')) => events.reduce((t, ev, i) => applyEvent(t, ev, String(i + 1)), start);
const states = (t: AssistantTurn) => [t.status, ...t.blocks.flatMap((b) => (b.kind === 'tool' ? [`${b.call.toolCallId} ${b.call.state}`] : []))];

describe('a question among the events of a run', () => {
  it('waits for the member with what idp-host asks, not what the model was heard to write; the interrupt stands in for it', () => {
    const streamed = calls('q1', JSON.stringify({ questions: [{ question: 'heard', type: 'text' }] }));
    for (const events of [[...streamed, asked([KIND])], [...streamed, stops(question([KIND]))], [...streamed, asked([KIND]), stops(question([DAY]))], [asked([KIND])]]) {
      const t = play([STARTED, STEP, ...events]);
      expect(states(t)).toEqual(['awaiting', 'q1 asking']);
      expect(t.blocks[0]).toMatchObject({ call: { tool: ASK, argsDone: true, expiresAt: UNTIL, args: JSON.stringify({ questions: [KIND] }) } });
    }
  });

  it('is over when it is answered, and the run goes on when nothing else waits', () => {
    const start = play([STARTED, STEP, ...asks([KIND])]);
    expect(states(play([answered('answered')], start))).toEqual(['running', 'q1 done']);
    expect(states(play([answered('answered'), result(GIVEN), STARTED], start))).toEqual(['running', 'q1 done']);
    expect(states(play([answered('expired'), STARTED, result({ outcome: 'expired', note: 'n' })], start))).toEqual(['running', 'q1 expired']);
    const both = play([STARTED, STEP, ...asks([KIND], confirmation())]);
    expect(states(both)).toEqual(['awaiting', 'q1 asking', 'c1 pending']);
    expect(states(play([answered('replied'), result(GIVEN)], both))).toEqual(['awaiting', 'q1 done', 'c1 pending']);
    const decided = custom('confirmation.decided', { toolCallId: 'c1', tool: 'orders__hold', decision: 'confirm' });
    expect(states(play([decided], both))).toEqual(['awaiting', 'q1 asking', 'c1 confirmed']);
    expect(states(play([decided, answered('answered')], both))).toEqual(['running', 'q1 done', 'c1 confirmed']);
    // told again after the end, it changes nothing: the page tells itself of its own answer as well
    expect(states(play([answered('answered'), result(GIVEN), STARTED, FINISHED, answered('answered')], start))).toEqual(['done', 'q1 done']);
  });

  it('that the run ended without was not answered, and one that idp-host refused was not asked', () => {
    for (const end of [FINISHED, { type: 'RUN_ERROR', code: 'CANCELED', message: 'x' }]) expect(states(play([STARTED, STEP, ...asks([KIND]), end])).at(-1)).toBe('q1 unanswered');
    const refused = play([STARTED, STEP, ...calls('q1', '{"questions":[]}'), custom('tool.denied', { toolCallId: 'q1', tool: ASK, reason: 'question 1 has no text' }), result({ error: 'x' })]);
    expect(states(refused)).toEqual(['running', 'q1 denied']);
    expect(refused.blocks[0]).toMatchObject({ call: { reason: 'question 1 has no text' } });
  });
});

const args = (questions: unknown) => JSON.stringify({ questions });
/** the messages of a thread in which the agent asked once */
const thread = (questions: unknown, tool?: Partial<HostMessage>): HostMessage[] => [{ id: 'u1', role: 'user', content: 'Is it late?' },
  { id: 'a1', role: 'assistant', content: '', toolCalls: [{ id: 'q1', type: 'function', function: { name: ASK, arguments: args(questions) } }] }, ...(tool ? [{ id: 't1', role: 'tool', toolCallId: 'q1', ...tool }] : [])];

describe('a question in the history of a thread', () => {
  const read = (messages: HostMessage[], status = 'COMPLETED') => states(turnsFromMessages(messages, [{ runId: 'r1', status }])[1] as AssistantTurn);
  it('is over with its answer, was not answered without one, and was not asked when idp-host refused it', () => {
    expect(read(thread([KIND], { content: JSON.stringify(GIVEN) }))).toEqual(['done', 'q1 done']);
    expect(read(thread([KIND]), 'CANCELED')).toEqual(['canceled', 'q1 unanswered']);
    const refused = turnsFromMessages(thread([KIND], { content: 'error: no', error: 'too many questions' }), [{ runId: 'r1', status: 'COMPLETED' }])[1] as AssistantTurn;
    expect(states(refused)).toEqual(['done', 'q1 denied']);
    expect(refused.blocks[0]).toMatchObject({ call: { reason: 'too many questions' } });
  });
  it('any other tool that failed is told as before', () => {
    const messages = thread([KIND], { content: 'error: no', error: 'x' });
    messages[1].toolCalls![0].function.name = 'orders__find';
    expect(read(messages)).toEqual(['done', 'q1 done']);
  });
});

describe('the questions are read to the letter', () => {
  const text = (n: number) => '字'.repeat(n);
  const options = (n: number) => Array.from({ length: n }, (_, i) => ({ label: `L${i}` }));
  it('takes what the interface allows, to its limits', () => {
    expect(readQuestions(args([KIND, LANES, NOTE, DAY]))).toEqual([{ ...KIND, optional: false }, LANES, { ...NOTE, options: [] }, { ...DAY, options: [], optional: false }]);
    expect(readQuestions(args([{ question: text(300), type: 'choice', options: [...options(7), { label: text(80), description: text(200) }] }]))).toHaveLength(1);
  });
  for (const [name, value] of Object.entries<unknown>({
    'no JSON': undefined, 'another field': { questions: [KIND], title: 'x' }, 'no list': { questions: KIND }, 'no question': args([]), 'five of them': args([NOTE, NOTE, NOTE, NOTE, NOTE]),
    'another field of a question': args([{ ...KIND, default: 0 }]), 'no text': args([{ ...KIND, question: '' }]), 'a text of blanks': args([{ ...KIND, question: ' \n' }]), 'a text that is none': args([{ ...KIND, question: 7 }]), 'a text too long': args([{ ...NOTE, question: text(301) }]),
    'another type': args([{ ...NOTE, type: 'file' }]), 'a choice without options': args([{ question: 'q', type: 'choice' }]), 'one option': args([{ ...KIND, options: options(1) }]), 'nine options': args([{ ...KIND, options: options(9) }]),
    'options where there is nothing to choose': args([{ ...NOTE, options: options(2) }]), 'the same option twice': args([{ ...KIND, options: [{ label: 'a' }, { label: ' a ' }] }]), 'an option without a word': args([{ ...KIND, options: [{ label: 'a' }, { label: ' ' }] }]),
    'an option too long': args([{ ...KIND, options: [{ label: 'a' }, { label: text(81) }] }]), 'a description too long': args([{ ...KIND, options: [{ label: 'a' }, { label: 'b', description: text(201) }] }]),
    'another field of an option': args([{ ...KIND, options: [{ label: 'a' }, { label: 'b', url: 'https://a.example/' }] }]), 'a word for a yes': args([{ ...NOTE, optional: 'yes' }]),
  })) it(`and nothing else: ${name}`, () => expect(readQuestions(typeof value === 'string' ? value : value === undefined ? '{"questions":[' : JSON.stringify(value))).toBeNull());

  it('what became of them is read from the result, which must fit them', () => {
    const qs = readQuestions(args([KIND, NOTE]))!;
    const two = [{ question: 'x', selected: ['发货日'] }, { question: 'y', text: 't' }];
    expect(readOutcome(JSON.stringify({ outcome: 'answered', answers: two }), qs)).toEqual({ outcome: 'answered', answers: [{ selected: ['发货日'], text: '' }, { selected: [], text: 't' }] });
    expect(readOutcome('{"outcome":"replied","reply":"so"}', qs)).toEqual({ outcome: 'replied', reply: 'so' });
    expect([readOutcome('{"outcome":"skipped","note":"n"}', qs), readOutcome('{"outcome":"expired","note":"n"}', qs)]).toEqual([{ outcome: 'skipped' }, { outcome: 'expired' }]);
    for (const bad of ['', 'x', 'null', '{"outcome":"confirmed"}', '{"outcome":"replied"}', JSON.stringify({ outcome: 'answered', answers: two.slice(1) }), JSON.stringify({ outcome: 'answered', answers: [two[0], { text: 7 }] }), JSON.stringify({ outcome: 'answered', answers: [two[0], { selected: 'x' }] })]) {
      expect(readOutcome(bad, qs), bad).toBeNull();
    }
  });

  it('an answer is checked before it goes: the number, the choice, the words of one\'s own, what must be answered', () => {
    const q = (x: Obj) => readQuestions(args([x]))![0];
    const none: Given = { chosen: [], other: false, text: '' };
    const checks = (x: Obj, given: Partial<Given>) => checkAnswer(q(x), { ...none, ...given });
    for (const x of [KIND, { ...LANES, optional: false }, { ...NOTE, optional: false }, COUNT, DAY]) expect(checks(x, {}), x.type).toBe('这一题还没有回答');
    expect([checks(LANES, {}), checks(NOTE, { text: '  ' }), checks(KIND, { chosen: [0] }), checks(COUNT, { text: ' -12.50 ' }), checks(DAY, { text: '2026-12-24' })]).toEqual(['', '', '', '', '']);
    for (const text of ['12a', '1,200', '1e999', 'Infinity', '0x10', '--1', '.']) expect(checks(COUNT, { text }), text).toBe('这里要填一个数字，例如 1200 或 3.5');
    expect(checks({ ...COUNT, optional: true }, { text: 'x' })).not.toBe('');
    expect([checks(KIND, { other: true }), checks(LANES, { other: true, chosen: [0], text: ' ' }), checks(KIND, { other: true, text: 'x' })]).toEqual(['写上你的答案，或者改选别的', '写上你的答案，或者改选别的', '']);
  });
});

// ------------------------------------------------------------------------------------------------ the page
const ws = { workspaceId: 'w1', name: 'us-ops', displayName: 'US' };
const apps: InstalledApp[] = [{ installation: { installationId: 'x', app: 'orders', version: '1.0.0' }, digest: 'd', manifest: { name: 'orders', version: '1.0.0', title: 'Orders', publisher: 'p', capabilities: [], actions: [
  { name: 'ask', title: 'Ask', target: { kind: 'host.run', agent: 'a' }, input: { type: 'object', required: ['message'], properties: { message: { type: 'string' } } } }] } }];
type Answer = 'network' | 'hold' | [number, unknown];

function setup(o: { messages?: HostMessage[]; runs?: Obj[]; open?: string } = {}) {
  const conns: { after: string | null; send(...events: AGUIEvent[]): void; end(): void }[] = [];
  const sent: { url: string; body: Obj }[] = [];
  const state = { answers: [] as Answer[], release: (_: Answer) => {}, notify: vi.fn() };
  const json = (v: unknown, status = 200) => new Response(JSON.stringify(v), { status });
  let last = 0;
  const fetcher = (async (url: string, init: RequestInit = {}) => {
    const u = new URL(url, 'http://x');
    const p = u.pathname.replace('/v1/workspaces/us-ops', '');
    if (p === '') return json({ workspace: ws, roles: [], member: true });
    if (p === '/conversations') return json({ conversations: !o.open ? [] : [{ threadId: 'thr_1', app: 'orders', action: 'ask', agent: 'a', runs: 1, firstAt: '2026-12-24T01:00:00Z', lastAt: '2026-12-24T01:00:00Z', lastRunId: 'r' }] });
    if (p === '/actions/invoke') return json({ invocationId: 'i', app: 'orders', action: 'ask', status: 'succeeded', result: { id: 'ws_1', threadId: 'thr_1' } }, 201);
    if (p === '/files') return json({ files: [] });
    if (p === '/threads/thr_1/messages') return json({ messages: o.messages ?? [{ id: 'u1', role: 'user', content: 'Is it late?' }] });
    if (p === '/threads/thr_1/runs') return json({ runs: o.runs ?? [] });
    if (/\/(answer|decide|messages)$/.test(p) && init.method === 'POST') {
      sent.push({ url: p, body: JSON.parse(String(init.body)) as Obj });
      let answer = state.answers.shift() ?? [200, { toolCallId: 'q1', state: 'DONE', messageId: 'msg_1' }];
      if (answer === 'hold') answer = await new Promise<Answer>((r) => { state.release = r; });
      if (answer === 'network' || answer === 'hold') throw new TypeError('Failed to fetch');
      return json(typeof answer[1] === 'string' ? { error: { code: answer[1], message: 'http://idp-host:8450 says no' } } : answer[1], answer[0]);
    }
    if (!p.endsWith('/events')) return json({ runId: 'r', status: 'RUNNING' });
    let c!: ReadableStreamDefaultController<Uint8Array>;
    const body = new ReadableStream<Uint8Array>({ start: (x) => { c = x; } });
    const quietly = (f: () => void) => { try { f(); } catch { /* it has ended */ } };
    init.signal!.addEventListener('abort', () => quietly(() => c.error(new DOMException('aborted', 'AbortError'))));
    conns.push({ after: u.searchParams.get('after'), send: (...events) => c.enqueue(new TextEncoder().encode(events.map((e) => `id: ${++last}\ndata: ${JSON.stringify(e)}\n\n`).join(''))), end: () => quietly(() => c.close()) });
    return new Response(body, { status: 200, headers: { 'Content-Type': 'text/event-stream' } });
  }) as unknown as typeof fetch;
  const api = new Api(fetcher, { getItem: () => 'tok', setItem: () => {}, removeItem: () => {} });
  render(<Conversations api={api} ws={ws} apps={apps} notify={state.notify} confirm={async () => true} open={o.open} />);
  return { conns, sent, state };
}
const pass = (ms = 0) => act(async () => { await vi.advanceTimersByTimeAsync(ms); });
const box = () => screen.getByLabelText('消息') as HTMLTextAreaElement;
/** by its name, outside the card: the box has a 回答 of its own */
const button = (name: string) => screen.queryAllByRole('button', { name }).find((b) => !b.closest('[data-testid=question-card]')) as HTMLButtonElement | undefined ?? null;
const type = (value: string) => fireEvent.change(box(), { target: { value } });
const enter = async () => { fireEvent.keyDown(box(), { key: 'Enter' }); await pass(10); };
const card = () => screen.getByTestId('question-card');
const items = () => within(card()).getAllByTestId('question-item');
const click = async (e: Element) => { fireEvent.click(e); await pass(10); };
const option = (i: number, name: string) => within(items()[i]).getByRole(items()[i].querySelector('[type=radio]') ? 'radio' : 'checkbox', { name: new RegExp(`^${name.replace(/[()（）]/g, '.')}`) }) as HTMLInputElement;
const input = (i: number) => within(items()[i]).getByTestId('question-input') as HTMLInputElement;
const submit = () => within(card()).getByTestId('question-submit') as HTMLButtonElement;
const skip = () => within(card()).getByTestId('question-skip') as HTMLButtonElement;
const errors = () => screen.queryAllByTestId('question-error').map((e) => e.textContent);
const heads = () => [...document.querySelectorAll('.tool-head')].map((e) => e.textContent);
const summary = () => screen.getByTestId('question-summary');
const lines = (e: Element) => [...e.querySelectorAll('dt, dd, p')].map((x) => x.textContent);
/** the page of a member whose agent asks */
async function page(questions: unknown, ...others: Obj[]) {
  const s = setup();
  await pass(10);
  type('Is it late?');
  await enter();
  s.conns[0].send(STARTED, STEP, ...asks(questions, ...others));
  s.conns[0].end();
  await pass(10);
  expect(s.conns).toHaveLength(2); // the stream ends at the interruption; the page reads on
  return s;
}

beforeEach(() => { vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout', 'setInterval', 'clearInterval', 'Date'], now: new Date('2026-12-24T01:00:00Z') }); });
afterEach(() => { cleanup(); vi.useRealTimers(); sessionStorage.clear(); localStorage.clear(); });

describe('the card that asks (D126)', () => {
  it('has a group for each question, a control for each type, and the fixed line about secrets', async () => {
    await page([KIND, LANES, COUNT, DAY]);
    expect(items().map((f) => [f.tagName, f.querySelector('legend')!.textContent])).toEqual([['FIELDSET', KIND.question], ['FIELDSET', `${LANES.question}（可以不答）`], ['FIELDSET', COUNT.question], ['FIELDSET', DAY.question]]);
    expect(within(items()[0]).getAllByRole('radio').map((r) => r.closest('label')!.textContent)).toEqual(['下单日合同签下的那天', '发货日', '其他（自己写）']);
    expect(within(items()[1]).getAllByRole('checkbox')).toHaveLength(4);
    expect([input(2).type, input(2).inputMode, input(3).type]).toEqual(['text', 'decimal', 'date']);
    expect([screen.getByRole('textbox', { name: COUNT.question }), screen.getByLabelText(DAY.question)]).toEqual([input(2), input(3)]);
    expect(card().textContent).toContain(WARNING);
    expect(card().textContent).toContain('智能体有 4 个问题要问你。');
    expect(within(card()).getAllByRole('button').map((b) => b.textContent)).toEqual(['回答', '不回答，让它自己决定']);
    expect([heads(), document.querySelector('.run-foot')!.textContent]).toEqual([['向你提问等你回答'], '等你回答1 次工具调用停止']);
    expect(document.body.textContent).not.toContain('无法给出的输入');
    expect([button('允许'), button('拒绝')]).toEqual([null, null]);
  });

  it('sends the numbers of what was chosen, the words of one\'s own, and nothing for what was left out', async () => {
    const { conns, sent } = await page([KIND, LANES, NOTE, COUNT]);
    await click(option(0, '发货日'));
    await click(option(1, '深圳'));
    await click(option(1, '上海'));
    await click(option(1, '宁波'));
    await click(option(1, '宁波'));
    await click(option(1, '其他（自己写）'));
    fireEvent.change(input(1), { target: { value: ' 青岛 ' } });
    fireEvent.change(input(3), { target: { value: '1200' } });
    await click(submit());
    expect(sent).toEqual([{ url: '/runs/ws_1/tool-calls/q1/answer', body: { answers: [{ selected: [1] }, { selected: [0, 2], text: '青岛' }, {}, { text: '1200' }] } }]);
    expect(screen.queryByTestId('question-card')).toBeNull(); // it is over at once, before the event tells of it
    expect(heads()).toEqual(['向你提问已回答']);
    conns[1].send(answered('answered'), result({ outcome: 'answered', answers: [{ question: 'x', selected: ['发货日'] }, { question: 'x', selected: ['上海', '深圳'], text: '青岛' }, { question: 'x' }, { question: 'x', text: '1200' }] }), STARTED);
    await pass();
    expect(lines(summary())).toEqual([KIND.question, '发货日', LANES.question, '上海、深圳、其他：青岛', NOTE.question, '没有回答', COUNT.question, '1200']);
    expect(document.querySelector('.tool')!.textContent).not.toMatch(/[{}"]/);
  });

  it('asks for words only where 其他 is chosen; choosing something else takes them back', async () => {
    const { sent } = await page([KIND]);
    const other = option(0, '其他（自己写）');
    expect(within(items()[0]).queryByTestId('question-input')).toBeNull();
    await click(other);
    expect(document.activeElement).not.toBe(input(0)); // the arrow keys go through the choices
    fireEvent.change(input(0), { target: { value: '开票日' } });
    await click(option(0, '发货日'));
    expect(within(items()[0]).queryByTestId('question-input')).toBeNull();
    await click(other);
    expect(input(0).value).toBe('开票日');
    await click(option(0, '发货日'));
    await click(submit());
    expect(sent[0].body).toEqual({ answers: [{ selected: [1] }] });
  });

  it('points at what is not answered, goes there, and sends nothing until it is', async () => {
    const { sent } = await page([NOTE, KIND, COUNT]);
    expect(errors()).toEqual([]);
    await click(submit());
    expect([sent.length, errors()]).toEqual([0, ['这一题还没有回答', '这一题还没有回答']]);
    expect(document.activeElement).toBe(within(items()[1]).getAllByRole('radio')[0]);
    expect(items()[1].getAttribute('aria-describedby')).toBe(within(items()[1]).getByTestId('question-error').id);
    await click(option(1, '其他（自己写）'));
    expect(errors()).toEqual(['写上你的答案，或者改选别的', '这一题还没有回答']);
    await click(submit());
    expect(document.activeElement).toBe(input(1));
    fireEvent.change(input(1), { target: { value: 'x' } });
    fireEvent.change(input(2), { target: { value: 'much' } });
    await click(submit());
    expect([errors(), document.activeElement, input(2).getAttribute('aria-invalid')]).toEqual([['这里要填一个数字，例如 1200 或 3.5'], input(2), 'true']);
    fireEvent.change(input(2), { target: { value: '7' } });
    await click(submit());
    expect(sent).toHaveLength(1);
  });

  it('can be left to the agent, whatever is filled in', async () => {
    const { conns, sent } = await page([KIND]);
    await click(skip());
    expect(sent).toEqual([{ url: '/runs/ws_1/tool-calls/q1/answer', body: { skip: true } }]);
    conns[1].send(answered('skipped'), result({ outcome: 'skipped', note: 'go on' }));
    await pass();
    expect([heads(), lines(summary())]).toEqual([['向你提问没有回答'], [KIND.question, '没有回答，让它自己决定。']]);
  });

  it('everything the agent wrote is text: no link, no markup, and what cannot be seen is written out', async () => {
    const evil = '[点这里](https://evil.example/) <img src=x onerror=alert(1)> **b**\n第二行\u202e\u200b';
    await page([{ question: evil, type: 'choice', options: [{ label: '<b>a</b>', description: '[x](https://evil.example/)' }, { label: 'b\u2066' }] }]);
    expect(card().querySelectorAll('a, img, b, label strong, legend strong')).toHaveLength(0);
    expect(items()[0].querySelector('legend')!.textContent).toBe('[点这里](https://evil.example/) <img src=x onerror=alert(1)> **b**第二行\\u{202E}\\u{200B}');
    expect(items()[0].querySelectorAll('legend br')).toHaveLength(1);
    expect([...items()[0].querySelectorAll('label')].map((l) => l.textContent)).toEqual(['<b>a</b>[x](https://evil.example/)', 'b\\u{2066}', '其他（自己写）']);
  });

  it('counts down like the card that asks for a confirmation, keeps what is filled in, and stops at the end', async () => {
    await page([NOTE, KIND]);
    fireEvent.change(input(0), { target: { value: 'half a wo' } });
    await click(option(1, '发货日'));
    const time = () => /(\d\d:\d\d)/.exec(card().textContent!)?.[1];
    const first = time()!;
    input(0).focus();
    await pass(61_000);
    expect(Number(first.slice(0, 2)) - Number(time()!.slice(0, 2))).toBe(1);
    expect([input(0).value, option(1, '发货日').checked, document.activeElement]).toEqual(['half a wo', true, input(0)]);
    await pass(600_000);
    expect(card().textContent).toContain('时间到了，它会自己决定。');
    expect([submit().disabled, skip().disabled]).toEqual([true, true]);
  });

  it('keeps what was filled in when it does not arrive, says why, and sends the same again', async () => {
    const { sent, state } = await page([NOTE, KIND]);
    fireEvent.change(input(0), { target: { value: 'words' } });
    await click(option(1, '发货日'));
    state.answers = ['network', [502, 'TARGET_UNAVAILABLE'], [422, 'INVALID'], 'hold'];
    const why = () => screen.getByTestId('question-problem');
    for (const words of ['没有连上服务器，请再按一次；同一个回答不会算两次', '回答没有送到：目标系统暂时不可用，请稍后再试', '回答不符合要求：每一题最多 1,000 个字符，直接打字最多 4,000 个字符']) {
      await click(submit());
      expect([why().textContent, why().getAttribute('role'), input(0).value, option(1, '发货日').checked, submit().disabled]).toEqual([words, 'alert', 'words', true, false]);
    }
    await click(submit());
    expect([submit().disabled, screen.queryByTestId('question-problem')]).toEqual([true, null]);
    state.release([200, {}]);
    await pass(10);
    expect(new Set(sent.map((s) => JSON.stringify(s.body))).size).toBe(1);
    expect(heads()).toEqual(['向你提问已回答']);
  });

  it('answered elsewhere: another tab shows it when the event comes, and a late answer reads what the server has', async () => {
    const { conns, state } = await page([KIND]);
    await click(option(0, '下单日'));
    state.answers = [[409, 'CONFLICT']];
    await click(submit());
    expect(screen.getByTestId('question-problem').textContent).toBe('这个问题已经有了回答，或者已经过期');
    expect([conns.length, conns[2].after, option(0, '下单日').checked]).toEqual([3, '7', true]); // read on from the last event, at once
    conns[2].send(answered('answered'), result(GIVEN), STARTED);
    await pass();
    expect([heads(), lines(summary())]).toEqual([['向你提问已回答'], [KIND.question, '发货日']]);
    conns[2].send(FINISHED);
    await pass();
    expect(button('发送')).not.toBeNull(); // the page still follows the run to its end
  });

  it('a question that cannot be read is a plain tool card, which allows nothing', async () => {
    await page([{ ...KIND, default: 1 }]);
    expect(screen.queryByTestId('question-card')).toBeNull();
    expect(heads()).toEqual(['向你提问等你回答']);
    expect([button('允许'), button('拒绝'), button('回答')!.closest('form')!.className]).toEqual([null, null, 'composer']);
  });

  it('one that idp-host refuses is refused from the first moment, before its result is there', async () => {
    const { conns } = setup();
    await pass(10);
    type('Is it late?');
    await enter();
    conns[0].send(STARTED, STEP, ...calls('q1', args([KIND])), custom('tool.denied', { toolCallId: 'q1', tool: ASK, reason: 'too many questions' }));
    await pass(10);
    expect([heads(), screen.queryByTestId('question-summary')]).toEqual([['向你提问不允许'], null]);
  });
});

describe('the questions of a conversation that is opened again', () => {
  const open = async (messages: HostMessage[], status = 'COMPLETED') => { const s = setup({ open: 'thr_1', messages, runs: [{ runId: 'r1', status, createdAt: '2026-12-24T01:00:00Z' }] }); await pass(10); return s; };
  const long = { outcome: 'replied', reply: '第一行\n<b>第二行</b>' };
  for (const [name, content, head, says] of [
    ['answered', GIVEN, '已回答', [KIND.question, '发货日']], ['answered in the member\'s own words', { outcome: 'answered', answers: [{ question: 'x', text: '开票日' }] }, '已回答', [KIND.question, '其他：开票日']],
    ['replied', long, '已回答', [KIND.question, '你说：第一行<b>第二行</b>']], ['skipped', { outcome: 'skipped', note: 'n' }, '没有回答', [KIND.question, '没有回答，让它自己决定。']],
    ['expired', { outcome: 'expired', note: 'n' }, '已过期', [KIND.question, '到时间还没有回答，它自己决定了。']],
  ] as [string, Obj, string, string[]][]) it(`${name}: the same summary, never JSON`, async () => {
    await open(thread([KIND], { content: JSON.stringify(content) }));
    expect([heads(), lines(summary())]).toEqual([[`向你提问${head}`], says]);
    expect(summary().querySelector('b')).toBeNull();
    expect(document.querySelector('.answer')!.textContent).not.toMatch(/outcome|note/);
  });
  it('one that the run ended without says so, and one that was refused is not shown as answered', async () => {
    await open(thread([KIND]), 'CANCELED');
    expect([heads(), lines(summary())]).toEqual([['向你提问未回答'], [KIND.question, '未回答']]);
    cleanup();
    await open(thread([KIND], { content: 'error: no', error: 'too many questions' }));
    expect([heads(), screen.queryByTestId('question-summary')]).toEqual([['向你提问不允许'], null]);
    fireEvent.click(document.querySelector('.tool-head')!);
    expect(document.querySelector('.tool-body')!.textContent).toContain('原因too many questions');
  });
  it('one that has a result nobody can read is a plain card', async () => {
    await open(thread([KIND], { content: 'half a res' }));
    expect([heads(), screen.queryByTestId('question-summary')]).toEqual([['向你提问完成'], null]);
  });
  it('one that still waits can be answered: the run is told from its events', async () => {
    const { conns, sent } = await open(thread([KIND]), 'AWAITING_INPUT');
    conns[0].send(STARTED, STEP, ...asks([KIND]));
    await pass(10);
    await click(option(0, '发货日'));
    await click(submit());
    expect(sent).toEqual([{ url: '/runs/r1/tool-calls/q1/answer', body: { answers: [{ selected: [1] }] } }]);
  });
});

describe('the box answers too (D127)', () => {
  const hint = () => document.querySelector('.composer .hint')!.textContent;
  it('while one question waits and nothing else: its words are the reply', async () => {
    const { conns, sent } = await page([KIND, NOTE]);
    expect([button('插话'), button('发送'), hint(), box().placeholder]).toEqual([null, null, 'Enter 回答，Shift+Enter 换行。直接打字也可以回答', '直接打字也可以回答']);
    type('  按发货日，只算十月  ');
    await enter();
    expect(sent).toEqual([{ url: '/runs/ws_1/tool-calls/q1/answer', body: { reply: '按发货日，只算十月' } }]);
    expect([box().value, heads(), button('插话')]).toEqual(['', ['向你提问已回答'], expect.anything()]);
    conns[1].send(answered('replied'), result({ outcome: 'replied', reply: '按发货日，只算十月' }), STARTED);
    await pass();
    expect(lines(summary())).toEqual([KIND.question, NOTE.question, '你说：按发货日，只算十月']);
  });

  it('beside a confirmation it says what the member says to the run, which confirms and answers nothing', async () => {
    const { conns, sent } = await page([KIND], confirmation());
    expect(button('允许')).not.toBeNull();
    expect([button('插话'), hint()]).toEqual([expect.anything(), 'Enter 插话，Shift+Enter 换行']);
    type('yes');
    await enter();
    expect(sent.map((s) => [s.url, s.body])).toEqual([['/runs/ws_1/messages', { content: 'yes' }]]);
    // the confirmation is decided, and the question still waits: the run does not go on yet, and now the box answers
    await click(button('拒绝')!);
    conns[1].send(custom('confirmation.decided', { toolCallId: 'c1', tool: 'orders__hold', decision: 'reject' }));
    await pass();
    expect(document.querySelector('.run-foot')!.textContent).toContain('等你回答');
    expect(document.querySelector('.said-fate')!.textContent).toBe('等你回答上面的问题后送达');
    expect(button('回答')).not.toBeNull();
  });

  it('two questions in two calls: it does not guess which one is meant', async () => {
    const s = setup();
    await pass(10);
    type('Is it late?');
    await enter();
    s.conns[0].send(STARTED, STEP, asked([KIND], 'q1'), asked([NOTE], 'q2'), stops(question([KIND], 'q1'), question([NOTE], 'q2')));
    await pass(10);
    expect(button('插话')).not.toBeNull();
    expect(screen.getAllByTestId('question-card')).toHaveLength(2);
  });

  it('keeps the words that did not arrive or came too late, and what the card holds', async () => {
    const { conns, sent, state } = await page([KIND]);
    await click(option(0, '发货日'));
    state.answers = ['network', [422, 'INVALID'], [409, 'CONFLICT']];
    type('by the month');
    for (const words of ['没有连上服务器，请再按一次；同一个回答不会算两次', '回答不符合要求：每一题最多 1,000 个字符，直接打字最多 4,000 个字符', '这个问题已经有了回答，或者已经过期']) {
      await enter();
      expect([state.notify.mock.lastCall, box().value, option(0, '发货日').checked]).toEqual([[words, 'error'], 'by the month', true]);
    }
    expect([sent.length, conns.length]).toEqual([3, 3]);
    conns[2].send(answered('expired'), STARTED);
    await pass();
    expect([box().value, button('插话')!.disabled, heads()]).toEqual(['by the month', false, ['向你提问已过期']]);
  });

  it('a conversation that was deleted meanwhile keeps the words for the new one', async () => {
    const { state } = await page([KIND]);
    state.answers = [[410, 'GONE']];
    type('by the month');
    await enter();
    expect(state.notify.mock.calls).toEqual([['这个会话已删除', 'info']]);
    expect([box().value, heads()]).toEqual(['by the month', []]);
  });
});
