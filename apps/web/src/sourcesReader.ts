import { TRIES, backoff } from './retry.ts';

/** how long after the last cause a read is made: tool results come in bursts */
const SETTLE = 300;

/** Reads a run's sources while its answer is written (ADR-0001 D84): some time after ask(), one at a time, once more when something was asked for
 * meanwhile, and again - later each time, as many times as a run is looked for - when it failed. Nothing is written after stop() or the signal's abort;
 * an ask() after a stop() starts anew: the run went on after its sources had been told (D122). */
export function sourcesReader<T>(read: (signal: AbortSignal) => Promise<T>, write: (v: T) => void, signal: AbortSignal) {
  let own = new AbortController();
  let timer: ReturnType<typeof setTimeout> | undefined;
  let owed = false, busy = false, failures = 0;
  const go = async () => {
    const { signal: mine } = own;
    owed = false;
    busy = true;
    try {
      const v = await read(mine);
      if (mine.aborted) return;
      write(v);
      failures = 0;
    } catch {
      if (mine.aborted) return;
      owed = true; // nothing is said: the answer goes on without its marks
      failures++;
    }
    busy = false;
    if (owed && failures < TRIES) later(failures ? backoff(failures) : SETTLE);
  };
  const later = (ms: number) => { clearTimeout(timer); timer = setTimeout(go, ms); };
  const stop = () => { clearTimeout(timer); own.abort(); };
  const ask = () => {
    if (signal.aborted) return;
    if (own.signal.aborted) { own = new AbortController(); busy = false; }
    owed = true;
    failures = 0;
    if (!busy) later(SETTLE);
  };
  signal.addEventListener('abort', stop);
  return {
    ask, stop,
    /** asks again for what the failures left unread */
    resume: () => { if (owed) ask(); },
    /** the last read, at once, in place of whatever is under way or waits */
    last: () => { stop(); if (!signal.aborted) { own = new AbortController(); failures = TRIES; void go(); } },
  };
}
