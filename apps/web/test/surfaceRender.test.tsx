// The surface as a member sees it: only text (R1, R2), nothing leaves the browser (R8), nothing stays outside memory (R9), one processor per
// snapshot (R14), a failure stays inside the block (R15), roles and names (R18), bounded size (R20).
import { StrictMode } from 'react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { render, screen, fireEvent, waitFor, within, cleanup } from '@testing-library/react';
import { MessageProcessor } from '@a2ui/web_core';
import { SurfaceBlock } from '../src/SurfaceBlock.tsx';
import { createProcessor } from '../src/surface/render/adapter.tsx';
import { UNSHOWABLE } from '../src/surface/notShown.ts';
import { all, bind, column, content, data, node, rows, snapshot, SID } from './surfaceFixtures.ts';
import type { Obj } from './surfaceFixtures.ts';

vi.mock('../src/surface/render/components.tsx', async (actual) => {
  const real = await actual<typeof import('../src/surface/render/components.tsx')>();
  const { useLayoutEffect, createElement } = await import('react');
  const flags = globalThis as { boom?: 'render' | 'late' };
  return {
    ...real,
    Text: (p: { text: string }) => {
      if (flags.boom === 'render') throw new Error('component failed');
      useLayoutEffect(() => {
        // an error a boundary cannot catch: the browser reports it to the window
        if (flags.boom === 'late') window.dispatchEvent(new ErrorEvent('error', { error: new Error('effect failed'), cancelable: true }));
      });
      return createElement(real.Text, p);
    },
  };
});
afterEach(() => { (globalThis as { boom?: string }).boom = undefined; vi.restoreAllMocks(); });

const block = (ev: Obj & { type: string }, asOf?: string) => ({ kind: 'surface' as const, runId: 'ws_1', event: ev, asOf });
const show = (ev: Obj & { type: string }, asOf?: string) => render(<SurfaceBlock block={block(ev, asOf)} />);
const group = () => screen.getByRole('group', { name: '界面' });
const shown = () => waitFor(() => expect(within(group()).getByRole('status').textContent).toBe('界面已显示'));
const failed = () => waitFor(() => expect(within(group()).getByRole('status').textContent).toBe('这个界面无法显示'));
const texts = (s: string) => (document.body.textContent ?? '').includes(s);

describe('a whole surface', () => {
  it('shows all fifteen components with the data, money with its currency', async () => {
    show(snapshot());
    await shown();
    const money = screen.getByRole('group', { name: '金额：总收入' });
    expect(money.textContent).toContain('CNY 1,151,316.13');
    expect(screen.getByRole('group', { name: '比率：毛利率' }).textContent).toContain('%');
    expect(texts('以下为亏损运单')).toBe(true);
    expect(texts('目标：22%')).toBe(true);
    const loss = screen.getByRole('table', { name: '运单表' });
    expect(within(loss).getAllByRole('columnheader').map((h) => h.textContent)).toEqual(['运单号', '航线', '收入', '成本', '毛利']);
    expect(within(loss).getAllByRole('row')).toHaveLength(2); // the header and the one loss
    expect(within(screen.getByRole('table', { name: /全部运单/ })).getAllByRole('row')).toHaveLength(3);
    expect(document.querySelector('input, select, textarea, a, img, iframe')).toBeNull();
    expect(screen.getAllByText('调整将在后续版本提供')).toHaveLength(2);
    for (const name of ['预览目标', '复核']) {
      const b = screen.getAllByRole('button', { name: new RegExp(name) }) as HTMLButtonElement[];
      expect(b.every((x) => x.disabled)).toBe(true);
    }
    expect(screen.getAllByText('操作将在后续版本提供')).toHaveLength(2);
  });

  it('sorts and selects in the browser only, and the selection is shared by the grid, the detail and the approval', async () => {
    show(snapshot());
    await shown();
    const grid = screen.getByRole('table', { name: /全部运单/ });
    expect(texts('请先选择运单。')).toBe(true);
    const first = () => within(grid).getAllByRole('row')[1].textContent;
    fireEvent.click(within(grid).getByRole('button', { name: '毛利' }));
    expect(first()).toContain('SH-1');
    fireEvent.click(within(grid).getByRole('button', { name: '毛利' }));
    expect(first()).toContain('SH-2');
    fireEvent.click(within(grid).getByRole('button', { name: 'SH-1' }));
    expect(screen.getByRole('group', { name: '明细：运单明细' }).textContent).toContain('CNY -3,000.00');
    expect(screen.getByRole('group', { name: '复核：复核' }).textContent).toContain('SH-1');
  });

  it('charts have a bar per row with a text alternative, and switch to a table', async () => {
    show(snapshot());
    await shown();
    const chart = screen.getByRole('group', { name: '条形图：毛利图' });
    expect([...chart.querySelectorAll('title')].map((t) => t.textContent)).toEqual(['SH-1 毛利 CNY -3,000.00', 'SH-2 毛利 CNY 500,000.00']);
    fireEvent.click(screen.getByRole('button', { name: '切换成表格：毛利图' }));
    expect(screen.getByRole('table', { name: '毛利图' })).toBeTruthy();
  });

  it('is shown the same under StrictMode, as the shell is rendered', async () => {
    render(<StrictMode><SurfaceBlock block={block(snapshot())} /></StrictMode>);
    await shown();
    expect(screen.getByRole('group', { name: '金额：总收入' }).textContent).toContain('CNY 1,151,316.13');
    expect(screen.getAllByRole('table').length).toBeGreaterThan(0);
  });

  it('says when the data is from, once the run has ended, and not before', async () => {
    show(snapshot());
    await shown();
    expect(texts('数据截至')).toBe(false);
    cleanup();
    show(snapshot(), '2026-12-22T01:02:03Z');
    await shown();
    expect(group().querySelector('.surface-asof')!.textContent).toBe(`数据截至 ${new Date('2026-12-22T01:02:03Z').toLocaleString('zh-CN', { year: 'numeric', month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', second: '2-digit', hourCycle: 'h23' })}`);
  });

  it('without a currency shows the integers as they are and says so', async () => {
    show(snapshot(content(all, data, {})));
    await shown();
    expect(screen.getByRole('group', { name: '金额：总收入' }).textContent).toContain('115131613（最小货币单位，币种未知）');
  });

  it('a graph of interactive components only shows read-only values', async () => {
    show(snapshot(content(column(node('a', 'MarginSlider', { label: '目标', value: bind('/targetPct') })), { targetPct: 7 })));
    await shown();
    expect(texts('目标：7%')).toBe(true);
  });
});

const EVIL = '<img src=x onerror="window.pwned=1"> [link](javascript:alert(1)) **bold** <a href="javascript:alert(1)">a</a>';
const stringCases: [string, Obj[], unknown][] = [
  ['Text.text', column(node('a', 'Text', { text: EVIL })), {}],
  ['Card.title', column(node('a', 'Card', { title: EVIL, children: ['b'] }), ), {}],
  ['MoneyMetric.label', column(node('a', 'MoneyMetric', { label: EVIL, value: bind('/gapCents') })), data],
  ['MarginMetric.label', column(node('a', 'MarginMetric', { label: EVIL, value: bind('/marginPct') })), data],
  ['MarginSlider.label', column(node('a', 'MarginSlider', { label: EVIL, value: bind('/targetPct') })), data],
  ['DynamicForm.label', column(node('a', 'DynamicForm', { label: EVIL, value: bind('/targetPct') })), data],
  ['PreviewButton.label', column(node('a', 'PreviewButton', { label: EVIL, action: 'previewTarget' })), {}],
  ...['ShipmentTable', 'DataGrid', 'MasterDetail', 'RevenueChart', 'MetricChart', 'ApprovalPreview'].map((c): [string, Obj[], unknown] => {
    const extra: Obj = c === 'ShipmentTable' || c === 'DataGrid' ? { filter: 'all' } : c === 'MetricChart' ? { metric: 'cost' } : c === 'ApprovalPreview' ? { action: 'previewReview' } : {};
    return [`${c}.label and row strings`, column(node('a', c, { label: EVIL, rows: bind('/shipments'), ...extra })), { shipments: [{ id: EVIL, route: EVIL, revenueCents: 1, costCents: 2 }] }];
  }),
];
// Card needs its child node beside it
stringCases[1][1] = [node('root', 'Column', { children: ['a'] }), node('a', 'Card', { title: EVIL, children: ['b'] }), node('b', 'Text', { text: 'x' })];

function onlyText(root: Element) {
  expect(root.querySelector('img, a, script, iframe, strong, b, em, object, embed')).toBeNull();
  for (const el of root.querySelectorAll('*')) {
    for (const a of el.attributes) {
      expect(a.name.startsWith('on')).toBe(false);
      expect(['href', 'src', 'srcdoc', 'action', 'formaction'].includes(a.name)).toBe(false);
      if (a.name !== 'aria-label') expect(`${a.name}=${a.value}`).not.toMatch(/img|javascript|bold/);
      else if (/img|javascript|bold/.test(a.value)) expect(a.value).toMatch(/^(金额|比率|目标|按钮|明细|复核|条形图|卡片|切换成表格|切换成图表)：/);
    }
  }
}

describe('strings are text and nothing else (R1)', () => {
  for (const [name, nodes, value] of stringCases) {
    it(`${name} with markup, Markdown and a javascript address`, async () => {
      show(snapshot(content(nodes, value)));
      await shown();
      onlyText(group());
      expect(group().textContent).toContain(name.includes('Chart') && !name.includes('label') ? '' : '<img src=x');
      if (name.endsWith('row strings')) fireEvent.click(screen.queryAllByRole('button', { name: /切换成表格/ })[0] ?? group());
      onlyText(group());
    });
  }
});

describe('characters that are not shown (R2)', () => {
  const hidden: [string, number][] = [['a right-to-left override', 0x202e], ['a zero width space', 0x200b], ['a variation selector', 0xfe0f], ['a Hangul filler', 0x3164], ['a tag character', 0xe0041]];
  for (const [name, cp] of hidden) {
    it(`a string with ${name} is replaced, wherever it stands`, async () => {
      const bad = `pay${String.fromCodePoint(cp)}load`;
      show(snapshot(content(column(node('a', 'Text', { text: bad }), node('b', 'MoneyMetric', { label: bad, value: bind('/gapCents') }),
        node('c', 'ShipmentTable', { label: bad, rows: bind('/shipments'), filter: 'all' }), node('d', 'MetricChart', { label: 'm', rows: bind('/shipments'), metric: 'cost' })),
      { gapCents: 1, shipments: [{ id: bad, route: bad, revenueCents: 1, costCents: 2 }] })));
      await shown();
      expect(document.body.innerHTML).not.toContain(String.fromCodePoint(cp));
      expect(document.body.textContent!.split(UNSHOWABLE).length).toBeGreaterThan(5);
    });
  }
});

describe('nothing leaves the browser (R8)', () => {
  it('using every control makes no request, and the processor\'s outbound listener does nothing', async () => {
    const fetchSpy = vi.fn(async () => new Response(''));
    vi.stubGlobal('fetch', fetchSpy);
    const open = vi.spyOn(XMLHttpRequest.prototype, 'open');
    const beacon = vi.fn();
    Object.defineProperty(navigator, 'sendBeacon', { value: beacon, configurable: true });
    show(snapshot());
    await shown();
    for (const b of within(group()).getAllByRole('button')) fireEvent.click(b);
    const p = createProcessor();
    p.processMessages(structuredClone((snapshot().content as { a2ui_operations: never[] }).a2ui_operations));
    await p.model.surfacesMap.get(SID)!.dispatchAction({ event: { name: 'previewTarget', context: {} } } as never, 'root');
    await p.model.surfacesMap.get(SID)!.dispatchError({ code: 'X', message: 'y' } as never);
    p.dispose();
    await new Promise((r) => setTimeout(r, 0));
    expect([fetchSpy.mock.calls.length, open.mock.calls.length, beacon.mock.calls.length]).toEqual([0, 0, 0]);
    vi.unstubAllGlobals();
  });
});

describe('the data stays in memory (R9)', () => {
  it('after showing, failing and leaving, no storage holds it and the console never received it', async () => {
    const seen: unknown[] = [];
    for (const m of ['log', 'info', 'warn', 'error', 'debug', 'trace', 'dir', 'table'] as const) vi.spyOn(console, m).mockImplementation((...a: unknown[]) => { seen.push(...a); });
    const secret = { ...data, shipments: [{ id: 'SECRET-JOB', route: 'SECRET-ROUTE', revenueCents: 424242, costCents: 1 }] };
    const view = show(snapshot(content(all, secret)));
    await shown();
    view.unmount();
    show(snapshot(content(all, { ...secret, profitCents: 'SECRET-BAD' })));
    await failed();
    cleanup();
    (globalThis as { boom?: string }).boom = 'render';
    show(snapshot(content(all, secret)));
    await failed();
    const dump = [localStorage, sessionStorage].map((s) => JSON.stringify({ ...s })).join() + seen.map((a) => (a instanceof Error ? a.stack + a.message : (() => { try { return JSON.stringify(a); } catch { return String(a); } })())).join();
    expect(dump).not.toMatch(/SECRET|424242|4,242\.42/);
  });
});

describe('one processor per snapshot (R14)', () => {
  it('a second snapshot with the same surface id is shown in place of the first', async () => {
    const v = render(<SurfaceBlock block={block(snapshot(content(all, { ...data, revenueCents: 100 })))} />);
    await shown();
    expect(screen.getByRole('group', { name: '金额：总收入' }).textContent).toContain('CNY 1.00');
    v.rerender(<SurfaceBlock block={block(snapshot(content(all, { ...data, revenueCents: 200 })))} />);
    await waitFor(() => expect(screen.getByRole('group', { name: '金额：总收入' }).textContent).toContain('CNY 2.00'));
    await shown();
  });
  it('a hundred snapshots define no new elements', async () => {
    const v = render(<SurfaceBlock block={block(snapshot())} />);
    await shown();
    const define = vi.spyOn(customElements, 'define');
    for (let i = 1; i <= 100; i++) v.rerender(<SurfaceBlock block={block(snapshot(content(all, { ...data, revenueCents: i * 100 })))} />);
    await waitFor(() => expect(screen.getByRole('group', { name: '金额：总收入' }).textContent).toContain('CNY 100.00'));
    expect(define.mock.calls.length).toBe(0);
  });
});

describe('a failure stays in its block (R15)', () => {
  const around = (ev: Obj & { type: string }) => render(<><p>对话还在</p><SurfaceBlock block={block(ev)} /></>);
  const still = () => expect(screen.getByText('对话还在')).toBeTruthy();
  it('a component that throws', async () => {
    vi.spyOn(console, 'error').mockImplementation(() => {});
    (globalThis as { boom?: string }).boom = 'render';
    around(snapshot());
    await failed();
    still();
  });
  it('an error reported to the window while the surface is mounted', async () => {
    (globalThis as { boom?: string }).boom = 'late';
    around(snapshot());
    await failed();
    still();
  });
  it('a processor that throws', async () => {
    vi.spyOn(MessageProcessor.prototype, 'processMessages').mockImplementation(() => { throw new Error('refused'); });
    around(snapshot());
    await failed();
    still();
  });
  it('a surface that cannot be validated', async () => {
    around(snapshot(content(all, 'x')));
    await failed();
    still();
  });
});

describe('roles and names (R18)', () => {
  it('a named group that is not read out as it fills, with one status line', async () => {
    show(snapshot());
    await shown();
    expect(group().getAttribute('aria-live')).toBe('off');
    expect(within(group()).getAllByRole('status')).toHaveLength(1);
    for (const t of screen.getAllByRole('table')) {
      expect(t.querySelector('caption')!.textContent).not.toBe('');
      expect([...t.querySelectorAll('thead th')].every((th) => th.getAttribute('scope') === 'col')).toBe(true);
    }
    expect(document.body.textContent).not.toMatch(/NaN|undefined|\[object/);
  });
});

describe('a large snapshot (R20)', () => {
  it('the largest legal shape renders at most 50 rows and 50 bars each, within a bound of elements', async () => {
    const kinds = ['DataGrid', 'ShipmentTable', 'RevenueChart', 'MasterDetail'];
    const leaves = Array.from({ length: 4 }, (_, g) => Array.from({ length: 8 }, (_x, i) => {
      const c = kinds[i % kinds.length];
      return node(`n${g}_${i}`, c, { label: '长'.repeat(480), rows: bind('/shipments'), ...(c === 'DataGrid' || c === 'ShipmentTable' ? { filter: 'all' } : {}) });
    }));
    const nodes = [node('root', 'Column', { children: ['c0', 'c1', 'c2', 'c3'] }), ...leaves.map((l, g) => node(`c${g}`, 'Column', { children: l.map((x) => x.id) })), ...leaves.flat()];
    const many = Array.from({ length: 1000 }, (_, i) => ({ id: `JOB-${i}`, route: '远'.repeat(40), revenueCents: i, costCents: 1 }));
    show(snapshot(content(nodes, { shipments: many })));
    await shown();
    expect(screen.getAllByText('共 1000 行，显示前 50 行').length).toBeGreaterThanOrEqual(24);
    expect(group().querySelectorAll('tbody tr').length).toBeLessThanOrEqual(16 * 50);
    expect(group().querySelectorAll('rect').length).toBeLessThanOrEqual(8 * 100);
    expect(group().querySelectorAll('*').length).toBeLessThan(32 * 50 * 12);
  }, 60_000);
  it('long data strings are clipped', async () => {
    show(snapshot(content(column(node('a', 'ShipmentTable', { label: 'l', rows: bind('/shipments'), filter: 'all' })), { shipments: [{ ...rows[0], route: 'r'.repeat(5000) }] })));
    await shown();
    expect(group().textContent!.length).toBeLessThan(600);
  });
});
