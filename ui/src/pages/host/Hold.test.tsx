// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { screen, waitFor, within } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { HostDetail, HostHold, Permission, Session } from '../../api/types';
import { hold, ONE_STEP } from '../../test/fixtures';
import { createMockState, mutations, takeUpOperation, VIEWER_TOKEN, type MockState } from '../../test/mockApi';
import { renderApp } from '../../test/render';

const ROBOT = 'robot-main-2345678';
const ACTIONS = `/api/v1/hosts/default/${ROBOT}/actions`;

const robotOf = (state: MockState): HostDetail => state.hosts.find((h) => h.name === ROBOT)!;

/** A state whose worker-07 is held. */
function heldState(h: Partial<HostHold> = {}): MockState {
  const state = createMockState();
  Object.assign(robotOf(state), { hold: hold(h), phase: 'Held' });
  return state;
}

async function openHost(opts: Parameters<typeof renderApp>[0] = {}) {
  const r = renderApp({ path: `/hosts/default/${ROBOT}`, ...opts });
  await screen.findByRole('heading', { level: 1, name: 'worker-07' });
  return r;
}

/** A session that holds exactly these permissions in default. */
const holding = (...permissions: Permission[]) =>
  http.get('*/api/v1/session', () =>
    HttpResponse.json<Session>({
      principal: { name: 'token:admin', kind: 'Token', method: 'token', mfa: false, authTime: null },
      session: null,
      permissions: { default: ['inventory.read', ...permissions] },
      roles: [],
    }),
  );

const menu = () => screen.getByRole('button', { name: 'More actions' });
const releaseButton = () => screen.queryByRole('button', { name: 'Release…' });

// The day of a hold names its year once another year began.
beforeEach(() => void vi.useFakeTimers({ toFake: ['Date'], now: new Date('2026-12-17T12:00:00Z') }));
afterEach(() => void vi.useRealTimers());

describe('leaving a server alone', () => {
  it('asks why, without a name to type, and the host is Held', async () => {
    const state = createMockState();
    const { user, queryClient } = await openHost({ state });
    expect(screen.queryByTestId('held-banner')).not.toBeInTheDocument();
    await user.click(menu());
    await user.click(screen.getByRole('menuitem', { name: 'Leave this server alone…' }));
    const dialog = screen.getByRole('dialog', { name: 'Leave worker-07 alone?' });
    expect(dialog).toHaveTextContent(
      'Nothing is installed on it, whatever else is asked, until someone releases it. It stays in the inventory, and you can still look at it and restart it.',
    );
    expect(within(dialog).getAllByRole('textbox')).toHaveLength(1);
    await user.type(within(dialog).getByRole('textbox', { name: /^Why \(optional\)/ }), ' runs the old shop ');
    await user.click(within(dialog).getByRole('button', { name: 'Leave it alone' }));
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
    expect(mutations(state)).toEqual([{ method: 'POST', path: ACTIONS, body: { action: 'hold', params: { note: 'runs the old shop' } } }]);

    takeUpOperation(state, 'default', ROBOT, 'Succeeded');
    await queryClient.invalidateQueries();
    const banner = await screen.findByTestId('held-banner');
    expect(within(banner).getByTestId('hold-line')).toHaveTextContent('token:admin, 17 Dec: it is in use');
    expect(within(banner).getByTestId('hold-note')).toHaveTextContent('runs the old shop');
    expect(screen.getByTestId('phase-badge')).toHaveTextContent(/^Held$/);
    expect(screen.getByTestId('phase-badge')).toHaveAttribute('title', 'token:admin, 17 Dec: it is in use\nruns the old shop');
    // A held host is left alone already.
    await user.click(menu());
    expect(screen.queryByRole('menuitem', { name: 'Leave this server alone…' })).not.toBeInTheDocument();
    expect(screen.getByRole('menuitem', { name: 'Reset…' })).toBeEnabled();
  });

  it('takes no reason at all, and refuses one that is too long', async () => {
    const state = createMockState();
    const { user } = await openHost({ state });
    await user.click(menu());
    await user.click(screen.getByRole('menuitem', { name: 'Leave this server alone…' }));
    const dialog = screen.getByRole('dialog', { name: 'Leave worker-07 alone?' });
    const why = within(dialog).getByRole('textbox', { name: /^Why \(optional\)/ });
    await user.click(why);
    await user.paste('x'.repeat(257));
    await user.click(within(dialog).getByRole('button', { name: 'Leave it alone' }));
    expect(await within(dialog).findByText('is longer than 256 bytes')).toBeInTheDocument();
    expect(mutations(state)).toEqual([]);
    await user.clear(why);
    await user.click(within(dialog).getByRole('button', { name: 'Leave it alone' }));
    await waitFor(() => expect(mutations(state).map((r) => r.body)).toEqual([{ action: 'hold' }]));
  });

  it('says in the dialog who was first, when somebody was', async () => {
    const state = createMockState();
    const { user } = await openHost({ state });
    await user.click(menu());
    await user.click(screen.getByRole('menuitem', { name: 'Leave this server alone…' }));
    Object.assign(robotOf(state), { hold: hold(), phase: 'Held' });
    const dialog = screen.getByRole('dialog', { name: 'Leave worker-07 alone?' });
    await user.click(within(dialog).getByRole('button', { name: 'Leave it alone' }));
    expect(await within(dialog).findByRole('alert')).toHaveTextContent('bob left worker-07 alone on 17 Dec: it is in use');
  });

  it('is offered where the provider switches no power, and not on a claimed host', async () => {
    const state = createMockState();
    robotOf(state).accountCapabilities = ['describe'];
    const { user, unmount } = await openHost({ state });
    await user.click(menu());
    expect(screen.getByRole('menuitem', { name: 'Leave this server alone…' })).toBeEnabled();
    expect(screen.getByRole('menuitem', { name: 'Reset…' })).toBeDisabled();
    unmount();

    const claimed = createMockState();
    Object.assign(robotOf(claimed), {
      consumer: { apiVersion: 'infrastructure.cluster.x-k8s.io/v1beta2', kind: 'MeshiMachine', namespace: 'default', name: 'md-0-abc' },
      phase: 'Claimed',
    });
    const r = await openHost({ state: claimed });
    await r.user.click(menu());
    const item = screen.getByRole('menuitem', { name: /^Leave this server alone…/ });
    expect(item).toBeDisabled();
    expect(item).toHaveAttribute('title', "Claimed by MeshiMachine default/md-0-abc: what is on it is the cluster's");
    expect(item).toHaveTextContent(/claimed$/);
    expect(screen.getByRole('menuitem', { name: 'Reset…' })).toBeEnabled();
  });

  it('says in an open menu that the host is busy once an operation starts', async () => {
    const state = createMockState();
    const { user, queryClient } = await openHost({ state });
    await user.click(menu());
    expect(screen.getByRole('menuitem', { name: 'Leave this server alone…' })).toBeEnabled();
    robotOf(state).lastOperation = {
      ...ONE_STEP,
      id: '0123456789abcdef',
      action: 'refresh',
      state: 'Running',
      message: '',
      requestedBy: 'user:alice',
      requestedAt: '2026-12-17T11:59:59Z',
      startedAt: '2026-12-17T12:00:00Z',
      finishedAt: null,
    };
    await queryClient.invalidateQueries();
    const item = await screen.findByRole('menuitem', { name: 'Leave this server alone… busy' });
    expect(item).toBeDisabled();
    expect(item).toHaveAttribute('title', 'An operation is running on this host');
  });

  it('needs hosts.update', async () => {
    const { user } = await openHost({ overrides: [holding('hosts.operate')] });
    await user.click(menu());
    expect(screen.queryByRole('menuitem', { name: 'Leave this server alone…' })).not.toBeInTheDocument();
    expect(screen.getByRole('menuitem', { name: 'Reset…' })).toBeInTheDocument();
  });
});

describe('a held host', () => {
  it('is released after a look at whose hold it is and what the host is then', async () => {
    const state = heldState();
    const { user, queryClient } = await openHost({ state });
    await user.click(releaseButton()!);
    const dialog = screen.getByRole('dialog', { name: 'Release worker-07?' });
    expect(within(dialog).getByTestId('release-hold')).toHaveTextContent('bob left this server alone on 17 Dec: "runs the old shop"');
    expect(within(dialog).getByTestId('release-phase')).toHaveTextContent('Afterwards the host is Available: a cluster may claim it.');
    expect(dialog).toHaveTextContent('its disks are kept as they are');
    expect(within(dialog).queryByRole('textbox')).not.toBeInTheDocument();
    await user.click(within(dialog).getByRole('button', { name: 'Release' }));
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
    expect(mutations(state)).toEqual([{ method: 'POST', path: ACTIONS, body: { action: 'release' } }]);

    takeUpOperation(state, 'default', ROBOT, 'Succeeded');
    await queryClient.invalidateQueries();
    await waitFor(() => expect(screen.queryByTestId('held-banner')).not.toBeInTheDocument());
    expect(screen.getByTestId('phase-badge')).toHaveTextContent(/^Available$/);
  });

  it('says what keeps the host from being Available after the release', async () => {
    const state = heldState();
    robotOf(state).maintenance = true;
    const { user } = await openHost({ state });
    await user.click(releaseButton()!);
    expect(screen.getByTestId('release-phase')).toHaveTextContent('Afterwards the host is Maintenance: it is in maintenance as well.');
  });

  it('says in the dialog that somebody else released it first', async () => {
    const state = heldState();
    const { user } = await openHost({ state });
    await user.click(releaseButton()!);
    robotOf(state).hold = null;
    const dialog = screen.getByRole('dialog', { name: 'Release worker-07?' });
    await user.click(within(dialog).getByRole('button', { name: 'Release' }));
    expect(await within(dialog).findByRole('alert')).toHaveTextContent('worker-07 is not held');
  });

  it('is neither archived nor deleted, and says why', async () => {
    await openHost({ state: heldState() });
    const why = 'bob left worker-07 alone on 17 Dec: it is in use. Release it first';
    const archive = screen.getByRole('button', { name: 'Archive…' });
    expect(archive).toBeDisabled();
    expect(archive).toHaveAttribute('title', why);
    const del = screen.getByRole('button', { name: 'Delete from inventory' });
    expect(del).toBeDisabled();
    expect(del).toHaveAttribute('title', why);
    expect(screen.getAllByText(`${why}.`)).toHaveLength(2);
  });

  it('is named first in the dialog of every power action, which needs no force', async () => {
    const state = heldState();
    robotOf(state).power = 'unknown';
    const { user } = await openHost({ state });
    const actions = within(screen.getByRole('group', { name: 'Host actions' }));
    const sentence = 'bob left worker-07 alone on 17 Dec: it is in use. “runs the old shop”';
    for (const [label, open] of [
      ['Power on', () => user.click(actions.getByRole('button', { name: 'Power on' }))],
      ['Power off', () => user.click(actions.getByRole('button', { name: 'Power off' }))],
      ['Reboot', () => user.click(actions.getByRole('button', { name: 'Reboot' }))],
      ['Power off (hard)', () => user.click(menu()).then(() => user.click(screen.getByRole('menuitem', { name: 'Power off (hard)…' })))],
      ['Reset', () => user.click(menu()).then(() => user.click(screen.getByRole('menuitem', { name: 'Reset…' })))],
    ] as const) {
      await open();
      const dialog = screen.getByRole('dialog', { name: `${label} worker-07?` });
      const paragraphs = [...dialog.querySelectorAll('p')].map((p) => p.textContent);
      expect(paragraphs[0]).toBe(sentence);
      expect(within(dialog).queryByRole('checkbox')).not.toBeInTheDocument();
      if (label !== 'Reset') await user.click(within(dialog).getByRole('button', { name: 'Cancel' }));
    }
    expect(mutations(state)).toEqual([]);
    const dialog = screen.getByRole('dialog', { name: 'Reset worker-07?' });
    await user.type(within(dialog).getByRole('textbox', { name: /to confirm/ }), ROBOT);
    await user.click(within(dialog).getByRole('button', { name: 'Reset' }));
    await waitFor(() => expect(mutations(state).map((r) => r.body)).toEqual([{ action: 'reset' }]));
  });

  it('is still held while it is Missing, and can be released', async () => {
    const state = heldState();
    const h = robotOf(state);
    h.phase = 'Missing';
    h.removedAt = '2026-12-17T11:00:00Z';
    const { user } = await openHost({ state });
    expect(screen.getByTestId('phase-badge')).toHaveTextContent(/^Missing held$/);
    await user.click(releaseButton()!);
    expect(screen.getByTestId('release-phase')).toHaveTextContent("Afterwards the host is Missing: its account's last listing did not have it.");
  });

  it('is released by operators, not by whoever lacks hosts.install', async () => {
    const operator = await openHost({
      state: heldState(),
      overrides: [holding('hosts.operate', 'hosts.update', 'accounts.sync', 'hosts.install')],
    });
    expect(releaseButton()).toBeEnabled();
    operator.unmount();

    // hosts.operate and hosts.update leave a server alone, no more.
    const careful = await openHost({ state: heldState(), overrides: [holding('hosts.operate', 'hosts.update')] });
    expect(screen.getByTestId('held-banner')).toHaveTextContent('Releasing it needs the permission hosts.install.');
    expect(releaseButton()).not.toBeInTheDocument();
    careful.unmount();

    await openHost({ state: heldState(), token: VIEWER_TOKEN });
    expect(screen.getByTestId('hold-line')).toHaveTextContent('bob, 17 Dec: it is in use');
    expect(releaseButton()).not.toBeInTheDocument();
  });

  it('says what a hold means by its reason: one an install put there takes another install', async () => {
    const left = await openHost({ state: heldState() });
    expect(screen.getByTestId('hold-means')).toHaveTextContent(
      /^No cluster claims the host, nothing is installed on it, and meshi starts nothing on the server by itself until someone releases it\.$/,
    );
    left.unmount();

    await openHost({ state: heldState({ reason: 'Install', note: '' }) });
    expect(screen.getByTestId('hold-line')).toHaveTextContent('held after an install');
    expect(screen.getByTestId('hold-means')).toHaveTextContent(
      /^No cluster claims the host, and meshi starts nothing on the server by itself until someone releases it\. It can be installed again\.$/,
    );
  });

  it('names a reason it does not know, and a hold that names nobody', async () => {
    await openHost({ state: heldState({ reason: 'Later', by: '', at: null, note: '' }) });
    expect(screen.getByTestId('hold-line')).toHaveTextContent(/^someone: Later$/);
    expect(screen.queryByTestId('hold-note')).not.toBeInTheDocument();
  });
});
