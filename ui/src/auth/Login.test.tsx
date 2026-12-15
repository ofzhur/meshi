// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { screen, waitFor, within } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { describe, expect, it } from 'vitest';
import { ADMIN_TOKEN, createMockState, VIEWER_TOKEN } from '../test/mockApi';
import { renderApp } from '../test/render';
import { server } from '../test/server';
import { TOKEN_KEY } from './auth-context';

describe('login', () => {
  it('asks for a token when none is stored and the API wants one', async () => {
    renderApp({ token: null });
    expect(await screen.findByRole('form', { name: 'Sign in' })).toBeInTheDocument();
    expect(screen.getByLabelText('API token')).toHaveAttribute('type', 'password');
  });

  it('credits the project under the sign-in card, without the version', async () => {
    const { container } = renderApp({ token: null });
    const card = await screen.findByTestId('sign-in-card');
    const credit = screen.getByTestId('project-credit');
    // Below the card, not in it.
    expect(card.contains(credit)).toBe(false);
    expect(card.compareDocumentPosition(credit) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(credit).toHaveTextContent(/^meshi by Oleg Zhurko/);
    const link = within(credit).getByRole('link', { name: /^Source on GitHub/ });
    expect(link).toHaveAttribute('href', 'https://github.com/ofzhur/meshi');
    expect(link).toHaveAttribute('target', '_blank');
    expect(link).toHaveAttribute('rel', 'noopener noreferrer');
    // Nobody is signed in: no version, and no address of anyone.
    expect(within(credit).getAllByRole('link')).toHaveLength(1);
    expect(container.textContent).not.toMatch(/v\d+\.\d+\.\d+|@/);
  });

  it('refuses a token the API does not accept', async () => {
    const { user } = renderApp({ token: null });
    await user.type(await screen.findByLabelText('API token'), 'wrong-token');
    await user.click(screen.getByRole('button', { name: 'Sign in' }));
    expect(await screen.findByText(/did not accept this token/)).toBeInTheDocument();
    expect(window.sessionStorage.getItem(TOKEN_KEY)).toBeNull();
  });

  it('signs in with a good token, keeps it in sessionStorage and shows the hosts', async () => {
    const { user } = renderApp({ token: null });
    await user.type(await screen.findByLabelText('API token'), `  ${ADMIN_TOKEN}  `);
    await user.click(screen.getByRole('button', { name: 'Sign in' }));
    expect(await screen.findByRole('heading', { name: 'Hosts', level: 1 })).toBeInTheDocument();
    expect(window.sessionStorage.getItem(TOKEN_KEY)).toBe(ADMIN_TOKEN);
    expect(screen.getByTestId('role-badge')).toHaveTextContent('admin');
    expect(screen.queryByTestId('read-only-badge')).not.toBeInTheDocument();
  });

  it('goes in without a token when the API needs none (auth mode none)', async () => {
    renderApp({
      token: null,
      overrides: [
        http.get('*/api/v1/info', () =>
          HttpResponse.json({ version: 'v0.1.0', role: 'admin', authMode: 'none', defaultNamespace: 'default', namespaces: ['default'], readOnly: false }),
        ),
      ],
    });
    expect(await screen.findByRole('heading', { name: 'Hosts', level: 1 })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Sign out' })).not.toBeInTheDocument();
  });

  it('signs out', async () => {
    const { user } = renderApp();
    await user.click(await screen.findByRole('button', { name: 'Sign out' }));
    expect(await screen.findByRole('form', { name: 'Sign in' })).toBeInTheDocument();
    expect(window.sessionStorage.getItem(TOKEN_KEY)).toBeNull();
  });

  it('goes back to the login page on a 401 from any request', async () => {
    const state = createMockState();
    const { user } = renderApp({ state });
    await screen.findByRole('heading', { name: 'Hosts', level: 1 });
    // The token is revoked while the user works.
    server.use(
      http.get('*/api/v1/*', () =>
        HttpResponse.json({ error: { code: 'unauthorized', message: 'missing or unknown bearer token' } }, { status: 401 }),
      ),
    );
    await user.click(screen.getByRole('link', { name: 'Accounts' }));
    expect(await screen.findByRole('form', { name: 'Sign in' })).toBeInTheDocument();
    expect(screen.getByRole('status')).toHaveTextContent(/did not accept the token any more/);
    expect(window.sessionStorage.getItem(TOKEN_KEY)).toBeNull();
  });

  it('says why when the event stream ends the session', async () => {
    renderApp({
      live: true,
      overrides: [
        http.get('*/api/v1/events', () =>
          HttpResponse.json({ error: { code: 'unauthorized', message: 'missing or unknown bearer token' } }, { status: 401 }),
        ),
      ],
    });
    expect(await screen.findByRole('form', { name: 'Sign in' })).toBeInTheDocument();
    expect(screen.getByRole('status')).toHaveTextContent(/did not accept the token any more/);
    expect(window.sessionStorage.getItem(TOKEN_KEY)).toBeNull();
  });

  it('shows a viewer as read-only', async () => {
    renderApp({ token: VIEWER_TOKEN });
    expect(await screen.findByTestId('read-only-badge')).toHaveTextContent('read-only');
    expect(screen.getByTestId('role-badge')).toHaveTextContent('viewer');
  });

  it('explains when the API cannot be reached', async () => {
    renderApp({ overrides: [http.get('*/api/v1/info', () => HttpResponse.error())] });
    expect(await screen.findByRole('heading', { name: 'Cannot reach the meshi API' }, { timeout: 3000 })).toBeInTheDocument();
    const box = screen.getByRole('heading', { name: 'Cannot reach the meshi API' }).parentElement as HTMLElement;
    expect(within(box).getByRole('button', { name: 'Try again' })).toBeInTheDocument();
    await waitFor(() => expect(within(box).getByRole('button', { name: 'Use another token' })).toBeInTheDocument());
  });
});
