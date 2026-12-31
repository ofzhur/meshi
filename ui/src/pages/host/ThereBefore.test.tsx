// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { screen, waitFor, within } from '@testing-library/react';
import { describe, expect, it } from 'vitest';
import type { AccountInspection, HostDetail } from '../../api/types';
import { acquisitionSetting, FAKE_KEYS, ONE_STEP } from '../../test/fixtures';
import { createMockState, mutations, syncAcquisition, takeUpOperation, VIEWER_TOKEN, type MockState } from '../../test/mockApi';
import { decideToKeep } from '../../test/mockDisks';
import { renderApp } from '../../test/render';

// worker-07: Robot, its account has an SSH key.
const ROBOT = 'robot-main-2345678';
// edge-1: Cloud, its account has no SSH settings.
const CLOUD = 'cloud-main-41000002';

const TITLES: Record<string, string> = { [ROBOT]: 'worker-07', [CLOUD]: 'edge-1' };
const KEY_LINE = `${FAKE_KEYS.first.key} meshi:default/robot-main`;
const actions = (name: string) => `/api/v1/hosts/default/${name}/actions`;

const hostIn = (state: MockState, name: string): HostDetail => state.hosts.find((h) => h.name === name)!;

/** The host's account after its first sync with acquisition on: the server was there before, and waits for a person. */
function thereBefore(name: string, change: Partial<HostDetail> = {}): MockState {
  const state = createMockState();
  const h = hostIn(state, name);
  // Not Available yet as the sync finds it: that one would stay so.
  h.detailsUpdated = null;
  h.phase = 'Pending';
  const a = state.accounts.find((x) => x.name === h.account)!;
  a.acquisition = { enabled: true, enabledSince: null, notAcquired: 0 };
  syncAcquisition(state, 'default', h.account);
  h.detailsUpdated = '2026-12-12T09:00:00Z';
  h.acquisition.message = 'this server was there before: look at it, then take it or leave it alone';
  return Object.assign(h, change) && state;
}

const lookedAt = (h: HostDetail): Partial<HostDetail> => ({
  hardware: { ...h.hardware!, source: 'ssh' },
  acquisition: {
    state: 'waiting',
    message: 'this server was there before, and has been looked at: take it or leave it alone',
    arrival: 'Before',
  },
});

/** An inspection that did not get in: the server refused the login, unless the reason and the message say otherwise. */
const refused = (over: Partial<HostDetail> = {}, reason = 'LoginRefused', said = ''): Partial<HostDetail> => {
  const at = '2026-12-12T10:00:00Z';
  const message = said || `the server does not hold the account's key ${FAKE_KEYS.first.sha256}: add the account's public key (on the account's card) to root's authorized_keys, enter this server's own login, or look at it through the rescue system (acquire-rescue), which restarts it`;
  return {
    lastOperation: {
      id: 'op-1', action: 'inspect', state: 'Failed', message, requestedBy: 'token:admin', requestedAt: at, startedAt: at, finishedAt: at, ...ONE_STEP,
    },
    conditions: [{ type: 'Inspected', status: 'False', reason, message, lastTransitionTime: at }],
    ...over,
  };
};

async function openHost(name: string, opts: Parameters<typeof renderApp>[0] = {}) {
  const r = renderApp({ path: `/hosts/default/${name}`, ...opts });
  await screen.findByRole('heading', { level: 1, name: TITLES[name] });
  return r;
}

/** What robot-main logs in with, changed. */
function loginOf(state: MockState, change: Partial<AccountInspection>): void {
  const a = state.accounts.find((x) => x.name === 'robot-main')!;
  a.inspection = { ...a.inspection!, ...change };
}

/** Why meshi keeps a password back, as the operation says it. */
const KEPT_BACK = 'a password goes only to a recorded host key, and meshi has recorded none for this server';
const PASSWORD_ONLY = { sshKeySecret: '', passwordSet: true, passwordToNewHostKey: false };

const step = () => within(screen.getByTestId('next-step'));
const ways = () => within(screen.getByTestId('refused-inspect'));
const panel = () => screen.getByTestId('acquisition-panel');

describe('a server that was there before', () => {
  it('is looked at first: Inspect, or leave it alone', async () => {
    const { user, state } = await openHost(ROBOT, { state: thereBefore(ROBOT) });
    expect(screen.getByTestId('phase-badge')).toHaveTextContent(/^Pending$/);
    expect(screen.getByTestId('phase-words')).toHaveTextContent(/^look at it first$/);
    // The buttons stand below: the words lead nowhere.
    expect(screen.queryByRole('link', { name: 'look at it first' })).not.toBeInTheDocument();
    expect(step().getByTestId('next-step-message')).toHaveTextContent('This server was there before: look at it, then take it or leave it alone.');
    expect(step().getAllByRole('button').map((b) => b.textContent)).toEqual(['Inspect', 'Leave alone…']);
    expect(panel()).toHaveTextContent('meshi logs in to it only when somebody asks.');

    await user.click(step().getByRole('button', { name: 'Inspect' }));
    await waitFor(() => expect(mutations(state)).toEqual([{ method: 'POST', path: actions(ROBOT), body: { action: 'inspect' } }]));
  });

  it('is taken or left alone after the look', async () => {
    const state = thereBefore(ROBOT);
    Object.assign(hostIn(state, ROBOT), lookedAt(hostIn(state, ROBOT)));
    const { user } = await openHost(ROBOT, { state });
    expect(screen.getByTestId('phase-words')).toHaveTextContent(/^looked at: take it or leave it alone$/);
    expect(step().getAllByRole('button').map((b) => b.textContent)).toEqual(['Acquire', 'Leave alone…']);
    await user.click(step().getByRole('button', { name: 'Leave alone…' }));
    const dialog = within(screen.getByRole('dialog', { name: 'Leave worker-07 alone?' }));
    await user.type(dialog.getByRole('textbox', { name: /Why/ }), 'runs the old shop');
    await user.click(dialog.getByRole('button', { name: 'Leave it alone' }));
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
    expect(mutations(state)[0]?.body).toEqual({ action: 'hold', params: { note: 'runs the old shop' } });
    // An operation is under way: nobody starts another one from here.
    await waitFor(() => expect(step().getByRole('button', { name: 'Acquire' })).toBeDisabled());
    expect(step().getByRole('button', { name: 'Leave alone…' })).toBeDisabled();
  });

  it('is acquired by the button', async () => {
    const state = thereBefore(ROBOT);
    Object.assign(hostIn(state, ROBOT), lookedAt(hostIn(state, ROBOT)));
    const { user } = await openHost(ROBOT, { state });
    await user.click(step().getByRole('button', { name: 'Acquire' }));
    await waitFor(() => expect(mutations(state)[0]?.body).toEqual({ action: 'acquire' }));
  });

  it('gets a login of its own first where meshi has none, and is inspected with it, not acquired', async () => {
    const state = thereBefore(CLOUD);
    const { user } = await openHost(CLOUD, { state });
    expect(step().getAllByRole('button').map((b) => b.textContent)).toEqual(['Enter login…', 'Leave alone…']);
    expect(screen.getByTestId('next-step')).toHaveTextContent('With a login it looks at the server, with commands that only read.');
    await user.click(step().getByRole('button', { name: 'Enter login…' }));
    const dialog = within(screen.getByRole('dialog', { name: 'Login for edge-1' }));
    await waitFor(() => expect(dialog.getByTestId('server-key')).toHaveAttribute('data-state', 'new'));
    await user.type(dialog.getByLabelText('Password', { selector: 'input:not([type=radio])' }), 'Heron-lattice-77');
    await user.click(dialog.getByRole('button', { name: 'Trust this key and log in' }));
    expect(await screen.findByText('edge-1: Inspect requested, the operation runs in the background.')).toBeInTheDocument();
    expect(mutations(state)[1]).toMatchObject({ path: actions(CLOUD), body: { action: 'inspect' } });
  });

  it('gets a login of its own first too where all that meshi has is a password for confirmed host keys', async () => {
    const state = thereBefore(ROBOT);
    loginOf(state, PASSWORD_ONLY);
    hostIn(state, ROBOT).inspection = null;
    const { unmount } = await openHost(ROBOT, { state });
    expect(await step().findByRole('button', { name: 'Enter login…' })).toBeEnabled();
    expect(step().queryByRole('button', { name: 'Inspect' })).not.toBeInTheDocument();
    unmount();
    // To a server whose key it does not know the account sends it when told to.
    loginOf(state, { passwordToNewHostKey: true });
    const { queryClient } = await openHost(ROBOT, { state });
    await waitFor(() => expect(queryClient.isFetching()).toBe(0));
    expect(step().getAllByRole('button').map((b) => b.textContent)).toEqual(['Inspect', 'Leave alone…']);
  });

  it('is accepted where it has no IPv4 address, also when meshi has no login for it', async () => {
    await openHost(CLOUD, { state: thereBefore(CLOUD, { ipv4: '' }) });
    expect(step().getAllByRole('button').map((b) => b.textContent)).toEqual(['Accept…', 'Leave alone…']);
  });

  it('is accepted as it is where meshi cannot reach it, having no IPv4 address', async () => {
    const { user, state } = await openHost(ROBOT, { state: thereBefore(ROBOT, { ipv4: '' }) });
    expect(step().getAllByRole('button').map((b) => b.textContent)).toEqual(['Accept…', 'Leave alone…']);
    expect(screen.getByTestId('next-step')).toHaveTextContent('meshi logs in over IPv4 only, so it cannot look at this server. Accept takes the server as it is.');
    await user.click(step().getByRole('button', { name: 'Accept…' }));
    const dialog = within(screen.getByRole('dialog', { name: 'Accept worker-07?' }));
    await user.type(dialog.getByRole('textbox', { name: /Note/ }), 'checked by hand');
    await user.click(dialog.getByRole('button', { name: 'Accept' }));
    await waitFor(() => expect(mutations(state)[0]?.body).toEqual({ action: 'accept', params: { note: 'checked by hand' } }));
  });

  it('is not inspected while it is off, and can be left alone', async () => {
    await openHost(ROBOT, { state: thereBefore(ROBOT, { power: 'off' }) });
    expect(step().getByRole('button', { name: 'Inspect' })).toBeDisabled();
    expect(step().getByRole('button', { name: 'Inspect' })).toHaveAttribute('title', 'The server is off: switch it on first');
    expect(step().getByRole('button', { name: 'Leave alone…' })).toBeEnabled();
  });

  it('says in the panel that deletes it that meshi forgets whose look comes first', async () => {
    const state = thereBefore(ROBOT);
    const { unmount } = await openHost(ROBOT, { state });
    expect(screen.getByTestId('delete-forgets')).toHaveTextContent('it may log in to the new host by itself. To keep meshi out, leave the server alone or archive it instead.');
    unmount();
    hostIn(state, ROBOT).acquisition.arrival = '';
    await openHost(ROBOT, { state });
    expect(screen.queryByTestId('delete-forgets')).not.toBeInTheDocument();
  });

  it('says so to a viewer, without buttons', async () => {
    await openHost(ROBOT, { state: thereBefore(ROBOT, refused()), token: VIEWER_TOKEN });
    expect(step().getByTestId('next-step-message')).toHaveTextContent('look at it, then take it or leave it alone');
    expect(step().queryByRole('button')).not.toBeInTheDocument();
    // The public key is no secret: whoever can log in to the server may put it there.
    expect(await screen.findByTestId('refused-key')).toHaveTextContent(KEY_LINE);
    expect(ways().getAllByRole('button').map((b) => b.getAttribute('aria-label'))).toEqual(['Copy the public key']);
  });

  it('is not tried again by meshi after an acquisition that failed', async () => {
    const state = thereBefore(ROBOT, { acquisition: { state: 'failed', message: 'the server does not answer', arrival: 'Before' } });
    const { unmount } = await openHost(ROBOT, { state });
    expect(screen.getByRole('link', { name: 'acquisition failed' })).toBeInTheDocument();
    expect(screen.queryByTestId('next-step')).not.toBeInTheDocument();
    expect(panel()).toHaveTextContent('meshi does not try again by itself; Acquire does.');
    unmount();
    hostIn(state, ROBOT).acquisition.arrival = '';
    await openHost(ROBOT, { state });
    expect(panel()).toHaveTextContent('meshi tries again by itself an hour later; Acquire tries now.');
  });

  it('shows no next step for the other hosts of the account, nor once somebody left it alone', async () => {
    const state = thereBefore(ROBOT);
    const { unmount } = await openHost(ROBOT, { state });
    expect(screen.getByTestId('next-step')).toBeInTheDocument();
    unmount();
    state.operationRequests[`default/${ROBOT}`] = { ...refused().lastOperation!, action: 'hold', state: 'Pending' };
    takeUpOperation(state, 'default', ROBOT, 'Succeeded');
    await openHost(ROBOT, { state });
    expect(screen.getByTestId('phase-badge')).toHaveTextContent(/^Held$/);
    expect(screen.queryByTestId('next-step')).not.toBeInTheDocument();
    expect(screen.queryByTestId('phase-words')).not.toBeInTheDocument();
  });
});

describe('a server that was there before, in an account that requires the rescue system', () => {
  /** As thereBefore, where the account wants its servers in the rescue system. */
  function wanted(name: string, change: Partial<HostDetail> = {}): MockState {
    const state = thereBefore(name, change);
    const h = hostIn(state, name);
    const a = state.accounts.find((x) => x.name === h.account)!;
    a.acquisition = acquisitionSetting({ enabled: true, enabledSince: '2026-12-10T10:00:00Z' }, { required: true });
    syncAcquisition(state, 'default', h.account);
    return state;
  }

  it('is looked at first there too, in the system it runs', async () => {
    await openHost(ROBOT, { state: wanted(ROBOT) });
    expect(screen.getByTestId('phase-words')).toHaveTextContent(/^look at it first$/);
    expect(step().getAllByRole('button').map((b) => b.textContent)).toEqual(['Inspect', 'Leave alone…']);
  });

  it('is made ready or left alone after the look: being taken is not enough', async () => {
    const state = wanted(ROBOT);
    Object.assign(hostIn(state, ROBOT), lookedAt(hostIn(state, ROBOT)));
    const { user } = await openHost(ROBOT, { state });
    expect(screen.getByTestId('phase-words')).toHaveTextContent(/^looked at: make it ready or leave it alone$/);
    expect(screen.getByTestId('next-step')).toHaveTextContent('meshi has it shut down and starts it there. Whatever runs on it stops, and its disks stay as they are.');
    expect(step().getAllByRole('button').map((b) => b.textContent)).toEqual(['Make ready for an install…', 'Leave alone…']);
    await waitFor(() => expect(step().getByRole('button', { name: 'Make ready for an install…' })).toBeEnabled());
    await user.click(step().getByRole('button', { name: 'Make ready for an install…' }));
    const dialog = within(screen.getByRole('dialog', { name: 'Make worker-07 ready for an install?' }));
    await user.type(dialog.getByRole('textbox'), ROBOT);
    await user.click(dialog.getByRole('button', { name: 'Make ready' }));
    await waitFor(() => expect(mutations(state)[0]?.body).toEqual({ action: 'acquire-rescue', confirm: ROBOT, params: { then: 'wait' } }));
  });

  it('is made ready also where its data is to be kept: the dialog says when an install can start there', async () => {
    const state = wanted(ROBOT);
    const h = hostIn(state, ROBOT);
    decideToKeep(state, h);
    Object.assign(h, lookedAt(h));
    const { user } = await openHost(ROBOT, { state });
    expect(screen.getByTestId('phase-words')).toHaveTextContent(/^looked at: make it ready or leave it alone$/);
    expect(screen.getByTestId('next-step')).toHaveTextContent('meshi has it shut down');
    expect(step().getAllByRole('button').map((b) => b.textContent)).toEqual(['Make ready for an install…', 'Leave alone…']);
    await waitFor(() => expect(step().getByRole('button', { name: 'Make ready for an install…' })).toBeEnabled());
    await user.click(step().getByRole('button', { name: 'Make ready for an install…' }));
    expect(within(screen.getByRole('dialog', { name: 'Make worker-07 ready for an install?' })).getByTestId('then-decide')).toHaveTextContent(
      'Its data is to be kept. Once it is acquired or accepted, it can be installed as it is, without a move to the rescue system. After the move an install can start from the rescue system, if the server shuts down for it.',
    );
  });

  it('can only be left alone without an IPv4 address: accepting it leads nowhere', async () => {
    await openHost(CLOUD, { state: wanted(CLOUD, { ipv4: '' }) });
    expect(screen.getByTestId('phase-words')).toHaveTextContent(/^cannot wait in the rescue system$/);
    expect(screen.getByTestId('next-step')).toHaveTextContent('this one is never Available while its account requires that: leave it alone.');
    expect(step().getAllByRole('button').map((b) => b.textContent)).toEqual(['Leave alone…']);
  });
});

describe('a refused inspection', () => {
  it("offers the account's key line, a login of the server's own, and the rescue system", async () => {
    const { user, state } = await openHost(ROBOT, { state: thereBefore(ROBOT, refused()) });
    expect(await screen.findByText("The server does not take the account's key.")).toBeInTheDocument();
    expect(ways().getByTestId('refused-key')).toHaveTextContent(KEY_LINE);
    expect(ways().getByText(/Put this line into/)).toHaveTextContent('Put this line into /root/.ssh/authorized_keys on the server, then press Inspect again:');
    expect(ways().getByRole('button', { name: 'Copy the public key' })).toBeEnabled();

    await user.click(ways().getByRole('button', { name: 'Enter login…' }));
    await user.click(within(screen.getByRole('dialog', { name: 'Login for worker-07' })).getByRole('button', { name: 'Cancel' }));

    expect(ways().getByText(/It restarts, and whatever runs on it stops/)).toBeInTheDocument();
    await user.click(ways().getByRole('button', { name: 'Look through the rescue system…' }));
    const dialog = within(screen.getByRole('dialog', { name: 'Acquire worker-07 through the rescue system?' }));
    await user.type(dialog.getByRole('textbox'), ROBOT);
    await user.click(dialog.getByRole('button', { name: 'Acquire through rescue' }));
    await waitFor(() => expect(mutations(state)[0]?.body).toEqual({ action: 'acquire-rescue', confirm: ROBOT, params: { then: 'back' } }));
  });

  it.each<[string, Partial<AccountInspection>, string, string | null]>([
    ['a password as well', { passwordSet: true }, "The server takes neither the account's key nor its password.", '/root/.ssh/authorized_keys'],
    ['another user', { user: 'ops' }, "The server does not take the account's key.", '~ops/.ssh/authorized_keys'],
    ['a password only', { sshKeySecret: '', passwordSet: true }, "The server does not take the account's password.", null],
  ])('says what the server did not take of an account with %s', async (_, inspection, what, file) => {
    const state = thereBefore(ROBOT, refused());
    loginOf(state, inspection);
    if (!file) state.accounts.find((x) => x.name === 'robot-main')!.ssh = null;
    await openHost(ROBOT, { state });
    expect(await screen.findByText(what)).toBeInTheDocument();
    if (file) expect(ways().getByText(/Put this line into/)).toHaveTextContent(file);
    else expect(ways().queryByTestId('refused-key')).not.toBeInTheDocument();
  });

  it("says that meshi kept the account's password back, and offers the ways on", async () => {
    const state = thereBefore(ROBOT, refused({}, 'HostKeyUnknown', KEPT_BACK));
    loginOf(state, PASSWORD_ONLY);
    state.accounts.find((x) => x.name === 'robot-main')!.ssh = null;
    await openHost(ROBOT, { state });
    expect(await screen.findByText("meshi did not send the account's password: nobody has confirmed the server's host key.")).toBeInTheDocument();
    expect(ways().getAllByRole('button').map((b) => b.textContent)).toEqual(['Enter login…', 'Look through the rescue system…']);
  });

  it('offers no rescue system on a claimed host: it is never moved there', async () => {
    const consumer = { apiVersion: 'infrastructure.cluster.x-k8s.io/v1beta2', kind: 'MeshiMachine', namespace: 'default', name: 'md-0-abc' };
    await openHost(ROBOT, { state: thereBefore(ROBOT, refused({ consumer, phase: 'Claimed' })) });
    expect(await screen.findByText("The server does not take the account's key.")).toBeInTheDocument();
    expect(ways().getAllByRole('button').map((b) => b.textContent?.trim())).toEqual([expect.stringMatching(/^(Copy.*)?$/), 'Enter login…']);
    expect(ways().getAllByRole('listitem')).toHaveLength(2);
  });

  it('does not say of a password that was not sent that the server refused it', async () => {
    const message = `logging in as root: the server refused the key (it offers password, publickey); the password was not sent: ${KEPT_BACK}`;
    const state = thereBefore(ROBOT, refused({}, 'LoginRefused', message));
    loginOf(state, { passwordSet: true });
    await openHost(ROBOT, { state });
    expect(
      await screen.findByText("The server does not take the account's key, and meshi did not send its password: nobody has confirmed the server's host key."),
    ).toBeInTheDocument();
    expect(ways().getByTestId('refused-key')).toHaveTextContent(KEY_LINE);
  });

  it.each<[string, Partial<HostDetail>]>([
    ['failed for another reason', { conditions: [{ type: 'Inspected', status: 'False', reason: 'InspectionFailed', message: 'timeout', lastTransitionTime: null }] }],
    ["used the server's own login", { login: { auth: 'Key', user: 'root', port: 22, hostKey: '' } }],
    ['is of a server that the account lost', { phase: 'Missing' }],
    ['is over: another operation ran since', { lastOperation: { ...refused().lastOperation!, action: 'refresh', state: 'Succeeded' } }],
    ['runs again', { lastOperation: { ...refused().lastOperation!, state: 'Running', finishedAt: null } }],
  ])('offers none of it where the inspection %s', async (_, over) => {
    const { queryClient } = await openHost(ROBOT, { state: thereBefore(ROBOT, refused(over)) });
    await waitFor(() => expect(queryClient.isFetching()).toBe(0));
    expect(screen.queryByTestId('refused-inspect')).not.toBeInTheDocument();
  });
});
