// The closed validation of a snapshot, before the official renderer sees it (design 2.3 step 2, ADR-0001 D45). The graph is a model's and the
// data an upstream tool's; the official processor accepts far more than the profile. Three checks, all or nothing:
//   1. the envelope: idp-eii's a2ui/agui.Decode, key by key - exactly these keys at every level;
//   2. the component graph: idp-eii's own validateNodes (the vendored copy);
//   3. the data model: the catalog's paths and their types, and the shape of a row.
// A null says "this surface cannot be shown" and nothing else: no message of it carries a value.

import catalog from './vendor/catalog/catalog.json';
import currencies from './vendor/catalog/currencies.json';
import { validateNodes } from './vendor/ts/runtime/runtime.ts';
import type { Catalog, Node } from './vendor/ts/runtime/runtime.ts';
import type { Money } from './format.ts';

export const ACTIVITY_TYPE = 'a2ui-surface';
/** agui.MaxSnapshotBytes */
export const MAX_SNAPSHOT_BYTES = 256 << 10;
/** the most rows a source gives (design 1, 2.3) */
export const MAX_ROWS = 1000;

export interface Row { id: string; route: string; revenueCents: number; costCents: number }
/** the data model: only the paths of the catalog, without their leading slash */
export interface Data { [field: string]: number | Row[] | undefined }
export interface Checked {
  kind: 'surface';
  surfaceId: string;
  /** the three A2UI messages as they came */
  operations: unknown[];
  nodes: Node[];
  data: Data;
  money: Money | null;
}
export type Result = Checked | { kind: 'deleted' } | null;

type Obj = Record<string, unknown>;
const isObject = (v: unknown): v is Obj => typeof v === 'object' && v !== null && !Array.isArray(v);
const own = (o: object, k: string): boolean => Object.prototype.hasOwnProperty.call(o, k);
/** v is an object with exactly these keys */
const exact = (v: unknown, ...keys: string[]): v is Obj => isObject(v) && Object.keys(v).length === keys.length && keys.every((k) => own(v, k));

const SURFACE_ID = /^eii_[a-f0-9]{32}$/;
const minorDigits = currencies.minorDigits as Record<string, number>;

/** the body of one message: {version: "1.0", <kind>: body} and nothing else */
function body(op: unknown, kind: string, keys: string[], surfaceId: string): Obj | null {
  if (!exact(op, 'version', kind) || op.version !== '1.0') return null;
  const b = op[kind];
  return exact(b, ...keys) && b.surfaceId === surfaceId ? b : null;
}

/** undefined: content named no currency; null: it named one that is not of the table, or only half of it */
function moneyOf(content: Obj): Money | null | undefined {
  const n = Object.keys(content).length;
  if (n === 1) return undefined;
  if (n !== 3 || !own(content, 'currency') || !own(content, 'minorDigits')) return null;
  const { currency, minorDigits: digits } = content;
  if (typeof currency !== 'string' || !own(minorDigits, currency) || minorDigits[currency] !== digits) return null;
  return { currency, minorDigits: minorDigits[currency] };
}

const isRow = (r: unknown): boolean =>
  exact(r, 'id', 'route', 'revenueCents', 'costCents') && typeof r.id === 'string' && typeof r.route === 'string' && Number.isSafeInteger(r.revenueCents) && Number.isSafeInteger(r.costCents);

/** the range of a target, as the catalog has it */
export const TARGET_MAX = 50;
const TYPES: Record<string, (v: unknown) => boolean> = {
  moneyBinding: (v) => Number.isSafeInteger(v),
  percentBinding: (v) => typeof v === 'number' && Number.isFinite(v),
  targetBinding: (v) => Number.isInteger(v) && (v as number) >= 0 && (v as number) <= TARGET_MAX,
  rowsBinding: (v) => Array.isArray(v) && v.length <= MAX_ROWS && v.every(isRow),
};
const paths = catalog.paths as Record<string, string>;

/** the data model's keys are paths of the catalog with values of their type, and every path the graph binds has one (the binder fills each) */
function dataOf(value: unknown, nodes: Node[]): Data | null {
  if (!isObject(value)) return null;
  for (const [k, v] of Object.entries(value)) {
    const path = `/${k}`;
    if (!own(paths, path) || !TYPES[paths[path]](v)) return null;
  }
  for (const n of nodes) {
    for (const v of Object.values(n)) {
      if (isObject(v) && typeof v['@path'] === 'string' && !own(value, v['@path'].slice(1))) return null;
    }
  }
  return value as Data;
}

/** the event of an ACTIVITY_SNAPSHOT of activity type a2ui-surface, read strictly */
export function checkSnapshot(event: unknown): Result {
  try {
    if (!exact(event, 'type', 'messageId', 'activityType', 'content', 'replace')) return null;
    const { type, messageId, activityType, content, replace } = event;
    if (type !== 'ACTIVITY_SNAPSHOT' || activityType !== ACTIVITY_TYPE || replace !== true || typeof messageId !== 'string' || !SURFACE_ID.test(messageId)) return null;
    if (!isObject(content) || !own(content, 'a2ui_operations') || new TextEncoder().encode(JSON.stringify(content)).length > MAX_SNAPSHOT_BYTES) return null;
    const money = moneyOf(content);
    const ops = content.a2ui_operations;
    if (money === null || !Array.isArray(ops)) return null;
    if (ops.length === 1) return money === undefined && body(ops[0], 'deleteSurface', ['surfaceId'], messageId) ? { kind: 'deleted' } : null;
    if (ops.length !== 3) return null;
    const create = body(ops[0], 'createSurface', ['surfaceId', 'catalogId'], messageId);
    const update = body(ops[1], 'updateDataModel', ['surfaceId', 'path', 'value'], messageId);
    const components = body(ops[2], 'updateComponents', ['surfaceId', 'components'], messageId);
    if (!create || !update || !components || create.catalogId !== catalog.catalogId || update.path !== '/') return null;
    const nodes = validateNodes(components.components, catalog as unknown as Catalog);
    const data = dataOf(update.value, nodes);
    return data ? { kind: 'surface', surfaceId: messageId, operations: ops, nodes, data, money: money ?? null } : null;
  } catch {
    return null; // the validator's refusal, or a value that cannot be written as JSON
  }
}

export interface Range { min: number; max: number }
/** What idp-host says of a surface, idp.host/surface.bound (D55): null when it cannot be refreshed, else what the member may set, by its path. An input is
 * taken when it is an integer of a path that holds a target, within the catalog's range (a value outside would fail the check of its own answer); one this
 * page has no control for is left out, and its component stays read-only. */
export function boundOf(value: unknown): Map<string, Range> | null {
  if (!isObject(value) || value.refresh !== true || !Array.isArray(value.inputs)) return null;
  const out = new Map<string, Range>();
  for (const i of value.inputs) {
    if (!isObject(i) || i.kind !== 'int' || typeof i.path !== 'string' || !own(paths, i.path) || paths[i.path] !== 'targetBinding' || !Number.isSafeInteger(i.min) || !Number.isSafeInteger(i.max)) continue;
    const min = Math.max(i.min as number, 0), max = Math.min(i.max as number, TARGET_MAX);
    if (min <= max) out.set(i.path, { min, max });
  }
  return out;
}

/** Whether the shown data was fetched with a value the member set: some parameter has the origin "member". idp-host does not say which path a parameter
 * belongs to, and this does not guess: every control of the surface then offers the way back. */
export const setByMember = (value: unknown): boolean => isObject(value) && Array.isArray(value.sources) && value.sources.some((s) => isObject(s) && isObject(s.params) && Object.values(s.params).includes('member'));
