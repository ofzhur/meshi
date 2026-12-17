// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { screen, waitFor, within } from '@testing-library/react';
import { describe, expect, it } from 'vitest';
import { createMockState, mutations } from '../../test/mockApi';
import { infoWithBelowFloor, renderAdmin } from '../../test/mockAdminApi';

describe('roles page', () => {
  it('lists the roles and what each permission allows', async () => {
    renderAdmin({ path: '/admin/roles' });
    await screen.findByRole('heading', { level: 2, name: 'Roles' });
    await waitFor(() => expect(screen.getAllByTestId('role-row')).toHaveLength(4));
    const operator = screen.getByRole('row', { name: 'Role operator' });
    expect(within(within(operator).getByRole('list', { name: 'Permissions of operator' })).getAllByRole('listitem').map((li) => li.textContent)).toEqual([
      'inventory.read',
      'hosts.operate',
      'hosts.update',
      'accounts.sync',
      'hosts.install',
    ]);
    const userAdmin = screen.getByRole('row', { name: 'Role user-admin' });
    expect(within(userAdmin).getByText('all only')).toBeInTheDocument();
    expect(screen.getByRole('table', { name: 'Permissions' })).toBeInTheDocument();
  });
});

describe('settings page', () => {
  it('lists every setting below its floor, and changes nothing', async () => {
    const state = createMockState();
    renderAdmin({
      path: '/admin/settings',
      state,
      overrides: [
        infoWithBelowFloor(state, [
          { setting: 'lockout.attempts', value: '20', floor: '10', source: 'PCI DSS 8.3.4' },
          { setting: 'sessions.idleTimeout', value: '1h', floor: '15m', source: 'PCI DSS 8.2.8' },
        ]),
      ],
    });
    await screen.findByRole('heading', { level: 2, name: 'Settings' });
    const table = await screen.findByRole('table', { name: 'Settings below their floor' });
    const rows = within(table).getAllByTestId('below-floor-row');
    expect(rows).toHaveLength(2);
    expect(rows[0]).toHaveTextContent('lockout.attempts');
    expect(rows[0]).toHaveTextContent('PCI DSS 8.3.4');

    expect(screen.getByText('15 to 128 characters')).toBeInTheDocument();
    expect(screen.getByText(/minutes without activity/)).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /save|change|edit/i })).not.toBeInTheDocument();
    expect(mutations(state)).toEqual([]);
  });

  it('says when every setting is at or above its floor', async () => {
    renderAdmin({ path: '/admin/settings' });
    expect(await screen.findByTestId('no-below-floor')).toHaveTextContent('Every setting is at or above its floor.');
  });
});
