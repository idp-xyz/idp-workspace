// The addresses of the scheduled tasks and the identity provider's redirect (ADR-0001 D129, D133).
import { describe, expect, it } from 'vitest';
import { forgetConsent, readConsent, schedulePath, schedulesOfPath } from '../src/schedulePath.ts';

const ID = '6071a2b3-0000-4000-8000-000000000009';
const kv = () => { const m = new Map<string, string>(); return { m, getItem: (k: string) => m.get(k) ?? null, setItem: (k: string, v: string) => void m.set(k, v), removeItem: (k: string) => void m.delete(k) }; };

describe('the paths', () => {
  it('are built from a checked id only', () => {
    expect(schedulePath()).toBe('/schedules');
    expect(schedulePath(ID)).toBe(`/schedules/${ID}`);
    for (const bad of ['callback', '../admin', `${ID}/x`, '//evil.example', ID.toUpperCase()]) expect(schedulePath(bad), bad).toBe('/schedules');
  });
  it('name the page, one task, or nothing', () => {
    expect([schedulesOfPath('/schedules'), schedulesOfPath('/schedules/'), schedulesOfPath('/schedules/callback')]).toEqual([{}, {}, {}]);
    expect(schedulesOfPath(`/schedules/${ID}`)).toEqual({ id: ID });
    for (const p of ['/', '/schedulesx', '/schedules/x', `/schedules/${ID}/firings`, '/connections']) expect(schedulesOfPath(p), p).toBeNull();
  });
});

describe('the redirect', () => {
  it('is read as it came, and neither the code nor the state is kept', () => {
    const s = kv();
    expect(readConsent({ pathname: '/schedules/callback', search: '?code=C%2F1%2B&state=S%20T&iss=https%3A%2F%2Fidp.example&session_state=x' }, s, 1000)).toEqual({ code: 'C/1+', state: 'S T', iss: 'https://idp.example', error: '' });
    expect([...s.m.entries()]).toEqual([['idp-workspace.consent-returned', '1000']]);
  });
  it('is none on the callback\'s path without parameters, which a reload leaves', () => {
    const s = kv();
    expect(readConsent({ pathname: '/schedules/callback', search: '' }, s)).toBeNull();
    expect(readConsent({ pathname: '/schedules/callback', search: '?session_state=x' }, s)).toBeNull();
    expect(s.m.size).toBe(0);
  });
  it('that a sign-in led away from is told as lost, for ten minutes', () => {
    const s = kv();
    readConsent({ pathname: '/schedules/callback', search: '?code=C&state=S' }, s, 1000);
    expect(readConsent({ pathname: '/callback', search: '?code=other' }, s, 2000)).toEqual({ code: '', state: '', iss: '', error: '', lost: true });
    expect(readConsent({ pathname: '/', search: '' }, s, 1000 + 600_000)).toBeNull();
    expect(readConsent({ pathname: '/', search: '' }, s, 500)).toBeNull();
    forgetConsent(s);
    expect(readConsent({ pathname: '/', search: '' }, s, 2000)).toBeNull();
  });
  it('survives storage that is broken', () => {
    const broken = { getItem: () => { throw new Error('x'); }, setItem: () => { throw new Error('x'); }, removeItem: () => { throw new Error('x'); } };
    expect(readConsent({ pathname: '/schedules/callback', search: '?code=C&state=S' }, broken)?.code).toBe('C');
    expect(readConsent({ pathname: '/', search: '' }, broken)).toBeNull();
    expect(() => forgetConsent(broken)).not.toThrow();
  });
});
