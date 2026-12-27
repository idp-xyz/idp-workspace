import { describe, expect, it } from 'vitest';
import { METHODS } from '@idp-workspace/bridge';
import { BridgeError } from '@idp-workspace/bridge/shell';
import { ApiError } from '../src/api.ts';
import type { Api } from '../src/api.ts';
import { appLimits } from '../src/appLimits.ts';
import { shellHandlers } from '../src/bridgeHandlers.ts';
import type { InstalledApp } from '../src/types.ts';

const ws = { workspaceId: 'w1', name: 'us-ops', displayName: 'US' };
const app: InstalledApp = {
  installation: { installationId: 'i', app: 'orders', version: '1.2.0' }, digest: 'sha256:x', origin: 'https://orders.example',
  manifest: { name: 'orders', version: '1.2.0', title: 'Orders', publisher: 'p', entry: { url: 'https://orders.example/' }, capabilities: ['context.read', 'context.write', 'actions.invoke'],
    actions: [
      { name: 'order.hold', title: 'Hold', input: { type: 'object' }, target: { kind: 'webhook', url: 'https://orders.example/h' } },
      { name: 'approval.approve', title: 'Approve', input: { type: 'object' }, target: { kind: 'eer.decision', decision: 'approve' }, confirm: true },
    ] },
};

function fakeApi() {
  const calls: unknown[][] = [];
  let ctx = { workspaceId: 'w1', subject: 'bob', entities: [{ type: 'order', id: '1001' }], version: 3 };
  const api = {
    context: async () => ctx,
    setContext: async (_ws: string, c: typeof ctx & { app?: string }, version: number) => { calls.push(['setContext', c, version]); ctx = { ...ctx, entities: c.entities, version: version + 1 }; return ctx; },
    invoke: async (_ws: string, call: Record<string, unknown>) => {
      calls.push(['invoke', call]);
      if (call.action === 'order.hold' && (call.input as Record<string, unknown>).orderId === 'x') throw new ApiError(422, 'INVALID_INPUT', '/orderId: does not match pattern');
      return { invocationId: 'inv-1', app: 'orders', action: String(call.action), status: 'succeeded', result: { httpStatus: 200 } };
    },
    inbox: async () => [
      { itemId: 'i1', kind: 'approval', title: 'T', priority: 'high', status: 'open', entities: [], summary: 'secret detail', producer: 'svc', externalRef: 'execution:1/approval' },
      { itemId: 'i2', kind: 'run', title: 'Ask — finished', priority: 'normal', status: 'open', entities: [], summary: 'the answer', producer: 'idp-workspace', externalRef: 'run:r1' },
      { itemId: 'i3', kind: 'run', title: 'Other — finished', priority: 'normal', status: 'open', entities: [], summary: 'not yours', producer: 'idp-workspace', externalRef: 'run:r2' },
    ],
    // the member's invocation records: run r1 was started by this app, r2 by another one
    invocations: async () => [
      { invocationId: 'v1', app: 'orders', action: 'order.ask', target: { kind: 'host.run', agent: 'a' }, status: 'succeeded', result: { id: 'r1' } },
      { invocationId: 'v2', app: 'notes', action: 'notes.ask', target: { kind: 'host.run', agent: 'a' }, status: 'succeeded', result: { id: 'r2' } },
    ],
  } as unknown as Api;
  return { api, calls };
}

describe('shellHandlers', () => {
  it('scopes every call to the workspace and the app; never exposes a token', async () => {
    const { api, calls } = fakeApi();
    const notes: string[] = [];
    const h = shellHandlers(api, ws, app, { notify: (m) => notes.push(m), confirm: async () => true, locale: 'zh-CN', theme: 'light', limits: appLimits() });
    const hello = await h.hello!({});
    expect(JSON.stringify(hello)).not.toMatch(/token|Bearer/i);
    expect(hello).toMatchObject({ workspace: { name: 'us-ops' }, app: 'orders' });
    expect(await h.getContext!()).toEqual({ entities: [{ type: 'order', id: '1001' }], thread: undefined, itemId: undefined, version: 3 });
    expect(await h.setContext!({ entities: [{ type: 'order', id: '1002' }] })).toEqual({ entities: [{ type: 'order', id: '1002' }], version: 4 });
    expect(calls[0]).toEqual(['setContext', expect.objectContaining({ app: 'orders', entities: [{ type: 'order', id: '1002' }] }), 3]);
    await expect(h.setContext!({ entities: 'order:1' })).rejects.toBeInstanceOf(BridgeError);
    expect(await h.invokeAction!({ action: 'order.hold', input: { orderId: '1001' } })).toEqual({ invocationId: 'inv-1', status: 'succeeded', result: { httpStatus: 200 } });
    expect(calls.at(-1)).toEqual(['invoke', { app: 'orders', action: 'order.hold', input: { orderId: '1001' } }]);
    await h.invokeAction!({ action: 'order.hold', input: { orderId: '1001' }, threadId: 'thr_chat_1' }); // an app that keeps a conversation names its thread
    expect(calls.at(-1)).toEqual(['invoke', { app: 'orders', action: 'order.hold', input: { orderId: '1001' }, threadId: 'thr_chat_1' }]);
    await expect(h.invokeAction!({ action: 'order.hold', input: { orderId: 'x' } })).rejects.toMatchObject({ code: 'INVALID_INPUT' });
    await expect(h.invokeAction!({ action: 'order.delete' })).rejects.toMatchObject({ code: 'ACTION_NOT_FOUND' });
    const list = await h.listInbox!({}) as Array<Record<string, unknown>>;
    expect(list[0]).not.toHaveProperty('summary');
    h.notify!({ message: 'saved', level: 'success' });
    expect(notes).toEqual(['Orders: saved']);
  });

  it('shows an app the outcome of the runs it started for the member, and of no other item (D20)', async () => {
    const { api } = fakeApi();
    const h = shellHandlers(api, ws, app, { notify: () => {}, confirm: async () => true, locale: 'en', theme: 'light', limits: appLimits() });
    const list = await h.listInbox!({}) as Array<Record<string, unknown>>;
    expect(list.map((i) => i.itemId)).toEqual(['i1', 'i2', 'i3']);
    expect(list[0]).not.toHaveProperty('summary');
    expect(list[1]).toMatchObject({ externalRef: 'run:r1', summary: 'the answer' });
    expect(list[2]).not.toHaveProperty('summary');
    expect(list[2]).not.toHaveProperty('externalRef');
  });

  it('tells an app what went wrong without an address of the platform (D80)', async () => {
    const { api } = fakeApi();
    const fails = async () => { throw new ApiError(502, 'TARGET_UNAVAILABLE', 'Get "http://idp-host:8450/v1/runs": dial tcp 10.0.3.4:8450: refused\n  twice'); };
    Object.assign(api, { invoke: fails, context: fails, inbox: fails, appToken: fails });
    const h = shellHandlers(api, ws, app, { notify: () => {}, confirm: async () => true, locale: 'en', theme: 'light', limits: appLimits() });
    const said = { code: 'TARGET_UNAVAILABLE', message: 'Get "目标系统": dial tcp 目标系统: refused\n  twice' };
    await expect(h.invokeAction!({ action: 'order.hold', input: {} })).rejects.toMatchObject(said);
    await expect(h.getContext!()).rejects.toMatchObject(said);
    await expect(h.setContext!({ entities: [] })).rejects.toMatchObject(said);
    await expect(h.listInbox!({})).rejects.toMatchObject(said);
    await expect(h.identityToken!({})).rejects.toMatchObject(said);
    await expect(h.invokeAction!({ action: 'order.hold', input: {} })).rejects.toBeInstanceOf(BridgeError);
  });

  it('shows an app its failed runs without an address, and its answers as they are (D80)', async () => {
    const { api } = fakeApi();
    const answer = 'See http://port.example/t\n\n- one\n- two';
    const failed = 'Files delivered: a.docx\n\nTOOL_ERROR Post "http://idp-mcp.internal:8250/mcp": dial tcp 10.0.3.4:8250: refused';
    const item = (id: string, state: string, summary: string) => ({ itemId: id, kind: 'run', title: `Ask — ${state}`, priority: 'normal', status: 'open', entities: [], summary, producer: 'idp-workspace', externalRef: `run:${id}` });
    Object.assign(api, {
      inbox: async () => [item('r1', 'finished', answer), item('r2', 'failed', failed), item('r3', 'result unavailable', 'read http://idp-host:8450/v1/runs/r3: EOF'), item('r4', 'failed', '')],
      invocations: async () => ['r1', 'r2', 'r3', 'r4'].map((id) => ({ invocationId: id, app: 'orders', action: 'order.ask', target: { kind: 'host.run' }, status: 'succeeded', result: { id } })),
    });
    const h = shellHandlers(api, ws, app, { notify: () => {}, confirm: async () => true, locale: 'en', theme: 'light', limits: appLimits() });
    const list = await h.listInbox!({}) as Array<Record<string, unknown>>;
    expect(list.map((i) => i.summary)).toEqual([answer, 'Files delivered: a.docx\n\nTOOL_ERROR Post "目标系统": dial tcp 目标系统: refused', 'read 目标系统 EOF', '']);
  });

  it('asks the member before a confirm action; a decline never reaches the API', async () => {
    const { api, calls } = fakeApi();
    let asked = '';
    const h = shellHandlers(api, ws, app, { notify: () => {}, confirm: async (q) => { asked = q; return false; }, locale: 'en', theme: 'light', limits: appLimits() });
    await expect(h.invokeAction!({ action: 'approval.approve', input: {}, itemId: 'i1' })).rejects.toMatchObject({ code: 'DECLINED' });
    expect(asked).toContain('Approve');
    expect(calls).toHaveLength(0);
  });

  // D125: what a run waits for is the member's. A name more here is a way for an app to answer, to confirm or to speak in their place
  it('has nothing by which an app could answer a question, decide a call or speak to a run', () => {
    expect(Object.keys(METHODS)).toEqual(['bridge.hello', 'context.get', 'context.set', 'actions.invoke', 'inbox.list', 'ui.notify', 'identity.token']);
    const h = shellHandlers(fakeApi().api, ws, app, { notify: () => {}, confirm: async () => true, locale: 'en', theme: 'light', limits: appLimits() });
    expect(Object.keys(h)).toEqual(['hello', 'getContext', 'setContext', 'invokeAction', 'listInbox', 'identityToken', 'notify']);
  });
});
