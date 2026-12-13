// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { http, HttpResponse, type HttpHandler } from 'msw';
import { describe, expect, it, vi } from 'vitest';
import { info } from '../test/fixtures';
import { ADMIN_TOKEN, createMockState, handlers, mutations, VIEWER_TOKEN, type MockState } from '../test/mockApi';
import { sessionMethods, signInAs } from '../test/mockAuth';
import { renderApp } from '../test/render';
import { server } from '../test/server';
import { TOKEN_KEY, useAuth } from './auth-context';
import { AuthProvider } from './AuthProvider';

/** Shows what useAuth() says, as JSON, and a sign-out button. */
function Probe() {
  const a = useAuth();
  const out = {
    credential: a.credential,
    readOnly: a.readOnly,
    principal: a.session?.principal.name ?? null,
    operateLab: a.can('hosts.operate', 'lab'),
    operateDefault: a.can('hosts.operate', 'default'),
    operateAll: a.can('hosts.operate', ''),
    readDefault: a.can('inventory.read', 'default'),
    writeDefault: a.can('accounts.write', 'default'),
    manageAccess: a.can('access.manage', ''),
    operateWhere: a.namespacesWith('hosts.operate'),
  };
  return (
    <>
      <pre data-testid="probe">{JSON.stringify(out)}</pre>
      <button type="button" onClick={a.signOut}>
        Sign out
      </button>
    </>
  );
}

function renderProvider({
  state = createMockState(),
  overrides = [],
  openExternal = () => {},
}: {
  state?: MockState;
  overrides?: HttpHandler[];
  openExternal?: (url: string) => void;
} = {}) {
  server.use(...handlers(state));
  if (overrides.length) server.use(...overrides);
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 0, refetchOnWindowFocus: false } } });
  const user = userEvent.setup();
  render(
    <QueryClientProvider client={queryClient}>
      <AuthProvider openExternal={openExternal}>
        <Probe />
      </AuthProvider>
    </QueryClientProvider>,
  );
  return { user, state };
}

async function probe(): Promise<Record<string, unknown>> {
  return JSON.parse((await screen.findByTestId('probe')).textContent ?? '{}') as Record<string, unknown>;
}

/** Records the Authorization header of every request the app sends from now on. */
function watchAuthorization(): { seen: (string | null)[]; stop: () => void } {
  const seen: (string | null)[] = [];
  const listener = ({ request }: { request: Request }) => {
    seen.push(request.headers.get('Authorization'));
  };
  server.events.on('request:start', listener);
  return { seen, stop: () => server.events.removeListener('request:start', listener) };
}

const hostsHeading = () => screen.findByRole('heading', { name: 'Hosts', level: 1 });

/** Signs in with a token on the sign-in page, which shows the token form on request when sessions are on. */
async function signInWithToken(user: ReturnType<typeof userEvent.setup>, token: string) {
  await user.click(await screen.findByRole('button', { name: 'Use an API token' }));
  const form = screen.getByRole('form', { name: 'Sign in with an API token' });
  await user.type(within(form).getByLabelText('API token'), token);
  await user.click(within(form).getByRole('button', { name: 'Sign in' }));
}

/** Signs out through the menu of the signed-in person. */
async function signOutInMenu(user: ReturnType<typeof userEvent.setup>) {
  await user.click(screen.getByTestId('user-menu'));
  await user.click(screen.getByRole('menuitem', { name: 'Sign out' }));
}

describe('without sign-in sessions', () => {
  it('signs in with a token kept in sessionStorage, also on a server without /auth/methods', async () => {
    const state = createMockState();
    state.auth.methods = null;
    const { user } = renderApp({ token: null, state });
    await user.type(await screen.findByLabelText('API token'), ADMIN_TOKEN);
    await user.click(screen.getByRole('button', { name: 'Sign in' }));
    await hostsHeading();
    expect(window.sessionStorage.getItem(TOKEN_KEY)).toBe(ADMIN_TOKEN);
    expect(state.requests.some((r) => r.path.startsWith('/api/v1/auth/login'))).toBe(false);
  });

  it('sends X-Meshi-CSRF on every request, reads and writes alike', async () => {
    const state = createMockState();
    const { user } = renderApp({ state, path: '/accounts' });
    const sync = await screen.findAllByRole('button', { name: 'Sync now' });
    await user.click(sync[0]!);
    await waitFor(() => expect(mutations(state).length).toBeGreaterThan(0));
    expect(state.requests.length).toBeGreaterThan(3);
    expect(state.auth.withoutCsrf).toEqual([]);
  });

  it('takes the permissions from GET /api/v1/session', async () => {
    window.sessionStorage.setItem(TOKEN_KEY, VIEWER_TOKEN);
    renderProvider();
    expect(await probe()).toMatchObject({
      credential: 'token',
      principal: 'token:viewer',
      readOnly: true,
      readDefault: true,
      operateLab: false,
      manageAccess: false,
    });
  });

  it('follows info.role on a server without GET /api/v1/session', async () => {
    const noSession = [http.get('*/api/v1/session', () => HttpResponse.json({ error: { code: 'not_found', message: 'no route' } }, { status: 404 }))];
    window.sessionStorage.setItem(TOKEN_KEY, ADMIN_TOKEN);
    renderProvider({ overrides: noSession });
    expect(await probe()).toMatchObject({ credential: 'token', principal: null, readOnly: false, writeDefault: true, manageAccess: false });
  });

  it('needs no sign-in in auth mode none, and may do everything', async () => {
    renderProvider({
      overrides: [http.get('*/api/v1/info', () => HttpResponse.json({ ...info('admin'), authMode: 'none' }))],
    });
    expect(await probe()).toMatchObject({ credential: 'none', readOnly: false, writeDefault: true, operateAll: true });
  });
});

describe('with sign-in sessions', () => {
  it('signs in with the session cookie: no token is kept or sent', async () => {
    const { seen, stop } = watchAuthorization();
    try {
      renderApp({ signedInAs: 'alice' });
      await hostsHeading();
      expect(window.sessionStorage.getItem(TOKEN_KEY)).toBeNull();
      expect(seen.length).toBeGreaterThan(2);
      expect(seen.every((h) => h === null)).toBe(true);
    } finally {
      stop();
    }
  });

  it('answers can() per namespace', async () => {
    const state = createMockState();
    state.auth.methods = sessionMethods();
    signInAs(state.auth, 'otto');
    renderProvider({ state });
    expect(await probe()).toEqual({
      credential: 'session',
      readOnly: false,
      principal: 'user:otto',
      operateLab: true,
      operateDefault: false,
      operateAll: false,
      readDefault: true,
      writeDefault: false,
      manageAccess: false,
      operateWhere: { all: false, names: ['lab'] },
    });
  });

  it('gives a user-admin access everywhere', async () => {
    const state = createMockState();
    state.auth.methods = sessionMethods();
    signInAs(state.auth, 'alice');
    renderProvider({ state });
    expect(await probe()).toMatchObject({ manageAccess: true, writeDefault: true, operateWhere: { all: true, names: [] } });
  });

  it('exchanges a typed token for a session and forgets the token; a reload keeps the session', async () => {
    const state = createMockState();
    const first = renderApp({ token: null, sessions: true, state });
    await signInWithToken(first.user, ADMIN_TOKEN);
    await hostsHeading();
    expect(window.sessionStorage.getItem(TOKEN_KEY)).toBeNull();
    expect(mutations(state)).toEqual([{ method: 'POST', path: '/api/v1/auth/login/token', body: { token: ADMIN_TOKEN } }]);
    expect(state.auth.cookie?.principal.name).toBe('token:admin');

    first.unmount();
    renderApp({ token: null, state });
    await hostsHeading();
    expect(screen.getByTestId('role-badge')).toHaveTextContent('admin');
  });

  it('keeps the token for this page only when no session can be made now', async () => {
    const state = createMockState();
    const { user } = renderApp({
      token: null,
      sessions: true,
      state,
      overrides: [
        http.post('*/api/v1/auth/login/token', () =>
          HttpResponse.json({ error: { code: 'auth_unavailable', message: 'later' } }, { status: 503, headers: { 'Retry-After': '30' } }),
        ),
      ],
    });
    await signInWithToken(user, ADMIN_TOKEN);
    await hostsHeading();
    expect(window.sessionStorage.getItem(TOKEN_KEY)).toBeNull();
    expect(state.auth.cookie).toBeNull();
  });

  it('signs out at the API', async () => {
    const state = createMockState();
    const { user } = renderApp({ signedInAs: 'alice', state });
    await hostsHeading();
    await signOutInMenu(user);
    expect(await screen.findByRole('form', { name: 'Sign in' })).toBeInTheDocument();
    expect(state.auth.cookie).toBeNull();
    expect(mutations(state)).toEqual([{ method: 'POST', path: '/api/v1/auth/logout', body: undefined }]);
    expect(state.auth.withoutCsrf).toEqual([]);
    expect(screen.queryByRole('status')).not.toBeInTheDocument();
  });

  it("opens the provider's sign-out page after signing out, and only a web address", async () => {
    const opened = vi.fn();
    const state = createMockState();
    state.auth.methods = sessionMethods();
    state.auth.providerLogoutURL = 'https://idp.example.com/logout?id_token_hint=x';
    signInAs(state.auth, 'carol');
    const { user } = renderProvider({ state, openExternal: opened });
    await probe();
    await user.click(screen.getByRole('button', { name: 'Sign out' }));
    await waitFor(() => expect(opened).toHaveBeenCalledWith('https://idp.example.com/logout?id_token_hint=x'));

    signInAs(state.auth, 'carol');
    state.auth.providerLogoutURL = 'javascript:alert(1)';
    opened.mockClear();
    // The page shows the sign-in form now; render again signed in.
    renderProvider({ state, openExternal: opened });
    await user.click(await screen.findByRole('button', { name: 'Sign out' }));
    await waitFor(() => expect(state.auth.cookie).toBeNull());
    expect(opened).not.toHaveBeenCalled();
  });

  it('shows why when a request finds the session ended', async () => {
    const state = createMockState();
    const { user } = renderApp({ signedInAs: 'alice', state });
    await hostsHeading();
    state.auth.cookie!.ended = 'idle';
    await user.click(screen.getByRole('link', { name: 'Accounts' }));
    expect(await screen.findByRole('form', { name: 'Sign in' })).toBeInTheDocument();
    expect(screen.getByRole('status')).toHaveTextContent('You were signed out after 15 minutes without activity.');
  });

  it('shows why when the event stream finds the session ended', async () => {
    const state = createMockState();
    renderApp({
      signedInAs: 'alice',
      state,
      live: true,
      overrides: [
        // An administrator ends the session as the stream opens.
        http.get('*/api/v1/events', () => {
          state.auth.cookie!.ended = 'revoked';
          return HttpResponse.json(
            { error: { code: 'session_ended', reason: 'revoked', message: 'Your session was ended by an administrator.' } },
            { status: 401 },
          );
        }),
      ],
    });
    expect(await screen.findByRole('form', { name: 'Sign in' })).toBeInTheDocument();
    expect(screen.getByRole('status')).toHaveTextContent('Your session was ended. Sign in again.');
  });

  it('shows why when the session ended while the page was closed', async () => {
    const state = createMockState();
    state.auth.methods = sessionMethods();
    signInAs(state.auth, 'bob').ended = 'absolute';
    renderApp({ token: null, state });
    expect(await screen.findByRole('form', { name: 'Sign in' })).toBeInTheDocument();
    expect(screen.getByRole('status')).toHaveTextContent('Your session reached its time limit.');
  });

  it('says nothing on the sign-in page when there was no session', async () => {
    renderApp({ token: null, sessions: true });
    expect(await screen.findByRole('form', { name: 'Sign in' })).toBeInTheDocument();
    expect(screen.queryByRole('status')).not.toBeInTheDocument();
  });
});

describe('while meshi cannot check sign-ins (503 auth_unavailable)', () => {
  it('keeps the session and the page, shows the banner, and tries again after Retry-After', async () => {
    const state = createMockState();
    state.auth.retryAfter = 1;
    const { user } = renderApp({ signedInAs: 'alice', state });
    await hostsHeading();
    state.auth.unavailable = true;
    await user.click(screen.getByRole('link', { name: 'Accounts' }));
    expect(await screen.findByTestId('auth-unavailable')).toHaveTextContent('meshi cannot check sign-ins right now; retrying');
    expect(screen.queryByRole('form', { name: 'Sign in' })).not.toBeInTheDocument();
    expect(screen.getByRole('heading', { name: 'Accounts', level: 1 })).toBeInTheDocument();
    const accountReads = () => state.requests.filter((r) => r.method === 'GET' && r.path.startsWith('/api/v1/accounts')).length;
    const before = accountReads();

    state.auth.unavailable = false;
    await waitFor(() => expect(screen.queryByTestId('auth-unavailable')).not.toBeInTheDocument(), { timeout: 4000 });
    expect(accountReads()).toBeGreaterThan(before);
    expect(state.auth.cookie).not.toBeNull();
    expect(await screen.findAllByTestId('account-card')).not.toHaveLength(0);
  });

  it('waits with the banner when it happens at the start', async () => {
    const state = createMockState();
    state.auth.methods = sessionMethods();
    state.auth.retryAfter = 1;
    state.auth.unavailable = true;
    signInAs(state.auth, 'alice');
    renderApp({ token: null, state });
    expect(await screen.findByText('meshi cannot check sign-ins right now; retrying')).toBeInTheDocument();
    expect(screen.getByText(/Connecting to meshi/)).toBeInTheDocument();
    state.auth.unavailable = false;
    await screen.findByRole('heading', { name: 'Hosts', level: 1 }, { timeout: 4000 });
    expect(screen.queryByText('meshi cannot check sign-ins right now; retrying')).not.toBeInTheDocument();
  });
});
