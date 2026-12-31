// What the inbox and the launcher have of the scheduled tasks (ADR-0001 D131, D133): the service's fixed English items in the member's words, the way to the
// task or to the consent, and the launcher's second button.
import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { Api } from '../src/api.ts';
import { App } from '../src/App.tsx';
import { Inbox } from '../src/Inbox.tsx';
import { Launcher } from '../src/Launcher.tsx';
import type { InboxItem } from '../src/types.ts';
import { ID, NOW, OWN, action, app, schedule, service } from './schedulesDouble.ts';

const go = readFileSync(join(process.cwd(), '../../internal/workspace/schedules.go'), 'utf8');
const SENTENCES = [...go.slice(go.indexOf('var scheduleSentences')).matchAll(/^\t\w+:\s+"((?:[^"\\]|\\.)*)",$/gm)].map((m) => m[1]);
const AT = '2026-12-31T00:00:00Z';
const ws = { workspaceId: 'w1', name: 'ops', displayName: 'Ops' };
const item = (extra: Partial<InboxItem> = {}): InboxItem => ({ itemId: 'i1', workspaceId: 'w1', producer: 'idp-workspace', externalRef: 'schedule:x', kind: 'notification', title: '晨报 · 12月31日 08:00 — not run', summary: SENTENCES[0],
  ref: { system: 'app:orders', kind: 'schedule', id: ID(1) }, priority: 'normal', actions: [], entities: [], status: 'open', version: 1, createdAt: AT, updatedAt: AT, ...extra });
const grant = (title: string, summary: string): InboxItem => item({ title, summary, ref: { system: 'external', kind: 'schedule-grant', id: 'g' } });
const inbox = (items: InboxItem[], onOpenSchedule?: (id?: string) => void) => render(<Inbox api={{} as Api} ws={ws} apps={[]} confirm={async () => true} notify={() => {}} onChanged={() => {}} onOpenRun={() => {}} onOpenSchedule={onOpenSchedule} items={items} />).container;
/** Latin letters a member would read: the page's own are none */
const english = (c: Element) => c.querySelector('.inbox')!.textContent!.match(/[A-Za-z]{2,}/g);

beforeEach(() => { vi.stubEnv('TZ', 'Asia/Shanghai'); vi.useFakeTimers({ now: NOW, shouldAdvanceTime: true }); sessionStorage.clear(); window.history.replaceState(null, '', '/'); });
afterEach(() => { vi.useRealTimers(); vi.unstubAllEnvs(); vi.restoreAllMocks(); });

describe('an item of the scheduled tasks', () => {
  it('has no English word, whatever the service says, not even before its words are there', async () => {
    expect(SENTENCES.length).toBeGreaterThan(15);
    const c = inbox([...SENTENCES.flatMap((summary, i) => ['not run', 'paused'].map((end) => item({ itemId: `${i}${end}`, title: `晨报 · 12月31日 08:00 — ${end}`, summary }))),
      ...['Scheduled tasks are paused', 'The consent for scheduled tasks ends soon'].map((t, i) => ({ ...grant(t, SENTENCES[i]), itemId: `g${i}` }))], () => {});
    expect(english(c)).toBeNull();
    await screen.findAllByText('没有运行：那时服务不可用。');
    expect(english(c)).toBeNull();
    expect(c.querySelectorAll('.summary')).toHaveLength(SENTENCES.length * 2 + 2);
  });
  it('says which task, what happened and why, and opens the task', async () => {
    const open = vi.fn();
    const c = inbox([item({ summary: 'It did not run: the run before it had not ended.' })], open);
    await screen.findByText('没有运行：上一次还没有结束。');
    expect(c.querySelector('.item strong')!.textContent).toBe('晨报 · 12月31日 08:00');
    expect(c.querySelector('.state')!.textContent).toBe('没有运行');
    expect(c.querySelector('.meta')!.textContent).toContain('来自 定时任务');
    fireEvent.click(screen.getByRole('button', { name: '打开定时任务' }));
    expect(open).toHaveBeenCalledWith(ID(1));
  });
  it('about the consent leads to the consent', async () => {
    const open = vi.fn();
    inbox([grant('The consent for scheduled tasks ends soon', 'Your consent to run tasks while you are away ends on 2027-01-07. Give it again to keep them running.')], open);
    await screen.findByText('定时任务的授权快到期了');
    expect(screen.getByText('你对定时任务的授权到 2027年1月7日（UTC）为止。重新同意，任务就不会中断。')).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: '去重新同意' }));
    expect(open).toHaveBeenCalledWith(undefined);
  });
  it('closed by the service says how, in words; so does the run it closed, which opens its conversation as before', async () => {
    const closed = (outcome: string) => ({ status: 'resolved' as const, resolution: { outcome, by: 'idp-workspace', at: AT } });
    const c = inbox([item({ ...closed('succeeded') }), item({ itemId: 'i2', kind: 'run', title: '晨报 · 12月30日 08:00 — finished', summary: 'Two late orders.', ref: { system: 'host', kind: 'run', id: 'run_1' }, ...closed('superseded') }),
      item({ itemId: 'i3', producer: 'svc', title: 'Refund', summary: 'x', ref: { system: 'eer', kind: 'schedule', id: 'z' }, ...closed('superseded') })]);
    fireEvent.click(screen.getByRole('tab', { name: /^全部/ }));
    await screen.findByText('已处理：之后运行成功了');
    const li = [...c.querySelectorAll('.item')];
    expect(li[1].textContent).toContain('已处理：有了更新的结果');
    expect(li[1].textContent).toContain('Two late orders.');
    expect(within(li[1] as HTMLElement).getByRole('button', { name: '在对话中打开' })).toBeTruthy();
    expect(li[2].textContent).toContain('已处理：superseded'); // another producer's words are its own
    expect(li[2].textContent).toContain('来自 eer');
    expect(screen.queryByRole('button', { name: '打开定时任务' })).toBeNull(); // the service has no scheduled tasks now
  });
  it('is found by the words it is shown in', async () => {
    inbox([item({ summary: 'It did not run: the run before it had not ended.' }), item({ itemId: 'i2', title: '周报 · 12月31日 08:00 — paused', summary: 'The schedule is paused: it failed three times in a row.' })]);
    await screen.findByText('任务暂停了：它连续失败了 3 次。');
    fireEvent.change(screen.getByLabelText('搜索'), { target: { value: '连续失败' } });
    expect(document.querySelectorAll('.item')).toHaveLength(1);
    expect(document.querySelector('.item strong')!.textContent).toBe('周报 · 12月31日 08:00');
  });
  it('a sentence that is not known is shown as it came, as text', async () => {
    const c = inbox([item({ summary: 'Something **new** <b>here</b>' })]);
    expect(await screen.findByText('Something **new** <b>here</b>')).toBeTruthy();
    expect(c.querySelector('.summary :is(b, strong)')).toBeNull();
  });
  it('goes to the task in the shell', async () => {
    const svc = service({ schedules: [schedule({ scheduleId: ID(2), name: '别的' }), schedule()], inbox: [item()] });
    render(<App api={svc.api} />);
    fireEvent.click(await screen.findByRole('button', { name: '打开定时任务' }));
    expect((await screen.findByRole('heading', { name: '晨报' })).closest('li')!.getAttribute('aria-current')).toBe('true');
    await waitFor(() => expect(window.location.pathname).toBe(`/schedules/${ID(1)}`));
  });
});

describe('the launcher', () => {
  const api = { workspace: async () => ({ workspace: ws, roles: [], member: true }) } as unknown as Api;
  it('has a second button on an action that runs on a schedule, only when there are scheduled tasks', async () => {
    const needsFile = { type: 'object', required: ['doc'], properties: { doc: { type: 'string', format: 'idp-file' } } };
    const apps = [app([action(), action({ name: 'b', title: '不能定时', schedulable: undefined }), action({ name: 'c', title: '要文件', input: needsFile })])];
    const draw = (onSchedule?: () => void) => render(<Launcher api={api} ws={ws} apps={apps} confirm={async () => true} notify={() => {}} onSchedule={onSchedule} />);
    const r = draw(() => {});
    await screen.findAllByRole('form');
    expect(screen.getAllByRole('form').map((f) => within(f).queryByRole('button', { name: '定时运行' }) !== null)).toEqual([true, false, false]);
    expect(screen.getByRole('button', { name: '定时运行' }).getAttribute('type')).toBe('button');
    r.unmount();
    draw();
    await screen.findAllByRole('form');
    expect(screen.queryByRole('button', { name: '定时运行' })).toBeNull();
  });
  it('takes the action and what was typed to the form, once, and starts nothing', async () => {
    const svc = service({ apps: [app([action(), action({ name: 'order.late', title: '晚到的订单' })])] });
    render(<App api={svc.api} />);
    fireEvent.click(await screen.findByRole('button', { name: '发起' }));
    const form = within((await screen.findAllByRole('form'))[1]);
    fireEvent.change(form.getByLabelText('要做的事'), { target: { value: '晚了三天以上的' } });
    fireEvent.click(form.getByRole('button', { name: '定时运行' }));
    await screen.findByRole('heading', { name: '新建定时任务' });
    expect((screen.getByLabelText(/助手的动作/) as HTMLSelectElement).value).toBe('orders/order.late');
    expect((screen.getByLabelText('要做的事') as HTMLTextAreaElement).value).toBe('晚了三天以上的');
    fireEvent.click(screen.getByRole('button', { name: '保存' }));
    await waitFor(() => expect(svc.of('POST', OWN)[0]?.body).toMatchObject({ action: 'order.late', name: '晚到的订单', input: { message: '晚了三天以上的' } }));
    expect(svc.calls.filter((c) => c.path.endsWith('/invoke'))).toEqual([]);
    fireEvent.click(screen.getByRole('button', { name: /^收件箱/ }));
    fireEvent.click(screen.getByRole('button', { name: '定时任务' }));
    await screen.findByRole('heading', { name: '我的任务' }); // the form does not come back
  });
});
