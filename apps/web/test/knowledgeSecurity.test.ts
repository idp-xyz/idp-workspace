import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import { describe, expect, it } from 'vitest';

// The knowledge pages show text from idp-cmi and from the member's disk (D35): file names, paths, titles, reports, the outline and the
// text of a place are all untrusted. These pages never turn a string into markup, never show an original, never load from another origin,
// and add no inline script (the shell's CSP, internal/api/web.go, says script-src 'self' and default-src 'self'; this keeps the code inside it).
// the pages of the knowledge code, and the shared files they went into (the citation list, the inbox, the shell): no markup from a string, no other origin
const FILES = ['src/knowledge.ts', 'src/locator.ts', 'src/KnowledgeUpload.tsx', 'src/KnowledgeDocs.tsx', 'src/KnowledgeDocument.tsx', 'src/KnowledgeReports.tsx', 'src/KnowledgeAdmin.tsx', 'src/MyKnowledge.tsx'];
const SHARED = ['src/Sources.tsx', 'src/Inbox.tsx', 'src/App.tsx'];
const NEVER = ['dangerouslySetInnerHTML', 'innerHTML', 'outerHTML', 'insertAdjacentHTML', 'document.write', 'eval(', 'new Function', '<iframe', '<embed', '<object', '<script', 'srcDoc', 'srcdoc', 'javascript:'];
const read = (f: string) => readFileSync(join(process.cwd(), f), 'utf8'); // the tests run from apps/web

describe('the knowledge pages\' code', () => {
  it('does not make markup out of a string, run one as code, or show an original', () => {
    for (const f of FILES) {
      const src = read(f);
      for (const bad of ['dangerouslySetInnerHTML', 'innerHTML', 'outerHTML', 'insertAdjacentHTML', 'document.write', 'eval(', 'new Function', '<iframe', '<embed', '<object', '<script', 'srcDoc', 'srcdoc', 'javascript:']) {
        expect(src, `${f} has ${bad}`).not.toContain(bad);
      }
    }
  });

  it('names no other origin (no address to load from, no request but through the workspace)', () => {
    for (const f of FILES) {
      const src = read(f);
      expect(src, f).not.toMatch(/https?:\/\//);
      expect(src, f).not.toMatch(/\bfetch\(|XMLHttpRequest|WebSocket|EventSource|importScripts/);
    }
  });

  it('the shell\'s routes for knowledge are the workspace\'s own, and a download is a request, never a link to idp-cmi', () => {
    const api = read('src/api.ts');
    const paths = [...api.matchAll(/['`](\/v1\/knowledge[^'`]*)['`]/g)].map((m) => m[1]);
    expect(paths.length).toBeGreaterThan(10);
    expect(api).not.toMatch(/\/api\/v1\/knowledge/); // the administrators' API of idp-cmi is not reached from the page
  });

  it('the citation list, the inbox and the shell make no markup out of a string, run none as code, and load nothing from another origin', () => {
    for (const f of SHARED) {
      const src = read(f);
      for (const bad of NEVER) expect(src, `${f} has ${bad}`).not.toContain(bad);
      expect(src, f).not.toMatch(/XMLHttpRequest|WebSocket|importScripts/);
      expect(src, f).not.toMatch(/\bfetch\(/); // every request goes through the Api client
      // an address in these files is only ever tested, never loaded: no src or href is built from a literal address
      expect(src, f).not.toMatch(/(?:src|href)=["'{`]\s*["'`]?https?:/);
    }
  });
});
