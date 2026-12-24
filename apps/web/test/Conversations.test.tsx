import { describe, expect, it, vi } from 'vitest';
import { render, screen, fireEvent, waitFor, within } from '@testing-library/react';
import { Conversations, chatAgents, fileField } from '../src/Conversations.tsx';
import { ApiError } from '../src/api.ts';
import type { Api } from '../src/api.ts';
import type { AGUIEvent } from '../src/agent/events.ts';
import type { Conversation, InstalledApp } from '../src/types.ts';

const ws = { workspaceId: 'w1', name: 'us-ops', displayName: 'US' };
const message = { type: 'object', required: ['message'], properties: { message: { type: 'string' } }, additionalProperties: false };
const apps: InstalledApp[] = [
  { installation: { installationId: 'x', app: 'orders', version: '1.0.0' }, digest: 'd', manifest: { name: 'orders', version: '1.0.0', title: 'Orders', publisher: 'p', capabilities: [], actions: [
    { name: 'order.review', title: 'Ask the order assistant', target: { kind: 'host.run', agent: 'order-assistant' }, input: message },
    { name: 'order.refund', title: 'Refund', target: { kind: 'webhook', url: 'https://x/y' }, input: { type: 'object' } },
    { name: 'order.batch', title: 'Batch', target: { kind: 'host.run', agent: 'batch' }, input: { type: 'object', required: ['orderIds'], properties: { orderIds: { type: 'array' } } } },
  ] } },
  { installation: { installationId: 'y', app: 'coder', version: '1.0.0' }, digest: 'd', manifest: { name: 'coder', version: '1.0.0', title: 'Coder', publisher: 'p', capabilities: [], actions: [
    { name: 'code.run', title: 'Run code', target: { kind: 'host.run', agent: 'sandbox-assistant' }, input: message, roles: ['dev'] },
  ] } },
];

type Script = { events: AGUIEvent[]; last: string };

function fakeApi(opts: { conversations?: Conversation[]; scripts?: Script[]; oldRun?: Record<string, unknown> } = {}) {
  const calls: Record<string, unknown[][]> = { invoke: [], runEvents: [], decide: [], cancelRun: [] };
  const scripts = [...(opts.scripts ?? [])];
  let runs = 0;
  let decided = () => {};
  let decision: Promise<void> = Promise.resolve();
  const started: Conversation[] = []; // what the workspace lists once an invocation is recorded
  const api = {
    workspace: async () => ({ workspace: ws, roles: ['approver'], member: true }),
    conversations: async () => [...started, ...(opts.conversations ?? [])],
    conversationDeletions: async () => [],
    threadMessages: async (_w: string, t: string) => (t === 'thr_old'
      ? [{ id: 'u1', role: 'user', content: 'Where is order 1001?' }, { id: 'a1', role: 'assistant', content: 'Order 1001 waits for customs.' }]
      : [{ id: 'u1', role: 'user', content: 'first question' }]),
    threadRuns: async () => [{ runId: 'ws_old', status: 'COMPLETED', createdAt: '2026-11-07T01:00:00Z', ...(opts.oldRun ?? {}) }],
    invoke: async (w: string, call: Record<string, unknown>) => {
      calls.invoke.push([w, call]);
      runs++;
      const now = new Date().toISOString();
      const c = started.find((x) => x.threadId === 'thr_1');
      if (c) { c.runs++; c.lastAt = now; c.lastRunId = `ws_${runs}`; } else started.push({ threadId: 'thr_1', app: String(call.app), action: String(call.action), agent: 'order-assistant', runs: 1, firstAt: now, lastAt: now, lastRunId: `ws_${runs}` });
      return { invocationId: `inv-${runs}`, app: call.app, action: call.action, status: 'succeeded', result: { system: 'host', kind: 'run', id: `ws_${runs}`, threadId: 'thr_1' } };
    },
    runEvents: async (w: string, runId: string, after: string, onEvent: (ev: AGUIEvent, id: string) => void) => {
      calls.runEvents.push([runId, after]);
      const s = scripts.shift() ?? { events: [{ type: 'RUN_FINISHED' }], last: '1' };
      await decision; // after an interruption idp-host's stream stays open and says nothing until the member has decided
      s.events.forEach((ev, i) => onEvent(ev, String(Number(after || 0) + i + 1)));
      if ((s.events.at(-1)?.outcome as { type?: string } | undefined)?.type === 'interrupt') decision = new Promise((r) => { decided = r; });
      return s.last;
    },
    decide: async (w: string, runId: string, call: string, decision: string) => { calls.decide.push([runId, call, decision]); decided(); return { toolCallId: call, state: 'CONFIRMED' }; },
    cancelRun: async (w: string, runId: string) => { calls.cancelRun.push([runId]); return { runId, cancelRequested: true }; },
  } as unknown as Api;
  return { api, calls };
}

const props = (api: Api) => ({ api, ws, apps, notify: vi.fn(), confirm: async () => true });

describe('chatAgents', () => {
  it('offers the host.run actions that take a message, as the member\'s roles allow', () => {
    expect(chatAgents(apps, null).map((a) => a.key)).toEqual(['orders/order.review', 'coder/code.run']);
    expect(chatAgents(apps, ['approver']).map((a) => a.key)).toEqual(['orders/order.review']);
    expect(chatAgents(apps, ['dev']).map((a) => a.title)).toEqual(['Orders · Ask the order assistant', 'Coder · Run code']);
  });
});

describe('Conversations', () => {
  it('sends a question, shows the run as it streams - context, words, a tool call - and continues the thread', async () => {
    const { api, calls } = fakeApi({ scripts: [{ events: [
      { type: 'RUN_STARTED' },
      { type: 'CUSTOM', name: 'idp.host/context.resolved', value: { packageId: 'pkg', items: 2 } },
      { type: 'TEXT_MESSAGE_START', messageId: 'm1' }, { type: 'TEXT_MESSAGE_CONTENT', messageId: 'm1', delta: 'Checking ' }, { type: 'TEXT_MESSAGE_CONTENT', messageId: 'm1', delta: '**now**.' }, { type: 'TEXT_MESSAGE_END', messageId: 'm1' },
      { type: 'TOOL_CALL_START', toolCallId: 'c1', toolCallName: 'sandbox__sandbox_run' }, { type: 'TOOL_CALL_ARGS', toolCallId: 'c1', delta: '{"code":"print(1)"}' }, { type: 'TOOL_CALL_END', toolCallId: 'c1' },
      { type: 'TOOL_CALL_RESULT', toolCallId: 'c1', content: '1' },
      { type: 'RUN_FINISHED', outcome: { type: 'success' } },
    ], last: '11' }, { events: [{ type: 'TEXT_MESSAGE_START', messageId: 'm2' }, { type: 'TEXT_MESSAGE_CONTENT', messageId: 'm2', delta: 'Second answer.' }, { type: 'RUN_FINISHED' }], last: '3' }] });
    render(<Conversations {...props(api)} />);
    expect(await screen.findByText('还没有对话')).toBeTruthy();
    expect((screen.getByLabelText('智能体') as HTMLSelectElement).value).toBe('orders/order.review');
    const box = screen.getByLabelText('消息');
    fireEvent.change(box, { target: { value: 'Is order 1001 late?' } });
    fireEvent.keyDown(box, { key: 'Enter' });
    await waitFor(() => expect(calls.invoke).toHaveLength(1));
    expect(calls.invoke[0][1]).toEqual({ app: 'orders', action: 'order.review', input: { message: 'Is order 1001 late?' } });
    expect(screen.getByText('Is order 1001 late?', { selector: '.bubble' })).toBeTruthy(); // the question, at once
    await waitFor(() => expect(screen.getByText('now').tagName).toBe('STRONG')); // the answer, rendered as Markdown
    expect(screen.getByText('依据了 2 条企业知识')).toBeTruthy();
    expect(screen.getByText('sandbox · sandbox_run')).toBeTruthy();
    expect(screen.getByText('完成')).toBeTruthy();
    expect(calls.runEvents).toEqual([['ws_1', '']]);
    // the conversation is now in the list, titled by its first question
    const list = screen.getByLabelText('对话列表');
    expect(within(list).getByText('Is order 1001 late?')).toBeTruthy();
    // the next question continues the same idp-host thread
    fireEvent.change(box, { target: { value: 'And 1002?' } });
    fireEvent.click(screen.getByLabelText('发送'));
    await waitFor(() => expect(calls.invoke).toHaveLength(2));
    expect(calls.invoke[1][1]).toMatchObject({ threadId: 'thr_1', input: { message: 'And 1002?' } });
    await screen.findByText('Second answer.');
  });

  it('stops at a tool call that needs the member, forwards their decision and reads on from the last event', async () => {
    const expires = new Date(Date.now() + 10 * 60_000).toISOString();
    const { api, calls } = fakeApi({ scripts: [
      { events: [
        { type: 'RUN_STARTED' },
        { type: 'TOOL_CALL_START', toolCallId: 'c7', toolCallName: 'sandbox__sandbox_run' }, { type: 'TOOL_CALL_ARGS', toolCallId: 'c7', delta: '{"code":"import os"}' }, { type: 'TOOL_CALL_END', toolCallId: 'c7' },
        { type: 'CUSTOM', name: 'idp.host/confirmation.required', value: { toolCallId: 'c7', tool: 'sandbox__sandbox_run', arguments: { code: 'import os' }, expiresAt: expires } },
        { type: 'RUN_FINISHED', outcome: { type: 'interrupt', interrupts: [{ type: 'confirmation', toolCallId: 'c7', tool: 'sandbox__sandbox_run', expiresAt: expires }] } },
      ], last: '6' },
      { events: [
        { type: 'CUSTOM', name: 'idp.host/confirmation.decided', value: { toolCallId: 'c7', decision: 'confirm', state: 'CONFIRMED' } },
        { type: 'RUN_STARTED' }, { type: 'TOOL_CALL_RESULT', toolCallId: 'c7', content: 'ok' },
        { type: 'TEXT_MESSAGE_START', messageId: 'm' }, { type: 'TEXT_MESSAGE_CONTENT', messageId: 'm', delta: 'Imported.' }, { type: 'RUN_FINISHED', outcome: { type: 'success' } },
      ], last: '12' },
    ] });
    render(<Conversations {...props(api)} />);
    await screen.findByText('还没有对话');
    fireEvent.change(screen.getByLabelText('消息'), { target: { value: 'import os please' } });
    fireEvent.click(screen.getByLabelText('发送'));
    const allow = await screen.findByText('允许');
    expect(screen.getByText('等待确认')).toBeTruthy();
    expect(screen.getByText(/过期视为拒绝/)).toBeTruthy();
    expect(screen.getByText('等待你的决定')).toBeTruthy();
    expect(screen.queryByLabelText('发送')).toBeNull(); // one run at a time in a conversation: what is typed now is said to this one (D121)
    expect((screen.getByLabelText('插话') as HTMLButtonElement).disabled).toBe(true); // nothing typed
    fireEvent.click(allow);
    await waitFor(() => expect(calls.decide).toEqual([['ws_1', 'c7', 'confirm']]));
    await screen.findByText('Imported.');
    expect(calls.runEvents).toEqual([['ws_1', ''], ['ws_1', '6']]); // resumed after the interruption, not from the start
    expect(screen.getByText('完成')).toBeTruthy();
    expect((screen.getByLabelText('发送') as HTMLButtonElement).disabled).toBe(true); // nothing typed yet
  });

  it('opens an earlier conversation from the list and shows its history', async () => {
    const { api, calls } = fakeApi({ conversations: [{ threadId: 'thr_old', app: 'orders', action: 'order.review', agent: 'order-assistant', runs: 1, firstAt: '2026-11-07T01:00:00Z', lastAt: '2026-11-07T01:00:00Z', lastRunId: 'ws_old' }] });
    render(<Conversations {...props(api)} />);
    const item = await screen.findByText('Where is order 1001?'); // the title, from the first message
    fireEvent.click(item);
    await screen.findByText('Order 1001 waits for customs.');
    expect(screen.getAllByText('Where is order 1001?').length).toBe(2); // in the list and as the question
    expect(calls.runEvents).toEqual([]); // a finished run is not followed
    fireEvent.click(screen.getByRole('button', { name: '＋ 新对话' }));
    await waitFor(() => expect(screen.queryByText('Order 1001 waits for customs.')).toBeNull());
  });

  it('sends to the agent the open conversation belongs to, not to whatever the picker shows', async () => {
    // a conversation of coder/code.run while the picker's remembered choice is orders/order.review: idp-host would
    // refuse a run in another agent's thread (409 CONFLICT), so the message must go to the conversation's agent
    localStorage.setItem('idp.conversation-agent/us-ops', 'orders/order.review');
    const { api, calls } = fakeApi({ conversations: [{ threadId: 'thr_old', app: 'coder', action: 'code.run', agent: 'sandbox-assistant', runs: 1, firstAt: '2026-11-07T01:00:00Z', lastAt: '2026-11-07T01:00:00Z', lastRunId: 'ws_old' }] });
    (api as unknown as { workspace: unknown }).workspace = async () => ({ workspace: ws, roles: ['approver', 'dev'], member: true }); // both agents offered
    render(<Conversations {...props(api)} />);
    fireEvent.click(await screen.findByText('Where is order 1001?'));
    await screen.findByText('Order 1001 waits for customs.');
    expect((screen.getByLabelText('智能体') as HTMLSelectElement).value).toBe('coder/code.run'); // the picker follows the conversation
    fireEvent.change(screen.getByLabelText('消息'), { target: { value: 'and now?' } });
    fireEvent.click(screen.getByLabelText('发送'));
    await waitFor(() => expect(calls.invoke).toHaveLength(1));
    expect(calls.invoke[0][1]).toMatchObject({ app: 'coder', action: 'code.run', threadId: 'thr_old' });
    localStorage.clear();
  });

  it('refuses to continue a conversation whose agent is no longer offered', async () => {
    const { api, calls } = fakeApi({ conversations: [{ threadId: 'thr_old', app: 'gone', action: 'ask', agent: 'retired', runs: 1, firstAt: '2026-11-07T01:00:00Z', lastAt: '2026-11-07T01:00:00Z', lastRunId: 'ws_old' }] });
    render(<Conversations {...props(api)} />);
    fireEvent.click(await screen.findByText('Where is order 1001?'));
    expect(await screen.findByRole('alert')).toHaveProperty('textContent', expect.stringContaining('已不在本工作空间提供'));
    expect((screen.getByLabelText('消息') as HTMLTextAreaElement).disabled).toBe(true);
    expect((screen.getByLabelText('发送') as HTMLButtonElement).disabled).toBe(true);
    expect(calls.invoke).toHaveLength(0);
  });

  it('tells a refused invocation in the member\'s words and offers a retry', async () => {
    const { api, calls } = fakeApi();
    (api as unknown as { invoke: unknown }).invoke = async () => { throw Object.assign(new Error('http://idp-host:8450 answered 403 FORBIDDEN'), { code: 'TARGET_REJECTED' }); };
    render(<Conversations {...props(api)} />);
    await screen.findByText('还没有对话');
    fireEvent.change(screen.getByLabelText('消息'), { target: { value: 'hi' } });
    fireEvent.click(screen.getByLabelText('发送'));
    await screen.findByText('重试');
    expect(screen.queryByText(/idp-host:8450/)).toBeNull();
    expect(calls.runEvents).toEqual([]);
  });
});

describe('a message in a conversation whose run goes on (D90)', () => {
  it('is said to have to wait, not to be another agent\'s', async () => {
    const { api } = fakeApi();
    (api as unknown as { invoke: unknown }).invoke = async () => { throw new ApiError(409, 'TARGET_REJECTED', 'idp-host answered 409 CONFLICT: a run is still in progress on this thread'); };
    render(<Conversations {...props(api)} />);
    await screen.findByText('还没有对话');
    fireEvent.change(screen.getByLabelText('消息'), { target: { value: 'hi' } });
    fireEvent.click(screen.getByLabelText('发送'));
    await screen.findByText(/这条对话里上一次运行还没有结束，请等它结束或先停止它/);
    expect(screen.queryByText(/另一个智能体/)).toBeNull();
  });
});

describe('a quota of the target (D81)', () => {
  it('is told in the conversation as in the launcher', async () => {
    const { api } = fakeApi();
    (api as unknown as { invoke: unknown }).invoke = async () => { throw new ApiError(409, 'TARGET_REJECTED', 'idp-host answered 429 QUOTA_EXCEEDED'); };
    render(<Conversations {...props(api)} />);
    await screen.findByText('还没有对话');
    fireEvent.change(screen.getByLabelText('消息'), { target: { value: 'hi' } });
    fireEvent.click(screen.getByLabelText('发送'));
    await screen.findByText(/现在任务太多，或今天的用量已经用完，请稍后再试/);
  });
});

describe('sources in a conversation (D34)', () => {
  const conv: Conversation = { threadId: 'thr_old', app: 'orders', action: 'order.review', agent: 'order-assistant', runs: 1, firstAt: '2026-11-07T01:00:00Z', lastAt: '2026-11-07T01:00:00Z', lastRunId: 'ws_old' };
  it('shows the run\'s sources under the answer the moment the event comes, with the marks in the answer', async () => {
    const { api } = fakeApi({ scripts: [{ events: [
      { type: 'RUN_STARTED' },
      { type: 'TEXT_MESSAGE_START', messageId: 'm1' }, { type: 'TEXT_MESSAGE_CONTENT', messageId: 'm1', delta: 'Two days [1], the policy says so [2], array[3], made up [8].' }, { type: 'TEXT_MESSAGE_END', messageId: 'm1' },
      { type: 'CUSTOM', name: 'idp.host/run.sources', value: { sources: [{ n: 1, title: 'Customs times', url: 'https://port.example/t', cited: true }], knowledgeSources: [{ n: 2, title: 'Refund policy', documentId: 'd1', where: 'Ch 2', cited: true }], unverifiedCitations: [8], unlistedCitations: [] } },
      { type: 'RUN_FINISHED' },
    ], last: '6' }] });
    render(<Conversations {...props(api)} />);
    fireEvent.change(await screen.findByLabelText('消息'), { target: { value: 'How long?' } });
    fireEvent.click(screen.getByLabelText('发送'));
    const list = await screen.findByLabelText('来源');
    expect(within(list).getByText('Customs times')).toBeTruthy();
    expect(within(list).getByText('Refund policy')).toBeTruthy();
    expect(within(list).getByText(/回答引用了 \[8\]/)).toBeTruthy();
    const mark = screen.getByRole('link', { name: /\[1\] Customs times/ });
    expect(mark.getAttribute('href')).toBe(`#${list.querySelector('li')!.id}`);
    expect(screen.getByRole('link', { name: /\[2\] Refund policy/ })).toBeTruthy();
    expect(document.querySelector('.md')!.textContent).toContain('array[3]');
    expect(document.querySelector('[data-cite="3"]')).toBeNull();
    expect(document.querySelector('[data-cite="8"]')!.getAttribute('data-status')).toBe('unverified');
  });
  it('restores them when the history of a thread is rebuilt, from the run\'s representation', async () => {
    const { api } = fakeApi({ conversations: [conv], oldRun: { sources: [{ n: 1, title: 'Old source', url: 'https://old.example/', cited: true }], unlistedCitations: [5] } });
    render(<Conversations {...props(api)} />);
    fireEvent.click(await screen.findByText('Where is order 1001?'));
    await screen.findByText('Order 1001 waits for customs.');
    const list = await screen.findByLabelText('来源');
    expect(within(list).getByText('Old source')).toBeTruthy();
    expect(within(list).getByText(/回答引用了 \[5\]/)).toBeTruthy();
  });
  it('shows nothing for a run without sources', async () => {
    const { api } = fakeApi({ conversations: [conv] });
    render(<Conversations {...props(api)} />);
    fireEvent.click(await screen.findByText('Where is order 1001?'));
    await screen.findByText('Order 1001 waits for customs.');
    expect(screen.queryByLabelText('来源')).toBeNull();
  });
});

describe('files in a conversation (D23)', () => {
  const office: InstalledApp = { installation: { installationId: 'o', app: 'office', version: '1.0.0' }, digest: 'd', manifest: { name: 'office', version: '1.0.0', title: 'Office', publisher: 'p', capabilities: [], actions: [
    { name: 'office.run', title: 'Office assistant', target: { kind: 'host.run', agent: 'office-assistant' },
      input: { type: 'object', required: ['message'], properties: { message: { type: 'string' }, files: { type: 'array', items: { type: 'string', format: 'idp-file' } } } } },
  ] } };

  const unopenable = { type: 'CUSTOM', name: 'idp.host/attachments.unopenable', value: { refs: ['attachment:1', 'attachment:2'], count: 2 } };

  it('shows a calm notice with the names of the files the run could not open, as text', async () => {
    const hostile = '<img src=x onerror=alert(1)>.pdf';
    const { api, calls } = fakeApi({ scripts: [{ events: [{ type: 'RUN_STARTED' }, unopenable, { type: 'RUN_FINISHED' }], last: '3' }] });
    let n = 0;
    Object.assign(api, {
      uploadFile: async (_w: string, _b: Blob, name: string) => ({ id: `f-${++n}`, workspace: 'us-ops', name, mediaType: 'x', size: 1, sha256: 'a', source: 'upload', sensitivity: 'internal', createdAt: '', expiresAt: '' }),
      files: async () => [],
    });
    render(<Conversations api={api} ws={ws} apps={[office]} notify={vi.fn()} confirm={async () => true} />);
    const picker = await screen.findByLabelText('选择文件');
    fireEvent.change(picker, { target: { files: [new File(['x'], hostile), new File(['y'], '合同.docx')] } });
    expect(await screen.findByLabelText('移除 合同.docx')).toBeTruthy();
    fireEvent.change(screen.getByLabelText('消息'), { target: { value: '看看' } });
    fireEvent.click(screen.getByLabelText('发送'));
    await waitFor(() => expect(calls.invoke.length).toBe(1));
    const text = `这个助手打不开下面这些附件：${hostile}、合同.docx。可以换一个能处理文件的助手再试。`;
    const note = await screen.findByText(text); // text, not markup: the name is in the string
    expect(note.className).toContain('notice');
    expect(note.querySelector('img')).toBeNull();
  });

  it('brings the files and the notice of a past question back after a reload, from the run\'s record', async () => {
    const hostile = '<img src=x onerror=alert(1)>.pdf';
    const { api, calls } = fakeApi({ conversations: [{ threadId: 'thr_old', app: 'office', action: 'office.run', agent: 'office-assistant', runs: 1, firstAt: '2026-11-07T01:00:00Z', lastAt: '2026-11-07T01:00:00Z', lastRunId: 'ws_old' }],
      oldRun: { attachments: [{ position: 1, name: hostile, mediaType: 'application/pdf' }, { position: 2, name: '合同.docx', mediaType: 'x' }], unopenable: [1, 2] } });
    Object.assign(api, { files: async () => [] });
    const { container } = render(<Conversations api={api} ws={ws} apps={[office]} notify={vi.fn()} confirm={async () => true} />);
    fireEvent.click(await screen.findByText('Where is order 1001?'));
    const text = `这个助手打不开下面这些附件：${hostile}、合同.docx。可以换一个能处理文件的助手再试。`;
    const note = await screen.findByText(text);
    expect(note.querySelector('img')).toBeNull();
    expect(container.querySelector('img')).toBeNull();
    // the question shows its files again
    expect(screen.getAllByText(`📎 ${hostile}`)).toHaveLength(1);
    expect(screen.getByText('📎 合同.docx')).toBeTruthy();
    expect(calls.runEvents).toEqual([]); // nothing but the record is read
  });

  it('shows no notice for a past run that had no unopenable attachments', async () => {
    const { api } = fakeApi({ conversations: [{ threadId: 'thr_old', app: 'office', action: 'office.run', agent: 'office-assistant', runs: 1, firstAt: '2026-11-07T01:00:00Z', lastAt: '2026-11-07T01:00:00Z', lastRunId: 'ws_old' }],
      oldRun: { attachments: [{ position: 1, name: 'a.docx', mediaType: 'x' }], unopenable: [] } });
    Object.assign(api, { files: async () => [] });
    render(<Conversations api={api} ws={ws} apps={[office]} notify={vi.fn()} confirm={async () => true} />);
    fireEvent.click(await screen.findByText('Where is order 1001?'));
    expect(await screen.findByText('📎 a.docx')).toBeTruthy();
    expect(screen.queryByText(/打不开下面这些附件/)).toBeNull();
  });

  it('numbers the files right when a conversation is opened while its run goes on and one file was withheld', async () => {
    const conv = { threadId: 'thr_old', app: 'office', action: 'office.run', agent: 'office-assistant', runs: 1, firstAt: '2026-11-07T01:00:00Z', lastAt: '2026-11-07T01:00:00Z', lastRunId: 'ws_old' };
    // sent: a, b (withheld by idp-host), c; idp-host's attachment:2 is c
    const { api } = fakeApi({ conversations: [conv], oldRun: { status: 'RUNNING', attachments: [{ position: 1, name: 'a.pdf', mediaType: 'x' }, { position: 2, name: 'b.pdf', mediaType: 'x', withheld: true }, { position: 3, name: 'c.pdf', mediaType: 'x' }], unopenable: [] },
      scripts: [{ events: [{ type: 'RUN_STARTED' }, { type: 'CUSTOM', name: 'idp.host/attachment.withheld', value: { ref: 'f-2' } },
        { type: 'CUSTOM', name: 'idp.host/attachments.unopenable', value: { refs: ['attachment:2'], count: 1 } }, { type: 'RUN_FINISHED' }], last: '4' }] });
    Object.assign(api, { files: async () => [] });
    render(<Conversations api={api} ws={ws} apps={[office]} notify={vi.fn()} confirm={async () => true} />);
    fireEvent.click(await screen.findByText('Where is order 1001?'));
    expect(await screen.findByText('这个助手打不开下面这些附件：c.pdf。可以换一个能处理文件的助手再试。')).toBeTruthy();
    expect(screen.queryByText(/b\.pdf。/)).toBeNull();
  });

  it('says 附件 N after a reload for a number that was none of the files', async () => {
    const conv = { threadId: 'thr_old', app: 'office', action: 'office.run', agent: 'office-assistant', runs: 1, firstAt: '2026-11-07T01:00:00Z', lastAt: '2026-11-07T01:00:00Z', lastRunId: 'ws_old' };
    const { api } = fakeApi({ conversations: [conv], oldRun: { attachments: [{ position: 1, name: 'a.pdf', mediaType: 'x' }], unopenable: [1, 2] } });
    Object.assign(api, { files: async () => [] });
    render(<Conversations api={api} ws={ws} apps={[office]} notify={vi.fn()} confirm={async () => true} />);
    fireEvent.click(await screen.findByText('Where is order 1001?'));
    expect(await screen.findByText('这个助手打不开下面这些附件：a.pdf、附件 2。可以换一个能处理文件的助手再试。')).toBeTruthy();
  });

  it('finds the field that takes files', () => {
    expect(fileField(office.manifest.actions[0].input)).toEqual({ field: 'files', multi: true });
    expect(fileField({ type: 'object', properties: { doc: { type: 'string', format: 'idp-file' } } })).toEqual({ field: 'doc', multi: false });
    expect(fileField(message)).toBeUndefined();
  });

  it('attaches an uploaded file to the question and offers what the run delivered for download', async () => {
    const { api, calls } = fakeApi({ scripts: [{ events: [
      { type: 'RUN_STARTED' },
      { type: 'CUSTOM', name: 'idp.host/file.delivered', value: { toolCallId: 'c4', ref: 'f-out', name: '报价单-修订.docx', size: 2048 } },
      { type: 'TEXT_MESSAGE_START', messageId: 'm1' }, { type: 'TEXT_MESSAGE_CONTENT', messageId: 'm1', delta: '改好了。' }, { type: 'TEXT_MESSAGE_END', messageId: 'm1' },
      { type: 'RUN_FINISHED' },
    ], last: '6' }] });
    const uploads: string[] = [];
    const fetched: string[] = [];
    Object.assign(api, {
      uploadFile: async (_w: string, _b: Blob, name: string) => { uploads.push(name); return { id: 'f-in', workspace: 'us-ops', name, mediaType: 'x', size: 4096, sha256: 'a', source: 'upload', sensitivity: 'internal', createdAt: '', expiresAt: '' }; },
      fileContent: async (_w: string, id: string) => { fetched.push(id); return new Blob(['x']); },
      files: async () => [],
    });
    const created = vi.fn(() => 'blob:x');
    Object.assign(URL, { createObjectURL: created, revokeObjectURL: vi.fn() });
    const clicked = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {});
    render(<Conversations api={api} ws={ws} apps={[office]} notify={vi.fn()} confirm={async () => true} />);
    const picker = await screen.findByLabelText('选择文件');
    fireEvent.change(picker, { target: { files: [new File(['PK'], '报价单.docx')] } });
    expect(await screen.findByLabelText('移除 报价单.docx')).toBeTruthy();
    fireEvent.change(screen.getByLabelText('消息'), { target: { value: '改成第二版' } });
    fireEvent.click(screen.getByLabelText('发送'));
    await waitFor(() => expect(calls.invoke.length).toBe(1));
    expect(uploads).toEqual(['报价单.docx']);
    expect((calls.invoke[0][1] as { input: unknown }).input).toEqual({ message: '改成第二版', files: ['f-in'] });
    expect(await screen.findByText(/📄 报价单-修订.docx/)).toBeTruthy();
    fireEvent.click(screen.getByText('下载'));
    await waitFor(() => expect(fetched).toEqual(['f-out']));
    expect(created).toHaveBeenCalled();
    expect(clicked).toHaveBeenCalled();
    clicked.mockRestore();
    expect(screen.queryByLabelText('移除 报价单.docx')).toBeNull(); // the attachment went with the question
  });
});
