// The fifteen components of the catalog (design 2.5, ADR-0001 D46): pure functions, properties in, elements out. Every string of the graph or
// the data is a React text node and nothing else: no Markdown, link, image, style, class name or attribute is made from one. An accessible name
// is Workspace's fixed words, followed by the component's label only when the label can be shown. The column names are Workspace's.
// How they look is in surface.css and needs no property (D50): a class is a literal written here, chosen by the code or by a checked number, and
// geometry is numbers in SVG attributes.
import { useId } from 'react';
import type { ReactNode } from 'react';
import { formatMoney, formatPercent } from '../format.ts';
import type { Money } from '../format.ts';
import { hasNotShown, shownText } from '../notShown.ts';
import type { Row } from '../check.ts';

/** the most rows of a table and bars of a chart */
export const SHOWN_ROWS = 50;
const CELL = 80;

/** at most max code points */
const clip = (s: string, max: number): string => {
  const points = Array.from(s);
  return points.length > max ? `${points.slice(0, max).join('')}…` : s;
};
const text = (s: string, max = 480): string => clip(shownText(s), max);
/** an accessible name: the fixed word, and the label when it can be shown */
const named = (what: string, label: string): string => (hasNotShown(label) ? what : `${what}：${clip(label, CELL)}`);

const profitOf = (r: Row): bigint => BigInt(r.revenueCents) - BigInt(r.costCents);
export type Filter = 'all' | 'loss';
export type Metric = 'revenue' | 'cost' | 'profit';
export interface Sort { by: 'id' | 'profit'; descending: boolean }
const filtered = (rows: Row[], filter: Filter): Row[] => (filter === 'loss' ? rows.filter((r) => r.revenueCents < r.costCents) : rows);
function sorted(rows: Row[], sort: Sort | null): Row[] {
  if (!sort) return rows;
  const by = (a: Row, b: Row): number => {
    if (sort.by === 'id') return a.id < b.id ? -1 : a.id > b.id ? 1 : 0;
    const d = profitOf(a) - profitOf(b);
    return d < 0n ? -1 : d > 0n ? 1 : 0;
  };
  return rows.slice().sort((a, b) => (sort.descending ? -by(a, b) : by(a, b)));
}

const More = ({ total }: { total: number }) => (total > SHOWN_ROWS ? <p className="sf-more">{`共 ${total} 行，显示前 ${SHOWN_ROWS} 行`}</p> : null);
const Empty = () => <p className="sf-empty">没有符合条件的运单</p>;

/** what formatMoney says after an integer without a currency; a table and a chart say it once, not in every cell */
const NO_CURRENCY = '（最小货币单位，币种未知）';
const short = (value: number | bigint, money: Money | null): string => (money ? formatMoney(value, money) : `${value}`);
const Cell = ({ value, money }: { value: number | bigint; money: Money | null }) => (money ? <Amount value={value} money={money} /> : <>{`${value}`}</>);

/** formatMoney's words in two weights: the currency (or the note that there is none) steps back, the digits stand out; the text is the same */
function Amount({ value, money }: { value: number | bigint; money: Money | null }) {
  const s = formatMoney(value, money);
  const at = money ? s.indexOf(' ') + 1 : s.indexOf('（');
  return money ? <><span className="sf-cur">{s.slice(0, at)}</span>{s.slice(at)}</> : <>{s.slice(0, at)}<span className="sf-note">{s.slice(at)}</span></>;
}

/** a child of a container, and whether it is a metric: metrics that follow each other share a row */
export interface Item { id: string; metric: boolean; node: ReactNode }
function Flow({ items }: { items: Item[] }) {
  const runs: Item[][] = [];
  for (const it of items) {
    const last = runs[runs.length - 1];
    if (it.metric && last?.[0].metric) last.push(it);
    else runs.push([it]);
  }
  return <>{runs.map((run) => (run[0].metric ? <div key={run[0].id} className={`sf-metrics ${across(run.length)}`}>{run.map((it) => it.node)}</div> : run[0].node))}</>;
}
/** a lone metric does not stretch, and no row is left with a single one where three across would do */
const across = (n: number): string => (n === 1 ? 'sf-lone' : n % 3 === 0 || n === 5 ? 'sf-three' : 'sf-four');

export const Column = ({ items }: { items: Item[] }) => <div className="sf-column"><Flow items={items} /></div>;
export const Row_ = ({ items }: { items: Item[] }) => <div className="sf-row">{items.map((it) => it.node)}</div>;
export const Card = ({ title, items }: { title: string; items: Item[] }) => (
  <section className="sf-card" aria-label={named('卡片', title)}><h4 className="sf-title">{text(title)}</h4><Flow items={items} /></section>
);
export const Text = ({ text: value }: { text: string }) => <p className="sf-text">{text(value)}</p>;

/** a value of more characters than this is set smaller, so that no number breaks over two lines */
const LONG = 18;
const Metric_ = ({ what, label, negative = false, long = false, children, below }: { what: string; label: string; negative?: boolean; long?: boolean; children: ReactNode; below?: ReactNode }) => (
  <div className="sf-metric" role="group" aria-label={named(what, label)}>
    <span className="sf-label">{text(label)}</span><span className={`sf-value${negative ? ' sf-neg' : ''}${long ? ' sf-long' : ''}`}>{children}</span>{below}
  </div>
);
export const MoneyMetric = ({ label, value, money }: { label: string; value: number; money: Money | null }) => <Metric_ what="金额" label={label} negative={value < 0} long={money !== null && formatMoney(value, money).length > LONG}><Amount value={value} money={money} /></Metric_>;
export const MarginMetric = ({ label, value }: { label: string; value: number }) => {
  const s = formatPercent(value);
  return <Metric_ what="比率" label={label} negative={value < 0 && s !== '0.0%'}>{s}</Metric_>;
};

/** the range of a target, as the catalog has it */
const TARGET_MAX = 50;
const percent = (part: number): string => `${Number((part * 100).toFixed(2))}%`;
/** a mark every ten: a ruler to read from, not a slider to drag */
const TICKS = [0, 1, 2, 3, 4, 5].map((k) => percent(k / 5));
/** an input of the catalog is shown as what it holds: nothing here can change it yet */
const Target = ({ label, value }: { label: string; value: number }) => {
  const at = percent(Math.min(Math.max(value / TARGET_MAX, 0), 1));
  return (
    <Metric_ what="目标" label={label} below={(
      <>
        <svg className="sf-scale" height={12} aria-hidden="true">
          {TICKS.map((x) => <line key={x} className="sf-scale-line" x1={x} x2={x} y1={7} y2={11} />)}
          <line className="sf-scale-line" x1="0%" x2="100%" y1={6} y2={6} /><line className="sf-scale-on" x1="0%" x2={at} y1={6} y2={6} /><circle className="sf-scale-dot" cx={at} cy={6} r={4} />
        </svg>
        <small className="sf-hint">调整将在后续版本提供</small>
      </>
    )}><span className="sf-cur">目标：</span>{`${value}%`}</Metric_>
  );
};
export const MarginSlider = Target;
export const DynamicForm = Target;

const Action = ({ children }: { children: ReactNode }) => (
  <div className="sf-action"><button type="button" className="sf-button" disabled>{children}</button><small className="sf-hint">操作将在后续版本提供</small></div>
);
export const PreviewButton = ({ label }: { label: string }) => <Action>{text(label)}</Action>;

/** both ways while the column is not sorted, else the way it is */
const SortMark = ({ state }: { state: 'none' | 'ascending' | 'descending' }) => (
  <svg className="sf-icon" width={8} height={12} viewBox="0 0 8 12" aria-hidden="true">
    <path d={state === 'none' ? 'M1 4.5l3-3 3 3M1 7.5l3 3 3-3' : state === 'ascending' ? 'M1 7.5l3-3 3 3' : 'M1 4.5l3 3 3-3'} />
  </svg>
);

interface GridProps {
  sort?: Sort | null;
  onSort?(by: Sort['by']): void;
  selected?: string | null;
  onSelect?(id: string): void;
}

/** the columns are Workspace's words; the order: filter, sort, then the first rows. Under a title of its container the caption is for screen readers. */
function Table({ label, rows, money, sort = null, onSort, selected, onSelect, titled = false }: { label: string; rows: Row[]; money: Money | null; titled?: boolean } & GridProps) {
  const caption = useId(), note = useId();
  const unnamed = !money && rows.length > 0;
  const head = (name: string, number: boolean, by?: Sort['by']) => {
    const state = by && sort?.by === by ? (sort.descending ? 'descending' : 'ascending') : undefined;
    return (
      <th scope="col" className={number ? 'sf-num' : undefined} aria-sort={state}>
        {by && onSort ? <button type="button" className={state ? 'sf-sort sf-on' : 'sf-sort'} onClick={() => onSort(by)}>{name}<SortMark state={state ?? 'none'} /></button> : name}
      </th>
    );
  };
  return (
    <div className="sf-table">
      <div className="sf-scroll" role="region" aria-labelledby={caption} tabIndex={0}>
        <table aria-describedby={unnamed ? note : undefined}>
          <caption id={caption} className={titled ? 'surface-sr' : 'sf-title'}>{text(label)}</caption>
          <thead><tr>{head('运单号', false, 'id')}{head('航线', false)}{head('收入', true)}{head('成本', true)}{head('毛利', true, 'profit')}</tr></thead>
          <tbody>
            {sorted(rows, sort).slice(0, SHOWN_ROWS).map((r, i) => (
              <tr key={i} className={selected === r.id ? 'sf-selected' : undefined}>
                <td className="sf-id">{onSelect ? <button type="button" className="sf-link" aria-pressed={selected === r.id} onClick={() => onSelect(r.id)}>{text(r.id, CELL)}</button> : text(r.id, CELL)}</td>
                <td className="sf-route">{text(r.route, CELL)}</td>
                <td className="sf-num"><Cell value={r.revenueCents} money={money} /></td>
                <td className="sf-num"><Cell value={r.costCents} money={money} /></td>
                <td className={r.revenueCents < r.costCents ? 'sf-num sf-neg' : 'sf-num'}><Cell value={profitOf(r)} money={money} /></td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      {rows.length === 0 && <Empty />}
      {unnamed && <p id={note} className="sf-more">{NO_CURRENCY}</p>}
      <More total={rows.length} />
    </div>
  );
}

export const ShipmentTable = ({ label, rows, filter, money }: { label: string; rows: Row[]; filter: Filter; money: Money | null }) => <Table label={label} rows={filtered(rows, filter)} money={money} />;
export const DataGrid = ({ label, rows, filter, money, ...ui }: { label: string; rows: Row[]; filter: Filter; money: Money | null } & GridProps) => (
  <Table label={label} rows={filtered(rows, filter)} money={money} {...ui} />
);

function Detail({ row, money }: { row: Row; money: Money | null }) {
  const profit = profitOf(row);
  const fields: [string, ReactNode, string][] = [['运单号', text(row.id, CELL), 'sf-key'], ['航线', text(row.route, CELL), 'sf-wide'], ['收入', <Amount value={row.revenueCents} money={money} />, 'sf-fact'],
    ['成本', <Amount value={row.costCents} money={money} />, 'sf-fact'], ['毛利', <Amount value={profit} money={money} />, profit < 0n ? 'sf-fact sf-neg' : 'sf-fact']];
  return <dl className="sf-detail">{fields.map(([k, v, c]) => <div key={k} className={c}><dt>{k}</dt><dd>{v}</dd></div>)}</dl>;
}

export function MasterDetail({ label, rows, money, selected }: { label: string; rows: Row[]; money: Money | null; selected: string | null }) {
  const row = rows.find((r) => r.id === selected);
  return (
    <section className="sf-card" role="group" aria-label={named('明细', label)}>
      <h4 className="sf-title">{text(label)}</h4>
      {row ? <Detail row={row} money={money} /> : <p className="sf-prompt">请先选择运单。</p>}
    </section>
  );
}

export function ApprovalPreview({ label, rows, money, selected }: { label: string; rows: Row[]; money: Money | null; selected: string | null }) {
  const row = rows.find((r) => r.id === selected);
  return (
    <section className="sf-card" role="group" aria-label={named('复核', label)}>
      <h4 className="sf-title">{text(label)}</h4>
      {row ? <Detail row={row} money={money} /> : <p className="sf-prompt">先在数据表格选择运单。</p>}
      <Table label={label} rows={rows} money={money} titled />
      <Action>复核</Action>
    </section>
  );
}

interface Series { name: string; of(r: Row): bigint; bar: string; swatch: string }
const REVENUE: Series = { name: '收入', of: (r) => BigInt(r.revenueCents), bar: 'sf-bar-revenue', swatch: 'sf-swatch sf-swatch-revenue' };
const COST: Series = { name: '成本', of: (r) => BigInt(r.costCents), bar: 'sf-bar-cost', swatch: 'sf-swatch sf-swatch-cost' };
const PROFIT: Series = { name: '毛利', of: profitOf, bar: 'sf-bar-profit', swatch: 'sf-swatch sf-swatch-profit' };
const SERIES: Record<Metric, Series> = { revenue: REVENUE, cost: COST, profit: PROFIT };

/** the round amounts (1, 2 or 5 times a power of ten) that divide the range into at most five, without zero */
function references(lo: number, hi: number): number[] {
  const rough = (hi - lo) / 5;
  const power = 10 ** Math.floor(Math.log10(rough));
  const step = [1, 2, 5, 10].map((m) => m * power).find((x) => x >= rough)!;
  const out: number[] = [];
  for (let k = Math.ceil(lo / step); k * step <= hi && out.length < 6; k++) if (k !== 0) out.push(k * step);
  return out;
}

// Horizontal bars. Each row is a name, an inline SVG and the amounts, in one grid, so the words keep their size whatever the width; across, the
// geometry is percentages computed here. What the row says is the <title> of its SVG; the words beside it repeat that for the eye.
const LINE = 16, PAD = 5, BAR = 9;
/** with more rows than this the bars scroll in their own area, which the keyboard then reaches */
const TALL = 14;
function Bars({ label, rows, money, series }: { label: string; rows: Row[]; money: Money | null; series: Series[] }) {
  const shown = rows.slice(0, SHOWN_ROWS);
  const values = shown.map((r) => series.map((s) => s.of(r)));
  const numbers = values.flat().map(Number);
  const lo = numbers.reduce((m, x) => Math.min(m, x), 0);
  const top = numbers.reduce((m, x) => Math.max(m, x), 0);
  const hi = top === lo ? 1 : top;
  const x = (v: number): string => percent((v - lo) / (hi - lo));
  const lines = references(lo, hi);
  const height = series.length * LINE + 2 * PAD;
  return (
    <div className="sf-bars" role="group" aria-label={named('条形图', label)} tabIndex={shown.length > TALL ? 0 : undefined}>
      {shown.map((r, i) => (
        <div key={i} className="sf-bar">
          <span className="sf-bar-name" aria-hidden="true">{text(r.id, CELL)}</span>
          <svg className="sf-plot" height={height}>
            <title>{`${text(r.id, CELL)} ${series.map((s, k) => `${s.name} ${short(values[i][k], money)}`).join(' ')}`}</title>
            {lines.map((v) => <line key={v} className="sf-grid" x1={x(v)} x2={x(v)} y1={0} y2={height} />)}
            {series.map((s, k) => {
              const v = Number(values[i][k]);
              return <rect key={k} x={x(Math.min(v, 0))} y={PAD + k * LINE + (LINE - BAR) / 2} width={percent(Math.abs(v) / (hi - lo))} height={BAR} rx={2} className={v < 0 ? 'sf-bar-loss' : s.bar} />;
            })}
            <line className="sf-axis" x1={x(0)} x2={x(0)} y1={0} y2={height} />
          </svg>
          <span className="sf-bar-value" aria-hidden="true">
            {values[i].map((v, k) => <span key={k} className={v < 0n ? 'sf-neg' : undefined}><Cell value={v} money={money} /></span>)}
          </span>
        </div>
      ))}
      {shown.length === 0 && <Empty />}
    </div>
  );
}

const ChartIcon = () => <path d="M2 3.5h7M2 7h10M2 10.5h5" />;
const TableIcon = () => <path d="M2 2.5h10v9H2zM2 5.5h10M6 5.5v6" />;
/** one button in two halves: the half in force is raised, the words say what a press does */
const Toggle = ({ label, asTable, onToggle }: { label: string; asTable: boolean; onToggle(): void }) => {
  const words = asTable ? '切换成图表' : '切换成表格';
  return (
    <button type="button" className="sf-toggle" aria-label={named(words, label)} onClick={onToggle}>
      <span className="sf-toggle-words">{words}</span>
      <span className={asTable ? 'sf-seg' : 'sf-seg sf-on'} aria-hidden="true"><svg className="sf-icon" width={14} height={14}><ChartIcon /></svg></span>
      <span className={asTable ? 'sf-seg sf-on' : 'sf-seg'} aria-hidden="true"><svg className="sf-icon" width={14} height={14}><TableIcon /></svg></span>
    </button>
  );
};

interface ChartProps { label: string; rows: Row[]; money: Money | null; asTable: boolean; onToggle(): void }
function Chart({ label, rows, money, asTable, onToggle, series }: ChartProps & { series: Series[] }) {
  return (
    <div className="sf-chart">
      <div className="sf-chart-head"><h4 className="sf-title">{text(label)}</h4><Toggle label={label} asTable={asTable} onToggle={onToggle} /></div>
      {asTable ? <Table label={label} rows={rows} money={money} titled /> : (
        <>
          <p className="sf-legend">
            {series.map((s, k) => <span key={s.name}>{k > 0 && <span className="surface-sr"> · </span>}<span className={s.swatch} aria-hidden="true" />{s.name}</span>)}
            {!money && <span>{NO_CURRENCY}</span>}
          </p>
          <Bars label={label} rows={rows} money={money} series={series} />
          <More total={rows.length} />
        </>
      )}
    </div>
  );
}
export const RevenueChart = (p: ChartProps) => <Chart {...p} series={[REVENUE, COST]} />;
export const MetricChart = ({ metric, ...p }: ChartProps & { metric: Metric }) => <Chart {...p} series={[SERIES[metric]]} />;
