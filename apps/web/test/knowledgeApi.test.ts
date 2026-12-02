// @vitest-environment node
import { describe, expect, it } from 'vitest';
import { Api, ApiError } from '../src/api.ts';

// The client of the knowledge routes (D35): what it puts on the wire (the bytes of a file as they are, with the member's bearer and the file's
// media type, never as JSON), how it reads what comes back, and what it makes of a refusal.

const store = () => { const m = new Map<string, string>([['idp-workspace.token', 'tok']]); return { getItem: (k: string) => m.get(k) ?? null, setItem: (k: string, v: string) => void m.set(k, v), removeItem: (k: string) => void m.delete(k) }; };
const json = (v: unknown, status = 200) => new Response(JSON.stringify(v), { status });
function client(answer: (url: string, init: RequestInit) => Response | Promise<Response>) {
  const calls: { url: string; init: RequestInit }[] = [];
  const api = new Api((async (url: string, init: RequestInit) => { calls.push({ url, init }); return answer(url, init); }) as unknown as typeof fetch, store());
  return { api, calls };
}
const header = (c: { init: RequestInit }, k: string) => (c.init.headers as Record<string, string>)[k];

describe('the knowledge client', () => {
  it('sends the file itself with its media type and the member\'s bearer, and reads the duplicate answer', async () => {
    const { api, calls } = client(() => json({ duplicateOf: { documentId: 'd1', uri: 'kb://me/a.pdf' } }));
    const file = new Blob(['%PDF-1.4']);
    const r = await api.uploadOriginal('doc 1/../x', file, 'application/pdf');
    expect(r.duplicateOf).toEqual({ documentId: 'd1', uri: 'kb://me/a.pdf' });
    expect(calls[0].url).toBe('/v1/knowledge/documents/doc%201%2F..%2Fx/original');
    expect(calls[0].init.method).toBe('PUT');
    expect(calls[0].init.body).toBe(file); // not wrapped, not read into memory
    expect(header(calls[0], 'Content-Type')).toBe('application/pdf');
    expect(header(calls[0], 'Authorization')).toBe('Bearer tok');
  });

  it('sends a zip to the import job with its query, and reads a refusal as an ApiError with the server\'s code', async () => {
    const { api, calls } = client((url) => (url.includes('bad') ? json({ error: { code: 'TOO_LARGE', message: 'the zip is larger than 1024 MiB' } }, 413) : json({ importId: 'imp-1' }, 202)));
    expect(await api.startImport(new Blob(['PK']), { knowledgeBase: 'ops', pathPrefix: 'a b' })).toEqual({ importId: 'imp-1' });
    expect(calls[0].url).toBe('/v1/knowledge/imports?knowledgeBase=ops&pathPrefix=a+b');
    expect(header(calls[0], 'Content-Type')).toBe('application/zip');
    const e = await api.startImport(new Blob(['PK']), { knowledgeBase: 'bad' }).catch((x) => x);
    expect(e).toBeInstanceOf(ApiError);
    expect(e).toMatchObject({ status: 413, code: 'TOO_LARGE' });
  });

  it('reads the outline in either shape, the passages of a place as text, and the reports as a list', async () => {
    const outline = [{ locator: { page: 1 }, label: 'p.1', chunkCount: 1 }];
    const { api, calls } = client((url) => {
      if (url.endsWith('/outline')) return json(url.includes('arr') ? outline : { outline });
      if (url.endsWith('/read')) return json({ packageId: 'p', package: { items: [{ excerpt: 'one', ref: 'r1' }, { excerpt: 5 }, { ref: 'no text' }, { excerpt: 'two' }] } });
      return json({ reports: [{ reportId: 'r1' }] });
    });
    expect(await api.knowledgeOutline('d1')).toEqual(outline);
    expect(await api.knowledgeOutline('arr')).toEqual(outline);
    expect(await api.readPlace('d1', { page: 1 })).toEqual([{ text: 'one', ref: 'r1' }, { text: 'two', ref: undefined }]);
    expect(JSON.parse(String(calls[2].init.body))).toEqual({ locator: { page: 1 } });
    expect(await api.knowledgeReports({ assignedToMe: 'true', status: 'open' })).toEqual([{ reportId: 'r1' }]);
    expect(calls[3].url).toBe('/v1/knowledge/reports?assignedToMe=true&status=open');
  });

  it('downloads the original with the bearer, and takes the file name the server gave it', async () => {
    const { api, calls } = client((url) => (url.includes('missing')
      ? json({ error: { code: 'NOT_FOUND', message: 'no such document' } }, 404)
      : new Response('bytes', { status: 200, headers: { 'Content-Disposition': 'attachment; filename*=UTF-8\'\'%E8%BF%90%E4%BB%B7.pdf' } })));
    const got = await api.downloadOriginal('d1');
    expect(got.name).toBe('运价.pdf');
    expect(await got.blob.text()).toBe('bytes');
    expect(header(calls[0], 'Authorization')).toBe('Bearer tok');
    expect(await api.downloadOriginal('missing').catch((e) => e)).toMatchObject({ status: 404, code: 'NOT_FOUND' });
  });

  it('keeps a document id from becoming a path, and asks for the revoke and the reprocess with the right verbs', async () => {
    const { api, calls } = client(() => json({}));
    await api.revokeDocument('a/b', '撤回 原因');
    await api.reprocessDocument('a?b');
    expect(calls[0]).toMatchObject({ url: '/v1/knowledge/documents/a%2Fb?reason=%E6%92%A4%E5%9B%9E%20%E5%8E%9F%E5%9B%A0', init: { method: 'DELETE' } });
    expect(calls[1]).toMatchObject({ url: '/v1/knowledge/documents/a%3Fb/ingest', init: { method: 'POST' } });
  });
});
