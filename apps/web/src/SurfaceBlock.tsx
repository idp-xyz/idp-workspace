// The block of a surface in the assistant's turn (design 2.3 step 5, ADR-0001 D47). This is all of it that the main bundle holds: the checks,
// the renderer and the components are loaded when a surface is first shown. A screen reader hears the one status line, not the tables.
import { Suspense, lazy, useCallback, useEffect, useState } from 'react';
import type { Block } from './agent/events.ts';

export type SurfaceState = 'pending' | 'shown' | 'failed' | 'unloaded' | 'deleted';
type Surface = Extract<Block, { kind: 'surface' }>;

function LoadFailed({ onState }: { event: unknown; onState(state: SurfaceState): void }) {
  useEffect(() => { onState('unloaded'); }, [onState]);
  return null;
}
// A tab from before a deployment asks for a file that is gone; there is no retry in place, a reload brings the new shell.
const SurfaceView = lazy(() => import('./surface/render/SurfaceView.tsx').catch(() => ({ default: LoadFailed })));

const STATUS: Record<Exclude<SurfaceState, 'deleted'>, string> = { pending: '', shown: '界面已显示', failed: '这个界面无法显示', unloaded: '界面组件没能加载，请刷新页面' };

const serials = new WeakMap<object, number>();
let serial = 0;
/** each snapshot is drawn by its own instance, with its own processor */
const serialOf = (event: object): number => {
  if (!serials.has(event)) serials.set(event, ++serial);
  return serials.get(event)!;
};

export function SurfaceBlock({ block, onShow }: { block: Surface; onShow?(runId: string): void }) {
  const { event } = block;
  const [known, setKnown] = useState<{ event: unknown; state: SurfaceState }>({ event: undefined, state: 'pending' });
  const state = known.event === event ? known.state : 'pending';
  // the first word on a snapshot stands, except that a failure replaces "shown"
  const onState = useCallback((next: SurfaceState) => setKnown((k) => (k.event === event && k.state !== 'pending' && !(k.state === 'shown' && next === 'failed') ? k : { event, state: next })), [event]);
  if (state === 'deleted') return null;
  const status = block.restore === 'unavailable' ? '这个界面的数据已不可用' : STATUS[state];
  return (
    <div className="surface" role="group" aria-label="界面" aria-live="off">
      <p role="status" className="muted">{status}</p>
      {block.restore === 'loading' && <p className="muted">正在读取当时的界面…</p>}
      {block.restore === 'older' && <button type="button" className="secondary" onClick={() => onShow?.(block.runId)}>显示当时的界面</button>}
      {event && block.asOf && state === 'shown' && <p className="muted">{`数据截至 ${new Date(block.asOf).toLocaleString()}`}</p>}
      {event && (
        <Suspense fallback={<p className="muted">正在载入界面…</p>}>
          <SurfaceView key={serialOf(event)} event={event} onState={onState} />
        </Suspense>
      )}
    </div>
  );
}
