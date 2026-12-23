// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { screen, waitFor, within } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { describe, expect, it } from 'vitest';
import type { DiskPlanRequest, HostDetail, HostInstall, Operation, Permission, Session } from '../../api/types';
import { START_ORDER_HELP } from '../../lib/install';
import { newHostKeyLabel } from '../../lib/rescue';
import { installEntry, looked } from '../../test/fixtures';
import { createMockState, mutations, VIEWER_TOKEN, type MockState } from '../../test/mockApi';
import { mockDecision, mockPlan, noteDisks } from '../../test/mockDisks';
import { renderApp } from '../../test/render';

const ROBOT = 'robot-main-2345678';
const KEY = `default/${ROBOT}`;
const ID = '7q2t9k3x1m5a8';

const hostOf = (state: MockState): HostDetail => state.hosts.find((h) => h.name === ROBOT) as HostDetail;

/** An install of anna's at a step, or how it ended. */
function install(over: Partial<Operation> = {}): Operation {
  return {
    id: ID,
    action: 'install',
    state: 'Running',
    message: '',
    requestedBy: 'user:anna',
    requestedAt: '2026-12-17T20:30:00Z',
    startedAt: '2026-12-17T20:30:00Z',
    finishedAt: null,
    step: 'wait-image',
    stepIndex: 6,
    stepCount: 13,
    progress: '',
    cleanup: false,
    ...over,
  };
}

/** An install that ended, with its message. */
const ended = (state: Operation['state'], message: string) => install({ state, message, step: '', stepIndex: 0, stepCount: 0, finishedAt: '2026-12-17T20:52:00Z' });

/** The message of an install that failed while it wrote, as the host controller words it. */
const HALF =
  'Writing had begun: the image could not be fetched to its end. The old system is gone. It waits in the rescue system; cleanup: done; the disks may be half-written: install again, or release';

/**
 * The robot host with data on its disks, the NVMe disks decided for the
 * new system, op as its lastOperation (its request kept while it runs)
 * and these installs.
 */
function stateWith(op: Operation, installs: HostInstall[] = []): MockState {
  const state = createMockState();
  const h = hostOf(state);
  const { summary, answer } = looked('data');
  h.disks = summary;
  state.disks[KEY] = { ...answer, host: ROBOT, resourceVersion: '1' };
  const wish: DiskPlanRequest = {
    way: 'disks',
    allow: 'listed',
    disks: [
      { key: 'd4405e864f0', use: 'system' },
      { key: 'd4187e1379f', use: 'system' },
      { key: 'dca709b3269', use: 'leave' },
    ],
  };
  const kept = state.disks[KEY];
  kept.decision = { ...mockDecision(mockPlan(h, kept, wish), wish, 'user:anna', false, ''), survey: kept.survey?.hash ?? '' };
  noteDisks(h, kept);
  h.lastOperation = op;
  h.installs = installs;
  if (op.state === 'Running' || op.state === 'Pending') state.operationRequests[KEY] = op;
  return state;
}

async function openRobot(state: MockState, opts: Parameters<typeof renderApp>[0] = {}) {
  const r = renderApp({ path: `/hosts/default/${ROBOT}`, state, ...opts });
  await screen.findByRole('heading', { level: 1, name: 'worker-07' });
  return r;
}

/** A session that holds exactly these permissions in the namespace default. */
const holding = (...permissions: Permission[]) =>
  http.get('*/api/v1/session', () =>
    HttpResponse.json<Session>({
      principal: { name: 'token:op', kind: 'Token', method: 'token', mfa: false, authTime: null },
      session: null,
      permissions: { default: ['inventory.read', ...permissions] },
      roles: [],
    }),
  );

const groups = () =>
  within(screen.getByRole('list', { name: 'Where the installation is' }))
    .getAllByRole('listitem')
    .map((li) => `${li.textContent?.replace('from here on the disks are written:', '| ') ?? ''}=${li.getAttribute('data-state') ?? ''}`);

describe('where an installation is', () => {
  it('shows the steps grouped, the line, and that nothing has been written yet; Cancel says the old system starts again', async () => {
    const state = stateWith(install());
    const { user } = await openRobot(state);
    expect(groups()).toEqual([
      'looked again=done',
      '›rescue system=current',
      '›checking the disks=todo',
      '| installing=todo',
      '›starting=todo',
      '›looking after=todo',
    ]);
    expect(screen.getByText('from here on the disks are written')).toBeInTheDocument();
    expect(screen.getByTestId('install-written')).toHaveTextContent('Nothing has been written yet.');
    expect(screen.getByTestId('operation-step')).toHaveTextContent('step 6 of 13: wait-image');
    await user.click(screen.getByRole('button', { name: 'Cancel: the old system starts again…' }));
    const dialog = screen.getByRole('dialog', { name: 'Cancel Install?' });
    expect(within(dialog).getByTestId('cancel-install')).toHaveTextContent('Nothing has been written yet: the old system starts again.');
    await user.click(within(dialog).getByRole('button', { name: 'Cancel operation' }));
    await waitFor(() => expect(mutations(state).map((r) => r.method)).toEqual(['DELETE']));
  });

  it('says since when it writes past the line; Cancel says the disks are half-written', async () => {
    const state = stateWith(install({ step: 'run-installer', stepIndex: 9 }), [installEntry({ operationID: ID, state: 'Running', system: '', finishedAt: null, message: '' })]);
    const { user } = await openRobot(state);
    expect(groups()).toEqual([
      'looked again=done',
      '›rescue system=done',
      '›checking the disks=done',
      '| installing=current',
      '›starting=todo',
      '›looking after=todo',
    ]);
    expect(screen.getByTestId('install-written')).toHaveTextContent('Writing since 20:41.');
    expect(screen.queryByRole('button', { name: /old system starts again/ })).not.toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Cancel…' }));
    expect(within(screen.getByRole('dialog', { name: 'Cancel Install?' })).getByTestId('cancel-install')).toHaveTextContent(
      'The disks are half-written: the server stays in the rescue system until you install again or release it.',
    );
  });

  it('cleaning up after the line: the disks are half-written', async () => {
    const state = stateWith(install({ step: 'leave-rescue', stepIndex: 1, stepCount: 1, cleanup: true }), [installEntry({ operationID: ID, state: 'Running' })]);
    await openRobot(state);
    expect(screen.getByTestId('install-written')).toHaveTextContent('The disks are half-written.');
    expect(screen.queryByRole('button', { name: /Cancel/ })).not.toBeInTheDocument();
  });

  it('an installer that stopped before it wrote: its cleanup starts the old system, and nothing has been written', async () => {
    // the host has the install's entry from before the installer's start
    const state = stateWith(install({ step: 'boot-back', stepIndex: 2, stepCount: 3, cleanup: true }), [
      installEntry({ operationID: ID, state: 'Running', system: '', finishedAt: null, message: '' }),
    ]);
    await openRobot(state);
    expect(screen.getByTestId('install-written')).toHaveTextContent('Nothing has been written yet.');
    expect(screen.queryByText('The disks are half-written.')).not.toBeInTheDocument();
  });

  it('installing again after one that wrote: nothing written by this one, but Cancel brings no old system back', async () => {
    const state = stateWith(install({ id: 'op-2' }), [installEntry({ operationID: ID, state: 'Failed', system: '', message: HALF })]);
    state.disks[KEY]!.written = { operationID: ID, at: '2026-12-17T20:41:00Z', disks: [] };
    const { user } = await openRobot(state);
    expect(await screen.findByText('This install has written nothing yet, but an earlier one wrote to the disks.')).toBeInTheDocument();
    expect(screen.queryByText('Nothing has been written yet.')).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /old system starts again/ })).not.toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Cancel…' }));
    expect(within(screen.getByRole('dialog', { name: 'Cancel Install?' })).getByTestId('cancel-install')).toHaveTextContent(
      'An earlier install wrote to the disks: the server stays in the rescue system until you install again or release it.',
    );
  });

  it('installing again after one that wrote, once this one took the decision: the earlier install says it', async () => {
    // take-decision put this install's disks in place of the earlier one's
    const state = stateWith(install({ id: 'op-2', step: 'take-decision', stepIndex: 8 }), [installEntry({ operationID: ID, state: 'Failed', system: '', message: HALF })]);
    state.disks[KEY]!.written = { operationID: 'op-2', at: '2026-12-17T20:41:00Z', disks: [] };
    await openRobot(state);
    expect(await screen.findByText('This install has written nothing yet, but an earlier one wrote to the disks.')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Cancel…' })).toBeInTheDocument();
  });
});

describe('how an installation ends', () => {
  it('not installed, the disks changed: look at it and decide again', async () => {
    const state = stateWith(ended('Failed', 'Nothing was written and worker-07 was not restarted. Since anna decided: "data/mail" (40 GB) is new'));
    const kept = state.disks[KEY]!;
    kept.lastCheck = { operationID: ID, at: null, result: 'Different', decision: kept.decision!.hash, survey: kept.survey!.hash, differences: ['"data/mail" (40 GB) is new'], plan: '' };
    noteDisks(hostOf(state), kept);
    const { user } = await openRobot(state);
    expect(await screen.findByTestId('install-end-heading')).toHaveTextContent('Not installed.');
    expect(screen.getByTestId('last-operation')).toHaveTextContent('Nothing was written and worker-07 was not restarted. Since anna decided: "data/mail" (40 GB) is new');
    await user.click(await within(screen.getByTestId('install-end')).findByRole('button', { name: 'Look at it and decide again' }));
    const dialog = within(screen.getByRole('dialog', { name: 'Install an operating system on worker-07' }));
    expect(await dialog.findByTestId('install-decide-again')).toHaveTextContent(/^Something changed since anna decided/);
  });

  it('not installed, nothing changed: install again', async () => {
    await openRobot(stateWith(ended('Failed', 'Nothing was written. worker-07 starts its old system again.')));
    expect(await screen.findByTestId('install-end-heading')).toHaveTextContent('Not installed.');
    expect(await screen.findByRole('button', { name: 'Install again…' })).toBeInTheDocument();
  });

  it('the installer stopped before it wrote: not installed, also with the entry it had', async () => {
    const message = 'run-installer failed: the installer stopped before anything was written to the disks; cleanup: done';
    const state = stateWith({ ...ended('Failed', message), step: 'restore-hold' }, [installEntry({ operationID: ID, state: 'Failed', system: '', message })]);
    const { user } = await openRobot(state);
    expect(await screen.findByTestId('install-end-heading')).toHaveTextContent('Not installed.');
    expect(screen.queryByText('Failed while writing.')).not.toBeInTheDocument();
    // nothing of this install is filled in: it wrote nothing
    await user.click(await screen.findByRole('button', { name: 'Install again…' }));
    const dialog = within(screen.getByRole('dialog', { name: 'Install an operating system on worker-07' }));
    await user.click(await dialog.findByRole('button', { name: 'Next' }));
    expect(await dialog.findByRole('radiogroup', { name: 'OS profile' })).toBeInTheDocument();
    expect(dialog.getByLabelText('Host name of the new system')).toHaveValue('worker-07');
  });

  it('offers no next step the API would refuse, and says why', async () => {
    const state = stateWith(ended('Failed', 'Nothing was written. worker-07 starts its old system again.'));
    state.accounts.find((a) => a.name === 'robot-main')!.paused = true;
    await openRobot(state);
    const button = await within(screen.getByTestId('install-end')).findByRole('button', { name: 'Install again…' });
    await waitFor(() => expect(button).toBeDisabled());
    expect(screen.getByTestId('install-end-problem')).toHaveTextContent('The account is paused');
  });

  it.each([
    ['who may write the account what to turn on', 'accounts.write', 'turn on'],
    ['others that an admin can', 'hosts.update', 'an admin can turn on'],
  ] as const)('tells %s where Hetzner Cloud reports no host key for its rescue system', async (_, permission, words) => {
    const state = stateWith(ended('Failed', 'Nothing was written. worker-07 starts its old system again.'));
    state.accounts.find((a) => a.name === 'robot-main')!.type = 'hetzner-cloud';
    await openRobot(state, { overrides: [holding('hosts.operate', 'hosts.install', permission)] });
    const button = await within(screen.getByTestId('install-end')).findByRole('button', { name: 'Install again…' });
    await waitFor(() => expect(button).toBeDisabled());
    expect(screen.getByTestId('install-end-problem')).toHaveTextContent(
      `Hetzner Cloud reports no host key for its rescue system: ${words} "${newHostKeyLabel(false)}" in the account's SSH settings`,
    );
  });

  it('offers no next step for a server the account does not list any more', async () => {
    const state = stateWith(ended('Failed', 'Nothing was written. worker-07 starts its old system again.'));
    hostOf(state).phase = 'Missing';
    await openRobot(state);
    expect(await within(screen.getByTestId('install-end')).findByRole('button', { name: 'Install again…' })).toBeDisabled();
    expect(screen.getByTestId('install-end-problem')).toHaveTextContent('The account does not list the server');
  });

  it('failed while writing: install again, with the same decision and profile filled in', async () => {
    const message = HALF;
    const state = stateWith(ended('Failed', message), [
      installEntry({ operationID: ID, state: 'Failed', profile: 'ubuntu-26.04', hostname: 'web-01.example.com', system: '', message }),
    ]);
    state.disks[KEY]!.decision!.usedBy = ID;
    const { user } = await openRobot(state);
    expect(await screen.findByTestId('install-end-heading')).toHaveTextContent('Failed while writing.');
    await user.click(await screen.findByRole('button', { name: 'Install again…' }));
    const dialog = within(screen.getByRole('dialog', { name: 'Install an operating system on worker-07' }));
    expect(await dialog.findByTestId('decision-line')).toHaveTextContent(/^Decided: disk by disk/);
    await user.click(dialog.getByRole('button', { name: 'Next' }));
    expect(await dialog.findByRole('radio', { name: 'ubuntu-26.04' })).toBeChecked();
    expect(dialog.getByLabelText('Host name of the new system')).toHaveValue('web-01.example.com');
    await user.click(dialog.getByRole('button', { name: 'Next' }));
    expect(await screen.findByRole('button', { name: 'Erase 2 disks and install' })).toBeDisabled();
  });

  it('ended before its installer after one that failed while writing: install again, with that one filled in', async () => {
    // no entry of its own; the host controller's message says that the disks may be half-written
    const message = 'wait-image of install failed: cancelled by user:anna; cleanup: done; the disks may be half-written: install again, or release';
    const state = stateWith(ended('Failed', message), [
      installEntry({ operationID: 'op-1', state: 'Failed', profile: 'ubuntu-26.04', hostname: 'web-01.example.com', system: '', message: HALF }),
    ]);
    state.disks[KEY]!.decision!.usedBy = 'op-1';
    const { user } = await openRobot(state);
    expect(await screen.findByTestId('install-end-heading')).toHaveTextContent('Not installed.');
    await user.click(await screen.findByRole('button', { name: 'Install again…' }));
    const dialog = within(screen.getByRole('dialog', { name: 'Install an operating system on worker-07' }));
    await user.click(await dialog.findByRole('button', { name: 'Next' }));
    expect(await dialog.findByRole('radio', { name: 'ubuntu-26.04' })).toBeChecked();
    expect(dialog.getByLabelText('Host name of the new system')).toHaveValue('web-01.example.com');
  });

  it('the old system started: how to change the start order', async () => {
    const message = 'The new system is installed, but worker-07 started the old one from V1G0CCCC. Nothing is lost; cleanup: done; the disks may be half-written: install again, or release';
    await openRobot(stateWith(ended('Failed', message), [installEntry({ operationID: ID, state: 'Failed', message })]));
    expect(await screen.findByTestId('install-end-heading')).toHaveTextContent('Installed, but the old system started.');
    expect(screen.getByRole('link', { name: /How to change the start order/ })).toHaveAttribute('href', START_ORDER_HELP);
    expect(START_ORDER_HELP).toMatch(/docs\/troubleshooting\.md#the-old-system-started-again$/);
  });

  it("something that was to stay is missing: says what, in ump's sentences", async () => {
    const vm1 = 'data/vm1 was to stay, and it is not there';
    const backup = '"backup" on V1G0CCCC was to stay, and it is not there';
    const state = stateWith(ended('Succeeded', `Installed, but not mounted or not there: ${vm1}; ${backup}`), [installEntry({ operationID: ID, way: 'disks' })]);
    state.disks[KEY]!.afterwards = { operationID: ID, at: '2026-12-17T20:52:00Z', result: 'Failed', missing: [vm1, backup] };
    hostOf(state).hold = { reason: 'Install', operationID: ID, by: 'user:anna', at: '2026-12-17T20:52:00Z', note: '' };
    hostOf(state).phase = 'Held';
    await openRobot(state);
    expect(await screen.findByTestId('install-end-heading')).toHaveTextContent('Installed, but not everything that was to stay is there.');
    expect(screen.getByTestId('install-afterwards')).toHaveTextContent(`Not mounted or not there: ${vm1}; ${backup}.`);
    expect(screen.getByTestId('install-afterwards')).not.toHaveTextContent('“');
    expect(within(screen.getByTestId('install-end')).getByRole('button', { name: 'Release…' })).toBeInTheDocument();
  });

  it('nobody could look afterwards: the message says why', async () => {
    const message = 'Debian 13 is installed as web-01, but nobody could look at its disks afterwards (the decision about the disks was removed meanwhile). Held until someone releases it';
    const state = stateWith(ended('Succeeded', message), [installEntry({ operationID: ID, way: 'disks' })]);
    state.disks[KEY]!.afterwards = { operationID: ID, at: '2026-12-17T20:52:00Z', result: 'NotLooked', missing: [] };
    await openRobot(state);
    expect(await screen.findByTestId('install-afterwards')).toHaveTextContent('Nobody could look whether what was to stay is there; the message says why.');
    expect(screen.getByTestId('last-operation')).toHaveTextContent('(the decision about the disks was removed meanwhile)');
    expect(screen.queryByText(/could not log in/)).not.toBeInTheDocument();
  });

  it('installed: the system, what the look afterwards found, and Release…', async () => {
    const state = stateWith(ended('Succeeded', 'Debian 13 is installed as web-01.example.com. Held until someone releases it'), [
      installEntry({ operationID: ID, way: 'disks' }),
    ]);
    state.disks[KEY]!.afterwards = { operationID: ID, at: '2026-12-17T20:52:00Z', result: 'Passed', missing: [] };
    hostOf(state).hold = { reason: 'Install', operationID: ID, by: 'user:anna', at: '2026-12-17T20:52:00Z', note: '' };
    hostOf(state).phase = 'Held';
    const { user } = await openRobot(state);
    expect(await screen.findByTestId('install-end-heading')).toHaveTextContent('Debian 13 is installed.');
    expect(await screen.findByTestId('install-afterwards')).toHaveTextContent('Everything that was to stay is there.');
    await user.click(within(screen.getByTestId('install-end')).getByRole('button', { name: 'Release…' }));
    expect(screen.getByRole('dialog', { name: 'Release worker-07?' })).toBeInTheDocument();
  });

  it("puts the server's names in a <bdi> each: what is missing, and a system whose profile is not listed", async () => {
    const name = '"data/\u202egnissim ton\u202c" was to stay, and it is not there';
    const pg = 'data/pg was to stay, and it is not there';
    const state = stateWith(ended('Succeeded', `Installed, but not mounted or not there: ${name}; ${pg}`), [
      installEntry({ operationID: ID, way: 'disks', profile: 'gone-profile', system: 'Some\u202eOS', imageVersion: '\u202e2026' }),
    ]);
    state.disks[KEY]!.afterwards = { operationID: ID, at: '2026-12-17T20:52:00Z', result: 'Failed', missing: [name, pg] };
    await openRobot(state);
    const after = await screen.findByTestId('install-afterwards');
    expect([...after.querySelectorAll('bdi')].map((b) => b.textContent)).toEqual([name, pg]);
    expect(after).toHaveTextContent(`Not mounted or not there: ${name}; ${pg}.`);
  });

  it('names an installed system whose profile is not listed as the installer did, in a <bdi>', async () => {
    const state = stateWith(ended('Succeeded', 'Installed'), [
      installEntry({ operationID: ID, profile: 'gone-profile', system: 'Some\u202eOS', rescueVersion: '\u202e1', imageVersion: '\u202e2', message: 'Installed \u202eit' }),
    ]);
    await openRobot(state);
    const heading = await screen.findByTestId('install-end-heading');
    expect(heading).toHaveTextContent('“Some\u202eOS” is installed.');
    expect(heading.querySelector('bdi')?.textContent).toBe('Some\u202eOS');
    const entry = within(screen.getByTestId('installs-panel')).getByTestId('install-entry');
    const isolated = [...entry.querySelectorAll('bdi')].map((b) => b.textContent);
    expect(isolated).toEqual(expect.arrayContaining(['Some\u202eOS', '\u202e1', '\u202e2', 'Installed \u202eit']));
  });

  it('offers a viewer no next step', async () => {
    const state = stateWith(ended('Failed', 'Nothing was written. worker-07 starts its old system again.'));
    await openRobot(state, { token: VIEWER_TOKEN });
    expect(await screen.findByTestId('install-end-heading')).toHaveTextContent('Not installed.');
    expect(screen.queryByRole('button', { name: /Install again|Look at it/ })).not.toBeInTheDocument();
  });
});

describe('the installs of a host', () => {
  it('lists them newest first, and offers to point the reverse DNS at the new host name', async () => {
    const state = stateWith(ended('Succeeded', 'Debian 13 is installed as web-01.example.com. Held until someone releases it'), [
      installEntry({ operationID: 'older', profile: 'ubuntu-24.04', system: 'Ubuntu 24.04', hostname: 'old', startedAt: '2026-12-10T10:00:00Z', finishedAt: '2026-12-10T10:20:00Z' }),
      installEntry({ operationID: ID }),
    ]);
    const { user } = await openRobot(state);
    const panel = within(await screen.findByTestId('installs-panel'));
    expect(panel.getAllByTestId('install-entry').map((e) => e.querySelector('bdi')?.textContent)).toEqual(['Debian GNU/Linux 13 (trixie)', 'Ubuntu 24.04']);
    expect(panel.getAllByTestId('install-entry')[0]).toHaveTextContent('published/debian-13');
    expect(panel.getAllByTestId('install-entry')[0]).toHaveTextContent('rescue system 2026.12.16, image 2026.12.16');
    await user.click(panel.getByRole('button', { name: "Point 192.0.2.17's reverse DNS to web-01.example.com…" }));
    const dialog = screen.getByRole('dialog');
    expect(dialog).toHaveAccessibleName(/192\.0\.2\.17/);
    expect(within(dialog).getByRole('textbox', { name: 'Name' })).toHaveValue('web-01.example.com');
  });

  it('does not offer it for a name without a dot, for a name the entry has already, or without the right', async () => {
    const first = await openRobot(stateWith(ended('Succeeded', ''), [installEntry({ operationID: ID, hostname: 'web-01' })]));
    expect(await screen.findByTestId('installs-panel')).toBeInTheDocument();
    expect(screen.queryByTestId('installs-rdns')).not.toBeInTheDocument();
    first.unmount();
    const second = await openRobot(stateWith(ended('Succeeded', ''), [installEntry({ operationID: ID, hostname: 'worker-07.example.com' })]));
    expect(await screen.findByTestId('installs-panel')).toBeInTheDocument();
    expect(screen.queryByTestId('installs-rdns')).not.toBeInTheDocument();
    second.unmount();
    await openRobot(stateWith(ended('Succeeded', ''), [installEntry({ operationID: ID })]), { token: VIEWER_TOKEN });
    expect(await screen.findByTestId('installs-panel')).toBeInTheDocument();
    expect(screen.queryByTestId('installs-rdns')).not.toBeInTheDocument();
  });

  it('shows no panel for a host meshi installed nothing on', async () => {
    await openRobot(createMockState());
    expect(screen.queryByTestId('installs-panel')).not.toBeInTheDocument();
  });
});
