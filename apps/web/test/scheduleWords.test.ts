// The words of the scheduled tasks (ADR-0001 D133): every code of the contract has its own, and a code nobody knows is never shown.
import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { ApiError } from '../src/api.ts';
import { FIRING_WHY, PAUSED_DO, PAUSED_WHY, consentError, firingState, firingWords, goesOn, pausedWords, ruleWords, scheduleError, waitsForConsent } from '../src/scheduleWords.ts';
import type { Schedule, ScheduleFiring, ScheduleRule } from '../src/types.ts';

const repo = (p: string) => readFileSync(join(process.cwd(), '../..', p), 'utf8');
const defs = (JSON.parse(repo('api/contracts/schema.json')) as { $defs: Record<string, { properties: Record<string, { enum: string[] }> }> }).$defs;
const LATIN = /[A-Za-z_]{3,}/; // no word of the interface has letters like these

beforeEach(() => vi.stubEnv('TZ', 'Asia/Shanghai'));
afterEach(() => vi.unstubAllEnvs());

describe('a rule in words', () => {
  const words = (r: Partial<ScheduleRule>) => ruleWords({ at: ['08:00'], tz: 'Asia/Shanghai', ...r });
  it('names the days, or the day of the month, and the times in order', () => {
    expect(words({ days: [1, 3, 5] })).toBe('每周一、三、五 08:00');
    expect(words({ days: [7, 6] })).toBe('每周六、日 08:00');
    expect(words({ days: [1, 2, 3, 4, 5] })).toBe('每周一到周五 08:00');
    expect(words({ days: [7, 1, 2, 3, 4, 5, 6] })).toBe('每天 08:00');
    expect(words({ monthDay: 'last', at: ['18:00'] })).toBe('每月最后一天 18:00');
    expect(words({ monthDay: 15, at: ['18:00', '08:30'] })).toBe('每月 15 日 08:30、18:00');
  });
  it('names the zone only when it is not the browser\'s', () => {
    expect(words({ days: [1], tz: 'Europe/Berlin' })).toBe('每周一 08:00（中欧时间）');
    vi.stubEnv('TZ', 'Europe/Berlin');
    expect(words({ days: [1], tz: 'Europe/Berlin' })).toBe('每周一 08:00');
  });
});

describe('the codes of the contract', () => {
  it('why a schedule is paused, and what to do', () => {
    const codes = defs.Schedule.properties.pausedCode.enum;
    expect(codes.length).toBeGreaterThan(8);
    expect(Object.keys(PAUSED_WHY).sort()).toEqual([...codes].sort());
    expect(Object.keys(PAUSED_DO).sort()).toEqual([...codes].sort());
    for (const pausedCode of codes) expect(pausedWords({ status: 'paused', pausedCode })).not.toMatch(LATIN);
    expect(new Set(codes.map((pausedCode) => pausedWords({ status: 'paused', pausedCode }))).size).toBe(codes.length);
    expect(pausedWords({ status: 'paused' })).toBe('你暂停了它。要它继续，点“恢复”。');
    expect(pausedWords({ status: 'active' })).toBe('');
  });
  it('those a new consent ends are the service\'s', () => {
    const go = /ScheduleResumedByGrant = \[\]string\{([^}]*)\}/.exec(repo('internal/workspace/schedules.go'))![1].split(', ');
    const value = (name: string) => new RegExp(`${name}\\s+= "(\\w+)"`).exec(repo('internal/workspace/schedules.go'))![1];
    expect(defs.Schedule.properties.pausedCode.enum.filter(waitsForConsent).sort()).toEqual(go.map(value).sort());
  });
  it('how a firing stands', () => {
    const { status, code } = defs.ScheduleFiring.properties;
    expect(Object.keys(FIRING_WHY).sort()).toEqual([...code.enum].sort());
    for (const s of status.enum) {
      expect(firingState({ status: s } as ScheduleFiring)).not.toMatchObject({ word: '状态不明' });
      expect(firingState({ status: s } as ScheduleFiring).tone, s).toMatch(/^state \w+$/);
      for (const c of code.enum) expect(firingWords({ status: s, code: c } as ScheduleFiring)).not.toMatch(LATIN);
    }
    expect(status.enum.filter((s) => goesOn({ status: s } as ScheduleFiring))).toEqual(['due', 'starting', 'running']);
    expect(firingWords({ status: 'done' })).toBe('已完成');
    expect(firingWords({ status: 'done', code: 'cancelled' })).toBe('已取消');
    expect(firingWords({ status: 'skipped', code: 'still_running' })).toBe('没有运行：上一次还没有结束');
    expect(firingWords({ status: 'failed', code: 'run_failed' })).toBe('失败：运行出错');
  });
  it('a code that is not known, or a property of every object, gets a neutral sentence', () => {
    for (const bad of ['brand_new', 'constructor', '__proto__', 'toString']) {
      expect(pausedWords({ status: 'paused', pausedCode: bad } as Schedule)).toBe('它被暂停了。点“恢复”试试；还不行，请联系管理员。');
      expect(firingWords({ status: 'failed', code: bad })).toBe('失败');
      expect(firingWords({ status: bad } as unknown as ScheduleFiring)).toBe('状态不明');
    }
  });
});

describe('a refusal in words', () => {
  const say = (code: string, message = 'x', status = 409) => scheduleError(new ApiError(status, code, message), '保存失败');
  it('has a sentence for every code of the routes, without the code', () => {
    for (const code of ['SCHEDULE_LIMIT', 'SCHEDULES_HELD', 'SCHEDULE_NO_GRANT', 'SCHEDULE_RUNNING', 'SUBJECT_ERASED', 'NOT_SCHEDULABLE', 'ACTION_NOT_FOUND', 'APP_NOT_INSTALLED', 'APP_REVOKED', 'FORBIDDEN', 'NOT_FOUND', 'CONFLICT', 'INVALID']) {
      const words = say(code, 'the English of the service');
      expect(words, code).toMatch(/^保存失败：/);
      expect(words, code).not.toMatch(LATIN);
      expect(words, code).not.toContain('没有成功，请稍后再试');
    }
  });
  it('tells the three limits apart by the service\'s own sentences', () => {
    const go = repo('adapters/store/postgres/schedules.go');
    const said = [...go.matchAll(/fail\("SCHEDULE_LIMIT", "([^"]+)"/g)].map((m) => m[1].replace('%d', '10'));
    expect(said.map((m) => say('SCHEDULE_LIMIT', m))).toEqual([
      '保存失败：启用中的任务已经到上限，请先暂停或删除一个', '保存失败：你的任务太多了（连暂停的也算），请先删除一个', '保存失败：最近 24 小时的运行次数已经用完，请稍后再试']);
  });
  it('is neutral for what it does not know, and for no answer at all', () => {
    expect(say('BRAND_NEW', 'https://internal.example/x')).toBe('保存失败：没有成功，请稍后再试；还不行，请联系管理员');
    expect(say('BRAND_NEW', 'x', 503)).toBe('保存失败：服务暂时不可用，请稍后再试');
    expect(scheduleError(new TypeError('Failed to fetch'), '保存失败')).toBe('保存失败：没有连上服务器，请再试一次');
  });
  it('a consent: every code of the service, and no other word of it', () => {
    const codes = [...repo('internal/schedule/grants.go').matchAll(/= "(SCHEDULE_GRANT_\w+)"/g)].map((m) => m[1]);
    expect(codes).toHaveLength(6);
    const words = codes.map((c) => consentError(new ApiError(400, c, 'https://idp.example/?code=SECRET')));
    for (const w of words) expect(w).not.toMatch(LATIN);
    expect(new Set(words).size).toBe(6);
    expect(consentError(new ApiError(400, 'BRAND_NEW', 'code=SECRET'))).toBe('这次同意没有完成。');
    expect(consentError(new Error('code=SECRET'))).toBe('没有连上服务器，不知道这次同意有没有完成。');
  });
});
