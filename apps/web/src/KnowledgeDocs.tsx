import { DOCUMENT_CLASS, INGEST_CLASS, lookup } from './classes.ts';
import { readableUri } from './knowledge.ts';
import { plainTitle } from './Sources.tsx';
import type { KbDocument } from './types.ts';

// The documents of a base as a table (ADR-0001 D35): shared by "my knowledge base" and the managers' page. Every field is idp-cmi's and
// untrusted: title, uri, owner and the rest are cleaned and shown as text.

const clip = (s: string, max: number) => { const c = Array.from(s); return c.length <= max ? s : c.slice(0, max - 1).join('') + '…'; };
const text = (s: string | undefined, max: number) => clip(plainTitle(s ?? ''), max);
const day = (iso?: string) => (iso && /^\d{4}-\d{2}-\d{2}/.test(iso) ? iso.slice(0, 10) : '');

const STATUS: Record<string, string> = { active: '现行', superseded: '已被取代', revoked: '已撤回', expired: '已过期', pending: '待转换', duplicate: '重复（只入一份）', orphaned: '别名已失效' };
const INGEST: Record<string, string> = { queued: '排队中', running: '转换中', succeeded: '已完成', truncated: '已完成（有省略）', failed: '失败' };
const REASON: Record<string, string> = { no_text: '没有可抽取的文字', corrupt: '文件已损坏', unsupported: '不支持的格式', limits: '超出处理上限', conversion_timeout: '转换超时', empty_output: '转换没有输出', text_too_large: '文字太多', quota_exceeded: '超出配额' };

export const statusLabel = (d: KbDocument) => lookup(STATUS, d.status) || text(d.status, 32);

/** where the conversion of the document's original stands, in words */
export function ingestLabel(d: KbDocument): string {
  const i = d.ingest;
  if (!i?.state) return '';
  const base = lookup(INGEST, i.state) || text(i.state, 32);
  return i.state === 'failed' && i.error ? `${base}：${lookup(REASON, i.error) || text(i.error, 64)}` : base;
}

/** an alias placeholder (a copy that was stored once: duplicate) or an alias whose document is gone (orphaned): neither holds a document of its own */
export const isAlias = (d: KbDocument) => d.status === 'duplicate' || d.status === 'orphaned';

const ORPHAN: Record<string, string> = {
  withdrawn: '它对应的文档已被撤回', expired: '它对应的文档已过期', erased: '它对应的文档已被擦除',
  failed: '它对应的文档转换失败，已不在', replaced: '它对应的文档已被新版本替换',
};

/** for an orphaned alias, what happened and what to do, in words; '' for any other document */
export function orphanNote(d: KbDocument): string {
  if (d.status !== 'orphaned') return '';
  const reason = d.duplicateOf?.reason; // idp-cmi puts it under duplicateOf
  const why = reason ? (lookup(ORPHAN, reason) || text(reason, 120)) : '它对应的文档已不在';
  return `${why}，请重新上传`;
}

/** what the member is asked before "撤回": for a duplicate (an alias placeholder) it is the alias that goes, never the document it repeats */
export const revokeQuestion = (d: KbDocument) => (isAlias(d)
  ? `删除别名“${text(d.title, 60)}”？这只是去掉这个重复的路径，原来的那份文档不受影响。`
  : `撤回“${text(d.title, 60)}”？撤回后它不会再被检索到。`);

/** "重新处理" is for a conversion that failed or found no text (idp-cmi: no_text) */
export const canReprocess = (d: KbDocument) => d.ingest?.state === 'failed' || d.ingest?.error === 'no_text';

/** a conversion is under way (or queued): the list is worth reading again soon */
export const converting = (d: KbDocument) => d.ingest?.state === 'queued' || d.ingest?.state === 'running';

export interface DocTableProps {
  docs: KbDocument[];
  busy?: string | null;
  onOpen(id: string): void;
  onRevoke(d: KbDocument): void;
  onReprocess(d: KbDocument): void;
}

export function DocTable({ docs, busy, onOpen, onRevoke, onReprocess }: DocTableProps) {
  return (
    <div className="table"><table className="kb-docs">
      <thead><tr><th>标题</th><th>位置</th><th>版本</th><th>状态</th><th>转换</th><th>类别</th><th>生效日期</th><th>负责人</th><th>复核日期</th><th className="actions" /></tr></thead>
      <tbody>
        {docs.map((d) => (
          <tr key={d.documentId} className={d.status === 'revoked' ? 'closed' : ''}>
            <td><button className="link" onClick={() => onOpen(d.documentId)}>{text(d.title, 200) || '（无标题）'}</button></td>
            <td className="uri">{clip(readableUri(d.uri), 300)}</td>
            <td>{d.version ?? ''}</td>
            <td><span className={`state ${lookup(DOCUMENT_CLASS, d.status)}`}>{statusLabel(d)}</span></td>
            <td><span className={lookup(INGEST_CLASS, d.ingest?.state) || undefined}>{ingestLabel(d) || orphanNote(d)}</span></td>
            <td>{text(d.docType, 64)}</td>
            <td>{day(d.validFrom)}</td>
            <td>{text(d.owner, 128)}</td>
            <td>{day(d.reviewDue)}</td>
            <td className="actions">
              {canReprocess(d) && <button className="secondary" disabled={busy === d.documentId} onClick={() => onReprocess(d)}>重新处理</button>}
              {d.status !== 'revoked' && <button className="ghost danger" disabled={busy === d.documentId} onClick={() => onRevoke(d)}>撤回</button>}
            </td>
          </tr>
        ))}
      </tbody>
    </table></div>
  );
}
