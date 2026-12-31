// The page of the scheduled tasks (ADR-0001 D129 to D133): the consent, the list with its buttons, the history, and what is asked while something runs.
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import type { ComponentProps } from 'react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { App } from '../src/App.tsx';
import Schedules from '../src/Schedules.tsx';
import { ACTIVE, GRANT, ID, NOW, OWN, action, app, firing, json, offline, refusal, schedule, service } from './schedulesDouble.ts';

type Service = ReturnType<typeof service>;
const ws = { workspaceId: 'w1', name: 'ops', displayName: 'Ops' };
const never = () => { throw new Error('not expected'); };

async function page(svc: Service, props: Partial<ComponentProps<typeof Schedules>> = {}) {
  const notify = vi.fn(), navigate = vi.fn(), onOpenThread = vi.fn(), confirm = vi.fn(async (_q: string) => true);
  const r = render(<Schedules api={svc.api} ws={ws} apps={[app()]} ready={{}} confirm={confirm} notify={notify} navigate={navigate} onOpenThread={onOpenThread} onReturned={never} {...props} />);
  await screen.findByRole('heading', { name: '你的同意' });
  return { ...r, notify, navigate, onOpenThread, confirm, card: (name: string) => within(screen.getByRole('heading', { name }).closest('li')!), said: () => notify.mock.calls.map((c) => c[0] as string) };
}
const press = (name: string | RegExp, within_: Pick<typeof screen, 'getByRole'> = screen) => fireEvent.click(within_.getByRole('button', { name }));
const pass = (ms: number) => act(async () => { await vi.advanceTimersByTimeAsync(ms); });
let hidden = false;
const show = (is: boolean) => { hidden = !is; document.dispatchEvent(new Event('visibilitychange')); };

beforeEach(() => {
  vi.stubEnv('TZ', 'Asia/Shanghai');
  vi.useFakeTimers({ now: NOW, shouldAdvanceTime: true });
  hidden = false;
  vi.spyOn(document, 'hidden', 'get').mockImplementation(() => hidden);
  sessionStorage.clear();
  window.history.replaceState(null, '', '/');
});
afterEach(() => { vi.useRealTimers(); vi.unstubAllEnvs(); vi.restoreAllMocks(); });

describe('the entry in the shell', () => {
  it('is there only when the service has scheduled tasks, and so are its requests', async () => {
    window.history.replaceState(null, '', `/schedules/${ID(1)}`);
    const off = service({ me: { schedules: false } });
    render(<App api={off.api} />);
    await screen.findByText('收件箱是空的。');
    expect(screen.queryByText(/定时/)).toBeNull();
    expect(off.calls.filter((c) => /schedules/.test(c.path))).toEqual([]);
    await waitFor(() => expect(window.location.pathname).toBe('/'));
  });
  it('off: neither the launcher nor an item from before leads to a page that is not there', async () => {
    const svc = service({ me: { schedules: false }, apps: [app([action()])], inbox: [{ itemId: 'i', workspaceId: 'w1', producer: 'idp-workspace', externalRef: 'e', kind: 'notification', title: '晨报 — not run', summary: '',
      ref: { system: 'app:orders', kind: 'schedule', id: ID(1) }, priority: 'normal', actions: [], entities: [], status: 'open', version: 1, createdAt: '', updatedAt: '' }] });
    render(<App api={svc.api} />);
    await screen.findByText('晨报');
    expect(screen.queryByRole('button', { name: '打开定时任务' })).toBeNull();
    fireEvent.click(screen.getByRole('button', { name: '发起' }));
    await screen.findByRole('form');
    expect(screen.queryByRole('button', { name: '定时运行' })).toBeNull();
  });
  it('opens the page at its address, one task at its own, and leaves the address with the page', async () => {
    const svc = service({ schedules: [schedule({ scheduleId: ID(2), name: '别的' }), schedule()] });
    window.history.replaceState(null, '', `/schedules/${ID(1)}`);
    render(<App api={svc.api} />);
    const marked = (await screen.findByRole('heading', { name: '晨报' })).closest('li')!;
    expect(marked.getAttribute('aria-current')).toBe('true');
    expect(marked.previousElementSibling).toBeNull(); // the one that was pointed at is the first
    await waitFor(() => expect(window.location.pathname).toBe(`/schedules/${ID(1)}`));
    expect(screen.getByRole('button', { name: '定时任务' }).getAttribute('aria-current')).toBe('page');
    press('定时任务');
    await waitFor(() => expect(window.location.pathname).toBe('/schedules'));
    fireEvent.click(screen.getByRole('button', { name: /^收件箱/ }));
    await waitFor(() => expect(window.location.pathname).toBe('/'));
    press('定时任务');
    await screen.findByRole('heading', { name: '晨报' });
    await waitFor(() => expect(window.location.pathname).toBe('/schedules'));
  });
  it('opens the conversation of a run', async () => {
    const svc = service({ schedules: [schedule({ last: firing() })] });
    window.history.replaceState(null, '', '/schedules');
    render(<App api={svc.api} />);
    fireEvent.click(await screen.findByRole('button', { name: '打开对话' }));
    await waitFor(() => expect(screen.getByRole('button', { name: '对话' }).getAttribute('aria-current')).toBe('page'));
    await waitFor(() => expect(window.location.pathname).toBe('/'));
  });
});

describe('the consent', () => {
  const card = () => within(screen.getByRole('region', { name: '你的同意' }));
  it('says what it is in every state, and what can be done', async () => {
    const seen: Record<string, string[]> = {};
    for (const [name, grant] of Object.entries({
      none: { state: 'none', held: false }, active: ACTIVE, soon: { ...ACTIVE, expiresAt: '2027-01-05T00:00:00Z' }, refused: { state: 'refused', held: false }, revoking: { state: 'revoking', held: false }, held: { ...ACTIVE, held: true },
    } as const)) {
      const r = await page(service({ grant, schedules: [] }));
      expect(card().getByText(/以你的名义运行，用的是你自己的权限，不会更多。需要确认的动作，仍然等你来确认。/), name).toBeTruthy();
      seen[name] = [...card().getAllByRole('button').map((b) => b.textContent!), ...[/有效到 [^。]+/, /不再接受/, /正在身份系统那边收回/, /管理员停用了/, /就不会中断/].map((w) => card().queryByText(w)?.textContent?.match(w)?.[0] ?? '').filter(Boolean)];
      r.unmount();
    }
    expect(seen).toEqual({
      none: ['同意并开启'], active: ['重新同意', '停止授权', '有效到 2027年3月20日'], soon: ['重新同意', '停止授权', '有效到 2027年1月5日', '就不会中断'],
      refused: ['重新同意', '不再接受'], revoking: ['重新同意', '正在身份系统那边收回'], held: ['重新同意', '停止授权', '有效到 2027年3月20日', '管理员停用了'],
    });
  });
  it('goes to the identity provider, only to an address', async () => {
    const svc = service({ grant: { state: 'none', held: false } });
    const p = await page(svc);
    press('同意并开启');
    await waitFor(() => expect(p.navigate).toHaveBeenCalledWith('https://login.example/auth?scope=openid+offline_access'));
    expect(svc.of('POST', GRANT)).toHaveLength(1);
    expect(svc.of('POST', GRANT)[0].body).toBeUndefined();
    p.unmount();
    for (const url of ['javascript:alert(1)', 'data:text/html,x', '//evil.example', 'https://u:p@idp.example/', '', 7]) {
      const bad = service({ grant: { state: 'none', held: false } });
      bad.answer(`POST ${GRANT}`, json({ url }));
      const q = await page(bad);
      press('同意并开启');
      expect((await screen.findByRole('alert')).textContent, String(url)).toBe('没有得到可用的同意页面，请联系管理员。');
      expect(q.navigate).not.toHaveBeenCalled();
      expect(q.container.textContent).not.toContain('evil');
      q.unmount();
    }
  });
  it('says why it could not begin, and can be tried again', async () => {
    const svc = service({ grant: { state: 'none', held: false } });
    svc.answer(`POST ${GRANT}`, refusal(503, 'SCHEDULE_GRANT_UNAVAILABLE', 'https://idp.internal:8443 refused'));
    const p = await page(svc);
    press('同意并开启');
    expect((await screen.findByRole('alert')).textContent).toBe('身份系统没有应答，请稍后再来一次。');
    press('同意并开启');
    await waitFor(() => expect(p.navigate).toHaveBeenCalledTimes(1));
    expect(screen.queryByRole('alert')).toBeNull();
  });
  it('is taken back after a question; the tasks are paused, and the page asks until it is done', async () => {
    const svc = service();
    const p = await page(svc);
    p.confirm.mockResolvedValueOnce(false);
    press('停止授权');
    await pass(0);
    expect(p.confirm).toHaveBeenCalledWith('停止授权？正在运行的任务会结束，所有任务都会暂停。');
    expect(svc.of('DELETE', GRANT)).toHaveLength(0);
    press('停止授权');
    await screen.findByText('正在收回');
    expect(svc.of('DELETE', GRANT)).toHaveLength(1);
    await waitFor(() => expect(p.card('晨报').getByText('等你同意')).toBeTruthy());
    expect(document.activeElement).toBe(screen.getByRole('region', { name: '你的同意' })); // its button is gone
    svc.state.grant = { state: 'none', held: false };
    await pass(4_000);
    expect(card().getByText('还没有同意')).toBeTruthy();
    const n = svc.of('GET', OWN).length;
    await pass(120_000);
    expect(svc.of('GET', OWN)).toHaveLength(n);
  });
});

describe('the list', () => {
  it('says when, how the last time went, and why it is paused with what to do', async () => {
    await page(service({ schedules: [
      schedule({ last: firing() }),
      schedule({ scheduleId: ID(2), name: '周报', app: 'gone', rule: { monthDay: 'last', at: ['18:00'], tz: 'Europe/Berlin' }, nextDue: '2026-12-31T17:00:00Z', last: firing({ status: 'skipped', code: 'still_running', threadId: undefined }) }),
      schedule({ scheduleId: ID(3), name: '三', status: 'paused', pausedCode: 'failures', nextDue: undefined, last: firing({ status: 'failed', code: 'run_failed' }) }),
      schedule({ scheduleId: ID(4), name: '四', status: 'paused', nextDue: undefined, last: firing({ code: 'deleted' }) }),
    ] }));
    const words = (name: string) => screen.getByRole('heading', { name }).closest('li')!;
    const row = (li: HTMLElement) => [...li.querySelectorAll('dl > div')].map((d) => d.textContent);
    expect(words('晨报').textContent).toContain('订单台 · 订单晨报');
    expect(row(words('晨报'))).toEqual(['时间每周一、三、五 08:00', '下次2027年1月1日 周五 08:00', '上次12月31日 周四 08:00已完成打开对话']);
    expect(words('周报').textContent).toContain('现在用不了的动作');
    expect(row(words('周报'))).toEqual(['时间每月最后一天 18:00（中欧时间）', '下次12月31日 周四 18:00（你这里 1月1日 01:00）', '上次12月31日 周四 01:00（你这里 08:00）没有运行上一次还没有结束']);
    expect(words('三').textContent).toContain('已暂停');
    expect(words('三').textContent).toContain('连续失败了 3 次。先看看上次的对话，改好之后再点“恢复”。');
    expect(row(words('三'))).toEqual(['时间每周一、三、五 08:00', '上次12月31日 周四 08:00失败运行出错打开对话']);
    expect(words('四').textContent).toContain('你暂停了它');
    expect(within(words('四')).queryByRole('button', { name: '打开对话' })).toBeNull(); // the conversation was deleted
  });
  it('opens the conversation of the last time; without the chat there is no link', async () => {
    const p = await page(service({ schedules: [schedule({ last: firing() })] }));
    press('打开对话');
    expect(p.onOpenThread).toHaveBeenCalledWith('thr-1');
    p.unmount();
    await page(service({ schedules: [schedule({ last: firing() })] }), { onOpenThread: undefined });
    expect(screen.queryByRole('button', { name: '打开对话' })).toBeNull();
  });
  it('says that there is none, and what cannot be had', async () => {
    const p = await page(service({ schedules: [] }));
    expect(screen.getByText(/还没有定时任务/)).toBeTruthy();
    p.unmount();
    await page(service({ schedules: [] }), { apps: [app([action({ schedulable: false })])] });
    expect(screen.getByText('已安装的应用里，没有你可以定时运行的动作。')).toBeTruthy();
    expect(screen.queryByRole('button', { name: '新建任务' })).toBeNull();
  });
  it('a task that was pointed at and is not there is spoken of', async () => {
    await page(service(), { focus: ID(77) });
    expect(screen.getByText(/没有找到这个任务/).textContent).not.toContain(ID(77));
  });
  it('a list that cannot be read says so and is asked again', async () => {
    const svc = service();
    svc.answer(`GET ${OWN}`, refusal(503, 'HTTP_503', 'http://internal:8080'));
    render(<Schedules api={svc.api} ws={ws} apps={[app()]} ready={{}} confirm={async () => true} notify={never} onReturned={never} />);
    expect((await screen.findByRole('alert')).textContent).toBe('读取定时任务失败：服务暂时不可用，请稍后再试 再试一次');
    press('再试一次');
    await screen.findByRole('heading', { name: '晨报' });
    expect(screen.queryByRole('alert')).toBeNull();
  });
});

describe('the buttons of a task', () => {
  it('pause and resume it, with the version that was read', async () => {
    const svc = service();
    const p = await page(svc);
    press('暂停');
    await screen.findByRole('button', { name: '恢复' });
    expect(svc.of('PATCH', `${OWN}/${ID(1)}`)[0]).toMatchObject({ body: { status: 'paused' }, headers: { 'If-Match': '3', Authorization: 'Bearer tok' } });
    press('恢复');
    await screen.findByRole('button', { name: '暂停' });
    expect(svc.of('PATCH', `${OWN}/${ID(1)}`)[1]).toMatchObject({ body: { status: 'active' }, headers: { 'If-Match': '4' } });
    expect(p.said()).toEqual(['晨报：已暂停', '晨报：已保存，下次 2027年1月1日 周五 08:00']);
  });
  it('one that waits for the consent can be paused; resumed without one, it waits', async () => {
    const svc = service({ grant: { state: 'none', held: false }, schedules: [schedule({ status: 'paused', pausedCode: 'no_grant', nextDue: undefined })] });
    const p = await page(svc);
    expect(p.card('晨报').getByText('等你同意')).toBeTruthy();
    press('暂停');
    await screen.findByRole('button', { name: '恢复' });
    press('恢复');
    await screen.findByRole('button', { name: '暂停' });
    expect(p.notify).toHaveBeenLastCalledWith('晨报：已保存，等你同意之后开始运行', 'info');
  });
  it('a change made elsewhere is told, and the task is read again', async () => {
    const svc = service();
    const p = await page(svc);
    svc.state.schedules = [schedule({ version: 9, name: '改了名' })];
    press('暂停');
    await screen.findByRole('heading', { name: '改了名' });
    expect(p.notify).toHaveBeenCalledWith('暂停失败：它刚刚在别处改过', 'error');
    press('暂停');
    await waitFor(() => expect(svc.of('PATCH', `${OWN}/${ID(1)}`)[1]?.headers['If-Match']).toBe('9'));
  });
  it('delete it after a question, and the keyboard goes on', async () => {
    const svc = service({ schedules: [schedule(), schedule({ scheduleId: ID(2), name: '第二' })] });
    const p = await page(svc);
    p.confirm.mockResolvedValueOnce(false);
    press('删除', p.card('晨报'));
    await pass(0);
    expect(svc.of('DELETE', `${OWN}/${ID(1)}`)).toHaveLength(0);
    press('删除', p.card('晨报'));
    await waitFor(() => expect(screen.queryByRole('heading', { name: '晨报' })).toBeNull());
    expect(p.confirm).toHaveBeenLastCalledWith('删除“晨报”？以后不再运行；已经有的对话会保留。');
    expect(svc.of('DELETE', `${OWN}/${ID(1)}`)).toHaveLength(1);
    expect(document.activeElement).toBe(screen.getByRole('heading', { name: '第二' }).closest('li'));
    svc.state.schedules = []; // deleted elsewhere: gone is what was wanted
    press('删除');
    await waitFor(() => expect(document.activeElement).toBe(screen.getByRole('button', { name: '新建任务' })));
    expect(p.said()).toEqual(['晨报：已删除', '第二：已删除']);
  });
  it('run it now with a key of its own, which a press without an answer keeps', async () => {
    const svc = service();
    const p = await page(svc);
    svc.answer(`POST ${OWN}/${ID(1)}/run`, offline());
    press('现在运行');
    await waitFor(() => expect(p.notify).toHaveBeenCalledWith('没有运行：没有连上服务器，请再试一次', 'error'));
    press('现在运行');
    await screen.findByText('等待开始');
    const [a, b] = svc.of('POST', `${OWN}/${ID(1)}/run`);
    expect(a.headers['Idempotency-Key']).toMatch(/^[0-9a-f-]{36}$/);
    expect(b.headers['Idempotency-Key']).toBe(a.headers['Idempotency-Key']);
    expect(b.body).toBeUndefined();
    svc.state.schedules[0].last = firing({ firingId: ID(901), origin: 'manual' });
    await pass(4_000);
    expect(p.notify).toHaveBeenLastCalledWith('晨报：已完成', 'success');
    press('现在运行');
    await waitFor(() => expect(svc.of('POST', `${OWN}/${ID(1)}/run`)).toHaveLength(3));
    expect(svc.of('POST', `${OWN}/${ID(1)}/run`)[2].headers['Idempotency-Key']).not.toBe(a.headers['Idempotency-Key']);
  });
  it('a refused run is said in words, and its key is not used again', async () => {
    const svc = service();
    const p = await page(svc);
    svc.answer(`POST ${OWN}/${ID(1)}/run`, refusal(409, 'SCHEDULE_LIMIT', 'your scheduled runs of the last 24 hours are used up (20)'));
    press('现在运行');
    await waitFor(() => expect(p.notify).toHaveBeenCalledWith('没有运行：最近 24 小时的运行次数已经用完，请稍后再试', 'error'));
    press('现在运行');
    await waitFor(() => expect(svc.of('POST', `${OWN}/${ID(1)}/run`)).toHaveLength(2));
    const [a, b] = svc.of('POST', `${OWN}/${ID(1)}/run`).map((c) => c.headers['Idempotency-Key']);
    expect(a).not.toBe(b);
  });
  it('say why it cannot run now, and ask nothing', async () => {
    for (const [grant, last, why] of [
      [{ ...ACTIVE, held: true }, undefined, '管理员停用了你的定时任务，请联系管理员'], [{ state: 'none', held: false }, undefined, '还没有有效的同意，请先在上面同意'],
      [{ state: 'refused', held: false }, undefined, '还没有有效的同意，请先在上面同意'], [ACTIVE, firing({ status: 'running' }), '它正在运行'],
    ] as const) {
      const svc = service({ grant, schedules: [schedule({ last })] });
      const p = await page(svc);
      const button = screen.getByRole('button', { name: '现在运行' });
      expect(button.getAttribute('aria-disabled'), why).toBe('true');
      fireEvent.click(button);
      expect(p.notify).toHaveBeenLastCalledWith(why, 'info');
      expect(svc.calls.filter((c) => c.method === 'POST')).toEqual([]);
      p.unmount();
    }
  });
  it('held by an administrator: nothing new, nothing resumed, and the tasks say that they will not run', async () => {
    const svc = service({ grant: { ...ACTIVE, held: true }, schedules: [schedule(), schedule({ scheduleId: ID(2), name: '停着', status: 'paused', nextDue: undefined })] });
    const p = await page(svc);
    expect((screen.getByRole('button', { name: '新建任务' }) as HTMLButtonElement).disabled).toBe(true);
    expect(p.card('晨报').getByText('被停用')).toBeTruthy();
    expect(p.card('晨报').getByText(/恢复之前不会运行/)).toBeTruthy();
    press('恢复');
    expect(p.notify).toHaveBeenLastCalledWith('管理员停用了你的定时任务，请联系管理员', 'info');
    expect(svc.calls.filter((c) => c.method !== 'GET')).toEqual([]);
  });
  it('one that has to be filled in anew is edited, not resumed; one that is being erased neither', async () => {
    const p = await page(service({ schedules: [schedule({ status: 'paused', pausedCode: 'invalid_input' }), schedule({ scheduleId: ID(2), name: '第二', status: 'paused', pausedCode: 'erased' })] }));
    for (const n of ['晨报', '第二']) expect(p.card(n).queryByRole('button', { name: '恢复' }), n).toBeNull();
  });
});

describe('while something runs', () => {
  const running = () => [schedule({ nextDue: undefined, last: firing({ status: 'running' }) })];
  it('the list is asked ever less often, and no more once it has ended', async () => {
    const svc = service({ schedules: running() });
    await page(svc);
    const at: number[] = [];
    let n = svc.of('GET', OWN).length;
    for (let s = 1; s <= 80; s++) { await pass(1_000); const m = svc.of('GET', OWN).length; if (m > n) at.push(s); n = m; }
    const gaps = at.map((s, i) => s - (at[i - 1] ?? 0));
    expect(gaps.slice(0, 2).every((g) => g >= 3 && g <= 4)).toBe(true);
    expect(Math.max(...gaps)).toBeLessThanOrEqual(21);
    expect(at.length).toBeLessThan(10);
    svc.state.schedules = [schedule({ nextDue: undefined, last: firing() })];
    await pass(21_000);
    expect(screen.getByText('已完成')).toBeTruthy();
    n = svc.of('GET', OWN).length;
    await pass(300_000);
    expect(svc.of('GET', OWN)).toHaveLength(n);
  });
  it('nothing is asked while the page is hidden; seen again, it asks at once', async () => {
    const svc = service({ schedules: running() });
    await page(svc);
    const n = svc.of('GET', OWN).length;
    show(false);
    await pass(300_000);
    expect(svc.of('GET', OWN)).toHaveLength(n);
    show(true);
    await pass(0);
    expect(svc.of('GET', OWN)).toHaveLength(n + 1);
  });
  it('nor when it was opened in the background, or left while an answer was on its way', async () => {
    show(false);
    const svc = service({ schedules: running() });
    await page(svc);
    const n = svc.of('GET', OWN).length;
    await pass(300_000);
    expect(svc.of('GET', OWN)).toHaveLength(n);
    let answer!: () => void;
    svc.answer(`GET ${OWN}`, () => new Promise<Response>((r) => { answer = () => r(json({ schedules: running() })); }));
    show(true);
    await pass(0);
    show(false);
    answer();
    await pass(300_000);
    expect(svc.of('GET', OWN)).toHaveLength(n + 1);
  });
  it('nothing is asked after the page was left', async () => {
    const svc = service({ schedules: running() });
    const p = await page(svc);
    p.unmount();
    const n = svc.calls.length;
    await pass(300_000);
    show(true);
    await pass(0);
    expect(svc.calls).toHaveLength(n);
  });
  it('nothing is asked before the next task is due, and then until it is over', async () => {
    const svc = service({ schedules: [schedule({ nextDue: new Date(NOW + 60_000).toISOString() })] });
    await page(svc);
    const n = svc.of('GET', OWN).length;
    await pass(55_000);
    expect(svc.of('GET', OWN)).toHaveLength(n);
    svc.state.schedules = [schedule({ nextDue: '2027-01-04T00:00:00Z', last: firing({ status: 'running' }) })];
    await pass(10_000);
    expect(screen.getByText('运行中')).toBeTruthy();
  });
  it('an old answer does not undo what was changed since', async () => {
    const svc = service({ schedules: running() });
    await page(svc);
    let late!: () => void;
    const old = JSON.parse(JSON.stringify(svc.state.schedules)) as unknown;
    svc.answer(`GET ${OWN}`, () => new Promise((done) => { late = () => done(json({ schedules: old })); }));
    await pass(3_100); // this list is on its way
    press('暂停');
    await screen.findByRole('button', { name: '恢复' });
    await act(async () => { late(); await vi.advanceTimersByTimeAsync(0); });
    expect(screen.getByRole('button', { name: '恢复' })).toBeTruthy();
  });
});

describe('the history', () => {
  it('is asked for when it is opened, each time with its result and its conversation', async () => {
    const svc = service({ schedules: [schedule({ last: firing() })], firings: [firing(), firing({ firingId: ID(3), dueAt: '2026-12-30T00:00:00Z', status: 'skipped', code: 'missed', threadId: undefined }), firing({ firingId: ID(4), dueAt: '2026-12-29T09:30:00Z', origin: 'manual', code: 'cancelled', threadId: 'thr-4' })] });
    const p = await page(svc);
    expect(svc.of('GET', `${OWN}/${ID(1)}/firings`)).toHaveLength(0);
    const button = screen.getByRole('button', { name: '运行记录' });
    expect(button.getAttribute('aria-expanded')).toBe('false');
    fireEvent.click(button);
    const log = within(await screen.findByRole('group', { name: '运行记录' }));
    await waitFor(() => expect(log.getAllByRole('listitem').map((l) => l.textContent)).toEqual(['12月31日 周四 08:00已完成打开对话', '12月30日 周三 08:00没有运行那时服务不可用，错过了', '12月29日 周二 17:30，手动已取消打开对话']));
    expect(button.getAttribute('aria-expanded')).toBe('true');
    fireEvent.click(log.getAllByRole('button', { name: '打开对话' })[1]);
    expect(p.onOpenThread).toHaveBeenCalledWith('thr-4');
    svc.state.schedules[0].last = undefined;
    fireEvent.click(button);
    expect(screen.queryByRole('group', { name: '运行记录' })).toBeNull();
  });
  it('is read again when there is a new time, and says when it cannot be read', async () => {
    const svc = service({ schedules: [schedule({ nextDue: undefined, last: firing({ status: 'running' }) })] });
    await page(svc);
    svc.answer(`GET ${OWN}/${ID(1)}/firings`, offline());
    press('运行记录');
    expect((await screen.findByRole('alert')).textContent).toBe('读取运行记录失败：没有连上服务器，请再试一次 再试一次');
    press('再试一次');
    await waitFor(() => expect(svc.of('GET', `${OWN}/${ID(1)}/firings`)).toHaveLength(2));
    svc.state.schedules = [schedule({ nextDue: undefined, last: firing() })];
    await pass(4_000);
    await waitFor(() => expect(svc.of('GET', `${OWN}/${ID(1)}/firings`)).toHaveLength(3));
  });
});
