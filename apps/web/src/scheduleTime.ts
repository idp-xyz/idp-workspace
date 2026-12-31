// When a scheduled task is due, computed in the browser for the form's preview (ADR-0001 D130), and how a moment is written. The rule is that of
// internal/workspace/schedulerule.go: the calendar is counted in UTC, where every day has 24 hours, and only a moment of it is put into the zone; a time
// the clocks skip is due when they have skipped it, one they show twice only the first time. The service decides; this only says so beforehand.
import type { ScheduleRule } from './types.ts';

const HOUR = 3_600_000, DAY = 24 * HOUR;
/** a name the service takes: "Area/City" or UTC */
const ZONE = /^(UTC|[A-Z][A-Za-z]*(\/[A-Za-z0-9_+-]+){1,2})$/;
export const MOST_TIMES = 4;
export const LEAST_GAP = 60;

const clocks = new Map<string, Intl.DateTimeFormat>();
function clockOf(tz: string): Intl.DateTimeFormat {
  let c = clocks.get(tz);
  if (!c) clocks.set(tz, c = new Intl.DateTimeFormat('en-US', { timeZone: tz, hourCycle: 'h23', calendar: 'gregory', numberingSystem: 'latn', year: 'numeric', month: 'numeric', day: 'numeric', hour: 'numeric', minute: 'numeric', second: 'numeric' }));
  return c;
}

export function isZone(tz: string): boolean {
  try { return ZONE.test(tz) && clockOf(tz) !== undefined; } catch { return false; }
}
/** the browser's own zone; UTC when it has none the service would take */
export function hereZone(): string {
  const tz = Intl.DateTimeFormat().resolvedOptions().timeZone;
  return isZone(tz) ? tz : 'UTC';
}
/** the zones a member can choose from: those the browser knows, the ones first that are asked for */
export const zoneList = (...first: string[]): string[] => [...new Set([...first, 'UTC', ...Intl.supportedValuesOf('timeZone')])].filter((tz) => ZONE.test(tz));
/** two names may stand for one zone, as Asia/Calcutta and Asia/Kolkata do */
const canonical = (tz: string): string => { try { return clockOf(tz).resolvedOptions().timeZone; } catch { return tz; } };
export const isHere = (tz: string): boolean => canonical(tz) === canonical(hereZone());

/** what the clocks of a zone show at a moment, written as if it were UTC */
function wallAt(ms: number, tz: string): number {
  const p: Record<string, number> = {};
  for (const { type, value } of clockOf(tz).formatToParts(ms)) p[type] = Number(value);
  return Date.UTC(p.year, p.month - 1, p.day, p.hour, p.minute, p.second);
}
const offsetAt = (ms: number, tz: string): number => wallAt(ms, tz) - Math.floor(ms / 1000) * 1000;

/** the first moment after `from` and not after `to` at which the zone's offset is another; null when it stays */
function changeIn(from: number, to: number, tz: string): number | null {
  const was = offsetAt(from, tz);
  for (let low = from; low < to;) {
    let high = Math.min(low + HOUR, to);
    if (offsetAt(high, tz) === was) { low = high; continue; }
    while (high - low > 1000) { const mid = Math.floor((low + high) / 2000) * 1000; if (mid <= low) break; if (offsetAt(mid, tz) === was) low = mid; else high = mid; }
    return high;
  }
  return null;
}

/** the first moment at which the clocks of a zone show a time or a later one */
function inZone(wall: number, tz: string): number {
  for (let from = wall - 2 * DAY; ;) {
    const at = wall - offsetAt(from, tz);
    if (at < from) return from;
    const change = changeIn(from, at, tz);
    if (change === null) return at;
    from = change;
  }
}

const minutes = (at: string): number => Number(at.slice(0, 2)) * 60 + Number(at.slice(3));
function isOn(rule: ScheduleRule, day: Date): boolean {
  if (rule.monthDay === undefined) return rule.days?.includes((day.getUTCDay() + 6) % 7 + 1) ?? false;
  return rule.monthDay === 'last' ? new Date(day.getTime() + DAY).getUTCDate() === 1 : day.getUTCDate() === rule.monthDay;
}

/** the first time a rule is due strictly after a moment; null for a rule that is not one */
export function nextTime(rule: ScheduleRule, after: number): number | null {
  if (ruleProblem(rule)) return null;
  const today = Math.floor(wallAt(after, rule.tz) / DAY) * DAY;
  for (let n = -1; n <= 63; n++) { // the day before too: when a whole day is left out, its times fall on the start of the next one
    const day = today + n * DAY;
    if (!isOn(rule, new Date(day))) continue;
    for (const at of [...rule.at].sort()) {
      const due = inZone(day + minutes(at) * 60_000, rule.tz);
      if (due > after) return due;
    }
  }
  return null;
}

/** what the service would refuse of a rule, in words, and which part of the form it is about; null when it is fine */
export function ruleProblem(rule: ScheduleRule): { part: 'days' | 'at' | 'tz'; text: string } | null {
  if (rule.monthDay === undefined && !rule.days?.length) return { part: 'days', text: '至少选一天' };
  if (rule.days?.some((d) => !Number.isInteger(d) || d < 1 || d > 7) || (rule.monthDay !== undefined && rule.monthDay !== 'last' && !(Number.isInteger(rule.monthDay) && rule.monthDay >= 1 && rule.monthDay <= 28))) return { part: 'days', text: '这一天选不了' };
  if (rule.at.length < 1 || rule.at.length > MOST_TIMES || rule.at.some((at) => !/^([01][0-9]|2[0-3]):[0-5][0-9]$/.test(at))) return { part: 'at', text: '每个时刻都要填完整' };
  const sorted = [...rule.at].sort();
  if (sorted.some((at, i) => i > 0 && minutes(at) - minutes(sorted[i - 1]) < LEAST_GAP)) return { part: 'at', text: `两个时刻至少隔 ${LEAST_GAP} 分钟` };
  return isZone(rule.tz) ? null : { part: 'tz', text: '这个时区用不了，请换一个' };
}

// ---- how a moment is written ----

const WEEK = ['日', '一', '二', '三', '四', '五', '六'];
const two = (n: number): string => String(n).padStart(2, '0');
const timeOf = (wall: Date): string => `${two(wall.getUTCHours())}:${two(wall.getUTCMinutes())}`;
const dayOf = (wall: Date, year: boolean): string => `${year ? `${wall.getUTCFullYear()}年` : ''}${wall.getUTCMonth() + 1}月${wall.getUTCDate()}日`;

/** a moment on the clocks of a zone: "1月4日 周一 08:00", with the year when it is not this one, and what the browser's clocks show then when that is another time */
export function momentWords(iso: string, tz: string = hereZone(), now: number = Date.now()): string {
  const ms = Date.parse(iso), here = hereZone();
  if (!Number.isFinite(ms)) return '';
  const zone = isZone(tz) ? tz : here;
  const wall = new Date(wallAt(ms, zone)), mine = new Date(wallAt(ms, here));
  const year = wall.getUTCFullYear() !== new Date(wallAt(now, zone)).getUTCFullYear();
  const text = `${dayOf(wall, year)} 周${WEEK[wall.getUTCDay()]} ${timeOf(wall)}`;
  if (wall.getTime() === mine.getTime()) return text;
  return `${text}（你这里 ${wall.getUTCDate() === mine.getUTCDate() ? '' : `${dayOf(mine, false)} `}${timeOf(mine)}）`;
}

/** a day on the browser's calendar, with its year */
export function dateWords(iso: string): string {
  const ms = Date.parse(iso);
  return Number.isFinite(ms) ? dayOf(new Date(wallAt(ms, hereZone())), true) : '';
}

/** what a zone is called: "中欧时间"; the name itself when the browser knows no better */
export function zoneWords(tz: string): string {
  if (tz === 'UTC') return '世界标准时间';
  try { return new Intl.DateTimeFormat('zh-CN', { timeZone: tz, timeZoneName: 'longGeneric' }).formatToParts().find((p) => p.type === 'timeZoneName')?.value ?? tz; } catch { return tz; }
}
