// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { QueryClient } from '@tanstack/react-query';
import { render } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import type { HttpHandler } from 'msw';
import { createMemoryRouter } from 'react-router';
import { App } from '../App';
import { TOKEN_KEY } from '../auth/auth-context';
import { routes } from '../routes';
import { ADMIN_TOKEN, createMockState, handlers, type MockState } from './mockApi';
import { sessionMethods, signInAs } from './mockAuth';
import { server } from './server';

export interface RenderAppOptions {
  /** The URL to start at. */
  path?: string;
  /** The stored token; null for none (the sign-in page). Ignored with signedInAs. */
  token?: string | null;
  /**
   * Starts signed in with a session cookie as this user of the mock API
   * (alice, bob, otto, …), with sign-in sessions on and no token.
   */
  signedInAs?: string;
  /** Turns sign-in sessions on (the methods of mockAuth's sessionMethods) without signing in. */
  sessions?: boolean;
  state?: MockState;
  /** Handlers that take precedence over the mock API's. */
  overrides?: HttpHandler[];
  /** Opens the event stream (the mock API has none: give it in overrides). */
  live?: boolean;
}

/** Renders the whole app against the mock API, without live updates unless asked. */
export function renderApp({
  path = '/',
  token = ADMIN_TOKEN,
  signedInAs,
  sessions = false,
  state = createMockState(),
  overrides = [],
  live = false,
}: RenderAppOptions = {}) {
  if (signedInAs !== undefined || sessions) {
    if (!state.auth.methods?.sessions) state.auth.methods = sessionMethods();
    if (signedInAs !== undefined) {
      signInAs(state.auth, signedInAs);
      token = null;
    }
  }
  server.use(...handlers(state));
  if (overrides.length) server.use(...overrides);
  if (token) window.sessionStorage.setItem(TOKEN_KEY, token);
  const router = createMemoryRouter(routes, { initialEntries: [path] });
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 0, refetchOnWindowFocus: false }, mutations: { retry: false } },
  });
  const user = userEvent.setup();
  const utils = render(<App queryClient={queryClient} router={router} live={live} />);
  return { ...utils, user, router, queryClient, state };
}
