// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { act, screen, waitFor, within } from '@testing-library/react';
import { delay, http, HttpResponse } from 'msw';
import { describe, expect, it } from 'vitest';
import { applyHostEvent } from '../../api/live';
import { toHost } from '../../api/queries';
import type { PermissionMap, Session } from '../../api/types';
import { acquisitionSetting, ONE_STEP, rescue } from '../../test/fixtures';
import { createMockState, mutations, oneNamespaceState, VIEWER_TOKEN, type MockState } from '../../test/mockApi';
import { TOTP_CODE } from '../../test/mockAuth';
import { cameNew, takesNewSince } from '../../test/mockNewServers';
import { renderApp } from '../../test/render';

/** The host link of a row: its text is the title, its data attributes say which host it is. */
function hostLink(r: HTMLElement): HTMLElement | undefined {
  return within(r)
    .getAllByRole('link')
    .find((l) => l.dataset.hostName !== undefined);
}

/** The object names of the table's rows, in order. */
function rowNames(): string[] {
  return screen.getAllByTestId('host-row').map((r) => hostLink(r)?.dataset.hostName ?? '');
}

/** The titles of the table's rows, in order: what their links say. */
function rowTitles(): string[] {
  return screen.getAllByTestId('host-row').map((r) => hostLink(r)?.textContent ?? '');
}

async function waitForRows(n: number) {
  await waitFor(() => expect(screen.getAllByTestId('host-row')).toHaveLength(n));
}

/** Gives the mock API n Robot hosts, and the table 25 rows a page. */
function manyHosts(state: MockState, n: number) {
  const proto = state.hosts.find((h) => h.name === 'robot-main-2345678');
  if (!proto) throw new Error('no robot-main-2345678 in the fixtures');
  state.hosts = Array.from({ length: n }, (_, i) => {
    const id = String(3000000 + i);
    return { ...structuredClone(proto), name: `robot-main-${id}`, serverID: id, serverName: `host-${id}` };
  });
  window.localStorage.setItem('meshi.hosts.pageSize', '25');
}

const range = () => screen.getByTestId('pagination-range');

describe('hosts page', () => {
  it('lists the hosts of both Hetzner accounts with their hardware and the summary', async () => {
    renderApp();
    await waitForRows(5);
    // By namespace, then by the server's name.
    expect(rowTitles()).toEqual(['api-1', 'db-01', 'edge-1', 'worker-07', 'old-box']);
    expect(rowNames()).toEqual([
      'cloud-main-41000001',
      'robot-main-2345679',
      'cloud-main-41000002',
      'robot-main-2345678',
      'robot-lab-777001',
    ]);

    const robot = screen.getAllByTestId('host-row')[3] as HTMLElement;
    const link = within(robot).getByRole('link', { name: 'worker-07' });
    expect(link).toHaveAttribute('href', '/hosts/default/robot-main-2345678');
    expect(link).toHaveAttribute('data-host-namespace', 'default');
    expect(link).toHaveAttribute('data-host-name', 'robot-main-2345678');
    // The object's name under the title, with the server ID.
    expect(within(robot).getByTestId('host-object-name')).toHaveTextContent('robot-main-2345678');
    expect(within(robot).getByText('#2345678')).toBeInTheDocument();
    expect(within(robot).getByText('Hetzner Robot')).toBeInTheDocument();
    expect(within(robot).getByTestId('provider-mark')).toHaveTextContent('H');
    expect(within(robot).getByText('192.0.2.17')).toBeInTheDocument();
    expect(within(robot).getByText('AMD Ryzen 5 3600')).toBeInTheDocument();
    expect(within(robot).getByText('6 cores')).toBeInTheDocument();
    expect(within(robot).getByText('64 GiB')).toBeInTheDocument();
    expect(within(robot).getByText('2 × 512 GB NVMe')).toBeInTheDocument();
    expect(within(robot).getByText('€39.00/mo')).toBeInTheDocument();
    // A price set by hand is marked; Robot states none.
    expect(within(robot).getByTestId('price-cell')).toHaveTextContent('€39.00/mo (yours)');
    expect(within(robot).getByTestId('price-cell')).toHaveAttribute('title', 'Set by hand; Hetzner Robot states no price');
    expect(within(robot).getByTestId('phase-badge')).toHaveTextContent('Available');
    // Named like the checkbox, so that hosts of one title stay apart.
    expect(within(robot).getByRole('button', { name: 'Copy IPv4 address of worker-07 (robot-main-2345678)' })).toBeInTheDocument();

    const cloud = screen.getAllByTestId('host-row')[0] as HTMLElement;
    expect(within(cloud).getByText('Hetzner Cloud')).toBeInTheDocument();
    expect(within(cloud).getByText('4 vCPU (shared)')).toBeInTheDocument();
    expect(within(cloud).getByText('€0.0238/h')).toBeInTheDocument();
    expect(within(cloud).getByTestId('price-cell')).not.toHaveTextContent('yours');

    // IPv6 is hidden by default.
    expect(screen.queryByRole('columnheader', { name: /IPv6/ })).not.toBeInTheDocument();

    expect(await screen.findByTestId('hosts-total')).toHaveTextContent('5');
    const phases = screen.getByRole('group', { name: 'Filter by phase' });
    expect(within(phases).getByRole('button', { name: /Available 2/ })).toBeInTheDocument();
    expect(within(phases).getByRole('button', { name: /Missing 1/ })).toBeInTheDocument();
    // 39 + 104.30 + 0.0238*730 + 4.60 (edge-1's own price, over the
    // ISP's 0.0063/h) = 165.27; the Missing old-box does not count.
    expect(screen.getByTestId('monthly-cost')).toHaveTextContent('€165.27');
    expect(screen.queryByTestId('unpriced')).not.toBeInTheDocument();
  });

  it('counts the hosts without a price beside the cost, not the missing ones', async () => {
    const state = createMockState();
    for (const h of state.hosts) if (h.name === 'robot-main-2345678' || h.name === 'robot-main-2345679') h.price = null;
    renderApp({ state });
    await waitForRows(5);
    expect(await screen.findByTestId('unpriced')).toHaveTextContent('2 hosts without a price');
    // 0.0238*730 + 4.60
    expect(screen.getByTestId('monthly-cost')).toHaveTextContent('€21.97');
    expect(within(row('robot-main-2345678')).getByTestId('price-cell')).toHaveTextContent('—');
  });

  it('leaves the archived hosts out, links to them and counts those the ISP still lists', async () => {
    renderApp();
    await waitForRows(5);
    expect(rowNames()).not.toContain('robot-main-2345601');
    const link = await screen.findByTestId('archived-link');
    expect(link).toHaveTextContent('1 archived');
    expect(link).toHaveAttribute('href', '/archive');
    // legacy-01's €49 counts nowhere.
    expect(screen.getByTestId('monthly-cost')).toHaveTextContent('€165.27');
    expect(screen.getByTestId('archived-listed')).toHaveTextContent('Not counted: 1 archived host the ISP still lists');
  });

  it('counts no archived host as still listed once its account is gone', async () => {
    const state = createMockState();
    state.accounts = state.accounts.filter((a) => a.name !== 'robot-main');
    state.hosts = state.hosts.filter((h) => h.account !== 'robot-main' || h.archive);
    renderApp({ state });
    expect(await screen.findByTestId('archived-link')).toHaveTextContent('1 archived');
    expect(screen.queryByTestId('archived-listed')).not.toBeInTheDocument();
  });

  it('says nothing of the archive when nothing is archived', async () => {
    const state = createMockState();
    state.hosts = state.hosts.filter((h) => !h.archive);
    renderApp({ state });
    await waitForRows(5);
    await screen.findByTestId('monthly-cost');
    expect(screen.queryByTestId('archived-link')).not.toBeInTheDocument();
    expect(screen.queryByTestId('archived-listed')).not.toBeInTheDocument();
  });

  it("titles a host whose server's name is empty with the object's name, once", async () => {
    const state = createMockState();
    const lab = state.hosts.find((h) => h.name === 'robot-lab-777001');
    if (!lab) throw new Error('no robot-lab-777001 in the fixtures');
    lab.serverName = '';
    renderApp({ state });
    await waitForRows(5);
    expect(rowTitles()).toEqual(['api-1', 'db-01', 'edge-1', 'worker-07', 'robot-lab-777001']);
    expect(within(row('robot-lab-777001')).queryByTestId('host-object-name')).not.toBeInTheDocument();
    expect(within(row('robot-lab-777001')).getByText('#777001')).toBeInTheDocument();
    expect(within(row('robot-lab-777001')).getByRole('button', { name: 'Copy IPv4 address of robot-lab-777001' })).toBeInTheDocument();
  });

  it("finds a host by its object name as well as by its server's name", async () => {
    const { user } = renderApp();
    await waitForRows(5);
    await user.type(screen.getByRole('searchbox', { name: 'Search hosts' }), 'robot-main-2345679');
    await waitFor(() => expect(rowTitles()).toEqual(['db-01']));
  });

  it('sorts by the title, ignoring case, then by the object name', async () => {
    const state = createMockState();
    const proto = state.hosts.find((h) => h.name === 'cloud-main-41000002');
    if (!proto) throw new Error('no cloud-main-41000002 in the fixtures');
    // Another account with a server of the same name, and one in capitals.
    state.hosts.push(
      { ...structuredClone(proto), account: 'cloud-b', name: 'cloud-b-41000002' },
      { ...structuredClone(proto), account: 'cloud-b', name: 'cloud-b-41000009', serverID: '41000009', serverName: 'Cache-1' },
    );
    const { user, router } = renderApp({ state });
    await waitForRows(7);
    expect(rowTitles()).toEqual(['api-1', 'Cache-1', 'db-01', 'edge-1', 'edge-1', 'worker-07', 'old-box']);
    expect(rowNames().slice(3, 5)).toEqual(['cloud-b-41000002', 'cloud-main-41000002']);
    // Two rows of one title tell their hosts apart.
    expect(screen.getByRole('checkbox', { name: 'Select edge-1 (cloud-b-41000002)' })).toBeInTheDocument();
    expect(screen.getByRole('checkbox', { name: 'Select edge-1 (cloud-main-41000002)' })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Copy IPv4 address of edge-1 (cloud-b-41000002)' })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Copy IPv4 address of edge-1 (cloud-main-41000002)' })).toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: /^Host/ }));
    expect(router.state.location.search).toContain('sort=name');
    expect(rowTitles()).toEqual(['api-1', 'Cache-1', 'db-01', 'edge-1', 'edge-1', 'old-box', 'worker-07']);
    expect(rowNames().slice(3, 5)).toEqual(['cloud-b-41000002', 'cloud-main-41000002']);
    await user.click(screen.getByRole('button', { name: /^Host/ }));
    expect(rowTitles()).toEqual(['worker-07', 'old-box', 'edge-1', 'edge-1', 'db-01', 'Cache-1', 'api-1']);
    expect(rowNames().slice(2, 4)).toEqual(['cloud-main-41000002', 'cloud-b-41000002']);
  });

  it('searches as the user types and puts the search in the URL', async () => {
    const { user, router, state } = renderApp();
    await waitForRows(5);
    await user.type(screen.getByRole('searchbox', { name: 'Search hosts' }), 'worker');
    // The first letters are searched too when typing them takes longer, and may find the same host.
    await waitFor(() => expect(router.state.location.search).toContain('q=worker'));
    await waitFor(() => expect(state.requests.some((r) => r.path === '/api/v1/hosts?q=worker')).toBe(true));
    await waitFor(() => expect(rowNames()).toEqual(['robot-main-2345678']));
    expect(screen.getByRole('list', { name: 'Active filters' })).toHaveTextContent('worker');
  });

  it('focuses the search with /', async () => {
    const { user } = renderApp();
    await waitForRows(5);
    await user.keyboard('/');
    expect(screen.getByRole('searchbox', { name: 'Search hosts' })).toHaveFocus();
  });

  it('filters by phase, shows the filter as a chip and removes it again', async () => {
    const { user, router } = renderApp();
    await waitForRows(5);
    await user.selectOptions(screen.getByRole('combobox', { name: 'Phase' }), 'Maintenance');
    await waitFor(() => expect(rowNames()).toEqual(['robot-main-2345679']));
    expect(router.state.location.search).toContain('phase=Maintenance');
    await user.click(screen.getByRole('button', { name: 'Remove filter Phase Maintenance' }));
    await waitForRows(5);
  });

  it('takes its filters from the URL and offers to clear them when nothing matches', async () => {
    const { user } = renderApp({ path: '/?phase=Missing&namespace=lab' });
    await waitFor(() => expect(rowNames()).toEqual(['robot-lab-777001']));
    expect(screen.getByRole('combobox', { name: 'Namespace' })).toHaveValue('lab');

    await user.selectOptions(screen.getByRole('combobox', { name: 'Power' }), 'on');
    expect(await screen.findByText('No hosts match these filters')).toBeInTheDocument();
    await user.click(screen.getAllByRole('button', { name: 'Clear filters' })[0] as HTMLElement);
    await waitFor(() => expect(rowNames()).toEqual(['robot-lab-777001']));
  });

  it('filters by a summary phase button', async () => {
    const { user } = renderApp();
    await waitForRows(5);
    const phases = await screen.findByRole('group', { name: 'Filter by phase' });
    await user.click(within(phases).getByRole('button', { name: /Pending 1/ }));
    await waitFor(() => expect(rowNames()).toEqual(['cloud-main-41000002']));
    expect(within(phases).getByRole('button', { name: /Pending 1/ })).toHaveAttribute('aria-pressed', 'true');
  });

  it('sorts by a column (numbers largest first), unknown values last, and keeps the order in the URL', async () => {
    const { user, router } = renderApp();
    await waitForRows(5);
    await user.click(screen.getByRole('button', { name: /Memory/ }));
    expect(rowNames()).toEqual([
      'robot-main-2345679',
      'robot-main-2345678',
      'cloud-main-41000001',
      'cloud-main-41000002',
      'robot-lab-777001',
    ]);
    expect(screen.getByRole('columnheader', { name: /Memory/ })).toHaveAttribute('aria-sort', 'descending');
    expect(router.state.location.search).toContain('sort=-memory');
    await user.click(screen.getByRole('button', { name: /Memory/ }));
    expect(rowNames()).toEqual([
      'cloud-main-41000001',
      'robot-main-2345678',
      'robot-main-2345679',
      'cloud-main-41000002',
      'robot-lab-777001',
    ]);
    expect(router.state.location.search).toContain('sort=memory');
    // Text columns start ascending.
    await user.click(screen.getByRole('button', { name: /Location/ }));
    expect(rowNames()[0]).toBe('robot-lab-777001');
    expect(screen.getByRole('columnheader', { name: /Location/ })).toHaveAttribute('aria-sort', 'ascending');
  });

  it('sorts by the provider as it reads, keeping the column in the URL', async () => {
    const state = createMockState();
    // An account type the UI does not know reads as itself, and sorts so.
    const lab = state.hosts.find((h) => h.name === 'robot-lab-777001');
    if (!lab) throw new Error('no robot-lab-777001 in the fixtures');
    lab.provider = 'acme-metal';
    const { user, router } = renderApp({ state });
    await waitForRows(5);
    await user.click(screen.getByRole('button', { name: /Provider/ }));
    expect(screen.getByRole('columnheader', { name: /Provider/ })).toHaveAttribute('aria-sort', 'ascending');
    expect(router.state.location.search).toContain('sort=provider');
    // Hosts of one provider stay in the list's order.
    expect(rowNames()).toEqual([
      'robot-lab-777001',
      'cloud-main-41000001',
      'cloud-main-41000002',
      'robot-main-2345679',
      'robot-main-2345678',
    ]);
    const first = screen.getAllByTestId('host-row')[0] as HTMLElement;
    expect(within(first).getByTestId('provider-label')).toHaveTextContent('acme-metal');
    await user.click(screen.getByRole('button', { name: /Provider/ }));
    expect(rowNames().slice(0, 2)).toEqual(['robot-main-2345679', 'robot-main-2345678']);
    expect(router.state.location.search).toContain('sort=-provider');
  });

  it('offers the providers by name and keeps their account types in the URL', async () => {
    const { user, router } = renderApp();
    await waitForRows(5);
    const select = screen.getByRole('combobox', { name: 'Provider' });
    // From the server's provider types, ordered by name.
    await waitFor(() =>
      expect(within(select).getAllByRole('option').map((o) => o.textContent)).toEqual([
        'Provider: all',
        'Hetzner Cloud',
        'Hetzner Robot',
      ]),
    );
    await user.selectOptions(select, 'Hetzner Robot');
    await waitFor(() => expect(rowNames()).toEqual(['robot-main-2345679', 'robot-main-2345678', 'robot-lab-777001']));
    expect(router.state.location.search).toContain('provider=hetzner-robot');
    expect(screen.getByRole('list', { name: 'Active filters' })).toHaveTextContent('Provider:Hetzner Robot');
  });

  it('names several providers from the URL in the filter and the chips', async () => {
    renderApp({ path: '/?provider=hetzner-robot,hetzner-cloud' });
    await waitForRows(5);
    const select = screen.getByRole('combobox', { name: 'Provider' });
    expect(select).toHaveDisplayValue('Provider: Hetzner Robot, Hetzner Cloud');
    expect(screen.getByRole('button', { name: 'Remove filter Provider Hetzner Robot' })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Remove filter Provider Hetzner Cloud' })).toBeInTheDocument();
  });

  it('hides and shows columns, remembering the choice', async () => {
    const { user } = renderApp();
    await waitForRows(5);
    await user.click(screen.getByRole('button', { name: 'Columns' }));
    await user.click(screen.getByRole('menuitemcheckbox', { name: 'Location' }));
    expect(screen.queryByRole('columnheader', { name: /Location/ })).not.toBeInTheDocument();
    await user.click(screen.getByRole('menuitemcheckbox', { name: 'IPv6' }));
    expect(screen.getByRole('columnheader', { name: /IPv6/ })).toBeInTheDocument();
    expect(JSON.parse(window.localStorage.getItem('meshi.hosts.columns') ?? '{}')).toMatchObject({ location: false, ipv6: true });
  });

  it('selects hosts and puts them into maintenance in one go', async () => {
    const state = createMockState();
    const { user } = renderApp({ state });
    await waitForRows(5);
    await user.click(screen.getByRole('checkbox', { name: 'Select worker-07 (robot-main-2345678)' }));
    await user.click(screen.getByRole('checkbox', { name: 'Select api-1 (cloud-main-41000001)' }));
    const bar = screen.getByRole('toolbar', { name: 'Bulk actions' });
    expect(bar).toHaveTextContent('2 hosts selected');
    await user.click(within(bar).getByRole('button', { name: 'Maintenance on' }));
    expect(await screen.findByText('Maintenance on: 2 hosts')).toBeInTheDocument();
    expect(mutations(state)).toEqual(
      expect.arrayContaining([
        { method: 'PATCH', path: '/api/v1/hosts/default/robot-main-2345678', body: { maintenance: true } },
        { method: 'PATCH', path: '/api/v1/hosts/default/cloud-main-41000001', body: { maintenance: true } },
      ]),
    );
    await waitFor(() =>
      expect(within(screen.getAllByTestId('host-row')[0] as HTMLElement).getByTestId('phase-badge')).toHaveTextContent('Maintenance'),
    );
  });

  it('asks before maintenance where that has meshi leave a new server to a person', async () => {
    const state = createMockState();
    const worker = state.hosts.find((h) => h.name === 'robot-main-2345678')!;
    state.accounts.find((a) => a.name === 'robot-main')!.acquisition = acquisitionSetting({ enabled: true, enabledSince: '2026-12-10T10:00:00Z' }, takesNewSince('2026-12-10T10:20:00Z'));
    cameNew(worker);
    const { user } = renderApp({ state });
    await waitForRows(5);
    await user.click(screen.getByRole('checkbox', { name: 'Select worker-07 (robot-main-2345678)' }));
    await user.click(screen.getByRole('checkbox', { name: 'Select api-1 (cloud-main-41000001)' }));
    const bar = screen.getByRole('toolbar', { name: 'Bulk actions' });
    await user.click(within(bar).getByRole('button', { name: 'Maintenance on' }));
    const dialog = screen.getByRole('dialog', { name: 'Maintenance on for 2 hosts?' });
    expect(within(dialog).getByTestId('ends-new-servers')).toHaveTextContent('1 of them is a new server: meshi does not move it to the rescue system by itself then, and you decide.');
    expect(mutations(state)).toEqual([]);
    await user.click(within(dialog).getByRole('button', { name: 'Maintenance on' }));
    expect(await screen.findByText('Maintenance on: 2 hosts')).toBeInTheDocument();
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
    expect(mutations(state)).toHaveLength(2);
    expect(worker.acquisition).toMatchObject({ arrival: 'Before', arrivalMessage: 'its host was in maintenance' });
  });

  it('selects the whole page and adds a label to every host', async () => {
    const state = createMockState();
    const { user } = renderApp({ state });
    await waitForRows(5);
    await user.click(screen.getByRole('checkbox', { name: 'Select all hosts on this page' }));
    const bar = screen.getByRole('toolbar', { name: 'Bulk actions' });
    expect(bar).toHaveTextContent('5 hosts selected');
    await user.click(within(bar).getByRole('button', { name: 'Labels' }));
    await user.click(screen.getByRole('menuitem', { name: 'Add or set a label…' }));
    const dialog = screen.getByRole('dialog', { name: 'Set a label on 5 hosts' });
    await user.type(within(dialog).getByLabelText('Key'), 'team');
    await user.type(within(dialog).getByLabelText('Value'), 'infra');
    await user.click(within(dialog).getByRole('button', { name: 'Set label' }));
    await waitFor(() => expect(mutations(state)).toHaveLength(5));
    expect(mutations(state).every((r) => JSON.stringify(r.body) === '{"labels":{"team":"infra"}}')).toBe(true);
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
  });

  it('asks before a bulk power action and sends it', async () => {
    const state = createMockState();
    const { user } = renderApp({ state });
    await waitForRows(5);
    await user.click(screen.getByRole('checkbox', { name: 'Select worker-07 (robot-main-2345678)' }));
    const bar = screen.getByRole('toolbar', { name: 'Bulk actions' });
    await user.click(within(bar).getByRole('button', { name: 'Power' }));
    // Nor is an acquisition through the rescue system offered for several hosts.
    expect(screen.getAllByRole('menuitem').map((i) => i.textContent)).toEqual(['Power on…', 'Power off…', 'Reboot…']);
    expect(within(bar).queryByText(/rescue/i)).not.toBeInTheDocument();
    await user.click(screen.getByRole('menuitem', { name: 'Power off…' }));
    const dialog = screen.getByRole('dialog', { name: 'Power off 1 host?' });
    // The hosts by title, with the object's name where it differs.
    expect(within(within(dialog).getByRole('list', { name: 'Hosts' })).getAllByRole('listitem').map((li) => li.textContent)).toEqual(['worker-07 (robot-main-2345678)']);
    expect(mutations(state)).toHaveLength(0);
    await user.click(within(dialog).getByRole('button', { name: 'Power off' }));
    await waitFor(() =>
      expect(mutations(state)).toEqual([
        { method: 'POST', path: '/api/v1/hosts/default/robot-main-2345678/actions', body: { action: 'power-off' } },
      ]),
    );
    expect(await screen.findByRole('img', { name: 'Operation power-off pending' })).toBeInTheDocument();
  });

  it('says before a bulk power action how many of the servers leave the rescue system', async () => {
    const state = createMockState();
    for (const [name, r] of [
      ['robot-main-2345678', rescue()],
      ['robot-main-2345679', rescue({ state: 'NoAnswer' })],
      ['cloud-main-41000001', rescue({ state: 'NotThere' })],
    ] as const) {
      state.hosts.find((h) => h.name === name)!.rescue = r;
    }
    const { user } = renderApp({ state });
    await waitForRows(5);
    // The word beside the phase, for those that wait.
    const words = (name: string) => within(screen.getAllByTestId('host-row').find((r) => hostLink(r)?.dataset.hostName === name)!).queryByTestId('phase-words');
    expect(words('robot-main-2345678')).toHaveTextContent('ready in the rescue system');
    expect(words('robot-main-2345679')).toHaveTextContent('does not answer in the rescue system');
    expect(words('cloud-main-41000001')).toHaveTextContent('runs its own system');
    await user.click(screen.getByRole('checkbox', { name: 'Select all hosts on this page' }));
    const says = async (item: string, dialog: RegExp) => {
      await user.click(within(screen.getByRole('toolbar', { name: 'Bulk actions' })).getByRole('button', { name: 'Power' }));
      await user.click(screen.getByRole('menuitem', { name: item }));
      const said = within(screen.getByRole('dialog', { name: dialog })).getByTestId('leaves-rescue').textContent;
      await user.click(screen.getByRole('button', { name: 'Cancel' }));
      return said;
    };
    expect(await says('Reboot…', /^Reboot \d hosts\?$/)).toBe('2 of them are in the rescue system, and leave it: they start from their disks.');
    expect(await says('Power off…', /^Power off \d hosts\?$/)).toBe(
      '2 of them are in the rescue system, and leave it: switched on again, they start from their disks.',
    );
    expect(await says('Power on…', /^Power on \d hosts\?$/)).toBe(
      '1 of them was left in the rescue system. If it is off, it starts from its disks now.',
    );
    expect(mutations(state)).toEqual([]);
  });

  it('says it of a server that may be in the rescue system, and not of one that somebody asked to start from its disks', async () => {
    const state = createMockState();
    state.hosts.find((h) => h.name === 'robot-main-2345678')!.rescue = rescue({ state: 'NotThere', runs: 'Unknown' });
    state.hosts.find((h) => h.name === 'robot-main-2345679')!.rescue = rescue({ state: 'NotThere', runs: 'Leaving' });
    const { user } = renderApp({ state });
    await waitForRows(5);
    await user.click(screen.getByRole('checkbox', { name: 'Select all hosts on this page' }));
    await user.click(within(screen.getByRole('toolbar', { name: 'Bulk actions' })).getByRole('button', { name: 'Power' }));
    await user.click(screen.getByRole('menuitem', { name: 'Reboot…' }));
    expect(within(screen.getByRole('dialog', { name: /^Reboot \d hosts\?$/ })).getByTestId('leaves-rescue')).toHaveTextContent(
      '1 of them may be in the rescue system, and leaves it then: it starts from its disks.',
    );
  });

  it('marks a host whose operation request waits for the host controller', async () => {
    // Asked for elsewhere (another tab, another user, kubectl): the API shows it.
    const state = createMockState();
    state.operationRequests['default/robot-main-2345678'] = {
      ...ONE_STEP,
      id: '0123456789abcdef',
      action: 'reboot',
      state: 'Pending',
      message: '',
      requestedBy: 'kubectl',
      requestedAt: '2026-12-12T10:00:00Z',
      startedAt: null,
      finishedAt: null,
    };
    renderApp({ state });
    await waitForRows(5);
    expect(within(row('robot-main-2345678')).getByRole('img', { name: 'Operation reboot pending' })).toBeInTheDocument();
    expect(screen.getAllByRole('img', { name: /^Operation / })).toHaveLength(1);
  });

  it('stays on its page when the hosts change', async () => {
    const state = createMockState();
    manyHosts(state, 65);
    const { user, queryClient } = renderApp({ state });
    await waitForRows(25);
    await user.click(screen.getByRole('button', { name: 'Next page' }));
    expect(range()).toHaveTextContent('26–50 of 65');
    // An event changes one host, and the list is fetched again after it.
    const changed = { ...toHost(state.hosts[3] as (typeof state.hosts)[number]), maintenance: true };
    act(() => applyHostEvent(queryClient, { type: 'MODIFIED', object: changed }));
    await act(() => new Promise((r) => setTimeout(r, 50)));
    expect(range()).toHaveTextContent('26–50 of 65');
    await act(() => queryClient.invalidateQueries({ queryKey: ['hosts'] }));
    await act(() => new Promise((r) => setTimeout(r, 50)));
    expect(range()).toHaveTextContent('26–50 of 65');
  });

  it('keeps the page in the URL, also for the way back from a host, and starts again at page 1 with another order or filter', async () => {
    const state = createMockState();
    manyHosts(state, 65);
    const { user, router } = renderApp({ state, path: '/?page=3' });
    await waitFor(() => expect(range()).toHaveTextContent('51–65 of 65'));
    await user.click(screen.getByRole('button', { name: 'Previous page' }));
    expect(router.state.location.search).toContain('page=2');
    expect(range()).toHaveTextContent('26–50 of 65');

    await user.click(within(screen.getAllByTestId('host-row')[0] as HTMLElement).getByText('Hetzner Robot'));
    await screen.findByRole('heading', { level: 1, name: 'host-3000025' });
    await user.click(within(screen.getByRole('navigation', { name: 'Breadcrumb' })).getByRole('link', { name: 'Hosts' }));
    await waitFor(() => expect(range()).toHaveTextContent('26–50 of 65'));

    await user.click(screen.getByRole('button', { name: /Memory/ }));
    expect(router.state.location.search).not.toContain('page=');
    expect(range()).toHaveTextContent('1–25 of 65');
    await user.click(screen.getByRole('button', { name: 'Next page' }));
    expect(router.state.location.search).toContain('page=2');
    await user.selectOptions(screen.getByRole('combobox', { name: 'Power' }), 'on');
    await waitFor(() => expect(router.state.location.search).toContain('power=on'));
    expect(router.state.location.search).not.toContain('page=');
  });

  it('clears the search with the other filters without bringing it back for a moment', async () => {
    const { user, router, state } = renderApp({ path: '/?q=robot' });
    await waitForRows(3);
    const searches: string[] = [];
    const unsubscribe = router.subscribe((s) => searches.push(s.location.search));
    const before = state.requests.length;
    await user.click(screen.getByRole('button', { name: 'Clear filters' }));
    await waitForRows(5);
    // Past the search box's debounce.
    await act(() => new Promise((r) => setTimeout(r, 450)));
    unsubscribe();
    expect(searches.length).toBeGreaterThan(0);
    expect(searches.filter((q) => q.includes('q=robot'))).toEqual([]);
    expect(state.requests.slice(before).filter((r) => r.path.includes('q=robot'))).toEqual([]);
  });

  it('keeps the background refresh out of the announced host count', async () => {
    const { queryClient } = renderApp({
      overrides: [
        http.get('*/api/v1/hosts', async () => {
          await delay(150);
          // Nothing returned: the mock API answers.
        }),
      ],
    });
    await waitForRows(5);
    void queryClient.invalidateQueries({ queryKey: ['hosts'] });
    const updating = await screen.findByText(/updating/);
    expect(updating.closest('[aria-live]')).toBeNull();
    expect(screen.getByTestId('hosts-count').closest('[aria-live]')).not.toBeNull();
  });

  it('shows in the label dialog which hosts refused the label', async () => {
    const state = createMockState();
    const { user } = renderApp({
      state,
      overrides: [
        http.patch('*/api/v1/hosts/:ns/:name', ({ params }) =>
          params.name === 'robot-main-2345678'
            ? HttpResponse.json({ error: { code: 'invalid', message: 'labels: example refusal' } }, { status: 422 })
            : undefined,
        ),
      ],
    });
    await waitForRows(5);
    await user.click(screen.getByRole('checkbox', { name: 'Select worker-07 (robot-main-2345678)' }));
    await user.click(screen.getByRole('checkbox', { name: 'Select api-1 (cloud-main-41000001)' }));
    await user.click(within(screen.getByRole('toolbar', { name: 'Bulk actions' })).getByRole('button', { name: 'Labels' }));
    await user.click(screen.getByRole('menuitem', { name: 'Add or set a label…' }));
    const dialog = screen.getByRole('dialog', { name: 'Set a label on 2 hosts' });
    await user.type(within(dialog).getByLabelText('Key'), 'team');
    await user.type(within(dialog).getByLabelText('Value'), 'infra');
    await user.click(within(dialog).getByRole('button', { name: 'Set label' }));
    const alert = await within(dialog).findByRole('alert');
    expect(alert).toHaveTextContent('1 of 2 failed');
    expect(alert).toHaveTextContent('worker-07 (robot-main-2345678): labels: example refusal');
  });

  it('puts the focus on Cancel when a bulk power dialog opens', async () => {
    const { user } = renderApp();
    await waitForRows(5);
    await user.click(screen.getByRole('checkbox', { name: 'Select all hosts on this page' }));
    await user.click(within(screen.getByRole('toolbar', { name: 'Bulk actions' })).getByRole('button', { name: 'Power' }));
    await user.click(screen.getByRole('menuitem', { name: 'Power off…' }));
    const dialog = screen.getByRole('dialog', { name: 'Power off 5 hosts?' });
    expect(within(dialog).getByRole('button', { name: 'Cancel' })).toHaveFocus();
  });

  it('reports a bad label selector and clears it', async () => {
    const { user } = renderApp();
    await waitForRows(5);
    const sel = screen.getByRole('textbox', { name: 'Label selector' });
    await user.type(sel, 'role in (a{Enter}');
    expect(await screen.findByText('The label selector is not valid')).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Clear label selector' }));
    await waitForRows(5);
  });

  it('filters by a label selector', async () => {
    const { user, router } = renderApp();
    await waitForRows(5);
    await user.type(screen.getByRole('textbox', { name: 'Label selector' }), 'role=worker{Enter}');
    await waitFor(() => expect(rowNames()).toEqual(['robot-main-2345678']));
    expect(router.state.location.search).toContain('selector=role%3Dworker');
  });

  it('opens a host from its row', async () => {
    const { user, router } = renderApp();
    await waitForRows(5);
    await user.click(within(screen.getAllByTestId('host-row')[3] as HTMLElement).getByText('Hetzner Robot'));
    await waitFor(() => expect(router.state.location.pathname).toBe('/hosts/default/robot-main-2345678'));
  });

  it('gives a viewer no selection and no bulk actions', async () => {
    renderApp({ token: VIEWER_TOKEN });
    await waitForRows(5);
    expect(screen.queryByRole('checkbox')).not.toBeInTheDocument();
    expect(screen.queryByRole('toolbar', { name: 'Bulk actions' })).not.toBeInTheDocument();
  });

  it('shows an empty inventory with a way to add an account', async () => {
    const state = createMockState();
    state.hosts = [];
    state.accounts = [];
    renderApp({ state });
    expect(await screen.findByText('No hosts yet')).toBeInTheDocument();
    expect(await screen.findByRole('link', { name: 'Add an account' })).toHaveAttribute('href', '/accounts');
    expect(document.querySelector('[data-mood="empty"]')).not.toBeNull();
  });

  it('says the hosts are on their way while accounts have not synced yet', async () => {
    const state = createMockState();
    state.hosts = [];
    renderApp({ state });
    expect(await screen.findByText(/Benihime is bringing the servers in/)).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'See the accounts' })).toHaveAttribute('href', '/accounts');
    expect(document.querySelector('[data-mood="provisioning"]')).not.toBeNull();
  });
});

/** The table row of the host with this object name (titles may repeat). */
function row(name: string): HTMLElement {
  const r = screen.getAllByTestId('host-row').find((x) => hostLink(x)?.dataset.hostName === name);
  if (!r) throw new Error(`no row for ${name}`);
  return r;
}

/**
 * Adds two Robot hosts to lab: robot-lab-777002, available, and
 * robot-lab-777003, claimed by a cluster. Both have the server name of
 * robot-main-2345678, worker-07.
 */
function moreLabHosts(state: MockState) {
  const proto = state.hosts.find((h) => h.name === 'robot-main-2345678');
  if (!proto) throw new Error('no robot-main-2345678 in the fixtures');
  const lab = { ...structuredClone(proto), namespace: 'lab', account: 'robot-lab' };
  state.hosts.push(
    { ...structuredClone(lab), name: 'robot-lab-777002', serverID: '777002' },
    {
      ...structuredClone(lab),
      name: 'robot-lab-777003',
      serverID: '777003',
      phase: 'Claimed',
      consumer: { apiVersion: 'infrastructure.cluster.x-k8s.io/v1beta2', kind: 'MeshiMachine', namespace: 'lab', name: 'lab-md-0-abcde' },
    },
  );
}

/** GET /api/v1/session for the admin token, answering these permissions instead of the token's. */
function sessionWith(permissions: PermissionMap) {
  return http.get('*/api/v1/session', () =>
    HttpResponse.json<Session>({
      principal: { name: 'token:admin', kind: 'Token', method: 'token', mfa: false, authTime: null },
      session: null,
      permissions,
      roles: [],
    }),
  );
}

describe('hosts page with permissions per namespace', () => {
  it("gives an operator in lab checkboxes on lab's hosts only, and the bulk actions act there", async () => {
    const state = createMockState();
    moreLabHosts(state);
    const { user } = renderApp({ state, signedInAs: 'otto' });
    await waitForRows(7);
    expect(within(row('robot-lab-777002')).getByRole('checkbox', { name: 'Select worker-07 (robot-lab-777002)' })).toBeInTheDocument();
    for (const name of ['robot-main-2345678', 'robot-main-2345679', 'cloud-main-41000001', 'cloud-main-41000002']) {
      expect(within(row(name)).queryByRole('checkbox')).not.toBeInTheDocument();
    }

    await user.click(screen.getByRole('checkbox', { name: 'Select all hosts on this page' }));
    const bar = screen.getByRole('toolbar', { name: 'Bulk actions' });
    expect(bar).toHaveTextContent('3 hosts selected');
    expect(screen.getByRole('checkbox', { name: 'Select all hosts on this page' })).toBeChecked();
    expect(within(bar).queryByRole('button', { name: /Select all/ })).not.toBeInTheDocument();
    await user.click(within(bar).getByRole('button', { name: 'Maintenance on' }));
    expect(await screen.findByText('Maintenance on: 3 hosts')).toBeInTheDocument();
    expect(mutations(state).map((r) => r.path).sort()).toEqual([
      '/api/v1/hosts/lab/robot-lab-777001',
      '/api/v1/hosts/lab/robot-lab-777002',
      '/api/v1/hosts/lab/robot-lab-777003',
    ]);
  });

  it('shows an operator no checkboxes in a namespace where they only read, and says it is read-only', async () => {
    renderApp({ path: '/?namespace=default', signedInAs: 'otto' });
    await waitForRows(4);
    expect(screen.queryByRole('checkbox')).not.toBeInTheDocument();
    expect(screen.queryByRole('toolbar', { name: 'Bulk actions' })).not.toBeInTheDocument();
    const title = screen.getByRole('heading', { level: 1, name: 'Hosts' }).parentElement as HTMLElement;
    expect(within(title).getByText('read-only')).toHaveAttribute('title', 'You may not change hosts in namespace default');
  });

  it("shows an operator their namespace's hosts without the read-only badge", async () => {
    renderApp({ path: '/?namespace=lab', signedInAs: 'otto' });
    await waitForRows(1);
    expect(screen.getByRole('checkbox', { name: 'Select old-box (robot-lab-777001)' })).toBeInTheDocument();
    const title = screen.getByRole('heading', { level: 1, name: 'Hosts' }).parentElement as HTMLElement;
    expect(within(title).queryByText('read-only')).not.toBeInTheDocument();
  });

  it("disables an operator's page selection, saying why, when no host on the page is theirs to change", async () => {
    const state = createMockState();
    state.hosts = state.hosts.filter((h) => h.namespace !== 'lab');
    renderApp({ state, signedInAs: 'otto' });
    await waitForRows(4);
    const all = screen.getByRole('checkbox', { name: 'Select all hosts on this page' });
    expect(all).toBeDisabled();
    expect(all).toHaveAttribute('title', 'You may not change the hosts on this page');
    expect(screen.getAllByRole('checkbox')).toHaveLength(1);
  });

  it('leaves claimed hosts out of a bulk power action without hosts.force, and says so', async () => {
    const state = createMockState();
    moreLabHosts(state);
    const { user } = renderApp({ state, signedInAs: 'otto' });
    await waitForRows(7);

    // Only a claimed host: no power action can run on it.
    await user.click(screen.getByRole('checkbox', { name: 'Select worker-07 (robot-lab-777003)' }));
    const bar = screen.getByRole('toolbar', { name: 'Bulk actions' });
    await user.click(within(bar).getByRole('button', { name: 'Power' }));
    expect(screen.getByRole('menuitem', { name: /Reboot…/ })).toBeDisabled();
    expect(screen.getByRole('menuitem', { name: /Reboot…/ })).toHaveTextContent('needs hosts.force');
    await user.keyboard('{Escape}');

    await user.click(screen.getByRole('checkbox', { name: 'Select worker-07 (robot-lab-777002)' }));
    await user.click(within(bar).getByRole('button', { name: 'Power' }));
    await user.click(screen.getByRole('menuitem', { name: 'Reboot…' }));
    const dialog = screen.getByRole('dialog', { name: 'Reboot 1 host?' });
    expect(within(within(dialog).getByRole('list', { name: 'Hosts' })).getAllByRole('listitem').map((li) => li.textContent)).toEqual(['worker-07 (robot-lab-777002)']);
    expect(within(dialog).getByRole('list', { name: 'Skipped hosts' })).toHaveTextContent(
      '1 claimed host skipped: no permission hosts.force in namespace lab',
    );
    expect(within(dialog).queryByRole('checkbox', { name: /Force it/ })).not.toBeInTheDocument();
    await user.click(within(dialog).getByRole('button', { name: 'Reboot' }));
    await waitFor(() =>
      expect(mutations(state)).toEqual([
        { method: 'POST', path: '/api/v1/hosts/lab/robot-lab-777002/actions', body: { action: 'reboot' } },
      ]),
    );
    expect(await screen.findByText('Reboot: 1 host')).toBeInTheDocument();
    expect(screen.getByText('1 claimed host skipped: no permission hosts.force in namespace lab')).toBeInTheDocument();
  });

  it('runs each bulk action where its permission is held and says how many hosts it skipped', async () => {
    const state = createMockState();
    const { user } = renderApp({
      state,
      overrides: [
        sessionWith({
          default: ['inventory.read', 'hosts.update'],
          lab: ['inventory.read', 'hosts.operate'],
        }),
      ],
    });
    await waitForRows(5);
    await user.click(screen.getByRole('checkbox', { name: 'Select all hosts on this page' }));
    const bar = screen.getByRole('toolbar', { name: 'Bulk actions' });
    expect(bar).toHaveTextContent('5 hosts selected');

    await user.click(within(bar).getByRole('button', { name: 'Maintenance on' }));
    expect(await screen.findByText('Maintenance on: 4 hosts')).toBeInTheDocument();
    expect(screen.getByText('1 host skipped: no permission hosts.update in namespace lab')).toBeInTheDocument();
    await waitFor(() => expect(mutations(state)).toHaveLength(4));
    expect(mutations(state).every((r) => r.path.startsWith('/api/v1/hosts/default/'))).toBe(true);

    await user.click(within(bar).getByRole('button', { name: 'Refresh' }));
    expect(await screen.findByText('Refresh: 1 host')).toBeInTheDocument();
    expect(screen.getByText('4 hosts skipped: no permission hosts.operate in namespace default')).toBeInTheDocument();
    await waitFor(() => expect(mutations(state)).toHaveLength(5));
    expect(mutations(state)[4]).toEqual({ method: 'POST', path: '/api/v1/hosts/lab/robot-lab-777001/actions', body: { action: 'refresh' } });

    await user.click(within(bar).getByRole('button', { name: 'Labels' }));
    await user.click(screen.getByRole('menuitem', { name: 'Add or set a label…' }));
    const dialog = screen.getByRole('dialog', { name: 'Set a label on 4 hosts' });
    expect(within(dialog).getByRole('list', { name: 'Skipped hosts' })).toHaveTextContent(
      '1 host skipped: no permission hosts.update in namespace lab',
    );
  });

  it('sends force only where hosts.force is held', async () => {
    const state = createMockState();
    moreLabHosts(state);
    const claimed = state.hosts.find((h) => h.name === 'robot-main-2345678');
    if (claimed) {
      claimed.phase = 'Claimed';
      claimed.consumer = { apiVersion: 'infrastructure.cluster.x-k8s.io/v1beta2', kind: 'MeshiMachine', namespace: 'default', name: 'example-md-0-abcde' };
    }
    const { user } = renderApp({
      state,
      overrides: [
        sessionWith({
          default: ['inventory.read', 'hosts.operate', 'hosts.update', 'hosts.force'],
          lab: ['inventory.read', 'hosts.operate', 'hosts.update'],
        }),
      ],
    });
    await waitForRows(7);
    for (const name of ['robot-main-2345678', 'robot-main-2345679', 'robot-lab-777002', 'robot-lab-777003']) {
      await user.click(within(row(name)).getByRole('checkbox'));
    }
    await user.click(within(screen.getByRole('toolbar', { name: 'Bulk actions' })).getByRole('button', { name: 'Power' }));
    await user.click(screen.getByRole('menuitem', { name: 'Reboot…' }));
    const dialog = screen.getByRole('dialog', { name: 'Reboot 3 hosts?' });
    expect(within(dialog).getByRole('list', { name: 'Skipped hosts' })).toHaveTextContent(
      '1 claimed host skipped: no permission hosts.force in namespace lab',
    );
    await user.click(within(dialog).getByRole('checkbox', { name: /1 host is claimed by a cluster/ }));
    await user.click(within(dialog).getByRole('button', { name: 'Reboot' }));
    await waitFor(() => expect(mutations(state)).toHaveLength(3));
    expect(mutations(state).map((r) => [r.path, r.body]).sort()).toEqual([
      ['/api/v1/hosts/default/robot-main-2345678/actions', { action: 'reboot', force: true }],
      ['/api/v1/hosts/default/robot-main-2345679/actions', { action: 'reboot', force: true }],
      ['/api/v1/hosts/lab/robot-lab-777002/actions', { action: 'reboot' }],
    ]);
  });

  it('gives a person who is a viewer everywhere no selection and no bulk actions', async () => {
    const state = createMockState();
    renderApp({ state, signedInAs: 'bob' });
    await waitForRows(5);
    expect(screen.queryByRole('checkbox')).not.toBeInTheDocument();
    expect(screen.queryByRole('toolbar', { name: 'Bulk actions' })).not.toBeInTheDocument();
  });

  it('points a viewer at the accounts, not at adding one, when there is nothing yet', async () => {
    const state = createMockState();
    state.hosts = [];
    state.accounts = [];
    renderApp({ state, signedInAs: 'bob' });
    expect(await screen.findByText('No hosts yet')).toBeInTheDocument();
    expect(await screen.findByRole('link', { name: 'See the accounts' })).toHaveAttribute('href', '/accounts');
  });
});

describe('hosts page with one namespace in use', () => {
  it('has no namespace switcher and names no namespace', async () => {
    renderApp({ state: oneNamespaceState() });
    await waitForRows(4);
    expect(screen.queryByRole('combobox', { name: 'Namespace' })).not.toBeInTheDocument();
    expect(screen.getByText('Servers of the ISP accounts')).toBeInTheDocument();
    // Host URLs keep the namespace; the link's title does not name it.
    const link = within(row('robot-main-2345678')).getByRole('link', { name: 'worker-07' });
    expect(link).toHaveAttribute('href', '/hosts/default/robot-main-2345678');
    expect(link).toHaveAttribute('title', 'robot-main-2345678');
  });

  it('ignores a namespace in the address, which it has no switcher to undo', async () => {
    const { router } = renderApp({ state: oneNamespaceState(), path: '/?namespace=lab' });
    await waitForRows(4);
    expect(router.state.location.search).toBe('?namespace=lab');
  });

  it('shows the switcher with --multi-namespace', async () => {
    const state = oneNamespaceState();
    state.multiNamespace = true;
    renderApp({ state });
    await waitForRows(4);
    expect(screen.getByRole('combobox', { name: 'Namespace' })).toHaveValue('');
    expect(screen.getByText('Servers of the ISP accounts in all namespaces')).toBeInTheDocument();
  });

  it('counts only the namespaces the person reads: one of two is one', async () => {
    const state = createMockState();
    state.auth.users.push({
      name: 'lina',
      displayName: 'Lina Example',
      method: 'local',
      password: 'lina-password-1',
      totp: TOTP_CODE,
      recoveryCodes: [],
      mustChangePassword: false,
      disabled: false,
      roles: [{ role: 'operator', namespaces: ['lab'], bindings: ['lab-operators'] }],
    });
    renderApp({ state, signedInAs: 'lina' });
    await waitForRows(1);
    expect(rowNames()).toEqual(['robot-lab-777001']);
    expect(screen.queryByRole('combobox', { name: 'Namespace' })).not.toBeInTheDocument();
  });

  it('names no namespace in the hosts a bulk action leaves out', async () => {
    const state = oneNamespaceState();
    const claimed = state.hosts.find((h) => h.name === 'robot-main-2345678');
    if (!claimed) throw new Error('no robot-main-2345678 in the fixtures');
    claimed.consumer = { apiVersion: 'infrastructure.cluster.x-k8s.io/v1beta2', kind: 'MeshiMachine', namespace: 'cluster-a', name: 'md-0-abc' };
    claimed.phase = 'Claimed';
    state.auth.users.push({
      name: 'opal',
      displayName: 'Opal Example',
      method: 'local',
      password: 'opal-password-1',
      totp: TOTP_CODE,
      recoveryCodes: [],
      mustChangePassword: false,
      disabled: false,
      roles: [{ role: 'operator', namespaces: ['default'], bindings: ['operators'] }],
    });
    const { user } = renderApp({ state, signedInAs: 'opal' });
    await waitForRows(4);
    await user.click(screen.getByRole('checkbox', { name: 'Select worker-07 (robot-main-2345678)' }));
    await user.click(screen.getByRole('checkbox', { name: 'Select db-01 (robot-main-2345679)' }));
    const bar = screen.getByRole('toolbar', { name: 'Bulk actions' });
    await user.click(within(bar).getByRole('button', { name: 'Power' }));
    await user.click(screen.getByRole('menuitem', { name: 'Reboot…' }));
    const dialog = screen.getByRole('dialog', { name: 'Reboot 1 host?' });
    expect(within(dialog).getByRole('list', { name: 'Skipped hosts' })).toHaveTextContent(/^1 claimed host skipped: no permission hosts\.force$/);
  });
});
