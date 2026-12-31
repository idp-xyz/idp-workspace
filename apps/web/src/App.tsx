import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { Api, ApiError } from './api.ts';
import type { StreamPlace } from './api.ts';
import { OIDC, Refused } from './oidc.ts';
import type { Tokens } from './oidc.ts';
import { Admin } from './Admin.tsx';
import { ConnectionCallback } from './ConnectionCallback.tsx';
import { ConnectionsView } from './Connections.tsx';
import { CALLBACK_PATH, CONNECTIONS_PATH, clearCallback, connectionPath, connectionsOfPath, readCallback } from './connections.ts';
import type { OAuthParams } from './connections.ts';
import { AppFrame } from './AppFrame.tsx';
import { appLimits, withToast } from './appLimits.ts';
import { Conversations, chatAgents } from './Conversations.tsx';
import { Inbox } from './Inbox.tsx';
import { Launcher, launchable } from './Launcher.tsx';
import type { ScheduleDraft } from './Launcher.tsx';
import { KnowledgeAdmin } from './KnowledgeAdmin.tsx';
import { KnowledgeDocument } from './KnowledgeDocument.tsx';
import { MemoryView } from './Memory.tsx';
import { MyKnowledge } from './MyKnowledge.tsx';
import type { KnowledgeActions } from './Sources.tsx';
import { onDemand } from './onDemand.tsx';
import { CONSENT_PATH, readConsent, schedulePath, schedulesOfPath } from './schedulePath.ts';
import { LEVEL_CLASS, lookup } from './classes.ts';
import { friendly } from './errors.ts';
import { InboxList } from './inboxList.ts';
import { backoff } from './retry.ts';
import { useTheme } from './theme.ts';
import type { ShellUI } from './bridgeHandlers.ts';
import type { InboxItem, InstalledApp, KbBase, KbLocator, Me, Workspace } from './types.ts';

const Schedules = onDemand(() => import('./Schedules.tsx')); // D133: most members open it seldom

const session = () => JSON.parse(sessionStorage.getItem('idp-workspace.session') ?? '{}') as { refreshToken?: string; idToken?: string; expiresAt?: number };

interface Toast { id: number; message: string; level: string; source?: string }

export function App(props: { api?: Api }) {
  // one client for the life of the shell: a new one per render would re-run every effect below
  const [api] = useState(() => props.api ?? new Api());
  const [token, setToken] = useState(api.token);
  const [devMode, setDevMode] = useState(false);
  const [oidc, setOidc] = useState<OIDC | null>(null);
  const [me, setMe] = useState<Me | null>(null);
  const [workspaces, setWorkspaces] = useState<Workspace[]>([]);
  const [ws, setWs] = useState<Workspace | null>(null);
  const [apps, setApps] = useState<InstalledApp[]>([]);
  const [items, setItems] = useState<InboxItem[]>([]);
  // null until /v1/me answers; false when the workspace has no memory store (me.memory is false)
  const [memoryOn, setMemoryOn] = useState<boolean | null>(null);
  // the knowledge pages (D35): null until /v1/me answers; false when the workspace has no knowledge base (me.knowledge is false). The bases
  // the member manages decide whether "知识库管理" is offered at all; idp-cmi still decides every call.
  const [knowledgeOn, setKnowledgeOn] = useState<boolean | null>(null);
  const [bases, setBases] = useState<KbBase[]>([]);
  const managed = useMemo(() => bases.filter((b) => b.canManage === true), [bases]); // idp-cmi's flag (its member route), not a guess from roles
  // the document page: which document, at which place, and the page to go back to
  const [kbDoc, setKbDoc] = useState<{ id: string; where?: string; locator?: KbLocator; back: string } | null>(null);
  // connected services (D30): the third party's redirect lands on /oauth/callback; a path /connections[/id] opens the page
  const [oauth, setOauth] = useState<OAuthParams | null>(() => readCallback(window.location, sessionStorage));
  const [connFocus, setConnFocus] = useState<string | undefined>(() => connectionsOfPath(window.location.pathname)?.id);
  const [connectionsOn, setConnectionsOn] = useState<boolean | null>(null);
  // scheduled tasks (D129, D133): the identity provider's redirect lands on /schedules/callback; a path /schedules[/id] opens the page
  const [consent, setConsent] = useState(() => readConsent(window.location, sessionStorage));
  const [ready, setReady] = useState<unknown>(null); // another value for every token that /v1/me has not refused
  const [schedFocus, setSchedFocus] = useState<string | undefined>(() => schedulesOfPath(window.location.pathname)?.id);
  const [draft, setDraft] = useState<ScheduleDraft | null>(null); // begun in the launcher
  const [schedulesOn, setSchedulesOn] = useState<boolean | null>(null);
  const [view, setView] = useState<string>(() => (connectionsOfPath(window.location.pathname) ? '@connections' : schedulesOfPath(window.location.pathname) ? '@schedules' : 'inbox'));
  // the conversation the member asked to open from the inbox (D22): its idp-host thread
  const [openThread, setOpenThread] = useState<string | null>(null);
  const [theme, setTheme] = useTheme();
  const [toasts, setToasts] = useState<Toast[]>([]);
  const [error, setError] = useState<string | null>(null);

  const notify = useCallback((message: string, level: string, source?: string) => {
    const id = Date.now() + Math.random();
    setToasts((t) => withToast(t, { id, message, level, source }));
    setTimeout(() => setToasts((t) => t.filter((x) => x.id !== id)), 5000);
  }, []);
  const [limits] = useState(() => appLimits());
  const ui: ShellUI = useMemo(() => ({ notify, limits, confirm: async (q: string) => window.confirm(q), locale: navigator.language, theme: theme === 'dark' ? 'dark' : 'light' }), [notify, limits, theme]);

  // sign-in with the identity provider (ADR-0001 D14): finish a redirect on /callback, then keep the
  // access token fresh with the refresh token until it no longer works
  // the redirect's query holds the authorization code: out of the address bar and the history at once (the shell has it in memory)
  useEffect(() => {
    const p = window.location.pathname;
    if ((p === CALLBACK_PATH || p === CONSENT_PATH) && window.location.search) window.history.replaceState(null, '', p);
  }, []);
  const keep = useCallback((t: Tokens) => {
    api.signIn(t.accessToken);
    sessionStorage.setItem('idp-workspace.session', JSON.stringify({ refreshToken: t.refreshToken, idToken: t.idToken, expiresAt: t.expiresAt }));
    setToken(api.token);
  }, [api]);
  useEffect(() => {
    api.shellConfig().then(async (c) => {
      setDevMode(c.devMode);
      if (!c.oidc) return;
      const o = new OIDC(c.oidc, window.location.origin);
      setOidc(o);
      if (window.location.pathname === '/callback') {
        try { keep(await o.callback(new URLSearchParams(window.location.search))); } catch (e) { setError(String(e)); }
        window.history.replaceState(null, '', '/');
      }
    }).catch(() => {});
  }, [api, keep]);
  useEffect(() => {
    if (!oidc || !token) return;
    const s = session();
    if (!s.refreshToken || !s.expiresAt) return;
    // only the login service's refusal ends the session (D78): a network or a server that fails is asked again
    let on = true;
    let failures = 0;
    const refresh = () => oidc.refresh(s.refreshToken!).then((t) => { if (on) keep(t); }, (e) => {
      if (!on) return;
      if (e instanceof Refused) { api.signOut(); sessionStorage.removeItem('idp-workspace.session'); setToken(null); } else timer = setTimeout(refresh, backoff(++failures));
    });
    let timer = setTimeout(refresh, Math.max(5_000, s.expiresAt - Date.now() - 60_000));
    return () => { on = false; clearTimeout(timer); };
  }, [oidc, token, api, keep]);
  const signOut = async () => {
    const s = session();
    api.signOut();
    sessionStorage.removeItem('idp-workspace.session');
    setToken(null);
    const to = oidc && s.idToken ? await oidc.logoutUrl(s.idToken).catch(() => null) : null;
    if (to) window.location.assign(to);
  };
  useEffect(() => {
    if (!token) { setMe(null); setMemoryOn(null); setConnectionsOn(null); setKnowledgeOn(null); setSchedulesOn(null); setReady(null); setBases([]); return; }
    api.me().then((m) => {
      setMe(m); setMemoryOn(Boolean(m.memory)); setConnectionsOn(Boolean(m.connections)); setKnowledgeOn(Boolean(m.knowledge)); setSchedulesOn(Boolean(m.schedules)); setReady(m);
      if (!m.schedules) setConsent(null);
      if (m.knowledge) api.knowledgeBases().then(setBases).catch(() => setBases([])); // a member who manages no base gets an empty list
    }).catch((e) => { setMemoryOn(false); setConnectionsOn(false); setKnowledgeOn(false); setSchedulesOn((v) => v ?? false); if (!(e instanceof ApiError && e.status === 401)) setReady(e); });
    setError(null); // a new sign-in starts clean: errors of an earlier token are not this session's
    api.workspaces().then((list) => {
      setWorkspaces(list);
      setWs((cur) => cur ?? list[0] ?? null);
    }).catch((e) => {
      if (e instanceof ApiError && e.status === 401) {
        const s = session();
        if (s.refreshToken && s.expiresAt && s.expiresAt <= Date.now()) return; // the token has run out while the page was away: its refresh is on the way (D78)
        api.signOut(); setToken(null);
      }
      setError(String(e));
    });
  }, [api, token]);
  const signedIn = token !== null; // a refreshed token is the same session: the list stays, only the stream starts again (D78)
  const inbox = useRef<InboxList | null>(null);
  const place = useRef<StreamPlace>({ last: '', opened: false });
  useEffect(() => {
    if (!ws || !signedIn) return;
    setItems([]);
    setError(null);
    api.apps(ws.name).then(setApps).catch((e) => setError(String(e)));
    // everything the member may see, archived included (the tabs sort it out); the stream pushes changes (ADR-0001 D10)
    let shown = '';
    const list = new InboxList(() => api.inbox(ws.name, { status: 'all', archived: 'true', limit: '300' }), setItems, (e) => {
      if (e) setError(shown = String(e));
      else if (shown) setError((cur) => (cur === shown ? null : cur));
    });
    inbox.current = list;
    place.current = { last: '', opened: false };
    void list.load();
    return () => list.stop();
  }, [api, ws, signedIn]);
  // after the effect above, whose list it reports to; it goes on from its place with a new token, also when it had given up with the old one
  useEffect(() => {
    if (!ws || !token) return;
    const abort = new AbortController();
    api.stream(ws.name, (it) => { inbox.current?.changed(it.itemId); setItems((cur) => [it, ...cur.filter((x) => x.itemId !== it.itemId)]); }, abort.signal, place.current, () => inbox.current?.opened())
      .catch((e) => setError(friendly(e)));
    return () => abort.abort();
  }, [api, ws, token]);

  // the address follows the page: the connected services and the scheduled tasks have their own paths (and one of them its own), every other view the root
  useEffect(() => {
    if (!token || oauth || consent) return;
    const p = window.location.pathname;
    const want = view === '@connections' ? (connFocus ? connectionPath(connFocus) : CONNECTIONS_PATH) : view === '@schedules' ? schedulePath(schedFocus)
      : connectionsOfPath(p) || schedulesOfPath(p) || p === CALLBACK_PATH ? '/' : p;
    if (p !== want) window.history.replaceState(null, '', want);
  }, [token, oauth, consent, view, connFocus, schedFocus]);
  // a path that names the page when the workspace has none shows the inbox
  useEffect(() => { if (connectionsOn === false && view === '@connections') setView('inbox'); }, [connectionsOn, view]);
  useEffect(() => { if (schedulesOn === false && view === '@schedules') setView('inbox'); }, [schedulesOn, view]);
  const connectionTitle = useCallback(async (id: string) => (await api.connections()).find((c) => c.id === id)?.title, [api]);
  const openDocument = useCallback((id: string, where?: string, locator?: KbLocator) => setKbDoc({ id, where, locator, back: view === '@kbdoc' ? 'inbox' : view }), [view]);
  const knowledgeActions: KnowledgeActions | undefined = useMemo(() => knowledgeOn ? {
    open: (id, where, locator) => { openDocument(id, where, locator); setView('@kbdoc'); },
    report: async (id, where, text) => { await api.reportKnowledge(id, where ? { where, text } : { text }); },
  } : undefined, [knowledgeOn, openDocument, api]);
  const showThread = useCallback((id: string) => { setOpenThread(id); setView('@chat'); }, []);
  const onReturned = useCallback(() => { setConsent(null); setView('@schedules'); }, []);
  const onDraftTaken = useCallback(() => setDraft(null), []);
  const openSchedules = (id?: string) => { setSchedFocus(id); setView('@schedules'); };
  const finishOAuth = useCallback((path: string) => { clearCallback(sessionStorage); setOauth(null); window.location.assign(path); }, []);

  if (!token) return <SignIn devMode={devMode} oidc={oidc} error={error} onToken={(t) => { api.signIn(t); setToken(api.token); }} />;
  const open = items.filter((i) => i.status === 'open' && !i.archivedAt).length;
  const current = apps.find((a) => a.manifest.name === view);
  const page = !oauth && !consent; // a consent that has come back is finished first
  const canChat = chatAgents(apps, null).length > 0;
  // a run's inbox item opens the conversation it belongs to; the run names its thread
  const openConversation = async (runId: string) => {
    if (!ws) return;
    try {
      const run = await api.run(ws.name, runId);
      if (!run.threadId) { notify('这次运行不属于任何对话', 'error'); return; }
      showThread(run.threadId);
    } catch (e) {
      notify(friendly(e, '打开对话失败'), 'error');
    }
  };
  return (
    <div className="shell">
      <header>
        <span className="brand">IDP Workspace</span>
        <select aria-label="workspace" value={ws?.name ?? ''} onChange={(e) => setWs(workspaces.find((w) => w.name === e.target.value) ?? null)}>
          {workspaces.map((w) => <option key={w.workspaceId} value={w.name}>{w.displayName}</option>)}
        </select>
        {me && <span className="who">{me.subject}</span>}
        <button className="ghost theme" aria-label={theme === 'dark' ? '切换到浅色' : '切换到深色'} title={theme === 'dark' ? '浅色' : '深色'} onClick={() => setTheme(theme === 'dark' ? 'light' : 'dark')}><ThemeIcon dark={theme === 'dark'} /></button>
        <button className="ghost" onClick={signOut}>退出</button>
      </header>
      <nav>
        <button aria-current={view === 'inbox' ? 'page' : undefined} onClick={() => setView('inbox')}>收件箱{open > 0 && <span className="badge">{open}</span>}</button>
        {canChat && <button aria-current={view === '@chat' ? 'page' : undefined} onClick={() => { setOpenThread(null); setView('@chat'); }}>对话</button>}
        {apps.some((a) => launchable(a).length > 0) && <button aria-current={view === '@launch' ? 'page' : undefined} onClick={() => setView('@launch')}>发起</button>}
        {knowledgeOn && <button aria-current={view === '@mykb' ? 'page' : undefined} onClick={() => setView('@mykb')}>我的知识库</button>}
        {knowledgeOn && managed.length > 0 && <button aria-current={view === '@kbadmin' ? 'page' : undefined} onClick={() => setView('@kbadmin')}>知识库管理</button>}
        {memoryOn && <button aria-current={view === '@memory' ? 'page' : undefined} onClick={() => setView('@memory')}>记忆</button>}
        {connectionsOn && <button aria-current={view === '@connections' ? 'page' : undefined} onClick={() => { setConnFocus(undefined); setView('@connections'); }}>已连接的服务</button>}
        {schedulesOn && <button aria-current={view === '@schedules' ? 'page' : undefined} onClick={() => openSchedules()}>定时任务</button>}
        {me?.roles.includes('ws-admin') && <button aria-current={view === '@admin' ? 'page' : undefined} onClick={() => setView('@admin')}>管理</button>}
        {apps.filter((a) => a.manifest.entry).map((a) => (
          <button key={a.manifest.name} aria-current={view === a.manifest.name ? 'page' : undefined} onClick={() => setView(a.manifest.name)}>{a.manifest.title}</button>
        ))}
      </nav>
      <main>
        {/* every page but a conversation and an app's frame stands in one column (D65) */}
        <div className="page">
        {error && <p className="error" role="alert">{error}</p>}
        {oauth && <ConnectionCallback api={api} params={oauth} titleOf={connectionTitle} go={finishOAuth} />}
        {page && !ws && me && <p className="muted">你还不属于任何工作空间。</p>}
        {page && ws && view === 'inbox' && <Inbox api={api} ws={ws} items={items} apps={apps} confirm={ui.confirm} notify={notify} onChanged={(it) => { inbox.current?.changed(it.itemId); setItems((cur) => cur.map((x) => x.itemId === it.itemId ? it : x)); }} onOpenRun={canChat ? openConversation : undefined} onOpenSchedule={schedulesOn ? openSchedules : undefined} knowledge={knowledgeOn === true} onOpenDocument={(id, where) => { openDocument(id, where); setView('@kbdoc'); }} knowledgeActions={knowledgeActions} />}
        {page && ws && view === '@launch' && <Launcher api={api} ws={ws} apps={apps} confirm={ui.confirm} notify={notify} onSchedule={schedulesOn ? (d) => { setDraft(d); openSchedules(); } : undefined} />}
        {page && knowledgeOn && view === '@mykb' && <MyKnowledge api={api} confirm={ui.confirm} notify={notify} onOpen={(id) => { openDocument(id); setView('@kbdoc'); }} />}
        {page && knowledgeOn && managed.length > 0 && view === '@kbadmin' && <KnowledgeAdmin api={api} bases={bases} confirm={ui.confirm} notify={notify} onOpen={(id, where) => { openDocument(id, where); setView('@kbdoc'); }} />}
        {page && knowledgeOn && view === '@kbdoc' && kbDoc && <KnowledgeDocument key={`${kbDoc.id}|${kbDoc.where ?? ''}|${JSON.stringify(kbDoc.locator ?? null)}`} api={api} documentId={kbDoc.id} where={kbDoc.where} locator={kbDoc.locator} notify={notify} onBack={() => setView(kbDoc.back)} />}
        {page && memoryOn && view === '@memory' && <MemoryView api={api} confirm={ui.confirm} notify={notify} />}
        {page && connectionsOn && view === '@connections' && <ConnectionsView api={api} confirm={ui.confirm} notify={notify} focus={connFocus} />}
        {page && view === '@admin' && me?.roles.includes('ws-admin') && <Admin api={api} workspaces={workspaces} current={ws} notify={notify} onWorkspaces={() => api.workspaces().then(setWorkspaces).catch(() => {})} confirm={schedulesOn ? ui.confirm : undefined} />}
        {!oauth && (consent || (schedulesOn && view === '@schedules')) && <Schedules api={api} ws={ws} apps={apps} ready={ready} confirm={ui.confirm} notify={notify} focus={schedFocus} draft={draft} onDraftTaken={onDraftTaken} onOpenThread={canChat ? showThread : undefined} returned={consent} onReturned={onReturned} />}
        </div>
        {page && ws && (view === '@chat' || (view === '@kbdoc' && kbDoc?.back === '@chat')) && <div hidden={view !== '@chat'}><Conversations api={api} ws={ws} apps={apps} confirm={ui.confirm} notify={notify} open={openThread} onOpenConnection={connectionsOn ? (id) => { setConnFocus(id); setView('@connections'); } : undefined} knowledge={knowledgeActions} /></div>}
        {page && ws && current && <AppFrame api={api} ws={ws} app={current} ui={ui} contextVersion={0} />}
      </main>
      <div className="toasts" aria-live="polite">{toasts.map((t) => <div key={t.id} className={`toast ${lookup(LEVEL_CLASS, t.level)}`}>{t.message}</div>)}</div>
    </div>
  );
}

/** what the button goes to: the sun in the dark, the moon in the light */
const ThemeIcon = ({ dark }: { dark: boolean }) => (
  <svg width={18} height={18} viewBox="0 0 20 20" aria-hidden="true">
    {dark ? <><circle cx="10" cy="10" r="3.5" /><path d="M10 2v1.5M10 16.5V18M2 10h1.5M16.5 10H18M4.3 4.3l1.1 1.1M14.6 14.6l1.1 1.1M15.7 4.3l-1.1 1.1M5.4 14.6l-1.1 1.1" /></> : <path d="M16.5 11.8A7 7 0 0 1 8.2 3.5a7 7 0 1 0 8.3 8.3Z" />}
  </svg>
);

function SignIn({ devMode, oidc, error, onToken }: { devMode: boolean; oidc: OIDC | null; error: string | null; onToken(token: string): void }) {
  const [value, setValue] = useState('');
  const [loginError, setLoginError] = useState<string | null>(null);
  // a failure to reach the login service must be said: the browser fetches the issuer's discovery document itself, and a
  // certificate it does not trust (a test CA) or an unreachable address would otherwise leave a button that does nothing
  const startLogin = async () => {
    setLoginError(null);
    try {
      window.location.assign(await oidc!.authorizeUrl());
    } catch (e) {
      setLoginError(`无法连接登录服务（${oidc!.issuer}）。请确认这个地址能在浏览器里打开；如果它用的是自签名或测试证书，先在浏览器里信任该证书，再回来重试。${e instanceof Error && e.message ? '（' + e.message + '）' : ''}`);
    }
  };
  return (
    <div className="signin">
      <h1>IDP Workspace</h1>
      {(error || loginError) && <p className="error" role="alert">{error ?? loginError}</p>}
      {oidc && <button className="primary-wide" onClick={startLogin}>使用企业账号登录</button>}
      {devMode ? (
        <form onSubmit={(e) => { e.preventDefault(); if (value.trim()) onToken(value); }}>
          <label htmlFor="token">开发令牌（idp-workspace dev-token TENANT SUBJECT ws-member）</label>
          <textarea id="token" rows={4} value={value} onChange={(e) => setValue(e.target.value)} />
          <button type="submit">登录</button>
        </form>
      ) : !oidc && (
        <p className="muted">没有配置登录方式（IDP_WORKSPACE_OIDC_CLIENT_ID）。</p>
      )}
    </div>
  );
}
