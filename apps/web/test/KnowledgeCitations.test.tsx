import { describe, expect, it, vi } from 'vitest';
import { render, screen, fireEvent, waitFor, within } from '@testing-library/react';
import { RunSources } from '../src/Sources.tsx';
import { Inbox } from '../src/Inbox.tsx';
import { App } from '../src/App.tsx';
import { Api, ApiError } from '../src/api.ts';
import type { InboxItem, KnowledgeSource } from '../src/types.ts';

const kb = (n: number, extra: Partial<KnowledgeSource> = {}): KnowledgeSource => ({ n, title: `Doc ${n}`, documentId: `doc_${n}`, where: `第 ${n} 页`, source: 'policies', cited: true, ...extra });

describe('knowledge sources in the citation list', () => {
  it('gives each knowledge source "打开" at its place and "报错" that carries the place', async () => {
    const open = vi.fn();
    const report = vi.fn(async () => {});
    render(<RunSources knowledgeSources={[kb(1), kb(2)]} knowledge={{ open, report }} />);
    const first = screen.getByText('Doc 1').closest('li')!;
    fireEvent.click(within(first).getByText('打开'));
    expect(open).toHaveBeenCalledWith('doc_1', '第 1 页');
    fireEvent.click(within(first).getByText('报错'));
    expect((within(first).getByLabelText('位置') as HTMLInputElement).value).toBe('第 1 页');
    fireEvent.click(within(first).getByText('提交报错'));
    expect(report).not.toHaveBeenCalled(); // a report says what is wrong
    fireEvent.change(within(first).getByLabelText('哪里不对'), { target: { value: '这一页的金额错了' } });
    fireEvent.click(within(first).getByText('提交报错'));
    await waitFor(() => expect(report).toHaveBeenCalledWith('doc_1', '第 1 页', '这一页的金额错了'));
    await waitFor(() => expect(within(first).getByText(/已报错/)).toBeTruthy());
    // the other entry has its own, closed form
    expect(within(screen.getByText('Doc 2').closest('li')!).queryByLabelText('哪里不对')).toBeNull();
  });

  it('says why when the report did not go, and keeps what the member wrote', async () => {
    const report = vi.fn(async () => { throw Object.assign(new Error('x'), { message: 'no such document' }); });
    render(<RunSources knowledgeSources={[kb(1)]} knowledge={{ open: () => {}, report }} />);
    fireEvent.click(screen.getByText('报错'));
    fireEvent.change(screen.getByLabelText('哪里不对'), { target: { value: '错了' } });
    fireEvent.click(screen.getByText('提交报错'));
    await waitFor(() => expect(screen.getByRole('alert').textContent).toMatch(/报错失败/));
    expect((screen.getByLabelText('哪里不对') as HTMLTextAreaElement).value).toBe('错了');
  });

  it('tells a report that idp-cmi limited (twenty an hour) in those words', async () => {
    const report = vi.fn(async () => { throw new ApiError(429, 'RATE_LIMITED', 'slow down'); });
    render(<RunSources knowledgeSources={[kb(1)]} knowledge={{ open: () => {}, report }} />);
    fireEvent.click(screen.getByText('报错'));
    fireEvent.change(screen.getByLabelText('哪里不对'), { target: { value: '错了' } });
    fireEvent.click(screen.getByText('提交报错'));
    await waitFor(() => expect(screen.getByRole('alert').textContent).toMatch(/每小时最多 20 次/));
  });

  it('has the actions only for a document id that is one, only for knowledge, and only when the page can act', () => {
    const { container, rerender } = render(<RunSources knowledgeSources={[kb(1, { documentId: '../x?y=1' }), kb(2)]} sources={[{ n: 3, title: 'W', url: 'https://e.example/', cited: true }]} knowledge={{ open: () => {}, report: async () => {} }} />);
    expect(within(screen.getByText('Doc 1').closest('li')!).queryByText('打开')).toBeNull();
    expect(within(screen.getByText('Doc 2').closest('li')!).queryByText('打开')).toBeTruthy();
    expect(within(screen.getByText('W').closest('li')!).queryByText('打开')).toBeNull();
    rerender(<RunSources knowledgeSources={[kb(2)]} />);
    expect(container.textContent).not.toContain('报错');
  });

  it('shows a place that is hostile as plain text, and passes it on cleaned', () => {
    const open = vi.fn();
    const { container } = render(<RunSources knowledgeSources={[kb(1, { where: '<img src=x onerror=alert(1)>‮第 1 页' })]} knowledge={{ open, report: async () => {} }} />);
    expect(container.querySelector('img')).toBeNull();
    fireEvent.click(screen.getByText('打开'));
    expect(open).toHaveBeenCalledWith('doc_1', '<img src=x onerror=alert(1)>第 1 页');
  });
});

const runItem: InboxItem = { itemId: 'r1', workspaceId: 'w1', producer: 'p', externalRef: 'run:ws_1', kind: 'run', title: 'Ask — finished', ref: { system: 'host', kind: 'run', id: 'ws_1' }, priority: 'normal', actions: [], entities: [], status: 'open',
  knowledgeSources: [kb(1)], version: 1, createdAt: '2026-12-01T00:00:00Z', updatedAt: '2026-12-01T00:00:00Z' };
const ws = { workspaceId: 'w1', name: 'us-ops', displayName: 'US' };

describe('the locator of a citation (D36)', () => {
  const loc = { headings: ['总则', '适用范围'], page: 3 };
  it('hands the structured place to "打开" together with the label, and "报错" still carries the label', async () => {
    const open = vi.fn();
    const report = vi.fn(async () => {});
    render(<RunSources knowledgeSources={[kb(1, { locator: loc, where: '总则 > 适用范围 p.3' })]} knowledge={{ open, report }} />);
    fireEvent.click(screen.getByText('打开'));
    expect(open).toHaveBeenCalledWith('doc_1', '总则 > 适用范围 p.3', loc);
    fireEvent.click(screen.getByText('报错'));
    expect((screen.getByLabelText('位置') as HTMLInputElement).value).toBe('总则 > 适用范围 p.3');
    fireEvent.change(screen.getByLabelText('哪里不对'), { target: { value: '错了' } });
    fireEvent.click(screen.getByText('提交报错'));
    await waitFor(() => expect(report).toHaveBeenCalledWith('doc_1', '总则 > 适用范围 p.3', '错了'));
  });

  it('opens by `where` alone for a source of an older run, and does not pass a locator that is not one', () => {
    const open = vi.fn();
    render(<RunSources knowledgeSources={[kb(1), kb(2, { locator: { page: '3' } as never }), kb(3, { locator: 'page 3' as never })]} knowledge={{ open, report: async () => {} }} />);
    for (const t of ['Doc 1', 'Doc 2', 'Doc 3']) fireEvent.click(within(screen.getByText(t).closest('li')!).getByText('打开'));
    expect(open.mock.calls).toEqual([['doc_1', '第 1 页'], ['doc_2', '第 2 页'], ['doc_3', '第 3 页']]);
  });

  it('opens at the place the locator names even when the source has no `where`', () => {
    const open = vi.fn();
    render(<RunSources knowledgeSources={[kb(1, { where: undefined, locator: loc })]} knowledge={{ open, report: async () => {} }} />);
    fireEvent.click(screen.getByText('打开'));
    expect(open).toHaveBeenCalledWith('doc_1', undefined, loc);
  });
});

describe('the inbox', () => {
  it('has a "知识库报错" section fed live from idp-cmi for the member, and keeps nothing', async () => {
    const reports = [{ reportId: 'r1', documentId: 'a', uri: 'kb://ops/a.pdf', title: '运价表', where: '第 3 页', text: '数字<b>不对</b>', reportedBy: 'carol', reportedAt: '2026-12-02T08:00:00Z', status: 'open' }];
    const knowledgeReports = vi.fn(async () => reports);
    const resolveReport = vi.fn(async () => ({}));
    const onOpenDocument = vi.fn();
    const { container } = render(<Inbox api={{ knowledgeReports, resolveReport } as unknown as Api} ws={ws} items={[]} apps={[]} confirm={async () => true} notify={() => {}} onChanged={() => {}} knowledge onOpenDocument={onOpenDocument} />);
    expect(screen.getByRole('heading', { name: '知识库报错' })).toBeTruthy();
    await screen.findByText('数字<b>不对</b>');
    expect(knowledgeReports).toHaveBeenCalledWith({ assignedToMe: 'true', status: 'open' });
    expect(container.querySelector('b')).toBeNull();
    fireEvent.click(screen.getByText('打开文档'));
    expect(onOpenDocument).toHaveBeenCalledWith('a', '第 3 页');
    fireEvent.click(screen.getByText('标为已处理'));
    await waitFor(() => expect(resolveReport).toHaveBeenCalledWith('r1', ''));
    await waitFor(() => expect(knowledgeReports).toHaveBeenCalledTimes(2)); // read again: the list is idp-cmi's, not a copy
  });

  it('has no such section when the workspace has no knowledge base, and says when idp-cmi cannot be asked', async () => {
    const knowledgeReports = vi.fn(async () => []);
    const { unmount } = render(<Inbox api={{ knowledgeReports } as unknown as Api} ws={ws} items={[]} apps={[]} confirm={async () => true} notify={() => {}} onChanged={() => {}} />);
    expect(screen.queryByText('知识库报错')).toBeNull();
    expect(knowledgeReports).not.toHaveBeenCalled();
    unmount();
    const down = vi.fn(async () => { throw new Error('down'); });
    render(<Inbox api={{ knowledgeReports: down } as unknown as Api} ws={ws} items={[]} apps={[]} confirm={async () => true} notify={() => {}} onChanged={() => {}} knowledge />);
    await waitFor(() => expect(screen.getByText(/暂时无法读取/)).toBeTruthy());
  });

  it('passes the citation actions to a run item\'s sources', () => {
    const open = vi.fn();
    render(<Inbox api={{} as Api} ws={ws} items={[runItem]} apps={[]} confirm={async () => true} notify={() => {}} onChanged={() => {}} knowledgeActions={{ open, report: async () => {} }} />);
    fireEvent.click(screen.getByText('打开'));
    expect(open).toHaveBeenCalledWith('doc_1', '第 1 页');
  });
});

const ops = { name: 'ops', displayName: 'Ops', scope: 'team', source: 'ops-handbook', status: 'active', canWrite: true, canManage: true };
const mine = { name: 'personal-bob-1', displayName: 'Bob', scope: 'subject', source: 'member-notes', status: 'active', canWrite: true, canManage: false };
const readable = { name: 'hr', displayName: 'HR', scope: 'organization', source: 'hr', status: 'active', canWrite: false, canManage: false };

describe('the shell', () => {
  const build = (me: Record<string, unknown>, bases: unknown[]) => {
    const urls: string[] = [];
    const fetcher = (async (url: string) => {
      urls.push(url);
      const json = (v: unknown) => new Response(JSON.stringify(v), { status: 200 });
      if (url === '/shell-config.json') return json({ devMode: true, version: 't' });
      if (url === '/v1/me') return json({ subject: 's', tenant: 't', roles: ['ws-member'], ...me });
      if (url === '/v1/workspaces') return json({ workspaces: [{ workspaceId: 'w1', name: 'us-ops', displayName: 'US operations' }] });
      if (url === '/v1/knowledge/bases') return json({ knowledgeBases: bases });
      if (url.startsWith('/v1/knowledge/documents')) return json({ documents: [] });
      if (url.startsWith('/v1/knowledge/reports')) return json({ reports: [] });
      if (url.endsWith('/apps')) return json({ apps: [] });
      if (/\/inbox(\?|$)/.test(url)) return json({ items: [] });
      return new Promise<Response>(() => {});
    }) as unknown as typeof fetch;
    const store = new Map<string, string>([['idp-workspace.token', 'tok']]);
    return { api: new Api(fetcher, { getItem: (k) => store.get(k) ?? null, setItem: (k, v) => void store.set(k, v), removeItem: (k) => void store.delete(k) }), urls };
  };

  it('offers "我的知识库" to a member and "知识库管理" only to a manager of some base', async () => {
    const member = build({ knowledge: true }, [mine, readable]);
    const a = render(<App api={member.api} />);
    expect(await a.findByText('我的知识库')).toBeTruthy();
    await waitFor(() => expect(member.urls).toContain('/v1/knowledge/bases'));
    expect(a.queryByText('知识库管理')).toBeNull(); // hidden for a member who manages no base
    a.unmount();
    const manager = build({ knowledge: true }, [mine, readable, { ...ops }]);
    const b = render(<App api={manager.api} />);
    expect(await b.findByText('知识库管理')).toBeTruthy();
    b.unmount();
  });

  it('offers "知识库管理" for a base the member can manage and for no other: the flags are idp-cmi\'s, not a guess from roles', async () => {
    // a base that is only readable, a personal base that is writable, and one that is archived and managed (an administrator sees it) but not writable
    const a = build({ knowledge: true }, [readable, mine]);
    const only = render(<App api={a.api} />);
    await only.findByText('我的知识库');
    await waitFor(() => expect(a.urls).toContain('/v1/knowledge/bases'));
    expect(only.queryByText('知识库管理')).toBeNull();
    only.unmount();
    const archived = build({ knowledge: true }, [readable, { ...ops, status: 'archived', canWrite: false }]);
    const b = render(<App api={archived.api} />);
    expect(await b.findByText('知识库管理')).toBeTruthy(); // can manage it, even though it cannot take an upload
    b.unmount();
    const admin = build({ knowledge: true, roles: ['ws-admin'] }, [readable]);
    const c = render(<App api={admin.api} />);
    await c.findByText('我的知识库');
    expect(c.queryByText('知识库管理')).toBeNull(); // the workspace's own administrator role is not a right over knowledge
  });

  it('offers neither when the workspace has no knowledge base configured, and asks nothing', async () => {
    const none = build({ knowledge: false }, [{ ...ops }]);
    const a = render(<App api={none.api} />);
    await a.findByText('收件箱是空的。');
    expect(a.queryByText('我的知识库')).toBeNull();
    expect(a.queryByText('知识库管理')).toBeNull();
    expect(none.urls.filter((u) => u.startsWith('/v1/knowledge'))).toEqual([]);
  });

  it('opens a citation at its locator through the whole shell: the inbox item, the document page, the outline, the read', async () => {
    const item = { itemId: 'r1', workspaceId: 'w1', producer: 'p', externalRef: 'run:ws_1', kind: 'run', title: 'Ask — finished', ref: { system: 'host', kind: 'run', id: 'ws_1' }, priority: 'normal', actions: [], entities: [], status: 'open',
      knowledgeSources: [{ n: 1, title: 'Handbook', documentId: 'doc_1', where: 'words HOST used', cited: true, locator: { page: 3, headings: ['总则'] } }], version: 1, createdAt: '2026-12-01T00:00:00Z', updatedAt: '2026-12-01T00:00:00Z' };
    const reads: unknown[] = [];
    const fetcher = (async (url: string, init?: RequestInit) => {
      const json = (v: unknown) => new Response(JSON.stringify(v), { status: 200 });
      if (url === '/shell-config.json') return json({ devMode: true, version: 't' });
      if (url === '/v1/me') return json({ subject: 's', tenant: 't', roles: ['ws-member'], knowledge: true });
      if (url === '/v1/workspaces') return json({ workspaces: [{ workspaceId: 'w1', name: 'us-ops', displayName: 'US' }] });
      if (url === '/v1/knowledge/bases') return json({ knowledgeBases: [] });
      if (url === '/v1/knowledge/documents/doc_1') return json({ documentId: 'doc_1', title: 'Handbook', uri: 'kb://ops/h.pdf', status: 'active', version: 1 });
      if (url === '/v1/knowledge/documents/doc_1/outline') return json({ outline: [{ locator: { headings: ['总则'], page: 3 }, label: '总则 · Page 3', chunkCount: 1 }] });
      if (url === '/v1/knowledge/documents/doc_1/read') { reads.push(JSON.parse(String(init?.body))); return json({ package: { items: [{ excerpt: 'the text of that place' }] } }); }
      if (url.endsWith('/apps')) return json({ apps: [] });
      if (/\/inbox(\?|$)/.test(url)) return json({ items: [item] });
      if (url.startsWith('/v1/knowledge/reports')) return json({ reports: [] });
      return new Promise<Response>(() => {});
    }) as unknown as typeof fetch;
    const store = new Map<string, string>([['idp-workspace.token', 'tok']]);
    const api = new Api(fetcher, { getItem: (k) => store.get(k) ?? null, setItem: (k, v) => void store.set(k, v), removeItem: (k) => void store.delete(k) });
    const a = render(<App api={api} />);
    fireEvent.click(await a.findByText('打开'));
    expect(await a.findByText('the text of that place')).toBeTruthy();
    expect(reads).toEqual([{ locator: { headings: ['总则'], page: 3 } }]); // the outline's own locator, found by what the source's locator says, not by the words of `where`
    expect(a.getByText('当前位置：总则 · Page 3')).toBeTruthy();
  });

  it('opens the page of "我的知识库" and "知识库管理" from the navigation', async () => {
    const m = build({ knowledge: true }, [mine, { ...ops }]);
    const a = render(<App api={m.api} />);
    fireEvent.click(await a.findByText('我的知识库'));
    await waitFor(() => expect(m.urls.some((u) => u.startsWith('/v1/knowledge/documents') && u.includes('knowledgeBase=me'))).toBe(true));
    fireEvent.click(await a.findByText('知识库管理'));
    await waitFor(() => expect(m.urls.some((u) => u.startsWith('/v1/knowledge/documents') && u.includes('knowledgeBase=ops'))).toBe(true));
  });
});
