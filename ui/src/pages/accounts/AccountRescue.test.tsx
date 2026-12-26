// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { screen, waitFor, within } from '@testing-library/react';
import type { UserEvent } from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';
import { describe, expect, it } from 'vitest';
import type { Account, AccountAcquisition, AccountRescue, HostDetail } from '../../api/types';
import { FIRST_HOST_KEY_LABEL } from '../../lib/rescue';
import { acquisitionSetting, fakeSSH, looked, rescue } from '../../test/fixtures';
import { createMockState, mutations, syncAcquisition, VIEWER_TOKEN, type MockState } from '../../test/mockApi';
import { renderApp } from '../../test/render';
import { RESCUE_BOX } from './RescueFields';

const ROBOT = 'robot-main-2345678';

const accountIn = (state: MockState, name: string): Account => state.accounts.find((a) => a.name === name)!;
const hostIn = (state: MockState, name: string): HostDetail => state.hosts.find((h) => h.name === name)!;

/** The accounts, robot-main with the setting as given; nobody answered for it otherwise. */
function withSetting(setting: Partial<AccountRescue> = {}, acquisition: Partial<Omit<AccountAcquisition, 'rescue'>> = {}): MockState {
  const state = createMockState();
  accountIn(state, 'robot-main').acquisition = acquisitionSetting(acquisition, setting);
  return state;
}

/** robot-main as an account that requires the rescue system, with worker-07 ready there. */
function required(setting: Partial<AccountRescue> = {}): MockState {
  const state = withSetting({ required: true, ...setting }, { enabled: true, enabledSince: '2026-12-10T10:00:00Z' });
  Object.assign(hostIn(state, ROBOT), {
    acquisition: { state: 'acquired', message: '', arrival: '' },
    disks: looked('empty').summary,
    rescue: rescue(),
  });
  syncAcquisition(state, 'default', 'robot-main');
  return state;
}

async function open(state: MockState, opts: Parameters<typeof renderApp>[0] = {}) {
  const r = renderApp({ path: '/accounts', state, ...opts });
  await waitFor(() => expect(screen.getAllByTestId('account-card').length).toBeGreaterThan(0));
  return r;
}

const card = (name = 'robot-main') => within(screen.getByRole('region', { name: `Account ${name}` }));

async function edit(user: UserEvent, name = 'robot-main') {
  await user.click(card(name).getByRole('button', { name: 'Edit' }));
  return within(screen.getByRole('dialog', { name: `Edit ${name}` }));
}

type Dialog = Awaited<ReturnType<typeof edit>>;

const box = (dialog: Dialog) => dialog.getByRole('checkbox', { name: RESCUE_BOX });
const save = (user: UserEvent, dialog: Dialog) => user.click(dialog.getByRole('button', { name: 'Save' }));
const sent = (state: MockState) => mutations(state).map((m) => m.body);

describe("what Available means, in the account's dialog", () => {
  it('is off in an account that says nothing, and says what it does before it is turned on', async () => {
    const state = withSetting();
    const { user } = await open(state);
    const dialog = await edit(user);
    expect(box(dialog)).not.toBeChecked();
    expect(box(dialog)).toHaveAccessibleDescription(/A host is Available only while its server waits in the ISP's rescue system\. Its own system does not run then\./);
    expect(box(dialog)).toHaveAccessibleDescription(/starts its old system\. It is moved back after a restart, at most 3 times a day: once meshi sees it, within about 10 minutes, it asks that system to shut down\. Where meshi does not move it back, the host is Pending until someone does\./);
    expect(box(dialog)).toHaveAccessibleDescription(/meshi does not log in to them by itself/);
    expect(dialog.queryByTestId('rescue-turned-on')).not.toBeInTheDocument();

    await user.click(box(dialog));
    // worker-07 is the one of its hosts that is Available, and it runs its own system.
    await waitFor(() =>
      expect(dialog.getByTestId('rescue-turned-on')).toHaveTextContent(/^Nothing restarts now\. A server that waits there already is moved back from now on when it restarts\. 1 host that is Available becomes Pending until someone makes it ready, and decides about its disks unless they are empty\.$/),
    );
    // Acquisition goes with it: there is no box of its own for that any more.
    expect(dialog.queryByRole('checkbox', { name: 'Acquire hosts before they are Available' })).not.toBeInTheDocument();
    await save(user, dialog);
    await screen.findByText('Account saved');
    expect(sent(state)).toEqual([{ acquisition: { enabled: true, rescue: { required: true } } }]);
    expect(card().getByTestId('account-rescue-required')).toHaveTextContent('Rescue system: required');
  });

  it('names no host as one that becomes Pending where the servers wait already', async () => {
    const state = withSetting({ required: false }, { enabled: true, enabledSince: '2026-12-10T10:00:00Z' });
    Object.assign(hostIn(state, ROBOT), { disks: looked('empty').summary, rescue: rescue() });
    const { user } = await open(state);
    const dialog = await edit(user);
    // It is acquired already: only what someone does then is new.
    expect(box(dialog)).toHaveAccessibleDescription(/meshi goes on examining each new server by itself/);
    await user.click(box(dialog));
    await waitFor(() => expect(state.requests.some((r) => r.path.includes('phase=Available'))).toBe(true));
    expect(dialog.getByTestId('rescue-turned-on')).toHaveTextContent(/^Nothing restarts now\. A server that waits there already is moved back from now on when it restarts\.$/);
  });

  it('counts a server whose disks nobody decided about among those that become Pending', async () => {
    const state = withSetting({ required: false }, { enabled: true, enabledSince: '2026-12-10T10:00:00Z' });
    Object.assign(hostIn(state, ROBOT), { disks: looked('data').summary, rescue: rescue() });
    const { user } = await open(state);
    const dialog = await edit(user);
    await user.click(box(dialog));
    await waitFor(() => expect(dialog.getByTestId('rescue-turned-on')).toHaveTextContent('1 host that is Available becomes Pending'));
  });

  it('is turned off without a restart, and leaves the acquisition on', async () => {
    const state = required();
    const { user } = await open(state);
    const dialog = await edit(user);
    expect(box(dialog)).toBeChecked();
    await user.click(box(dialog));
    expect(dialog.getByTestId('rescue-turned-off')).toHaveTextContent('Turned off, nothing restarts: servers that wait stay in the rescue system, meshi moves none back after a restart, and hosts can be Available without that. A host whose disks somebody decided about only for an install of their own can become Pending.');
    await save(user, dialog);
    await screen.findByText('Account saved');
    expect(sent(state)).toEqual([{ acquisition: { enabled: true, rescue: { required: false } } }]);
    expect(card().queryByTestId('account-rescue-required')).not.toBeInTheDocument();
    // An answer: nobody is asked again.
    expect(card().queryByTestId('rescue-question')).not.toBeInTheDocument();
  });

  it('is off and says why where the account has no key, or its provider cannot', async () => {
    const state = createMockState();
    accountIn(state, 'robot-lab').capabilities = ['inventory', 'describe', 'rescue'];
    const { user } = await open(state);
    let dialog = await edit(user, 'cloud-main');
    expect(box(dialog)).toBeDisabled();
    expect(dialog.getByTestId('rescue-required-off')).toHaveTextContent('Not possible now: The account has no SSH key, and the rescue system lets nobody in without one.');
    await user.click(dialog.getByRole('button', { name: 'Cancel' }));
    dialog = await edit(user, 'robot-lab');
    expect(box(dialog)).toBeDisabled();
    expect(dialog.getByTestId('rescue-required-off')).toHaveTextContent('Not possible now: Hetzner Robot has no power control.');
  });

  it('cannot stay on when the same dialog takes the key away', async () => {
    const state = required();
    hostIn(state, ROBOT).rescue = null;
    const { user } = await open(state);
    const dialog = await edit(user);
    await user.click(within(dialog.getByRole('region', { name: 'SSH inspection' })).getByRole('radio', { name: 'Remove' }));
    await save(user, dialog);
    expect(await dialog.findByText(/The account has no SSH key, and the rescue system lets nobody in without one/, { selector: '[role=alert]' })).toBeInTheDocument();
    expect(sent(state)).toEqual([]);
  });

  it('trusts the first host key on Hetzner Cloud with it, and says what that means', async () => {
    const state = createMockState();
    const cloud = accountIn(state, 'cloud-main');
    cloud.inspection = { sshKeySecret: 'cloud-main-ssh', passwordSet: false, passwordToNewHostKey: false, user: 'root', port: 22, auto: false, registerKey: false };
    cloud.ssh = fakeSSH('first', 'default', 'cloud-main', true);
    const { user } = await open(state);
    const dialog = await edit(user, 'cloud-main');
    const trust = dialog.getByRole('checkbox', { name: FIRST_HOST_KEY_LABEL });
    expect(trust).not.toBeChecked();
    await user.click(box(dialog));
    expect(trust).toBeChecked();
    expect(trust).toBeDisabled();
    expect(trust).toHaveAccessibleDescription(/It goes with the first box\..*someone in between at that connection can pass for the server/);
    await save(user, dialog);
    await screen.findByText('Account saved');
    expect(sent(state)).toEqual([{ acquisition: { enabled: true, rescue: { required: true, trustFirstHostKey: true } } }]);
  });

  it('shows at the box why the API refused it', async () => {
    const { user } = await open(withSetting(), {
      overrides: [
        http.patch('/api/v1/accounts/:ns/:name', () =>
          HttpResponse.json(
            { error: { code: 'invalid', message: 'acquisition.rescue.required: servers cannot wait in the rescue system: hetzner-robot has no power control' } },
            { status: 422 },
          ),
        ),
      ],
    });
    const dialog = await edit(user);
    await user.click(box(dialog));
    await save(user, dialog);
    const field = await dialog.findByTestId('rescue-required');
    expect(await within(field).findByRole('alert')).toHaveTextContent('servers cannot wait in the rescue system: hetzner-robot has no power control');
  });

  it('opens at the box with ?setting=rescue, which nobody has ticked', async () => {
    const { user, router } = await open(withSetting(), { path: '/accounts?edit=default/robot-main&setting=rescue' });
    const dialog = within(await screen.findByRole('dialog', { name: 'Edit robot-main' }));
    expect(box(dialog)).toHaveFocus();
    expect(box(dialog)).not.toBeChecked();
    await user.click(dialog.getByRole('button', { name: 'Cancel' }));
    await waitFor(() => expect(router.state.location.search).toBe(''));
  });

  it('opens at the reason where the box is off', async () => {
    await open(createMockState(), { path: '/accounts?edit=default/cloud-main&setting=rescue' });
    const dialog = within(await screen.findByRole('dialog', { name: 'Edit cloud-main' }));
    expect(dialog.getByTestId('rescue-required')).toHaveFocus();
  });
});

describe('a new account', () => {
  async function add(user: UserEvent, type: 'Hetzner Robot' | 'Hetzner Cloud') {
    await user.click(screen.getByRole('button', { name: 'Add account' }));
    const el = await screen.findByRole('dialog', { name: 'Add an ISP account' });
    await user.click(await within(el).findByRole('radio', { name: new RegExp(type) }));
    await user.click(within(el).getByRole('button', { name: 'Next' }));
    const dialog = within(screen.getByRole('dialog'));
    await user.type(dialog.getByLabelText(/^Name\*?$/), 'new-one');
    if (type === 'Hetzner Cloud') await user.type(dialog.getByLabelText(/API token/), 'example-token');
    else {
      await user.type(dialog.getByLabelText(/Web service login/), 'example-login');
      await user.type(dialog.getByLabelText(/Web service password/), 'example-password');
    }
    return dialog;
  }
  const acquisitionSent = (state: MockState) => (mutations(state)[0]?.body as { acquisition: unknown }).acquisition;

  it('starts with the box on, greyed and empty while it has no key', async () => {
    const state = createMockState();
    const { user } = await open(state);
    const dialog = await add(user, 'Hetzner Robot');
    const ssh = dialog.getByRole('checkbox', { name: /^Inspect hardware over SSH/ });
    expect(box(dialog)).toBeChecked();
    expect(dialog.getByText(/It is moved back after a restart, at most 3 times a day/)).toBeInTheDocument();
    await user.click(ssh);
    expect(box(dialog)).toBeDisabled();
    expect(box(dialog)).not.toBeChecked();
    expect(dialog.getByTestId('rescue-required-off')).toHaveTextContent('The account has no SSH key');
    await user.click(ssh);
    expect(box(dialog)).toBeEnabled();
    expect(box(dialog)).toBeChecked();
    await user.click(dialog.getByRole('button', { name: 'Add account' }));
    await waitFor(() => expect(mutations(state)).toHaveLength(1));
    expect(acquisitionSent(state)).toEqual({ enabled: true, rescue: { required: true, newServers: true } });
  });

  it('has the first host key of the rescue system trusted with it on Hetzner Cloud', async () => {
    const state = createMockState();
    const { user } = await open(state);
    const dialog = await add(user, 'Hetzner Cloud');
    expect(box(dialog)).toBeChecked();
    expect(dialog.getByRole('checkbox', { name: FIRST_HOST_KEY_LABEL })).toBeChecked();
    expect(dialog.getByText(/^It goes with the first box\./)).toBeInTheDocument();
    await user.click(dialog.getByRole('button', { name: 'Add account' }));
    await waitFor(() => expect(mutations(state)).toHaveLength(1));
    expect(acquisitionSent(state)).toEqual({ enabled: true, rescue: { required: true, newServers: true, trustFirstHostKey: true } });
  });

  it('is asked nothing later where somebody takes the box away', async () => {
    const state = createMockState();
    const { user } = await open(state);
    const dialog = await add(user, 'Hetzner Cloud');
    await user.click(box(dialog));
    expect(box(dialog)).not.toBeChecked();
    // (a key that comes and goes does not take the answer back)
    const ssh = dialog.getByRole('checkbox', { name: /^Inspect hardware over SSH/ });
    await user.click(ssh);
    await user.click(ssh);
    expect(box(dialog)).not.toBeChecked();
    await user.click(dialog.getByRole('button', { name: 'Add account' }));
    await waitFor(() => expect(mutations(state)).toHaveLength(1));
    expect(acquisitionSent(state)).toMatchObject({ rescue: { required: false } });
  });

  it('says nothing of the rescue system where it has no key: the question stays open', async () => {
    const state = createMockState();
    const { user } = await open(state);
    const dialog = await add(user, 'Hetzner Robot');
    await user.click(dialog.getByRole('checkbox', { name: /^Inspect hardware over SSH/ }));
    await user.click(dialog.getByRole('button', { name: 'Add account' }));
    await waitFor(() => expect(mutations(state)).toHaveLength(1));
    expect(acquisitionSent(state)).not.toHaveProperty('rescue');
  });
});

describe("the rescue system on the account's card", () => {
  it('counts the servers by where they are, each number a link to them', async () => {
    const state = required({ movesAnHour: 5, syncRequestsAnHour: 52 });
    await open(state);
    const robot = card();
    expect(robot.getByTestId('rescue-count-Ready')).toHaveTextContent('1 ready');
    expect(robot.getByTestId('rescue-count-Ready')).toHaveAttribute('href', '/?namespace=default&account=robot-main&rescue=Ready');
    expect(robot.getByTestId('rescue-count-NotThere')).toHaveTextContent('1 not there');
    expect(robot.queryByTestId('rescue-count-NoAnswer')).not.toBeInTheDocument();
    expect(robot.getByTestId('rescue-moves')).toHaveTextContent('At most 5 moves an hour: Robot allows 200 requests an hour, and listing 2 servers takes 52 of them.');
    expect(robot.queryByTestId('rescue-problem')).not.toBeInTheDocument();
    // Nothing of it on an account whose servers were never there.
    expect(card('cloud-main').queryByTestId('account-rescue')).not.toBeInTheDocument();
  });

  it('says what keeps the servers of an account that requires it from waiting', async () => {
    const state = required();
    accountIn(state, 'robot-main').capabilities = ['inventory', 'describe', 'rescue'];
    await open(state, { token: VIEWER_TOKEN });
    expect(card().getByTestId('rescue-problem')).toHaveTextContent(/^Servers cannot wait in the rescue system: hetzner-robot has no power control\.$/);
  });

  it('names the servers that an old key still opens', async () => {
    await open(required({ openToOldKey: ['robot-main-2345679'] }));
    expect(card().getByTestId('open-to-old-key')).toHaveTextContent(
      /^This server may still let the account's old key in as root, until it restarts: robot-main-2345679\. meshi looks every 10 minutes whether one restarted, but not at an archived or missing host\.$/,
    );
  });

  it('names eight of them at most, and says that meshi does not look while the account is paused', async () => {
    const state = required({ openToOldKey: Array.from({ length: 10 }, (_, i) => `robot-main-${i}`) });
    accountIn(state, 'robot-main').paused = true;
    await open(state);
    expect(card().getByTestId('open-to-old-key')).toHaveTextContent(
      /^These servers may still .*, until they restart: robot-main-0, .*robot-main-7 and 2 more\. meshi does not look whether one restarted while the account is paused\.$/,
    );
  });
});

describe('the question what Available is to mean', () => {
  it('is asked of an account that never answered, and "Leave it as it is" ends that', async () => {
    const state = withSetting({}, { enabled: true, enabledSince: '2026-12-10T10:00:00Z' });
    const { user } = await open(state);
    const question = within(card().getByTestId('rescue-question'));
    expect(card().getByTestId('rescue-question')).toHaveTextContent('In this account Available does not mean that a server is ready for an install: it may run its own system, or be off.');
    expect(card('cloud-main').queryByTestId('rescue-question')).not.toBeInTheDocument();
    await user.click(question.getByRole('button', { name: 'Leave it as it is' }));
    expect(await screen.findByText('Left as it is')).toBeInTheDocument();
    expect(sent(state)).toEqual([{ acquisition: { enabled: true, rescue: { required: false } } }]);
    await waitFor(() => expect(card().queryByTestId('rescue-question')).not.toBeInTheDocument());
    expect(card().getByRole('heading', { level: 2, name: 'robot-main' })).toHaveFocus();
  });

  it('takes back nothing that somebody has set since the page was read', async () => {
    const state = withSetting({}, { enabled: true, enabledSince: '2026-12-10T10:00:00Z' });
    const { user } = await open(state);
    accountIn(state, 'robot-main').acquisition = acquisitionSetting({ enabled: true }, { required: true });
    await user.click(card().getByRole('button', { name: 'Leave it as it is' }));
    expect(await screen.findByText('Somebody has answered already')).toBeInTheDocument();
    expect(sent(state)).toEqual([]);
    await waitFor(() => expect(card().queryByTestId('rescue-question')).not.toBeInTheDocument());
    expect(card().getByTestId('account-rescue-required')).toBeInTheDocument();
  });

  it("leads to the account's settings with the other answer, which changes nothing by itself", async () => {
    const state = withSetting();
    const { user } = await open(state);
    await user.click(within(card().getByTestId('rescue-question')).getByRole('link', { name: 'Have them wait in the rescue system…' }));
    const dialog = within(await screen.findByRole('dialog', { name: 'Edit robot-main' }));
    expect(box(dialog)).toHaveFocus();
    expect(sent(state)).toEqual([]);
    await user.click(box(dialog));
    await save(user, dialog);
    await screen.findByText('Account saved');
    await waitFor(() => expect(card().queryByTestId('rescue-question')).not.toBeInTheDocument());
  });

  it('is not asked of people who may not answer it', async () => {
    await open(withSetting(), { token: VIEWER_TOKEN });
    expect(card().queryByTestId('rescue-question')).not.toBeInTheDocument();
  });

  it('is not asked of an account without hosts, nor of an older meshi, which takes no answer', async () => {
    const state = withSetting();
    accountIn(state, 'robot-main').hosts = 0;
    accountIn(state, 'cloud-main').acquisition = { enabled: false, enabledSince: null, notAcquired: 0 };
    accountIn(state, 'robot-lab').acquisition = null;
    await open(state);
    expect(screen.queryByTestId('rescue-question')).not.toBeInTheDocument();
  });

  it('says why the answer was not taken, and stays', async () => {
    const { user } = await open(withSetting(), {
      overrides: [
        http.patch('/api/v1/accounts/:ns/:name', () =>
          HttpResponse.json({ error: { code: 'internal', message: 'the MeshiAccount CRD in the cluster is older than meshi' } }, { status: 500 }),
        ),
      ],
    });
    await user.click(card().getByRole('button', { name: 'Leave it as it is' }));
    expect(await screen.findByText('Could not change the account')).toBeInTheDocument();
    expect(card().getByTestId('rescue-question')).toBeInTheDocument();
  });
});

describe('another key while servers wait in the rescue system', () => {
  it('is confirmed knowing which servers go on letting the old one in', async () => {
    const state = required();
    const { user } = await open(state);
    await user.click(card().getByRole('button', { name: 'New key…' }));
    const dialog = within(screen.getByRole('dialog', { name: 'New SSH key for robot-main?' }));
    expect(await dialog.findByTestId('old-key-opens')).toHaveTextContent(
      '1 server is in the rescue system: worker-07. It goes on letting the old key in as root until it restarts.',
    );
    await user.click(dialog.getByRole('button', { name: 'Make a new key' }));
    expect(await screen.findByText('New SSH key made')).toBeInTheDocument();
    expect(sent(state)).toEqual([{ force: true }]);
  });

  it('names an archived server that waits there, and one that nobody has seen leave, apart from the others', async () => {
    const state = required();
    Object.assign(hostIn(state, ROBOT), {
      phase: 'Archived',
      archive: { reason: '', archivedBy: 'user:anna', archivedAt: '2026-12-12T09:30:00Z', price: null, since: null, sinceSource: 'firstSeen' },
    });
    const other = hostIn(state, 'robot-main-2345679');
    other.rescue = rescue({ state: 'NotThere', runs: 'Unknown', message: 'nothing answers there' });
    const { user, queryClient } = await open(state);
    const warning = async () => {
      await user.click(card().getByRole('button', { name: 'New key…' }));
      const dialog = within(screen.getByRole('dialog', { name: 'New SSH key for robot-main?' }));
      return { dialog, text: (await dialog.findByTestId('old-key-opens')).textContent };
    };
    const first = await warning();
    expect(first.text).toContain('1 server is in the rescue system: worker-07.');
    expect(first.text).toContain('1 server may be in the rescue system, and lets the old key in then: db-01.');
    await user.click(first.dialog.getByRole('button', { name: 'Cancel' }));

    // Somebody asked to restart it: nobody has seen that it did. A reset that the provider took did it.
    other.rescue = rescue({ state: 'NotThere', runs: 'Leaving', message: 'anna asked to reboot it' });
    await queryClient.invalidateQueries();
    const { dialog, text } = await warning();
    expect(text).toContain('1 server may be in the rescue system, and lets the old key in then: db-01.');
    await user.click(dialog.getByRole('button', { name: 'Make a new key' }));
    expect(await screen.findByText('New SSH key made')).toBeInTheDocument();
    expect(sent(state)).toEqual([{ force: true }]);
  });

  it('sends no force for servers that nobody was shown, and shows them after the refusal', async () => {
    const state = required();
    const there = hostIn(state, ROBOT).rescue;
    hostIn(state, ROBOT).rescue = null;
    const { user } = await open(state);
    await user.click(card().getByRole('button', { name: 'New key…' }));
    const dialog = within(screen.getByRole('dialog', { name: 'New SSH key for robot-main?' }));
    await waitFor(() => expect(state.requests.filter((r) => r.path.includes('phase=Archived')).length).toBeGreaterThan(0));
    expect(dialog.queryByTestId('old-key-opens')).not.toBeInTheDocument();
    // Its move ends while the dialog is open.
    hostIn(state, ROBOT).rescue = there;
    await user.click(dialog.getByRole('button', { name: 'Make a new key' }));
    expect(await dialog.findByText(/^Nothing changed: servers of this account wait in the rescue system by now\./)).toBeInTheDocument();
    expect(await dialog.findByTestId('old-key-opens')).toHaveTextContent('worker-07');
    await user.click(dialog.getByRole('button', { name: 'Make a new key' }));
    expect(await screen.findByText('New SSH key made')).toBeInTheDocument();
    expect(sent(state)).toEqual([undefined, { force: true }]);
  });

  it('is warned about in the edit dialog, whose save sends force for them', async () => {
    const state = withSetting({ required: false });
    hostIn(state, ROBOT).rescue = rescue();
    const { user } = await open(state);
    const dialog = await edit(user);
    expect(dialog.queryByTestId('old-key-opens')).not.toBeInTheDocument();
    await user.click(within(dialog.getByRole('region', { name: 'SSH inspection' })).getByRole('radio', { name: 'Remove' }));
    expect(await dialog.findByTestId('old-key-opens')).toHaveTextContent('1 server is in the rescue system: worker-07. It goes on letting the old key in as root until it restarts.');

    // A key that somebody gives may be the one that the server was started with: nothing says that it is old.
    await user.click(within(dialog.getByRole('region', { name: 'SSH inspection' })).getByRole('radio', { name: 'Change' }));
    await user.click(dialog.getByRole('radio', { name: 'Use an existing Secret' }));
    const warning = await dialog.findByTestId('old-key-opens');
    expect(warning).toHaveTextContent('It goes on letting the key that it was started with in as root until it restarts.');
    expect(warning).toHaveTextContent('If that is another key than the new one, and somebody else may have it, start this server from its disks');
    expect(warning).not.toHaveTextContent('old key');

    await user.click(within(dialog.getByRole('region', { name: 'SSH inspection' })).getByRole('radio', { name: 'Remove' }));
    await save(user, dialog);
    await screen.findByText('Account saved');
    expect(sent(state)).toEqual([{ inspection: null, force: true }]);
  });
});
