// The one place that knows the official renderer (design 2.2, ADR-0001 D46). The catalog document of idp-eii gives the official processor the
// component APIs; each gets a binderless implementation that reads the raw properties from the renderer's context, resolves bindings through
// its data context and hands plain properties to the pure components. Catalog and implementations are module singletons: every new
// implementation object defines another custom element for good. Nothing dispatches an action.
import { createContext, useContext } from 'react';
import type { ReactNode } from 'react';
import { Catalog, MessageProcessor, STRICT_VALIDATION } from '@a2ui/web_core';
import type { ComponentContext } from '@a2ui/web_core';
import { createBinderlessComponentImplementation } from '@a2ui/react';
import type { ReactComponentImplementation } from '@a2ui/react';
import document_ from '../vendor/catalog/a2ui-catalog.v1.json';
import type { Money } from '../format.ts';
import type { Range, Row } from '../check.ts';
import * as C from './components.tsx';

/** the four agent-to-renderer messages EII sends; the processor refuses any other */
const ALLOWED = ['createSurface', 'updateComponents', 'updateDataModel', 'deleteSurface'];
/** the outbound listener: whatever the renderer would send to the agent is dropped, nothing leaves the browser */
const drop = (): void => {};

/** what the member did on a surface, in memory only: the row, the sort and the charts shown as tables by node id, the values not applied by path. It is
 * kept outside the snapshots, so new data does not take it away (D56). */
export interface Ui { selected: string | null; sort: ReadonlyMap<string, C.Sort>; tables: ReadonlySet<string>; pending: ReadonlyMap<string, number> }
export const NOTHING: Ui = { selected: null, sort: new Map(), tables: new Set(), pending: new Map() };
/** what the components of one surface share: the money of the snapshot, what the member did, and what they may do */
export interface Shared {
  money: Money | null;
  ui: Ui;
  change(next: (ui: Ui) => Ui): void;
  /** what the member may set, by path; null: nothing here can be operated */
  inputs: ReadonlyMap<string, Range> | null;
  /** asks for new data, with the values not applied of these paths; from is the node that asks */
  ask(paths: string[], from: string): void;
  /** takes the member's value of the path back: what the model or the default chose holds again */
  revert(path: string, from: string): void;
  /** the shown data was fetched with a value of the member's */
  set: boolean;
  /** the node whose request is under way (null: the surface's own), and whether it takes a value back; undefined when none is */
  asking: { node: string | null; back: boolean } | undefined;
  /** the control whose value was refused */
  refused: string | null;
}
export const SharedContext = createContext<Shared>({ money: null, ui: NOTHING, change: () => {}, inputs: null, ask: () => {}, revert: () => {}, set: false, asking: undefined, refused: null });

const withKey = <V,>(m: ReadonlyMap<string, V>, k: string, v: V | undefined): Map<string, V> => { const n = new Map(m); if (v === undefined) n.delete(k); else n.set(k, v); return n; };

/** the components drawn as a metric card (D50) */
const METRICS = new Set(['MoneyMetric', 'MarginMetric', 'MarginSlider', 'DynamicForm']);

interface NodeProps { name: string; context: ComponentContext; buildChild(id: string): ReactNode }
function Node({ name, context, buildChild }: NodeProps) {
  const { money, ui, change, inputs, ask, revert, set, asking, refused } = useContext(SharedContext);
  const { selected } = ui;
  const { id } = context.componentModel;
  const raw = context.componentModel.properties as Record<string, unknown>;
  const str = (k: string): string => raw[k] as string;
  const bound = <T,>(k: string): T => context.dataContext.resolveDynamicValue<T>(raw[k] as never) as T;
  const children = (): C.Item[] => (raw.children as string[]).map((id) => ({ id, metric: METRICS.has(context.surfaceComponents.get(id)?.type ?? ''), node: <ChildKey key={id}>{buildChild(id)}</ChildKey> }));
  const onToggle = () => change((u) => { const tables = new Set(u.tables); if (!tables.delete(id)) tables.add(id); return { ...u, tables }; });
  const chart = { label: str('label'), money, asTable: ui.tables.has(id), onToggle };
  const busy = asking !== undefined, mine = asking?.node === id && !asking.back;
  const target = (): C.TargetProps => {
    const path = (raw.value as { '@path'?: string })['@path'] ?? '', range = inputs?.get(path), value = bound<number>('value');
    return { label: str('label'), value, input: range && { ...range, pending: ui.pending.get(path), busy, mine, refused: refused === id, onApply: () => ask([path], id),
      back: set ? { mine: asking?.node === id && asking.back, onBack: () => revert(path, id) } : undefined,
      onSet: (v) => change((u) => ({ ...u, pending: withKey(u.pending, path, v === value ? undefined : v) })) } };
  };
  switch (name) {
    case 'Column': return <C.Column items={children()} />;
    case 'Row': return <C.Row_ items={children()} />;
    case 'Card': return <C.Card title={str('title')} items={children()} />;
    case 'Text': return <C.Text text={str('text')} />;
    case 'MoneyMetric': return <C.MoneyMetric label={str('label')} value={bound<number>('value')} money={money} />;
    case 'MarginMetric': return <C.MarginMetric label={str('label')} value={bound<number>('value')} />;
    case 'MarginSlider': return <C.MarginSlider {...target()} />;
    case 'DynamicForm': return <C.DynamicForm {...target()} />;
    case 'PreviewButton': return <C.PreviewButton label={str('label')} run={inputs?.size ? { busy, mine, onRun: () => ask([...ui.pending.keys()], id) } : undefined} />;
    case 'ShipmentTable': return <C.ShipmentTable label={str('label')} rows={bound<Row[]>('rows')} filter={str('filter') as C.Filter} money={money} />;
    case 'DataGrid': return <C.DataGrid label={str('label')} rows={bound<Row[]>('rows')} filter={str('filter') as C.Filter} money={money} sort={ui.sort.get(id)}
      onSort={(by) => change((u) => { const s = u.sort.get(id); return { ...u, sort: withKey(u.sort, id, { by, descending: s?.by === by ? !s.descending : false }) }; })} selected={selected} onSelect={(row) => change((u) => ({ ...u, selected: row }))} />;
    case 'MasterDetail': return <C.MasterDetail label={str('label')} rows={bound<Row[]>('rows')} money={money} selected={selected} />;
    case 'ApprovalPreview': return <C.ApprovalPreview label={str('label')} rows={bound<Row[]>('rows')} money={money} selected={selected} />;
    case 'RevenueChart': return <C.RevenueChart {...chart} rows={bound<Row[]>('rows')} />;
    case 'MetricChart': return <C.MetricChart {...chart} rows={bound<Row[]>('rows')} metric={str('metric') as C.Metric} />;
    default: throw new Error('no component for this catalog entry');
  }
}
const ChildKey = ({ children }: { children: ReactNode }) => <>{children}</>;

const base = Catalog.fromJson(structuredClone(document_) as never, '1.0');
export const surfaceCatalog = new Catalog<ReactComponentImplementation>(
  base.id, '1.0',
  [...base.components.values()].map((api) => createBinderlessComponentImplementation(api, ({ context, buildChild }) => <Node name={api.name} context={context} buildChild={buildChild} />)),
);

/** a processor for one snapshot; dispose it when the snapshot is replaced or left */
export function createProcessor(): MessageProcessor<ReactComponentImplementation> {
  return new MessageProcessor<ReactComponentImplementation>([surfaceCatalog], undefined, {
    version: 'v1.0',
    validationConfig: { ...STRICT_VALIDATION, targetVersion: 'v1.0', allowedMessages: ALLOWED } as never,
    outboundListener: drop,
    unifiedOutbound: true,
  });
}
