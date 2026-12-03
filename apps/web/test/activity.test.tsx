import { describe, expect, it, vi } from 'vitest';
import { render, screen, fireEvent, waitFor, within } from '@testing-library/react';
import { Conversations } from '../src/Conversations.tsx';
import { applyEvent, assistantText, newAssistantTurn, turnsFromMessages } from '../src/agent/events.ts';
import type { AGUIEvent, AssistantTurn, HostMessage } from '../src/agent/events.ts';
import type { Api } from '../src/api.ts';
import type { Conversation, InstalledApp } from '../src/types.ts';

// Activity delivery (idp.telos.host 1.16.0, A17): a run whose answer is structured output ends with ACTIVITY_SNAPSHOT and no text. The
// Workspace does not render activities yet (D31): the event is ignored, the history skips the activity message, and a finished run
// without words says so instead of showing an empty bubble.

const play = (events: AGUIEvent[], start: AssistantTurn = newAssistantTurn('ws_1')) => events.reduce((t, ev, i) => applyEvent(t, ev, String(i + 1)), start);
const snapshot: AGUIEvent = { type: 'ACTIVITY_SNAPSHOT', messageId: 'act_ws_1', activityType: 'idp.host/structured-output', content: { title: 'Refund', amount: 420 }, replace: true };

describe('ACTIVITY_SNAPSHOT in the reducer', () => {
  it('changes nothing but the last event id, as any unknown event', () => {
    const before = play([{ type: 'RUN_STARTED' }, { type: 'TEXT_MESSAGE_START', messageId: 'm1' }, { type: 'TEXT_MESSAGE_CONTENT', messageId: 'm1', delta: 'Before' }]);
    const after = applyEvent(before, snapshot, '9');
    expect(after).toEqual({ ...before, lastEventId: '9' });
  });

  it('an activity run, RUN_STARTED, ACTIVITY_SNAPSHOT, RUN_FINISHED, is finished with no blocks; events around it still apply', () => {
    const t = play([{ type: 'RUN_STARTED' }, { type: 'CUSTOM', name: 'idp.host/model.usage', value: { inputTokens: 5, outputTokens: 7, model: 'm' } }, snapshot, { type: 'RUN_FINISHED', outcome: { type: 'success' } }]);
    expect(t.status).toBe('done');
    expect(t.blocks).toEqual([]);
    expect(t.usage?.output).toBe(7);
    expect(assistantText(t)).toBe('');
    expect(JSON.stringify(t)).not.toContain('Refund');
  });
});

describe('activity messages in the history', () => {
  const activity: HostMessage = { id: 'act_ws_1', role: 'assistant', kind: 'activity', activityType: 'idp.host/structured-output', content: '{"title":"Refund","amount":420}' } as HostMessage;
  it('skips them: the raw JSON is never an assistant bubble', () => {
    const turns = turnsFromMessages([{ id: 'u1', role: 'user', content: 'Refund order 1001' }, activity], [{ runId: 'ws_1', status: 'COMPLETED' }]);
    expect(turns).toHaveLength(2);
    expect(JSON.stringify(turns)).not.toContain('amount');
    expect(turns[1]).toMatchObject({ kind: 'assistant', status: 'done', blocks: [] });
  });
  it('keeps the words of the other messages of the thread', () => {
    const turns = turnsFromMessages([{ id: 'u1', role: 'user', content: 'Hi' }, { id: 'a1', role: 'assistant', content: 'Hello' }, { id: 'u2', role: 'user', content: 'Refund' }, activity],
      [{ runId: 'ws_0', status: 'COMPLETED' }, { runId: 'ws_1', status: 'COMPLETED' }]);
    expect(turns.map((t) => t.kind)).toEqual(['user', 'assistant', 'user', 'assistant']);
    expect(assistantText(turns[1] as AssistantTurn)).toBe('Hello');
    expect(JSON.stringify(turns)).not.toContain('amount');
  });
});

const ws = { workspaceId: 'w1', name: 'us-ops', displayName: 'US' };
const apps: InstalledApp[] = [{ installation: { installationId: 'x', app: 'orders', version: '1.0.0' }, digest: 'd', manifest: { name: 'orders', version: '1.0.0', title: 'Orders', publisher: 'p', capabilities: [], actions: [
  { name: 'order.review', title: 'Ask', target: { kind: 'host.run', agent: 'a' }, input: { type: 'object', required: ['message'], properties: { message: { type: 'string' } }, additionalProperties: false } }] } }];
const conv: Conversation = { threadId: 'thr_a', app: 'orders', action: 'order.review', agent: 'a', runs: 1, firstAt: '2026-12-03T01:00:00Z', lastAt: '2026-12-03T01:00:00Z', lastRunId: 'ws_1' };

function build(events: AGUIEvent[]) {
  return {
    workspace: async () => ({ workspace: ws, roles: [], member: true }),
    conversations: async () => [conv],
    conversationDeletions: async () => [],
    threadMessages: async () => [{ id: 'u1', role: 'user', content: 'Refund order 1001' }, { id: 'act_ws_1', role: 'assistant', kind: 'activity', activityType: 'idp.host/structured-output', content: '{"title":"Refund","amount":420}' }],
    threadRuns: async () => [{ runId: 'ws_1', status: 'COMPLETED', createdAt: '2026-12-03T01:00:00Z' }],
    invoke: async () => ({ invocationId: 'i', app: 'orders', action: 'order.review', status: 'succeeded', result: { id: 'ws_2', threadId: 'thr_a' } }),
    runEvents: async (_w: string, _r: string, _a: string, onEvent: (ev: AGUIEvent, id: string) => void) => { events.forEach((ev, i) => onEvent(ev, String(i + 1))); return String(events.length); },
  } as unknown as Api;
}

describe('a finished run without words', () => {
  const props = (api: Api) => ({ api, ws, apps, notify: vi.fn(), confirm: async () => true, pollMs: 5 });
  const NEUTRAL = '已完成（没有文字回答）';

  it('in the history: no raw JSON, no empty bubble, a neutral line', async () => {
    render(<Conversations {...props(build([]))} />);
    fireEvent.click(await screen.findByText('Refund order 1001'));
    expect(await screen.findByText(NEUTRAL)).toBeTruthy();
    expect(screen.queryByText(/amount/)).toBeNull();
    expect(document.querySelector('.turn.assistant .answer:empty')).toBeNull();
  });

  it('live: RUN_STARTED, ACTIVITY_SNAPSHOT, RUN_FINISHED finishes the run with the same neutral line', async () => {
    const api = build([{ type: 'RUN_STARTED' }, snapshot, { type: 'RUN_FINISHED', outcome: { type: 'success' } }]);
    (api as unknown as { conversations: unknown }).conversations = async () => [];
    render(<Conversations {...props(api)} />);
    await screen.findByText('还没有对话');
    fireEvent.change(screen.getByLabelText('消息'), { target: { value: 'Refund order 1002' } });
    fireEvent.click(screen.getByLabelText('发送'));
    expect(await screen.findByText(NEUTRAL)).toBeTruthy();
    expect(screen.queryByText(/amount/)).toBeNull();
    await waitFor(() => expect((screen.getByLabelText('发送') as HTMLButtonElement).disabled).toBe(true)); // nothing typed: the run is over, not running
    expect(within(document.body).queryByText('思考中…')).toBeNull();
  });
});
