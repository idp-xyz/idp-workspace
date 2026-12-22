// A surface: its snapshots on the official renderer (design 2.3, ADR-0001 D45, D46), and what outlives a snapshot - what the member did on it, and the
// refresh of its data (D55, D56). A snapshot is checked first, then has a processor of its own, and every failure stays in this block. This module and what it
// imports is the lazy chunk: nothing of it is in the shell's main bundle.
import { Component, useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react';
import type { ReactNode } from 'react';
import { A2uiSurface } from '@a2ui/react';
import type { ReactComponentImplementation } from '@a2ui/react';
import type { SurfaceModel } from '@a2ui/web_core';
import { boundOf, checkSnapshot, setByMember } from '../check.ts';
import type { Checked, Result } from '../check.ts';
import { timeOf } from '../format.ts';
import { NOTHING, SharedContext, createProcessor } from './adapter.tsx';
import type { Shared, Ui } from './adapter.tsx';
import { Ask } from './components.tsx';
import './surface.css';
import type { SurfaceState, ViewProps } from '../../SurfaceBlock.tsx';
import type { SurfacePatch } from '../../agent/events.ts';

class Boundary extends Component<{ onError(): void; children: ReactNode }, { failed: boolean }> {
  state = { failed: false };
  static getDerivedStateFromError() { return { failed: true }; }
  componentDidCatch() { this.props.onError(); }
  render() { return this.state.failed ? null : this.props.children; }
}

/** runs after the effects of what stands before it, so after the renderer has subscribed and drawn */
function Drawn({ then }: { then(): void }) {
  useEffect(then, [then]);
  return null;
}

const results = new WeakMap<object, Result>();
/** the check of a snapshot, made once */
function checkedOf(event: unknown): Result {
  if (typeof event !== 'object' || event === null) return null;
  if (!results.has(event)) results.set(event, checkSnapshot(event));
  return results.get(event)!;
}
const serials = new WeakMap<object, number>();
let serial = 0;
/** each snapshot is drawn by its own instance, with its own processor */
const serialOf = (event: object): number => {
  if (!serials.has(event)) serials.set(event, ++serial);
  return serials.get(event)!;
};

type Report = (event: unknown, state: SurfaceState) => void;
/** one snapshot; onState must not change while it stands. One that takes the place of another is drawn hidden first, then shown without appearing. */
function Snapshot({ event, hidden, shared, onState }: { event: unknown; hidden: boolean; shared: Omit<Shared, 'money'>; onState: Report }) {
  const checked = useMemo(() => checkedOf(event), [event]);
  const [surface, setSurface] = useState<SurfaceModel<ReactComponentImplementation> | null>(null);
  const [failed, setFailed] = useState(false);
  const [still] = useState(hidden);
  const drawn = useRef<() => void>(() => {});
  const fail = useRef(() => { setFailed(true); onState(event, 'failed'); }).current;

  useLayoutEffect(() => {
    if (!checked) { fail(); return; }
    if (checked.kind === 'deleted') { onState(event, 'deleted'); return; }
    // what neither the boundary nor a catch reaches (an effect inside the renderer, a custom element's reaction) is reported to the window:
    // one listener, for as long as the surface is being drawn
    const listener = (e: ErrorEvent) => {
      if (!e.error) return;
      e.preventDefault(); // not into the console: an error of the renderer may name a value
      stop();
      fail();
    };
    let timer: ReturnType<typeof setTimeout> | undefined;
    const stop = () => window.removeEventListener('error', listener);
    window.addEventListener('error', listener);
    drawn.current = () => { timer = setTimeout(() => { stop(); }, 0); };
    let processor: ReturnType<typeof createProcessor> | null = null;
    try {
      processor = createProcessor();
      processor.processMessages(structuredClone(checked.operations) as never);
      const model = processor.model.surfacesMap.get(checked.surfaceId);
      if (!model) throw new Error('the processor made no surface');
      setSurface(model as SurfaceModel<ReactComponentImplementation>);
    } catch {
      fail();
    }
    return () => {
      clearTimeout(timer);
      stop();
      try { processor?.dispose(); } catch { /* it is being thrown away */ }
    };
  }, [checked, event, fail, onState]);

  const onDrawn = useRef(() => { drawn.current(); onState(event, 'shown'); }).current;
  if (failed || !surface || checked?.kind !== 'surface') return null;
  return (
    <Boundary onError={fail}>
      <SharedContext.Provider value={{ ...shared, money: checked.money }}>
        <div className={still ? 'sf-root sf-still' : 'sf-root'} hidden={hidden}><A2uiSurface surface={surface} /></div>
        <Drawn then={onDrawn} />
      </SharedContext.Provider>
    </Boundary>
  );
}

/** what the member did, held against new data: a row, a node or a path that is gone takes its state along, and a value that is the shown one waits no more */
function settle(ui: Ui, { nodes, data }: Checked): Ui {
  const ids = new Set(nodes.map((n) => n.id));
  const there = Object.values(data).some((v) => Array.isArray(v) && v.some((r) => r.id === ui.selected));
  return {
    selected: there ? ui.selected : null,
    sort: new Map([...ui.sort].filter(([id]) => ids.has(id))),
    tables: new Set([...ui.tables].filter((id) => ids.has(id))),
    pending: new Map([...ui.pending].filter(([path, v]) => typeof data[path.slice(1)] === 'number' && data[path.slice(1)] !== v)),
  };
}

/** Where the keyboard and the scrolling stand in the block, to be put back when a new snapshot has taken the place of the old one. The graph is the same, so
 * a control is found again by its place among the controls, and a row by its words. */
function placeIn(block: Element | null | undefined): () => void {
  const root = block?.querySelector('.sf-root:not([hidden])');
  if (!block || !root) return () => {};
  const areas = (r: Element) => [...r.querySelectorAll('.sf-scroll, .sf-bars')];
  const scrolled = areas(root).map((a) => [a.scrollTop, a.scrollLeft]);
  const el = document.activeElement;
  const held = el && root.contains(el) ? el : null;
  const row = held?.matches('.sf-link') ? held.textContent : null;
  // 还原 goes when it has done its work, and comes when a value was applied: it is not counted, and leaves the keyboard on its control
  const from = held?.matches('.sf-revert') ? held.closest('.sf-metric')!.querySelector('input') : held;
  const alike = (r: Element) => [...r.querySelectorAll<HTMLElement>(row === null ? 'input, button:not(.sf-link, .sf-revert), [tabindex]' : '.sf-link')].filter((e) => row === null || e.textContent === row);
  const at = from ? alike(root).indexOf(from as HTMLElement) : -1;
  return () => {
    const now = block.querySelector('.sf-root:not([hidden])');
    if (!now) return;
    areas(now).forEach((a, i) => { [a.scrollTop, a.scrollLeft] = scrolled[i] ?? [0, 0]; });
    if (at >= 0) alike(now)[at]?.focus({ preventScroll: true });
  };
}

type Trouble = 'failed' | 'closed' | 'often' | 'barred' | { node: string };
/** the workspace's own refusals (D53): the app is no longer published or installed, its action is gone, the member lost the role or is erased */
const GATES = ['APP_REVOKED', 'APP_NOT_INSTALLED', 'ACTION_NOT_FOUND', 'FORBIDDEN', 'SUBJECT_ERASED'];
const troubleOf = (e: unknown): Trouble => {
  const { status, code } = (e ?? {}) as { status?: unknown; code?: unknown };
  return code === 'surface.refresh_unavailable' || code === 'surface.source_unusable' ? 'closed' : GATES.includes(code as string) ? 'barred' : status === 429 ? 'often' : 'failed';
};
type Fresh = SurfacePatch & { event: NonNullable<SurfacePatch['event']> };

export default function SurfaceView({ block, surfaces, onState }: ViewProps) {
  const event = block.event!;
  const [ui, change] = useState<Ui>(NOTHING);
  const [drawn, setDrawn] = useState<unknown>(null);
  const [asking, setAsking] = useState<Shared['asking']>(undefined);
  const [trouble, setTrouble] = useState<Trouble | null>(null);
  /** an answer being drawn, out of sight: the shown surface goes only when the new one stands */
  const [trial, setTrial] = useState<Fresh | null>(null);
  const tried = useRef<(shown: boolean) => void>(() => {});
  const running = useRef<AbortController | null>(null);
  const putBack = useRef<(() => void) | null>(null);
  const foot = useRef<HTMLDivElement>(null);
  useEffect(() => () => running.current?.abort(), []); // the conversation is left: a late answer changes nothing

  const at = timeOf(block.asOf), words = at?.words;
  const offered = useMemo(() => boundOf(block.bound), [block.bound]);
  const live = surfaces && at ? offered : null; // idp-host refreshes a finished run only, and that is one with a time

  const report = useRef<Report>(() => {});
  report.current = (of, state) => {
    if (of !== event) { tried.current(state === 'shown'); return; }
    if (state === 'shown') setDrawn(event);
    else setDrawn(null);
    onState(state);
  };
  const onSnapshot = useCallback<Report>((of, state) => report.current(of, state), []);

  useLayoutEffect(() => {
    const checked = checkedOf(event);
    if (checked?.kind === 'surface') change((u) => settle(u, checked));
    if (putBack.current) {
      putBack.current();
      putBack.current = null;
      onState('shown', `数据已更新，截至 ${words}`); // with its time, so that each refresh is another text and is heard
    }
  }, [event, onState, words]);

  /** the answer, when it is one for this surface: the same id, the whole validation, a time */
  const read = (view: unknown): Fresh | null => {
    const { snapshot, bound, asOf } = (view ?? {}) as { snapshot?: Fresh['event']; bound?: unknown; asOf?: string };
    return snapshot && snapshot.messageId === event.messageId && checkedOf(snapshot)?.kind === 'surface' && timeOf(asOf) ? { event: snapshot, bound, asOf } : null;
  };

  const send = async (set: Record<string, number | null>, node: string | null, back = false) => {
    if (running.current || !surfaces) return;
    const ctrl = new AbortController();
    running.current = ctrl;
    const { pending } = ui;
    setAsking({ node, back });
    setTrouble(null);
    let wrong: Trouble | null = null;
    let sent = true;
    try {
      const view = await surfaces.refresh(block.runId, set, ctrl.signal).catch((e) => {
        if (e?.code !== 'superseded') throw e;
        sent = false; // a newer one was started elsewhere: what is stored is shown, if anything is yet
        return surfaces.read(block.runId, ctrl.signal).catch(() => null);
      });
      const fresh = read(view);
      if (ctrl.signal.aborted) return;
      if (fresh && !sent && fresh.asOf === block.asOf) { /* the newer one is not stored yet: this is what is shown */ } else if (fresh) {
        const stands = await new Promise<boolean>((done) => { tried.current = done; setTrial(fresh); });
        if (ctrl.signal.aborted) return;
        setTrial(null);
        if (stands) {
          putBack.current = placeIn(foot.current?.parentElement);
          setDrawn(fresh.event);
          if (sent) change((u) => ({ ...u, pending: new Map([...u.pending].filter(([p, v]) => !(p in set) || pending.get(p) !== v)) }));
          surfaces.put(block.runId, fresh);
        } else wrong = 'failed';
      } else if (sent || view) wrong = 'failed';
    } catch (e) {
      if (ctrl.signal.aborted) return;
      wrong = troubleOf(e);
      if ((e as { status?: unknown }).status === 422 && !back) {
        const checked = checkedOf(event);
        const controls = checked?.kind === 'surface' ? checked.nodes.filter((n) => Object.keys(set).includes((n.value as { '@path'?: string } | undefined)?.['@path'] ?? '') && /^(MarginSlider|DynamicForm)$/.test(n.component)) : [];
        const control = controls.find((n) => n.id === node) ?? controls[0];
        if (control) wrong = { node: control.id };
      }
    }
    running.current = null;
    setAsking(undefined);
    setTrouble(wrong);
  };

  // only what the member set on a control, never a value of the data
  const ask = (paths: string[], from: string | null) => send(Object.fromEntries(paths.flatMap((p) => (ui.pending.has(p) ? [[p, ui.pending.get(p)!]] : []))), from);

  const refused = trouble !== null && typeof trouble === 'object' ? trouble.node : null;
  const shared = {
    ui, inputs: live, ask, revert: (path: string, from: string) => send({ [path]: null }, from, true), set: setByMember(block.bound), asking, refused,
    change: (next: (u: Ui) => Ui) => { change(next); if (refused !== null && next(ui).pending !== ui.pending) setTrouble(null); }, // another value: not the refused one
  };
  const said = trouble === 'closed' ? '这个界面已不能刷新，请重新提问' : trouble === 'barred' ? '你已不能通过这个应用刷新数据' : trouble === 'often' ? '刷新得太频繁，请稍后再试' : trouble === 'failed' ? `刷新失败，显示的仍是 ${words} 的数据` : null;
  const when = drawn === event && at ? <p className="surface-asof">数据截至 <time dateTime={at.iso}>{at.words}</time></p> : null;
  return (
    <>
      {[event, ...(trial && trial.event !== event ? [trial.event] : [])].map((e) => <Snapshot key={serialOf(e)} event={e} hidden={e !== event} shared={shared} onState={onSnapshot} />)}
      {when && (live ? (
        <div ref={foot} className="sf-foot">
          {when}
          <Ask className="sf-do sf-refresh" off={asking !== undefined} mine={asking !== undefined} onClick={() => ask([], null)}>
            {asking === undefined ? <><svg className="sf-icon" width={14} height={14} viewBox="0 0 14 14" aria-hidden="true"><path d="M12 7a5 5 0 1 1-1.5-3.5L12 5M12 2v3H9" /></svg>刷新</> : '正在刷新…'}
          </Ask>
          {said && <p role="alert" className="surface-notice surface-warn"><svg width={16} height={16} viewBox="0 0 16 16" aria-hidden="true"><path d="M8 1.8 14.8 14H1.2zM8 6.2v3.6M8 11.8v.4" /></svg>{said}</p>}
        </div>
      ) : when)}
    </>
  );
}
