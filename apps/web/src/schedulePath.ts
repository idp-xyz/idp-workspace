// Where the scheduled tasks are in the address (ADR-0001 D129), and what the identity provider's redirect brought. This part is in the main bundle: the
// shell has to know its paths before it loads the page.
export const SCHEDULES_PATH = '/schedules';
export const CONSENT_PATH = '/schedules/callback';
const ID = /^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$/;

/** the page of the scheduled tasks, or of one of them: a path of this origin, built from a checked id */
export const schedulePath = (id?: string): string => (id && ID.test(id) ? `${SCHEDULES_PATH}/${id}` : SCHEDULES_PATH);

/** the view a path names: the scheduled tasks (and the one it points at), or null. The callback's own path without a redirect is the page too */
export function schedulesOfPath(path: string): { id?: string } | null {
  const id = /^\/schedules(?:\/([^/]*))?$/.exec(path);
  return !id ? null : !id[1] || path === CONSENT_PATH ? {} : ID.test(id[1]) ? { id: id[1] } : null;
}

/** lost: the redirect came while nobody was signed in, and the sign-in has led away from it */
export interface ConsentReturn { code: string; state: string; iss: string; error: string; lost?: boolean }
interface KV { getItem(k: string): string | null; setItem(k: string, v: string): void; removeItem(k: string): void }
const MARK = 'idp-workspace.consent-returned';

/** What a redirect to the callback page carried, as the browser received it. It is held in memory only: the code and the state are kept nowhere. What is kept,
 * for ten minutes, is that a consent came back, so that a member who had to sign in first is told that it has to be given again. */
export function readConsent(loc: { pathname: string; search: string }, store: KV, now = Date.now()): ConsentReturn | null {
  const none = { code: '', state: '', iss: '', error: '' };
  try {
    if (loc.pathname === CONSENT_PATH) {
      const q = new URLSearchParams(loc.search), get = (k: string) => q.get(k) ?? '';
      const p = { code: get('code'), state: get('state'), iss: get('iss'), error: get('error') };
      if (!p.code && !p.state && !p.error) return null;
      try { store.setItem(MARK, String(now)); } catch { /* storage unavailable */ }
      return p;
    }
    const at = Number(store.getItem(MARK) ?? NaN);
    return now >= at && now - at < 600_000 ? { ...none, lost: true } : null;
  } catch {
    return null;
  }
}
/** the consent is in hand: a reload has nothing to tell */
export function forgetConsent(store: KV): void { try { store.removeItem(MARK); } catch { /* storage unavailable */ } }
