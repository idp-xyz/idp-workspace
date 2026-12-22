// The network fails while the shell is open (ADR-0001 D78, D79): the token's refresh goes on until the login service says no, the inbox stream starts
// again with a new token, and what changed while the stream was away is in the list after it is back.
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { act, fireEvent, render, screen } from '@testing-library/react';
import { App } from '../src/App.tsx';
import { Api } from '../src/api.ts';

interface Item { itemId: string; title: string; version: number; [k: string]: unknown }
const item = (id: string, title = id, more: Record<string, unknown> = {}): Item => ({ itemId: id, workspaceId: 'w1', producer: 'p', externalRef: id, kind: 'task', title, ref: { system: 'external', kind: 't', id }, priority: 'normal', actions: [], entities: [], status: 'open', version: 1, createdAt: '', updatedAt: '', ...more });
interface Conn { url: string; token: string; signal: AbortSignal; push(it: Item): void; end(): void }
type Reply = Response | Error | Promise<Response>;

const json = (v: unknown, status = 200) => new Response(JSON.stringify(v), { status });
const refused = () => json({ error: { code: 'UNAUTHENTICATED', message: 'invalid token' } }, 401);

function shell(opts: { session?: { refreshToken?: string; expiresAt: number }; good?: string[]; streams?: boolean } = {}) {
  const s = {
    good: new Set(opts.good ?? ['one', 'two']), items: [item('a'), item('b')] as Item[], lists: 0, conns: [] as Conn[], refusedStreams: 0, refreshes: 0, discoveries: 0,
    stream: opts.streams ?? true,
    list: (): Reply => json({ items: s.items }),
    discovery: (): Reply => json({ authorization_endpoint: 'https://idp/auth', token_endpoint: 'https://idp/token' }),
    token: (): Reply => { s.good.add('two'); return json({ access_token: 'two', refresh_token: 'r2', expires_in: 300 }); },
  };
  const give = async (r: Reply) => { const x = await r; if (x instanceof Error) throw x; return x; };
  const fetcher = (async (url: string, init: RequestInit = {}) => {
    if (url.startsWith('https://idp/')) {
      if (url.includes('.well-known')) { s.discoveries++; return give(s.discovery()); }
      s.refreshes++;
      return give(s.token());
    }
    if (url === '/shell-config.json') return json({ devMode: true, version: 't', ...(opts.session ? { oidc: { issuer: 'https://idp/', clientId: 'shell', scope: 'openid' } } : {}) });
    const token = ((init.headers as Record<string, string>).Authorization ?? '').replace(/^Bearer /, '');
    const stream = url.includes('/inbox/stream');
    if (!s.good.has(token)) { if (stream) s.refusedStreams++; return refused(); }
    if (stream) {
      if (!s.stream) throw new TypeError('Failed to fetch');
      let c!: ReadableStreamDefaultController<Uint8Array>;
      const body = new ReadableStream<Uint8Array>({ start: (x) => { c = x; } });
      init.signal!.addEventListener('abort', () => { try { c.error(new DOMException('aborted', 'AbortError')); } catch { /* it has ended */ } });
      s.conns.push({ url, token, signal: init.signal!, end: () => c.close(), push: (it) => c.enqueue(new TextEncoder().encode(`id: ${it.version}:${it.itemId}\nevent: item\ndata: ${JSON.stringify(it)}\n\n`)) });
      return new Response(body, { status: 200 });
    }
    if (url === '/v1/workspaces') return json({ workspaces: [{ workspaceId: 'w1', name: 'us-ops', displayName: 'US operations' }] });
    if (url === '/v1/me') return json({ subject: 'bob', tenant: 't', roles: ['ws-member'] });
    if (url.endsWith('/apps')) return json({ apps: [] });
    if (url.endsWith('/marks')) { const id = url.split('/').at(-2)!; const it = { ...s.items.find((x) => x.itemId === id)!, ...(JSON.parse(String(init.body)).read ? { readAt: 'now' } : { archivedAt: 'now' }) }; return json(it); }
    s.lists++;
    return give(s.list());
  }) as unknown as typeof fetch;
  vi.stubGlobal('fetch', fetcher);
  sessionStorage.setItem('idp-workspace.token', 'one');
  if (opts.session) sessionStorage.setItem('idp-workspace.session', JSON.stringify(opts.session));
  render(<App api={new Api(fetcher)} />);
  return s;
}
const pass = (ms = 0) => act(async () => { await vi.advanceTimersByTimeAsync(ms); });
const titles = () => [...document.querySelectorAll('.inbox-view .title, .inbox-view h3, .inbox-view strong')].map((x) => x.textContent!.trim()).filter((t) => /^[a-z]\w*$/.test(t));
const signedOut = () => screen.queryByLabelText(/开发令牌/) !== null;
/** the stream breaks, and the page is connected again */
const flap = async (s: { conns: Conn[] }) => { const n = s.conns.length; s.conns[n - 1].end(); await pass(2100); expect(s.conns).toHaveLength(n + 1); };

beforeEach(() => { vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout', 'setInterval', 'clearInterval', 'Date'] }); });
afterEach(() => { vi.useRealTimers(); vi.unstubAllGlobals(); sessionStorage.clear(); });

describe('the token\'s refresh (N10)', () => {
  const session = () => ({ refreshToken: 'r1', expiresAt: Date.now() + 70_000 }); // the refresh runs after 10 s

  it('is tried again after network errors, and nobody is signed out', async () => {
    const s = shell({ session: session() });
    await pass(20);
    const good = s.token;
    s.token = () => new TypeError('Failed to fetch');
    await pass(10_100);
    expect(s.refreshes).toBe(1);
    expect(signedOut()).toBe(false);
    await pass(1500);
    expect(s.refreshes).toBe(2);
    s.token = good;
    await pass(3000);
    expect(s.refreshes).toBe(3);
    expect(signedOut()).toBe(false);
    expect(sessionStorage.getItem('idp-workspace.token')).toBe('two');
    expect(titles()).toEqual(['a', 'b']);
  });

  for (const [name, reply] of [['429', () => json({ error: 'slow_down' }, 429)], ['503', () => json({ error: 'temporarily_unavailable' }, 503)], ['a 404 that is not the login service\'s', () => new Response('<html>', { status: 404 })], ['an answer without a token', () => new Response('<html>', { status: 200 })]] as const) {
    it(`is tried again after ${name}`, async () => {
      const s = shell({ session: session() });
    await pass(20);
      const good = s.token;
      s.token = reply;
      await pass(10_100);
      s.token = good;
      await pass(1500);
      expect(s.refreshes).toBe(2);
      expect(sessionStorage.getItem('idp-workspace.token')).toBe('two');
    });
  }

  it('is tried again when the discovery document cannot be read, for as long as it takes', async () => {
    const s = shell({ session: session() });
    await pass(20);
    const good = s.discovery;
    s.discovery = () => new Response('', { status: 502 });
    await pass(10_100 + 600_000);
    expect(signedOut()).toBe(false);
    expect(s.discoveries).toBeGreaterThan(15);
    expect(s.discoveries).toBeLessThan(30); // 30 s apart in the end
    s.discovery = good;
    await pass(30_000);
    expect(sessionStorage.getItem('idp-workspace.token')).toBe('two');
  });

  it('signs out when the login service refuses the refresh token', async () => {
    const s = shell({ session: session() });
    await pass(20);
    s.token = () => json({ error: 'invalid_grant' }, 400);
    await pass(10_100);
    expect(signedOut()).toBe(true);
    await pass(60_000);
    expect(s.refreshes).toBe(1);
  });

  it('a page that comes back with an expired token refreshes it instead of signing out', async () => {
    const s = shell({ session: { refreshToken: 'r1', expiresAt: Date.now() - 1000 }, good: ['two'] });
    await pass(20);
    expect(signedOut()).toBe(false);
    await pass(5100);
    expect(s.refreshes).toBe(1);
    expect(screen.queryByRole('alert')).toBeNull();
    expect(titles()).toEqual(['a', 'b']);
  });

  it('an answer that comes after the member signed out signs nobody in', async () => {
    const s = shell({ session: session() });
    await pass(20);
    let answer!: (r: Response) => void;
    s.token = () => new Promise<Response>((r) => { answer = r; });
    await pass(10_100);
    fireEvent.click(screen.getByText('退出'));
    await pass();
    answer(json({ access_token: 'two', refresh_token: 'r2', expires_in: 300 }));
    await pass();
    expect(signedOut()).toBe(true);
    expect(sessionStorage.getItem('idp-workspace.token')).toBeNull();
  });
});

describe('the inbox stream and the token (6.4)', () => {
  it('starts again with the new token, from the last position, after it had given up', async () => {
    const s = shell({ session: { refreshToken: 'r1', expiresAt: Date.now() + 70_000 } });
    const good = s.token;
    await pass(20);
    s.conns[0].push(item('c', 'c', { version: 7 }));
    await pass();
    s.token = () => new TypeError('Failed to fetch');
    s.good.delete('one');
    s.conns[0].end();
    await pass(30_000);
    const n = s.refusedStreams;
    await pass(4000);
    expect(s.refusedStreams).toBe(n); // it gave up
    s.token = good;
    await pass(31_000);
    expect(s.conns).toHaveLength(2);
    expect(s.conns[1].token).toBe('two');
    expect(s.conns[1].url).toContain('after=7%3Ac');
    expect(screen.queryByRole('alert')).toBeNull();
    expect(titles()).toContain('c');
  });
});

describe('the list after the stream was away (N11)', () => {
  it('is read again when the stream is back, and once in 30 s however often it breaks', async () => {
    const s = shell();
    await pass(100);
    expect(s.lists).toBe(1); // not on the first connection
    s.items = [item('n'), item('a', 'a2', { version: 2 }), item('b')];
    await flap(s);
    expect(s.lists).toBe(2);
    expect(titles()).toEqual(['n', 'a2', 'b']);
    for (let i = 0; i < 10; i++) await flap(s);
    expect(s.lists).toBe(2);
    s.items = [item('b')];
    await pass(12_000); // what changed in between is not forgotten either
    expect(s.lists).toBe(3);
    expect(titles()).toEqual(['b']);
  });

  it('an item archived elsewhere leaves, though its version is the same', async () => {
    const s = shell();
    await pass(100);
    s.items = [item('a', 'a', { archivedAt: 'then' }), item('b')];
    await flap(s);
    expect(titles()).toEqual(['b']);
  });

  it('what came while it was read stands: a mark of the member, a change, a new item; an older version does not', async () => {
    const s = shell();
    s.items = [item('a'), item('b'), item('c'), item('d')];
    await pass(100);
    let answer!: (r: Response) => void;
    s.list = () => new Promise<Response>((r) => { answer = r; });
    await flap(s);
    expect(s.lists).toBe(2);
    const row = [...document.querySelectorAll('.inbox-view li')].find((li) => li.textContent!.includes('b'))!;
    fireEvent.click([...row.querySelectorAll('button')].find((b) => b.textContent === '归档')!);
    s.conns.at(-1)!.push(item('c', 'c3', { version: 3 }));
    s.conns.at(-1)!.push(item('d', 'd2', { version: 2 }));
    s.conns.at(-1)!.push(item('n'));
    await pass();
    expect(titles()).toEqual(['n', 'd2', 'c3', 'a']);
    answer(json({ items: [item('c', 'c2', { version: 2 }), item('d', 'd4', { version: 4 }), item('b'), item('x')] }));
    await pass();
    expect(titles()).toEqual(['n', 'd4', 'c3', 'x']); // in the order the member sees them; a is gone, b stays archived
  });

  it('is read again when it could not be read the first time', async () => {
    const s = shell();
    const good = s.list;
    s.list = () => json({ error: { code: 'INTERNAL', message: 'x' } }, 500);
    await pass(100);
    expect(screen.queryByRole('alert')).toBeTruthy();
    s.list = good;
    await pass(30_100);
    expect(titles()).toEqual(['a', 'b']);
    expect(screen.queryByRole('alert')).toBeNull();
  });

  it('is read again when the first connection comes late', async () => {
    const s = shell({ streams: false });
    await pass(20);
    await pass(10_000);
    expect(s.lists).toBe(1);
    s.stream = true;
    await pass(2100);
    expect(s.conns).toHaveLength(1);
    expect(s.lists).toBe(2);
  });

  it('does not lose what the stream brought before the first list came', async () => {
    const s = shell();
    let answer!: (r: Response) => void;
    s.list = () => new Promise<Response>((r) => { answer = r; });
    await pass(100);
    s.conns[0].push(item('n'));
    await pass();
    answer(json({ items: s.items }));
    await pass();
    expect(titles()).toEqual(['n', 'a', 'b']);
  });

  it('N7: a stream that carries no byte for 45 s is given up and made again', async () => {
    const s = shell();
    await pass(20);
    await pass(44_900);
    expect(s.conns[0].signal.aborted).toBe(false);
    await pass(1500);
    expect(s.conns[0].signal.aborted).toBe(true);
    await pass(2100);
    expect(s.conns).toHaveLength(2);
    expect(s.lists).toBe(2);
  });
});
