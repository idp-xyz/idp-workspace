// The default look of the surface (ADR-0001 D50): the structure the stylesheets hang on, and the rules a new look must not break - a class is
// one of those written in the code, no style is made from a string, and every string stays visible text.
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { describe, expect, it, vi } from 'vitest';
import { render, screen, fireEvent, waitFor, within, cleanup } from '@testing-library/react';
import { SurfaceBlock } from '../src/SurfaceBlock.tsx';
import { all, bind, column, content, data, node, snapshot } from './surfaceFixtures.ts';
import type { Obj } from './surfaceFixtures.ts';

type Extra = { asOf?: string; restore?: 'loading' | 'older' | 'unavailable' };
const block = (ev: (Obj & { type: string }) | undefined, extra: Extra = {}) => ({ kind: 'surface' as const, runId: 'ws_1', event: ev, ...extra });
const show = (ev: (Obj & { type: string }) | undefined, extra: Extra = {}) => render(<SurfaceBlock block={block(ev, extra)} />);
const group = () => screen.getByRole('group', { name: '界面' });
const status = () => within(group()).getByRole('status');
const said = (words: string) => waitFor(() => expect(status().textContent).toBe(words));
const shown = () => said('界面已显示');
const money = (id: string, path = '/revenueCents') => node(id, 'MoneyMetric', { label: id, value: bind(path) });
const metric = (label: string) => screen.getByRole('group', { name: `金额：${label}` });

describe('layout', () => {
  it('adjacent metrics of a column stand in one grid, and only they', async () => {
    show(snapshot(content(column(money('a'), money('b'), node('s', 'MarginSlider', { label: 's', value: bind('/targetPct') }),
      node('t', 'Text', { text: 'x' }), money('c')))));
    await shown();
    const grid = metric('a').closest('.sf-metrics')!;
    expect(grid).not.toBeNull();
    expect(metric('b').closest('.sf-metrics')).toBe(grid);
    expect(screen.getByRole('group', { name: '目标：s' }).closest('.sf-metrics')).toBe(grid);
    expect(screen.getByText('x').closest('.sf-metrics')).toBeNull();
    expect(metric('c').closest('.sf-metrics')).not.toBe(grid);
  });
});

describe('numbers', () => {
  it('a negative amount, percentage and profit carry the class of a negative number; others do not', async () => {
    show(snapshot(content(column(money('neg', '/gapCents'), money('pos'), node('p', 'MarginMetric', { label: 'm', value: bind('/marginPct') }),
      node('t', 'ShipmentTable', { label: 'l', rows: bind('/shipments'), filter: 'all' })), { ...data, gapCents: -5, marginPct: -3 })));
    await shown();
    expect(metric('neg').querySelector('.sf-value')!.className).toContain('sf-neg');
    expect(metric('pos').querySelector('.sf-value')!.className).not.toContain('sf-neg');
    expect(screen.getByRole('group', { name: '比率：m' }).querySelector('.sf-value')!.className).toContain('sf-neg');
    const profits = screen.getAllByRole('row').slice(1).map((r) => r.lastElementChild!.className);
    expect(profits[0]).toContain('sf-neg');
    expect(profits[1]).not.toContain('sf-neg');
  });
  it('the columns of money are set to the right, header and cells', async () => {
    show(snapshot(content(column(node('t', 'DataGrid', { label: 'l', rows: bind('/shipments'), filter: 'all' })))));
    await shown();
    const right = (els: Element[]) => els.map((e) => e.classList.contains('sf-num'));
    expect(right(screen.getAllByRole('columnheader'))).toEqual([false, false, true, true, true]);
    expect(right([...screen.getAllByRole('row')[1].children])).toEqual([false, false, true, true, true]);
  });
  it('a long amount is set smaller, an ordinary one is not', async () => {
    show(snapshot(content(column(money('big'), money('usual', '/costCents')), { ...data, revenueCents: Number.MAX_SAFE_INTEGER })));
    await shown();
    expect(metric('big').querySelector('.sf-value')!.classList.contains('sf-long')).toBe(true);
    expect(metric('usual').querySelector('.sf-value')!.classList.contains('sf-long')).toBe(false);
  });
  it('the split amount of a metric still reads as one', async () => {
    show(snapshot(content(column(money('a')))));
    await shown();
    expect(metric('a').querySelector('.sf-value')!.textContent).toBe('CNY 1,151,316.13');
    expect(metric('a').querySelector('.sf-cur')!.textContent).toBe('CNY ');
  });
});

describe('a table', () => {
  it('scrolls in a named region that the keyboard reaches', async () => {
    show(snapshot(content(column(node('t', 'ShipmentTable', { label: '运单', rows: bind('/shipments'), filter: 'all' })))));
    await shown();
    const region = screen.getByRole('region', { name: '运单' });
    expect(region.getAttribute('tabindex')).toBe('0');
    expect(within(region).getByRole('table', { name: '运单' })).toBeTruthy();
  });
  it('marks the sorted column on its header, with an icon and no more words', async () => {
    show(snapshot(content(column(node('t', 'DataGrid', { label: 'l', rows: bind('/shipments'), filter: 'all' })))));
    await shown();
    const header = () => screen.getByRole('columnheader', { name: '毛利' });
    expect(header().hasAttribute('aria-sort')).toBe(false);
    for (const want of ['ascending', 'descending']) {
      fireEvent.click(within(header()).getByRole('button'));
      expect(header().getAttribute('aria-sort')).toBe(want);
      expect(header().textContent).toBe('毛利');
      expect(header().querySelector('svg')!.getAttribute('aria-hidden')).toBe('true');
    }
  });
  it('without rows says so', async () => {
    show(snapshot(content(column(node('t', 'ShipmentTable', { label: 'l', rows: bind('/shipments'), filter: 'all' })), { shipments: [] })));
    await shown();
    expect(screen.getByText('没有符合条件的运单')).toBeTruthy();
  });
});

describe('without a currency', () => {
  it('a table and a chart show plain integers and say once what they are; a metric says it beside its value', async () => {
    const NOTE = '（最小货币单位，币种未知）';
    show(snapshot(content(column(money('a'), node('t', 'ShipmentTable', { label: 'l', rows: bind('/shipments'), filter: 'all' }), node('c', 'MetricChart', { label: 'm', rows: bind('/shipments'), metric: 'profit' })), data, {})));
    await shown();
    expect(metric('a').querySelector('.sf-value')!.textContent).toBe(`115131613${NOTE}`);
    const table = screen.getByRole('table', { name: 'l', description: NOTE });
    expect([...within(table).getAllByRole('row')[1].children].slice(2).map((c) => c.textContent)).toEqual(['1200000', '1500000', '-300000']);
    expect([...document.querySelectorAll('.sf-bar-value')].map((v) => v.textContent)).toEqual(['-300000', '50000000']);
    expect(document.querySelector('.sf-bars title')!.textContent).toBe('SH-1 毛利 -300000');
    for (const part of ['.sf-table', '.sf-chart']) expect(document.querySelector(part)!.textContent!.split(NOTE)).toHaveLength(2);
  });
});

describe('the approval', () => {
  it('has its title first, then what to do, then the rows', async () => {
    show(snapshot(content(column(node('r', 'ApprovalPreview', { label: '清单', rows: bind('/shipments'), action: 'previewReview' })))));
    await shown();
    const parts = [...screen.getByRole('group', { name: '复核：清单' }).children];
    expect(parts.slice(0, 2).map((p) => p.textContent)).toEqual(['清单', '先在数据表格选择运单。']);
    expect(within(parts[2] as HTMLElement).getByRole('table', { name: '清单' })).toBeTruthy();
  });
});

describe('a chart', () => {
  const bars = async (metric: string, rows: Obj[]) => {
    show(snapshot(content(column(node('c', 'MetricChart', { label: 'l', rows: bind('/shipments'), metric })), { shipments: rows })));
    await shown();
    const chart = screen.getByRole('group', { name: '条形图：l' });
    const n = (el: Element, a: string) => Number(/^([\d.]+)%$/.exec(el.getAttribute(a)!)![1]);
    return { chart, zero: n(chart.querySelector('.sf-axis')!, 'x1'), rects: [...chart.querySelectorAll('rect')].map((r) => ({ from: n(r, 'x'), width: n(r, 'width'), className: r.getAttribute('class') })) };
  };
  it('draws a loss to the left of the zero line and a gain to the right, to one scale, with the amount beside it', async () => {
    const { chart, zero, rects } = await bars('profit', [{ id: 'a', route: 'r', revenueCents: 0, costCents: 100 }, { id: 'b', route: 'r', revenueCents: 300, costCents: 0 }, { id: 'c', route: 'r', revenueCents: 5, costCents: 5 }]);
    expect(zero).toBe(25);
    expect(rects).toEqual([{ from: 0, width: 25, className: 'sf-bar-loss' }, { from: 25, width: 75, className: 'sf-bar-profit' }, { from: 25, width: 0, className: 'sf-bar-profit' }]);
    expect([...chart.querySelectorAll('.sf-bar-value')].map((v) => v.textContent)).toEqual(['CNY -1.00', 'CNY 3.00', 'CNY 0.00']);
  });
  it('stays finite when every value is zero, and says so when there is no row', async () => {
    const { rects } = await bars('profit', [{ id: 'a', route: 'r', revenueCents: 5, costCents: 5 }]);
    expect(rects).toEqual([{ from: 0, width: 0, className: 'sf-bar-profit' }]);
    cleanup();
    expect((await bars('profit', []).catch(() => null))).toBeNull(); // no row, so no zero line
    expect(within(screen.getByRole('group', { name: '条形图：l' })).getByText('没有符合条件的运单')).toBeTruthy();
  });
});

describe('the block', () => {
  it('while shown keeps its one status line for screen readers only', async () => {
    show(snapshot());
    await shown();
    expect(within(group()).getAllByRole('status')).toHaveLength(1);
    expect(status().classList.contains('surface-sr')).toBe(true);
    // hidden from the eye only: a box of one pixel, not display: none, which would take it from a screen reader too
    const rule = /\n\.surface-sr \{([^}]*)\}/.exec(readFileSync(fileURLToPath(import.meta.url).replace('test/surfaceLook.test.tsx', 'src/styles.css'), 'utf8'))![1];
    expect(rule).toMatch(/position: absolute; width: 1px; height: 1px;/);
    expect(rule).toMatch(/clip-path: inset\(50%\)/);
    expect(rule).not.toMatch(/display|visibility/);
  });
  for (const [words, ev, extra] of [
    ['这个界面无法显示', snapshot(content(all, 'x')), {}],
    ['这个界面的数据已不可用', undefined, { restore: 'unavailable' as const }],
  ] as const) {
    it(`says "${words}" as a visible notice with a decorative icon`, async () => {
      show(ev, extra);
      await said(words);
      expect(status().classList.contains('surface-sr')).toBe(false);
      expect(status().classList.contains('surface-notice')).toBe(true);
      expect(status().querySelector('svg')!.getAttribute('aria-hidden')).toBe('true');
    });
  }
  it('says when the data is from in a time element, in zh-CN', async () => {
    show(snapshot(), { asOf: '2026-12-22T01:02:03Z' });
    await shown();
    const time = group().querySelector('time')!;
    expect(time.getAttribute('datetime')).toBe('2026-12-22T01:02:03.000Z');
    expect(time.textContent).toMatch(/^2026\/12\/2[12] \d{2}:02:03$/);
    expect(time.parentElement!.textContent).toBe(`数据截至 ${time.textContent}`);
  });
  it('a time that cannot be read is not shown, and nothing breaks', async () => {
    show(snapshot(), { asOf: 'soon' });
    await shown();
    expect(group().textContent).not.toContain('数据截至');
  });
  it('holds a place while the history is read', () => {
    show(undefined, { restore: 'loading' });
    const busy = group().querySelector('[aria-busy="true"]')!;
    expect(busy.textContent).toBe('正在读取当时的界面…');
  });
  it('holds a place while the code is loaded', async () => {
    vi.resetModules();
    const { SurfaceBlock: Fresh } = await import('../src/SurfaceBlock.tsx');
    render(<Fresh block={block(snapshot())} />);
    expect(group().querySelector('[aria-busy="true"]')!.textContent).toBe('正在载入界面…');
    await shown();
    expect(group().querySelector('[aria-busy]')).toBeNull();
  });
});

// ------------------------------------------------------------------------------------------------ the rules that must not break
/** every class the surface's code writes: a class that is not here came from somewhere else */
const CLASSES = new Set(['surface', 'surface-bare', 'surface-sr', 'surface-notice', 'surface-bad', 'surface-warn', 'surface-asof', 'surface-skeleton', 'secondary',
  'sf-root', 'sf-column', 'sf-row', 'sf-metrics', 'sf-lone', 'sf-three', 'sf-four', 'sf-card', 'sf-title', 'sf-text', 'sf-metric', 'sf-label', 'sf-value', 'sf-cur', 'sf-note', 'sf-long', 'sf-neg', 'sf-hint',
  'sf-scale', 'sf-scale-line', 'sf-scale-on', 'sf-scale-dot', 'sf-action', 'sf-button', 'sf-table', 'sf-scroll', 'sf-id', 'sf-route', 'sf-num', 'sf-selected', 'sf-sort', 'sf-link', 'sf-empty', 'sf-prompt', 'sf-more',
  'sf-detail', 'sf-key', 'sf-wide', 'sf-fact', 'sf-chart', 'sf-chart-head', 'sf-toggle', 'sf-toggle-words', 'sf-seg', 'sf-on', 'sf-icon', 'sf-legend', 'sf-swatch', 'sf-swatch-revenue', 'sf-swatch-cost', 'sf-swatch-profit',
  'sf-bars', 'sf-bar', 'sf-bar-name', 'sf-bar-value', 'sf-plot', 'sf-grid', 'sf-axis', 'sf-still', 'sf-slider', 'sf-track', 'sf-track-line', 'sf-track-on', 'sf-range', 'sf-ends', 'sf-field', 'sf-number', 'sf-apply', 'sf-do', 'sf-revert', 'sf-refused', 'sf-foot', 'sf-refresh', 'sf-spin', 'sf-bar-revenue', 'sf-bar-cost', 'sf-bar-profit', 'sf-bar-loss']);

/** the elements and attributes of the block, in order, with their values; an accessible name is given back apart */
function structure(root: Element) {
  const marks: string[] = [], names: string[] = [];
  for (const el of [root, ...root.querySelectorAll('*')]) {
    for (const c of el.classList) expect(CLASSES.has(c), `class ${c} on <${el.localName}>`).toBe(true);
    // the renderer's own wrapper says display: contents, a constant of the library; nothing else has a style at all
    if (el.hasAttribute('style')) expect(`${el.localName.startsWith('a2ui-react-')} ${el.getAttribute('style')}`).toBe('true display: contents;');
    for (const a of el.attributes) {
      expect(a.name.startsWith('on'), a.name).toBe(false);
      if (a.name === 'aria-label') names.push(a.value);
    }
    // React's own ids differ from one drawing to the next
    marks.push(`${el.localName} ${[...el.attributes].filter((a) => !['aria-label', 'id', 'aria-labelledby', 'aria-describedby'].includes(a.name)).map((a) => `${a.name}=${a.value}`).join(' ')}`);
  }
  return { marks, names, text: root.textContent! };
}

/** draws all fifteen components with s in every string of the graph and the data, sorted, selected, as charts and then as tables; then again with
 * a target that can be set (D55): set and refused, with something in the field that is no number, being refreshed, and refreshed */
async function drawn(s: string) {
  const row = { id: s, route: s, revenueCents: -1, costCents: 2 };
  const nodes = all.map((n) => ({ ...n, ...(typeof n.label === 'string' ? { label: s } : {}), ...(typeof n.title === 'string' ? { title: s } : {}), ...(typeof n.text === 'string' ? { text: s } : {}) }));
  show(snapshot(content(nodes, { ...data, shipments: [row] })), { asOf: '2026-12-22T01:02:03Z' });
  await shown();
  const grid = screen.getAllByRole('table').find((t) => t.querySelector('tbody button'))!;
  fireEvent.click(within(grid).getByRole('button', { name: '毛利' }));
  fireEvent.click(grid.querySelector('tbody button')!);
  const charts = structure(group());
  for (const b of within(group()).getAllByRole('button', { name: /^切换成表格/ })) fireEvent.click(b);
  const tables = structure(group());
  cleanup();
  const answers = [Promise.reject(Object.assign(new Error(s), { status: 422, code: s })), Promise.reject(Object.assign(new Error(s), { status: 502, code: s })), new Promise<never>(() => {})];
  answers.forEach((a) => a.catch(() => {}));
  const surfaces = { show: () => {}, refresh: () => answers.shift()!, read: () => Promise.reject(new Error(s)), put: () => {} };
  const b = { ...block(snapshot(content(nodes, { ...data, shipments: [row] })), { asOf: '2026-12-22T01:02:03Z' }), bound: { sources: [{ source: s, params: { [s]: s, target: 'member' }, rows: 1 }], ms: 1, inputs: [{ path: '/targetPct', kind: 'int', min: 0, max: 50, note: s }, { path: s, kind: s }], refresh: true } };
  render(<SurfaceBlock block={b} surfaces={surfaces} />);
  await shown();
  const live = [structure(group())];
  fireEvent.change(screen.getByRole('slider'), { target: { value: '41' } });
  fireEvent.click(screen.getAllByRole('button', { name: /^应用/ })[0]);
  await screen.findByRole('alert');
  live.push(structure(group()));
  fireEvent.change(screen.getByRole('spinbutton'), { target: { value: '99' } });
  fireEvent.click(screen.getByRole('button', { name: /刷新/ }));
  await screen.findByText(/^刷新失败/);
  live.push(structure(group()));
  fireEvent.click(screen.getByRole('button', { name: /刷新/ }));
  live.push(structure(group()));
  cleanup();
  return [charts, tables, ...live];
}

describe('a new look breaks no rule: strings are text, never a class, a style or an attribute', () => {
  // The same surface with a harmless word is the measure: every element, class and attribute must be the same, and the text differ in the word
  // only. A string that got into a class is seen even when it is the name of a class of the code.
  const WORD = 'QQQ';
  for (const bad of ['sf-bad', '" onclick="alert(1)', ';color:red', '</style><style>*{display:none}', 'sf-neg surface-sr']) {
    it(JSON.stringify(bad), async () => {
      const plain = await drawn(WORD), odd = await drawn(bad);
      expect(plain[0].text.split(WORD).length - 1).toBeGreaterThan(20);
      odd.forEach((o, i) => {
        expect(o.marks).toEqual(plain[i].marks);
        expect(o.text).toBe(plain[i].text.replaceAll(WORD, bad));
        expect(o.names).toEqual(plain[i].names.map((n) => n.replace(WORD, bad)));
        for (const n of o.names.filter((x) => x.includes(bad))) expect(n).toMatch(/^(金额|比率|目标|明细|复核|条形图|卡片|切换成表格|切换成图表|调整目标|填写目标|应用|还原)：/);
      });
    });
  }
  it('a time that is no time is not written anywhere', async () => {
    show(snapshot(), { asOf: '" onclick="alert(1)' });
    await shown();
    expect(group().querySelector('time')).toBeNull();
    expect(group().outerHTML).not.toContain('alert');
  });
});
