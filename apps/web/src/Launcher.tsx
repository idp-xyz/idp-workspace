import { useEffect, useId, useRef, useState } from 'react';
import type { FormEvent } from 'react';
import { ApiError } from './api.ts';
import { friendly, isGone } from './errors.ts';
import { ACCEPTED_FILES, MAX_FILES, fileSize, takesFiles } from './files.ts';
import type { Api } from './api.ts';
import type { ActionContract, InstalledApp, MemberFile, Workspace } from './types.ts';

// Starting an action that no inbox item carries (ADR-0001 D19): the shell renders a form from the
// action's input schema and forwards the call; the workspace checks membership, roles and the schema
// again. An eer.decision decides an open item, so it stays on that item.

const THREAD_KEY_PREFIX = 'idp.thread/';

/** removes a conversation's id from the tab's storage (every action that remembered it): the member deleted it, or it is gone (H6) */
export function forgetThread(store: Pick<Storage, 'length' | 'key' | 'getItem' | 'removeItem'>, thread: string): void {
  const keys: string[] = [];
  for (let i = 0; i < store.length; i++) { const k = store.key(i); if (k && k.startsWith(THREAD_KEY_PREFIX) && store.getItem(k) === thread) keys.push(k); }
  keys.forEach((k) => store.removeItem(k));
}

export interface Field {
  name: string;
  label: string;
  hint?: string;
  kind: 'text' | 'textarea' | 'number' | 'integer' | 'boolean' | 'select' | 'json' | 'file';
  required: boolean;
  options?: string[];
  /** of a file field: whether its value is a list, and how many files it takes */
  multi?: boolean;
  max?: number;
}

/** what the member has put into a field: the uploaded files of a file field */
export type Value = string | boolean | MemberFile[];
const filesIn = (v: Value | undefined): MemberFile[] => (Array.isArray(v) ? v : []);

const LONG_TEXT = /message|prompt|question|text|content|code|body|note|description/i;

/** the actions of an app a member can start here; roles null = not known yet, the server decides */
export function launchable(app: InstalledApp, roles: string[] | null = null): ActionContract[] {
  return app.manifest.actions.filter((a) => a.target.kind !== 'eer.decision' && (roles === null || !a.roles?.length || a.roles.some((r) => roles.includes(r))));
}

/** the form of an object schema: one field per property; what a form cannot express is typed as JSON */
export function fieldsOf(schema: Record<string, unknown>): Field[] {
  const props = (schema.properties ?? {}) as Record<string, Record<string, unknown>>;
  const required = new Set(Array.isArray(schema.required) ? (schema.required as string[]) : []);
  return Object.entries(props).map(([name, p]): Field => {
    const base = { name, label: typeof p.title === 'string' ? p.title : name, hint: typeof p.description === 'string' ? p.description : undefined, required: required.has(name) };
    const files = takesFiles(p);
    if (files) return { ...base, kind: 'file', ...files };
    if (Array.isArray(p.enum) && p.enum.every((v) => typeof v === 'string')) return { ...base, kind: 'select', options: p.enum as string[] };
    switch (p.type) {
      case 'string': return { ...base, kind: LONG_TEXT.test(name) || Number(p.maxLength ?? 0) > 200 ? 'textarea' : 'text' };
      case 'number': return { ...base, kind: 'number' };
      case 'integer': return { ...base, kind: 'integer' };
      case 'boolean': return { ...base, kind: 'boolean' };
      default: return { ...base, kind: 'json' };
    }
  });
}

/** the action's input from the form's values; throws a message for the member when a value is wrong */
export function buildInput(fields: Field[], values: Record<string, Value>): Record<string, unknown> {
  const input: Record<string, unknown> = {};
  for (const f of fields) {
    const v = values[f.name];
    if (f.kind === 'boolean') {
      if (v !== undefined || f.required) input[f.name] = Boolean(v);
      continue;
    }
    if (f.kind === 'file') {
      const ids = filesIn(v).map((x) => x.id);
      if (ids.length) input[f.name] = f.multi ? ids : ids[0];
      else if (f.required) throw new Error(`${f.label} 必填`);
      continue;
    }
    const text = typeof v === 'string' ? v : '';
    if (text.trim() === '') {
      if (f.required) throw new Error(`${f.label} 必填`);
      continue;
    }
    if (f.kind === 'number' || f.kind === 'integer') {
      const n = Number(text);
      if (!Number.isFinite(n) || (f.kind === 'integer' && !Number.isInteger(n))) throw new Error(`${f.label} 不是${f.kind === 'integer' ? '整数' : '数字'}`);
      input[f.name] = n;
    } else if (f.kind === 'json') {
      try { input[f.name] = JSON.parse(text); } catch { throw new Error(`${f.label} 不是合法的 JSON`); }
    } else {
      input[f.name] = text;
    }
  }
  return input;
}

/** the actions a member can have run at set times (D133): the app says which, and what needs a file cannot, for the member is away */
export const schedulable = (a: ActionContract): boolean => a.schedulable === true && !fieldsOf(a.input).some((f) => f.kind === 'file' && f.required);

/** what the member had typed for an action, taken over by the form of a scheduled task */
export interface ScheduleDraft { app: string; action: string; values: Record<string, Value> }

/** the member's roles in a workspace: undefined until they are known, null when they cannot be (the server decides then) */
export function useRoles(api: Api, ws: Workspace): string[] | null | undefined {
  const [roles, setRoles] = useState<string[] | null | undefined>(undefined);
  useEffect(() => {
    let live = true;
    setRoles(undefined);
    api.workspace(ws.name).then((w) => { if (live) setRoles(w.roles); }).catch(() => { if (live) setRoles(null); });
    return () => { live = false; };
  }, [api, ws]);
  return roles;
}

export interface LauncherProps {
  api: Api;
  ws: Workspace;
  apps: InstalledApp[];
  confirm(question: string): Promise<boolean>;
  notify(message: string, level: string): void;
  /** takes an action, and what was typed for it, to the form of a scheduled task; absent when there are none (D133) */
  onSchedule?(draft: ScheduleDraft): void;
}

export function Launcher({ api, ws, apps, confirm, notify, onSchedule }: LauncherProps) {
  const roles = useRoles(api, ws); // until they are known nothing is offered
  if (roles === undefined) return <p className="muted">正在读取你在本工作空间的角色…</p>;
  const offered = apps.flatMap((app) => launchable(app, roles).map((contract) => ({ app, contract })));
  if (offered.length === 0) return <p className="empty">已安装的应用里没有可以直接发起的动作。</p>;
  return (
    <div className="launcher">
      <p className="muted lead">发起后，结果会回到收件箱。</p>
      {offered.map(({ app, contract }) => (
        <ActionForm key={`${app.manifest.name}/${contract.name}`} api={api} ws={ws} app={app} contract={contract} confirm={confirm} notify={notify} onSchedule={schedulable(contract) ? onSchedule : undefined} />
      ))}
    </div>
  );
}

function ActionForm({ api, ws, app, contract, confirm, notify, onSchedule }: Omit<LauncherProps, 'apps'> & { app: InstalledApp; contract: ActionContract }) {
  const fields = fieldsOf(contract.input);
  const [values, setValues] = useState<Record<string, Value>>({});
  const [busy, setBusy] = useState(false);
  // the file field that is uploading (one at a time, so that the count over the whole form holds), and what each field could not take
  const [uploading, setUploading] = useState<string | null>(null);
  const [refused, setRefused] = useState<Record<string, string[]>>({});
  const total = Object.values(values).reduce<number>((n, v) => n + filesIn(v).length, 0);
  const roomIn = (f: Field) => Math.max(0, Math.min(f.max! - filesIn(values[f.name]).length, MAX_FILES - total));
  const upload = async (f: Field, picked: File[]) => {
    const problems = picked.length > roomIn(f) ? [`这里还能选 ${roomIn(f)} 个文件，多出的没有上传`] : [];
    setUploading(f.name);
    for (const file of picked.slice(0, roomIn(f))) {
      try {
        const kept = await api.uploadFile(ws.name, file, file.name);
        setValues((cur) => ({ ...cur, [f.name]: [...filesIn(cur[f.name]), kept] }));
      } catch (e) {
        problems.push(friendly(e, `上传 ${file.name} 失败`));
      }
    }
    setRefused((cur) => ({ ...cur, [f.name]: problems }));
    setUploading(null);
  };
  // a conversation: an action that starts idp-host runs names the thread of the previous run, so the agent has the history
  const threadKey = `${THREAD_KEY_PREFIX}${ws.name}/${app.manifest.name}/${contract.name}`;
  const [thread, setThread] = useState<string>(() => sessionStorage.getItem(threadKey) ?? '');
  const newConversation = () => { sessionStorage.removeItem(threadKey); setThread(''); };
  const submit = async (e: FormEvent) => {
    e.preventDefault();
    if (busy || uploading) return;
    let input: Record<string, unknown>;
    try {
      input = buildInput(fields, values);
    } catch (err) {
      notify(`${contract.title}：${(err as Error).message}`, 'error');
      return;
    }
    if (contract.confirm && !(await confirm(`${app.manifest.title}：${contract.title}？`))) return;
    setBusy(true);
    try {
      const inv = await api.invoke(ws.name, { app: app.manifest.name, action: contract.name, input, ...(thread ? { threadId: thread } : {}) });
      const next = (inv.result as { kind?: string; threadId?: string } | undefined);
      if (contract.target.kind === 'host.run' && next?.threadId) { sessionStorage.setItem(threadKey, next.threadId); setThread(next.threadId); }
      if (inv.status === 'failed') {
        notify(friendly(new ApiError(0, inv.error?.code ?? '', inv.error?.message ?? ''), `${contract.title} 失败`), 'error');
      } else {
        notify(`${contract.title}：已发起，结果会出现在收件箱`, 'success');
        setValues({});
        setRefused({});
      }
    } catch (err) {
      if (isGone(err) && thread) { // H6: the conversation was deleted (here or in another tab): forget it, the next message starts a new one
        forgetThread(sessionStorage, thread);
        setThread('');
        notify(`${contract.title}：这个会话已删除，再发起一次会开始新的对话`, 'error');
        return;
      }
      notify(friendly(err, `${contract.title} 失败`), 'error');
    } finally {
      setBusy(false);
    }
  };
  return (
    <form className="launch" aria-label={`${app.manifest.title}：${contract.title}`} onSubmit={submit}>
      <div className="launch-head">
        <div className="item-head"><span className="kind">{app.manifest.title}</span><strong>{contract.title}</strong></div>
        {contract.description && <p className="muted">{contract.description}</p>}
      </div>
      <div className="launch-form">
        {fields.map((f) => (f.kind === 'file'
          ? <FileInput key={f.name} field={f} files={filesIn(values[f.name])} problems={refused[f.name] ?? []} limit={total >= MAX_FILES && filesIn(values[f.name]).length < f.max! ? `整个表单最多 ${MAX_FILES} 个文件，已经选满` : `最多 ${f.max} 个`} uploading={uploading === f.name} disabled={busy || uploading !== null || roomIn(f) === 0} onPick={(list) => void upload(f, list)}
              onRemove={(id) => setValues((cur) => ({ ...cur, [f.name]: filesIn(cur[f.name]).filter((x) => x.id !== id) }))} />
          : <FieldInput key={f.name} field={f} value={values[f.name]} onChange={(v) => setValues((cur) => ({ ...cur, [f.name]: v }))} />))}
        <div className="actions"><button type="submit" disabled={busy || uploading !== null}>发起</button>{onSchedule && <button type="button" className="ghost" disabled={busy || uploading !== null} onClick={() => onSchedule({ app: app.manifest.name, action: contract.name, values })}>定时运行</button>}{contract.target.kind === 'host.run' && thread && <button type="button" className="secondary" onClick={newConversation} title={`对话 ${thread}`}>新对话</button>}{contract.target.kind === 'host.run' && thread && <span className="muted"> 对话中（Agent 记得这次会话里说过的话）</span>}</div>
      </div>
    </form>
  );
}

// Not in a label: a click on a label goes to the first button inside it, which may be "移除". Removing a file only takes it off the list, as in the
// conversation: a call whose end is not known may have started a run that needs it.
function FileInput({ field, files, problems, limit, uploading, disabled, onPick, onRemove }: { field: Field; files: MemberFile[]; problems: string[]; limit: string; uploading: boolean; disabled: boolean; onPick(files: File[]): void; onRemove(id: string): void }) {
  const picker = useRef<HTMLInputElement>(null);
  return (
    <div className="field" role="group" aria-label={field.label}>
      <span>{field.label}{field.required ? ' *' : ''}</span>
      {files.length > 0 && (
        <div className="attached" role="list" aria-label="已选文件">
          {files.map((f) => (
            <span key={f.id} role="listitem" className="file-chip">{f.name} <small className="muted">{fileSize(f.size)}</small>
              <button type="button" className="ghost" aria-label={`移除 ${f.name}`} onClick={() => onRemove(f.id)}>×</button></span>
          ))}
        </div>
      )}
      <div className="file-pick">
        <input ref={picker} type="file" hidden accept={ACCEPTED_FILES} multiple={field.multi} aria-label="选择文件" onChange={(e) => { const list = Array.from(e.target.files ?? []); e.target.value = ''; if (list.length) onPick(list); }} />
        <button type="button" className="secondary" disabled={disabled} onClick={() => picker.current?.click()}>{uploading ? '上传中…' : '选择文件'}</button>
        <small className="muted">{limit}</small>
      </div>
      {problems.length > 0 && <div className="file-problems" role="alert">{problems.map((p, i) => <p key={i} className="error">{p}</p>)}</div>}
      {field.hint && <small className="muted">{field.hint}</small>}
    </div>
  );
}

/** problem: what is wrong with the value, for a form that checks before it sends */
export function FieldInput({ field, value, onChange, problem }: { field: Field; value: Value | undefined; onChange(v: string | boolean): void; problem?: string }) {
  const id = useId();
  const about = { 'aria-label': field.label, ...(problem ? { 'aria-invalid': true, 'aria-describedby': id } : {}) };
  const text = typeof value === 'string' ? value : '';
  let control;
  switch (field.kind) {
    case 'textarea':
    case 'json':
      control = <textarea {...about} rows={field.kind === 'json' ? 3 : 4} placeholder={field.kind === 'json' ? 'JSON' : undefined} value={text} onChange={(e) => onChange(e.target.value)} />;
      break;
    case 'boolean':
      control = <input type="checkbox" {...about} checked={value === true} onChange={(e) => onChange(e.target.checked)} />;
      break;
    case 'select':
      control = (
        <select {...about} value={text} onChange={(e) => onChange(e.target.value)}>
          <option value="">—</option>
          {field.options!.map((o) => <option key={o} value={o}>{o}</option>)}
        </select>
      );
      break;
    default:
      control = <input type={field.kind === 'text' ? 'text' : 'number'} step={field.kind === 'integer' ? 1 : 'any'} {...about} value={text} onChange={(e) => onChange(e.target.value)} />;
  }
  return (
    <label className="field">
      <span>{field.label}{field.required ? ' *' : ''}</span>
      {control}
      {problem && <small id={id} className="error">{problem}</small>}
      {field.hint && <small className="muted">{field.hint}</small>}
    </label>
  );
}
