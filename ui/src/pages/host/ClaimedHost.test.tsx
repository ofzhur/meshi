// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { screen, waitFor, within } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { HostDetail, Operation, Permission, Session } from '../../api/types';
import { acquisitionSetting, hold, installEntry, looked, rescue } from '../../test/fixtures';
import { createMockState, mutations, syncAcquisition, type MockState } from '../../test/mockApi';
import { noteDisks } from '../../test/mockDisks';
import { cameNew, provedNew, takesNewSince } from '../../test/mockNewServers';
import { restartedAt } from '../../test/mockReturns';
import { renderApp } from '../../test/render';

const ROBOT = 'robot-main-2345678';
const KEY = `default/${ROBOT}`;
const ID = '7q2t9k3x1m5a8';
const consumer = { apiVersion: 'infrastructure.cluster.x-k8s.io/v1beta2', kind: 'MeshiMachine', namespace: 'default', name: 'md-0-abc' };
const REFUSED = "worker-07 is claimed by meshimachine default/md-0-abc: what is on it is the cluster's";

const hostOf = (state: MockState): HostDetail => state.hosts.find((h) => h.name === ROBOT) as HostDetail;

/** The robot host, which a cluster claimed. */
function claimed(h: Partial<HostDetail> = {}): MockState {
  const state = createMockState();
  Object.assign(hostOf(state), { consumer, phase: 'Claimed', ...h });
  return state;
}

function operation(o: Partial<Operation> = {}): Operation {
  return {
    id: ID, action: 'acquire-rescue', state: 'Pending', message: '', requestedBy: 'user:anna', requestedAt: '2026-12-12T09:55:00Z',
    startedAt: null, finishedAt: null, step: '', stepIndex: 0, stepCount: 0, progress: '', cleanup: false, ...o,
  };
}

/** One that waits, or runs, on the claimed host. */
function underWay(o: Partial<Operation> = {}, h: Partial<HostDetail> = {}): MockState {
  const op = operation(o);
  const state = claimed({ lastOperation: op, ...h });
  state.operationRequests[KEY] = op;
  return state;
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
const OPERATOR: Permission[] = ['hosts.operate', 'hosts.update', 'hosts.install'];

async function open(state: MockState, opts: Parameters<typeof renderApp>[0] = {}) {
  const r = renderApp({ path: `/hosts/default/${ROBOT}`, state, ...opts });
  await screen.findByRole('heading', { level: 1, name: 'worker-07' });
  await waitFor(() => expect(state.requests.some((q) => q.path === '/api/v1/accounts?namespace=default')).toBe(true));
  return r;
}

const buttons = (el: HTMLElement) => within(el).queryAllByRole('button').map((b) => b.textContent);
const cancel = () => screen.queryByRole('button', { name: 'Cancel…' });

beforeEach(() => void vi.useFakeTimers({ toFake: ['Date'], now: new Date('2026-12-12T10:00:00Z') }));
afterEach(() => void vi.useRealTimers());

// A claimed host that its account does not list any more is Missing, and the cluster's all the same.
describe.each(['Claimed', 'Missing'] as const)('a claimed host that is %s', (phase) => {
  it('offers nothing that the API refuses there, and the rest', async () => {
    const { user } = await open(claimed({ phase, disks: null }));
    expect(screen.getByTestId('phase-badge')).toHaveTextContent(phase);
    expect(screen.getByTestId('overview-panel')).toHaveTextContent('MeshiMachine default/md-0-abc');
    expect(screen.queryByTestId('archive-panel')).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Delete from inventory' })).not.toBeInTheDocument();
    expect(screen.queryByText('Remove from inventory')).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Look through the rescue system…' })).not.toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Refresh' })).toBeEnabled();
    expect(screen.getByRole('switch', { name: 'Maintenance' })).toBeEnabled();
    expect(screen.getByRole('textbox', { name: 'New label key' })).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'More actions' }));
    expect(screen.getAllByRole('menuitem').map((i) => i.textContent)).toEqual(['Power off (hard)…', 'Reset…']);
  });

  it('asks nobody what happens to its disks, and shows what a look found there', async () => {
    const lookedAt = (h: Partial<HostDetail>) => {
      const state = claimed(h);
      const { summary, answer } = looked('data');
      hostOf(state).disks = summary;
      state.disks[KEY] = { ...answer, host: ROBOT, resourceVersion: '1' };
      noteDisks(hostOf(state), state.disks[KEY]);
      return state;
    };
    const first = await open(lookedAt({ consumer: null, phase: 'Available' }));
    expect(screen.getByTestId('disks-decision')).toBeInTheDocument();
    first.unmount();

    await open(lookedAt({ phase }));
    expect(screen.getByTestId('disks-panel')).toBeInTheDocument();
    expect(screen.queryByTestId('disks-decision')).not.toBeInTheDocument();
  });

  it('takes a power action with force, and none without hosts.force', async () => {
    const first = await open(claimed({ phase }), { overrides: [holding(...OPERATOR)] });
    const reboot = screen.getByRole('button', { name: 'Reboot' });
    expect(reboot).toBeDisabled();
    expect(reboot).toHaveAttribute('title', 'Claimed by MeshiMachine default/md-0-abc: power actions need force, and force needs the permission hosts.force');
    expect(screen.getByRole('button', { name: 'More actions' })).toBeDisabled();
    first.unmount();

    const state = claimed({ phase });
    const { user } = await open(state);
    await user.click(screen.getByRole('button', { name: 'Reboot' }));
    const dialog = within(screen.getByRole('dialog', { name: 'Reboot worker-07?' }));
    await user.click(dialog.getByRole('checkbox', { name: /claimed by MeshiMachine default\/md-0-abc/ }));
    await user.click(dialog.getByRole('button', { name: 'Reboot' }));
    await waitFor(() => expect(mutations(state).map((r) => r.body)).toEqual([{ action: 'reboot', force: true }]));
  });

  it('has an operation cancelled by those with hosts.force only', async () => {
    const first = await open(underWay({}, { phase }), { overrides: [holding(...OPERATOR)] });
    expect(screen.getByTestId('last-operation')).toHaveAttribute('data-state', 'Pending');
    expect(cancel()).not.toBeInTheDocument();
    first.unmount();

    const state = underWay({}, { phase });
    const { user } = await open(state, { overrides: [holding(...OPERATOR, 'hosts.force')] });
    await user.click(cancel()!);
    await user.click(within(screen.getByRole('dialog')).getAllByRole('button').at(-1)!);
    await waitFor(() => expect(state.operationRequests[KEY]).toBeUndefined());
    expect(mutations(state).map((r) => [r.method, r.path])).toEqual([['DELETE', `/api/v1/hosts/${KEY}/actions/${ID}`]]);
  });
});

describe('an operation of a host that nobody claimed', () => {
  it('is cancelled without hosts.force, as before', async () => {
    await open(underWay({}, { consumer: null, phase: 'Available' }), { overrides: [holding(...OPERATOR)] });
    expect(cancel()).toBeInTheDocument();
  });
});

describe('the panel Rescue system of a claimed host', () => {
  it('offers no install to a server that waits there', async () => {
    await open(claimed({ rescue: rescue() }));
    expect(buttons(screen.getByTestId('rescue-panel'))).toEqual(['Check again', 'Start from its disks…']);
    expect(screen.queryByTestId('rescue-install-off')).not.toBeInTheDocument();
  });

  it('offers nothing in the place of a move back, and says of Cancel… only to those who have it', async () => {
    const restarted = () => {
      const state = createMockState();
      state.accounts.find((a) => a.name === 'robot-main')!.acquisition = acquisitionSetting({ enabled: true, enabledSince: '2026-12-10T10:00:00Z' }, { required: true });
      Object.assign(hostOf(state), { acquisition: { state: 'acquired', message: '', arrival: '' }, disks: looked('empty').summary });
      restartedAt(state, hostOf(state), '2026-12-12T09:50:00Z');
      syncAcquisition(state, 'default', 'robot-main');
      Object.assign(hostOf(state), { consumer, phase: 'Claimed' });
      return state;
    };
    const first = await open(restarted(), { overrides: [holding(...OPERATOR)] });
    expect(buttons(screen.getByTestId('rescue-panel'))).toEqual([]);
    expect(screen.getByTestId('rescue-returns')).not.toHaveTextContent('Cancel…');
    expect(cancel()).not.toBeInTheDocument();
    first.unmount();

    await open(restarted());
    expect(buttons(screen.getByTestId('rescue-panel'))).toEqual([]);
    expect(screen.getByTestId('rescue-returns')).toHaveTextContent('Cancel…');
    expect(cancel()).toBeInTheDocument();
  });
});

describe('a server that meshi has not moved to the rescue system yet, of a host that a cluster claimed meanwhile', () => {
  const comes = (): MockState => {
    const state = createMockState();
    state.accounts.find((a) => a.name === 'robot-main')!.acquisition = acquisitionSetting({ enabled: true, enabledSince: '2026-12-10T10:00:00Z' }, takesNewSince('2026-12-10T10:20:00Z'));
    cameNew(hostOf(state));
    syncAcquisition(state, 'default', 'robot-main');
    provedNew(state, hostOf(state));
    return state;
  };
  const undecided = (): MockState => {
    const state = createMockState();
    state.accounts.find((a) => a.name === 'robot-main')!.acquisition = acquisitionSetting({ enabled: true, enabledSince: '2026-12-10T10:00:00Z' }, { required: true });
    Object.assign(hostOf(state), { acquisition: { state: 'acquired', message: '', arrival: '' }, disks: looked('empty').summary });
    restartedAt(state, hostOf(state), '2026-12-12T09:50:00Z', { undecided: true });
    delete state.operationRequests[KEY];
    syncAcquisition(state, 'default', 'robot-main');
    return state;
  };

  it.each([
    ['is a new one whose move waits', comes],
    ['restarted, and meshi has not said yet whether it moves it back', undecided],
  ])('is not offered to be left alone where it %s', async (_, make) => {
    const first = await open(make());
    expect(buttons(screen.getByTestId('rescue-panel'))).toContain('Leave alone…');
    first.unmount();

    const state = make();
    Object.assign(hostOf(state), { consumer, phase: 'Claimed' });
    await open(state);
    expect(buttons(screen.getByTestId('rescue-panel'))).not.toContain('Leave alone…');
  });
});

describe('what an operation left behind on a host that a cluster claimed since', () => {
  it('offers no other install after one that failed', async () => {
    const op = operation({ action: 'install', state: 'Failed', message: 'Nothing was written. worker-07 starts its old system again.', finishedAt: '2026-12-12T09:58:00Z' });
    await open(claimed({ lastOperation: op }));
    expect(await screen.findByTestId('install-end-heading')).toHaveTextContent('Not installed.');
    expect(within(screen.getByTestId('install-end')).queryByRole('button')).not.toBeInTheDocument();
    expect(screen.queryByTestId('install-end-problem')).not.toBeInTheDocument();
  });

  it('offers no release after one that is done', async () => {
    const op = operation({ action: 'install', state: 'Succeeded', message: 'Debian 13 is installed.', finishedAt: '2026-12-12T09:58:00Z' });
    await open(claimed({ lastOperation: op, installs: [installEntry({ operationID: ID })], hold: hold({ reason: 'Install' }) }));
    expect(await screen.findByTestId('install-end')).toHaveAttribute('data-kind', 'installed');
    expect(screen.getByTestId('held-banner')).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Release…' })).not.toBeInTheDocument();
  });

  it("shows an install that the cluster's machine asked for, and nobody else goes on after it", async () => {
    const by = 'machine:default/md-0-abc';
    const entry = installEntry({ operationID: ID, by, profile: 'talos-1.15', hostname: 'md-0-abc', state: 'Running', message: '', finishedAt: null });
    const running = operation({ action: 'install', state: 'Running', requestedBy: by, startedAt: '2026-12-12T09:55:00Z', step: 'run-installer', stepIndex: 9, stepCount: 12 });
    const held = hold({ reason: 'Install', operationID: ID, by, at: '2026-12-12T09:55:00Z', note: '' });
    const first = underWay(running, { installs: [entry], hold: held });
    const { user, unmount } = await open(first);
    expect(screen.getByTestId('last-operation')).toHaveTextContent(by);
    expect(screen.getByTestId('hold-line')).toHaveTextContent(`${by}, 12 Dec: held after an install`);
    expect(screen.getByTestId('hold-means')).toHaveTextContent(/^The cluster that claimed the host installs it\./);
    await user.click(cancel()!);
    expect(screen.getByRole('dialog')).toHaveTextContent(
      'The disks are half-written: the server stays in the rescue system until its cluster installs again, or someone releases it once the claim is gone.',
    );
    unmount();

    const message = 'Writing had begun: the image could not be fetched to its end; cleanup: done; the disks may be half-written: its cluster installs again, or release it once the claim is gone';
    const failed = operation({ action: 'install', state: 'Failed', requestedBy: by, message, finishedAt: '2026-12-12T09:58:00Z' });
    await open(claimed({ lastOperation: failed, installs: [{ ...entry, state: 'Failed', message, finishedAt: '2026-12-12T09:58:00Z' }], hold: held }));
    expect(await screen.findByTestId('install-end')).toHaveAttribute('data-kind', 'half-written');
    expect(buttons(screen.getByTestId('held-banner'))).toEqual([]);
    expect(screen.queryByRole('button', { name: 'Release…' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /^Install again/ })).not.toBeInTheDocument();
  });

  it('says why a release is refused where the cluster claimed the host meanwhile', async () => {
    const state = createMockState();
    Object.assign(hostOf(state), { phase: 'Held', hold: hold() });
    const { user } = await open(state);
    await user.click(screen.getByRole('button', { name: 'Release…' }));
    Object.assign(hostOf(state), { phase: 'Claimed', hold: null, consumer });
    const dialog = within(screen.getByRole('dialog', { name: 'Release worker-07?' }));
    await user.click(dialog.getByRole('button', { name: 'Release' }));
    expect(await dialog.findByRole('alert')).toHaveTextContent(REFUSED);
  });
});
