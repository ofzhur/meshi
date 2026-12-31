// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { screen, waitFor, within } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { describe, expect, it } from 'vitest';
import type { Account, HostDetail, Permission, Session } from '../../api/types';
import { FIRST_HOST_KEY_LABEL, newHostKeyPath, rescueProblem } from '../../lib/rescue';
import { acquisitionRecord, acquisitionSetting, fakeSSH, rescue } from '../../test/fixtures';
import { createMockState, mutations, takeUpOperation, VIEWER_TOKEN, type MockState } from '../../test/mockApi';
import { renderApp } from '../../test/render';

const ROBOT = 'robot-main-2345678';
const CLOUD = 'cloud-main-41000001';
const ITEM = /^Acquire through rescue…/;

function hostOf(state: MockState, name = ROBOT): HostDetail {
  return state.hosts.find((h) => h.name === name) as HostDetail;
}

function accountOf(state: MockState, name = 'robot-main'): Account {
  return state.accounts.find((a) => a.name === name) as Account;
}

const consumer = { apiVersion: 'infrastructure.cluster.x-k8s.io/v1beta2', kind: 'MeshiMachine', namespace: 'default', name: 'example-md-0-abcde' };

function claim(h: HostDetail) {
  h.consumer = consumer;
  h.phase = 'Claimed';
}

/** Gives cloud-main a key, and no leave to trust a rescue system's first host key. */
function cloudWithKey(state: MockState): Account {
  const a = accountOf(state, 'cloud-main');
  a.inspection = { sshKeySecret: 'cloud-main-ssh', passwordSet: false, passwordToNewHostKey: false, user: 'root', port: 22, auto: false, registerKey: false };
  a.ssh = fakeSSH('first', 'default', 'cloud-main', true);
  return a;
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

/** Opens a host's page and its danger menu, once the account was read. */
async function openMenu(state: MockState, name = ROBOT, opts: Parameters<typeof renderApp>[0] = {}) {
  const r = renderApp({ path: `/hosts/default/${name}`, state, ...opts });
  const more = await screen.findByRole('button', { name: 'More actions' });
  await waitFor(() => expect(state.requests.some((q) => q.path === '/api/v1/accounts?namespace=default')).toBe(true));
  await r.user.click(more);
  return r;
}

describe('why a host cannot be acquired through the rescue system', () => {
  const state = createMockState();
  const held = (reason: string) => ({ reason, operationID: 'r1', by: 'user:bob', at: '2026-12-12T10:00:00Z', note: '' });
  const robot = accountOf(state);
  const noKey = { ...robot, inspection: { ...robot.inspection!, sshKeySecret: '', passwordSet: true } };
  const cloud = { ...robot, type: 'hetzner-cloud' };
  const cases: { name: string; host?: Partial<HostDetail>; account?: Account; canWriteAccount?: boolean; want: RegExp | null }[] = [
    { name: 'nothing in the way', account: robot, want: null },
    { name: 'the account not read yet', want: null },
    { name: 'a host that is off', host: { power: 'off' }, account: robot, want: null },
    { name: 'capabilities not known yet', host: { accountCapabilities: [] }, account: robot, want: null },
    { name: 'claimed', host: { phase: 'Claimed', consumer }, account: robot, want: /Never on a claimed host/ },
    { name: 'claimed, and missing', host: { phase: 'Missing', consumer }, account: robot, want: /Never on a claimed host/ },
    { name: 'left alone', host: { phase: 'Held', hold: held('InUse') }, account: robot, want: /^bob left worker-07 alone on 12 Dec(?: 2026)?: it is in use\. Release it first$/ },
    { name: 'left alone, and missing', host: { phase: 'Missing', hold: held('InUse') }, account: robot, want: /Release it first$/ },
    { name: 'held after an install', host: { phase: 'Held', hold: held('Install') }, account: robot, want: null },
    { name: 'missing', host: { phase: 'Missing' }, account: robot, want: /does not list the server/ },
    { name: 'no rescue system', host: { accountCapabilities: ['inventory', 'power'] }, account: robot, want: /no rescue system meshi can start/ },
    { name: 'no power', host: { accountCapabilities: ['inventory', 'rescue'] }, account: robot, want: /no rescue system meshi can start/ },
    { name: 'no SSH settings', account: { ...robot, inspection: null }, want: /no SSH key/ },
    { name: 'a password only', account: noKey, want: /no SSH key/ },
    { name: 'Hetzner Cloud', account: cloud, want: /: turn on "Trust a rescue system's first host key" in the account's settings$/ },
    {
      name: 'Hetzner Cloud, for an operator',
      account: cloud,
      canWriteAccount: false,
      want: /: an admin can turn on "Trust a rescue system's first host key" in the account's settings$/,
    },
    {
      name: 'Hetzner Cloud with a password as well: the setting that lets that go nowhere',
      account: { ...cloud, inspection: { ...cloud.inspection!, passwordSet: true } },
      want: /: turn on "Trust a rescue system's first host key" in the account's settings$/,
    },
    { name: 'Hetzner Cloud, allowed', account: { ...cloud, acquisition: acquisitionSetting({}, { trustFirstHostKey: true }) }, want: null },
    { name: 'Hetzner Cloud, allowed by the older setting', account: { ...cloud, inspection: { ...cloud.inspection!, passwordToNewHostKey: true } }, want: null },
    { name: 'no IPv4 address', host: { ipv4: '' }, account: robot, want: /no IPv4 address/ },
  ];
  for (const c of cases) {
    it(c.name, () => {
      const got = rescueProblem({ ...hostOf(state), ...c.host }, c.account, c.canWriteAccount ?? true);
      if (c.want) expect(got).toMatch(c.want);
      else expect(got).toBeNull();
    });
  }
});

describe('acquire through rescue', () => {
  it("says what it does, and asks with the host's object name typed", async () => {
    const state = createMockState();
    const { user } = await openMenu(state);
    await user.click(screen.getByRole('menuitem', { name: ITEM }));
    const dialog = screen.getByRole('dialog', { name: 'Acquire worker-07 through the rescue system?' });
    expect(dialog).toHaveTextContent("Restarts the server into the ISP's rescue system");
    expect(dialog).toHaveTextContent(
      'Whatever runs on the server stops. meshi asks its system to shut down, and waits until the ISP says that the server is off. Then it starts it in the rescue system, and resets it back to its disks.',
    );
    expect(dialog).not.toHaveTextContent('hard reset');
    expect(dialog).not.toHaveTextContent('not asked to shut down');
    expect(dialog).toHaveTextContent("registers the account's SSH key at the ISP if it is not there");
    expect(dialog).toHaveTextContent('A rescue system someone else armed is left alone');
    const confirm = within(dialog).getByRole('button', { name: 'Acquire through rescue' });
    const name = within(dialog).getByRole('textbox', { name: `Type the host's object name ${ROBOT} to confirm` });
    expect(confirm).toBeDisabled();
    // The title is not the name to type.
    await user.type(name, 'worker-07');
    expect(confirm).toBeDisabled();
    await user.clear(name);
    await user.type(name, ROBOT);
    expect(confirm).toBeEnabled();
    expect(mutations(state)).toEqual([]);
    await user.click(confirm);
    expect(await screen.findByText('Acquire through rescue requested')).toBeInTheDocument();
    expect(mutations(state)).toEqual([
      { method: 'POST', path: `/api/v1/hosts/default/${ROBOT}/actions`, body: { action: 'acquire-rescue', confirm: ROBOT, params: { then: 'back' } } },
    ]);
    expect(await screen.findByTestId('operation-state')).toHaveTextContent('Acquire through rescue: Pending');
  });

  it('asks what becomes of the server then: from its disks again unless somebody chooses to leave it there', async () => {
    const state = createMockState();
    const { user } = await openMenu(state);
    await user.click(screen.getByRole('menuitem', { name: ITEM }));
    const dialog = within(screen.getByRole('dialog', { name: 'Acquire worker-07 through the rescue system?' }));
    const then = within(dialog.getByRole('group', { name: 'Afterwards' }));
    const back = then.getByRole('radio', { name: 'Start it from its disks again' });
    const wait = then.getByRole('radio', { name: 'Leave it in the rescue system, ready for an install' });
    expect(back).toBeChecked();
    expect(back).toHaveAccessibleDescription('Its own system runs again.');
    expect(wait).not.toBeChecked();
    // A dedicated server costs what it costs.
    expect(wait).toHaveAccessibleDescription(
      "Its own system does not run then. Whoever has the account's key gets in as root; password logins are off.",
    );
    await user.click(wait);
    const steps = dialog.getByTestId('rescue-steps');
    expect(steps).toHaveTextContent('Then it starts it in the rescue system, and leaves it there.');
    expect(steps).not.toHaveTextContent('back to its disks');
    await user.type(dialog.getByRole('textbox'), `${ROBOT}{Enter}`);
    await screen.findByText('Acquire through rescue requested');
    expect(mutations(state).map((r) => r.body)).toEqual([{ action: 'acquire-rescue', confirm: ROBOT, params: { then: 'wait' } }]);
  });

  it('says of a server at Hetzner Cloud that it costs the same while it waits', async () => {
    const state = createMockState();
    cloudWithKey(state).inspection!.passwordToNewHostKey = true;
    const { user } = await openMenu(state, CLOUD);
    await user.click(screen.getByRole('menuitem', { name: ITEM }));
    expect(screen.getByRole('radio', { name: /^Leave it in the rescue system/ })).toHaveAccessibleDescription(
      /password logins are off\. It costs the same as a running server\.$/,
    );
  });

  it('says of a server that waits there already that it goes into a fresh one, and is not started from its disks by a failure', async () => {
    const state = createMockState();
    hostOf(state).rescue = rescue();
    const { user } = await openMenu(state);
    await user.click(screen.getByRole('menuitem', { name: ITEM }));
    const steps = screen.getByTestId('rescue-steps');
    expect(steps).toHaveTextContent(
      'The server runs a rescue system, so there is nothing to shut down. meshi resets it into a fresh one, and resets it back to its disks.',
    );
    expect(steps).toHaveTextContent('If it fails, or somebody cancels it, meshi does not start the server from its disks');
    expect(steps).not.toHaveTextContent('asks its system to shut down');
    await user.click(screen.getByRole('radio', { name: /^Leave it in the rescue system/ }));
    expect(steps).toHaveTextContent('into a fresh one, and leaves it there');
  });

  it('says of a server that may be there that a failure does not start it from its disks', async () => {
    const state = createMockState();
    hostOf(state).rescue = rescue({ state: 'NotThere', runs: 'Unknown' });
    const { user } = await openMenu(state);
    await user.click(screen.getByRole('menuitem', { name: ITEM }));
    const steps = screen.getByTestId('rescue-steps');
    // Its own system may run as well: it is asked to shut down, as any other.
    expect(steps).toHaveTextContent('Nobody knows which system runs there: it may be the rescue system, or its own.');
    expect(steps).toHaveTextContent('meshi asks its system to shut down');
    expect(steps).toHaveTextContent('Then it starts it in a fresh rescue system, and resets it back to its disks.');
    expect(steps).toHaveTextContent('If it fails, or somebody cancels it, meshi does not start the server from its disks.');
    expect(screen.getByRole('checkbox', { name: /^Reset it if it does not shut down within 5 minutes/ })).not.toBeChecked();
  });

  it('says nothing of that for a server that somebody asked to start from its disks', async () => {
    const state = createMockState();
    hostOf(state).rescue = rescue({ state: 'NotThere', runs: 'Leaving' });
    const { user } = await openMenu(state);
    await user.click(screen.getByRole('menuitem', { name: ITEM }));
    const steps = screen.getByTestId('rescue-steps');
    expect(steps).toHaveTextContent('meshi asks its system to shut down');
    expect(steps).not.toHaveTextContent('Nobody knows which system runs there');
    expect(steps).not.toHaveTextContent('If it fails');
  });

  it('warns that the host may be ruled out, where its acquisition counts', async () => {
    const ruledOut = 'the host is ruled out until an acquisition finds it in order';
    const state = createMockState();
    hostOf(state).acquisition = { state: 'acquired', message: '', arrival: '' };
    const first = await openMenu(state);
    await first.user.click(screen.getByRole('menuitem', { name: ITEM }));
    expect(screen.getByTestId('rescue-steps')).toHaveTextContent(ruledOut);
    first.unmount();

    const without = createMockState();
    hostOf(without).acquisition = { state: 'notRequired', message: '', arrival: '' };
    const { user } = await openMenu(without);
    await user.click(screen.getByRole('menuitem', { name: ITEM }));
    expect(screen.getByTestId('rescue-steps')).not.toHaveTextContent(ruledOut);
  });

  it('shows why the API refuses it in its dialog', async () => {
    const state = createMockState();
    const { user } = await openMenu(state);
    await user.click(screen.getByRole('menuitem', { name: ITEM }));
    // Another tab took the account's key away meanwhile.
    accountOf(state).inspection = null;
    const dialog = screen.getByRole('dialog');
    await user.type(within(dialog).getByRole('textbox', { name: /to confirm/ }), `${ROBOT}{Enter}`);
    expect(await within(dialog).findByRole('alert')).toHaveTextContent(
      "Acquire through rescue was refused: action: acquire-rescue needs the account's SSH key",
    );
  });

  it('is not there on a claimed host, where the others take force', async () => {
    const state = createMockState();
    claim(hostOf(state));
    await openMenu(state);
    expect(screen.queryByRole('menuitem', { name: ITEM })).not.toBeInTheDocument();
    expect(screen.getByRole('menuitem', { name: 'Reset…' })).toBeEnabled();
  });

  it('is off with the reason on a Hetzner Cloud account that does not trust the first host key', async () => {
    const state = createMockState();
    cloudWithKey(state);
    await openMenu(state, CLOUD);
    const item = screen.getByRole('menuitem', { name: ITEM });
    await waitFor(() => expect(item).toBeDisabled());
    expect(item).toHaveTextContent(
      `Hetzner Cloud reports no host key for its rescue system: turn on "${FIRST_HOST_KEY_LABEL}" in the account's settings`,
    );
  });

  it('leads from there to the checkbox in the account, once for both items that are off', async () => {
    const state = createMockState();
    cloudWithKey(state);
    const { user, router } = await openMenu(state, CLOUD);
    await waitFor(() => expect(screen.getByRole('menuitem', { name: ITEM })).toBeDisabled());
    const items = screen.getAllByRole('menuitem');
    expect(items.map((i) => i.textContent)).toEqual([
      'Leave this server alone…',
      'Power off (hard)…',
      'Reset…',
      expect.stringMatching(/^Acquire through rescue….*turn on/),
      expect.stringMatching(/^Install OS….*turn on/),
      "Open the account's settings…",
    ]);
    // The arrow keys go past the items that are off.
    await user.keyboard('{End}');
    expect(items[5]).toHaveFocus();
    await user.keyboard('{ArrowUp}');
    expect(items[2]).toHaveFocus();
    await user.keyboard('{ArrowDown}{Enter}');
    const dialog = await screen.findByRole('dialog', { name: 'Edit cloud-main' });
    expect(router.state.location.pathname + router.state.location.search).toBe(newHostKeyPath({ namespace: 'default', account: 'cloud-main' }));
    expect(within(dialog).getByRole('checkbox', { name: FIRST_HOST_KEY_LABEL })).toHaveFocus();
    expect(mutations(state)).toEqual([]);
  });

  it.each([
    ['Acquire through rescue…', 'hosts.update', ITEM],
    ['Install OS…', 'hosts.install', /^Install OS…/],
  ] as const)('leads there also where %s is the only one of the two', async (_, permission, off) => {
    const state = createMockState();
    cloudWithKey(state);
    await openMenu(state, CLOUD, { overrides: [holding('hosts.operate', permission, 'accounts.write')] });
    await waitFor(() => expect(screen.getByRole('menuitem', { name: off })).toBeDisabled());
    expect(screen.getAllByRole('menuitem').filter((i) => /rescue…|Install OS…/.test(i.textContent ?? ''))).toHaveLength(1);
    expect(screen.getByRole('menuitem', { name: /the account's settings…$/ })).toBeEnabled();
  });

  it('says who can turn it on, without a way there, to those who may not write the account', async () => {
    const state = createMockState();
    cloudWithKey(state);
    await openMenu(state, CLOUD, { overrides: [holding('hosts.operate', 'hosts.update')] });
    const item = screen.getByRole('menuitem', { name: ITEM });
    await waitFor(() => expect(item).toBeDisabled());
    expect(item).toHaveTextContent(`: an admin can turn on "${FIRST_HOST_KEY_LABEL}" in the account's settings`);
    expect(screen.queryByRole('menuitem', { name: /the account's settings…$/ })).not.toBeInTheDocument();
  });

  it('does not lead to the account where the host is claimed, or nothing is in the way', async () => {
    const claimed = createMockState();
    cloudWithKey(claimed);
    claim(hostOf(claimed, CLOUD));
    const first = await openMenu(claimed, CLOUD);
    expect(screen.queryByRole('menuitem', { name: ITEM })).not.toBeInTheDocument();
    expect(screen.queryByRole('menuitem', { name: /the account's settings…$/ })).not.toBeInTheDocument();
    first.unmount();

    const trusts = createMockState();
    cloudWithKey(trusts).inspection!.passwordToNewHostKey = true;
    await openMenu(trusts, CLOUD);
    expect(screen.getByRole('menuitem', { name: ITEM })).toBeEnabled();
    expect(screen.queryByRole('menuitem', { name: /the account's settings…$/ })).not.toBeInTheDocument();
  });

  it('is not there without hosts.update, nor for a viewer', async () => {
    const first = await openMenu(createMockState(), ROBOT, { overrides: [holding('hosts.operate')] });
    expect(screen.getByRole('menuitem', { name: 'Reset…' })).toBeInTheDocument();
    expect(screen.queryByRole('menuitem', { name: ITEM })).not.toBeInTheDocument();
    first.unmount();

    renderApp({ path: `/hosts/default/${ROBOT}`, token: VIEWER_TOKEN });
    await screen.findByRole('heading', { level: 1, name: 'worker-07' });
    expect(screen.queryByRole('button', { name: 'More actions' })).not.toBeInTheDocument();
  });

  it('says why the menu is off while the move waits, and while it runs', async () => {
    const state = createMockState();
    const { user, queryClient } = await openMenu(state);
    await user.click(screen.getByRole('menuitem', { name: ITEM }));
    await user.type(within(screen.getByRole('dialog')).getByRole('textbox', { name: /to confirm/ }), `${ROBOT}{Enter}`);
    await waitFor(() => expect(screen.getByRole('button', { name: 'More actions' })).toBeDisabled());
    expect(screen.getByRole('button', { name: 'More actions' })).toHaveAttribute('title', 'A move to the rescue system waits for its turn: cancel it first');
    takeUpOperation(state, 'default', ROBOT);
    await queryClient.invalidateQueries();
    await waitFor(() => expect(screen.getByRole('button', { name: 'More actions' })).toHaveAttribute('title', 'An operation is running on this host'));
  });

  it('shows its step, and that the acquisition goes through the rescue system', async () => {
    const state = createMockState();
    const h = hostOf(state);
    h.acquisition = { state: 'inProgress', message: 'meshi acquires the host', arrival: '' };
    state.operationRequests[`default/${ROBOT}`] = {
      id: 'abc', action: 'acquire-rescue', state: 'Pending', message: '', requestedBy: 'user:alice', requestedAt: '2026-12-12T10:00:00Z',
      startedAt: null, finishedAt: null, step: 'enter-rescue', stepIndex: 2, stepCount: 5, progress: 'waiting for the rescue system', cleanup: false,
    };
    takeUpOperation(state, 'default', ROBOT);
    renderApp({ path: `/hosts/default/${ROBOT}`, state });
    expect(await screen.findByTestId('operation-step')).toHaveTextContent(/^step 1 of 7: checking that it can begin$/);
    expect(screen.getByTestId('acquisition-panel')).toHaveTextContent("meshi restarts the server into the ISP's rescue system");
    // What was asked for is not in the operation.
    expect(screen.getByTestId('acquisition-panel')).toHaveTextContent('Then the server starts from its disks again, or stays there, as it was asked for');
  });

  it('says in the record where the hardware was read', async () => {
    const state = createMockState();
    const h = hostOf(state);
    h.acquisition = { state: 'acquired', message: '', arrival: '' };
    h.acquisitionRecord = acquisitionRecord({ result: 'Acquired', via: 'rescue', by: 'user:alice', at: '2026-12-12T10:00:00Z', acquiredAt: '2026-12-12T10:00:00Z' });
    renderApp({ path: `/hosts/default/${ROBOT}`, state });
    expect(await screen.findByTestId('last-acquisition')).toHaveTextContent('through the rescue system, asked by user:alice');
  });
});
