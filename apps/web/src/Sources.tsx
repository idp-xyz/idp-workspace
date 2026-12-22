import { memo, useState } from 'react';
import { friendly, reportFailure } from './errors.ts';
import { readLocator } from './locator.ts';
import type { KbLocator, KnowledgeSource, RunSource } from './types.ts';

// The sources of a run (ADR-0001 D29 web, D32 knowledge and web together). A title and an address come from a web page, so nothing here
// is trusted: React renders every string as text (never as HTML or Markdown), the title is cleaned again of control
// and bidirectional characters, and an address becomes a link only when it parses and its scheme is http or https.
// The shell's CSP forbids inline script, and this adds none.

const HIDDEN = /[\p{Cc}\p{Cf}\u2028\u2029]/gu;
const HAS_HIDDEN = /[\p{Cc}\p{Cf}\u2028\u2029]/u;

// scheme, two slashes, then the first character of a host (not another slash, a backslash, a query or a fragment)
const EXPLICIT_HOST = /^https?:\/\/[^/\\?#]/i;

/** a title as plain text: no control or format (bidi) characters, whitespace collapsed */
export function plainTitle(title: string): string {
  return title.replace(HIDDEN, '').replace(/\s+/g, ' ').trim();
}

/** the address when it may be followed (http or https, a host, no user information), else null */
export function safeLink(raw: string): URL | null {
  if (raw.length > 2048 || HAS_HIDDEN.test(raw) || /\s/.test(raw) || !EXPLICIT_HOST.test(raw)) return null; // the browser's parser repairs "https:///x" and "https:\\x": the text must name its host plainly
  try {
    const u = new URL(raw);
    return (u.protocol === 'http:' || u.protocol === 'https:') && u.hostname !== '' && u.username === '' && u.password === '' ? u : null;
  } catch {
    return null;
  }
}

/** cited sources first, each group in the order of its numbers */
export function orderSources(sources: RunSource[]): RunSource[] {
  return [...sources].sort((a, b) => Number(b.cited) - Number(a.cited) || a.n - b.n);
}

// A source of either kind as one entry of the list. `n` is the thread's number (idp-host D70): knowledge and web share
// it, so a number belongs to one source; one that appears in both lists is the host's mistake and is shown as such.
export type Entry =
  | { kind: 'web'; n: number; cited: boolean; web: RunSource }
  | { kind: 'knowledge'; n: number; cited: boolean; knowledge: KnowledgeSource }
  | { kind: 'conflict'; n: number; cited: boolean };

const validN = (n: unknown): n is number => typeof n === 'number' && Number.isInteger(n) && n > 0;

/** both lists as one: cited entries first, each group by n; an n in both lists becomes one flagged `conflict` entry that carries neither source */
export function mergeSources(web: RunSource[] = [], knowledge: KnowledgeSource[] = []): { entries: Entry[]; conflicts: number[] } {
  const byN = new Map<number, Entry>();
  const conflicts = new Set<number>();
  const add = (e: Entry) => {
    const have = byN.get(e.n);
    if (!have) { byN.set(e.n, e); return; }
    conflicts.add(e.n);
    byN.set(e.n, { kind: 'conflict', n: e.n, cited: have.cited || e.cited }); // not one of the two: the page does not guess
  };
  for (const w of web) if (validN(w.n)) add({ kind: 'web', n: w.n, cited: !!w.cited, web: w });
  for (const k of knowledge) if (validN(k.n)) add({ kind: 'knowledge', n: k.n, cited: !!k.cited, knowledge: k });
  const entries = [...byN.values()].sort((a, b) => Number(b.cited) - Number(a.cited) || a.n - b.n);
  return { entries, conflicts: [...conflicts].sort((a, b) => a - b) };
}

/** text cut to at most `max` characters (code points) so that a hostile 2000-character string cannot fill the page */
function clip(s: string, max: number): string {
  const chars = Array.from(s);
  return chars.length <= max ? s : chars.slice(0, max - 1).join('') + '…';
}

const cleanNums = (nums?: number[]) => (nums ?? []).filter(validN);
const nums = (ns: number[]) => ns.map((n) => `[${n}]`).join('、');

/** what a knowledge source's "open" and "report" do: the page that shows the list decides (the shell opens the document page; a report goes to idp-cmi) */
export interface KnowledgeActions {
  /** goes to the document page at the place the source names: its structured locator when it has one (a run of idp-host 1.14.0 and later), else its `where` */
  open(documentId: string, where?: string, locator?: KbLocator): void;
  /** reports a mistake in the place; rejects with the reason when it did not go */
  report(documentId: string, where: string | undefined, text: string): Promise<void>;
}

/** a document id as idp-cmi spells one: the source's id comes from a model run's record, so it is checked before it goes into a request */
const DOC_ID = /^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$/;

export interface RunSourcesProps {
  /** web sources of the run (contract `sources`) */
  sources?: RunSource[];
  /** knowledge sources of the run (contract `knowledgeSources`) */
  knowledgeSources?: KnowledgeSource[];
  /** numbers the answer cites that no source in the thread was given: invented */
  unverified?: number[];
  /** numbers that are valid in the thread but are not in this run's lists (an earlier run's, say): to check, not invented */
  unlisted?: number[];
  /** the answer has not been compared with the sources (D84): the list says so, and not which of them the answer cites */
  provisional?: boolean;
  /** the run's id: each entry gets an anchor (id and focus target) that the answer's citation marks point to (D34); without it the list has no anchors */
  anchor?: string;
  /** "open" and "report" for the knowledge sources; without it the list has neither */
  knowledge?: KnowledgeActions;
}

/**
 * The citations of a run's answer: one list of knowledge and web sources by the thread's number, and two notices
 * for numbers the lists do not explain. No dependency on the conversation layer; every string is untrusted text. Drawn again only when a property changes (D85).
 */
export const RunSources = memo(function RunSources({ sources, knowledgeSources, unverified, unlisted, provisional, anchor, knowledge }: RunSourcesProps) {
  const bad = cleanNums(unverified);
  const check = cleanNums(unlisted);
  const { entries } = mergeSources(sources, knowledgeSources);
  if (entries.length === 0 && bad.length === 0 && check.length === 0) return null;
  return (
    <section className="sources" aria-label="来源">
      {bad.length > 0 && (
        <p className="notice warn" role="note">
          回答引用了 {nums(bad)}，{bad.length > 1 ? '它们不在' : '它不在'}这次运行的来源里：请先核对，再据此行事。
        </p>
      )}
      {check.length > 0 && (
        <p className="notice mild" role="note">
          回答引用了 {nums(check)}：{check.length > 1 ? '这些' : '这个'}编号在这个对话里确实给过（例如上一次运行），但不在这次运行的来源列表里。不是编造的，请核对它指向的来源。
        </p>
      )}
      {bad.length > 0 && check.length > 0 && (
        <p className="src-legend">两种提示的区别：没有任何来源的编号，对话里从来没有谁给过，是编造的；请核对的编号对话里给过，只是不在这次运行的列表里，不是编造，但要核对它指向哪一个来源。</p>
      )}
      {entries.length > 0 && (
        <details open={!provisional && entries.length <= 5}>{/* one that grows would fold itself at the sixth source */}
          <summary>来源（{entries.length}）{provisional && '· 尚未核对'}</summary>
          <ol>
            {entries.map((e) => (
              <li key={e.n} id={anchor ? entryId(anchor, e.n) : undefined} tabIndex={anchor ? -1 : undefined} data-kind={e.kind} className={e.kind === 'conflict' ? 'conflict' : provisional ? undefined : e.cited ? 'cited' : 'uncited'}>
                {e.kind === 'web' && <WebSource s={e.web} state={!provisional} />}
                {e.kind === 'knowledge' && <KnowledgeEntry k={e.knowledge} state={!provisional} actions={knowledge} />}
                {e.kind === 'conflict' && (
                  <>
                    <span className="src-n"><Bracketed n={e.n} /></span>{' '}
                    <span className="state warn">编号冲突</span>{' '}
                    <span className="src-title">网页来源与知识库来源都用了这个编号，无法确定它指向哪一个：请不要依据它行事。</span>
                  </>
                )}
              </li>
            ))}
          </ol>
        </details>
      )}
    </section>
  );
});

/** a source's number: its brackets are in the text, for whoever copies or hears it, and not drawn (D60) */
export const Bracketed = ({ n }: { n: number }) => <><span className="cite-bracket">[</span>{n}<span className="cite-bracket">]</span></>;

function CitedState({ cited }: { cited: boolean }) {
  return <span className={`state ${cited ? 'done' : ''}`}>{cited ? '回答引用了它' : '回答没有引用'}</span>;
}

function WebSource({ s, state }: { s: RunSource; state: boolean }) {
  const link = safeLink(s.url);
  const read = s.fetchedAt ? new Date(s.fetchedAt) : null;
  return (
    <>
      <span className="src-n"><Bracketed n={s.n} /></span>{' '}
      <span className="src-kind web" aria-label="网页来源">网页</span>{' '}
      <span className="src-title">{clip(plainTitle(s.title), 300) || '（无标题）'}</span>{' '}
      <span className="src-host">{link ? link.hostname : '（地址不可打开）'}</span>{' '}
      {state && <CitedState cited={!!s.cited} />}{' '}
      <span className="src-read">{read && !Number.isNaN(read.getTime()) ? `读取于 ${read.toLocaleString()}` : '只搜索到，没有读取'}</span>
      <div className="src-url">
        {link
          ? <a href={link.href} target="_blank" rel="noopener noreferrer" title={link.href}>{link.href}</a>
          : <span title="这个地址不是 http 或 https，不提供链接">{clip(plainTitle(s.url), 300)}</span>}
      </div>
    </>
  );
}

// A knowledge source has no link: "open" is the shell's own page of the document (D35), at the place the source names; "report" says what is wrong there.
function KnowledgeEntry({ k, state, actions }: { k: KnowledgeSource; state: boolean; actions?: KnowledgeActions }) {
  const where = clip(plainTitle(k.where ?? ''), 1000);
  const source = clip(plainTitle(k.source ?? ''), 64);
  return (
    <>
      <span className="src-n"><Bracketed n={k.n} /></span>{' '}
      <span className="src-kind knowledge" aria-label="知识库来源">知识库</span>{' '}
      <span className="src-title">{clip(plainTitle(k.title), 300) || '（无标题）'}</span>{' '}
      {state && <CitedState cited={!!k.cited} />}
      <div className="src-where">
        <span className="src-label">位置：</span>{where ? <span>{where}</span> : <span className="src-host">（文档内位置未标明）</span>}
        {source && <>{' '}<span className="src-label">来源：</span><span className="src-source">{source}</span></>}
      </div>
      {actions && typeof k.documentId === 'string' && DOC_ID.test(k.documentId) && <KnowledgeActionsRow documentId={k.documentId} where={where} locator={readLocator(k.locator)} actions={actions} />}
    </>
  );
}

function KnowledgeActionsRow({ documentId, where, locator, actions }: { documentId: string; where: string; locator?: KbLocator; actions: KnowledgeActions }) {
  const [form, setForm] = useState(false);
  const [place, setPlace] = useState(where);
  const [text, setText] = useState('');
  const [busy, setBusy] = useState(false);
  const [problem, setProblem] = useState<string | null>(null);
  const [sent, setSent] = useState(false);
  const send = async () => {
    if (!text.trim()) { setProblem('请写明哪里不对'); return; }
    setBusy(true);
    setProblem(null);
    try {
      await actions.report(documentId, place.trim() || undefined, text);
      setSent(true);
      setForm(false);
      setText('');
    } catch (e) {
      setProblem(reportFailure(e));
    } finally {
      setBusy(false);
    }
  };
  return (
    <div className="src-actions">
      <button type="button" className="secondary" onClick={() => (locator ? actions.open(documentId, where || undefined, locator) : actions.open(documentId, where || undefined))}>打开</button>{' '}
      <button type="button" className="secondary" onClick={() => { setPlace(where); setSent(false); setForm(true); }}>报错</button>
      {sent && <span className="state done"> 已报错，负责人会看到</span>}
      {form && (
        <form className="kb-report" onSubmit={(e) => { e.preventDefault(); void send(); }}>
          <label>位置<input value={place} maxLength={1000} onChange={(e) => setPlace(e.target.value)} /></label>
          <label>哪里不对<textarea rows={3} maxLength={2000} value={text} onChange={(e) => setText(e.target.value)} /></label>
          {problem && <p className="error" role="alert">{problem}</p>}
          <div className="actions">
            <button type="submit" disabled={busy}>提交报错</button>
            <button type="button" className="secondary" onClick={() => setForm(false)}>取消</button>
          </div>
        </form>
      )}
    </div>
  );
}

// ---- the marks in the answer (D34) ----

/** the id of a run's entry for number n: the run id as the host wrote it, made safe for an id and for a fragment */
export function entryId(runId: string, n: number): string {
  return `src-${runId.replace(/[^\w-]/g, '_')}-${n}`;
}

/** what the marks of one run's answer need: its entries by number and the two lists of numbers the lists do not explain */
export interface CiteInfo { runId: string; byN: Map<number, Entry>; unverified: Set<number>; unlisted: Set<number>; provisional?: boolean }

/** null when the run has nothing to say about citations: then a [n] in its answer is not a citation (the host did no check) */
export function citeInfo(runId: string, p: RunSourcesProps): CiteInfo | null {
  const { entries } = mergeSources(p.sources, p.knowledgeSources);
  const unverified = new Set(cleanNums(p.unverified));
  const unlisted = new Set(cleanNums(p.unlisted));
  if (entries.length === 0 && unverified.size === 0 && unlisted.size === 0) return null;
  return { runId, byN: new Map(entries.map((e) => [e.n, e])), unverified, unlisted, provisional: p.provisional };
}

export type MarkStatus = 'listed' | 'conflict' | 'unlisted' | 'unverified';

/** how one number in an answer reads: null when it is no citation (a number of more than three digits that no list holds is a year or a count, as the host reads it) */
export function citeMark(c: CiteInfo, n: number, glued: boolean): { status: MarkStatus; label: string } | null {
  const e = c.byN.get(n);
  if (e) {
    if (e.kind === 'conflict') return { status: 'conflict', label: `[${n}] 编号冲突：网页来源与知识库来源都用了它，请不要依据它行事` };
    const title = clip(plainTitle(e.kind === 'web' ? e.web.title : e.knowledge.title), 80) || (e.kind === 'web' ? '网页来源' : '知识库来源');
    return { status: 'listed', label: `[${n}] ${title}` };
  }
  if (glued || c.provisional) return null; // array[3]: a citation only when the run's own lists hold that number; before the check the same goes for every number (D84)
  if (c.unlisted.has(n)) return { status: 'unlisted', label: `[${n}] 请核对：这个编号在对话里给过，但不在这次运行的来源列表里` };
  if (c.unverified.has(n) || String(n).length <= 3) return { status: 'unverified', label: `[${n}] 没有任何来源：请先核对，不要据此行事` };
  return null;
}

/** takes the member to an entry: opens the list when it is folded, scrolls to the entry and focuses it */
export function focusEntry(id: string): void {
  const el = document.getElementById(id);
  if (!el) return;
  const folded = el.closest('details');
  if (folded && !folded.open) folded.open = true;
  el.scrollIntoView?.({ block: 'nearest' });
  el.focus();
}
