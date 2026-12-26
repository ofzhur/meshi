// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// meshi asks again for the second factor: the dialog on top of what the
// person is doing, which goes on with what they typed.

import { act, screen, waitFor, within } from '@testing-library/react';
import type { UserEvent } from '@testing-library/user-event';
import { http, HttpResponse, type HttpHandler } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { createMockState, mutations, type MockState } from '../test/mockApi';
import { renderAdmin } from '../test/mockAdminApi';
import { apiError, sessionMethods, signInAs, TOTP_CODE } from '../test/mockAuth';
import { renderApp } from '../test/render';
import { FACTOR_CHANNEL } from './factor';

const CODE = 'Enter a code from your app';
const AGAIN = 'Sign in again';

/** The other tabs, which the test plays: what this tab says to them, and what they say. */
class FakeChannel {
  static open: FakeChannel[] = [];
  static sent: unknown[] = [];
  onmessage: ((e: MessageEvent) => void) | null = null;
  readonly name: string;
  constructor(name: string) {
    this.name = name;
    FakeChannel.open.push(this);
  }
  postMessage(m: unknown) {
    if (this.name === FACTOR_CHANNEL) FakeChannel.sent.push(m);
  }
  close() {
    FakeChannel.open = FakeChannel.open.filter((c) => c !== this);
  }
  static say(data: unknown) {
    for (const c of FakeChannel.open) if (c.name === FACTOR_CHANNEL) c.onmessage?.({ data } as MessageEvent);
  }
}

/** A meshi that asks again. */
function asking(): MockState {
  const state = createMockState();
  state.auth.asksAgain = true;
  return state;
}

/** Fills in the new user eve and sends it. */
async function createEve(user: UserEvent) {
  await user.click(await screen.findByRole('button', { name: 'New local user' }));
  const form = await screen.findByRole('dialog', { name: 'New local user' });
  await user.type(within(form).getByLabelText(/^User name/), 'eve');
  await user.type(within(form).getByLabelText(/^Display name/), 'Eve Example');
  await user.click(within(form).getByRole('button', { name: 'Create user' }));
  return form;
}

const sentTo = (state: MockState, path: string) => mutations(state).filter((m) => m.path === `/api/v1${path}`);

beforeEach(() => {
  FakeChannel.open = [];
  FakeChannel.sent = [];
  vi.stubGlobal('BroadcastChannel', FakeChannel);
});
afterEach(() => {
  vi.unstubAllGlobals();
});

describe('a person with an authenticator app', () => {
  it('is asked for a code, and what they were doing goes on with what they typed', async () => {
    const state = asking();
    const { user } = renderAdmin({ state });
    const form = await createEve(user);
    const dialog = await screen.findByRole('dialog', { name: CODE });
    expect(dialog).toHaveTextContent('To create a user, meshi asks again for your second factor');
    expect(dialog).toHaveTextContent('If you cancel, nothing is changed, and what you typed stays.');
    const field = within(dialog).getByLabelText('Code');
    expect(field).toHaveAccessibleDescription('The 6 digits that your authenticator app shows now.');
    expect(within(form).getByLabelText(/^User name/)).toHaveValue('eve');

    await user.type(field, `${TOTP_CODE}{Enter}`);
    expect(await screen.findByRole('dialog', { name: 'User eve created' })).toBeInTheDocument();
    expect(screen.queryByRole('dialog', { name: CODE })).not.toBeInTheDocument();
    expect(state.auth.proofs).toEqual([{ code: TOTP_CODE, for: 'new-user' }]);
    // The same request twice: meshi did nothing for the first one.
    const body = { name: 'eve', displayName: 'Eve Example' };
    expect(sentTo(state, '/users').map((m) => m.body)).toEqual([body, body]);
  });

  it('is not asked again while the ticket holds, and is once meshi does not take it any more', async () => {
    const state = asking();
    const { user } = renderAdmin({ state });
    await createEve(user);
    await user.type(within(await screen.findByRole('dialog', { name: CODE })).getByLabelText('Code'), `${TOTP_CODE}{Enter}`);
    await user.click(within(await screen.findByRole('dialog', { name: 'User eve created' })).getByRole('button', { name: 'Done' }));

    const enable = async () => {
      await user.click(await screen.findByRole('button', { name: 'Actions for dora' }));
      await user.click(await screen.findByRole('menuitem', { name: /^Enable/ }));
      const confirm = await screen.findByRole('dialog', { name: /dora/ });
      await user.type(within(confirm).getByLabelText(/^Reason/), 'back at work');
      await user.click(within(confirm).getByRole('button', { name: /^Enable/ }));
    };
    await enable();
    await waitFor(() => expect(sentTo(state, '/users/dora')).toHaveLength(1));
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());

    state.auth.tickets.clear();
    await createEveAgain(user);
    expect(await screen.findByRole('dialog', { name: CODE })).toBeInTheDocument();
    expect(state.auth.proofs).toHaveLength(1);
  });

  it('who cancels has changed nothing, and has what they typed', async () => {
    const state = asking();
    const { user } = renderAdmin({ state });
    const form = await createEve(user);
    await user.click(within(await screen.findByRole('dialog', { name: CODE })).getByRole('button', { name: 'Cancel' }));
    expect(await within(form).findByRole('alert')).toHaveTextContent(
      'Nothing was changed: this needs a code from your authenticator app, and you gave none.',
    );
    expect(within(form).getByLabelText(/^User name/)).toHaveValue('eve');
    expect(within(form).getByLabelText(/^Display name/)).toHaveValue('Eve Example');
    expect(sentTo(state, '/users')).toHaveLength(1);
    // And can go on from there.
    await user.click(within(form).getByRole('button', { name: 'Create user' }));
    await user.type(within(await screen.findByRole('dialog', { name: CODE })).getByLabelText('Code'), `${TOTP_CODE}{Enter}`);
    expect(await screen.findByRole('dialog', { name: 'User eve created' })).toBeInTheDocument();
  });

  it('reads what is wrong with a code, and stays signed in', async () => {
    const state = asking();
    const answers: (() => Response)[] = [
      () => apiError(409, 'code_used', 'This code was used already. Wait for the next one.'),
      () => apiError(429, 'too_many_failures', 'too many codes at once', {}, { 'Retry-After': '20' }),
      () => apiError(503, 'auth_unavailable', 'meshi cannot check sign-ins right now', {}, { 'Retry-After': '1' }),
      () => HttpResponse.json({ error: { code: 'not_found', message: 'no such route' } }, { status: 404 }),
    ];
    const overrides: HttpHandler[] = [http.post('*/api/v1/session/factor', () => answers.shift()?.())];
    const { user } = renderAdmin({ state, overrides });
    await createEve(user);
    const dialog = await screen.findByRole('dialog', { name: CODE });
    const says = async (code: string, text: string | RegExp) => {
      const field = within(dialog).getByLabelText('Code');
      await user.clear(field);
      await user.type(field, `${code}{Enter}`);
      await waitFor(() => expect(field).toHaveAccessibleDescription(expect.stringMatching(text) as string));
      expect(within(dialog).getByRole('button', { name: 'Continue' })).toBeEnabled();
      expect(field).toHaveFocus();
    };
    await says('rc-alice-1', /Enter the 6 digits your app shows\. A recovery code does not count here\./);
    expect(answers).toHaveLength(4);
    await says('000000', /This code was used already\. Wait for the next one\./);
    await says('000000', /Too many attempts\. Try again in 20 seconds\./);
    await says('000000', /meshi cannot check codes right now\. Try again in a minute\./);
    await says('000000', /an update is under way\. Try again in a minute\./);
    await says('000000', /The code was not accepted\..*After 10 failed attempts an account is locked for 30 minutes/);
    await user.type(within(dialog).getByLabelText('Code'), `${TOTP_CODE.slice(0, 3)} ${TOTP_CODE.slice(3)}{Enter}`);
    expect(await screen.findByRole('dialog', { name: 'User eve created' })).toBeInTheDocument();
  });

  it('types the next code right after one that they sent with the button', async () => {
    const state = asking();
    const { user } = renderAdmin({ state });
    await createEve(user);
    const dialog = await screen.findByRole('dialog', { name: CODE });
    const field = within(dialog).getByLabelText('Code');
    await user.type(field, '000000');
    await user.tab();
    await user.tab();
    expect(within(dialog).getByRole('button', { name: 'Continue' })).toHaveFocus();
    await user.keyboard('{Enter}');
    await waitFor(() => expect(field).toHaveAccessibleDescription(/The code was not accepted\./));
    expect(field).toHaveFocus();
    await user.keyboard(`${TOTP_CODE}{Enter}`);
    expect(await screen.findByRole('dialog', { name: 'User eve created' })).toBeInTheDocument();
  });

  it('is not asked right after a sign-in with a code, and the ticket is in no storage', async () => {
    const state = asking();
    state.auth.methods = sessionMethods();
    const { user } = renderAdmin({ state, signedInAs: undefined, token: null });
    const form = await screen.findByRole('form', { name: 'Sign in' });
    await user.type(within(form).getByLabelText('User name'), 'alice');
    await user.type(within(form).getByLabelText('Password'), 'alice-password-1');
    await user.click(within(form).getByRole('button', { name: 'Sign in' }));
    await user.type(await screen.findByLabelText('Code'), TOTP_CODE);
    await user.click(screen.getByRole('button', { name: 'Verify' }));
    await createEve(user);
    expect(await screen.findByRole('dialog', { name: 'User eve created' })).toBeInTheDocument();
    expect(state.auth.proofs).toEqual([]);
    const [ticket] = [...state.auth.tickets.keys()];
    expect(FakeChannel.sent).toContainEqual({ type: 'known', ticket, user: 'alice' });
    const stored = JSON.stringify([{ ...window.sessionStorage }, { ...window.localStorage }, document.cookie, window.location.href]);
    expect(stored).not.toContain('factor-ticket');
  });

  it('is not asked right after a sign-in in which they set up the app', async () => {
    const state = asking();
    state.auth.methods = sessionMethods();
    state.auth.users.find((u) => u.name === 'alice')!.totp = '';
    const { user } = renderAdmin({ state, signedInAs: undefined, token: null });
    const form = await screen.findByRole('form', { name: 'Sign in' });
    await user.type(within(form).getByLabelText('User name'), 'alice');
    await user.type(within(form).getByLabelText('Password'), 'alice-password-1');
    await user.click(within(form).getByRole('button', { name: 'Sign in' }));
    await user.type(await screen.findByLabelText('Code'), `${TOTP_CODE}{Enter}`);
    await user.click(await screen.findByLabelText('I have saved these codes'));
    await user.click(screen.getByRole('button', { name: 'Continue' }));
    await createEve(user);
    expect(await screen.findByRole('dialog', { name: 'User eve created' })).toBeInTheDocument();
    expect(state.auth.proofs).toEqual([]);
  });

  it('has the ticket of a new app after a sign-in with a recovery code, which gives none itself', async () => {
    const state = asking();
    state.auth.methods = sessionMethods();
    const { user } = renderAdmin({ state, signedInAs: undefined, token: null });
    const form = await screen.findByRole('form', { name: 'Sign in' });
    await user.type(within(form).getByLabelText('User name'), 'alice');
    await user.type(within(form).getByLabelText('Password'), 'alice-password-1');
    await user.click(within(form).getByRole('button', { name: 'Sign in' }));
    await user.click(await screen.findByRole('button', { name: 'Use a recovery code' }));
    await user.type(screen.getByLabelText('Recovery code'), 'rc-alice-1');
    await user.click(screen.getByRole('button', { name: 'Verify' }));
    const offer = await screen.findByRole('dialog', { name: 'Phone lost? Set up a new app now' });
    expect(state.auth.tickets.size).toBe(0);
    await user.click(within(offer).getByRole('button', { name: 'Set up a new app' }));
    await user.type(await within(offer).findByLabelText('Code'), `${TOTP_CODE}{Enter}`);
    const codes = await screen.findByRole('dialog', { name: 'Save your recovery codes' });
    await user.click(within(codes).getByLabelText('I have saved these codes'));
    await user.click(within(codes).getByRole('button', { name: 'Continue' }));
    await createEve(user);
    expect(await screen.findByRole('dialog', { name: 'User eve created' })).toBeInTheDocument();
    expect(state.auth.proofs).toEqual([]);
  });

  it('is asked before a person is deleted whom their provider may let in again after that', async () => {
    const state = asking();
    const { user, admin } = renderAdmin({ state });
    admin.users.push({ ...admin.users.find((u) => u.name === 'google-carol')!, name: 'corp-ed', state: 'Disabled', disabled: true });
    await user.click(await screen.findByRole('button', { name: 'Actions for corp-ed' }));
    await user.click(await screen.findByRole('menuitem', { name: /^Delete/ }));
    const confirm = await screen.findByRole('dialog', { name: 'Delete corp-ed?' });
    await user.type(within(confirm).getByLabelText(/^Reason/), 'left the team');
    await user.type(within(confirm).getByLabelText(/^Type/), 'corp-ed');
    await user.click(within(confirm).getByRole('button', { name: 'Delete user' }));
    const dialog = await screen.findByRole('dialog', { name: CODE });
    expect(dialog).toHaveTextContent(
      'To delete a user who is disabled or inactive, whom their provider may let in again after that, meshi asks again for your second factor',
    );
    await user.type(within(dialog).getByLabelText('Code'), `${TOTP_CODE}{Enter}`);
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
    expect(admin.users.some((u) => u.name === 'corp-ed')).toBe(false);
    expect(state.auth.proofs).toEqual([{ code: TOTP_CODE, for: 'delete-user' }]);
  });

  it('is asked for nothing that takes access away', async () => {
    const state = asking();
    const { user } = renderAdmin({ state, path: '/admin/role-bindings' });
    await user.click(await screen.findByRole('button', { name: 'Delete contractors' }));
    const confirm = await screen.findByRole('dialog', { name: /contractors/ });
    await user.click(within(confirm).getByRole('button', { name: /^Delete/ }));
    await waitFor(() => expect(sentTo(state, '/rolebindings/contractors')).toHaveLength(1));
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
  });
});

/** createEve for another user: eve exists by now. */
async function createEveAgain(user: UserEvent) {
  await user.click(await screen.findByRole('button', { name: 'New local user' }));
  const form = await screen.findByRole('dialog', { name: 'New local user' });
  await user.type(within(form).getByLabelText(/^User name/), 'eve-2');
  await user.click(within(form).getByRole('button', { name: 'Create user' }));
}

describe('a person of an identity provider', () => {
  /** carol of Google as an administrator, whose provider shows a second factor and says when it asked. */
  function asCarol(state: MockState, minutesAgo: number) {
    const carol = state.auth.users.find((u) => u.name === 'carol')!;
    carol.roles = state.auth.users.find((u) => u.name === 'alice')!.roles;
    const s = signInAs(state.auth, 'carol');
    s.principal.mfa = true;
    s.info.createdAt = new Date(Date.now() - minutesAgo * 60_000).toISOString();
    return s;
  }
  const open = (state: MockState, path?: string) => {
    state.auth.methods = sessionMethods();
    return renderAdmin({ state, token: null, signedInAs: undefined, ...(path ? { path } : {}) });
  };

  it('has a ticket from the sign-in, fetched before it is needed', async () => {
    const state = asking();
    asCarol(state, 0);
    const { user } = open(state);
    await waitFor(() => expect(state.auth.proofs).toEqual([{ for: 'sign-in' }]));
    await createEve(user);
    expect(await screen.findByRole('dialog', { name: 'User eve created' })).toBeInTheDocument();
    expect(state.auth.proofs).toHaveLength(1);
  });

  it('signs in again in another tab, and this one goes on with what they typed', async () => {
    const state = asking();
    asCarol(state, 30);
    const { user } = open(state);
    const form = await createEve(user);
    const dialog = await screen.findByRole('dialog', { name: AGAIN });
    expect(dialog).toHaveTextContent('To create a user, meshi asks again for your second factor, and Google checks that');
    expect(state.auth.proofs).toEqual([]);
    const link = within(dialog).getByRole('link', { name: 'Sign in with Google' });
    expect(link).toHaveAttribute('href', '/auth/login/google?return=%2Fsigned-in-again%3Ffor%3Dnew-user');
    expect(link).toHaveAttribute('target', '_blank');
    expect(link).toHaveAttribute('rel', 'noopener');
    link.addEventListener('click', (e) => e.preventDefault());
    await user.click(link);
    expect(within(dialog).getByRole('status')).toHaveTextContent('Waiting for your sign-in in the other tab…');
    expect(within(form).getByLabelText(/^User name/)).toHaveValue('eve');

    // The other tab: the browser has the cookie of the new session, whose
    // ticket comes over the channel.
    const again = asCarol(state, 0);
    state.auth.tickets.set('of-the-other-tab', again.info.name);
    act(() => FakeChannel.say({ type: 'known', ticket: 'of-the-other-tab', user: 'carol' }));
    expect(await screen.findByRole('dialog', { name: 'User eve created' })).toBeInTheDocument();
    expect(sentTo(state, '/users')).toHaveLength(2);
  });

  it('is told when somebody else signed in there, and nothing is done as them', async () => {
    const state = asking();
    asCarol(state, 30);
    const { user } = open(state);
    const form = await createEve(user);
    await screen.findByRole('dialog', { name: AGAIN });
    signInAs(state.auth, 'alice');
    act(() => FakeChannel.say({ type: 'known', ticket: 'of-alice', user: 'alice' }));
    const other = await screen.findByRole('dialog', { name: 'Somebody else signed in' });
    expect(other).toHaveTextContent('In another tab alice signed in, and this browser is theirs now. Nothing was changed here.');
    expect(within(other).getByRole('button', { name: 'Reload the page' })).toBeInTheDocument();
    await user.click(within(other).getByRole('button', { name: 'Cancel' }));
    expect(await within(form).findByRole('alert')).toHaveTextContent('Nothing was changed');
    expect(sentTo(state, '/users')).toHaveLength(1);
  });

  it('asks meshi itself when they come back and no tab said anything', async () => {
    const state = asking();
    asCarol(state, 30);
    const { user } = open(state);
    await createEve(user);
    const link = within(await screen.findByRole('dialog', { name: AGAIN })).getByRole('link', { name: 'Sign in with Google' });
    link.addEventListener('click', (e) => e.preventDefault());
    await user.click(link);
    asCarol(state, 0);
    act(() => void document.dispatchEvent(new Event('visibilitychange')));
    expect(await screen.findByRole('dialog', { name: 'User eve created' })).toBeInTheDocument();
    expect(state.auth.proofs).toEqual([{ for: 'new-user' }]);
  });

  /** Asks carol for another sign-in, and opens it; the test plays what comes of it. */
  async function openAgain(user: UserEvent) {
    const form = await createEve(user);
    const dialog = await screen.findByRole('dialog', { name: AGAIN });
    const link = within(dialog).getByRole('link', { name: 'Sign in with Google' });
    link.addEventListener('click', (e) => e.preventDefault());
    await user.click(link);
    return { form, dialog };
  }
  const comeBack = () => act(() => void document.dispatchEvent(new Event('visibilitychange')));

  it('changes nothing as somebody else who signed in there, also when that tab said nothing', async () => {
    const state = asking();
    asCarol(state, 30);
    const { user } = open(state);
    const { form } = await openAgain(user);
    // Another user-admin of the provider, whose sign-in gives a ticket.
    const dave = state.auth.users.find((u) => u.name === 'dave') ?? state.auth.users.find((u) => u.name === 'bob')!;
    Object.assign(dave, { method: 'oidc', provider: 'google', roles: state.auth.users.find((u) => u.name === 'alice')!.roles });
    signInAs(state.auth, dave.name).principal.mfa = true;
    comeBack();
    const other = await screen.findByRole('dialog', { name: 'Somebody else signed in' });
    expect(other).toHaveTextContent(`In another tab ${dave.name} signed in, and this browser is theirs now. Nothing was changed here.`);
    await user.click(within(other).getByRole('button', { name: 'Cancel' }));
    expect(await within(form).findByRole('alert')).toHaveTextContent('Nothing was changed');
    expect(sentTo(state, '/users')).toHaveLength(1);
  });

  it('waits on when they come back without a new sign-in', async () => {
    const state = asking();
    asCarol(state, 30);
    const { user } = open(state);
    const { dialog } = await openAgain(user);
    comeBack();
    await waitFor(() => expect(state.auth.proofs).toHaveLength(1));
    await new Promise((r) => setTimeout(r, 50));
    expect(within(dialog).getByRole('status')).toHaveTextContent('Waiting for your sign-in in the other tab…');
    expect(sentTo(state, '/users')).toHaveLength(1);
  });

  it.each(['the other tab says so', 'they come back'])('goes on when the new sign-in showed no second factor: %s', async (how) => {
    const state = asking();
    asCarol(state, 30);
    const { user } = open(state);
    await openAgain(user);
    asCarol(state, 0).principal.mfa = false;
    if (how === 'they come back') comeBack();
    else act(() => FakeChannel.say({ type: 'none', user: 'carol' }));
    expect(await screen.findByRole('dialog', { name: 'User eve created' })).toBeInTheDocument();
    expect(sentTo(state, '/users')).toHaveLength(2);
  });

  it('reads there that their sign-in showed no second factor, and that the other tab goes on', async () => {
    const state = asking();
    asCarol(state, 0).principal.mfa = false;
    open(state, '/signed-in-again?for=new-user');
    expect(await screen.findByRole('heading', { name: 'You are signed in again as Carol Example' })).toBeInTheDocument();
    expect(screen.getByRole('status')).toHaveTextContent(
      'Google did not tell meshi of a second factor at your sign-in. Go back to the other tab: it goes on by itself, and says so if meshi does not allow it without a second factor.',
    );
    expect(FakeChannel.sent).toContainEqual({ type: 'none', user: 'carol' });
  });

  it('comes back to a page that tells the other tab and says what to do', async () => {
    const state = asking();
    asCarol(state, 0);
    open(state, '/signed-in-again?for=role-binding');
    expect(await screen.findByRole('heading', { name: 'You are signed in again as Carol Example' })).toBeInTheDocument();
    expect(screen.getByRole('status')).toHaveTextContent(
      'Go back to the other tab: it goes on by itself. If you were signed in there as somebody else, it says that and changes nothing. You can close this one.',
    );
    expect(state.auth.proofs).toEqual([{ for: 'role-binding' }]);
    const [ticket] = [...state.auth.tickets.keys()];
    expect(FakeChannel.sent).toContainEqual({ type: 'known', ticket, user: 'carol' });
  });

  it('reads there why the other tab cannot go on', async () => {
    const state = asking();
    asCarol(state, 30);
    open(state, '/signed-in-again?for=role-binding');
    expect(await screen.findByRole('heading', { name: 'The other tab cannot go on' })).toBeInTheDocument();
    expect(screen.getByRole('alert')).toHaveTextContent('Your sign-in is more than a minute ago. Sign in again with Google.');
  });

  it('reads why another sign-in failed while the session before it goes on', async () => {
    window.history.replaceState(null, '', '/?signin_error=mfa_required&ref=r-1');
    try {
      const state = createMockState();
      renderApp({ signedInAs: 'alice', state });
      expect(await screen.findByRole('heading', { name: 'Hosts', level: 1 })).toBeInTheDocument();
      const toast = await screen.findByText('The sign-in failed');
      expect(toast.parentElement).toHaveTextContent('Sign in at your provider with MFA. Reference: r-1.');
      expect(window.location.search).toBe('');
    } finally {
      window.history.replaceState(null, '', '/');
    }
  });
});

describe('who cannot prove a second factor', () => {
  it.each([
    ['without an authenticator app', 'local', undefined],
    ['of GitHub', 'github', 'gh'],
  ] as const)('goes on as before: a person %s', async (_who, method, provider) => {
    const state = asking();
    const alice = state.auth.users.find((u) => u.name === 'alice')!;
    Object.assign(alice, { totp: '', method, provider });
    const { user } = renderAdmin({ state });
    await createEve(user);
    expect(await screen.findByRole('dialog', { name: 'User eve created' })).toBeInTheDocument();
    expect(state.auth.proofs).toEqual([]);
  });
});
