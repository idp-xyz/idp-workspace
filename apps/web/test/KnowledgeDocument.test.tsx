import { describe, expect, it, vi } from 'vitest';
import { render, screen, fireEvent, waitFor } from '@testing-library/react';
import { KnowledgeDocument } from '../src/KnowledgeDocument.tsx';
import { ApiError } from '../src/api.ts';
import type { Api } from '../src/api.ts';

const doc = { documentId: 'd1', title: '运价表 2026', uri: 'kb://me/运价/2026.pdf', status: 'active', version: 2, aliases: ['kb://me/copy/2026-copy.pdf', 'kb://me/old‮/x.pdf'], original: { mediaType: 'application/pdf', byteSize: 10, sha256: 'ab' } };
const outline = [{ locator: { page: 1 }, label: '第 1 页\u202e', chunkCount: 2 }, { locator: { headings: ['总则', '适用范围'] }, label: '总则 > 适用范围', chunkCount: 3 }, { locator: { page: 9 }, label: '<img src=x onerror=alert(1)>', chunkCount: 1 }];

function fake(extra: Record<string, unknown> = {}) {
  const api = {
    knowledgeDocument: vi.fn(async () => doc),
    knowledgeOutline: vi.fn(async () => outline),
    readPlace: vi.fn(async () => [{ text: '运价：每公斤 3 元。\n<script>alert(1)</script> <b>bold</b>\u202e' }]),
    downloadOriginal: vi.fn(async () => ({ blob: new Blob(['x']), name: '运价.pdf' })),
    reportKnowledge: vi.fn(async () => ({ reportId: 'r1' })),
    ...extra,
  };
  return { api: api as unknown as Api, raw: api };
}

// the outline as idp-cmi writes it (its labels read "A › B · Page 3", "Slide N", "Sheet!Range", "Table X"), each with the locator the read takes
const cmiOutline = [
  { locator: { headings: ['总则', '适用范围'], page: 3 }, label: '总则 › 适用范围 · Page 3', chunkCount: 2 },
  { locator: { slide: 4 }, label: 'Slide 4', chunkCount: 1 },
  { locator: { sheet: 'Q3', range: 'A12:F40' }, label: 'Q3!A12:F40', chunkCount: 1 },
  { locator: { table: 'Rates' }, label: 'Table Rates', chunkCount: 1 },
];

describe('KnowledgeDocument opened at a locator (D36)', () => {
  const at = (locator: Record<string, unknown> | undefined, where: string | undefined, over: Record<string, unknown> = {}) => {
    const f = fake({ knowledgeOutline: vi.fn(async () => cmiOutline), ...over });
    const view = render(<KnowledgeDocument api={f.api} documentId="d1" where={where} locator={locator as never} notify={() => {}} onBack={() => {}} />);
    return { f, view };
  };

  it('opens the outline entry whose locator is the same as the source\'s, whatever order the keys came in and whatever the labels say', async () => {
    const { f } = at({ page: 3, headings: ['总则', '适用范围'] }, 'a place HOST named in other words');
    await waitFor(() => expect(f.raw.readPlace).toHaveBeenCalledWith('d1', { headings: ['总则', '适用范围'], page: 3 }));
    expect(f.raw.readPlace).toHaveBeenCalledTimes(1);
    expect(await screen.findByText('当前位置：总则 › 适用范围 · Page 3')).toBeTruthy();
    expect(screen.queryByText(/大纲里没有对应的一项/)).toBeNull();
    fireEvent.click(screen.getByText('报错')); // the report starts from the place that is open
    expect((screen.getByLabelText('位置') as HTMLInputElement).value).toBe('总则 › 适用范围 · Page 3');
  });

  it('lists only the outline entries it can read: one without a locator that is one is not an entry', async () => {
    const { f } = at(undefined, undefined, { knowledgeOutline: vi.fn(async () => [...cmiOutline, { locator: null, label: 'broken entry', chunkCount: 1 }, { locator: { page: '3' }, label: 'another broken', chunkCount: 1 }]) });
    await screen.findByText('Slide 4');
    expect(screen.queryByText('broken entry')).toBeNull();
    expect(screen.queryByText('another broken')).toBeNull();
    expect(f.raw.readPlace).not.toHaveBeenCalled();
  });

  it('finds a sheet or a slide the same way', async () => {
    const { f } = at({ range: 'A12:F40', sheet: 'Q3' }, undefined);
    await waitFor(() => expect(f.raw.readPlace).toHaveBeenCalledWith('d1', { sheet: 'Q3', range: 'A12:F40' }));
    expect(await screen.findByText('当前位置：Q3!A12:F40')).toBeTruthy();
  });

  it('reads the locator itself when no outline entry matches, says where it is reading, and does not use the label message', async () => {
    const loc = { headings: ['附则', '<b>过渡</b>\u202e'], page: 9 };
    const { f, view } = at(loc, '附则 > 过渡 p.9');
    await waitFor(() => expect(f.raw.readPlace).toHaveBeenCalledWith('d1', loc));
    expect(f.raw.readPlace).toHaveBeenCalledTimes(1);
    expect(await screen.findByText(/运价：每公斤 3 元。/)).toBeTruthy();
    const where = screen.getByText(/引用的位置/);
    expect(where.textContent).toContain('附则 › <b>过渡</b> · 第 9 页'); // the document's words, as text, cleaned
    expect(where.textContent).not.toContain('\u202e');
    expect(view.container.querySelector('b')).toBeNull();
    expect(screen.queryByText(/大纲里没有对应的一项/)).toBeNull();
    // and the report from here carries a place that is plain text too
    fireEvent.click(screen.getByText('报错'));
    expect((screen.getByLabelText('位置') as HTMLInputElement).value).toBe('附则 › <b>过渡</b> · 第 9 页');
  });

  it('tells a direct read that failed, and keeps the outline usable', async () => {
    const { f } = at({ page: 99 }, 'p.99', { readPlace: vi.fn(async () => { throw Object.assign(new Error('x'), { message: 'no such place' }); }) });
    await waitFor(() => expect(screen.getByRole('alert').textContent).toMatch(/no such place/));
    fireEvent.click(await screen.findByText('Slide 4'));
    await waitFor(() => expect(f.raw.readPlace).toHaveBeenCalledWith('d1', { slide: 4 }));
  });

  it('falls back to the label of `where` for a run that has no locator, and says so when the outline has no such label', async () => {
    const found = at(undefined, '总则 › 适用范围 · Page 3');
    await waitFor(() => expect(found.f.raw.readPlace).toHaveBeenCalledWith('d1', { headings: ['总则', '适用范围'], page: 3 }));
    found.view.unmount();
    const lost = at(undefined, '第 77 页');
    await screen.findByText('Slide 4');
    expect(screen.getByText(/引用的位置：第 77 页，大纲里没有对应的一项/)).toBeTruthy();
    expect(lost.f.raw.readPlace).not.toHaveBeenCalled();
  });

  it('never matches a locator by a different type: a page "3" is not the page 3', async () => {
    const { f } = at({ page: '3' }, '总则 › 适用范围 · Page 3');
    // a locator that is not one is not used: the page falls back to the label, as for an old run
    await waitFor(() => expect(f.raw.readPlace).toHaveBeenCalledWith('d1', { headings: ['总则', '适用范围'], page: 3 }));
  });
});

describe('KnowledgeDocument', () => {
  it('shows the document, its outline and aliases as plain text, hostile strings included', async () => {
    const f = fake();
    const { container } = render(<KnowledgeDocument api={f.api} documentId="d1" notify={() => {}} onBack={() => {}} />);
    await waitFor(() => expect(screen.getByText('运价表 2026')).toBeTruthy());
    await screen.findByText('总则 > 适用范围');
    expect(screen.getByText('<img src=x onerror=alert(1)>')).toBeTruthy(); // text, not an element
    expect(container.querySelector('img')).toBeNull();
    expect(screen.getByText('kb://me/copy/2026-copy.pdf')).toBeTruthy();
    expect(container.textContent).not.toContain('‮');
    expect(screen.getByText(/2 处/)).toBeTruthy(); // the number of passages of a place is shown
  });

  it('reads the place that is clicked and renders it as text, never as markup', async () => {
    const f = fake();
    const { container } = render(<KnowledgeDocument api={f.api} documentId="d1" notify={() => {}} onBack={() => {}} />);
    fireEvent.click(await screen.findByText('第 1 页'));
    await waitFor(() => expect(f.raw.readPlace).toHaveBeenCalledWith('d1', { page: 1 }));
    await waitFor(() => expect(screen.getByText(/<script>alert\(1\)<\/script> <b>bold<\/b>/)).toBeTruthy());
    expect(container.querySelector('script')).toBeNull();
    expect(container.querySelector('b')).toBeNull();
    expect(container.textContent).not.toContain('\u202e'); // a bidirectional override in the text of a place does not reorder what follows
    expect(screen.getByText(/运价：每公斤 3 元。/).closest('pre, p, div')).toBeTruthy();
  });

  it('opens at the place a citation named when the outline has it, and says so when it does not', async () => {
    const f = fake();
    const { unmount } = render(<KnowledgeDocument api={f.api} documentId="d1" where="总则 > 适用范围" notify={() => {}} onBack={() => {}} />);
    await waitFor(() => expect(f.raw.readPlace).toHaveBeenCalledWith('d1', { headings: ['总则', '适用范围'] }));
    unmount();
    const g = fake();
    render(<KnowledgeDocument api={g.api} documentId="d1" where={'第 77 页‮'} notify={() => {}} onBack={() => {}} />);
    await screen.findByText('总则 > 适用范围');
    expect(screen.getByText(/引用的位置：第 77 页/)).toBeTruthy();
    expect(g.raw.readPlace).not.toHaveBeenCalled();
  });

  it('downloads the original through the workspace route, and never offers to show it', async () => {
    const f = fake();
    URL.createObjectURL = vi.fn(() => 'blob:x');
    const revoke = vi.fn();
    URL.revokeObjectURL = revoke;
    let saved: { name: string; href: string } | null = null;
    const click = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(function (this: HTMLAnchorElement) { saved = { name: this.download, href: this.href }; });
    const { container } = render(<KnowledgeDocument api={f.api} documentId="d1" notify={() => {}} onBack={() => {}} />);
    fireEvent.click(await screen.findByText('下载原件'));
    await waitFor(() => expect(f.raw.downloadOriginal).toHaveBeenCalledWith('d1'));
    await waitFor(() => expect(click).toHaveBeenCalled());
    expect(revoke).not.toHaveBeenCalled(); // not before the browser has taken the click: some cancel the download of a link that is gone
    await waitFor(() => expect(revoke).toHaveBeenCalledWith('blob:x'), { timeout: 3000 }); // but not kept for ever
    expect(saved).toEqual({ name: '运价.pdf', href: 'blob:x' }); // saved as a file under the name the server gave, from the bytes the workspace route sent
    expect(container.querySelector('iframe, embed, object')).toBeNull();
    expect(Array.from(container.querySelectorAll('a')).every((a) => !/^https?:/.test(a.getAttribute('href') ?? ''))).toBe(true);
    click.mockRestore();
  });

  it('reports a mistake, with the place that is open when there is one, and not without a text', async () => {
    const f = fake();
    const notify = vi.fn();
    render(<KnowledgeDocument api={f.api} documentId="d1" notify={notify} onBack={() => {}} />);
    fireEvent.click(await screen.findByText('总则 > 适用范围'));
    await waitFor(() => expect(f.raw.readPlace).toHaveBeenCalled());
    fireEvent.click(screen.getByText('报错'));
    expect((screen.getByLabelText('位置') as HTMLInputElement).value).toBe('总则 > 适用范围');
    fireEvent.click(screen.getByText('提交报错'));
    expect(f.raw.reportKnowledge).not.toHaveBeenCalled();
    fireEvent.change(screen.getByLabelText('哪里不对'), { target: { value: '数字不对' } });
    fireEvent.click(screen.getByText('提交报错'));
    await waitFor(() => expect(f.raw.reportKnowledge).toHaveBeenCalledWith('d1', { where: '总则 > 适用范围', text: '数字不对' }));
    expect(notify).toHaveBeenCalledWith(expect.stringContaining('已报错'), 'success');
    // the place may be emptied: a report about the whole document
    fireEvent.click(screen.getByText('报错'));
    fireEvent.change(screen.getByLabelText('位置'), { target: { value: '' } });
    fireEvent.change(screen.getByLabelText('哪里不对'), { target: { value: '整份过期了' } });
    fireEvent.click(screen.getByText('提交报错'));
    await waitFor(() => expect(f.raw.reportKnowledge).toHaveBeenLastCalledWith('d1', { text: '整份过期了' }));
  });

  it('says a duplicate is an alias placeholder: no original to download, no text to read', async () => {
    const f = fake({ knowledgeDocument: vi.fn(async () => ({ documentId: 'd2', title: '重复.pdf', uri: 'kb://me/copy.pdf', status: 'duplicate', version: 1, aliases: [] })), knowledgeOutline: vi.fn(async () => []) });
    render(<KnowledgeDocument api={f.api} documentId="d2" notify={() => {}} onBack={() => {}} />);
    await screen.findByText('重复.pdf');
    expect(screen.getByText(/别名/)).toBeTruthy();
    expect(screen.queryByText('下载原件')).toBeNull();
  });

  it('says an orphaned alias no longer holds, with the reason, and asks to upload again', async () => {
    const f = fake({ knowledgeDocument: vi.fn(async () => ({ documentId: 'o', title: '别名.pdf', uri: 'kb://me/a.pdf', status: 'orphaned', version: 1, duplicateOf: { reason: 'withdrawn' } })), knowledgeOutline: vi.fn(async () => []) });
    render(<KnowledgeDocument api={f.api} documentId="o" notify={() => {}} onBack={() => {}} />);
    await screen.findByText('别名.pdf');
    expect(screen.getByText(/别名已失效/)).toBeTruthy();
    expect(screen.getByText(/重新上传/)).toBeTruthy();
    expect(f.raw.knowledgeOutline).not.toHaveBeenCalled();
    expect(screen.queryByText('下载原件')).toBeNull();
  });

  it('tells a report that idp-cmi limited (twenty an hour) in those words, and keeps what was written', async () => {
    const f = fake({ reportKnowledge: vi.fn(async () => { throw Object.assign(new ApiError(429, 'RATE_LIMITED', 'slow down')); }) });
    render(<KnowledgeDocument api={f.api} documentId="d1" notify={() => {}} onBack={() => {}} />);
    fireEvent.click(await screen.findByText('报错'));
    fireEvent.change(screen.getByLabelText('哪里不对'), { target: { value: '错了' } });
    fireEvent.click(screen.getByText('提交报错'));
    await waitFor(() => expect(screen.getByRole('alert').textContent).toMatch(/每小时最多 20 次/));
    expect((screen.getByLabelText('哪里不对') as HTMLTextAreaElement).value).toBe('错了');
  });

  it('says a document that is not there is not there, without anything else', async () => {
    const f = fake({ knowledgeDocument: vi.fn(async () => { throw Object.assign(new Error('x'), { name: 'ApiError', status: 404, code: 'NOT_FOUND', message: 'no such document' }); }) });
    render(<KnowledgeDocument api={f.api} documentId="d1" notify={() => {}} onBack={() => {}} />);
    await waitFor(() => expect(screen.getByRole('alert')).toBeTruthy());
    expect(f.raw.knowledgeOutline).not.toHaveBeenCalled();
  });
});
