// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import type { QueryClient } from '@tanstack/react-query';
import { screen, waitFor, within } from '@testing-library/react';
import type { UserEvent } from '@testing-library/user-event';
import { describe, expect, it } from 'vitest';
import { createMockState, mutations } from '../../test/mockApi';
import { accessReadOnly, renderAdmin, TEMPORARY_PASSWORD, type RenderAdminOptions } from '../../test/mockAdminApi';
import { ADMIN_TOKEN } from '../../test/mockAuth';

async function openUsers(opts: RenderAdminOptions = {}) {
  const r = renderAdmin({ path: '/admin/users', ...opts });
  await screen.findByRole('heading', { level: 2, name: 'Users' });
  await waitFor(() => expect(screen.getAllByTestId('user-row').length).toBeGreaterThan(0));
  return r;
}

const row = (name: string) => screen.getByRole('row', { name: `User ${name}` });

/** The mutations in the cache whose answer still holds the temporary password. */
const cachedPasswords = (qc: QueryClient) =>
  qc
    .getMutationCache()
    .getAll()
    .filter((m) => JSON.stringify(m.state.data ?? null).includes(TEMPORARY_PASSWORD));

async function choose(user: UserEvent, name: string, item: string) {
  await user.click(within(row(name)).getByRole('button', { name: `Actions for ${name}` }));
  await user.click(await screen.findByRole('menuitem', { name: new RegExp(`^${item}`) }));
}

describe('administration', () => {
  it('opens at the users, with a tab for each page', async () => {
    const { router } = renderAdmin({ path: '/admin' });
    await screen.findByRole('heading', { level: 1, name: 'Administration' });
    await waitFor(() => expect(router.state.location.pathname).toBe('/admin/users'));
    const nav = screen.getByRole('navigation', { name: 'Administration' });
    expect(within(nav).getAllByRole('link').map((a) => a.textContent)).toEqual([
      'Users',
      'Role bindings',
      'Sessions',
      'Identity providers',
      'Roles',
      'Settings',
    ]);
  });

  it('keeps the namespace of the lists in the URL', async () => {
    const { router } = renderAdmin({ path: '/admin?namespace=lab' });
    await screen.findByRole('heading', { level: 1, name: 'Administration' });
    await waitFor(() => expect(router.state.location.pathname).toBe('/admin/users'));
    expect(router.state.location.search).toBe('?namespace=lab');
    const nav = screen.getByRole('navigation', { name: 'Administration' });
    expect(within(nav).getByRole('link', { name: 'Sessions' })).toHaveAttribute('href', '/admin/sessions?namespace=lab');
    expect(screen.getByRole('link', { name: 'Hosts' })).toHaveAttribute('href', '/?namespace=lab');
  });

  it('is closed to people without access.read', async () => {
    renderAdmin({ path: '/admin/users', signedInAs: 'bob' });
    expect(await screen.findByText('No access to administration')).toBeInTheDocument();
    expect(screen.queryByRole('navigation', { name: 'Administration' })).not.toBeInTheDocument();
    expect(screen.queryByRole('table', { name: 'Users' })).not.toBeInTheDocument();
  });

  it('is closed to API tokens, whatever their role', async () => {
    renderAdmin({ path: '/admin/users', token: ADMIN_TOKEN });
    expect(await screen.findByText('No access to administration')).toBeInTheDocument();
    expect(screen.getByText(/API tokens never manage access/)).toBeInTheDocument();
  });
});

describe('users page', () => {
  it('lists the users with their sign-in, access, two-factor and state', async () => {
    await openUsers();
    expect(screen.getAllByTestId('user-row')).toHaveLength(9);

    const alice = row('alice');
    expect(within(alice).getByText('you')).toBeInTheDocument();
    expect(within(within(alice).getByRole('list', { name: 'Roles' })).getAllByRole('listitem').map((li) => li.textContent)).toEqual(
      expect.arrayContaining([expect.stringContaining('admin'), expect.stringContaining('user-admin')]),
    );
    expect(within(alice).getByText('9 codes left')).toBeInTheDocument();

    const carol = row('google-carol');
    expect(within(carol).getByText('At the provider')).toBeInTheDocument();
    expect(within(carol).getByText(/Google/)).toBeInTheDocument();

    expect(within(row('lena')).getByTestId('user-state')).toHaveTextContent('Locked');
    expect(within(row('lena')).getByText(/until/)).toBeInTheDocument();
    expect(within(row('max')).getByTestId('user-state')).toHaveTextContent('Inactive');
    expect(within(row('dora')).getByTestId('user-state')).toHaveTextContent('Disabled');
    expect(within(row('nina')).getByTestId('user-state')).toHaveTextContent('Password change pending');
    expect(within(row('nina')).getByText('Off')).toBeInTheDocument();
  });

  it('creates a local user and shows the temporary password once', async () => {
    const state = createMockState();
    const { user, queryClient } = await openUsers({ state });
    await user.click(screen.getByRole('button', { name: 'New local user' }));
    const dialog = await screen.findByRole('dialog', { name: 'New local user' });
    await user.type(within(dialog).getByLabelText(/^User name/), 'Eve');
    await user.click(within(dialog).getByRole('button', { name: 'Create user' }));
    expect(within(dialog).getByLabelText(/^User name/)).toHaveAccessibleDescription(/lower-case letters/);
    expect(mutations(state)).toEqual([]);

    await user.clear(within(dialog).getByLabelText(/^User name/));
    await user.type(within(dialog).getByLabelText(/^User name/), 'eve');
    await user.type(within(dialog).getByLabelText(/^Display name/), 'Eve Example');
    await user.click(within(dialog).getByRole('button', { name: 'Create user' }));

    const shown = await screen.findByRole('dialog', { name: 'User eve created' });
    expect(within(shown).getByTestId('temporary-password')).toHaveTextContent(TEMPORARY_PASSWORD);
    expect(within(shown).getByRole('button', { name: 'Copy the temporary password' })).toBeInTheDocument();
    expect(within(shown).getByText(/shown only now/)).toBeInTheDocument();
    expect(mutations(state)).toEqual([
      { method: 'POST', path: '/api/v1/users', body: expect.objectContaining({ name: 'eve', displayName: 'Eve Example' }) as unknown },
    ]);

    await user.click(within(shown).getByRole('button', { name: 'Done' }));
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
    expect(screen.queryByText(TEMPORARY_PASSWORD)).not.toBeInTheDocument();
    expect(await screen.findByRole('row', { name: 'User eve' })).toBeInTheDocument();
    await waitFor(() => expect(cachedPasswords(queryClient)).toEqual([]));
  });

  it('offers a grant right after creating a user, and saves nothing without confirmation', async () => {
    const state = createMockState();
    const { user } = await openUsers({ state });
    await user.click(screen.getByRole('button', { name: 'New local user' }));
    const dialog = await screen.findByRole('dialog', { name: 'New local user' });
    await user.type(within(dialog).getByLabelText(/^User name/), 'eve');
    await user.click(within(dialog).getByRole('button', { name: 'Create user' }));
    const shown = await screen.findByRole('dialog', { name: 'User eve created' });
    await user.click(within(shown).getByRole('button', { name: /Grant a role/ }));

    const grant = await screen.findByRole('dialog', { name: 'Grant a role' });
    expect(within(grant).getByRole('combobox', { name: 'Subject 1 name' })).toHaveValue('eve');
    await user.click(within(grant).getByRole('button', { name: 'Cancel' }));
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
    expect(mutations(state).map((m) => `${m.method} ${m.path}`)).toEqual(['POST /api/v1/users']);
  });

  it('resets a password with a reason and shows the new temporary password', async () => {
    const state = createMockState();
    const { user, queryClient } = await openUsers({ state });
    await choose(user, 'bob', 'Reset password');
    let dialog = await screen.findByRole('dialog', { name: 'Reset the password of bob?' });
    await user.click(within(dialog).getByRole('button', { name: 'Reset password' }));
    expect(within(dialog).getByLabelText(/^Reason/)).toHaveAccessibleDescription('is required');
    await user.type(within(dialog).getByLabelText(/^Reason/), 'ok');
    await user.click(within(dialog).getByRole('button', { name: 'Reset password' }));
    expect(within(dialog).getByLabelText(/^Reason/)).toHaveAccessibleDescription('at least 3 characters');
    await user.clear(within(dialog).getByLabelText(/^Reason/));
    expect(mutations(state)).toEqual([]);

    await user.type(within(dialog).getByLabelText(/^Reason/), 'TICKET-42 forgot password');
    await user.click(within(dialog).getByRole('button', { name: 'Reset password' }));

    let shown = await screen.findByRole('dialog', { name: 'Password of bob reset' });
    expect(within(shown).getByTestId('temporary-password')).toHaveTextContent(TEMPORARY_PASSWORD);
    expect(within(shown).queryByRole('button', { name: /Grant a role/ })).not.toBeInTheDocument();
    // The authenticator stays.
    expect(shown).not.toHaveTextContent('two-factor');
    expect(mutations(state)).toEqual([
      { method: 'POST', path: '/api/v1/users/bob/password-reset', body: { reason: 'TICKET-42 forgot password', resetMFA: false } },
    ]);
    await user.click(within(shown).getByRole('button', { name: 'Done' }));
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());

    await choose(user, 'bob', 'Reset password');
    dialog = await screen.findByRole('dialog', { name: 'Reset the password of bob?' });
    await user.type(within(dialog).getByLabelText(/^Reason/), 'TICKET-45 phone lost too');
    await user.click(within(dialog).getByRole('checkbox', { name: 'Also reset two-factor authentication' }));
    await user.click(within(dialog).getByRole('button', { name: 'Reset password' }));
    shown = await screen.findByRole('dialog', { name: 'Password and two-factor authentication of bob reset' });
    expect(mutations(state)[1]!.body).toEqual({ reason: 'TICKET-45 phone lost too', resetMFA: true });

    await user.click(within(shown).getByRole('button', { name: 'Done' }));
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
    await waitFor(() => expect(cachedPasswords(queryClient)).toEqual([]));
  });

  it('gives a temporary password with a reset of two-factor authentication', async () => {
    const state = createMockState();
    const { user } = await openUsers({ state });
    await choose(user, 'bob', 'Reset two-factor');
    const dialog = await screen.findByRole('dialog', { name: 'Reset two-factor authentication of bob?' });
    expect(dialog).toHaveTextContent('meshi makes a temporary password and shows it to you once');
    await user.type(within(dialog).getByLabelText(/^Reason/), 'TICKET-44 phone lost');
    await user.click(within(dialog).getByRole('button', { name: 'Reset two-factor' }));
    const shown = await screen.findByRole('dialog', { name: 'Password and two-factor authentication of bob reset' });
    expect(within(shown).getByTestId('temporary-password')).toHaveTextContent(TEMPORARY_PASSWORD);
    expect(shown).toHaveTextContent('they choose their own password and set up two-factor authentication when it is required');
    expect(shown).toHaveTextContent('Their old password, authenticator app and recovery codes no longer work.');
    // The route an older meshi has too, with the same result.
    expect(mutations(state)).toEqual([
      { method: 'POST', path: '/api/v1/users/bob/password-reset', body: { reason: 'TICKET-44 phone lost', resetMFA: true } },
    ]);
  });

  it('shows the reason when the server refuses an escalation', async () => {
    const { user } = await openUsers({ signedInAs: 'uma' });
    await choose(user, 'alice', 'Reset password');
    const dialog = await screen.findByRole('dialog', { name: 'Reset the password of alice?' });
    await user.type(within(dialog).getByLabelText(/^Reason/), 'TICKET-43');
    await user.click(within(dialog).getByRole('button', { name: 'Reset password' }));
    const alert = await within(dialog).findByRole('alert');
    expect(alert).toHaveTextContent('Refused: this would give access you do not hold yourself.');
    expect(alert).toHaveTextContent('this would give inventory.read in all namespaces, which you do not hold there');
    expect(screen.queryByTestId('temporary-password')).not.toBeInTheDocument();
  });

  it('does not offer changes of oneself', async () => {
    const { user } = await openUsers();
    await user.click(within(row('alice')).getByRole('button', { name: 'Actions for alice' }));
    const menu = await screen.findByRole('menu', { name: 'Actions for alice' });
    for (const item of [/^Grant a role/, /^Reset password/, /^Reset two-factor/, /^Disable/, /^Delete/]) {
      expect(within(menu).getByRole('menuitem', { name: item })).toBeDisabled();
    }
    expect(within(menu).getByRole('menuitem', { name: /^Sign out everywhere/ })).toBeEnabled();
  });

  it('offers unlock and reactivate where they apply', async () => {
    const state = createMockState();
    const { user } = await openUsers({ state });
    await choose(user, 'lena', 'Unlock');
    const dialog = await screen.findByRole('dialog', { name: 'Unlock lena?' });
    await user.type(within(dialog).getByLabelText(/^Reason/), 'called the service desk');
    await user.click(within(dialog).getByRole('button', { name: 'Unlock' }));
    await waitFor(() => expect(within(row('lena')).getByTestId('user-state')).toHaveTextContent('Active'));
    expect(mutations(state)).toEqual([{ method: 'POST', path: '/api/v1/users/lena/unlock', body: { reason: 'called the service desk' } }]);

    await user.click(within(row('max')).getByRole('button', { name: 'Actions for max' }));
    const menu = await screen.findByRole('menu', { name: 'Actions for max' });
    expect(within(menu).getByRole('menuitem', { name: /^Reactivate/ })).toBeInTheDocument();
    expect(within(menu).queryByRole('menuitem', { name: /^Unlock/ })).not.toBeInTheDocument();
  });

  it('deletes a user only after the name is typed', async () => {
    const state = createMockState();
    const { user } = await openUsers({ state });
    await choose(user, 'dora', 'Delete');
    const dialog = await screen.findByRole('dialog', { name: 'Delete dora?' });
    expect(dialog).toHaveTextContent('Bindings that name dora stay');
    expect(dialog).toHaveTextContent('Only those that meshi made for its first administrator are deleted with them.');
    await user.type(within(dialog).getByLabelText(/^Reason/), 'left the company');
    const confirm = within(dialog).getByRole('button', { name: 'Delete user' });
    expect(confirm).toBeDisabled();
    await user.type(within(dialog).getByRole('textbox', { name: 'Type dora to confirm' }), 'dor');
    expect(confirm).toBeDisabled();
    await user.type(within(dialog).getByRole('textbox', { name: 'Type dora to confirm' }), 'a');
    await user.click(confirm);
    await waitFor(() => expect(screen.queryByRole('row', { name: 'User dora' })).not.toBeInTheDocument());
    expect(mutations(state)).toEqual([
      { method: 'DELETE', path: '/api/v1/users/dora?reason=left%20the%20company', body: undefined },
    ]);
  });

  it('opens the sessions of a user', async () => {
    const { user, router } = await openUsers();
    await choose(user, 'otto', 'Show sessions');
    await waitFor(() => expect(router.state.location.pathname).toBe('/admin/sessions'));
    expect(router.state.location.search).toBe('?user=otto');
  });

  it('shows no changes to people who may only read access', async () => {
    const state = createMockState();
    await openUsers({ state, overrides: [accessReadOnly(state)] });
    expect(screen.queryByRole('button', { name: 'New local user' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /^Actions for/ })).not.toBeInTheDocument();
  });
});
