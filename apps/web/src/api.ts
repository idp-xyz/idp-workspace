// The shell's client of the workspace API (same origin). The bearer token lives in sessionStorage
// for the tab only; it is never given to an app frame (ADR-0001 D5).
import type { AuditEvent, ConversationDeletion, KbBase, KbDocument, KbDuplicate, KbImport, KbOutlineEntry, KbPassage, KbReport, Connection, ConnectionResult, Conversation, InboxItem, InstalledApp, InstallationRow, Invocation, MemberFile, MemoryItem, Me, Member, Release, Workspace, WorkContext } from './types.ts';
import type { AGUIEvent, HostMessage, HostRun, HostToolCall } from './agent/events.ts';
import { sseParser } from './sse.ts';
import type { SSEEvent } from './sse.ts';

/** a member's answer to the agent's questions (contract QuestionAnswer, D125): one for each question in their order, words of their own, or none */
export type QuestionAnswer = { answers: { selected?: number[]; text?: string }[] } | { reply: string } | { skip: true };

/** idp-host's answer about a surface; read strictly where it is used */
export interface SurfaceView { snapshot: AGUIEvent; bound: unknown; asOf: string }

export class ApiError extends Error {
  status: number;
  code: string;
  constructor(status: number, code: string, message: string) {
    super(message);
    this.status = status;
    this.code = code;
  }
}

const TOKEN = 'idp-workspace.token';

/** the ApiError a failed response stands for (its body is a problem document when the workspace answered) */
async function problemOf(res: Response): Promise<ApiError> {
  let err: { code?: string; message?: string } = {};
  try { err = ((await res.json()) as { error?: typeof err }).error ?? {}; } catch { /* not a problem document */ }
  return new ApiError(res.status, err.code ?? `HTTP_${res.status}`, err.message ?? res.statusText);
}

export interface Store { getItem(k: string): string | null; setItem(k: string, v: string): void; removeItem(k: string): void }

/** how often the inbox stream is refused with one token before it gives up */
const REFUSALS = 5;
/** how long an event stream may carry nothing: idp-host and the workspace send a keep-alive every 15 s */
const SILENCE = 45_000;

/** where the inbox stream is: the last event's id, and whether it was ever connected */
export interface StreamPlace { last: string; opened: boolean }

export class Api {
  private fetcher: typeof fetch;
  private store: Store;
  /** retryMs is how long the inbox stream waits before reconnecting. */
  retryMs: number;
  constructor(fetcher: typeof fetch = (...a) => fetch(...a), store: Store = sessionStorage, retryMs = 2000) {
    this.fetcher = fetcher;
    this.store = store;
    this.retryMs = retryMs;
  }

  get token(): string | null { return this.store.getItem(TOKEN); }
  signIn(token: string) { this.store.setItem(TOKEN, token.trim()); }
  signOut() { this.store.removeItem(TOKEN); }

  async request<T>(method: string, path: string, body?: unknown, headers: Record<string, string> = {}, signal?: AbortSignal): Promise<T> {
    const res = await this.fetcher(path, {
      method,
      headers: { Authorization: `Bearer ${this.token ?? ''}`, ...(body !== undefined ? { 'Content-Type': 'application/json' } : {}), ...headers },
      body: body !== undefined ? JSON.stringify(body) : undefined, signal,
    });
    const text = await res.text();
    const json = text ? JSON.parse(text) : null; // 204 has no body
    if (!res.ok) {
      const err = json?.error ?? {};
      throw new ApiError(res.status, err.code ?? `HTTP_${res.status}`, err.message ?? res.statusText);
    }
    return json as T;
  }

  /** the member's own conversation memory in idp-cmi; ApiError 404 NOT_CONFIGURED when the workspace has none (ADR-0001 D21) */
  memory() { return this.request<{ memories: MemoryItem[] }>('GET', '/v1/me/memory').then((r) => r.memories); }
  /** the member's memory as the CMI's export document (ADR-0001 D36) */
  exportMemory() { return this.request<Record<string, unknown>>('GET', '/v1/me/memory/export'); }
  deleteMemory(id: string) { return this.request<{ revoked: number }>('DELETE', `/v1/me/memory/${encodeURIComponent(id)}`); }
  deleteAllMemory() { return this.request<{ revoked: number }>('DELETE', '/v1/me/memory'); }

  me() { return this.request<Me>('GET', '/v1/me'); }

  // ---- the knowledge pages (D35): the member's own calls to idp-cmi, through the workspace ----
  /** the knowledge bases the member manages (not their personal one) */
  knowledgeBases() { return this.request<{ knowledgeBases: KbBase[] }>('GET', '/v1/knowledge/bases').then((r) => r.knowledgeBases); }
  knowledgeDocuments(query: Record<string, string> = {}) {
    const q = new URLSearchParams(query).toString();
    return this.request<{ documents: KbDocument[] }>('GET', `/v1/knowledge/documents${q ? `?${q}` : ''}`).then((r) => r.documents ?? []);
  }
  knowledgeDocument(id: string) { return this.request<KbDocument>('GET', `/v1/knowledge/documents/${encodeURIComponent(id)}`); }
  /** writes a version that waits for its original (the original follows with uploadOriginal) */
  createKnowledgeDocument(body: Record<string, unknown>) { return this.request<KbDocument>('POST', '/v1/knowledge/documents', body); }
  /** streams the file's bytes to idp-cmi; a copy of a document already in the base comes back as duplicateOf */
  async uploadOriginal(id: string, file: Blob, mediaType: string): Promise<{ duplicateOf?: KbDuplicate } & Partial<KbDocument>> {
    return this.sendBlob('PUT', `/v1/knowledge/documents/${encodeURIComponent(id)}/original`, file, mediaType);
  }
  /** a zip to the import job: the job's id; its entries are read with importStatus */
  async startImport(file: Blob, query: Record<string, string> = {}): Promise<{ importId: string }> {
    const q = new URLSearchParams(query).toString();
    return this.sendBlob('POST', `/v1/knowledge/imports${q ? `?${q}` : ''}`, file, 'application/zip');
  }
  /** the import job; its entries are paged: `after` is the cursor idp-cmi gave (`next`), `limit` the size of a page */
  importStatus(id: string, page: { after?: string; limit?: number } = {}) {
    const q = new URLSearchParams({ ...(page.after ? { after: page.after } : {}), ...(page.limit ? { limit: String(page.limit) } : {}) }).toString();
    return this.request<KbImport>('GET', `/v1/knowledge/imports/${encodeURIComponent(id)}${q ? `?${q}` : ''}`);
  }
  reprocessDocument(id: string) { return this.request<KbDocument>('POST', `/v1/knowledge/documents/${encodeURIComponent(id)}/ingest`); }
  revokeDocument(id: string, reason = '') { return this.request<KbDocument>('DELETE', `/v1/knowledge/documents/${encodeURIComponent(id)}${reason ? `?reason=${encodeURIComponent(reason)}` : ''}`); }
  knowledgeOutline(id: string) {
    return this.request<KbOutlineEntry[] | { outline?: KbOutlineEntry[]; locations?: KbOutlineEntry[]; items?: KbOutlineEntry[] }>('GET', `/v1/knowledge/documents/${encodeURIComponent(id)}/outline`)
      .then((r) => (Array.isArray(r) ? r : r?.outline ?? r?.locations ?? r?.items ?? []));
  }
  /** the text of one place of a document, as the passages idp-cmi reads there */
  readPlace(id: string, locator?: object): Promise<KbPassage[]> {
    return this.request<{ package?: { items?: { excerpt?: string; ref?: string }[] } }>('POST', `/v1/knowledge/documents/${encodeURIComponent(id)}/read`, locator ? { locator } : {})
      .then((r) => (r?.package?.items ?? []).filter((i) => typeof i.excerpt === 'string').map((i) => ({ text: i.excerpt as string, ref: i.ref })));
  }
  reportKnowledge(id: string, report: { where?: string; text: string }) { return this.request<{ reportId: string }>('POST', `/v1/knowledge/documents/${encodeURIComponent(id)}/reports`, report); }
  knowledgeReports(query: Record<string, string> = {}) {
    const q = new URLSearchParams(query).toString();
    return this.request<{ reports: KbReport[] } | KbReport[]>('GET', `/v1/knowledge/reports${q ? `?${q}` : ''}`).then((r) => (Array.isArray(r) ? r : r?.reports ?? []));
  }
  resolveReport(id: string, note: string) { return this.request<KbReport>('POST', `/v1/knowledge/reports/${encodeURIComponent(id)}/resolve`, { note }); }
  /** the original as a file to save (the bearer cannot go on a plain link): the bytes and the name the server gave it */
  async downloadOriginal(id: string): Promise<{ blob: Blob; name: string }> {
    const res = await this.fetcher(`/v1/knowledge/documents/${encodeURIComponent(id)}/original`, { headers: { Authorization: `Bearer ${this.token ?? ''}` } });
    if (!res.ok) throw await problemOf(res);
    const m = /filename\*=UTF-8''([^;]+)|filename="?([^";]+)"?/i.exec(res.headers.get('Content-Disposition') ?? '');
    let name = 'original';
    try { name = decodeURIComponent(m?.[1] ?? m?.[2] ?? name); } catch { /* keep the default */ }
    return { blob: await res.blob(), name };
  }
  private async sendBlob<T>(method: string, path: string, file: Blob, mediaType: string): Promise<T> {
    const res = await this.fetcher(path, { method, headers: { Authorization: `Bearer ${this.token ?? ''}`, 'Content-Type': mediaType }, body: file });
    if (!res.ok) throw await problemOf(res);
    const text = await res.text();
    return (text ? JSON.parse(text) : {}) as T;
  }

  // ---- connected services (D30): the member's own accounts at third parties, kept by idp-mcp-bridge ----
  connections() { return this.request<{ connections: Connection[] }>('GET', '/v1/me/connections').then((r) => r.connections); }
  /** starts connecting: the server records the start for this member and returns the third party's authorization page, where the browser goes */
  connect(id: string, opts: { reviewer?: boolean; returnPath?: string } = {}) {
    return this.request<{ url: string }>('POST', `/v1/me/connections/${encodeURIComponent(id)}/authorization`, { ...(opts.reviewer ? { reviewer: true } : {}), ...(opts.returnPath ? { returnPath: opts.returnPath } : {}) }).then((r) => r.url);
  }
  /** finishes it with what the third party's redirect carried, exactly as received */
  finishConnection(params: { code: string; state: string; iss: string; error: string }) { return this.request<ConnectionResult>('POST', '/v1/me/connections/callback', params); }
  disconnect(id: string, reviewer = false) { return this.request<null>('DELETE', `/v1/me/connections/${encodeURIComponent(id)}${reviewer ? '/reviewer' : ''}/grant`); }

  // ---- administration (ws-admin; the server enforces it) ----
  createWorkspace(name: string, displayName: string) { return this.request<Workspace>('POST', '/api/v1/workspaces', { name, displayName }); }
  members(ws: string) { return this.request<{ members: Member[] }>('GET', `/api/v1/workspaces/${encodeURIComponent(ws)}/members`).then((r) => r.members); }
  putMember(ws: string, subject: string, roles: string[]) { return this.request<Member>('PUT', `/api/v1/workspaces/${encodeURIComponent(ws)}/members/${encodeURIComponent(subject)}`, { roles }); }
  removeMember(ws: string, subject: string) { return this.request<null>('DELETE', `/api/v1/workspaces/${encodeURIComponent(ws)}/members/${encodeURIComponent(subject)}`); }
  releases() { return this.request<{ releases: Release[] }>('GET', '/api/v1/apps').then((r) => r.releases); }
  publish(manifest: unknown) { return this.request<Release>('POST', '/api/v1/apps', manifest); }
  revoke(name: string, version: string, reason: string) { return this.request<Release>('POST', `/api/v1/apps/${encodeURIComponent(name)}/${encodeURIComponent(version)}/revoke`, { reason }); }
  installations(ws: string) { return this.request<{ installations: InstallationRow[] }>('GET', `/api/v1/workspaces/${encodeURIComponent(ws)}/installations`).then((r) => r.installations); }
  install(ws: string, app: string, version: string, config: Record<string, unknown>, revision?: number) {
    return this.request<InstallationRow>('PUT', `/api/v1/workspaces/${encodeURIComponent(ws)}/installations/${encodeURIComponent(app)}`, { version, config }, revision ? { 'If-Match': String(revision) } : {});
  }
  uninstall(ws: string, app: string) { return this.request<null>('DELETE', `/api/v1/workspaces/${encodeURIComponent(ws)}/installations/${encodeURIComponent(app)}`); }
  audit(limit = 50) { return this.request<{ events: AuditEvent[] }>('GET', `/api/v1/audit?limit=${limit}`).then((r) => r.events); }

  shellConfig() { return this.request<{ devMode: boolean; version: string; oidc?: { issuer: string; clientId: string; scope: string } }>('GET', '/shell-config.json'); }
  appToken(ws: string, app: string) { return this.request<{ token: string; expiresAt: string }>('POST', `/v1/workspaces/${encodeURIComponent(ws)}/apps/${encodeURIComponent(app)}/token`); }
  workspaces() { return this.request<{ workspaces: Workspace[] }>('GET', '/v1/workspaces').then((r) => r.workspaces); }
  workspace(ws: string) { return this.request<{ workspace: Workspace; roles: string[]; member: boolean }>('GET', `/v1/workspaces/${encodeURIComponent(ws)}`); }
  apps(ws: string) { return this.request<{ apps: InstalledApp[] }>('GET', `/v1/workspaces/${encodeURIComponent(ws)}/apps`).then((r) => r.apps); }
  inbox(ws: string, query: Record<string, string> = {}) {
    const q = new URLSearchParams(query).toString();
    return this.request<{ items: InboxItem[] }>('GET', `/v1/workspaces/${encodeURIComponent(ws)}/inbox${q ? `?${q}` : ''}`).then((r) => r.items);
  }
  mark(ws: string, itemId: string, marks: { read?: boolean; archived?: boolean }) {
    return this.request<InboxItem>('POST', `/v1/workspaces/${encodeURIComponent(ws)}/inbox/${itemId}/marks`, marks);
  }
  context(ws: string) { return this.request<WorkContext>('GET', `/v1/workspaces/${encodeURIComponent(ws)}/context`); }
  setContext(ws: string, ctx: Partial<WorkContext>, version?: number) {
    return this.request<WorkContext>('PUT', `/v1/workspaces/${encodeURIComponent(ws)}/context`,
      { entities: ctx.entities ?? [], app: ctx.app, thread: ctx.thread, itemId: ctx.itemId }, version !== undefined ? { 'If-Match': String(version) } : {});
  }
  /** the member's own invocations in the workspace, newest first */
  invocations(ws: string, limit = 100) {
    return this.request<{ invocations: Invocation[] }>('GET', `/v1/workspaces/${encodeURIComponent(ws)}/invocations?limit=${limit}`).then((r) => r.invocations);
  }
  /** invoke an action; a fresh idempotency key per user gesture makes a double click harmless. */
  invoke(ws: string, call: { app: string; action: string; input?: Record<string, unknown>; itemId?: string; threadId?: string }, key: string = crypto.randomUUID()): Promise<Invocation> {
    return this.request<Invocation>('POST', `/v1/workspaces/${encodeURIComponent(ws)}/actions/invoke`, call, { 'Idempotency-Key': key });
  }

  // ---- the member's files (D23) ----
  /** uploads a file as the member's; the server checks its type, content and size */
  async uploadFile(ws: string, file: Blob, name: string): Promise<MemberFile> {
    const res = await this.fetcher(`/v1/workspaces/${encodeURIComponent(ws)}/files?name=${encodeURIComponent(name)}`, {
      method: 'POST', headers: { Authorization: `Bearer ${this.token ?? ''}`, 'Content-Type': 'application/octet-stream' }, body: file,
    });
    const text = await res.text();
    let json: { error?: { code?: string; message?: string } } & Partial<MemberFile> = {};
    try { json = text ? JSON.parse(text) : {}; } catch { /* not JSON */ }
    if (!res.ok) throw new ApiError(res.status, json.error?.code ?? `HTTP_${res.status}`, json.error?.message ?? res.statusText);
    return json as MemberFile;
  }
  files(ws: string, source = '', limit = 500) {
    const q = new URLSearchParams({ limit: String(limit), ...(source ? { source } : {}) }).toString();
    return this.request<{ files: MemberFile[] }>('GET', `/v1/workspaces/${encodeURIComponent(ws)}/files?${q}`).then((r) => r.files);
  }
  deleteFile(ws: string, id: string) { return this.request<null>('DELETE', `/v1/workspaces/${encodeURIComponent(ws)}/files/${encodeURIComponent(id)}`); }
  /** the file's bytes (the bearer cannot go on a plain link); the caller saves them */
  async fileContent(ws: string, id: string): Promise<Blob> {
    const res = await this.fetcher(`/v1/workspaces/${encodeURIComponent(ws)}/files/${encodeURIComponent(id)}/content`, { headers: { Authorization: `Bearer ${this.token ?? ''}` } });
    if (!res.ok) {
      let err: { code?: string; message?: string } = {};
      try { err = ((await res.json()) as { error?: typeof err }).error ?? {}; } catch { /* not a problem document */ }
      throw new ApiError(res.status, err.code ?? `HTTP_${res.status}`, err.message ?? res.statusText);
    }
    return res.blob();
  }
  // ---- conversations with the agents (D22): the member's own runs and threads, relayed to idp-host ----
  conversations(ws: string, limit = 50) {
    return this.request<{ conversations: Conversation[] }>('GET', `/v1/workspaces/${encodeURIComponent(ws)}/conversations?limit=${limit}`).then((r) => r.conversations);
  }
  /** the member's deletions of conversations that are not finished (H6): what the page shows progress of after a reload */
  conversationDeletions(ws: string) {
    return this.request<{ deletions?: ConversationDeletion[] }>('GET', `/v1/workspaces/${encodeURIComponent(ws)}/conversations?limit=1`).then((r) => r.deletions ?? []);
  }
  /** deletes the member's conversation: 202 with the job (the workspace hides it at once; idp-host and this workspace are cleaned by a durable job) */
  deleteConversation(ws: string, threadId: string) {
    return this.request<ConversationDeletion>('DELETE', `/v1/workspaces/${encodeURIComponent(ws)}/conversations/${encodeURIComponent(threadId)}`);
  }
  conversationDeletion(ws: string, threadId: string) {
    return this.request<ConversationDeletion>('GET', `/v1/workspaces/${encodeURIComponent(ws)}/conversations/${encodeURIComponent(threadId)}/deletion`);
  }
  run(ws: string, runId: string, signal?: AbortSignal) { return this.request<HostRun>('GET', `/v1/workspaces/${encodeURIComponent(ws)}/runs/${encodeURIComponent(runId)}`, undefined, {}, signal); }
  runToolCalls(ws: string, runId: string) {
    return this.request<{ toolCalls: HostToolCall[] }>('GET', `/v1/workspaces/${encodeURIComponent(ws)}/runs/${encodeURIComponent(runId)}/tool-calls`).then((r) => r.toolCalls);
  }
  decide(ws: string, runId: string, toolCallId: string, decision: 'confirm' | 'reject') {
    return this.request<HostToolCall>('POST', `/v1/workspaces/${encodeURIComponent(ws)}/runs/${encodeURIComponent(runId)}/tool-calls/${encodeURIComponent(toolCallId)}/decide`, { decision });
  }
  /** the member's answer to the agent's questions (D125): the same one again is not a second one */
  answer(ws: string, runId: string, toolCallId: string, body: QuestionAnswer) {
    return this.request<unknown>('POST', `/v1/workspaces/${encodeURIComponent(ws)}/runs/${encodeURIComponent(runId)}/tool-calls/${encodeURIComponent(toolCallId)}/answer`, body);
  }
  cancelRun(ws: string, runId: string) { return this.request<HostRun>('POST', `/v1/workspaces/${encodeURIComponent(ws)}/runs/${encodeURIComponent(runId)}/cancel`); }
  /** says something to the run in progress (D120); the key is the message's: another try with it is not a second message */
  sayToRun(ws: string, runId: string, content: string, key: string) {
    return this.request<{ messageId: string; state: string }>('POST', `/v1/workspaces/${encodeURIComponent(ws)}/runs/${encodeURIComponent(runId)}/messages`, { content }, { 'Idempotency-Key': key });
  }
  /** the last refresh of the run's surface that idp-host keeps; null (204) when there was none (D53) */
  surface(ws: string, runId: string, signal: AbortSignal) { return this.request<SurfaceView | null>('GET', `/v1/workspaces/${encodeURIComponent(ws)}/runs/${encodeURIComponent(runId)}/surface`, undefined, {}, signal); }
  /** asks for new data; set holds only what the member set on a control (D54) */
  refreshSurface(ws: string, runId: string, set: Record<string, number | null>, signal: AbortSignal) {
    return this.request<SurfaceView>('POST', `/v1/workspaces/${encodeURIComponent(ws)}/runs/${encodeURIComponent(runId)}/surface/refresh`, { set }, {}, signal);
  }
  threadMessages(ws: string, threadId: string) {
    return this.request<{ messages: HostMessage[] }>('GET', `/v1/workspaces/${encodeURIComponent(ws)}/threads/${encodeURIComponent(threadId)}/messages`).then((r) => r.messages);
  }
  threadRuns(ws: string, threadId: string) {
    return this.request<{ runs: HostRun[] }>('GET', `/v1/workspaces/${encodeURIComponent(ws)}/threads/${encodeURIComponent(threadId)}/runs`).then((r) => r.runs);
  }
  /** follow a run's events once, from after the given event id: onEvent for each until idp-host closes
   * the stream (the run ended or stopped for a decision), the connection fails (it throws) or the signal aborts. onBytes: whatever arrived, keep-alives too. */
  runEvents(ws: string, runId: string, after: string, onEvent: (ev: AGUIEvent, id: string) => void, signal: AbortSignal, onBytes?: () => void): Promise<void> {
    return this.listen(`/v1/workspaces/${encodeURIComponent(ws)}/runs/${encodeURIComponent(runId)}/events${after ? `?after=${encodeURIComponent(after)}` : ''}`, after ? { 'Last-Event-ID': after } : {}, signal, {
      bytes: onBytes,
      event: (ev) => { try { onEvent(JSON.parse(ev.data) as AGUIEvent, ev.id); } catch { /* not an event: the position stays before it */ } },
    });
  }

  /** stream the inbox: onItem for each change until the signal aborts; reconnects from the last id, with the token of the moment. The server ends
   * a stream when its token expires (ADR-0001 D75); the new token may come a little later (a page that slept), so a stream that was open once
   * takes a few refusals of the same token before it gives up. at is where the stream is: whoever starts it again (D78) hands it on. onOpen: connected. */
  async stream(ws: string, onItem: (item: InboxItem) => void, signal: AbortSignal, at: StreamPlace = { last: '', opened: false }, onOpen?: () => void): Promise<void> {
    let refused = 0;
    let token: string | null = null;
    while (!signal.aborted) {
      if (token !== this.token) refused = 0;
      token = this.token;
      try {
        await this.listen(`/v1/workspaces/${encodeURIComponent(ws)}/inbox/stream${at.last ? `?after=${encodeURIComponent(at.last)}` : ''}`, {}, signal, {
          open: () => { at.opened = true; refused = 0; onOpen?.(); },
          event: (ev) => {
            if (ev.event !== 'item') return;
            at.last = ev.id;
            onItem(JSON.parse(ev.data) as InboxItem);
          },
        });
      } catch (e) {
        if (signal.aborted) return;
        if (e instanceof ApiError && (e.status === 403 || e.status === 404 || (e.status === 401 && (!at.opened || ++refused > REFUSALS)))) throw e;
      }
      await new Promise((r) => setTimeout(r, this.retryMs));
    }
  }

  /** reads one event stream until the server ends it. A connection that carries nothing for SILENCE may be half open - the other end gone without a
   * word, as after a sleep - and is given up: it throws, as any broken connection does. */
  private async listen(path: string, headers: Record<string, string>, signal: AbortSignal, on: { open?(): void; bytes?(): void; event(ev: SSEEvent): void }): Promise<void> {
    const conn = new AbortController();
    const stop = () => conn.abort();
    signal.addEventListener('abort', stop);
    if (signal.aborted) stop();
    let watch = setTimeout(stop, SILENCE);
    const heard = () => { clearTimeout(watch); watch = setTimeout(stop, SILENCE); };
    try {
      const res = await this.fetcher(path, { headers: { Authorization: `Bearer ${this.token ?? ''}`, Accept: 'text/event-stream', ...headers }, signal: conn.signal });
      if (!res.ok || !res.body) throw await problemOf(res);
      heard();
      on.open?.();
      const reader = res.body.pipeThrough(new TextDecoderStream()).getReader();
      const parse = sseParser();
      for (;;) {
        const { value, done } = await reader.read();
        if (done) return;
        heard();
        on.bytes?.();
        for (const ev of parse(value)) on.event(ev);
      }
    } finally {
      clearTimeout(watch);
      signal.removeEventListener('abort', stop);
      stop();
    }
  }
}
