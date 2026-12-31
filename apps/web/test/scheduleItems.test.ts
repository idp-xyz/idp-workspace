// What the inbox says about scheduled tasks (ADR-0001 D131, D133). The sentences are read out of the service's own files, so that none is without its words.
import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import { describe, expect, it } from 'vitest';
import { SENTENCES, itemWords } from '../src/scheduleItems.ts';

const repo = (p: string) => readFileSync(join(process.cwd(), '../..', p), 'utf8');
const go = repo('internal/workspace/schedules.go');
const sentences = [...go.slice(go.indexOf('var scheduleSentences')).matchAll(/^\t\w+:\s+"((?:[^"\\]|\\.)*)",$/gm)].map((m) => m[1]);
const grants = repo('adapters/store/postgres/schedule_grants.go');
const titles = [...grants.matchAll(/grantNotice\(ctx, tx, [^"]*"([^"]+)"/g)].map((m) => m[1]);

describe('the words of the items about scheduled tasks', () => {
  it('there is one for every sentence of the service, and none besides', () => {
    expect(sentences.length).toBe(go.slice(go.indexOf('var scheduleSentences')).match(/^\t(Paused|Firing)\w+:/gm)!.length);
    expect(sentences.length).toBeGreaterThan(15);
    expect(Object.keys(SENTENCES).sort()).toEqual([...sentences].sort());
    for (const s of sentences) expect(itemWords({ title: 'T', summary: s }).text).not.toMatch(/[A-Za-z]/);
    expect(new Set(Object.values(SENTENCES)).size).toBe(sentences.length);
  });
  it('the titles of the consent\'s items', () => {
    expect(titles.length).toBe(3);
    for (const t of titles) expect(itemWords({ title: t }).title).toMatch(/^定时任务/);
  });
  it('the reminder has its day, as the service wrote it', () => {
    const [, before, after] = /"(Your consent[^"]*)"\+g\.ExpiresAt\.UTC\(\)\.Format\("2006-01-02"\)\+"([^"]*)"/.exec(grants)!;
    expect(itemWords({ title: titles[2], summary: `${before}2027-03-05${after}` })).toEqual({ title: '定时任务的授权快到期了', text: '你对定时任务的授权到 2027年3月5日（UTC）为止。重新同意，任务就不会中断。', outcome: undefined });
  });
  it('a task\'s own title keeps its name and its time, without the ending', () => {
    for (const end of ['not run', 'paused']) {
      expect(repo('adapters/store/postgres/schedules.go')).toContain(`" — ${end}"`);
      expect(itemWords({ title: `晨报 · 12月31日 08:00 — ${end}`, summary: sentences[0] }).title).toBe('晨报 · 12月31日 08:00');
    }
  });
  it('how the service closes its own items', () => {
    const outcomes = [...new Set([...`${grants}${repo('adapters/store/postgres/schedules.go')}`.matchAll(/closeNotices\([^\n]*, "(\w+)", now\)|Outcome: "(\w+)", By: RunProducer/g)].map((m) => m[1] ?? m[2]))];
    expect(outcomes.sort()).toEqual(['deleted', 'renewed', 'stopped', 'succeeded', 'superseded']);
    for (const outcome of outcomes) expect(itemWords({ title: 'T', resolution: { outcome, by: 'idp-workspace', at: '' } }).outcome, outcome).not.toMatch(/[A-Za-z]/);
  });
  it('a sentence that is not known stays as it came', () => {
    expect(itemWords({ title: 'Something new', summary: 'constructor', resolution: { outcome: 'toString', by: 'x', at: '' } })).toEqual({ title: 'Something new', text: 'constructor', outcome: 'toString' });
  });
});
