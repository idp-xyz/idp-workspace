// The one place that knows the official renderer (design 2.2, ADR-0001 D46). The catalog document of idp-eii gives the official processor the
// component APIs; each gets a binderless implementation that reads the raw properties from the renderer's context, resolves bindings through
// its data context and hands plain properties to the pure components. Catalog and implementations are module singletons: every new
// implementation object defines another custom element for good. Nothing dispatches an action.
import { createContext, useContext, useState } from 'react';
import type { ReactNode } from 'react';
import { Catalog, MessageProcessor, STRICT_VALIDATION } from '@a2ui/web_core';
import type { ComponentContext } from '@a2ui/web_core';
import { createBinderlessComponentImplementation } from '@a2ui/react';
import type { ReactComponentImplementation } from '@a2ui/react';
import document_ from '../vendor/catalog/a2ui-catalog.v1.json';
import type { Money } from '../format.ts';
import type { Row } from '../check.ts';
import * as C from './components.tsx';

/** the four agent-to-renderer messages EII sends; the processor refuses any other */
const ALLOWED = ['createSurface', 'updateComponents', 'updateDataModel', 'deleteSurface'];
/** the outbound listener: whatever the renderer would send to the agent is dropped, nothing leaves the browser */
const drop = (): void => {};

/** what the components of one surface share: the money of the snapshot, and the member's sort and row, in memory only */
export interface Shared { money: Money | null; selected: string | null; select(id: string): void }
export const SharedContext = createContext<Shared>({ money: null, selected: null, select: () => {} });

/** the components drawn as a metric card (D50) */
const METRICS = new Set(['MoneyMetric', 'MarginMetric', 'MarginSlider', 'DynamicForm']);

interface NodeProps { name: string; context: ComponentContext; buildChild(id: string): ReactNode }
function Node({ name, context, buildChild }: NodeProps) {
  const { money, selected, select } = useContext(SharedContext);
  const [sort, setSort] = useState<C.Sort | null>(null);
  const [asTable, setAsTable] = useState(false);
  const raw = context.componentModel.properties as Record<string, unknown>;
  const str = (k: string): string => raw[k] as string;
  const bound = <T,>(k: string): T => context.dataContext.resolveDynamicValue<T>(raw[k] as never) as T;
  const children = (): C.Item[] => (raw.children as string[]).map((id) => ({ id, metric: METRICS.has(context.surfaceComponents.get(id)?.type ?? ''), node: <ChildKey key={id}>{buildChild(id)}</ChildKey> }));
  const chart = { label: str('label'), money, asTable, onToggle: () => setAsTable((v) => !v) };
  switch (name) {
    case 'Column': return <C.Column items={children()} />;
    case 'Row': return <C.Row_ items={children()} />;
    case 'Card': return <C.Card title={str('title')} items={children()} />;
    case 'Text': return <C.Text text={str('text')} />;
    case 'MoneyMetric': return <C.MoneyMetric label={str('label')} value={bound<number>('value')} money={money} />;
    case 'MarginMetric': return <C.MarginMetric label={str('label')} value={bound<number>('value')} />;
    case 'MarginSlider': return <C.MarginSlider label={str('label')} value={bound<number>('value')} />;
    case 'DynamicForm': return <C.DynamicForm label={str('label')} value={bound<number>('value')} />;
    case 'PreviewButton': return <C.PreviewButton label={str('label')} />;
    case 'ShipmentTable': return <C.ShipmentTable label={str('label')} rows={bound<Row[]>('rows')} filter={str('filter') as C.Filter} money={money} />;
    case 'DataGrid': return <C.DataGrid label={str('label')} rows={bound<Row[]>('rows')} filter={str('filter') as C.Filter} money={money} sort={sort}
      onSort={(by) => setSort((s) => ({ by, descending: s?.by === by ? !s.descending : false }))} selected={selected} onSelect={select} />;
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
