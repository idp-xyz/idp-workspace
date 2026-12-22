import { useRef, useState } from 'react';
import type { Api } from './api.ts';
import { friendly } from './errors.ts';
import { duplicateText, importError, pollImport, startImportWithRetry, uploadFiles, validateMeta } from './knowledge.ts';
import type { FileResult, MetaErrors, MetaInput } from './knowledge.ts';
import { plainTitle } from './Sources.tsx';
import type { KbBase, KbImport } from './types.ts';

// Uploading to a knowledge base (ADR-0001 D35; agreement, 技术选择 2): single files, a folder (the browser gives each file's relative path;
// they go up one by one, at most three at a time), or a zip (idp-cmi unpacks it in an import job whose entries are read until it is done).
// What the form holds goes on every document. Nothing is rendered but as text: the paths come from the member's disk or from inside a zip.

const clip = (s: string, max: number) => { const c = Array.from(s); return c.length <= max ? s : c.slice(0, max - 1).join('') + '…'; };
const LABEL: Record<FileResult['status'], string> = { waiting: '等待', uploading: '上传中', stored: '已入库', duplicate: '重复', failed: '失败', skipped: '跳过' };
// a folder input: the attribute is not in React's typings, the browser reads it as the directory picker
/** the most one zip may be: idp-cmi takes 128 MiB of archive (what it holds once unpacked may be up to 1 GiB) */
const MAX_ZIP = 128 * 1024 * 1024;
const DIRECTORY = { webkitdirectory: '' } as Record<string, string>;

export interface KnowledgeUploadProps {
  api: Api;
  /** where the upload goes: a base the member manages, or null for their own */
  base: KbBase | null;
  notify(message: string, level: string): void;
  /** something was stored (the list behind this should be read again) */
  onDone?(): void;
  /** how long the import job's polling waits between two questions */
  pollMs?: number;
}

export function KnowledgeUpload({ api, base, notify, onDone, pollMs }: KnowledgeUploadProps) {
  const [meta, setMeta] = useState<MetaInput>({ entities: '', docType: '', validFrom: '', owner: '', reviewDue: '' });
  const [errors, setErrors] = useState<MetaErrors>({});
  const [prefix, setPrefix] = useState('');
  const [results, setResults] = useState<FileResult[]>([]);
  const [job, setJob] = useState<{ state: KbImport; finished: boolean; timedOut?: boolean } | null>(null);
  const [problem, setProblem] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const files = useRef<HTMLInputElement>(null);
  const folder = useRef<HTMLInputElement>(null);
  const zip = useRef<HTMLInputElement>(null);
  const set = (k: keyof MetaInput) => (e: { target: { value: string } }) => setMeta((m) => ({ ...m, [k]: e.target.value }));

  const checked = () => {
    const r = validateMeta(meta);
    setErrors(r.ok ? {} : r.errors);
    if (!r.ok) setProblem(Object.values(r.errors)[0] ?? '表单有错误');
    else setProblem(null);
    return r.ok ? r.meta : null;
  };

  const sendFiles = async (list: File[]) => {
    const m = checked();
    if (!m || list.length === 0) return;
    setBusy(true);
    setJob(null);
    try {
      const res = await uploadFiles(api, list, { base, meta: m }, (_r, all) => setResults([...all]));
      const stored = res.filter((r) => r.status === 'stored').length;
      const copies = res.filter((r) => r.status === 'duplicate').length;
      const bad = res.filter((r) => r.status === 'failed').length;
      notify(`上传完成：${stored} 个入库${copies ? `，${copies} 个重复` : ''}${bad ? `，${bad} 个失败` : ''}`, bad ? 'error' : 'success');
      if (stored + copies > 0) onDone?.();
    } finally {
      setBusy(false);
    }
  };

  const sendZip = async (list: File[]) => {
    const m = checked();
    const f = list[0];
    if (!m || !f) return;
    if (!/\.zip$/i.test(f.name) && !/zip/.test(f.type)) { setProblem('这个入口只收 zip 压缩包'); return; }
    if (f.size > MAX_ZIP) { setProblem('这个 zip 超过 128 MiB，没有上传：请拆成几个 zip 再传，或者直接上传文件夹'); return; }
    setBusy(true);
    setResults([]);
    setJob({ state: { status: 'running', entries: [] }, finished: false });
    try {
      const query: Record<string, string> = {
        knowledgeBase: base?.name ?? 'me', ...(prefix.trim() ? { pathPrefix: prefix.trim() } : {}),
        ...(m.docType ? { docType: m.docType } : {}), ...(m.owner ? { owner: m.owner } : {}), ...(m.validFrom ? { validFrom: m.validFrom } : {}),
        ...(m.reviewDue ? { reviewDue: m.reviewDue } : {}), ...(m.entities.length ? { entities: JSON.stringify(m.entities) } : {}),
      };
      const { importId } = await startImportWithRetry(api, f, query);
      const last = await pollImport(api, importId, (s) => setJob({ state: s, finished: false }), { intervalMs: pollMs });
      setJob({ state: last, finished: true, timedOut: last.timedOut });
      onDone?.();
    } catch (e) {
      setJob(null);
      setProblem(friendly(e, '导入失败'));
    } finally {
      setBusy(false);
    }
  };

  const pick = (send: (l: File[]) => Promise<void>) => (e: { target: HTMLInputElement }) => {
    const list = Array.from(e.target.files ?? []);
    void send(list).finally(() => { try { e.target.value = ''; } catch { /* a file input of a test */ } });
  };

  return (
    <section className="kb-upload" aria-label="上传">
      <h3>上传</h3>
      <fieldset disabled={busy}>
        <legend>写在每个文档上的信息（都可不填）</legend>
        <div className="form-grid">
          <label>业务对象<input value={meta.entities} onChange={set('entities')} placeholder="类型:编号，例如 customer:C1001，多个用逗号隔开" aria-invalid={!!errors.entities} /></label>
          <label>类别<input value={meta.docType} onChange={set('docType')} placeholder="例如 制度、合同、报价" aria-invalid={!!errors.docType} /></label>
          <label>生效日期<input type="date" value={meta.validFrom} onChange={set('validFrom')} aria-invalid={!!errors.validFrom} /></label>
          <label>负责人<input value={meta.owner} onChange={set('owner')} aria-invalid={!!errors.owner} /></label>
          <label>复核日期<input type="date" value={meta.reviewDue} onChange={set('reviewDue')} aria-invalid={!!errors.reviewDue} /></label>
          <label>目录前缀<input value={prefix} onChange={(e) => setPrefix(e.target.value)} placeholder="只用于 zip：放进库里的哪个目录下" /></label>
        </div>
      </fieldset>
      {problem && <p className="error" role="alert">{problem}</p>}
      <div className="actions">
        <button disabled={busy} onClick={() => files.current?.click()}>上传文件</button>
        <button className="secondary" disabled={busy} onClick={() => folder.current?.click()}>上传文件夹</button>
        <button className="secondary" disabled={busy} onClick={() => zip.current?.click()}>上传 zip</button>
        <input ref={files} type="file" multiple hidden aria-label="选择文件" onChange={pick(sendFiles)} />
        <input ref={folder} type="file" multiple hidden aria-label="选择文件夹" {...DIRECTORY} onChange={pick(sendFiles)} />
        <input ref={zip} type="file" hidden accept=".zip,application/zip" aria-label="选择 zip" onChange={pick(sendZip)} />
      </div>
      <p className="muted">文件夹里的文件逐个上传，同时最多 2 个；内容完全相同的文件只入一份。一个文件最大 50 MiB。</p>
      {results.length > 0 && (
        <ul className="kb-results" aria-label="上传结果">
          {results.map((r) => (
            <li key={r.key} className={`r-${r.status}`}>
              <span className="path">{clip(r.path, 300)}</span>{' '}
              {r.status === 'duplicate' && r.duplicateOf
                ? <span className="state warn">{duplicateText(r.duplicateOf)}</span>
                : <span className={`state ${r.status === 'stored' ? 'done' : r.status === 'failed' ? 'failed' : r.status === 'uploading' ? 'running' : ''}`}>{LABEL[r.status]}</span>}
              {r.message && <span className="muted"> {clip(plainTitle(r.message), 300)}</span>}
            </li>
          ))}
        </ul>
      )}
      {job && (
        <>
          <p>{job.finished ? (job.state.status === 'failed' ? '导入失败' : job.timedOut ? '导入还在进行，稍后在列表里查看' : '导入完成') : '导入中…'}</p>
          <ul className="kb-results" aria-label="导入结果">
            {job.state.entries.map((e, i) => (
              <li key={i}>
                <span className="path">{clip(plainTitle(e.path), 300)}</span>{' '}
                {e.duplicateOf ? <span className="state warn">{duplicateText(e.duplicateOf)}</span>
                  : e.error ? <span className="state failed">失败：{clip(importError(e.error), 300)}</span>
                    : <span className="state done">已入库</span>}
              </li>
            ))}
          </ul>
        </>
      )}
    </section>
  );
}
