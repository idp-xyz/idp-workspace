import { ApiError } from './api.ts';
import type { InboxItem } from './types.ts';

// The inbox's list beside its stream (ADR-0001 D79). The stream brings what changes while it is connected; what changed while it was not (and a mark
// made elsewhere, which changes no version) is in the list only when that is read again.

/** the least time between two re-reads */
const GAP = 30_000;
/** what the server sends again to a stream that names no position: a first connection later than this after the list was asked for may have missed something */
const REPLAY = 5_000;

/** The list as it was read, put over the one that is shown. What arrived while it was being read (touched) stands unless the list has a later version
 * of it. The items keep the places the member sees them in, a new one goes where the list has it, and one
 * that is not in the list any more goes. */
export function mergeInbox(shown: InboxItem[], list: InboxItem[], touched: ReadonlySet<string>): InboxItem[] {
  const read = new Map(list.map((i) => [i.itemId, i]));
  const out = shown.flatMap((i) => {
    const r = read.get(i.itemId);
    if (touched.has(i.itemId)) return [r && r.version > i.version ? r : i];
    return r ? [r] : [];
  });
  const known = new Set(out.map((i) => i.itemId));
  list.forEach((i, n) => {
    if (known.has(i.itemId)) return;
    const at = out.findIndex((x) => (n ? x.itemId === list[n - 1].itemId : read.has(x.itemId)));
    out.splice(n ? at + 1 : at < 0 ? out.length : at, 0, i);
  });
  return out;
}

export class InboxList {
  private touched: Set<string> | null = null; // while the list is being read: what arrived since
  private asked = 0; // when the list was asked for
  private next = 0; // when it may be read again
  private loaded = false;
  private connected = false;
  private again = false;
  private timer: ReturnType<typeof setTimeout> | undefined;
  private over = false;
  private read: () => Promise<InboxItem[]>;
  private put: (f: (shown: InboxItem[]) => InboxItem[]) => void;
  private told: (failure: unknown) => void;

  /** told gets the failure of a list that was never read yet, and null when it has been read */
  constructor(read: () => Promise<InboxItem[]>, put: (f: (shown: InboxItem[]) => InboxItem[]) => void, told: (failure: unknown) => void) {
    this.read = read;
    this.put = put;
    this.told = told;
  }

  async load(): Promise<void> {
    const touched = new Set<string>();
    this.touched = touched;
    this.asked = Date.now();
    try {
      const list = await this.read();
      if (this.over) return;
      this.put((shown) => mergeInbox(shown, list, touched));
      this.loaded = true;
      this.told(null);
    } catch (e) {
      if (this.over) return;
      if (!this.loaded) this.told(e);
      if (!(e instanceof ApiError && (e.status === 403 || e.status === 404))) this.again = true;
    }
    this.touched = null;
    if (this.again) this.reread();
  }

  /** an item came through the stream, or from a mark of the member */
  changed(id: string): void { this.touched?.add(id); }

  /** the stream is connected: the first time in time, there is nothing to catch up with */
  opened(): void {
    if (this.connected || Date.now() - this.asked > REPLAY) this.reread();
    this.connected = true;
  }

  stop(): void { this.over = true; clearTimeout(this.timer); }

  /** reads the list again: now, or when the one under way is there, and never sooner than GAP after the last time */
  private reread(): void {
    this.again = true;
    if (this.touched || this.timer !== undefined) return;
    this.timer = setTimeout(() => {
      this.timer = undefined;
      this.again = false;
      this.next = Date.now() + GAP;
      void this.load();
    }, Math.max(0, this.next - Date.now()));
  }
}
