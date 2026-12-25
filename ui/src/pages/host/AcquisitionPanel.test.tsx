// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { screen, waitFor, within } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { describe, expect, it } from 'vitest';
import type { AcquisitionRecord, HostAcquisition, HostDetail } from '../../api/types';
import { acquisitionRecord, acquisitionSetting, looked, ONE_STEP, rescue } from '../../test/fixtures';
import { createMockState, mutations, syncAcquisition, takeUpOperation, VIEWER_TOKEN, type MockState } from '../../test/mockApi';
import { renderApp } from '../../test/render';

// worker-07: Robot, its account has SSH settings.
const ROBOT = 'robot-main-2345678';
// edge-1: Cloud, its account has none.
const CLOUD = 'cloud-main-41000002';

const TITLES: Record<string, string> = { [ROBOT]: 'worker-07', [CLOUD]: 'edge-1' };

const hostIn = (state: MockState, name: string): HostDetail => state.hosts.find((h) => h.name === name)!;

/** A state with one host's acquisition set; Pending where that is what keeps it. */
function withHost(name: string, acquisition: HostAcquisition, record: Partial<AcquisitionRecord> | null = null): MockState {
  const state = createMockState();
  const h = hostIn(state, name);
  h.acquisition = acquisition;
  h.acquisitionRecord = record && acquisitionRecord(record);
  h.detailsUpdated ??= '2026-12-12T09:00:00Z';
  h.phase = ['waiting', 'inProgress', 'failed', 'ruledOut'].includes(acquisition.state) ? 'Pending' : 'Available';
  return state;
}

async function openHost(name: string, opts: Parameters<typeof renderApp>[0] = {}) {
  const r = renderApp({ path: `/hosts/default/${name}`, ...opts });
  await screen.findByRole('heading', { level: 1, name: TITLES[name] });
  return r;
}

const panel = () => screen.getByTestId('acquisition-panel');
const acquireButton = () => within(panel()).queryByRole('button', { name: 'Acquire' });
const acceptButton = () => within(panel()).queryByRole('button', { name: 'Accept…' });

/** What an acquisition found of a server with a disk and memory missing. */
function ruledOut(): MockState {
  const state = withHost(
    ROBOT,
    { state: 'ruledOut', message: 'the server has 1 disk, the provider names 2', arrival: '' },
    {
      result: 'RuledOut',
      message: 'the server has 1 disk, the provider names 2',
      by: 'meshi',
      at: '2026-12-12T09:30:00Z',
      acquiredAt: '2026-12-02T09:30:00Z',
      checks: [
        { name: 'diskHealth', result: 'passed', message: 'no disk fails its health check' },
        { name: 'diskCount', result: 'failed', message: 'the server has 1 disk, the provider names 2' },
        { name: 'memory', result: 'notChecked', message: 'lsmem missing, MemTotal 60 GiB of 64 GiB' },
      ],
    },
  );
  const h = hostIn(state, ROBOT);
  const named = h.hardware!;
  h.acquisitionRecord!.expected = named;
  h.hardware = { ...named, source: 'ssh', disks: named.disks.slice(0, 1) };
  return state;
}

describe('the Acquisition panel', () => {
  it('says what a host waits for, next to its phase and in the panel', async () => {
    await openHost(ROBOT, { state: withHost(ROBOT, { state: 'waiting', message: 'the server is off: meshi acquires it once it is on', arrival: '' }) });
    expect(screen.getByTestId('phase-badge')).toHaveTextContent(/^Pending$/);
    expect(screen.getByTestId('phase-words')).toHaveTextContent(/^waiting for acquisition$/);
    expect(screen.getByTestId('phase-words')).toHaveAttribute('title', 'the server is off: meshi acquires it once it is on');
    expect(within(panel()).getByTestId('acquisition-state')).toHaveTextContent('waiting for acquisition');
    expect(within(panel()).getByTestId('acquisition-message')).toHaveTextContent('the server is off: meshi acquires it once it is on');
    expect(panel()).toHaveTextContent('does not become Available until an acquisition finds it in order or someone accepts it');
  });

  it('calls a host in maintenance neither Pending nor Available once accepted', async () => {
    const state = ruledOut();
    const h = hostIn(state, ROBOT);
    h.maintenance = true;
    h.phase = 'Maintenance';
    const { user } = await openHost(ROBOT, { state });
    expect(panel()).toHaveTextContent('does not become Available until an acquisition finds it in order or someone accepts it');
    expect(panel()).not.toHaveTextContent('Pending');
    await user.click(acceptButton()!);
    expect(screen.getByRole('dialog', { name: 'Accept worker-07?' })).toHaveTextContent(
      'it becomes Available unless it is in maintenance, held, claimed or Missing',
    );
  });

  it('shows what was expected against what was found, and each check', async () => {
    await openHost(ROBOT, { state: ruledOut() });
    const compared = within(panel()).getByRole('table', { name: 'Expected and found hardware' });
    const cells = within(compared)
      .getAllByRole('row')
      .slice(1)
      .map((r) => r.textContent);
    expect(cells).toEqual(['Memory64 GiB64 GiB', 'Disks2 × 512 GB NVMe1 × 512 GB NVMe']);

    const checks = within(panel()).getAllByTestId('acquisition-check');
    expect(checks.map((c) => c.dataset.check)).toEqual(['diskHealth', 'diskCount', 'memory']);
    expect(checks[0]).toHaveTextContent("The disks' healthpassedno disk fails its health check");
    expect(checks[1]).toHaveTextContent('The number of disksfailedthe server has 1 disk, the provider names 2');
    expect(checks[2]).toHaveTextContent('The memorynot checkedlsmem missing');
    expect(within(panel()).getByTestId('last-acquisition')).toHaveTextContent(/ruled out .*asked by meshi/);
    expect(panel()).toHaveTextContent('Last in order');
  });

  it('shows a host that was Available before, and one somebody accepted', async () => {
    const { unmount } = await openHost(ROBOT, {
      state: withHost(
        ROBOT,
        { state: 'grandfathered', message: "the host was Available when the account's acquisition was turned on", arrival: '' },
        { grandfatheredAt: '2026-12-11T09:00:00Z' },
      ),
    });
    expect(screen.getByTestId('phase-badge')).toHaveTextContent(/^Available$/);
    expect(within(panel()).getByTestId('acquisition-grandfathered')).toHaveTextContent("when the account's acquisition was turned on");
    expect(acceptButton()).not.toBeInTheDocument();
    // What an acquire may do to a host in use as it is.
    expect(within(panel()).getByTestId('acquire-warning')).toHaveTextContent('takes the host out');
    unmount();

    await openHost(ROBOT, {
      state: withHost(
        ROBOT,
        { state: 'overridden', message: 'accepted by user:alice: fine for tests', arrival: '' },
        { override: { by: 'user:alice', at: '2026-12-11T09:00:00Z', note: 'fine for tests' } },
      ),
    });
    expect(within(panel()).getByTestId('acquisition-override')).toHaveTextContent(/by user:alice .*fine for tests/);
    expect(acceptButton()).not.toBeInTheDocument();
  });

  it('says little of a host whose account has acquisition off, and still offers Acquire', async () => {
    await openHost(ROBOT, { state: withHost(ROBOT, { state: 'notRequired', message: "the account's acquisition is off", arrival: '' }) });
    expect(within(panel()).getByTestId('acquisition-state')).toHaveTextContent('not required');
    expect(within(panel()).queryByTestId('acquisition-message')).not.toBeInTheDocument();
    expect(panel()).toHaveTextContent("The account's acquisition is off");
    expect(acquireButton()).toBeEnabled();
    expect(acceptButton()).not.toBeInTheDocument();
    expect(within(panel()).queryByTestId('acquire-warning')).not.toBeInTheDocument();
  });

  it('shows an acquisition under way, its buttons off', async () => {
    const state = withHost(ROBOT, { state: 'inProgress', message: 'meshi logs in to the server and reads its hardware', arrival: '' });
    hostIn(state, ROBOT).lastOperation = {
      ...ONE_STEP,
      id: '0123456789abcdef',
      action: 'acquire',
      state: 'Running',
      message: '',
      requestedBy: 'meshi',
      requestedAt: '2026-12-12T10:00:00Z',
      startedAt: '2026-12-12T10:00:00Z',
      finishedAt: null,
    };
    await openHost(ROBOT, { state });
    expect(within(panel()).getByRole('status')).toHaveTextContent('logged in over SSH');
    expect(acquireButton()).toBeDisabled();
    expect(acceptButton()).not.toBeInTheDocument();
  });

  it('offers Acquire only where the account has SSH settings, and nothing on an archived host', async () => {
    const { unmount } = await openHost(CLOUD, { state: withHost(CLOUD, { state: 'waiting', message: 'the account has no SSH settings', arrival: '' }) });
    expect(acquireButton()).not.toBeInTheDocument();
    expect(acceptButton()).toBeEnabled();
    unmount();

    const state = withHost(ROBOT, { state: 'waiting', message: 'the host is archived: meshi acquires it once it is restored', arrival: '' });
    const h = hostIn(state, ROBOT);
    h.archive = { reason: '', archivedBy: 'token:admin', archivedAt: '2026-12-10T08:00:00Z', price: null, since: null, sinceSource: '' };
    h.phase = 'Archived';
    await openHost(ROBOT, { state });
    expect(acquireButton()).not.toBeInTheDocument();
    expect(acceptButton()).not.toBeInTheDocument();
  });

  it('offers a viewer neither button', async () => {
    await openHost(ROBOT, { state: ruledOut(), token: VIEWER_TOKEN });
    expect(panel()).toHaveTextContent('the server has 1 disk, the provider names 2');
    expect(within(panel()).queryByRole('button')).not.toBeInTheDocument();
  });
});

describe('Acquire', () => {
  it('asks for an acquisition', async () => {
    const { user, state } = await openHost(ROBOT, { state: ruledOut() });
    await user.click(acquireButton()!);
    expect(await screen.findByText('Acquire requested')).toBeInTheDocument();
    expect(mutations(state)).toEqual([
      { method: 'POST', path: `/api/v1/hosts/default/${ROBOT}/actions`, body: { action: 'acquire' } },
    ]);
    await waitFor(() => expect(screen.getByTestId('operation-state')).toHaveTextContent('Acquire: Pending'));
    await waitFor(() => expect(acquireButton()).toBeDisabled());
    expect(acceptButton()).toHaveAttribute('title', 'An operation is running on this host');
  });

  it('says why it was refused', async () => {
    const { user } = await openHost(ROBOT, {
      state: ruledOut(),
      overrides: [
        http.post('*/api/v1/hosts/:ns/:name/actions', () =>
          HttpResponse.json({ error: { code: 'conflict', message: 'meshihost is busy' } }, { status: 409 }),
        ),
      ],
    });
    await user.click(acquireButton()!);
    expect(await screen.findByText('Acquire was refused')).toBeInTheDocument();
    expect(screen.getByText('meshihost is busy')).toBeInTheDocument();
  });
});

describe('a host whose account has its servers wait in the rescue system', () => {
  const taken = 'until an acquisition finds it in order or someone accepts it, and its server waits in the rescue system';

  /** The same host in such an account. */
  function required(state: MockState): MockState {
    state.accounts.find((a) => a.name === 'robot-main')!.acquisition = acquisitionSetting({ enabled: true, enabledSince: '2026-12-10T10:00:00Z' }, { required: true });
    syncAcquisition(state, 'default', 'robot-main');
    return state;
  }

  it.each([
    ['waits', { state: 'waiting', message: 'the server is off', arrival: '' }],
    ['was there before', { state: 'waiting', message: 'nobody has looked at it', arrival: 'Before' }],
    ['is ruled out', { state: 'ruledOut', message: 'the server has 1 disk', arrival: '' }],
  ] as const)('is told that being taken is not enough: one that %s', async (_, acquisition) => {
    await openHost(ROBOT, { state: required(withHost(ROBOT, acquisition)) });
    expect(panel()).toHaveTextContent(`The host does not become Available ${taken}.`);
  });

  it('is told so before an acquisition that may rule it out', async () => {
    await openHost(ROBOT, { state: required(withHost(ROBOT, { state: 'acquired', message: '', arrival: '' })) });
    expect(within(panel()).getByTestId('acquire-warning')).toHaveTextContent(`does not become Available ${taken}.`);
  });

  it.each([
    ['', {}, 'only while its server waits in the rescue system. Make it ready for an install then. Who accepted it'],
    [' that waits there', { rescue: rescue() }, 'only while its server waits in the rescue system, with nothing to decide about its disks. Who accepted it'],
    // Neither the acceptance nor the move there helps: the decision does not.
    [' whose data is to be kept', { disks: { ...looked('keep').summary, free: { status: 'False', reason: 'KeepsData', message: '' } } }, 'only while its server waits in the rescue system, and not while its data is to be kept. Who accepted it'],
    [' without an address', { ipv4: '' }, 'only while its server waits in the rescue system, and without an IPv4 address it cannot. Who accepted it'],
  ])('is not promised to be Available once it is accepted: one%s', async (_, over, want) => {
    const state = ruledOut();
    Object.assign(hostIn(state, ROBOT), over);
    const { user } = await openHost(ROBOT, { state: required(state) });
    await user.click(acceptButton()!);
    const dialog = screen.getByRole('dialog', { name: 'Accept worker-07?' });
    expect(dialog).toHaveTextContent(`without an acquisition that went through. That does not make it Available: its account says that it is ${want}`);
    expect(dialog).not.toHaveTextContent('becomes Available');
  });
});

describe('Accept…', () => {
  it('takes a note, says where it is recorded, and makes the host Available', async () => {
    const { user, state, queryClient } = await openHost(ROBOT, { state: ruledOut() });
    await user.click(acceptButton()!);
    const dialog = screen.getByRole('dialog', { name: 'Accept worker-07?' });
    expect(dialog).toHaveTextContent("recorded in the host's history and in the audit log");
    expect(within(dialog).getByTestId('accept-state')).toHaveTextContent('Now: ruled out; the server has 1 disk, the provider names 2');

    // The note is required.
    await user.click(within(dialog).getByRole('button', { name: 'Accept' }));
    const note = within(dialog).getByRole('textbox', { name: /Note/ });
    expect(note).toHaveAccessibleDescription('say why the host is accepted');
    expect(mutations(state)).toHaveLength(0);

    await user.type(note, '  one disk is enough  ');
    expect(note).toHaveAccessibleDescription(/18 of 256 bytes|say why/);
    await user.click(within(dialog).getByRole('button', { name: 'Accept' }));
    expect(await screen.findByText('Accept requested')).toBeInTheDocument();
    expect(mutations(state)).toEqual([
      {
        method: 'POST',
        path: `/api/v1/hosts/default/${ROBOT}/actions`,
        body: { action: 'accept', params: { note: 'one disk is enough' } },
      },
    ]);
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());

    takeUpOperation(state, 'default', ROBOT, 'Succeeded');
    await queryClient.invalidateQueries({ queryKey: ['host'] });
    await waitFor(() => expect(screen.getByTestId('phase-badge')).toHaveTextContent(/^Available$/));
    expect(within(panel()).getByTestId('acquisition-state')).toHaveTextContent('accepted');
    expect(within(panel()).getByTestId('acquisition-override')).toHaveTextContent('one disk is enough');
    expect(acceptButton()).not.toBeInTheDocument();
  });

  it('shows in the dialog why the API refused', async () => {
    const { user, state } = await openHost(ROBOT, { state: ruledOut() });
    await user.click(acceptButton()!);
    const dialog = screen.getByRole('dialog', { name: 'Accept worker-07?' });
    // It was acquired meanwhile.
    hostIn(state, ROBOT).acquisition = { state: 'acquired', message: 'every check passed', arrival: '' };
    await user.type(within(dialog).getByRole('textbox', { name: /Note/ }), 'good enough');
    await user.click(within(dialog).getByRole('button', { name: 'Accept' }));
    expect(await within(dialog).findByRole('alert')).toHaveTextContent('needs no accept');
  });

  it("puts the API's problem with the note on its field", async () => {
    const { user } = await openHost(ROBOT, {
      state: ruledOut(),
      overrides: [
        http.post('*/api/v1/hosts/:ns/:name/actions', () =>
          HttpResponse.json({ error: { code: 'invalid', message: 'params.note: is longer than 256 bytes' } }, { status: 422 }),
        ),
      ],
    });
    await user.click(acceptButton()!);
    const dialog = screen.getByRole('dialog', { name: 'Accept worker-07?' });
    await user.type(within(dialog).getByRole('textbox', { name: /Note/ }), 'good enough');
    await user.click(within(dialog).getByRole('button', { name: 'Accept' }));
    await waitFor(() =>
      expect(within(dialog).getByRole('textbox', { name: /Note/ })).toHaveAccessibleDescription('is longer than 256 bytes'),
    );
  });

  it('is for an operator, in the namespaces they operate', async () => {
    const state = ruledOut();
    const lab = state.hosts.find((h) => h.name === 'robot-lab-777001')!;
    lab.acquisition = { state: 'failed', message: 'logging in failed', arrival: '' };
    lab.phase = 'Pending';
    // otto reads default and operates lab.
    const { unmount } = await openHost(ROBOT, { state, signedInAs: 'otto' });
    expect(within(panel()).queryByRole('button')).not.toBeInTheDocument();
    unmount();
    renderApp({ path: '/hosts/lab/robot-lab-777001', state, signedInAs: 'otto' });
    await screen.findByRole('heading', { level: 1, name: 'old-box' });
    expect(acceptButton()).toBeEnabled();
  });
});
