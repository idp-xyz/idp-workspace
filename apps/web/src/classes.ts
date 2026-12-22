// The class a value of the outside chooses (ADR-0001 D67). A priority, a status or a level comes from a server or from a framed app: it only picks
// among the classes written here, and never becomes one. A value that is not in the table has none; "constructor" and "__proto__" are not in it either.
// The words shown for such a value are looked up the same way: an object taken from the prototype would stop the page.
export const lookup = (table: Record<string, string>, value: unknown, other = ''): string => (typeof value === 'string' && Object.hasOwn(table, value) ? table[value] : other);

export const PRIORITY_CLASS: Record<string, string> = { urgent: 'p-urgent', high: 'p-high', normal: 'p-normal', low: 'p-low' };
/** the levels of a toast: the shell's own and those a framed app may name (packages/bridge, ui.notify) */
export const LEVEL_CLASS: Record<string, string> = { info: 'info', success: 'success', warning: 'warning', error: 'error' };
export const CONNECTION_CLASS: Record<string, string> = { connected: 'ok', reauthorization_required: 'warn', not_connected: 'idle', not_required: 'idle' };
/** the tint of a document's status in idp-cmi */
export const DOCUMENT_CLASS: Record<string, string> = { active: 'done', pending: 'awaiting', orphaned: 'failed' };
/** where a conversion stands */
export const INGEST_CLASS: Record<string, string> = { queued: 'state running', running: 'state running', failed: 'state failed' };
