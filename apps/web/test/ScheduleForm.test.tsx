// The form of a scheduled task (ADR-0001 D130, D133): what it offers, what it checks before it sends, what it sends, and what it does with a refusal.
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import type { ComponentProps } from 'react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import Schedules from '../src/Schedules.tsx';
import { ID, NOW, OWN, action, app, offline, refusal, schedule, service } from './schedulesDouble.ts';

type Service = ReturnType<typeof service>;
const ws = { workspaceId: 'w1', name: 'ops', displayName: 'Ops' };

async function page(svc: Service, props: Partial<ComponentProps<typeof Schedules>> = {}) {
  const notify = vi.fn();
  const r = render(<Schedules api={svc.api} ws={ws} apps={[app()]} ready={{}} confirm={async () => true} notify={notify} navigate={() => {}} onReturned={() => {}} {...props} />);
  await screen.findByRole('heading', { name: '你的同意' });
  return { ...r, notify };
}
const press = (name: string | RegExp) => fireEvent.click(screen.getByRole('button', { name }));
const type = (label: string | RegExp, value: string) => fireEvent.change(screen.getByLabelText(label), { target: { value } });
const save = () => press(/^保存/);
const posts = (svc: Service) => svc.of('POST', OWN);
const patches = (svc: Service) => svc.of('PATCH', `${OWN}/${ID(1)}`);
const preview = () => document.querySelector('.next')!.textContent;
/** the words of what is wrong with a control, as a screen reader finds them */
const wrong = (el: HTMLElement) => el.getAttribute('aria-describedby') && document.getElementById(el.getAttribute('aria-describedby')!)?.textContent;

beforeEach(() => { vi.stubEnv('TZ', 'Asia/Shanghai'); vi.useFakeTimers({ now: NOW, shouldAdvanceTime: true }); });
afterEach(() => { vi.useRealTimers(); vi.unstubAllEnvs(); vi.restoreAllMocks(); });

describe('a new task', () => {
  it('offers what the launcher offers this member, and of that what runs on a schedule', async () => {
    const file = { type: 'string', format: 'idp-file' };
    const apps = [app([action(), action({ name: 'no', title: '不能定时', schedulable: undefined }), action({ name: 'role', title: '要角色', roles: ['approver'] }), action({ name: 'mine', title: '我的角色', roles: ['buyer'] }),
      action({ name: 'file', title: '要文件', input: { type: 'object', required: ['doc'], properties: { doc: file } } }), action({ name: 'decide', title: '决定', target: { kind: 'eer.decision' } })]), app([action({ title: '别的' })], 'other', '另一个')];
    await page(service({ roles: ['buyer'] }), { apps });
    press('新建任务');
    expect(within(screen.getByLabelText(/助手的动作/)).getAllByRole('option').map((o) => o.textContent)).toEqual(['请选择…', '订单台：订单晨报', '订单台：我的角色', '另一个：别的']);
    expect(document.activeElement).toBe(screen.getByRole('heading', { name: '新建定时任务' }));
  });
  it('sends what was set, with a key; the list and the keyboard are at the new task then', async () => {
    const svc = service();
    const p = await page(svc);
    press('新建任务');
    type('要做的事', '昨天的订单');
    type(/任务的名字/, ' 我的晨报 ');
    save();
    await screen.findByRole('heading', { name: '我的晨报' });
    expect(posts(svc)).toHaveLength(1);
    expect(posts(svc)[0].body).toEqual({ app: 'orders', action: 'order.review', name: '我的晨报', input: { message: '昨天的订单' }, rule: { days: [1, 2, 3, 4, 5], at: ['08:00'], tz: 'Asia/Shanghai' } });
    expect(posts(svc)[0].headers['Idempotency-Key']).toMatch(/^[0-9a-f-]{36}$/);
    expect(document.activeElement).toBe(screen.getByRole('heading', { name: '我的晨报' }).closest('li'));
    expect(p.notify).toHaveBeenCalledWith('我的晨报：已保存，下次 2027年1月1日 周五 08:00', 'success');
  });
  it('has the action\'s title as its name until another is typed', async () => {
    const svc = service();
    await page(svc);
    press('新建任务');
    type('要做的事', 'x');
    save();
    await waitFor(() => expect(posts(svc)[0]?.body).toMatchObject({ name: '订单晨报' }));
  });
  it('a day of the month, several times and another zone, with the next time there', async () => {
    const svc = service();
    await page(svc);
    press('新建任务');
    expect(preview()).toBe('下一次：2027年1月1日 周五 08:00');
    type('要做的事', 'x');
    fireEvent.click(screen.getByRole('radio', { name: '每月' }));
    expect(preview()).toBe('下一次：2027年1月1日 周五 08:00');
    type('哪一天', 'last');
    press('添加时刻');
    expect((document.activeElement as HTMLInputElement).value).toBe('12:00');
    type('第 2 个时刻', '18:30');
    press('更改时区');
    expect(document.activeElement).toBe(screen.getByLabelText(/^时区/));
    type(/^时区/, 'Europe/Berlin');
    expect(preview()).toBe('下一次：12月31日 周四 08:00（你这里 15:00）');
    save();
    await waitFor(() => expect(posts(svc)[0]?.body).toMatchObject({ rule: { monthDay: 'last', at: ['08:00', '18:30'], tz: 'Europe/Berlin' } }));
  });
  it('the days, with every day and the workdays at one press', async () => {
    await page(service());
    press('新建任务');
    const on = () => screen.getAllByRole('button', { pressed: true }).map((b) => b.getAttribute('aria-label')).join();
    expect(on()).toBe('周一,周二,周三,周四,周五');
    press('每天');
    expect(on()).toBe('周一,周二,周三,周四,周五,周六,周日');
    press('周三');
    expect(on()).toBe('周一,周二,周四,周五,周六,周日');
    press('工作日');
    expect(on()).toBe('周一,周二,周三,周四,周五');
  });
  it('at most four times; one that is taken away leaves the keyboard at its neighbour', async () => {
    await page(service());
    press('新建任务');
    for (let i = 0; i < 3; i++) press('添加时刻');
    expect(screen.queryByRole('button', { name: '添加时刻' })).toBeNull();
    expect(screen.getAllByLabelText(/^第 \d 个时刻$/).map((i) => (i as HTMLInputElement).value)).toEqual(['08:00', '12:00', '16:00', '20:00']);
    press('去掉第 3 个时刻');
    expect(document.activeElement).toBe(screen.getByLabelText('第 2 个时刻'));
    expect(screen.getAllByLabelText(/^第 \d 个时刻$/).map((i) => (i as HTMLInputElement).value)).toEqual(['08:00', '12:00', '20:00']);
  });
  it('without the consent it can be made, and says that it waits', async () => {
    const svc = service({ grant: { state: 'none', held: false }, schedules: [] });
    const p = await page(svc);
    press('新建任务');
    expect(screen.getByText('任务会先保存，等你同意之后才开始运行。')).toBeTruthy();
    type('要做的事', 'x');
    save();
    await waitFor(() => expect(p.notify).toHaveBeenCalledWith('订单晨报：已保存，等你同意之后开始运行', 'success'));
  });
  it('what the launcher had is in it: the action and the words', async () => {
    const taken = vi.fn();
    await page(service(), { apps: [app(), app([action({ title: '别的' })], 'other', '另一个')], draft: { app: 'other', action: 'order.review', values: { message: '写好的' } }, onDraftTaken: taken });
    expect((screen.getByLabelText(/助手的动作/) as HTMLSelectElement).value).toBe('other/order.review');
    expect((screen.getByLabelText('要做的事') as HTMLTextAreaElement).value).toBe('写好的');
    expect(taken).toHaveBeenCalledTimes(1);
    press('取消');
    expect(document.activeElement).toBe(screen.getByRole('button', { name: '新建任务' }));
  });
  it('has no fields for files, and says so', async () => {
    await page(service(), { apps: [app([action({ input: { type: 'object', required: ['message'], properties: { message: { type: 'string', title: '要做的事' }, doc: { type: 'string', format: 'idp-file', title: '合同' } } } })])] });
    press('新建任务');
    expect(screen.queryByText('合同')).toBeNull();
    expect(screen.getByText('定时运行不带文件。')).toBeTruthy();
  });
});

describe('what is checked before anything is sent', () => {
  const inputs = action({ input: { type: 'object', required: ['message', 'n'], properties: { message: { type: 'string', title: '要做的事', maxLength: 5, minLength: 2 }, n: { type: 'integer', title: '几条', minimum: 1, maximum: 10 }, more: { type: 'object', title: '其他' } } } });
  it('every mistake at its field, and the keyboard at the first', async () => {
    const svc = service();
    await page(svc, { apps: [app([inputs])] });
    press('新建任务');
    save();
    expect(wrong(screen.getByLabelText('要做的事'))).toBe('要做的事 必填');
    expect(wrong(screen.getByLabelText('几条'))).toBe('几条 必填');
    expect(document.activeElement).toBe(screen.getByLabelText('要做的事'));
    for (const [label, value, words] of [['要做的事', '一二三四五六', '要做的事 最多 5 个字'], ['要做的事', '一', '要做的事 至少 2 个字'], ['几条', '0', '几条 最小是 1'], ['几条', '11', '几条 最大是 10'], ['几条', '1.5', '几条 不是整数'], ['其他', '{', '其他 不是合法的 JSON']]) {
      type(label, value);
      expect(wrong(screen.getByLabelText(label)), value).toBe(words);
    }
    type('要做的事', '𠀀𠀀𠀀𠀀𠀀'); // five characters, though ten units of UTF-16
    type('几条', '3');
    type('其他', '');
    for (const l of ['要做的事', '几条', '其他']) expect(screen.getByLabelText(l).getAttribute('aria-invalid'), l).toBeNull();
    type(/任务的名字/, '  ');
    save();
    expect(wrong(screen.getByLabelText(/任务的名字/))).toBe('请填一个名字');
    type(/任务的名字/, '名'.repeat(81));
    expect(wrong(screen.getByLabelText(/任务的名字/))).toBe('名字最多 80 个字');
    type(/任务的名字/, '𠀀'.repeat(80));
    expect(posts(svc)).toHaveLength(0);
    save();
    await waitFor(() => expect(posts(svc)).toHaveLength(1));
    expect(posts(svc)[0].body).toMatchObject({ input: { message: '𠀀𠀀𠀀𠀀𠀀', n: 3 } });
  });
  it('an action, a day, whole times that are an hour apart, a zone', async () => {
    const svc = service();
    await page(svc, { apps: [app(), app([action({ title: '别的' })], 'other', '另一个')] });
    press('新建任务');
    save();
    expect(wrong(screen.getByLabelText(/助手的动作/))).toBe('请选择一个动作');
    expect(document.activeElement).toBe(screen.getByLabelText(/助手的动作/));
    type(/助手的动作/, 'orders/order.review');
    type('要做的事', 'x');
    for (const d of ['周一', '周二', '周三', '周四', '周五']) press(d);
    expect(wrong(screen.getByRole('group', { name: '星期' }))).toBe('至少选一天');
    expect(preview()).toBe('');
    save();
    expect(document.activeElement).toBe(screen.getByRole('button', { name: '周一' }));
    press('周一');
    press('添加时刻');
    type('第 2 个时刻', '08:59');
    expect(wrong(screen.getByLabelText('第 2 个时刻'))).toBe('两个时刻至少隔 60 分钟');
    type('第 2 个时刻', '');
    expect(wrong(screen.getByLabelText('第 2 个时刻'))).toBe('每个时刻都要填完整');
    save();
    expect(posts(svc)).toHaveLength(0);
    type('第 2 个时刻', '09:00');
    save();
    await waitFor(() => expect(posts(svc)[0]?.body).toMatchObject({ rule: { days: [1], at: ['08:00', '09:00'] } }));
  });
});

describe('a refusal, and no answer', () => {
  const filled = async (svc: Service) => { const p = await page(svc); press('新建任务'); type('要做的事', 'x'); return p; };
  it('is said in words where the form is; what was typed stays', async () => {
    for (const [status, code, message, words] of [
      [409, 'SCHEDULE_LIMIT', 'you have 10 active schedules, which is the most there can be', '保存失败：启用中的任务已经到上限，请先暂停或删除一个'], [403, 'SCHEDULES_HELD', 'x', '保存失败：管理员停用了你的定时任务，请联系管理员'],
      [403, 'FORBIDDEN', 'x', '保存失败：你没有需要的角色，或者不是这个工作空间的成员'], [422, 'NEW_CODE', 'http://internal:1', '保存失败：没有成功，请稍后再试；还不行，请联系管理员'],
    ] as const) {
      const svc = service();
      svc.answer(`POST ${OWN}`, refusal(status, code, message));
      const p = await filled(svc);
      save();
      expect((await screen.findByRole('alert')).textContent).toBe(words);
      expect((screen.getByLabelText('要做的事') as HTMLTextAreaElement).value).toBe('x');
      p.unmount();
    }
  });
  it('sent twice before the answer, it is sent once, by the button as by the Enter key', async () => {
    const svc = service();
    let answer!: () => void;
    svc.answer(`POST ${OWN}`, () => new Promise<Response>((r) => { answer = () => r(refusal(503, 'HTTP_503', '')); }));
    await filled(svc);
    const button = screen.getByRole('button', { name: '保存' }) as HTMLButtonElement, form = button.closest('form')!;
    fireEvent.submit(form);
    fireEvent.submit(form);
    await waitFor(() => expect(posts(svc)).toHaveLength(1));
    expect(button.disabled).toBe(true);
    fireEvent.submit(form);
    answer();
    await screen.findByRole('alert');
    expect(button.disabled).toBe(false);
    expect(posts(svc)).toHaveLength(1);
  });
  it('a second try has the key of the first, so that there is one task', async () => {
    const svc = service();
    svc.answer(`POST ${OWN}`, offline());
    await filled(svc);
    save();
    expect((await screen.findByRole('alert')).textContent).toBe('保存失败：没有连上服务器，请再试一次');
    save();
    await waitFor(() => expect(posts(svc)).toHaveLength(2));
    expect(posts(svc)[1].headers['Idempotency-Key']).toBe(posts(svc)[0].headers['Idempotency-Key']);
    await screen.findByRole('heading', { name: '订单晨报' });
    press('新建任务'); // another form has another key
    type('要做的事', 'x');
    save();
    await waitFor(() => expect(posts(svc)).toHaveLength(3));
    expect(posts(svc)[2].headers['Idempotency-Key']).not.toBe(posts(svc)[0].headers['Idempotency-Key']);
  });
  it('changed after a try whose answer got lost: the task is there already, and the list shows it', async () => {
    const svc = service();
    const p = await filled(svc);
    svc.answer(`POST ${OWN}`, refusal(409, 'CONFLICT', 'the Idempotency-Key was used for a different request'));
    save();
    await screen.findByRole('heading', { name: '我的任务' });
    expect(p.notify).toHaveBeenCalledWith('这个任务刚才已经建好了，请看下面的列表', 'info');
  });
  it('a double press sends once', async () => {
    const svc = service();
    await filled(svc);
    save();
    save();
    await act(async () => { await vi.advanceTimersByTimeAsync(50); });
    expect(posts(svc)).toHaveLength(1);
  });
});

describe('a task that is changed', () => {
  it('shows what it is and sends only what is another, with its version', async () => {
    const svc = service();
    await page(svc);
    press('编辑');
    expect(screen.getByText('订单台 · 订单晨报')).toBeTruthy();
    expect(screen.queryByLabelText(/助手的动作/)).toBeNull();
    expect((screen.getByLabelText('要做的事') as HTMLTextAreaElement).value).toBe('看看昨天的订单');
    type('第 1 个时刻', '09:30');
    save();
    await waitFor(() => expect(patches(svc)).toHaveLength(1));
    expect(patches(svc)[0]).toMatchObject({ body: { rule: { days: [1, 3, 5], at: ['09:30'], tz: 'Asia/Shanghai' } }, headers: { 'If-Match': '3' } });
    expect(Object.keys(patches(svc)[0].body as object)).toEqual(['rule']);
    await waitFor(() => expect(document.activeElement).toBe(screen.getByRole('heading', { name: '晨报' }).closest('li')));
    press('编辑');
    type('要做的事', '看今天的');
    type(/任务的名字/, '新名字');
    save();
    await waitFor(() => expect(patches(svc)[1]?.body).toEqual({ name: '新名字', input: { message: '看今天的' } }));
  });
  it('unchanged sends nothing', async () => {
    const svc = service({ schedules: [schedule({ rule: { days: [5, 1], at: ['20:00', '08:00'], tz: 'Asia/Shanghai' }, input: { message: 'x', on: false, n: 2, list: [1] } })] });
    await page(svc, { apps: [app([action({ input: { type: 'object', properties: { list: { type: 'array' }, n: { type: 'number' }, on: { type: 'boolean' }, message: { type: 'string' }, other: { type: 'boolean' } } } })])] });
    press('编辑');
    save();
    await screen.findByRole('heading', { name: '我的任务' });
    expect(patches(svc)).toHaveLength(0);
  });
  it('changed elsewhere meanwhile: nothing is overwritten, it is read again', async () => {
    const svc = service();
    await page(svc);
    press('编辑');
    svc.state.schedules = [schedule({ version: 8, name: '别处改的' })];
    type(/任务的名字/, '我改的');
    save();
    expect((await screen.findByRole('alert')).textContent).toContain('刚刚在别处改过，没有保存');
    expect(screen.queryByRole('button', { name: '保存' })).toBeNull();
    press('重新读取');
    await waitFor(() => expect((screen.getByLabelText(/任务的名字/) as HTMLInputElement).value).toBe('别处改的'));
    type(/任务的名字/, '我改的');
    save();
    await waitFor(() => expect(patches(svc)[1]).toMatchObject({ body: { name: '我改的' }, headers: { 'If-Match': '8' } }));
  });
  it('paused because the action has changed: filled in anew it goes on; not while an administrator has stopped it', async () => {
    const paused = () => [schedule({ status: 'paused', pausedCode: 'invalid_input', nextDue: undefined, input: { old: 1 } })];
    const svc = service({ schedules: paused() });
    const p = await page(svc);
    press('编辑');
    type('要做的事', '新的');
    press('保存并恢复');
    await waitFor(() => expect(patches(svc)[0]?.body).toEqual({ input: { message: '新的' }, status: 'active' }));
    p.unmount();
    const held = service({ schedules: paused(), grant: { state: 'active', held: true } });
    await page(held);
    press('编辑');
    type('要做的事', '新的');
    press('保存');
    await waitFor(() => expect(patches(held)[0]?.body).toEqual({ input: { message: '新的' } }));
  });
  it('whose action is gone keeps its input: only the name and the time can be changed', async () => {
    const svc = service({ schedules: [schedule({ app: 'gone', status: 'paused', pausedCode: 'app_gone' })] });
    await page(svc);
    press('编辑');
    expect(screen.getByText('这个动作现在用不了，只能改名字和时间。')).toBeTruthy();
    expect(screen.queryByLabelText('要做的事')).toBeNull();
    type(/任务的名字/, '新名字');
    save();
    await waitFor(() => expect(patches(svc)[0]?.body).toEqual({ name: '新名字' }));
  });
  it('the zone of a task stays its own', async () => {
    const svc = service({ schedules: [schedule({ rule: { days: [1], at: ['08:00'], tz: 'America/New_York' } })] });
    await page(svc);
    press('编辑');
    expect(screen.getByRole('group', { name: '时区' }).textContent).toBe('时区北美东部时间更改时区');
    expect(preview()).toBe('下一次：2027年1月4日 周一 08:00（你这里 21:00）');
    type(/任务的名字/, 'x');
    save();
    await waitFor(() => expect(patches(svc)[0]?.body).toEqual({ name: 'x' }));
  });
});
