import { describe, expect, it, vi } from 'vitest';
import { MAX_PARALLEL, describeLocator, readLocator, sameLocator, duplicateText, kbUri, parseEntities, pollImport, runQueue, uploadFiles, validateMeta } from '../src/knowledge.ts';
import type { Api } from '../src/api.ts';

// The logic of the knowledge pages without a screen: the upload queue (at most three at a time, a result for every file, duplicates told),
// the import's polling, and the metadata the form may send (ADR-0001 D35; agreement docs/adr/kb5-api.md).

const file = (name: string, rel = '', size = 10, type = '') => {
  const f = new File(['x'.repeat(size)], name, { type });
  if (rel) Object.defineProperty(f, 'webkitRelativePath', { value: rel });
  return f;
};
const noMeta = { entities: [], docType: '', validFrom: '', owner: '', reviewDue: '' };
const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms));

describe('runQueue', () => {
  it('never runs more than three at once, and does run three', async () => {
    let live = 0, peak = 0;
    const done: number[] = [];
    await runQueue(Array.from({ length: 10 }, (_, i) => i), async (i) => {
      live++; peak = Math.max(peak, live);
      await sleep(5);
      live--; done.push(i);
    });
    expect(MAX_PARALLEL).toBe(3);
    expect(peak).toBe(3);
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

  it('writes a Markdown or text file with its own text and stores its original with it, and says so when the text is too long to write', async () => {
    const s = stub();
    const md = new File(['# 制度\n\n第一条 …'], 'rules.md');
    const big = new File(['x'.repeat(901 * 1024)], 'huge.txt');
    const res = await uploadFiles(s.api, [md, big], { base: null, meta: noMeta }, () => {});
    expect(res.map((r) => r.status)).toEqual(['stored', 'failed']);
    expect(s.created).toHaveLength(1);
    expect(s.created[0]).toMatchObject({ uri: 'kb://me/rules.md', text: '# 制度\n\n第一条 …' });
    expect(s.created[0]).not.toHaveProperty('awaitsOriginal'); // nothing converts it: its text is the file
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

  it('runs at most three uploads at a time', async () => {
    let live = 0, peak = 0;
    const s = stub({
      put: async () => { live++; peak = Math.max(peak, live); await sleep(5); live--; return { status: 'pending' }; },
    });
    const files = Array.from({ length: 9 }, (_, i) => file(`f${i}.pdf`, `dir/f${i}.pdf`));
    const res = await uploadFiles(s.api, files, { base: null, meta: noMeta }, () => {});
    expect(res.every((r) => r.status === 'stored')).toBe(true);
    expect(peak).toBeLessThanOrEqual(3);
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

  it('cleans a hostile path: no climbing out, no control or bidirectional characters, never a slash first', () => {
    expect(kbUri(null, '../../etc/passwd.pdf')).toBe('kb://me/etc/passwd.pdf');
    expect(kbUri(null, '/abs/./x//y.pdf')).toBe('kb://me/abs/x/y.pdf');
    expect(kbUri('ops', 'dir\\sub\\a‮txt.pdf')).toBe('kb://ops/dir/sub/atxt.pdf');
    expect(kbUri(null, 'a\u0000b\n.pdf')).toBe('kb://me/ab.pdf');
    expect(kbUri(null, '..')).toBe('kb://me/');
  });

  it('writes a uri that is visible ASCII, as idp-cmi does for the entries of a zip: non-ASCII and spaces are percent-encoded per segment, and shown decoded', () => {
    expect(kbUri(null, '运价/Q4 报价.pdf')).toBe('kb://me/%E8%BF%90%E4%BB%B7/Q4%20%E6%8A%A5%E4%BB%B7.pdf');
    expect(kbUri('ops', 'a#b?c.pdf')).toBe('kb://ops/a%23b%3Fc.pdf'); // what would end a path in a uri is data here
    expect(duplicateText({ documentId: 'd1', uri: 'kb://me/%E8%BF%90%E4%BB%B7/a.pdf' })).toBe('与 kb://me/运价/a.pdf 相同，只入一份');
    expect(duplicateText({ documentId: 'd1', uri: 'kb://me/%E0%A4%A/a.pdf' })).toBe('与 kb://me/%E0%A4%A/a.pdf 相同，只入一份'); // not a valid encoding: shown as it is
    expect(duplicateText({ documentId: 'd1', uri: 'kb://me/a%0A%E2%80%AEb.pdf' })).toBe('与 kb://me/ab.pdf 相同，只入一份'); // decoded control and bidirectional characters are not shown
  });

  it('does not create a document for a file whose path cleans to nothing', async () => {
    const s = stub();
    const res = await uploadFiles(s.api, [file('..', '../..')], { base: null, meta: noMeta }, () => {});
    expect(res[0].status).toBe('skipped');
    expect(s.raw.createKnowledgeDocument).not.toHaveBeenCalled();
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
