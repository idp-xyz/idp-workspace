import { describe, expect, it, vi } from 'vitest';
import { render, screen, fireEvent, waitFor, within } from '@testing-library/react';
import { MyKnowledge } from '../src/MyKnowledge.tsx';
import { KnowledgeAdmin } from '../src/KnowledgeAdmin.tsx';
import { ReportList } from '../src/KnowledgeReports.tsx';
import type { Api } from '../src/api.ts';

const docs = [
  { documentId: 'a', title: '运价表', uri: 'kb://personal-bob-1/a.pdf', knowledgeBase: 'personal-bob-1', status: 'active', version: 2, docType: '制度', owner: 'bob', validFrom: '2026-12-01T00:00:00Z', reviewDue: '2027-06-01T00:00:00Z', ingest: { state: 'succeeded' } },
  { documentId: 'b', title: '扫描件', uri: 'kb://personal-bob-1/b.pdf', knowledgeBase: 'personal-bob-1', status: 'pending', version: 1, ingest: { state: 'failed', error: 'corrupt' } },
  { documentId: 'c', title: '空文档', uri: 'kb://personal-bob-1/c.docx', knowledgeBase: 'personal-bob-1', status: 'pending', version: 1, ingest: { state: 'failed', error: 'no_text' } },
  { documentId: 'd', title: '正在转换的', uri: 'kb://personal-bob-1/d.pdf', knowledgeBase: 'personal-bob-1', status: 'pending', version: 1, ingest: { state: 'running' } },
  { documentId: 'e', title: '</td><img src=x onerror=alert(1)>‮', uri: 'kb://personal-bob-1/e‮.pdf', knowledgeBase: 'personal-bob-1', status: 'active', version: 1, ingest: { state: 'succeeded' } },
  { documentId: 'g', title: '重复的文件.pdf', uri: 'kb://personal-bob-1/copy.pdf', knowledgeBase: 'personal-bob-1', status: 'duplicate', version: 1, aliases: [] },
  { documentId: 'f', title: '别的库的文档', uri: 'kb://ops/f.pdf', knowledgeBase: 'ops', status: 'active', version: 1, ingest: { state: 'succeeded' } },
];

const fakeApi = (over: Record<string, unknown> = {}) => {
  const api = {
    knowledgeDocuments: vi.fn(async () => docs),
    revokeDocument: vi.fn(async () => ({ status: 'revoked' })),
    reprocessDocument: vi.fn(async () => ({ ingest: { state: 'queued' } })),
    knowledgeReports: vi.fn(async () => []),
    resolveReport: vi.fn(async () => ({ status: 'resolved' })),
    createKnowledgeDocument: vi.fn(),
    uploadOriginal: vi.fn(),
    startImport: vi.fn(),
    importStatus: vi.fn(),
    ...over,
  };
  return { api: api as unknown as Api, raw: api };
};

describe('MyKnowledge', () => {
  it('lists the member\'s own base with status, conversion progress and metadata, as text', async () => {
    const f = fakeApi();
    const { container } = render(<MyKnowledge api={f.api} confirm={async () => true} notify={() => {}} onOpen={() => {}} />);
    await screen.findByText('运价表');
    expect(f.raw.knowledgeDocuments).toHaveBeenCalledWith(expect.objectContaining({ knowledgeBase: 'me' }));
    const row = screen.getByText('运价表').closest('tr')!;
    for (const t of ['kb://personal-bob-1/a.pdf', '现行', '制度', 'bob', '2026-12-01', '2027-06-01', '已完成']) expect(row.textContent).toContain(t);
    expect(row.textContent).toContain('2'); // the version
    expect(within(screen.getByText('正在转换的').closest('tr')!).getByText('转换中')).toBeTruthy();
    expect(container.querySelector('img')).toBeNull();
    expect(container.textContent).not.toContain('‮');
    expect(screen.getByText('</td><img src=x onerror=alert(1)>')).toBeTruthy();
    expect(screen.queryByText('别的库的文档')).toBeNull(); // not in the member's own base: not "mine"
  });

  it('offers "重新处理" for failed and no_text conversions only', async () => {
    const f = fakeApi();
    render(<MyKnowledge api={f.api} confirm={async () => true} notify={() => {}} onOpen={() => {}} />);
    await screen.findByText('运价表');
    const btn = (title: string) => within(screen.getByText(title).closest('tr')!).queryByText('重新处理');
    expect(btn('运价表')).toBeNull();
    expect(btn('正在转换的')).toBeNull();
    expect(btn('扫描件')).toBeTruthy();
    expect(btn('空文档')).toBeTruthy();
    fireEvent.click(btn('空文档')!);
    await waitFor(() => expect(f.raw.reprocessDocument).toHaveBeenCalledWith('c'));
  });

  it('revokes only after the member says yes, and then asks again', async () => {
    const f = fakeApi();
    const confirm = vi.fn().mockResolvedValueOnce(false).mockResolvedValueOnce(true);
    render(<MyKnowledge api={f.api} confirm={confirm} notify={() => {}} onOpen={() => {}} />);
    await screen.findByText('运价表');
    const revoke = () => fireEvent.click(within(screen.getByText('运价表').closest('tr')!).getByText('撤回'));
    revoke();
    await waitFor(() => expect(confirm).toHaveBeenCalledTimes(1));
    expect(f.raw.revokeDocument).not.toHaveBeenCalled();
    revoke();
    await waitFor(() => expect(f.raw.revokeDocument).toHaveBeenCalledWith('a', expect.any(String)));
    await waitFor(() => expect(f.raw.knowledgeDocuments).toHaveBeenCalledTimes(2));
  });

  it('opens a document, and has the three ways to upload', async () => {
    const f = fakeApi();
    const onOpen = vi.fn();
    render(<MyKnowledge api={f.api} confirm={async () => true} notify={() => {}} onOpen={onOpen} />);
    fireEvent.click(await screen.findByText('运价表'));
    expect(onOpen).toHaveBeenCalledWith('a');
    for (const l of ['选择文件', '选择文件夹', '选择 zip']) expect(screen.getByLabelText(l)).toBeTruthy();
  });

  it('says so when there is nothing yet, and when idp-cmi refuses', async () => {
    const empty = fakeApi({ knowledgeDocuments: vi.fn(async () => []) });
    const { unmount } = render(<MyKnowledge api={empty.api} confirm={async () => true} notify={() => {}} onOpen={() => {}} />);
    await screen.findByText(/还没有文档/);
    unmount();
    const bad = fakeApi({ knowledgeDocuments: vi.fn(async () => { throw Object.assign(new Error('x'), { message: 'down' }); }) });
    render(<MyKnowledge api={bad.api} confirm={async () => true} notify={() => {}} onOpen={() => {}} />);
    await waitFor(() => expect(screen.getByRole('alert')).toBeTruthy());
  });
});

const bases = [
  { name: 'ops', displayName: '运营手册', scope: 'team', source: 'ops-handbook', status: 'active' as const, canWrite: true, canManage: true },
  { name: 'hr', displayName: '人事制度', scope: 'organization', source: 'hr', status: 'active' as const, canWrite: true, canManage: true },
];
const viewOnly = { name: 'policy', displayName: '只读的库', scope: 'tenant', source: 'policy', status: 'active' as const, canWrite: false, canManage: false };
const archived = { name: 'old', displayName: '旧手册', scope: 'team', source: 'old', status: 'archived' as const, canWrite: false, canManage: true };
const personal = { name: 'personal-bob-1', displayName: '我的', scope: 'subject', source: 'member-notes', status: 'active' as const, canWrite: true, canManage: false };
const report = { reportId: 'r1', documentId: 'a', uri: 'kb://ops/a.pdf', title: '运价表', where: '第 3 页', text: '<b>数字</b>不对‮', reportedBy: 'carol', reportedAt: '2026-12-02T08:00:00Z', status: 'open' };

describe('a document of status orphaned (an alias whose document is gone)', () => {
  const orphans = [
    { documentId: 'o1', title: '别名一.pdf', uri: 'kb://personal-bob-1/o1.pdf', knowledgeBase: 'personal-bob-1', status: 'orphaned', version: 1, duplicateOf: { reason: 'withdrawn' } },
    { documentId: 'o2', title: '别名二.pdf', uri: 'kb://personal-bob-1/o2.pdf', knowledgeBase: 'personal-bob-1', status: 'orphaned', version: 1, duplicateOf: { reason: 'replaced' } },
    { documentId: 'o3', title: '别名三.pdf', uri: 'kb://personal-bob-1/o3.pdf', knowledgeBase: 'personal-bob-1', status: 'orphaned', version: 1, duplicateOf: { reason: '<b>odd</b>\u202e reason' } },
    { documentId: 'o4', title: '别名四.pdf', uri: 'kb://personal-bob-1/o4.pdf', knowledgeBase: 'personal-bob-1', status: 'orphaned', version: 1, duplicateOf: { reason: 'expired' } },
    { documentId: 'o5', title: '别名五.pdf', uri: 'kb://personal-bob-1/o5.pdf', knowledgeBase: 'personal-bob-1', status: 'orphaned', version: 1, duplicateOf: { reason: 'erased' } },
    { documentId: 'o6', title: '别名六.pdf', uri: 'kb://personal-bob-1/o6.pdf', knowledgeBase: 'personal-bob-1', status: 'orphaned', version: 1, duplicateOf: { reason: 'failed' } },
    { documentId: 'o7', title: '别名七.pdf', uri: 'kb://personal-bob-1/o7.pdf', knowledgeBase: 'personal-bob-1', status: 'orphaned', version: 1, reason: 'withdrawn' },
  ];
  it('is shown in "my knowledge base" as an alias that no longer holds, with the reason and what to do', async () => {
    const f = fakeApi({ knowledgeDocuments: vi.fn(async () => orphans) });
    const { container } = render(<MyKnowledge api={f.api} confirm={async () => true} notify={() => {}} onOpen={() => {}} />);
    await screen.findByText('别名一.pdf');
    const row = (t: string) => screen.getByText(t).closest('tr')!;
    expect(row('别名一.pdf').textContent).toContain('别名已失效');
    expect(row('别名一.pdf').textContent).toMatch(/已被撤回/);
    expect(row('别名一.pdf').textContent).toMatch(/重新上传/);
    expect(row('别名二.pdf').textContent).toMatch(/已被新版本替换/);
    expect(row('别名三.pdf').textContent).toContain('<b>odd</b> reason'); // a reason it does not know is shown as text, cleaned
    expect(row('别名四.pdf').textContent).toMatch(/已过期/);
    expect(row('别名五.pdf').textContent).toMatch(/已被擦除/);
    expect(row('别名六.pdf').textContent).toMatch(/转换失败/);
    // the reason lives under duplicateOf: a `reason` at the top of the document is not where idp-cmi puts it
    expect(row('别名七.pdf').textContent).not.toMatch(/已被撤回/);
    expect(row('别名七.pdf').textContent).toMatch(/重新上传/);
    expect(container.querySelector('b')).toBeNull();
    expect(within(row('别名一.pdf')).queryByText('重新处理')).toBeNull();
  });

  it('is shown in the managers\' list the same way, and removing it asks about the alias', async () => {
    const f = fakeApi({ knowledgeDocuments: vi.fn(async (q: Record<string, string>) => orphans.map((o) => ({ ...o, knowledgeBase: q.knowledgeBase }))) });
    const confirm = vi.fn(async () => true);
    render(<KnowledgeAdmin api={f.api} bases={bases} confirm={confirm} notify={() => {}} onOpen={() => {}} />);
    await screen.findByText('别名一.pdf');
    expect(screen.getAllByText(/别名已失效/).length).toBe(7);
    fireEvent.click(within(screen.getByText('别名一.pdf').closest('tr')!).getByText('撤回'));
    await waitFor(() => expect(confirm).toHaveBeenCalled());
    expect((confirm.mock.calls[0] as unknown as string[])[0]).toMatch(/别名/);
  });
});

describe('a document of status duplicate (an alias placeholder)', () => {
  it('is shown as an alias of a document that is already there, with no conversion to retry, and revoking it removes the alias', async () => {
    const f = fakeApi();
    const confirm = vi.fn(async () => true);
    render(<MyKnowledge api={f.api} confirm={confirm} notify={() => {}} onOpen={() => {}} />);
    await screen.findByText('重复的文件.pdf');
    const row = screen.getByText('重复的文件.pdf').closest('tr')!;
    expect(row.textContent).toContain('重复（只入一份）');
    expect(within(row).queryByText('重新处理')).toBeNull();
    fireEvent.click(within(row).getByText('撤回'));
    await waitFor(() => expect(confirm).toHaveBeenCalledTimes(1));
    expect((confirm.mock.calls[0] as unknown as string[])[0]).toMatch(/别名/); // what the member is asked is what happens: an alias goes, the document stays
    await waitFor(() => expect(f.raw.revokeDocument).toHaveBeenCalledWith('g', expect.any(String)));
  });
});

describe('KnowledgeAdmin', () => {
  it('works on the base the manager picks: documents filtered by type, status, owner and review overdue', async () => {
    const f = fakeApi({ knowledgeReports: vi.fn(async () => [report]) });
    render(<KnowledgeAdmin api={f.api} bases={bases} confirm={async () => true} notify={() => {}} onOpen={() => {}} />);
    await screen.findByText('运价表');
    expect(f.raw.knowledgeDocuments).toHaveBeenLastCalledWith(expect.objectContaining({ knowledgeBase: 'ops' }));
    fireEvent.change(screen.getByLabelText('类别筛选'), { target: { value: '制度' } });
    fireEvent.change(screen.getByLabelText('状态筛选'), { target: { value: 'active' } });
    fireEvent.click(screen.getByLabelText('我负责的'));
    fireEvent.click(screen.getByLabelText('复核到期'));
    await waitFor(() => expect(f.raw.knowledgeDocuments).toHaveBeenLastCalledWith({ knowledgeBase: 'ops', docType: '制度', status: 'active', owner: 'me', reviewOverdue: 'true' }));
    fireEvent.change(screen.getByLabelText('知识库'), { target: { value: 'hr' } });
    await waitFor(() => expect(f.raw.knowledgeDocuments).toHaveBeenLastCalledWith(expect.objectContaining({ knowledgeBase: 'hr' })));
  });

  it('filters what it is given as well as asking for it, and shows only the picked base', async () => {
    const f = fakeApi({ knowledgeDocuments: vi.fn(async () => [
      { documentId: 'p1', title: '待转换一', uri: 'kb://ops/p1.pdf', knowledgeBase: 'ops', status: 'pending', docType: '制度', version: 1 },
      { documentId: 'p2', title: '现行二', uri: 'kb://ops/p2.pdf', knowledgeBase: 'ops', status: 'active', docType: '合同', version: 1 },
      { documentId: 'p3', title: '别的库三', uri: 'kb://hr/p3.pdf', knowledgeBase: 'hr', status: 'pending', docType: '制度', version: 1 },
    ]) });
    render(<KnowledgeAdmin api={f.api} bases={bases} confirm={async () => true} notify={() => {}} onOpen={() => {}} />);
    await screen.findByText('待转换一');
    expect(screen.queryByText('别的库三')).toBeNull(); // another base's document is not this base's
    fireEvent.change(screen.getByLabelText('状态筛选'), { target: { value: 'pending' } });
    await waitFor(() => expect(screen.queryByText('现行二')).toBeNull());
    expect(screen.getByText('待转换一')).toBeTruthy();
    fireEvent.change(screen.getByLabelText('类别筛选'), { target: { value: '合同' } });
    await waitFor(() => expect(screen.queryByText('待转换一')).toBeNull());
    expect(screen.getByText(/没有符合条件的文档/)).toBeTruthy();
  });

  it('uploads into the picked base, and lists its open reports to resolve', async () => {
    const f = fakeApi({ knowledgeReports: vi.fn(async () => [report]) });
    render(<KnowledgeAdmin api={f.api} bases={bases} confirm={async () => true} notify={() => {}} onOpen={() => {}} />);
    await screen.findByText('运价表');
    expect(screen.getByLabelText('业务对象')).toBeTruthy(); // the metadata form of the upload
    await waitFor(() => expect(f.raw.knowledgeReports).toHaveBeenCalledWith({ status: 'open', knowledgeBase: 'ops' }));
    expect(await screen.findByText(/不对/)).toBeTruthy();
  });

  it('lists the bases the member can manage and no other, and offers an upload only where the base can take one', async () => {
    const f = fakeApi({ knowledgeDocuments: vi.fn(async (q: Record<string, string>) => [{ ...docs[0], knowledgeBase: q.knowledgeBase }]) });
    render(<KnowledgeAdmin api={f.api} bases={[personal, viewOnly, archived, ...bases]} confirm={async () => true} notify={() => {}} onOpen={() => {}} />);
    const pick = screen.getByLabelText('知识库') as HTMLSelectElement;
    expect(Array.from(pick.options).map((o) => o.value)).toEqual(['old', 'ops', 'hr']); // not the personal base, not the one that is only readable
    // the first is the archived one: it is managed, so its documents and reports show, but it takes no upload
    await screen.findByText('运价表');
    expect(screen.queryByLabelText('业务对象')).toBeNull();
    expect(screen.getByText(/已归档|不能上传/)).toBeTruthy();
    expect(f.raw.knowledgeDocuments).toHaveBeenLastCalledWith(expect.objectContaining({ knowledgeBase: 'old' }));
    fireEvent.change(pick, { target: { value: 'ops' } });
    expect(await screen.findByLabelText('业务对象')).toBeTruthy();
    expect(screen.queryByText(/已归档|不能上传/)).toBeNull();
  });

  it('is told "no base to manage" when the member can manage none, even if some are visible', () => {
    const f = fakeApi();
    render(<KnowledgeAdmin api={f.api} bases={[personal, viewOnly]} confirm={async () => true} notify={() => {}} onOpen={() => {}} />);
    expect(screen.getByText(/没有可管理的知识库/)).toBeTruthy();
    expect(f.raw.knowledgeDocuments).not.toHaveBeenCalled();
  });

  it('says so to a manager of no base (the page is not offered to them, but a stale route still tells)', () => {
    const f = fakeApi();
    render(<KnowledgeAdmin api={f.api} bases={[]} confirm={async () => true} notify={() => {}} onOpen={() => {}} />);
    expect(screen.getByText(/没有可管理的知识库/)).toBeTruthy();
    expect(f.raw.knowledgeDocuments).not.toHaveBeenCalled();
  });
});

describe('ReportList', () => {
  it('shows a report as text only, opens its document at its place, and resolves with a note', async () => {
    const onResolve = vi.fn(async () => {});
    const onOpen = vi.fn();
    const { container } = render(<ReportList reports={[report]} canResolve onResolve={onResolve} onOpen={onOpen} />);
    expect(screen.getByText('<b>数字</b>不对')).toBeTruthy();
    expect(container.querySelector('b')).toBeNull();
    expect(container.textContent).not.toContain('‮');
    for (const t of ['运价表', '第 3 页', 'carol']) expect(container.textContent).toContain(t);
    fireEvent.click(screen.getByText('打开文档'));
    expect(onOpen).toHaveBeenCalledWith('a', '第 3 页');
    fireEvent.change(screen.getByLabelText('处理说明'), { target: { value: '已更正' } });
    fireEvent.click(screen.getByText('标为已处理'));
    await waitFor(() => expect(onResolve).toHaveBeenCalledWith('r1', '已更正'));
  });

  it('offers no resolve to a reader who cannot resolve, and shows a resolved one as resolved', () => {
    const open = render(<ReportList reports={[report]} canResolve={false} onResolve={async () => {}} onOpen={() => {}} />);
    expect(open.queryByText('标为已处理')).toBeNull(); // an open report, but the reader is not who may close it
    expect(open.getByText('打开文档')).toBeTruthy();
    open.unmount();
    render(<ReportList reports={[{ ...report, status: 'resolved', resolvedBy: 'dan', note: '好了' }]} canResolve={false} onResolve={async () => {}} onOpen={() => {}} />);
    expect(screen.queryByText('标为已处理')).toBeNull();
    expect(screen.getByText(/已处理/)).toBeTruthy();
    expect(screen.getByText(/好了/)).toBeTruthy();
  });
});
