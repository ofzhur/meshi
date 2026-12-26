// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { screen, waitFor, within } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { HostDetail, HostRescue, Operation, Permission, Session } from '../../api/types';
import { acquisitionSetting, hold, looked, rescue } from '../../test/fixtures';
import { createMockState, mutations, syncAcquisition, takeUpOperation, VIEWER_TOKEN, type MockState } from '../../test/mockApi';
import { mockDecision, mockPlan, noteDisks } from '../../test/mockDisks';
import { renderApp } from '../../test/render';

const ROBOT = 'robot-main-2345678';
const KEY = `default/${ROBOT}`;
const SILENT = "nothing answers there: it may be off, or out of meshi's reach";
const LEFT =
  'a restart into the rescue system that anna asked for failed, and left it in the rescue system that it had started: make it ready again, or start it from its disks';
const UNKNOWN =
  'a restart into the rescue system that anna asked for failed, and nothing answers there: look at it at its provider, and check again';
const ASKED = 'anna asked to reboot it, and the ISP took that: check again whether it still waits';
const BUTTONS = ['Install OS…', 'Check again', 'Start from its disks…'];
const MAKE_READY = 'Make ready for an install…';

const hostOf = (state: MockState): HostDetail => state.hosts.find((h) => h.name === ROBOT) as HostDetail;

/** The robot host, whose server somebody left in the rescue system. */
function waitingState(r: Partial<HostRescue> = {}): MockState {
  const state = createMockState();
  hostOf(state).rescue = rescue(r);
  return state;
}

/** An install of anna's under way, before it wrote. */
function operation(o: Partial<Operation> = {}): Operation {
  return {
    id: '7q2t9k3x1m5a8', action: 'install', state: 'Running', message: '', requestedBy: 'user:anna', requestedAt: '2026-12-12T09:55:00Z',
    startedAt: '2026-12-12T09:55:00Z', finishedAt: null, step: 'enter-provider-rescue', stepIndex: 4, stepCount: 13, progress: '', cleanup: false, ...o,
  };
}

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

/** Opens the host's page and its panel, once the account was read. */
async function open(state: MockState, opts: Parameters<typeof renderApp>[0] = {}) {
  const r = renderApp({ path: `/hosts/default/${ROBOT}`, state, ...opts });
  const element = await screen.findByTestId('rescue-panel');
  await waitFor(() => expect(state.requests.some((q) => q.path === '/api/v1/accounts?namespace=default')).toBe(true));
  return { ...r, element, panel: within(element) };
}

const buttons = (panel: Pick<typeof screen, 'queryAllByRole'>) => panel.queryAllByRole('button').map((b) => b.textContent);

/** Carries the host's request to its end, and has the page read the host again. */
async function carry(state: MockState, queryClient: Awaited<ReturnType<typeof open>>['queryClient'], end: Operation['state'] = 'Succeeded') {
  await waitFor(() => expect(state.operationRequests[KEY]).toBeDefined());
  takeUpOperation(state, 'default', ROBOT, end);
  await queryClient.invalidateQueries();
}

beforeEach(() => void vi.useFakeTimers({ toFake: ['Date'], now: new Date('2026-12-12T10:00:00Z') }));
afterEach(() => void vi.useRealTimers());

describe('the panel Rescue system', () => {
  it('is not there for a server that nobody left there', async () => {
    renderApp({ path: `/hosts/default/${ROBOT}` });
    await screen.findByRole('heading', { level: 1, name: 'worker-07' });
    expect(screen.queryByTestId('rescue-panel')).not.toBeInTheDocument();
    // It is Available all the same: nobody is to take it for ready.
    expect(screen.getByTestId('phase-words')).toHaveTextContent('runs its own system');
  });

  it('says of one that is ready since when, who asked, what that means and when meshi got in', async () => {
    const { element, panel } = await open(waitingState());
    expect(panel.getByTestId('rescue-state')).toHaveTextContent('ready');
    expect(panel.getByTestId('rescue-said')).toHaveTextContent('Ready for an install since 12 Dec 09:15, asked for by anna.');
    expect(element).toHaveTextContent('An install starts from there, without a restart before it.');
    expect(element).toHaveTextContent('Whoever has the account\'s key gets in as root; password logins are off. After a restart it starts from its disks.');
    expect(panel.getByTestId('rescue-checked')).toHaveTextContent(/^meshi checks every 10 minutes\. The last login there that it noted was .+ ago\.$/);
    expect(panel.getByTestId('rescue-checked').querySelector('time')).toHaveAttribute('datetime', rescue().readyAt);
    expect(buttons(panel)).toEqual(BUTTONS);
    for (const b of panel.getAllByRole('button')) expect(b).toBeEnabled();
  });

  it('is where the words beside the phase lead', async () => {
    const { user } = await open(waitingState());
    const words = screen.getByTestId('phase-words');
    expect(words).toHaveTextContent('ready in the rescue system');
    await user.click(words);
    expect(document.getElementById('rescue-system')).toHaveFocus();
    expect(document.getElementById('rescue-system')).toContainElement(screen.getByTestId('rescue-panel'));
  });

  it('says of one that does not answer what may be, and that meshi goes on looking', async () => {
    const { panel } = await open(waitingState({ state: 'NoAnswer', message: SILENT, since: '2026-12-12T09:50:00Z' }));
    expect(panel.getByTestId('rescue-state')).toHaveTextContent('does not answer');
    expect(panel.getByTestId('rescue-said')).toHaveTextContent(`${SILENT} (since 12 Dec 09:50)`);
    expect(panel.getByTestId('rescue-checked')).toHaveTextContent('meshi checks every 10 minutes');
    expect(buttons(panel)).toEqual([...BUTTONS, 'Make ready again…']);
    expect(screen.getByTestId('phase-words')).toHaveTextContent('does not answer in the rescue system');
  });

  it.each([
    ['shut down', {}, 'Its old system was shut down cleanly: the server was off before meshi started it there.'],
    ['shut down, and silent now', { state: 'NoAnswer', message: SILENT }, 'Its old system was shut down cleanly: the server was off before meshi started it there.'],
    ['cut off', { clean: false }, 'Its old system was cut off while it ran. What it had not written yet is lost.'],
    ['nobody knows', { clean: null }, 'meshi does not know whether its old system shut down or was cut off.'],
  ] as const)('says how the old system ended: %s', async (_, r, want) => {
    const { panel } = await open(waitingState(r));
    expect(panel.getByTestId('rescue-clean').textContent).toBe(want);
  });

  it('says nothing of an old system where the disks look empty, or once the server has left', async () => {
    const state = waitingState();
    hostOf(state).disks = looked('empty').summary;
    const first = await open(state);
    expect(first.panel.queryByTestId('rescue-clean')).not.toBeInTheDocument();
    first.unmount();
    const { panel } = await open(waitingState({ state: 'NotThere', message: 'it restarted: its own system runs again', by: '' }));
    expect(panel.queryByTestId('rescue-clean')).not.toBeInTheDocument();
  });

  /** Has the key of the host's account be another one than the one that the rescue system lets in; none for has false. */
  function otherKey(state: MockState, has = true): MockState {
    const a = state.accounts.find((x) => x.name === 'robot-main')!;
    a.acquisition = acquisitionSetting({}, { openToOldKey: [ROBOT] });
    if (!has) a.inspection = null;
    return state;
  }

  it('says of one that is ready for an older key of the account whom it lets in, and offers the ways out of that', async () => {
    const { user, element, panel } = await open(otherKey(waitingState()));
    await waitFor(() => expect(panel.getByTestId('rescue-state')).toHaveTextContent('lets the old key in'));
    expect(panel.getByTestId('rescue-said')).toHaveTextContent('In the rescue system since 12 Dec 09:15, asked for by anna.');
    expect(element).toHaveTextContent(
      'The account has another key since. This rescue system lets the old one in as root, and not the new one, until the server restarts.',
    );
    expect(element).not.toHaveTextContent("Whoever has the account's key");
    expect(buttons(panel)).toEqual(['Check again', 'Start from its disks…', 'Make ready again…']);
    await user.click(panel.getByRole('button', { name: 'Make ready again…' }));
    expect(screen.getByRole('dialog', { name: 'Make worker-07 ready for an install?' })).toBeInTheDocument();
  });

  it('names no new key where the account has none', async () => {
    const { element, panel } = await open(otherKey(waitingState(), false));
    await waitFor(() => expect(panel.getByTestId('rescue-state')).toHaveTextContent('lets the old key in'));
    expect(element).toHaveTextContent('The account has no key any more. This rescue system lets the one that it had in as root, until the server restarts.');
    expect(element).not.toHaveTextContent('new one');
  });

  it('says of one that left it how, and offers a check and the way back there', async () => {
    const { panel } = await open(waitingState({ state: 'NotThere', message: 'it restarted: its own system runs again', by: '' }));
    expect(panel.getByTestId('rescue-state')).toHaveTextContent('not there');
    expect(panel.getByTestId('rescue-said')).toHaveTextContent('it restarted: its own system runs again (since 12 Dec 09:15)');
    expect(panel.getByTestId('rescue-checked')).toHaveTextContent(
      'meshi does not look by itself any more. Check again looks whether the server is there after all.',
    );
    expect(buttons(panel)).toEqual(['Check again', MAKE_READY]);
    expect(screen.getByTestId('phase-words')).toHaveTextContent('runs its own system');
  });

  it('offers to start one from its disks that a rescue system still runs on, though it is not ready there', async () => {
    const message = "it still runs that rescue system, which refuses the account's key now";
    const { panel } = await open(waitingState({ state: 'NotThere', message, runs: 'Rescue', by: '' }));
    expect(panel.getByTestId('rescue-said')).toHaveTextContent(message);
    expect(panel.getByTestId('rescue-checked')).toHaveTextContent('meshi does not look by itself any more. Check again looks there once more.');
    expect(buttons(panel)).toEqual(['Check again', 'Start from its disks…', 'Make ready again…']);
  });

  it.each([
    'the account has another key now: the rescue system there lets the old one in until the server restarts',
    'meshi cannot log in to that rescue system any more: secret robot-main-ssh has no ssh-privatekey',
  ])("says of one that only the account's key is missing for that meshi goes on looking: %s", async (message) => {
    // (the account has the key again by now, or nobody knows which one it has)
    const { panel } = await open(waitingState({ state: 'NotThere', message, runs: 'Rescue', by: '' }));
    expect(panel.getByTestId('rescue-checked')).toHaveTextContent(
      /^meshi looks every 10 minutes, and logs in there once the account has the key again that this rescue system lets in\. Check again looks there once more\.$/,
    );
    expect(buttons(panel)).toEqual(['Check again', 'Start from its disks…', 'Make ready again…']);
  });

  it('says of one that is not ready there and may let an older key in that meshi goes on looking', async () => {
    const { panel } = await open(otherKey(waitingState({ state: 'NotThere', message: 'the account has another key now', runs: 'Rescue', by: '' })));
    await waitFor(() =>
      expect(panel.getByTestId('rescue-checked')).toHaveTextContent(
        "It may still let the account's old key in: meshi looks every 10 minutes whether another system runs, without a login. Check again looks there once more.",
      ),
    );
    expect(panel.getByTestId('rescue-state')).toHaveTextContent('not there');
    expect(panel.getByTestId('rescue-checked')).not.toHaveTextContent('any more');
  });

  it('offers to start one from its disks of which nobody knows which system it runs', async () => {
    const { panel } = await open(waitingState({ state: 'NotThere', message: UNKNOWN, runs: 'Unknown' }));
    expect(panel.getByTestId('rescue-said')).toHaveTextContent(UNKNOWN);
    expect(panel.getByTestId('rescue-checked')).toHaveTextContent('meshi does not look by itself any more. Check again looks there once more.');
    expect(buttons(panel)).toEqual(['Check again', 'Start from its disks…', MAKE_READY]);
    expect(screen.getByTestId('phase-words')).toHaveTextContent('may be in the rescue system');
  });

  it('offers a check of one that somebody asked to restart', async () => {
    const { panel } = await open(waitingState({ state: 'NotThere', message: ASKED, runs: 'Leaving' }));
    expect(panel.getByTestId('rescue-said')).toHaveTextContent(ASKED);
    expect(panel.getByTestId('rescue-checked')).toHaveTextContent('meshi does not look by itself any more. Check again looks whether it left the rescue system.');
    expect(buttons(panel)).toEqual(['Check again', MAKE_READY]);
  });

  it.each([LEFT, UNKNOWN, 'an install runs, asked for by anna'])('goes by what the host says, not by its message: %s', async (message) => {
    const { panel } = await open(waitingState({ state: 'NotThere', message }));
    expect(buttons(panel)).toEqual(['Check again', MAKE_READY]);
    expect(panel.getByTestId('rescue-checked')).toHaveTextContent('Check again looks whether the server is there after all.');
  });

  it("shows a later meshi's state by its word", async () => {
    const { panel } = await open(waitingState({ state: 'Parked', message: 'it is parked' }));
    expect(panel.getByTestId('rescue-state')).toHaveTextContent('Parked');
    expect(panel.getByTestId('rescue-said')).toHaveTextContent('it is parked');
    expect(buttons(panel)).toEqual(['Check again', MAKE_READY]);
  });

  it.each([
    ['a paused account', (s: MockState) => void (s.accounts.find((a) => a.name === 'robot-main')!.paused = true), 'while its account is paused'],
    ['a server that is not listed', (s: MockState) => void Object.assign(hostOf(s), { phase: 'Missing' }), 'while its account does not list it'],
  ])('says that meshi does not look at it: %s', async (_, change, want) => {
    const state = waitingState();
    change(state);
    const { panel } = await open(state);
    await waitFor(() => expect(panel.getByTestId('rescue-checked')).toHaveTextContent(`meshi does not look at it ${want}.`));
    expect(panel.getByTestId('rescue-checked')).not.toHaveTextContent('every 10 minutes');
  });

  it('has no buttons on an archived host', async () => {
    const state = waitingState();
    Object.assign(hostOf(state), {
      phase: 'Archived',
      archive: { reason: '', archivedBy: 'user:anna', archivedAt: '2026-12-12T09:30:00Z', price: null, since: null, sinceSource: 'firstSeen' },
    });
    const { panel } = await open(state);
    expect(panel.getByTestId('rescue-checked')).toHaveTextContent('meshi does not look at the server of an archived host.');
    expect(buttons(panel)).toEqual([]);
  });

  it.each(['Held', 'Claimed'] as const)('does not offer to make a server ready that is somebody\'s: %s', async (phase) => {
    const state = waitingState({ state: 'NotThere', message: 'it restarted: its own system runs again', by: '' });
    const consumer = { apiVersion: 'infrastructure.cluster.x-k8s.io/v1beta2', kind: 'MeshiMachine', namespace: 'default', name: 'md-0-abc' };
    Object.assign(hostOf(state), phase === 'Held' ? { phase, hold: hold() } : { phase, consumer });
    const { panel } = await open(state);
    expect(buttons(panel)).toEqual(['Check again']);
  });

  it('says of one that is ready there that another move waits, and what for', async () => {
    const state = waitingState({ before: 1 });
    const why = '1 move an hour, as Robot allows 200 requests an hour and listing 40 servers takes 164 of them; the next starts at 14:05 UTC at the earliest';
    hostOf(state).lastOperation = operation({
      action: 'acquire-rescue', state: 'Pending', message: `1 move of the account is before it: ${why}`, startedAt: null, step: '', stepIndex: 0, stepCount: 0,
    });
    const { panel } = await open(state);
    expect(panel.getByTestId('rescue-state')).toHaveTextContent('ready');
    expect(panel.getByTestId('rescue-in-line')).toHaveTextContent(
      `Another move is asked for, and waits for its turn. Of the account's moves that wait, 1 move is before it: ${why}. Cancel…`,
    );
    // Nothing runs: what is in the way can be withdrawn.
    for (const b of panel.getAllByRole('button')) {
      expect(b).toBeDisabled();
      expect(b).toHaveAttribute('title', 'A move to the rescue system waits for its turn: cancel it first');
    }
  });

  it('is not there while a move waits that starts the server from its disks again, and nothing leads to it', async () => {
    const state = createMockState();
    const asked = operation({ action: 'acquire-rescue', state: 'Pending', startedAt: null, step: '', stepIndex: 0, stepCount: 0 });
    state.operationRequests[KEY] = asked;
    renderApp({ path: `/hosts/default/${ROBOT}`, state });
    await screen.findByRole('heading', { level: 1, name: 'worker-07' });
    expect(screen.queryByTestId('rescue-panel')).not.toBeInTheDocument();
    const words = screen.getByTestId('phase-words');
    expect(words).toHaveTextContent('runs its own system');
    expect(words).toHaveAttribute('title', 'nobody moved it to the rescue system yet');
    expect(words).not.toHaveAttribute('href');
  });

  it('says what is in the way of an install', async () => {
    const state = waitingState();
    Object.assign(hostOf(state), { phase: 'Held', hold: hold({ at: '2026-12-12T09:30:00Z' }) });
    const { panel } = await open(state);
    expect(panel.getByRole('button', { name: 'Install OS…' })).toBeDisabled();
    expect(panel.getByTestId('rescue-install-off')).toHaveTextContent('No install now: bob left worker-07 alone on 12 Dec: it is in use. Release it first.');
    expect(panel.getByRole('button', { name: 'Start from its disks…' })).toBeEnabled();
  });
});

describe('who may do what in the panel', () => {
  it('shows a viewer how the server stands, without a button', async () => {
    const { panel } = await open(waitingState({ state: 'NotThere', message: 'it restarted: its own system runs again' }), { token: VIEWER_TOKEN });
    expect(buttons(panel)).toEqual([]);
    expect(panel.getByTestId('rescue-checked')).toHaveTextContent(/^meshi does not look by itself any more\.$/);
  });

  it('offers the install to those who may install only', async () => {
    const { panel } = await open(waitingState(), { overrides: [holding('hosts.operate')] });
    expect(buttons(panel)).toEqual(['Check again', 'Start from its disks…']);
  });

  it('starts a claimed server from its disks with force only', async () => {
    const claimed = () => {
      const state = waitingState();
      const consumer = { apiVersion: 'infrastructure.cluster.x-k8s.io/v1beta2', kind: 'MeshiMachine', namespace: 'default', name: 'md-0-abc' };
      Object.assign(hostOf(state), { phase: 'Claimed', consumer });
      return state;
    };
    const first = await open(claimed(), { overrides: [holding('hosts.operate')] });
    const off = first.panel.getByRole('button', { name: 'Start from its disks…' });
    expect(off).toBeDisabled();
    expect(off).toHaveAttribute('title', expect.stringContaining('force needs the permission hosts.force'));
    first.unmount();

    const state = claimed();
    const { user, panel } = await open(state);
    await user.click(panel.getByRole('button', { name: 'Start from its disks…' }));
    const dialog = within(screen.getByRole('dialog', { name: 'Start worker-07 from its disks?' }));
    await user.click(dialog.getByRole('checkbox', { name: /claimed by MeshiMachine default\/md-0-abc/ }));
    await user.type(dialog.getByRole('textbox'), `${ROBOT}{Enter}`);
    await waitFor(() => expect(mutations(state).map((r) => r.body)).toEqual([{ action: 'reset', force: true }]));
  });

  it('says nothing of a check while an operation has the server restart: that says how it ends', async () => {
    const state = waitingState({ state: 'NotThere', message: 'an install runs, asked for by anna', runs: 'Unknown' });
    hostOf(state).lastOperation = operation();
    const { panel } = await open(state);
    expect(panel.getByTestId('rescue-said')).toHaveTextContent('an install runs, asked for by anna');
    expect(panel.queryByTestId('rescue-checked')).not.toBeInTheDocument();
    expect(buttons(panel)).toEqual(['Check again']);
  });
});

describe('what the panel asks for', () => {
  it('checks again with an inspect, and says that it answers', async () => {
    const state = waitingState({ state: 'NoAnswer', message: SILENT });
    const { user, panel, queryClient } = await open(state);
    await user.click(panel.getByRole('button', { name: 'Check again' }));
    expect(await screen.findByText('Check requested')).toBeInTheDocument();
    expect(mutations(state).map((r) => r.body)).toEqual([{ action: 'inspect' }]);
    for (const b of panel.getAllByRole('button')) {
      expect(b).toBeDisabled();
      expect(b).toHaveAttribute('title', 'An operation is running on this host');
    }
    expect(panel.queryByTestId('rescue-install-off')).not.toBeInTheDocument();
    await carry(state, queryClient);
    await waitFor(() => expect(panel.getByTestId('rescue-state')).toHaveTextContent('ready'));
    expect(screen.getAllByTestId('history-entry')[0]).toHaveTextContent('In the rescue system, asked by token:admin');
    expect(screen.getAllByTestId('history-entry')[0]).toHaveTextContent('it answers again: ready in the rescue system');
  });

  it('starts it from its disks with a reset, after it said what that means', async () => {
    const state = waitingState();
    const { user, panel, queryClient } = await open(state);
    await user.click(panel.getByRole('button', { name: 'Start from its disks…' }));
    const element = screen.getByRole('dialog', { name: 'Start worker-07 from its disks?' });
    const dialog = within(element);
    expect(element).toHaveTextContent('The old system starts again. The server is not ready for an install then.');
    expect(dialog.queryByTestId('leaves-rescue')).not.toBeInTheDocument();
    const confirm = dialog.getByRole('button', { name: 'Start from its disks' });
    expect(confirm).toBeDisabled();
    await user.type(dialog.getByRole('textbox', { name: `Type the host's object name ${ROBOT} to confirm` }), ROBOT);
    await user.click(confirm);
    expect(await screen.findByText('Start from its disks requested')).toBeInTheDocument();
    expect(mutations(state).map((r) => r.body)).toEqual([{ action: 'reset' }]);
    await carry(state, queryClient);
    await waitFor(() => expect(panel.getByTestId('rescue-state')).toHaveTextContent('not there'));
    expect(panel.getByTestId('rescue-said')).toHaveTextContent('token:admin reset it: it starts from its disks');
    expect(buttons(panel)).toEqual(['Check again', MAKE_READY]);
    expect(screen.getByTestId('phase-words')).toHaveTextContent('runs its own system');
    expect(screen.getAllByTestId('history-entry')[0]).toHaveTextContent('Left the rescue system');
  });

  it('starts one from its disks of which nobody knows which system it runs, and says that first', async () => {
    const state = waitingState({ state: 'NotThere', message: UNKNOWN, runs: 'Unknown' });
    const { user, panel, queryClient } = await open(state);
    await user.click(panel.getByRole('button', { name: 'Start from its disks…' }));
    const element = screen.getByRole('dialog', { name: 'Start worker-07 from its disks?' });
    expect(element).toHaveTextContent('meshi does not know which system the server runs: it may be the rescue system.');
    expect(element).toHaveTextContent('stop your databases first');
    expect(element).not.toHaveTextContent('The old system starts again.');
    await user.type(within(element).getByRole('textbox'), `${ROBOT}{Enter}`);
    await waitFor(() => expect(mutations(state).map((r) => r.body)).toEqual([{ action: 'reset' }]));
    await carry(state, queryClient);
    await waitFor(() => expect(panel.getByTestId('rescue-said')).toHaveTextContent('token:admin reset it: it starts from its disks'));
    expect(buttons(panel)).toEqual(['Check again', MAKE_READY]);
    // A check that logs in to its own system ends what was open.
    await user.click(panel.getByRole('button', { name: 'Check again' }));
    await carry(state, queryClient);
    await waitFor(() => expect(panel.getByTestId('rescue-said')).toHaveTextContent('it restarted: its own system runs again'));
    expect(panel.getByTestId('rescue-checked')).toHaveTextContent('Check again looks whether the server is there after all.');
  });

  it.each([
    ['a reset', 'reset', 'token:admin reset it: it starts from its disks'],
    ['a restart that its system may ignore', 'reboot', 'token:admin asked to reboot it, and the ISP took that: check again whether it still waits'],
  ] as const)('says who took one out that an operation had left there: %s', async (_, action, want) => {
    const state = waitingState({ state: 'NotThere', message: LEFT, runs: 'Rescue', readyAt: null });
    const { user, panel, queryClient } = await open(state);
    if (action === 'reset') await user.click(panel.getByRole('button', { name: 'Start from its disks…' }));
    else await user.click(screen.getByRole('button', { name: 'Reboot' }));
    const dialog = within(screen.getByRole('dialog'));
    if (action === 'reset') await user.type(dialog.getByRole('textbox'), `${ROBOT}{Enter}`);
    else await user.click(dialog.getByRole('button', { name: 'Reboot' }));
    await carry(state, queryClient);
    await waitFor(() => expect(panel.getByTestId('rescue-said')).toHaveTextContent(want));
    expect(buttons(panel)).toEqual(['Check again', MAKE_READY]);
  });

  it('shows a refusal in the dialog', async () => {
    const state = waitingState();
    const { user, panel } = await open(state);
    await user.click(panel.getByRole('button', { name: 'Start from its disks…' }));
    // A cluster claimed the host meanwhile.
    hostOf(state).consumer = { apiVersion: 'infrastructure.cluster.x-k8s.io/v1beta2', kind: 'MeshiMachine', namespace: 'default', name: 'md-0-abc' };
    const dialog = within(screen.getByRole('dialog'));
    await user.type(dialog.getByRole('textbox'), `${ROBOT}{Enter}`);
    expect(await dialog.findByRole('alert')).toHaveTextContent(/^Start from its disks was refused: .* is claimed by MeshiMachine/);
  });

  it('waits there after an acquisition that was to leave it', async () => {
    const state = createMockState();
    const { user, queryClient } = renderApp({ path: `/hosts/default/${ROBOT}`, state });
    await user.click(await screen.findByRole('button', { name: 'More actions' }));
    await waitFor(() => expect(screen.getByRole('menuitem', { name: /^Acquire through rescue…/ })).toBeEnabled());
    await user.click(screen.getByRole('menuitem', { name: /^Acquire through rescue…/ }));
    const dialog = within(screen.getByRole('dialog'));
    await user.click(dialog.getByRole('radio', { name: 'Leave it in the rescue system, ready for an install' }));
    await user.type(dialog.getByRole('textbox'), `${ROBOT}{Enter}`);
    await carry(state, queryClient);
    await waitFor(() =>
      expect(screen.getByTestId('rescue-said')).toHaveTextContent('Ready for an install since 12 Dec 10:00, asked for by token:admin.'),
    );
    expect(screen.getByTestId('phase-words')).toHaveTextContent('ready in the rescue system');
  });
});

/** What meshi saw on the host's disks, and what anna decided about them. */
function decided(way: 'erase' | 'keep', state = waitingState()): MockState {
  const h = hostOf(state);
  const { summary, answer } = looked(way === 'keep' ? 'keep' : 'old-system');
  h.disks = summary;
  const kept = { ...answer, host: ROBOT, resourceVersion: '1' };
  state.disks[KEY] = kept;
  const wish = way === 'keep' ? { way, keep: { root: '', keepRoot: false, format: [] } } : { way };
  kept.decision = { ...mockDecision(mockPlan(h, kept, wish), wish, 'user:anna', false, ''), survey: kept.survey?.hash ?? '' };
  noteDisks(h, kept);
  return state;
}

describe('an install on a server that waits', () => {
  /** From the panel's button to the dialog's last page; meanwhile is what happens to the server on the way. */
  async function toConfirm(state: MockState, meanwhile?: () => void) {
    const r = await open(state);
    await r.user.click(r.panel.getByRole('button', { name: 'Install OS…' }));
    const dialog = within(await screen.findByRole('dialog', { name: 'Install an operating system on worker-07' }));
    const next = await dialog.findByRole('button', { name: 'Next' });
    await waitFor(() => expect(next).toBeEnabled());
    await r.user.click(next);
    await waitFor(() => expect(dialog.getByRole('radio', { name: 'debian-13' })).toBeEnabled());
    await r.user.click(dialog.getByRole('radio', { name: 'debian-13' }));
    if (meanwhile) {
      meanwhile();
      await r.queryClient.invalidateQueries();
    }
    await r.user.click(dialog.getByRole('button', { name: 'Next' }));
    const element = await screen.findByRole('dialog', { name: 'Install Debian 13 on worker-07' });
    return { ...r, element, dialog: within(element) };
  }

  it('starts from there, says when it restarts the server after all, and goes through', async () => {
    const state = decided('erase');
    const { user, element, dialog, queryClient, panel } = await toConfirm(state);
    const steps = dialog.getAllByRole('listitem').map((li) => li.textContent);
    expect(steps[0]).toBe('meshi looks at the disks again, in the rescue system where the server waits.');
    expect(steps[1]).toBe("The install goes on from there: the server is not restarted before ump's rescue system runs.");
    expect(dialog.getByTestId('install-from-there')).toHaveTextContent(
      "If nothing answers there for 2 minutes, or the server's own system runs again, or the rescue system does not let meshi in, the server restarts into a fresh one. If a system runs there that nobody knows, the install ends and restarts nothing.",
    );
    expect(element).toHaveTextContent("For a fresh one meshi registers the account's key at the ISP if it is not there, and replaces a rescue system someone else armed.");
    expect(steps[2]).toBe('There it is checked once more. If anything else would be lost, nothing is written and the server stays in the rescue system.');
    expect(element).not.toHaveTextContent('old system starts again');
    // Nothing of its own runs there.
    expect(element).not.toHaveTextContent('Stop your databases first');
    expect(dialog.queryByTestId('install-waits')).not.toBeInTheDocument();
    await user.type(dialog.getByRole('textbox'), `${ROBOT}{Enter}`);
    expect(await screen.findByText('Install requested')).toBeInTheDocument();

    // It waits until the install takes it out, and is gone from there then.
    await carry(state, queryClient, 'Running');
    expect(panel.getByTestId('rescue-state')).toHaveTextContent('ready');
    await carry(state, queryClient);
    await waitFor(() => expect(panel.getByTestId('rescue-state')).toHaveTextContent('not there'));
    expect(panel.getByTestId('rescue-said')).toHaveTextContent('installed debian-13 on it');
    expect(hostOf(state).history.filter((e) => e.type === 'LeftRescue').map((e) => e.message)).toEqual(['an install runs, asked for by token:admin']);
  });

  it('restarts a server into a fresh rescue system that waits in one for an older key of its account', async () => {
    const state = decided('erase');
    const { dialog } = await toConfirm(state, () => {
      state.accounts.find((a) => a.name === 'robot-main')!.acquisition = acquisitionSetting({}, { openToOldKey: [ROBOT] });
    });
    await waitFor(() => expect(dialog.queryByTestId('install-from-there')).not.toBeInTheDocument());
    const steps = dialog.getAllByRole('listitem').map((li) => li.textContent);
    expect(steps.slice(0, 2)).toEqual(['meshi looks at the disks again.', 'The server restarts into a fresh rescue system.']);
    expect(steps[2]).toContain('nothing is written and the server stays in the rescue system');
  });

  it('restarts a server into a fresh rescue system that was left in one, and is not ready there', async () => {
    const state = decided('erase');
    const { element, dialog } = await toConfirm(state, () => (hostOf(state).rescue = rescue({ state: 'NotThere', message: LEFT, runs: 'Rescue', readyAt: null })));
    const steps = dialog.getAllByRole('listitem').map((li) => li.textContent);
    expect(steps.slice(0, 2)).toEqual(['meshi looks at the disks again.', 'The server restarts into a fresh rescue system.']);
    expect(dialog.queryByTestId('install-from-there')).not.toBeInTheDocument();
    expect(element).toHaveTextContent("meshi registers the account's key at the ISP if it is not there");
    expect(element).not.toHaveTextContent('old system starts again');
    expect(element).not.toHaveTextContent('Stop your databases first');
  });

  it('starts from there where the decision keeps the data and the old system shut down before, and says when it does not', async () => {
    const state = decided('keep');
    const { user, element, dialog } = await toConfirm(state);
    const steps = dialog.getAllByRole('listitem').map((li) => li.textContent);
    expect(steps[0]).toBe('meshi looks at the disks again, in the rescue system where the server waits, and whether something there uses them.');
    expect(steps[1]).toBe(
      "The install goes on from there: the server is not restarted before ump's rescue system runs. Its old system was shut down before the server was moved there.",
    );
    expect(steps[2]).toContain('nothing is written and the server stays in the rescue system');
    expect(dialog.getByTestId('install-from-there')).toHaveTextContent(
      "If the server's own system runs again, meshi shuts it down first, as on any server that runs, and what runs on it stops. If something uses the disks in the rescue system, if nothing answers there for 2 minutes, or if anything else is not as it was, the install ends, and restarts nothing.",
    );
    expect(dialog.getByTestId('install-keeps')).toHaveTextContent(/^Keeping data is no backup\.$/);
    expect(element).not.toHaveTextContent('old system starts again');
    expect(dialog.queryByTestId('install-waits')).not.toBeInTheDocument();
    await user.type(dialog.getByRole('textbox'), `${ROBOT}{Enter}`);
    expect(await screen.findByText('Install requested')).toBeInTheDocument();
  });

  it('is off where the decision keeps the data and the rescue system lets only an older key of its account in', async () => {
    const state = decided('keep');
    const { user, dialog } = await toConfirm(state, () => {
      state.accounts.find((a) => a.name === 'robot-main')!.acquisition = acquisitionSetting({}, { openToOldKey: [ROBOT] });
    });
    await waitFor(() =>
      expect(dialog.getByTestId('install-waits')).toHaveTextContent('that may let only an older key of the account in. Make it ready again, then install.'),
    );
    await user.type(dialog.getByRole('textbox'), `${ROBOT}{Enter}`);
    expect(dialog.getByRole('button', { name: 'Replace the system, keep the data' })).toBeDisabled();
  });

  const FROM_DISKS =
    "start it from its disks, and install once its system runs: the install shuts it down cleanly itself. Where the account's key does not get in there, have it wait in the rescue system again first, without a reset.";

  it.each([
    ['was reset for the move there', { clean: false }, `its old system was not shut down cleanly, as it was reset, or its power cut, while it ran: ${FROM_DISKS}`],
    ['waits there, and nobody knows how its old system ended', { clean: null }, `nobody knows whether its old system was shut down cleanly: ${FROM_DISKS}`],
    [
      'was left there, and is not ready', { state: 'NotThere', message: LEFT, runs: 'Rescue', readyAt: null },
      `the rescue system that it is in is not ready for an install: have it wait there again, then install; or ${FROM_DISKS}`,
    ],
  ])('is off where the decision keeps the data, on a server that %s', async (_, r, why) => {
    const state = decided('keep');
    const { user, dialog } = await toConfirm(state, () => (hostOf(state).rescue = rescue(r)));
    expect(dialog.getByTestId('install-waits')).toHaveTextContent(
      `The server is in the rescue system, and an install that keeps its data cannot start there: ${why}`,
    );
    // Nothing of that happens now.
    expect(dialog.queryByTestId('install-steps')).not.toBeInTheDocument();
    expect(screen.getByRole('dialog')).not.toHaveTextContent('What happens now');
    await user.type(dialog.getByRole('textbox'), `${ROBOT}{Enter}`);
    expect(dialog.getByRole('button', { name: 'Replace the system, keep the data' })).toBeDisabled();
    expect(mutations(state).filter((r) => r.path.endsWith('/actions'))).toEqual([]);
  });

  it('says of a server that may be there that a failure does not start it from its disks', async () => {
    const state = decided('erase');
    const { user, element, dialog } = await toConfirm(state, () => (hostOf(state).rescue = rescue({ state: 'NotThere', message: UNKNOWN, runs: 'Unknown' })));
    const steps = dialog.getAllByRole('listitem').map((li) => li.textContent);
    expect(steps[1]).toBe('The server restarts into a rescue system. What runs on it stops.');
    expect(steps[2]).toBe('There it is checked once more. If anything else would be lost, nothing is written and the server stays in the rescue system.');
    expect(dialog.getByTestId('install-may-wait')).toHaveTextContent(
      'The server may be in the rescue system. If the install fails, or somebody cancels it, meshi does not start the server from its disks.',
    );
    expect(element).not.toHaveTextContent('old system starts again');
    // Its own system may run as well.
    expect(element).toHaveTextContent('Stop your databases first');
    await user.type(dialog.getByRole('textbox'), `${ROBOT}{Enter}`);
    expect(await screen.findByText('Install requested')).toBeInTheDocument();
  });

  it('goes through where the decision keeps the data, on a server that may be there: the install asks it first', async () => {
    const state = decided('keep');
    const { user, element, dialog } = await toConfirm(state, () => (hostOf(state).rescue = rescue({ state: 'NotThere', message: UNKNOWN, runs: 'Unknown' })));
    expect(dialog.queryByTestId('install-waits')).not.toBeInTheDocument();
    expect(dialog.getByTestId('install-may-wait')).toHaveTextContent(
      'The server may be in the rescue system. If it is, the install ends before anything restarts, for nobody knows how its old system ended: start the server from its disks then, and install again.',
    );
    expect(element).toHaveTextContent('nothing is written and the old system starts again');
    await user.type(dialog.getByRole('textbox'), `${ROBOT}{Enter}`);
    expect(await screen.findByText('Install requested')).toBeInTheDocument();
  });

  it('says nothing of the rescue system for a server that somebody asked to start from its disks', async () => {
    const state = decided('erase');
    const { element, dialog } = await toConfirm(state, () => (hostOf(state).rescue = rescue({ state: 'NotThere', message: ASKED, runs: 'Leaving' })));
    expect(dialog.queryByTestId('install-may-wait')).not.toBeInTheDocument();
    expect(element).toHaveTextContent('nothing is written and the old system starts again');
  });

  it.each([
    ['the server was there, or may have been', 'Unknown', 'Cancel…', /^Nothing has been written yet\. The server was in the rescue system before, or may have been: meshi does not start it from its disks\.$/],
    ['somebody had asked for its own system', 'Leaving', 'Cancel: the old system starts again…', /^Nothing has been written yet: the old system starts again\.$/],
  ])('is cancelled as the host says what it was: %s', async (_, runs, button, want) => {
    const state = waitingState({ state: 'NotThere', message: 'a sentence of the host controller', runs });
    const op = operation();
    hostOf(state).lastOperation = op;
    state.operationRequests[KEY] = op;
    const { user } = await open(state);
    await user.click(within(screen.getByTestId('last-operation')).getByRole('button', { name: button }));
    expect(screen.getByTestId('cancel-install')).toHaveTextContent(want);
  });

  it('is cancelled after it went into the next rescue system from there, though it keeps the data: no old system starts then', async () => {
    const state = decided('keep');
    hostOf(state).rescue = rescue({ state: 'NotThere', message: 'admin asked for an install', runs: 'Unknown', readyAt: null });
    const op = operation({ step: 'wait-image', stepIndex: 6 });
    hostOf(state).lastOperation = op;
    state.operationRequests[KEY] = op;
    const { user } = await open(state);
    await user.click(await within(screen.getByTestId('last-operation')).findByRole('button', { name: 'Cancel…' }));
    expect(screen.getByTestId('cancel-install')).toHaveTextContent(/meshi does not start it from its disks\.$/);
  });

  it.each([
    ['erases', () => waitingState()],
    ['keeps the data', () => decided('keep')],
  ])('is cancelled before it took the server out, and the server waits on: one that %s', async (_, make) => {
    const state = make();
    const op = operation({ step: 'load-image', stepIndex: 5 });
    hostOf(state).lastOperation = op;
    state.operationRequests[KEY] = op;
    const { user } = await open(state);
    await user.click(within(screen.getByTestId('last-operation')).getByRole('button', { name: 'Cancel…' }));
    expect(screen.getByTestId('cancel-install')).toHaveTextContent(
      /^Nothing has been written yet: the server stays in the rescue system\. meshi does not start it from its disks\.$/,
    );
  });
});

describe('what else takes a server out of the rescue system, or leaves it there', () => {
  it.each([
    ['Reboot', false, 'it starts from its disks, and is not ready for an install then'],
    ['Power off', false, 'switched on again, it starts from its disks'],
    ['Reset…', true, 'it starts from its disks, and is not ready for an install then'],
    ['Power off (hard)…', true, 'switched on again, it starts from its disks'],
  ])('%s says that the server leaves it', async (name, inMenu, want) => {
    const { user } = await open(waitingState());
    if (inMenu) await user.click(screen.getByRole('button', { name: 'More actions' }));
    await user.click(screen.getByRole(inMenu ? 'menuitem' : 'button', { name }));
    expect(within(screen.getByRole('dialog')).getByTestId('leaves-rescue')).toHaveTextContent(
      `The server waits in the rescue system, and leaves it: ${want}.`,
    );
  });

  it.each([
    [
      'that does not answer', { state: 'NoAnswer', message: SILENT }, 'unknown', 'and does not answer there. If it is off, it starts from its disks now.',
      'token:admin switched it on, and it starts from its disks if it was off: check again whether it still waits',
    ],
    ['that was ready, and is off since', {}, 'off', 'and is off. It starts from its disks now.', 'token:admin switched it on: it starts from its disks'],
  ] as const)('asks before it switches on a server %s', async (_, r, power, want, says) => {
    const state = waitingState(r);
    hostOf(state).power = power;
    const { user, panel, queryClient } = await open(state);
    await user.click(screen.getByRole('button', { name: 'Power on' }));
    const dialog = within(screen.getByRole('dialog', { name: 'Power on worker-07?' }));
    expect(dialog.getByTestId('leaves-rescue')).toHaveTextContent(`The server waited in the rescue system, ${want}`);
    expect(mutations(state)).toEqual([]);
    await user.click(dialog.getByRole('button', { name: 'Power on' }));
    await waitFor(() => expect(mutations(state).map((q) => q.body)).toEqual([{ action: 'power-on' }]));
    await carry(state, queryClient);
    await waitFor(() => expect(panel.getByTestId('rescue-said')).toHaveTextContent(says));
  });

  it('switches on one that is ready without a question', async () => {
    const ready = waitingState();
    hostOf(ready).power = 'unknown';
    const { user } = await open(ready);
    await user.click(screen.getByRole('button', { name: 'Power on' }));
    await waitFor(() => expect(mutations(ready).map((r) => r.body)).toEqual([{ action: 'power-on' }]));
  });

  it('says that a server leaves it which is not ready there', async () => {
    const { user } = await open(waitingState({ state: 'NotThere', message: LEFT, runs: 'Rescue', readyAt: null }));
    await user.click(screen.getByRole('button', { name: 'Reboot' }));
    expect(within(screen.getByRole('dialog')).getByTestId('leaves-rescue')).toHaveTextContent(
      'The server is still in the rescue system, and leaves it: it starts from its disks.',
    );
  });

  it.each([
    ['Reboot', 'on', 'The server may be in the rescue system, and leaves it then: it starts from its disks.'],
    ['Power on', 'unknown', 'The server may be in the rescue system. If it is off, it starts from its disks now.'],
    ['Power on', 'off', 'The server may have been left in the rescue system, and is off. It starts from its disks now.'],
  ] as const)('says that a server leaves it which may be there: %s while the power is %s', async (name, power, want) => {
    const state = waitingState({ state: 'NotThere', message: UNKNOWN, runs: 'Unknown' });
    hostOf(state).power = power;
    const { user } = await open(state);
    await user.click(screen.getByRole('button', { name }));
    expect(within(screen.getByRole('dialog')).getByTestId('leaves-rescue')).toHaveTextContent(want);
    expect(mutations(state)).toEqual([]);
  });

  it('says of a move of such a server that a failure does not start it from its disks', async () => {
    const { user } = await open(waitingState({ state: 'NotThere', message: LEFT, runs: 'Rescue', readyAt: null }));
    await user.click(screen.getByRole('button', { name: 'More actions' }));
    await waitFor(() => expect(screen.getByRole('menuitem', { name: /^Acquire through rescue…/ })).toBeEnabled());
    await user.click(screen.getByRole('menuitem', { name: /^Acquire through rescue…/ }));
    expect(screen.getByTestId('rescue-steps')).toHaveTextContent('If it fails, or somebody cancels it, meshi does not start the server from its disks.');
  });

  it.each([
    ['left it', { message: 'it restarted: its own system runs again' }],
    ['somebody asked to restart', { message: ASKED, runs: 'Leaving' }],
  ])('says nothing of it for a server that %s', async (_, r) => {
    const { user } = await open(waitingState({ state: 'NotThere', ...r }));
    await user.click(screen.getByRole('button', { name: 'Reboot' }));
    expect(within(screen.getByRole('dialog')).queryByTestId('leaves-rescue')).not.toBeInTheDocument();
  });

  it('stays there when the host is archived or deleted, and both say so', async () => {
    const { user } = await open(waitingState());
    expect(screen.getByTestId('delete-waits')).toHaveTextContent('The server stays in the rescue system, and meshi forgets that it is there.');
    await user.click(screen.getByRole('button', { name: 'Archive…' }));
    expect(within(screen.getByRole('dialog')).getByTestId('archive-waits')).toHaveTextContent(
      'It stays in the rescue system, where the account\'s key lets in as root, and meshi does not look at it any more. Start it from its disks first if its old system is to run.',
    );
  });

  it('stays there also where it is not ready, which may let in the key that the account had', async () => {
    const { user } = await open(waitingState({ state: 'NotThere', message: LEFT, runs: 'Rescue', readyAt: null }));
    expect(screen.getByTestId('delete-waits')).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Archive…' }));
    expect(within(screen.getByRole('dialog')).getByTestId('archive-waits')).toHaveTextContent(
      "It stays in the rescue system, where the account's key, or the one it had before, lets in as root, and meshi does not look at it any more.",
    );
  });

  it('may stay there where nobody knows which system it runs, and both say so', async () => {
    const { user } = await open(waitingState({ state: 'NotThere', message: UNKNOWN, runs: 'Unknown' }));
    expect(screen.getByTestId('delete-waits')).toHaveTextContent('The server may be in the rescue system, and meshi forgets that. Start it from its disks first');
    await user.click(screen.getByRole('button', { name: 'Archive…' }));
    expect(within(screen.getByRole('dialog')).getByTestId('archive-waits')).toHaveTextContent(
      "It may be in the rescue system, where the account's key, or the one it had before, lets in as root, and meshi does not look at it any more.",
    );
  });

  it.each([
    ['left it', { message: 'it restarted: its own system runs again' }],
    ['somebody asked to restart', { message: ASKED, runs: 'Leaving' }],
  ])('says nothing of that for a server that %s', async (_, r) => {
    const { user } = await open(waitingState({ state: 'NotThere', ...r }));
    expect(screen.queryByTestId('delete-waits')).not.toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Archive…' }));
    expect(within(screen.getByRole('dialog')).queryByTestId('archive-waits')).not.toBeInTheDocument();
  });

  it.each([
    ['ready there', {}],
    ['not ready there', { state: 'NotThere', message: LEFT, runs: 'Rescue', readyAt: null }],
  ])('shows the rescue system\'s host key to whoever enters a login, and says so: %s', async (_, r) => {
    const { user } = await open(waitingState(r));
    await user.click(within(screen.getByTestId('inspection-panel')).getByRole('button', { name: /login…$/ }));
    expect(await screen.findByTestId('login-waits')).toHaveTextContent('the host key it shows now is that system\'s');
  });

  it('says of one that may be there that the host key may be the rescue system\'s', async () => {
    const { user } = await open(waitingState({ state: 'NotThere', message: UNKNOWN, runs: 'Unknown' }));
    await user.click(within(screen.getByTestId('inspection-panel')).getByRole('button', { name: /login…$/ }));
    expect(await screen.findByTestId('login-waits')).toHaveTextContent(
      "The server may be in the rescue system: the host key it shows now may be that system's. This login is for its own system. Enter it only if you know that this one runs.",
    );
  });
});

describe('a server that its account wants in the rescue system', () => {
  /** The robot host in an account that requires it: taken, its disks blank, and nobody moved the server. */
  function requiredState(over: Partial<HostDetail> = {}): MockState {
    const state = createMockState();
    state.accounts.find((a) => a.name === 'robot-main')!.acquisition = acquisitionSetting({ enabled: true, enabledSince: '2026-12-10T10:00:00Z' }, { required: true });
    Object.assign(hostOf(state), { acquisition: { state: 'acquired', message: '', arrival: '' }, disks: looked('empty').summary }, over);
    syncAcquisition(state, 'default', 'robot-main');
    return state;
  }

  /** Asks for the move from the panel. */
  async function ask(user: Awaited<ReturnType<typeof open>>['user'], panel: Awaited<ReturnType<typeof open>>['panel']) {
    await waitFor(() => expect(panel.getByRole('button', { name: MAKE_READY })).toBeEnabled());
    await user.click(panel.getByRole('button', { name: MAKE_READY }));
    const dialog = within(screen.getByRole('dialog', { name: 'Make worker-07 ready for an install?' }));
    expect(dialog.getByRole('radio', { name: 'Leave it in the rescue system, ready for an install' })).toBeChecked();
    await user.type(dialog.getByRole('textbox'), `${ROBOT}{Enter}`);
  }

  it('is Pending, says that nobody moved it, and is made ready from there', async () => {
    const state = requiredState();
    const { user, panel, queryClient } = await open(state);
    expect(screen.getByTestId('phase-words')).toHaveTextContent('not in the rescue system');
    expect(panel.getByTestId('rescue-said')).toHaveTextContent(/^nobody moved it to the rescue system yet$/);
    expect(panel.getByTestId('rescue-required')).toHaveTextContent('Available only while its server waits there');
    // Nobody was there: there is nothing to check again.
    expect(panel.queryByTestId('rescue-checked')).not.toBeInTheDocument();
    expect(buttons(panel)).toEqual([MAKE_READY]);

    await ask(user, panel);
    await waitFor(() => expect(mutations(state).map((r) => r.body)).toEqual([{ action: 'acquire-rescue', confirm: ROBOT, params: { then: 'wait' } }]));
    expect(await screen.findByText('Move requested')).toBeInTheDocument();
    await waitFor(() => expect(panel.getByTestId('rescue-state')).toHaveTextContent('moving'));
    expect(panel.getByTestId('rescue-in-line')).toHaveTextContent("Of the account's moves that wait, it is next. Cancel…");
    expect(panel.getByTestId('rescue-in-line')).toHaveTextContent('withdraws the request');
    // As the queue answers it.
    const why = 'meshi moves at most 3 servers of an account at a time, now web-01, web-02 and db-01';
    state.operationRequests[KEY]!.message = `it is the next move of the account: ${why}`;
    await queryClient.invalidateQueries();
    await waitFor(() => expect(panel.getByTestId('rescue-in-line')).toHaveTextContent(`Of the account's moves that wait, it is next: ${why}. Cancel…`));
    expect(screen.getByTestId('phase-words')).toHaveTextContent('waits to move to the rescue system: it is next');
    expect(buttons(panel)).toEqual([]);

    await carry(state, queryClient);
    await waitFor(() => expect(panel.getByTestId('rescue-state')).toHaveTextContent('ready'));
    expect(screen.getByTestId('phase-badge')).toHaveTextContent('Available');
    expect(screen.getByTestId('phase-words')).toHaveTextContent('ready in the rescue system');
  });

  it('says in the dialog that somebody decides about the disks then, unless there is nothing to decide', async () => {
    const said = async (found: 'empty' | 'data' | null) => {
      const state = requiredState({ disks: found && looked(found).summary });
      if (found) state.disks[KEY] = looked(found).answer;
      const { user, panel, unmount } = await open(state);
      await waitFor(() => expect(panel.getByRole('button', { name: MAKE_READY })).toBeEnabled());
      await user.click(panel.getByRole('button', { name: MAKE_READY }));
      const dialog = within(screen.getByRole('dialog'));
      await dialog.findByTestId('disks-found');
      const text = dialog.queryByTestId('then-decide')?.textContent ?? '';
      await user.click(dialog.getByRole('radio', { name: 'Start it from its disks again' }));
      expect(dialog.queryByTestId('then-decide')).not.toBeInTheDocument();
      unmount();
      return text;
    };
    expect(await said('empty')).toBe('');
    expect(await said('data')).toBe('Then somebody decides about its disks: until that the host stays Pending.');
    expect(await said(null)).toBe(
      'meshi looks at its disks there. If they are not empty, somebody decides about them then: until that the host stays Pending.',
    );
  });

  it('says of one whose data is to be kept when an install can start there, before the move and after it', async () => {
    const MOVE =
      'Its data is to be kept. It can be installed as it is, without a move to the rescue system. After the move an install can start from the rescue system, if the server shuts down for it.';
    const state = decided('keep', requiredState());
    syncAcquisition(state, 'default', 'robot-main');
    const { user, element, panel, queryClient } = await open(state);
    expect(screen.getByTestId('phase-badge')).toHaveTextContent('Pending');
    expect(screen.getByTestId('phase-words')).toHaveTextContent(/^not in the rescue system$/);
    expect(panel.getByTestId('rescue-required')).toHaveTextContent(`The host is Available only while its server waits there: its account says so. ${MOVE}`);

    await waitFor(() => expect(panel.getByRole('button', { name: MAKE_READY })).toBeEnabled());
    await user.click(panel.getByRole('button', { name: MAKE_READY }));
    expect(within(screen.getByRole('dialog')).getByTestId('then-decide')).toHaveTextContent(MOVE);
    await user.type(within(screen.getByRole('dialog')).getByRole('textbox'), `${ROBOT}{Enter}`);
    await carry(state, queryClient);
    await waitFor(() => expect(panel.getByTestId('rescue-state')).toHaveTextContent('ready'));
    // It shut down for the move: an install starts from there, for whoever decided.
    expect(screen.getByTestId('phase-badge')).toHaveTextContent('Available');
    expect(screen.getByTestId('phase-words')).toHaveTextContent('ready in the rescue system, not free for others');
    expect(panel.getByTestId('rescue-said')).toHaveTextContent(/^Ready for an install since /);
    expect(element).toHaveTextContent('An install starts from there, without a restart before it.');
    expect(panel.getByTestId('rescue-clean')).toHaveTextContent('Its old system was shut down cleanly');
  });

  it('says of one whose data is to be kept, and whose old system was reset for the move, what a person does', async () => {
    const state = decided('keep', requiredState());
    hostOf(state).rescue = rescue({ clean: false });
    syncAcquisition(state, 'default', 'robot-main');
    noteDisks(hostOf(state), state.disks[`default/${ROBOT}`]);
    syncAcquisition(state, 'default', 'robot-main');
    const { user, element, panel } = await open(state);
    expect(screen.getByTestId('phase-badge')).toHaveTextContent('Pending');
    expect(screen.getByTestId('phase-words')).toHaveTextContent(/^in the rescue system: no install there keeps its data$/);
    await user.click(screen.getByTestId('phase-words'));
    expect(document.getElementById('rescue-system')).toHaveFocus();
    expect(panel.getByTestId('rescue-said')).toHaveTextContent(/^In the rescue system since /);
    const WHY =
      "its old system was not shut down cleanly, as it was reset, or its power cut, while it ran: start it from its disks, and install once its system runs: the install shuts it down cleanly itself. Where the account's key does not get in there, have it wait in the rescue system again first, without a reset.";
    expect(element).toHaveTextContent(`Its data is to be kept, and an install cannot start in the rescue system: ${WHY} Whoever has the account's key gets in as root`);
    expect(element).not.toHaveTextContent('Ready for an install');
    expect(element).not.toHaveTextContent('An install starts from there');
    expect(screen.getByTestId('decision-keeps')).toHaveTextContent(`No cluster claims it: its data is to be kept. An install cannot start in the rescue system: ${WHY}`);
    expect(panel.getByRole('button', { name: 'Start from its disks…' })).toBeEnabled();
  });

  it('says of such a one that its data can be kept once it runs its own system again, before that starts', async () => {
    const CAN = "An install that keeps its data can start once the old system runs and lets the account's key in.";
    const state = decided('keep', requiredState());
    hostOf(state).rescue = rescue({ clean: false });
    syncAcquisition(state, 'default', 'robot-main');
    noteDisks(hostOf(state), state.disks[KEY]);
    const { user, panel } = await open(state);
    await user.click(panel.getByRole('button', { name: 'Start from its disks…' }));
    const start = screen.getByRole('dialog', { name: 'Start worker-07 from its disks?' });
    expect(start).toHaveTextContent(`The old system starts again. ${CAN} meshi resets it at once, and whatever runs in the rescue system stops.`);
    expect(start).not.toHaveTextContent('not ready for an install');
    await user.click(within(start).getByRole('button', { name: 'Cancel' }));
    await user.click(screen.getByRole('button', { name: 'Reboot' }));
    expect(within(screen.getByRole('dialog')).getByTestId('leaves-rescue')).toHaveTextContent(
      `The server waits in the rescue system, and leaves it: it starts from its disks. ${CAN} meshi does not move it back by itself then, as somebody asked for this.`,
    );
  });

  it.each([
    ['does not answer there', { state: 'NoAnswer', message: SILENT, clean: null }, 'nobody knows whether its old system was shut down cleanly: '],
    ['is not ready there', { state: 'NotThere', message: LEFT, runs: 'Rescue', readyAt: null }, 'the rescue system that it is in is not ready for an install: '],
  ] as const)('says that no install there keeps its data, of a server that %s', async (_, r, why) => {
    const state = decided('keep', requiredState());
    hostOf(state).rescue = rescue(r);
    syncAcquisition(state, 'default', 'robot-main');
    noteDisks(hostOf(state), state.disks[KEY]);
    const { panel } = await open(state);
    expect(panel.getByTestId('rescue-keeps')).toHaveTextContent(`Its data is to be kept, and an install cannot start in the rescue system: ${why}`);
    expect(panel.getAllByText(/Its data is to be kept/)).toHaveLength(1);
  });

  it('says so beside the choice to keep the data, before anybody decided', async () => {
    const state = waitingState({ clean: false });
    const { summary, answer } = looked('keep');
    hostOf(state).disks = summary;
    state.disks[KEY] = { ...answer, host: ROBOT, resourceVersion: '1' };
    noteDisks(hostOf(state), state.disks[KEY]);
    await open(state);
    expect(await screen.findByTestId('keep-not-there')).toHaveTextContent(
      'The server is in the rescue system, and an install that keeps its data cannot start there: its old system was not shut down cleanly',
    );
  });

  it('starts the server from its disks again where somebody chooses that, and calls it what it is', async () => {
    const state = requiredState();
    const { user, panel } = await open(state);
    await waitFor(() => expect(panel.getByRole('button', { name: MAKE_READY })).toBeEnabled());
    await user.click(panel.getByRole('button', { name: MAKE_READY }));
    const dialog = within(screen.getByRole('dialog'));
    expect(dialog.getByRole('button', { name: 'Make ready' })).toBeInTheDocument();
    await user.click(dialog.getByRole('radio', { name: 'Start it from its disks again' }));
    expect(dialog.queryByRole('button', { name: 'Make ready' })).not.toBeInTheDocument();
    await user.type(dialog.getByRole('textbox'), ROBOT);
    await user.click(dialog.getByRole('button', { name: 'Acquire through rescue' }));
    expect(await screen.findByText('Acquisition requested')).toBeInTheDocument();
    expect(mutations(state).map((r) => r.body)).toEqual([{ action: 'acquire-rescue', confirm: ROBOT, params: { then: 'back' } }]);
  });

  it('says how many moves are before it, and to whom it does not say how to withdraw it', async () => {
    const state = requiredState();
    hostOf(state).rescue = rescue({ state: 'Moving', message: 'a move to the rescue system is asked for, and waits for its turn', by: 'user:bob', readyAt: null, before: 3 });
    const { panel } = await open(state, { token: VIEWER_TOKEN });
    expect(panel.getByTestId('rescue-said')).toHaveTextContent('waits for its turn (since 12 Dec 09:15, asked for by bob)');
    expect(panel.getByTestId('rescue-in-line')).toHaveTextContent("Of the account's moves that wait, 3 moves are before it.");
    expect(panel.getByTestId('rescue-in-line')).not.toHaveTextContent('withdraws');
  });

  it('says of one without an address that it cannot wait there, and offers no move', async () => {
    const state = requiredState({ ipv4: '' });
    const { panel } = await open(state);
    expect(screen.getByTestId('phase-words')).toHaveTextContent('cannot wait in the rescue system');
    expect(panel.getByTestId('rescue-said')).toHaveTextContent('it has no IPv4 address, so it cannot wait in the rescue system: leave it alone, or do not require');
    expect(buttons(panel)).toEqual([]);
  });

  it('says what is in the way, and leads to the setting where that is it', async () => {
    const state = requiredState();
    const a = state.accounts.find((x) => x.name === 'robot-main')!;
    a.inspection = { ...a.inspection!, sshKeySecret: '', passwordSet: true };
    const { panel } = await open(state);
    expect(await panel.findByTestId('make-ready-off')).toHaveTextContent('Cannot wait in the rescue system now: The account has no SSH key');
    expect(panel.getByRole('button', { name: MAKE_READY })).toBeDisabled();
  });

  it('is offered only to those who may ask for the move', async () => {
    const { panel } = await open(requiredState(), { overrides: [holding('hosts.operate')] });
    expect(buttons(panel)).toEqual([]);
  });

  it('is no matter of a claimed server, which nobody moved', async () => {
    const consumer = { apiVersion: 'infrastructure.cluster.x-k8s.io/v1beta2', kind: 'MeshiMachine', namespace: 'default', name: 'md-0-abc' };
    renderApp({ path: `/hosts/default/${ROBOT}`, state: requiredState({ phase: 'Claimed', consumer }) });
    await screen.findByRole('heading', { level: 1, name: 'worker-07' });
    expect(screen.queryByTestId('rescue-panel')).not.toBeInTheDocument();
  });
});
