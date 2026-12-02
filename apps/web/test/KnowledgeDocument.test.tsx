import { describe, expect, it, vi } from 'vitest';
import { render, screen, fireEvent, waitFor } from '@testing-library/react';
import { KnowledgeDocument } from '../src/KnowledgeDocument.tsx';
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
    URL.revokeObjectURL = vi.fn();
    let saved: { name: string; href: string } | null = null;
    const click = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(function (this: HTMLAnchorElement) { saved = { name: this.download, href: this.href }; });
    const { container } = render(<KnowledgeDocument api={f.api} documentId="d1" notify={() => {}} onBack={() => {}} />);
    fireEvent.click(await screen.findByText('下载原件'));
    await waitFor(() => expect(f.raw.downloadOriginal).toHaveBeenCalledWith('d1'));
    await waitFor(() => expect(click).toHaveBeenCalled());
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

  it('says a document that is not there is not there, without anything else', async () => {
    const f = fake({ knowledgeDocument: vi.fn(async () => { throw Object.assign(new Error('x'), { name: 'ApiError', status: 404, code: 'NOT_FOUND', message: 'no such document' }); }) });
    render(<KnowledgeDocument api={f.api} documentId="d1" notify={() => {}} onBack={() => {}} />);
    await waitFor(() => expect(screen.getByRole('alert')).toBeTruthy());
    expect(f.raw.knowledgeOutline).not.toHaveBeenCalled();
  });
});
