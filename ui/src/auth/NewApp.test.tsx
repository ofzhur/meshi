// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// The way to a new authenticator app without the old one: right after a
// sign-in with a recovery code, and from the account menu with a code.

import { screen, waitFor, within } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { describe, expect, it } from 'vitest';
import { createMockState, mutations, type MockState } from '../test/mockApi';
import { CLOCK_MESSAGE, EARLIER_CODE, NEW_APP_CODES, sessionMethods, signInAs, TOTP_CODE } from '../test/mockAuth';
import { renderApp } from '../test/render';
import { clockTime, NEW_APP_KEY, NEW_APP_MS, storedNewApp, storeNewApp } from './newApp';

const hostsHeading = () => screen.findByRole('heading', { name: 'Hosts', level: 1 });
const TITLE = 'Phone lost? Set up a new app now';

/** alice with these recovery codes, signed in with the first of them. */
async function signInWithCode(codes: string[], state: MockState = createMockState()) {
  state.auth.methods = sessionMethods();
  state.auth.users.find((u) => u.name === 'alice')!.recoveryCodes = [...codes];
  const r = renderApp({ token: null, state });
  const form = await screen.findByRole('form', { name: 'Sign in' });
  await r.user.type(within(form).getByLabelText('User name'), 'alice');
  await r.user.type(within(form).getByLabelText('Password'), 'alice-password-1');
  await r.user.click(within(form).getByRole('button', { name: 'Sign in' }));
  await r.user.click(await screen.findByRole('button', { name: 'Use a recovery code' }));
  await r.user.type(screen.getByLabelText('Recovery code'), codes[0]!);
  await r.user.click(screen.getByRole('button', { name: 'Verify' }));
  await hostsHeading();
  return r;
}

describe('a sign-in with a recovery code', () => {
  it('sets up a new app with the last code, without the password and another code', async () => {
    const { user, state } = await signInWithCode(['rc-last']);
    const dialog = await screen.findByRole('dialog', { name: TITLE });
    expect(dialog).toHaveTextContent('it was the last one');
    expect(dialog).toHaveTextContent('If your old app is gone and you do not set up a new one now, you cannot sign in again');
    // The time meshi gives: the minute may have changed since the sign-in.
    const until = [Date.now(), Date.now() - 60_000].map((t) => clockTime(t + NEW_APP_MS));
    expect(until.some((t) => dialog.textContent.includes(`You can begin until ${t};`))).toBe(true);
    await user.click(within(dialog).getByRole('button', { name: 'Set up a new app' }));

    const setup = await within(dialog).findByRole('form', { name: 'Set up the authenticator app' });
    expect(setup).toHaveFocus();
    expect(setup).toHaveTextContent('Enter the 6-digit code the app shows, within 10 minutes.');
    await user.type(within(setup).getByLabelText('Code'), TOTP_CODE);
    await user.click(within(setup).getByRole('button', { name: 'Confirm' }));
    const codes = await screen.findByRole('dialog', { name: 'Save your recovery codes' });
    expect(within(codes).getAllByRole('listitem')).toHaveLength(10);
    expect(within(codes).getByRole('group', { name: 'Save your recovery codes' })).toHaveFocus();
    // The offer is over, for a reload too.
    expect(window.sessionStorage.getItem(NEW_APP_KEY)).toBeNull();
    await user.click(within(codes).getByLabelText('I have saved these codes'));
    await user.click(within(codes).getByRole('button', { name: 'Continue' }));
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());

    const recovered = mutations(state).filter((m) => m.path.startsWith('/api/v1/session/'));
    expect(recovered.map((m) => m.path)).toEqual(['/api/v1/session/mfa/totp/recovered', '/api/v1/session/mfa/totp/confirm']);
    expect(Object.keys(recovered[0]!.body as object)).toEqual(['ticket']);
  });

  it('says how many codes are left, and goes on without a new app', async () => {
    const { user, state } = await signInWithCode(['rc-1', 'rc-2']);
    const dialog = await screen.findByRole('dialog', { name: TITLE });
    expect(dialog).toHaveTextContent('1 code is left.');
    expect(dialog).not.toHaveTextContent('you cannot sign in again');
    await user.click(within(dialog).getByRole('button', { name: 'Not now' }));
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
    expect(window.sessionStorage.getItem(NEW_APP_KEY)).toBeNull();
    expect(mutations(state).some((m) => m.path.includes('/mfa/totp'))).toBe(false);
  });

  it('says why when the time to begin is over, and the way that is left', async () => {
    const { user, state } = await signInWithCode(['rc-1', 'rc-2']);
    const dialog = await screen.findByRole('dialog', { name: TITLE });
    state.auth.newAppTicket = null;
    await user.click(within(dialog).getByRole('button', { name: 'Set up a new app' }));
    expect(await within(dialog).findByRole('alert')).toHaveTextContent('The time to set up a new app is over');
    expect(dialog).toHaveTextContent('You can still do it with your password and another recovery code');
    expect(window.sessionStorage.getItem(NEW_APP_KEY)).toBeNull();
    await user.click(within(dialog).getByRole('button', { name: 'Continue' }));
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
    expect(screen.getByRole('heading', { name: 'Hosts', level: 1 })).toBeInTheDocument();
  });

  it('with the last code used, names nothing that needs another one when the first code comes too late', async () => {
    const { user, state } = await signInWithCode(['rc-last']);
    const dialog = await screen.findByRole('dialog', { name: TITLE });
    await user.click(within(dialog).getByRole('button', { name: 'Set up a new app' }));
    const setup = await within(dialog).findByRole('form', { name: 'Set up the authenticator app' });
    state.auth.step = null;
    await user.type(within(setup).getByLabelText('Code'), TOTP_CODE);
    await user.click(within(setup).getByRole('button', { name: 'Confirm' }));

    expect(await within(dialog).findByRole('alert')).toHaveTextContent('No new app was set up here.');
    expect(dialog).toHaveTextContent('Ask another administrator now to reset your two-factor authentication.');
    expect(within(dialog).getByRole('link', { name: 'When there is no other administrator' })).toHaveAttribute(
      'href',
      expect.stringMatching(/\/docs\/authentication\.md#a-locked-out-administrator$/),
    );
    expect(dialog).not.toHaveTextContent('account menu');
    // The ticket is not younger than the set-up: nothing offers it again.
    expect(within(dialog).queryByRole('button', { name: 'Set up a new app' })).not.toBeInTheDocument();
    expect(window.sessionStorage.getItem(NEW_APP_KEY)).toBeNull();
  });

  it('begins again after too many codes, also with the last recovery code used', async () => {
    const { user, state } = await signInWithCode(['rc-last']);
    const dialog = await screen.findByRole('dialog', { name: TITLE });
    await user.click(within(dialog).getByRole('button', { name: 'Set up a new app' }));
    let setup = await within(dialog).findByRole('form', { name: 'Set up the authenticator app' });
    state.auth.step!.codes = NEW_APP_CODES;
    await user.type(within(setup).getByLabelText('Code'), TOTP_CODE);
    await user.click(within(setup).getByRole('button', { name: 'Confirm' }));
    expect(await within(dialog).findByRole('alert')).toHaveTextContent('Too many codes were not right, and meshi takes no more for that QR code.');

    await user.click(within(dialog).getByRole('button', { name: 'Set up a new app' }));
    setup = await within(dialog).findByRole('form', { name: 'Set up the authenticator app' });
    await user.type(within(setup).getByLabelText('Code'), TOTP_CODE);
    await user.click(within(setup).getByRole('button', { name: 'Confirm' }));
    expect(await screen.findByRole('dialog', { name: 'Save your recovery codes' })).toBeInTheDocument();
  });

  it('offers it again after a reload, until the time is over', async () => {
    const state = createMockState();
    storeNewApp({ ticket: 't-1', codesLeft: 0, until: Date.now() + 60_000 });
    renderApp({ signedInAs: 'alice', state });
    expect(await screen.findByRole('dialog', { name: TITLE })).toBeInTheDocument();
    expect(storedNewApp(Date.now() + 61_000)).toBeNull();
    window.sessionStorage.setItem(NEW_APP_KEY, 'not JSON');
    expect(storedNewApp()).toBeNull();
  });

  it('says how many codes are left when an older meshi offers no new app', async () => {
    const state = createMockState();
    const { user } = renderApp({
      token: null,
      sessions: true,
      state,
      overrides: [
        http.post('*/api/v1/auth/login/mfa', () => {
          signInAs(state.auth, 'alice');
          return HttpResponse.json({ next: 'done', recoveryCodesLeft: 1 });
        }),
      ],
    });
    const form = await screen.findByRole('form', { name: 'Sign in' });
    await user.type(within(form).getByLabelText('User name'), 'alice');
    await user.type(within(form).getByLabelText('Password'), 'alice-password-1');
    await user.click(within(form).getByRole('button', { name: 'Sign in' }));
    await user.click(await screen.findByRole('button', { name: 'Use a recovery code' }));
    await user.type(screen.getByLabelText('Recovery code'), 'rc-alice-1');
    await user.click(screen.getByRole('button', { name: 'Verify' }));
    await hostsHeading();
    const toast = await screen.findByText('You signed in with a recovery code');
    expect(toast.parentElement).toHaveTextContent('1 code is left.');
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
  });
});

describe('the account menu', () => {
  it('moves to a new authenticator app with a recovery code', async () => {
    const state = createMockState();
    const { user } = renderApp({ signedInAs: 'alice', state });
    await hostsHeading();
    await user.click(screen.getByTestId('user-menu'));
    await user.click(screen.getByRole('menuitem', { name: 'Two-factor authentication' }));
    const dialog = await screen.findByRole('dialog', { name: 'Two-factor authentication' });
    await user.click(within(dialog).getByRole('radio', { name: /^Move to a new authenticator app/ }));
    await user.type(within(dialog).getByLabelText('Password'), 'alice-password-1');
    await user.click(within(dialog).getByRole('button', { name: 'Use a recovery code' }));
    await user.click(within(dialog).getByRole('button', { name: 'Continue' }));
    expect(within(dialog).getByRole('alert')).toHaveTextContent('Enter one of your recovery codes.');
    const field = within(dialog).getByLabelText('Recovery code');
    expect(field).toHaveAccessibleDescription(/used up at once/);
    await user.type(field, 'rc-alice-1');
    await user.click(within(dialog).getByRole('button', { name: 'Continue' }));

    const setup = await within(dialog).findByRole('form', { name: 'Set up the authenticator app' });
    // A code of another time does not count: it says how far the clocks are apart.
    await user.type(within(setup).getByLabelText('Code'), EARLIER_CODE);
    await user.click(within(setup).getByRole('button', { name: 'Confirm' }));
    expect(await within(setup).findByRole('alert')).toHaveTextContent(CLOCK_MESSAGE);
    await user.type(within(setup).getByLabelText('Code'), TOTP_CODE);
    await user.click(within(setup).getByRole('button', { name: 'Confirm' }));
    expect(await screen.findByRole('dialog', { name: 'Save your recovery codes' })).toBeInTheDocument();
    expect(mutations(state)[0]).toEqual({
      method: 'POST',
      path: '/api/v1/session/mfa/totp',
      body: { password: 'alice-password-1', code: 'rc-alice-1' },
    });
  });

  it.each([
    ['the first code comes too late', 'The time to set up the app is over', (s: MockState) => (s.auth.step = null)],
    ['there were too many codes', 'Too many codes were not right', (s: MockState) => (s.auth.step!.codes = NEW_APP_CODES)],
  ])('says why it starts again when %s', async (_, why, end) => {
    const state = createMockState();
    const { user } = renderApp({ signedInAs: 'alice', state });
    await hostsHeading();
    await user.click(screen.getByTestId('user-menu'));
    await user.click(screen.getByRole('menuitem', { name: 'Two-factor authentication' }));
    const dialog = await screen.findByRole('dialog', { name: 'Two-factor authentication' });
    await user.click(within(dialog).getByRole('radio', { name: /^Move to a new authenticator app/ }));
    await user.type(within(dialog).getByLabelText('Password'), 'alice-password-1');
    await user.type(within(dialog).getByLabelText('Code'), TOTP_CODE);
    await user.click(within(dialog).getByRole('button', { name: 'Continue' }));
    const setup = await within(dialog).findByRole('form', { name: 'Set up the authenticator app' });
    expect(setup).toHaveFocus();
    end(state);
    await user.type(within(setup).getByLabelText('Code'), TOTP_CODE);
    await user.click(within(setup).getByRole('button', { name: 'Confirm' }));

    await within(dialog).findByRole('form', { name: 'Confirm it is you' });
    expect(within(dialog).getByRole('alert')).toHaveTextContent(why);
    expect(within(dialog).getByRole('alert')).toHaveTextContent(
      'No new app was set up here; a recovery code you gave for it is used up. Start again.',
    );
  });
});
