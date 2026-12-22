// The fifteen components of the catalog (design 2.5, ADR-0001 D46): pure functions, properties in, elements out. Every string of the graph or
// the data is a React text node and nothing else: no Markdown, link, image, style, class name or attribute is made from one. An accessible name
// is Workspace's fixed words, followed by the component's label only when the label can be shown. The column names are Workspace's.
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

const More = ({ total }: { total: number }) => (total > SHOWN_ROWS ? <p className="muted">{`共 ${total} 行，显示前 ${SHOWN_ROWS} 行`}</p> : null);

export const Column = ({ children }: { children: ReactNode }) => <div className="sf-column">{children}</div>;
export const Row_ = ({ children }: { children: ReactNode }) => <div className="sf-row">{children}</div>;
export const Card = ({ title, children }: { title: string; children: ReactNode }) => (
  <section className="sf-card" aria-label={named('卡片', title)}><h4>{text(title)}</h4>{children}</section>
);
export const Text = ({ text: value }: { text: string }) => <p>{text(value)}</p>;

const Metric_ = ({ what, label, value }: { what: string; label: string; value: string }) => (
  <div className="sf-metric" role="group" aria-label={named(what, label)}><span className="muted">{text(label)}</span><span className="sf-value">{value}</span></div>
);
export const MoneyMetric = ({ label, value, money }: { label: string; value: number; money: Money | null }) => <Metric_ what="金额" label={label} value={formatMoney(value, money)} />;
export const MarginMetric = ({ label, value }: { label: string; value: number }) => <Metric_ what="比率" label={label} value={formatPercent(value)} />;

/** an input of the catalog is shown as what it holds: nothing here can change it yet */
const Target = ({ label, value }: { label: string; value: number }) => (
  <div className="sf-metric" role="group" aria-label={named('目标', label)}>
    <span className="muted">{text(label)}</span><span className="sf-value">{`目标：${value}%`}</span><small className="muted">调整将在后续版本提供</small>
  </div>
);
export const MarginSlider = Target;
export const DynamicForm = Target;

export const PreviewButton = ({ label }: { label: string }) => (
  <div className="sf-action"><button type="button" disabled>{text(label)}</button><small className="muted">操作将在后续版本提供</small></div>
);

interface GridProps {
  sort?: Sort | null;
  onSort?(by: Sort['by']): void;
  selected?: string | null;
  onSelect?(id: string): void;
}

/** the columns are Workspace's words; the order: filter, sort, then the first rows */
function Table({ label, rows, money, sort = null, onSort, selected, onSelect }: { label: string; rows: Row[]; money: Money | null } & GridProps) {
  const head = (name: string, by?: Sort['by']) => (
    <th scope="col" aria-sort={by && sort?.by === by ? (sort.descending ? 'descending' : 'ascending') : undefined}>
      {by && onSort ? <button type="button" className="ghost" onClick={() => onSort(by)}>{name}</button> : name}
    </th>
  );
  return (
    <div className="sf-table">
      <table>
        <caption>{text(label)}</caption>
        <thead><tr>{head('运单号', 'id')}{head('航线')}{head('收入')}{head('成本')}{head('毛利', 'profit')}</tr></thead>
        <tbody>
          {sorted(rows, sort).slice(0, SHOWN_ROWS).map((r, i) => (
            <tr key={i} className={selected === r.id ? 'sf-selected' : undefined}>
              <td>{onSelect ? <button type="button" className="ghost" aria-pressed={selected === r.id} onClick={() => onSelect(r.id)}>{text(r.id, CELL)}</button> : text(r.id, CELL)}</td>
              <td>{text(r.route, CELL)}</td>
              <td className="sf-num">{formatMoney(r.revenueCents, money)}</td>
              <td className="sf-num">{formatMoney(r.costCents, money)}</td>
              <td className={`sf-num ${r.revenueCents < r.costCents ? 'sf-loss' : ''}`}>{formatMoney(profitOf(r), money)}</td>
            </tr>
          ))}
        </tbody>
      </table>
      <More total={rows.length} />
    </div>
  );
}

export const ShipmentTable = ({ label, rows, filter, money }: { label: string; rows: Row[]; filter: Filter; money: Money | null }) => <Table label={label} rows={filtered(rows, filter)} money={money} />;
export const DataGrid = ({ label, rows, filter, money, ...ui }: { label: string; rows: Row[]; filter: Filter; money: Money | null } & GridProps) => (
  <Table label={label} rows={filtered(rows, filter)} money={money} {...ui} />
);

function Detail({ row, money }: { row: Row; money: Money | null }) {
  const fields: [string, string][] = [['运单号', text(row.id, CELL)], ['航线', text(row.route, CELL)], ['收入', formatMoney(row.revenueCents, money)],
    ['成本', formatMoney(row.costCents, money)], ['毛利', formatMoney(profitOf(row), money)]];
  return <dl className="sf-detail">{fields.map(([k, v]) => <div key={k}><dt>{k}</dt><dd>{v}</dd></div>)}</dl>;
}

export function MasterDetail({ label, rows, money, selected }: { label: string; rows: Row[]; money: Money | null; selected: string | null }) {
  const row = rows.find((r) => r.id === selected);
  return (
    <section className="sf-card" role="group" aria-label={named('明细', label)}>
      <h4>{text(label)}</h4>
      {row ? <Detail row={row} money={money} /> : <p className="muted">请先选择运单。</p>}
    </section>
  );
}

export function ApprovalPreview({ label, rows, money, selected }: { label: string; rows: Row[]; money: Money | null; selected: string | null }) {
  const row = rows.find((r) => r.id === selected);
  return (
    <section className="sf-card" role="group" aria-label={named('复核', label)}>
      {row ? <Detail row={row} money={money} /> : <p className="muted">先在数据表格选择运单。</p>}
      <Table label={label} rows={rows} money={money} />
      <div className="sf-action"><button type="button" disabled>复核</button><small className="muted">操作将在后续版本提供</small></div>
    </section>
  );
}

interface Series { name: string; of(r: Row): bigint; className: string }
const REVENUE: Series = { name: '收入', of: (r) => BigInt(r.revenueCents), className: 'sf-bar-revenue' };
const COST: Series = { name: '成本', of: (r) => BigInt(r.costCents), className: 'sf-bar-cost' };
const PROFIT: Series = { name: '毛利', of: profitOf, className: 'sf-bar-profit' };
const SERIES: Record<Metric, Series> = { revenue: REVENUE, cost: COST, profit: PROFIT };

// Horizontal bars in inline SVG. A value's text is the bar's <title>; the geometry is numbers computed here.
const WIDTH = 420, LEFT = 110, MID = LEFT + (WIDTH - LEFT) / 2, BAR = 8, GAP = 6;
function Bars({ rows, money, series }: { rows: Row[]; money: Money | null; series: Series[] }) {
  const shown = rows.slice(0, SHOWN_ROWS);
  const values = shown.map((r) => series.map((s) => s.of(r)));
  const signed = values.some((v) => v.some((x) => x < 0n));
  const max = values.reduce((m, v) => v.reduce((n, x) => Math.max(n, Math.abs(Number(x))), m), 1);
  const zero = signed ? MID : LEFT;
  const span = WIDTH - zero;
  const step = series.length * BAR + GAP;
  return (
    <>
      {shown.map((r, i) => (
        <g key={i}>
          <title>{`${text(r.id, CELL)} ${series.map((s, k) => `${s.name} ${formatMoney(values[i][k], money)}`).join(' ')}`}</title>
          <text x={0} y={i * step + BAR} className="sf-bar-name">{text(r.id, 16)}</text>
          {series.map((s, k) => {
            const v = Number(values[i][k]);
            const w = (Math.abs(v) / max) * span;
            return <rect key={k} x={v < 0 ? zero - w : zero} y={i * step + k * BAR} width={w} height={BAR - 1} className={v < 0 ? 'sf-bar-loss' : s.className} />;
          })}
        </g>
      ))}
    </>
  );
}

interface ChartProps { label: string; rows: Row[]; money: Money | null; asTable: boolean; onToggle(): void }
function Chart({ label, rows, money, asTable, onToggle, series }: ChartProps & { series: Series[] }) {
  const toggle = asTable ? '切换成图表' : '切换成表格';
  const height = Math.max(1, Math.min(rows.length, SHOWN_ROWS)) * (series.length * BAR + GAP);
  return (
    <div className="sf-chart">
      <div className="sf-chart-head"><h4>{text(label)}</h4><button type="button" className="ghost" aria-label={named(toggle, label)} onClick={onToggle}>{toggle}</button></div>
      {asTable ? <Table label={label} rows={rows} money={money} /> : (
        <>
          <p className="muted">{series.map((s) => s.name).join(' · ')}</p>
          <svg role="group" aria-label={named('条形图', label)} viewBox={`0 0 ${WIDTH} ${height}`} width="100%">
            <Bars rows={rows} money={money} series={series} />
          </svg>
          <More total={rows.length} />
        </>
      )}
    </div>
  );
}
export const RevenueChart = (p: ChartProps) => <Chart {...p} series={[REVENUE, COST]} />;
export const MetricChart = ({ metric, ...p }: ChartProps & { metric: Metric }) => <Chart {...p} series={[SERIES[metric]]} />;
