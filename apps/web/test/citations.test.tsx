import { describe, expect, it } from 'vitest';
import { fireEvent, render } from '@testing-library/react';
import { Markdown } from '../src/agent/markdown.tsx';
import { RunSources, citeInfo, entryId } from '../src/Sources.tsx';
import type { KnowledgeSource, RunSource } from '../src/types.ts';

// Inline citation marks (ADR-0001 D34): the D49 grammar of idp-host decides which [n] is a citation; the run's lists decide what a mark says.

const web = (n: number, title = `Web page ${n}`): RunSource => ({ n, title, url: `https://example.com/${n}`, cited: true });
const kb = (n: number, title = `Policy ${n}`): KnowledgeSource => ({ n, title, documentId: `doc-${n}`, where: 'Chapter 1', cited: true });
const RUN = 'ws_7';

function md(text: string, p: { sources?: RunSource[]; knowledgeSources?: KnowledgeSource[]; unverified?: number[]; unlisted?: number[] } = {}) {
  return render(<Markdown text={text} cites={citeInfo(RUN, { sources: [web(1), web(2)], knowledgeSources: [kb(3)], ...p })} />);
}
const marks = (c: HTMLElement) => [...c.querySelectorAll('[data-cite]')] as HTMLElement[];
const nums = (c: HTMLElement) => marks(c).map((m) => m.getAttribute('data-cite'));

describe('which [n] is a citation (the D49 grammar)', () => {
  it('counts a standalone [n], also at the end of a sentence and in a list', () => {
    const { container } = md('Customs takes two days [1]. Carriers differ [2]\n\n- item [3]');
    expect(nums(container)).toEqual(['1', '2', '3']);
    expect(container.querySelector('p')!.textContent).toBe('Customs takes two days [1]. Carriers differ [2]');
  });
  it('counts a number glued to CJK text, not one glued to an ASCII letter, digit or underscore', () => {
    const { container } = md('文档[3]说了。 array[9] and x_[8] and 2024[7] and a1[6]');
    expect(nums(container)).toEqual(['3']);
    expect(container.textContent).toContain('array[9] and x_[8] and 2024[7] and a1[6]');
  });
  it('counts a glued number when the run\'s own lists hold that source (D49: it is a citation only then)', () => {
    const { container } = md('growth[1] but array[9]');
    expect(nums(container)).toEqual(['1']);
    expect(container.textContent).toContain('array[9]');
  });
  it('keeps the host\'s neutralised ⟦n⟧ as plain text', () => {
    const { container } = md('The page said ⟦1⟧ and ⟦2⟧.');
    expect(marks(container)).toEqual([]);
    expect(container.textContent).toContain('The page said ⟦1⟧ and ⟦2⟧.');
  });
  it('keeps [n] inside inline code and fenced code as plain text', () => {
    const { container } = md('Use `a[1]` or `[2]` here.\n\n```\nx = [1]\n[2]\n```\n\n~~~\n[3]\n~~~');
    expect(marks(container)).toEqual([]);
    expect(container.textContent).toContain('x = [1]');
  });
  it('leaves what is not a plain number alone: [1.5], [3 apples], [x], [1-3], [01], [], and a Markdown link', () => {
    const { container } = md('[1.5] [3 apples] [x] [1-3] [01] [] [1](notes.md) [see][1]');
    expect(marks(container)).toEqual([]);
  });
  it('makes one mark for each of [1][2], and for [1, 2]', () => {
    expect(nums(md('both [1][2]').container)).toEqual(['1', '2']);
    expect(nums(md('both [1, 2]').container)).toEqual(['1', '2']);
  });
  it('reads numbers up to 999999 and not beyond', () => {
    const { container } = md('far [999999] and [1000000] and [123456]', { sources: [web(999999)], knowledgeSources: [] });
    expect(nums(container)).toEqual(['999999']);
    expect(container.textContent).toContain('[1000000] and [123456]'); // more than three digits and no list holds it: not clearly a citation (as the host)
  });
  it('makes no mark at all when no citation info is given (a run without sources)', () => {
    const { container } = render(<Markdown text="array[1] and [2]" />);
    expect(marks(container)).toEqual([]);
    expect(container.querySelector('a')).toBeNull();
  });
  it('has no citation info for a run whose lists are empty: its [n] are not citations', () => {
    expect(citeInfo(RUN, {})).toBeNull();
    expect(citeInfo(RUN, { sources: [], unverified: [], unlisted: [0, 'x' as never] })).toBeNull();
    const { container } = render(<Markdown text="array[1] and [2]" cites={citeInfo(RUN, {})} />);
    expect(marks(container)).toEqual([]);
  });
  it('still produces no HTML from what the text says', () => {
    const { container } = md('<img src=x onerror=alert(1)> [1] <script>alert(2)</script>');
    expect(container.querySelector('img, script')).toBeNull();
    expect(nums(container)).toEqual(['1']);
    for (const m of marks(container)) expect(m.getAttributeNames().some((a) => a.startsWith('on'))).toBe(false);
  });
});

describe('the status of a mark', () => {
  it('a source of the run\'s lists is a link, named by the source, with the normal style', () => {
    const { container } = md('web [1] and knowledge [3]');
    const [a, b] = marks(container);
    expect(a.tagName).toBe('A');
    expect(a.getAttribute('data-status')).toBe('listed');
    expect(a.getAttribute('href')).toBe(`#${entryId(RUN, 1)}`);
    expect(a.getAttribute('aria-label')).toContain('Web page 1');
    expect(b.getAttribute('aria-label')).toContain('Policy 3');
  });
  it('says "web" or "knowledge base" when a source has no title', () => {
    const { container } = md('[1] [3]', { sources: [web(1, '')], knowledgeSources: [kb(3, '  ')] });
    const [a, b] = marks(container);
    expect(a.getAttribute('aria-label')).toMatch(/网页/);
    expect(b.getAttribute('aria-label')).toMatch(/知识库/);
  });
  it('an unlisted number is a "please check" mark, and is no link', () => {
    const { container } = md('earlier run [5]', { unlisted: [5] });
    const m = marks(container)[0];
    expect(m.getAttribute('data-status')).toBe('unlisted');
    expect(m.tagName).not.toBe('A');
    expect(m.hasAttribute('href')).toBe(false);
    expect(m.getAttribute('aria-label')).toMatch(/核对/);
  });
  it('an unverified number, and a number in no list at all, are warning marks, and no links', () => {
    const { container } = md('made up [7] and nowhere [8]', { unverified: [7] });
    const [a, b] = marks(container);
    for (const m of [a, b]) {
      expect(m.getAttribute('data-status')).toBe('unverified');
      expect(m.tagName).not.toBe('A');
      expect(m.hasAttribute('href')).toBe(false);
      expect(m.getAttribute('aria-label')).toMatch(/没有|不在/);
    }
  });
  it('the three kinds have different classes', () => {
    const { container } = md('[1] [5] [7]', { unlisted: [5], unverified: [7] });
    expect(marks(container).map((m) => m.className)).toEqual(['cite cite-listed', 'cite cite-unlisted', 'cite cite-unverified']);
  });
  it('a number in both lists is a conflict: it links to the flagged entry and does not name a source', () => {
    const { container } = md('[4]', { sources: [web(4, 'A')], knowledgeSources: [kb(4, 'B')] });
    const m = marks(container)[0];
    expect(m.getAttribute('data-status')).toBe('conflict');
    expect(m.getAttribute('aria-label')).not.toContain('A');
    expect(m.getAttribute('aria-label')).not.toContain('B');
  });
});

describe('a mark reaches its entry', () => {
  it('goes to the entry of the same run and number, scrolls to it and focuses it, with no inline handler', () => {
    const p = { sources: [web(1), web(2)], knowledgeSources: [kb(3)] };
    const { container } = render(
      <div>
        <Markdown text="see [2]" cites={citeInfo(RUN, p)} />
        <RunSources {...p} anchor={RUN} />
        <RunSources sources={[web(2, 'Other run')]} anchor="ws_8" />
      </div>,
    );
    const li = container.querySelector(`#${entryId(RUN, 2)}`) as HTMLElement;
    expect(li).not.toBeNull();
    expect(li.textContent).toContain('Web page 2');
    expect(container.querySelector(`#${entryId('ws_8', 2)}`)!.textContent).toContain('Other run');
    let scrolled = false;
    li.scrollIntoView = () => { scrolled = true; };
    const mark = marks(container)[0];
    expect(mark.hasAttribute('onclick')).toBe(false);
    const notPrevented = fireEvent.click(mark);
    expect(notPrevented).toBe(false); // the page's address does not change
    expect(document.activeElement).toBe(li);
    expect(scrolled).toBe(true);
  });
  it('opens a collapsed list first (more than five entries start closed)', () => {
    const many = [1, 2, 3, 4, 5, 6, 7].map((n) => web(n));
    const { container } = render(<div><Markdown text="[6]" cites={citeInfo(RUN, { sources: many })} /><RunSources sources={many} anchor={RUN} /></div>);
    const details = container.querySelector('details')!;
    expect(details.open).toBe(false);
    fireEvent.click(marks(container)[0]);
    expect(details.open).toBe(true);
    expect(document.activeElement).toBe(container.querySelector(`#${entryId(RUN, 6)}`));
  });
  it('makes an id safe whatever the run id says', () => {
    expect(entryId('ws "x" <b>', 3)).toMatch(/^[\w-]+$/);
  });
});

describe('hostile titles in the accessible name', () => {
  it('strips control and bidirectional characters, collapses space, and cuts a long title', () => {
    const evil = `Pay‮ now\u0000\n⁦ here​ ${'long '.repeat(400)}`;
    const { container } = md('[1]', { sources: [web(1, evil)] });
    const label = marks(container)[0].getAttribute('aria-label')!;
    expect(label).not.toMatch(/[\p{Cc}\p{Cf}]/u);
    expect(label.startsWith('[1] Pay now here')).toBe(true);
    expect(label.length).toBeLessThan(200);
    expect(label).not.toMatch(/\s{2}/);
  });
  it('never takes the title for markup', () => {
    const { container } = md('[3]', { knowledgeSources: [kb(3, '"><img src=x onerror=alert(1)>')] });
    expect(container.querySelector('img')).toBeNull();
    expect(marks(container)[0].getAttribute('aria-label')).toContain('<img');
  });
});
