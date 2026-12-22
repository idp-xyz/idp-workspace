// The characters that are not shown, as one set everywhere (design docs/adr/name-vectors-design.md, ADR-0001 D42): the closed code-point
// intervals of internal/files/testdata/names.json (notShown: general category Cf, Other_Default_Ignorable_Code_Point, Variation_Selector).
// Written from that file; test/surfaceText.test.ts fails when the two differ. A string that carries one is not shown at all: an identifier that
// looks different from what it is must not be read.

export const NOT_SHOWN: readonly (readonly [number, number])[] = [
  [0x00AD, 0x00AD], [0x034F, 0x034F], [0x0600, 0x0605], [0x061C, 0x061C],
  [0x06DD, 0x06DD], [0x070F, 0x070F], [0x0890, 0x0891], [0x08E2, 0x08E2],
  [0x115F, 0x1160], [0x17B4, 0x17B5], [0x180B, 0x180F], [0x200B, 0x200F],
  [0x202A, 0x202E], [0x2060, 0x206F], [0x3164, 0x3164], [0xFE00, 0xFE0F],
  [0xFEFF, 0xFEFF], [0xFFA0, 0xFFA0], [0xFFF0, 0xFFFB], [0x110BD, 0x110BD],
  [0x110CD, 0x110CD], [0x13430, 0x1343F], [0x1BCA0, 0x1BCA3], [0x1D173, 0x1D17A],
  [0xE0000, 0xE0FFF],
];

/** what stands where such a string would have stood */
export const UNSHOWABLE = '（无法显示的文字）';

export function hasNotShown(s: string): boolean {
  for (const c of s) {
    const cp = c.codePointAt(0)!;
    if (NOT_SHOWN.some(([lo, hi]) => cp >= lo && cp <= hi)) return true;
  }
  return false;
}

export const shownText = (s: string): string => (hasNotShown(s) ? UNSHOWABLE : s);
