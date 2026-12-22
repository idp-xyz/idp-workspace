import { describe, expect, it, vi } from 'vitest';
import { render, screen, fireEvent, waitFor, within } from '@testing-library/react';
import { Launcher, buildInput, fieldsOf, launchable } from '../src/Launcher.tsx';
import { ApiError } from '../src/api.ts';
import type { Api } from '../src/api.ts';
import type { InstalledApp } from '../src/types.ts';

const ws = { workspaceId: 'w1', name: 'us-ops', displayName: 'US' };
const orders: InstalledApp = { installation: { installationId: 'x', app: 'orders', version: '1.0.0' }, digest: 'd',
  manifest: { name: 'orders', version: '1.0.0', title: 'Orders', publisher: 'p', capabilities: [], actions: [
    { name: 'order.review', title: 'Ask the order assistant', target: { kind: 'host.run', agent: 'order-assistant' },
      input: { type: 'object', required: ['message'], properties: { message: { type: 'string' } }, additionalProperties: false } },
    { name: 'approval.approve', title: 'Approve', target: { kind: 'eer.decision', decision: 'approve' }, input: { type: 'object' } },
    { name: 'order.refund', title: 'Refund', target: { kind: 'webhook', url: 'https://orders.example/r' }, roles: ['finance'], input: { type: 'object' } },
  ] } };

describe('fieldsOf / buildInput', () => {
  it('turns an input schema into fields, and the form values back into input', () => {
    const fields = fieldsOf({ type: 'object', required: ['message', 'count'], properties: {
      message: { type: 'string' }, orderId: { type: 'string', title: 'Order' }, count: { type: 'integer' },
      urgent: { type: 'boolean' }, tier: { type: 'string', enum: ['T1', 'T2'] }, extra: { type: 'object' } } });
    expect(fields.map((f) => [f.name, f.kind, f.required])).toEqual([
      ['message', 'textarea', true], ['orderId', 'text', false], ['count', 'integer', true],
      ['urgent', 'boolean', false], ['tier', 'select', false], ['extra', 'json', false]]);
    expect(fields[1].label).toBe('Order');
    expect(buildInput(fields, { message: 'hi', count: '3', urgent: true, tier: 'T2', extra: '{"a":1}' })).toEqual({ message: 'hi', count: 3, urgent: true, tier: 'T2', extra: { a: 1 } });
    expect(buildInput(fields, { message: 'hi', count: '0', orderId: '  ' })).toEqual({ message: 'hi', count: 0 }); // an empty optional field is left out
    expect(() => buildInput(fields, { count: '3' })).toThrow(/message 必填/);
    expect(() => buildInput(fields, { message: 'x', count: '1.5' })).toThrow(/整数/);
    expect(() => buildInput(fields, { message: 'x', count: '1', extra: '{' })).toThrow(/JSON/);
  });

  it('leaves item-bound decisions on their items and filters by the contract roles', () => {
    expect(launchable(orders).map((a) => a.name)).toEqual(['order.review', 'order.refund']); // roles not known: the server decides
    expect(launchable(orders, ['approver']).map((a) => a.name)).toEqual(['order.review']);
    expect(launchable(orders, ['finance']).map((a) => a.name)).toEqual(['order.review', 'order.refund']);
  });
});

describe('Launcher', () => {
  it('offers what the member may start and forwards the form as the input', async () => {
    const invoke = vi.fn(async () => ({ invocationId: 'inv-1', app: 'orders', action: 'order.review', status: 'succeeded' as const, result: { id: 'run-1' } }));
    const workspace = vi.fn(async () => ({ workspace: ws, roles: ['approver'], member: true }));
    const notify = vi.fn();
    render(<Launcher api={{ invoke, workspace } as unknown as Api} ws={ws} apps={[orders]} confirm={async () => true} notify={notify} />);
    expect(await screen.findByText('Ask the order assistant')).toBeTruthy();
    expect(screen.queryByText('Approve')).toBeNull();
    expect(screen.queryByText('Refund')).toBeNull();
    fireEvent.click(screen.getByText('发起'));
    expect(notify).toHaveBeenCalledWith(expect.stringContaining('必填'), 'error');
    expect(invoke).not.toHaveBeenCalled();
    fireEvent.change(screen.getByLabelText('message'), { target: { value: 'What is the pickup policy?' } });
    fireEvent.click(screen.getByText('发起'));
    await waitFor(() => expect(invoke).toHaveBeenCalledWith('us-ops', { app: 'orders', action: 'order.review', input: { message: 'What is the pickup policy?' } }));
    await waitFor(() => expect(notify).toHaveBeenCalledWith(expect.stringContaining('收件箱'), 'success'));
    expect((screen.getByLabelText('message') as HTMLTextAreaElement).value).toBe(''); // ready for the next one
  });

  it('keeps a conversation: the next message names the thread of the previous run, until a new one is started', async () => {
    sessionStorage.clear();
    const invoke = vi.fn(async () => ({ invocationId: 'inv-1', app: 'orders', action: 'order.review', status: 'succeeded' as const, result: { kind: 'run', id: 'run-1', threadId: 'thr_9' } }));
    const workspace = vi.fn(async () => ({ workspace: ws, roles: [], member: true }));
    render(<Launcher api={{ invoke, workspace } as unknown as Api} ws={ws} apps={[orders]} confirm={async () => true} notify={() => {}} />);
    await screen.findByText('Ask the order assistant');
    const send = async (text: string) => { fireEvent.change(screen.getByLabelText('message'), { target: { value: text } }); fireEvent.click(screen.getByText('发起')); await waitFor(() => expect(invoke).toHaveBeenCalledTimes(sent + 1)); sent += 1; };
    let sent = 0;
    await send('My favourite colour is teal');
    expect(invoke).toHaveBeenLastCalledWith('us-ops', { app: 'orders', action: 'order.review', input: { message: 'My favourite colour is teal' } }); // the first message starts the thread
    await screen.findByText('新对话');
    await send('What did I just say?');
    expect(invoke).toHaveBeenLastCalledWith('us-ops', { app: 'orders', action: 'order.review', input: { message: 'What did I just say?' }, threadId: 'thr_9' });
    fireEvent.click(screen.getByText('新对话'));
    await send('A fresh start');
    expect(invoke).toHaveBeenLastCalledWith('us-ops', { app: 'orders', action: 'order.review', input: { message: 'A fresh start' } });
  });

  describe('a field of files (D69)', () => {
    const file = { type: 'string', format: 'idp-file' };
    const contract = (properties: Record<string, unknown>, required: string[] = []): InstalledApp => ({ ...orders, manifest: { ...orders.manifest, actions: [{ name: 'review', title: '审阅', target: { kind: 'host.run', agent: 'a' }, input: { type: 'object', required, properties } }] } });
    async function form(app: InstalledApp, uploadFile: (ws: string, f: File, name: string) => Promise<unknown> = async (_ws, f) => ({ id: `id-${f.name}`, name: f.name, size: f.size })) {
      sessionStorage.clear();
      const invoke = vi.fn(async (): Promise<unknown> => ({ invocationId: 'v', status: 'succeeded', result: {} }));
      const upload = vi.fn(uploadFile), notify = vi.fn(), deleteFile = vi.fn();
      render(<Launcher api={{ invoke, uploadFile: upload, deleteFile, workspace: async () => ({ workspace: ws, roles: [], member: true }) } as unknown as Api} ws={ws} apps={[app]} confirm={async () => true} notify={notify} />);
      await screen.findByRole('form');
      const field = (name: string) => within(screen.getByRole('group', { name }));
      return {
        invoke, upload, notify, deleteFile, field,
        pick: (name: string, ...names: string[]) => fireEvent.change(field(name).getByLabelText('选择文件', { selector: 'input' }), { target: { files: names.map((n) => new File(['x'], n)) } }),
        chosen: (name: string) => field(name).queryAllByRole('listitem').map((x) => x.textContent!.replace(/ 1 B×$/, '')),
        button: (name: string) => field(name).getByRole('button', { name: /^(选择文件|上传中…)$/ }) as HTMLButtonElement,
        start: screen.getByRole('button', { name: '发起' }) as HTMLButtonElement,
        input: () => (invoke.mock.calls as unknown as [string, { input: unknown }][]).at(-1)?.[1].input,
      };
    }
    const names = (n: number, from = 0) => Array.from({ length: n }, (_, i) => `f${i + from}`);

    it('sends the id of a single file as a string, and those of several as a list, then empties the form', async () => {
      const f = await form(contract({ doc: { ...file, title: '合同' }, more: { type: 'array', items: file, title: '附件' } }));
      f.pick('合同', 'a.pdf');
      await waitFor(() => expect(f.chosen('合同')).toEqual(['a.pdf']));
      f.pick('附件', 'b.pdf');
      await waitFor(() => expect(f.chosen('附件')).toEqual(['b.pdf']));
      fireEvent.click(f.start);
      await waitFor(() => expect(f.input()).toEqual({ doc: 'id-a.pdf', more: ['id-b.pdf'] }));
      await waitFor(() => expect(f.chosen('合同')).toEqual([]));
      expect(f.chosen('附件')).toEqual([]);
      expect(f.upload).toHaveBeenCalledWith('us-ops', expect.any(File), 'a.pdf');
    });
    it('takes as many as the field says, ten where it says nothing or more, and one for a single one', async () => {
      const f = await form(contract({ one: file, two: { type: 'array', items: file, maxItems: 2 }, many: { type: 'array', items: file, maxItems: 50 } }));
      expect(['one', 'two', 'many'].map((n) => f.field(n).getByText(/^最多/).textContent)).toEqual(['最多 1 个', '最多 2 个', '最多 10 个']);
      expect((f.field('one').getByLabelText('选择文件', { selector: 'input' }) as HTMLInputElement).multiple).toBe(false);
      f.pick('two', ...names(3));
      await waitFor(() => expect(f.field('two').getByRole('alert').textContent).toBe('这里还能选 2 个文件，多出的没有上传'));
      expect(f.chosen('two')).toEqual(['f0', 'f1']);
      expect(f.upload).toHaveBeenCalledTimes(2);
      expect(f.button('two').disabled).toBe(true);
      expect(f.button('one').disabled).toBe(false);
    });
    it('takes ten over the whole form, as the workspace does', async () => {
      const f = await form(contract({ a: { type: 'array', items: file }, b: { type: 'array', items: file } }));
      f.pick('a', ...names(8));
      await waitFor(() => expect(f.start.disabled).toBe(false));
      f.pick('b', ...names(5, 8));
      await waitFor(() => expect(f.chosen('b')).toEqual(['f8', 'f9']));
      await waitFor(() => expect(f.start.disabled).toBe(false));
      expect(f.upload).toHaveBeenCalledTimes(10);
      expect(f.button('a').disabled && f.button('b').disabled).toBe(true);
      expect(f.field('a').getByText('整个表单最多 10 个文件，已经选满')).toBeTruthy();
      fireEvent.click(f.field('a').getByRole('button', { name: '移除 f3' }));
      expect(f.button('b').disabled).toBe(false);
    });
    it('a required one that is empty is named, and an optional one is left out', async () => {
      const f = await form(contract({ doc: { ...file, title: '合同' }, more: { type: 'array', items: file } }, ['doc']));
      fireEvent.click(f.start);
      expect(f.notify).toHaveBeenCalledWith('审阅：合同 必填', 'error');
      f.pick('合同', 'a.pdf');
      await waitFor(() => expect(f.start.disabled).toBe(false));
      fireEvent.click(f.start);
      await waitFor(() => expect(f.input()).toEqual({ doc: 'id-a.pdf' }));
    });
    it('nothing starts while a file is on its way', async () => {
      let arrive = (_: unknown) => {};
      const f = await form(contract({ a: file, b: file }), () => new Promise((ok) => { arrive = ok; }));
      f.pick('a', 'a.pdf');
      await waitFor(() => expect(f.button('a').textContent).toBe('上传中…'));
      expect([f.start.disabled, f.button('a').disabled, f.button('b').disabled]).toEqual([true, true, true]);
      fireEvent.submit(screen.getByRole('form'));
      expect(f.invoke).not.toHaveBeenCalled();
      arrive({ id: 'late', name: 'a.pdf', size: 1 });
      await waitFor(() => expect(f.start.disabled).toBe(false));
      fireEvent.click(f.start);
      await waitFor(() => expect(f.input()).toEqual({ a: 'late' }));
    });
    it('an upload that failed is said and not sent; the others are', async () => {
      const f = await form(contract({ a: { type: 'array', items: file } }), async (_ws, x) => { if (x.name === 'bad') throw new ApiError(409, 'QUOTA', 'your files would exceed your quota'); return { id: x.name, name: x.name, size: 1 }; });
      f.pick('a', 'x', 'bad', 'y');
      expect((await f.field('a').findByRole('alert')).textContent).toBe('上传 bad 失败：你的文件已到配额上限，请等旧文件到期后再上传，或联系管理员');
      fireEvent.click(f.start);
      await waitFor(() => expect(f.input()).toEqual({ a: ['x', 'y'] }));
    });
    it('removing takes a file off the list and deletes nothing', async () => {
      const f = await form(contract({ a: { type: 'array', items: file } }));
      f.pick('a', 'x', 'y');
      await waitFor(() => expect(f.chosen('a')).toEqual(['x', 'y']));
      await waitFor(() => expect(f.start.disabled).toBe(false));
      fireEvent.click(f.field('a').getByRole('button', { name: '移除 x' }));
      expect(f.chosen('a')).toEqual(['y']);
      expect(f.deleteFile).not.toHaveBeenCalled();
    });
    it('is a named group and not a label: a click on its name presses nothing', async () => {
      const f = await form(contract({ a: { ...file, title: '合同' } }));
      f.pick('合同', 'x');
      await waitFor(() => expect(f.chosen('合同')).toEqual(['x']));
      fireEvent.click(screen.getByText('合同'));
      expect(f.chosen('合同')).toEqual(['x']);
      expect(document.querySelector('label input[type=file], label button')).toBeNull();
    });
    it('a call that failed is told in the member\'s words, and the files stay', async () => {
      const f = await form(contract({ a: file }));
      f.pick('a', 'x');
      await waitFor(() => expect(f.start.disabled).toBe(false) );
      await waitFor(() => expect(f.chosen('a')).toEqual(['x']));
      f.invoke.mockResolvedValueOnce({ status: 'failed', error: { code: 'TARGET_UNAVAILABLE', message: 'http://idp-host:8450 unreachable' } });
      fireEvent.click(f.start);
      await waitFor(() => expect(f.notify).toHaveBeenLastCalledWith('审阅 失败：目标系统暂时不可用，请稍后再试', 'error'));
      f.invoke.mockRejectedValueOnce(new ApiError(502, 'TARGET_UNAVAILABLE', 'http://idp-host:8450 unreachable'));
      await waitFor(() => expect(f.start.disabled).toBe(false));
      fireEvent.click(f.start);
      await waitFor(() => expect(f.notify).toHaveBeenCalledTimes(2));
      expect(f.notify).toHaveBeenLastCalledWith('审阅 失败：目标系统暂时不可用，请稍后再试', 'error');
      expect(f.chosen('a')).toEqual(['x']);
      f.invoke.mockRejectedValueOnce(new ApiError(409, 'TARGET_REJECTED', 'idp-host answered 429 QUOTA_EXCEEDED')); // D81
      await waitFor(() => expect(f.start.disabled).toBe(false));
      fireEvent.click(f.start);
      await waitFor(() => expect(f.notify).toHaveBeenCalledTimes(3));
      expect(f.notify).toHaveBeenLastCalledWith('审阅 失败：现在任务太多，或今天的用量已经用完，请稍后再试', 'error');
      f.invoke.mockRejectedValueOnce(new ApiError(409, 'TARGET_REJECTED', 'idp-host answered 409 CONFLICT: a run is still in progress on this thread')); // D90
      await waitFor(() => expect(f.start.disabled).toBe(false));
      fireEvent.click(f.start);
      await waitFor(() => expect(f.notify).toHaveBeenCalledTimes(4));
      expect(f.notify).toHaveBeenLastCalledWith('审阅 失败：这条对话里上一次运行还没有结束，请等它结束或先停止它', 'error');
    });
  });

  it('says so when no installed app has an action to start', async () => {
    const workspace = vi.fn(async () => ({ workspace: ws, roles: [], member: true }));
    const onlyDecisions = { ...orders, manifest: { ...orders.manifest, actions: [orders.manifest.actions[1]] } };
    render(<Launcher api={{ workspace } as unknown as Api} ws={ws} apps={[onlyDecisions]} confirm={async () => true} notify={() => {}} />);
    expect(await screen.findByText('已安装的应用里没有可以直接发起的动作。')).toBeTruthy();
  });
});
