// The reading layer of the conversation (ADR-0001 D58-D63): the structure the stylesheet hangs on, the rules of the stylesheet that carry the layout,
// and the rules a new look must not break - a class is one of those written in the code, no element has a style, every string stays visible text.
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';
import { Conversations } from '../src/Conversations.tsx';
import { Markdown } from '../src/agent/markdown.tsx';
import { RunSources, citeInfo } from '../src/Sources.tsx';
import type { Api } from '../src/api.ts';
import type { AGUIEvent } from '../src/agent/events.ts';
import type { InstalledApp } from '../src/types.ts';
import { snapshot } from './surfaceFixtures.ts';

const css = readFileSync(fileURLToPath(import.meta.url).replace('test/conversationLook.test.tsx', 'src/styles.css'), 'utf8').replace(/\/\*[\s\S]*?\*\//g, '');
/** the declarations of the rule with exactly this selector, outside a media block */
const rule = (selector: string): string => new RegExp(`(?:^|[}\\n])\\s*${selector.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')} \\{([^}]*)\\}`).exec(css)?.[1] ?? '';

const ws = { workspaceId: 'w1', name: 'ops', displayName: 'Ops' };
const apps: InstalledApp[] = [{ installation: { installationId: 'x', app: 'orders', version: '1.0.0' }, digest: 'd', manifest: { name: 'orders', version: '1.0.0', title: 'Orders', publisher: 'p', capabilities: [], actions: [
  { name: 'ask', title: 'Ask', target: { kind: 'host.run', agent: 'a' }, input: { type: 'object', required: ['message'], properties: { message: { type: 'string' } }, additionalProperties: false } }] } }];

/** a conversation in which `question` is asked and the run sends `events` */
async function talk(question: string, events: AGUIEvent[], offered = apps) {
  const api = {
    workspace: async () => ({ workspace: ws, roles: [], member: true }), conversations: async () => [], conversationDeletions: async () => [],
    invoke: async () => ({ invocationId: 'i', app: 'orders', action: 'ask', status: 'succeeded', result: { id: 'ws_1', threadId: 'thr_1' } }),
    runEvents: async (_w: string, _r: string, _a: string, on: (e: AGUIEvent, id: string) => void) => { events.forEach((e, i) => on(e, String(i + 1))); return String(events.length); },
  } as unknown as Api;
  const view = render(<Conversations api={api} ws={ws} apps={offered} notify={vi.fn()} confirm={async () => true} />);
  fireEvent.change(await screen.findByLabelText('消息'), { target: { value: question } });
  fireEvent.click(screen.getByLabelText('发送'));
  await waitFor(() => expect(view.container.querySelector('.turn.assistant.status-done')).not.toBeNull());
  return view.container;
}
const says = (text: string): AGUIEvent[] => [{ type: 'TEXT_MESSAGE_START', messageId: 'm' }, { type: 'TEXT_MESSAGE_CONTENT', messageId: 'm', delta: text }, { type: 'TEXT_MESSAGE_END', messageId: 'm' }];
const END = { type: 'RUN_FINISHED', outcome: { type: 'success' } };

describe('the reading column', () => {
  it('holds everything in the transcript, and the composer has the same width', () => {
    expect(rule('.chat-main')).toMatch(/--read: 48rem; --wide: 64rem;/); // rem: the column grows with the letters
    expect(rule('.transcript > *')).toMatch(/max-width: var\(--read\)/);
    expect(rule('.transcript > *')).toMatch(/margin-inline: auto/);
    expect(rule('.composer > *')).toMatch(/max-width: var\(--read\)/);
    expect(rule('.answer')).toMatch(/grid-template-columns: minmax\(0, 1fr\) min\(var\(--read\), 100%\) minmax\(0, 1fr\)/);
    expect(rule('.answer > *')).toMatch(/grid-column: 2/);
  });
  it('a surface may be wider; the words, the notices and the foot of its turn are not', async () => {
    const c = await talk('q', [...says('before'), snapshot() as AGUIEvent, { type: 'CUSTOM', name: 'idp.host/model.usage', value: { inputTokens: 1, outputTokens: 1, model: 'm' } }, END]);
    const answer = c.querySelector('.turn.assistant > .answer')!;
    expect([...c.querySelector('[role="log"]')!.children].every((e) => e.classList.contains('turn'))).toBe(true);
    const wide = '.answer > .surface:not(.surface-bare)';
    expect(rule(wide)).toMatch(/grid-column: 1 \/ -1/);
    expect(rule('.transcript > .turn.assistant')).toMatch(/max-width: var\(--wide\)/);
    expect([...answer.children].map((e) => [e.classList[0], e.matches(wide)])).toEqual([['text', false], ['surface', true], ['run-foot', false]]);
  });
  it('the box of the composer holds the text and its buttons; the hint stands under it', async () => {
    const c = await talk('q', [...says('a'), END]);
    const box = c.querySelector('form.composer > .composer-box') as HTMLElement;
    expect(within(box).getByRole('textbox', { name: '消息' })).toBeTruthy();
    expect(within(box).getByRole('button', { name: '发送' })).toBeTruthy();
    expect(box.nextElementSibling!.textContent).toBe('Enter 发送，Shift+Enter 换行');
  });
});

describe('the text', () => {
  it('headings differ in size by level, and the element levels stay', () => {
    const { container } = render(<Markdown text={'# a\n## b\n### c\n#### d\n###### e'} />);
    expect([...container.querySelectorAll('.md > *')].map((e) => e.localName)).toEqual(['h3', 'h4', 'h5', 'h6', 'h6']);
    const size = ['h3', 'h4', 'h5', 'h6'].map((h) => Number(/font-size: ([\d.]+)rem/.exec(rule(`.md ${h}`))?.[1]));
    expect(size.every((s, i) => s >= 1 && (i === 0 || s < size[i - 1]))).toBe(true);
  });
  it('a rule right before a heading is not drawn, and stays in the document', () => {
    const { container } = render(<Markdown text={'a\n\n---\n\n## b\n\nc\n\n---\n\nd'} />);
    const selector = '.md hr:has(+ :is(h3, h4, h5, h6))';
    expect([...container.querySelectorAll('hr')].map((e) => e.matches(selector))).toEqual([true, false]);
    expect(rule(selector)).toMatch(/border: 0/);
    expect(rule(selector)).not.toMatch(/display|visibility/); // a separator for a screen reader still
  });
  it('a table scrolls in an area of its own', () => {
    const { container } = render(<Markdown text={'| a |\n|---|\n| 1 |'} />);
    expect(container.querySelector('.md > .md-table > table')).not.toBeNull();
    expect(rule('.md-table')).toMatch(/overflow-x: auto/);
  });
  it('a number in a cell stays on one line, and a column of numbers is set to the right with its header', () => {
    const numbers = ['CNY 11,513,161', '-1,250.00', '+3%', '−8.4 %', '$1,200', 'US$ 5', '(1,234)', '1.2 亿元', '300元', '**26.3%**', '21.4% [1]', '5 USD'];
    const words = ['2026-09', '31 天', 'SKU 1001', '约 100', '1 到 2', 'x'];
    const col = (list: string[]) => { const { container } = render(<Markdown text={['| h |', '|---|', ...list.map((c) => `| ${c} |`)].join('\n')} />); const out = [...container.querySelectorAll('th, td')].map((e) => e.className); cleanup(); return out; };
    expect(col(numbers)).toEqual(['md-right', ...numbers.map(() => 'md-num md-right')]);
    expect(col(words)).toEqual(['', ...words.map(() => '')]);
    expect(col(['1', 'x', '—'])).toEqual(['', 'md-num', '', '']);
    expect(col(['1', '—', '', 'N/A'])).toEqual(['md-right', 'md-num md-right', 'md-right', 'md-right', 'md-right']);
    expect(rule('.md .md-num')).toMatch(/white-space: nowrap/);
    expect(rule('.md .md-right')).toMatch(/text-align: right/);
  });
  it('a notice is amber only when the code calls it a warning', () => {
    expect(rule('.notice')).not.toMatch(/--(md-)?warn/);
    expect(rule('.notice.warn')).toMatch(/background: var\(--md-warn-soft\)/);
    const { container } = render(<RunSources unverified={[7]} unlisted={[5]} />);
    expect([...container.querySelectorAll('[role="note"]')].map((n) => n.className)).toEqual(['notice warn', 'notice mild']);
  });
  it('a source has the chip of the answer, and its title and address are cut by the stylesheet only', () => {
    const url = `https://a.example/${'long/'.repeat(60)}`;
    const { container } = render(<RunSources sources={[{ n: 4, title: 'T'.repeat(200), url, cited: true }]} />);
    expect(container.querySelector('.src-n')!.textContent).toBe('[4]');
    expect(container.querySelectorAll('.src-n .cite-bracket')).toHaveLength(2);
    expect(container.querySelector('.src-title')!.textContent).toBe('T'.repeat(200));
    expect(container.querySelector('.src-url a')!.textContent).toBe(url);
    for (const s of ['.sources .src-title', '.sources .src-url > *']) expect(rule(s)).toMatch(/text-overflow: ellipsis/);
    expect(rule('.sources li:focus')).toMatch(/outline: 2px solid var\(--accent\)/);
  });
  it('the paperclip is drawn, and the button keeps its name', async () => {
    const files = structuredClone(apps);
    files[0].manifest.actions[0].input = { type: 'object', required: ['message'], properties: { message: { type: 'string' }, f: { type: 'string', format: 'idp-file' } } };
    const c = await talk('q', [...says('a'), END], files);
    const button = within(c).getByRole('button', { name: '附加文件' });
    expect(button.textContent).toBe('');
    expect(button.querySelector('svg')!.getAttribute('aria-hidden')).toBe('true');
  });
  it('a citation mark is a chip on the line: the number is drawn, the brackets are only read and copied', () => {
    const info = citeInfo('ws_1', { sources: [{ n: 40, title: 'T', url: 'https://x.example/', cited: true }], unlisted: [5], unverified: [7] });
    const { container } = render(<Markdown text="a [40] [5] [7]" cites={info} />);
    const chips = [...container.querySelectorAll('.cite')];
    expect(screen.getByRole('link', { name: '[40] T' })).toBe(chips[0]);
    expect(chips.map((c) => c.textContent)).toEqual(['[40]', '[5]', '[7]']);
    expect(chips.map((c) => [...c.childNodes].filter((n) => n.nodeType === 3).map((n) => n.textContent).join(''))).toEqual(['40', '5', '7']);
    expect([...chips[0].querySelectorAll('.cite-bracket')].map((b) => b.textContent)).toEqual(['[', ']']);
    expect(rule('.cite-bracket')).toMatch(/font-size: 0/);
    expect(rule(':is(.md .cite, .sources .src-n)')).toMatch(/border-radius: 999px/);
    expect(css).not.toMatch(/vertical-align: super/);
  });
});

// ------------------------------------------------------------------------------------------------ the rules that must not break
/** every class the code writes in a turn: a class that is not here came from somewhere else */
const CLASSES = new Set(['turn', 'user', 'assistant', 'status-done', 'bubble', 'answer', 'text', 'md', 'md-table', 'md-num', 'md-right', 'codeblock', 'codeblock-head', 'mono', 'ghost', 'secondary', 'cite', 'cite-listed', 'cite-conflict', 'cite-unlisted', 'cite-unverified', 'cite-bracket',
  'tool', 'state-done', 'tool-head', 'tool-icon', 'tool-name', 'tool-state', 'done', 'tool-caret', 'tool-body', 'tool-section', 'label', 'notice', 'mild', 'warn', 'state', 'src-legend',
  'sources', 'cited', 'uncited', 'conflict', 'src-n', 'src-kind', 'web', 'knowledge', 'src-title', 'src-host', 'src-read', 'src-url', 'src-where', 'src-label', 'src-source', 'run-foot', 'muted']);

/** the elements under root, in order, with their attributes; the names (made of a source's title by design) are given back apart */
function structure(root: Element) {
  const marks: string[] = [], names: string[] = [];
  for (const el of root.querySelectorAll('*')) {
    for (const c of el.classList) expect(CLASSES.has(c), `class ${c} on <${el.localName}>`).toBe(true);
    expect(el.hasAttribute('style'), `a style on <${el.localName}>`).toBe(false);
    for (const a of el.attributes) {
      expect(a.name.startsWith('on'), a.name).toBe(false);
      if (a.name === 'aria-label') names.push(a.value);
    }
    marks.push(`${el.localName} ${[...el.attributes].filter((a) => a.name !== 'aria-label').map((a) => `${a.name}=${a.value}`).join(' ')}`);
  }
  return { marks, names, text: root.textContent! };
}

/** s in every position of Markdown that takes words */
const everywhere = (s: string) => [`# ${s}`, `## ${s}`, `### ${s}`, `#### ${s}`, '', s, `**${s}** and *${s}* and ~~${s}~~ and \`${s}\``, '', `- ${s}`, `- **${s}** [1]`, `  - ${s}`, '', `1. ${s}`, '',
  `[${s}](https://a.example/x) https://b.example/y ${s} [1] ${s} [2][3] [77] [${s}] [1${s}]`, '', `> ${s}`, `> > ${s}`, '', `| ${s} | b |`, '|---|---|', `| ${s} | **${s}** |`, '', '```', s, '```', '', '---', '', `# ${s}`].join('\n');

async function drawn(s: string) {
  const c = await talk(s, [...says(everywhere(s)),
    { type: 'TOOL_CALL_START', toolCallId: 'c', toolCallName: s }, { type: 'TOOL_CALL_ARGS', toolCallId: 'c', delta: s }, { type: 'TOOL_CALL_RESULT', toolCallId: 'c', content: s },
    { type: 'CUSTOM', name: 'idp.host/run.sources', value: { sources: [{ n: 1, title: s, url: 'https://c.example/', cited: true }, { n: 3, title: s, url: 'https://c.example/3', cited: false }],
      knowledgeSources: [{ n: 2, title: s, documentId: 'd', where: s, source: s, cited: true }, { n: 3, title: s, documentId: 'e', cited: false }], unverifiedCitations: [77], unlistedCitations: [] } }, END]);
  fireEvent.click(c.querySelector('.tool-head')!);
  const seen = structure(c.querySelector('.transcript')!);
  cleanup();
  return seen;
}

describe('a new look breaks no rule: strings are text, never a class, a style or an attribute', () => {
  // The same conversation with a harmless word is the measure: every element, class and attribute must be the same, and the text differ in the word
  // only. The word is no word a source's title or a tool's name would be changed in (no run of spaces, no control character, no "__").
  const WORD = 'QQQ';
  for (const bad of ['cite-listed', 'md muted', '" onclick="alert(1)', '" style="color:red', ';color:red;}', '</style><style>.md{display:none}', '<b class=notice>x</b>', '<img src=x onerror=alert(1)>', '{{x}} ${y}']) {
    it(JSON.stringify(bad), async () => {
      const plain = await drawn(WORD), odd = await drawn(bad);
      expect(plain.text.split(WORD).length - 1).toBeGreaterThan(30);
      expect(odd.marks).toEqual(plain.marks);
      expect(odd.text).toBe(plain.text.replaceAll(WORD, () => bad));
      expect(odd.names).toEqual(plain.names.map((n) => n.replaceAll(WORD, () => bad)));
    });
  }
  it('a table cell gains no class but the two of the renderer, whatever it holds, and the text chooses no other', () => {
    const cells = ['md-num', '1" class="cite', '12</td><td class=x>', '$1;color:red', '1 onclick=alert(1)', '99 <b>1</b>', '1'.repeat(25), '\u202e123', 'CNY', '100', '+1.5%'];
    const { container } = render(<Markdown text={['| n | s |', '|---|---|', ...cells.map((c) => `| ${c} | x |`)].join('\n')} />);
    const tds = [...container.querySelectorAll('td:first-child')];
    expect(tds.map((t) => t.textContent)).toEqual(cells);
    expect(tds.map((t) => t.getAttribute('class'))).toEqual([...Array(9).fill(null), 'md-num', 'md-num']);
    for (const t of tds) expect(t.getAttributeNames().filter((a) => a !== 'class')).toEqual([]);
  });
  it('a link takes its address into href and nowhere else, and only an http(s) one', () => {
    const { container } = render(<Markdown text={'[x](https://a.example/"onmouseover="y) [x](javascript:alert(1)) [x](data:text/html,1) https://b.example/"style="color:red'} />);
    const links = [...container.querySelectorAll('a')];
    expect(links.map((a) => a.getAttributeNames())).toEqual(links.map(() => ['href', 'target', 'rel']));
    expect(links.map((a) => a.getAttribute('href')!.slice(0, 18))).toEqual(['https://a.example/', 'https://b.example/']);
  });
});
