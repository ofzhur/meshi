// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// What whoever is here with the shared admin token reads, and where.

import { render, screen, waitFor, within } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { describe, expect, it } from 'vitest';
import type { InfoAuth, PeopleSetup } from '../api/types';
import { ToastProvider } from '../components/ui/Toast';
import { info } from '../test/fixtures';
import { ADMIN_TOKEN, createMockState, mutations, VIEWER_TOKEN } from '../test/mockApi';
import { sessionMethods } from '../test/mockAuth';
import { renderApp } from '../test/render';
import { AuthContext, type AuthValue } from './auth-context';
import { HowPeopleSignIn } from './SharedToken';

const FACT = 'This is the shared admin token: no name, no second factor.';
const hostsHeading = () => screen.findByRole('heading', { name: 'Hosts', level: 1 });

function withPeople(people: PeopleSetup | null, token = ADMIN_TOKEN, path = '/') {
  const state = createMockState();
  state.auth.people = people;
  return renderApp({ state, token, path });
}

describe('the note on the hosts page', () => {
  it('names the flag, and where it goes with the package', async () => {
    withPeople({ how: 'flag' });
    const note = await screen.findByTestId('token-note');
    expect(note).toHaveTextContent(FACT);
    expect(note).toHaveTextContent('Set up people: add --sign-in=two-factor to the flags of meshi.');
    expect(note).toHaveTextContent('the line MESHI_ARGS= in /etc/meshi/meshi.env, and then sudo systemctl restart meshi.');
    expect(note).toHaveTextContent('This token goes on working for scripts.');
    expect(note).not.toHaveTextContent(/compose|Helm|in place of/);
    expect(within(note).getByRole('button', { name: 'Copy the flag' })).toBeInTheDocument();
  });

  it('names the flag whose place it takes', async () => {
    withPeople({ how: 'flag', replaces: '--sign-in=token' });
    expect(await screen.findByTestId('token-note')).toHaveTextContent('add --sign-in=two-factor to the flags of meshi in place of --sign-in=token.');
  });

  it('names the line of compose.yaml in a container', async () => {
    const { unmount } = withPeople({ how: 'flag', container: true });
    const note = await screen.findByTestId('token-note');
    expect(note).toHaveTextContent('write - --sign-in=two-factor below command: in compose.yaml, then run docker compose up -d.');
    expect(note).not.toHaveTextContent(/meshi\.env|Helm/);
    unmount();
    withPeople({ how: 'flag', container: true, replaces: '--sign-in=token' });
    expect(await screen.findByTestId('token-note')).toHaveTextContent(
      'write - --sign-in=two-factor in place of --sign-in=token in compose.yaml',
    );
  });

  it('sends nobody to a flag that this meshi refuses', async () => {
    const { unmount } = withPeople({ how: 'https' });
    const note = await screen.findByTestId('token-note');
    expect(note).toHaveTextContent('Everywhere else it takes HTTPS in front of meshi, and an auth.yaml that says how people sign in.');
    // It is so on 127.0.0.2 and with a port that changes too, which no other machine reaches.
    expect(note).toHaveTextContent("over http they sign in on meshi's own machine only, at 127.0.0.1 and a port that stays the same");
    expect(note).not.toHaveTextContent('--sign-in');
    unmount();
    withPeople({ how: 'file' });
    expect(await screen.findByTestId('token-note')).toHaveTextContent('has nothing from there that lets them in');
    expect(screen.getByTestId('token-note')).not.toHaveTextContent('--sign-in');
  });

  it.each([
    ['kubernetes', true],
    ['sqlite', false],
  ])('names the ConfigMap of auth.yaml with Kubernetes only: %s', async (storage, named) => {
    renderApp({
      state: createMockState(),
      token: ADMIN_TOKEN,
      overrides: [
        http.get('*/api/v1/info', () =>
          HttpResponse.json({ ...info(), storage, auth: { sessions: false, methods: ['token'], people: { how: 'file' } } }),
        ),
      ],
    });
    const note = await screen.findByTestId('token-note');
    expect(note).toHaveTextContent('meshi reads from an auth.yaml how they sign in');
    expect(/ConfigMap|meshi-auth|clusterctl/.test(note.textContent)).toBe(named);
  });

  it('names the value of the chart, and promises nothing of the token there', async () => {
    withPeople({ how: 'chart' });
    const note = await screen.findByTestId('token-note');
    expect(note).toHaveTextContent('the Helm chart needs the value api.auth.signIn: two-factor, and an upgrade.');
    // The chart has rules that meshi does not know, for one of its accounts.
    expect(note).toHaveTextContent('When the chart wants another value first, the upgrade ends with an error that names it, and changes nothing.');
    // In a values file that is no line of its own, so what one copies is the flag.
    expect(within(note).getByRole('button', { name: /^Copy/ }).parentElement).toHaveTextContent(/^--set api\.auth\.signIn=two-factor$/);
    expect(note).not.toHaveTextContent(/--sign-in|goes on working/);
  });

  it('is gone for good once it is closed', async () => {
    const { user, unmount, state } = withPeople({ how: 'accounts' });
    const note = await screen.findByTestId('token-note');
    expect(note).toHaveTextContent('People can sign in to this meshi with an account of their own');
    await user.click(within(note).getByRole('button', { name: 'Close, and do not show it again' }));
    expect(screen.queryByTestId('token-note')).not.toBeInTheDocument();
    expect(screen.getByRole('heading', { name: 'Hosts', level: 1 })).toHaveFocus();
    expect(mutations(state)).toEqual([]);
    unmount();
    withPeople({ how: 'flag' });
    await hostsHeading();
    await waitFor(() => expect(screen.getByTestId('hosts-count')).toBeInTheDocument());
    expect(screen.queryByTestId('token-note')).not.toBeInTheDocument();
  });

  it('is on no other page, and nowhere for others', async () => {
    const { unmount } = withPeople({ how: 'flag' }, ADMIN_TOKEN, '/accounts');
    await screen.findByRole('heading', { name: /accounts/i, level: 1 });
    expect(screen.queryByTestId('token-note')).not.toBeInTheDocument();
    unmount();
    withPeople({ how: 'flag' }, VIEWER_TOKEN);
    await hostsHeading();
    expect(screen.queryByTestId('token-note')).not.toBeInTheDocument();
  });
});

describe('how people get accounts, at the address of the page', () => {
  const NETWORK = 'http://meshi.example.com';
  function textAt(origin: string, people: PeopleSetup, storage = 'sqlite', auth?: InfoAuth) {
    const { protocol, hostname } = new URL(origin);
    const value = { info: { ...info(), storage, auth } } as unknown as AuthValue;
    const { container } = render(
      <AuthContext.Provider value={value}>
        <ToastProvider>
          <HowPeopleSignIn people={people} at={{ protocol, hostname, origin }} />
        </ToastProvider>
      </AuthContext.Provider>,
    );
    return container;
  }
  const copied = () => screen.getAllByRole('button', { name: /^Copy/ }).map((b) => b.parentElement!.textContent);

  it.each(['http://localhost:8080', 'http://127.0.0.1:9000', 'https://meshi.example.com'])('names the flag at %s', (origin) => {
    expect(textAt(origin, { how: 'flag' })).toHaveTextContent('add --sign-in=two-factor to the flags of meshi.');
  });

  it('names no flag behind a proxy without HTTPS, where nobody could sign in afterwards', () => {
    const text = textAt(NETWORK, { how: 'flag', replaces: '--sign-in=token' });
    expect(text).toHaveTextContent('Everywhere else it takes HTTPS in front of meshi, and an auth.yaml');
    expect(text).not.toHaveTextContent('--sign-in');
    expect(screen.queryByRole('button')).not.toBeInTheDocument();
  });

  it('names the value of the chart alone through a port-forward', () => {
    textAt('http://localhost:8080', { how: 'chart' }, 'kubernetes');
    expect(copied()).toEqual(['--set api.auth.signIn=two-factor']);
  });

  it('names the https address of the page besides, which the chart may not know', () => {
    textAt('https://meshi.example.com:8443', { how: 'chart' }, 'kubernetes');
    expect(copied()).toEqual(['--set api.auth.signIn=two-factor --set api.auth.publicURL=https://meshi.example.com:8443']);
  });

  it('wants an https address of the chart first where the page has none', () => {
    const text = textAt(NETWORK, { how: 'chart' }, 'kubernetes');
    expect(text).toHaveTextContent(
      'the Helm chart needs an https:// address, the host of the Ingress in ingress.tls or api.auth.publicURL, and the value api.auth.signIn: two-factor. Without that address people sign in through a port-forward only.',
    );
    expect(screen.queryByRole('button')).not.toBeInTheDocument();
  });

  it("names the namespace first where new ISP accounts go to meshi's own, which the chart refuses", () => {
    const text = textAt('http://localhost:8080', { how: 'chart', ownNamespace: true }, 'kubernetes');
    expect(text).toHaveTextContent("Before that, set defaultNamespace to another namespace: new ISP accounts go to meshi's own now");
    expect(text).not.toHaveTextContent('When the chart wants another value');
  });

  it('sends whoever has the chart to its value, and not to the ConfigMap that it writes', () => {
    const text = textAt('https://meshi.example.com', { how: 'file' }, 'kubernetes');
    expect(text).toHaveTextContent(
      'With the Helm chart: set the value api.auth.signIn: two-factor, and upgrade. The chart writes the file, so leave its ConfigMap alone.',
    );
    expect(text).toHaveTextContent('With clusterctl the file is in the ConfigMap meshi-auth');
  });

  it.each([
    ['sqlite', 'meshi user initial-password prints their one-time password where meshi runs.', /install\.md#the-first-sign-in$/],
    ['kubernetes', 'the Secret meshi-auth-bootstrap has their one-time password.', /authentication\.md#the-first-administrator$/],
  ])('says how the first person gets in once people can sign in: %s', (storage, text, link) => {
    expect(textAt('http://localhost:8080', { how: 'accounts' }, storage)).toHaveTextContent(
      `If nobody has signed in yet: where meshi has made a first administrator, ${text}`,
    );
    expect(screen.getByRole('link')).toHaveAttribute('href', expect.stringMatching(link));
  });

  it.each([
    [true, 'an account of their own. If you have one, use it, and'],
    [false, 'an account of their own, but not at this address: the sign-in page says where. If you have one, use it there, and'],
  ])('sends nobody to an account that does not work at this address: %s', (sessions, text) => {
    const auth = { sessions, methods: ['token'] };
    expect(textAt('https://meshi.example.com', { how: 'accounts' }, 'sqlite', auth)).toHaveTextContent(
      `People can sign in to this meshi with ${text} leave this token to scripts.`,
    );
  });

  describe('with several meshis on one database', () => {
    const SAME = 'on every other machine with a meshi on this database';

    it.each([undefined, true])('wants the flag on every machine, in a container: %s', (container) => {
      expect(textAt('http://127.0.0.1:8080', { how: 'flag', container }, 'postgres')).toHaveTextContent(`Then do the same ${SAME}.`);
    });

    it('does not, with one', () => {
      expect(textAt('http://127.0.0.1:8080', { how: 'flag' })).not.toHaveTextContent(SAME);
    });

    it('leads to the one address for all of them, and wants the same auth.yaml everywhere', () => {
      expect(textAt('https://meshi.example.com', { how: 'https' }, 'postgres')).toHaveTextContent(
        'an auth.yaml that says how people sign in, the same on every machine with a meshi on this database. How to do both',
      );
      expect(screen.getByRole('link')).toHaveAttribute('href', expect.stringMatching(/install\.md#one-address-for-several-machines$/));
    });

    it('wants the file on every machine where one of them lacks it', () => {
      expect(textAt('https://meshi.example.com', { how: 'file' }, 'postgres')).toHaveTextContent(
        'Every machine with a meshi on this database needs the same file.',
      );
    });
  });
});

describe('where the text stays', () => {
  it('is behind the badge of a tab with the token', async () => {
    const { user } = withPeople({ how: 'flag' });
    await hostsHeading();
    await user.click(screen.getByRole('button', { name: 'admin: about this token' }));
    const dialog = screen.getByRole('dialog', { name: 'The shared admin token' });
    expect(dialog).toHaveTextContent(FACT);
    expect(dialog).toHaveTextContent('--sign-in=two-factor');
    await user.click(within(dialog).getAllByRole('button', { name: 'Close' })[0]!);
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
  });

  it('is in the menu of a session with the token', async () => {
    const state = createMockState();
    state.auth.methods = sessionMethods();
    state.auth.people = { how: 'accounts' };
    const { user } = renderApp({ token: null, state });
    await user.click(await screen.findByRole('button', { name: 'Use an API token' }));
    const form = screen.getByRole('form', { name: 'Sign in with an API token' });
    await user.type(within(form).getByLabelText('API token'), ADMIN_TOKEN);
    await user.click(within(form).getByRole('button', { name: 'Sign in' }));
    await hostsHeading();
    await user.click(screen.getByTestId('user-menu'));
    expect(screen.getByRole('menu')).toHaveTextContent(FACT);
    await user.click(screen.getByRole('menuitem', { name: 'Accounts for people…' }));
    expect(screen.getByRole('dialog', { name: 'The shared admin token' })).toHaveTextContent('leave this token to scripts');
  });

  it('is on the administration page, which no token opens', async () => {
    withPeople({ how: 'chart' }, ADMIN_TOKEN, '/admin/users');
    expect(await screen.findByText('No access to administration')).toBeInTheDocument();
    expect(screen.getByRole('main')).toHaveTextContent('api.auth.signIn: two-factor');
  });

  it('says to the viewer token what it is, and no more', async () => {
    withPeople({ how: 'flag' }, VIEWER_TOKEN);
    await hostsHeading();
    expect(screen.getByTestId('role-badge')).toHaveAttribute('title', 'Signed in with the shared viewer token: no name, no second factor');
    expect(screen.queryByRole('button', { name: /about this token/ })).not.toBeInTheDocument();
  });
});
