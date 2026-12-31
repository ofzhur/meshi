// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { screen, waitFor, within } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { describe, expect, it } from 'vitest';
import type { DiskPlanRequest, DisksSummary, HostDetail, HostDisks, Operation, Permission, Session } from '../../api/types';
import { SHUTDOWN_HELP } from '../../lib/shutdown';
import { acquisitionSetting, installEntry, ONE_STEP, rescue } from '../../test/fixtures';
import { createMockState, mutations, syncAcquisition, VIEWER_TOKEN, type MockState } from '../../test/mockApi';
import { mockDecision, mockPlan, noteDisks } from '../../test/mockDisks';
import { renderApp } from '../../test/render';

const ROBOT = 'robot-main-2345678';
const KEY = `default/${ROBOT}`;
const MAY = 'Reset it if it does not shut down within 5 minutes. What it has not written yet is lost.';
const MUST = 'Reset it without a shutdown. What it has not written yet is lost.';
const ASKED =
  'worker-07 was asked to shut down, and still ran 15 minutes later. Shut it down yourself and try again, or allow the reset; cleanup: done';
const RUNS_ON =
  `${ASKED}; the server did not go off, and runs on: meshi does not watch it any more, so whoever shuts it down now starts it as well, or tries again`;
const REFUSED =
  'the provider does not say whether worker-07 is on, so meshi cannot see whether its system shuts down: nothing was armed, and the server runs on. Allow the reset, which loses what that system has not written yet, or decide first that everything on its disks may be erased; cleanup: done';

const hostOf = (state: MockState): HostDetail => state.hosts.find((h) => h.name === ROBOT) as HostDetail;

/** The robot host with these fields of its own. */
function stateWith(over: Partial<HostDetail>): MockState {
  const state = createMockState();
  Object.assign(hostOf(state), over);
  return state;
}

/** An acquisition through the rescue system of the robot host, at this step or its end. */
function acquisition(over: Partial<Operation>): Operation {
  return {
    ...ONE_STEP, id: '7777777777777777', action: 'acquire-rescue', state: 'Running', message: '', requestedBy: 'user:anna',
    requestedAt: '2026-12-12T14:01:00Z', startedAt: '2026-12-12T14:01:00Z', finishedAt: null, ...over,
  };
}

const failed = (message: string) => acquisition({ state: 'Failed', message, finishedAt: '2026-12-12T14:33:00Z' });

/** A session that holds exactly these permissions in all namespaces. */
const holding = (...permissions: Permission[]) =>
  http.get('*/api/v1/session', () =>
    HttpResponse.json<Session>({
      principal: { name: 'token:admin', kind: 'Token', method: 'token', mfa: false, authTime: null },
      session: null,
      permissions: { '*': ['inventory.read', ...permissions] },
      roles: [],
    }),
  );

/** Opens the dialog Acquire through rescue… of the robot host from its menu. */
async function openDialog(state: MockState) {
  const r = renderApp({ path: `/hosts/default/${ROBOT}`, state });
  await r.user.click(await screen.findByRole('button', { name: 'More actions' }));
  await r.user.click(await screen.findByRole('menuitem', { name: /^Acquire through rescue…/ }));
  const element = screen.getByRole('dialog', { name: 'Acquire worker-07 through the rescue system?' });
  return { ...r, element, dialog: within(element) };
}

const bodies = (state: MockState) => mutations(state).map((r) => r.body);

/** Types the host's name, and asks for the operation. */
async function ask({ user, dialog }: Awaited<ReturnType<typeof openDialog>>) {
  await user.type(dialog.getByRole('textbox'), `${ROBOT}{Enter}`);
  await screen.findByText('Acquire through rescue requested');
}

describe('the box that allows a reset', () => {
  it('is off at first, and then nothing is asked for but what becomes of the server', async () => {
    const state = createMockState();
    const opened = await openDialog(state);
    const box = opened.dialog.getByRole('checkbox', { name: MAY });
    expect(box).not.toBeChecked();
    expect(box).not.toBeRequired();
    expect(box).toHaveAccessibleDescription('Without this, a server that is still on after 15 minutes runs on, and the operation fails.');
    await ask(opened);
    expect(bodies(state)).toEqual([{ action: 'acquire-rescue', confirm: ROBOT, params: { then: 'back' } }]);
  });

  it('allows it once it is ticked, with either way for the server afterwards', async () => {
    const state = createMockState();
    const opened = await openDialog(state);
    await opened.user.click(opened.dialog.getByText(MAY));
    await opened.user.click(opened.dialog.getByRole('radio', { name: /^Leave it in the rescue system/ }));
    expect(opened.dialog.getByRole('checkbox', { name: MAY })).toBeChecked();
    await ask(opened);
    expect(bodies(state)).toEqual([{ action: 'acquire-rescue', confirm: ROBOT, params: { then: 'wait', hard: 'true' } }]);
  });

  it.each([
    ['a server that is off', stateWith({ power: 'off' }), 'The server is off, so there is nothing to shut down'],
    ['one that waits in the rescue system', stateWith({ rescue: rescue() }), 'The server runs a rescue system, so there is nothing to shut down'],
  ])('is not there for %s', async (_, state, says) => {
    const opened = await openDialog(state);
    expect(opened.dialog.queryByRole('checkbox')).not.toBeInTheDocument();
    expect(opened.dialog.getByTestId('rescue-steps')).toHaveTextContent(says);
    await ask(opened);
    expect(bodies(state)).toEqual([{ action: 'acquire-rescue', confirm: ROBOT, params: { then: 'back' } }]);
  });

  it('is not there where everything on the disks may be erased, and the dialog says that meshi resets it', async () => {
    const state = createMockState();
    const wish: DiskPlanRequest = { way: 'erase', allow: 'anything' };
    const kept: HostDisks = {
      host: ROBOT, resourceVersion: '1', survey: null, reason: '', decision: null, lastCheck: null, written: null, afterwards: null, condition: null, nothingToLose: false,
    };
    kept.decision = mockDecision(mockPlan(hostOf(state), kept, wish), wish, 'user:anna', false, '');
    state.disks[KEY] = kept;
    noteDisks(hostOf(state), kept);
    const opened = await openDialog(state);
    await waitFor(() => expect(opened.dialog.queryByRole('checkbox')).not.toBeInTheDocument());
    expect(opened.dialog.getByTestId('rescue-steps')).toHaveTextContent(
      'If it does not shut down within 5 minutes, meshi resets it, as everything on its disks may be erased.',
    );
    await ask(opened);
    expect(bodies(state)).toEqual([{ action: 'acquire-rescue', confirm: ROBOT, params: { then: 'back' } }]);
  });

  it('comes with a word about a server whose disks looked empty: one that answers nothing is reset at once', async () => {
    const state = createMockState();
    const host = hostOf(state);
    host.disks = { ...(host.disks as DisksSummary), word: 'blank', at: '2026-12-01T12:00:00Z' };
    const opened = await openDialog(state);
    expect(opened.dialog.getByRole('checkbox', { name: MAY })).not.toBeChecked();
    expect(opened.dialog.getByTestId('rescue-steps')).toHaveTextContent(/Its disks looked empty at the last look \(.+\)\. If nothing answers there now, meshi resets it at once, without a shutdown/);
    // An install that began since may have written a system.
    host.installs = [installEntry({ startedAt: '2026-12-02T12:00:00Z', state: 'Failed' })];
    await opened.queryClient.invalidateQueries();
    await waitFor(() => expect(opened.dialog.getByTestId('rescue-steps')).not.toHaveTextContent('looked empty'));
    expect(opened.dialog.getByTestId('rescue-steps')).toHaveTextContent('meshi asks its system to shut down');
  });

  it('has to be ticked where the ISP does not say whether the server is on, and the dialog says why', async () => {
    const state = stateWith({ power: 'unknown' });
    const opened = await openDialog(state);
    const { user, dialog } = opened;
    const box = dialog.getByRole('checkbox', { name: MUST });
    expect(box).not.toBeChecked();
    expect(box).toBeRequired();
    expect(box).toHaveAccessibleDescription(
      'The ISP does not say whether this server is on, so meshi cannot see whether it shuts down, and does not begin without this. Refresh asks the ISP again.',
    );
    expect(dialog.getByTestId('rescue-steps')).toHaveTextContent('meshi resets it into the rescue system without a shutdown');
    // Neither the button nor Enter goes on without it.
    await user.type(dialog.getByRole('textbox'), `${ROBOT}{Enter}`);
    expect(dialog.getByRole('button', { name: 'Acquire through rescue' })).toBeDisabled();
    expect(bodies(state)).toEqual([]);
    await user.click(box);
    await user.click(dialog.getByRole('button', { name: 'Acquire through rescue' }));
    await screen.findByText('Acquire through rescue requested');
    expect(bodies(state)).toEqual([{ action: 'acquire-rescue', confirm: ROBOT, params: { then: 'back', hard: 'true' } }]);
  });

  it('is not ticked for the other question, where the host changes while the dialog is open', async () => {
    const state = createMockState();
    const { user, dialog, queryClient } = await openDialog(state);
    await user.click(dialog.getByRole('checkbox', { name: MAY }));
    hostOf(state).power = 'unknown';
    await queryClient.invalidateQueries();
    expect(await dialog.findByRole('checkbox', { name: MUST })).not.toBeChecked();
    expect(dialog.getByRole('button', { name: 'Acquire through rescue' })).toBeDisabled();
  });
});

describe('the steps of an acquisition through the rescue system', () => {
  it.each([
    ['check', 1, 'step 1 of 7: checking that it can begin'],
    ['arm-rescue', 2, 'step 2 of 7: setting the next start to the rescue system'],
    ['shut-down', 3, 'step 3 of 7: shutting the server down'],
    ['enter-rescue', 4, 'step 4 of 7: starting the rescue system'],
    ['collect', 5, 'step 5 of 7: reading the hardware and the disks'],
    ['leave-rescue', 6, 'step 6 of 7: setting the next start to the disks'],
    ['stay', 7, 'step 7 of 7: leaving the server in the rescue system'],
    ['boot-back', 7, 'step 7 of 7: bringing the server back to its disks'],
    // of a later meshi
    ['polish', 7, 'step 7 of 7: polish'],
  ])('says in words where it is: %s', async (step, stepIndex, want) => {
    const state = stateWith({ lastOperation: acquisition({ step, stepIndex, stepCount: 7 }) });
    renderApp({ path: `/hosts/default/${ROBOT}`, state });
    const shown = await screen.findByTestId('operation-step');
    expect(shown.textContent).toBe(want);
    expect(shown).toHaveAttribute('title', step);
  });

  it('says before a cancel that the server may go off all the same', async () => {
    const state = stateWith({ lastOperation: acquisition({ step: 'shut-down', stepIndex: 3, stepCount: 7 }) });
    const { user } = renderApp({ path: `/hosts/default/${ROBOT}`, state });
    await user.click(await screen.findByRole('button', { name: 'Cancel…' }));
    const dialog = screen.getByRole('dialog', { name: 'Cancel Acquire through rescue?' });
    expect(dialog).toHaveTextContent('Acquire through rescue stops after its current step (shutting the server down) and runs its cleanup');
    expect(within(dialog).getByTestId('cancel-acquire-rescue')).toHaveTextContent(
      'The server may have been asked to shut down already, and that cannot be taken back. meshi watches it for up to 30 minutes after that, and starts it from its disks if it goes off.',
    );
  });
});

describe('the end of a server that did not go off', () => {
  const open = async (op: Operation, opts: Parameters<typeof renderApp>[0] = {}, over: Partial<HostDetail> = {}) => {
    const state = stateWith({ lastOperation: op, ...over });
    const r = renderApp({ path: `/hosts/default/${ROBOT}`, state, ...opts });
    await screen.findByTestId('last-operation');
    return { ...r, state };
  };

  it.each([
    ['runs on', RUNS_ON, 'runs', 'The server did not shut down, and runs on.', /shut it down yourself, for example with systemctl poweroff.*tick the box that allows a reset/],
    ['went off late', `${ASKED}; the server went off, and its own system runs again`, 'again', 'The server shut down too late. Its own system runs again.', /shut it down yourself/],
    [
      'went off late and is silent',
      `${ASKED}; the server was started from its disks, and does not answer yet`,
      'quiet',
      'The server shut down too late. meshi started it from its disks, and it does not answer yet.',
      /^If it stays silent, look at it at the ISP/,
    ],
    ['is off', `${ASKED}; the server is off: switch it on, or try again`, 'off', 'The server is off.', /^Try again: there is nothing to shut down now\. Or switch it on/],
    [
      'may be off',
      `${ASKED}; the server may be off: look at it at its provider, and switch it on there if it is`,
      'unsure',
      'Nobody knows whether the server is off.',
      /^Look at it at the ISP.*If it is off, switch it on there: /,
    ],
    ['was not asked to', REFUSED, 'refused', 'The server was not asked to shut down, and runs on.', /^Stop what writes on it, such as a database\. Then try again/],
  ])('says what holds and what to do: it %s', async (_, message, kind, heading, advice) => {
    await open(failed(message), {}, { power: kind === 'off' ? 'off' : 'on' });
    const end = screen.getByTestId('shutdown-end');
    expect(end).toHaveAttribute('data-kind', kind);
    expect(within(end).getByTestId('shutdown-end-heading').textContent).toBe(heading);
    expect(within(end).getAllByRole('listitem').map((li) => li.textContent).join(' ')).toMatch(advice);
    expect(within(end).getByRole('link', { name: 'A server that does not shut down' })).toHaveAttribute('href', SHUTDOWN_HELP);
    // What meshi says itself stays there.
    expect(screen.getByTestId('last-operation')).toHaveTextContent(message);
  });

  it('does not say that the server is off once the ISP says that it is on', async () => {
    const { state, queryClient } = await open(failed(`${ASKED}; the server is off: switch it on, or try again`), {}, { power: 'off' });
    expect(screen.getByTestId('shutdown-end-heading').textContent).toBe('The server is off.');
    hostOf(state).power = 'on';
    await queryClient.invalidateQueries();
    await waitFor(() => expect(screen.queryByTestId('shutdown-end')).not.toBeInTheDocument());
  });

  it('opens the dialog again', async () => {
    const { user, state } = await open(failed(RUNS_ON));
    await user.click(screen.getByRole('button', { name: 'Try again…' }));
    const dialog = within(screen.getByRole('dialog', { name: 'Acquire worker-07 through the rescue system?' }));
    expect(dialog.getByRole('checkbox', { name: MAY })).not.toBeChecked();
    await user.click(dialog.getByRole('checkbox', { name: MAY }));
    await user.type(dialog.getByRole('textbox'), `${ROBOT}{Enter}`);
    await screen.findByText('Acquire through rescue requested');
    expect(bodies(state)).toEqual([{ action: 'acquire-rescue', confirm: ROBOT, params: { then: 'back', hard: 'true' } }]);
  });

  it('has the server stay in the rescue system where its account wants it there', async () => {
    const state = stateWith({ lastOperation: failed(RUNS_ON), acquisition: { state: 'acquired', message: '', arrival: '' } });
    state.accounts.find((a) => a.name === 'robot-main')!.acquisition = acquisitionSetting({ enabled: true }, { required: true });
    syncAcquisition(state, 'default', 'robot-main');
    const { user } = renderApp({ path: `/hosts/default/${ROBOT}`, state });
    await user.click(await screen.findByRole('button', { name: 'Try again…' }));
    const dialog = within(screen.getByRole('dialog', { name: 'Make worker-07 ready for an install?' }));
    // One box, about the reset: what the account's setting says beside it asks for nothing.
    expect(dialog.getAllByRole('checkbox')).toEqual([dialog.getByRole('checkbox', { name: MAY })]);
    await user.click(dialog.getByRole('checkbox', { name: MAY }));
    await user.type(dialog.getByRole('textbox'), `${ROBOT}{Enter}`);
    await screen.findByText('Acquire through rescue requested');
    expect(bodies(state)).toEqual([{ action: 'acquire-rescue', confirm: ROBOT, params: { then: 'wait', hard: 'true' } }]);
  });

  it.each([
    ['a viewer', { token: VIEWER_TOKEN }],
    ['who may operate the host only', { overrides: [holding('hosts.operate')] }],
    ['who may change it only', { overrides: [holding('hosts.update')] }],
  ])('has no button for %s', async (_, opts) => {
    await open(failed(RUNS_ON), opts);
    expect(screen.getByTestId('shutdown-end')).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Try again…' })).not.toBeInTheDocument();
  });

  it('has a button for who may do both, and none on an archived host or a claimed one', async () => {
    const op = failed(RUNS_ON);
    const first = await open(op, { overrides: [holding('hosts.operate', 'hosts.update')] });
    expect(screen.getByRole('button', { name: 'Try again…' })).toBeEnabled();
    first.unmount();
    const archived = await open(op, {}, {
      phase: 'Archived',
      archive: { reason: '', archivedBy: 'user:anna', archivedAt: '2026-12-12T15:30:00Z', price: null, since: null, sinceSource: 'firstSeen' },
    });
    expect(screen.queryByRole('button', { name: 'Try again…' })).not.toBeInTheDocument();
    archived.unmount();
    await open(op, {}, {
      phase: 'Claimed',
      consumer: { apiVersion: 'infrastructure.cluster.x-k8s.io/v1beta2', kind: 'MeshiMachine', namespace: 'default', name: 'md-0-abc' },
    });
    expect(screen.getByTestId('shutdown-end')).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Try again…' })).not.toBeInTheDocument();
  });

  it('says while meshi still watches the server not to shut it down now', async () => {
    await open(
      acquisition({
        step: 'boot-back', stepIndex: 2, stepCount: 2, cleanup: true,
        progress: 'the server was asked to shut down: meshi watches it until 14:32 UTC, and starts it again if it goes off',
      }),
    );
    expect(screen.getByTestId('operation-step').textContent).toBe('cleaning up, 2 of 2: bringing the server back to its disks');
    expect(screen.getByTestId('shutdown-watched')).toHaveTextContent('Do not shut it down now: meshi starts it again. Wait until this has ended.');
    expect(screen.queryByTestId('shutdown-end')).not.toBeInTheDocument();
  });

  it('is not there after any other end', async () => {
    await open(failed('the rescue system did not come up within 15 minutes; cleanup: done'));
    expect(screen.queryByTestId('shutdown-end')).not.toBeInTheDocument();
  });
});
