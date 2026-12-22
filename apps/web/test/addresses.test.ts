import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import { describe, expect, it } from 'vitest';
import * as errors from '../src/errors.ts';

const cases = JSON.parse(readFileSync(join(process.cwd(), '../../internal/workspace/testdata/addresses.json'), 'utf8')) as { name: string; in: string; out: string }[];

// T6, T7 (ADR-0001 D80): the same file as the Go test (internal/workspace/address_test.go), so the rule cannot change on one side only.
const without = (s: string): string => (errors as unknown as { withoutAddresses: (s: string) => string }).withoutAddresses(s);

describe('the addresses in a text', () => {
  it('the file has its cases', () => expect(cases.length).toBeGreaterThan(20));
  for (const c of cases) it(c.name, () => {
    expect(without(c.in)).toBe(c.out);
    expect(without(c.out)).toBe(c.out);
  });
});
