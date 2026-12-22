// Snapshots as idp-host sends them (idp-eii a2ui/agui), built for the tests of the surface.
import catalog from '../src/surface/vendor/catalog/catalog.json' with { type: 'json' };

export type Obj = Record<string, unknown>;
export const SID = 'eii_0123456789abcdef0123456789abcdef';

export const rows = [
  { id: 'SH-1', route: '上海 → 汉堡', revenueCents: 1200000, costCents: 1500000 },
  { id: 'SH-2', route: '宁波 → 长滩', revenueCents: 90000000, costCents: 40000000 },
];
export const data: Obj = { revenueCents: 115131613, costCents: 41500000, profitCents: 73631613, requiredRevenueCents: 53205128, gapCents: 0, marginPct: 63.95, targetPct: 22, shipments: rows };

export const node = (id: string, component: string, props: Obj = {}): Obj => ({ id, component, ...props });
export const bind = (path: string) => ({ '@path': path });

/** a root Column over the given leaves */
export const column = (...leaves: Obj[]): Obj[] => [node('root', 'Column', { children: leaves.map((l) => l.id as string) }), ...leaves];

export const all: Obj[] = [
  node('root', 'Column', { children: ['metrics', 'card', 'grid', 'detail', 'chart', 'form', 'review'] }),
  node('metrics', 'Row', { children: ['rev', 'margin', 'slider'] }),
  node('rev', 'MoneyMetric', { label: '总收入', value: bind('/revenueCents') }),
  node('margin', 'MarginMetric', { label: '毛利率', value: bind('/marginPct') }),
  node('slider', 'MarginSlider', { label: '目标毛利率', value: bind('/targetPct') }),
  node('card', 'Card', { title: '亏损运单', children: ['note', 'table'] }),
  node('note', 'Text', { text: '以下为亏损运单' }),
  node('table', 'ShipmentTable', { label: '运单表', rows: bind('/shipments'), filter: 'loss' }),
  node('grid', 'DataGrid', { label: '全部运单', rows: bind('/shipments'), filter: 'all' }),
  node('detail', 'MasterDetail', { label: '运单明细', rows: bind('/shipments') }),
  node('chart', 'Row', { children: ['bars', 'metric', 'preview'] }),
  node('bars', 'RevenueChart', { label: '收入图', rows: bind('/shipments') }),
  node('metric', 'MetricChart', { label: '毛利图', rows: bind('/shipments'), metric: 'profit' }),
  node('preview', 'PreviewButton', { label: '预览目标', action: 'previewTarget' }),
  node('form', 'DynamicForm', { label: '调整目标', value: bind('/targetPct') }),
  node('review', 'ApprovalPreview', { label: '复核', rows: bind('/shipments'), action: 'previewReview' }),
];

export function content(components: Obj[] = all, value: unknown = data, extra: Obj = { currency: 'CNY', minorDigits: 2 }): Obj {
  return {
    a2ui_operations: [
      { version: '1.0', createSurface: { surfaceId: SID, catalogId: catalog.catalogId } },
      { version: '1.0', updateDataModel: { surfaceId: SID, path: '/', value } },
      { version: '1.0', updateComponents: { surfaceId: SID, components } },
    ],
    ...extra,
  };
}

export function snapshot(c: Obj = content()): Obj & { type: string } {
  return { type: 'ACTIVITY_SNAPSHOT', messageId: SID, activityType: 'a2ui-surface', content: c, replace: true };
}

export const clone = <T,>(v: T): T => JSON.parse(JSON.stringify(v)) as T;
