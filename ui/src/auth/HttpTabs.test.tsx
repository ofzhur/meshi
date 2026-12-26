// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// A local user on an http address (methods.pageValue): meshi answers only
// with the cookie and the page value, which the tabs of the address share.

import { screen, waitFor, within } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { createMockState, type MockState } from '../test/mockApi';
import { sessionMethods, signInAs, TOTP_CODE } from '../test/mockAuth';
import { renderApp } from '../test/render';
import { PAGE_CHANNEL, PAGE_KEY } from './page';

/** The page's channels; the test plays the other tab, which knows the value in known. */
class FakeChannel {
  static open: FakeChannel[] = [];
  static sent: unknown[] = [];
  static known: string | null = null;
  onmessage: ((e: MessageEvent) => void) | null = null;
  readonly name: string;
  constructor(name: string) {
    this.name = name;
    FakeChannel.open.push(this);
  }
  postMessage(m: { type: string }) {
    if (this.name !== PAGE_CHANNEL) return;
    FakeChannel.sent.push(m);
    if (m.type === 'wanted' && FakeChannel.known) FakeChannel.say({ type: 'known', value: FakeChannel.known });
  }
  close() {
    FakeChannel.open = FakeChannel.open.filter((c) => c !== this);
  }
  static say(data: unknown) {
    for (const c of FakeChannel.open) if (c.name === PAGE_CHANNEL) c.onmessage?.({ data } as MessageEvent);
  }
}

const hostsHeading = () => screen.findByRole('heading', { name: 'Hosts', level: 1 });

function httpState(): MockState {
  const state = createMockState();
  state.auth.methods = { ...sessionMethods(), pageValue: true };
  return state;
}

describe('a local user on an http address', () => {
  beforeEach(() => {
    FakeChannel.open = [];
    FakeChannel.sent = [];
    FakeChannel.known = null;
    vi.stubGlobal('BroadcastChannel', FakeChannel);
  });
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it('signs in with a value for each step, and sends the one of the session with every request', async () => {
    const state = httpState();
    let events: string | null = null;
    const { user } = renderApp({
      token: null,
      state,
      live: true,
      overrides: [
        http.get('*/api/v1/events', ({ request }) => {
          events = request.headers.get('X-Meshi-Page');
          return new HttpResponse('event: ready\ndata: {}\n\n', { headers: { 'Content-Type': 'text/event-stream' } });
        }),
      ],
    });
    const form = await screen.findByRole('form', { name: 'Sign in' });
    expect(screen.queryByRole('status')).not.toBeInTheDocument();
    await user.type(within(form).getByLabelText('User name'), 'alice');
    await user.type(within(form).getByLabelText('Password'), 'alice-password-1');
    await user.click(within(form).getByRole('button', { name: 'Sign in' }));
    await user.type(await screen.findByLabelText('Code'), TOTP_CODE);
    await user.click(screen.getByRole('button', { name: 'Verify' }));
    await hostsHeading();
    const page = state.auth.cookie!.page;
    expect(window.sessionStorage.getItem(PAGE_KEY)).toBe(page);
    expect(FakeChannel.sent).toContainEqual({ type: 'new', value: page });
    await waitFor(() => expect(events).toBe(page));
    expect(state.auth.pageRefused).toEqual([]);
  });

  it('opens a new tab with the value of another one', async () => {
    const state = httpState();
    FakeChannel.known = signInAs(state.auth, 'alice').page;
    renderApp({ token: null, state });
    await hostsHeading();
    // It asked before it sent anything without the value.
    expect(state.auth.pageRefused).toEqual([]);
    expect(window.sessionStorage.getItem(PAGE_KEY)).toBe(FakeChannel.known);
  });

  it('asks to sign in when no other tab knows the value', async () => {
    const state = httpState();
    signInAs(state.auth, 'alice');
    renderApp({ token: null, state });
    expect(await screen.findByRole('form', { name: 'Sign in' })).toBeInTheDocument();
    expect(screen.getByRole('status')).toHaveTextContent(
      'On an http address a sign-in belongs to the tab it was made in. Sign in again in this one.',
    );
  });

  it('goes on when another tab signed in again', async () => {
    const state = httpState();
    window.sessionStorage.setItem(PAGE_KEY, signInAs(state.auth, 'alice').page);
    const { user } = renderApp({ token: null, state });
    await hostsHeading();
    // The cookie is of the new session; this tab did not hear of it.
    FakeChannel.known = signInAs(state.auth, 'alice').page;
    await user.click(screen.getByRole('link', { name: 'Accounts' }));
    expect(await screen.findByRole('heading', { name: 'Accounts', level: 1 })).toBeInTheDocument();
    await waitFor(() => expect(window.sessionStorage.getItem(PAGE_KEY)).toBe(FakeChannel.known));
    expect(screen.queryByRole('form', { name: 'Sign in' })).not.toBeInTheDocument();
  });

  it('forgets the value at the sign-out', async () => {
    const state = httpState();
    window.sessionStorage.setItem(PAGE_KEY, signInAs(state.auth, 'alice').page);
    const { user } = renderApp({ token: null, state });
    await hostsHeading();
    await user.click(screen.getByTestId('user-menu'));
    await user.click(screen.getByRole('menuitem', { name: 'Sign out' }));
    expect(await screen.findByRole('form', { name: 'Sign in' })).toBeInTheDocument();
    expect(window.sessionStorage.getItem(PAGE_KEY)).toBeNull();
  });

  it('asks no tab and keeps nothing where meshi wants no value', async () => {
    const state = createMockState();
    renderApp({ signedInAs: 'alice', state });
    await hostsHeading();
    expect(FakeChannel.sent).toEqual([]);
    expect(window.sessionStorage.getItem(PAGE_KEY)).toBeNull();
  });
});
