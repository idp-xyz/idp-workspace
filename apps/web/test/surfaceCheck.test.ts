// The closed validation before the official renderer sees anything (design 2.3 step 2): the envelope (R3), the component graph (R4), the data
// model (R5) and the currency (R11). A null is "this surface cannot be shown".
import { describe, expect, it } from 'vitest';
import { checkSnapshot } from '../src/surface/check.ts';
import { validateNodes } from '../src/surface/vendor/ts/runtime/runtime.ts';
import catalog from '../src/surface/vendor/catalog/catalog.json' with { type: 'json' };
import vectors from '../src/surface/vendor/conformance/vectors.json' with { type: 'json' };
import golden from '../src/surface/vendor/contract/golden.json' with { type: 'json' };
import { SID, all, bind, clone, column, content, data, node, rows, snapshot } from './surfaceFixtures.ts';
import type { Obj } from './surfaceFixtures.ts';

const ok = (ev: unknown) => checkSnapshot(ev)?.kind;
const ops = (ev: Obj) => (ev.content as { a2ui_operations: Obj[] }).a2ui_operations;
const changed = (f: (ev: Obj, c: Obj, o: Obj[]) => void) => { const ev = clone(snapshot()) as Obj; f(ev, ev.content as Obj, ops(ev)); return ev; };
const at = (o: Obj[], i: number) => o[i][Object.keys(o[i]).find((k) => k !== 'version')!] as Obj;

describe('the envelope (R3)', () => {
  it('a whole snapshot is accepted', () => expect(ok(snapshot())).toBe('surface'));
  it('a lone deleteSurface is accepted as a removal', () => {
    expect(ok(snapshot({ a2ui_operations: [{ version: '1.0', deleteSurface: { surfaceId: SID } }] }))).toBe('deleted');
  });

  const bad: [string, unknown][] = [
    ['another activity type', changed((ev) => { ev.activityType = 'idp.host/structured-output'; })],
    ['another event type', changed((ev) => { ev.type = 'CUSTOM'; })],
    ['replace is false', changed((ev) => { ev.replace = false; })],
    ['replace is missing', changed((ev) => { delete ev.replace; })],
    ['an extra key on the event', changed((ev) => { ev.extra = 1; })],
    ['a messageId of another form', changed((ev) => { ev.messageId = 'act_ws_1'; })],
    ['the messageId is not the surfaceId', changed((ev) => { ev.messageId = 'eii_' + 'f'.repeat(32); })],
    ['one surfaceId differs', changed((_e, _c, o) => { at(o, 2).surfaceId = 'eii_' + 'f'.repeat(32); })],
    ['a surfaceId of another form everywhere', changed((ev, _c, o) => { for (const i of [0, 1, 2]) at(o, i).surfaceId = 'profit'; ev.messageId = 'profit'; })],
    ['an extra key in content', changed((_e, c) => { c.theme = 'x'; })],
    ['sendDataModel', changed((_e, _c, o) => { at(o, 0).sendDataModel = true; })],
    ['metadata on createSurface', changed((_e, _c, o) => { at(o, 0).metadata = {}; })],
    ['inline components on createSurface', changed((_e, _c, o) => { at(o, 0).components = []; })],
    ['an inline data model on createSurface', changed((_e, _c, o) => { at(o, 0).dataModel = {}; })],
    ['an extra key in a message', changed((_e, _c, o) => { o[0].other = 1; })],
    ['an extra key in updateDataModel', changed((_e, _c, o) => { at(o, 1).other = 1; })],
    ['an extra key in updateComponents', changed((_e, _c, o) => { at(o, 2).other = 1; })],
    ['another version', changed((_e, _c, o) => { o[1].version = '0.9'; })],
    ['a path that is not the root', changed((_e, _c, o) => { at(o, 1).path = '/revenueCents'; })],
    ['an unknown catalog', changed((_e, _c, o) => { at(o, 0).catalogId = 'https://a2ui.org/specification/v1_0/catalogs/basic/catalog.json'; })],
    ['four messages', changed((_e, _c, o) => { o.push(clone(o[1])); })],
    ['two messages', changed((_e, _c, o) => { o.pop(); })],
    ['the messages in another order', changed((_e, _c, o) => { [o[1], o[2]] = [o[2], o[1]]; })],
    ['a deleteSurface that names a currency', snapshot({ a2ui_operations: [{ version: '1.0', deleteSurface: { surfaceId: SID } }], currency: 'CNY', minorDigits: 2 })],
    ['more than 256 KiB', snapshot(content(all, { ...data, shipments: [{ ...rows[0], route: 'x'.repeat(256 * 1024) }] }))],
    ['content is an array', changed((ev) => { ev.content = []; })],
    ['no content', changed((ev) => { delete ev.content; })],
    ['not an object', null],
    ['a __proto__ key in content', JSON.parse(JSON.stringify(snapshot()).replace('"a2ui_operations"', '"__proto__":{},"a2ui_operations"'))],
  ];
  for (const [name, ev] of bad) it(`refuses ${name}`, () => expect(checkSnapshot(ev)).toBeNull());
});

describe('currency and minor digits (R11)', () => {
  const money = (extra: Obj) => checkSnapshot(snapshot(content(all, data, extra)));
  it('both, as the table has them', () => {
    expect(money({ currency: 'KWD', minorDigits: 3 })).toMatchObject({ kind: 'surface', money: { currency: 'KWD', minorDigits: 3 } });
  });
  it('neither: the money has no currency', () => expect(money({})).toMatchObject({ kind: 'surface', money: null }));
  const bad: [string, Obj][] = [
    ['ZZZ', { currency: 'ZZZ', minorDigits: 2 }], ['lower case', { currency: 'cny', minorDigits: 2 }], ['7 minor digits', { currency: 'CNY', minorDigits: 7 }],
    ['the currency alone', { currency: 'CNY' }], ['the digits alone', { minorDigits: 2 }], ['JPY with 2', { currency: 'JPY', minorDigits: 2 }],
    ['digits as a string', { currency: 'CNY', minorDigits: '2' }], ['a name of Object', { currency: 'toString', minorDigits: 0 }],
  ];
  for (const [name, extra] of bad) it(`refuses ${name}`, () => expect(money(extra)).toBeNull());
});

describe('the component graph (R4)', () => {
  const rich = (extra: Obj) => snapshot(content(column(node('a', 'Text', { text: 'ok', ...extra }))));
  for (const [name, extra] of [
    ['@accessibility', { '@accessibility': { label: 'x' } }], ['accessibility', { accessibility: { live: 'assertive', hidden: true } }],
    ['@metadata', { '@metadata': {} }], ['@catalogId', { '@catalogId': 'https://example' }],
  ] as [string, Obj][]) it(`refuses a component with ${name}`, () => expect(checkSnapshot(rich(extra))).toBeNull());

  it('every shared conformance vector gets the verdict the file records for EII', () => {
    const list = vectors.vectors as { id: string; eii: 'accept' | 'reject'; nodes: unknown }[];
    expect(list.length).toBeGreaterThan(60);
    for (const v of list) {
      let verdict = 'accept';
      try { validateNodes(clone(v.nodes), catalog as never); } catch { verdict = 'reject'; }
      expect(`${v.id} ${verdict}`).toBe(`${v.id} ${v.eii}`);
      const whole = checkSnapshot(snapshot(content(v.nodes as Obj[])));
      expect(`${v.id} ${whole ? 'accept' : 'reject'}`).toBe(`${v.id} ${v.eii}`);
    }
  });
});

describe('the data model (R5)', () => {
  const withData = (value: unknown) => checkSnapshot(snapshot(content(all, value)));
  const row = (extra: Obj) => ({ ...data, shipments: [{ ...rows[0], ...extra }] });
  const without = (k: string) => { const r: Obj = { ...rows[0] }; delete r[k]; return { ...data, shipments: [r] }; };
  const many = (n: number) => ({ ...data, shipments: Array.from({ length: n }, (_, i) => ({ id: `S${i}`, route: 'r', revenueCents: 1, costCents: 1 })) });
  const bad: [string, unknown][] = [
    ['money as a string', { ...data, profitCents: '1' }], ['money as a fraction', { ...data, profitCents: 1.5 }], ['money as null', { ...data, gapCents: null }],
    ['an unsafe integer', { ...data, revenueCents: 2 ** 53 }], ['a percentage as a string', { ...data, marginPct: '12' }],
    ['a target above 50', { ...data, targetPct: 51 }], ['a negative target', { ...data, targetPct: -1 }], ['a fractional target', { ...data, targetPct: 2.5 }],
    ['an array for the root', [data]], ['a string for the root', 'x'], ['a path the catalog does not have', { ...data, secret: 1 }],
    ['rows that are not an array', { ...data, shipments: {} }], ['a row that is an array', { ...data, shipments: [[1]] }],
    ['a row without a route', without('route')], ['a row without a cost', without('costCents')], ['a row with one field more', row({ note: 'x' })],
    ['a numeric id', row({ id: 1 })], ['a row with money as a string', row({ costCents: '1' })], ['a row with an unsafe integer', row({ revenueCents: 2 ** 53 })],
    ['1001 rows', many(1001)], ['a bound path without a value', { shipments: rows }],
  ];
  for (const [name, value] of bad) it(`refuses ${name}`, () => expect(withData(value)).toBeNull());
  it('accepts 1000 rows, negative money and an empty model for a graph that binds nothing', () => {
    expect(withData(many(1000))?.kind).toBe('surface');
    expect(withData(row({ revenueCents: -5 }))?.kind).toBe('surface');
    expect(ok(snapshot(content(column(node('a', 'Text', { text: 'ok' })), {})))).toBe('surface');
    expect(ok(snapshot(content(column(node('a', 'MoneyMetric', { label: 'l', value: bind('/gapCents') })), {})))).toBeUndefined();
  });
});

describe('idp-eii\'s own golden events', () => {
  it('every accepted one passes all three checks, and carries its currency', () => {
    const events = (golden.cases as { name: string; event: unknown }[]).filter((c) => c.event);
    expect(events.length).toBeGreaterThan(30);
    for (const c of events) expect([c.name, checkSnapshot(c.event)?.kind, (checkSnapshot(c.event) as { money?: unknown } | null)?.money]).toEqual([c.name, 'surface', { currency: 'USD', minorDigits: 2 }]);
  });
});
