// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// What AuthProvider gives the sign-in page (useSignIn), with a stand-in
// for the page.

import { screen, waitFor } from '@testing-library/react';
import { useState } from 'react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { errorMessage } from '../api/client';
import { createMockState, mutations } from '../test/mockApi';
import { ADMIN_TOKEN, sessionMethods, TOTP_CODE } from '../test/mockAuth';
import { renderApp } from '../test/render';
import { TOKEN_KEY, useSignIn } from './auth-context';

function StandInLoginPage() {
  const s = useSignIn();
  const [error, setError] = useState('');
  const run = (f: () => Promise<void>) => () => {
    setError('');
    f().catch((err: unknown) => setError(errorMessage(err)));
  };
  return (
    <main>
      <pre data-testid="sign-in">
        {JSON.stringify({
          sessions: s.methods?.sessions ?? null,
          local: s.methods?.local ?? null,
          providers: s.methods?.identityProviders.map((p) => p.id) ?? [],
          notice: s.notice,
          signInError: s.signInError,
        })}
      </pre>
      <p data-testid="error">{error}</p>
      <button type="button" onClick={run(() => s.signInWithToken(ADMIN_TOKEN))}>
        Token
      </button>
      <button type="button" onClick={run(() => s.signInWithToken('not-a-token'))}>
        Wrong token
      </button>
      <button
        type="button"
        onClick={run(async () => {
          const first = await s.client.loginPassword('otto', 'otto-password-1');
          if (first.next !== 'mfa') throw new Error(`next is ${first.next}`);
          const second = await s.client.loginMfa({ code: TOTP_CODE });
          if (second.next === 'done') s.signedIn();
        })}
      >
        Password
      </button>
    </main>
  );
}

vi.mock('./LoginPage', () => ({ LoginPage: StandInLoginPage }));

const shown = async () => JSON.parse((await screen.findByTestId('sign-in')).textContent ?? '{}') as Record<string, unknown>;

describe('the sign-in page', () => {
  afterEach(() => window.history.replaceState(null, '', '/'));

  it('learns the methods; without sessions it has the token only', async () => {
    renderApp({ token: null });
    expect(await shown()).toMatchObject({ sessions: false, local: null, providers: [], notice: null, signInError: null });
  });

  it('learns the providers and the password policy with sessions', async () => {
    renderApp({ token: null, sessions: true });
    expect(await shown()).toMatchObject({
      sessions: true,
      local: { minLength: 15, maxLength: 128, composition: 'letters-and-digits' },
      providers: ['google', 'corp'],
    });
  });

  it('gets the signin_error of the address, which then leaves the address', async () => {
    window.history.replaceState(null, '', '/hosts?signin_error=no_access&ref=req-01JABC&namespace=lab');
    renderApp({ token: null, sessions: true });
    expect(await shown()).toMatchObject({ signInError: { code: 'no_access', ref: 'req-01JABC' } });
    expect(window.location.pathname + window.location.search).toBe('/hosts?namespace=lab');
  });

  it('signs in with a token: a session with sessions on, nothing kept in the tab', async () => {
    const state = createMockState();
    const { user } = renderApp({ token: null, sessions: true, state });
    await user.click(await screen.findByRole('button', { name: 'Token' }));
    await screen.findByRole('heading', { name: 'Hosts', level: 1 });
    expect(state.auth.cookie?.principal.name).toBe('token:admin');
    expect(window.sessionStorage.getItem(TOKEN_KEY)).toBeNull();
  });

  it('signs in with a token kept in the tab without sessions', async () => {
    const state = createMockState();
    const { user } = renderApp({ token: null, state });
    await user.click(await screen.findByRole('button', { name: 'Token' }));
    await screen.findByRole('heading', { name: 'Hosts', level: 1 });
    expect(window.sessionStorage.getItem(TOKEN_KEY)).toBe(ADMIN_TOKEN);
    expect(mutations(state)).toEqual([]);
  });

  it("rejects a wrong token with the API's answer and stays", async () => {
    for (const sessions of [true, false]) {
      const state = createMockState();
      const { user, unmount } = renderApp({ token: null, sessions, state });
      await user.click(await screen.findByRole('button', { name: 'Wrong token' }));
      await waitFor(() => expect(screen.getByTestId('error')).not.toBeEmptyDOMElement());
      expect(screen.getByRole('button', { name: 'Token' })).toBeInTheDocument();
      expect(state.auth.cookie).toBeNull();
      expect(window.sessionStorage.getItem(TOKEN_KEY)).toBeNull();
      unmount();
    }
  });

  it('shows the app once the local sign-in steps are done', async () => {
    const state = createMockState();
    state.auth.methods = sessionMethods();
    const { user } = renderApp({ token: null, state });
    await user.click(await screen.findByRole('button', { name: 'Password' }));
    await screen.findByRole('heading', { name: 'Hosts', level: 1 });
    expect(state.auth.cookie?.principal.name).toBe('user:otto');
    expect(mutations(state).map((r) => r.path)).toEqual(['/api/v1/auth/login/password', '/api/v1/auth/login/mfa']);
    expect(state.auth.withoutCsrf).toEqual([]);
  });
});
