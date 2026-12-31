// The routes of the scheduled tasks (ADR-0001 D129 to D132): apart from api.ts, because only pages that are loaded on demand call them.
import type { Api } from './api.ts';
import type { Schedule, ScheduleAdminView, ScheduleFiring, ScheduleGrant, ScheduleMember, ScheduleRule } from './types.ts';

export interface NewSchedule { app: string; action: string; name: string; input: Record<string, unknown>; rule: ScheduleRule }
export type ScheduleChange = Partial<Pick<Schedule, 'name' | 'input' | 'rule' | 'status'>>;

/** the member's own schedules of a workspace */
export function schedulesOf(api: Api, ws: string) {
  const all = `/v1/workspaces/${encodeURIComponent(ws)}/schedules`, one = (id: string) => `${all}/${encodeURIComponent(id)}`;
  return {
    list: () => api.request<{ schedules: Schedule[] }>('GET', all).then((r) => r.schedules),
    get: (id: string) => api.request<Schedule>('GET', one(id)),
    /** the key is the form's: a second try of it makes no second schedule */
    create: (body: NewSchedule, key: string) => api.request<Schedule>('POST', all, body, { 'Idempotency-Key': key }),
    change: (id: string, version: number, body: ScheduleChange) => api.request<Schedule>('PATCH', one(id), body, { 'If-Match': String(version) }),
    remove: (id: string) => api.request<null>('DELETE', one(id)),
    runNow: (id: string, key: string) => api.request<ScheduleFiring>('POST', `${one(id)}/run`, undefined, { 'Idempotency-Key': key }),
    firings: (id: string) => api.request<{ firings: ScheduleFiring[] }>('GET', `${one(id)}/firings`).then((r) => r.firings),
  };
}

/** the member's consent, for every workspace of the tenant */
export function consentOf(api: Api) {
  const path = '/v1/schedules/grant';
  return {
    read: () => api.request<ScheduleGrant>('GET', path),
    start: () => api.request<{ url: string }>('POST', path).then((r) => r.url),
    /** what the identity provider's redirect carried, exactly as the browser received it */
    finish: (p: { code: string; state: string; iss: string; error: string }) => api.request<ScheduleGrant>('POST', `${path}/finish`, { code: p.code, state: p.state, iss: p.iss, error: p.error }),
    stop: () => api.request<ScheduleGrant>('DELETE', path),
  };
}

export const allSchedules = (api: Api) => api.request<ScheduleAdminView>('GET', '/v1/admin/schedules');
export const holdMember = (api: Api, subject: string, held: boolean) => api.request<ScheduleMember>('PUT', `/v1/admin/schedules/members/${encodeURIComponent(subject)}`, { held });
