// The block of a surface in the assistant's turn (design 2.3 step 5, ADR-0001 D47). This is all of it that the main bundle holds: the checks,
// the renderer, the components, the refresh and their stylesheet are loaded when a surface is first shown. A screen reader hears the one status line,
// not the tables; for the eye the line is there only when something is wrong (D50).
import { Suspense, lazy, useCallback, useEffect, useState } from 'react';
import type { ComponentType } from 'react';
import type { SurfaceView as View } from './api.ts';
import type { SurfaceBlockOfTurn, SurfacePatch } from './agent/events.ts';

export type SurfaceState = 'pending' | 'shown' | 'failed' | 'unloaded' | 'deleted';

/** what a surface asks of the page that shows it: the two requests about it (D53), and the way back into its block */
export interface Surfaces {
  show(runId: string): void;
  refresh(runId: string, set: Record<string, number | null>, signal: AbortSignal): Promise<View>;
  read(runId: string, signal: AbortSignal): Promise<View | null>;
  put(runId: string, patch: SurfacePatch): void;
}
export interface ViewProps { block: SurfaceBlockOfTurn; surfaces?: Surfaces; onState(state: SurfaceState, words?: string): void }

function LoadFailed({ onState }: ViewProps) {
  useEffect(() => { onState('unloaded'); }, [onState]);
  return null;
}
// A tab from before a deployment asks for a file that is gone; there is no retry in place, a reload brings the new shell.
const SurfaceView = lazy<ComponentType<ViewProps>>(() => import('./surface/render/SurfaceView.tsx').catch(() => ({ default: LoadFailed })));

const STATUS: Record<Exclude<SurfaceState, 'deleted'>, string> = { pending: '', shown: '界面已显示', failed: '这个界面无法显示', unloaded: '界面组件没能加载，请刷新页面' };

/** the place of a surface that is on its way: a row of metrics and what stands under it */
const Skeleton = ({ words }: { words: string }) => <div className="surface-skeleton" aria-busy="true"><i /><i /><i /><i /><span className="surface-sr">{words}</span></div>;

export function SurfaceBlock({ block, surfaces }: { block: SurfaceBlockOfTurn; surfaces?: Surfaces }) {
  const { event } = block;
  const [known, setKnown] = useState<{ event: unknown; state: SurfaceState; words?: string }>({ event: undefined, state: 'pending' });
  const state = known.event === event ? known.state : 'pending';
  // the first word on a snapshot stands, except that a failure replaces "shown"
  const onState = useCallback((next: SurfaceState, words?: string) => setKnown((k) => (k.event === event && k.state !== 'pending' && next !== 'failed' ? k : { event, state: next, words })), [event]);
  if (state === 'deleted') return null;
  const gone = block.restore === 'unavailable';
  const wrong = gone || state === 'failed' || state === 'unloaded';
  const status = gone ? '这个界面的数据已不可用' : (state === 'shown' && known.words) || STATUS[state];
  return (
    <div className={wrong || block.restore === 'older' ? 'surface surface-bare' : 'surface'} role="group" aria-label="界面" aria-live="off">
      <p role="status" className={wrong ? (state === 'failed' ? 'surface-notice surface-bad' : 'surface-notice surface-warn') : 'surface-sr'}>
        {wrong && <svg width={16} height={16} viewBox="0 0 16 16" aria-hidden="true"><path d="M8 1.8 14.8 14H1.2zM8 6.2v3.6M8 11.8v.4" /></svg>}{status}
      </p>
      {block.restore === 'loading' && <Skeleton words="正在读取当时的界面…" />}
      {block.restore === 'older' && <button type="button" className="secondary" onClick={() => surfaces?.show(block.runId)}>显示当时的界面</button>}
      {event && (
        <Suspense fallback={<Skeleton words="正在载入界面…" />}>
          <SurfaceView block={block} surfaces={surfaces} onState={onState} />
        </Suspense>
      )}
    </div>
  );
}
