// The fifteen components of the catalog (design 2.5, ADR-0001 D46): pure functions, properties in, elements out. Every string of the graph or
// the data is a React text node and nothing else: no Markdown, link, image, style, class name or attribute is made from one. An accessible name
// is Workspace's fixed words, followed by the component's label only when the label can be shown. The column names are Workspace's.
// How they look is in surface.css and needs no property (D50): a class is a literal written here, chosen by the code or by a checked number, and
// geometry is numbers in SVG attributes.
import { useId, useState } from 'react';
import type { ReactNode } from 'react';
import { formatMoney, formatPercent } from '../format.ts';
import type { Money } from '../format.ts';
import { hasNotShown, shownText } from '../notShown.ts';
import { TARGET_MAX } from '../check.ts';
import type { Range, Row } from '../check.ts';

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

const percent = (part: number): string => `${Number((part * 100).toFixed(2))}%`;
/** a mark every ten: a ruler to read from, not a slider to drag */
const TICKS = [0, 1, 2, 3, 4, 5].map((k) => percent(k / 5));
/** an input of the catalog that nothing here can change is shown as what it holds */
const ReadOnlyTarget = ({ label, value }: { label: string; value: number }) => {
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

/** a parameter the member may set (D55): its range, the value not applied, and what is known of the last try. Every number here is a checked one. */
export interface TargetInput extends Range { pending?: number; busy: boolean; mine: boolean; refused: boolean; onSet(value: number | undefined): void; onApply(): void; back?: { mine: boolean; onBack(): void } }
export interface TargetProps { label: string; value: number; input?: TargetInput }

/** A button that asks for data. Out of use it is aria-disabled, not disabled: a disabled button would drop the keyboard's place while its own request runs. */
export const Ask = ({ className, name, off, mine, onClick, children }: { className: string; name?: string; off: boolean; mine: boolean; onClick(): void; children: ReactNode }) => (
  <button type="button" className={className} aria-label={name} aria-disabled={off} aria-busy={mine} onClick={() => { if (!off) onClick(); }}>
    {mine && <svg className="sf-icon sf-spin" width={14} height={14} viewBox="0 0 14 14" aria-hidden="true"><path d="M12 7a5 5 0 1 1-5-5" /></svg>}{children}
  </button>
);

/** what stands under a control: 应用, 还原 once a value of the member's is in the data, and beside them what there is to say */
function Apply({ label, value, input, id, wrong }: { label: string; value: number; input: TargetInput; id: string; wrong?: string }) {
  const { pending, refused, back } = input;
  return (
    <div className="sf-apply">
      <Ask className="sf-do" name={named('应用', label)} off={input.busy || pending === undefined} mine={input.mine} onClick={input.onApply}>应用</Ask>
      {back && <Ask className="sf-do sf-revert" name={named('还原', label)} off={input.busy} mine={back.mine} onClick={back.onBack}>还原</Ask>}
      {refused ? <span id={id} className="sf-refused" role="alert">这个值不能用</span> : <span id={id} className={wrong ? 'sf-refused' : 'sf-hint'}>{wrong ?? (pending === undefined ? '' : `当前数据按 ${value}%`)}</span>}
    </div>
  );
}

export function MarginSlider({ label, value, input }: TargetProps) {
  const note = useId();
  if (!input) return <ReadOnlyTarget label={label} value={value} />;
  const { min, max } = input, now = input.pending ?? value;
  const x = (v: number): string => percent(Math.min(Math.max((v - min) / (max - min || 1), 0), 1));
  const tens = Array.from({ length: Math.floor(max / 10) - Math.ceil(min / 10) + 1 }, (_, k) => (Math.ceil(min / 10) + k) * 10);
  // the native range input lies, unpainted, over its picture: it takes the pointer and the keyboard, and the picture is the same in every browser
  return (
    <Metric_ what="目标" label={label} below={(
      <>
        <div className="sf-slider">
          <svg className="sf-track" height={24} aria-hidden="true">
            {tens.map((v) => <line key={v} className="sf-scale-line" x1={x(v)} x2={x(v)} y1={18} y2={22} />)}
            <line className="sf-track-line" x1="0%" x2="100%" y1={12} y2={12} /><line className="sf-track-on" x1="0%" x2={x(now)} y1={12} y2={12} /><circle className="sf-scale-dot" cx={x(now)} cy={12} r={8} />
          </svg>
          <input type="range" className="sf-range" aria-label={named('调整目标', label)} min={min} max={max} step={1} value={now} aria-valuetext={`${now}%`} aria-invalid={input.refused || undefined} aria-describedby={note}
            onChange={(e) => input.onSet(Number(e.target.value))} />
        </div>
        <div className="sf-ends" aria-hidden="true"><span>{`${min}%`}</span><span>{`${max}%`}</span></div>
        <Apply label={label} value={value} input={input} id={note} />
      </>
    )}><span className="sf-cur">目标：</span>{`${now}%`}</Metric_>
  );
}

export function DynamicForm({ label, value, input }: TargetProps) {
  const note = useId();
  const [draft, setDraft] = useState<string | null>(null); // what is typed while it is not a value: the value before it is withdrawn
  if (!input) return <ReadOnlyTarget label={label} value={value} />;
  const { min, max, pending } = input;
  if (draft !== null && pending !== undefined) setDraft(null); // set since, by another control
  const type = (typed: string) => {
    const n = /^\d{1,3}$/.test(typed) ? Number(typed) : NaN, good = n >= min && n <= max;
    setDraft(good ? null : typed);
    input.onSet(good ? n : undefined);
  };
  const wrong = draft === null ? undefined : `请填 ${min} 到 ${max} 的整数`;
  return (
    <Metric_ what="目标" label={label} below={(
      <>
        <div className="sf-field">
          <input type="number" className="sf-number" aria-label={named('填写目标', label)} min={min} max={max} step={1} value={draft ?? `${pending ?? value}`} aria-invalid={input.refused || wrong !== undefined || undefined} aria-describedby={note}
            onChange={(e) => type(e.target.value)} onKeyDown={(e) => { if (e.key === 'Enter' && pending !== undefined && !input.busy) input.onApply(); }} />
          <span aria-hidden="true">%</span><span className="sf-hint" aria-hidden="true">{`${min}–${max}`}</span>
        </div>
        <Apply label={label} value={value} input={input} id={note} wrong={wrong} />
      </>
    )}><span className="sf-cur">目标：</span>{`${pending ?? value}%`}</Metric_>
  );
}

const Action = ({ children }: { children: ReactNode }) => (
  <div className="sf-action"><button type="button" className="sf-button" disabled>{children}</button><small className="sf-hint">操作将在后续版本提供</small></div>
);
/** applies what the member set; with nothing set it is a refresh */
export const PreviewButton = ({ label, run }: { label: string; run?: { busy: boolean; mine: boolean; onRun(): void } }) => (run
  ? <div className="sf-action"><Ask className="sf-do" off={run.busy} mine={run.mine} onClick={run.onRun}>{text(label)}</Ask></div> : <Action>{text(label)}</Action>);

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
