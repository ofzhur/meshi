// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// What the settings page and the users page say of the second factor.

import { screen, waitFor, within } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { describe, expect, it } from 'vitest';
import type { SignInWay } from '../../api/admin';
import { info } from '../../test/fixtures';
import { createMockAdmin, renderAdmin, type MockAdmin } from '../../test/mockAdminApi';
import { mutations } from '../../test/mockApi';

const OFF: Record<'flag' | 'file', SignInWay> = {
  flag: { kind: 'local', secondFactor: 'optional', turnedOff: 'flag', askedAgain: 'code', notAsked: 'no_app' },
  file: { kind: 'local', secondFactor: 'optional', turnedOff: 'file', askedAgain: 'code', notAsked: 'no_app' },
};

function adminWith(...ways: SignInWay[]): MockAdmin {
  const admin = createMockAdmin();
  admin.signIn = { ...admin.signIn, ways };
  return admin;
}

/** GET /api/v1/info of a meshi that keeps its objects there. */
const storedIn = (storage: 'kubernetes' | 'sqlite' | 'postgres') =>
  http.get('*/api/v1/info', () => HttpResponse.json({ ...info(), storage, role: 'admin', auth: { sessions: true, methods: ['local'] } }));

describe('settings page: the second factor', () => {
  it('says that local users need one, how long it counts, and each way to sign in', async () => {
    const { state } = renderAdmin({ path: '/admin/settings' });
    expect(await screen.findByTestId('two-factor-local')).toHaveTextContent(/^required$/);
    expect(screen.getByTestId('code-valid-for')).toHaveTextContent('15 minutes (sessions.codeValidFor)');
    const rows = within(screen.getByRole('table', { name: 'Ways to sign in' })).getAllByTestId('sign-in-way');
    expect(rows.map((r) => r.getAttribute('aria-label'))).toEqual(['Local users', 'Google', 'Example Corp', 'Shared tokens']);
    expect(rows[1]).toHaveTextContent('meshi cannot see whether there was one');
    expect(rows[3]).toHaveTextContent('no name, no second factor');
    // It turns nothing off or on.
    expect(within(screen.getByTestId('second-factor')).queryByRole('button')).not.toBeInTheDocument();
    expect(mutations(state)).toEqual([]);
  });

  it.each<[string, SignInWay, string]>([
    ['with the second factor off', OFF.flag, 'Who has none is not asked: an open session of theirs is enough.'],
    [
      'with people of GitHub only',
      { kind: 'provider', provider: 'github', displayName: 'GitHub', secondFactor: 'unseen', notAsked: 'provider' },
      'meshi cannot ask them: an open session of theirs is enough.',
    ],
  ])('promises no more above the table than its rows hold: %s', async (_, way, row) => {
    renderAdmin({ path: '/admin/settings', admin: adminWith(way) });
    expect(await screen.findByTestId('sign-in-way')).toHaveTextContent(row);
    const section = screen.getByTestId('second-factor');
    expect(section).toHaveTextContent('meshi asks for it again where it can');
    expect(section).toHaveTextContent('The table says where it cannot.');
  });

  it('says whether meshi gives terminals, and for how long', async () => {
    const { unmount } = renderAdmin({ path: '/admin/settings' });
    expect(await screen.findByTestId('terminal-settings')).toHaveTextContent(/^off \(terminal\.enabled\)$/);
    unmount();

    const admin = createMockAdmin();
    admin.signIn = {
      ...admin.signIn,
      unaskedRefused: true,
      terminal: { enabled: true, maxDuration: '2h', idleTimeout: '30m' },
      ways: [
        ...admin.signIn.ways,
        { kind: 'provider', provider: 'sso', displayName: 'Example SSO', secondFactor: 'optional', maxAuthAge: '12h', answersUnasked: true, notAsked: 'long_max_auth_age' },
      ],
    };
    renderAdmin({ path: '/admin/settings', admin });
    const row = await screen.findByTestId('terminal-settings');
    expect(row).toHaveTextContent('on (terminal.enabled): the role admin opens a shell on a server, with a second factor.');
    expect(row).toHaveTextContent('One ends after 2h (terminal.maxDuration), unless the second factor is given again, and after 30m without a key (terminal.idleTimeout).');
    expect(row).not.toHaveTextContent('no page');
    // Whom meshi cannot ask is refused then, and the table says so of each.
    const rows = screen.getAllByTestId('sign-in-way');
    expect(rows[1]).toHaveTextContent('meshi cannot ask them: meshi refuses these changes to them.');
    expect(rows[4]).toHaveTextContent('longer than the 15 minutes of codeValidFor: meshi refuses these changes to them.');
  });

  it('has no row for terminals with an API that knows none', async () => {
    const admin = createMockAdmin();
    admin.signIn = { ...admin.signIn, terminal: undefined };
    renderAdmin({ path: '/admin/settings', admin });
    expect(await screen.findByTestId('code-valid-for')).toBeInTheDocument();
    expect(screen.queryByTestId('terminal-settings')).not.toBeInTheDocument();
  });

  it('says where it was turned off: with the flag', async () => {
    renderAdmin({ path: '/admin/settings', admin: adminWith(OFF.flag), overrides: [storedIn('sqlite')] });
    const row = await screen.findByTestId('two-factor-local');
    expect(row).toHaveTextContent('off, with --sign-in=password.');
    expect(row).not.toHaveTextContent('Helm');
    expect(within(row).getByRole('link')).toHaveAttribute('href', expect.stringMatching(/install\.md#turning-the-second-factor-off$/));
  });

  it('says where it was turned off: in auth.yaml, and what may have written it on Kubernetes only', async () => {
    const { unmount } = renderAdmin({ path: '/admin/settings', admin: adminWith(OFF.file), overrides: [storedIn('kubernetes')] });
    const row = await screen.findByTestId('two-factor-local');
    expect(row).toHaveTextContent('off, in auth.yaml (local.mfa.required: false).');
    expect(row).toHaveTextContent('Where the Helm chart writes this file, that comes from api.auth.signIn: password or api.auth.local.mfa.required: false.');
    unmount();
    renderAdmin({ path: '/admin/settings', admin: adminWith(OFF.file), overrides: [storedIn('sqlite')] });
    expect(await screen.findByTestId('two-factor-local')).toHaveTextContent(/^off, in auth\.yaml \(local\.mfa\.required: false\)\.$/);
  });

  it('says whose settings they are where several meshis have a database together', async () => {
    const { unmount } = renderAdmin({ path: '/admin/settings', overrides: [storedIn('postgres')] });
    expect(await screen.findByTestId('own-settings')).toHaveTextContent(
      'Every meshi on this database has these settings from its own flags or its own auth.yaml. These are those of the one that has answered.',
    );
    unmount();
    renderAdmin({ path: '/admin/settings', overrides: [storedIn('sqlite')] });
    await screen.findByTestId('two-factor-local');
    expect(screen.queryByTestId('own-settings')).not.toBeInTheDocument();
  });

  it('has no row for local users where there are none', async () => {
    renderAdmin({
      path: '/admin/settings',
      admin: adminWith({ kind: 'provider', provider: 'github', displayName: 'GitHub', secondFactor: 'unseen', notAsked: 'provider' }),
    });
    expect(await screen.findByTestId('sign-in-way')).toHaveTextContent('GitHub');
    expect(screen.queryByTestId('two-factor-local')).not.toBeInTheDocument();
  });

  it('says when it cannot read them, and shows the rest', async () => {
    renderAdmin({
      path: '/admin/settings',
      overrides: [http.get('*/api/v1/auth/settings', () => HttpResponse.json({ error: { code: 'internal', message: 'boom' } }, { status: 500 }))],
    });
    expect(await screen.findByText('Could not load the ways to sign in')).toBeInTheDocument();
    expect(screen.getByTestId('no-below-floor')).toBeInTheDocument();
  });
});

describe('users page: the second factor', () => {
  it('has a line only while it is off', async () => {
    const { unmount, state } = renderAdmin({ path: '/admin/users', admin: adminWith(OFF.flag) });
    expect(await screen.findByTestId('two-factor-off')).toHaveTextContent(
      'Two-factor for local users: off, with --sign-in=password. Who has no app signs in with the password alone.',
    );
    expect(mutations(state)).toEqual([]);
    unmount();

    const next = renderAdmin({ path: '/admin/users' });
    await waitFor(() => expect(screen.getAllByTestId('user-row').length).toBeGreaterThan(1));
    await waitFor(() => expect(next.state.requests.map((r) => r.path)).toContain('/api/v1/auth/settings'));
    expect(screen.queryByTestId('two-factor-off')).not.toBeInTheDocument();
    expect(screen.queryByTestId('only-manager')).not.toBeInTheDocument();
  });

  it('shows no row before the line above the list is there, so that none moves away', async () => {
    let answer = () => undefined as void;
    const settings = new Promise<void>((done) => (answer = done));
    const admin = adminWith(OFF.flag);
    const { state } = renderAdmin({
      path: '/admin/users',
      admin,
      overrides: [
        http.get('*/api/v1/auth/settings', async () => {
          await settings;
          return HttpResponse.json(admin.signIn);
        }),
      ],
    });
    const table = await screen.findByRole('table', { name: 'Users' });
    await waitFor(() => expect(state.requests.map((r) => r.path)).toContain('/api/v1/users'));
    await new Promise((r) => setTimeout(r, 100));
    expect(table).toHaveAttribute('aria-busy', 'true');
    expect(screen.queryByTestId('user-row')).not.toBeInTheDocument();
    answer();
    expect((await screen.findAllByTestId('user-row')).length).toBeGreaterThan(1);
    expect(screen.getByTestId('two-factor-off')).toBeInTheDocument();
  });

  it('shows the list when the settings cannot be read, and does not wait for a second try', async () => {
    const { queryClient } = renderAdmin({
      path: '/admin/users',
      overrides: [http.get('*/api/v1/auth/settings', () => HttpResponse.json({ error: { code: 'internal', message: 'boom' } }, { status: 500 }))],
    });
    queryClient.setDefaultOptions({ queries: { retry: 3, retryDelay: 60_000 } });
    expect((await screen.findAllByTestId('user-row')).length).toBeGreaterThan(1);
  });
});

describe('users page: the only person who can manage access', () => {
  function alone(name: string, change: (a: MockAdmin) => void = () => undefined) {
    const admin = createMockAdmin();
    admin.onlyManager = true;
    change(admin);
    return renderAdmin({ path: '/admin/users', admin, signedInAs: name });
  }

  it('tells them, with what helps', async () => {
    alone('alice');
    expect(await screen.findByTestId('only-manager')).toHaveTextContent(
      /^Only you can manage access\. Add a second administrator \(the role user-admin\), or keep your recovery codes outside this computer\.$/,
    );
  });

  it('does not tell somebody to keep codes that are all used', async () => {
    alone('alice', (a) => Object.assign(a.users.find((u) => u.name === 'alice')!, { mfa: true, recoveryCodesLeft: 0 }));
    expect(await screen.findByTestId('only-manager')).toHaveTextContent(
      /Add a second administrator \(the role user-admin\), or make new recovery codes and keep them outside this computer\.$/,
    );
  });

  it('names no recovery codes to whoever has none', async () => {
    alone('alice', (a) => Object.assign(a.users.find((u) => u.name === 'alice')!, { mfa: false, recoveryCodesLeft: 0 }));
    expect(await screen.findByTestId('only-manager')).toHaveTextContent(/^Only you can manage access\. Add a second administrator \(the role user-admin\)\.$/);
  });
});
