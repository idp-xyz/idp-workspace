import { useCallback, useEffect, useState } from 'react';
import type { Api } from './api.ts';
import { lookup } from './classes.ts';
import { allSchedules, holdMember } from './schedulesApi.ts';
import { momentWords } from './scheduleTime.ts';
import { GRANT_CLASS, GRANT_WORD, firingState, scheduleError } from './scheduleWords.ts';
import './schedules.css';
import type { ScheduleAdminView, ScheduleMember, Workspace } from './types.ts';

// What an administrator sees of the scheduled tasks (ADR-0001 D132, D133): who, in which state, when and how often. The service gives neither names nor
// words of a task, and the page has no place for them. The one thing that can be done is to stop a member's tasks, and to let them go on.

/** why a task is paused, said of somebody else */
export const WHY: Record<string, string> = {
  no_grant: '还没有同意', grant_refused: '授权已失效', grant_expired: '授权已到期', not_member: '不再是成员', forbidden: '没有需要的角色', app_gone: '应用已卸下', app_revoked: '版本已撤销',
  not_schedulable: '动作不能再定时', invalid_input: '内容不再适用', failures: '连续失败', erased: '资料正在清除',
};

export interface AdminSchedulesProps {
  api: Api;
  workspaces: Workspace[];
  confirm(question: string): Promise<boolean>;
  notify(message: string, level: string): void;
}

export default function AdminSchedules({ api, workspaces, confirm, notify }: AdminSchedulesProps) {
  const [view, setView] = useState<ScheduleAdminView | null>(null);
  const [error, setError] = useState('');
  const [busy, setBusy] = useState('');
  const load = useCallback(() => allSchedules(api).then((v) => { setView(v); setError(''); }, (e) => setError(scheduleError(e, '读取定时任务失败'))), [api]);
  useEffect(() => { void load(); }, [load]);
  const hold = async (m: ScheduleMember) => {
    if (!m.held && !(await confirm(`暂停 ${m.subject} 的定时任务？正在运行的会取消，到了时间也不再运行，直到你恢复。`))) return;
    setBusy(m.subject);
    try {
      await holdMember(api, m.subject, !m.held);
      notify(m.held ? `已恢复 ${m.subject} 的定时任务` : `已暂停 ${m.subject} 的定时任务`, 'success');
    } catch (e) {
      notify(scheduleError(e, m.held ? '恢复失败' : '暂停失败'), 'error');
    }
    await load(); // the service's answer is the truth
    setBusy('');
  };
  if (!view) return error ? <p className="error" role="alert">{error}</p> : <p className="muted" role="status">加载中…</p>;
  const placeOf = (id: string) => workspaces.find((w) => w.workspaceId === id)?.displayName ?? '别的工作空间';
  return (
    <>
      <h2>使用定时任务的成员</h2>
      {error && <p className="error" role="alert">{error}</p>}
      {view.members.length === 0 ? <p className="empty">还没有人用定时任务。</p> : (
        <div className="table"><table>
          <thead><tr><th>成员</th><th>同意</th><th>启用中的任务</th><th>近 24 小时运行</th><th className="actions" /></tr></thead>
          <tbody>
            {view.members.map((m) => (
              <tr key={m.subject}>
                <td>{m.subject}</td>
                <td><span className={lookup(GRANT_CLASS, m.grant, 'state')}>{lookup(GRANT_WORD, m.grant, '状态不明')}</span>{m.held && <> <span className="state warn">已暂停</span></>}</td>
                <td>{m.active}</td>
                <td>{m.started}</td>
                <td className="actions"><button className={m.held ? 'secondary' : 'ghost danger hold'} aria-label={`${m.held ? '恢复' : '暂停'} ${m.subject} 的定时任务`} aria-disabled={busy !== ''} onClick={() => { if (!busy) void hold(m); }}>{m.held ? '恢复' : '暂停此人的定时任务'}</button></td>
              </tr>
            ))}
          </tbody>
        </table></div>
      )}
      <h2>所有定时任务</h2>
      <p className="muted">这里看不到任务的名字和内容，那是成员自己的。</p>
      {view.schedules.length === 0 ? <p className="empty">还没有定时任务。</p> : (
        <div className="table"><table>
          <thead><tr><th>成员</th><th>工作空间</th><th>应用与动作</th><th>状态</th><th>下次</th><th>上次</th><th>连续失败</th><th>近 24 小时</th></tr></thead>
          <tbody>
            {view.schedules.map((s) => {
              const last = s.lastStatus && firingState({ status: s.lastStatus });
              return (
                <tr key={s.scheduleId}>
                  <td>{s.subject}</td>
                  <td>{placeOf(s.workspaceId)}</td>
                  <td>{s.app} / {s.action}</td>
                  <td><span className={s.status === 'active' ? 'state done' : s.pausedCode ? 'state warn' : 'state'}>{s.status === 'active' ? '启用中' : `已暂停${s.pausedCode ? `：${lookup(WHY, s.pausedCode, '原因不明')}` : ''}`}</span></td>
                  <td className="when">{s.nextDue ? momentWords(s.nextDue) : '—'}</td>
                  <td><span className="when">{s.lastDue ? momentWords(s.lastDue) : '—'}</span>{last && <> <span className={last.tone}>{last.word}</span></>}</td>
                  <td>{s.failures}</td>
                  <td>{s.started}</td>
                </tr>
              );
            })}
          </tbody>
        </table></div>
      )}
    </>
  );
}
