// One snapshot on the official renderer (design 2.3, ADR-0001 D45, D46): checked first, then one processor for it, and every failure stays in
// this block. This module and what it imports is the lazy chunk: nothing of it is in the shell's main bundle.
import { Component, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react';
import type { ReactNode } from 'react';
import { A2uiSurface } from '@a2ui/react';
import type { ReactComponentImplementation } from '@a2ui/react';
import type { SurfaceModel } from '@a2ui/web_core';
import { checkSnapshot } from '../check.ts';
import { SharedContext, createProcessor } from './adapter.tsx';
import './surface.css';
import type { SurfaceState } from '../../SurfaceBlock.tsx';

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

export default function SurfaceView({ event, onState }: { event: unknown; onState(state: SurfaceState): void }) {
  const checked = useMemo(() => checkSnapshot(event), [event]);
  const [surface, setSurface] = useState<SurfaceModel<ReactComponentImplementation> | null>(null);
  const [failed, setFailed] = useState(false);
  const [selected, select] = useState<string | null>(null);
  const drawn = useRef<() => void>(() => {});
  const fail = useRef(() => { setFailed(true); onState('failed'); }).current;

  useLayoutEffect(() => {
    if (!checked) { fail(); return; }
    if (checked.kind === 'deleted') { onState('deleted'); return; }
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
  }, [checked, fail, onState]);

  const onDrawn = useRef(() => { drawn.current(); onState('shown'); }).current;
  if (failed || !surface || checked?.kind !== 'surface') return null;
  return (
    <Boundary onError={fail}>
      <SharedContext.Provider value={{ money: checked.money, selected, select }}>
        <div className="sf-root"><A2uiSurface surface={surface} /></div>
        <Drawn then={onDrawn} />
      </SharedContext.Provider>
    </Boundary>
  );
}
