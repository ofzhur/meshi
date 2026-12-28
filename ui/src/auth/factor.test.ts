// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { ApiClient, ApiError, FACTOR_HEADER } from '../api/client';
import type { Session } from '../api/types';
import { ASK_TABS_MS, Factors, purposeOf, signedInJustNow } from './factor';

/** The channel of the tabs of one address: every tab hears the others, not itself. */
class Channel {
  static tabs: Channel[] = [];
  onmessage: ((e: MessageEvent) => void) | null = null;
  readonly name: string;
  constructor(name: string) {
    this.name = name;
    Channel.tabs.push(this);
  }
  postMessage(data: unknown) {
    for (const c of [...Channel.tabs]) if (c !== this && c.name === this.name) c.onmessage?.({ data } as MessageEvent);
  }
  close() {
    Channel.tabs = Channel.tabs.filter((c) => c !== this);
  }
}

const ticket = (t: string) => ({ ticket: t, validUntil: '2026-01-01T00:15:00Z' });
const PURPOSE = { for: 'new-user', what: 'create a user' };

/** A tab in which user is signed in. */
function tab(user: string | null = 'alice'): Factors {
  const f = new Factors();
  f.open();
  f.setUser(user);
  return f;
}

/** Lets the tab ask the others until nobody answers, and the question come up. */
const askTabs = () => vi.advanceTimersByTimeAsync(ASK_TABS_MS);

describe('the ticket of a tab', () => {
  beforeEach(() => {
    vi.useFakeTimers();
    Channel.tabs = [];
    vi.stubGlobal('BroadcastChannel', Channel);
  });
  afterEach(() => {
    vi.useRealTimers();
    vi.unstubAllGlobals();
  });

  it('is in no storage, and is shared with the other tabs of the same person', () => {
    const a = tab();
    const b = tab();
    const bob = tab('bob');
    const signInPage = tab(null);
    a.keep(ticket('t-1'));
    expect([a, b, bob, signInPage].map((f) => f.ticket())).toEqual(['t-1', 't-1', null, null]);
    expect(window.sessionStorage).toHaveLength(0);
    expect(window.localStorage).toHaveLength(0);
    a.forget();
    expect(a.ticket()).toBeNull();
  });

  it('of a sign-in is told once the tab knows who signed in', () => {
    const b = tab();
    const a = tab(null);
    a.keep(ticket('t-1'));
    expect(b.ticket()).toBeNull();
    a.setUser('alice');
    expect(b.ticket()).toBe('t-1');
  });

  it('is known to a tab that is opened later, and to one that is loaded anew, while another one is open', () => {
    const a = tab();
    a.keep(ticket('t-1'));
    const b = tab();
    expect(b.ticket()).toBe('t-1');
    a.close();
    expect(tab().ticket()).toBe('t-1');
    expect(tab('bob').ticket()).toBeNull();
  });

  it('comes from another tab before the person is asked', async () => {
    const b = tab();
    // It has a ticket, and could not say so.
    const a = new Factors();
    a.keep(ticket('t-1'));
    a.setUser('alice');
    a.open();
    expect(b.ticket()).toBeNull();
    await expect(b.prove('code', PURPOSE, null)).resolves.toBe(true);
    expect(b.ticket()).toBe('t-1');
    expect(b.asked()).toBeNull();
  });

  it('is asked for once meshi refused it, whatever the other tabs say', async () => {
    const a = tab();
    const b = tab();
    a.keep(ticket('old'));
    const proved = b.prove('code', PURPOSE, 'old');
    await askTabs();
    expect(b.ticket()).toBeNull();
    expect(b.asked()).toEqual({ way: 'code', purpose: PURPOSE });
    // A tab that slept says the old one again.
    a.setUser(null);
    a.setUser('alice');
    expect(b.asked()).not.toBeNull();
    b.keep(ticket('new'));
    await expect(proved).resolves.toBe(true);
    expect(b.asked()).toBeNull();
    expect(a.ticket()).toBe('new');
  });

  it('is looked for without a question, and forgotten once meshi refused it', async () => {
    const b = tab();
    const heard = vi.fn();
    b.subscribe(heard);
    const none = b.look();
    await askTabs();
    await expect(none).resolves.toBe(false);
    expect(b.asked()).toBeNull();

    // A tab that had no way to tell its ticket when this one came.
    const a = new Factors();
    a.keep(ticket('t-1'));
    a.setUser('alice');
    a.open();
    await expect(b.look()).resolves.toBe(true);
    expect(b.ticket()).toBe('t-1');
    expect(heard).toHaveBeenCalled();

    b.refuse('another');
    expect(b.ticket()).toBe('t-1');
    b.refuse('t-1');
    expect(b.ticket()).toBeNull();
    const refused = b.look();
    await askTabs();
    await expect(refused).resolves.toBe(false);
  });

  it('is one question for all that wait, and an answer in another tab answers it', async () => {
    const a = tab();
    const b = tab();
    const heard = vi.fn();
    b.subscribe(heard);
    const both = Promise.all([b.prove('code', PURPOSE, null), b.prove('code', { for: 'role-binding', what: 'give a role' }, null)]);
    await askTabs();
    expect(b.asked()?.purpose).toEqual(PURPOSE);
    expect(heard).toHaveBeenCalledTimes(1);
    a.keep(ticket('t-1'));
    await expect(both).resolves.toEqual([true, true]);
    expect(b.asked()).toBeNull();
    // Another request that was refused without it, before it came.
    await expect(b.prove('code', PURPOSE, null)).resolves.toBe(true);
  });

  it('is not there when the person declines, or the session ends', async () => {
    const a = tab();
    let proved = a.prove('code', PURPOSE, null);
    await askTabs();
    a.decline();
    await expect(proved).resolves.toBe(false);
    proved = a.prove('sign_in', PURPOSE, null);
    await askTabs();
    expect(a.asked()?.way).toBe('sign_in');
    a.forget();
    await expect(proved).resolves.toBe(false);
    expect(a.asked()).toBeNull();
  });

  it('of somebody else who signed in meanwhile answers nothing', async () => {
    const a = tab();
    const proved = a.prove('sign_in', PURPOSE, null);
    await askTabs();
    tab('bob').keep(ticket('of-bob'));
    expect(a.asked()).toEqual({ way: 'sign_in', purpose: PURPOSE, otherUser: 'bob' });
    expect(a.ticket()).toBeNull();
    a.decline();
    await expect(proved).resolves.toBe(false);
  });

  it('is not waited for when the sign-in in another tab gives none: meshi says what comes of the change', async () => {
    const none = () => Promise.reject(new ApiError(403, 'second_factor_unavailable', 'no', { reason: 'not_shown' }));
    const again = (user: string) => {
      const b = tab(user);
      return b.afterSignIn({ proveFactor: none } as unknown as ApiClient, 's-2', 'new-user');
    };
    const a = tab();
    let proved = a.prove('sign_in', PURPOSE, 't-0');
    await askTabs();
    await again('alice');
    await expect(proved).resolves.toBe(true);
    expect(a.ticket()).toBeNull();
    // A code does not come from there, and somebody else's sign-in says nothing here.
    proved = a.prove('code', PURPOSE, null);
    await askTabs();
    await again('alice');
    expect(a.asked()).toEqual({ way: 'code', purpose: PURPOSE });
    a.decline();
    await expect(proved).resolves.toBe(false);
    proved = a.prove('sign_in', PURPOSE, null);
    await askTabs();
    await again('bob');
    expect(a.asked()?.otherUser).toBe('bob');
    a.decline();
    await expect(proved).resolves.toBe(false);
  });

  it('asks nothing anew when they cancelled while it looked who is signed in', async () => {
    const a = tab();
    const proved = a.prove('sign_in', PURPOSE, 't-0');
    await askTabs();
    let answer = (_: unknown) => {};
    const client = {
      factorTicket: () => Promise.resolve(ticket('t-1')),
      session: () => new Promise((resolve) => (answer = resolve)),
    } as unknown as ApiClient;
    const back = a.back(client);
    await vi.advanceTimersByTimeAsync(0);
    a.decline();
    await expect(proved).resolves.toBe(false);
    answer({ principal: { user: 'bob' } });
    await back;
    expect(a.asked()).toBeNull();
    expect(a.ticket()).toBeNull();
  });

  it('works in each tab for itself without a BroadcastChannel', async () => {
    vi.stubGlobal('BroadcastChannel', undefined);
    const a = tab();
    const proved = a.prove('code', PURPOSE, null);
    await vi.advanceTimersByTimeAsync(0);
    expect(a.asked()).not.toBeNull();
    a.keep(ticket('t-1'));
    await expect(proved).resolves.toBe(true);
  });
});

/** An API that wants the ticket good; it answers refusal to other requests. */
function clientWith(factors: Factors | undefined, refusal: { code: string; reason: string }, good = 'good', token: string | null = null) {
  const sent: { method: string; ticket: string | null }[] = [];
  const client = new ApiClient({
    token,
    factor: factors,
    fetchImpl: (_url, init) => {
      const got = new Headers(init?.headers).get(FACTOR_HEADER);
      sent.push({ method: init?.method ?? 'GET', ticket: got });
      if (got === good || init?.method === 'GET') return Promise.resolve(Response.json({}));
      return Promise.resolve(Response.json({ error: { ...refusal, message: 'Nothing was changed.' } }, { status: 403 }));
    },
  });
  return { client, sent };
}

describe('a request that needs a second factor', () => {
  const required = { code: 'second_factor_required', reason: 'code' };

  it('is sent again with the ticket, which no reading request carries', async () => {
    const f = new Factors();
    const { client, sent } = clientWith(f, required);
    const done = client.request('POST', '/users', { name: 'eve' });
    await vi.waitFor(() => expect(f.asked()).toEqual({ way: 'code', purpose: PURPOSE }));
    f.keep(ticket('good'));
    await done;
    await client.request('GET', '/users');
    await client.request('DELETE', '/users/eve?reason=gone');
    expect(sent).toEqual([
      { method: 'POST', ticket: null },
      { method: 'POST', ticket: 'good' },
      { method: 'GET', ticket: null },
      { method: 'DELETE', ticket: 'good' },
    ]);
  });

  it('of a shared token carries no ticket', async () => {
    const f = new Factors();
    f.keep(ticket('good'));
    const { client, sent } = clientWith(f, { code: 'forbidden', reason: '' }, 'good', 'a-shared-token');
    await expect(client.request('POST', '/users', {})).rejects.toMatchObject({ code: 'forbidden' });
    expect(sent).toEqual([{ method: 'POST', ticket: null }]);
  });

  it('fails with what the person did, when they decline', async () => {
    for (const [reason, says] of [
      ['code', /a code from your authenticator app, and you gave none/],
      ['sign_in', /a new sign-in at your identity provider, and you made none/],
    ] as const) {
      const f = new Factors();
      const { client, sent } = clientWith(f, { code: 'second_factor_required', reason });
      const done = client.request('POST', '/users', {}).catch((e: unknown) => e as ApiError);
      await vi.waitFor(() => expect(f.asked()).not.toBeNull());
      f.decline();
      const err = await done;
      expect(err).toMatchObject({ status: 403, code: 'second_factor_required' });
      expect((err as ApiError).message).toMatch(says);
      expect(sent).toHaveLength(1);
    }
  });

  it('does not ask for ever when no ticket holds', async () => {
    const f = new Factors();
    const { client, sent } = clientWith(f, required, 'none does');
    const done = client.request('POST', '/users', {}).catch((e: unknown) => e as ApiError);
    for (const t of ['t-1', 't-2']) {
      await vi.waitFor(() => expect(f.asked()).not.toBeNull());
      f.keep(ticket(t));
    }
    expect(await done).toMatchObject({ code: 'second_factor_required', message: 'Nothing was changed.' });
    expect(sent.map((s) => s.ticket)).toEqual([null, 't-1', 't-2']);
  });

  it('is not asked about where nobody could answer', async () => {
    const f = new Factors();
    for (const refusal of [
      { code: 'second_factor_unavailable', reason: 'no_app' },
      { code: 'second_factor_required', reason: 'a_later_way' },
      { code: 'forbidden', reason: '' },
    ]) {
      await expect(clientWith(f, refusal).client.request('POST', '/users', {})).rejects.toMatchObject({ code: refusal.code, message: 'Nothing was changed.' });
      expect(f.asked()).toBeNull();
    }
    await expect(clientWith(undefined, required).client.request('POST', '/users', {})).rejects.toMatchObject({ code: 'second_factor_required' });
  });
});

describe('what a request is for', () => {
  it('is a word meshi takes, for every change of access that it asks about', () => {
    const asks: [string, string, string][] = [
      ['POST', '/rolebindings', 'role-binding'],
      ['PUT', '/rolebindings/ops', 'role-binding'],
      ['POST', '/users', 'new-user'],
      ['PATCH', '/users/eve', 'enable-user'],
      ['DELETE', '/users/corp-eve?reason=gone', 'delete-user'],
      ['POST', '/users/eve/password-reset', 'password-reset'],
      ['POST', '/users/eve/mfa-reset', 'factor-reset'],
      ['POST', '/users/eve/reactivate', 'reactivate-user'],
      ['POST', '/something/new', 'change'],
    ];
    for (const [method, path, want] of asks) {
      expect(purposeOf(method, path).for).toBe(want);
      expect(want).toMatch(/^[a-z][a-z0-9-]{0,39}$/);
    }
  });
});

describe('the ticket of a sign-in at a provider', () => {
  const now = Date.parse('2026-01-01T12:00:00Z');
  const session = (method: string, mfa: boolean, createdAt: string) => ({ principal: { method, mfa }, session: { createdAt } }) as unknown as Session;

  it('is asked for a while after the sign-in only, also with a wrong clock', () => {
    expect(signedInJustNow(session('oidc', true, '2026-01-01T11:59:50Z'), now)).toBe(true);
    expect(signedInJustNow(session('oidc', true, '2026-01-01T12:03:00Z'), now)).toBe(true);
    expect(signedInJustNow(session('oidc', true, '2026-01-01T11:50:00Z'), now)).toBe(false);
    expect(signedInJustNow(session('oidc', false, '2026-01-01T11:59:50Z'), now)).toBe(false);
    expect(signedInJustNow(session('github', true, '2026-01-01T11:59:50Z'), now)).toBe(false);
    expect(signedInJustNow(session('local', true, '2026-01-01T11:59:50Z'), now)).toBe(false);
    expect(signedInJustNow(null, now)).toBe(false);
  });
});
