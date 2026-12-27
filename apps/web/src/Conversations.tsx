import { Suspense, createContext, lazy, useCallback, useContext, useEffect, useId, useMemo, useRef, useState } from 'react';
import type { ChangeEvent, ComponentType, FormEvent, KeyboardEvent, ReactNode } from 'react';
import { ApiError } from './api.ts';
import type { Api, QuestionAnswer } from './api.ts';
import { BrowseCard } from './BrowseCard.tsx';
import { FormCard, describes } from './FormCard.tsx';
import { connectionPath } from './connections.ts';
import { friendly, isGone, lostWords, notAnswered, notTaken, runFailure, streamRefusal } from './errors.ts';
import { ACCEPTED_FILES, fileSize, takesFiles } from './files.ts';
import { forgetThread, launchable } from './Launcher.tsx';
import { TRIES, backoff } from './retry.ts';
import { sourcesReader } from './sourcesReader.ts';
import type { QuestionCardProps } from './QuestionCard.tsx';
import { useLeft } from './useLeft.ts';
import { opensAddress, readOpening } from './agent/browse.ts';
import { hasOwnCard, readForm, submitsForm } from './agent/forms.ts';
import { Markdown } from './agent/markdown.tsx';
import { RunSources, citeInfo } from './Sources.tsx';
import { SurfaceBlock } from './SurfaceBlock.tsx';
import type { Surfaces } from './SurfaceBlock.tsx';
import type { CiteInfo, KnowledgeActions } from './Sources.tsx';
import { ASK, answeredEvent, attachmentsOf, applyEvent, assistantText, evidenceOf, isTerminal, newAssistantTurn, numbersCame, openQuestions, pendingConfirmations, putSurface, turnsFromMessages, unchecked, withRunFiles, withSaid } from './agent/events.ts';
import type { AssistantTurn, Block, RunStatus, SurfacePatch, ToolStep, Turn } from './agent/events.ts';
import type { ActionContract, Conversation, ConversationDeletion, InstalledApp, MemberFile, Workspace } from './types.ts';

// Conversations with the agents (ADR-0001 D22): a member talks to an agent an installed app offers
// (a host.run action that takes a message), sees the run as it happens - the words as they stream, each
// tool call with its arguments and result, the enterprise context it drew on - decides the tool calls
// that wait for them, cancels, and comes back to the conversation later. The workspace relays; idp-host
// owns the thread, the runs and the decisions.

export interface ChatAgent {
  key: string;
  app: InstalledApp;
  contract: ActionContract;
  agent: string;
  title: string;
  /** the input field that takes the member's files (format idp-file, D23), and whether it takes several */
  files?: { field: string; multi: boolean };
}

/** the agents a member can talk to: host.run actions whose input is a message */
export function chatAgents(apps: InstalledApp[], roles: string[] | null): ChatAgent[] {
  return apps.flatMap((app) => launchable(app, roles)
    .filter((c) => c.target.kind === 'host.run' && takesMessage(c.input))
    .map((c) => ({ key: `${app.manifest.name}/${c.name}`, app, contract: c, agent: c.target.agent ?? '', title: `${app.manifest.title} · ${c.title}`, files: fileField(c.input) })));
}

/** the top-level input property of format idp-file (or an array of them) */
export function fileField(schema: Record<string, unknown>): { field: string; multi: boolean } | undefined {
  for (const [field, p] of Object.entries(schema.properties ?? {}).sort(([a], [b]) => a.localeCompare(b))) {
    const files = takesFiles(p);
    if (files) return { field, multi: files.multi };
  }
  return undefined;
}

function takesMessage(schema: Record<string, unknown>): boolean {
  const props = (schema.properties ?? {}) as Record<string, { type?: string }>;
  const m = props.message;
  if (!m || (m.type && m.type !== 'string')) return false;
  const required = Array.isArray(schema.required) ? (schema.required as string[]) : [];
  return required.every((r) => r === 'message');
}

// The browser keeps the member's choice of agent (an app/action name) and nothing they wrote: a conversation's title is read from idp-host
// (the thread's first message) when the list is shown and lives in memory only (H6).
const LEGACY_TITLE_PREFIX = 'idp.conversation-title/';

/** an earlier shell kept each conversation's first question under idp.conversation-title/<workspace>/<thread>: those are the member's words, so they are removed on load (H6) */
export function purgeLegacyTitles(store: Pick<Storage, 'length' | 'key' | 'removeItem'> = localStorage): void {
  try {
    const keys: string[] = [];
    for (let i = 0; i < store.length; i++) { const k = store.key(i); if (k && k.startsWith(LEGACY_TITLE_PREFIX)) keys.push(k); }
    keys.forEach((k) => store.removeItem(k));
  } catch { /* storage not available: nothing was kept there */ }
}

const AGENT_KEY = (ws: string) => `idp.conversation-agent/${ws}`;

/** how many of a conversation's surfaces are read again when it is opened, the latest ones; an older one on the member's word (D47) */
const RESTORED_SURFACES = 3;

/** a connection that carried bytes for this long worked, though nothing happened in the run */
const WORKED = 60_000;

export interface ConversationsProps {
  api: Api;
  ws: Workspace;
  apps: InstalledApp[];
  notify(message: string, level: string): void;
  confirm(question: string): Promise<boolean>;
  /** a conversation to open (from the inbox); the thread id */
  open?: string | null;
  /** goes to the connected-services page for a connection (ADR-0001 D30); absent when the workspace has no connected services */
  onOpenConnection?(id: string): void;
  /** "open" and "report" for the knowledge sources under an answer (D35); absent when the workspace has no knowledge base */
  knowledge?: KnowledgeActions;
  /** how often the progress of a deletion is asked for, in milliseconds (default 1500) */
  pollMs?: number;
}

// What a tool call that needs a connection offers (idp.host/authorization.required, ADR-0001 D30): the connection's title from the
// member's own list (the id when it is not there) and the way to the Workspace's own page for it.
interface ConnectionPrompt { titleOf(id: string): string; open?(id: string): void }
const ConnectionPromptContext = createContext<ConnectionPrompt>({ titleOf: (id) => id });
const KnowledgeContext = createContext<KnowledgeActions | undefined>(undefined);

export function Conversations({ api, ws, apps, notify, confirm, open, onOpenConnection, knowledge, pollMs = 1500 }: ConversationsProps) {
  useEffect(() => { purgeLegacyTitles(); }, []);
  const [roles, setRoles] = useState<string[] | null | undefined>(undefined);
  const [list, setList] = useState<Conversation[]>([]);
  const [titles, setTitles] = useState<Record<string, string>>({});
  // conversations the member asked to delete and the job has not finished (H6): thread -> status
  const [deleting, setDeleting] = useState<Record<string, ConversationDeletion['status']>>({});
  const [agentKey, setAgentKey] = useState<string>(() => localStorage.getItem(AGENT_KEY(ws.name)) ?? '');
  const [threadId, setThreadId] = useState<string | null>(open ?? null);
  const [turns, setTurns] = useState<Turn[]>([]);
  const [loading, setLoading] = useState(false);
  const [sideOpen, setSideOpen] = useState(false);
  const [draft, setDraft] = useState('');
  const [attached, setAttached] = useState<MemberFile[]>([]);
  const [uploading, setUploading] = useState(false);
  const follow = useRef<AbortController | null>(null);
  // ends the wait before the next connection to the run that is followed: a decision, a stop, the member's "connect again"
  const hurry = useRef<(() => void) | null>(null);
  // changes the turn that is followed, in the reading of its events and on the page
  const amend = useRef<((runId: string, f: (t: AssistantTurn) => AssistantTurn) => void) | null>(null);
  // reads the run that is followed on from the last event, over a new connection: what the server has is not what the page shows (D126)
  const reread = useRef<(() => void) | null>(null);
  // what the member says to the run in progress and the run is not known to have (D121): its key is kept for the next try
  const saying = useRef<{ runId: string; text: string; key: string } | null>(null);
  const [sending, setSending] = useState(false);
  const skipLoad = useRef<string | null>(null);
  const turnsRef = useRef<Turn[]>([]);
  const [connTitles, setConnTitles] = useState<Record<string, string> | null>(null);
  const shownAgentRef = useRef<ChatAgent | null>(null);
  turnsRef.current = turns;

  const agents = useMemo(() => chatAgents(apps, roles ?? null), [apps, roles]);
  const agent = agents.find((a) => a.key === agentKey) ?? agents[0] ?? null;
  const live = turns.length ? turns[turns.length - 1] : null;
  const busy = live?.kind === 'assistant' && (live.status === 'queued' || live.status === 'running' || live.status === 'awaiting');
  // D127: what the box holds answers the one call that asks; beside a confirmation it does not, or the member would take it for the consent
  const asking = busy ? openQuestions(live) : [];
  const question = busy && asking.length === 1 && pendingConfirmations(live).length === 0 ? asking[0] : undefined;

  // a tool call that needs a connection shows its title: read the member's list once, when the first such call appears
  const needsConnection = turns.some((t) => t.kind === 'assistant' && t.blocks.some((b) => b.kind === 'tool' && b.call.connection !== undefined));
  useEffect(() => {
    if (!needsConnection || connTitles !== null) return;
    let on = true;
    (async () => {
      try {
        const list = await api.connections();
        if (on) setConnTitles(Object.fromEntries(list.map((c) => [c.id, c.title])));
      } catch {
        if (on) setConnTitles({}); // the id stands for the title
      }
    })();
    return () => { on = false; };
  }, [api, needsConnection, connTitles]);
  const prompt = useMemo<ConnectionPrompt>(() => ({ titleOf: (id) => connTitles?.[id] ?? id, open: onOpenConnection }), [connTitles, onOpenConnection]);

  // the member's roles decide which actions are offered (the server decides again)
  useEffect(() => {
    let on = true;
    setRoles(undefined);
    api.workspace(ws.name).then((w) => { if (on) setRoles(w.roles); }).catch(() => { if (on) setRoles(null); });
    return () => { on = false; };
  }, [api, ws]);

  const refreshList = useCallback(() => api.conversations(ws.name).then(setList).catch(() => {}), [api, ws]);
  useEffect(() => { void refreshList(); }, [refreshList]);
  // a deletion that was under way when the page was loaded: its progress is shown again
  useEffect(() => {
    let on = true;
    api.conversationDeletions(ws.name).then((ds) => {
      if (on && ds.length) setDeleting((cur) => ({ ...cur, ...Object.fromEntries(ds.filter((d) => d.status !== 'done').map((d) => [d.threadId, d.status])) }));
    }).catch(() => {});
    return () => { on = false; };
  }, [api, ws]);

  /** the conversation is gone (the member deleted it, here or in another tab): forget its id everywhere, say so, and leave the member in a new conversation */
  const gone = useCallback((thread: string, say = true) => {
    forgetThread(sessionStorage, thread);
    setList((l) => l.filter((c) => c.threadId !== thread));
    setThreadId((cur) => (cur === thread ? null : cur));
    if (say) notify('这个会话已删除', 'info');
  }, [notify]);

  // the progress of the deletions in flight, until each job is done
  const deletingKeys = Object.keys(deleting).sort().join('|');
  useEffect(() => {
    if (!deletingKeys) return;
    let on = true;
    (async () => {
      while (on) {
        await new Promise((r) => setTimeout(r, pollMs));
        for (const th of deletingKeys.split('|')) {
          if (!on) return;
          try {
            const j = await api.conversationDeletion(ws.name, th);
            if (!on) return;
            if (j.status === 'done') {
              setDeleting((cur) => Object.fromEntries(Object.entries(cur).filter(([k]) => k !== th)));
              notify('会话已删除', 'success');
            } else {
              setDeleting((cur) => (cur[th] && cur[th] !== j.status ? { ...cur, [th]: j.status } : cur));
            }
          } catch { /* asked again at the next round */ }
        }
      }
    })();
    return () => { on = false; };
  }, [deletingKeys, api, ws, notify, pollMs]);

  // a conversation's title is its first question, read from idp-host through the workspace (and kept in memory only: nothing the member
  // wrote goes into the browser's storage). A conversation idp-host no longer has is dropped from the list.
  useEffect(() => {
    const missing = list.filter((c) => !titles[c.threadId]).slice(0, 25);
    if (missing.length === 0) return;
    let on = true;
    (async () => {
      for (const c of missing) {
        let title = '';
        try {
          const msgs = await api.threadMessages(ws.name, c.threadId);
          title = msgs.find((m) => m.role === 'user')?.content?.trim().slice(0, 200) ?? '';
        } catch (e) {
          if (isGone(e)) { if (on) gone(c.threadId, false); continue; }
        }
        if (!on) return;
        setTitles((t) => ({ ...t, [c.threadId]: title || '（无标题）' }));
      }
    })();
    return () => { on = false; };
  }, [api, ws, list, titles, gone]);

  useEffect(() => { if (open) { setThreadId(open); setSideOpen(false); } }, [open]);
  useEffect(() => { if (agent) localStorage.setItem(AGENT_KEY(ws.name), agent.key); }, [agent, ws]);

  const stopFollowing = useCallback(() => {
    follow.current?.abort();
    follow.current = null;
    hurry.current = null;
    amend.current = null;
    reread.current = null;
  }, []);

  /** the run has these words of the member's: they leave the box, and the next message has a key of its own */
  const taken = useCallback((runId: string, text: string) => {
    if (saying.current?.runId !== runId || saying.current.text !== text) return;
    saying.current = null;
    setDraft((cur) => (cur.trim() === text ? '' : cur));
  }, []);

  // D47, D57: the surfaces of the history are read again - the last refresh idp-host keeps, else the run's events - each with its own abort, and written
  // back by run id
  const restores = useRef(new Map<string, AbortController>());
  const stopRestores = useCallback(() => {
    for (const c of restores.current.values()) c.abort();
    restores.current.clear();
  }, []);
  const restoreSurface = useCallback((runId: string) => {
    if (restores.current.has(runId)) return;
    const ctrl = new AbortController();
    restores.current.set(runId, ctrl);
    setTurns((ts) => putSurface(ts, runId, { restore: 'loading' }));
    (async () => {
      let patch: SurfacePatch = { restore: 'unavailable' };
      try {
        const { snapshot, bound, asOf } = (await api.surface(ws.name, runId, ctrl.signal)) ?? {};
        if (!snapshot) throw new Error('never refreshed');
        patch = { event: snapshot, bound, asOf, restore: undefined };
      } catch {
        let turn = newAssistantTurn(runId, 'running');
        try {
          if (!ctrl.signal.aborted) await api.runEvents(ws.name, runId, '', (ev, id) => { turn = applyEvent(turn, ev, id); }, ctrl.signal);
        } catch { /* told as not available */ }
        const read = turn.blocks.find((b) => b.kind === 'surface');
        if (read?.kind === 'surface') patch = { event: read.event, bound: read.bound, restore: undefined };
      }
      if (ctrl.signal.aborted) return;
      restores.current.delete(runId);
      setTurns((ts) => putSurface(ts, runId, patch));
    })();
  }, [api, ws]);
  const restoreLatest = useCallback((ts: Turn[]) => {
    const older = ts.flatMap((t) => (t.kind === 'assistant' ? t.blocks.flatMap((b) => (b.kind === 'surface' && b.restore === 'older' ? [b.runId] : [])) : []));
    for (const runId of older.slice(-RESTORED_SURFACES)) restoreSurface(runId);
  }, [restoreSurface]);

  // what a surface asks of the page; its answer comes back by run id, never through the turn's events (D55)
  const surfaces = useMemo<Surfaces>(() => ({
    show: restoreSurface,
    refresh: (runId, set, signal) => api.refreshSurface(ws.name, runId, set, signal),
    read: (runId, signal) => api.surface(ws.name, runId, signal),
    put: (runId, patch) => setTurns((ts) => putSurface(ts, runId, patch)),
  }), [api, ws, restoreSurface]);

  /** reads the run's events into the turn at index until the run ends, from the last event the turn holds after every interruption (D76). What the
   * connection does is not what the run does: a turn fails here only when the run is not the member's to read, and is lost when nothing gets through. */
  const followRun = useCallback((runId: string, thread: string, index: number, start: AssistantTurn) => {
    stopFollowing();
    const ctrl = new AbortController();
    follow.current = ctrl;
    let turn = start;
    const put = (f: (t: AssistantTurn) => AssistantTurn) => setTurns((ts) => ts.map((x, i) => (i === index && x.kind === 'assistant' && x.runId === runId ? f(x) : x)));
    const show = () => { const t = turn; put(() => t); };
    amend.current = (id, f) => { if (id === runId) { turn = f(turn); put(f); } };
    reread.current = () => followRun(runId, thread, index, turn);
    // D84: written into the turn and onto the page, each by itself: the page also holds what the member decided and that the run is lost
    const sources = sourcesReader((signal) => api.run(ws.name, runId, signal), (run) => {
      const evidence = unchecked(evidenceOf(run)); // a run that completes at this moment has its verdicts already; the event brings them
      turn = { ...turn, evidence };
      put((t) => ({ ...t, evidence }));
    }, ctrl.signal);
    const wait = (ms?: number) => new Promise<void>((r) => {
      const timer = ms === undefined ? undefined : setTimeout(r, ms);
      hurry.current = () => { clearTimeout(timer); r(); };
    });
    (async () => {
      let idle = 0; // connections in a row that brought nothing
      for (;;) {
        const from = turn.lastEventId;
        let first = 0, latest = 0;
        let failure: unknown = null;
        try {
          await api.runEvents(ws.name, runId, from, (ev, id) => {
            if (ctrl.signal.aborted) return;
            if (ev.type === 'RUN_ERROR' && ev.code === 'ERASED') { ctrl.abort(); gone(thread); return; }
            const before = turn.waiting;
            turn = applyEvent(turn, ev, id);
            show();
            if (ev.name === 'idp.host/message.received' && turn.waiting !== before) taken(runId, turn.waiting!.at(-1)!.text); // though the request seemed to fail
            if (ev.type === 'RUN_ERROR') sources.last(); // no check comes: what it found in its last moments would be seen only after a reload
            else if (turn.status === 'done' || (ev.type === 'CUSTOM' && ev.name === 'idp.host/run.sources')) sources.stop();
            else if (numbersCame(ev)) sources.ask();
          }, ctrl.signal, () => { latest = Date.now(); first ||= latest; });
        } catch (e) {
          failure = e;
        }
        if (ctrl.signal.aborted) return;
        if (turn.status === 'done' || turn.status === 'failed' || turn.status === 'canceled') { void refreshList(); return; } // whatever became of the connection
        if (isGone(failure)) { sources.stop(); gone(thread); return; }
        const refusal = streamRefusal(failure);
        if (refusal) { sources.stop(); turn = { ...turn, status: 'failed', error: { code: '', message: refusal } }; show(); return; }
        const news = turn.lastEventId !== from;
        if (news || latest - first >= WORKED) idle = 0;
        if (news && !failure) continue; // idp-host ends the stream at an interruption, the workspace at the token's expiry
        if (++idle < TRIES) await wait(backoff(idle));
        else {
          // only the mark changes on the page: what a decision made there meanwhile stands until its event comes
          const lost = lostWords(failure);
          put((t) => ({ ...t, lost }));
          await wait();
          idle = 0;
          put((t) => ({ ...t, lost: undefined }));
          sources.resume();
        }
        if (ctrl.signal.aborted) return;
      }
    })();
  }, [api, ws, stopFollowing, refreshList, gone, taken]);

  // the history of the selected conversation, and the run still going at its end
  useEffect(() => {
    if (threadId && skipLoad.current === threadId) { skipLoad.current = null; return; } // the conversation this run just opened: already followed
    stopFollowing();
    if (!threadId) { setTurns([]); return; }
    let on = true;
    setLoading(true);
    setTurns([]);
    (async () => {
      try {
        const [messages, runs] = await Promise.all([api.threadMessages(ws.name, threadId), api.threadRuns(ws.name, threadId).catch((e) => { if (isGone(e)) throw e; return []; })]);
        if (!on) return;
        const ordered = runs.slice().sort((a, b) => (a.createdAt ?? '').localeCompare(b.createdAt ?? ''));
        let ts = turnsFromMessages(messages, ordered);
        const lastRun = ordered[ordered.length - 1];
        if (lastRun && !isTerminal(lastRun.status)) {
          // what the run did so far comes from its events, not from the messages it has not written yet
          const lastUser = ts.map((t) => t.kind).lastIndexOf('user');
          ts = ts.slice(0, lastUser + 1);
          const start = { ...newAssistantTurn(lastRun.runId, 'running'), attachments: attachmentsOf(lastRun), evidence: evidenceOf(lastRun) }; // its events are read again from the start, with the notice in them
          ts.push(start);
          setTurns(ts);
          setLoading(false);
          restoreLatest(ts);
          followRun(lastRun.runId, threadId, ts.length - 1, start);
          return;
        }
        setTurns(ts);
        restoreLatest(ts);
        // D23: the files the runs delivered, from the member's files
        const delivered = await api.files(ws.name).catch(() => [] as MemberFile[]);
        if (on && delivered.length) setTurns((cur) => withRunFiles(cur, delivered));
      } catch (e) {
        if (on) {
          if (isGone(e)) gone(threadId); // deleted: said so, and a new conversation is what is left
          else notify(friendly(e, '读取对话失败'), 'error');
        }
      } finally {
        if (on) setLoading(false);
      }
    })();
    return () => { on = false; stopRestores(); };
  }, [api, ws, threadId, followRun, stopFollowing, notify, gone, restoreLatest, stopRestores]);
  useEffect(() => () => stopFollowing(), [stopFollowing]);

  // The agent of the conversation that is open owns its idp-host thread; a message always goes to it, never to
  // whatever the picker happens to show (idp-host refuses a run in a thread of another agent, 409 CONFLICT).
  const send = async (agent: ChatAgent | null, text: string, files: MemberFile[] = []) => {
    if (!agent || busy) return;
    const question = text.trim();
    if (!question) return;
    if (text === draft) { setDraft(''); setAttached([]); } // what the box holds goes; a question sent from the transcript leaves it alone
    const input: Record<string, unknown> = { message: question };
    if (agent.files && files.length) input[agent.files.field] = agent.files.multi ? files.map((f) => f.id) : files[0].id;
    const index = turnsRef.current.length + 1;
    const pending = { ...newAssistantTurn('', 'queued'), ...(files.length ? { attachments: (agent.files?.multi ? files : files.slice(0, 1)).map((f) => ({ name: f.name, id: f.id })) } : {}) };
    setTurns((ts) => [...ts, { kind: 'user', id: `local-${Date.now()}`, text: question, files: files.map((f) => f.name) }, pending]);
    try {
      const inv = await api.invoke(ws.name, { app: agent.app.manifest.name, action: agent.contract.name, input, ...(threadId ? { threadId } : {}) });
      const res = (inv.result ?? {}) as { id?: string; threadId?: string };
      if (inv.status !== 'succeeded' || !res.id) {
        const message = inv.error ? friendly(Object.assign(new Error(inv.error.message), { code: inv.error.code })) : '没有拿到运行的编号';
        setTurns((ts) => ts.map((t, i) => (i === index && t.kind === 'assistant' ? { ...t, status: 'failed', error: { code: inv.error?.code ?? 'INVOKE', message } } : t)));
        return;
      }
      if (!threadId && res.threadId) {
        skipLoad.current = res.threadId;
        setTitles((t) => ({ ...t, [res.threadId!]: question }));
        setList((l) => [{ threadId: res.threadId!, app: agent.app.manifest.name, action: agent.contract.name, agent: agent.agent, runs: 1, firstAt: new Date().toISOString(), lastAt: new Date().toISOString(), lastRunId: res.id! }, ...l]);
        setThreadId(res.threadId);
      }
      const start = { ...pending, runId: res.id, status: 'running' as RunStatus };
      setTurns((ts) => ts.map((t, i) => (i === index ? start : t)));
      followRun(res.id, threadId ?? res.threadId ?? '', index, start);
    } catch (e) {
      if (isGone(e) && threadId) { // the conversation was deleted (in another tab): the question is kept for the new conversation this leaves
        gone(threadId);
        setDraft((cur) => cur || question);
        return;
      }
      const message = friendly(e);
      setTurns((ts) => ts.map((t, i) => (i === index && t.kind === 'assistant' ? { ...t, status: 'failed', error: { code: 'INVOKE', message } } : t)));
    }
  };

  /** deletes the open conversation after asking; the workspace answers at once and a durable job finishes (idp-host, then this workspace) */
  const remove = async (c: Conversation) => {
    if (!(await confirm('删除这个会话？\n\n它的消息、运行记录、收件箱里的结果和智能体交付的文件都会被永久删除，不能恢复。'))) return;
    try {
      const job = await api.deleteConversation(ws.name, c.threadId);
      forgetThread(sessionStorage, c.threadId);
      if (threadId === c.threadId) { stopFollowing(); setThreadId(null); setTurns([]); }
      setList((l) => l.filter((x) => x.threadId !== c.threadId));
      if (job.status === 'done') notify('会话已删除', 'success');
      else setDeleting((cur) => ({ ...cur, [c.threadId]: job.status }));
    } catch (e) {
      if (isGone(e)) gone(c.threadId);
      else notify(friendly(e, '删除会话失败'), 'error');
    }
  };

  const decide = async (turn: AssistantTurn, call: ToolStep, decision: 'confirm' | 'reject') => {
    try {
      await api.decide(ws.name, turn.runId, call.toolCallId, decision);
      // found by its run, for a read or an event may have come meanwhile (D84); a call that no longer waits was settled by them
      const waits = (t: AssistantTurn) => t.runId === turn.runId && (t.status === 'awaiting' || t.status === 'running') && pendingConfirmations(t).some((c) => c.toolCallId === call.toolCallId);
      setTurns((ts) => ts.map((t) => (t.kind === 'assistant' && waits(t) ? { ...t, status: 'running', blocks: t.blocks.map((b) => (b.kind === 'tool' && b.call.toolCallId === call.toolCallId ? { kind: 'tool', call: { ...b.call, state: decision === 'confirm' ? 'confirmed' : 'rejected' } } : b)) } : t)));
      hurry.current?.();
    } catch (e) {
      notify(friendly(e, decision === 'confirm' ? '确认失败' : '拒绝失败'), 'error');
    }
  };

  const cancel = async (turn: AssistantTurn) => {
    if (!(await confirm('停止这次运行？'))) return;
    try {
      await api.cancelRun(ws.name, turn.runId);
      hurry.current?.();
      notify('已请求停止', 'info');
    } catch (e) {
      notify(friendly(e, '停止失败'), 'error');
    }
  };

  /** says it to the run that is in progress (D121): the words leave the box when the run has them, and stay there when it does not take them */
  const say = async (runId: string, words: string) => {
    const text = words.trim();
    if (!text) return;
    if (saying.current?.runId !== runId || saying.current.text !== text) saying.current = { runId, text, key: crypto.randomUUID() };
    setSending(true);
    try {
      const { messageId } = await api.sayToRun(ws.name, runId, text, saying.current.key);
      amend.current?.(runId, (t) => withSaid(t, { id: messageId, text }));
      taken(runId, text);
      hurry.current?.();
    } catch (e) {
      if (isGone(e) && threadId) { gone(threadId); return; }
      notify(notTaken(e), 'error');
      if (e instanceof ApiError) hurry.current?.(); // the server is there: what it knows of the run's end is read now
    } finally {
      setSending(false);
    }
  };

  /** hands in the member's answer (D126): null when idp-host has it, else why not, '' when that is said already; whoever asked keeps the words */
  const answer = async (runId: string, toolCallId: string, body: QuestionAnswer): Promise<string | null> => {
    try {
      await api.answer(ws.name, runId, toolCallId, body);
      amend.current?.(runId, (t) => applyEvent(t, answeredEvent(toolCallId)));
      hurry.current?.();
      return null;
    } catch (e) {
      if (isGone(e) && threadId) { gone(threadId); return ''; }
      if (e instanceof ApiError && e.status === 409) reread.current?.(); // answered elsewhere, or over
      return notAnswered(e);
    }
  };

  /** the short way to answer (D127): the words of the box, which stay there when they do not arrive */
  const reply = async (runId: string, toolCallId: string, words: string) => {
    const text = words.trim();
    if (!text) return;
    setSending(true);
    const why = await answer(runId, toolCallId, { reply: text });
    if (why === null) setDraft((cur) => (cur.trim() === text ? '' : cur));
    else if (why) notify(why, 'error');
    setSending(false);
  };

  const retry = (index: number, agent: ChatAgent | null) => {
    const prev = turns[index - 1];
    if (prev?.kind === 'user') void send(agent, prev.text);
  };

  const attach = async (list: FileList | null) => {
    if (!list || !shownAgentRef.current?.files) return;
    const max = shownAgentRef.current.files.multi ? 10 : 1;
    setUploading(true);
    try {
      for (const file of Array.from(list)) {
        try {
          const f = await api.uploadFile(ws.name, file, file.name);
          setAttached((cur) => (max === 1 ? [f] : [...cur, f].slice(-max)));
        } catch (e) {
          notify(friendly(e, `上传 ${file.name} 失败`), 'error');
        }
      }
    } finally {
      setUploading(false);
    }
  };

  const download = async (ref: string, name: string) => {
    try {
      const blob = await api.fileContent(ws.name, ref);
      const url = URL.createObjectURL(blob);
      const a = document.createElement('a');
      a.href = url;
      a.download = name;
      document.body.appendChild(a);
      a.click();
      a.remove();
      setTimeout(() => URL.revokeObjectURL(url), 10_000);
    } catch (e) {
      notify(friendly(e, '下载失败'), 'error');
    }
  };

  const newConversation = () => { stopFollowing(); setThreadId(null); setTurns([]); setSideOpen(false); };
  const select = (c: Conversation) => {
    const key = `${c.app}/${c.action}`;
    if (agents.some((a) => a.key === key)) setAgentKey(key);
    setThreadId(c.threadId);
    setSideOpen(false);
  };

  if (roles === undefined) return <p className="muted">正在读取你在本工作空间的角色…</p>;
  if (agents.length === 0) return <p className="muted">没有可以对话的智能体。管理员在工作空间里安装带 <code>host.run</code> 动作的应用后，它们会出现在这里。</p>;
  // what this conversation is with: the open one's own agent (null when it is no longer offered - its app was
  // uninstalled or revoked - and then there is nothing to send to), or the picked one for a new conversation
  const current = list.find((c) => c.threadId === threadId);
  const shownAgent = current ? agents.find((a) => a.key === `${current.app}/${current.action}`) ?? null : agent;
  shownAgentRef.current = shownAgent;
  return (
    <ConnectionPromptContext.Provider value={prompt}>
    <KnowledgeContext.Provider value={knowledge}>
    <div className={`chat ${sideOpen ? 'side-open' : ''}`}>
      <aside className="chat-side" aria-label="对话列表">
        <div className="chat-side-head">
          <button type="button" className="primary-wide" onClick={newConversation}><svg width={16} height={16} viewBox="0 0 16 16" aria-hidden="true"><path d="M8 3v10M3 8h10" /></svg><span className="surface-sr">＋ </span>新对话</button>
          <label className="field">
            <span>智能体</span>
            <select aria-label="智能体" value={shownAgent?.key ?? agent?.key ?? ''} onChange={(e) => { setAgentKey(e.target.value); newConversation(); }}>
              {agents.map((a) => <option key={a.key} value={a.key}>{a.title}</option>)}
            </select>
          </label>
        </div>
        <ul className="chat-list">
          {list.length === 0 && Object.keys(deleting).length === 0 && <li className="muted empty">还没有对话</li>}
          {list.map((c) => (
            <li key={c.threadId}>
              <button type="button" className={`chat-item ${c.threadId === threadId ? 'active' : ''}`} onClick={() => select(c)}>
                <span className="chat-item-title">{titles[c.threadId] ?? '…'}</span>
                <span className="chat-item-meta">{agents.find((a) => a.key === `${c.app}/${c.action}`)?.title ?? c.agent} · {when(c.lastAt)}</span>
              </button>
            </li>
          ))}
          {Object.entries(deleting).map(([th, st]) => (
            <li key={`deleting-${th}`} className="chat-item deleting">
              <div role="status">{st === 'awaiting_session' ? '等你重新登录后继续删除这个会话（重新登录，或刷新页面，就会继续）' : '正在删除会话…'}</div>
            </li>
          ))}
        </ul>
      </aside>
      <section className="chat-main">
        <div className="chat-head">
          <button type="button" className="ghost side-toggle" onClick={() => setSideOpen((v) => !v)} aria-label="显示对话列表"><svg width={18} height={18} viewBox="0 0 18 18" aria-hidden="true"><path d="M3 5h12M3 9h12M3 13h12" /></svg></button>
          <div className="chat-head-title">
            <strong>{shownAgent?.title ?? (current ? `${current.app} · ${current.action}` : '对话')}</strong>
            {shownAgent ? <span className="muted"> · 智能体 {shownAgent.agent}</span> : current && <span className="muted"> · 这个智能体已不可用</span>}
          </div>
          {live?.kind === 'assistant' && busy && <button type="button" className="secondary" onClick={() => cancel(live)}>停止</button>}
          {current && <button type="button" className="ghost danger" aria-label="删除会话" onClick={() => remove(current)}>删除会话</button>}
        </div>
        <div className="transcript" role="log" aria-live="polite">
          {loading && <p className="muted">正在读取对话…</p>}
          {!loading && turns.length === 0 && (
            <div className="chat-welcome">
              <h2>{shownAgent?.contract.title}</h2>
              <p className="muted">{shownAgent?.contract.description ?? '提出问题或交代任务。智能体的每一步 — 调用了什么工具、依据了哪些企业知识 — 都会显示在这里；需要你确认的操作会停下来等你。'}</p>
            </div>
          )}
          {turns.map((t, i) => (t.kind === 'user'
            ? <div key={`u${i}`} className="turn user"><div className="bubble">{t.text}{t.files && t.files.length > 0 && <div className="attached">{t.files.map((n, k) => <span key={k} className="file-chip">📎 {n}</span>)}</div>}</div></div>
            : <AssistantView key={`a${i}`} turn={t} onDecide={(call, d) => decide(t, call, d)} onAnswer={(call, body) => answer(t.runId, call.toolCallId, body)} onRetry={() => retry(i, shownAgent)} onCancel={() => cancel(t)} onReconnect={() => hurry.current?.()} onDownload={download} surfaces={surfaces}
              asked={(text) => turns.slice(i + 1).some((x) => x.kind === 'user' && x.text === text.trim())} onAsk={busy || !shownAgent ? undefined : (text) => void send(shownAgent, text)} />))}
          {!loading && current && !shownAgent && <p className="error" role="alert">这个对话的智能体（{current.app} / {current.action}）已不在本工作空间提供，无法在这里继续；请开一个新对话。</p>}
        </div>
        <Composer agent={shownAgent} during={busy} answers={!!question} sending={sending} disabled={!shownAgent || (busy ? sending || !live.runId : uploading)} draft={draft} setDraft={setDraft}
          onSend={(text) => (question && busy ? reply(live.runId, question.toolCallId, text) : busy ? say(live.runId, text) : send(shownAgent, text, attached))}
          attached={attached} uploading={uploading} onAttach={attach} onDetach={(id) => setAttached((cur) => cur.filter((f) => f.id !== id))} />
      </section>
    </div>
    </KnowledgeContext.Provider>
    </ConnectionPromptContext.Provider>
  );
}

const PaperClip = () => <svg width={20} height={20} viewBox="0 0 20 20" aria-hidden="true"><path d="m16.5 9.3-6.6 6.6a4 4 0 0 1-5.7-5.7l7-7a2.7 2.7 0 0 1 3.8 3.8l-6.9 6.9a1.3 1.3 0 0 1-1.9-1.9l6.2-6.1" /></svg>;

interface ComposerProps {
  /** during: a run is in progress, and what is sent is said to it (D121); answers: it answers the question the run waits with (D127) */
  agent: ChatAgent | null; during: boolean; answers: boolean; sending: boolean; disabled: boolean; draft: string; setDraft(v: string): void; onSend(text: string): Promise<void>;
  attached?: MemberFile[]; uploading?: boolean; onAttach?(files: FileList | null): void; onDetach?(id: string): void;
}

const FILES_LATER = '文件要等这次运行结束再发';
const TYPE_TO_ANSWER = '直接打字也可以回答';

function Composer({ agent, during, answers, sending, disabled, draft, setDraft, onSend, attached = [], uploading = false, onAttach, onDetach }: ComposerProps) {
  const ref = useRef<HTMLTextAreaElement>(null);
  const picker = useRef<HTMLInputElement>(null);
  const word = answers ? '回答' : during ? '插话' : '发送';
  const pick = (e: ChangeEvent<HTMLInputElement>) => { onAttach?.(e.target.files); e.target.value = ''; };
  useEffect(() => {
    const el = ref.current;
    if (!el) return;
    el.style.height = 'auto';
    el.style.height = `${Math.min(el.scrollHeight, 200)}px`;
  }, [draft]);
  const submit = (e: FormEvent) => { e.preventDefault(); if (!disabled) void onSend(draft); if (during) ref.current?.focus(); };
  const key = (e: KeyboardEvent<HTMLTextAreaElement>) => {
    if (e.key === 'Enter' && !e.shiftKey && !e.nativeEvent.isComposing) { e.preventDefault(); if (!disabled) void onSend(draft); }
  };
  return (
    <form className="composer" onSubmit={submit}>
      <div className="composer-box">
        {attached.length > 0 && (
          <div className="attached" aria-label="附件">
            {attached.map((f) => (
              <span key={f.id} className="file-chip">📎 {f.name} <small className="muted">{fileSize(f.size)}</small>
                <button type="button" className="ghost" aria-label={`移除 ${f.name}`} onClick={() => onDetach?.(f.id)}>×</button></span>
            ))}
          </div>
        )}
        {agent?.files && (
          <>
            <input ref={picker} type="file" hidden accept={ACCEPTED_FILES} multiple={agent.files.multi} onChange={pick} aria-label="选择文件" />
            <button type="button" className="secondary attach" disabled={during || disabled || uploading} title={during ? FILES_LATER : undefined} onClick={() => picker.current?.click()} aria-label="附加文件">{uploading ? '上传中…' : <PaperClip />}</button>
          </>
        )}
        <textarea ref={ref} rows={1} aria-label="消息" placeholder={answers ? TYPE_TO_ANSWER : agent ? `问 ${agent.contract.title}…` : ''} value={draft} disabled={!agent} readOnly={during && sending}
          onChange={(e) => setDraft(e.target.value)} onKeyDown={key} />
        <button type="submit" disabled={disabled || !draft.trim()} aria-label={word}>{word}</button>
      </div>
      <small className="muted hint">Enter {word}，Shift+Enter 换行{answers && `。${TYPE_TO_ANSWER}`}{during && agent?.files ? `。${FILES_LATER}` : ''}</small>
    </form>
  );
}

/** what the member said to the run while it went on, and what became of it (D121) */
function SaidView({ text, fate, children }: { text: string; fate: string; children?: ReactNode }) {
  return <div className="said"><div className="bubble">{text}</div><div className="said-fate muted"><span>{fate}</span>{children}</div></div>;
}

/** asked: whether the text was asked as a question of its own further down; onAsk asks it, and is absent while nothing can be asked */
function AssistantView({ turn, onDecide, onAnswer, onRetry, onCancel, onReconnect, onDownload, surfaces, asked, onAsk }: { turn: AssistantTurn; onDecide(call: ToolStep, d: 'confirm' | 'reject'): void; onAnswer: Answering; onRetry(): void; onCancel(): void; onReconnect(): void; onDownload?(ref: string, name: string): void; surfaces?: Surfaces; asked(text: string): boolean; onAsk?(text: string): void }) {
  const knowledgeActions = useContext(KnowledgeContext);
  const pending = pendingConfirmations(turn), questions = openQuestions(turn);
  const ev = turn.evidence;
  const running = turn.status === 'running' && !turn.lost;
  const over = turn.status === 'done' || turn.status === 'failed' || turn.status === 'canceled';
  const fate = over ? '没有赶上这次运行' : pending.length > 0 ? '等你处理完上面的确认后送达' : questions.length > 0 ? '等你回答上面的问题后送达' : turn.children?.length ? '等子智能体结束后送达' : '等下一步开始时送达';
  const cites = useMemo(() => (ev ? citeInfo(turn.runId, ev) : null), [ev, turn.runId]);
  return (
    <div className={`turn assistant status-${turn.status}`}>
      <div className="answer">
        {turn.blocks.map((b, i) => <BlockView key={i} block={b} streaming={running && i === turn.blocks.length - 1} cites={cites} onDecide={onDecide} onAnswer={onAnswer} onDownload={onDownload} surfaces={surfaces} />)}
        {turn.status === 'done' && turn.blocks.length === 0 && !ev && <p className="muted">已完成（没有文字回答）</p>}
        {turn.status === 'queued' && <p className="muted thinking">正在排队…</p>}
        {running && turn.blocks.length === 0 && <p className="muted thinking">思考中…</p>}
        {turn.status === 'awaiting' && pending.length + questions.length === 0 && <p className="muted">智能体在等待一个工作台里无法给出的输入。</p>}
        {(turn.status === 'failed' || turn.status === 'canceled') && (
          <div className={`run-end ${turn.status}`}>
            <span>{turn.status === 'canceled' ? '已取消' : runFailure(turn.error?.code ?? '', turn.error?.message ?? '')}</span>
            <button type="button" className="secondary" onClick={onRetry}>重试</button>
          </div>
        )}
        {turn.lost && (
          <div className="run-end">
            <span>{turn.lost}</span>
            <button type="button" className="secondary" onClick={onReconnect}>重新连接</button>
          </div>
        )}
        {ev && <RunSources sources={ev.sources} knowledgeSources={ev.knowledgeSources} unverified={ev.unverified} unlisted={ev.unlisted} provisional={ev.provisional} anchor={turn.runId} knowledge={knowledgeActions} />}
        {turn.waiting?.map((w) => (
          <SaidView key={w.id} text={w.text} fate={fate}>
            {over && !asked(w.text) && <button type="button" className="secondary" disabled={!onAsk} onClick={() => onAsk?.(w.text)}>作为新消息发送</button>}
          </SaidView>
        ))}
        <RunFooter turn={turn} onCancel={onCancel} />
      </div>
    </div>
  );
}

function RunFooter({ turn, onCancel }: { turn: AssistantTurn; onCancel(): void }) {
  const tools = turn.blocks.filter((b) => b.kind === 'tool').length;
  const parts: string[] = [];
  if (turn.steps > 1) parts.push(`${turn.steps} 步`);
  if (tools) parts.push(`${tools} 次工具调用`);
  if (turn.usage && (turn.usage.input || turn.usage.output)) parts.push(`${turn.usage.input + turn.usage.output} tokens`);
  if (turn.usage?.models.length) parts.push(turn.usage.models.join(', '));
  if (turn.status === 'done' && parts.length === 0) return null;
  return (
    <div className="run-foot muted">
      {turn.status === 'running' && !turn.lost && <><span className="spinner" aria-hidden="true" /><span>运行中</span></>}
      {turn.status === 'awaiting' && <span>{openQuestions(turn).length > 0 && pendingConfirmations(turn).length === 0 ? '等你回答' : '等待你的决定'}</span>}
      {parts.length > 0 && <span>{parts.join(' · ')}</span>}
      {(turn.status === 'running' || turn.status === 'awaiting') && <button type="button" className="ghost" onClick={onCancel}>停止</button>}
    </div>
  );
}

type Answering = (call: ToolStep, body: QuestionAnswer) => Promise<string | null>;
/** the card of the agent's questions (D126), loaded when one is first shown. A tab from before a deployment asks for a file that is gone */
const QuestionCard = lazy<ComponentType<QuestionCardProps>>(() => import('./QuestionCard.tsx').catch(() => ({
  default: ({ call, plain }: QuestionCardProps) => <>{plain}{call.state === 'asking' && <p className="error">提问的卡片没能加载，请刷新页面，或直接在下面打字回答。</p>}</> })));

function BlockView({ block, streaming, cites, onDecide, onAnswer, onDownload, surfaces }: { block: Block; streaming: boolean; cites: CiteInfo | null; onDecide(call: ToolStep, d: 'confirm' | 'reject'): void; onAnswer: Answering; onDownload?(ref: string, name: string): void; surfaces?: Surfaces }) {
  switch (block.kind) {
    case 'text':
      return <div className={`text ${!block.done && streaming ? 'streaming' : ''}`}><Markdown text={block.text} cites={cites} /></div>;
    case 'tool': {
      const plain = <ToolCard call={block.call} onDecide={onDecide} />;
      if (block.call.tool !== ASK || block.call.state === 'running' || block.call.state === 'denied') return plain;
      return <Suspense fallback={plain}><QuestionCard call={block.call} plain={plain} onAnswer={(body) => onAnswer(block.call, body)} /></Suspense>;
    }
    case 'context':
      if (block.skipped) return <div className="context-chip muted" title={block.skipped}>没有带上企业知识（{block.skipped}）</div>;
      if (block.stale) return <div className="context-chip muted">企业知识在运行中有更新</div>;
      return <div className="context-chip" title={block.packageId}>依据了 {block.items ?? 0} 条企业知识{block.tokens ? ` · ${block.tokens} tokens` : ''}</div>;
    case 'notice':
      return <div className={`notice ${block.level}`}>{block.text}</div>;
    case 'said':
      return <SaidView text={block.text} fate="已送达" />;
    case 'surface':
      return <SurfaceBlock key={block.runId} block={block} surfaces={surfaces} />;
    case 'file':
      return (
        <div className="delivered-file">
          <span className="file-chip">📄 {block.name} <small className="muted">{fileSize(block.size)}</small></span>
          <button type="button" className="secondary" onClick={() => onDownload?.(block.ref, block.name)}>下载</button>
        </div>
      );
  }
}

const TOOL_STATE: Record<ToolStep['state'], string> = { running: '调用中', pending: '等待确认', asking: '等你回答', confirmed: '已确认', rejected: '已拒绝', expired: '已过期', denied: '不允许', done: '完成', failed: '失败', unanswered: '未执行' };

/** the tools that have a name in words: what the member allows with 允许 is said, not spelled (D110), and so is what asks them (D126) */
const NAMED = new Map([['browser__browser_form', '浏览器 · 准备表单'], ['browser__browser_submit', '浏览器 · 提交表单'], [ASK, '向你提问']]);

export function toolLabel(tool: string): string {
  const named = NAMED.get(tool);
  if (named) return named;
  const [server, ...rest] = tool.split('__');
  return rest.length ? `${server} · ${rest.join('__')}` : tool;
}

function pretty(args: string): string {
  try { return JSON.stringify(JSON.parse(args), null, 2); } catch { return args; }
}

/** a tool card's drawn mark; the state is said in words beside it */
const Mark = ({ d }: { d: string }) => <svg width={14} height={14} viewBox="0 0 16 16" aria-hidden="true"><path d={d} /></svg>;

function ToolCard({ call, onDecide }: { call: ToolStep; onDecide(call: ToolStep, d: 'confirm' | 'reject'): void }) {
  const [open, setOpen] = useState(call.state === 'pending');
  useEffect(() => { if (call.state === 'pending') setOpen(true); }, [call.state]);
  const args = pretty(call.args);
  const shown = call.state === 'pending' && hasOwnCard(call.tool); // by the card that asks, where no character of them takes effect (D107, D115)
  return (
    <div className={`tool state-${call.state}`}>
      {call.connection !== undefined && <ConnectPrompt id={call.connection} />}
      <button type="button" className="tool-head" aria-expanded={open} onClick={() => setOpen((v) => !v)}>
        <span className="tool-icon" aria-hidden="true"><Mark d={call.state === 'running' ? 'M8 2.5a5.5 5.5 0 1 0 5.5 5.5' : call.state === 'pending' || call.state === 'asking' ? 'M5.5 3.5v9M10.5 3.5v9' : call.state === 'done' || call.state === 'confirmed' ? 'm3 8.5 3.5 3.5L13 4.5' : 'm4 4 8 8m0-8-8 8'} /></span>
        <span className="tool-name">{toolLabel(call.tool)}</span>
        <span className={`tool-state ${call.state}`}>{TOOL_STATE[call.state]}</span>
        <span className="tool-caret" aria-hidden="true"><Mark d={open ? 'm4 6 4 4 4-4' : 'm6 4 4 4-4 4'} /></span>
      </button>
      {open && (
        <div className="tool-body">
          {call.args && !shown && <div className="tool-section"><span className="label">参数</span><pre className="mono">{args}</pre></div>}
          {call.reason && <div className="tool-section"><span className="label">原因</span><span>{call.reason}</span></div>}
          {call.result !== undefined && <Result text={call.result} />}
          {call.state === 'pending' && <Approval call={call} onDecide={onDecide} />}
        </div>
      )}
    </div>
  );
}

// "需要先连接 <title>": the id passed the connection pattern when the event was read; the title is the member's own list's (plain text);
// the button is a link to the Workspace's own page, built here from the id - nothing of the event or the tool's result is a link
function ConnectPrompt({ id }: { id: string }) {
  const { titleOf, open } = useContext(ConnectionPromptContext);
  return (
    <div className="connect-prompt" role="note">
      <span>需要先连接 {titleOf(id)}</span>
      {open && <a className="button" href={connectionPath(id)} onClick={(e) => { e.preventDefault(); open(id); }}>去连接</a>}
      <span className="muted">连接之后，再问一次。</span>
    </div>
  );
}

function Result({ text }: { text: string }) {
  const [all, setAll] = useState(false);
  const limit = 1200;
  const shown = all || text.length <= limit ? text : text.slice(0, limit);
  return (
    <div className="tool-section">
      <span className="label">结果</span>
      <pre className="mono">{shown}{!all && text.length > limit && '…'}</pre>
      {text.length > limit && <button type="button" className="ghost" onClick={() => setAll((v) => !v)}>{all ? '收起' : `展开全部（${text.length} 字符）`}</button>}
    </div>
  );
}

function Approval({ call, onDecide }: { call: ToolStep; onDecide(call: ToolStep, d: 'confirm' | 'reject'): void }) {
  const { left, clock } = useLeft(call.expiresAt);
  const [busy, setBusy] = useState<'confirm' | 'reject' | null>(null);
  const go = (d: 'confirm' | 'reject') => { setBusy(d); onDecide(call, d); };
  // D105: undefined for a tool that opens no address; null when the address cannot be told, and then there is nothing to allow (D109)
  const opening = useMemo(() => (opensAddress(call.tool) ? readOpening(call.asked) : undefined), [call]);
  // D110: the same for a tool that submits a form (D111)
  const form = useMemo(() => (submitsForm(call.tool) ? readForm(call.asked) : undefined), [call]);
  const id = useId();
  return (
    <div className="approval" role="group" aria-label="需要你的确认">
      <p><strong>智能体想要调用 {toolLabel(call.tool)}。</strong> {opening === null ? '看不出它要打开哪个地址，只能拒绝。' : form === null ? '看不出它要提交什么，只能拒绝。' : '允许它执行吗？'}{left !== null && (left > 0 ? ` 请求将在 ${clock} 后过期，过期视为拒绝。` : ' 请求已过期。')}</p>
      {opening && <BrowseCard opening={opening} id={id} />}
      {form && <FormCard form={form} id={id} />}
      <div className="actions">
        {opening !== null && form !== null && <button type="button" aria-describedby={form ? describes(form, id) : opening && `${opening.parts || opening.chosen ? `${id}w ` : ''}${id}h`} disabled={busy !== null || left === 0} onClick={() => go('confirm')}>允许</button>}
        <button type="button" className="secondary" disabled={busy !== null || left === 0} onClick={() => go('reject')}>拒绝</button>
      </div>
    </div>
  );
}

export function when(iso: string): string {
  const t = new Date(iso).getTime();
  if (!Number.isFinite(t)) return '';
  const d = Date.now() - t;
  if (d < 60_000) return '刚刚';
  if (d < 3_600_000) return `${Math.floor(d / 60_000)} 分钟前`;
  if (d < 86_400_000) return `${Math.floor(d / 3_600_000)} 小时前`;
  if (d < 7 * 86_400_000) return `${Math.floor(d / 86_400_000)} 天前`;
  return new Date(iso).toLocaleDateString();
}

export { assistantText };
