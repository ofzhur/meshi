// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { screen, waitFor, within } from '@testing-library/react';
import { describe, expect, it } from 'vitest';
import { createMockState, mutations } from '../../test/mockApi';
import { accessReadOnly, renderAdmin, type RenderAdminOptions } from '../../test/mockAdminApi';

async function openSessions(opts: RenderAdminOptions = {}) {
  const r = renderAdmin({ path: '/admin/sessions', ...opts });
  await screen.findByRole('heading', { level: 2, name: 'Sessions' });
  await waitFor(() => expect(screen.getAllByTestId('session-row').length).toBeGreaterThan(0));
  return r;
}

describe('sessions page', () => {
  it("lists everyone's sessions with method, times and address, and nothing about the browser", async () => {
    await openSessions();
    const rows = screen.getAllByTestId('session-row');
    expect(rows).toHaveLength(5);
    const own = screen.getByRole('row', { name: 'Session of alice' });
    expect(within(own).getByText('this session')).toBeInTheDocument();
    expect(within(own).queryByRole('button', { name: /^End session/ })).not.toBeInTheDocument();

    expect(screen.getAllByRole('row', { name: 'Session of otto' })).toHaveLength(2);
    const token = screen.getByRole('row', { name: 'Session of API token' });
    expect(within(token).getByText('192.0.2.77')).toBeInTheDocument();

    const headers = within(screen.getByRole('table', { name: 'Sessions' }))
      .getAllByRole('columnheader')
      .map((h) => h.textContent);
    expect(headers).toEqual(expect.arrayContaining(['User', 'Signed in with', 'Last activity', 'Address']));
    expect(headers.join(' ')).not.toMatch(/browser|agent|device/i);
    expect(screen.getByText('5 sessions')).toBeInTheDocument();
  });

  it('filters by user from the address', async () => {
    const state = createMockState();
    const { user, router } = await openSessions({ state, path: '/admin/sessions?user=otto' });
    await waitFor(() => expect(screen.getAllByTestId('session-row')).toHaveLength(2));
    expect(screen.getByLabelText('User')).toHaveValue('otto');
    expect(state.requests.some((r) => r.path === '/api/v1/sessions?user=otto')).toBe(true);

    await user.selectOptions(screen.getByLabelText('User'), '');
    await waitFor(() => expect(screen.getAllByTestId('session-row')).toHaveLength(5));
    expect(router.state.location.search).toBe('');
  });

  it("ends someone else's session after confirmation", async () => {
    const state = createMockState();
    const { user } = await openSessions({ state });
    await user.click(screen.getByRole('button', { name: 'End session of bob from 198.51.100.20' }));
    const dialog = await screen.findByRole('dialog', { name: 'End the session of bob?' });
    await user.click(within(dialog).getByRole('button', { name: 'End session' }));
    await waitFor(() => expect(screen.queryByRole('row', { name: 'Session of bob' })).not.toBeInTheDocument());
    expect(mutations(state)).toEqual([{ method: 'DELETE', path: '/api/v1/sessions/s-01jother0000000000000001', body: undefined }]);
  });

  it('offers no End without access.manage', async () => {
    const state = createMockState();
    await openSessions({ state, overrides: [accessReadOnly(state)] });
    expect(screen.getAllByTestId('session-row')).toHaveLength(5);
    expect(screen.queryByRole('button', { name: /^End session/ })).not.toBeInTheDocument();
  });
});
