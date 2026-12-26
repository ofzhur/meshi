// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { screen, waitFor, within } from '@testing-library/react';
import type { UserEvent } from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';
import { describe, expect, it } from 'vitest';
import { qk } from '../../api/keys';
import type { Account, AccountInspection, AccountRescue, SSHKeyAtISP } from '../../api/types';
import { acquisitionSetting, FAKE_KEYS, fakeKeyAtISP, fakeKeyName, fakeSSH } from '../../test/fixtures';
import { createMockState, mutations, syncKeyAtISP, VIEWER_TOKEN, type MockState } from '../../test/mockApi';
import { renderApp } from '../../test/render';

const NAME = 'meshi-default-robot-main-0fd0d53a';
const MD5 = FAKE_KEYS.first.md5;

async function openAccounts(opts: Parameters<typeof renderApp>[0] = {}) {
  const r = renderApp({ path: '/accounts', ...opts });
  await waitFor(() => expect(screen.getAllByTestId('account-card').length).toBeGreaterThan(0));
  return r;
}

const card = (name: string) => screen.getByRole('region', { name: `Account ${name}` });
const atISP = (el: HTMLElement) => within(el).getByTestId('ssh-key-at-isp');
const accountIn = (state: MockState, name: string): Account => state.accounts.find((a) => a.name === name)!;

/** A state whose robot-main, or cloud-main, has a key and these settings; what is not said is as after a sync that found the key. */
function withKey({
  name = 'robot-main',
  at = { name: fakeKeyName('first', 'default', name), message: '' },
  keys = [],
  account = {},
  ...inspection
}: { name?: string; at?: SSHKeyAtISP | null; keys?: Account['keysAtISP']; account?: Partial<Account> } & Partial<AccountInspection> = {}): MockState {
  const state = createMockState();
  Object.assign(accountIn(state, name), {
    inspection: {
      sshKeySecret: `${name}-ssh`, passwordSet: false, passwordToNewHostKey: false, user: 'root', port: 22, auto: false, registerKey: true,
      ...inspection,
    },
    ssh: { ...fakeSSH('first', 'default', name, true), atISP: at },
    keysAtISP: keys,
    acquisition: { enabled: true, enabledSince: null, notAcquired: 0 },
    ...account,
  });
  return state;
}

async function edit(user: UserEvent, name: string) {
  await user.click(within(card(name)).getByRole('button', { name: 'Edit' }));
  return screen.getByRole('dialog', { name: `Edit ${name}` });
}

const box = (el: HTMLElement, isp = 'Hetzner Robot') => within(el).queryByRole('checkbox', { name: `Register the key at ${isp}` });

/** Opens the add dialog at a type's settings, with a name and the credentials filled in. */
async function startAdd(user: UserEvent, type: 'Hetzner Robot' | 'Hetzner Cloud', name: string) {
  await user.click(screen.getByRole('button', { name: 'Add account' }));
  const dialog = await screen.findByRole('dialog', { name: 'Add an ISP account' });
  await user.click(await within(dialog).findByRole('radio', { name: new RegExp(type) }));
  await user.click(within(dialog).getByRole('button', { name: 'Next' }));
  await user.type(within(dialog).getByLabelText(/^Name\*?$/), name);
  if (type === 'Hetzner Cloud') await user.type(within(dialog).getByLabelText(/API token/), 'example-token');
  else {
    await user.type(within(dialog).getByLabelText(/Web service login/), 'example-login');
    await user.type(within(dialog).getByLabelText(/Web service password/), 'example-password');
  }
  return dialog;
}

describe("the account's key at the ISP, on the card", () => {
  it('says its name, to copy, and that a server ordered with it is acquired by itself', async () => {
    const copied: string[] = [];
    Object.defineProperty(document, 'execCommand', {
      configurable: true,
      value: () => copied.push(document.querySelector<HTMLTextAreaElement>('textarea[readonly]')?.value ?? '') > 0,
    });
    try {
      const { user } = await openAccounts({ state: withKey() });
      const block = atISP(card('robot-main'));
      expect(block).toHaveTextContent(
        `At Hetzner Robot as ${NAME} Choose it when you order a server: meshi then logs in and acquires it by itself.`,
      );
      expect(within(block).queryByRole('alert')).not.toBeInTheDocument();
      await user.click(within(block).getByRole('button', { name: "Copy the key's name" }));
      await waitFor(() => expect(copied).toEqual([NAME]));
    } finally {
      Reflect.deleteProperty(document, 'execCommand');
    }
  });

  it("shows the MD5 fingerprint beside a name without the key's digits, and copies the name alone", async () => {
    await openAccounts({ state: withKey({ at: { name: 'meshi-default-robot-main', message: '' } }) });
    const block = atISP(card('robot-main'));
    expect(block).toHaveTextContent(`At Hetzner Robot as meshi-default-robot-main (MD5 ${MD5}) Choose it`);
    expect(within(block).getByRole('button', { name: "Copy the key's name" })).toBeInTheDocument();
  });

  it('keeps the name when the last look got no answer, and says why', async () => {
    const message = "the ISP's request limit is reached; meshi looks for the key again at the next sync";
    await openAccounts({ state: withKey({ at: { name: NAME, message } }) });
    const block = atISP(card('robot-main'));
    expect(block).toHaveTextContent(`At Hetzner Robot as ${NAME}`);
    expect(block).toHaveTextContent('Choose it when you order a server');
    expect(within(block).getByText(message)).toBeInTheDocument();
    expect(within(block).queryByRole('alert')).not.toBeInTheDocument();
  });

  it('promises no Available host to an account that requires the rescue system', async () => {
    const acquisition = acquisitionSetting({ enabled: true, enabledSince: '2026-12-10T10:00:00Z' }, { required: true });
    await openAccounts({ state: withKey({ account: { acquisition } }) });
    expect(atISP(card('robot-main'))).toHaveTextContent(
      'Choose it when you order a server: meshi then logs in and acquires it by itself. The host is Pending after that until someone makes the server ready in the rescue system.',
    );
  });

  it.each<[string, Partial<AccountRescue>, string, Partial<Account>?]>([
    ['it takes new servers now', { newSince: '2026-12-10T10:20:00Z' }, 'Choose it when you order a server for meshi: a new one with a fresh system is restarted into the rescue system by itself, and that system may be erased then. '],
    ['its list is open still', {}, 'Choose it when you order a server for meshi. For now a server that comes waits for you; once meshi takes new servers, a new one with a fresh system is restarted into the rescue system by itself, and that system may be erased then. '],
    ['its servers cannot wait there', { newSince: '2026-12-10T10:20:00Z' }, 'Choose it when you order a server for meshi. For now a server that comes waits for you; ', { capabilities: ['inventory', 'describe', 'rescue'] }],
  ])('says what becomes of a server where meshi takes new ones by itself: %s', async (_, setting, text, account = {}) => {
    const acquisition = acquisitionSetting({ enabled: true, enabledSince: '2026-12-10T10:00:00Z' }, { required: true, newServers: true, ...setting });
    await openAccounts({ state: withKey({ account: { ...account, acquisition } }) });
    const block = atISP(card('robot-main'));
    expect(block).toHaveTextContent(text);
    expect(block).toHaveTextContent(/Do not order servers with this key that meshi is not to have\.$/);
    expect(block).not.toHaveTextContent('Choose it when you order a server:');
  });

  it('says why the ISP does not have the key', async () => {
    const message = "the account's Hetzner Cloud token has Read permission only, so meshi cannot add the key";
    await openAccounts({ state: withKey({ name: 'cloud-main', at: { name: '', message } }) });
    const block = atISP(card('cloud-main'));
    expect(within(block).getByRole('alert')).toHaveTextContent(`The key is not registered at Hetzner Cloud: ${message}`);
    expect(block).not.toHaveTextContent('Choose it');
    // The account itself is in order.
    expect(within(card('cloud-main')).getByTestId('account-state')).toHaveTextContent('Synced');
  });

  it.each<[string, Partial<Account>, string]>([
    ['nothing in the way', {}, 'Registering the key at Hetzner Robot…'],
    ['the first sync to come', { ready: false, synced: false, lastSyncAttempt: null, lastSyncTime: null }, 'Registering the key at Hetzner Robot…'],
    ['a paused account', { paused: true }, 'meshi registers the key at Hetzner Robot once the account is resumed.'],
    ['a failed sync', { synced: false, lastSyncError: 'no answer' }, 'meshi registers the key at Hetzner Robot once a sync goes through.'],
    ['refused credentials', { ready: false, synced: false, message: '401' }, 'meshi registers the key at Hetzner Robot once a sync goes through.'],
  ])('says when it is registered while no sync has looked: %s', async (_, account, text) => {
    await openAccounts({ state: withKey({ at: null, account }) });
    const block = atISP(card('robot-main'));
    expect(block.textContent).toBe(text);
  });

  it('shows nothing without a public key', async () => {
    const state = withKey();
    accountIn(state, 'robot-main').ssh = null;
    await openAccounts({ state });
    expect(within(card('robot-main')).getByRole('group', { name: 'SSH key' })).toHaveTextContent('reading the key…');
    expect(within(card('robot-main')).queryByTestId('ssh-key-at-isp')).not.toBeInTheDocument();
  });

  const otherLogin = (user: string, port: number) =>
    `Hetzner Robot puts it on root, port 22. This account logs in as ${user}, port ${port}: set the login of such a server on its host's page.`;
  const off = { enabled: false, enabledSince: null, notAcquired: 0 };
  it.each<[string, Parameters<typeof withKey>[0], string]>([
    ['paused, before all else', { user: 'admin', account: { paused: true, acquisition: off } }, 'Choose it when you order a server.'],
    ['another user, before the acquisition', { user: 'admin', account: { acquisition: off } }, otherLogin('admin', 22)],
    ['another port', { port: 2222 }, otherLogin('root', 2222)],
  ])('says what a server ordered with it becomes: %s', async (_, opts, sentence) => {
    await openAccounts({ state: withKey(opts) });
    const block = atISP(card('robot-main'));
    expect(block.textContent).toBe(`At Hetzner Robot as ${NAME} ${sentence}`);
    expect(within(block).queryByRole('button', { name: 'Edit account' })).not.toBeInTheDocument();
  });

  it('leads to the settings of an account whose acquisition is off, but not from the dialog itself, nor for a viewer', async () => {
    const sentence =
      'Choose it when you order a server, and meshi can log in to it. Acquisition is off for this account: a new server is Available without a check.';
    // An account that does not say has it off.
    const state = withKey({ account: { acquisition: null } });
    const { user, unmount } = await openAccounts({ state });
    expect(atISP(card('robot-main'))).toHaveTextContent(sentence);
    await user.click(within(atISP(card('robot-main'))).getByRole('button', { name: 'Edit account' }));
    const dialog = screen.getByRole('dialog', { name: 'Edit robot-main' });
    expect(atISP(dialog)).toHaveTextContent(sentence);
    expect(within(dialog).queryByRole('button', { name: 'Edit account' })).not.toBeInTheDocument();
    unmount();

    await openAccounts({ state, token: VIEWER_TOKEN });
    expect(atISP(card('robot-main'))).toHaveTextContent(sentence);
    expect(within(card('robot-main')).queryByRole('button', { name: 'Edit account' })).not.toBeInTheDocument();
  });
});

describe('the button that has meshi keep the key at the ISP', () => {
  it('sends the setting with the others as they are, and the name appears after the sync', async () => {
    const state = withKey({ at: null, registerKey: false, user: 'admin', port: 2222, auto: true, passwordSet: true, passwordToNewHostKey: true });
    const { user, queryClient } = await openAccounts({ state });
    const block = atISP(card('robot-main'));
    expect(block).toHaveTextContent('meshi does not register the key at Hetzner Robot by itself.');
    await user.click(within(block).getByRole('button', { name: 'Register it at Hetzner Robot' }));
    // No question: one request.
    expect(await screen.findByText('Registration turned on')).toBeInTheDocument();
    expect(mutations(state)).toEqual([
      {
        method: 'PATCH',
        path: '/api/v1/accounts/default/robot-main',
        body: { inspection: { user: 'admin', port: 2222, auto: true, passwordToNewHostKey: true, registerKey: true } },
      },
    ]);
    await waitFor(() => expect(atISP(card('robot-main'))).toHaveTextContent('Registering the key at Hetzner Robot…'));
    expect(accountIn(state, 'robot-main').inspection).toMatchObject({ sshKeySecret: 'robot-main-ssh', passwordSet: true });

    syncKeyAtISP(state, 'default', 'robot-main');
    await queryClient.invalidateQueries({ queryKey: qk.accountsAll });
    await waitFor(() => expect(atISP(card('robot-main'))).toHaveTextContent(`At Hetzner Robot as ${NAME}`));
  });

  it('is Keep it there for a key that a rescue boot registered, with the day', async () => {
    const state = withKey({ at: null, registerKey: false, keys: [fakeKeyAtISP('second', 'default', 'robot-main'), fakeKeyAtISP('first', 'default', 'robot-main')] });
    const { user } = await openAccounts({ state });
    const block = atISP(card('robot-main'));
    expect(within(block).getByText(/^Registered/)).toHaveTextContent(`Registered at Hetzner Robot as ${NAME} on Dec 1, 2026.`);
    await user.click(within(block).getByRole('button', { name: 'Keep it there' }));
    await waitFor(() => expect(accountIn(state, 'robot-main').inspection?.registerKey).toBe(true));
  });

  it('says only that the setting is on where nothing is registered yet: a paused account', async () => {
    const { user } = await openAccounts({ state: withKey({ at: null, registerKey: false, account: { paused: true } }) });
    await user.click(within(atISP(card('robot-main'))).getByRole('button', { name: 'Register it at Hetzner Robot' }));
    const title = await screen.findByText('Registration turned on');
    expect(title.parentElement?.textContent).toBe('Registration turned onrobot-main');
    await waitFor(() =>
      expect(atISP(card('robot-main')).textContent).toBe('meshi registers the key at Hetzner Robot once the account is resumed.'),
    );
  });

  it('is not there for a viewer, who reads the rest', async () => {
    const { unmount } = await openAccounts({ state: withKey({ at: null, registerKey: false }), token: VIEWER_TOKEN });
    expect(atISP(card('robot-main')).textContent).toBe('meshi does not register the key at Hetzner Robot by itself.');
    unmount();
    const keys = [fakeKeyAtISP('first', 'default', 'robot-main', 'meshi-default-robot-main')];
    await openAccounts({ state: withKey({ at: null, registerKey: false, keys }), token: VIEWER_TOKEN });
    expect(atISP(card('robot-main')).textContent).toBe(`Registered at Hetzner Robot as meshi-default-robot-main (MD5 ${MD5}) on Dec 1, 2026.`);
  });

  const message = 'the MeshiAccount CRD in the cluster is older than meshi and does not know spec.inspection.registerKey';
  const refused = [http.patch('*/api/v1/accounts/:ns/:name', () => HttpResponse.json({ error: { code: 'internal', message } }, { status: 500 }))];

  it('says why it was refused: a message on the page, and in the dialog under the button', async () => {
    const { user } = await openAccounts({ state: withKey({ at: null, registerKey: false }), overrides: refused });
    await user.click(within(card('robot-main')).getByRole('button', { name: 'Register it at Hetzner Robot' }));
    expect(await screen.findByText('Could not change the account')).toBeInTheDocument();
    expect(screen.getByText(message)).toBeInTheDocument();
    expect(within(atISP(card('robot-main'))).queryByRole('alert')).not.toBeInTheDocument();

    const dialog = await edit(user, 'robot-main');
    await user.click(within(dialog).getByRole('button', { name: 'Register it at Hetzner Robot' }));
    expect(await within(atISP(dialog)).findByRole('alert')).toHaveTextContent(message);
  });

  it('in the dialog: a change saved after it does not turn the registration off again', async () => {
    const state = withKey({ at: null, registerKey: false });
    const { user } = await openAccounts({ state });
    const dialog = await edit(user, 'robot-main');
    await user.click(within(dialog).getByRole('radio', { name: 'Change' }));
    expect(box(dialog)).not.toBeChecked();
    await user.click(within(dialog).getByRole('button', { name: 'Register it at Hetzner Robot' }));
    await waitFor(() => expect(box(dialog)).toBeChecked());
    await user.click(within(dialog).getByRole('checkbox', { name: /Inspect automatically/ }));
    await user.click(within(dialog).getByRole('button', { name: 'Save' }));
    await screen.findByText('Account saved');
    expect(mutations(state)[1]?.body).toEqual({ inspection: { user: 'root', port: 22, auto: true, registerKey: true } });
  });
});

describe('the box in the dialogs', () => {
  it('is ticked for a new account, for every key, and gone without one', async () => {
    const state = createMockState();
    const { user } = await openAccounts({ state });
    const dialog = await startAdd(user, 'Hetzner Robot', 'robot-new');
    // The credentials offer an existing Secret too.
    const choices = within(within(dialog).getByRole('group', { name: 'SSH key' }));
    for (const choice of ['meshi makes a key', 'Paste a private key', 'Use an existing Secret']) {
      await user.click(choices.getByRole('radio', { name: choice }));
      expect(box(dialog)).toBeChecked();
    }
    expect(box(dialog)).toHaveAccessibleDescription(
      'You can then choose it when you order a server. meshi puts it back when it is missing there.',
    );
    await user.click(within(dialog).getByRole('radio', { name: 'No key (password only)' }));
    expect(box(dialog)).not.toBeInTheDocument();
    await user.type(within(dialog).getByLabelText(/^SSH password/), 'pw-example-6');
    await user.click(within(dialog).getByRole('button', { name: 'Add account' }));
    await screen.findByText('Account added');
    expect(mutations(state)[0]?.body).toMatchObject({ inspection: { sshPrivateKey: null } });
    expect(mutations(state)[0]?.body).not.toHaveProperty('inspection.registerKey');
    expect(accountIn(state, 'robot-new').inspection?.registerKey).toBe(false);
  });

  it('names the ISP and the token it needs, and is sent off when somebody unticks it', async () => {
    const state = createMockState();
    const { user } = await openAccounts({ state });
    const dialog = await startAdd(user, 'Hetzner Cloud', 'cloud-new');
    const cloud = box(dialog, 'Hetzner Cloud')!;
    expect(cloud).toBeChecked();
    expect(cloud).toHaveAccessibleDescription(/when it is missing there\. Needs a Read & Write token\.$/);
    await user.click(cloud);
    await user.click(within(dialog).getByRole('button', { name: 'Add account' }));
    await screen.findByText('Account added');
    expect(mutations(state)[0]?.body).toMatchObject({ inspection: { user: 'root', port: 22, auto: false, registerKey: false } });
    await waitFor(() => expect(atISP(card('cloud-new'))).toHaveTextContent('meshi does not register the key at Hetzner Cloud by itself.'));
  });

  it('shows the new account registering its key', async () => {
    const state = createMockState();
    const { user } = await openAccounts({ state });
    const dialog = await startAdd(user, 'Hetzner Robot', 'robot-new');
    await user.click(within(dialog).getByRole('button', { name: 'Add account' }));
    await screen.findByText('Account added');
    expect(mutations(state)[0]?.body).toMatchObject({ inspection: { registerKey: true } });
    await waitFor(() => expect(atISP(card('robot-new'))).toHaveTextContent('Registering the key at Hetzner Robot…'));
  });

  it.each([true, false])('shows what is saved for an account with a key: %s', async (registerKey) => {
    const state = withKey({ registerKey, at: null });
    const { user } = await openAccounts({ state });
    const dialog = await edit(user, 'robot-main');
    await user.click(within(dialog).getByRole('radio', { name: 'Change' }));
    if (registerKey) expect(box(dialog)).toBeChecked();
    else expect(box(dialog)).not.toBeChecked();
    await user.click(box(dialog)!);
    await user.click(within(dialog).getByRole('button', { name: 'Save' }));
    await screen.findByText('Account saved');
    expect(mutations(state)[0]?.body).toEqual({ inspection: { user: 'root', port: 22, auto: false, registerKey: !registerKey } });
  });

  it('is ticked for the first key of an account: new settings, or a password only', async () => {
    const state = withKey({ sshKeySecret: '', passwordSet: true, registerKey: false });
    accountIn(state, 'robot-main').ssh = null;
    const { user } = await openAccounts({ state });
    let dialog = await edit(user, 'cloud-main');
    await user.click(within(dialog).getByRole('radio', { name: 'Set up' }));
    expect(box(dialog, 'Hetzner Cloud')).toBeChecked();
    await user.click(within(dialog).getByRole('button', { name: 'Cancel' }));

    dialog = await edit(user, 'robot-main');
    await user.click(within(dialog).getByRole('radio', { name: 'Change' }));
    // No key is chosen yet, and none is sent.
    expect(box(dialog)).not.toBeInTheDocument();
    await user.click(within(dialog).getByRole('radio', { name: 'Use an existing Secret' }));
    expect(box(dialog)).toBeChecked();
    await user.type(within(dialog).getByLabelText(/Secret with the key/), 'ops-key');
    await user.click(within(dialog).getByRole('button', { name: 'Save' }));
    await screen.findByText('Account saved');
    expect(mutations(state)[0]?.body).toEqual({
      inspection: { user: 'root', port: 22, auto: false, existingSecret: 'ops-key', registerKey: true },
    });
  });

  it('follows the account when meshi makes its first key while the dialog is open', async () => {
    const state = withKey({ sshKeySecret: '', passwordSet: true, registerKey: false });
    accountIn(state, 'robot-main').ssh = null;
    const { user } = await openAccounts({ state });
    const dialog = await edit(user, 'robot-main');
    await user.click(within(dialog).getByRole('radio', { name: 'Change' }));
    await user.click(within(dialog).getByRole('button', { name: 'Let meshi make a key…' }));
    await user.click(within(screen.getByRole('dialog', { name: 'Let meshi make a key for robot-main?' })).getByRole('button', { name: 'Make a key' }));
    // Nobody agreed to the registration: the button is there, the box is off.
    expect(await within(dialog).findByRole('button', { name: 'Register it at Hetzner Robot' })).toBeInTheDocument();
    expect(box(dialog)).not.toBeChecked();
  });
});

describe('the questions', () => {
  const STAYS =
    'Remove it there once nothing uses it. A server that was ordered with it and is not there yet will not let meshi in: wait for it first, or acquire it through the rescue system later.';

  async function ask(state: MockState, button: 'New key…' | 'Let meshi make a key…') {
    const { user } = await openAccounts({ state });
    await user.click(within(card('robot-main')).getByRole('button', { name: button }));
    return { user, dialog: screen.getByRole('dialog', { name: /key for robot-main\?$/ }) };
  }

  it('"New key…" names the old key at the ISP as the last sync found it', async () => {
    const state = withKey({ keys: [fakeKeyAtISP('first', 'default', 'robot-main')] });
    const { user, dialog } = await ask(state, 'New key…');
    expect(within(dialog).getByTestId('old-key-stays')).toHaveTextContent(`The old key stays at Hetzner Robot as ${NAME}. ${STAYS}`);
    await user.click(within(dialog).getByRole('button', { name: 'Make a new key' }));
    await screen.findByText('New SSH key made');
    await waitFor(() => expect(atISP(card('robot-main'))).toHaveTextContent('Registering the key at Hetzner Robot…'));
    syncKeyAtISP(state, 'default', 'robot-main');
    expect(accountIn(state, 'robot-main').keysAtISP.map((k) => k.name)).toEqual([NAME, 'meshi-default-robot-main-58f00dcf']);
  });

  it('"New key…" names an old key that a rescue boot registered, with its fingerprint where the name has no digits', async () => {
    const keys = [fakeKeyAtISP('first', 'default', 'robot-main', 'meshi-default-robot-main')];
    const { dialog } = await ask(withKey({ at: null, registerKey: false, keys }), 'New key…');
    expect(within(dialog).getByTestId('old-key-stays')).toHaveTextContent(
      `The old key stays at Hetzner Robot as meshi-default-robot-main (MD5 ${MD5}). ${STAYS}`,
    );
  });

  it.each<[string, SSHKeyAtISP | null]>([
    ['not looked yet', null],
    ['refused', { name: '', message: 'the ISP did not take the key: 400' }],
  ])('"New key…" says nothing of an old key that is not known to be there: %s', async (_, at) => {
    const { dialog } = await ask(withKey({ at, keys: [fakeKeyAtISP('second', 'default', 'robot-main')] }), 'New key…');
    expect(within(dialog).queryByTestId('old-key-stays')).not.toBeInTheDocument();
    expect(dialog).toHaveTextContent('Servers that hold the old public key no longer let meshi in by key');
  });

  it('"Let meshi make a key…" says it of the key in a Secret of your own, not of an account with a password only', async () => {
    const own = await ask(withKey({ sshKeySecret: 'ops-key' }), 'Let meshi make a key…');
    expect(within(own.dialog).getByTestId('old-key-stays')).toHaveTextContent(NAME);
    await own.user.click(within(own.dialog).getByRole('button', { name: 'Cancel' }));
  });

  it('"Let meshi make a key…" has nothing to add for an account with a password only', async () => {
    const state = withKey({ sshKeySecret: '', passwordSet: true, registerKey: false, keys: [fakeKeyAtISP('first', 'default', 'robot-main')] });
    accountIn(state, 'robot-main').ssh = null;
    const { dialog } = await ask(state, 'Let meshi make a key…');
    expect(within(dialog).queryByTestId('old-key-stays')).not.toBeInTheDocument();
  });

  it('deleting names the keys that meshi registered and that stay, and is silent without any', async () => {
    const keys = [fakeKeyAtISP('second', 'default', 'robot-main', 'meshi-default-robot-main'), fakeKeyAtISP('first', 'default', 'robot-main')];
    const { user } = await openAccounts({ state: withKey({ keys }) });
    await user.click(within(card('robot-main')).getByRole('button', { name: 'Delete' }));
    const dialog = screen.getByRole('dialog', { name: 'Delete account robot-main?' });
    expect(within(dialog).getByTestId('keys-stay')).toHaveTextContent(
      `Keys that meshi registered at Hetzner Robot stay there: meshi-default-robot-main (MD5 ${FAKE_KEYS.second.md5}), ${NAME}. Remove them there when you no longer need them.`,
    );
    await user.click(within(dialog).getByRole('button', { name: 'Cancel' }));
    await user.click(within(card('cloud-main')).getByRole('button', { name: 'Delete' }));
    expect(within(screen.getByRole('dialog', { name: 'Delete account cloud-main?' })).queryByTestId('keys-stay')).not.toBeInTheDocument();
  });
});
