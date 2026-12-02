import { useEffect, useMemo, useState } from 'react';
import type { Api } from './api.ts';
import { friendly, reportFailure } from './errors.ts';
import { ingestLabel, isAlias, orphanNote, statusLabel } from './KnowledgeDocs.tsx';
import { describeLocator, readLocator, sameLocator } from './locator.ts';
import { readableUri } from './knowledge.ts';
import { plainTitle } from './Sources.tsx';
import type { KbDocument, KbLocator, KbOutlineEntry, KbPassage } from './types.ts';

// The document page (ADR-0001 D35; agreement, 技术选择 3): the outline of the current version, the text of one place read as plain text, the
// original as a download and nothing else (an original is untrusted content: no PDF, HTML or SVG is rendered in the page), the aliases, and
// "report" with the place that is open. Every string from idp-cmi is shown as text; no markup is ever interpreted.

const clip = (s: string, max: number) => { const c = Array.from(s); return c.length <= max ? s : c.slice(0, max - 1).join('') + '…'; };
const text = (s: string | undefined, max: number) => clip(plainTitle(s ?? ''), max);
/** a passage as text to read: line breaks and tabs stay, every other control and bidirectional character goes, and it is cut at 200000 characters */
const body = (s: string) => clip(s.replace(/[\p{Cc}\p{Cf}\u2028\u2029]/gu, (c) => (c === '\n' || c === '\t' ? c : '')), 200000);
const labelOf = (e: KbOutlineEntry) => text(e.label, 300);

export interface KnowledgeDocumentProps {
  api: Api;
  documentId: string;
  /** the place a citation named, as one display string; the outline's entry with the same label is opened */
  where?: string;
  /** the structured place the citation names (idp-host 1.14.0 and later): the outline entry with the same locator is opened, else the locator is read directly; without it, `where` is matched to a label */
  locator?: KbLocator;
  notify(message: string, level: string): void;
  onBack(): void;
}

export function KnowledgeDocument({ api, documentId, where, locator, notify, onBack }: KnowledgeDocumentProps) {
  const [doc, setDoc] = useState<KbDocument | null>(null);
  const [outline, setOutline] = useState<KbOutlineEntry[] | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [place, setPlace] = useState<KbOutlineEntry | null>(null);
  const [passages, setPassages] = useState<KbPassage[] | null>(null);
  const [readError, setReadError] = useState<string | null>(null);
  const [reporting, setReporting] = useState(false);
  const [reportWhere, setReportWhere] = useState('');
  const [reportText, setReportText] = useState('');
  const [reportError, setReportError] = useState<string | null>(null);
  const [sending, setSending] = useState(false);
  const wanted = useMemo(() => text(where, 1000), [where]);
  // a locator that is not one is not used (the page falls back to the label, as for an older run); keyed by its content, not its identity
  const locKey = JSON.stringify(readLocator(locator) ?? null);
  const [direct, setDirect] = useState<KbLocator | null>(null);

  const read = async (entry: KbOutlineEntry) => {
    setPlace(entry);
    setDirect(null);
    setPassages(null);
    setReadError(null);
    try { setPassages(await api.readPlace(documentId, entry.locator)); } catch (e) { setReadError(friendly(e, '读取失败')); }
  };

  useEffect(() => {
    let live = true;
    (async () => {
      try {
        const d = await api.knowledgeDocument(documentId);
        if (!live) return;
        setDoc(d);
        if (isAlias(d)) { setOutline([]); return; } // an alias has no text of its own
        const o = (await api.knowledgeOutline(documentId)).filter((e) => e && typeof e.label === 'string' && readLocator(e.locator));
        if (!live) return;
        setOutline(o);
        const loc = (JSON.parse(locKey) as KbLocator | null) ?? undefined;
        const read = async (l: KbLocator) => { try { const p = await api.readPlace(documentId, l); if (live) setPassages(p); } catch (e) { if (live) setReadError(friendly(e, '读取失败')); } };
        if (loc) {
          const hit = o.find((e) => sameLocator(e.locator, loc));
          if (hit) { setPlace(hit); setPassages(null); await read(hit.locator); } else { setDirect(loc); setPassages(null); await read(loc); }
        } else if (wanted) {
          const hit = o.find((e) => labelOf(e) === wanted);
          if (hit) { setPlace(hit); setPassages(null); await read(hit.locator); }
        }
      } catch (e) {
        if (live) setError(friendly(e, '打开文档失败'));
      }
    })();
    return () => { live = false; };
  }, [api, documentId, wanted, locKey]);

  const download = async () => {
    try {
      const { blob, name } = await api.downloadOriginal(documentId);
      const url = URL.createObjectURL(blob);
      const a = document.createElement('a');
      a.href = url;
      a.download = name;
      a.click();
      setTimeout(() => URL.revokeObjectURL(url), 1000); // after the browser has taken the click: some cancel the download of a link that is already gone
    } catch (e) {
      notify(friendly(e, '下载失败'), 'error');
    }
  };
  const openReport = () => {
    setReportWhere(place ? labelOf(place) : direct ? describeLocator(direct) : wanted);
    setReportText('');
    setReportError(null);
    setReporting(true);
  };
  const send = async () => {
    if (!reportText.trim()) { setReportError('请写明哪里不对'); return; }
    setSending(true);
    setReportError(null);
    try {
      const w = reportWhere.trim();
      await api.reportKnowledge(documentId, w ? { where: w, text: reportText } : { text: reportText });
      notify('已报错，负责人会看到', 'success');
      setReporting(false);
    } catch (e) {
      setReportError(reportFailure(e));
    } finally {
      setSending(false);
    }
  };

  if (error) return <div><p className="error" role="alert">{error}</p><button className="secondary" onClick={onBack}>返回</button></div>;
  if (!doc) return <p className="muted">加载中…</p>;
  const aliases = (doc.aliases ?? []).map((a) => clip(readableUri(a), 300)).filter(Boolean);
  return (
    <div className="kb-doc">
      <div className="actions"><button className="secondary" onClick={onBack}>返回</button></div>
      <h2>{text(doc.title, 300) || '（无标题）'}</h2>
      <div className="meta">
        <span>{clip(readableUri(doc.uri), 300)}</span>
        {doc.version !== undefined && <span>版本 {doc.version}</span>}
        <span>{statusLabel(doc)}</span>
        {ingestLabel(doc) && <span>转换：{ingestLabel(doc)}</span>}
        {doc.docType && <span>类别 {text(doc.docType, 64)}</span>}
        {doc.owner && <span>负责人 {text(doc.owner, 128)}</span>}
      </div>
      <div className="actions">
        {doc.original && <button className="secondary" onClick={download}>下载原件</button>}
        <button className="secondary" onClick={openReport}>报错</button>
      </div>
      {reporting && (
        <form className="kb-report" onSubmit={(e) => { e.preventDefault(); void send(); }}>
          <label>位置<input value={reportWhere} maxLength={1000} onChange={(e) => setReportWhere(e.target.value)} /></label>
          <label>哪里不对<textarea rows={3} maxLength={2000} value={reportText} onChange={(e) => setReportText(e.target.value)} /></label>
          {reportError && <p className="error" role="alert">{reportError}</p>}
          <div className="actions">
            <button type="submit" disabled={sending}>提交报错</button>
            <button type="button" className="secondary" onClick={() => setReporting(false)}>取消</button>
          </div>
        </form>
      )}
      {doc.status === 'duplicate' && <p className="muted">这是一个别名占位：它的内容与知识库里另一份文档完全相同，只入了一份，没有自己的原件和文字。删除（撤回）它只是去掉这个别名。</p>}
      {doc.status === 'orphaned' && <p className="muted">{orphanNote(doc)}。这个别名没有自己的文字和原件；删除它不影响别的文档。</p>}
      {aliases.length > 0 && (
        <section aria-label="别名">
          <h3>别名</h3>
          <p className="muted">这些路径下的文件内容与这份文档相同，只入了一份。</p>
          <ul>{aliases.map((a, i) => <li key={i}>{a}</li>)}</ul>
        </section>
      )}
      <div className="kb-doc-body">
        <nav aria-label="大纲">
          <h3>大纲</h3>
          {outline === null && <p className="muted">加载中…</p>}
          {outline !== null && outline.length === 0 && <p className="muted">这份文档还没有可读的文字。</p>}
          <ul>
            {(outline ?? []).map((e, i) => (
              <li key={i}>
                <button className={place === e ? 'link active' : 'link'} onClick={() => void read(e)}>
                  <span>{labelOf(e)}</span>{' '}<span className="muted">{e.chunkCount} 处</span>
                </button>
              </li>
            ))}
          </ul>
        </nav>
        <section aria-label="正文">
          {direct && <p className="muted">引用的位置：{describeLocator(direct)}（大纲里没有这一项，已直接读取）</p>}
          {wanted && !place && !direct && outline !== null && <p className="muted">引用的位置：{wanted}，大纲里没有对应的一项。</p>}
          {place && <h3>当前位置：{labelOf(place)}</h3>}
          {readError && <p className="error" role="alert">{readError}</p>}
          {(place || direct) && passages === null && !readError && <p className="muted">读取中…</p>}
          {passages !== null && passages.length === 0 && <p className="muted">这一处没有文字。</p>}
          {(passages ?? []).map((p, i) => <pre key={i} className="kb-text">{body(p.text)}</pre>)}
          {!place && !direct && !wanted && <p className="muted">从左边的大纲选一处来读。</p>}
        </section>
      </div>
    </div>
  );
}
