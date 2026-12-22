// The audit step of CI (ADR-0001 D48): `npm audit --omit=dev` fails on a high or critical advisory unless audit-allow.json lists it with a date
// that has not passed. An entry past its date fails too, reported or not: it has to be looked at again. A report that cannot be read fails.
// Usage: node apps/web/scripts/audit.mjs [--today YYYY-MM-DD]
import { spawnSync } from 'node:child_process';
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';

const SEVERE = new Set(['high', 'critical']);

/** what is wrong, one line each; [] passes */
export function judge(report, allow, today) {
  const out = [];
  for (const e of allow) {
    if (!/^\d{4}-\d{2}-\d{2}$/.test(e.until ?? '')) out.push(`allow entry ${e.id}: no date`);
    else if (today > e.until) out.push(`allow entry ${e.id} expired on ${e.until}`);
  }
  const found = report?.vulnerabilities;
  const counts = report?.metadata?.vulnerabilities;
  if (report?.error || typeof found !== 'object' || found === null || typeof counts?.high !== 'number' || typeof counts?.critical !== 'number') {
    return [...out, `the audit report cannot be read${report?.error?.summary ? `: ${report.error.summary}` : ''}`];
  }
  // the advisories are the objects in "via"; a string there names another package of this list
  const advisories = new Map();
  for (const [name, v] of Object.entries(found)) {
    for (const via of v.via ?? []) {
      if (typeof via === 'object' && SEVERE.has(via.severity)) advisories.set(String(via.url ?? via.source).split('/').pop(), `${name} (${via.severity}): ${via.title}`);
    }
  }
  if (counts.high + counts.critical > 0 && advisories.size === 0) out.push('high or critical vulnerabilities are counted and none is named');
  const listed = new Set(allow.map((e) => e.id));
  for (const [id, what] of advisories) if (!listed.has(id)) out.push(`${id} ${what}`);
  return out;
}

if (process.argv[1] === fileURLToPath(import.meta.url)) {
  const i = process.argv.indexOf('--today');
  const today = i > 0 ? process.argv[i + 1] : new Date().toISOString().slice(0, 10);
  const root = fileURLToPath(new URL('../../../', import.meta.url));
  const allow = JSON.parse(readFileSync(new URL('./audit-allow.json', import.meta.url), 'utf8'));
  // the public registry: a mirror has no advisory service
  const run = spawnSync('npm', ['audit', '--omit=dev', '--json', '--registry=https://registry.npmjs.org'], { cwd: root, encoding: 'utf8', maxBuffer: 32 << 20 });
  let report = null;
  try { report = JSON.parse(run.stdout); } catch { console.error(run.stderr); }
  const problems = judge(report, allow, today);
  for (const p of problems) console.error(`audit: ${p}`);
  if (problems.length === 0) console.log(`audit: OK on ${today} (allowed until its date: ${allow.map((e) => `${e.id} until ${e.until}`).join(', ')})`);
  process.exit(problems.length ? 1 : 0);
}
