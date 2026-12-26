// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { createMockState, type MockState } from '../test/mockApi';
import { signInAs } from '../test/mockAuth';
import { renderApp } from '../test/render';
import { CHANNEL_NAME, type SessionMessage } from './idle';

const MIN = 60_000;

/** A BroadcastChannel between the tabs of a test: the test plays the other tab. */
class FakeChannel {
  static open: FakeChannel[] = [];
  static sent: unknown[] = [];
  readonly name: string;
  onmessage: ((e: MessageEvent) => void) | null = null;
  constructor(name: string) {
    this.name = name;
    FakeChannel.open.push(this);
  }
  postMessage(m: unknown) {
    FakeChannel.sent.push(m);
  }
  close() {
    FakeChannel.open = FakeChannel.open.filter((c) => c !== this);
  }
  /** Another tab says m. */
  static deliver(m: SessionMessage) {
    for (const c of FakeChannel.open) if (c.name === CHANNEL_NAME) c.onmessage?.({ data: m } as MessageEvent);
  }
}

/** alice, signed in, whose session ends without activity in `left` ms (a 15-minute limit). */
function aliceWithLeft(left: number): MockState {
  const state = createMockState();
  const s = signInAs(state.auth, 'alice');
  const now = Date.now();
  s.info.lastActivityAt = new Date(now + left - 15 * MIN).toISOString();
  s.info.idleExpiresAt = new Date(now + left).toISOString();
  return state;
}

/** Renders the app with the cookie of state (renderApp signs in again otherwise). */
function renderSignedIn(state: MockState) {
  const cookie = state.auth.cookie!;
  const r = renderApp({ signedInAs: 'alice', state });
  state.auth.cookie = cookie;
  return r;
}

const idleDialog = () => screen.findByRole('dialog', { name: 'You will be signed out soon' });

describe('the idle dialog', () => {
  beforeEach(() => {
    FakeChannel.open = [];
    FakeChannel.sent = [];
    vi.stubGlobal('BroadcastChannel', FakeChannel);
  });
  afterEach(() => {
    vi.useRealTimers();
    vi.unstubAllGlobals();
  });

  it('asks two minutes before the idle limit, and "Stay signed in" keeps the session', async () => {
    // The clock stands still: the time left does not depend on how long this takes.
    vi.useFakeTimers({ toFake: ['Date'] });
    const state = aliceWithLeft(90_000);
    const { user } = renderSignedIn(state);
    const dialog = await idleDialog();
    expect(within(dialog).getByTestId('idle-dialog')).toHaveTextContent('meshi signs you out after 15 minutes without activity.');
    expect(within(dialog).getByRole('timer')).toHaveTextContent('1:30');
    expect(state.auth.activity).toBe(0);

    await user.click(within(dialog).getByRole('button', { name: 'Stay signed in' }));
    await waitFor(() => expect(screen.queryByRole('dialog', { name: 'You will be signed out soon' })).not.toBeInTheDocument());
    expect(state.auth.activity).toBe(1);
    expect(FakeChannel.sent.filter((m) => (m as SessionMessage).type === 'activity')).toHaveLength(1);
  });

  it('closes when the person works in another tab', async () => {
    const state = aliceWithLeft(90_000);
    renderSignedIn(state);
    await idleDialog();
    FakeChannel.deliver({ type: 'activity', at: Date.now() });
    await waitFor(() => expect(screen.queryByRole('dialog', { name: 'You will be signed out soon' })).not.toBeInTheDocument());
    expect(state.auth.activity).toBe(0);
  });

  it('shows the sign-in page with the reason when the limit ended the session', async () => {
    // The clock stands still: a slow machine does not use up the 1.5 seconds before the session ends below.
    vi.useFakeTimers({ toFake: ['Date'] });
    const state = aliceWithLeft(1500);
    renderSignedIn(state);
    await idleDialog();
    state.auth.cookie!.ended = 'idle';
    expect(await screen.findByRole('form', { name: 'Sign in' })).toBeInTheDocument();
    expect(screen.getByRole('status')).toHaveTextContent('You were signed out after 15 minutes without activity.');
  });

  it('posts activity on input, at most every 30 seconds', async () => {
    const state = createMockState();
    renderApp({ signedInAs: 'alice', state });
    await screen.findByRole('heading', { name: 'Hosts', level: 1 });
    fireEvent.keyDown(window, { key: 'a' });
    fireEvent.pointerDown(document.body);
    await waitFor(() => expect(state.auth.activity).toBe(1));
    fireEvent.keyDown(window, { key: 'b' });
    await new Promise((r) => setTimeout(r, 50));
    expect(state.auth.activity).toBe(1);
    expect(FakeChannel.sent.filter((m) => (m as SessionMessage).type === 'activity')).toHaveLength(1);
  });

  it('signs out every tab', async () => {
    const state = createMockState();
    const { user } = renderApp({ signedInAs: 'alice', state });
    await screen.findByRole('heading', { name: 'Hosts', level: 1 });
    await user.click(screen.getByTestId('user-menu'));
    await user.click(screen.getByRole('menuitem', { name: 'Sign out' }));
    await screen.findByRole('form', { name: 'Sign in' });
    expect(FakeChannel.sent).toContainEqual({ type: 'signed-out' });
  });

  it('shows the sign-in page when another tab signed out', async () => {
    const state = createMockState();
    renderApp({ signedInAs: 'alice', state });
    await screen.findByRole('heading', { name: 'Hosts', level: 1 });
    // The other tab ended the session at the API, then told this one.
    state.auth.cookie = null;
    FakeChannel.deliver({ type: 'signed-out' });
    expect(await screen.findByRole('form', { name: 'Sign in' })).toBeInTheDocument();
    expect(screen.getByRole('status')).toHaveTextContent('You signed out in another tab.');
  });

  it('is not there for a shared token without a session', async () => {
    renderApp();
    await screen.findByRole('heading', { name: 'Hosts', level: 1 });
    fireEvent.keyDown(window, { key: 'a' });
    expect(FakeChannel.open.filter((c) => c.name === CHANNEL_NAME)).toHaveLength(1);
    expect(FakeChannel.sent).toEqual([]);
  });
});
