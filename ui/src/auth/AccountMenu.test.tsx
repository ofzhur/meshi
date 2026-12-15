// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { screen, waitFor, within } from '@testing-library/react';
import type userEvent from '@testing-library/user-event';
import { describe, expect, it } from 'vitest';
import { ADMIN_TOKEN, createMockState, mutations, oneNamespaceState, VIEWER_TOKEN, type MockState } from '../test/mockApi';
import { otherSessions, renderAdmin } from '../test/mockAdminApi';
import { signInAs, TOTP_CODE, TOTP_SECRET } from '../test/mockAuth';
import { renderApp } from '../test/render';

type User = ReturnType<typeof userEvent.setup>;

const hostsHeading = () => screen.findByRole('heading', { name: 'Hosts', level: 1 });

async function openMenu(user: User) {
  await user.click(await screen.findByTestId('user-menu'));
  return screen.getByRole('menu');
}

/** Another session of a user, from another address, made before the app renders. */
function otherSession(state: MockState, name: string, address: string) {
  const s = signInAs(state.auth, name);
  state.auth.cookie = null;
  s.info.address = address;
  s.info.current = false;
  state.auth.sessions.push(s);
  return s;
}

describe('the account menu', () => {
  it('shows a local user, their roles and their session', async () => {
    const { user } = renderApp({ signedInAs: 'alice' });
    await hostsHeading();
    const trigger = screen.getByTestId('user-menu');
    expect(trigger).toHaveAccessibleName('Signed in as Alice Example');
    expect(within(trigger).getByText('AE')).toBeInTheDocument();
    expect(within(trigger).getByTestId('role-badge')).toHaveAttribute(
      'title',
      'user-admin in all namespaces; admin in all namespaces',
    );
    const menu = await openMenu(user);
    expect(menu).toHaveTextContent('Alice Example');
    expect(menu).toHaveTextContent('Local user');
    expect(menu).toHaveTextContent(/Signed in .*, ends .* at the latest/);
    expect(within(menu).getAllByRole('menuitem').map((i) => i.textContent)).toEqual([
      'Your sessions',
      'Change password',
      'Two-factor authentication',
      'Sign out',
    ]);
    // Nothing about the browser.
    expect(menu).not.toHaveTextContent(/browser|agent/i);
    // The token-mode sign-out button is not there.
    expect(screen.queryByRole('button', { name: 'Sign out' })).not.toBeInTheDocument();
  });

  it('names no namespace in the roles with one namespace in use', async () => {
    const { user } = renderApp({ signedInAs: 'alice', state: oneNamespaceState() });
    await hostsHeading();
    expect(within(screen.getByTestId('user-menu')).getByTestId('role-badge')).toHaveAttribute('title', 'user-admin; admin');
    const menu = await openMenu(user);
    expect(menu).toHaveTextContent('user-admin; admin');
    expect(menu).not.toHaveTextContent('namespaces');
  });

  it('offers no password to a provider user', async () => {
    const state = createMockState();
    const carol = state.auth.users.find((u) => u.name === 'carol')!;
    carol.roles = [{ role: 'viewer', namespaces: ['*'] }];
    const { user } = renderApp({ signedInAs: 'carol', state });
    await hostsHeading();
    const menu = await openMenu(user);
    expect(menu).toHaveTextContent('Signed in with Google');
    expect(within(menu).getAllByRole('menuitem').map((i) => i.textContent)).toEqual(['Your sessions', 'Sign out']);
    expect(screen.getByTestId('read-only-badge')).toBeInTheDocument();
  });

  it('shows a token session as the token', async () => {
    const state = createMockState();
    const { user } = renderApp({ token: null, sessions: true, state });
    await user.click(await screen.findByRole('button', { name: 'Use an API token' }));
    const form = screen.getByRole('form', { name: 'Sign in with an API token' });
    await user.type(within(form).getByLabelText('API token'), VIEWER_TOKEN);
    await user.click(within(form).getByRole('button', { name: 'Sign in' }));
    await hostsHeading();
    expect(screen.getByTestId('user-menu')).toHaveAccessibleName('Signed in as viewer');
    const menu = await openMenu(user);
    expect(menu).toHaveTextContent('API token (viewer)');
    expect(within(menu).getAllByRole('menuitem').map((i) => i.textContent)).toEqual(['Your sessions', 'Sign out']);
  });

  it('keeps the badge and the sign-out button of today without sessions', async () => {
    renderApp({ token: ADMIN_TOKEN });
    await hostsHeading();
    expect(screen.getByTestId('role-badge')).toHaveTextContent('admin');
    expect(screen.getByRole('button', { name: 'Sign out' })).toBeInTheDocument();
    expect(screen.queryByTestId('user-menu')).not.toBeInTheDocument();
  });
});

describe('the administration link', () => {
  it('is there for those who may read access', async () => {
    renderApp({ signedInAs: 'alice' });
    await hostsHeading();
    const nav = screen.getByRole('navigation', { name: 'Main' });
    expect(within(nav).getByRole('link', { name: 'Administration' }).getAttribute('href')).toMatch(/^\/admin/);
  });

  it.each(['otto', 'bob'])('is not there for %s', async (name) => {
    renderApp({ signedInAs: name });
    await hostsHeading();
    expect(screen.queryByRole('link', { name: 'Administration' })).not.toBeInTheDocument();
  });
});

describe('the account dialogs', () => {
  it('lists the sessions of the person and ends one', async () => {
    const state = createMockState();
    const other = otherSession(state, 'alice', '198.51.100.7');
    otherSession(state, 'bob', '203.0.113.9');
    const { user } = renderApp({ signedInAs: 'alice', state });
    await hostsHeading();
    await openMenu(user);
    await user.click(screen.getByRole('menuitem', { name: 'Your sessions' }));
    const dialog = await screen.findByRole('dialog', { name: 'Your sessions' });
    const list = await within(dialog).findByRole('list', { name: 'Sessions' });
    const rows = within(list).getAllByRole('listitem');
    expect(rows).toHaveLength(2);
    expect(rows[0]).toHaveTextContent('This session');
    expect(rows[0]).toHaveTextContent('192.0.2.10');
    expect(rows[1]).toHaveTextContent('198.51.100.7');
    expect(within(rows[0]!).queryByRole('button', { name: /End the session/ })).not.toBeInTheDocument();
    expect(dialog).not.toHaveTextContent(/browser|agent/i);

    await user.click(within(rows[1]!).getByRole('button', { name: /^End the session from 198\.51\.100\.7, signed in / }));
    await waitFor(() => expect(within(list).getAllByRole('listitem')).toHaveLength(1));
    expect(within(dialog).getByText('You have no other sessions.')).toBeInTheDocument();
    expect(state.auth.sessions.map((s) => s.info.address)).toEqual(['203.0.113.9']);
    expect(mutations(state)).toEqual([{ method: 'DELETE', path: `/api/v1/sessions/${other.info.name}`, body: undefined }]);
  });

  it("lists only the person's own sessions when the API answers everyone's", async () => {
    // alice holds access.read: GET /api/v1/sessions answers every
    // session (bob's, otto's and a token's too).
    const state = createMockState();
    state.auth.sessions = otherSessions();
    otherSession(state, 'alice', '198.51.100.7');
    const { user } = renderAdmin({ state });
    await screen.findByRole('heading', { name: 'Administration', level: 1 });
    await openMenu(user);
    await user.click(screen.getByRole('menuitem', { name: 'Your sessions' }));
    const dialog = await screen.findByRole('dialog', { name: 'Your sessions' });
    const list = await within(dialog).findByRole('list', { name: 'Sessions' });
    const rows = within(list).getAllByRole('listitem');
    expect(rows).toHaveLength(2);
    expect(rows[0]).toHaveTextContent('This session');
    expect(rows[1]).toHaveTextContent('198.51.100.7');
    expect(dialog).not.toHaveTextContent(/198\.51\.100\.(20|31)|203\.0\.113\.8|192\.0\.2\.77/);
  });

  it('changes the password with the current one and a code', async () => {
    const state = createMockState();
    const { user } = renderApp({ signedInAs: 'alice', state });
    await hostsHeading();
    await openMenu(user);
    await user.click(screen.getByRole('menuitem', { name: 'Change password' }));
    const dialog = await screen.findByRole('dialog', { name: 'Change password' });
    expect(dialog).toHaveTextContent('Your other sessions end when the password changes.');
    const fill = async (current: string, next: string, code: string) => {
      for (const label of ['Current password', 'New password', 'Repeat the password', 'Code']) {
        await user.clear(within(dialog).getByLabelText(label));
      }
      await user.type(within(dialog).getByLabelText('Current password'), current);
      await user.type(within(dialog).getByLabelText('New password'), next);
      await user.type(within(dialog).getByLabelText('Repeat the password'), next);
      await user.type(within(dialog).getByLabelText('Code'), code);
      await user.click(within(dialog).getByRole('button', { name: 'Change password' }));
    };

    await fill('wrong-password', 'a-new-password-2026', TOTP_CODE);
    expect(await within(dialog).findByRole('alert')).toHaveTextContent('The current password or the code is not right.');

    await fill('alice-password-1', 'a-new-password-2026', TOTP_CODE);
    await waitFor(() => expect(screen.queryByRole('dialog', { name: 'Change password' })).not.toBeInTheDocument());
    expect(await screen.findByText('Password changed')).toBeInTheDocument();
    expect(state.auth.users.find((u) => u.name === 'alice')?.password).toBe('a-new-password-2026');
    expect(mutations(state).at(-1)).toEqual({
      method: 'POST',
      path: '/api/v1/session/password',
      body: { currentPassword: 'alice-password-1', newPassword: 'a-new-password-2026', code: TOTP_CODE },
    });
  });

  it('makes new recovery codes after the password and a code', async () => {
    const state = createMockState();
    const { user } = renderApp({ signedInAs: 'alice', state });
    await hostsHeading();
    await openMenu(user);
    await user.click(screen.getByRole('menuitem', { name: 'Two-factor authentication' }));
    const dialog = await screen.findByRole('dialog', { name: 'Two-factor authentication' });
    const form = within(dialog).getByRole('form', { name: 'Confirm it is you' });
    expect(within(form).getByRole('radio', { name: 'Make new recovery codes. The old ones stop working.' })).toBeChecked();
    await user.type(within(form).getByLabelText('Password'), 'alice-password-1');
    await user.type(within(form).getByLabelText('Code'), TOTP_CODE);
    await user.click(within(form).getByRole('button', { name: 'Continue' }));

    const codes = await screen.findByRole('dialog', { name: 'Save your recovery codes' });
    expect(within(codes).getAllByRole('listitem')).toHaveLength(10);
    expect(within(codes).getAllByRole('listitem')[0]).toHaveTextContent('rc2-alice-1');
    await user.click(within(codes).getByLabelText('I have saved these codes'));
    await user.click(within(codes).getByRole('button', { name: 'Continue' }));
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
    expect(await screen.findByText('The new recovery codes are in use')).toBeInTheDocument();
  });

  it('sets up two-factor authentication for a user without it', async () => {
    const state = createMockState();
    const nina = state.auth.users.find((u) => u.name === 'nina')!;
    nina.mustChangePassword = false;
    const { user } = renderApp({ signedInAs: 'nina', state });
    await hostsHeading();
    await openMenu(user);
    await user.click(screen.getByRole('menuitem', { name: 'Two-factor authentication' }));
    const dialog = await screen.findByRole('dialog', { name: 'Two-factor authentication' });
    expect(dialog).toHaveTextContent('Two-factor authentication is off for your account.');
    await user.type(within(dialog).getByLabelText('Password'), 'temporary-1');
    await user.click(within(dialog).getByRole('button', { name: 'Set up' }));

    const setup = await within(dialog).findByRole('form', { name: 'Set up the authenticator app' });
    expect(within(setup).getByRole('img', { name: 'QR code for your authenticator app' })).toBeInTheDocument();
    expect(within(setup).getByTestId('totp-secret')).toHaveTextContent('JBSW Y3DP');
    await user.type(within(setup).getByLabelText('Code'), TOTP_CODE);
    await user.click(within(setup).getByRole('button', { name: 'Confirm' }));

    const codes = await screen.findByRole('dialog', { name: 'Save your recovery codes' });
    expect(codes).not.toHaveTextContent(TOTP_SECRET);
    await user.click(within(codes).getByLabelText('I have saved these codes'));
    await user.click(within(codes).getByRole('button', { name: 'Continue' }));
    expect(await screen.findByText('Two-factor authentication is set up')).toBeInTheDocument();
    expect(nina.totp).toBe(TOTP_CODE);
  });
});
