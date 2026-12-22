// The files a member gives to an action (ADR-0001 D23, D69): which fields of an input take them, and what the picker offers. The conversation and the
// launcher share this.

/** the most files one call takes, over all its fields: the workspace refuses more */
export const MAX_FILES = 10;

/** the types the workspace keeps (its files package decides; this only narrows the picker) */
export const ACCEPTED_FILES = '.docx,.xlsx,.pptx,.pdf,.png,.jpg,.jpeg,.csv,.txt,.md';

export function fileSize(n: number): string {
  return n >= 1 << 20 ? `${(n / (1 << 20)).toFixed(1)} MB` : n >= 1024 ? `${Math.round(n / 1024)} KB` : `${n} B`;
}

/** whether an input property takes the member's files (format idp-file, or an array of them), as internal/schema reads it: how many at most */
export function takesFiles(property: unknown): { multi: boolean; max: number } | undefined {
  const p = property as { type?: unknown; format?: unknown; maxItems?: unknown; items?: { format?: unknown } } | null | undefined;
  if (p?.format === 'idp-file') return { multi: false, max: 1 };
  if (p?.type === 'array' && p.items?.format === 'idp-file') return { multi: true, max: typeof p.maxItems === 'number' ? Math.min(p.maxItems, MAX_FILES) : MAX_FILES };
  return undefined;
}
