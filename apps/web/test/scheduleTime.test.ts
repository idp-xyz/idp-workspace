// The rule of a scheduled task as the browser counts it (ADR-0001 D130, D133). The cases are those of internal/workspace/schedulerule_test.go, read from there: the
// preview in the form and the service must name the same moment, on the days the clocks change too.
import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { dateWords, hereZone, isHere, isZone, momentWords, nextTime, ruleProblem, zoneWords } from '../src/scheduleTime.ts';
import type { ScheduleRule } from '../src/types.ts';

const go = readFileSync(join(process.cwd(), '../../internal/workspace/schedulerule_test.go'), 'utf8');
const EVERY = '"days":[1,2,3,4,5,6,7]';
const cases = [...go.matchAll(/^\t\t\{"((?:[^"\\]|\\.)*)", (`.*?`(?: \+ every \+ `.*?`)?), "([^"]+)", \[\]string\{([^}]*)\}\},$/gm)]
  .map(([, name, rule, after, want]) => ({ name, rule: JSON.parse(rule.replace('` + every + `', EVERY).replaceAll('`', '')) as ScheduleRule, after, want: [...want.matchAll(/"([^"]+)"/g)].map((m) => m[1]) }));

const here = (tz: string) => { vi.stubEnv('TZ', tz); expect(hereZone()).toBe(tz); };
afterEach(() => vi.unstubAllEnvs());

describe('the next time of a rule', () => {
  it('reads the cases of the service', () => {
    expect(cases.length).toBeGreaterThanOrEqual(20);
    expect(cases.length).toBe(go.slice(go.indexOf('func TestWhenAScheduleIsDue'), go.indexOf('t.Run(c.name')).match(/\[\]string\{"/g)!.length);
  });
  for (const c of cases) it(c.name, () => {
    let at = Date.parse(c.after);
    const got = c.want.map(() => new Date(at = nextTime(c.rule, at)!).toISOString().replace('.000Z', 'Z'));
    expect(got).toEqual(c.want);
  });
  it('does not depend on the browser\'s own zone', () => {
    const rule: ScheduleRule = { days: [1], at: ['08:00'], tz: 'Europe/Berlin' };
    for (const tz of ['Asia/Shanghai', 'America/New_York', 'Pacific/Kiritimati', 'UTC']) {
      here(tz);
      expect(new Date(nextTime(rule, Date.parse('2026-12-31T03:00:00Z'))!).toISOString(), tz).toBe('2027-01-04T07:00:00.000Z');
      vi.unstubAllEnvs();
    }
  });
  it('is none for a rule the service would refuse', () => {
    expect(nextTime({ at: ['08:00'], tz: 'UTC' }, 0)).toBeNull();
    expect(nextTime({ days: [1], at: ['08:00'], tz: 'Mars/Olympus' }, 0)).toBeNull();
  });
});

describe('what the service would refuse of a rule', () => {
  const rule = (r: Partial<ScheduleRule>): ScheduleRule => ({ days: [1], at: ['08:00'], tz: 'Asia/Shanghai', ...r });
  it('takes what it takes', () => {
    for (const r of [rule({}), rule({ at: ['00:00', '23:59'] }), rule({ at: ['09:00', '08:00', '10:00', '11:00'] }), rule({ days: undefined, monthDay: 28 }), rule({ days: undefined, monthDay: 'last' }), rule({ tz: 'UTC' })]) expect(ruleProblem(r)).toBeNull();
  });
  it('names the part that is wrong', () => {
    expect(ruleProblem(rule({ days: [] }))).toEqual({ part: 'days', text: '至少选一天' });
    for (const days of [[0], [8], [1.5]]) expect(ruleProblem(rule({ days }))?.part).toBe('days');
    for (const monthDay of [0, 29, 1.5]) expect(ruleProblem(rule({ days: undefined, monthDay }))?.part).toBe('days');
    for (const at of [[], [''], ['8:00'], ['24:00'], ['08:60'], ['00:00', '02:00', '04:00', '06:00', '08:00']]) expect(ruleProblem(rule({ at })), String(at)).toEqual({ part: 'at', text: '每个时刻都要填完整' });
    for (const at of [['08:00', '08:59'], ['08:00', '08:00'], ['12:00', '08:00', '12:30']]) expect(ruleProblem(rule({ at })), String(at)).toEqual({ part: 'at', text: '两个时刻至少隔 60 分钟' });
    expect(ruleProblem(rule({ at: ['08:00', '09:00'] }))).toBeNull(); // exactly 60
    for (const tz of ['', 'GMT', 'CET', 'Local', '+08:00', 'Mars/Olympus', '../etc/passwd']) expect(ruleProblem(rule({ tz }))?.part, tz).toBe('tz');
  });
});

describe('the zone', () => {
  it('is one the service takes, UTC when the browser has none', () => {
    expect(isZone('Europe/Berlin') && isZone('America/Argentina/Buenos_Aires') && isZone('UTC')).toBe(true);
    vi.spyOn(Intl.DateTimeFormat.prototype, 'resolvedOptions').mockReturnValueOnce({ timeZone: 'Etc/Unknown' } as Intl.ResolvedDateTimeFormatOptions);
    expect(hereZone()).toBe('UTC');
    vi.restoreAllMocks();
  });
  it('is the browser\'s under its other name too', () => {
    here('Asia/Shanghai');
    expect(isHere('Asia/Shanghai')).toBe(true);
    expect(isHere('Asia/Chongqing')).toBe(true);
    expect(isHere('Asia/Singapore')).toBe(false); // the same clocks today, another zone
  });
  it('has a name in words', () => {
    expect(zoneWords('Europe/Berlin')).toBe('中欧时间');
    expect(zoneWords('UTC')).toBe('世界标准时间');
    expect(zoneWords('Mars/Olympus')).toBe('Mars/Olympus');
  });
});

describe('a moment in words', () => {
  const NOW = Date.parse('2026-12-31T03:00:00Z');
  it('is the zone\'s, with what the browser\'s clocks show when that is another time', () => {
    here('Asia/Shanghai');
    expect(momentWords('2026-12-31T10:00:00Z', 'Asia/Shanghai', NOW)).toBe('12月31日 周四 18:00');
    expect(momentWords('2026-12-31T10:00:00Z', 'Asia/Singapore', NOW)).toBe('12月31日 周四 18:00'); // the same clocks: nothing to add
    expect(momentWords('2027-01-04T07:00:00Z', 'Europe/Berlin', NOW)).toBe('2027年1月4日 周一 08:00（你这里 15:00）');
    expect(momentWords('2027-01-04T18:00:00Z', 'Europe/Berlin', NOW)).toBe('2027年1月4日 周一 19:00（你这里 1月5日 02:00）');
  });
  it('is right on both sides of midnight, and of the year', () => {
    here('Asia/Shanghai');
    expect(momentWords('2026-12-31T15:59:59Z', undefined, NOW)).toBe('12月31日 周四 23:59');
    expect(momentWords('2026-12-31T16:00:00Z', undefined, NOW)).toBe('2027年1月1日 周五 00:00'); // never 24:00
    expect(momentWords('2026-12-31T16:00:00Z', undefined, Date.parse('2026-12-31T16:00:00Z'))).toBe('1月1日 周五 00:00');
    expect(dateWords('2027-03-31T15:59:59Z')).toBe('2027年3月31日');
    expect(dateWords('2027-03-31T16:00:00Z')).toBe('2027年4月1日');
  });
  it('a value that is no time is nothing', () => expect([momentWords('soon'), dateWords('')]).toEqual(['', '']));
});
