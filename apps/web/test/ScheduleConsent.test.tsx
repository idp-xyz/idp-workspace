// The page the identity provider sends the browser back to (ADR-0001 D129, D133), in the shell: finished once, with the member's own token, and nothing of what
// the redirect carried stays in the address, the history, the storage or the page.
import { StrictMode } from 'react';
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { App } from '../src/App.tsx';
import Schedules from '../src/Schedules.tsx';
import { ACTIVE, GRANT, NOW, OWN, json, offline, refusal, service } from './schedulesDouble.ts';

const FINISH = `${GRANT}/finish`;
const BACK = '/schedules/callback?code=C%2F1%2Bsecret&state=S%20T-secret&iss=https%3A%2F%2Fidp.example%2Frealms%2Fx&session_state=q';
const press = (name: string | RegExp) => fireEvent.click(screen.getByRole('button', { name }));
type Service = ReturnType<typeof service>;
/** the shell at an address, as the browser opens it */
function open(svc: Service, at = BACK) {
  window.history.replaceState(null, '', at);
  return render(<StrictMode><App api={svc.api} /></StrictMode>);
}
/** nothing the redirect carried is left anywhere the page could keep it */
function nothingKept() {
  const all = [window.location.href, JSON.stringify(window.history.state), document.body.innerHTML, JSON.stringify({ ...sessionStorage }), JSON.stringify({ ...localStorage })].join('\n');
  expect(all).not.toMatch(/secret|C%2F1|idp\.example/);
}

beforeEach(() => {
  vi.stubEnv('TZ', 'Asia/Shanghai');
  vi.useFakeTimers({ now: NOW, shouldAdvanceTime: true });
  sessionStorage.clear();
  localStorage.clear();
});
afterEach(() => { vi.useRealTimers(); vi.unstubAllEnvs(); vi.restoreAllMocks(); window.history.replaceState(null, '', '/'); });

describe('the consent comes back', () => {
  it('is finished once with the member\'s token, exactly as received, and leads to the page', async () => {
    const svc = service({ grant: { state: 'none', held: false } });
    const logs = [vi.spyOn(console, 'log'), vi.spyOn(console, 'error'), vi.spyOn(console, 'warn')];
    open(svc);
    expect(window.location.pathname + window.location.search).toBe('/schedules/callback');
    expect((await screen.findByText(/定时任务可以运行了/)).textContent).toBe('定时任务可以运行了，有效到 2027年3月20日。等着同意的任务会自动开始。');
    expect(document.activeElement).toBe(screen.getByRole('heading', { name: '已经同意' }));
    expect(svc.of('POST', FINISH)).toHaveLength(1);
    expect(svc.of('POST', FINISH)[0]).toMatchObject({ headers: { Authorization: 'Bearer tok' }, body: { code: 'C/1+secret', state: 'S T-secret', iss: 'https://idp.example/realms/x', error: '' } });
    nothingKept();
    expect(logs.flatMap((l) => l.mock.calls)).toEqual([]);
    press('去看定时任务');
    await screen.findByRole('heading', { name: '晨报' });
    await waitFor(() => expect(window.location.pathname).toBe('/schedules'));
  });
  it('waits until the sign-in works', async () => {
    const svc = service();
    let answer!: (r: Response) => void;
    svc.answer('GET /v1/me', () => new Promise((done) => { answer = done; }), () => new Promise(() => {}));
    open(svc);
    await act(async () => { await vi.advanceTimersByTimeAsync(5_000); });
    expect(svc.of('POST', FINISH)).toHaveLength(0);
    await act(async () => { answer(json({ subject: 'zoe', tenant: 't', roles: [], schedules: true })); await vi.advanceTimersByTimeAsync(0); });
    await waitFor(() => expect(svc.of('POST', FINISH)).toHaveLength(1));
  });
  it('one refused, expired, another\'s or unknown is told in words, with a way to begin again', async () => {
    for (const [status, code, words] of [
      [400, 'SCHEDULE_GRANT_DENIED', '你在身份系统的页面上没有同意，什么都没有改变。'], [400, 'SCHEDULE_GRANT_STATE_EXPIRED', '这次同意已经超时，10 分钟内要完成。'],
      [403, 'SCHEDULE_GRANT_MISMATCH', '身份系统那边登录的是另一个账号，这次同意没有保存。请先在那边换成你自己的账号，再来一次。'], [400, 'BRAND_NEW', '这次同意没有完成。'],
    ] as const) {
      const svc = service({ grant: { state: 'none', held: false } });
      svc.answer(`POST ${FINISH}`, refusal(status, code, 'C/1+secret at https://idp.example'));
      const r = open(svc);
      expect((await screen.findByRole('alert')).textContent).toBe(words);
      expect(screen.getByRole('heading', { name: '这次同意没有完成' })).toBeTruthy();
      nothingKept();
      expect(screen.getByRole('button', { name: '重新同意' })).toBeTruthy();
      r.unmount();
    }
  });
  it('begins again at an address only, and says why it could not', async () => {
    const svc = service({ grant: { state: 'none', held: false } }), navigate = vi.fn();
    svc.answer(`POST ${FINISH}`, refusal(400, 'SCHEDULE_GRANT_DENIED'));
    svc.answer(`POST ${GRANT}`, offline(), json({ url: 'javascript:alert(1)' }));
    render(<Schedules api={svc.api} ws={null} apps={[]} ready={{}} confirm={async () => true} notify={() => {}} returned={{ code: '', state: 'S', iss: '', error: 'access_denied' }} onReturned={() => {}} navigate={navigate} />);
    await screen.findByText(/没有同意，什么都没有改变/);
    expect(svc.of('POST', FINISH)[0].body).toEqual({ code: '', state: 'S', iss: '', error: 'access_denied' });
    press('重新同意');
    expect(await screen.findByText('没有连上服务器，请再试一次。')).toBeTruthy();
    press('重新同意');
    expect(await screen.findByText('没有得到可用的同意页面，请联系管理员。')).toBeTruthy();
    expect(navigate).not.toHaveBeenCalled();
    press('重新同意');
    await waitFor(() => expect(navigate).toHaveBeenCalledWith('https://login.example/auth?scope=openid+offline_access'));
  });
  it('used in another tab, or without an answer: the consent that stands is told', async () => {
    for (const bad of [refusal(400, 'SCHEDULE_GRANT_STATE_INVALID'), offline()]) {
      const svc = service({ grant: ACTIVE });
      svc.answer(`POST ${FINISH}`, bad);
      const r = open(svc);
      expect(await screen.findByText('不过你的授权现在是有效的，到 2027年3月20日 为止，不用再做什么。')).toBeTruthy();
      expect(screen.queryByRole('button', { name: '重新同意' })).toBeNull();
      r.unmount();
    }
  });
  it('a sign-in that has run out has not used it up: the next token finishes it', async () => {
    const svc = service({ grant: { state: 'none', held: false } });
    sessionStorage.setItem('idp-workspace.session', JSON.stringify({ refreshToken: 'r', expiresAt: NOW - 1 }));
    svc.answer('GET /shell-config.json', ...[1, 2].map(() => json({ devMode: false, version: 't', oidc: { issuer: 'https://login.example', clientId: 'c' } })));
    svc.answer(`POST ${FINISH}`, refusal(401, 'UNAUTHENTICATED'));
    vi.stubGlobal('fetch', vi.fn(async (url: string) => (url.includes('openid-configuration') ? json({ issuer: 'https://login.example', authorization_endpoint: 'https://login.example/a', token_endpoint: 'https://login.example/t' }) : json({ access_token: 'fresh', refresh_token: 'r2', expires_in: 900 }))));
    open(svc);
    expect((await screen.findByRole('alert')).textContent).toBe('登录已失效，这次同意还没有完成。');
    await act(async () => { await vi.advanceTimersByTimeAsync(6_000); });
    await screen.findByRole('heading', { name: '已经同意' });
    expect(svc.of('POST', FINISH).map((c) => c.headers.Authorization)).toEqual(['Bearer tok', 'Bearer fresh']);
    vi.unstubAllGlobals();
  });
  it('a sign-in that led away from it: the member is told to begin again, and nothing was kept', async () => {
    const svc = service({ grant: { state: 'none', held: false } });
    svc.store.clear(); // nobody is signed in
    const r = open(svc);
    await screen.findByText(/开发令牌/);
    expect(svc.of('POST', FINISH)).toHaveLength(0);
    nothingKept();
    r.unmount();
    const back = service({ grant: { state: 'none', held: false } });
    open(back, '/');
    expect((await screen.findByRole('alert')).textContent).toBe('登录之前的那次同意没有完成，请再来一次。');
    expect(back.of('POST', FINISH)).toHaveLength(0);
    expect(Object.keys({ ...sessionStorage }).filter((k) => /consent/.test(k))).toEqual([]);
  });
  it('loaded again there is nothing to finish: the page is shown', async () => {
    const svc = service();
    const r = open(svc);
    await screen.findByRole('heading', { name: '已经同意' });
    r.unmount();
    const again = service();
    open(again, window.location.pathname); // what a reload finds
    await screen.findByRole('heading', { name: '晨报' });
    expect(again.of('POST', FINISH)).toHaveLength(0);
    expect(again.of('GET', OWN).length).toBeGreaterThan(0);
    await waitFor(() => expect(window.location.pathname).toBe('/schedules'));
  });
  it('is not finished when the service has no scheduled tasks', async () => {
    const svc = service({ me: { schedules: false } });
    open(svc);
    await screen.findByText('收件箱是空的。');
    expect(svc.calls.filter((c) => /schedules/.test(c.path))).toEqual([]);
    await waitFor(() => expect(window.location.pathname).toBe('/'));
  });
  it('an administrator\'s stop is told with it', async () => {
    const svc = service();
    svc.answer(`POST ${FINISH}`, json({ ...ACTIVE, held: true }));
    open(svc);
    expect(await screen.findByText('管理员停用了你的定时任务，恢复之前不会运行。')).toBeTruthy();
  });
});
