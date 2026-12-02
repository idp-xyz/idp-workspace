import { useCallback, useEffect, useState } from 'react';
import type { Api } from './api.ts';
import { friendly } from './errors.ts';
import { readableUri } from './knowledge.ts';
import { plainTitle } from './Sources.tsx';
import type { KbReport } from './types.ts';

// The reports on citations (ADR-0001 D35; agreement, CMI 一侧 3). They live only in idp-cmi: this list is read from it when it is shown, and
// resolving one is a call to idp-cmi that decides whether the member may. The text of a report was written by a person: it is shown
// as text and nothing else, cleaned of control and bidirectional characters.

const clip = (s: string, max: number) => { const c = Array.from(s); return c.length <= max ? s : c.slice(0, max - 1).join('') + '…'; };
const when = (iso?: string) => { const d = iso ? new Date(iso) : null; return d && !Number.isNaN(d.getTime()) ? d.toLocaleString() : ''; };

export interface ReportListProps {
  reports: KbReport[];
  /** whether to offer "resolve": idp-cmi lets the owner of the document, the base's manager and an administrator, and says no to the rest */
  canResolve: boolean;
  onResolve(reportId: string, note: string): Promise<void>;
  onOpen(documentId: string, where?: string): void;
}

export function ReportList({ reports, canResolve, onResolve, onOpen }: ReportListProps) {
  const [notes, setNotes] = useState<Record<string, string>>({});
  const [busy, setBusy] = useState<string | null>(null);
  if (reports.length === 0) return <p className="muted">没有报错。</p>;
  return (
    <ul className="reports">
      {reports.map((r) => {
        const where = clip(plainTitle(r.where ?? ''), 1000);
        const resolved = r.status === 'resolved';
        return (
          <li key={r.reportId} className={resolved ? 'closed' : ''}>
            <div className="item-head">
              <strong>{clip(plainTitle(r.title), 200) || '（无标题）'}</strong>
              <span className="muted">{clip(readableUri(r.uri), 300)}</span>
              <span className={`state ${resolved ? 'done' : 'awaiting'}`}>{resolved ? '已处理' : '待处理'}</span>
            </div>
            {where && <div className="meta"><span>位置：{where}</span></div>}
            <p className="text">{clip(plainTitle(r.text), 2000)}</p>
            <div className="meta">
              <span>报告人 {clip(plainTitle(r.reportedBy ?? ''), 128) || '（已清除）'}</span>
              <span>{when(r.reportedAt)}</span>
              {resolved && <span>由 {clip(plainTitle(r.resolvedBy ?? ''), 128)} 处理 {when(r.resolvedAt)}</span>}
              {resolved && r.note && <span>处理说明：{clip(plainTitle(r.note), 2000)}</span>}
            </div>
            <div className="actions">
              <button className="secondary" onClick={() => onOpen(r.documentId, where || undefined)}>打开文档</button>
              {!resolved && canResolve && (
                <>
                  <input aria-label="处理说明" placeholder="处理说明（可不填）" maxLength={2000} value={notes[r.reportId] ?? ''} onChange={(e) => setNotes((n) => ({ ...n, [r.reportId]: e.target.value }))} />
                  <button disabled={busy === r.reportId} onClick={async () => {
                    setBusy(r.reportId);
                    try { await onResolve(r.reportId, notes[r.reportId] ?? ''); } finally { setBusy(null); }
                  }}>标为已处理</button>
                </>
              )}
            </div>
          </li>
        );
      })}
    </ul>
  );
}

export interface ReportsSectionProps {
  api: Api;
  /** what idp-cmi is asked: the inbox asks for the reports on the member's own documents, a base's page for the base's */
  query: Record<string, string>;
  title?: string;
  canResolve?: boolean;
  notify(message: string, level: string): void;
  onOpen(documentId: string, where?: string): void;
}

/** the open reports of a query, read from idp-cmi each time the section is shown; nothing is kept here */
export function ReportsSection({ api, query, title = '知识库报错', canResolve = true, notify, onOpen }: ReportsSectionProps) {
  const [reports, setReports] = useState<KbReport[] | null>(null);
  const [error, setError] = useState(false);
  const key = JSON.stringify(query);
  const load = useCallback(async () => {
    try { setReports(await api.knowledgeReports(JSON.parse(key) as Record<string, string>)); setError(false); } catch { setError(true); }
  }, [api, key]);
  useEffect(() => { void load(); }, [load]);
  const resolve = async (id: string, note: string) => {
    try {
      await api.resolveReport(id, note);
      notify('已标为已处理', 'success');
    } catch (e) {
      notify(friendly(e, '处理失败'), 'error');
    }
    await load();
  };
  return (
    <section className="kb-reports" aria-label={title}>
      <h3>{title}</h3>
      {error && <p className="muted" role="status">报错暂时无法读取，请稍后再试。</p>}
      {!error && reports === null && <p className="muted">加载中…</p>}
      {reports && !error && <ReportList reports={reports} canResolve={canResolve} onResolve={resolve} onOpen={onOpen} />}
    </section>
  );
}
