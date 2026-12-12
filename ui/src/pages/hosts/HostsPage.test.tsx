// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { screen, waitFor, within } from '@testing-library/react';
import { describe, expect, it } from 'vitest';
import { createMockState, mutations, VIEWER_TOKEN } from '../../test/mockApi';
import { renderApp } from '../../test/render';

/** The host names of the table's rows, in order. */
function rowNames(): string[] {
  return screen.getAllByTestId('host-row').map((r) => within(r).getAllByRole('link')[0]?.textContent ?? '');
}

async function waitForRows(n: number) {
  await waitFor(() => expect(screen.getAllByTestId('host-row')).toHaveLength(n));
}

describe('hosts page', () => {
  it('lists the hosts of both Hetzner accounts with their hardware and the summary', async () => {
    renderApp();
    await waitForRows(5);
    expect(rowNames()).toEqual([
      'cloud-main-41000001',
      'cloud-main-41000002',
      'robot-main-2345678',
      'robot-main-2345679',
      'robot-lab-777001',
    ]);

    const robot = screen.getAllByTestId('host-row')[2] as HTMLElement;
    expect(within(robot).getByText('worker-07')).toBeInTheDocument();
    expect(within(robot).getByText('Robot')).toBeInTheDocument();
    expect(within(robot).getByText('192.0.2.17')).toBeInTheDocument();
    expect(within(robot).getByText('AMD Ryzen 5 3600')).toBeInTheDocument();
    expect(within(robot).getByText('6 cores')).toBeInTheDocument();
    expect(within(robot).getByText('64 GiB')).toBeInTheDocument();
    expect(within(robot).getByText('2 × 512 GB NVMe')).toBeInTheDocument();
    expect(within(robot).getByText('€39.00/mo')).toBeInTheDocument();
    expect(within(robot).getByTestId('phase-badge')).toHaveTextContent('Available');
    expect(within(robot).getByRole('button', { name: 'Copy IPv4 address of robot-main-2345678' })).toBeInTheDocument();

    const cloud = screen.getAllByTestId('host-row')[0] as HTMLElement;
    expect(within(cloud).getByText('Cloud')).toBeInTheDocument();
    expect(within(cloud).getByText('4 vCPU (shared)')).toBeInTheDocument();
    expect(within(cloud).getByText('€0.0238/h')).toBeInTheDocument();

    // IPv6 is hidden by default.
    expect(screen.queryByRole('columnheader', { name: /IPv6/ })).not.toBeInTheDocument();

    expect(await screen.findByTestId('hosts-total')).toHaveTextContent('5');
    const phases = screen.getByRole('group', { name: 'Filter by phase' });
    expect(within(phases).getByRole('button', { name: /Available 2/ })).toBeInTheDocument();
    expect(within(phases).getByRole('button', { name: /Missing 1/ })).toBeInTheDocument();
    // 39 + 104.30 + 0.0238*730 + 0.0063*730 = 165.27
    expect(screen.getByTestId('monthly-cost')).toHaveTextContent('€165.27');
  });

  it('searches as the user types and puts the search in the URL', async () => {
    const { user, router, state } = renderApp();
    await waitForRows(5);
    await user.type(screen.getByRole('searchbox', { name: 'Search hosts' }), 'worker');
    await waitFor(() => expect(rowNames()).toEqual(['robot-main-2345678']));
    expect(router.state.location.search).toContain('q=worker');
    expect(state.requests.some((r) => r.path === '/api/v1/hosts?q=worker')).toBe(true);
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
    await user.click(screen.getByRole('checkbox', { name: 'Select robot-main-2345678' }));
    await user.click(screen.getByRole('checkbox', { name: 'Select cloud-main-41000001' }));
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
    await user.click(screen.getByRole('checkbox', { name: 'Select robot-main-2345678' }));
    await user.click(within(screen.getByRole('toolbar', { name: 'Bulk actions' })).getByRole('button', { name: 'Power' }));
    await user.click(screen.getByRole('menuitem', { name: 'Power off…' }));
    const dialog = screen.getByRole('dialog', { name: 'Power off 1 host?' });
    expect(within(dialog).getByText('robot-main-2345678')).toBeInTheDocument();
    expect(mutations(state)).toHaveLength(0);
    await user.click(within(dialog).getByRole('button', { name: 'Power off' }));
    await waitFor(() =>
      expect(mutations(state)).toEqual([
        { method: 'POST', path: '/api/v1/hosts/default/robot-main-2345678/actions', body: { action: 'power-off' } },
      ]),
    );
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
    await user.click(within(screen.getAllByTestId('host-row')[2] as HTMLElement).getByText('Robot'));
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
