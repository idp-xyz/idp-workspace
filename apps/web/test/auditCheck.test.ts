// The audit step of CI (design 2.2, R16): high and critical fail, except a listed advisory until its date; an expired entry fails.
import { describe, expect, it } from 'vitest';
import { judge } from '../scripts/audit.mjs';

const via = (id: string, severity: string) => ({ source: 1, name: 'zod', severity, url: `https://github.com/advisories/${id}`, title: 't' });
const report = (...v: unknown[]) => ({ auditReportVersion: 2, vulnerabilities: { zod: { severity: 'high', via: v }, '@a2ui/web_core': { severity: 'high', via: ['zod'] } }, metadata: { vulnerabilities: { high: 2, critical: 0 } } });
const allow = [{ id: 'GHSA-mrhx-c7xc-m3w5', until: '2027-01-19', why: 'w' }];

describe('the audit check', () => {
  it('passes the listed advisory up to and on its date', () => {
    expect(judge(report(via('GHSA-mrhx-c7xc-m3w5', 'high')), allow, '2026-12-22')).toEqual([]);
    expect(judge(report(via('GHSA-mrhx-c7xc-m3w5', 'high')), allow, '2027-01-19')).toEqual([]);
  });
  it('fails once the entry has expired, whether or not the advisory is still reported', () => {
    expect(judge(report(via('GHSA-mrhx-c7xc-m3w5', 'high')), allow, '2027-01-20')).not.toEqual([]);
    expect(judge({ auditReportVersion: 2, vulnerabilities: {}, metadata: { vulnerabilities: { high: 0, critical: 0 } } }, allow, '2027-01-20')).not.toEqual([]);
  });
  it('fails any other high or critical advisory, and lets lower ones pass', () => {
    expect(judge(report(via('GHSA-mrhx-c7xc-m3w5', 'high'), via('GHSA-aaaa-bbbb-cccc', 'critical')), allow, '2026-12-22')).toHaveLength(1);
    expect(judge(report(via('GHSA-mrhx-c7xc-m3w5', 'high'), via('GHSA-aaaa-bbbb-cccc', 'moderate')), allow, '2026-12-22')).toEqual([]);
  });
  it('fails a report it cannot read: an error, no list, or counts without an advisory', () => {
    for (const bad of [{ error: { code: 'ENOAUDIT' } }, {}, null, { auditReportVersion: 2, vulnerabilities: {}, metadata: { vulnerabilities: { high: 1, critical: 0 } } }]) {
      expect(judge(bad as never, allow, '2026-12-22')).not.toEqual([]);
    }
  });
});
