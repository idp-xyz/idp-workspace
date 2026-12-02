import { describe, expect, it, vi } from 'vitest';
import { render, screen, fireEvent, waitFor, within } from '@testing-library/react';
import { KnowledgeUpload } from '../src/KnowledgeUpload.tsx';
import { ApiError } from '../src/api.ts';
import type { Api } from '../src/api.ts';

const file = (name: string, rel = '', type = '') => {
  const f = new File(['hello'], name, { type });
  if (rel) Object.defineProperty(f, 'webkitRelativePath', { value: rel });
  return f;
};
const pick = (label: string, files: File[]) => {
  const input = screen.getByLabelText(label) as HTMLInputElement;
  Object.defineProperty(input, 'files', { value: files, configurable: true });
  fireEvent.change(input);
};

function fake(extra: Record<string, unknown> = {}) {
  let n = 0;
  const api = {
    createKnowledgeDocument: vi.fn(async () => ({ documentId: `d${++n}`, status: 'pending' })),
    uploadOriginal: vi.fn(async () => ({ status: 'pending' })),
    startImport: vi.fn(async () => ({ importId: 'imp-1' })),
    importStatus: vi.fn(async () => ({ status: 'done', entries: [], counts: {} })),
    ...extra,
  };
  return { api: api as unknown as Api, raw: api };
}

describe('KnowledgeUpload', () => {
  it('has a folder picker that reads relative paths, and uploads a folder with a result for each file, duplicates told, a name idp-cmi would refuse refused', async () => {
    let call = 0;
    const f = fake({ uploadOriginal: vi.fn(async () => (++call === 2 ? { duplicateOf: { documentId: 'd1', uri: 'kb://me/运价/a.pdf' } } : { status: 'pending' })) });
    const onDone = vi.fn();
    render(<KnowledgeUpload api={f.api} base={null} notify={() => {}} onDone={onDone} />);
    const folder = screen.getByLabelText('选择文件夹') as HTMLInputElement;
    expect(folder.type).toBe('file');
    expect(folder.hasAttribute('webkitdirectory')).toBe(true);
    pick('选择文件夹', [file('a.pdf', '运价/a.pdf'), file('copy.pdf', '运价/copy.pdf'), file('.DS_Store', '运价/.DS_Store'), file('x.pdf', '运价/\u202efdp.x.pdf')]);
    await waitFor(() => expect(screen.getByText('与 kb://me/运价/a.pdf 相同，只入一份')).toBeTruthy());
    const list = screen.getByRole('list', { name: '上传结果' });
    const rows = within(list).getAllByRole('listitem');
    expect(rows).toHaveLength(4);
    expect(list.textContent).not.toContain('\u202e'); // the path of a file is the member's disk's text: cleaned where it is shown
    expect(rows[0].textContent).toMatch(/运价\/a\.pdf/);
    expect(rows[0].textContent).toMatch(/已入库/);
    expect(rows[2].textContent).toMatch(/跳过/);
    expect(f.raw.createKnowledgeDocument).toHaveBeenCalledTimes(2); // not the .DS_Store, and not the name with a bidirectional override: that one is refused
    expect(rows[3].textContent).toMatch(/失败/);
    expect(onDone).toHaveBeenCalled();
  });

  it('keeps a file that failed as a failure of that file, with the reason, and the others stored', async () => {
    const f = fake({ uploadOriginal: vi.fn(async (id: string) => { if (id === 'd1') throw Object.assign(new Error('x'), { message: 'quota exceeded' }); return {}; }) });
    render(<KnowledgeUpload api={f.api} base={null} notify={() => {}} />);
    pick('选择文件', [file('a.pdf'), file('b.pdf')]);
    await waitFor(() => expect(screen.getByText(/quota exceeded/)).toBeTruthy());
    expect(screen.getAllByText('已入库')).toHaveLength(1);
    expect(screen.getByText('失败')).toBeTruthy();
  });

  it('sends the metadata the form holds, and does not upload anything while a field is wrong', async () => {
    const f = fake();
    render(<KnowledgeUpload api={f.api} base={{ name: 'ops', displayName: 'Ops', scope: 'team', source: 'ops-handbook', status: 'active', canWrite: true, canManage: true }} notify={() => {}} />);
    fireEvent.change(screen.getByLabelText('业务对象'), { target: { value: 'customer:C1' } });
    fireEvent.change(screen.getByLabelText('类别'), { target: { value: '制度' } });
    fireEvent.change(screen.getByLabelText('生效日期'), { target: { value: '2026-12-01' } });
    fireEvent.change(screen.getByLabelText('负责人'), { target: { value: 'bob' } });
    fireEvent.change(screen.getByLabelText('复核日期'), { target: { value: '2026-11-01' } });
    pick('选择文件', [file('a.pdf')]);
    await waitFor(() => expect(screen.getByRole('alert').textContent).toMatch(/早于/));
    expect(f.raw.createKnowledgeDocument).not.toHaveBeenCalled();
    fireEvent.change(screen.getByLabelText('复核日期'), { target: { value: '2027-06-01' } });
    pick('选择文件', [file('a.pdf')]);
    await waitFor(() => expect(f.raw.createKnowledgeDocument).toHaveBeenCalledTimes(1));
    expect((f.raw.createKnowledgeDocument.mock.calls[0] as unknown[])[0]).toMatchObject({
      knowledgeBase: 'ops', source: 'ops-handbook', docType: '制度', owner: 'bob', validFrom: '2026-12-01T00:00:00Z', reviewDue: '2027-06-01T00:00:00Z', entities: [{ type: 'customer', id: 'C1' }],
    });
  });

  it('sends a zip to the import job and lists its entries until the job is done', async () => {
    const entries = [{ path: 'a.pdf', uri: 'kb://me/a.pdf', documentId: 'd1' }, { path: 'b.pdf', uri: 'kb://me/b.pdf', duplicateOf: { documentId: 'd1', uri: 'kb://me/a.pdf' } }, { path: 'x/‮gnp.exe', uri: '', error: 'type_not_allowed' }];
    const states = [{ status: 'running', entries: [entries[0]], counts: {} }, { status: 'done', entries, counts: { total: 3 } }];
    const f = fake({ importStatus: vi.fn(async () => states.shift() ?? { status: 'done', entries, counts: {} }) });
    render(<KnowledgeUpload api={f.api} base={null} notify={() => {}} pollMs={1} />);
    fireEvent.change(screen.getByLabelText('目录前缀'), { target: { value: '2026/q4' } });
    pick('选择 zip', [file('pack.zip', '', 'application/zip')]);
    await waitFor(() => expect(screen.getByText('与 kb://me/a.pdf 相同，只入一份')).toBeTruthy());
    const query = (f.raw.startImport.mock.calls[0] as unknown[])[1] as Record<string, string>;
    expect(query.pathPrefix).toBe('2026/q4');
    expect(query.knowledgeBase).toBe('me'); // a member's own base is named "me" (agreement note of the CMI side)
    expect(screen.getByText('导入完成')).toBeTruthy();
    expect(screen.getByText(/type_not_allowed/)).toBeTruthy();
    expect(screen.getByRole('list', { name: '导入结果' }).textContent).not.toContain('‮'); // a path from inside a zip is untrusted text
  });

  it('shows the error of an import entry as idp-cmi writes it, "<code>: message" or "internal error", as text', async () => {
    const entries = [
      { path: 'a/x.exe', uri: '', error: 'unsupported_type: x.exe is not a type this library takes' },
      { path: 'b.pdf', uri: '', error: 'internal error' },
      { path: 'c.pdf', uri: '', error: 'too_large: <b>51 MiB</b> is over the limit\u202e' },
    ];
    const f = fake({ importStatus: vi.fn(async () => ({ status: 'done', entries, counts: {} })) });
    const { container } = render(<KnowledgeUpload api={f.api} base={null} notify={() => {}} pollMs={1} />);
    pick('选择 zip', [file('pack.zip', '', 'application/zip')]);
    await screen.findByText('导入完成');
    const rows = within(screen.getByRole('list', { name: '导入结果' })).getAllByRole('listitem');
    expect(rows[0].textContent).toContain('失败：x.exe is not a type this library takes（unsupported_type）');
    expect(rows[1].textContent).toContain('失败：内部错误');
    expect(rows[2].textContent).toContain('失败：<b>51 MiB</b> is over the limit（too_large）');
    expect(container.querySelector('b')).toBeNull();
    expect(container.textContent).not.toContain('\u202e');
  });

  it('tries a zip again when idp-cmi answers 429 (an import shares its gate with the uploads of the caller)', async () => {
    let n = 0;
    const f = fake({ startImport: vi.fn(async () => { if (++n === 1) throw new ApiError(429, 'RATE_LIMITED', 'busy'); return { importId: 'imp-1' }; }), importStatus: vi.fn(async () => ({ status: 'done', entries: [], counts: {} })) });
    render(<KnowledgeUpload api={f.api} base={null} notify={() => {}} pollMs={1} />);
    pick('选择 zip', [file('pack.zip', '', 'application/zip')]);
    await screen.findByText('导入完成', undefined, { timeout: 3000 });
    expect(f.raw.startImport).toHaveBeenCalledTimes(2);
  });

  it('says what the limit of imports is and does not try again by itself', async () => {
    const f = fake({ startImport: vi.fn(async () => { throw new ApiError(429, 'IMPORT_LIMIT', 'too many imports'); }) });
    render(<KnowledgeUpload api={f.api} base={null} notify={() => {}} />);
    pick('选择 zip', [file('pack.zip', '', 'application/zip')]);
    await waitFor(() => expect(screen.getByRole('alert').textContent).toMatch(/3 个.*10 个.*1 GiB/s));
    expect(f.raw.startImport).toHaveBeenCalledTimes(1);
  });

  it('refuses a zip over 128 MiB on the page, says so with what to do instead, and takes one of exactly 128 MiB', async () => {
    const f = fake();
    render(<KnowledgeUpload api={f.api} base={null} notify={() => {}} pollMs={1} />);
    const big = file('big.zip', '', 'application/zip');
    Object.defineProperty(big, 'size', { value: 128 * 1024 * 1024 + 1 });
    pick('选择 zip', [big]);
    await waitFor(() => expect(screen.getByRole('alert').textContent).toMatch(/128 MiB/));
    expect(screen.getByRole('alert').textContent).toMatch(/几个 zip/);
    expect(screen.getByRole('alert').textContent).toMatch(/文件夹/);
    expect(f.raw.startImport).not.toHaveBeenCalled();
    const exact = file('exact.zip', '', 'application/zip');
    Object.defineProperty(exact, 'size', { value: 128 * 1024 * 1024 });
    pick('选择 zip', [exact]);
    await waitFor(() => expect(f.raw.startImport).toHaveBeenCalledTimes(1));
  });

  it('stops reading with a visible error when the status keeps giving the same next, and does not loop', async () => {
    const page = Array.from({ length: 100 }, (_, i) => ({ path: `f${i}.pdf`, uri: '', documentId: `d${i}` }));
    const f = fake({ importStatus: vi.fn(async () => ({ status: 'running', entries: page, next: '100', counts: {} })) });
    render(<KnowledgeUpload api={f.api} base={null} notify={() => {}} pollMs={1} />);
    pick('选择 zip', [file('pack.zip', '', 'application/zip')]);
    await waitFor(() => expect(screen.getByRole('alert').textContent).toMatch(/翻页/));
    await new Promise((r) => setTimeout(r, 50));
    expect((f.raw.importStatus.mock.calls as unknown[]).length).toBeLessThanOrEqual(2);
  });

  it('says that at most two files go up at a time', () => {
    render(<KnowledgeUpload api={fake().api} base={null} notify={() => {}} />);
    expect(screen.getByText(/同时最多 2 个/)).toBeTruthy();
  });

  it('says what a refused zip is, and a file that is not a zip is not sent', async () => {
    const f = fake({ startImport: vi.fn(async () => { throw Object.assign(new Error('x'), { message: 'too many entries' }); }) });
    render(<KnowledgeUpload api={f.api} base={null} notify={() => {}} />);
    pick('选择 zip', [file('notes.txt', '', 'text/plain')]);
    await waitFor(() => expect(screen.getByRole('alert').textContent).toMatch(/zip/));
    expect(f.raw.startImport).not.toHaveBeenCalled();
    pick('选择 zip', [file('pack.zip', '', 'application/zip')]);
    await waitFor(() => expect(screen.getByRole('alert').textContent).toMatch(/too many entries/));
  });
});
