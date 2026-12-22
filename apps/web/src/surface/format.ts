// Money and percentages of a surface (design 2.5). Money is an integer in the currency's minor unit; it is written from the integer's decimal
// string with the digits the snapshot names. Nothing is divided, and Intl's digits (which are not ISO 4217's) are not asked.

export interface Money { currency: string; minorDigits: number }

const grouped = (digits: string): string => digits.replace(/\B(?=(\d{3})+(?!\d))/g, ',');

/** "CNY -1,151,316.13"; without a currency the integer as it is, said to be one */
export function formatMoney(value: number | bigint, money: Money | null): string {
  const n = BigInt(value); // -0 is 0n
  if (money === null) return `${n}（最小货币单位，币种未知）`;
  const sign = n < 0n ? '-' : '';
  const d = money.minorDigits;
  const s = (n < 0n ? -n : n).toString().padStart(d + 1, '0');
  const whole = grouped(s.slice(0, s.length - d));
  return `${money.currency} ${sign}${whole}${d > 0 ? `.${s.slice(s.length - d)}` : ''}`;
}

/** the data holds a percentage already: one decimal and the sign */
export function formatPercent(value: number): string {
  const s = value.toFixed(1);
  return `${s === '-0.0' ? '0.0' : s}%`;
}

const WHEN = { year: 'numeric', month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', second: '2-digit', hourCycle: 'h23' } as const;
/** a time as it is shown and as a machine reads it; null when it is none */
export function timeOf(value: unknown): { iso: string; words: string } | null {
  const t = typeof value === 'string' ? new Date(value) : null;
  return t && !Number.isNaN(t.getTime()) ? { iso: t.toISOString(), words: t.toLocaleString('zh-CN', WHEN) } : null;
}
