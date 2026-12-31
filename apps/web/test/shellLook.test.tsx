// The look of the shell and its pages (ADR-0001 D64-D66): the structure the stylesheet hangs on, and the rule a new look must not break - a class is one
// of those written in the code, no element has a style, every string of data stays visible text.
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import type { ReactElement } from 'react';
import { describe, expect, it, vi } from 'vitest';
import { Admin } from '../src/Admin.tsx';
import { Api, ApiError } from '../src/api.ts';
import { App } from '../src/App.tsx';
import { Conversations } from '../src/Conversations.tsx';
import { Inbox } from '../src/Inbox.tsx';
import { DocTable } from '../src/KnowledgeDocs.tsx';
import { ReportList } from '../src/KnowledgeReports.tsx';
import { Launcher } from '../src/Launcher.tsx';
import { MemoryView } from '../src/Memory.tsx';
import { ConnectionsView } from '../src/Connections.tsx';
import AdminSchedules from '../src/AdminSchedules.tsx';
import Schedules from '../src/Schedules.tsx';
import type { Connection, InboxItem, InstalledApp, KbDocument, KbReport, Release } from '../src/types.ts';

const ws = { workspaceId: 'w1', name: 'ops', displayName: 'Ops' };
const AT = '2026-12-22T03:47:14Z';
const app = (word: string, input: Record<string, unknown>): InstalledApp => ({ installation: { installationId: 'x', app: 'orders', version: '1.0.0' }, digest: 'd', manifest: { name: 'orders', version: '1.0.0', title: word, publisher: 'p', capabilities: [],
  actions: [{ name: 'ask', title: word, description: word, target: { kind: 'host.run', agent: 'a' }, input }] } });
const MESSAGE = { type: 'object', required: ['message'], properties: { message: { type: 'string' } }, additionalProperties: false };

function shell(apps = [app('Orders', MESSAGE)]) {
  const fetcher = (async (url: string) => {
    const json = (v: unknown) => new Response(JSON.stringify(v), { status: 200 });
    if (url === '/shell-config.json') return json({ devMode: true, version: 't' });
    if (url === '/v1/me') return json({ subject: 's', tenant: 't', roles: ['ws-admin'], memory: true, connections: true });
    if (url === '/v1/workspaces') return json({ workspaces: [ws] });
    if (url === '/v1/workspaces/ops') return json({ workspace: ws, roles: [], member: true });
    if (url.endsWith('/apps')) return json({ apps });
    if (/\/inbox(\?|$)/.test(url)) return json({ items: [] });
    if (url === '/v1/me/memory') return json({ memories: [] });
    if (/\/conversations/.test(url)) return json({ conversations: [], deletions: [] });
    return new Promise<Response>(() => {});
  }) as unknown as typeof fetch;
  const store = new Map<string, string>([['idp-workspace.token', 'tok']]);
  return render(<App api={new Api(fetcher, { getItem: (k) => store.get(k) ?? null, setItem: (k, v) => void store.set(k, v), removeItem: (k) => void store.delete(k) })} />).container;
}

describe('the shell', () => {
  it('says which page is open with aria-current, on one button only', async () => {
    const c = shell();
    const current = () => [...c.querySelectorAll('.shell > nav [aria-current]')].map((b) => [b.textContent, b.getAttribute('aria-current')]);
    await screen.findByRole('button', { name: '记忆' });
    expect(current()).toEqual([['收件箱', 'page']]);
    fireEvent.click(screen.getByRole('button', { name: '记忆' }));
    expect(current()).toEqual([['记忆', 'page']]);
  });
  it('puts a page in the frame, and a conversation outside it', async () => {
    const c = shell();
    await screen.findByText('收件箱是空的。');
    expect(c.querySelectorAll('main > .page')).toHaveLength(1);
    expect(c.querySelector('.page > .inbox-view .empty')!.textContent).toBe('收件箱是空的。');
    fireEvent.click(await screen.findByRole('button', { name: '对话' }));
    await screen.findByRole('complementary', { name: '对话列表' });
    expect(c.querySelector('.page .chat')).toBeNull();
    expect(c.querySelector('main > .page')!.childNodes).toHaveLength(0); // :empty, so that it takes no room
  });
  it('draws its icons, hidden from the names of their buttons', async () => {
    shell();
    const theme = await screen.findByRole('button', { name: /^切换到/ });
    fireEvent.click(await screen.findByRole('button', { name: '对话' }));
    for (const b of [theme, await screen.findByRole('button', { name: '＋ 新对话' }), screen.getByRole('button', { name: '显示对话列表' })]) expect(b.querySelector('svg')!.getAttribute('aria-hidden')).toBe('true');
    expect(theme.textContent).toBe('');
  });
});

describe('the launcher', () => {
  it('names a field by its title when the schema has one, else by its property, in the text and for a screen reader', async () => {
    const api = { workspace: async () => ({ workspace: ws, roles: [], member: true }) } as unknown as Api;
    const input = { type: 'object', required: ['message', 'files'], properties: { message: { type: 'string', title: '想了解什么' }, files: { type: 'array' }, orderId: { type: 'string', title: 7 } } };
    const { container } = render(<Launcher api={api} ws={ws} apps={[app('Orders', input)]} confirm={async () => true} notify={() => {}} />);
    await screen.findByRole('form');
    expect([...container.querySelectorAll('.field > span')].map((s) => s.textContent)).toEqual(['想了解什么 *', 'files *', 'orderId']);
    for (const name of ['想了解什么', 'files', 'orderId']) expect(screen.getByRole('textbox', { name })).toBeTruthy();
  });
});

// ------------------------------------------------------------------------------------------------ the rule
/** every class these pages write; one that is not here came from somewhere else */
const CLASSES = new Set(['actions', 'active', 'admin', 'attached', 'awaiting', 'error', 'file-chip', 'file-pick', 'file-problems', 'chat-item', 'chat-item-meta', 'chat-item-title', 'chat-list', 'chat-side', 'chat-side-head', 'cite', 'closed', 'connection-list', 'connections', 'count', 'danger', 'deleting', 'done', 'empty', 'entity', 'failed', 'field', 'ghost', 'head', 'idle',
  'inbox', 'inbox-bar', 'inbox-filters', 'inbox-view', 'item', 'item-head', 'kb-docs', 'kind', 'launch', 'launch-form', 'launch-head', 'launcher', 'lead', 'link', 'md', 'memory', 'memory-bar', 'meta', 'mono', 'muted', 'ok', 'p-high', 'p-normal', 'p-urgent', 'primary-wide', 'prio', 'read', 'reason',
  'reports', 'reviewer', 'row', 'running', 'bar', 'check', 'chip', 'choices', 'consent', 'firing', 'focus', 'history', 'hold', 'more', 'next', 'presets', 'schedule-form', 'schedule-list', 'schedules', 'time', 'what', 'when', 'wide', 'zone', 'scope', 'secondary', 'state', 'status', 'summary', 'surface-sr', 'table', 'tabs', 'text', 'title', 'unread', 'uri', 'warn', 'label']);
/** the attributes that hold a string of data by design: names, tips and what is typed or sent back */
const WORDS = ['aria-label', 'title', 'value', 'placeholder'];

function structure(root: Element) { // the ids useId makes are counted through the file: they are left out
  const marks: string[] = [];
  for (const el of root.querySelectorAll('*')) {
    for (const c of el.classList) expect(CLASSES.has(c), `class ${c} on <${el.localName}>`).toBe(true);
    expect(el.hasAttribute('style'), `a style on <${el.localName}>`).toBe(false);
    marks.push(`${el.localName} ${[...el.attributes].map((a) => (WORDS.includes(a.name) ? a.name : `${a.name}=${a.value.replace(/_r_[0-9a-z]+_/g, '_r_')}`)).join(' ')}`);
  }
  return { marks, text: root.textContent! };
}

const nothing = () => {};
const yes = async () => true;
const item = (s: string, n: number, extra: Partial<InboxItem>): InboxItem => ({ itemId: `i${n}`, workspaceId: 'w1', producer: s, externalRef: 'e', kind: 'approval', title: s, summary: s, ref: { system: s, kind: s, id: s }, priority: 'normal', actions: [{ app: s, action: s, label: s }, { app: s, action: `${s}2`, label: s }],
  entities: [{ type: s, id: s }], status: 'open', version: 1, createdAt: AT, updatedAt: AT, ...extra });
// the scheduled tasks (D133): the names are the member's, the titles the app's, the codes the service's
const schedulesApi = (s: string) => ({ workspace: async () => ({ workspace: ws, roles: [], member: true }), request: async (_: string, path: string) => (path.endsWith('/grant') ? { state: 'active', expiresAt: '2027-03-01T00:00:00Z', held: false }
  : path.endsWith('/firings') ? { firings: [{ firingId: 'f', scheduleId: 'x', dueAt: AT, origin: 'time', status: 'failed', code: s, threadId: s }] }
  : { schedules: [{ scheduleId: 'x', workspaceId: 'w1', app: 'orders', action: 'ask', name: s, input: { message: s }, rule: { days: [1], at: ['08:00'], tz: 'Asia/Shanghai' }, status: 'paused', pausedCode: s, failures: 0, version: 1, createdAt: AT, updatedAt: AT, last: { firingId: 'f', scheduleId: 'x', dueAt: AT, origin: 'time', status: 'failed', code: s, threadId: s } }],
      members: [{ subject: s, grant: s, held: false, active: 1, started: 1 }], ...(path.includes('/admin/') ? { schedules: [{ scheduleId: 'x', workspaceId: s, subject: s, app: s, action: s, status: 'paused', pausedCode: s, lastDue: AT, lastStatus: s, failures: 1, started: 1, createdAt: AT }] } : {}) }) }) as unknown as Api;
const timed = (a: InstalledApp): InstalledApp => ({ ...a, manifest: { ...a.manifest, actions: a.manifest.actions.map((x) => ({ ...x, schedulable: true })) } });
const schedulesPage = (s: string) => <Schedules api={schedulesApi(s)} ws={ws} apps={[timed(app(s, { type: 'object', required: ['message'], properties: { message: { type: 'string', title: s, description: s } } }))]} ready={{}} confirm={yes} notify={nothing} onReturned={nothing} onOpenThread={nothing} />;
const PAGES: Record<string, (s: string) => { page: ReactElement; ready: () => Promise<unknown>; few: number }> = {
  'inbox items': (s) => ({ few: 12, ready: () => screen.findAllByRole('listitem'), page: <Inbox api={{} as Api} ws={ws} apps={[]} confirm={yes} notify={nothing} onChanged={nothing} onOpenRun={nothing} items={[item(s, 1, { priority: 'urgent' }), item(s, 2, { kind: 'run', title: `${s} — failed`, ref: { system: 'host', kind: 'run', id: 'ws_1' }, readAt: AT, priority: 'high' })]} /> }),
  // what the follower wrote (D68): the names of the files, of a tool, a failure's code and message, an unknown form
  "a run's words": (s) => ({ few: 9, ready: () => screen.findAllByRole('listitem'), page: <Inbox api={{} as Api} ws={ws} apps={[]} confirm={yes} notify={nothing} onChanged={nothing} items={[
    ['finished', `Files delivered: ${s}, ${s}.docx\n\nok`], ['awaiting confirmation', `The agent wants to call ${s} and waits for the run owner's confirmation in the conversation.`], ['awaiting confirmation', s], ['running', s],
    ['failed', `NEW_CODE ${s}`], ['failed', `MODEL_ERROR ${s}`], ['failed', s]].map(([state, summary], n) => item('t', n, { kind: 'run', actions: [], entities: [], producer: 'idp-workspace', title: `${s} — ${state}`, summary, ref: { system: 'host', kind: 'run', id: 'ws_1' } }))} /> }),
  'inbox items that are closed': (s) => ({ few: 3, ready: async () => fireEvent.click(screen.getByRole('tab', { name: /^全部/ })), page: <Inbox api={{} as Api} ws={ws} apps={[]} confirm={yes} notify={nothing} onChanged={nothing} items={[item(s, 1, { status: 'resolved', resolution: { outcome: s, by: s, at: AT } })]} /> }),
  'knowledge documents': (s) => ({ few: 12, ready: async () => {}, page: <DocTable onOpen={nothing} onRevoke={nothing} onReprocess={nothing} docs={[
    { documentId: s, title: s, uri: `kb://${s}`, status: s, version: 1, docType: s, owner: s, ingest: { state: s } }, { documentId: 'b', title: s, uri: `kb://${s}`, status: 'active', docType: s, owner: s, ingest: { state: 'failed', error: s } }, { documentId: 'c', title: s, uri: s, status: 'orphaned', duplicateOf: { reason: s } }] as KbDocument[]} /> }),
  'knowledge reports': (s) => ({ few: 6, ready: async () => {}, page: <ReportList canResolve onResolve={async () => {}} onOpen={nothing} reports={[{ reportId: 'r', documentId: s, uri: `kb://${s}`, title: s, where: s, text: s, reportedBy: s, reportedAt: AT, status: 'open' }, { reportId: 'q', documentId: s, uri: s, title: s, text: s, reportedBy: s, reportedAt: AT, status: 'resolved', resolvedBy: s, note: s }] as KbReport[]} /> }),
  members: (s) => ({ few: 3, ready: () => screen.findByRole('button', { name: '移除' }), page: <Admin api={{ members: async () => [{ subject: s, roles: [s, 'approver'], addedBy: s, addedAt: AT }] } as unknown as Api} workspaces={[{ ...ws, name: s }]} current={{ ...ws, displayName: s }} notify={nothing} onWorkspaces={nothing} /> }),
  'releases and installations': (s) => ({ few: 8, ready: async () => { fireEvent.click(screen.getByRole('tab', { name: '应用' })); await screen.findByRole('button', { name: '卸载' }); await screen.findByRole('button', { name: '撤销' }); }, page: <Admin workspaces={[]} current={ws} notify={nothing} onWorkspaces={nothing} api={{ members: async () => [], installations: async () => [{ installationId: 'n', app: s, version: s, config: {}, revision: 1, releaseStatus: 'published' }],
    releases: async () => ['published', 'revoked'].map((status, i) => ({ name: s, version: `${s}${i}`, digest: 'd', status, manifest: { name: s, version: s, title: s, publisher: s, capabilities: [], actions: [{ name: s }] }, publishedBy: s, publishedAt: AT, revocation: { by: s, at: AT, reason: s } })) as unknown as Release[] } as unknown as Api} /> }),
  conversations: (s) => ({ few: 1, ready: async () => { await waitFor(() => expect(document.querySelector('.chat-item-title')!.textContent).not.toBe('…')); }, page: <Conversations confirm={yes} notify={nothing} apps={[app('Orders', MESSAGE)]} ws={ws} api={{ workspace: async () => ({ workspace: ws, roles: [], member: true }), conversationDeletions: async () => [{ threadId: 'd', status: 'deleting', requestedAt: AT }], conversationDeletion: () => new Promise(() => {}),
    conversations: async () => [{ threadId: 't', app: s, action: s, agent: s, runs: 1, firstAt: AT, lastAt: AT, lastRunId: 'r' }], threadMessages: async () => [{ id: 'm', role: 'user', content: s }] } as unknown as Api} /> }),
  'scheduled tasks': (s) => ({ few: 3, page: schedulesPage(s), ready: async () => { fireEvent.click(await screen.findByRole('button', { name: '运行记录' })); await waitFor(() => expect(document.querySelector('.history li')).not.toBeNull()); } }),
  "a scheduled task's form": (s) => ({ few: 4, page: schedulesPage(s), ready: async () => { fireEvent.click(await screen.findByRole('button', { name: '编辑' })); await screen.findByRole('heading', { name: '编辑定时任务' }); } }),
  "the administrator's scheduled tasks": (s) => ({ few: 4, ready: () => screen.findByRole('heading', { name: '所有定时任务' }), page: <AdminSchedules api={schedulesApi(s)} workspaces={[{ ...ws, workspaceId: s, displayName: s }]} confirm={yes} notify={nothing} /> }),
  'inbox items of the scheduled tasks': (s) => ({ few: 4, ready: () => screen.findByText('定时任务已暂停'), page: <Inbox api={{} as Api} ws={ws} apps={[]} confirm={yes} notify={nothing} onChanged={nothing} onOpenSchedule={nothing} items={[item('t', 1, { actions: [], entities: [], producer: 'idp-workspace', kind: 'notification', title: `${s} — paused`, summary: s, ref: { system: `app:${s}`, kind: 'schedule', id: s } }),
    item('t', 2, { actions: [], entities: [], producer: 'idp-workspace', kind: 'notification', title: 'Scheduled tasks are paused', summary: s, ref: { system: 'external', kind: 'schedule-grant', id: s } }), item('t', 3, { actions: [], entities: [], producer: 'idp-workspace', title: s, summary: '', ref: { system: 'x', kind: 'schedule', id: s } })]} /> }),
  launcher: (s) => ({ few: 5, ready: () => screen.findByRole('form'), page: <Launcher confirm={yes} notify={nothing} ws={ws} api={{ workspace: async () => ({ workspace: ws, roles: [], member: true }) } as unknown as Api} apps={[app(s, { type: 'object', required: ['a'], properties: { a: { type: 'string', title: s, description: s }, b: { type: 'boolean', title: s, description: s } } })]} /> }),
  // the names of the files are the member's, the reasons of a refusal the server's
  "the launcher's files": (s) => ({ few: 7, page: <Launcher confirm={yes} notify={nothing} ws={ws} apps={[app(s, { type: 'object', properties: { a: { type: 'array', items: { format: 'idp-file' }, title: s, description: s } } })]}
    api={{ workspace: async () => ({ workspace: ws, roles: [], member: true }), uploadFile: async (_: string, f: File) => { if (f.size > 1) throw new ApiError(400, 'NEW_CODE', s); return { id: 'f1', name: f.name, size: 1 }; } } as unknown as Api} />,
  ready: async () => { fireEvent.change(await waitFor(() => { const e = document.querySelector('input[type=file]'); expect(e).not.toBeNull(); return e!; }), { target: { files: [new File(['x'], s), new File(['xx'], s)] } }); await screen.findByRole('alert'); } }),
  memory: (s) => ({ few: 2, ready: () => screen.findByRole('list'), page: <MemoryView confirm={yes} notify={nothing} api={{ memory: async () => [{ id: s, content: s, createdAt: AT, ref: s, tags: [] }] } as unknown as Api} /> }),
  connections: (s) => ({ few: 2, ready: () => screen.findByRole('list'), page: <ConnectionsView confirm={yes} notify={nothing} api={{ connections: async () => [{ id: s, title: s, status: 'connected', scope: s, reviewer: { status: 'reauthorization_required', reason: s } }, { id: `${s}2`, title: s, status: 'reauthorization_required', reason: s }] as Connection[] } as unknown as Api} /> }),
};

async function drawn(name: string, s: string) {
  const { page, ready } = PAGES[name](s);
  const { container } = render(page);
  await ready();
  const root = name === 'conversations' ? container.querySelector('.chat-side')! : container; // the rest of the page is conversationLook.test.tsx's
  const seen = structure(root);
  cleanup();
  return seen;
}

describe('strings are text, never a class, a style or an attribute', () => {
  // The same page with a harmless word is the measure: every element, class and attribute must be the same, and the text differ in the word only.
  const WORD = 'QQQ';
  // the summary of an item that the follower did not write is Markdown, whoever wrote it
  for (const name of Object.keys(PAGES)) for (const bad of ['muted', 'state done', 'x" onclick="alert(1)', 'red;background:url(//x)', '</style><b class=item>x</b>', '<img src=x onerror=alert(1)>', '[x](javascript:alert(1))', '**x**', `"'x`].filter((b) => !(b === '**x**' && name.startsWith('inbox items')))) {
    it(`${name}: ${JSON.stringify(bad)}`, async () => {
      const plain = await drawn(name, WORD), odd = await drawn(name, bad);
      expect(plain.text.split(WORD).length - 1).toBeGreaterThanOrEqual(PAGES[name](WORD).few);
      expect(odd.marks).toEqual(plain.marks);
      expect(odd.text).toBe(plain.text.replaceAll(WORD, () => bad));
    });
  }
});

describe('a field that names a choice picks among the classes of the code, and never becomes one', () => {
  // The measure is the same page with a word that names nothing. A value that is a class of the page, or a property of every object, names nothing either.
  const bases = { priority: 'urgent', kind: 'run', status: 'open' };
  const enums: Record<string, (s: string) => ReactElement> = {
    ...Object.fromEntries(Object.keys(bases).map((field) => [`an inbox item's ${field}`, (s: string) => <Inbox api={{} as Api} ws={ws} apps={[]} confirm={yes} notify={nothing} onChanged={nothing} items={[item('a', 1, { ...bases, [field]: s } as Partial<InboxItem>)]} />])),
    "a document's status and conversion": (s) => <DocTable onOpen={nothing} onRevoke={nothing} onReprocess={nothing} docs={[{ documentId: 'a', title: 'a', uri: 'a', status: s, ingest: { state: s, error: s } }, { documentId: 'b', title: 'b', uri: 'b', status: 'orphaned', duplicateOf: { reason: s } }] as KbDocument[]} />,
    "a failed conversion's error": (s) => <DocTable onOpen={nothing} onRevoke={nothing} onReprocess={nothing} docs={[{ documentId: 'a', title: 'a', uri: 'a', status: 'active', ingest: { state: 'failed', error: s } }] as KbDocument[]} />,
    "a report's status": (s) => <ReportList canResolve onResolve={async () => {}} onOpen={nothing} reports={[{ reportId: 'r', documentId: 'd', uri: 'u', title: 't', text: 'x', reportedBy: 'a', reportedAt: AT, status: s }] as KbReport[]} />,
    "a connection's status": (s) => <ConnectionsView confirm={yes} notify={nothing} api={{ connections: async () => [{ id: 'a', title: 'a', status: s, reason: s, reviewer: { status: s, reason: s } }] as unknown as Connection[] } as unknown as Api} />,
    "a member's roles": (s) => <Admin api={{ members: async () => [{ subject: 'a', roles: [s], addedBy: 'a', addedAt: AT }] } as unknown as Api} workspaces={[]} current={ws} notify={nothing} onWorkspaces={nothing} />,
  };
  const HOSTILE = ['urgent x" onclick="alert(1)', 'high item unread', 'danger', 'failed', 'closed', 'toString', 'constructor', '__proto__'];
  for (const [name, page] of Object.entries(enums)) it(name, async () => {
    const seen = async (s: string) => {
      const { container } = render(page(s));
      const all = screen.queryByRole('tab', { name: /^全部/ });
      if (all) fireEvent.click(all); // an item whose status is unknown is not among the open ones
      await waitFor(() => expect(container.querySelector('.item, tbody tr, .reports > li, .connection-list > li')).not.toBeNull());
      const drawn = structure(container);
      cleanup();
      return drawn;
    };
    const plain = await seen('QQQ');
    // a conversion that "failed" is one of the table's own
    for (const bad of HOSTILE.filter((b) => !(b === 'failed' && name.includes('conversion')))) {
      const odd = await seen(bad);
      expect(odd.marks, bad).toEqual(plain.marks);
      expect(odd.text, bad).toBe(plain.text.replaceAll('QQQ', () => bad)); // where an unknown value is shown at all, it is shown as it came
    }
  });
  it('a known value has its class', () => {
    render(enums["an inbox item's priority"]('high'));
    expect(document.querySelector('.item')!.classList.contains('p-high')).toBe(true);
  });
});

describe('a toast of a framed app', () => {
  // The whole way: the message of the app's window, the bridge (packages/bridge), shellHandlers, App's notify, the toast. Only the network and the
  // frame's page are stand-ins; the app is a third party, and the level is the one word of it that chooses a class.
  const framed: InstalledApp = { ...app('Desk', MESSAGE), origin: 'https://desk.example' };
  framed.manifest = { ...framed.manifest, name: 'desk', entry: { url: 'https://desk.example/' }, capabilities: ['ui.notify'], actions: [] };
  async function told(level: unknown) {
    const c = shell([framed]);
    fireEvent.click(await screen.findByRole('button', { name: 'Desk' }));
    const frame = c.querySelector<HTMLIFrameElement>('iframe.app-frame')!;
    const rest = () => [...document.querySelectorAll('*')].filter((e) => !e.closest('.toast')).map((e) => [...e.attributes].map((a) => `${a.name}=${a.value}`).join(' '));
    const before = rest();
    fireEvent(window, new MessageEvent('message', { origin: 'https://desk.example', source: frame.contentWindow, data: { protocol: 'idp.bridge/v1', type: 'request', id: 'r1', method: 'ui.notify', params: { message: 'hello <b>x</b>', level } } }));
    const toast = await waitFor(() => { const t = c.querySelector('.toasts > *'); expect(t).not.toBeNull(); return t!; });
    expect(rest()).toEqual(before); // nothing of it anywhere else
    expect(toast.textContent).toBe('Desk: hello <b>x</b>');
    expect(toast.children).toHaveLength(0);
    expect(toast.getAttributeNames()).toEqual(['class']);
    return [...toast.classList];
  }
  for (const level of ['info', 'success', 'warning', 'error']) it(`${level} has its class`, async () => expect(await told(level)).toEqual(['toast', level]));
  for (const level of ['error x" onclick="alert(1)', 'success toasts', 'success error', 'constructor', '__proto__', 7, { error: 'error' }, ['success', 'toasts']]) {
    it(`${JSON.stringify(level)} has none`, async () => expect(await told(level)).toEqual(['toast']));
  }
});

describe('one main button in a group', () => {
  it('an item with two actions offers the first as the main one', () => {
    render(<Inbox api={{} as Api} ws={ws} apps={[]} confirm={yes} notify={vi.fn()} onChanged={nothing} items={[item('a', 1, {})]} />);
    const group = document.querySelector('.item .actions') as HTMLElement;
    expect(within(group).getAllByRole('button').map((b) => b.className)).toEqual(['', 'secondary', 'ghost']);
  });
});
