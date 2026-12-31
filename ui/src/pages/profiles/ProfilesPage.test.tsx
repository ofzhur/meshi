// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { act, screen, waitFor, within } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { describe, expect, it, vi } from 'vitest';
import { CHECK_POLL_MS } from '../../api/profiles';
import { createMockState, mutations, oneNamespaceState, VIEWER_TOKEN, type MockState } from '../../test/mockApi';
import { checkMockProfiles } from '../../test/mockProfiles';
import { renderApp } from '../../test/render';

async function openProfiles(opts: Parameters<typeof renderApp>[0] = {}) {
  const r = renderApp({ path: '/profiles', ...opts });
  await screen.findByRole('heading', { level: 1, name: 'OS profiles' });
  await waitFor(() => expect(screen.getByRole('button', { name: 'Reload' })).toBeEnabled());
  return r;
}

const rowsOf = (table: string) =>
  within(screen.getByRole('table', { name: table, hidden: true }))
    .getAllByTestId(/-row$/)
    .map((r) => r.getAttribute('aria-label'));
const row = (name: string) => screen.getByRole('row', { name: `Profile ${name}`, hidden: true });

/** The text of the profile in the open dialog. */
const yamlField = () => screen.getByRole<HTMLTextAreaElement>('textbox', { name: /^Profile \(YAML\)/ });

describe('published profiles', () => {
  it('lists what meshi offers first, and the others closed', async () => {
    await openProfiles();
    expect(rowsOf('Published profiles')).toEqual(['ubuntu-26.04', 'ubuntu-24.04', 'debian-13', 'archlinux', 'talos-1.15'].map((n) => `Profile ${n}`));
    expect(rowsOf('Other published profiles')).toEqual(['freebsd-15.1', 'cachyos', 'talos-1.14'].map((n) => `Profile ${n}`));
    const others = screen.getByTestId('other-published');
    expect(others).not.toHaveAttribute('open');
    expect(others).toHaveTextContent("They are ump's; meshi does not offer them itself.");
    expect(row('archlinux')).toHaveTextContent('amd64');
    expect(row('cachyos')).toHaveTextContent('unknown');
    expect(row('freebsd-15.1')).toHaveTextContent('freebsd');
    const source = screen.getByTestId('profiles-source');
    expect(source).toHaveTextContent('From https://storage.example.com/ump, read 5 minutes ago');
    expect(source).not.toHaveTextContent('built-in');
  });

  it("shows an entry this meshi's ump does not know, with the reason", async () => {
    const { user } = await openProfiles();
    expect(row('talos-1.14')).toHaveTextContent("this meshi's ump does not know the family talos of talos-1.14; a newer meshi may");
    await user.click(screen.getByText('Other published profiles'));
    await user.click(screen.getByRole('button', { name: 'View talos-1.14' }));
    const dialog = screen.getByRole('dialog', { name: 'Published profile talos-1.14' });
    expect(await within(dialog).findByRole('alert')).toHaveTextContent("this meshi's ump does not know the field talos");
    expect(within(dialog).queryByRole('button', { name: 'New from this' })).not.toBeInTheDocument();
  });

  it('says that the list is the built-in one of a storage without an index', async () => {
    const state = createMockState();
    state.profiles.catalogue.builtin = true;
    await openProfiles({ state });
    expect(screen.getByTestId('profiles-source')).toHaveTextContent("The storage has no index: this is the built-in list of this meshi's ump.");
  });

  it("shows the storage's error with the list read before, or without one", async () => {
    const state = createMockState();
    state.profiles.catalogue.error = 'reading https://storage.example.com/ump/profiles/index.json: connection refused';
    const { user } = await openProfiles({ state });
    const source = screen.getByTestId('profiles-source');
    expect(within(source).getByRole('alert')).toHaveTextContent('Could not read the storage again; this is the list read before');
    expect(within(source).getByRole('alert')).toHaveTextContent('connection refused');
    expect(row('debian-13')).toBeInTheDocument();

    Object.assign(state.profiles.catalogue, { profiles: [], fetchedAt: null });
    await user.click(screen.getByRole('button', { name: 'Reload' }));
    await waitFor(() => expect(within(source).getByRole('alert')).toHaveTextContent(/^Could not read the storagereading/));
    expect(screen.queryByRole('table', { name: 'Published profiles' })).not.toBeInTheDocument();
  });

  it('keeps the profiles of a storage with other names under the others', async () => {
    const state = createMockState();
    state.profiles.catalogue.profiles = state.profiles.catalogue.profiles.filter((p) => p.name === 'cachyos');
    await openProfiles({ state });
    expect(screen.getByText('The storage publishes none of the profiles meshi offers.')).toBeInTheDocument();
    expect(rowsOf('Other published profiles')).toEqual(['Profile cachyos']);
  });

  it('shows the published file as it is, comments included, and starts a profile from it', async () => {
    const state = createMockState();
    const { user } = await openProfiles({ state });
    await user.click(screen.getByRole('button', { name: 'View debian-13' }));
    const dialog = screen.getByRole('dialog', { name: 'Published profile debian-13' });
    const shown = await within(dialog).findByLabelText('The YAML of debian-13');
    expect(shown.textContent).toBe(state.profiles.files['debian-13']);
    expect(within(dialog).getByRole('button', { name: 'Copy the YAML of debian-13' })).toBeInTheDocument();
    await user.click(within(dialog).getByRole('button', { name: 'New from this' }));
    expect(screen.getByRole('dialog', { name: 'New OS profile' })).toBeInTheDocument();
    expect(screen.getByRole('combobox', { name: 'Start from' })).toHaveValue('debian-13');
  });
});

describe('profiles of your own', () => {
  it('shows each with what ump says of it', async () => {
    await openProfiles();
    expect(rowsOf('Your profiles')).toEqual(['arch', 'db', 'fresh', 'web', 'edge'].map((n) => `Profile ${n}`));
    expect(row('web')).toHaveTextContent(/webdefaultdebian-13amd64, arm64valid/);
    expect(row('db')).toHaveTextContent('not validprofile db: user dba: no such user in users.yaml');
    expect(row('fresh')).toHaveTextContent('checking…');
    expect(row('edge')).toHaveTextContent("unknownump's storage cannot be read: connection refused");
  });

  it('leaves the namespace out while one is in use', async () => {
    const { user } = await openProfiles({ state: oneNamespaceState() });
    const table = screen.getByRole('table', { name: 'Your profiles' });
    expect(within(table).queryByRole('columnheader', { name: 'Namespace' })).not.toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'New profile' }));
    expect(within(screen.getByRole('dialog')).queryByLabelText(/^Namespace/)).not.toBeInTheDocument();
  });

  it('lists one namespace when one is chosen', async () => {
    await openProfiles({ path: '/profiles?namespace=lab' });
    expect(rowsOf('Your profiles')).toEqual(['Profile edge']);
  });

  it('reads the list again while meshi checks a profile, and not after', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    try {
      const state = createMockState();
      await openProfiles({ state });
      const reads = () => state.requests.filter((r) => r.path.startsWith('/api/v1/osprofiles')).length;
      expect(row('fresh')).toHaveTextContent('checking…');
      checkMockProfiles(state.profiles);
      await act(() => vi.advanceTimersByTimeAsync(CHECK_POLL_MS + 100));
      await waitFor(() => expect(row('fresh')).toHaveTextContent('valid'));
      const after = reads();
      await act(() => vi.advanceTimersByTimeAsync(4 * CHECK_POLL_MS));
      expect(reads()).toBe(after);
    } finally {
      vi.useRealTimers();
    }
  });

  it('shows a profile and its problem', async () => {
    const { user } = await openProfiles();
    await user.click(screen.getByRole('button', { name: 'View db' }));
    const dialog = screen.getByRole('dialog', { name: 'OS profile default/db' });
    expect(within(dialog).getByRole('alert')).toHaveTextContent('no such user in users.yaml');
    expect(within(dialog).getByLabelText('The YAML of db')).toHaveTextContent('os: debian-13');
  });

  it('says how to start when there are none', async () => {
    const state = createMockState();
    state.profiles.own = [];
    const { user } = await openProfiles({ state });
    expect(screen.getByText('No profiles of your own yet')).toBeInTheDocument();
    await user.click(within(screen.getByTestId('own-profiles')).getByRole('button', { name: 'New profile' }));
    expect(screen.getByRole('dialog', { name: 'New OS profile' })).toBeInTheDocument();
  });

  it('deletes one after asking', async () => {
    const state = createMockState();
    const { user } = await openProfiles({ state });
    await user.click(screen.getByRole('button', { name: 'Delete web' }));
    const dialog = screen.getByRole('dialog', { name: 'Delete OS profile web?' });
    expect(dialog).toHaveTextContent('No server is touched.');
    expect(mutations(state)).toEqual([]);
    await user.click(within(dialog).getByRole('button', { name: 'Delete profile' }));
    expect(await screen.findByText('OS profile deleted')).toBeInTheDocument();
    expect(mutations(state)).toEqual([{ method: 'DELETE', path: '/api/v1/osprofiles/default/web', body: undefined }]);
    await waitFor(() => expect(screen.queryByRole('row', { name: 'Profile web' })).not.toBeInTheDocument());
  });
});

describe('a list that is behind the change', () => {
  /**
   * The API's list of your own profiles, from a cache that stays behind:
   * from stop on it answers what it had then, until it catches up.
   */
  function laggingList(state: MockState) {
    let old: MockState['profiles']['own'] | null = null;
    return {
      stop: () => {
        old = structuredClone(state.profiles.own);
      },
      catchUp: () => {
        old = null;
      },
      handler: http.get('*/api/v1/osprofiles', () => (old ? HttpResponse.json({ items: old }) : undefined)),
    };
  }

  /** Runs the change against a list that is behind, and lets it catch up after it was read once more. */
  async function changeBehind(change: (user: Awaited<ReturnType<typeof openProfiles>>['user']) => Promise<void>, shown: () => void) {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    try {
      const state = createMockState();
      // Nothing else has the list read again.
      checkMockProfiles(state.profiles);
      const list = laggingList(state);
      const { user } = await openProfiles({ state, overrides: [list.handler] });
      list.stop();
      await change(user);
      // The answer is shown, not the list of before.
      await waitFor(shown);
      await act(() => vi.advanceTimersByTimeAsync(CHECK_POLL_MS - 1000));
      checkMockProfiles(state.profiles);
      list.catchUp();
      await act(() => vi.advanceTimersByTimeAsync(CHECK_POLL_MS + 1000));
      await waitFor(shown);
      return state;
    } finally {
      vi.useRealTimers();
    }
  }

  it('shows a new profile', async () => {
    await changeBehind(
      async (user) => {
        await user.click(screen.getByRole('button', { name: 'New profile' }));
        await waitFor(() => expect(yamlField()).not.toHaveAttribute('readonly'));
        await user.type(screen.getByRole('textbox', { name: /^Name/ }), 'cache');
        await user.click(screen.getByRole('button', { name: 'Create profile' }));
        await screen.findByText('OS profile created');
      },
      () => expect(rowsOf('Your profiles')).toEqual(['arch', 'cache', 'db', 'fresh', 'web', 'edge'].map((n) => `Profile ${n}`)),
    );
    expect(row('cache')).toHaveTextContent('valid');
  });

  it('shows a changed profile', async () => {
    const state = await changeBehind(
      async (user) => {
        await user.click(screen.getByRole('button', { name: 'Edit web' }));
        await user.clear(yamlField());
        await user.type(yamlField(), 'os: archlinux');
        await user.click(screen.getByRole('button', { name: 'Save' }));
        await screen.findByText('OS profile saved');
        expect(row('web')).toHaveTextContent('checking…');
      },
      () => expect(row('web')).toBeInTheDocument(),
    );
    expect(row('web')).toHaveTextContent('archlinux');
    expect(state.profiles.own.find((p) => p.name === 'web')?.yaml).toBe('os: archlinux');
  });

  it('leaves a deleted profile out', async () => {
    await changeBehind(
      async (user) => {
        await user.click(screen.getByRole('button', { name: 'Delete web' }));
        await user.click(screen.getByRole('button', { name: 'Delete profile' }));
        await screen.findByText('OS profile deleted');
      },
      () => expect(rowsOf('Your profiles')).toEqual(['arch', 'db', 'fresh', 'edge'].map((n) => `Profile ${n}`)),
    );
  });

  it('leaves the namespaces out once the only profile of a second one is deleted', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    try {
      const state = oneNamespaceState();
      const web = state.profiles.own.find((p) => p.name === 'web');
      if (web) state.profiles.own = [web, { ...web, namespace: 'lab', name: 'edge' }];
      const { user } = await openProfiles({ state });
      const column = () => screen.queryByRole('columnheader', { name: 'Namespace' });
      expect(column()).toBeInTheDocument();
      await user.click(screen.getByRole('button', { name: 'Delete edge' }));
      await user.click(screen.getByRole('button', { name: 'Delete profile' }));
      await screen.findByText('OS profile deleted');
      await act(() => vi.advanceTimersByTimeAsync(CHECK_POLL_MS + 1000));
      await waitFor(() => expect(column()).not.toBeInTheDocument());
    } finally {
      vi.useRealTimers();
    }
  });
});

describe('what one may do', () => {
  it('lets a viewer look only', async () => {
    await openProfiles({ token: VIEWER_TOKEN });
    expect(screen.queryByRole('button', { name: 'New profile' })).not.toBeInTheDocument();
    expect(within(row('web')).getAllByRole('button').map((b) => b.textContent)).toEqual(['View']);
    expect(within(row('debian-13')).getAllByRole('button').map((b) => b.textContent)).toEqual(['View']);
  });

  it('lets an operator look only: writing profiles needs accounts.write', async () => {
    await openProfiles({ signedInAs: 'otto' });
    expect(within(row('edge')).getAllByRole('button').map((b) => b.textContent)).toEqual(['View']);
    expect(screen.queryByRole('button', { name: 'New profile' })).not.toBeInTheDocument();
  });

  it('is in the top navigation after the accounts, in the namespace shown', async () => {
    await openProfiles({ path: '/profiles?namespace=lab' });
    const links = within(screen.getByRole('navigation', { name: 'Main' })).getAllByRole('link');
    expect(links.map((l) => l.textContent).slice(0, 4)).toEqual(['Hosts', 'Accounts', 'OS profiles', 'Archive']);
    expect(links[2]).toHaveAttribute('href', '/profiles?namespace=lab');
  });
});

describe('a new profile', () => {
  async function openNew(opts: Parameters<typeof renderApp>[0] = {}) {
    const r = await openProfiles(opts);
    await r.user.click(screen.getByRole('button', { name: 'New profile' }));
    await waitFor(() => expect(yamlField()).not.toHaveAttribute('readonly'));
    return r;
  }
  const nameField = () => screen.getByRole('textbox', { name: /^Name/ });

  it('starts from the first profile meshi offers, without its name line and with its comments', async () => {
    const state = createMockState();
    await openNew({ state });
    expect(screen.getByRole('combobox', { name: 'Start from' })).toHaveValue('ubuntu-26.04');
    const published = state.profiles.files['ubuntu-26.04'] ?? '';
    expect(published).toContain('\nname: ubuntu-26.04\n');
    expect(yamlField().value).toBe(published.replace('name: ubuntu-26.04\n', ''));
    expect(yamlField().value).toContain('# - name: ops');
    const help = screen.getByRole('region', { name: 'Help with the fields' });
    expect(within(help).getAllByRole('term').map((t) => t.textContent)).toEqual(['os', 'disks', 'users', 'userdata', 'firewall', 'network']);
    expect(within(help).getByRole('link')).toHaveAttribute('href', 'https://ump.zhurko.de/docs/profiles/');
  });

  it('is created in the namespace chosen, and listed', async () => {
    const state = createMockState();
    const { user } = await openNew({ state });
    await user.selectOptions(screen.getByRole('combobox', { name: 'Start from' }), 'debian-13');
    await waitFor(() => expect(yamlField().value).toContain('os: debian-13'));
    await user.type(nameField(), 'web-2');
    const namespace = within(screen.getByRole('dialog')).getByRole('combobox', { name: /^Namespace/ });
    expect(namespace).toHaveValue('default');
    await user.clear(namespace);
    await user.type(namespace, 'lab');
    const yaml = yamlField().value;
    await user.click(screen.getByRole('button', { name: 'Create profile' }));
    expect(await screen.findByText('OS profile created')).toBeInTheDocument();
    expect(mutations(state)).toEqual([{ method: 'POST', path: '/api/v1/osprofiles', body: { namespace: 'lab', name: 'web-2', yaml } }]);
    expect(await screen.findByRole('row', { name: 'Profile web-2' })).toHaveTextContent('checking…');
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
  });

  it('checks the text without storing it', async () => {
    const state = createMockState();
    const { user } = await openNew({ state });
    await user.type(nameField(), 'web-2');
    await user.click(screen.getByRole('button', { name: 'Check' }));
    expect(await screen.findByTestId('profile-note')).toHaveTextContent('ump takes the profile: ubuntu-26.04 (image), architectures amd64, arm64.');
    expect(mutations(state).map((r) => `${r.method} ${r.path}`)).toEqual(['POST /api/v1/osprofiles?dryRun=true']);
    expect(state.profiles.own.some((p) => p.name === 'web-2')).toBe(false);

    // The answer was for the text as it was.
    await user.type(yamlField(), 'users: [[nobody]');
    expect(screen.queryByTestId('profile-note')).not.toBeInTheDocument();
    await user.clear(yamlField());
    await user.type(yamlField(), 'os: debian-13{Enter}users: [[nobody]');
    await user.click(screen.getByRole('button', { name: 'Check' }));
    expect(await screen.findByTestId('profile-note')).toHaveTextContent('no user nobody in users.yaml (have: ump)');
    expect(screen.getByTestId('profile-note')).toHaveAttribute('role', 'alert');
  });

  it("shows ump's answer at the YAML, and the API's at the name", async () => {
    const { user } = await openNew();
    await user.click(screen.getByRole('button', { name: 'Check' }));
    expect(nameField()).toHaveAccessibleDescription('is required');
    await user.type(nameField(), 'users');
    await user.click(screen.getByRole('button', { name: 'Create profile' }));
    await waitFor(() => expect(nameField()).toHaveAccessibleDescription('"users" cannot name a profile'));

    await user.clear(nameField());
    await user.type(nameField(), 'web');
    await user.click(screen.getByRole('button', { name: 'Create profile' }));
    await waitFor(() => expect(nameField()).toHaveAccessibleDescription('meshiosprofile default/web already exists'));

    await user.type(nameField(), '-2');
    await user.clear(yamlField());
    await user.type(yamlField(), 'colour: red');
    await user.click(screen.getByRole('button', { name: 'Create profile' }));
    await waitFor(() =>
      expect(yamlField()).toHaveAccessibleDescription("line 1: this meshi's ump does not know the field colour; line 2: name: is fine"),
    );
    expect(screen.getByRole('dialog')).toBeInTheDocument();
  });

  it('keeps a changed text when another start is chosen, until one replaces it', async () => {
    const { user } = await openNew();
    await user.type(yamlField(), '# mine');
    await user.selectOptions(screen.getByRole('combobox', { name: 'Start from' }), 'archlinux');
    expect(yamlField().value).toContain('# mine');
    expect(yamlField().value).toContain('os: ubuntu-26.04');
    // back at the one it was changed from, the text is still the changed one
    await user.selectOptions(screen.getByRole('combobox', { name: 'Start from' }), 'ubuntu-26.04');
    expect(yamlField().value).toContain('# mine');
    expect(screen.queryByRole('button', { name: /^Replace it/ })).not.toBeInTheDocument();
    await user.selectOptions(screen.getByRole('combobox', { name: 'Start from' }), 'archlinux');
    expect(yamlField().value).toContain('# mine');
    await user.click(await screen.findByRole('button', { name: 'Replace it with archlinux' }));
    await waitFor(() => expect(yamlField().value).toContain('os: archlinux'));
    expect(yamlField().value).not.toContain('# mine');
    await user.selectOptions(screen.getByRole('combobox', { name: 'Start from' }), 'an empty profile');
    expect(yamlField()).toHaveValue('');
    await user.type(nameField(), 'web-2');
    await user.click(screen.getByRole('button', { name: 'Create profile' }));
    expect(yamlField()).toHaveAccessibleDescription('is required: the profile, as ump writes it');
  });

  it('asks before it throws a changed text away', async () => {
    const { user } = await openNew();
    await user.type(yamlField(), '# mine');
    await user.click(screen.getByRole('button', { name: 'Cancel' }));
    expect(screen.getByText('The text is not saved.')).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Keep editing' }));
    expect(yamlField().value).toContain('# mine');
    await user.click(screen.getByRole('button', { name: 'Close' }));
    await user.click(screen.getByRole('button', { name: 'Discard it' }));
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
  });

  it('starts empty when the storage cannot be read, and says why a file cannot', async () => {
    const state = createMockState();
    delete state.profiles.files['ubuntu-26.04'];
    const { user } = await openNew({ state });
    expect(screen.getByRole('combobox', { name: 'Start from' })).toHaveAccessibleDescription(/could not read ubuntu-26.04: .*connection refused/);
    await user.click(screen.getByRole('button', { name: 'Cancel' }));

    Object.assign(state.profiles.catalogue, { profiles: [], error: 'connection refused', fetchedAt: null });
    await user.click(screen.getByRole('button', { name: 'Reload' }));
    await waitFor(() => expect(screen.queryByRole('table', { name: 'Published profiles' })).not.toBeInTheDocument());
    await user.click(screen.getByRole('button', { name: 'New profile' }));
    await waitFor(() => expect(yamlField()).not.toHaveAttribute('readonly'));
    expect(screen.getByRole('combobox', { name: 'Start from' })).toHaveDisplayValue('an empty profile');
    expect(yamlField()).toHaveValue('');
  });

  it('may be stored while the storage cannot be read', async () => {
    const state = createMockState();
    const unavailable = { status: 'Unknown', reason: 'StorageUnavailable', message: 'connection refused' };
    const { user } = await openNew({
      state,
      overrides: [
        http.post('*/api/v1/osprofiles', ({ request }) =>
          new URL(request.url).searchParams.has('dryRun') ? HttpResponse.json({ ...state.profiles.own[0], valid: unavailable }) : undefined,
        ),
      ],
    });
    await user.type(nameField(), 'web-2');
    await user.click(screen.getByRole('button', { name: 'Check' }));
    const note = await screen.findByTestId('profile-note');
    expect(note).toHaveTextContent('connection refused');
    expect(note).toHaveTextContent('You may store the profile: meshi checks it again every minute.');
    expect(screen.getByRole('button', { name: 'Create profile' })).toBeEnabled();
  });
});

describe('editing a profile', () => {
  it('replaces its YAML, and shows a refusal at it', async () => {
    const state = createMockState();
    const { user } = await openProfiles({ state });
    await user.click(screen.getByRole('button', { name: 'Edit web' }));
    const dialog = screen.getByRole('dialog', { name: 'Edit OS profile web' });
    expect(dialog).toHaveTextContent('In namespace default.');
    expect(within(dialog).queryByLabelText(/^Name/)).not.toBeInTheDocument();
    const before = yamlField().value;
    await user.type(yamlField(), 'colour: red');
    await user.click(screen.getByRole('button', { name: 'Check' }));
    await waitFor(() => expect(yamlField()).toHaveAccessibleDescription(/does not know the field colour/));
    await user.clear(yamlField());
    await user.type(yamlField(), 'os: archlinux');
    await user.click(screen.getByRole('button', { name: 'Save' }));
    expect(await screen.findByText('OS profile saved')).toBeInTheDocument();
    expect(mutations(state)).toEqual([
      { method: 'PATCH', path: '/api/v1/osprofiles/default/web?dryRun=true', body: { yaml: `${before}colour: red` } },
      { method: 'PATCH', path: '/api/v1/osprofiles/default/web', body: { yaml: 'os: archlinux' } },
    ]);
    await waitFor(() => expect(row('web')).toHaveTextContent('checking…'));
  });

  it('says what else went wrong above the form', async () => {
    const state = createMockState();
    const { user } = await openProfiles({ state });
    await user.click(screen.getByRole('button', { name: 'Edit web' }));
    state.profiles.own = state.profiles.own.filter((p) => p.name !== 'web');
    await user.click(screen.getByRole('button', { name: 'Save' }));
    expect(await screen.findByTestId('profile-note')).toHaveTextContent('not found');
  });

  it('says above the form that the profile keeps changing: there is no name to say it at', async () => {
    const conflict = 'meshiosprofile default/web keeps changing; try again';
    const { user } = await openProfiles({
      overrides: [http.patch('*/api/v1/osprofiles/default/web', () => HttpResponse.json({ error: { code: 'conflict', message: conflict } }, { status: 409 }))],
    });
    await user.click(screen.getByRole('button', { name: 'Edit web' }));
    for (const button of ['Save', 'Check']) {
      await user.type(yamlField(), '#');
      expect(screen.queryByTestId('profile-note')).not.toBeInTheDocument();
      await user.click(screen.getByRole('button', { name: button }));
      expect(await screen.findByTestId('profile-note')).toHaveTextContent(conflict);
    }
    expect(screen.getByRole('dialog', { name: 'Edit OS profile web' })).toBeInTheDocument();
  });
});
