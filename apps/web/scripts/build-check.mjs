// The build check (ADR-0001 D47, design 2.2 and attack R6): the shell is built with vite's manifest and
//   - the entry chunk and everything it imports statically holds nothing of the renderer (@a2ui, lit, zod, the vendored copy, the render code);
//   - the renderer is in a chunk that is imported dynamically;
//   - the main JavaScript has grown by at most 3 kB (gzip -9) since size-baseline.json;
//   - the vendored files that are for tests only are in no file of the build.
// Usage: node apps/web/scripts/build-check.mjs
import { build } from 'vite';
import { gzipSync } from 'node:zlib';
import { mkdtempSync, readFileSync, readdirSync, rmSync, statSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join, relative } from 'node:path';
import { fileURLToPath } from 'node:url';

const root = fileURLToPath(new URL('..', import.meta.url));
const ALLOWED_GROWTH = 3 * 1024;
const RENDERER = /node_modules\/(@a2ui|lit|lit-html|lit-element|@lit|@lit-labs|zod|zod-to-json-schema)\/|\/src\/surface\//;
const TEST_ONLY = /\/src\/surface\/vendor\/(conformance|contract)\//;
// words that stand in the test-only files, in case one is inlined by a way the module list does not show
const TEST_TEXT = ['Shared component-tree conformance vectors', 'Golden cases of package contract'];

const out = mkdtempSync(join(tmpdir(), 'idp-web-build-'));
const chunks = [];
const problems = [];
try {
  await build({
    root, configFile: join(root, 'vite.config.ts'), logLevel: 'error',
    build: { outDir: out, emptyOutDir: true, manifest: true },
    plugins: [{ name: 'record-chunks', generateBundle(_, bundle) { for (const c of Object.values(bundle)) if (c.type === 'chunk') chunks.push(c); } }],
  });
  const manifest = JSON.parse(readFileSync(join(out, '.vite/manifest.json'), 'utf8'));
  const entries = Object.keys(manifest).filter((k) => manifest[k].isEntry);
  if (entries.length !== 1) problems.push(`expected one entry, found ${entries.length}`);
  const start = new Set();
  const visit = (k) => {
    if (start.has(manifest[k].file)) return;
    start.add(manifest[k].file);
    for (const i of manifest[k].imports ?? []) visit(i);
  };
  entries.forEach(visit);

  const modules = (c) => Object.keys(c.modules).map((m) => m.replaceAll('\\', '/'));
  const size = (file) => { const b = readFileSync(join(out, file)); return { raw: b.length, gzip: gzipSync(b, { level: 9 }).length }; };
  let main = { raw: 0, gzip: 0 };
  for (const file of start) {
    const s = size(file);
    main = { raw: main.raw + s.raw, gzip: main.gzip + s.gzip };
    const c = chunks.find((x) => x.fileName === file);
    if (!c) problems.push(`no module list for ${file}`);
    else for (const m of modules(c)) if (RENDERER.test(m)) problems.push(`the main bundle holds ${relative(root, m)}`);
  }
  const lazy = chunks.filter((c) => !start.has(c.fileName));
  const view = lazy.find((c) => modules(c).some((m) => m.endsWith('/src/surface/render/SurfaceView.tsx')));
  if (!view || !view.isDynamicEntry) problems.push('the renderer is not a chunk of its own, imported dynamically');
  for (const c of chunks) for (const m of modules(c)) if (TEST_ONLY.test(m)) problems.push(`${c.fileName} holds the test file ${relative(root, m)}`);
  const files = (d) => readdirSync(d).flatMap((n) => (statSync(join(d, n)).isDirectory() ? files(join(d, n)) : [join(d, n)]));
  for (const f of files(out)) {
    const body = readFileSync(f, 'utf8');
    for (const t of TEST_TEXT) if (body.includes(t)) problems.push(`${relative(out, f)} holds text of a test file`);
  }

  const { mainGzip } = JSON.parse(readFileSync(join(root, 'scripts/size-baseline.json'), 'utf8'));
  console.log(`main: ${main.raw} bytes, ${main.gzip} gzip (baseline ${mainGzip}, ${main.gzip - mainGzip >= 0 ? '+' : ''}${main.gzip - mainGzip}; allowed +${ALLOWED_GROWTH})`);
  if (main.gzip > mainGzip + ALLOWED_GROWTH) problems.push('the main bundle has grown beyond the baseline plus 3 kB');
  for (const c of lazy) {
    const s = size(c.fileName);
    console.log(`lazy: ${c.fileName} ${s.raw} bytes, ${s.gzip} gzip`);
    // what is inside, by package, before minification
    const by = new Map();
    for (const [m, info] of Object.entries(c.modules)) {
      const p = m.includes('node_modules/') ? m.split('node_modules/').pop().split('/').slice(0, m.split('node_modules/').pop().startsWith('@') ? 2 : 1).join('/') : relative(root, m).split('/').slice(0, 3).join('/');
      by.set(p, (by.get(p) ?? 0) + info.renderedLength);
    }
    for (const [p, n] of [...by].sort((a, b) => b[1] - a[1]).slice(0, 10)) console.log(`        ${String(n).padStart(7)} ${p}`);
  }
} finally {
  rmSync(out, { recursive: true, force: true });
}
for (const p of [...new Set(problems)].slice(0, 40)) console.error(`build check: ${p}`);
if (problems.length) process.exit(1);
console.log('build check: OK');
