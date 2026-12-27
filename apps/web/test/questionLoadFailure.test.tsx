// A tab opened before a deployment asks for a chunk that is gone (D126): the question stays a plain card that says so, and the box still answers it.
import { describe, expect, it, vi } from 'vitest';
import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { Conversations } from '../src/Conversations.tsx';
import type { Api } from '../src/api.ts';
import type { AGUIEvent } from '../src/agent/events.ts';
import type { InstalledApp } from '../src/types.ts';

vi.mock('../src/QuestionCard.tsx', () => { throw new Error('Failed to fetch dynamically imported module'); });

const ws = { workspaceId: 'w1', name: 'ops', displayName: 'Ops' };
const apps: InstalledApp[] = [{ installation: { installationId: 'x', app: 'orders', version: '1.0.0' }, digest: 'd', manifest: { name: 'orders', version: '1.0.0', title: 'Orders', publisher: 'p', capabilities: [], actions: [
  { name: 'ask', title: 'Ask', target: { kind: 'host.run', agent: 'a' }, input: { type: 'object', required: ['message'], properties: { message: { type: 'string' } }, additionalProperties: false } }] } }];

describe('the card\'s code cannot be loaded', () => {
  it('asks to reload the page, and the box answers', async () => {
    const answer = vi.fn(async () => ({}));
    const events: AGUIEvent[] = [{ type: 'RUN_STARTED' }, { type: 'CUSTOM', name: 'idp.host/question.asked', value: { toolCallId: 'q1', tool: 'member__ask', questions: [{ question: 'Which?', type: 'text' }], expiresAt: '2999-01-01T00:00:00Z' } }];
    let n = 0;
    const api = {
      workspace: async () => ({ workspace: ws, roles: [], member: true }), conversations: async () => [], conversationDeletions: async () => [],
      invoke: async () => ({ invocationId: 'i', app: 'orders', action: 'ask', status: 'succeeded', result: { id: 'ws_1', threadId: 'thr_1' } }),
      runEvents: async (_w: string, _r: string, _a: string, on: (e: AGUIEvent, id: string) => void) => { if (n === 0) for (const e of events) on(e, String(++n)); await new Promise<never>(() => {}); }, answer,
    } as unknown as Api;
    render(<Conversations api={api} ws={ws} apps={apps} notify={vi.fn()} confirm={async () => true} />);
    fireEvent.change(await screen.findByLabelText('消息'), { target: { value: 'q' } });
    fireEvent.click(screen.getByLabelText('发送'));
    await waitFor(() => expect(document.querySelector('.answer')!.textContent).toContain('提问的卡片没能加载，请刷新页面，或直接在下面打字回答。'));
    expect(document.querySelector('.tool-head')!.textContent).toBe('向你提问等你回答');
    fireEvent.change(screen.getByLabelText('消息'), { target: { value: 'this one' } });
    fireEvent.click(screen.getByLabelText('回答'));
    await waitFor(() => expect(answer.mock.calls).toEqual([['ops', 'ws_1', 'q1', { reply: 'this one' }]]));
  });
});
