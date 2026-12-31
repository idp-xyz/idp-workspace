// A stand-in for the routes of the scheduled tasks (contract 1.11.0), for the tests of their pages: it keeps what it is told, checks the version as the
// service does, and records every request. `answer` puts another answer in the place of the next one of a route.
import { Api } from '../src/api.ts';
import type { ActionContract, InstalledApp, Schedule, ScheduleAdminView, ScheduleFiring, ScheduleGrant } from '../src/types.ts';

export const NOW = Date.parse('2026-12-31T03:00:00Z'); // a Thursday, 11:00 in Shanghai
export const ID = (n: number) => `6071a2b3-0000-4000-8000-${String(n).padStart(12, '0')}`;
export const ACTIVE: ScheduleGrant = { state: 'active', grantedAt: '2026-12-20T00:00:00Z', expiresAt: '2027-03-20T00:00:00Z', held: false };

export const action = (a: Partial<ActionContract> = {}): ActionContract => ({ name: 'order.review', title: '订单晨报', target: { kind: 'host.run', agent: 'a' }, schedulable: true,
  input: { type: 'object', required: ['message'], properties: { message: { type: 'string', title: '要做的事', maxLength: 200 } }, additionalProperties: false }, ...a });
export const app = (actions: ActionContract[] = [action()], name = 'orders', title = '订单台'): InstalledApp => ({ installation: { installationId: 'x', app: name, version: '1.0.0' }, digest: 'd',
  manifest: { name, version: '1.0.0', title, publisher: 'p', capabilities: [], actions } });
export const firing = (f: Partial<ScheduleFiring> = {}): ScheduleFiring => ({ firingId: ID(900), scheduleId: ID(1), dueAt: '2026-12-31T00:00:00Z', origin: 'time', status: 'done', runId: 'run-1', threadId: 'thr-1',
  startedAt: '2026-12-31T00:00:01Z', endedAt: '2026-12-31T00:01:00Z', ...f });
export const schedule = (s: Partial<Schedule> = {}): Schedule => ({ scheduleId: ID(1), workspaceId: 'w1', app: 'orders', action: 'order.review', name: '晨报', input: { message: '看看昨天的订单' },
  rule: { days: [1, 3, 5], at: ['08:00'], tz: 'Asia/Shanghai' }, status: 'active', nextDue: '2027-01-01T00:00:00Z', failures: 0, version: 3, createdAt: '2026-12-01T00:00:00Z', updatedAt: '2026-12-01T00:00:00Z', ...s });

export interface Call { method: string; path: string; headers: Record<string, string>; body?: unknown }
export const refusal = (status: number, code: string, message = 'the English of the service') => new Response(JSON.stringify({ error: { code, message } }), { status });
export const json = (v: unknown, status = 200) => new Response(status === 204 ? null : JSON.stringify(v), { status });

export function service(init: { grant?: ScheduleGrant; schedules?: Schedule[]; firings?: ScheduleFiring[]; apps?: InstalledApp[]; roles?: string[]; me?: object; admin?: ScheduleAdminView; inbox?: object[] } = {}) {
  const state = { grant: init.grant ?? ACTIVE, schedules: init.schedules ?? [schedule()], firings: init.firings ?? [firing()] };
  const calls: Call[] = [];
  let made = 49;
  const next = new Map<string, ((c: Call) => Response | Promise<Response>)[]>();
  const store = new Map<string, string>([['idp-workspace.token', 'tok']]);
  const own = '/v1/workspaces/ops/schedules';
  const route = (c: Call): Response | Promise<Response> => {
    const [path] = c.path.split('?'), at = `${c.method} ${path}`;
    if (path === '/shell-config.json') return json({ devMode: true, version: 't' });
    if (path === '/v1/me') return json({ subject: 'zoe', tenant: 't', roles: [], schedules: true, ...init.me });
    if (path === '/v1/workspaces') return json({ workspaces: [{ workspaceId: 'w1', name: 'ops', displayName: 'Ops' }] });
    if (path === '/v1/workspaces/ops') return json({ workspace: { workspaceId: 'w1', name: 'ops', displayName: 'Ops' }, roles: init.roles ?? [], member: true });
    if (path.endsWith('/apps')) return json({ apps: init.apps ?? [app()] });
    if (path.endsWith('/inbox')) return json({ items: init.inbox ?? [] });
    if (path.endsWith('/conversations')) return json({ conversations: [] });
    if (at === 'GET /v1/schedules/grant') return json(state.grant);
    if (at === 'POST /v1/schedules/grant') return json({ url: 'https://login.example/auth?scope=openid+offline_access' });
    if (at === 'POST /v1/schedules/grant/finish') return json(state.grant = ACTIVE);
    if (at === 'DELETE /v1/schedules/grant') {
      state.schedules = state.schedules.map((s) => (s.status === 'active' ? { ...s, status: 'paused', pausedCode: 'no_grant', nextDue: undefined, version: s.version + 1 } : s));
      return json(state.grant = { state: 'revoking', held: false });
    }
    if (at === 'GET /v1/admin/schedules') return json(init.admin ?? { members: [], schedules: [] });
    const held = /^PUT \/v1\/admin\/schedules\/members\/(.+)$/.exec(at)?.[1];
    if (held) { const m = init.admin!.members.find((x) => x.subject === decodeURIComponent(held))!; m.held = (c.body as { held: boolean }).held; return json(m); }
    if (at === `GET ${own}`) return json({ schedules: state.schedules });
    if (at === `POST ${own}`) {
      const one = schedule({ ...(c.body as object), scheduleId: ID(++made), version: 1, last: undefined, ...(state.grant.state === 'active' ? {} : { status: 'paused', pausedCode: 'no_grant', nextDue: undefined }) });
      state.schedules = [one, ...state.schedules];
      return json(one, 201);
    }
    const [, id, more] = new RegExp(`^${own}/([^/]+)(/\\w+)?$`).exec(path) ?? [];
    const s = state.schedules.find((x) => x.scheduleId === id);
    if (id && !s) return refusal(404, 'NOT_FOUND');
    if (s && more === '/firings') return json({ firings: state.firings });
    if (s && more === '/run') { const f = firing({ firingId: ID(901), scheduleId: s.scheduleId, dueAt: new Date(NOW).toISOString(), origin: 'manual', status: 'due', runId: undefined, threadId: undefined }); s.last = f; return json(f, 201); }
    if (s && c.method === 'GET') return json(s);
    if (s && c.method === 'DELETE') { state.schedules = state.schedules.filter((x) => x !== s); return json(null, 204); }
    if (s && c.method === 'PATCH') {
      if (c.headers['If-Match'] !== String(s.version)) return refusal(409, 'CONFLICT');
      const b = c.body as Partial<Schedule>, waits = b.status === 'active' && state.grant.state !== 'active';
      Object.assign(s, b, { version: s.version + 1 }, b.status === 'active' ? { status: waits ? 'paused' : 'active', pausedCode: waits ? 'no_grant' : undefined, nextDue: waits ? undefined : '2027-01-01T00:00:00Z' } : b.status === 'paused' ? { pausedCode: undefined, nextDue: undefined } : {});
      return json(s);
    }
    return new Promise<Response>(() => {}); // the inbox's stream stays open
  };
  const api = new Api(((path: string, r: RequestInit = {}) => {
    const c: Call = { method: r.method ?? 'GET', path, headers: { ...(r.headers as Record<string, string>) }, ...(r.body ? { body: JSON.parse(r.body as string) as unknown } : {}) };
    calls.push(c);
    return Promise.resolve().then(() => (next.get(`${c.method} ${path.split('?')[0]}`)?.shift() ?? route)(c));
  }) as unknown as typeof fetch, { getItem: (k) => store.get(k) ?? null, setItem: (k, v) => void store.set(k, v), removeItem: (k) => void store.delete(k) });
  return {
    api, state, calls, store,
    /** the next answers of a route, in their order; an Error is no answer at all */
    answer: (route: string, ...with_: (Response | Error | ((c: Call) => Response | Promise<Response>))[]) => { next.set(route, [...(next.get(route) ?? []), ...with_.map((a) => (typeof a === 'function' ? a : () => { if (a instanceof Error) throw a; return a; }))]); },
    /** the requests of a route */
    of: (method: string, path: string) => calls.filter((c) => c.method === method && c.path === path),
  };
}
export const OWN = '/v1/workspaces/ops/schedules';
export const GRANT = '/v1/schedules/grant';
export const offline = () => new TypeError('Failed to fetch');
