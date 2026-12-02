import { useCallback, useEffect, useState } from 'react';
import type { Api } from './api.ts';
import { friendly } from './errors.ts';
import { DocTable, converting, revokeQuestion } from './KnowledgeDocs.tsx';
import { KnowledgeUpload } from './KnowledgeUpload.tsx';
import type { KbDocument } from './types.ts';

export interface MyKnowledgeProps {
  api: Api;
  confirm(question: string): Promise<boolean>;
  notify(message: string, level: string): void;
  onOpen(documentId: string): void;
}

/** a member's own base is the one idp-cmi names for them (its name is personal-…); anything else in the answer is not "mine" */
const mine = (d: KbDocument) => d.knowledgeBase === undefined || d.knowledgeBase.startsWith('personal-');

// "My knowledge base" (ADR-0001 D35): the documents in the member's own personal base, and the ways to add to it. Every call to idp-cmi is
// the member's own; idp-cmi decides what they may read and write.
export function MyKnowledge({ api, confirm, notify, onOpen }: MyKnowledgeProps) {
  const [docs, setDocs] = useState<KbDocument[] | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState<string | null>(null);
  const load = useCallback(async () => {
    try { setDocs((await api.knowledgeDocuments({ knowledgeBase: 'me' })).filter(mine)); setError(null); } catch (e) { setError(friendly(e, '读取知识库失败')); }
  }, [api]);
  useEffect(() => { void load(); }, [load]);
  // a conversion that is under way finishes by itself: read the list again until none is
  const waiting = docs?.some(converting) ?? false;
  useEffect(() => {
    if (!waiting) return;
    const t = setInterval(() => void load(), 5000);
    return () => clearInterval(t);
  }, [waiting, load]);

  const revoke = async (d: KbDocument) => {
    if (!(await confirm(revokeQuestion(d)))) return;
    setBusy(d.documentId);
    try { await api.revokeDocument(d.documentId, '成员在“我的知识库”撤回'); notify(d.status === 'duplicate' ? '已删除别名' : '已撤回', 'success'); } catch (e) { notify(friendly(e, '撤回失败'), 'error'); } finally { setBusy(null); await load(); }
  };
  const reprocess = async (d: KbDocument) => {
    setBusy(d.documentId);
    try { await api.reprocessDocument(d.documentId); notify('已重新排队处理', 'success'); } catch (e) { notify(friendly(e, '重新处理失败'), 'error'); } finally { setBusy(null); await load(); }
  };
  return (
    <div className="kb-page">
      <p className="muted">这是你自己的知识库：只有你能看到、能检索到这里的文档。可以上传单个文件、整个文件夹或 zip 压缩包。</p>
      <KnowledgeUpload api={api} base={null} notify={notify} onDone={() => void load()} />
      <h3>我的文档</h3>
      {error && <p className="error" role="alert">{error}</p>}
      {docs === null && !error && <p className="muted">加载中…</p>}
      {docs !== null && docs.length === 0 && <p className="muted">还没有文档。上传一个文件试试。</p>}
      {docs !== null && docs.length > 0 && <DocTable docs={docs} busy={busy} onOpen={onOpen} onRevoke={revoke} onReprocess={reprocess} />}
    </div>
  );
}
