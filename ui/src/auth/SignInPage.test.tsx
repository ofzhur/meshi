// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { screen, waitFor, within } from '@testing-library/react';
import type userEvent from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { ADMIN_TOKEN, createMockState, mutations, type MockState } from '../test/mockApi';
import { CLOCK_MESSAGE, EARLIER_CODE, sessionMethods, TOTP_CODE, TOTP_SECRET } from '../test/mockAuth';
import { renderApp } from '../test/render';
import { TOKEN_KEY } from './auth-context';
import { PROVIDER_KEY } from './signin';

type User = ReturnType<typeof userEvent.setup>;

const hostsHeading = (timeout?: number) => screen.findByRole('heading', { name: 'Hosts', level: 1 }, { timeout });

function sessionsPage(over: { path?: string; state?: MockState } = {}) {
  const state = over.state ?? createMockState();
  const r = renderApp({ token: null, sessions: true, state, path: over.path });
  return { ...r, state };
}

async function typePassword(user: User, name: string, password: string) {
  const form = await screen.findByRole('form', { name: 'Sign in' });
  const nameField = within(form).getByLabelText('User name');
  await user.clear(nameField);
  await user.type(nameField, name);
  await user.type(within(form).getByLabelText('Password'), password);
  await user.click(within(form).getByRole('button', { name: 'Sign in' }));
}

async function typeCode(user: User, code: string, button = 'Verify') {
  await user.type(await screen.findByLabelText('Code'), code);
  await user.click(screen.getByRole('button', { name: button }));
}

afterEach(() => {
  window.history.replaceState(null, '', '/');
  Reflect.deleteProperty(Element.prototype, 'scrollIntoView');
});

describe('the sign-in page with sessions', () => {
  it('offers the providers, the local user form and the token on request', async () => {
    sessionsPage({ path: '/hosts?ns=lab' });
    expect(await screen.findByRole('heading', { name: 'Sign in to meshi' })).toBeInTheDocument();
    const list = screen.getByRole('list', { name: 'Identity providers' });
    const google = within(list).getByRole('link', { name: 'Sign in with Google' });
    expect(google.getAttribute('href')).toMatch(/^\/auth\/login\/google\?return=%2F/);
    // An unavailable provider stays in the list, but cannot be used.
    const corp = within(list).getByRole('button', { name: /Sign in with Example Corp/ });
    expect(corp).toBeDisabled();
    expect(corp).toHaveTextContent('Unavailable right now');
    expect(within(list).queryByRole('link', { name: /Example Corp/ })).not.toBeInTheDocument();
    // The provider icons are meshi's own files.
    for (const img of list.querySelectorAll('img')) expect(img.getAttribute('src')).not.toMatch(/^https?:/);

    expect(screen.getByRole('form', { name: 'Sign in' })).toBeInTheDocument();
    expect(screen.queryByLabelText('API token')).not.toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Use an API token' })).toHaveAttribute('aria-expanded', 'false');
    // Under the card: the project's credit, without the version.
    expect(screen.getByTestId('project-credit')).toHaveTextContent(/^meshi by Oleg Zhurko·Source on GitHub/);
  });

  it('remembers the provider whose button was chosen', async () => {
    sessionsPage();
    const link = await screen.findByRole('link', { name: 'Sign in with Google' });
    // jsdom cannot navigate: stop the link and keep its click handler.
    link.addEventListener('click', (e) => e.preventDefault());
    link.click();
    expect(window.sessionStorage.getItem(PROVIDER_KEY)).toBe('google');
  });

  it('signs a local user in with the password and a code', async () => {
    const { user, state } = sessionsPage();
    await typePassword(user, 'alice', 'alice-password-1');
    expect(await screen.findByRole('heading', { name: 'Two-factor authentication' })).toBeInTheDocument();
    expect(screen.getByText('Enter the 6-digit code from your authenticator app.')).toBeInTheDocument();
    await typeCode(user, '123 456');
    await hostsHeading();
    expect(screen.getByTestId('user-menu')).toHaveAccessibleName('Signed in as Alice Example');
    expect(mutations(state)).toEqual([
      { method: 'POST', path: '/api/v1/auth/login/password', body: { username: 'alice', password: 'alice-password-1' } },
      { method: 'POST', path: '/api/v1/auth/login/mfa', body: { code: TOTP_CODE } },
    ]);
    expect(state.auth.withoutCsrf).toEqual([]);
    expect(window.sessionStorage.getItem(TOKEN_KEY)).toBeNull();
  });

  it('checks the code before it sends it', async () => {
    const { user, state } = sessionsPage();
    await typePassword(user, 'alice', 'alice-password-1');
    await typeCode(user, '12345');
    expect(await screen.findByText('Enter the 6 digits your app shows.')).toBeInTheDocument();
    expect(mutations(state)).toHaveLength(1);
  });

  it('does not tell which factor was wrong, and starts again from the password', async () => {
    const { user } = sessionsPage();
    await typePassword(user, 'alice', 'not-the-password');
    // A wrong password still asks for the code.
    await typeCode(user, TOTP_CODE);
    const form = await screen.findByRole('form', { name: 'Sign in' });
    expect(within(form).getByRole('alert')).toHaveTextContent(
      'Sign-in failed. Check your user name, password and code. After 10 failed attempts an account is locked for 30 minutes.',
    );
    expect(within(form).getByLabelText('User name')).toHaveValue('alice');
    expect(within(form).getByLabelText('Password')).toHaveValue('');
  });

  it('signs in with a recovery code', async () => {
    const { user, state } = sessionsPage();
    await typePassword(user, 'alice', 'alice-password-1');
    await user.click(await screen.findByRole('button', { name: 'Use a recovery code' }));
    await user.type(screen.getByLabelText('Recovery code'), 'rc-alice-1');
    await user.click(screen.getByRole('button', { name: 'Verify' }));
    await hostsHeading();
    expect(mutations(state)[1]).toEqual({ method: 'POST', path: '/api/v1/auth/login/mfa', body: { recoveryCode: 'rc-alice-1' } });
  });

  it('starts again when the sign-in took too long', async () => {
    const { user, state } = sessionsPage();
    await typePassword(user, 'alice', 'alice-password-1');
    await screen.findByRole('heading', { name: 'Two-factor authentication' });
    state.auth.step = null; // the step cookie expired
    await typeCode(user, TOTP_CODE);
    expect(await screen.findByRole('form', { name: 'Sign in' })).toHaveTextContent(
      'The sign-in took too long, was started in another tab, or the account was changed meanwhile. Sign in again.',
    );
  });

  it('says how long to wait after too many attempts', async () => {
    const state = createMockState();
    const { user } = renderApp({
      token: null,
      sessions: true,
      state,
      overrides: [
        http.post('*/api/v1/auth/login/password', () =>
          HttpResponse.json(
            { error: { code: 'too_many_requests', message: 'too many attempts' } },
            { status: 429, headers: { 'Retry-After': '600' } },
          ),
        ),
      ],
    });
    await typePassword(user, 'alice', 'alice-password-1');
    expect(await screen.findByRole('alert')).toHaveTextContent('Too many failed sign-ins. Try again in 10 minutes.');
  });

  it('sets up two-factor authentication and a new password on the first sign-in', async () => {
    const scrolledTo = vi.fn();
    Element.prototype.scrollIntoView = function (this: Element, how) {
      scrolledTo(this.textContent, how);
    };
    const { user, state } = sessionsPage();
    await typePassword(user, 'nina', 'temporary-1');

    // Enrolment: the QR code and the secret, shown once.
    expect(await screen.findByRole('heading', { name: 'Set up two-factor authentication' })).toBeInTheDocument();
    const qr = screen.getByRole('img', { name: 'QR code for your authenticator app' });
    expect(qr.tagName.toLowerCase()).toBe('svg');
    expect(qr.querySelector('path')?.getAttribute('d')).toMatch(/^M\d/);
    expect(screen.getByTestId('totp-secret')).toHaveTextContent('JBSW Y3DP EHPK 3PXP');
    expect(screen.getAllByText(/JBSW/)).toHaveLength(1);
    const setup = screen.getByRole('form', { name: 'Set up two-factor authentication' });
    expect(setup).toHaveFocus();
    expect(setup).toHaveTextContent('Google Authenticator or any other');
    expect(setup).toHaveTextContent(
      'Google Authenticator can keep its codes in your Google Account: handy when the phone is lost, but whoever has that account has the codes. Use Authenticator without an account keeps them on the phone.',
    );

    // A code of another time: how far the phone and meshi are apart.
    await typeCode(user, EARLIER_CODE, 'Confirm');
    expect(await screen.findByRole('alert')).toHaveTextContent(CLOCK_MESSAGE);
    // What helps stands at its end, which a phone may not have in sight.
    expect(scrolledTo.mock.calls).toEqual([[CLOCK_MESSAGE, { block: 'nearest' }]]);
    await typeCode(user, '654321', 'Confirm');
    expect(await screen.findByText(/The code is not right\. Check that the time on your phone is right/)).toBeInTheDocument();
    await typeCode(user, TOTP_CODE, 'Confirm');

    // The recovery codes, with a checkbox before Continue.
    expect(await screen.findByRole('heading', { name: 'Save your recovery codes' })).toBeInTheDocument();
    expect(screen.getByRole('group', { name: 'Save your recovery codes' })).toHaveFocus();
    const codes = within(screen.getByRole('list', { name: 'Recovery codes' })).getAllByRole('listitem');
    expect(codes).toHaveLength(10);
    expect(codes[0]).toHaveTextContent('rc-nina-1');
    expect(screen.getByTestId('sign-in-card')).toHaveTextContent('worth as much as the phone');
    expect(screen.getByTestId('sign-in-card')).toHaveTextContent(
      'Keep them apart from the password, on paper for example, where you find them without the phone and without this computer.',
    );
    expect(screen.queryByTestId('totp-secret')).not.toBeInTheDocument();
    const go = screen.getByRole('button', { name: 'Continue' });
    expect(go).toBeDisabled();
    await user.click(screen.getByLabelText('I have saved these codes'));
    await user.click(go);

    // The temporary password.
    const form = await screen.findByRole('form', { name: 'Choose a new password' });
    expect(within(form).getByRole('list', { name: 'Password rules' })).toHaveTextContent('15 to 128 characters');
    await user.type(within(form).getByLabelText('New password'), 'short-1');
    await user.type(within(form).getByLabelText('Repeat the password'), 'short-2');
    await user.click(within(form).getByRole('button', { name: 'Change password' }));
    expect(within(form).getByText('Use at least 15 characters.')).toBeInTheDocument();
    expect(within(form).getByText('The passwords do not match.')).toBeInTheDocument();

    await user.clear(within(form).getByLabelText('New password'));
    await user.clear(within(form).getByLabelText('Repeat the password'));
    await user.type(within(form).getByLabelText('New password'), 'only-letters-in-this-one');
    await user.type(within(form).getByLabelText('Repeat the password'), 'only-letters-in-this-one');
    await user.click(within(form).getByRole('button', { name: 'Change password' }));
    const rules = await within(form).findByRole('alert');
    expect(rules).toHaveTextContent('The new password does not meet the rules:');
    expect(rules).toHaveTextContent('Needs a letter and a digit');

    await user.clear(within(form).getByLabelText('New password'));
    await user.clear(within(form).getByLabelText('Repeat the password'));
    await user.type(within(form).getByLabelText('New password'), 'a-new-password-2026');
    await user.type(within(form).getByLabelText('Repeat the password'), 'a-new-password-2026');
    await user.click(within(form).getByRole('button', { name: 'Change password' }));
    await hostsHeading();
    expect(state.auth.users.find((u) => u.name === 'nina')?.password).toBe('a-new-password-2026');
    expect(state.auth.withoutCsrf).toEqual([]);
    expect(mutations(state).map((r) => r.path)).toEqual([
      '/api/v1/auth/login/password',
      '/api/v1/auth/login/mfa-enrollment',
      '/api/v1/auth/login/mfa-enrollment/confirm',
      '/api/v1/auth/login/mfa-enrollment/confirm',
      '/api/v1/auth/login/mfa-enrollment/confirm',
      '/api/v1/auth/login/password-change',
      '/api/v1/auth/login/password-change',
    ]);
    // The secret was never sent back, and the page does not show it any more.
    expect(JSON.stringify(mutations(state))).not.toContain(TOTP_SECRET);
  });

  it('exchanges the token for a session behind "Use an API token"', async () => {
    const { user, state } = sessionsPage();
    await user.click(await screen.findByRole('button', { name: 'Use an API token' }));
    const form = screen.getByRole('form', { name: 'Sign in with an API token' });
    expect(within(form).getByLabelText('API token')).toHaveAccessibleDescription(/does not keep the token/);
    await user.type(within(form).getByLabelText('API token'), ADMIN_TOKEN);
    await user.click(within(form).getByRole('button', { name: 'Sign in' }));
    await hostsHeading();
    expect(state.auth.cookie?.principal.name).toBe('token:admin');
    expect(window.sessionStorage.getItem(TOKEN_KEY)).toBeNull();
  });

  it('refuses a wrong token in the same words as today', async () => {
    const { user } = sessionsPage();
    await user.click(await screen.findByRole('button', { name: 'Use an API token' }));
    const form = screen.getByRole('form', { name: 'Sign in with an API token' });
    await user.type(within(form).getByLabelText('API token'), 'wrong');
    await user.click(within(form).getByRole('button', { name: 'Sign in' }));
    expect(await within(form).findByText(/did not accept this token/)).toBeInTheDocument();
  });

  it('shows no token field when the token may not be used here', async () => {
    const state = createMockState();
    state.auth.methods = { ...sessionMethods(), tokens: false };
    renderApp({ token: null, state });
    expect(await screen.findByRole('form', { name: 'Sign in' })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Use an API token' })).not.toBeInTheDocument();
  });

  it('shows no token field where no shared token is set, and says what is so', async () => {
    const state = createMockState();
    state.auth.methods = { sessions: false, tokens: false, identityProviders: [] };
    renderApp({ token: null, state });
    expect(await screen.findByText(/^Nobody can sign in here yet: .* meshi's log says why\.$/)).toBeInTheDocument();
    expect(screen.queryByLabelText('API token')).not.toBeInTheDocument();
  });
});

describe('a provider sign-in that failed', () => {
  it('says why in words, with the reference', async () => {
    window.history.replaceState(null, '', '/?signin_error=no_access&ref=01JREF42');
    sessionsPage();
    const alert = await screen.findByTestId('sign-in-error');
    expect(alert).toHaveTextContent(
      'You signed in, but you have no role in meshi. Ask an administrator for access and give them this reference: 01JREF42.',
    );
    // The address bar no longer holds the error.
    expect(window.location.search).toBe('');
  });

  it('names the provider this tab chose', async () => {
    window.sessionStorage.setItem(PROVIDER_KEY, 'google');
    window.history.replaceState(null, '', '/?signin_error=provider_error&ref=r-1');
    sessionsPage();
    const alert = await screen.findByTestId('sign-in-error');
    expect(alert).toHaveTextContent('Sign-in with Google failed. Try again, or ask an administrator.');
    expect(alert).toHaveTextContent('Reference: r-1');
    await waitFor(() => expect(window.sessionStorage.getItem(PROVIDER_KEY)).toBeNull());
  });

  it('never shows an unknown code', async () => {
    window.history.replaceState(null, '', '/?signin_error=something_new');
    sessionsPage();
    const alert = await screen.findByTestId('sign-in-error');
    expect(alert).toHaveTextContent('Sign-in failed. Try again, or ask an administrator.');
    expect(alert).not.toHaveTextContent('something_new');
  });
});

describe('the sign-in page without sessions', () => {
  it('is the token form of today', async () => {
    renderApp({ token: null });
    const form = await screen.findByRole('form', { name: 'Sign in' });
    const help = within(form).getByLabelText('API token');
    expect(help).toHaveAccessibleDescription(/kept for this browser tab only/);
    // Also without Kubernetes, where there is no Secret.
    expect(help).toHaveAccessibleDescription(/from its tokens Secret on Kubernetes, else as meshi token show admin prints it where meshi runs/);
    expect(screen.queryByRole('heading', { name: 'Sign in to meshi' })).not.toBeInTheDocument();
    expect(screen.queryByRole('list', { name: 'Identity providers' })).not.toBeInTheDocument();
    expect(screen.queryByLabelText('User name')).not.toBeInTheDocument();
  });

  it('links to publicURL for a sign-in with an account', async () => {
    const state = createMockState();
    state.auth.methods = { sessions: false, publicURL: 'https://meshi.example.com', tokens: true, identityProviders: [] };
    renderApp({ token: null, state });
    const link = await screen.findByRole('link', { name: 'https://meshi.example.com' });
    expect(link).toHaveAttribute('href', 'https://meshi.example.com/');
    expect(link.parentElement).toHaveTextContent('If you have an account, sign in at https://meshi.example.com');
    expect(screen.getByLabelText('API token')).toBeInTheDocument();
    // A line between the form and it.
    expect(link.parentElement).toHaveClass('border-t');
  });

  it('has a heading, and no line above it, where the way to publicURL is all there is', async () => {
    const state = createMockState();
    state.auth.methods = { sessions: false, publicURL: 'https://meshi.example.com', tokens: false, identityProviders: [] };
    renderApp({ token: null, state });
    const link = await screen.findByRole('link', { name: 'https://meshi.example.com' });
    expect(link.parentElement).not.toHaveClass('border-t');
    expect(screen.getByRole('heading', { name: 'Sign in to meshi' })).toBeInTheDocument();
    expect(screen.queryByLabelText('API token')).not.toBeInTheDocument();
  });

  it('links to publicURL for the providers at another name of the same machine, and offers the rest here', async () => {
    const state = createMockState();
    state.auth.methods = { ...sessionMethods(), publicURL: 'http://127.0.0.1:3000', identityProvidersAt: 'http://127.0.0.1:3000' };
    renderApp({ token: null, state });
    const link = await screen.findByRole('link', { name: 'http://127.0.0.1:3000' });
    expect(link).toHaveAttribute('href', 'http://127.0.0.1:3000/');
    expect(link.parentElement).toHaveTextContent('Sign in with Google or Example Corp at http://127.0.0.1:3000');
    expect(screen.queryByRole('list', { name: 'Identity providers' })).not.toBeInTheDocument();
    expect(screen.getByLabelText('User name')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Use an API token' })).toBeInTheDocument();
  });

  it('keeps a token for the tab at another name of the same machine, and makes no session of it', async () => {
    const state = createMockState();
    state.auth.methods = { ...sessionMethods(), publicURL: 'http://127.0.0.1:3000', identityProvidersAt: 'http://127.0.0.1:3000', tokenSessions: false };
    const { user } = renderApp({ token: null, state });
    await user.click(await screen.findByRole('button', { name: 'Use an API token' }));
    const form = screen.getByRole('form', { name: 'Sign in with an API token' });
    expect(within(form).getByLabelText('API token')).toHaveAccessibleDescription(/kept for this browser tab only/);
    await user.type(within(form).getByLabelText('API token'), ADMIN_TOKEN);
    await user.click(within(form).getByRole('button', { name: 'Sign in' }));
    await hostsHeading();
    expect(mutations(state)).toEqual([]);
    expect(state.auth.cookie).toBeNull();
    // It holds after a reload, as without sessions.
    expect(window.sessionStorage.getItem(TOKEN_KEY)).toBe(ADMIN_TOKEN);
  });
});
