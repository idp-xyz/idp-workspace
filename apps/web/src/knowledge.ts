import { ApiError } from './api.ts';
import type { Api } from './api.ts';
import { friendly } from './errors.ts';
import { plainTitle } from './Sources.tsx';
export { describeLocator, readLocator, sameLocator } from './locator.ts';
import type { Entity, KbBase, KbDuplicate, KbImport } from './types.ts';

// The logic of the knowledge pages (ADR-0001 D35; agreement docs/adr/kb5-api.md): the upload queue, the import's polling and the
// metadata the form may send. No screen here, so that each rule can be tested alone. Everything that names a file is untrusted text
// (a path from a folder or from inside a zip): it is cleaned with plainTitle wherever it is shown or goes into a uri.

/** how many files of a folder go up at the same time: idp-cmi takes two uploads of a caller at once (shared with an import) and answers 429 to the third */
export const MAX_PARALLEL = 2;
/** the most text of a Markdown or text file that is written as the document's own text (idp-cmi takes a JSON body of a megabyte) */
export const MAX_TEXT_BYTES = 900 * 1024;
/** the most one original may be (the agreement; idp-cmi's limit for the type may be lower, and says so) */
export const MAX_ORIGINAL = 50 * 1024 * 1024;

/** runs worker for every item, at most `parallel` at a time, and goes on after one fails; nothing new starts once the signal aborts */
export async function runQueue<T>(items: T[], worker: (item: T, index: number) => Promise<void>, parallel = MAX_PARALLEL, signal?: AbortSignal): Promise<void> {
  let next = 0;
  let firstError: unknown;
  let failed = false;
  const lane = async () => {
    while (next < items.length && !signal?.aborted) {
      const i = next++;
      try { await worker(items[i], i); } catch (e) { if (!failed) { failed = true; firstError = e; } }
    }
  };
  await Promise.all(Array.from({ length: Math.max(1, Math.min(parallel, items.length)) }, lane));
  if (failed) throw firstError;
}

// ---- what a file is ----

/** a file's text, read as UTF-8 exactly as its bytes are: a byte order mark and the line ends stay (idp-cmi refuses an original that is not the text), and bytes that are not UTF-8 are an error, not a replacement character */
async function readText(f: Blob): Promise<string> {
  const buf = typeof f.arrayBuffer === 'function' ? await f.arrayBuffer() : await new Promise<ArrayBuffer>((resolve, reject) => {
    const r = new FileReader();
    r.onload = () => resolve(r.result as ArrayBuffer);
    r.onerror = () => reject(r.error ?? new Error('unreadable'));
    r.readAsArrayBuffer(f);
  });
  try {
    return new TextDecoder('utf-8', { fatal: true, ignoreBOM: true }).decode(buf);
  } catch {
    throw new Error('这个文件不是 UTF-8 文本，知识库只收 UTF-8 的 Markdown 与纯文本：请先转成 UTF-8');
  }
}

/** the types whose text is the file itself: nothing converts them, so their text is written with the version and the original is kept beside it */
const isText = (media: string) => media === 'text/markdown' || media === 'text/plain';

/** the types of the agreement (PDF, Word, PowerPoint, Excel, Markdown, plain text), by extension: the media type idp-cmi is told */
const TYPES: Record<string, string> = {
  pdf: 'application/pdf',
  docx: 'application/vnd.openxmlformats-officedocument.wordprocessingml.document',
  pptx: 'application/vnd.openxmlformats-officedocument.presentationml.presentation',
  xlsx: 'application/vnd.openxmlformats-officedocument.spreadsheetml.sheet',
  md: 'text/markdown', markdown: 'text/markdown', txt: 'text/plain',
};

/** the media type of a file the library takes; a file's own claim counts only when it is one of these types (a folder holds anything) */
export function mediaTypeOf(name: string, claimed = ''): string | null {
  const ext = /\.([A-Za-z0-9]+)$/.exec(name)?.[1].toLowerCase() ?? '';
  const known = TYPES[ext];
  if (!known) return null;
  return Object.values(TYPES).includes(claimed) ? claimed : known;
}

/** the path of a file in a folder as the browser gives it, else its name */
export function relativePathOf(f: File): string {
  const rel = (f as File & { webkitRelativePath?: string }).webkitRelativePath;
  return rel ? rel : f.name;
}

const HIDDEN = /[\p{Cc}\p{Cf}\u2028\u2029]/gu;
const HAS_HIDDEN = /[\p{Cc}\p{Cf}\u2028\u2029]/u;
/** the most a path may be, in bytes of UTF-8 (idp-cmi's limit for the path of a zip entry) */
export const MAX_PATH_BYTES = 1024;
const LONE_SURROGATE = /[\ud800-\udbff](?![\udc00-\udfff])|(?<![\ud800-\udbff])[\udc00-\udfff]/;
const UTF8_LENGTH = (s: string) => new TextEncoder().encode(s).length;
const REFUSED_CHARS = /[\p{Cc}\p{Cf}\u2028\u2029\\]/u;

/**
 * Why a file's relative path cannot be a document's, or null when it can. The rules are idp-cmi's for the entries of a zip: a path of
 * non-empty segments, none of them "." or "..", no leading slash, and no C0 or C1 control character and no bidirectional or other format
 * character in it (the names a reader cannot see for what they are). The path is judged in NFC, the form it is written in.
 */
export function pathProblem(path: string): string | null {
  // a half of a UTF-16 pair is checked on the string as it is, before anything encodes it: encoding would turn it into U+FFFD and the name would pass as another name
  if (LONE_SURROGATE.test(path)) return '文件名里有不完整的 Unicode 字符（单独的代理项），知识库不收：请改了名字再传';
  const p = path.normalize('NFC');
  if (p === '') return '路径是空的';
  if (UTF8_LENGTH(p) > MAX_PATH_BYTES) return `路径太长：转成 UTF-8 最多 ${MAX_PATH_BYTES} 个字节（现在 ${UTF8_LENGTH(p)} 个）`;
  if (/^[A-Za-z]:/.test(p)) return '路径以盘符开头（例如 C:），知识库不收：请去掉盘符';
  const segments = p.split('/');
  if (segments.some((s) => s === '')) return '路径里有空的一段（开头或结尾的斜杠、连续的斜杠）';
  if (segments.some((s) => s === '.' || s === '..')) return '路径里有 . 或 ..，知识库不收';
  if (REFUSED_CHARS.test(p)) return '文件名或文件夹名里有控制字符、双向字符、格式字符、行或段分隔符或反斜杠（Windows 打的压缩包拿它当路径分隔符），知识库不收：请改了名字再传';
  return null;
}

// Go's url.PathEscape for one segment, byte by byte: A-Z a-z 0-9 and - _ . ~ and $ & + = : @ stay, every other byte of the UTF-8 is %XX in upper case
// (a space is %20, ( ) ! * ' [ ] are escaped, / ; , ? # % are escaped). idp-cmi writes the uri of a zip entry with it, so a file has one uri whichever way it came.
const UTF8 = new TextEncoder();
function pathEscape(segment: string): string {
  let out = '';
  for (const b of UTF8.encode(segment)) {
    const c = String.fromCharCode(b);
    out += /[A-Za-z0-9\-_.~$&+=:@]/.test(c) ? c : `%${b.toString(16).toUpperCase().padStart(2, '0')}`;
  }
  return out;
}

/** the uri of a document: kb://<base>/<path>, the path in NFC and each segment escaped as Go's url.PathEscape does; nothing is trimmed or dropped (a path that pathProblem refuses has no uri). A member's own base is kb://me/ (idp-cmi names it) */
export function kbUri(base: string | null, path: string): string {
  return `kb://${base ?? 'me'}/${path.normalize('NFC').split('/').map(pathEscape).join('/')}`;
}

/** a uri for a person to read: percent-encoding undone when it is a valid one (else as it is), control and bidirectional characters out */
export function readableUri(uri: string): string {
  let shown = uri;
  try { shown = decodeURIComponent(uri); } catch { /* not a valid encoding: as it is */ }
  return plainTitle(shown);
}

/** an import entry's error as idp-cmi writes it, "<code>: message" or "internal error", for a person: the message first, the code after it, as plain text */
export function importError(error: string): string {
  if (error === 'internal error') return '内部错误';
  const m = /^([a-z0-9_.-]{1,64}): ([\s\S]+)$/.exec(error);
  return m ? `${plainTitle(m[2])}（${m[1]}）` : plainTitle(error);
}

/** "same as …, stored once": a copy of a document that is already in the base */
export function duplicateText(d: KbDuplicate): string { return `与 ${readableUri(d.uri)} 相同，只入一份`; }

// ---- the metadata form ----

export interface MetaInput { entities: string; docType: string; validFrom: string; owner: string; reviewDue: string }
export interface UploadMeta { entities: Entity[]; docType: string; validFrom: string; owner: string; reviewDue: string }
export type MetaErrors = Partial<Record<keyof MetaInput, string>>;

const TYPE_RE = /^[A-Za-z][A-Za-z0-9_.-]{0,63}$/;
const ID_RE = /^[^\s\p{Cc}\p{Cf}]{1,128}$/u;
export const MAX_ENTITIES = 32;

/** "type:id" separated by commas, semicolons or new lines; said once however often it was written */
export function parseEntities(text: string): { entities: Entity[]; error?: string } {
  const out: Entity[] = [];
  const seen = new Set<string>();
  for (const part of text.split(/[,;\n，；]+/).map((s) => s.trim()).filter(Boolean)) {
    const at = part.indexOf(':');
    const type = at > 0 ? part.slice(0, at).trim() : '';
    const id = at > 0 ? part.slice(at + 1).trim() : '';
    if (!type || !id) return { entities: [], error: `业务对象要写成 类型:编号（例如 customer:C1001），“${plainTitle(part).slice(0, 40)}”不是` };
    if (!TYPE_RE.test(type)) return { entities: [], error: `业务对象的类型“${plainTitle(type).slice(0, 40)}”不对：以字母开头，只用字母、数字、下划线、点和连字符` };
    if (!ID_RE.test(id)) return { entities: [], error: `业务对象的编号“${plainTitle(id).slice(0, 40)}”不对：不能有空白，至多 128 个字符` };
    if (!seen.has(`${type}\u0000${id}`)) { seen.add(`${type}\u0000${id}`); out.push({ type, id }); }
  }
  if (out.length > MAX_ENTITIES) return { entities: [], error: `业务对象至多 ${MAX_ENTITIES} 个` };
  return { entities: out };
}

/** a calendar date (YYYY-MM-DD) as the instant idp-cmi takes, or null when it is not a day that exists */
function instantOf(day: string): string | null {
  const m = /^(\d{4})-(\d{2})-(\d{2})$/.exec(day);
  if (!m) return null;
  const d = new Date(Date.UTC(Number(m[1]), Number(m[2]) - 1, Number(m[3])));
  if (d.getUTCFullYear() !== Number(m[1]) || d.getUTCMonth() !== Number(m[2]) - 1 || d.getUTCDate() !== Number(m[3])) return null;
  return `${day}T00:00:00Z`;
}

export function validateMeta(input: MetaInput): { ok: true; meta: UploadMeta } | { ok: false; errors: MetaErrors } {
  const errors: MetaErrors = {};
  const ents = parseEntities(input.entities);
  if (ents.error) errors.entities = ents.error;
  const docType = input.docType.trim();
  if (HAS_HIDDEN.test(docType) || Array.from(docType).length > 64) errors.docType = '类别至多 64 个字符，不能含控制字符';
  const owner = input.owner.trim();
  if (HAS_HIDDEN.test(owner) || Array.from(owner).length > 128) errors.owner = '负责人至多 128 个字符，不能含控制字符';
  let validFrom = '';
  let reviewDue = '';
  if (input.validFrom.trim()) { validFrom = instantOf(input.validFrom.trim()) ?? ''; if (!validFrom) errors.validFrom = '生效日期不是一个存在的日期（年-月-日）'; }
  if (input.reviewDue.trim()) { reviewDue = instantOf(input.reviewDue.trim()) ?? ''; if (!reviewDue) errors.reviewDue = '复核日期不是一个存在的日期（年-月-日）'; }
  if (validFrom && reviewDue && reviewDue < validFrom) errors.reviewDue = '复核日期不能早于生效日期';
  if (Object.keys(errors).length > 0) return { ok: false, errors };
  return { ok: true, meta: { entities: ents.entities, docType, validFrom, owner, reviewDue } };
}

// ---- the upload of files ----

export type FileStatus = 'waiting' | 'uploading' | 'stored' | 'duplicate' | 'failed' | 'skipped';
/** what became of one file: its path as shown (cleaned), its state, and why when it did not go */
export interface FileResult { key: number; path: string; status: FileStatus; message?: string; documentId?: string; duplicateOf?: KbDuplicate }

/** how a call that idp-cmi answers 429 is tried again: at most this many tries, waiting a growing time between them */
export interface RetryOptions { sleep?: (ms: number) => Promise<void>; delays?: number[] }
const TRIES = 3;
const DELAYS = [500, 1500];
const wait = (ms: number) => new Promise<void>((r) => setTimeout(r, ms));

/** runs fn, and again after a 429 (idp-cmi's limit of uploads at a time, or of requests), up to TRIES tries in all; any other failure, and the last 429, is thrown */
export async function withRetry<T>(fn: () => Promise<T>, retry: RetryOptions = {}): Promise<T> {
  const delays = retry.delays ?? DELAYS;
  for (let attempt = 1; ; attempt++) {
    try {
      return await fn();
    } catch (e) {
      // IMPORT_LIMIT is a 429 that waiting a moment does not cure (it is the number of imports in progress): it is told, not tried again
      if (!(e instanceof ApiError) || e.status !== 429 || e.code === 'IMPORT_LIMIT' || attempt >= TRIES) throw e;
      await (retry.sleep ?? wait)(delays[Math.min(attempt - 1, delays.length - 1)]);
    }
  }
}

/** starts an import, trying again after a 429 (an import and the uploads of a caller may share idp-cmi's gate) */
export function startImportWithRetry(api: Api, file: Blob, query: Record<string, string>, retry: RetryOptions = {}) {
  return withRetry(() => api.startImport(file, query), retry);
}

export interface UploadOptions { base: KbBase | null; meta: UploadMeta; parallel?: number; signal?: AbortSignal; retry?: RetryOptions }

const messageOf = (e: unknown) => friendly(e);

/**
 * Sends each file the way an ordinary upload goes (agreement, CMI 一侧 1 and 2): a version that waits for its original, with the path in
 * its uri and the metadata the form holds, then the original; idp-cmi answers a copy of a document of the same base with duplicateOf.
 * At most MAX_PARALLEL at a time (idp-cmi takes two a caller); a 429 is tried again with a growing wait before the file is failed; a file that
 * fails after its version was written has that version revoked (it would otherwise stay as a placeholder, or as a text version without its
 * original, and count against the quota); one file's failure is that file's result and the others go on; a result is reported at every change.
 */
export async function uploadFiles(api: Api, files: File[], opts: UploadOptions, onUpdate: (r: FileResult, all: FileResult[]) => void): Promise<FileResult[]> {
  const results: FileResult[] = files.map((f, key) => ({ key, path: plainTitle(relativePathOf(f).normalize('NFC')), status: 'waiting' }));
  const set = (i: number, patch: Partial<FileResult>) => { results[i] = { ...results[i], ...patch }; onUpdate(results[i], results); };
  files.forEach((_, i) => onUpdate(results[i], results));
  await runQueue(files, async (f, i) => {
    const raw = relativePathOf(f);
    const path = raw.normalize('NFC');
    const bad = pathProblem(path);
    if (bad) return set(i, { status: 'failed', message: bad });
    const media = mediaTypeOf(f.name, f.type);
    if (!media) return set(i, { status: 'skipped', message: '跳过：不是知识库收的类型（PDF、Word、PowerPoint、Excel、Markdown、纯文本）' });
    if (f.size > MAX_ORIGINAL) return set(i, { status: 'failed', message: '超过 50 MiB，没有上传' });
    set(i, { status: 'uploading' });
    let written: string | null = null; // the version this file has written: if anything after it fails, that version is revoked
    try {
      const { base, meta } = opts;
      // every version waits for its original: a PDF or an Office file for the text it is converted to, a Markdown or text file with the text it is (idp-cmi
      // refuses its original if the bytes are not that text), so that the original is what activates the version or finds it to be a copy, as for a zip's entry
      let text = 'placeholder';
      if (isText(media)) {
        if (f.size > MAX_TEXT_BYTES) return set(i, { status: 'failed', message: '文本文件超过 900 KiB，写不进一个文档：请拆开，或转成 PDF 再上传' });
        text = await readText(f);
      }
      const body: Record<string, unknown> = {
        uri: kbUri(base?.name ?? null, path), title: path.split('/').pop() ?? path, text, awaitsOriginal: true,
        ...(base ? { knowledgeBase: base.name, ...(base.source ? { source: base.source } : {}) } : {}),
        ...(meta.entities.length ? { entities: meta.entities } : {}),
        ...(meta.docType ? { docType: meta.docType } : {}), ...(meta.owner ? { owner: meta.owner } : {}),
        ...(meta.validFrom ? { validFrom: meta.validFrom } : {}), ...(meta.reviewDue ? { reviewDue: meta.reviewDue } : {}),
      };
      const doc = await withRetry(() => api.createKnowledgeDocument(body), opts.retry);
      written = doc.documentId;
      const put = await withRetry(() => api.uploadOriginal(doc.documentId, f, media), opts.retry);
      if (put.duplicateOf) set(i, { status: 'duplicate', duplicateOf: put.duplicateOf, documentId: doc.documentId });
      else set(i, { status: 'stored', documentId: doc.documentId });
    } catch (e) {
      let message = messageOf(e);
      if (e instanceof ApiError && e.status === 422 && written && isText(media)) message = `写进去的文字与文件的字节对不上，CMI 拒绝了它（${message}）：请确认文件是 UTF-8 文本`;
      if (written) {
        try { await api.revokeDocument(written, '上传没有完成，撤回写下的版本'); } catch { message += '（写下的版本没能撤回，请到列表里撤回它）'; }
      }
      set(i, { status: 'failed', message });
    }
  }, opts.parallel ?? MAX_PARALLEL, opts.signal).catch(() => {});
  return results;
}

// ---- the import of a zip ----

export interface PollOptions { intervalMs?: number; maxPolls?: number; maxErrors?: number; signal?: AbortSignal }

/** the paging of an import's entries went wrong (a cursor that came again, or too many pages): the reading stops, the member is told, and it is not tried again as if a request had failed */
export class ImportPagingError extends Error {
  constructor() { super('导入状态的翻页出错：服务器给的游标重复了（或页数太多），页面停止读取。请稍后到列表里看这个导入的结果'); this.name = 'ImportPagingError'; }
}

/** one answer of the import job with all its pages: idp-cmi pages the entries (`after` is the cursor of the answer, `limit` the page); a page with no `next` is the last. A cursor that is the one just used, or one seen before, is a backend that does not page: that is an error, not a loop */
const MAX_PAGES = 50;
async function importAnswer(api: Api, id: string): Promise<KbImport> {
  const first = await api.importStatus(id);
  let entries = [...(first.entries ?? [])];
  let cursor = first.next === undefined || first.next === null || first.next === '' ? undefined : String(first.next);
  const used = new Set<string>();
  for (let page = 1; cursor !== undefined; page++) {
    if (used.has(cursor) || page >= MAX_PAGES) throw new ImportPagingError();
    used.add(cursor);
    const more = await api.importStatus(id, { after: cursor });
    entries = entries.concat(more.entries ?? []);
    cursor = more.next === undefined || more.next === null || more.next === '' ? undefined : String(more.next);
  }
  return { ...first, entries, next: undefined };
}

/** asks for the import job's entries until it is done or failed (each answer, with all its pages, goes to onUpdate); gives up after maxPolls (timedOut) or after maxErrors requests in a row that failed */
export async function pollImport(api: Api, id: string, onUpdate: (s: KbImport) => void, opts: PollOptions = {}): Promise<KbImport & { timedOut?: boolean }> {
  const { intervalMs = 1500, maxPolls = 800, maxErrors = 5, signal } = opts;
  let errors = 0;
  let last: KbImport = { status: 'running', entries: [] };
  for (let polls = 0; polls < maxPolls && !signal?.aborted;) {
    try {
      last = await importAnswer(api, id);
      errors = 0;
      polls++;
      onUpdate(last);
      if (last.status === 'done' || last.status === 'failed') return last;
    } catch (e) {
      if (e instanceof ImportPagingError) throw e;
      if (++errors >= maxErrors) throw e;
      polls++;
    }
    if (signal?.aborted) break;
    await new Promise((r) => setTimeout(r, intervalMs));
  }
  return signal?.aborted ? last : { ...last, timedOut: true };
}
