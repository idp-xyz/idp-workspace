import { useEffect, useState } from 'react';

/** how long the member still has for what the agent waits for: the seconds (null when no end was told) and the clock that shows them. Both cards count with it (D126) */
export function useLeft(expiresAt: string | undefined): { left: number | null; clock: string } {
  const [now, setNow] = useState(Date.now());
  useEffect(() => { const t = setInterval(() => setNow(Date.now()), 1000); return () => clearInterval(t); }, []);
  const left = expiresAt ? Math.max(0, Math.floor((new Date(expiresAt).getTime() - now) / 1000)) : null;
  return { left, clock: left === null ? '' : `${String(Math.floor(left / 60)).padStart(2, '0')}:${String(left % 60).padStart(2, '0')}` };
}
