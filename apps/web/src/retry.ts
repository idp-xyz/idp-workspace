/** how many tries in a row may bring nothing before it is left at that (D76, D84) */
export const TRIES = 8;
/** the wait before the next try after n failures in a row: 1.5 s, twice as long each time, 30 s at most (ADR-0001 D76, D78) */
export const backoff = (n: number): number => Math.min(1500 * 2 ** (n - 1), 30_000);
