// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { screen, waitFor, within } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { describe, expect, it } from 'vitest';
import type { HostDetail, Permission, Session } from '../../api/types';
import { hold, rescue } from '../../test/fixtures';
import { fleetHost, requiredFleet } from '../../test/fleet';
import { mutations, oneNamespaceState, takeUpOperation, VIEWER_TOKEN, type MockState } from '../../test/mockApi';
import { cameNew } from '../../test/mockNewServers';
import { restartedAt } from '../../test/mockReturns';
import { renderApp } from '../../test/render';

const LINK = 'Make them ready for an install: the hosts of robot-main';

const holding = (...permissions: Permission[]) =>
  http.get('*/api/v1/session', () =>
    HttpResponse.json<Session>({
      principal: { name: 'token:admin', kind: 'Token', method: 'token', mfa: false, authTime: null },
      session: null,
      permissions: { '*': ['inventory.read', ...permissions] },
      roles: [],
    }),
  );

const hostIn = (state: MockState, n: number): HostDetail => state.hosts.find((h) => h.name === fleetHost(n))!;

/** Five servers: two run their own systems, one does not answer in the rescue system, one waits there, one is left alone. */
const mixed = () =>
  requiredFleet([null, null, null, 'empty', null], (_, i) => {
    if (i === 2) return { rescue: rescue({ state: 'NoAnswer' }) };
    if (i === 3) return { rescue: rescue() };
    return i === 4 ? { hold: hold(), phase: 'Held' } : {};
  });

const bar = () => within(screen.getByRole('toolbar', { name: 'Bulk actions' }));
const selectAll = async (user: ReturnType<typeof renderApp>['user'], n: number) => {
  await waitFor(() => expect(screen.getAllByTestId('host-row')).toHaveLength(n));
  await user.click(screen.getByRole('checkbox', { name: 'Select all hosts on this page' }));
};

describe('the way to the dialog from the hosts page', () => {
  it('says how many hosts are Pending for that, and leads to the dialog with all of them selected', async () => {
    const state = mixed();
    const { user, router } = renderApp({ state });
    const notice = await screen.findByTestId('not-ready');
    expect(notice).toHaveTextContent(/^3 hosts of default\/robot-main are Pending: their servers do not wait in the rescue system\. ?Make them ready for an install…$/);
    await user.click(within(notice).getByRole('link', { name: LINK }));
    expect(await screen.findByRole('dialog', { name: 'Make 3 servers ready for an install?' })).toBeInTheDocument();
    // The filters stay, the rest of the link does not: a reload opens no dialog.
    expect(router.state.location.search).toBe('?namespace=default&account=robot-main&phase=Pending&rescue=NotThere%2CNoAnswer');
    expect(mutations(state)).toEqual([]);
    await user.click(screen.getByRole('button', { name: 'Cancel' }));
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    expect(bar().getByText('3 hosts selected')).toBeInTheDocument();
  });

  it('does not count a new server that meshi moves there by itself, and leaves it out of the dialog', async () => {
    const state = mixed();
    cameNew(hostIn(state, 1));
    const { user } = renderApp({ state });
    const notice = await screen.findByTestId('not-ready');
    expect(notice).toHaveTextContent(/^2 hosts of default\/robot-main are Pending/);
    await user.click(within(notice).getByRole('link', { name: LINK }));
    const dialog = within(await screen.findByRole('dialog', { name: 'Make 2 servers ready for an install?' }));
    expect(dialog.getByTestId('make-ready-others')).toHaveTextContent('It is a new server, and meshi moves it there by itself.');
  });

  it('puts the focus on the page once the hosts have left the list with their moves', async () => {
    const state = mixed();
    const { user } = renderApp({ state, path: '/?account=robot-main&phase=Pending&rescue=NotThere,NoAnswer&dialog=make-ready' });
    await user.type(await screen.findByRole('textbox', { name: 'Type the number of servers 3 to confirm' }), '3');
    await waitFor(() => expect(screen.getByRole('button', { name: 'Make ready' })).toBeEnabled());
    await user.click(screen.getByRole('button', { name: 'Make ready' }));
    await screen.findByText('3 of 3 servers asked for.');
    // They move now: the filters no longer hold for them, and the dialog keeps them.
    await screen.findByText('No hosts match these filters');
    expect(screen.getAllByTestId('moves-server')).toHaveLength(3);
    await user.click(screen.getAllByRole('button', { name: 'Close' }).at(-1)!);
    await waitFor(() => expect(screen.getByRole('heading', { name: 'Hosts', level: 1 })).toHaveFocus());
    expect(screen.queryByTestId('not-ready')).not.toBeInTheDocument();
  });

  it('opens nothing for whoever may not move servers, and says nothing to them', async () => {
    const state = mixed();
    const { router } = renderApp({ state, token: VIEWER_TOKEN, path: '/?account=robot-main&phase=Pending&dialog=make-ready' });
    await waitFor(() => expect(screen.getAllByTestId('host-row')).toHaveLength(3));
    await waitFor(() => expect(router.state.location.search).toBe('?account=robot-main&phase=Pending'));
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    expect(screen.queryByTestId('not-ready')).not.toBeInTheDocument();
  });

  it('says nothing where no server can be moved, and of no account that leaves its servers as they are', async () => {
    const stuck = requiredFleet([null, null], () => ({ ipv4: '' }));
    const first = renderApp({ state: stuck });
    await waitFor(() => expect(screen.getAllByTestId('host-row')).toHaveLength(2));
    await waitFor(() => expect(stuck.requests.some((r) => r.path.includes('phase=Pending'))).toBe(true));
    expect(screen.queryByTestId('not-ready')).not.toBeInTheDocument();
    first.unmount();
    const plain = oneNamespaceState();
    renderApp({ state: plain });
    await waitFor(() => expect(screen.getAllByTestId('host-row')).toHaveLength(4));
    expect(screen.queryByTestId('not-ready')).not.toBeInTheDocument();
    expect(plain.requests.some((r) => r.path.includes('rescue='))).toBe(false);
  });
});

describe('the way to it from the account', () => {
  it('stands on its card, with the same hosts', async () => {
    const { user } = renderApp({ state: mixed(), path: '/accounts?namespace=default' });
    const line = await screen.findByTestId('account-not-ready');
    expect(line).toHaveTextContent(/^3 hosts are Pending, as their servers do not wait there\. ?Make them ready for an install…$/);
    await user.click(within(line).getByRole('link', { name: LINK }));
    expect(await screen.findByRole('dialog', { name: 'Make 3 servers ready for an install?' })).toBeInTheDocument();
  });

  it('is not there for whoever may not move servers', async () => {
    renderApp({ state: mixed(), path: '/accounts?namespace=default', overrides: [holding('hosts.operate', 'accounts.write')] });
    await screen.findByTestId('rescue-count-NotThere');
    expect(screen.queryByTestId('account-not-ready')).not.toBeInTheDocument();
  });
});

describe('servers whose move failed', () => {
  it('are found with the filter for the rescue system', async () => {
    const state = requiredFleet([null, null]);
    const op = { id: '3k9x1m5q7a2t9', requestedBy: 'user:anna', requestedAt: '2026-12-12T09:00:00Z', startedAt: '2026-12-12T09:01:00Z', finishedAt: '2026-12-12T09:20:00Z' };
    hostIn(state, 2).lastOperation = {
      ...op, action: 'acquire-rescue', state: 'Failed', message: 'the rescue system did not come up within 15 minutes; cleanup: done',
      step: '', stepIndex: 0, stepCount: 0, progress: '', cleanup: false,
    };
    const { user, router } = renderApp({ state });
    await waitFor(() => expect(screen.getAllByTestId('host-row')).toHaveLength(2));
    await user.selectOptions(screen.getByRole('combobox', { name: 'Rescue system' }), 'the move there failed');
    await waitFor(() => expect(screen.getAllByTestId('host-row')).toHaveLength(1));
    expect(router.state.location.search).toBe('?rescue=MoveFailed');
    expect(screen.getByTestId('phase-words')).toHaveTextContent('the move to the rescue system failed');
    expect(screen.getByRole('button', { name: 'Remove filter Rescue system the move there failed' })).toBeInTheDocument();
  });
});

describe('the moves of a selection that wait for their turn', () => {
  it('are withdrawn at one place, once somebody confirms it, and no other move', async () => {
    const state = requiredFleet([null, null, null]);
    const { user, queryClient } = renderApp({ state });
    await selectAll(user, 3);
    expect(bar().queryByRole('button', { name: 'Withdraw moves…' })).not.toBeInTheDocument();
    await user.click(bar().getByRole('button', { name: 'Make ready for an install…' }));
    await user.type(await screen.findByRole('textbox', { name: 'Type the number of servers 3 to confirm' }), '3');
    await waitFor(() => expect(screen.getByRole('button', { name: 'Make ready' })).toBeEnabled());
    await user.click(screen.getByRole('button', { name: 'Make ready' }));
    await screen.findByText('3 of 3 servers asked for.');
    await user.click(screen.getAllByRole('button', { name: 'Close' }).at(-1)!);
    takeUpOperation(state, 'default', fleetHost(1));
    await queryClient.invalidateQueries();
    state.requests.length = 0;

    await user.click(await waitFor(() => bar().getByRole('button', { name: 'Withdraw moves…' })));
    const dialog = within(await screen.findByRole('dialog', { name: 'Withdraw 2 moves to the rescue system?' }));
    expect(dialog.getByText(/They have not begun: the servers stay as they are\. What was decided about the disks stays, too\./)).toBeInTheDocument();
    expect(within(dialog.getByRole('list', { name: 'Hosts' })).getAllByRole('listitem').map((li) => li.textContent)).toEqual([
      `web-02 (${fleetHost(2)})`, `web-03 (${fleetHost(3)})`,
    ]);
    expect(dialog.getByRole('list', { name: 'Skipped hosts' })).toHaveTextContent('1 host skipped: no move there that waits');
    expect(mutations(state)).toEqual([]);
    await user.click(dialog.getByRole('button', { name: 'Withdraw' }));
    expect(await screen.findByText('Withdrew the move: 2 hosts')).toBeInTheDocument();
    expect(mutations(state).map((r) => r.path.replace(/actions\/[^?]+/, 'actions/…')).sort()).toEqual([
      `/api/v1/hosts/default/${fleetHost(2)}/actions/…?waiting=true`,
      `/api/v1/hosts/default/${fleetHost(3)}/actions/…?waiting=true`,
    ]);
    expect(hostIn(state, 1).lastOperation?.state).toBe('Running');
    await waitFor(() => expect(bar().queryByRole('button', { name: 'Withdraw moves…' })).not.toBeInTheDocument());
  });
});

describe('a move that waits, of a host that a cluster claimed since', () => {
  const consumer = { apiVersion: 'infrastructure.cluster.x-k8s.io/v1beta2', kind: 'MeshiMachine', namespace: 'default', name: 'md-0-abc' };
  const claimedOne = () => {
    const state = requiredFleet([null, null]);
    for (const n of [1, 2]) restartedAt(state, hostIn(state, n), '2026-12-12T03:10:00Z');
    Object.assign(hostIn(state, 2), { consumer, phase: 'Claimed' });
    return state;
  };

  it('is withdrawn with hosts.force only, and the others without', async () => {
    const state = claimedOne();
    const { user } = renderApp({ state, overrides: [holding('hosts.operate', 'hosts.update')] });
    await selectAll(user, 2);
    await user.click(bar().getByRole('button', { name: 'Withdraw moves…' }));
    const dialog = within(await screen.findByRole('dialog', { name: 'Withdraw the move to the rescue system?' }));
    expect(dialog.getByRole('list', { name: 'Skipped hosts' })).toHaveTextContent(/^1 claimed host skipped: no permission hosts\.force/);
    await user.click(dialog.getByRole('button', { name: 'Withdraw' }));
    expect(await screen.findByText('Withdrew the move: 1 host')).toBeInTheDocument();
    expect(mutations(state)).toHaveLength(1);
    expect(mutations(state)[0]!.path).toContain(fleetHost(1));
  });

  it('is withdrawn with the others by whoever has it', async () => {
    const state = claimedOne();
    const { user } = renderApp({ state });
    await selectAll(user, 2);
    await user.click(bar().getByRole('button', { name: 'Withdraw moves…' }));
    const dialog = within(await screen.findByRole('dialog', { name: 'Withdraw 2 moves to the rescue system?' }));
    await user.click(dialog.getByRole('button', { name: 'Withdraw' }));
    expect(await screen.findByText('Withdrew the move: 2 hosts')).toBeInTheDocument();
  });
});

describe('a server that restarted, and that meshi is to move back by itself', () => {
  const restarted = () => {
    const state = requiredFleet([null, null]);
    restartedAt(state, hostIn(state, 1), '2026-12-12T03:10:00Z');
    return state;
  };

  it('is moved with the others: that takes the place of the move that waits', async () => {
    const state = restarted();
    const { user } = renderApp({ state });
    await selectAll(user, 2);
    await user.click(bar().getByRole('button', { name: 'Make ready for an install…' }));
    const dialog = within(await screen.findByRole('dialog', { name: 'Make 2 servers ready for an install?' }));
    const [first, second] = dialog.getAllByTestId('make-ready-server');
    expect(first).toHaveTextContent('It restarted while it waited there. This takes the place of the move back that meshi asked for by itself.');
    expect(second).not.toHaveTextContent('It restarted');
    expect(dialog.getByTestId('make-ready-queue')).not.toHaveTextContent(/before them/);
    await user.type(dialog.getByRole('textbox', { name: 'Type the number of servers 2 to confirm' }), '2');
    await waitFor(() => expect(dialog.getByRole('button', { name: 'Make ready' })).toBeEnabled());
    await user.click(dialog.getByRole('button', { name: 'Make ready' }));
    expect(await screen.findByText('2 of 2 servers asked for.')).toBeInTheDocument();
    await waitFor(() => expect(hostIn(state, 1).lastOperation ?? state.operationRequests[`default/${fleetHost(1)}`]).toMatchObject({ requestedBy: 'token:admin' }));
  });

  it('is not moved back either once that move is withdrawn, and the list says so', async () => {
    const state = restarted();
    const { user } = renderApp({ state });
    await selectAll(user, 2);
    await user.click(bar().getByRole('button', { name: 'Make ready for an install…' }));
    const dialog = within(await screen.findByRole('dialog', { name: 'Make 2 servers ready for an install?' }));
    await user.type(dialog.getByRole('textbox', { name: 'Type the number of servers 2 to confirm' }), '2');
    await waitFor(() => expect(dialog.getByRole('button', { name: 'Make ready' })).toBeEnabled());
    await user.click(dialog.getByRole('button', { name: 'Make ready' }));
    await user.click(await screen.findByRole('button', { name: 'Withdraw the 2 that wait' }));
    expect(await screen.findByText('2 of 2 servers asked for, 2 withdrawn.')).toBeInTheDocument();
    const [first, second] = screen.getAllByTestId('moves-server');
    expect(first).toHaveTextContent('Asked for and withdrawn: it stays as it is. meshi does not move it back by itself any more.');
    expect(second).toHaveTextContent(/Asked for and withdrawn: it stays as it is\.$/);
  });

  it('is not moved back once somebody withdraws the moves of a selection, or switches its servers: the dialogs say so', async () => {
    const state = restarted();
    const { user } = renderApp({ state });
    await selectAll(user, 2);
    await user.click(bar().getByRole('button', { name: 'Withdraw moves…' }));
    const withdraw = within(await screen.findByRole('dialog', { name: 'Withdraw the move to the rescue system?' }));
    expect(withdraw.getByTestId('ends-returns')).toHaveTextContent('It does not ask again: its old system runs, and you decide.');
    await user.click(withdraw.getByRole('button', { name: 'Cancel' }));
    await user.click(bar().getByRole('button', { name: 'Leave alone…' }));
    expect(within(await screen.findByRole('dialog')).getByTestId('ends-returns')).toHaveTextContent('meshi does not move 1 of them back to the rescue system by itself then.');
    await user.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Cancel' }));
    await user.click(bar().getByRole('button', { name: 'Power' }));
    await user.click(await screen.findByRole('menuitem', { name: /Reboot…/ }));
    expect(within(await screen.findByRole('dialog')).getByTestId('ends-returns')).toHaveTextContent('meshi does not move 1 of them back to the rescue system by itself then.');
    expect(mutations(state)).toEqual([]);
  });
});

describe('checking a selection again', () => {
  it('asks for those that wait in the rescue system or did, and names the others', async () => {
    const state = requiredFleet([null, 'empty', null, null], (_, i) => {
      if (i === 1) return { rescue: rescue() };
      if (i === 2) return { rescue: rescue({ state: 'NoAnswer' }) };
      return i === 3 ? { rescue: rescue({ state: 'NotThere', runs: 'Leaving' }) } : {};
    });
    const { user } = renderApp({ state });
    await selectAll(user, 4);
    await user.click(bar().getByRole('button', { name: 'Check again' }));
    expect(await screen.findByText('Check again: 3 hosts')).toBeInTheDocument();
    expect(screen.getByText('1 host skipped: not in the rescue system before, or busy')).toBeInTheDocument();
    expect(mutations(state).map((r) => [r.path, r.body]).sort()).toEqual([2, 3, 4].map((n) => [`/api/v1/hosts/default/${fleetHost(n)}/actions`, { action: 'inspect' }]));
  });

  it('is not offered where none of them ever was there', async () => {
    const { user } = renderApp({ state: requiredFleet([null, null]) });
    await selectAll(user, 2);
    expect(bar().queryByRole('button', { name: 'Check again' })).not.toBeInTheDocument();
  });
});
