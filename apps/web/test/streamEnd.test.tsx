// The inbox stream ends when the token it was opened with expires (ADR-0001 D75). The page connects again with the token it has by then, from the
// last position, and the member sees nothing of it.
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { describe, expect, it } from 'vitest';
import { App } from '../src/App.tsx';
import { Api } from '../src/api.ts';

const item = (id: string, title: string) => ({ itemId: id, workspaceId: 'w1', producer: 'p', externalRef: id, kind: 'task', title, ref: { system: 'external', kind: 't', id }, priority: 'normal', actions: [], entities: [], status: 'open', version: 1, createdAt: '', updatedAt: '' });
interface Conn { url: string; token: string; push: (id: string, title: string) => void; end: () => void; signal?: AbortSignal }

/** the server: `good` are the tokens it takes; every accepted stream stays open until the test ends it */
function server(good: Set<string>) {
  const conns: Conn[] = [];
  const refused: string[] = [];
  const items: ReturnType<typeof item>[] = []; // the list has what the stream brought: the page reads it again when it is connected again (D79)
  const on = { refusal: () => {} };
  const fetcher = (async (url: string, init?: RequestInit) => {
    const json = (v: unknown, status = 200) => new Response(JSON.stringify(v), { status });
    if (url === '/shell-config.json') return json({ devMode: true, version: 't' });
    const token = ((init?.headers as Record<string, string>).Authorization ?? '').replace(/^Bearer /, '');
    const stream = url.includes('/inbox/stream');
    if (!good.has(token)) { if (stream) { refused.push(token); on.refusal(); } return json({ error: { code: 'UNAUTHENTICATED', message: 'invalid token' } }, 401); }
    if (stream) {
      let c!: ReadableStreamDefaultController<Uint8Array>;
      const body = new ReadableStream<Uint8Array>({ start: (x) => { c = x; } });
      init?.signal?.addEventListener('abort', () => { try { c.error(new DOMException('aborted', 'AbortError')); } catch { /* it has ended */ } });
      conns.push({ url, token, signal: init?.signal ?? undefined, end: () => c.close(), push: (id, title) => { items.unshift(item(id, title)); c.enqueue(new TextEncoder().encode(`id: ${id}\nevent: item\ndata: ${JSON.stringify(item(id, title))}\n\n`)); } });
      return new Response(body, { status: 200, headers: { 'Content-Type': 'text/event-stream' } });
    }
    if (url === '/v1/workspaces') return json({ workspaces: [{ workspaceId: 'w1', name: 'us-ops', displayName: 'US operations' }] });
    if (url === '/v1/me') return json({ subject: 'bob', tenant: 't', roles: ['ws-member'] });
    if (url.endsWith('/apps')) return json({ apps: [] });
    return json({ items });
  }) as unknown as typeof fetch;
  return { fetcher, conns, refused, on };
}
const start = (good: Set<string>, retryMs = 5) => {
  const s = server(good);
  const kv = new Map<string, string>([['idp-workspace.token', 'one']]);
  const api = new Api(s.fetcher, { getItem: (k) => kv.get(k) ?? null, setItem: (k, v) => void kv.set(k, v), removeItem: (k) => void kv.delete(k) }, retryMs);
  const view = render(<App api={api} />);
  return { ...s, api, view };
};
const quiet = () => { expect(screen.queryByRole('alert')).toBeNull(); expect(document.querySelector('.toast')).toBeNull(); };
const settle = (ms = 40) => act(() => new Promise<void>((r) => setTimeout(r, ms)));

describe('the inbox stream that ends with its token', () => {
  it('connects again with the current token and the last position, and says nothing', async () => {
    const good = new Set(['one', 'two']);
    const { conns, api } = start(good);
    await waitFor(() => expect(conns).toHaveLength(1));
    act(() => conns[0].push('10:a', 'First'));
    await screen.findByText('First');
    api.signIn('two'); // the refresh that ran before the expiry
    good.delete('one');
    act(() => conns[0].end());
    await waitFor(() => expect(conns).toHaveLength(2));
    expect(conns[1]).toMatchObject({ token: 'two', url: '/v1/workspaces/us-ops/inbox/stream?after=10%3Aa' });
    act(() => conns[1].push('11:b', 'Second'));
    await screen.findByText('Second');
    expect(screen.getByText('First')).toBeTruthy();
    quiet();
  });

  it('waits for the new token when it is not there yet (a page that slept), and says nothing', async () => {
    const good = new Set(['one', 'two']);
    const { conns, refused, on, api } = start(good);
    await waitFor(() => expect(conns).toHaveLength(1));
    good.delete('one');
    on.refusal = () => { if (refused.length === 3) api.signIn('two'); };
    act(() => conns[0].end());
    await waitFor(() => expect(conns).toHaveLength(2));
    await settle();
    quiet();
  });

  it('gives up, and says so, when the token stays refused', async () => {
    const good = new Set(['one']);
    const { conns, refused } = start(good);
    await waitFor(() => expect(conns).toHaveLength(1));
    good.delete('one');
    act(() => conns[0].end());
    await screen.findByRole('alert');
    const n = refused.length;
    await settle();
    expect(refused).toHaveLength(n);
    expect(n).toBeLessThanOrEqual(10);
  });

  it('is over when the member signs out, and starts again when somebody signs in', async () => {
    const good = new Set(['one', 'two']);
    const { conns, refused } = start(good);
    await waitFor(() => expect(conns).toHaveLength(1));
    fireEvent.click(screen.getByText('退出'));
    fireEvent.change(await screen.findByLabelText(/令牌/), { target: { value: 'two' } });
    expect(conns[0].signal?.aborted).toBe(true);
    await settle();
    expect(refused).toEqual([]);
    fireEvent.click(screen.getByText('登录'));
    await waitFor(() => expect(conns).toHaveLength(2));
    expect(conns[1].token).toBe('two');
    quiet();
  });
});
