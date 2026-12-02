import { describe, expect, it, vi } from 'vitest';
import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import { ApiError } from '../src/api.ts';
import { MAX_PARALLEL, pathProblem, startImportWithRetry, describeLocator, readLocator, sameLocator, duplicateText, kbUri, parseEntities, pollImport, ImportPagingError, runQueue, uploadFiles, validateMeta } from '../src/knowledge.ts';
import type { Api } from '../src/api.ts';

// The logic of the knowledge pages without a screen: the upload queue (at most two at a time, a result for every file, duplicates told),
// the import's polling, and the metadata the form may send (ADR-0001 D35; agreement docs/adr/kb5-api.md).

const file = (name: string, rel = '', size = 10, type = '') => {
  const f = new File(['x'.repeat(size)], name, { type });
  if (rel) Object.defineProperty(f, 'webkitRelativePath', { value: rel });
  return f;
};
const noMeta = { entities: [], docType: '', validFrom: '', owner: '', reviewDue: '' };
const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms));

describe('runQueue', () => {
  it('never runs more than two at once (idp-cmi takes two uploads of a caller at a time), and does run two', async () => {
    let live = 0, peak = 0;
    const done: number[] = [];
    await runQueue(Array.from({ length: 10 }, (_, i) => i), async (i) => {
      live++; peak = Math.max(peak, live);
      await sleep(5);
      live--; done.push(i);
    });
    expect(MAX_PARALLEL).toBe(2);
    expect(peak).toBe(2);
    expect(done.sort((a, b) => a - b)).toEqual([0, 1, 2, 3, 4, 5, 6, 7, 8, 9]);
  });

  it('goes on after a worker throws, and starts nothing once cancelled', async () => {
    const seen: number[] = [];
    await runQueue([1, 2, 3, 4], async (n) => { seen.push(n); if (n === 2) throw new Error('x'); }, 1).catch(() => {});
    expect(seen).toEqual([1, 2, 3, 4]);
    const ctl = new AbortController();
    const started: number[] = [];
    await runQueue([1, 2, 3, 4, 5], async (n) => { started.push(n); if (n === 2) ctl.abort(); await sleep(1); }, 1, ctl.signal);
    expect(started).toEqual([1, 2]);
  });
});

describe('uploadFiles (a folder, a few files)', () => {
  const stub = (over: Partial<Record<'create' | 'put', (...a: unknown[]) => Promise<unknown>>> = {}) => {
    const created: Record<string, unknown>[] = [];
    let n = 0;
    const api = {
      createKnowledgeDocument: vi.fn(over.create ?? (async (body: Record<string, unknown>) => { created.push(body); return { documentId: `d${++n}`, status: 'pending' }; })),
      uploadOriginal: vi.fn(over.put ?? (async () => ({ documentId: 'x', status: 'pending' }))),
    };
    return { api: api as unknown as Api, raw: api, created };
  };

  it('creates the waiting version with the path in its uri and the metadata, then sends the original, with a result for every file', async () => {
    const s = stub();
    const updates: string[] = [];
    const meta = { entities: [{ type: 'customer', id: 'C1' }], docType: '制度', validFrom: '2026-12-01T00:00:00Z', owner: 'bob', reviewDue: '2027-06-01T00:00:00Z' };
    const res = await uploadFiles(s.api, [file('a.pdf', '运价/2026/a.pdf', 10, 'application/pdf'), file('b.docx', '运价/b.docx')], { base: null, meta }, (r) => updates.push(`${r.path}:${r.status}`));
    expect(res.map((r) => [r.path, r.status])).toEqual([['运价/2026/a.pdf', 'stored'], ['运价/b.docx', 'stored']]);
    expect(s.created[0]).toMatchObject({ uri: 'kb://me/%E8%BF%90%E4%BB%B7/2026/a.pdf', title: 'a.pdf', awaitsOriginal: true, entities: meta.entities, docType: '制度', validFrom: meta.validFrom, owner: 'bob', reviewDue: meta.reviewDue });
    expect(s.raw.uploadOriginal).toHaveBeenCalledTimes(2);
    expect((s.raw.uploadOriginal.mock.calls[0] as unknown[])[2]).toBe('application/pdf');
    expect((s.raw.uploadOriginal.mock.calls[1] as unknown[])[2]).toBe('application/vnd.openxmlformats-officedocument.wordprocessingml.document'); // from the extension when the browser says nothing
    expect(updates).toContain('运价/b.docx:uploading');
  });

  it('writes a Markdown or text file with its own text, waiting for its original, and stores the original with it, and says so when the text is too long to write', async () => {
    const s = stub();
    const md = new File(['# 制度\n\n第一条 …'], 'rules.md');
    const big = new File(['x'.repeat(901 * 1024)], 'huge.txt');
    const res = await uploadFiles(s.api, [md, big], { base: null, meta: noMeta }, () => {});
    expect(res.map((r) => r.status)).toEqual(['stored', 'failed']);
    expect(s.created).toHaveLength(1);
    expect(s.created[0]).toMatchObject({ uri: 'kb://me/rules.md', text: '# 制度\n\n第一条 …' });
    expect(s.created[0]).toMatchObject({ awaitsOriginal: true }); // the version waits for its original like a PDF's, so that the original is what activates it (or is found to be a copy), as for a zip's entry
    expect((s.raw.uploadOriginal.mock.calls[0] as unknown[])[2]).toBe('text/markdown');
    expect(res[1].message).toMatch(/900 KiB/);
  });

  it('puts a document into the managers\' base with that base\'s source', async () => {
    const s = stub();
    await uploadFiles(s.api, [file('p.pdf')], { base: { name: 'ops', displayName: 'Ops', scope: 'team', source: 'ops-handbook', status: 'active', canWrite: true, canManage: true }, meta: noMeta }, () => {});
    expect(s.created[0]).toMatchObject({ uri: 'kb://ops/p.pdf', knowledgeBase: 'ops', source: 'ops-handbook' });
    const mine = stub();
    await uploadFiles(mine.api, [file('p.pdf')], { base: null, meta: noMeta }, () => {});
    expect(mine.created[0]).not.toHaveProperty('knowledgeBase'); // a member's own base is the default
  });

  it('runs at most two uploads at a time', async () => {
    let live = 0, peak = 0;
    const s = stub({
      put: async () => { live++; peak = Math.max(peak, live); await sleep(5); live--; return { status: 'pending' }; },
    });
    const files = Array.from({ length: 9 }, (_, i) => file(`f${i}.pdf`, `dir/f${i}.pdf`));
    const res = await uploadFiles(s.api, files, { base: null, meta: noMeta }, () => {});
    expect(res.every((r) => r.status === 'stored')).toBe(true);
    expect(peak).toBeLessThanOrEqual(2);
    expect(peak).toBeGreaterThanOrEqual(2);
  });

  it('shows a copy as "same as …, stored once", and a refusal as that file\'s failure only', async () => {
    let call = 0;
    const s = stub({
      put: async () => {
        call++;
        if (call === 2) return { duplicateOf: { documentId: 'd1', uri: 'kb://me/运价/a.pdf' } };
        if (call === 3) throw Object.assign(new Error('x'), { code: 'INVALID', status: 422, message: 'media type is not accepted' });
        return { status: 'pending' };
      },
    });
    const res = await uploadFiles(s.api, [file('a.pdf', 'dir/a.pdf'), file('copy.pdf', 'dir/copy.pdf'), file('c.pdf', 'dir/c.pdf'), file('d.pdf', 'dir/d.pdf')], { base: null, meta: noMeta, parallel: 1 } as never, () => {});
    expect(res.map((r) => r.status)).toEqual(['stored', 'duplicate', 'failed', 'stored']);
    expect(res[1].duplicateOf).toEqual({ documentId: 'd1', uri: 'kb://me/运价/a.pdf' });
    expect(duplicateText(res[1].duplicateOf!)).toBe('与 kb://me/运价/a.pdf 相同，只入一份');
    expect(res[2].message).toMatch(/media type is not accepted/);
  });

  it('skips what is not a type the library takes, and what is over 50 MiB, without sending it', async () => {
    const s = stub();
    const big = file('big.pdf', '', 10);
    Object.defineProperty(big, 'size', { value: 50 * 1024 * 1024 + 1 });
    const res = await uploadFiles(s.api, [file('.DS_Store'), file('movie.mp4'), big, file('ok.md')], { base: null, meta: noMeta }, () => {});
    expect(res.map((r) => r.status)).toEqual(['skipped', 'skipped', 'failed', 'stored']);
    expect(res[2].message).toMatch(/50 MiB/);
    expect(s.raw.uploadOriginal).toHaveBeenCalledTimes(1);
    expect((s.raw.uploadOriginal.mock.calls[0] as unknown[])[2]).toBe('text/markdown');
  });

  // the vectors are shared with idp-cmi's side (tests/vectors/kb-uri-vectors.json): Go's url.PathEscape per segment, NFC first, nothing trimmed
  const vectors = (JSON.parse(readFileSync(join(process.cwd(), '../../tests/vectors/kb-uri-vectors.json'), 'utf8')) as { vectors: { name: string; path: string; uri?: string; refused?: boolean }[] }).vectors;

  it('writes the uri of every shared vector exactly as Go\'s url.PathEscape does per segment, after NFC, and refuses the names idp-cmi refuses', () => {
    expect(vectors.length).toBeGreaterThan(35);
    for (const v of vectors) {
      if (v.refused) {
        expect(pathProblem(v.path), `${v.name} should be refused`).toBeTruthy();
      } else {
        expect(pathProblem(v.path), `${v.name} should not be refused`).toBeNull();
        expect(kbUri(null, v.path), v.name).toBe(v.uri);
      }
    }
    expect(kbUri('ops', 'a b.pdf')).toBe('kb://ops/a%20b.pdf');
  });

  it('says why in words of its own: a drive letter, a path that is too long, a character that is half of a pair', () => {
    expect(pathProblem('C:/a.pdf')).toMatch(/盘符/);
    expect(pathProblem('c:x')).toMatch(/盘符/);
    expect(pathProblem('a'.repeat(1021) + '.pdf')).toMatch(/1024/);
    expect(pathProblem('a\ud800b.pdf')).toMatch(/Unicode|不完整|代理/);
    expect(pathProblem('a/C:/b.pdf')).toBeNull(); // a drive letter is a drive only at the start of a path
    expect(pathProblem('运'.repeat(341) + 'a')).toBeNull(); // bytes, not characters: 1024 of them
    expect(pathProblem('😀'.repeat(256))).toBeNull(); // a pair is four bytes and one character: exactly 1024
    expect(pathProblem('😀'.repeat(257))).toMatch(/1024/);
  });

  it('keeps what a trim or a strip would have changed: Q&A (v2).pdf is Q&A%20%28v2%29.pdf, the same as the zip entry of that name', () => {
    expect(kbUri(null, 'Q&A (v2).pdf')).toBe('kb://me/Q&A%20%28v2%29.pdf');
    expect(kbUri(null, ' padded .pdf')).toBe('kb://me/%20padded%20.pdf'); // no trimming: the uri is the name
  });

  it('shows a uri decoded and cleaned', () => {
    expect(duplicateText({ documentId: 'd1', uri: 'kb://me/%E8%BF%90%E4%BB%B7/a.pdf' })).toBe('与 kb://me/运价/a.pdf 相同，只入一份');
    expect(duplicateText({ documentId: 'd1', uri: 'kb://me/%E0%A4%A/a.pdf' })).toBe('与 kb://me/%E0%A4%A/a.pdf 相同，只入一份'); // not a valid encoding: shown as it is
    expect(duplicateText({ documentId: 'd1', uri: 'kb://me/a%0A%E2%80%AEb.pdf' })).toBe('与 kb://me/ab.pdf 相同，只入一份'); // decoded control and bidirectional characters are not shown
  });

  it('refuses a file whose name idp-cmi would refuse, with a reason of its own, and creates nothing for it', async () => {
    const s = stub();
    const res = await uploadFiles(s.api, [file('..', '../..'), file('x.pdf', 'dir/a\u202eb.pdf'), file('y.pdf', 'dir/tab\there.pdf'), file('ok.pdf', 'dir/ok.pdf')], { base: null, meta: noMeta }, () => {});
    expect(res.map((r) => r.status)).toEqual(['failed', 'failed', 'failed', 'stored']);
    expect(res[1].message).toMatch(/控制|双向|格式/);
    expect(res[0].message).toMatch(/路径/);
    expect(s.raw.createKnowledgeDocument).toHaveBeenCalledTimes(1);
  });

  it('normalizes a name to NFC before it is a uri, so a name typed on another system is the same document', async () => {
    const s = stub();
    await uploadFiles(s.api, [file('é.pdf', 'e\u0301.pdf')], { base: null, meta: noMeta }, () => {});
    expect(s.created[0]).toMatchObject({ uri: 'kb://me/%C3%A9.pdf', title: 'é.pdf' });
  });
});

describe('Markdown and text files (the text is sent, the original must equal it)', () => {
  const utf8 = (bytes: number[], name = 'a.md') => new File([new Uint8Array(bytes)], name);
  const make = (put: (...a: unknown[]) => Promise<unknown> = async () => ({ status: 'active' })) => {
    const created: Record<string, unknown>[] = [];
    const raw = {
      createKnowledgeDocument: vi.fn(async (b: Record<string, unknown>) => { created.push(b); return { documentId: 'd1', status: 'pending' }; }),
      uploadOriginal: vi.fn(put), revokeDocument: vi.fn(async () => ({})),
    };
    return { api: raw as unknown as Api, raw, created };
  };

  it('keeps a byte order mark and line ends exactly, so the text is the bytes', async () => {
    const m = make();
    const res = await uploadFiles(m.api, [utf8([0xef, 0xbb, 0xbf, 0x61, 0x0d, 0x0a, 0x62])], { base: null, meta: noMeta }, () => {});
    expect(res[0].status).toBe('stored');
    expect(m.created[0].text).toBe('\ufeffa\r\nb');
    expect(m.created[0]).toMatchObject({ awaitsOriginal: true });
  });

  it('refuses a file that is not valid UTF-8 before anything is written, and says why', async () => {
    const m = make();
    const res = await uploadFiles(m.api, [utf8([0x61, 0xff, 0xfe, 0x62], 'bad.txt')], { base: null, meta: noMeta }, () => {});
    expect(res[0].status).toBe('failed');
    expect(res[0].message).toMatch(/UTF-8/);
    expect(m.raw.createKnowledgeDocument).not.toHaveBeenCalled();
  });

  it('tells a 422 of the original (its bytes are not the text) in words of its own, and revokes the version', async () => {
    const m = make(async () => { throw new ApiError(422, 'INVALID', 'the original is not the text of the version'); });
    const res = await uploadFiles(m.api, [new File(['# 制度'], 'rules.md')], { base: null, meta: noMeta }, () => {});
    expect(res[0].status).toBe('failed');
    expect(res[0].message).toMatch(/对不上/);
    expect(res[0].message).toMatch(/UTF-8/);
    expect(m.raw.revokeDocument).toHaveBeenCalledTimes(1);
    expect(m.raw.uploadOriginal).toHaveBeenCalledTimes(1);
  });

  it('does not take a 422 of a PDF for that', async () => {
    const m = make(async () => { throw new ApiError(422, 'INVALID', 'media type is not accepted'); });
    const res = await uploadFiles(m.api, [new File(['%PDF'], 'a.pdf')], { base: null, meta: noMeta }, () => {});
    expect(res[0].message).not.toMatch(/对不上/);
  });
});

describe('uploadFiles against idp-cmi\'s limits (429, and a version left behind)', () => {
  const tooMany = () => new ApiError(429, 'RATE_LIMITED', 'too many originals are being uploaded by this caller');
  const make = (put: (...a: unknown[]) => Promise<unknown>, extra: Record<string, unknown> = {}) => {
    let n = 0;
    const raw = {
      createKnowledgeDocument: vi.fn(async () => ({ documentId: `d${++n}`, status: 'pending' })),
      uploadOriginal: vi.fn(put),
      revokeDocument: vi.fn(async () => ({ status: 'revoked' })),
      ...extra,
    };
    return { api: raw as unknown as Api, raw };
  };
  const delays: number[] = [];
  const retry = { sleep: async (ms: number) => { delays.push(ms); } };
  const run = (api: Api, files: File[], parallel = 1) => uploadFiles(api, files, { base: null, meta: noMeta, parallel, retry } as never, () => {});

  it('tries again after a 429 with a wait that grows, and does not write the version a second time', async () => {
    delays.length = 0;
    let tries = 0;
    const s = make(async () => { if (++tries === 1) throw tooMany(); return { status: 'pending' }; });
    const res = await run(s.api, [file('a.pdf')]);
    expect(res[0].status).toBe('stored');
    expect(s.raw.uploadOriginal).toHaveBeenCalledTimes(2);
    expect(s.raw.createKnowledgeDocument).toHaveBeenCalledTimes(1);
    expect(s.raw.revokeDocument).not.toHaveBeenCalled();
    expect(delays).toEqual([500]);
  });

  it('gives up after three 429s, marks the file failed and revokes the version it had written', async () => {
    delays.length = 0;
    const s = make(async () => { throw tooMany(); });
    const res = await run(s.api, [file('a.pdf')]);
    expect(res[0].status).toBe('failed');
    expect(res[0].message).toMatch(/频繁|稍后/);
    expect(s.raw.uploadOriginal).toHaveBeenCalledTimes(3);
    expect(delays).toEqual([500, 1500]);
    expect(s.raw.revokeDocument).toHaveBeenCalledTimes(1);
    expect((s.raw.revokeDocument.mock.calls[0] as unknown[])[0]).toBe('d1');
  });

  it('does not retry what is not a 429, and still revokes the version', async () => {
    const s = make(async () => { throw new ApiError(422, 'INVALID', 'media type is not accepted'); });
    const res = await run(s.api, [file('a.pdf')]);
    expect(res[0].status).toBe('failed');
    expect(s.raw.uploadOriginal).toHaveBeenCalledTimes(1);
    expect(s.raw.revokeDocument).toHaveBeenCalledTimes(1);
  });

  it('revokes the active text version of a Markdown file whose original did not go, and says so when it could not be revoked either', async () => {
    const s = make(async () => { throw new ApiError(503, 'TARGET_UNAVAILABLE', 'down') }, { revokeDocument: vi.fn(async () => { throw new Error('no'); }) });
    const res = await run(s.api, [file('rules.md')]);
    expect(res[0].status).toBe('failed');
    expect((s.raw.revokeDocument.mock.calls[0] as unknown[])[0]).toBe('d1');
    expect(res[0].message).toMatch(/没能撤回|清理/);
  });

  it('retries the writing of the version on a 429 too, and leaves a duplicate alone (it is an alias, not a leftover)', async () => {
    let creates = 0;
    const s = make(async () => ({ duplicateOf: { documentId: 'd0', uri: 'kb://me/a.pdf' } }), {
      createKnowledgeDocument: vi.fn(async () => { if (++creates === 1) throw tooMany(); return { documentId: 'd9', status: 'pending' }; }),
    });
    const res = await run(s.api, [file('b.pdf')]);
    expect(res[0].status).toBe('duplicate');
    expect(creates).toBe(2);
    expect(s.raw.revokeDocument).not.toHaveBeenCalled();
  });

  it('leaves nothing behind for a file that never got a version', async () => {
    const s = make(async () => ({}), { createKnowledgeDocument: vi.fn(async () => { throw new ApiError(403, 'FORBIDDEN', 'not a manager'); }) });
    const res = await run(s.api, [file('a.pdf')]);
    expect(res[0].status).toBe('failed');
    expect(s.raw.revokeDocument).not.toHaveBeenCalled();
    expect(s.raw.uploadOriginal).not.toHaveBeenCalled();
  });

  it('does not retry the limit of imports (IMPORT_LIMIT is a 429 that waiting does not cure), and says what it is', async () => {
    const limit = () => new ApiError(429, 'IMPORT_LIMIT', 'too many imports');
    const api = { startImport: vi.fn(async () => { throw limit(); }) } as unknown as Api;
    await expect(startImportWithRetry(api, new Blob(['PK']), {}, retry)).rejects.toMatchObject({ code: 'IMPORT_LIMIT' });
    expect(api.startImport).toHaveBeenCalledTimes(1);
    const up = make(async () => { throw limit(); });
    const res = await run(up.api, [file('a.pdf')]);
    expect(up.raw.uploadOriginal).toHaveBeenCalledTimes(1);
    expect(res[0].status).toBe('failed');
  });

  it('retries the start of an import on a 429 as well', async () => {
    let n = 0;
    const api = { startImport: vi.fn(async () => { if (++n < 3) throw tooMany(); return { importId: 'i1' }; }) } as unknown as Api;
    expect(await startImportWithRetry(api, new Blob(['PK']), {}, retry)).toEqual({ importId: 'i1' });
    const dead = { startImport: vi.fn(async () => { throw tooMany(); }) } as unknown as Api;
    await expect(startImportWithRetry(dead, new Blob(['PK']), {}, retry)).rejects.toMatchObject({ status: 429 });
    expect(dead.startImport).toHaveBeenCalledTimes(3);
  });
});

describe('pollImport (a zip)', () => {
  const entries = [{ path: 'a.pdf', uri: 'kb://me/a.pdf', documentId: 'd1' }, { path: 'b.pdf', uri: 'kb://me/b.pdf', duplicateOf: { documentId: 'd1', uri: 'kb://me/a.pdf' } }, { path: 'c.exe', uri: '', error: 'type_not_allowed' }];

  it('asks until the job is done and hands every state to the screen', async () => {
    const states = [{ status: 'running', entries: [entries[0]], counts: {} }, { status: 'running', entries: entries.slice(0, 2), counts: {} }, { status: 'done', entries, counts: { total: 3 } }];
    const importStatus = vi.fn(async () => states.shift()!);
    const seen: string[] = [];
    const final = await pollImport({ importStatus } as unknown as Api, 'imp-1', (s) => seen.push(`${s.status}:${s.entries.length}`), { intervalMs: 0 });
    expect(importStatus).toHaveBeenCalledTimes(3);
    expect(importStatus).toHaveBeenCalledWith('imp-1');
    expect(seen).toEqual(['running:1', 'running:2', 'done:3']);
    expect(final.status).toBe('done');
  });

  it('stops at failed, gives up after the most polls it was allowed, and stops when cancelled', async () => {
    const failed = vi.fn(async () => ({ status: 'failed', entries: [], counts: {} }));
    expect((await pollImport({ importStatus: failed } as unknown as Api, 'i', () => {}, { intervalMs: 0 })).status).toBe('failed');
    expect(failed).toHaveBeenCalledTimes(1);
    const forever = vi.fn(async () => ({ status: 'running', entries: [], counts: {} }));
    const r = await pollImport({ importStatus: forever } as unknown as Api, 'i', () => {}, { intervalMs: 0, maxPolls: 4 });
    expect(r.timedOut).toBe(true);
    expect(forever).toHaveBeenCalledTimes(4);
    const ctl = new AbortController();
    const again = vi.fn(async () => { ctl.abort(); return { status: 'running', entries: [], counts: {} }; });
    await pollImport({ importStatus: again } as unknown as Api, 'i', () => {}, { intervalMs: 0, signal: ctl.signal });
    expect(again).toHaveBeenCalledTimes(1);
  });

  it('keeps asking through a failed request or two, then tells the member', async () => {
    let n = 0;
    const importStatus = vi.fn(async () => { n++; if (n < 3) throw new Error('net'); return { status: 'done', entries: [], counts: {} }; });
    expect((await pollImport({ importStatus } as unknown as Api, 'i', () => {}, { intervalMs: 0 })).status).toBe('done');
    const dead = vi.fn(async () => { throw new Error('net'); });
    await expect(pollImport({ importStatus: dead } as unknown as Api, 'i', () => {}, { intervalMs: 0, maxErrors: 3 })).rejects.toThrow('net');
    expect(dead).toHaveBeenCalledTimes(3);
  });
});

describe('pollImport with a paged status', () => {
  it('reads every page of the entries of one answer, by the cursor idp-cmi gives, and hands the whole list to the screen', async () => {
    const e = (i: number) => ({ path: `f${i}.pdf`, uri: `kb://me/f${i}.pdf`, documentId: `d${i}` });
    const pages: Record<string, { status: string; entries: unknown[]; next?: string }> = {
      '': { status: 'running', entries: [e(1), e(2)], next: 'c2' },
      c2: { status: 'running', entries: [e(3), e(4)], next: 'c4' },
      c4: { status: 'running', entries: [e(5)] },
    };
    const importStatus = vi.fn(async (_id: string, q?: { after?: string }) => ({ ...pages[q?.after ?? ''], counts: {} }));
    const seen: number[] = [];
    const last = await pollImport({ importStatus } as unknown as Api, 'i', (s) => seen.push(s.entries.length), { intervalMs: 0, maxPolls: 1 });
    expect(importStatus.mock.calls.map((c) => (c[1] as { after?: string } | undefined)?.after ?? '')).toEqual(['', 'c2', 'c4']);
    expect(seen).toEqual([5]);
    expect(last.entries.map((x) => x.path)).toEqual(['f1.pdf', 'f2.pdf', 'f3.pdf', 'f4.pdf', 'f5.pdf']);
  });

  it('does not follow a cursor for ever: a visible error after at most fifty pages', async () => {
    let n = 0;
    const importStatus = vi.fn(async () => ({ status: 'running', entries: [{ path: 'a', uri: '' }], next: `c${++n}`, counts: {} }));
    await expect(pollImport({ importStatus } as unknown as Api, 'i', () => {}, { intervalMs: 0, maxPolls: 1 })).rejects.toBeInstanceOf(ImportPagingError);
    expect(importStatus.mock.calls.length).toBeLessThanOrEqual(50);
  });

  it('stops with an error, after at most one repeat, when the backend always answers the same next (the cursor was never read)', async () => {
    const page = Array.from({ length: 100 }, (_, i) => ({ path: `f${i}.pdf`, uri: '', documentId: `d${i}` }));
    const importStatus = vi.fn(async () => ({ status: 'done', entries: page, next: '100', counts: {} }));
    const seen: number[] = [];
    await expect(pollImport({ importStatus } as unknown as Api, 'i', (s) => seen.push(s.entries.length), { intervalMs: 0, maxErrors: 5 })).rejects.toThrow(/翻页/);
    expect(importStatus.mock.calls.length).toBeLessThanOrEqual(2); // the page, and the page after its cursor: the same cursor again ends it
    expect(seen).toEqual([]); // a half-read answer is not handed to the screen as if it were the whole
  });

  it('does not take the paging error for a request that failed: it is not asked again', async () => {
    const importStatus = vi.fn(async () => ({ status: 'running', entries: [], next: 'x', counts: {} }));
    await expect(pollImport({ importStatus } as unknown as Api, 'i', () => {}, { intervalMs: 0, maxErrors: 5 })).rejects.toBeInstanceOf(ImportPagingError);
    expect(importStatus.mock.calls.length).toBeLessThanOrEqual(2);
  });

  it('reads an import of three pages (100, 100, 50) once each, by the cursors it is given, and stops when next is absent', async () => {
    const all = Array.from({ length: 250 }, (_, i) => ({ path: `f${i}.pdf`, uri: `kb://me/f${i}.pdf`, documentId: `d${i}` }));
    const importStatus = vi.fn(async (_id: string, q?: { after?: string }) => {
      const at = Number(q?.after ?? 0);
      const end = Math.min(at + 100, 250);
      return { status: 'done', entries: all.slice(at, end), counts: { total: 250 }, ...(end < 250 ? { next: String(end) } : {}) };
    });
    const given: number[] = [];
    const last = await pollImport({ importStatus } as unknown as Api, 'i', (s) => given.push(s.entries.length), { intervalMs: 0 });
    expect(importStatus.mock.calls.map((c) => (c[1] as { after?: string } | undefined)?.after ?? '')).toEqual(['', '100', '200']);
    expect(given).toEqual([250]);
    expect(last.entries.map((e) => e.path)).toEqual(all.map((e) => e.path));
    expect(new Set(last.entries.map((e) => e.path)).size).toBe(250);
    expect(last.status).toBe('done');
  });
});

describe('the metadata form', () => {
  const input = { entities: '', docType: '', validFrom: '', owner: '', reviewDue: '' };

  it('accepts an empty form and turns dates into the instants idp-cmi takes', () => {
    expect(validateMeta(input)).toEqual({ ok: true, meta: { entities: [], docType: '', validFrom: '', owner: '', reviewDue: '' } });
    const r = validateMeta({ entities: 'customer:C1, order:1001\nshipment:S-9', docType: ' 制度 ', validFrom: '2026-12-01', owner: 'bob', reviewDue: '2027-06-01' });
    expect(r).toEqual({ ok: true, meta: { entities: [{ type: 'customer', id: 'C1' }, { type: 'order', id: '1001' }, { type: 'shipment', id: 'S-9' }], docType: '制度', validFrom: '2026-12-01T00:00:00Z', owner: 'bob', reviewDue: '2027-06-01T00:00:00Z' } });
  });

  it('refuses a date that is not one, a review before the start, and says which field', () => {
    const bad = validateMeta({ ...input, validFrom: '2026-13-40', reviewDue: 'tomorrow' });
    expect(bad.ok).toBe(false);
    if (!bad.ok) expect(Object.keys(bad.errors).sort()).toEqual(['reviewDue', 'validFrom']);
    const order = validateMeta({ ...input, validFrom: '2026-12-01', reviewDue: '2026-11-30' });
    expect(order.ok).toBe(false);
    if (!order.ok) expect(order.errors.reviewDue).toMatch(/早于/);
    expect(validateMeta({ ...input, validFrom: '2026-02-30' }).ok).toBe(false); // a day the month does not have
  });

  it('refuses business objects that are not type:id, too many of them, and text that is control characters', () => {
    expect(parseEntities('customer').error).toMatch(/类型:编号/);
    expect(parseEntities('bad type:1').error).toBeTruthy();
    expect(parseEntities(Array.from({ length: 33 }, (_, i) => `t:${i}`).join(',')).error).toMatch(/32/);
    expect(parseEntities('a:' + 'x'.repeat(200)).error).toBeTruthy();
    expect(parseEntities('a:1, a:1').entities).toEqual([{ type: 'a', id: '1' }]); // said once
    const r = validateMeta({ ...input, docType: 'x'.repeat(65), owner: 'bo\u0000b' });
    expect(r.ok).toBe(false);
    if (!r.ok) expect(Object.keys(r.errors).sort()).toEqual(['docType', 'owner']);
  });
});


describe('locators (D36)', () => {
  it('reads a locator only when it is one, and keeps its strings as they are', () => {
    expect(readLocator({ headings: ['a\u202eb'], page: 3 })).toEqual({ headings: ['a\u202eb'], page: 3 });
    for (const bad of [undefined, null, 'x', 3, [], {}, { page: 0 }, { page: '3' }, { headings: [''] }, { headings: [1] }, { range: 'a1' }, { page: 3, extra: 1 }, { headings: Array(17).fill('h') }]) {
      expect(readLocator(bad), JSON.stringify(bad)).toBeUndefined();
    }
  });

  it('compares two locators by what they say, not by the order of their keys, and not across types', () => {
    expect(sameLocator({ page: 3, headings: ['总则', '范围'] }, { headings: ['总则', '范围'], page: 3 })).toBe(true);
    expect(sameLocator({ headings: ['a', 'b'] }, { headings: ['b', 'a'] })).toBe(false); // the path has an order
    expect(sameLocator({ headings: ['a'] }, { headings: ['a'], page: 1 })).toBe(false);
    expect(sameLocator({ page: 3 }, { page: 4 })).toBe(false);
    expect(sameLocator({ page: 3 }, { page: '3' } as never)).toBe(false);
    expect(sameLocator({ sheet: 'Q3', range: 'A1:B2' }, { range: 'A1:B2', sheet: 'Q3' })).toBe(true);
    expect(sameLocator({ page: 3 }, undefined)).toBe(false);
    expect(sameLocator({ page: 3 }, null as never)).toBe(false);
  });

  it('says a place in plain words, cleaned: control and bidirectional characters out, cut short', () => {
    expect(describeLocator({ headings: ['总则', '适用范围'], page: 3 })).toBe('总则 › 适用范围 · 第 3 页');
    expect(describeLocator({ sheet: 'Q3', range: 'A12:F40' })).toBe('工作表 Q3 · A12:F40');
    expect(describeLocator({ slide: 4 })).toBe('第 4 张幻灯片');
    expect(describeLocator({ table: 'Rates' })).toBe('表 Rates');
    expect(describeLocator({ headings: ['<img src=x onerror=alert(1)>\u202e'] })).toBe('<img src=x onerror=alert(1)>');
    expect(Array.from(describeLocator({ headings: ['x'.repeat(5000)] })).length).toBeLessThanOrEqual(300);
  });
});
