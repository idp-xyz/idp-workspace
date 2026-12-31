import { useCallback, useEffect, useState } from 'react';
import type { Ref } from 'react';
import type { schedulesOf } from './schedulesApi.ts';
import { momentWords } from './scheduleTime.ts';
import { firingState, goesOn, pausedWords, ruleWords, scheduleError, waitsForConsent } from './scheduleWords.ts';
import type { Schedule, ScheduleFiring, ScheduleGrant } from './types.ts';

// One scheduled task (ADR-0001 D130, D131, D133): when it runs, how the last time went, why it is paused, and what the member can do. Its name is the
// member's own text; everything else is said from codes.

export interface ScheduleCardProps {
  s: Schedule;
  /** what runs: the app's and the action's titles; '' when they are not known here */
  what: string;
  grant: ScheduleGrant;
  busy: boolean;
  /** the task an address or an inbox item points at */
  marked: boolean;
  calls: ReturnType<typeof schedulesOf>;
  ref?: Ref<HTMLLIElement>;
  onRun(): void;
  onPause(): void;
  onResume(): void;
  onEdit(): void;
  onDelete(): void;
  onOpenThread?(threadId: string): void;
}

/** why a task cannot be run now; '' when it can */
export function runRefusal(s: Schedule, grant: ScheduleGrant): string {
  if (grant.held) return '管理员停用了你的定时任务，请联系管理员';
  if (grant.state !== 'active') return '还没有有效的同意，请先在上面同意';
  return goesOn(s.last) ? '它正在运行' : '';
}

function badgeOf(s: Schedule, held: boolean): [string, string] {
  if (s.status !== 'active') return waitsForConsent(s.pausedCode) ? ['等你同意', 'state warn'] : ['已暂停', s.pausedCode ? 'state warn' : 'state'];
  return held ? ['被停用', 'state warn'] : ['启用中', 'state done'];
}

export function ScheduleCard({ s, what, grant, busy, marked, calls, ref, onRun, onPause, onResume, onEdit, onDelete, onOpenThread }: ScheduleCardProps) {
  const [open, setOpen] = useState(false);
  const [badge, tone] = badgeOf(s, grant.held);
  const paused = pausedWords(s);
  const refusal = runRefusal(s, grant);
  const past = s.nextDue !== undefined && Date.parse(s.nextDue) <= Date.now();
  return (
    <li ref={ref} tabIndex={-1} className={marked ? 'focus' : undefined} aria-current={marked ? 'true' : undefined} aria-busy={busy}>
      <div className="head"><h3>{s.name}</h3><span className={tone}>{badge}</span></div>
      {what && <p className="muted">{what}</p>}
      <dl>
        <div><dt>时间</dt><dd>{ruleWords(s.rule)}</dd></div>
        {s.status === 'active' && s.nextDue && <div><dt>下次</dt><dd>{past ? '马上开始' : momentWords(s.nextDue, s.rule.tz)}{grant.held && '，恢复之前不会运行'}</dd></div>}
        {s.last && <div><dt>上次</dt><dd><Firing f={s.last} tz={s.rule.tz} onOpen={onOpenThread} /></dd></div>}
      </dl>
      {paused && <p className={s.pausedCode ? 'reason' : 'muted'}>{paused}</p>}
      <div className="actions" role="group" aria-label={s.name}>
        {/* not disabled but aria-disabled: the keyboard stays on it while it runs, and a press says why it does nothing */}
        <button className="secondary" aria-disabled={refusal !== ''} onClick={onRun}>现在运行</button>
        {s.status === 'active' || waitsForConsent(s.pausedCode)
          ? <button key="switch" className="secondary" onClick={onPause}>暂停</button>
          : s.pausedCode !== 'invalid_input' && s.pausedCode !== 'erased' && <button key="switch" className="secondary" aria-disabled={grant.held} onClick={onResume}>恢复</button>}
        <button className={s.pausedCode === 'invalid_input' ? undefined : 'secondary'} onClick={onEdit}>编辑</button>
        <span className="more">
          <button className="ghost" aria-expanded={open} onClick={() => setOpen((o) => !o)}>运行记录</button>
          <button className="ghost danger" onClick={onDelete}>删除</button>
        </span>
      </div>
      {open && <History s={s} calls={calls} onOpenThread={onOpenThread} />}
    </li>
  );
}

/** one time a task was due: when, how it went, and its conversation */
function Firing({ f, tz, onOpen }: { f: ScheduleFiring; tz: string; onOpen?(threadId: string): void }) {
  const { word, tone, why } = firingState(f);
  const byHand = f.origin === 'manual';
  return (
    <span className="firing">
      <span className="when">{momentWords(f.dueAt, byHand ? undefined : tz)}{byHand && '，手动'}</span>
      <span className={tone}>{word}</span>
      {why && <span className="muted">{why}</span>}
      {f.threadId && f.code !== 'deleted' && onOpen && <button className="link" onClick={() => onOpen(f.threadId!)}>打开对话</button>}
    </span>
  );
}

/** the last fifty times, read when they are asked for and again when there is a new one */
function History({ s, calls, onOpenThread }: Pick<ScheduleCardProps, 's' | 'calls' | 'onOpenThread'>) {
  const [list, setList] = useState<ScheduleFiring[] | null>(null);
  const [error, setError] = useState('');
  const load = useCallback(() => {
    let on = true;
    calls.firings(s.scheduleId).then((l) => { if (on) { setList(l); setError(''); } }, (e) => { if (on) setError(scheduleError(e, '读取运行记录失败')); });
    return () => { on = false; };
  }, [calls, s.scheduleId]);
  useEffect(load, [load, s.last?.firingId, s.last?.status]);
  return (
    <div className="history" role="group" aria-label="运行记录">
      {error ? <p className="error" role="alert">{error} <button className="link" onClick={load}>再试一次</button></p>
        : list === null ? <p className="muted" role="status">加载中…</p>
        : list.length === 0 ? <p className="muted">还没有运行过。</p>
        : <ol>{list.map((f) => <li key={f.firingId}><Firing f={f} tz={s.rule.tz} onOpen={onOpenThread} /></li>)}</ol>}
      {list !== null && list.length >= 50 && <p className="muted">只显示最近 50 次。</p>}
    </div>
  );
}
