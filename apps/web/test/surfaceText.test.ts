// The display rules that are pure functions: characters that are not shown (R2), money and percentages (R10).
import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import { describe, expect, it } from 'vitest';
import { NOT_SHOWN, UNSHOWABLE, hasNotShown, shownText } from '../src/surface/notShown.ts';
import { formatMoney, formatPercent } from '../src/surface/format.ts';

const vectors = JSON.parse(readFileSync(join(import.meta.dirname, '../../../internal/files/testdata/names.json'), 'utf8')) as { notShown: [number, number][] };

describe('characters that are not shown', () => {
  it('the set is the one of the shared name vectors, interval for interval', () => {
    expect(NOT_SHOWN).toEqual(vectors.notShown);
  });
  it('a string with any of them, at either end of any interval, is not shown', () => {
    for (const [lo, hi] of vectors.notShown) {
      for (const cp of [lo, hi]) expect(`${cp} ${shownText(`ab${String.fromCodePoint(cp)}cd`)}`).toBe(`${cp} ${UNSHOWABLE}`);
    }
    expect(UNSHOWABLE).toBe('（无法显示的文字）');
  });
  it('the neighbours of the intervals are shown', () => {
    const inside = (cp: number) => vectors.notShown.some(([lo, hi]) => cp >= lo && cp <= hi);
    for (const [lo, hi] of vectors.notShown) {
      for (const cp of [lo - 1, hi + 1]) if (!inside(cp) && cp <= 0x10ffff) expect([cp, hasNotShown(String.fromCodePoint(cp))]).toEqual([cp, false]);
    }
    expect(shownText('运单 SH-1 → 汉堡\n第二行')).toBe('运单 SH-1 → 汉堡\n第二行');
  });
});

const CNY = { currency: 'CNY', minorDigits: 2 };
describe('money', () => {
  const cases: [string, number | bigint, { currency: string; minorDigits: number } | null, string][] = [
    ['two digits', 115131613, CNY, 'CNY 1,151,316.13'],
    ['a currency without minor units', 115131613, { currency: 'JPY', minorDigits: 0 }, 'JPY 115,131,613'],
    ['three digits', 115131613, { currency: 'KWD', minorDigits: 3 }, 'KWD 115,131.613'],
    ['less than one unit', 5, CNY, 'CNY 0.05'],
    ['negative', -115131613, CNY, 'CNY -1,151,316.13'],
    ['negative, less than one unit', -7, { currency: 'KWD', minorDigits: 3 }, 'KWD -0.007'],
    ['minus zero', -0, CNY, 'CNY 0.00'],
    ['zero', 0, { currency: 'JPY', minorDigits: 0 }, 'JPY 0'],
    ['the largest safe integer keeps its last digit', 9007199254740991, CNY, 'CNY 90,071,992,547,409.91'],
    ['a difference beyond the safe integers', 9007199254740991n * 2n + 1n, CNY, 'CNY 180,143,985,094,819.83'],
    ['no currency in the snapshot: the integer as it is', 115131613, null, '115131613（最小货币单位，币种未知）'],
  ];
  for (const [name, value, money, text] of cases) it(name, () => expect(formatMoney(value, money)).toBe(text));
});

describe('percentages', () => {
  it('one digit, and no minus zero', () => {
    expect(formatPercent(63.95)).toMatch(/^63\.(9|10)%$|^64\.0%$/);
    expect(formatPercent(22)).toBe('22.0%');
    expect(formatPercent(-0.01)).toBe('0.0%');
    expect(formatPercent(-3.25)).toMatch(/^-3\.[23]%$/);
  });
});
