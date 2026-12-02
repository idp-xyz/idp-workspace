import { useCallback, useEffect, useRef, useState } from 'react';
import type { Api } from './api.ts';
import { friendly } from './errors.ts';
import { DocTable, converting, revokeQuestion } from './KnowledgeDocs.tsx';
import { ReportsSection } from './KnowledgeReports.tsx';
import { KnowledgeUpload } from './KnowledgeUpload.tsx';
import type { KbBase, KbDocument } from './types.ts';

export interface KnowledgeAdminProps {
  api: Api;
  /** the bases the member can see (idp-cmi's member route, GET /v1/knowledge/bases, with its flags); the page works on those with canManage, and offers an upload only where canWrite. The shell offers the page only when there is one that can be managed */
  bases: KbBase[];
  confirm(question: string): Promise<boolean>;
  notify(message: string, level: string): void;
  onOpen(documentId: string, where?: string): void;
}

// The managers' page (ADR-0001 D35): the documents of a base the member manages, filtered by type, state, owner and review due; uploads with
// the metadata form; the open reports on the base's documents. The shell shows it to a manager of some base (or a CMI administrator) only,
// and idp-cmi still decides every call: a member who reaches the page some other way is told no by it.
export function KnowledgeAdmin({ api, bases: visible, confirm, notify, onOpen }: KnowledgeAdminProps) {
  const bases = visible.filter((b) => b.canManage === true);
  const [baseName, setBaseName] = useState(bases[0]?.name ?? '');
  const [docType, setDocType] = useState('');
  const [status, setStatus] = useState('');
  const [mineOnly, setMineOnly] = useState(false);
  const [overdue, setOverdue] = useState(false);
  const [docs, setDocs] = useState<KbDocument[] | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState<string | null>(null);
  const first = useRef(true);
  const base = bases.find((b) => b.name === baseName) ?? bases[0] ?? null;
  const target = base?.name ?? '';

  // idp-cmi's list is of every base the member writes to: the page keeps this base's documents, and applies the filters itself as well, so
  // that what is shown is right whether or not the server filtered
  const keep = useCallback((d: KbDocument) => (
    (d.knowledgeBase === undefined || d.knowledgeBase === target)
    && (!status || d.status === status)
    && (!docType.trim() || (d.docType ?? '').toLowerCase().includes(docType.trim().toLowerCase()))
  ), [target, status, docType]);
  const load = useCallback(async () => {
    if (!target) return;
    const q: Record<string, string> = { knowledgeBase: target };
    if (docType.trim()) q.docType = docType.trim();
    if (status) q.status = status;
    if (mineOnly) q.owner = 'me'; // idp-cmi takes only "me" here
    if (overdue) q.reviewOverdue = 'true';
    try { setDocs((await api.knowledgeDocuments(q)).filter(keep)); setError(null); } catch (e) { setError(friendly(e, '读取知识库失败')); }
  }, [api, target, docType, status, mineOnly, overdue, keep]);
  // the filters are typed: ask once they rest
  useEffect(() => {
    const t = setTimeout(() => void load(), first.current ? 0 : 250);
    first.current = false;
    return () => clearTimeout(t);
  }, [load]);
  const waiting = docs?.some(converting) ?? false;
  useEffect(() => {
    if (!waiting) return;
    const t = setInterval(() => void load(), 5000);
    return () => clearInterval(t);
  }, [waiting, load]);

  if (!base) return <p className="muted">你没有可管理的知识库。</p>;

  const revoke = async (d: KbDocument) => {
    if (!(await confirm(revokeQuestion(d)))) return;
    setBusy(d.documentId);
    try { await api.revokeDocument(d.documentId, '管理者在知识库管理页撤回'); notify(d.status === 'duplicate' ? '已删除别名' : '已撤回', 'success'); } catch (e) { notify(friendly(e, '撤回失败'), 'error'); } finally { setBusy(null); await load(); }
  };
  const reprocess = async (d: KbDocument) => {
    setBusy(d.documentId);
    try { await api.reprocessDocument(d.documentId); notify('已重新排队处理', 'success'); } catch (e) { notify(friendly(e, '重新处理失败'), 'error'); } finally { setBusy(null); await load(); }
  };
  return (
    <div className="kb-page">
      <div className="kb-filters">
        <label>知识库
          <select value={target} onChange={(e) => { setBaseName(e.target.value); setDocs(null); }}>
            {bases.map((b) => <option key={b.name} value={b.name}>{b.displayName}（{b.name}）</option>)}
          </select>
        </label>
        <label>类别筛选<input value={docType} onChange={(e) => setDocType(e.target.value)} /></label>
        <label>状态筛选
          <select value={status} onChange={(e) => setStatus(e.target.value)}>
            <option value="">全部</option><option value="active">现行</option><option value="pending">待转换</option>
            <option value="superseded">已被取代</option><option value="revoked">已撤回</option><option value="expired">已过期</option>
          </select>
        </label>
        <label className="check"><input type="checkbox" checked={mineOnly} onChange={(e) => setMineOnly(e.target.checked)} />我负责的</label>
        <label className="check"><input type="checkbox" checked={overdue} onChange={(e) => setOverdue(e.target.checked)} />复核到期</label>
      </div>
      {base.canWrite === true
        ? <KnowledgeUpload api={api} base={base} notify={notify} onDone={() => void load()} />
        : <p className="muted">这个库现在不能上传（已归档，或你没有写入的权限）。</p>}
      <h3>文档</h3>
      {error && <p className="error" role="alert">{error}</p>}
      {docs === null && !error && <p className="muted">加载中…</p>}
      {docs !== null && docs.length === 0 && <p className="muted">没有符合条件的文档。</p>}
      {docs !== null && docs.length > 0 && <DocTable docs={docs} busy={busy} onOpen={(id) => onOpen(id)} onRevoke={revoke} onReprocess={reprocess} />}
      <ReportsSection api={api} query={{ status: 'open', knowledgeBase: target }} title="待处理的报错" notify={notify} onOpen={onOpen} />
    </div>
  );
}
