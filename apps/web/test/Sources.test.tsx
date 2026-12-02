import { describe, expect, it } from 'vitest';
import { render, screen } from '@testing-library/react';
import { Inbox } from '../src/Inbox.tsx';
import { RunSources, mergeSources, orderSources, plainTitle, safeLink } from '../src/Sources.tsx';
import type { Api } from '../src/api.ts';
import type { InboxItem, KnowledgeSource, RunSource } from '../src/types.ts';

const run: InboxItem = {
  itemId: 'r1', workspaceId: 'w1', producer: 'idp-workspace', externalRef: 'run:ws_42', kind: 'run', title: 'Ask the order assistant — finished',
  summary: 'Two days [1]; four [7].', ref: { system: 'host', kind: 'run', id: 'ws_42' }, priority: 'normal', actions: [], entities: [],
  status: 'open', version: 3, createdAt: '2026-11-19T09:00:00Z', updatedAt: '2026-11-19T09:05:00Z',
};
const ws = { workspaceId: 'w1', name: 'us-ops', displayName: 'US' };
const show = (item: InboxItem) => render(<Inbox api={{} as Api} ws={ws} items={[item]} apps={[]} confirm={async () => true} notify={() => {}} onChanged={() => {}} />);

const sources: RunSource[] = [
  { n: 2, title: 'Carrier notices', url: 'https://carrier.example/notices', cited: false },
  { n: 1, title: 'Customs clearance times — Port Authority', url: 'https://port.example/customs/times?x=1', fetchedAt: '2026-11-19T10:00:00Z', sha256: 'a'.repeat(64), cited: true },
];

describe('a run item\'s web sources', () => {
  it('lists number, title, host name, when it was read, whether the answer cited it, and the full address', () => {
    const { container } = show({ ...run, sources });
    expect(screen.getByText('来源（2）')).toBeTruthy();
    const items = container.querySelectorAll('.sources li');
    expect(items.length).toBe(2);
    expect(items[0].textContent).toContain('[1]'); // cited sources come first
    expect(items[0].textContent).toContain('Customs clearance times — Port Authority');
    expect(items[0].textContent).toContain('port.example');
    expect(items[0].textContent).toContain('回答引用了它');
    expect(items[0].textContent).toContain('读取于');
    expect(items[1].textContent).toContain('回答没有引用');
    expect(items[1].textContent).toContain('只搜索到，没有读取');
    const a = items[0].querySelector('a')!;
    expect(a.getAttribute('href')).toBe('https://port.example/customs/times?x=1');
    expect(a.getAttribute('target')).toBe('_blank');
    expect(a.getAttribute('rel')).toBe('noopener noreferrer');
    expect(a.textContent).toBe('https://port.example/customs/times?x=1'); // the address is on the page before it is followed
    expect(a.getAttribute('title')).toBe(a.textContent);
    expect(container.querySelector('.notice')).toBeNull(); // nothing unverified: no notice
  });

  it('names the numbers an answer cites that are no source, and only then', () => {
    const { container, rerender } = show({ ...run, sources, unverifiedCitations: [7, 9] });
    expect(container.querySelector('.notice')!.textContent).toBe('回答引用了 [7]、[9]，它们不在这次运行的来源里：请先核对，再据此行事。');
    rerender(<Inbox api={{} as Api} ws={ws} items={[{ ...run, unverifiedCitations: [7] }]} apps={[]} confirm={async () => true} notify={() => {}} onChanged={() => {}} />);
    expect(container.querySelector('.notice')!.textContent).toBe('回答引用了 [7]，它不在这次运行的来源里：请先核对，再据此行事。');
    expect(container.querySelector('.sources li')).toBeNull(); // the notice stands without a list
    rerender(<Inbox api={{} as Api} ws={ws} items={[{ ...run, sources }]} apps={[]} confirm={async () => true} notify={() => {}} onChanged={() => {}} />);
    expect(container.querySelector('.notice')).toBeNull();
  });

  it('shows nothing for a run without sources and nothing on an item that is no run', () => {
    const { container } = show(run);
    expect(container.querySelector('.sources')).toBeNull();
    const other = render(<Inbox api={{} as Api} ws={ws} items={[{ ...run, itemId: 'n1', kind: 'notification', ref: { system: 'external', kind: 'x', id: '1' }, sources }]} apps={[]} confirm={async () => true} notify={() => {}} onChanged={() => {}} />);
    expect(other.container.querySelector('.sources')).toBeNull();
  });

  it('renders a hostile title as escaped text and a javascript: address as text without a link', () => {
    const hostile: RunSource[] = [
      { n: 1, title: '<script>window.pwned=1</script>', url: 'https://a.example/1', cited: true },
      { n: 2, title: '<img src=x onerror="window.pwned=2">', url: 'https://a.example/2', cited: false },
      { n: 3, title: '[click](javascript:window.pwned=3) **bold** `code` <b>x</b>', url: 'https://a.example/3', cited: false },
      { n: 4, title: 'invoice‮fdp.exe⁦ end', url: 'https://a.example/4', cited: false },
      { n: 5, title: 'js link', url: 'javascript:window.pwned=5', cited: false },
      { n: 6, title: 'JaVaScRiPt link', url: ' JaVaScRiPt:window.pwned=6', cited: false },
      { n: 7, title: 'data link', url: 'data:text/html,<script>window.pwned=7</script>', cited: false },
      { n: 8, title: 'user info', url: 'https://trusted.example@evil.example/', cited: false },
    ];
    const { container } = show({ ...run, sources: hostile });
    const html = container.innerHTML;
    // the page's bytes: markup from a title is there only as text
    expect(html).not.toContain('<script');
    expect(html).not.toContain('<img');
    expect(html).not.toContain('<b>');
    expect(html).toContain('&lt;script&gt;window.pwned=1&lt;/script&gt;');
    expect(html).toContain('&lt;img src=x onerror="window.pwned=2"&gt;');
    expect(html).not.toMatch(/‮|⁦/);
    expect(container.querySelector('.sources script, .sources img, .sources b, .sources code, .sources strong')).toBeNull();
    // the Markdown in a title is not interpreted: it is a text node, link syntax and all
    expect(screen.getByText('[click](javascript:window.pwned=3) **bold** `code` <b>x</b>')).toBeTruthy();
    expect(screen.getByText(/invoicefdp\.exe end/)).toBeTruthy();
    const hrefs = Array.from(container.querySelectorAll('.sources a')).map((a) => a.getAttribute('href'));
    expect(hrefs.every((h) => /^https:\/\/a\.example\/[1-4]$/.test(h!))).toBe(true);
    expect(hrefs.length).toBe(4);
    expect(html.toLowerCase()).not.toMatch(/href="\s*javascript:/);
    expect(html.toLowerCase()).not.toMatch(/href="data:/);
    expect((window as unknown as { pwned?: number }).pwned).toBeUndefined();
  });

  it('follows only http and https addresses that parse and carry no user information', () => {
    for (const bad of ['javascript:alert(1)', 'JAVASCRIPT:alert(1)', 'data:text/html,x', 'vbscript:x', 'ftp://a.example/', 'https://u:p@a.example/', 'https://a.example/a b', 'https://a.example/‮', '//a.example/', 'a.example', '', 'https:///x', 'https://a.example/' + 'a'.repeat(2048)]) {
      expect(safeLink(bad), bad).toBeNull();
    }
    expect(safeLink('HTTPS://A.EXAMPLE/x')!.href).toBe('https://a.example/x');
    expect(safeLink('https://bücher.example/')!.hostname).toBe('xn--bcher-kva.example'); // a look-alike host is shown as it will be resolved
    expect(plainTitle('  a​ \n b‮ ')).toBe('a b');
    expect(orderSources([{ n: 3, title: '', url: 'https://x.example/', cited: false }, { n: 5, title: '', url: 'https://x.example/', cited: true }, { n: 1, title: '', url: 'https://x.example/', cited: false }]).map((s) => s.n)).toEqual([5, 1, 3]);
  });
});

// --- the knowledge-and-web citation display (D32; idp.telos.host 1.13.0): one list by the thread's number ---

const web = (n: number, cited = false, extra: Partial<RunSource> = {}): RunSource => ({ n, title: `Web ${n}`, url: `https://w${n}.example/p`, cited, ...extra });
const kb = (n: number, cited = false, extra: Partial<KnowledgeSource> = {}): KnowledgeSource => ({ n, title: `Doc ${n}`, documentId: `doc_${n}`, where: `Part ${n} > Limits`, source: 'policies', cited, ...extra });
const rows = (c: HTMLElement) => Array.from(c.querySelectorAll('.sources li'));

describe('mergeSources', () => {
  it('puts cited entries first, each group by n, across both lists', () => {
    const { entries, conflicts } = mergeSources([web(2), web(7, true), web(5)], [kb(6, true), kb(1), kb(4)]);
    expect(entries.map((e) => `${e.kind}${e.n}`)).toEqual(['knowledge6', 'web7', 'knowledge1', 'web2', 'knowledge4', 'web5']);
    expect(conflicts).toEqual([]);
  });

  it('flags an n that is in both lists, once, and does not choose between the two', () => {
    const { entries, conflicts } = mergeSources([web(3, true), web(9)], [kb(3), kb(4)]);
    expect(conflicts).toEqual([3]);
    expect(entries.filter((e) => e.n === 3).length).toBe(1);
    const e = entries.find((x) => x.n === 3)!;
    expect(e.kind).toBe('conflict');
    expect(JSON.stringify(e)).not.toContain('Web 3');
    expect(JSON.stringify(e)).not.toContain('Doc 3');
  });

  it('ignores entries whose number is not a positive integer', () => {
    expect(mergeSources([web(1), { ...web(2), n: 1.5 }, { ...web(3), n: 0 }], [{ ...kb(4), n: -1 }]).entries.map((e) => e.n)).toEqual([1]);
  });
});

describe('RunSources', () => {
  it('shows a web-only run as before, marked as web', () => {
    const { container } = render(<RunSources sources={[web(2), web(1, true)]} />);
    expect(screen.getByText('来源（2）')).toBeTruthy();
    const r = rows(container);
    expect(r[0].textContent).toContain('[1]');
    expect(r[0].textContent).toContain('网页');
    expect(r[0].textContent).not.toContain('知识库');
    expect(r[0].querySelector('a')!.getAttribute('href')).toBe('https://w1.example/p');
  });

  it('shows a knowledge-only run: title, where in the document, source, a knowledge mark and no link', () => {
    const { container } = render(<RunSources knowledgeSources={[kb(3, true), kb(1)]} />);
    const r = rows(container);
    expect(r.length).toBe(2);
    expect(r[0].textContent).toContain('[3]');
    expect(r[0].textContent).toContain('知识库');
    expect(r[0].textContent).not.toContain('网页');
    expect(r[0].textContent).toContain('Doc 3');
    expect(r[0].textContent).toContain('Part 3 > Limits');
    expect(r[0].textContent).toContain('policies');
    expect(r[0].textContent).toContain('回答引用了它');
    expect(r[1].textContent).toContain('回答没有引用');
    expect(container.querySelector('.sources a')).toBeNull();
    expect(container.innerHTML).not.toContain('doc_3'); // the document id is not shown: there is nothing to open yet
  });

  it('shows a mixed run in one list by n, cited first', () => {
    const { container } = render(<RunSources sources={[web(2), web(5, true)]} knowledgeSources={[kb(1), kb(4, true)]} />);
    expect(rows(container).map((li) => li.querySelector('.src-n')!.textContent)).toEqual(['[4]', '[5]', '[1]', '[2]']);
    expect(screen.getByText('来源（4）')).toBeTruthy();
    expect(rows(container).map((li) => li.getAttribute('data-kind'))).toEqual(['knowledge', 'web', 'knowledge', 'web']);
  });

  it('shows an n in both lists once, flagged, with neither source', () => {
    const { container } = render(<RunSources sources={[web(3, true)]} knowledgeSources={[kb(3)]} />);
    const r = rows(container);
    expect(r.length).toBe(1);
    expect(r[0].getAttribute('data-kind')).toBe('conflict');
    expect(r[0].textContent).toContain('[3]');
    expect(r[0].textContent).toContain('编号冲突');
    expect(r[0].textContent).not.toContain('Web 3');
    expect(r[0].textContent).not.toContain('Doc 3');
    expect(container.querySelector('.sources a')).toBeNull();
  });

  it('keeps an empty where honest: no empty label, and says the place is not given', () => {
    const { container } = render(<RunSources knowledgeSources={[kb(1, true, { where: '' }), kb(2, false, { where: undefined, source: undefined })]} />);
    for (const li of rows(container)) {
      expect(li.textContent).toContain('文档内位置未标明');
      expect(li.textContent).not.toMatch(/位置：\s*$/);
    }
  });

  it('shows unverified and unlisted numbers as two different notices and explains the difference', () => {
    const { container } = render(<RunSources sources={[web(1)]} unverified={[40]} unlisted={[5, 12]} />);
    const notes = Array.from(container.querySelectorAll('.notice'));
    expect(notes.length).toBe(2);
    expect(notes[0].textContent).toBe('回答引用了 [40]，它不在这次运行的来源里：请先核对，再据此行事。');
    expect(container.querySelector('.src-legend')!.textContent).toContain('没有任何来源');
    expect(container.querySelector('.src-legend')!.textContent).toContain('不是编造');
    expect(notes[1].textContent).toContain('[5]、[12]');
    expect(notes[1].textContent).toContain('请核对');
    expect(notes[1].textContent).toContain('不是编造');
    expect(notes[0].className).not.toBe(notes[1].className);
    expect(notes[1].classList.contains('mild')).toBe(true);
    expect(notes.every((n) => n.getAttribute('role') === 'note')).toBe(true);
    const only = render(<RunSources unlisted={[5]} />);
    expect(only.container.querySelectorAll('.notice').length).toBe(1);
    expect(only.container.querySelector('li')).toBeNull();
  });

  it('shows nothing when there is nothing', () => {
    expect(render(<RunSources />).container.querySelector('.sources')).toBeNull();
    expect(render(<RunSources sources={[]} knowledgeSources={[]} unverified={[]} unlisted={[]} />).container.querySelector('.sources')).toBeNull();
  });

  it('is a labelled region with a semantic ordered list', () => {
    const { container } = render(<RunSources sources={[web(1)]} knowledgeSources={[kb(2)]} />);
    expect(container.querySelector('section[aria-label="来源"] ol')).toBeTruthy();
    expect(container.querySelectorAll('ol > li').length).toBe(2);
    expect(rows(container)[0].querySelector('[aria-label]')?.getAttribute('aria-label') ?? '').toMatch(/网页|知识库/);
  });

  it('treats every string of a knowledge source as hostile text', () => {
    const long = 'x'.repeat(2000);
    const hostile = [
      kb(1, true, { title: '<script>window.pwned=1</script>', where: '<img src=x onerror=window.pwned=2>', source: '[a](javascript:window.pwned=3)' }),
      kb(2, false, { title: 'invoice‮fdp.exe⁦ \u0000 \u0007end', where: 'p.\u202e3\n\t> **x**', source: 'pol\u202eic\u0007ies' }),
      kb(3, false, { title: long, where: long, source: long }),
    ];
    const { container } = render(<RunSources knowledgeSources={hostile} sources={[
      { n: 4, title: '<script>window.pwned=4</script>', url: 'javascript:window.pwned=5', cited: true },
      { n: 5, title: long, url: 'https://a.example/x', cited: false }]} />);
    const html = container.innerHTML;
    expect(html).not.toContain('<script');
    expect(html).not.toContain('<img');
    expect(html).toContain('&lt;script&gt;window.pwned=1&lt;/script&gt;');
    expect(html).not.toMatch(/[\u202a-\u202e\u2066-\u2069\u0000-\u0008]/);
    expect(container.querySelector('.sources script, .sources img, .sources strong, .sources b')).toBeNull();
    expect(screen.getByText(/invoicefdp\.exe end/)).toBeTruthy();
    expect(html.toLowerCase()).not.toMatch(/href="\s*javascript:/);
    expect(container.querySelectorAll('.sources a').length).toBe(1); // only the https one
    expect((window as unknown as { pwned?: number }).pwned).toBeUndefined();
    // a 2000-character string is cut for display, so one source cannot fill the page
    const long3 = rows(container).find((li) => li.querySelector('.src-n')!.textContent === '[3]')!;
    expect(long3.textContent!.length).toBeLessThan(1500);
    expect(long3.textContent).toContain('…');
    const long5 = rows(container).find((li) => li.querySelector('.src-n')!.textContent === '[5]')!;
    expect(long5.querySelector('.src-title')!.textContent!.length).toBeLessThanOrEqual(300);
  });
});

describe('a run item with knowledge sources', () => {
  it('is wired into the inbox next to the web sources', () => {
    const { container } = show({ ...run, sources: [web(2, true)], knowledgeSources: [kb(1, true)], unlistedCitations: [9] });
    expect(rows(container).length).toBe(2);
    expect(container.querySelector('.notice.mild')!.textContent).toContain('[9]');
    expect(container.querySelector('.sources .knowledge-mark, .sources [data-kind="knowledge"]')).toBeTruthy();
  });

  it('shows a run that only read the knowledge base', () => {
    const { container } = show({ ...run, knowledgeSources: [kb(1, true)] });
    expect(rows(container).length).toBe(1);
  });
});
