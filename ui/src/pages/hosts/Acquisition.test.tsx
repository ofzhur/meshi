// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { screen, waitFor, within } from '@testing-library/react';
import { describe, expect, it } from 'vitest';
import type { HostAcquisition } from '../../api/types';
import { createMockState, mutations, type MockState } from '../../test/mockApi';
import { renderApp } from '../../test/render';

const rows = () =>
  screen.getAllByTestId('host-row').map((r) => r.querySelector<HTMLElement>('[data-host-name]')?.dataset.hostName ?? '');

/** A state whose hosts have these acquisitions, Pending where that is what keeps them. */
function withAcquisitions(byName: Record<string, HostAcquisition>): MockState {
  const state = createMockState();
  for (const h of state.hosts) {
    const a = byName[h.name];
    if (!a) continue;
    h.acquisition = a;
    h.detailsUpdated ??= '2026-12-12T09:00:00Z';
    if (h.phase === 'Available') h.phase = 'Pending';
  }
  return state;
}

const some = () =>
  withAcquisitions({
    'robot-main-2345678': { state: 'ruledOut', message: 'the server has 1 disk, the provider names 2', arrival: '' },
    'cloud-main-41000002': { state: 'waiting', message: 'the server is off: meshi acquires it once it is on', arrival: '' },
    // Missing hosts are kept by something else, and not counted.
    'robot-lab-777001': { state: 'waiting', message: 'the account does not list the server', arrival: '' },
  });

describe('acquisition in the hosts list', () => {
  it('shows in the phase column where the acquisition of a Pending host is', async () => {
    renderApp({ state: some() });
    await waitFor(() => expect(rows()).toHaveLength(5));
    const words = screen.getAllByTestId('phase-words');
    // The Missing one waits for something else, the claimed one for nothing, and an Available one says what it runs.
    expect(words.map((w) => [w.textContent, w.title, w.getAttribute('href')])).toEqual([
      ['runs its own system', 'Nobody moved it to the rescue system', null],
      ['waiting for acquisition', 'the server is off: meshi acquires it once it is on', '/hosts/default/cloud-main-41000002#acquisition'],
      ['ruled out', 'the server has 1 disk, the provider names 2', '/hosts/default/robot-main-2345678#acquisition'],
    ]);
  });

  it('leads from the words to the panel they are about, on the host page too', async () => {
    const { user, router } = renderApp({ state: some() });
    await user.click(await screen.findByRole('link', { name: 'ruled out' }));
    const panel = await screen.findByTestId('acquisition-panel');
    expect(router.state.location).toMatchObject({ pathname: '/hosts/default/robot-main-2345678', hash: '#acquisition' });
    await waitFor(() => expect(panel.parentElement).toHaveFocus());
    // There the words lead to it again.
    (document.activeElement as HTMLElement).blur();
    await user.click(screen.getByRole('link', { name: 'ruled out' }));
    await waitFor(() => expect(panel.parentElement).toHaveFocus());
    expect(router.state.location.pathname).toBe('/hosts/default/robot-main-2345678');
  });

  it('filters by it, with its name in the filter and the chip', async () => {
    const { user, router, state } = renderApp({ state: some() });
    await waitFor(() => expect(rows()).toHaveLength(5));
    await user.selectOptions(screen.getByRole('combobox', { name: 'Acquisition' }), 'ruled out');
    await waitFor(() => expect(rows()).toEqual(['robot-main-2345678']));
    expect(router.state.location.search).toBe('?acquisition=ruledOut');
    expect(state.requests.some((r) => r.path === '/api/v1/hosts?acquisition=ruledOut')).toBe(true);
    await user.click(screen.getByRole('button', { name: 'Remove filter Acquisition ruled out' }));
    await waitFor(() => expect(rows()).toHaveLength(5));
    expect(router.state.location.search).toBe('');
  });

  it('counts the hosts not acquired in the summary, linked to them', async () => {
    const { user } = renderApp({ state: some() });
    const link = await screen.findByTestId('not-acquired-link');
    expect(link).toHaveTextContent('2 not acquired');
    expect(link).toHaveAttribute('title', expect.stringContaining('1 waiting for acquisition, 1 ruled out'));
    await user.click(link);
    // The filter says no phase: it lists the Missing host too.
    await waitFor(() => expect(rows()).toEqual(['cloud-main-41000002', 'robot-main-2345678', 'robot-lab-777001']));
    const filter = screen.getByRole('combobox', { name: 'Acquisition' });
    expect(filter).toHaveDisplayValue('Acquisition: waiting for acquisition, acquiring, acquisition failed, ruled out');
  });

  it('keeps the namespace in the link, and shows none without such hosts', async () => {
    const { unmount } = renderApp({ path: '/?namespace=default', state: some() });
    expect(await screen.findByTestId('not-acquired-link')).toHaveAttribute(
      'href',
      '/?namespace=default&acquisition=waiting,inProgress,failed,ruledOut',
    );
    unmount();
    renderApp();
    await screen.findByTestId('hosts-total');
    expect(screen.queryByTestId('not-acquired-link')).not.toBeInTheDocument();
  });

  it('acquires the selected hosts, says which were refused, and offers no accept', async () => {
    const { user, state } = renderApp({ state: some() });
    await waitFor(() => expect(rows()).toHaveLength(5));
    await user.click(screen.getByRole('checkbox', { name: 'Select worker-07 (robot-main-2345678)' }));
    await user.click(screen.getByRole('checkbox', { name: 'Select edge-1 (cloud-main-41000002)' }));
    const bar = screen.getByRole('toolbar', { name: 'Bulk actions' });
    expect(within(bar).queryByRole('button', { name: /Accept/ })).not.toBeInTheDocument();
    const acquire = within(bar).getByRole('button', { name: 'Acquire' });
    expect(acquire).toHaveAttribute('title', expect.stringContaining('is Pending until an acquisition finds it in order or someone accepts it'));
    await user.click(acquire);
    // cloud-main has no SSH settings.
    expect(await screen.findByText('Acquire: 1 of 2 failed')).toBeInTheDocument();
    expect(screen.getByText(/acquire needs something to log in with: the account has no inspection settings/)).toBeInTheDocument();
    expect(mutations(state).map((r) => [r.path, r.body])).toEqual(
      expect.arrayContaining([
        ['/api/v1/hosts/default/robot-main-2345678/actions', { action: 'acquire' }],
        ['/api/v1/hosts/default/cloud-main-41000002/actions', { action: 'acquire' }],
      ]),
    );
  });
});
