// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { HostDetail } from '../../api/types';
import { acquisitionSetting, looked, rescue } from '../../test/fixtures';
import { createMockState, mutations, syncAcquisition, takeUpOperation, VIEWER_TOKEN, type MockState } from '../../test/mockApi';
import { cameNew, leftToPerson, provedNew, takesNewSince } from '../../test/mockNewServers';
import { renderApp } from '../../test/render';

const ROBOT = 'robot-main-2345678';
const hostOf = (state: MockState): HostDetail => state.hosts.find((h) => h.name === ROBOT) as HostDetail;

/** worker-07 as a server that came to an account whose new servers meshi takes: nobody has logged in to it yet. */
function arrived(): MockState {
  const state = createMockState();
  state.accounts.find((a) => a.name === 'robot-main')!.acquisition = acquisitionSetting({ enabled: true, enabledSince: '2026-12-10T10:00:00Z' }, takesNewSince('2026-12-10T10:20:00Z'));
  cameNew(hostOf(state));
  syncAcquisition(state, 'default', 'robot-main');
  return state;
}

/** The same once it proved that it is new: its move waits for its turn. */
function proved(): MockState {
  const state = arrived();
  provedNew(state, hostOf(state));
  return state;
}

async function open(state: MockState, opts: Parameters<typeof renderApp>[0] = {}) {
  const r = renderApp({ path: `/hosts/default/${ROBOT}`, state, ...opts });
  const panel = within(await screen.findByTestId('rescue-panel'));
  await waitFor(() => expect(state.requests.some((q) => q.path === '/api/v1/accounts?namespace=default')).toBe(true));
  return { ...r, panel };
}

const buttons = (panel: Pick<typeof screen, 'queryAllByRole'>) => panel.queryAllByRole('button').map((b) => b.textContent);
const actions = () => within(screen.getByRole('group', { name: 'Host actions' }));

beforeEach(() => void vi.useFakeTimers({ toFake: ['Date'], now: new Date('2026-12-12T09:55:00Z') }));
afterEach(() => void vi.useRealTimers());

describe('a new server that meshi moves to the rescue system by itself', () => {
  it('says so before meshi logged in, with what it has to prove', async () => {
    const { panel } = await open(arrived());
    expect(panel.getByTestId('rescue-said')).toHaveTextContent(/^A new server: meshi moves it there by itself\.$/);
    expect(panel.getByTestId('rescue-new-server')).toHaveTextContent(
      "First it has to prove that it is new. meshi logs in with the account's key and looks: the server's system is younger than the last listing without it, nobody has used it, and there is nothing else on its disks. Else it waits for you.",
    );
    expect(screen.getByTestId('phase-words')).toHaveTextContent('a new server: meshi makes it ready by itself');
    expect(buttons(panel)).toEqual(['Make ready for an install…', 'Leave alone…']);
  });

  it('waits for somebody where it is off: meshi switches none on', async () => {
    const state = arrived();
    hostOf(state).power = 'off';
    const { panel } = await open(state);
    expect(panel.getByTestId('rescue-said')).toHaveTextContent(/^A new server, but off\.$/);
    expect(panel.getByTestId('rescue-new-server')).toHaveTextContent(
      'Switch it on at the ISP: meshi then looks whether it is new, and moves it there by itself. Or make it ready yourself. Switched on here, it is yours, and meshi leaves it to you.',
    );
    expect(screen.getByTestId('phase-words')).toHaveTextContent('a new server, but off: switch it on at the ISP');
    expect(buttons(panel)).toEqual(['Make ready for an install…', 'Leave alone…']);
  });

  it('says its place once the move is asked for, who asked, and what never happens', async () => {
    const { panel } = await open(proved());
    expect(panel.getByTestId('rescue-state')).toHaveTextContent('moving');
    expect(panel.getByTestId('rescue-said')).toHaveTextContent(/^A new server: meshi moves it there by itself: it is next\.$/);
    expect(panel.getByTestId('rescue-new-server')).toHaveTextContent(
      'meshi asks its fresh system to shut down, and never resets it. If it does not shut down, it runs on, and you decide. Cancel… in the line of the last operation has it run on, too.',
    );
    expect(screen.getByTestId('phase-words')).toHaveTextContent('a new server, waits to move to the rescue system: it is next');
    expect(screen.getByTestId('last-operation')).toHaveTextContent('requested by meshi, as the server is a new one,');
    // What the account's rule says about its disks is told as that.
    expect(await screen.findByText(/^Decided by the account's rule for new servers: erase everything\./)).toBeInTheDocument();
  });

  it('is told while it moves, without a button', async () => {
    const state = proved();
    takeUpOperation(state, 'default', ROBOT);
    const { panel } = await open(state);
    expect(panel.getByTestId('rescue-said')).toHaveTextContent(/^A new server: meshi restarts it into the rescue system now\.$/);
    expect(panel.getByTestId('rescue-new-server')).not.toHaveTextContent('Cancel…');
    expect(buttons(panel)).toEqual([]);
    expect(screen.getByTestId('phase-words')).toHaveTextContent('a new server, moving to the rescue system');
  });

  it('is told to those who may only read, without a word of what they could do', async () => {
    const { panel } = await open(proved(), { token: VIEWER_TOKEN });
    expect(panel.getByTestId('rescue-said')).toHaveTextContent('meshi moves it there by itself');
    expect(panel.getByTestId('rescue-new-server')).not.toHaveTextContent('Cancel…');
    expect(buttons(panel)).toEqual([]);
  });

  it('is left to the person who cancels its move, for good', async () => {
    const state = proved();
    const { user, panel } = await open(state);
    await user.click(within(screen.getByTestId('last-operation')).getByRole('button', { name: 'Cancel…' }));
    const dialog = within(screen.getByRole('dialog'));
    expect(dialog.getByTestId('cancel-new-server')).toHaveTextContent('meshi does not try it again with this server then: its fresh system runs, and you decide.');
    expect(dialog.queryByTestId('cancel-return')).not.toBeInTheDocument();
    await user.click(dialog.getByRole('button', { name: 'Withdraw request' }));
    await waitFor(() => expect(hostOf(state).acquisition.arrival).toBe('Before'));
    await waitFor(() => expect(panel.getByTestId('rescue-said')).toHaveTextContent('a new server that meshi left to a person: somebody withdrew the move that meshi had asked for'));
    // The rule's decision went with it: a person decides about the disks.
    expect(state.disks[`default/${ROBOT}`]?.decision).toBeNull();
  });

  it('is left to whoever leaves it alone or restarts it, and each dialog says so first', async () => {
    const state = arrived();
    const { user, panel } = await open(state);
    const ends = 'It is a new server: meshi does not move it to the rescue system by itself then.';
    await user.click(panel.getByRole('button', { name: 'Leave alone…' }));
    expect(screen.getByRole('dialog')).toHaveTextContent(ends);
    await user.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Cancel' }));
    await user.click(actions().getByRole('button', { name: 'Reboot' }));
    expect(within(screen.getByRole('dialog')).getByTestId('leaves-rescue')).toHaveTextContent(ends);
    await user.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Reboot' }));
    await waitFor(() => expect(mutations(state).map((m) => m.body)).toEqual([{ action: 'reboot' }]));
    expect(hostOf(state).acquisition.arrival).toBe('Before');
  });

  it('is left to whoever accepts it, enters a login of its own, archives its host or changes its reverse DNS, and each dialog says so first', async () => {
    const state = arrived();
    const h = hostOf(state);
    // An acquisition that failed: it can be tried again, with another login, or accepted.
    h.acquisition = { ...h.acquisition, state: 'failed', message: 'the server refused every login' };
    const { user } = await open(state);
    const ends = 'It is a new server: meshi does not move it to the rescue system by itself then.';
    const acquisition = within(screen.getByTestId('acquisition-panel'));
    for (const button of [
      acquisition.getByRole('button', { name: 'Accept…' }),
      acquisition.getByRole('button', { name: 'Enter login…' }),
      screen.getByRole('button', { name: 'Archive…' }),
      screen.getByRole('button', { name: 'Edit the reverse DNS of 192.0.2.17' }),
    ]) {
      await user.click(button);
      expect(screen.getByRole('dialog')).toHaveTextContent(ends);
      await user.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Cancel' }));
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    }
    expect(mutations(state)).toEqual([]);
    await user.click(screen.getByRole('button', { name: 'Edit the reverse DNS of 192.0.2.17' }));
    const name = within(screen.getByRole('dialog')).getByRole('textbox');
    await user.clear(name);
    await user.type(name, 'new.example.com');
    await user.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Save' }));
    await waitFor(() => expect(mutations(state)).toHaveLength(1));
    expect(h.acquisition.arrival).toBe('Before');
  });

  it('is left to whoever has it in maintenance or decides about its disks, which stands where they do it', async () => {
    const state = proved();
    const { user } = await open(state);
    expect(await screen.findByTestId('decision-new-server')).toHaveTextContent(
      'It is a new server that meshi moves to the rescue system by itself. It does not do that any more once somebody decides about its disks, or takes a decision back.',
    );
    const maintenance = screen.getByRole('switch', { name: 'Maintenance' });
    expect(maintenance).toHaveAccessibleDescription('A host in maintenance is not given to clusters. It is a new server: meshi does not move it to the rescue system by itself then.');
    await user.click(maintenance);
    await waitFor(() => expect(hostOf(state).acquisition).toMatchObject({ arrival: 'Before', arrivalMessage: 'its host was in maintenance' }));
    await waitFor(() => expect(maintenance).toHaveAccessibleDescription('A host in maintenance is not given to clusters.'));
    expect(screen.queryByTestId('decision-new-server')).not.toBeInTheDocument();
  });

  it('says none of that to those who may only read', async () => {
    await open(proved(), { token: VIEWER_TOKEN });
    expect(await screen.findByText(/^Decided by the account's rule for new servers/)).toBeInTheDocument();
    expect(screen.queryByTestId('decision-new-server')).not.toBeInTheDocument();
    expect(screen.queryByText(/does not move it to the rescue system by itself then/)).not.toBeInTheDocument();
  });

  it('is in the way of a look only while its move waits', async () => {
    await open(proved());
    expect(actions().getByRole('button', { name: 'Reboot' })).toBeEnabled();
    expect(actions().getByRole('button', { name: 'Inspect' })).toBeDisabled();
    expect(actions().getByRole('button', { name: 'Inspect' })).toHaveAttribute('title', 'It is a new server, and meshi moves it to the rescue system by itself: cancel that first, or wait for it');
  });

  it('says what an install of somebody takes the place of', async () => {
    const state = proved();
    const { user } = await open(state);
    await user.click(screen.getByRole('button', { name: 'More actions' }));
    await user.click(screen.getByRole('menuitem', { name: 'Acquire through rescue…' }));
    expect((await screen.findByRole('dialog')).textContent).toContain('It is a new server that meshi moves to the rescue system by itself. This takes the place of that: meshi does not move it there by itself then.');
    expect(mutations(state)).toEqual([]);
  });

  it('has whoever installs before it waits there decide about its disks themselves', async () => {
    const state = proved();
    const { user } = await open(state);
    await user.click(screen.getByRole('button', { name: 'More actions' }));
    await user.click(screen.getByRole('menuitem', { name: 'Install OS…' }));
    const dialog = within(await screen.findByRole('dialog'));
    expect(await dialog.findByTestId('install-decide-again')).toHaveTextContent(
      "The account's rule for new servers decided. That holds for an install only while the server waits in the rescue system: look at its disks and decide yourself.",
    );
    expect(dialog.queryByTestId('install-decision')).not.toBeInTheDocument();
    expect(dialog.queryByRole('button', { name: 'Keep the decision as it is' })).not.toBeInTheDocument();
  });

  it('is told by who deletes its host that the next one is not new', async () => {
    const state = arrived();
    await open(state);
    expect(screen.getByTestId('delete-new-server')).toHaveTextContent('The server is a new one that meshi moves to the rescue system by itself. The new host is not: it waits for you.');
    expect(screen.queryByTestId('delete-forgets')).not.toBeInTheDocument();
  });
});

describe('a new server that meshi left to a person', () => {
  it('says why, and is made ready like any other', async () => {
    const state = arrived();
    const h = hostOf(state);
    h.acquisition = { ...h.acquisition, state: 'acquired', message: '' };
    h.disks = looked('data').summary;
    leftToPerson(state, h, 'there is more on its disks than a fresh system', '2026-12-12T09:52:00Z');
    const { panel } = await open(state);
    expect(panel.getByTestId('rescue-said')).toHaveTextContent('a new server that meshi left to a person: there is more on its disks than a fresh system');
    expect(panel.queryByTestId('rescue-new-server')).not.toBeInTheDocument();
    expect(buttons(panel)).toEqual(['Make ready for an install…']);
    expect(screen.getByText('a new server that meshi leaves to a person: there is more on its disks than a fresh system')).toBeInTheDocument();
    // Its account knows it from now on: a new host of it is not new either.
    await waitFor(() => expect(screen.queryByTestId('delete-forgets')).not.toBeInTheDocument());
  });
});

describe('a new server that waits in the rescue system', () => {
  /** The same once meshi moved it there. */
  function waiting(): MockState {
    const state = proved();
    const h = hostOf(state);
    delete state.operationRequests[`default/${ROBOT}`];
    Object.assign(h, { rescue: rescue({ by: 'meshi', ownSystemKnown: true }), phase: 'Available' });
    return state;
  }

  it('is ready for an install by the rule, until somebody decides otherwise', async () => {
    const state = waiting();
    const { panel } = await open(state);
    expect(panel.getByTestId('rescue-state')).toHaveTextContent('ready');
    expect(buttons(panel)).toContain('Install OS…');
    expect(screen.queryByTestId('phase-words')).not.toHaveTextContent('a new server');
    expect(await screen.findByText(/^Decided by the account's rule for new servers: erase everything\./)).toBeInTheDocument();
  });

  it('stays one where somebody has it start a fresh rescue system, unless its own system ran or it is off', async () => {
    const said = "The account's rule for new servers says that they may be erased. That";
    for (const [its, power, holds, then, arrival] of [
      [rescue({ by: 'meshi', state: 'NoAnswer' }), 'on', `${said} holds as long as the server waits in the rescue system.`, false, 'New'],
      // Off, it waits there no more for the rule, whatever the last look said.
      [rescue({ by: 'meshi', state: 'NoAnswer' }), 'off', `${said} ends as soon as somebody moves the server.`, true, 'Before'],
      [rescue({ state: 'NotThere', message: 'it restarted: its own system runs again', readyAt: null, clean: null }), 'on', `${said} ends as soon as somebody moves the server.`, true, 'Before'],
    ] as const) {
      const state = waiting();
      Object.assign(hostOf(state), { rescue: its, power });
      const { user, unmount } = await open(state);
      await user.click(screen.getByRole('button', { name: 'More actions' }));
      await user.click(screen.getByRole('menuitem', { name: 'Acquire through rescue…' }));
      const dialog = within(await screen.findByRole('dialog'));
      await user.click(dialog.getByRole('radio', { name: 'Leave it in the rescue system, ready for an install' }));
      expect(await dialog.findByTestId('disks-past')).toHaveTextContent(holds);
      expect(dialog.queryByTestId('then-decide') !== null).toBe(then);
      await user.type(dialog.getByRole('textbox'), ROBOT);
      await user.click(dialog.getByRole('button', { name: 'Acquire through rescue' }));
      await waitFor(() => expect(mutations(state)).toHaveLength(1));
      expect(hostOf(state).acquisition.arrival).toBe(arrival);
      unmount();
    }
  });

  it('is installed there, and says before that that the rule holds only as long as it waits', async () => {
    const state = waiting();
    const { user, panel } = await open(state);
    await user.click(panel.getByRole('button', { name: 'Install OS…' }));
    const dialog = within(await screen.findByRole('dialog', { name: 'Install an operating system on worker-07' }));
    await waitFor(() => expect(dialog.getByRole('button', { name: 'Next' })).toBeEnabled());
    await user.click(dialog.getByRole('button', { name: 'Next' }));
    await waitFor(() => expect(dialog.getByRole('radio', { name: 'debian-13' })).toBeEnabled());
    await user.click(dialog.getByRole('radio', { name: 'debian-13' }));
    await user.click(dialog.getByRole('button', { name: 'Next' }));
    const last = within(await screen.findByRole('dialog', { name: 'Install Debian 13 on worker-07' }));
    expect(last.getAllByRole('listitem')[1]).toHaveTextContent("The install goes on from there: the server is not restarted before ump's rescue system runs.");
    expect(last.getByTestId('install-from-there')).toHaveTextContent(
      "If the server's own system runs again, or one that nobody knows, the install ends and restarts nothing: the account's rule for new servers decided for the server as it waits there.",
    );
    expect(last.queryByTestId('takes-return')).not.toBeInTheDocument();
  });
});
