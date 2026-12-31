import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react';
import { ApiError } from './api.ts';
import type { Api } from './api.ts';
import { keepAsking } from './keepAsking.ts';
import { launchable, schedulable, useRoles } from './Launcher.tsx';
import type { ScheduleDraft } from './Launcher.tsx';
import { ScheduleCard, runRefusal } from './ScheduleCard.tsx';
import { ConsentCallback, ConsentCard } from './ScheduleConsent.tsx';
import { ScheduleForm } from './ScheduleForm.tsx';
import type { ConsentReturn } from './schedulePath.ts';
import { consentOf, schedulesOf } from './schedulesApi.ts';
import { momentWords } from './scheduleTime.ts';
import { firingWords, goesOn, scheduleError } from './scheduleWords.ts';
import type { InstalledApp, Schedule, ScheduleGrant, Workspace } from './types.ts';
import './schedules.css';

// "定时任务" (ADR-0001 D129 to D133): agents that run at times the member sets, while they are away. On top the consent, below the member's own tasks of this
// workspace. The service is the truth: after every change, and while something runs, the list is read again. Loaded when it is first opened.

export interface SchedulesProps {
  api: Api;
  ws: Workspace | null;
  apps: InstalledApp[];
  /** what /v1/me made of the present token; null until it has taken one */
  ready: unknown;
  confirm(question: string): Promise<boolean>;
  notify(message: string, level: string): void;
  /** the task an address or an inbox item points at: shown first and marked */
  focus?: string;
  /** a new task, begun in the launcher */
  draft?: ScheduleDraft | null;
  onDraftTaken?(): void;
  onOpenThread?(threadId: string): void;
  /** the identity provider's redirect has come back: the page finishes the consent first */
  returned?: ConsentReturn | null;
  onReturned(): void;
  /** where the browser goes to consent (a stand-in in tests) */
  navigate?(url: string): void;
}

const goTo = (url: string) => window.location.assign(url);

export default function Schedules({ returned, onReturned, ready, navigate = goTo, ...page }: SchedulesProps) {
  if (returned) return <ConsentCallback api={page.api} params={returned} ready={ready} onDone={onReturned} navigate={navigate} />;
  return page.ws ? <Page key={page.ws.name} {...page} ws={page.ws} navigate={navigate} /> : null;
}

const DAY = 86_400_000;

function Page({ api, ws, apps, confirm, notify, focus, draft, onDraftTaken, onOpenThread, navigate }: Omit<SchedulesProps, 'returned' | 'onReturned' | 'ready' | 'ws'> & { ws: Workspace; navigate(url: string): void }) {
  const calls = useMemo(() => schedulesOf(api, ws.name), [api, ws.name]);
  const roles = useRoles(api, ws);
  const [grant, setGrant] = useState<ScheduleGrant | null>(null);
  const [items, setItems] = useState<Schedule[] | null>(null);
  const [error, setError] = useState('');
  const [form, setForm] = useState<{ edit?: Schedule; draft?: ScheduleDraft; n: number } | null>(null);
  const [busy, setBusy] = useState<string[]>([]);

  // an answer that was asked for before a newer one came, or before something was changed here, is old
  const asked = useRef(0), shown = useRef(0);
  const load = useCallback(async () => {
    const n = ++asked.current;
    try {
      const [list, g] = await Promise.all([calls.list(), consentOf(api).read()]);
      if (n < shown.current) return;
      shown.current = n;
      setItems(list);
      setGrant(g);
      setError('');
    } catch (e) {
      if (n >= shown.current) setError(scheduleError(e, '读取定时任务失败'));
    }
  }, [api, calls]);
  useEffect(() => { void load(); }, [load]);
  const put = (s: Schedule) => {
    shown.current = ++asked.current;
    setItems((cur) => (!cur ? cur : cur.some((x) => x.scheduleId === s.scheduleId) ? cur.map((x) => (x.scheduleId === s.scheduleId ? s : x)) : [s, ...cur]));
  };

  // while something goes on, or a consent is being taken back, the list is asked again; else once the next task is due
  const live = [...(items ?? []).filter((s) => goesOn(s.last)).map((s) => s.last!.firingId), grant?.state === 'revoking' ? 'revoking' : ''].join('');
  const next = Math.min(...(items ?? []).map((s) => Date.parse(s.nextDue ?? '')).filter(Number.isFinite));
  useEffect(() => {
    if (live) return keepAsking(load);
    const wait = next - Date.now();
    return wait < DAY ? keepAsking(load, Math.max(0, wait) + 2_000) : undefined;
  }, [live, next, load]);

  // what was started here is told when it has ended: the member may be reading something else
  const started = useRef(new Set<string>());
  useEffect(() => {
    for (const s of items ?? []) {
      if (!s.last || goesOn(s.last) || !started.current.delete(s.last.firingId)) continue;
      notify(`${s.name}：${firingWords(s.last)}`, s.last.status === 'done' ? 'success' : 'error');
    }
  }, [items, notify]);

  // where the keyboard goes after something was made, changed or deleted: to a task's card, or ('') to the button for a new one
  const cards = useRef(new Map<string, HTMLLIElement>());
  const newButton = useRef<HTMLButtonElement>(null);
  const place = useRef<string | null>(null);
  useLayoutEffect(() => {
    if (place.current === null || form) return;
    const el = place.current ? cards.current.get(place.current) : newButton.current;
    if (el) { place.current = null; el.focus(); }
  });
  const found = focus !== undefined && items?.some((s) => s.scheduleId === focus);
  useEffect(() => { if (found) cards.current.get(focus)?.scrollIntoView?.({ block: 'center' }); }, [found, focus]);

  const forms = useRef(0);
  const openForm = useCallback((f: { edit?: Schedule; draft?: ScheduleDraft }) => setForm({ ...f, n: ++forms.current }), []);
  useEffect(() => { if (draft) { openForm({ draft }); onDraftTaken?.(); } }, [draft, openForm, onDraftTaken]);
  const close = (to: string) => { place.current = to; setForm(null); };

  /** one call about one task: a second one waits its turn, a refusal is said, and the service's list is read again */
  const running = useRef(new Set<string>());
  const act = async (s: Schedule, what: string, call: () => Promise<unknown>) => {
    if (running.current.has(s.scheduleId)) return;
    running.current.add(s.scheduleId);
    setBusy([...running.current]);
    try { await call(); } catch (e) { notify(scheduleError(e, what), 'error'); }
    running.current.delete(s.scheduleId);
    setBusy([...running.current]);
    void load();
  };
  const keys = useRef(new Map<string, string>());
  const run = (s: Schedule) => {
    const refusal = runRefusal(s, grant!);
    if (refusal) { notify(refusal, 'info'); return; }
    void act(s, '没有运行', async () => {
      const key = keys.current.get(s.scheduleId) ?? crypto.randomUUID();
      keys.current.set(s.scheduleId, key); // without an answer the next press carries the same key: it may have been started
      try {
        const f = await calls.runNow(s.scheduleId, key);
        keys.current.delete(s.scheduleId);
        started.current.add(f.firingId);
        put({ ...s, last: f });
        notify(`${s.name}：已开始`, 'success');
      } catch (e) {
        if (e instanceof ApiError) keys.current.delete(s.scheduleId);
        throw e;
      }
    });
  };
  const pause = (s: Schedule) => act(s, '暂停失败', async () => { put(await calls.change(s.scheduleId, s.version, { status: 'paused' })); notify(`${s.name}：已暂停`, 'success'); });
  const resume = (s: Schedule) => {
    if (grant!.held) { notify(runRefusal(s, grant!), 'info'); return; }
    void act(s, '恢复失败', async () => { const r = await calls.change(s.scheduleId, s.version, { status: 'active' }); put(r); notify(savedWords(r), r.status === 'active' ? 'success' : 'info'); });
  };
  const remove = async (s: Schedule) => {
    if (!(await confirm(`删除“${s.name}”？以后不再运行；已经有的对话会保留。`))) return;
    void act(s, '删除失败', async () => {
      try { await calls.remove(s.scheduleId); } catch (e) { if (!(e instanceof ApiError && e.code === 'NOT_FOUND')) throw e; } // gone is what was wanted
      const i = order.findIndex((x) => x.scheduleId === s.scheduleId);
      place.current = (order[i + 1] ?? order[i - 1])?.scheduleId ?? '';
      shown.current = ++asked.current;
      setItems((cur) => cur?.filter((x) => x.scheduleId !== s.scheduleId) ?? cur);
      notify(`${s.name}：已删除`, 'success');
    });
  };
  /** the form is to show what the service has now */
  const again = async (s: Schedule) => {
    try { const now = await calls.get(s.scheduleId); put(now); openForm({ edit: now }); } catch (e) { notify(scheduleError(e, '读取失败'), 'error'); close(''); void load(); }
  };

  if (items === null || grant === null || roles === undefined) return error ? <p className="error" role="alert">{error} <button className="link" onClick={() => void load()}>再试一次</button></p> : <p className="muted" role="status">加载中…</p>;
  const offered = apps.flatMap((app) => launchable(app, roles).filter(schedulable).map((contract) => ({ app, contract })));
  const whatOf = (s: Schedule) => {
    const app = apps.find((a) => a.manifest.name === s.app)?.manifest, action = app?.actions.find((a) => a.name === s.action);
    return app && action ? `${app.title} · ${action.title}` : apps.length ? '现在用不了的动作' : '';
  };
  const order = found ? [...items.filter((s) => s.scheduleId === focus), ...items.filter((s) => s.scheduleId !== focus)] : items;
  return (
    <div className="schedules">
      <ConsentCard api={api} grant={grant} confirm={confirm} notify={notify} navigate={navigate} onStopped={(g) => { shown.current = ++asked.current; setGrant(g); void load(); }} />
      {error && <p className="error" role="alert">{error}</p>}
      {form ? (
        <ScheduleForm key={form.n} calls={calls} offered={offered} edit={form.edit} draft={form.draft} title={form.edit && whatOf(form.edit)} grant={grant}
          onSaved={(s) => { put(s); close(s.scheduleId); notify(savedWords(s), 'success'); void load(); }}
          onMade={() => { close(''); notify('这个任务刚才已经建好了，请看下面的列表', 'info'); void load(); }}
          onReload={() => void again(form.edit!)} onCancel={() => close(form.edit?.scheduleId ?? '')} />
      ) : (
        <section aria-labelledby="schedules-title">
          <div className="bar"><h2 id="schedules-title">我的任务</h2>{offered.length > 0 && <button ref={newButton} disabled={grant.held} onClick={() => openForm({})}>新建任务</button>}</div>
          {focus && !found && <p className="notice warn" role="status">没有找到这个任务。它可能已经删除，或者在另一个工作空间里。</p>}
          {items.length === 0
            ? <p className="empty">{offered.length > 0 ? '还没有定时任务。选一个助手的动作，定好时间，到时候它会替你运行，结果放进收件箱。' : '已安装的应用里，没有你可以定时运行的动作。'}</p>
            : (
              <ul className="schedule-list">
                {order.map((s) => (
                  <ScheduleCard key={s.scheduleId} s={s} what={whatOf(s)} grant={grant} busy={busy.includes(s.scheduleId)} marked={s.scheduleId === focus} calls={calls}
                    ref={(el) => { if (el) cards.current.set(s.scheduleId, el); else cards.current.delete(s.scheduleId); }}
                    onRun={() => run(s)} onPause={() => void pause(s)} onResume={() => resume(s)} onEdit={() => openForm({ edit: s })} onDelete={() => void remove(s)} onOpenThread={onOpenThread} />
                ))}
              </ul>
            )}
        </section>
      )}
    </div>
  );
}

/** what became of a task that was saved or resumed */
const savedWords = (s: Schedule): string => `${s.name}：${s.status === 'active' ? `已保存${s.nextDue ? `，下次 ${momentWords(s.nextDue, s.rule.tz)}` : ''}` : s.pausedCode === 'no_grant' ? '已保存，等你同意之后开始运行' : '已保存'}`;
