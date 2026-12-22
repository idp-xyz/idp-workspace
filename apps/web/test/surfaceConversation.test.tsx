// The surface in a conversation: the reducer and the placement (R6, R18), reopening a conversation (R12, R13, R19), the failures' words.
import { afterEach, describe, expect, it, vi } from 'vitest';
import { render, screen, fireEvent, waitFor, within, act } from '@testing-library/react';
import { Conversations } from '../src/Conversations.tsx';
import { applyEvent, newAssistantTurn, putSurface, turnsFromMessages } from '../src/agent/events.ts';
import type { AGUIEvent, AssistantTurn, Block, HostMessage, Turn } from '../src/agent/events.ts';
import { runFailure } from '../src/errors.ts';
import type { Api } from '../src/api.ts';
import type { Conversation, InstalledApp } from '../src/types.ts';
import { content, data, all, snapshot } from './surfaceFixtures.ts';

afterEach(() => vi.restoreAllMocks());

const play = (events: AGUIEvent[], start: AssistantTurn = newAssistantTurn('ws_1')) => events.reduce((t, ev, i) => applyEvent(t, ev, String(i + 1)), start);
const surfaces = (t: AssistantTurn) => t.blocks.filter((b): b is Extract<Block, { kind: 'surface' }> => b.kind === 'surface');
const money = (cents: number) => snapshot(content(all, { ...data, revenueCents: cents })) as AGUIEvent;
const done: AGUIEvent = { type: 'RUN_FINISHED', outcome: { type: 'success' }, timestamp: Date.parse('2026-12-22T01:02:03Z') };

describe('the reducer', () => {
  it('puts one surface block in the turn, and a later snapshot replaces it', () => {
    const t = play([{ type: 'RUN_STARTED' }, money(1), money(2)]);
    expect(surfaces(t)).toHaveLength(1);
    expect(surfaces(t)[0].event).toEqual(money(2));
    expect(surfaces(t)[0].asOf).toBeUndefined();
  });
  it('marks the time when the run has finished, not while it streams or waits', () => {
    expect(surfaces(play([money(1), { type: 'RUN_FINISHED', outcome: { type: 'interrupt', interrupts: [] } }]))[0].asOf).toBeUndefined();
    expect(surfaces(play([money(1), done]))[0].asOf).toBe('2026-12-22T01:02:03.000Z');
  });
  it('takes the block away on RUN_ERROR', () => {
    const t = play([money(1), { type: 'RUN_ERROR', code: 'surface.fetch_failed', message: 'x' }]);
    expect(surfaces(t)).toEqual([]);
    expect(t.status).toBe('failed');
  });
  it('still ignores every other activity type', () => {
    for (const activityType of ['idp.host/structured-output', 'A2UI-SURFACE', 'a2ui-surface ', '']) {
      expect(surfaces(play([{ ...money(1), activityType }]))).toEqual([]);
    }
  });
});

describe('the failures\' words', () => {
  it('are fixed', () => {
    expect(runFailure('surface.fetch_failed', 'the data for this view could not be loaded')).toBe('这个界面的数据没能取到，请稍后再试');
    expect(runFailure('surface.source_unusable', 'x')).toBe('这个界面的数据来源在这里用不了，请联系管理员');
  });
});

const activity = (run: string): HostMessage => ({ id: `act_${run}`, role: 'assistant', kind: 'activity', activityType: 'a2ui-surface', content: '{"components":[{"id":"root","component":"Text","text":"GRAPH-JSON"}]}' });

describe('history', () => {
  it('has a placeholder for the run of the activity message and none of its content', () => {
    const turns = turnsFromMessages([{ id: 'u1', role: 'user', content: 'q' }, activity('ws_1')], [{ runId: 'ws_1', status: 'COMPLETED', finishedAt: '2026-12-22T01:00:00Z' }]);
    expect(turns.map((t) => t.kind)).toEqual(['user', 'assistant']);
    expect(surfaces(turns[1] as AssistantTurn)).toEqual([{ kind: 'surface', runId: 'ws_1', restore: 'older', asOf: '2026-12-22T01:00:00Z' }]);
    expect(JSON.stringify(turns)).not.toContain('GRAPH-JSON');
  });
  it('has none for a failed run, nor for an id that names no run of this thread', () => {
    for (const [run, status] of [['ws_1', 'FAILED'], ['ws_other', 'COMPLETED']]) {
      const turns = turnsFromMessages([{ id: 'u1', role: 'user', content: 'q' }, activity(run)], [{ runId: 'ws_1', status }]);
      expect(turns.flatMap((t) => (t.kind === 'assistant' ? surfaces(t) : []))).toEqual([]);
    }
  });
  it('a restored snapshot is written to the turn of its run, wherever that turn is', () => {
    const turns: Turn[] = [{ kind: 'user', id: 'u', text: 'q' }, { ...newAssistantTurn('ws_b', 'done'), blocks: [{ kind: 'surface', runId: 'ws_b', restore: 'loading' }] },
      { ...newAssistantTurn('ws_a', 'done'), blocks: [{ kind: 'surface', runId: 'ws_a', restore: 'loading' }] }];
    const out = putSurface(turns, 'ws_a', { event: money(1), restore: undefined }) as AssistantTurn[];
    expect(surfaces(out[1])[0].restore).toBe('loading');
    expect(surfaces(out[2])[0].event).toBeTruthy();
    expect(putSurface(turns, 'ws_gone', { restore: 'unavailable' })).toEqual(turns);
  });
});

const ws = { workspaceId: 'w1', name: 'us-ops', displayName: 'US' };
const apps: InstalledApp[] = [{ installation: { installationId: 'x', app: 'orders', version: '1.0.0' }, digest: 'd', manifest: { name: 'orders', version: '1.0.0', title: 'Orders', publisher: 'p', capabilities: [], actions: [
  { name: 'order.review', title: 'Ask', target: { kind: 'host.run', agent: 'a' }, input: { type: 'object', required: ['message'], properties: { message: { type: 'string' } }, additionalProperties: false } }] } }];
const conv = (threadId: string): Conversation => ({ threadId, app: 'orders', action: 'order.review', agent: 'a', runs: 1, firstAt: '2026-12-03T01:00:00Z', lastAt: '2026-12-03T01:00:00Z', lastRunId: 'ws_1' });

type OnEvent = (ev: AGUIEvent, id: string) => void;
function fake(opts: { threads?: Record<string, string[]>; events?: (run: string, onEvent: OnEvent, signal: AbortSignal) => Promise<void>; live?: (onEvent: OnEvent) => Promise<void> } = {}) {
  const threads = opts.threads ?? { thr_a: ['ws_1'] };
  const calls: { run: string; after: string; signal: AbortSignal }[] = [];
  const api = {
    workspace: async () => ({ workspace: ws, roles: [], member: true }),
    conversations: async () => Object.keys(threads).map(conv),
    conversationDeletions: async () => [],
    files: async () => [],
    threadMessages: async (_w: string, t: string) => threads[t].flatMap((r, i) => [{ id: `u${r}`, role: 'user', content: `${t} question ${i + 1}` }, activity(r)]),
    threadRuns: async (_w: string, t: string) => threads[t].map((r, i) => ({ runId: r, status: 'COMPLETED', createdAt: `2026-12-03T0${i}:00:00Z`, finishedAt: `2026-12-03T0${i}:30:00Z` })),
    invoke: async () => ({ invocationId: 'i', app: 'orders', action: 'order.review', status: 'succeeded', result: { id: 'ws_new', threadId: 'thr_a' } }),
    runEvents: async (_w: string, run: string, after: string, onEvent: OnEvent, signal: AbortSignal) => {
      calls.push({ run, after, signal });
      if (run === 'ws_new') await opts.live!(onEvent);
      else if (opts.events) await opts.events(run, onEvent, signal);
      else [{ type: 'RUN_STARTED' }, money(Number(run.replace(/\D/g, '')) * 100), done].forEach((ev, i) => onEvent(ev as AGUIEvent, String(i + 1)));
      return '3';
    },
  } as unknown as Api;
  return { api, calls };
}
const props = (api: Api) => ({ api, ws, apps, notify: vi.fn(), confirm: async () => true });
const open = async (title: string) => fireEvent.click(await screen.findByText(title, { selector: '.chat-item-title' }));
const groups = () => screen.queryAllByRole('group', { name: '界面' });

describe('a live run', () => {
  async function ask(live: (onEvent: OnEvent) => Promise<void>) {
    const f = fake({ threads: {}, live });
    render(<Conversations {...props(f.api)} />);
    await screen.findByText('还没有对话');
    fireEvent.change(screen.getByLabelText('消息'), { target: { value: 'show me' } });
    fireEvent.click(screen.getByLabelText('发送'));
    return f;
  }

  it('shows the surface in the turn, no time while it runs, then "数据截至", never "没有文字回答"', async () => {
    let finish!: () => void;
    const held = new Promise<void>((r) => { finish = r; });
    await ask(async (on) => { on({ type: 'RUN_STARTED' }, '1'); on(money(100), '2'); await held; on(done, '3'); });
    await waitFor(() => expect(screen.getByRole('group', { name: '金额：总收入' }).textContent).toContain('CNY 1.00'));
    expect(screen.queryByText(/数据截至/)).toBeNull();
    await act(async () => { finish(); await held; });
    expect((await screen.findByText(/^数据截至/)).textContent).toMatch(/^数据截至 \d/);
    expect(screen.queryByText('已完成（没有文字回答）')).toBeNull();
    expect(groups()).toHaveLength(1);
    expect(document.querySelector('.transcript [role="group"][aria-label="界面"]')!.getAttribute('aria-live')).toBe('off');
  });

  it('a run that fails after its snapshot shows the failure only', async () => {
    await ask(async (on) => { on(money(100), '1'); on({ type: 'RUN_ERROR', code: 'surface.fetch_failed', message: 'x' }, '2'); });
    expect(await screen.findByText('这个界面的数据没能取到，请稍后再试')).toBeTruthy();
    expect(groups()).toHaveLength(0);
  });
});

describe('reopening a conversation', () => {
  it('reads the run\'s events again and shows the surface with the time the run ended', async () => {
    const f = fake();
    render(<Conversations {...props(f.api)} />);
    await open('thr_a question 1');
    await waitFor(() => expect(screen.getByRole('group', { name: '金额：总收入' }).textContent).toContain('CNY 1.00'));
    expect(screen.getByText(/^数据截至/).textContent).toBe(`数据截至 ${new Date('2026-12-03T00:30:00Z').toLocaleString('zh-CN', { year: 'numeric', month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', second: '2-digit', hourCycle: 'h23' })}`);
    expect(f.calls.map((c) => [c.run, c.after])).toEqual([['ws_1', '']]);
    expect(document.body.textContent).not.toContain('GRAPH-JSON');
  });

  it('reads the latest three by itself and the older ones when asked', async () => {
    const f = fake({ threads: { thr_a: ['ws_1', 'ws_2', 'ws_3', 'ws_4', 'ws_5'] } });
    render(<Conversations {...props(f.api)} />);
    await open('thr_a question 1');
    await waitFor(() => expect(screen.getAllByRole('group', { name: '金额：总收入' })).toHaveLength(3));
    expect(f.calls.map((c) => c.run).sort()).toEqual(['ws_3', 'ws_4', 'ws_5']);
    const older = screen.getAllByRole('button', { name: '显示当时的界面' });
    expect(older).toHaveLength(2);
    fireEvent.click(older[0]);
    await waitFor(() => expect(screen.getAllByRole('group', { name: '金额：总收入' })).toHaveLength(4));
    expect(f.calls.map((c) => c.run).slice(3)).toEqual(['ws_1']);
    expect(screen.getAllByRole('group', { name: '金额：总收入' })[0].textContent).toContain('CNY 1.00');
  });

  for (const [name, events] of [
    ['has no snapshot', async (_r: string, on: OnEvent) => on(done, '1')],
    ['cannot be read', async () => { throw new Error('410'); }],
  ] as const) {
    it(`says the data is not available when the run ${name}`, async () => {
      const f = fake({ events });
      render(<Conversations {...props(f.api)} />);
      await open('thr_a question 1');
      expect(await screen.findByText('这个界面的数据已不可用')).toBeTruthy();
    });
  }

  it('leaving a conversation aborts its reads, and a late answer changes nothing', async () => {
    let late!: () => void;
    const f = fake({ threads: { thr_a: ['ws_1'], thr_b: ['ws_2'] }, events: async (run, on) => {
      if (run === 'ws_1') { await new Promise<void>((r) => { late = r; }); on(money(999900), '1'); on(done, '2'); return; }
      on(money(200), '1'); on(done, '2');
    } });
    const stored = () => JSON.stringify({ ...localStorage }) + JSON.stringify({ ...sessionStorage });
    render(<Conversations {...props(f.api)} />);
    await open('thr_a question 1');
    await waitFor(() => expect(f.calls).toHaveLength(1));
    await open('thr_b question 1');
    await waitFor(() => expect(screen.getByRole('group', { name: '金额：总收入' }).textContent).toContain('CNY 2.00'));
    expect(f.calls[0].signal.aborted).toBe(true);
    await act(async () => { late(); await new Promise((r) => setTimeout(r, 0)); });
    expect(screen.getAllByRole('group', { name: '金额：总收入' })).toHaveLength(1);
    expect(document.body.textContent).not.toContain('9,999.00');
    fireEvent.click(screen.getByRole('button', { name: '＋ 新对话' }));
    expect(groups()).toHaveLength(0);
    expect(stored()).not.toMatch(/999900|SH-1|1,151/);
  });
});
