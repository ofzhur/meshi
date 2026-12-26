// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { HostDetail, HostRescue } from '../../api/types';
import { acquisitionSetting, looked, rescue } from '../../test/fixtures';
import { createMockState, mutations, syncAcquisition, takeUpOperation, VIEWER_TOKEN, type MockState } from '../../test/mockApi';
import { decideToKeep } from '../../test/mockDisks';
import { restartedAt } from '../../test/mockReturns';
import { renderApp } from '../../test/render';

const ROBOT = 'robot-main-2345678';
const AT = '2026-12-12T03:10:00Z';
const hostOf = (state: MockState): HostDetail => state.hosts.find((h) => h.name === ROBOT) as HostDetail;

/** worker-07 waited in the rescue system, and restarted at 03:10. */
function restarted(r: Partial<HostRescue> = {}): MockState {
  const state = createMockState();
  state.accounts.find((a) => a.name === 'robot-main')!.acquisition = acquisitionSetting({ enabled: true, enabledSince: '2026-12-10T10:00:00Z' }, { required: true });
  Object.assign(hostOf(state), { acquisition: { state: 'acquired', message: '', arrival: '' }, disks: looked('empty').summary });
  restartedAt(state, hostOf(state), AT, r);
  syncAcquisition(state, 'default', 'robot-main');
  return state;
}

async function open(state: MockState, opts: Parameters<typeof renderApp>[0] = {}) {
  const r = renderApp({ path: `/hosts/default/${ROBOT}`, state, ...opts });
  const panel = within(await screen.findByTestId('rescue-panel'));
  await waitFor(() => expect(state.requests.some((q) => q.path === '/api/v1/accounts?namespace=default')).toBe(true));
  return { ...r, panel };
}

const buttons = (panel: Pick<typeof screen, 'queryAllByRole'>) => panel.queryAllByRole('button').map((b) => b.textContent);

beforeEach(() => void vi.useFakeTimers({ toFake: ['Date'], now: new Date('2026-12-12T03:20:00Z') }));
afterEach(() => void vi.useRealTimers());

describe('a server that restarted while it waited in the rescue system', () => {
  it('is moved back by meshi: the panel says since when, its place, which time today, and what may stop it', async () => {
    const { panel } = await open(restarted({ returns: ['2026-12-11T22:00:00Z'] }));
    expect(panel.getByTestId('rescue-state')).toHaveTextContent('moving');
    expect(panel.getByTestId('rescue-said')).toHaveTextContent(
      /^It restarted around 12 Dec 03:10, and its old system runs again\. meshi moves it back: it is next \(2 of 3 today\)\.$/,
    );
    expect(panel.getByTestId('rescue-returns')).toHaveTextContent(
      'meshi asks the old system to shut down, and resets it only where somebody decided that everything on its disks may go. If it does not shut down, it runs on, and you decide.',
    );
    expect(buttons(panel)).toEqual(['Move it now', 'Leave alone…']);
    const words = screen.getByTestId('phase-words');
    expect(words).toHaveTextContent('restarted, waits to be moved back: it is next');
    expect(screen.getByTestId('last-operation')).toHaveTextContent('requested by meshi, as the server restarted while it waited,');
  });

  it('is moved now where somebody says so: their move takes the place of the one that waits', async () => {
    const state = restarted();
    const { user, panel } = await open(state);
    await user.click(panel.getByRole('button', { name: 'Move it now' }));
    expect(await screen.findByText('Move requested')).toBeInTheDocument();
    expect(mutations(state).map((m) => m.body)).toEqual([{ action: 'acquire-rescue', confirm: ROBOT, params: { then: 'wait' } }]);
    expect(state.operationRequests[`default/${ROBOT}`]?.requestedBy).not.toBe('meshi');
    // It is somebody's move from now on, and told like any other.
    await waitFor(() => expect(panel.queryByRole('button', { name: 'Move it now' })).not.toBeInTheDocument());
    expect(panel.getByTestId('rescue-said')).toHaveTextContent('a move to the rescue system is asked for, and waits for its turn');
  });

  it('is left alone where somebody says so, without cancelling anything first', async () => {
    const state = restarted();
    const { user, panel } = await open(state);
    await user.click(panel.getByRole('button', { name: 'Leave alone…' }));
    const dialog = within(screen.getByRole('dialog'));
    expect(screen.getByRole('dialog')).toHaveTextContent('This takes the place of the move that waits, and meshi does not move the server back by itself then.');
    await user.type(dialog.getByRole('textbox'), 'the old shop runs there again');
    await user.click(dialog.getByRole('button', { name: 'Leave it alone' }));
    expect(await screen.findByText('Asked to leave the server alone')).toBeInTheDocument();
    expect(mutations(state).map((m) => m.body)).toEqual([{ action: 'hold', params: { note: 'the old shop runs there again' } }]);
  });

  it('stands in the way of a look alone, and not of what decides what the server runs', async () => {
    const { user, panel } = await open(restarted());
    const actions = within(screen.getByRole('group', { name: 'Host actions' }));
    expect(actions.getByRole('button', { name: 'Reboot' })).toBeEnabled();
    expect(actions.getByRole('button', { name: 'Inspect' })).toBeDisabled();
    expect(actions.getByRole('button', { name: 'Inspect' })).toHaveAttribute(
      'title',
      'The server restarted, and meshi moves it back to the rescue system: cancel that first, or wait for it',
    );
    // Withdrawn, it is left to a person.
    expect(panel.getByTestId('rescue-returns')).toHaveTextContent('Cancel… in the line of the last operation has it run on, too.');
    await user.click(within(screen.getByTestId('last-operation')).getByRole('button', { name: 'Cancel…' }));
    expect(within(screen.getByRole('dialog')).getByTestId('cancel-return')).toHaveTextContent(
      'meshi does not move it back again by itself then: its old system runs, and you decide.',
    );
  });

  it('has no buttons while the move runs', async () => {
    const state = restarted({ returns: [AT] });
    takeUpOperation(state, 'default', ROBOT);
    const { panel } = await open(state);
    // The time is still that of the restart as meshi saw it, and not that of the move.
    expect(hostOf(state).lastOperation?.startedAt).not.toBe(AT);
    expect(panel.getByTestId('rescue-said')).toHaveTextContent(
      'It restarted around 12 Dec 03:10, and its old system ran again. meshi moves it back now (1 of 3 today).',
    );
    expect(buttons(panel)).toEqual([]);
    expect(screen.getByTestId('phase-words')).toHaveTextContent('restarted, moving back to the rescue system');
  });

  it('is told to those who may only read, without a word of what they could do', async () => {
    const { panel } = await open(restarted(), { token: VIEWER_TOKEN });
    expect(panel.getByTestId('rescue-said')).toHaveTextContent('meshi moves it back');
    expect(panel.getByTestId('rescue-returns')).not.toHaveTextContent('Cancel…');
    expect(buttons(panel)).toEqual([]);
  });

  it('is not given up before meshi has said whether it moves it back, and can be left alone right then', async () => {
    const state = restarted({ undecided: true });
    delete state.operationRequests[`default/${ROBOT}`];
    const { user, panel } = await open(state);
    expect(panel.getByTestId('rescue-said')).toHaveTextContent('it restarted: its own system runs again');
    expect(panel.getByTestId('rescue-checked')).toHaveTextContent('meshi looks at it within a minute or two, and moves it back where it may.');
    expect(panel.getByTestId('rescue-checked')).not.toHaveTextContent('does not look');
    expect(screen.getByTestId('phase-words')).toHaveTextContent('restarted, not moved back yet');
    await user.click(panel.getByRole('button', { name: 'Leave alone…' }));
    // Nothing waits yet whose place that takes, and meshi asks for nothing afterwards.
    expect(screen.getByRole('dialog')).toHaveTextContent('meshi does not move it back by itself then.');
    expect(screen.getByRole('dialog')).not.toHaveTextContent('takes the place');
    await user.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Leave it alone' }));
    await waitFor(() => expect(mutations(state).map((m) => m.body)).toEqual([{ action: 'hold' }]));
  });

  it('is not looked at while its account is paused, and the panel says that', async () => {
    const state = restarted({ undecided: true });
    delete state.operationRequests[`default/${ROBOT}`];
    state.accounts.find((a) => a.name === 'robot-main')!.paused = true;
    const { panel } = await open(state);
    await waitFor(() => expect(panel.getByTestId('rescue-checked')).toHaveTextContent('meshi does not look at it while its account is paused.'));
    expect(panel.getByTestId('rescue-checked')).not.toHaveTextContent('moves it back');
  });

  it('is not moved back after what somebody asks for, and each dialog says so first', async () => {
    const state = restarted();
    hostOf(state).power = 'off';
    const { user } = await open(state);
    const actions = within(screen.getByRole('group', { name: 'Host actions' }));
    const place = 'This takes the place of the move that waits, and meshi does not move the server back by itself then.';
    // Switching it on asks nothing else, and asks first here.
    await user.click(actions.getByRole('button', { name: 'Power on' }));
    expect(within(screen.getByRole('dialog')).getByTestId('leaves-rescue')).toHaveTextContent(place);
    expect(mutations(state)).toEqual([]);
    await user.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Cancel' }));
    await user.click(actions.getByRole('button', { name: 'Reboot' }));
    expect(within(screen.getByRole('dialog')).getByTestId('leaves-rescue')).toHaveTextContent(place);
  });

  it('is not moved back after a move or an install of somebody, and those dialogs say so too', async () => {
    const state = restarted();
    state.disks[`default/${ROBOT}`] = looked('empty').answer;
    const { user } = await open(state);
    const taken = 'It restarted while it waited in the rescue system.';
    await user.click(screen.getByRole('button', { name: 'More actions' }));
    await user.click(screen.getByRole('menuitem', { name: 'Acquire through rescue…' }));
    const move = within(await screen.findByRole('dialog'));
    expect(move.getByRole('radio', { name: 'Start it from its disks again' })).toBeChecked();
    expect(move.getByTestId('takes-return')).toHaveTextContent(
      `${taken} This takes the place of the move back that meshi asked for by itself, and meshi does not move it back then.`,
    );
    await user.click(move.getByRole('radio', { name: 'Leave it in the rescue system, ready for an install' }));
    expect(move.getByTestId('takes-return')).toHaveTextContent(/that meshi asked for by itself\.$/);
    await user.click(move.getByRole('button', { name: 'Cancel' }));

    await user.click(screen.getByRole('button', { name: 'More actions' }));
    await user.click(screen.getByRole('menuitem', { name: 'Install OS…' }));
    const install = within(await screen.findByRole('dialog', { name: 'Install an operating system on worker-07' }));
    await user.click(await install.findByRole('button', { name: 'Next' }));
    await user.click(await install.findByRole('radio', { name: 'debian-13' }));
    await user.click(install.getByRole('button', { name: 'Next' }));
    expect(await install.findByTestId('takes-return')).toHaveTextContent(`${taken} The install takes the place of the move back that meshi asked for by itself`);
    expect(mutations(state)).toEqual([]);
  });

  it('asks first where somebody switches it on before meshi has decided', async () => {
    const state = restarted({ undecided: true });
    delete state.operationRequests[`default/${ROBOT}`];
    hostOf(state).power = 'unknown';
    const { user } = await open(state);
    await user.click(within(screen.getByRole('group', { name: 'Host actions' })).getByRole('button', { name: 'Power on' }));
    expect(within(screen.getByRole('dialog')).getByTestId('leaves-rescue')).toHaveTextContent('meshi does not move it back by itself then.');
    expect(mutations(state)).toEqual([]);
  });

  it('is told, while it waits there, what the next restart does: who asks meshi for one ends the move back', async () => {
    const state = restarted();
    delete state.operationRequests[`default/${ROBOT}`];
    Object.assign(hostOf(state), { rescue: rescue({ ownSystemKnown: true, returns: ['2026-12-11T22:00:00Z'] }), phase: 'Available' });
    const { user, panel } = await open(state);
    expect(panel.getByTestId('rescue-panel-words')).toHaveTextContent('meshi moves it back, at most 3 times a day (1 so far).');
    await user.click(within(screen.getByRole('group', { name: 'Host actions' })).getByRole('button', { name: 'Reboot' }));
    expect(within(screen.getByRole('dialog')).getByTestId('leaves-rescue')).toHaveTextContent(
      'The server waits in the rescue system, and leaves it: it starts from its disks, and is not ready for an install then. meshi does not move it back by itself then, as somebody asked for this.',
    );
    await user.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Cancel' }));
    await user.click(panel.getByRole('button', { name: 'Start from its disks…' }));
    expect(within(screen.getByRole('dialog')).getByTestId('leaves-rescue')).toHaveTextContent(/^meshi does not move it back by itself then/);
  });

  it('is told that meshi moves nothing while the account is paused', async () => {
    const state = restarted();
    delete state.operationRequests[`default/${ROBOT}`];
    Object.assign(hostOf(state), { rescue: rescue({ ownSystemKnown: true }), phase: 'Available' });
    state.accounts.find((a) => a.name === 'robot-main')!.paused = true;
    const { panel } = await open(state);
    await waitFor(() =>
      expect(panel.getByTestId('rescue-panel-words')).toHaveTextContent('After a restart it starts from its disks, and meshi does not move it back while its account is paused.'),
    );
  });

  it('is left to a person where meshi does not move it back, and the panel says why', async () => {
    const state = restarted();
    delete state.operationRequests[`default/${ROBOT}`];
    const why = 'it restarted: its own system runs again; meshi does not move it back: it did so 3 times within 24 hours, and the server goes on restarting';
    hostOf(state).rescue = { ...hostOf(state).rescue!, message: why };
    const { panel } = await open(state);
    expect(panel.getByTestId('rescue-state')).toHaveTextContent('not there');
    expect(panel.getByTestId('rescue-said')).toHaveTextContent(why);
    expect(panel.getByTestId('rescue-checked')).toHaveTextContent('meshi does not look at it again by itself, and does not move it back later either: you decide.');
    expect(buttons(panel)).toContain('Make ready for an install…');
    expect(buttons(panel)).not.toContain('Move it now');
  });

  it('is not moved back where its data is to be kept: the panel says that it can be installed as it is, and what a move does', async () => {
    const state = restarted();
    delete state.operationRequests[`default/${ROBOT}`];
    const h = hostOf(state);
    const why = 'it restarted: its own system runs again; meshi does not move it back: its data was to be kept';
    h.rescue = { ...h.rescue!, message: why };
    decideToKeep(state, h);
    syncAcquisition(state, 'default', 'robot-main');
    const { user, panel } = await open(state);
    expect(screen.getByTestId('phase-badge')).toHaveTextContent('Pending');
    expect(screen.getByTestId('phase-words')).toHaveTextContent('not in the rescue system');
    expect(panel.getByTestId('rescue-said')).toHaveTextContent(why);
    expect(panel.getByTestId('rescue-required')).toHaveTextContent('It can be installed as it is, without a move to the rescue system. After the move an install can start from the rescue system, if meshi finds its old system by the host key, and that shuts down for it.');
    // A person may move it all the same, and the box for the reset is not ticked.
    await user.click(panel.getByRole('button', { name: 'Make ready for an install…' }));
    const dialog = within(screen.getByRole('dialog'));
    expect(dialog.getByTestId('then-decide')).toHaveTextContent('Otherwise, or where it is reset, it has to start from its disks once more before the install.');
    expect(dialog.getByRole('checkbox', { name: /^Reset it if it does not shut down/ })).not.toBeChecked();
    await user.type(dialog.getByRole('textbox'), `${ROBOT}{Enter}`);
    await waitFor(() => expect(mutations(state).map((m) => m.body)).toEqual([{ action: 'acquire-rescue', confirm: ROBOT, params: { then: 'wait' } }]));
  });
});
