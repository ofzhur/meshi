// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { screen, waitFor, within } from '@testing-library/react';
import { describe, expect, it } from 'vitest';
import { checkPTRName, firstAddress, groupPTRs, isCloudDefaultPTR } from '../../lib/rdns';
import { ONE_STEP } from '../../test/fixtures';
import { createMockState, mutations, takeUpOperation, VIEWER_TOKEN } from '../../test/mockApi';
import { renderApp } from '../../test/render';

// worker-07: Robot, rdns, worker-07.example.com on its IPv4, prefix 2001:db8:10:7::/64.
const ROBOT = '/hosts/default/robot-main-2345678';
// db-01: Robot, an account without the rdns capability.
const NO_RDNS = '/hosts/default/robot-main-2345679';
// api-1: Cloud, rdns, entries on its IPv4 and on 2001:db8:20::1.
const CLOUD = '/hosts/default/cloud-main-41000001';
// legacy-01: archived, IPv4 192.0.2.40, no entries.
const ARCHIVED = '/hosts/default/robot-main-2345601';

const TITLES: Record<string, string> = { [ROBOT]: 'worker-07', [NO_RDNS]: 'db-01', [CLOUD]: 'api-1', [ARCHIVED]: 'legacy-01' };

async function openHost(path: string, opts: Parameters<typeof renderApp>[0] = {}) {
  const r = renderApp({ path, ...opts });
  await screen.findByRole('heading', { level: 1, name: TITLES[path] });
  return r;
}

const panel = () => screen.getByTestId('overview-panel');
/** The host of a page's path in a mock state. */
const hostIn = (state: ReturnType<typeof createMockState>, path: string) => {
  const h = state.hosts.find((x) => `/hosts/${x.namespace}/${x.name}` === path);
  if (!h) throw new Error(`no host ${path}`);
  return h;
};
const ptr = (address: string) => {
  const line = within(panel())
    .getAllByTestId('ptr')
    .find((e) => e.getAttribute('data-address') === address);
  if (!line) throw new Error(`no PTR line for ${address}`);
  return line;
};

describe('reverse DNS in the Server panel', () => {
  it('shows the name next to each address', async () => {
    await openHost(CLOUD);
    expect(ptr('198.51.100.10')).toHaveTextContent('PTR api-1.example.com');
    expect(ptr('2001:db8:20::1')).toHaveTextContent('PTR api-1.example.com');
    expect(panel()).toHaveTextContent('2001:db8:20::1');
  });

  it('lets an admin edit them', async () => {
    await openHost(ROBOT);
    expect(within(ptr('192.0.2.17')).getByRole('button', { name: 'Edit the reverse DNS of 192.0.2.17' })).toBeInTheDocument();
    expect(within(panel()).getByRole('button', { name: 'Add a reverse DNS entry' })).toBeInTheDocument();
  });

  it('shows a viewer the names only', async () => {
    await openHost(ROBOT, { token: VIEWER_TOKEN });
    expect(ptr('192.0.2.17')).toHaveTextContent('worker-07.example.com');
    expect(within(panel()).queryByRole('button', { name: /reverse DNS/ })).not.toBeInTheDocument();
  });

  it('shows an operator of another namespace the names only', async () => {
    await openHost(ROBOT, { signedInAs: 'otto' });
    expect(ptr('192.0.2.17')).toHaveTextContent('worker-07.example.com');
    expect(within(panel()).queryByRole('button', { name: /reverse DNS/ })).not.toBeInTheDocument();
  });

  it('says the entries were not read yet where meshi has none, not that there is none', async () => {
    // A host not refreshed since the upgrade that brought reverse DNS.
    const state = createMockState();
    hostIn(state, CLOUD).reverseDNS = [];
    await openHost(CLOUD, { state });
    expect(ptr('198.51.100.10')).toHaveTextContent('PTR not read yet: refresh the host');
    expect(panel()).not.toHaveTextContent('PTR none');
    expect(within(ptr('198.51.100.10')).getByRole('button', { name: 'Edit the reverse DNS of 198.51.100.10' })).toBeEnabled();
  });

  it('shows none for an address whose entries were read and have no name', async () => {
    const state = createMockState();
    hostIn(state, ROBOT).reverseDNS = [{ address: '192.0.2.17', name: '' }];
    await openHost(ROBOT, { state });
    expect(ptr('192.0.2.17')).toHaveTextContent('PTR none');
  });

  it('turns the reverse DNS buttons off while an operation runs', async () => {
    const { user } = await openHost(ROBOT);
    const edit = within(ptr('192.0.2.17')).getByRole('button', { name: 'Edit the reverse DNS of 192.0.2.17' });
    const add = within(panel()).getByRole('button', { name: 'Add a reverse DNS entry' });
    expect(edit).toBeEnabled();
    await user.click(screen.getByRole('button', { name: 'Refresh' }));
    await screen.findByText('Refresh requested');
    await waitFor(() => expect(edit).toBeDisabled());
    expect(edit).toHaveAttribute('title', 'An operation is running on this host');
    expect(add).toBeDisabled();
    expect(add).toHaveAttribute('title', 'An operation is running on this host');
  });

  it('asks no refresh of an archived host, which cannot be refreshed', async () => {
    const state = createMockState();
    const legacy = hostIn(state, ARCHIVED);
    legacy.accountCapabilities = [...legacy.accountCapabilities, 'rdns'];
    legacy.reverseDNS = [];
    const { unmount } = await openHost(ARCHIVED, { state });
    expect(within(panel()).queryAllByTestId('ptr')).toHaveLength(0);
    expect(panel()).not.toHaveTextContent('not read yet');
    unmount();

    // The entries read before it was archived still show, names only.
    legacy.reverseDNS = [{ address: '192.0.2.40', name: 'legacy-01.example.com' }];
    await openHost(ARCHIVED, { state });
    expect(ptr('192.0.2.40')).toHaveTextContent('PTR legacy-01.example.com');
    expect(within(panel()).queryByRole('button', { name: /reverse DNS/ })).not.toBeInTheDocument();
  });

  it('shows nothing of reverse DNS where the provider keeps none', async () => {
    await openHost(NO_RDNS);
    expect(within(panel()).queryAllByTestId('ptr')).toHaveLength(0);
    expect(within(panel()).queryByRole('button', { name: /reverse DNS/ })).not.toBeInTheDocument();
  });
});

describe('the reverse DNS dialog', () => {
  it('sets the name of the IPv4 address, without the trailing dot', async () => {
    const state = createMockState();
    const { user, queryClient } = await openHost(ROBOT, { state });
    await user.click(screen.getByRole('button', { name: 'Edit the reverse DNS of 192.0.2.17' }));
    const dialog = screen.getByRole('dialog', { name: 'Reverse DNS of 192.0.2.17' });
    const name = within(dialog).getByLabelText('Name');
    expect(name).toHaveValue('worker-07.example.com');
    await user.clear(name);
    await user.type(name, 'mail.example.com.');
    await user.click(within(dialog).getByRole('button', { name: 'Save' }));
    expect(await screen.findByText('Reverse DNS change requested')).toBeInTheDocument();
    expect(mutations(state)).toEqual([
      {
        method: 'POST',
        path: '/api/v1/hosts/default/robot-main-2345678/actions',
        body: { action: 'set-rdns', params: { ip: '192.0.2.17', name: 'mail.example.com' } },
      },
    ]);
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
    await waitFor(() => expect(screen.getByTestId('operation-state')).toHaveTextContent('Set reverse DNS: Pending'));

    // The host controller sets it and reads the entries again.
    takeUpOperation(state, 'default', 'robot-main-2345678', 'Succeeded');
    await queryClient.invalidateQueries({ queryKey: ['host'] });
    await waitFor(() => expect(ptr('192.0.2.17')).toHaveTextContent('mail.example.com'));
  });

  it('removes an entry', async () => {
    const state = createMockState();
    const { user, queryClient } = await openHost(CLOUD, { state });
    await user.click(screen.getByRole('button', { name: 'Edit the reverse DNS of 2001:db8:20::1' }));
    const dialog = screen.getByRole('dialog', { name: 'Reverse DNS of 2001:db8:20::1' });
    // An IPv6 entry is gone once removed: no default name comes back.
    expect(within(dialog).getByRole('button', { name: 'Remove the entry' })).not.toHaveAttribute('title');
    expect(dialog).not.toHaveTextContent('default name');
    await user.click(within(dialog).getByRole('button', { name: 'Remove the entry' }));
    expect(await screen.findByText('Reverse DNS removal requested')).toBeInTheDocument();
    expect(mutations(state)[0]?.body).toEqual({ action: 'set-rdns', params: { ip: '2001:db8:20::1', name: '' } });
    takeUpOperation(state, 'default', 'cloud-main-41000001', 'Succeeded');
    await queryClient.invalidateQueries({ queryKey: ['host'] });
    await waitFor(() => expect(within(panel()).getAllByTestId('ptr').map((e) => e.getAttribute('data-address'))).toEqual(['198.51.100.10']));
  });

  it("gives a Cloud IPv4 address the ISP's default name back", async () => {
    const state = createMockState();
    const { user, queryClient } = await openHost(CLOUD, { state });
    await user.click(screen.getByRole('button', { name: 'Edit the reverse DNS of 198.51.100.10' }));
    const dialog = screen.getByRole('dialog');
    expect(dialog).toHaveTextContent("gives it Hetzner Cloud's default name again");
    expect(within(dialog).getByRole('button', { name: 'Remove the entry' })).toHaveAttribute(
      'title',
      'Hetzner Cloud then gives the address its default name',
    );
    await user.click(within(dialog).getByRole('button', { name: 'Remove the entry' }));
    await screen.findByText('Reverse DNS removal requested');
    takeUpOperation(state, 'default', 'cloud-main-41000001', 'Succeeded');
    await queryClient.invalidateQueries({ queryKey: ['host'] });
    await waitFor(() => expect(ptr('198.51.100.10')).toHaveTextContent('static.10.100.51.198.clients.your-server.de'));

    // The default name has no entry of its own to remove.
    await user.click(screen.getByRole('button', { name: 'Edit the reverse DNS of 198.51.100.10' }));
    const again = screen.getByRole('dialog', { name: 'Reverse DNS of 198.51.100.10' });
    expect(within(again).queryByRole('button', { name: 'Remove the entry' })).not.toBeInTheDocument();
    expect(again).toHaveTextContent("This is Hetzner Cloud's default name for the address");
    expect(within(again).getByLabelText('Name')).toHaveValue('static.10.100.51.198.clients.your-server.de');
  });

  it('adds an entry for an address of the IPv6 prefix', async () => {
    const state = createMockState();
    const { user } = await openHost(ROBOT, { state });
    await user.click(screen.getByRole('button', { name: 'Add a reverse DNS entry' }));
    const dialog = screen.getByRole('dialog', { name: 'A reverse DNS entry in 2001:db8:10:7::/64' });
    const address = within(dialog).getByLabelText('Address');
    expect(address).toHaveValue('2001:db8:10:7::1');
    // No entry yet: nothing to remove.
    expect(within(dialog).queryByRole('button', { name: 'Remove the entry' })).not.toBeInTheDocument();
    await user.clear(address);
    await user.type(address, '2001:db8:10:7::25');
    await user.type(within(dialog).getByLabelText('Name'), 'smtp.example.com');
    await user.click(within(dialog).getByRole('button', { name: 'Save' }));
    await screen.findByText('Reverse DNS change requested');
    expect(mutations(state)[0]?.body).toEqual({ action: 'set-rdns', params: { ip: '2001:db8:10:7::25', name: 'smtp.example.com' } });
  });

  it('says what is wrong with a name and sends nothing', async () => {
    const state = createMockState();
    const { user } = await openHost(ROBOT, { state });
    await user.click(screen.getByRole('button', { name: 'Edit the reverse DNS of 192.0.2.17' }));
    const dialog = screen.getByRole('dialog');
    const name = within(dialog).getByLabelText('Name');
    await user.clear(name);
    await user.type(name, 'mail');
    await user.click(within(dialog).getByRole('button', { name: 'Save' }));
    await waitFor(() => expect(name).toHaveAccessibleDescription('A fully qualified host name, such as host.example.com'));
    await user.clear(name);
    await user.click(within(dialog).getByRole('button', { name: 'Save' }));
    await waitFor(() => expect(name).toHaveAccessibleDescription('Enter a host name, or remove the entry'));
    expect(mutations(state)).toHaveLength(0);
  });

  it('closes without a request when the name did not change', async () => {
    const state = createMockState();
    const { user } = await openHost(ROBOT, { state });
    await user.click(screen.getByRole('button', { name: 'Edit the reverse DNS of 192.0.2.17' }));
    const name = within(screen.getByRole('dialog')).getByLabelText('Name');
    await user.clear(name);
    await user.type(name, 'Worker-07.example.com.');
    await user.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Save' }));
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
    expect(mutations(state)).toHaveLength(0);
  });

  it("shows the API's refusal of an address at its field", async () => {
    const state = createMockState();
    const { user } = await openHost(ROBOT, { state });
    await user.click(screen.getByRole('button', { name: 'Add a reverse DNS entry' }));
    const dialog = screen.getByRole('dialog');
    const address = within(dialog).getByLabelText('Address');
    await user.clear(address);
    await user.type(address, '2001:db8:99::1');
    await user.type(within(dialog).getByLabelText('Name'), 'smtp.example.com');
    await user.click(within(dialog).getByRole('button', { name: 'Save' }));
    await waitFor(() => expect(address).toHaveAccessibleDescription(/2001:db8:99::1 is not one of the public addresses/));
    expect(within(dialog).getByText('The entry was not accepted; see the fields below.')).toBeInTheDocument();
    expect(screen.getByRole('dialog')).toBeInTheDocument();
  });

  it("shows the API's refusal of the dialog's own address in the dialog", async () => {
    // An entry of another address of the host, which is gone from it by
    // the time Save is clicked.
    const state = createMockState();
    const host = hostIn(state, ROBOT);
    host.reverseDNS = [...host.reverseDNS, { address: '203.0.113.21', name: 'extra.example.com' }];
    const { user } = await openHost(ROBOT, { state });
    await user.click(screen.getByRole('button', { name: 'Edit the reverse DNS of 203.0.113.21' }));
    const dialog = screen.getByRole('dialog', { name: 'Reverse DNS of 203.0.113.21' });
    host.reverseDNS = host.reverseDNS.filter((e) => e.address !== '203.0.113.21');
    const name = within(dialog).getByLabelText('Name');
    await user.clear(name);
    await user.type(name, 'mail.example.com');
    await user.click(within(dialog).getByRole('button', { name: 'Save' }));
    const alert = await within(dialog).findByRole('alert');
    expect(alert).toHaveTextContent('203.0.113.21 is not one of the public addresses');
    expect(alert).not.toHaveTextContent('see the fields below');
    expect(name).not.toHaveAccessibleDescription(/public addresses/);
    expect(mutations(state)).toHaveLength(1);
  });

  it('shows a refusal that is no field problem in the dialog', async () => {
    const state = createMockState();
    const { user } = await openHost(ROBOT, { state });
    await user.click(screen.getByRole('button', { name: 'Edit the reverse DNS of 192.0.2.17' }));
    const dialog = screen.getByRole('dialog');
    // Meanwhile another request was made (by someone else, or with
    // kubectl): the API refuses with a conflict.
    state.operationRequests['default/robot-main-2345678'] = {
      ...ONE_STEP,
      id: 'op-elsewhere',
      action: 'refresh',
      state: 'Pending',
      message: '',
      requestedBy: 'token:admin',
      requestedAt: new Date().toISOString(),
      startedAt: null,
      finishedAt: null,
    };
    const name = within(dialog).getByLabelText('Name');
    await user.clear(name);
    await user.type(name, 'mail.example.com');
    await user.click(within(dialog).getByRole('button', { name: 'Save' }));
    expect(await within(dialog).findByRole('alert')).toHaveTextContent('that is not done yet');
  });
});

describe('reverse DNS helpers', () => {
  it('checks names as the API does', () => {
    expect(checkPTRName('mail.example.com.')).toEqual({ name: 'mail.example.com' });
    expect(checkPTRName(' Mail.Example.com ')).toEqual({ name: 'Mail.Example.com' });
    for (const bad of ['', '.', 'mail', 'a..example.com', '-a.example.com', 'a_b.example.com', 'host.192', `${'a'.repeat(64)}.example.com`, `${'a.'.repeat(127)}com`]) {
      expect(checkPTRName(bad), bad).toHaveProperty('problem');
    }
  });

  it('groups the entries by address', () => {
    const g = groupPTRs({
      ipv4: '192.0.2.21',
      reverseDNS: [
        { address: '192.0.2.21', name: 'db.example.com' },
        { address: '203.0.113.21', name: 'db-extra.example.com' },
        { address: '2001:db8:10:3::1', name: 'db.example.com' },
      ],
    });
    expect(g.ipv4?.name).toBe('db.example.com');
    expect(g.ipv6.map((e) => e.address)).toEqual(['2001:db8:10:3::1']);
    expect(g.other.map((e) => e.address)).toEqual(['203.0.113.21']);
    expect(firstAddress('2001:db8:10:7::/64')).toBe('2001:db8:10:7::1');
    expect(firstAddress('')).toBe('');
  });

  it("knows Hetzner Cloud's default name of an IPv4 address", () => {
    expect(isCloudDefaultPTR('198.51.100.10', 'static.10.100.51.198.clients.your-server.de')).toBe(true);
    expect(isCloudDefaultPTR('198.51.100.10', 'Static.10.100.51.198.clients.your-server.de.')).toBe(true);
    expect(isCloudDefaultPTR('198.51.100.10', 'static.198.51.100.10.clients.your-server.de')).toBe(false);
    expect(isCloudDefaultPTR('198.51.100.10', 'api-1.example.com')).toBe(false);
    expect(isCloudDefaultPTR('2001:db8:20::1', 'static.10.100.51.198.clients.your-server.de')).toBe(false);
  });
});
