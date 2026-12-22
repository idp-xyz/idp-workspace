// The copies taken from idp-eii and the versions of the renderer's dependency tree are what was reviewed (design 2.2; R16, R17).
import { createHash } from 'node:crypto';
import { execFileSync } from 'node:child_process';
import { existsSync, readFileSync, readdirSync, statSync } from 'node:fs';
import { join, relative } from 'node:path';
import { describe, expect, it } from 'vitest';

const here = import.meta.dirname;
const vendor = join(here, '../src/surface/vendor');
const eii = join(here, '../../../../idp-eii');

const source = readFileSync(join(vendor, 'SOURCE'), 'utf8').split('\n').filter((l) => l && !l.startsWith('#'));
const commit = source[0].replace(/^commit /, '');
const files = new Map(source.slice(1).map((l) => [l.slice(66), l.slice(0, 64)]));
const walk = (dir: string): string[] => readdirSync(dir).flatMap((n) => (statSync(join(dir, n)).isDirectory() ? walk(join(dir, n)) : [join(dir, n)]));
const sha = (b: Buffer) => createHash('sha256').update(b).digest('hex');

describe('the vendored copy of idp-eii', () => {
  it('holds exactly the files its SOURCE names, with their digests', () => {
    expect(commit).toMatch(/^[0-9a-f]{40}$/);
    expect(walk(vendor).map((f) => relative(vendor, f)).filter((f) => f !== 'SOURCE').sort()).toEqual([...files.keys()].sort());
    for (const [name, digest] of files) expect(`${name} ${sha(readFileSync(join(vendor, name)))}`).toBe(`${name} ${digest}`);
    expect(files.size).toBe(7);
  });

  const present = existsSync(join(eii, '.git'));
  it.skipIf(!present)(`is byte for byte what idp-eii holds at that commit${present ? '' : ' (SKIPPED: no ../idp-eii checkout here)'}`, () => {
    for (const name of files.keys()) {
      const there = execFileSync('git', ['-C', eii, 'show', `${commit}:${name}`]);
      expect(there.equals(readFileSync(join(vendor, name))), name).toBe(true);
    }
  });
});

// name, version, integrity: idp-eii/lab/renderer-trial/package-lock.json, the tree the design review looked at
const REVIEWED: [string, string, string][] = JSON.parse(readFileSync(join(here, 'surfaceTree.json'), 'utf8'));

describe('the renderer dependencies', () => {
  const lock = JSON.parse(readFileSync(join(here, '../../../package-lock.json'), 'utf8')).packages as Record<string, { version: string; integrity: string; hasInstallScript?: boolean }>;
  const web = JSON.parse(readFileSync(join(here, '../package.json'), 'utf8')) as { dependencies: Record<string, string> };

  it('are pinned to exact versions', () => {
    expect([web.dependencies['@a2ui/react'], web.dependencies['@a2ui/web_core'], web.dependencies.zod]).toEqual(['0.16.1', '0.16.1', '3.25.76']);
  });

  it('are locked as reviewed: 3 named and 20 behind them, the same versions and integrity, none with an install script', () => {
    expect(REVIEWED).toHaveLength(23);
    for (const [name, version, integrity] of REVIEWED) {
      const e = lock[name === 'entities' ? 'node_modules/markdown-it/node_modules/entities' : `node_modules/${name}`];
      expect([name, e?.version, e?.integrity, e?.hasInstallScript ?? false]).toEqual([name, version, integrity, false]);
    }
    const a2ui = Object.keys(lock).filter((k) => /node_modules\/(@a2ui\/|zod$)/.test(k)).sort();
    expect(a2ui).toEqual(['node_modules/@a2ui/markdown-it', 'node_modules/@a2ui/react', 'node_modules/@a2ui/web_core', 'node_modules/zod']);
  });
});
