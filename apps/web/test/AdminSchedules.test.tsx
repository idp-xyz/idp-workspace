// What an administrator sees and does of the scheduled tasks (ADR-0001 D132, D133).
import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { WHY } from '../src/AdminSchedules.tsx';
import { App } from '../src/App.tsx';
import type { ScheduleAdminView } from '../src/types.ts';
import { ID, NOW, refusal, service } from './schedulesDouble.ts';

const view = (): ScheduleAdminView => ({
  members: [{ subject: 'zoe', grant: 'active', held: false, active: 2, started: 5 }, { subject: 'a/b c', grant: 'refused', held: true, active: 0, started: 0 }],
  schedules: [
    { scheduleId: ID(1), workspaceId: 'w1', subject: 'zoe', app: 'orders', action: 'order.review', status: 'active', nextDue: '2026-12-31T16:00:00Z', lastDue: '2026-12-31T00:00:00Z', lastStatus: 'done', failures: 0, started: 5, createdAt: '2026-12-01T00:00:00Z' },
    { scheduleId: ID(2), workspaceId: 'w9', subject: 'a/b c', app: 'orders', action: 'order.late', status: 'paused', pausedCode: 'failures', lastDue: '2026-12-30T00:00:00Z', lastStatus: 'failed', failures: 3, started: 1, createdAt: '2026-12-01T00:00:00Z' },
  ],
});
const rows = (n: number) => within(screen.getAllByRole('table')[n]).getAllByRole('row').slice(1).map((r) => within(r).getAllByRole('cell').map((c) => c.textContent));
const HOLD = (s: string) => `/v1/admin/schedules/members/${s}`;

async function open(svc: ReturnType<typeof service>) {
  const r = render(<App api={svc.api} />);
  fireEvent.click(await screen.findByRole('button', { name: '管理' }));
  fireEvent.click(await screen.findByRole('tab', { name: '定时任务' }));
  return r;
}
beforeEach(() => { vi.stubEnv('TZ', 'Asia/Shanghai'); vi.useFakeTimers({ now: NOW, shouldAdvanceTime: true }); });
afterEach(() => { vi.useRealTimers(); vi.unstubAllEnvs(); vi.restoreAllMocks(); });

describe('the administrator\'s view', () => {
  it('says who, in which state, when and how often', async () => {
    await open(service({ me: { roles: ['ws-admin'] }, admin: view() }));
    await screen.findByRole('heading', { name: '所有定时任务' });
    expect(rows(0)).toEqual([['zoe', '有效', '2', '5', '暂停此人的定时任务'], ['a/b c', '已失效 管理员已暂停', '0', '0', '恢复']]);
    expect(rows(1)).toEqual([['zoe', 'Ops', 'orders / order.review', '启用中', '2027年1月1日 周五 00:00', '12月31日 周四 08:00 已完成', '0', '5'], ['a/b c', '别的工作空间', 'orders / order.late', '已暂停：连续失败', '—', '12月30日 周三 08:00 失败', '3', '1']]);
  });
  it('has a word for every reason of the contract', () => {
    const { $defs } = JSON.parse(readFileSync(join(process.cwd(), '../../api/contracts/schema.json'), 'utf8')) as { $defs: Record<string, { properties: Record<string, { enum: string[] }> }> };
    expect(Object.keys(WHY).sort()).toEqual([...$defs.Schedule.properties.pausedCode.enum].sort());
  });
  it('stops a member\'s tasks after a question, and lets them go on without one', async () => {
    const svc = service({ me: { roles: ['ws-admin'] }, admin: view() });
    const ask = vi.spyOn(window, 'confirm').mockReturnValueOnce(false).mockReturnValue(true);
    await open(svc);
    fireEvent.click(await screen.findByRole('button', { name: '暂停 zoe 的定时任务' }));
    await waitFor(() => expect(ask).toHaveBeenCalledWith('暂停 zoe 的定时任务？正在运行的会取消，到了时间也不再运行，直到你恢复。'));
    expect(svc.of('PUT', HOLD('zoe'))).toHaveLength(0);
    fireEvent.click(screen.getByRole('button', { name: '暂停 zoe 的定时任务' }));
    await screen.findByRole('button', { name: '恢复 zoe 的定时任务' });
    expect(svc.of('PUT', HOLD('zoe'))[0].body).toEqual({ held: true });
    expect(await screen.findByText('已暂停 zoe 的定时任务')).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: '恢复 a/b c 的定时任务' }));
    await screen.findByRole('button', { name: '暂停 a/b c 的定时任务' });
    expect(svc.of('PUT', HOLD('a%2Fb%20c'))[0].body).toEqual({ held: false }); // a subject is one part of the path, whatever is in it
    expect(ask).toHaveBeenCalledTimes(2);
  });
  it('says what went wrong, without the service\'s words', async () => {
    const svc = service({ me: { roles: ['ws-admin'] }, admin: view() });
    svc.answer(`PUT ${HOLD('zoe')}`, refusal(503, 'HTTP_503', 'http://internal:8080'));
    vi.spyOn(window, 'confirm').mockReturnValue(true);
    await open(svc);
    fireEvent.click(await screen.findByRole('button', { name: '暂停 zoe 的定时任务' }));
    expect(await screen.findByText('暂停失败：服务暂时不可用，请稍后再试')).toBeTruthy();
    expect(screen.getByRole('button', { name: '暂停 zoe 的定时任务' }).getAttribute('aria-disabled')).toBe('false');
  });
  it('is not there when the service has no scheduled tasks', async () => {
    const svc = service({ me: { roles: ['ws-admin'], schedules: false } });
    render(<App api={svc.api} />);
    fireEvent.click(await screen.findByRole('button', { name: '管理' }));
    await screen.findByRole('tab', { name: '审计' });
    expect(screen.queryByRole('tab', { name: '定时任务' })).toBeNull();
    expect(svc.calls.filter((c) => /schedules/.test(c.path))).toEqual([]);
  });
  it('nobody has one yet', async () => {
    await open(service({ me: { roles: ['ws-admin'] } }));
    expect(await screen.findByText('还没有人用定时任务。')).toBeTruthy();
    expect(screen.getByText('还没有定时任务。')).toBeTruthy();
  });
});
