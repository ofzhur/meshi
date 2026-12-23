// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { screen, waitFor, within } from '@testing-library/react';
import { describe, expect, it } from 'vitest';
import type { DiskWishKeep, HostDetail, HostInstall, Operation } from '../../api/types';
import { installEntry, looked } from '../../test/fixtures';
import { createMockState, mutations, takeUpOperation, type MockState } from '../../test/mockApi';
import { mockDecision, mockPlan, noteDisks } from '../../test/mockDisks';
import { renderApp } from '../../test/render';

const ROBOT = 'robot-main-2345678';
const KEY = `default/${ROBOT}`;
const ID = '7q2t9k3x1m5a8';
const SHUTDOWN = 'The system on the server is shut down, and what runs on it stops. If it is not down after 5 minutes, it is not reset, and nothing is written.';

const hostOf = (state: MockState): HostDetail => state.hosts.find((h) => h.name === ROBOT) as HostDetail;

/** The robot host with data that stays when its system is replaced; with a wish, anna decided so. */
function keepState(wish?: Partial<DiskWishKeep>): MockState {
  const state = createMockState();
  const h = hostOf(state);
  const { summary, answer } = looked('keep');
  h.disks = summary;
  const kept = { ...answer, host: ROBOT, resourceVersion: '1' };
  state.disks[KEY] = kept;
  if (wish) {
    const w = { way: 'keep' as const, keep: { root: '', keepRoot: false, format: [], ...wish } };
    kept.decision = { ...mockDecision(mockPlan(h, kept, w), w, 'user:anna', false, ''), survey: kept.survey?.hash ?? '' };
  }
  noteDisks(h, kept);
  return state;
}

/** The same with an installation of anna's, where it is or how it ended, and its entry. */
function installing(over: Partial<Operation>, entry?: Partial<HostInstall>, wish: Partial<DiskWishKeep> = {}): MockState {
  const state = keepState(wish);
  const op: Operation = {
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
  const h = hostOf(state);
  h.lastOperation = op;
  h.installs = entry ? [installEntry({ operationID: ID, way: 'keep', kept: 5, ...entry })] : [];
  if (op.state === 'Running') state.operationRequests[KEY] = op;
  return state;
}

const ended = (state: Operation['state'], message: string): Partial<Operation> => ({ state, message, step: '', stepIndex: 0, stepCount: 0, finishedAt: '2026-12-17T20:52:00Z' });

async function openRobot(state: MockState) {
  const r = renderApp({ path: `/hosts/default/${ROBOT}`, state });
  await screen.findByRole('heading', { level: 1, name: 'worker-07' });
  return r;
}

/** Opens the install dialog from the danger menu, once the account was read. */
async function openDialog(state: MockState) {
  const r = await openRobot(state);
  const more = await screen.findByRole('button', { name: 'More actions' });
  await waitFor(() => expect(state.requests.some((q) => q.path === '/api/v1/accounts?namespace=default')).toBe(true));
  await r.user.click(more);
  await r.user.click(screen.getByRole('menuitem', { name: 'Install OS…' }));
  return { ...r, dialog: within(await screen.findByRole('dialog', { name: 'Install an operating system on worker-07' })) };
}

type Opened = Awaited<ReturnType<typeof openDialog>>;

/** From the disks page: goes on, picks debian-13 and goes on to the last page. */
async function toConfirm({ user, dialog }: Pick<Opened, 'user' | 'dialog'>) {
  const next = await dialog.findByRole('button', { name: 'Next' });
  await waitFor(() => expect(next).toBeEnabled());
  await user.click(next);
  await waitFor(() => expect(dialog.getByRole('radio', { name: 'debian-13' })).toBeEnabled());
  await user.click(dialog.getByRole('radio', { name: 'debian-13' }));
  await user.click(dialog.getByRole('button', { name: 'Next' }));
  return within(await screen.findByRole('dialog', { name: 'Install Debian 13 on worker-07' }));
}

const steps = (dialog: Pick<typeof screen, 'getAllByRole'>) => dialog.getAllByRole('listitem').map((li) => li.textContent);

describe('installing where the data is kept', () => {
  it('chooses it with one Next, and says what is shut down, what is gone and what stays', async () => {
    const state = keepState();
    const opened = await openDialog(state);
    const { dialog, user, queryClient } = opened;
    await waitFor(() => expect(dialog.getByRole('radio', { name: /^Keep the data, replace the system/ })).toBeChecked());
    await user.click(await waitFor(() => {
      const next = dialog.getByRole('button', { name: 'Next' });
      expect(next).toBeEnabled();
      return next;
    }));

    // only a system that can take the old one's place
    expect(await dialog.findByRole('radio', { name: 'archlinux' })).toBeDisabled();
    expect(dialog.getByRole('radio', { name: 'archlinux' })).toHaveAccessibleDescription(
      expect.stringContaining('Arch Linux cannot be put into existing partitions yet: choose disk by disk'),
    );
    await user.click(dialog.getByRole('radio', { name: 'debian-13' }));
    await user.click(dialog.getByRole('button', { name: 'Next' }));

    const confirm = within(await screen.findByRole('dialog', { name: 'Install Debian 13 on worker-07' }));
    expect(confirm.getByTestId('install-gone')).toHaveTextContent(/^Gone.*“Debian 13”, with \/srv$/);
    expect(confirm.getByTestId('install-stays')).toHaveTextContent(/^Stays“data\/pg”, “data\/backup”, “data\/media”, “data\/vault”, “data\/vm1”$/);
    expect(steps(confirm)).toEqual([
      'meshi looks at the disks again.',
      SHUTDOWN,
      'The server restarts into a rescue system.',
      'There it is checked once more, and so is what the installer says it would write. If anything else would be lost, nothing is written and the old system starts again.',
      "Debian 13 is installed in the old root's place, and the server starts it. What stays is mounted where the old system had it.",
    ]);
    expect(confirm.getByTestId('install-keeps')).toHaveTextContent('Stop your databases first: the shutdown ends them, ready or not. Keeping data is no backup.');

    const button = confirm.getByRole('button', { name: 'Replace the system, keep the data' });
    expect(button).toBeDisabled();
    await user.type(confirm.getByLabelText(`Type ${ROBOT} to confirm`), ROBOT);
    const decision = state.disks[KEY]!.decision!;
    await user.click(button);
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
    expect(mutations(state).at(-1)?.body).toEqual({
      action: 'install',
      confirm: ROBOT,
      params: { profile: 'debian-13', profileSource: 'published', hostname: 'worker-07', decision: decision.hash },
    });

    takeUpOperation(state, 'default', ROBOT, 'Succeeded');
    await queryClient.invalidateQueries();
    expect(await screen.findByTestId('install-end-heading')).toHaveTextContent('Debian 13 is installed.');
    expect(await screen.findByTestId('install-afterwards')).toHaveTextContent('Everything that was to stay is there.');
    expect(screen.getByTestId('install-kept')).toHaveTextContent(/^5 volumes$/);
  });

  it("names the old system's files among what stays", async () => {
    const opened = await openDialog(keepState({ keepRoot: true }));
    expect(await opened.dialog.findByTestId('decision-stays')).toHaveTextContent('its files go to /old-root-DATE');
    const confirm = await toConfirm(opened);
    expect(confirm.getByTestId('install-gone')).toHaveTextContent(/^Gonethe old system's boot partition$/);
    expect(confirm.getByTestId('install-stays')).toHaveTextContent(/“data\/vm1”, and the old system's files, in \/old-root-DATE$/);
    expect(steps(confirm).at(-1)).toMatch(/^Debian 13 is installed beside the old system's files, and the server starts it\./);
  });

  it('refuses a profile filled in from an earlier installation that cannot take the place', async () => {
    const message = 'Writing had begun: mkfs.ext4 failed. The old root is gone; cleanup: done; the new system may be half-written: install again, or release; the server stays in the rescue system';
    const state = installing(ended('Failed', message), { state: 'Failed', profile: 'archlinux', system: '', message });
    const { user } = await openRobot(state);
    await user.click(await screen.findByRole('button', { name: 'Install again…' }));
    const dialog = within(screen.getByRole('dialog', { name: 'Install an operating system on worker-07' }));
    await user.click(await dialog.findByRole('button', { name: 'Next' }));
    expect(await dialog.findByTestId('install-profile-problem')).toHaveTextContent(
      'archlinux cannot be installed: Arch Linux cannot be put into existing partitions yet: choose disk by disk',
    );
    expect(dialog.getByRole('button', { name: 'Next' })).toBeDisabled();
    // the server waits in the rescue system: no system is left to shut down
    await user.click(dialog.getByRole('radio', { name: 'debian-13' }));
    await user.click(dialog.getByRole('button', { name: 'Next' }));
    const again = steps(within(await screen.findByRole('dialog', { name: 'Install Debian 13 on worker-07' })));
    expect(again).not.toContain(SHUTDOWN);
    expect(again[1]).toMatch(/^The install goes on in the rescue system where the server waits\./);
  });
});

describe('an installation that keeps the data', () => {
  it('says while it runs what Cancel leaves', async () => {
    const { user } = await openRobot(installing({ step: 'look', stepIndex: 3 }));
    expect(await screen.findByTestId('install-written')).toHaveTextContent('Nothing has been written yet.');
    await user.click(await screen.findByRole('button', { name: 'Cancel: the old system starts again…' }));
    expect(await screen.findByTestId('cancel-install')).toHaveTextContent('A server that hangs while it shuts down is not reset: the message says so then.');
  });

  it('leaves what was to stay alone when it is cleaned up', async () => {
    await openRobot(installing({ step: 'leave-rescue', stepIndex: 1, stepCount: 1, cleanup: true }, { state: 'Running' }));
    expect(await screen.findByTestId('install-written')).toHaveTextContent('The new system may be half-written. What was to stay is not touched.');
  });

  it('asks for another decision where no other installation gets further with this one', async () => {
    const message =
      'Writing had begun: mkfs.ext4 failed. The old root is gone; cleanup: done; the new system may be half-written: decide about its disks again, disk by disk, or release';
    const { user } = await openRobot(installing(ended('Failed', message), { state: 'Failed', system: '', message }));
    expect(await screen.findByTestId('install-end-heading')).toHaveTextContent('Failed while writing.');
    const end = within(screen.getByTestId('install-end'));
    expect(end.queryByRole('button', { name: 'Install again…' })).not.toBeInTheDocument();
    await user.click(await end.findByRole('button', { name: 'Look at it and decide again' }));
    // it opens at the choice, not at the decision there is
    const dialog = within(screen.getByRole('dialog', { name: 'Install an operating system on worker-07' }));
    expect(await dialog.findByRole('radio', { name: 'Choose disk by disk' })).toBeInTheDocument();
    expect(dialog.queryByTestId('decision-line')).not.toBeInTheDocument();
  });

  it('ended after its installer: the new system is there, and is released or decided about', async () => {
    const message =
      'verify of install failed: the server does not answer; cleanup: done; the new system is written completely, but meshi did not see it run: look at the server; to install again, decide about its disks again; or release';
    const state = installing(ended('Failed', message), { state: 'Failed', system: '', message });
    hostOf(state).hold = { reason: 'Install', operationID: ID, by: 'user:anna', at: new Date().toISOString(), note: '' };
    await openRobot(state);
    expect(await screen.findByTestId('install-end-heading')).toHaveTextContent('Written, but meshi did not see the new system run.');
    const end = within(screen.getByTestId('install-end'));
    expect(await end.findByRole('button', { name: 'Look at it and decide again' })).toBeInTheDocument();
    expect(end.getByRole('button', { name: 'Release…' })).toBeInTheDocument();
    expect(end.queryByRole('button', { name: 'Install again…' })).not.toBeInTheDocument();
  });

  it("is listed with what it kept, and where the old system's files are", async () => {
    await openRobot(installing(ended('Succeeded', 'Installed'), { keptRoot: '/old-root-\u202e20261217' }));
    const kept = await screen.findByTestId('install-kept');
    expect(kept).toHaveTextContent("5 volumes, and the old system's files in /old-root-\u202e20261217");
    expect(kept.querySelector('bdi')?.textContent).toBe('/old-root-\u202e20261217');
  });
});
