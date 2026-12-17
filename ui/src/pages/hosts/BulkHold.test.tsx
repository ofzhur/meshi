// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { HostDetail } from '../../api/types';
import { hold } from '../../test/fixtures';
import { createMockState, mutations, type MockState } from '../../test/mockApi';
import { renderApp } from '../../test/render';

const hostIn = (state: MockState, name: string): HostDetail => state.hosts.find((h) => h.name === name)!;

/** worker-07 is held, db-01 is claimed; the two Cloud hosts are free. */
function mixedState(): MockState {
  const state = createMockState();
  Object.assign(hostIn(state, 'robot-main-2345678'), { hold: hold(), phase: 'Held' });
  Object.assign(hostIn(state, 'robot-main-2345679'), {
    consumer: { apiVersion: 'infrastructure.cluster.x-k8s.io/v1beta2', kind: 'MeshiMachine', namespace: 'default', name: 'md-0-abc' },
    phase: 'Claimed',
  });
  return state;
}

async function selectAll(state: MockState, opts: Parameters<typeof renderApp>[0] = {}) {
  const r = renderApp({ state, path: '/?namespace=default', ...opts });
  await waitFor(() => expect(screen.getAllByTestId('host-row')).toHaveLength(4));
  await r.user.click(screen.getByRole('checkbox', { name: 'Select all hosts on this page' }));
  return { ...r, bar: screen.getByRole('toolbar', { name: 'Bulk actions' }) };
}

beforeEach(() => void vi.useFakeTimers({ toFake: ['Date'], now: new Date('2026-12-17T12:00:00Z') }));
afterEach(() => void vi.useRealTimers());

describe('leaving a selection alone', () => {
  it('takes the hosts that are neither held nor claimed, with one reason, and names the others', async () => {
    const state = mixedState();
    const { user, bar } = await selectAll(state);
    await user.click(within(bar).getByRole('button', { name: 'Leave alone…' }));
    const dialog = screen.getByRole('dialog', { name: 'Leave 2 servers alone?' });
    expect(within(within(dialog).getByRole('list', { name: 'Hosts' })).getAllByRole('listitem')).toHaveLength(2);
    expect(within(within(dialog).getByRole('list', { name: 'Skipped hosts' })).getAllByRole('listitem').map((li) => li.textContent)).toEqual([
      '1 host skipped: held already',
      '1 host skipped: claimed by a cluster',
    ]);
    await user.type(within(dialog).getByRole('textbox', { name: /^Why \(optional\)/ }), 'runs the old shop');
    await user.click(within(dialog).getByRole('button', { name: 'Leave them alone' }));
    expect(await screen.findByText('Asked to leave alone: 2 hosts')).toBeInTheDocument();
    expect(mutations(state).map((r) => [r.path, r.body]).sort()).toEqual([
      ['/api/v1/hosts/default/cloud-main-41000001/actions', { action: 'hold', params: { note: 'runs the old shop' } }],
      ['/api/v1/hosts/default/cloud-main-41000002/actions', { action: 'hold', params: { note: 'runs the old shop' } }],
    ]);
  });

  it('offers no release, and nothing to leave alone where every host is held', async () => {
    const state = createMockState();
    for (const h of state.hosts) if (h.phase !== 'Archived') Object.assign(h, { hold: hold(), phase: 'Held' });
    const { bar } = await selectAll(state);
    const button = within(bar).getByRole('button', { name: 'Leave alone…' });
    expect(button).toBeDisabled();
    expect(button).toHaveAttribute('title', '4 hosts skipped: held already');
    expect(within(bar).queryByRole('button', { name: /Release/ })).not.toBeInTheDocument();
  });

  it('keeps the dialog open with the hosts that refused', async () => {
    const state = mixedState();
    const { user, bar } = await selectAll(state);
    await user.click(within(bar).getByRole('button', { name: 'Leave alone…' }));
    Object.assign(hostIn(state, 'cloud-main-41000001'), { hold: hold({ by: 'user:alice' }), phase: 'Held' });
    const dialog = screen.getByRole('dialog', { name: 'Leave 2 servers alone?' });
    await user.click(within(dialog).getByRole('button', { name: 'Leave them alone' }));
    const alert = await screen.findByRole('alert');
    expect(alert).toHaveTextContent('Asked to leave alone: 1 of 2 failed');
    expect(alert).toHaveTextContent('api-1 (cloud-main-41000001): alice left api-1 alone on 17 Dec: it is in use');
  });

  it('says first who left which server alone before power is switched', async () => {
    const state = mixedState();
    const { user, bar } = await selectAll(state);
    await user.click(within(bar).getByRole('button', { name: 'Power' }));
    await user.click(screen.getByRole('menuitem', { name: 'Reboot…' }));
    const dialog = screen.getByRole('dialog', { name: 'Reboot 4 hosts?' });
    const held = within(dialog).getByRole('list', { name: 'Held hosts' });
    expect(held).toHaveTextContent('bob left worker-07 alone on 17 Dec: it is in use. “runs the old shop”');
    expect(held.compareDocumentPosition(within(dialog).getByRole('list', { name: 'Hosts' }))).toBe(Node.DOCUMENT_POSITION_FOLLOWING);
  });

  it('finds held hosts by phase, in the summary and the filter', async () => {
    const state = mixedState();
    const { user } = renderApp({ state });
    const phases = await screen.findByRole('group', { name: 'Filter by phase' });
    await user.click(within(phases).getByRole('button', { name: /Held 1/ }));
    await waitFor(() => expect(screen.getAllByTestId('host-row')).toHaveLength(1));
    expect(screen.getByTestId('phase-badge')).toHaveTextContent(/^Held$/);
    expect(screen.getByTestId('phase-badge')).toHaveAttribute('title', 'bob, 17 Dec: it is in use\nruns the old shop');
    expect(screen.getByRole('combobox', { name: 'Phase' })).toHaveValue('Held');
  });
});
