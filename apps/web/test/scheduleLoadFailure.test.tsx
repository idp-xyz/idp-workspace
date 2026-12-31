// A tab opened before a deployment asks for a file that is gone (ADR-0001 D133): the page says so, and the inbox shows its items as they came.
import { render, screen } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { App } from '../src/App.tsx';
import { service } from './schedulesDouble.ts';

vi.mock('../src/Schedules.tsx', () => { throw new Error('Failed to fetch dynamically imported module'); });
vi.mock('../src/scheduleItems.ts', () => { throw new Error('Failed to fetch dynamically imported module'); });
afterEach(() => window.history.replaceState(null, '', '/'));

describe('what is loaded on demand cannot be loaded', () => {
  it('the page asks to load the shell again', async () => {
    window.history.replaceState(null, '', '/schedules');
    render(<App api={service().api} />);
    expect((await screen.findByRole('alert')).textContent).toBe('这个页面没能加载，请刷新后再试。');
  });
  it('an item of the scheduled tasks is shown as the service wrote it', async () => {
    render(<App api={service({ inbox: [{ itemId: 'i', workspaceId: 'w1', producer: 'idp-workspace', externalRef: 'e', kind: 'notification', title: '晨报 — not run', summary: 'It did not run: the service was not available at that time.',
      ref: { system: 'app:orders', kind: 'schedule', id: 'x' }, priority: 'normal', actions: [], entities: [], status: 'open', version: 1, createdAt: '', updatedAt: '' }] }).api} />);
    expect(await screen.findByText('It did not run: the service was not available at that time.')).toBeTruthy();
    expect(screen.getByText('晨报')).toBeTruthy();
  });
});
