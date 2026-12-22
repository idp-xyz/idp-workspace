// A tab opened before a deployment asks for a chunk that is gone (R6): the block says so and the conversation goes on.
import { describe, expect, it, vi } from 'vitest';
import { render, screen, waitFor, within } from '@testing-library/react';
import { SurfaceBlock } from '../src/SurfaceBlock.tsx';
import { snapshot } from './surfaceFixtures.ts';

vi.mock('../src/surface/render/SurfaceView.tsx', () => { throw new Error('Failed to fetch dynamically imported module'); });

describe('the surface\'s code cannot be loaded', () => {
  it('asks to reload the page', async () => {
    render(<><p>对话还在</p><SurfaceBlock block={{ kind: 'surface', runId: 'ws_1', event: snapshot() }} /></>);
    await waitFor(() => expect(within(screen.getByRole('group', { name: '界面' })).getByRole('status').textContent).toBe('界面组件没能加载，请刷新页面'));
    expect(screen.getByText('对话还在')).toBeTruthy();
  });
});
