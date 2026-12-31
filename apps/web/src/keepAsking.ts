// Asks again while something goes on (ADR-0001 D133): after `first` milliseconds, then after 3 s and ever less often, up to every 20 s. Nothing is asked while
// the page is hidden; one that is seen again asks at once. The caller stops it when nothing goes on any more.
export const SOON = 3_000;
export const LATEST = 20_000;

export function keepAsking(ask: () => Promise<unknown>, first = SOON): () => void {
  let timer: ReturnType<typeof setTimeout> | undefined, wait = SOON, on = true, busy = false;
  const plan = (ms: number) => { clearTimeout(timer); if (on && !document.hidden) timer = setTimeout(turn, ms); };
  const turn = async () => {
    if (busy) return;
    clearTimeout(timer);
    busy = true;
    try { await ask(); } catch { /* the next one may do better */ } finally { busy = false; }
    plan(wait);
    wait = Math.min(LATEST, wait * 1.5);
  };
  const seen = () => { if (document.hidden) clearTimeout(timer); else { wait = SOON; void turn(); } };
  document.addEventListener('visibilitychange', seen);
  plan(first);
  return () => { on = false; clearTimeout(timer); document.removeEventListener('visibilitychange', seen); };
}
