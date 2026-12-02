import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { render, screen, fireEvent, waitFor, within } from '@testing-library/react';
import { Conversations, purgeLegacyTitles } from '../src/Conversations.tsx';
import { Launcher } from '../src/Launcher.tsx';
import { ApiError } from '../src/api.ts';
import type { Api } from '../src/api.ts';
import type { Conversation, ConversationDeletion, InstalledApp } from '../src/types.ts';

// Deleting a conversation (H6, ADR-0001 D37): the dialog, the progress, no question text in the browser's storage, the 410 of a tab that
// still holds a deleted id, and the thread id leaving sessionStorage.

const ws = { workspaceId: 'w1', name: 'us-ops', displayName: 'US' };
const message = { type: 'object', required: ['message'], properties: { message: { type: 'string' } }, additionalProperties: false };
const apps: InstalledApp[] = [
  { installation: { installationId: 'x', app: 'orders', version: '1.0.0' }, digest: 'd', manifest: { name: 'orders', version: '1.0.0', title: 'Orders', publisher: 'p', capabilities: [], actions: [
    { name: 'order.review', title: 'Ask the order assistant', target: { kind: 'host.run', agent: 'order-assistant' }, input: message },
  ] } },
];
const conv = (threadId: string): Conversation => ({ threadId, app: 'orders', action: 'order.review', agent: 'order-assistant', runs: 1, firstAt: '2026-11-07T01:00:00Z', lastAt: '2026-11-07T01:00:00Z', lastRunId: `ws_${threadId}` });
const gone = () => new ApiError(410, 'GONE', 'this conversation was deleted');

interface Opts { conversations?: Conversation[]; deletion?: (n: number) => ConversationDeletion['status']; deleteFails?: unknown; goneThreads?: string[]; pending?: ConversationDeletion[] }

function fakeApi(opts: Opts = {}) {
  let list = opts.conversations ?? [conv('thr_old'), conv('thr_other')];
  let polls = 0;
  const calls = { delete: [] as unknown[][], status: [] as unknown[][], invoke: [] as unknown[][] };
  const api = {
    workspace: async () => ({ workspace: ws, roles: ['approver'], member: true }),
    conversations: async () => list,
    conversationDeletions: async () => opts.pending ?? [],
    threadMessages: async (_w: string, t: string) => {
      if (opts.goneThreads?.includes(t)) throw gone();
      return [{ id: 'u1', role: 'user', content: t === 'thr_old' ? 'Where is order 1001?' : 'Another question' }, { id: 'a1', role: 'assistant', content: 'An answer.' }];
    },
    threadRuns: async (_w: string, t: string) => {
      if (opts.goneThreads?.includes(t)) throw gone();
      return [{ runId: `ws_${t}`, status: 'COMPLETED', createdAt: '2026-11-07T01:00:00Z' }];
    },
    invoke: async (w: string, call: Record<string, unknown>) => {
      calls.invoke.push([w, call]);
      if (call.threadId && opts.goneThreads?.includes(String(call.threadId))) throw gone();
      if (!call.threadId) list = [conv('thr_new'), ...list]; // the workspace lists a conversation once its first invocation is recorded
      return { invocationId: 'inv-1', app: call.app, action: call.action, status: 'succeeded', result: { system: 'host', kind: 'run', id: 'ws_new', threadId: 'thr_new' } };
    },
    runEvents: async (_w: string, _r: string, _a: string, onEvent: (ev: unknown, id: string) => void) => { onEvent({ type: 'RUN_FINISHED' }, '1'); return '1'; },
    deleteConversation: async (w: string, t: string) => {
      calls.delete.push([w, t]);
      if (opts.deleteFails) throw opts.deleteFails;
      list = list.filter((c) => c.threadId !== t); // the workspace stops listing it at once
      return { threadId: t, status: 'deleting', requestedAt: '2026-12-02T10:00:00Z' } satisfies ConversationDeletion;
    },
    conversationDeletion: async (w: string, t: string) => {
      calls.status.push([w, t]);
      polls++;
      const status = (opts.deletion ?? ((n) => (n < 3 ? 'deleting' : 'done')))(polls);
      return { threadId: t, status, requestedAt: '2026-12-02T10:00:00Z' } satisfies ConversationDeletion;
    },
  } as unknown as Api;
  return { api, calls };
}

const props = (api: Api, extra: Record<string, unknown> = {}) => ({ api, ws, apps, notify: vi.fn(), confirm: vi.fn(async (_q: string) => true), pollMs: 5, ...extra });

const everythingStored = () => {
  const out: string[] = [];
  for (const store of [localStorage, sessionStorage]) for (let i = 0; i < store.length; i++) { const k = store.key(i)!; out.push(`${k}=${store.getItem(k)}`); }
  return out.join('\n');
};

beforeEach(() => { localStorage.clear(); sessionStorage.clear(); });
afterEach(() => { localStorage.clear(); sessionStorage.clear(); });

describe('deleting a conversation', () => {
  it('asks first; a "no" deletes nothing', async () => {
    const { api, calls } = fakeApi();
    const p = props(api, { confirm: vi.fn(async (_q: string) => false) });
    render(<Conversations {...p} />);
    fireEvent.click(await screen.findByText('Where is order 1001?'));
    await screen.findByText('An answer.');
    fireEvent.click(screen.getByRole('button', { name: '删除会话' }));
    await waitFor(() => expect(p.confirm).toHaveBeenCalledTimes(1));
    expect(String(p.confirm.mock.calls[0][0])).toContain('删除');
    expect(calls.delete).toEqual([]);
    expect(screen.getByText('An answer.')).toBeTruthy(); // still open
  });

  it('shows the progress until the job is done, takes the conversation out of the list and says so', async () => {
    const { api, calls } = fakeApi();
    const p = props(api);
    render(<Conversations {...p} />);
    fireEvent.click(await screen.findByText('Where is order 1001?'));
    await screen.findByText('An answer.');
    fireEvent.click(screen.getByRole('button', { name: '删除会话' }));
    await waitFor(() => expect(calls.delete).toEqual([['us-ops', 'thr_old']]));
    // at once: the conversation is closed and out of the list, and the progress is shown
    const side = screen.getByLabelText('对话列表');
    expect(within(side).queryByText('Where is order 1001?')).toBeNull();
    expect(screen.queryByText('An answer.')).toBeNull();
    expect((await screen.findAllByRole('status')).some((s) => /正在删除/.test(s.textContent ?? ''))).toBe(true);
    await waitFor(() => expect(p.notify).toHaveBeenCalledWith(expect.stringContaining('会话已删除'), 'success'));
    expect(calls.status.length).toBeGreaterThanOrEqual(3); // polled until it was done
    expect(screen.queryAllByRole('status').some((s) => /正在删除/.test(s.textContent ?? ''))).toBe(false);
    expect(within(side).getByText('Another question')).toBeTruthy(); // the other conversation stays
  });

  it('says when the job waits for the member to sign in again', async () => {
    const { api } = fakeApi({ deletion: () => 'awaiting_session' });
    render(<Conversations {...props(api)} />);
    fireEvent.click(await screen.findByText('Where is order 1001?'));
    await screen.findByText('An answer.');
    fireEvent.click(screen.getByRole('button', { name: '删除会话' }));
    expect(await screen.findByText(/重新登录/)).toBeTruthy();
  });

  it('picks the progress of a deletion up again after a reload', async () => {
    const { api, calls } = fakeApi({ conversations: [conv('thr_other')], pending: [{ threadId: 'thr_old', status: 'deleting', requestedAt: '2026-12-02T10:00:00Z' }] });
    const p = props(api);
    render(<Conversations {...p} />);
    expect((await screen.findAllByRole('status')).some((s) => /正在删除/.test(s.textContent ?? ''))).toBe(true);
    await waitFor(() => expect(p.notify).toHaveBeenCalledWith(expect.stringContaining('会话已删除'), 'success'));
    expect(calls.status.every((c) => c[1] === 'thr_old')).toBe(true);
  });

  it('tells a refusal, and keeps the conversation', async () => {
    const { api } = fakeApi({ deleteFails: new ApiError(404, 'NOT_FOUND', 'no such conversation in this workspace') });
    const p = props(api);
    render(<Conversations {...p} />);
    fireEvent.click(await screen.findByText('Where is order 1001?'));
    await screen.findByText('An answer.');
    fireEvent.click(screen.getByRole('button', { name: '删除会话' }));
    await waitFor(() => expect(p.notify).toHaveBeenCalledWith(expect.stringContaining('删除会话'), 'error'));
    expect(screen.getByText('An answer.')).toBeTruthy();
  });

  it('removes the thread id from sessionStorage, and only that thread\'s', async () => {
    sessionStorage.setItem('idp.thread/us-ops/orders/order.review', 'thr_old');
    sessionStorage.setItem('idp.thread/us-ops/orders/other.action', 'thr_other');
    sessionStorage.setItem('idp-workspace.token', 'keep-me');
    const { api, calls } = fakeApi();
    render(<Conversations {...props(api)} />);
    fireEvent.click(await screen.findByText('Where is order 1001?'));
    await screen.findByText('An answer.');
    fireEvent.click(screen.getByRole('button', { name: '删除会话' }));
    await waitFor(() => expect(calls.delete).toHaveLength(1));
    expect(sessionStorage.getItem('idp.thread/us-ops/orders/order.review')).toBeNull();
    expect(sessionStorage.getItem('idp.thread/us-ops/orders/other.action')).toBe('thr_other');
    expect(sessionStorage.getItem('idp-workspace.token')).toBe('keep-me');
  });
});

describe('what the browser keeps', () => {
  it('stores no question text: a title is read from the server, a new conversation is titled in memory only', async () => {
    const { api } = fakeApi();
    render(<Conversations {...props(api)} />);
    const side = await screen.findByLabelText('对话列表');
    expect(await within(side).findByText('Where is order 1001?')).toBeTruthy(); // the title came from the thread's first message
    const box = screen.getByLabelText('消息');
    fireEvent.change(box, { target: { value: 'My secret question about order 77' } });
    fireEvent.click(screen.getByLabelText('发送'));
    await waitFor(() => expect(within(side).getByText('My secret question about order 77')).toBeTruthy());
    const stored = everythingStored();
    expect(stored).not.toMatch(/secret question/);
    expect(stored).not.toMatch(/order 1001/);
    expect(stored).not.toMatch(/conversation-title/);
  });
});

describe('a deleted conversation seen from a tab that still holds its id', () => {
  it('opening it shows 这个会话已删除 and starts a new conversation', async () => {
    sessionStorage.setItem('idp.thread/us-ops/orders/order.review', 'thr_old');
    const { api } = fakeApi({ goneThreads: ['thr_old'], conversations: [conv('thr_other')] });
    const p = props(api, { open: 'thr_old' }); // a tab that holds the id (it came from the inbox, or from before the deletion)
    render(<Conversations {...p} />);
    await waitFor(() => expect(p.notify).toHaveBeenCalledWith('这个会话已删除', 'info'));
    expect(p.notify).not.toHaveBeenCalledWith(expect.stringContaining('读取对话失败'), 'error'); // not a generic failure, and not a silent one
    expect(sessionStorage.getItem('idp.thread/us-ops/orders/order.review')).toBeNull();
    // a new conversation: the composer is ready, and nothing of the old one is open
    expect((screen.getByLabelText('消息') as HTMLTextAreaElement).disabled).toBe(false);
    expect(screen.queryByRole('button', { name: '删除会话' })).toBeNull();
  });

  it('a title that idp-host no longer has takes the stale entry out of the list quietly', async () => {
    const { api } = fakeApi({ goneThreads: ['thr_old'] });
    const p = props(api);
    render(<Conversations {...p} />);
    const side = await screen.findByLabelText('对话列表');
    await within(side).findByText('Another question');
    await waitFor(() => expect(within(side).queryByText('…')).toBeNull());
    expect(within(side).queryByText('（无标题）')).toBeNull();
    expect(p.notify).not.toHaveBeenCalled();
  });

  it('sending into it is answered 410: the same words, the question is kept for a new conversation, nothing fails silently', async () => {
    const { api, calls } = fakeApi({ goneThreads: ['thr_other'], conversations: [conv('thr_other')] });
    // the history reads fine (it was open before the deletion); the send is what is refused
    (api as unknown as { threadMessages: unknown }).threadMessages = async () => [{ id: 'u1', role: 'user', content: 'Another question' }];
    (api as unknown as { threadRuns: unknown }).threadRuns = async () => [{ runId: 'ws_thr_other', status: 'COMPLETED', createdAt: '2026-11-07T01:00:00Z' }];
    const p = props(api);
    render(<Conversations {...p} />);
    fireEvent.click(await screen.findByText('Another question'));
    await waitFor(() => expect(screen.getAllByText('Another question').length).toBe(2)); // the history is open (list and bubble)
    fireEvent.change(screen.getByLabelText('消息'), { target: { value: 'and then?' } });
    fireEvent.click(screen.getByLabelText('发送'));
    await waitFor(() => expect(calls.invoke).toHaveLength(1));
    await waitFor(() => expect(p.notify).toHaveBeenCalledWith('这个会话已删除', 'info'));
    const side = screen.getByLabelText('对话列表');
    expect(within(side).queryByText('Another question')).toBeNull();
    expect((screen.getByLabelText('消息') as HTMLTextAreaElement).value).toBe('and then?'); // typed text is not lost
    // sending again starts a new conversation (once the page has left the failed turn behind)
    await waitFor(() => expect((screen.getByLabelText('发送') as HTMLButtonElement).disabled).toBe(false));
    fireEvent.click(screen.getByLabelText('发送'));
    await waitFor(() => expect(calls.invoke).toHaveLength(2));
    expect(calls.invoke[1][1]).not.toHaveProperty('threadId');
  });
});

describe('the launcher and a deleted conversation', () => {
  it('a 410 on the remembered thread forgets it, says so, and the next message starts a new conversation', async () => {
    sessionStorage.setItem('idp.thread/us-ops/orders/order.review', 'thr_old');
    const invoke = vi.fn()
      .mockRejectedValueOnce(gone())
      .mockResolvedValueOnce({ invocationId: 'inv-2', app: 'orders', action: 'order.review', status: 'succeeded', result: { kind: 'run', id: 'run-2', threadId: 'thr_new' } });
    const workspace = vi.fn(async () => ({ workspace: ws, roles: [], member: true }));
    const notify = vi.fn();
    render(<Launcher api={{ invoke, workspace } as unknown as Api} ws={ws} apps={apps} confirm={async () => true} notify={notify} />);
    await screen.findByText('Ask the order assistant');
    fireEvent.change(screen.getByLabelText('message'), { target: { value: 'hello again' } });
    fireEvent.click(screen.getByText('发起'));
    await waitFor(() => expect(notify).toHaveBeenCalledWith(expect.stringContaining('这个会话已删除'), 'error'));
    expect(sessionStorage.getItem('idp.thread/us-ops/orders/order.review')).toBeNull();
    expect((screen.getByLabelText('message') as HTMLTextAreaElement).value).toBe('hello again');
    fireEvent.click(screen.getByText('发起'));
    await waitFor(() => expect(invoke).toHaveBeenCalledTimes(2));
    expect(invoke.mock.calls[1][1]).not.toHaveProperty('threadId');
  });
});

describe('titles that an earlier version of the shell stored', () => {
  const seed = () => {
    localStorage.setItem('idp.conversation-title/us-ops/thr_old', 'Where is order 1001? my old question');
    localStorage.setItem('idp.conversation-title/other-ws/thr_x', 'another old question');
    localStorage.setItem('idp.conversation-agent/us-ops', 'orders/order.review');
    localStorage.setItem('idp-workspace.theme', 'dark');
  };
  const titleKeys = () => Object.keys(localStorage).filter((k) => k.startsWith('idp.conversation-title/'));

  it('purgeLegacyTitles removes every title key of every workspace and nothing else', () => {
    seed();
    purgeLegacyTitles(localStorage);
    expect(titleKeys()).toEqual([]);
    expect(localStorage.getItem('idp.conversation-agent/us-ops')).toBe('orders/order.review');
    expect(localStorage.getItem('idp-workspace.theme')).toBe('dark');
  });

  it('the conversation page purges them on load', async () => {
    seed();
    const { api } = fakeApi();
    render(<Conversations {...props(api)} />);
    await screen.findByLabelText('对话列表');
    expect(titleKeys()).toEqual([]);
    expect(everythingStored()).not.toMatch(/old question/);
  });
});
