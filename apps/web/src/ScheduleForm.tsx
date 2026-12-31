import { useEffect, useId, useMemo, useRef, useState } from 'react';
import type { FormEvent, ReactNode } from 'react';
import { ApiError } from './api.ts';
import { FieldInput, buildInput, fieldsOf } from './Launcher.tsx';
import type { Field, ScheduleDraft, Value } from './Launcher.tsx';
import type { ScheduleChange, schedulesOf } from './schedulesApi.ts';
import { MOST_TIMES, hereZone, isHere, momentWords, nextTime, ruleProblem, zoneList, zoneWords } from './scheduleTime.ts';
import { EVERY_DAY, WORKDAYS, dayName, scheduleError } from './scheduleWords.ts';
import type { ActionContract, InstalledApp, Schedule, ScheduleGrant, ScheduleRule } from './types.ts';

// The form of a scheduled task (ADR-0001 D130, D133): what runs, with the fields the launcher makes of the action's schema, and when. It checks what the
// service checks, so that a mistake is told at its field; the service's refusal is told in words.

/** an action that can run at set times here, by this member */
export interface Offer { app: InstalledApp; contract: ActionContract }
const keyOf = (app: string, action: string) => `${app}/${action}`;
const MOST_NAME = 80;

export interface ScheduleFormProps {
  calls: ReturnType<typeof schedulesOf>;
  offered: Offer[];
  /** the task to change; its action stays */
  edit?: Schedule;
  /** what the launcher's form had: the action and what was typed */
  draft?: ScheduleDraft;
  /** what the action of `edit` is called */
  title?: string;
  /** what is saved runs only with a consent, and not while an administrator has stopped the tasks */
  grant: ScheduleGrant;
  onSaved(s: Schedule): void;
  /** the task had been made already, by an answer that got lost */
  onMade(): void;
  /** the task was changed elsewhere: read it anew */
  onReload(): void;
  onCancel(): void;
}

/** what the fields show for an input that was saved: buildInput's way back */
function valuesOf(fields: Field[], input: Record<string, unknown>): Record<string, Value> {
  const values: Record<string, Value> = {};
  for (const f of fields) {
    const v = Object.hasOwn(input, f.name) ? input[f.name] : undefined;
    if (v === undefined) continue;
    values[f.name] = f.kind === 'boolean' ? v === true : typeof v === 'string' && f.kind !== 'json' ? v : JSON.stringify(v);
  }
  return values;
}

/** what the action's schema says of a value besides its kind, in words; the service checks all of it */
function boundOf(schema: Record<string, unknown>, field: Field, v: unknown): string {
  const p = ((schema.properties ?? {}) as Record<string, Record<string, unknown>>)[field.name] ?? {};
  const n = (k: string) => (typeof p[k] === 'number' ? (p[k] as number) : undefined);
  if (typeof v === 'string') {
    const length = [...v].length, most = n('maxLength'), least = n('minLength');
    if (most !== undefined && length > most) return `${field.label} 最多 ${most} 个字`;
    if (least !== undefined && length < least) return `${field.label} 至少 ${least} 个字`;
  }
  if (typeof v === 'number') {
    const most = n('maximum'), least = n('minimum');
    if (most !== undefined && v > most) return `${field.label} 最大是 ${most}`;
    if (least !== undefined && v < least) return `${field.label} 最小是 ${least}`;
  }
  return '';
}

const same = (a: unknown, b: unknown): boolean => {
  if (a === b) return true;
  if (typeof a !== 'object' || typeof b !== 'object' || !a || !b || Array.isArray(a) !== Array.isArray(b)) return false;
  const x = a as Record<string, unknown>, y = b as Record<string, unknown>;
  return Object.keys(x).length === Object.keys(y).length && Object.keys(x).every((k) => Object.hasOwn(y, k) && same(x[k], y[k]));
};
const ruleOf = (r: ScheduleRule): ScheduleRule => (r.monthDay !== undefined ? { monthDay: r.monthDay, at: [...r.at].sort(), tz: r.tz } : { days: [...(r.days ?? [])].sort(), at: [...r.at].sort(), tz: r.tz });
/** a time to begin with for one more: four hours after the last, or none when that is another day */
const later = (at: string[]): string => { const h = Number([...at].sort().at(-1)?.slice(0, 2) || 20) + 4; return h < 24 ? `${String(h).padStart(2, '0')}:00` : ''; };

export function ScheduleForm({ calls, offered, edit, draft, title, grant, onSaved, onMade, onReload, onCancel }: ScheduleFormProps) {
  const id = useId();
  const start = edit ?? draft;
  const [choice, setChoice] = useState(() => (start ? keyOf(start.app, start.action) : offered.length === 1 ? keyOf(offered[0].app.manifest.name, offered[0].contract.name) : ''));
  const offer = offered.find((o) => keyOf(o.app.manifest.name, o.contract.name) === choice);
  const contract = offer?.contract;
  const fields = useMemo(() => (contract ? fieldsOf(contract.input).filter((f) => f.kind !== 'file') : []), [contract]);
  const [values, setValues] = useState<Record<string, Value>>(() => (edit ? valuesOf(fields, edit.input) : draft?.values ?? {}));
  const [typed, setTyped] = useState<string | null>(edit?.name ?? null); // null: the action's own title stands there
  const name = typed ?? [...(contract?.title ?? '')].slice(0, MOST_NAME).join('');
  const [monthly, setMonthly] = useState(edit?.rule.monthDay !== undefined);
  const [days, setDays] = useState<number[]>(edit?.rule.days ?? WORKDAYS);
  const [monthDay, setMonthDay] = useState<number | 'last'>(edit?.rule.monthDay ?? 1);
  const [at, setAt] = useState<string[]>(edit?.rule.at ?? ['08:00']);
  const [tz, setTz] = useState(edit?.rule.tz ?? hereZone());
  const [tried, setTried] = useState(0);
  const [refused, setRefused] = useState('');
  const [stale, setStale] = useState(false);
  const [busy, setBusy] = useState(false);
  const times = useRef<HTMLDivElement>(null);
  const goTo = useRef<number | null>(null); // a time was added or taken away: the keyboard goes to it, or to its neighbour
  useEffect(() => {
    if (goTo.current !== null) times.current?.querySelectorAll('input')[goTo.current]?.focus();
    goTo.current = null;
  }, [at.length]);
  const key = useRef(crypto.randomUUID()); // the form's: whatever comes of the first try, a second makes no second task
  const form = useRef<HTMLFormElement>(null);
  const head = useRef<HTMLHeadingElement>(null);

  const rule = ruleOf(monthly ? { monthDay, at, tz } : { days, at, tz });
  const again = edit?.status === 'paused' && edit.pausedCode === 'invalid_input' && offer !== undefined && !grant.held;
  const check = (): Record<string, string> => {
    const p: Record<string, string> = {};
    if (!edit && !contract) p.action = '请选择一个动作';
    for (const f of fields) {
      try {
        const v = buildInput([f], values)[f.name];
        const bound = boundOf(contract!.input, f, v);
        if (bound) p[`input.${f.name}`] = bound;
      } catch (e) { p[`input.${f.name}`] = (e as Error).message; }
    }
    if (!name.trim()) p.name = '请填一个名字';
    else if ([...name.trim()].length > MOST_NAME) p.name = `名字最多 ${MOST_NAME} 个字`;
    // each part beside parts that are right, so that one mistake does not hide another
    for (const r of [{ ...rule, at: ['08:00'], tz: 'UTC' }, { days: [1], at, tz: 'UTC' }, { days: [1], at: ['08:00'], tz }]) { const wrong = ruleProblem(r); if (wrong) p[wrong.part] = wrong.text; }
    return p;
  };
  const problems = tried ? check() : {};
  const next = nextTime(rule, Date.now());
  useEffect(() => { head.current?.focus(); }, []);
  // a mistake: the keyboard goes to the first field that has one
  useEffect(() => { if (tried) form.current?.querySelector<HTMLElement>('[aria-invalid="true"], [data-invalid] button')?.focus(); }, [tried]);

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    if (busy) return;
    setTried((n) => n + 1);
    setRefused('');
    if (Object.keys(check()).length > 0) return;
    const input = buildInput(fields, values);
    setBusy(true);
    try {
      if (!edit) {
        onSaved(await calls.create({ app: offer!.app.manifest.name, action: contract!.name, name: name.trim(), input, rule }, key.current));
        return;
      }
      const change: ScheduleChange = {};
      if (name.trim() !== edit.name) change.name = name.trim();
      if (contract && !same(input, edit.input)) change.input = input;
      if (!same(rule, ruleOf(edit.rule))) change.rule = rule;
      if (again) change.status = 'active'; // it was paused for what was filled in: with that set right it goes on
      if (Object.keys(change).length === 0) { onCancel(); return; }
      onSaved(await calls.change(edit.scheduleId, edit.version, change));
    } catch (err) {
      if (err instanceof ApiError && err.code === 'CONFLICT') { if (edit) setStale(true); else onMade(); } else setRefused(scheduleError(err, '保存失败'));
      setBusy(false);
    }
  };
  const says = (part: string) => (problems[part] ? { 'aria-invalid': true, 'aria-describedby': `${id}-${part}` } : {});
  const said = (part: string) => problems[part] && <small id={`${id}-${part}`} className="error">{problems[part]}</small>;
  const group = (part: string) => (problems[part] ? { 'data-invalid': true, 'aria-describedby': `${id}-${part}` } : {});

  return (
    <form className="schedule-form" ref={form} aria-labelledby={`${id}-title`} noValidate onSubmit={submit}>
      <h2 id={`${id}-title`} ref={head} tabIndex={-1}>{edit ? '编辑定时任务' : '新建定时任务'}</h2>
      <Part title="做什么">
        {edit ? <p className="what">{title}</p> : (
          <label className="field wide">
            <span>助手的动作 *</span>
            <select value={contract ? choice : ''} {...says('action')} onChange={(e) => { setChoice(e.target.value); setValues({}); }}>
              <option value="">请选择…</option>
              {offered.map((o) => { const k = keyOf(o.app.manifest.name, o.contract.name); return <option key={k} value={k}>{o.app.manifest.title}：{o.contract.title}</option>; })}
            </select>
            {said('action')}
            {contract?.description && <small className="muted">{contract.description}</small>}
          </label>
        )}
        {edit && !contract && <p className="muted wide">这个动作现在用不了，只能改名字和时间。</p>}
        {fields.map((f) => <FieldInput key={`${choice}/${f.name}`} field={f} value={values[f.name]} problem={problems[`input.${f.name}`]} onChange={(v) => setValues((cur) => ({ ...cur, [f.name]: v }))} />)}
        {contract && fields.length < Object.keys((contract.input.properties ?? {}) as object).length && <p className="muted wide">定时运行不带文件。</p>}
        <label className="field wide"><span>任务的名字 *</span><input type="text" value={name} {...says('name')} onChange={(e) => setTyped(e.target.value)} />{said('name')}</label>
      </Part>
      <Part title="什么时候">
        <div className="field wide" role="radiogroup" aria-label="重复">
          <div className="choices">
            <label className="check"><input type="radio" name={`${id}-kind`} checked={!monthly} onChange={() => setMonthly(false)} />每周</label>
            <label className="check"><input type="radio" name={`${id}-kind`} checked={monthly} onChange={() => setMonthly(true)} />每月</label>
          </div>
        </div>
        {monthly ? (
          <label className="field"><span>哪一天</span>
            <select value={String(monthDay)} {...says('days')} onChange={(e) => setMonthDay(e.target.value === 'last' ? 'last' : Number(e.target.value))}>
              {Array.from({ length: 28 }, (_, i) => <option key={i + 1} value={i + 1}>{i + 1} 日</option>)}
              <option value="last">最后一天</option>
            </select>{said('days')}
          </label>
        ) : (
          <div className="field wide" role="group" aria-label="星期" {...group('days')}>
            <div className="choices">
              {EVERY_DAY.map((d) => <button key={d} type="button" className="chip" aria-label={`周${dayName(d)}`} aria-pressed={days.includes(d)} onClick={() => setDays((cur) => (cur.includes(d) ? cur.filter((x) => x !== d) : [...cur, d]))}>{dayName(d)}</button>)}
              <span className="presets"><button type="button" className="link" onClick={() => setDays(EVERY_DAY)}>每天</button><button type="button" className="link" onClick={() => setDays(WORKDAYS)}>工作日</button></span>
            </div>
            {said('days')}
          </div>
        )}
        <div className="field wide" role="group" aria-label="时刻" {...(problems.at ? { 'aria-describedby': `${id}-at` } : {})}>
          <span>时刻</span>
          <div className="choices" ref={times}>
            {at.map((t, i) => (
              <span key={i} className="time">
                <input type="time" aria-label={`第 ${i + 1} 个时刻`} value={t} {...says('at')} onChange={(e) => setAt((cur) => cur.map((x, j) => (j === i ? e.target.value.slice(0, 5) : x)))} />
                {at.length > 1 && <button type="button" className="ghost" aria-label={`去掉第 ${i + 1} 个时刻`} onClick={() => { goTo.current = Math.max(0, i - 1); setAt((cur) => cur.filter((_, j) => j !== i)); }}>×</button>}
              </span>
            ))}
            {at.length < MOST_TIMES && <button type="button" className="secondary" onClick={() => { goTo.current = at.length; setAt((cur) => [...cur, later(cur)]); }}>添加时刻</button>}
          </div>
          {said('at')}
        </div>
        <Zone value={tz} onChange={setTz} about={says('tz')} problem={said('tz')} />
      </Part>
      <p className="next" aria-live="polite">{next !== null && <>下一次：<strong>{momentWords(new Date(next).toISOString(), tz)}</strong></>}</p>
      {(grant.held || grant.state !== 'active') && <p className="muted">{grant.held ? '改动会先保存，管理员恢复之后才会运行。' : '任务会先保存，等你同意之后才开始运行。'}</p>}
      {refused && <p className="error" role="alert">{refused}</p>}
      {stale && <p className="error" role="alert">这个任务刚刚在别处改过，没有保存。请重新读取再改，这里填的会换成最新的内容。</p>}
      <div className="actions">
        {stale ? <button type="button" onClick={onReload}>重新读取</button> : <button type="submit" disabled={busy}>{again ? '保存并恢复' : '保存'}</button>}
        <button type="button" className="secondary" onClick={onCancel}>取消</button>
      </div>
    </form>
  );
}

const Part = ({ title, children }: { title: string; children: ReactNode }) => <fieldset><legend>{title}</legend>{children}</fieldset>;

/** the time zone: in words, and the list only when it is asked for */
function Zone({ value, onChange, about, problem }: { value: string; onChange(tz: string): void; about: object; problem: ReactNode }) {
  const [open, setOpen] = useState(false);
  const select = useRef<HTMLSelectElement>(null);
  const first = useRef(value);
  const shown = open || Boolean(problem);
  const zones = useMemo(() => (shown ? zoneList(hereZone(), first.current) : []), [shown]);
  useEffect(() => { if (open) select.current?.focus(); }, [open]);
  const words = (tz: string) => `${zoneWords(tz)}${isHere(tz) ? '，你的时区' : ''}`;
  if (!shown) return <div className="field wide" role="group" aria-label="时区"><span>时区</span><div className="choices"><span className="zone">{words(value)}</span><button type="button" className="link" onClick={() => setOpen(true)}>更改时区</button></div></div>;
  return (
    <label className="field"><span>时区</span>
      <select ref={select} value={value} {...about} onChange={(e) => onChange(e.target.value)}>{zones.map((tz) => <option key={tz} value={tz}>{tz}</option>)}</select>
      {problem}<small className="muted">{words(value)}</small>
    </label>
  );
}
