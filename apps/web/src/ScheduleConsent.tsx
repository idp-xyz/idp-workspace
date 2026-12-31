import { useCallback, useEffect, useLayoutEffect, useRef, useState } from 'react';
import { ApiError } from './api.ts';
import type { Api } from './api.ts';
import { isAuthorizationUrl } from './connections.ts';
import { forgetConsent } from './schedulePath.ts';
import type { ConsentReturn } from './schedulePath.ts';
import { consentOf } from './schedulesApi.ts';
import { dateWords } from './scheduleTime.ts';
import { consentError, scheduleError } from './scheduleWords.ts';
import type { ScheduleGrant } from './types.ts';

// The member's consent to tasks that run while they are away (ADR-0001 D129, D133): given once at the identity provider, for every workspace. What the
// Workspace keeps of it never comes here; the page reads its state and its end.

const DAY = 86_400_000;
/** how long before its end the page says so: the service's own reminder comes 7 days before */
const ENDS_SOON = 7 * DAY;

/** begins the consent: the browser goes to the identity provider, if what the service gave is an address */
function useBegin(api: Api, navigate: (url: string) => void) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const begin = useCallback(async () => {
    setBusy(true);
    setError('');
    try {
      const url = await consentOf(api).start();
      if (isAuthorizationUrl(url)) { navigate(url); return; } // the page is left: the button stays as it is
      setError('没有得到可用的同意页面，请联系管理员。');
    } catch (e) {
      setError(e instanceof ApiError ? consentError(e) : '没有连上服务器，请再试一次。');
    }
    setBusy(false);
  }, [api, navigate]);
  return { begin, busy, error };
}

export interface ConsentCardProps {
  api: Api;
  grant: ScheduleGrant;
  confirm(question: string): Promise<boolean>;
  notify(message: string, level: string): void;
  /** the consent was taken back: the tasks are paused now */
  onStopped(grant: ScheduleGrant): void;
  navigate(url: string): void;
}

export function ConsentCard({ api, grant, confirm, notify, onStopped, navigate }: ConsentCardProps) {
  const { begin, busy, error } = useBegin(api, navigate);
  const [stopping, setStopping] = useState(false);
  const card = useRef<HTMLElement>(null);
  const ends = Date.parse(grant.expiresAt ?? '');
  const soon = grant.state === 'active' && ends - Date.now() < ENDS_SOON;
  const stop = async () => {
    if (!(await confirm('停止授权？正在运行的任务会结束，所有任务都会暂停。'))) return;
    setStopping(true);
    try {
      const g = await consentOf(api).stop();
      onStopped(g);
      notify('已停止授权，任务都暂停了', 'success');
      card.current?.focus(); // the button is gone
    } catch (e) {
      notify(scheduleError(e, '停止授权失败'), 'error');
    } finally {
      setStopping(false);
    }
  };
  const [badge, tone] = grant.state === 'active' ? (soon ? ['快到期了', 'state warn'] : ['有效', 'state done']) : grant.state === 'refused' ? ['已失效', 'state failed'] : grant.state === 'revoking' ? ['正在收回', 'state running'] : ['还没有同意', 'state'];
  return (
    <section className="consent" ref={card} tabIndex={-1} aria-labelledby="consent-title">
      <div className="head"><h2 id="consent-title">你的同意</h2><span className={tone}>{badge}</span></div>
      <p>同意之后，助手可以在你定的时间以你的名义运行，用的是你自己的权限，不会更多。需要确认的动作，仍然等你来确认。</p>
      {grant.state === 'active' && grant.expiresAt && <p className="muted">有效到 {dateWords(grant.expiresAt)}。{soon ? '现在重新同意，任务就不会中断。' : ''}</p>}
      {grant.state === 'refused' && <p className="reason">身份系统不再接受这次授权，任务都暂停了。重新同意之后，它们会自动恢复。</p>}
      {grant.state === 'revoking' && <p className="muted">授权已经停用，正在身份系统那边收回，通常很快就好。</p>}
      {grant.held && <p className="reason" role="status">管理员停用了你的定时任务：到了时间不会运行，也不能新建、恢复或现在运行。要恢复，请联系管理员。</p>}
      {error && <p className="error" role="alert">{error}</p>}
      <div className="actions">
        <button className={grant.state === 'active' && !soon || grant.state === 'revoking' ? 'secondary' : undefined} disabled={busy || stopping} onClick={begin}>{grant.state === 'none' ? '同意并开启' : '重新同意'}</button>
        {grant.state === 'active' && <button className="ghost danger" disabled={busy || stopping} onClick={stop}>停止授权</button>}
      </div>
    </section>
  );
}

export interface ConsentCallbackProps {
  api: Api;
  /** what the redirect brought */
  params: ConsentReturn;
  /** null until the shell's sign-in works; another value for every token */
  ready: unknown;
  onDone(): void;
  navigate(url: string): void;
}

type End = { kind: 'working' } | { kind: 'done'; grant: ScheduleGrant } | { kind: 'failed'; text: string; grant?: ScheduleGrant };

// The page the identity provider's redirect lands on. The consent is finished with the member's own token, so not before they are signed in, and once: the
// service uses the state up. A sign-in that had run out has not used it: the next token tries again. How it ended is said from fixed codes.
export function ConsentCallback({ api, params, ready, onDone, navigate }: ConsentCallbackProps) {
  const [end, setEnd] = useState<End>(() => (params.lost ? { kind: 'failed', text: '登录之前的那次同意没有完成，请再来一次。' } : { kind: 'working' }));
  const { begin, busy, error } = useBegin(api, navigate);
  const session = useRef(ready);
  session.current = ready;
  const step = useRef<'open' | 'asking' | 'ended'>(params.lost ? 'ended' : 'open');
  const head = useRef<HTMLHeadingElement>(null);
  useEffect(() => {
    if (params.lost) forgetConsent(sessionStorage);
    if (!ready || step.current !== 'open') return;
    const finish = async () => {
      step.current = 'asking'; // StrictMode runs an effect twice, and a new token may come meanwhile
      const as = session.current;
      forgetConsent(sessionStorage);
      try {
        const grant = await consentOf(api).finish(params);
        step.current = 'ended';
        setEnd({ kind: 'done', grant });
      } catch (e) {
        if (e instanceof ApiError && e.status === 401) {
          step.current = 'open';
          setEnd({ kind: 'failed', text: consentError(e) });
          if (session.current !== as) await finish();
          return;
        }
        step.current = 'ended';
        // whether it had been finished before, in another tab or by an answer that got lost, the state of the consent tells
        const grant = await consentOf(api).read().catch(() => undefined);
        setEnd({ kind: 'failed', text: consentError(e), grant });
      }
    };
    void finish();
  }, [api, params, ready]);
  useLayoutEffect(() => { if (end.kind !== 'working') head.current?.focus(); }, [end]);
  if (end.kind === 'working') return <p className="muted" role="status">正在完成同意…</p>;
  const until = end.grant?.state === 'active' && end.grant.expiresAt ? dateWords(end.grant.expiresAt) : '';
  return (
    <section className="consent" aria-labelledby="consent-title">
      <div className="head"><h2 id="consent-title" ref={head} tabIndex={-1}>{end.kind === 'done' ? '已经同意' : '这次同意没有完成'}</h2></div>
      {end.kind === 'done'
        ? <p className="ok" role="status">定时任务可以运行了{until && `，有效到 ${until}`}。等着同意的任务会自动开始。</p>
        : <p className="error" role="alert">{end.text}</p>}
      {end.kind === 'failed' && until && <p>不过你的授权现在是有效的，到 {until} 为止，不用再做什么。</p>}
      {end.grant?.held && <p className="reason">管理员停用了你的定时任务，恢复之前不会运行。</p>}
      {error && <p className="error" role="alert">{error}</p>}
      <div className="actions">
        {end.kind === 'failed' && !until && <button disabled={busy} onClick={begin}>重新同意</button>}
        <button className={end.kind === 'failed' && !until ? 'secondary' : undefined} onClick={onDone}>去看定时任务</button>
      </div>
    </section>
  );
}
