// What a framed app may ask of the member's attention (ADR-0001 D70): three notifications in ten seconds; one confirmation at a time, and none for ten
// seconds after the member refused one. The shell keeps one of these for its whole life, by app name: a frame that is loaded again, another theme, a new
// list of apps or leaving the page does not start the count again.
const WINDOW_MS = 10_000;
const NOTIFICATIONS = 3;

export interface AppLimits {
  /** takes one notification of the app, or says that it has had its share */
  notify(app: string): boolean;
  /** asks the member through ask; undefined: not asked, for the app is being asked about already or was just refused */
  confirm(app: string, ask: () => Promise<boolean>): Promise<boolean | undefined>;
}

export function appLimits(now = () => performance.now()): AppLimits {
  const told = new Map<string, number[]>();
  const asking = new Set<string>();
  const refused = new Map<string, number>();
  const recent = (at: number) => now() - at < WINDOW_MS;
  return {
    notify(app) {
      const last = (told.get(app) ?? []).filter(recent);
      const ok = last.length < NOTIFICATIONS;
      told.set(app, ok ? [...last, now()] : last);
      return ok;
    },
    async confirm(app, ask) {
      if (asking.has(app) || recent(refused.get(app) ?? -Infinity)) return undefined;
      asking.add(app);
      try {
        const yes = await ask();
        if (!yes) refused.set(app, now());
        return yes;
      } finally {
        // window.confirm stops the page: what the app sent meanwhile arrives right after it, and is refused as well
        setTimeout(() => asking.delete(app), 0);
      }
    },
  };
}

interface Told { source?: string }
/** the notices on the page with one more: two of an app and four in all at most; an app's makes room for the shell's own, never the other way */
export function withToast<T extends Told>(shown: T[], next: T): T[] {
  const list = [...shown, next];
  const drop = (i: number) => list.splice(Math.max(i, 0), 1);
  if (next.source && list.filter((t) => t.source === next.source).length > 2) drop(list.findIndex((t) => t.source === next.source));
  if (list.length > 4) drop(list.findIndex((t) => t.source));
  return list;
}
