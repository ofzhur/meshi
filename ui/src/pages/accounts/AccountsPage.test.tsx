// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { act, screen, waitFor, within } from '@testing-library/react';
import type { UserEvent } from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';
import { describe, expect, it } from 'vitest';
import { qk } from '../../api/keys';
import { FIRST_HOST_KEY_LABEL, PASSWORD_TO_NEW_HOST_KEY_LABEL } from '../../lib/rescue';
import { FAKE_KEYS, fakeSSH, ONE_STEP, rescue } from '../../test/fixtures';
import { createMockState, mutations, oneNamespaceState, VIEWER_TOKEN, type MockState } from '../../test/mockApi';
import { TOTP_CODE } from '../../test/mockAuth';
import { renderApp } from '../../test/render';
import { server } from '../../test/server';

const EXAMPLE_KEY = '-----BEGIN OPENSSH PRIVATE KEY-----\nexample-not-a-real-key\n-----END OPENSSH PRIVATE KEY-----';

async function openAccounts(opts: Parameters<typeof renderApp>[0] = {}) {
  const r = renderApp({ path: '/accounts', ...opts });
  await screen.findByRole('heading', { level: 1, name: 'Accounts' });
  await waitFor(() => expect(screen.getAllByTestId('account-card').length).toBeGreaterThan(0));
  return r;
}

function card(name: string): HTMLElement {
  return screen.getByRole('region', { name: `Account ${name}` });
}

/** The buttons that change something: all but the copy buttons. */
function controls(el: HTMLElement): HTMLElement[] {
  return within(el)
    .queryAllByRole('button')
    .filter((b) => !b.getAttribute('aria-label')?.startsWith('Copy '));
}

async function startAdd(user: UserEvent, typeLabel: RegExp) {
  await user.click(screen.getByRole('button', { name: 'Add account' }));
  const dialog = await screen.findByRole('dialog', { name: 'Add an ISP account' });
  await user.click(await within(dialog).findByRole('radio', { name: typeLabel }));
  await user.click(within(dialog).getByRole('button', { name: 'Next' }));
  return screen.getByRole('dialog');
}

describe('accounts page', () => {
  it('shows each account with its state, hosts, sync and settings', async () => {
    await openAccounts();
    expect(screen.getAllByTestId('account-card')).toHaveLength(3);
    const robot = card('robot-main');
    expect(within(robot).getByTestId('account-state')).toHaveTextContent('Synced');
    expect(within(robot).getByText(/^Hetzner Robot/)).toBeInTheDocument();
    expect(within(robot).getByTestId('provider-mark')).toHaveTextContent('H');
    expect(within(robot).getByRole('link', { name: '2 hosts of robot-main' })).toHaveAttribute(
      'href',
      '/?namespace=default&account=robot-main',
    );
    expect(within(robot).getByText('15m')).toBeInTheDocument();
    expect(within(robot).getByText(/root, port 22/)).toBeInTheDocument();
    expect(within(robot).getByText('robot-main-credentials')).toBeInTheDocument();

    const lab = card('robot-lab');
    expect(within(lab).getByTestId('account-state')).toHaveTextContent('Sync failing');
    expect(within(lab).getByRole('alert')).toHaveTextContent('listing servers: 401 Unauthorized');

    expect(within(card('cloud-main')).getByText('env=prod')).toBeInTheDocument();
  });

  it('offers each provider type by its ISP and product, with the mark', async () => {
    const { user } = await openAccounts();
    await user.click(screen.getByRole('button', { name: 'Add account' }));
    const dialog = await screen.findByRole('dialog', { name: 'Add an ISP account' });
    const types = await within(dialog).findAllByRole('radio');
    expect(types.map((r) => (r as HTMLInputElement).value)).toEqual(['hetzner-robot', 'hetzner-cloud']);
    for (const name of ['Hetzner Robot', 'Hetzner Cloud']) {
      const option = within(dialog).getByText(name).closest('label') as HTMLElement;
      expect(within(option).getByTestId('provider-mark')).toHaveTextContent('H');
    }
  });

  it('adds a Hetzner Cloud account with a token', async () => {
    const state = createMockState();
    const { user, queryClient } = await openAccounts({ state });
    // A host's detail says whether its account exists: it is read again.
    const detail = qk.host('default', 'robot-main-2345601');
    queryClient.setQueryData(detail, state.hosts.find((h) => h.name === 'robot-main-2345601'));
    const dialog = await startAdd(user, /Hetzner Cloud/);
    expect(within(dialog).getByRole('heading', { name: 'Add a Hetzner Cloud account' })).toBeInTheDocument();
    const token = within(dialog).getByLabelText(/API token/);
    expect(token).toHaveAttribute('type', 'password');
    expect(within(dialog).queryByLabelText(/Web service login/)).not.toBeInTheDocument();

    await user.type(within(dialog).getByLabelText(/^Name\*?$/), 'cloud-new');
    await user.type(token, 'example-cloud-token');
    await user.click(within(dialog).getByRole('button', { name: 'Add label' }));
    await user.type(within(dialog).getByRole('textbox', { name: 'Host label 1 key' }), 'env');
    await user.type(within(dialog).getByRole('textbox', { name: 'Host label 1 value' }), 'staging');
    await user.click(within(dialog).getByRole('button', { name: 'Add account' }));

    expect(await screen.findByText('Account added')).toBeInTheDocument();
    expect(mutations(state)).toEqual([
      {
        method: 'POST',
        path: '/api/v1/accounts',
        body: {
          namespace: 'default',
          name: 'cloud-new',
          type: 'hetzner-cloud',
          hostLabels: { env: 'staging' },
          credentials: { token: 'example-cloud-token' },
          // SSH on, with a key meshi makes and keeps at the ISP: no key in the request.
          inspection: { user: 'root', port: 22, auto: false, registerKey: true },
          // As the form shows it, so that nobody asks later what Available is to mean.
          acquisition: { enabled: true, rescue: { required: true, newServers: true, trustFirstHostKey: true } },
        },
      },
    ]);
    await waitFor(() => expect(screen.getByRole('region', { name: 'Account cloud-new' })).toBeInTheDocument());
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    expect(queryClient.getQueryState(detail)?.isInvalidated).toBe(true);
  });

  it("renders the chosen type's fields: login and password for Robot", async () => {
    const { user } = await openAccounts();
    const dialog = await startAdd(user, /Hetzner Robot/);
    expect(within(dialog).getByLabelText(/Web service login/)).not.toHaveAttribute('type', 'password');
    expect(within(dialog).getByLabelText(/Web service password/)).toHaveAttribute('type', 'password');
    expect(within(dialog).getByText('The Robot web service user, not the account login')).toBeInTheDocument();
    // Back to the types and on to Cloud: the fields follow.
    await user.click(within(dialog).getByRole('button', { name: 'Back' }));
    await user.click(within(screen.getByRole('dialog')).getByRole('radio', { name: /Hetzner Cloud/ }));
    await user.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Next' }));
    expect(within(screen.getByRole('dialog')).getByLabelText(/API token/)).toBeInTheDocument();
    expect(within(screen.getByRole('dialog')).queryByLabelText(/Web service login/)).not.toBeInTheDocument();
  });

  it('checks the form before sending it', async () => {
    const state = createMockState();
    const { user } = await openAccounts({ state });
    const dialog = await startAdd(user, /Hetzner Robot/);
    await user.type(within(dialog).getByLabelText(/^Name\*?$/), 'Robot Main');
    await user.type(within(dialog).getByLabelText(/Sync interval/), '10s');
    await user.click(within(dialog).getByRole('button', { name: 'Add account' }));
    expect(within(dialog).getByLabelText(/^Name\*?$/)).toHaveAttribute('aria-invalid', 'true');
    expect(within(dialog).getByText(/lower-case letters/)).toBeInTheDocument();
    expect(within(dialog).getByLabelText(/Web service login/)).toHaveAccessibleDescription('is required');
    expect(within(dialog).getByText('must be at least 1m')).toBeInTheDocument();
    expect(mutations(state)).toHaveLength(0);
  });

  it("puts the API's 422 problems on their fields", async () => {
    const state = createMockState();
    const { user } = await openAccounts({ state });
    const dialog = await startAdd(user, /Hetzner Cloud/);
    await user.type(within(dialog).getByLabelText(/^Name\*?$/), 'cloud-bad');
    await user.type(within(dialog).getByLabelText(/API token/), 'bad-token');
    await user.click(within(dialog).getByRole('button', { name: 'Add account' }));
    const token = await within(dialog).findByLabelText(/API token/);
    await waitFor(() => expect(token).toHaveAttribute('aria-invalid', 'true'));
    expect(token).toHaveAccessibleDescription('is not a token the provider accepts');
    expect(within(dialog).getByText('is not a token the provider accepts')).toHaveAttribute('role', 'alert');
    expect(screen.getByRole('dialog')).toBeInTheDocument();
  });

  it('shows problems of fields the form does not have at the top', async () => {
    const { user } = await openAccounts({
      overrides: [
        http.post('*/api/v1/accounts', () =>
          HttpResponse.json(
            { error: { code: 'invalid', message: 'name: must be at most 40 characters; spec.something: is odd' } },
            { status: 422 },
          ),
        ),
      ],
    });
    const dialog = await startAdd(user, /Hetzner Cloud/);
    await user.type(within(dialog).getByLabelText(/^Name\*?$/), 'cloud-x');
    await user.type(within(dialog).getByLabelText(/API token/), 'example-token');
    await user.click(within(dialog).getByRole('button', { name: 'Add account' }));
    await waitFor(() => expect(within(dialog).getByLabelText(/^Name\*?$/)).toHaveAccessibleDescription('must be at most 40 characters'));
    expect(within(dialog).getByText('spec.something: is odd')).toBeInTheDocument();
  });

  it('adds an account on an existing Secret with SSH inspection', async () => {
    const state = createMockState();
    const { user } = await openAccounts({ state });
    const dialog = await startAdd(user, /Hetzner Robot/);
    await user.type(within(dialog).getByLabelText(/^Name\*?$/), 'robot-two');
    const credentials = within(dialog).getByRole('region', { name: 'Credentials' });
    await user.click(within(credentials).getByRole('radio', { name: 'Use an existing Secret' }));
    await user.type(within(dialog).getByLabelText(/Secret name/), 'robot-two-secret');
    // SSH is on: a key pasted in place of one meshi makes.
    expect(within(dialog).getByRole('checkbox', { name: /Inspect hardware over SSH/ })).toBeChecked();
    await user.click(within(dialog).getByRole('radio', { name: 'Paste a private key' }));
    await user.type(within(dialog).getByLabelText(/SSH private key/), EXAMPLE_KEY);
    await user.clear(within(dialog).getByLabelText('Port'));
    await user.type(within(dialog).getByLabelText('Port'), '2222');
    await user.click(within(dialog).getByRole('checkbox', { name: /Inspect automatically/ }));
    await user.click(within(dialog).getByRole('button', { name: 'Add account' }));
    await screen.findByText('Account added');
    expect(mutations(state)[0]?.body).toEqual({
      namespace: 'default',
      name: 'robot-two',
      type: 'hetzner-robot',
      existingSecret: 'robot-two-secret',
      inspection: { user: 'root', port: 2222, auto: true, sshPrivateKey: `${EXAMPLE_KEY}\n`, registerKey: true },
      acquisition: { enabled: true, rescue: { required: true, newServers: true } },
    });
  });

  it('adds an account that logs in with a password only, sent to new host keys after a warning', async () => {
    const state = createMockState();
    const { user } = await openAccounts({ state });
    const dialog = await startAdd(user, /Hetzner Cloud/);
    await user.type(within(dialog).getByLabelText(/^Name\*?$/), 'cloud-pw');
    await user.type(within(dialog).getByLabelText(/API token/), 'example-token');
    await user.click(within(dialog).getByRole('radio', { name: 'No key (password only)' }));
    // Neither a key nor a password: the form says so before sending.
    await user.click(within(dialog).getByRole('button', { name: 'Add account' }));
    expect(await within(dialog).findByText(/give a key, a password or both/)).toBeInTheDocument();
    expect(mutations(state)).toEqual([]);

    const password = within(dialog).getByLabelText(/^SSH password/);
    expect(password).toHaveAttribute('type', 'password');
    expect(password).toHaveAttribute('autocomplete', 'new-password');
    // The opt-in shows once there is a password, off, with its warning.
    expect(within(dialog).queryByRole('checkbox', { name: /Send the password to a new host key/ })).not.toBeInTheDocument();
    await user.type(password, ' pw example 1 ');
    const optIn = within(dialog).getByRole('checkbox', { name: /Send the password to a new host key/ });
    expect(optIn).not.toBeChecked();
    // The warning is its description, not part of its name.
    expect(optIn).toHaveAccessibleName('Send the password to a new host key');
    expect(optIn).toHaveAccessibleDescription(/someone between meshi and the server at that first connection gets the password/);
    await user.click(optIn);
    await user.click(within(dialog).getByRole('button', { name: 'Add account' }));
    await screen.findByText('Account added');
    expect(mutations(state)[0]?.body).toEqual({
      namespace: 'default',
      name: 'cloud-pw',
      type: 'hetzner-cloud',
      credentials: { token: 'example-token' },
      // as typed, spaces included; null: no key of meshi's either
      inspection: { user: 'root', port: 22, auto: false, sshPrivateKey: null, password: ' pw example 1 ', passwordToNewHostKey: true },
      acquisition: { enabled: true },
    });
    const acct = state.accounts.find((a) => a.name === 'cloud-pw');
    expect(acct?.inspection).toEqual({ sshKeySecret: '', passwordSet: true, passwordToNewHostKey: true, user: 'root', port: 22, auto: false, registerKey: false });
    expect(JSON.stringify(state.accounts)).not.toContain('pw example 1');
    await waitFor(() => expect(within(card('cloud-pw')).getByText(/root, port 22, password/)).toBeInTheDocument());
  });

  it('adds an account with a key and a password, the opt-in left off', async () => {
    const state = createMockState();
    const { user } = await openAccounts({ state });
    const dialog = await startAdd(user, /Hetzner Cloud/);
    await user.type(within(dialog).getByLabelText(/^Name\*?$/), 'cloud-both');
    await user.type(within(dialog).getByLabelText(/API token/), 'example-token');
    await user.click(within(dialog).getByRole('radio', { name: 'Paste a private key' }));
    await user.type(within(dialog).getByLabelText(/SSH private key/), EXAMPLE_KEY);
    await user.type(within(dialog).getByLabelText(/^SSH password/), 'pw-example-2');
    await user.click(within(dialog).getByRole('button', { name: 'Add account' }));
    await screen.findByText('Account added');
    expect(mutations(state)[0]?.body).toMatchObject({
      inspection: { user: 'root', port: 22, auto: false, sshPrivateKey: `${EXAMPLE_KEY}\n`, password: 'pw-example-2' },
    });
    expect(mutations(state)[0]?.body).not.toHaveProperty('inspection.passwordToNewHostKey');
    await waitFor(() => expect(within(card('cloud-both')).getByText(/root, port 22, key and password/)).toBeInTheDocument());
  });

  it('sets a password next to the key, write-only: "set" once saved, never shown', async () => {
    const state = createMockState();
    const { user } = await openAccounts({ state });
    await user.click(within(card('robot-main')).getByRole('button', { name: 'Edit' }));
    let dialog = screen.getByRole('dialog', { name: 'Edit robot-main' });
    expect(within(dialog).getByTestId('inspection-now')).toHaveTextContent('Now: root@:22 with the key in robot-main-ssh.');
    await user.click(within(dialog).getByRole('radio', { name: 'Change' }));
    expect(within(dialog).queryByTestId('password-set')).not.toBeInTheDocument();
    await user.type(within(dialog).getByLabelText(/^SSH password/), 'pw-example-3');
    await user.click(within(dialog).getByRole('button', { name: 'Save' }));
    await screen.findByText('Account saved');
    // The key is kept: left out of the request.
    expect(mutations(state)[0]?.body).toEqual({ inspection: { user: 'root', port: 22, auto: false, password: 'pw-example-3', registerKey: true } });
    expect(JSON.stringify(state.accounts)).not.toContain('pw-example-3');

    // Opened again: "set", the field empty, the password kept unless asked.
    await user.click(within(card('robot-main')).getByRole('button', { name: 'Edit' }));
    dialog = screen.getByRole('dialog', { name: 'Edit robot-main' });
    expect(within(dialog).getByTestId('inspection-now')).toHaveTextContent('with the key in robot-main-ssh and a password');
    await user.click(within(dialog).getByRole('radio', { name: 'Change' }));
    expect(within(dialog).getByTestId('password-set')).toHaveTextContent('set');
    expect(within(dialog).getByRole('radio', { name: 'Keep the password' })).toBeChecked();
    expect(within(dialog).queryByLabelText(/SSH password/)).not.toBeInTheDocument();
    expect(dialog).not.toHaveTextContent('pw-example-3');
    await user.click(within(dialog).getByRole('checkbox', { name: /Inspect automatically/ }));
    await user.click(within(dialog).getByRole('button', { name: 'Save' }));
    await screen.findAllByText('Account saved');
    expect(mutations(state)[1]?.body).toEqual({ inspection: { user: 'root', port: 22, auto: true, registerKey: true } });
    expect(state.accounts.find((a) => a.name === 'robot-main')?.inspection?.passwordSet).toBe(true);
  });

  it('replaces and removes a saved password, and keeps a key or a password', async () => {
    const state = createMockState();
    const robot = state.accounts.find((a) => a.name === 'robot-main')!;
    robot.inspection = { ...robot.inspection!, passwordSet: true, passwordToNewHostKey: true };
    const { user } = await openAccounts({ state });
    const edit = async () => {
      await user.click(within(card('robot-main')).getByRole('button', { name: 'Edit' }));
      const dialog = screen.getByRole('dialog', { name: 'Edit robot-main' });
      await user.click(within(dialog).getByRole('radio', { name: 'Change' }));
      return dialog;
    };

    // Replace: a new password is required, and the opt-in stays as saved.
    let dialog = await edit();
    expect(within(dialog).getByRole('checkbox', { name: /Send the password to a new host key/ })).toBeChecked();
    await user.click(within(dialog).getByRole('radio', { name: 'Replace it' }));
    await user.click(within(dialog).getByRole('button', { name: 'Save' }));
    await waitFor(() => expect(within(dialog).getByLabelText(/New SSH password/)).toHaveAccessibleDescription('enter the new password'));
    await user.type(within(dialog).getByLabelText(/New SSH password/), 'pw-example-4');
    await user.click(within(dialog).getByRole('button', { name: 'Save' }));
    await screen.findByText('Account saved');
    expect(mutations(state)[0]?.body).toEqual({
      inspection: { user: 'root', port: 22, auto: false, password: 'pw-example-4', passwordToNewHostKey: true, registerKey: true },
    });

    // Without a key, the password cannot go.
    dialog = await edit();
    await user.click(within(dialog).getByRole('radio', { name: 'No key (password only)' }));
    await user.click(within(dialog).getByRole('radio', { name: 'Remove it' }));
    expect(within(dialog).queryByRole('checkbox', { name: /Send the password to a new host key/ })).not.toBeInTheDocument();
    await user.click(within(dialog).getByRole('button', { name: 'Save' }));
    expect(await within(dialog).findByText(/give a key, a password or both/)).toBeInTheDocument();
    expect(mutations(state)).toHaveLength(1);

    // With the key kept, it can: null removes it.
    await user.click(within(dialog).getByRole('radio', { name: 'Keep the current key' }));
    await user.click(within(dialog).getByRole('button', { name: 'Save' }));
    await waitFor(() => expect(mutations(state)).toHaveLength(2));
    expect(mutations(state)[1]?.body).toEqual({ inspection: { user: 'root', port: 22, auto: false, password: null, registerKey: true } });
    await waitFor(() => expect(state.accounts.find((a) => a.name === 'robot-main')?.inspection?.passwordSet).toBe(false));
  });

  it('removes the key of an account that keeps its password', async () => {
    const state = createMockState();
    const robot = state.accounts.find((a) => a.name === 'robot-main')!;
    robot.inspection = { ...robot.inspection!, passwordSet: true };
    const { user } = await openAccounts({ state });
    await user.click(within(card('robot-main')).getByRole('button', { name: 'Edit' }));
    const dialog = screen.getByRole('dialog', { name: 'Edit robot-main' });
    await user.click(within(dialog).getByRole('radio', { name: 'Change' }));
    await user.click(within(dialog).getByRole('radio', { name: 'No key (password only)' }));
    await user.click(within(dialog).getByRole('button', { name: 'Save' }));
    await screen.findByText('Account saved');
    expect(mutations(state)[0]?.body).toEqual({ inspection: { user: 'root', port: 22, auto: false, sshPrivateKey: null } });
    await waitFor(() => expect(within(card('robot-main')).getByText(/root, port 22, password/)).toBeInTheDocument());
  });

  it('adds an account with SSH on and a key meshi makes, and shows its public half on the card', async () => {
    const state = createMockState();
    const { user } = await openAccounts({ state });
    const dialog = await startAdd(user, /Hetzner Cloud/);
    expect(within(dialog).getByRole('checkbox', { name: /Inspect hardware over SSH/ })).toBeChecked();
    expect(within(dialog).getByRole('checkbox', { name: /Inspect automatically/ })).not.toBeChecked();
    const keyChoices = within(dialog).getByRole('group', { name: 'SSH key' });
    expect(within(keyChoices).getAllByRole('radio').map((r) => r.parentElement?.textContent)).toEqual([
      'meshi makes a key',
      'Paste a private key',
      'Use an existing Secret',
      'No key (password only)',
    ]);
    expect(within(keyChoices).getByRole('radio', { name: 'meshi makes a key' })).toBeChecked();
    expect(within(dialog).getByTestId('generate-key-help')).toHaveTextContent(
      "meshi makes a key for the account and shows its public half on the account's card. Put it in the authorized_keys of the servers you have. With Inspect automatically off, meshi inspects a host only when someone asks.",
    );
    await user.type(within(dialog).getByLabelText(/^Name\*?$/), 'cloud-keyed');
    await user.type(within(dialog).getByLabelText(/API token/), 'example-token');
    await user.click(within(dialog).getByRole('button', { name: 'Add account' }));
    await screen.findByText('Account added');
    expect(mutations(state)[0]?.body).toMatchObject({ name: 'cloud-keyed', inspection: { user: 'root', port: 22, auto: false } });
    expect(mutations(state)[0]?.body).not.toHaveProperty('inspection.sshPrivateKey');

    await waitFor(() => expect(card('cloud-keyed')).toBeInTheDocument());
    const key = within(card('cloud-keyed')).getByRole('group', { name: 'SSH key' });
    expect(within(key).getByTestId('ssh-public-key')).toHaveTextContent(`${FAKE_KEYS.first.key} meshi:default/cloud-keyed`);
    expect(within(key).getByTestId('ssh-fingerprint-sha256')).toHaveTextContent(FAKE_KEYS.first.sha256);
    expect(within(key).getByTestId('ssh-fingerprint-md5')).toHaveTextContent(FAKE_KEYS.first.md5);
    expect(within(key).getByText('made by meshi')).toBeInTheDocument();
    expect(within(key).getByRole('button', { name: 'Copy the public key' })).toBeInTheDocument();
    expect(within(card('cloud-keyed')).getByText(/root, port 22, key$/)).toBeInTheDocument();
  });

  it('copies the public key in full', async () => {
    // The test page is no secure context: copyText takes the textarea way.
    const copied: string[] = [];
    Object.defineProperty(document, 'execCommand', {
      configurable: true,
      value: () => {
        copied.push(document.querySelector<HTMLTextAreaElement>('textarea[readonly]')?.value ?? '');
        return true;
      },
    });
    try {
      const { user } = await openAccounts();
      const key = within(card('robot-main')).getByRole('group', { name: 'SSH key' });
      expect(within(key).getByTestId('ssh-public-key')).toHaveAttribute('title', `${FAKE_KEYS.first.key} meshi:default/robot-main`);
      await user.click(within(key).getByRole('button', { name: 'Copy the public key' }));
      await waitFor(() => expect(copied).toEqual([`${FAKE_KEYS.first.key} meshi:default/robot-main`]));
      expect(within(key).getByRole('button', { name: 'New key…' })).toBeInTheDocument();
    } finally {
      Reflect.deleteProperty(document, 'execCommand');
    }
  });

  it('shows a viewer the public key, never a way to change it', async () => {
    await openAccounts({ token: VIEWER_TOKEN });
    const key = within(card('robot-main')).getByRole('group', { name: 'SSH key' });
    expect(within(key).getByTestId('ssh-fingerprint-sha256')).toHaveTextContent(FAKE_KEYS.first.sha256);
    expect(within(key).queryByRole('button', { name: /key…/ })).not.toBeInTheDocument();
  });

  it("shows why meshi cannot use a key, and that it is still reading one", async () => {
    const state = createMockState();
    const robot = state.accounts.find((a) => a.name === 'robot-main')!;
    robot.ssh = { publicKey: '', fingerprintSHA256: '', fingerprintMD5: '', generated: false, message: 'secret robot-main-ssh is not there', atISP: null };
    const lab = state.accounts.find((a) => a.name === 'robot-lab')!;
    lab.inspection = { sshKeySecret: 'lab-key', passwordSet: false, passwordToNewHostKey: false, user: 'root', port: 22, auto: false, registerKey: false };
    await openAccounts({ state });
    const key = within(card('robot-main')).getByRole('group', { name: 'SSH key' });
    expect(within(key).getByRole('alert')).toHaveTextContent('secret robot-main-ssh is not there');
    expect(within(key).queryByTestId('ssh-public-key')).not.toBeInTheDocument();
    expect(within(card('robot-lab')).getByRole('group', { name: 'SSH key' })).toHaveTextContent('reading the key…');
    // Without SSH settings there is no key block: nothing to make a key for.
    expect(within(card('cloud-main')).queryByRole('group', { name: 'SSH key' })).not.toBeInTheDocument();
  });

  it('makes a new key after a confirmation: the fingerprint changes', async () => {
    const state = createMockState();
    const { user } = await openAccounts({ state });
    const key = within(card('robot-main')).getByRole('group', { name: 'SSH key' });
    await user.click(within(key).getByRole('button', { name: 'New key…' }));
    const confirm = screen.getByRole('dialog', { name: 'New SSH key for robot-main?' });
    expect(confirm).toHaveTextContent('Servers that hold the old public key no longer let meshi in by key, and meshi removes nothing from them.');
    // Cancel asks nothing.
    await user.click(within(confirm).getByRole('button', { name: 'Cancel' }));
    expect(mutations(state)).toEqual([]);

    await user.click(within(key).getByRole('button', { name: 'New key…' }));
    await user.click(within(screen.getByRole('dialog', { name: 'New SSH key for robot-main?' })).getByRole('button', { name: 'Make a new key' }));
    expect(await screen.findByText('New SSH key made')).toBeInTheDocument();
    expect(mutations(state)).toEqual([{ method: 'POST', path: '/api/v1/accounts/default/robot-main/ssh-key', body: undefined }]);
    await waitFor(() => expect(within(key).getByTestId('ssh-fingerprint-sha256')).toHaveTextContent(FAKE_KEYS.second.sha256));
    expect(within(key).getByTestId('ssh-public-key')).toHaveTextContent(`${FAKE_KEYS.second.key} meshi:default/robot-main`);
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
  });

  it('lets meshi make a key for an account that logs in with a password only', async () => {
    const state = createMockState();
    const robot = state.accounts.find((a) => a.name === 'robot-main')!;
    robot.inspection = { ...robot.inspection!, sshKeySecret: '', passwordSet: true };
    robot.ssh = null;
    const { user } = await openAccounts({ state });
    const key = within(card('robot-main')).getByRole('group', { name: 'SSH key' });
    expect(key).not.toHaveTextContent('reading the key…');
    await user.click(within(key).getByRole('button', { name: 'Let meshi make a key…' }));
    const confirm = screen.getByRole('dialog', { name: 'Let meshi make a key for robot-main?' });
    expect(confirm).toHaveTextContent('meshi makes a key in the Secret robot-main-ssh. The account keeps its password.');
    await user.click(within(confirm).getByRole('button', { name: 'Make a key' }));
    expect(await screen.findByText('SSH key made')).toBeInTheDocument();
    await waitFor(() => expect(within(card('robot-main')).getByText(/root, port 22, key and password/)).toBeInTheDocument());
    expect(within(key).getByText('made by meshi')).toBeInTheDocument();
  });

  it('says in the confirmation that a Secret of the account\'s own stays as it is', async () => {
    const state = createMockState();
    const robot = state.accounts.find((a) => a.name === 'robot-main')!;
    robot.inspection = { ...robot.inspection!, sshKeySecret: 'ops-key' };
    robot.ssh = { ...robot.ssh!, generated: false };
    const { user } = await openAccounts({ state });
    const key = within(card('robot-main')).getByRole('group', { name: 'SSH key' });
    expect(within(key).queryByText('made by meshi')).not.toBeInTheDocument();
    await user.click(within(key).getByRole('button', { name: 'Let meshi make a key…' }));
    expect(screen.getByRole('dialog', { name: 'Let meshi make a key for robot-main?' })).toHaveTextContent(
      'meshi makes a key in the Secret robot-main-ssh and logs in with it instead of the key in ops-key, which stays as it is.',
    );
  });

  it('shows why a new key was refused in the confirmation', async () => {
    const { user } = await openAccounts({
      overrides: [
        http.post('*/api/v1/accounts/:ns/:name/ssh-key', () =>
          HttpResponse.json(
            { error: { code: 'conflict', message: 'secret default/robot-main-ssh is there and meshi does not manage it; name it as the existing Secret, or delete it' } },
            { status: 409 },
          ),
        ),
      ],
    });
    await user.click(within(card('robot-main')).getByRole('button', { name: 'New key…' }));
    const confirm = screen.getByRole('dialog', { name: 'New SSH key for robot-main?' });
    await user.click(within(confirm).getByRole('button', { name: 'Make a new key' }));
    expect(await within(confirm).findByRole('alert')).toHaveTextContent('meshi does not manage it');
  });

  it('shows why there is no new key while a host is acquired through the rescue system', async () => {
    const state = createMockState();
    state.hosts.find((h) => h.name === 'robot-main-2345678')!.lastOperation = {
      ...ONE_STEP,
      id: 'abc',
      action: 'acquire-rescue',
      state: 'Running',
      step: 'enter-rescue',
      message: '',
      requestedBy: 'user:alice',
      requestedAt: '2026-12-12T10:00:00Z',
      startedAt: '2026-12-12T10:00:00Z',
      finishedAt: null,
    };
    const { user } = await openAccounts({ state });
    await user.click(within(card('robot-main')).getByRole('button', { name: 'New key…' }));
    const confirm = screen.getByRole('dialog', { name: 'New SSH key for robot-main?' });
    await user.click(within(confirm).getByRole('button', { name: 'Make a new key' }));
    expect(await within(confirm).findByRole('alert')).toHaveTextContent(
      'meshiaccount default/robot-main has acquire-rescue under way on robot-main-2345678; wait for it or cancel it',
    );
  });

  it("lets a Hetzner Cloud account with a key only trust a rescue system's first host key", async () => {
    const state = createMockState();
    const cloud = state.accounts.find((a) => a.name === 'cloud-main')!;
    cloud.inspection = { sshKeySecret: 'cloud-main-ssh', passwordSet: false, passwordToNewHostKey: false, user: 'root', port: 22, auto: false, registerKey: false };
    cloud.ssh = fakeSSH('first', 'default', 'cloud-main', true);
    const { user } = await openAccounts({ state });
    await user.click(within(card('cloud-main')).getByRole('button', { name: 'Edit' }));
    const dialog = screen.getByRole('dialog', { name: 'Edit cloud-main' });
    const trust = () => within(dialog).getByRole('checkbox', { name: FIRST_HOST_KEY_LABEL });
    expect(trust()).not.toBeChecked();
    expect(trust()).toHaveAccessibleDescription(/^Hetzner Cloud reports no host key for its rescue system\..* sends no password\.$/);
    // With a password there is a setting for that, which allows this too, and is not on because of this one.
    await user.click(within(dialog).getByRole('radio', { name: 'Change' }));
    await user.click(trust());
    await user.type(within(dialog).getByLabelText(/^SSH password/), 'pw-example-5');
    const password = within(dialog).getByRole('checkbox', { name: PASSWORD_TO_NEW_HOST_KEY_LABEL });
    expect(password).not.toBeChecked();
    expect(password).toHaveAccessibleDescription(/gets the password\. On, it allows what “Trust a rescue system's first host key” below does, too\./);
    await user.click(trust());
    await user.click(password);
    expect(trust()).toBeChecked();
    expect(trust()).toBeDisabled();
    expect(trust()).toHaveAccessibleDescription(/^“Send the password to a new host key” allows it already\./);
    // Without the password the trust alone stays what was asked for.
    await user.clear(within(dialog).getByLabelText(/^SSH password/));
    expect(trust()).not.toBeChecked();
    await user.click(trust());
    await user.click(within(dialog).getByRole('radio', { name: 'Keep' }));
    await user.click(within(dialog).getByRole('button', { name: 'Save' }));
    await waitFor(() => expect(mutations(state)[0]?.body).toEqual({ acquisition: { enabled: false, rescue: { trustFirstHostKey: true } } }));
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
    await user.click(within(card('cloud-main')).getByRole('button', { name: 'Edit' }));
    expect(screen.getByRole('checkbox', { name: FIRST_HOST_KEY_LABEL })).toBeChecked();
  });

  it('shows an account that trusts by the older setting as one that does, and takes that away with the box', async () => {
    const state = createMockState();
    const cloud = state.accounts.find((a) => a.name === 'cloud-main')!;
    cloud.inspection = { sshKeySecret: 'cloud-main-ssh', passwordSet: false, passwordToNewHostKey: true, user: 'root', port: 22, auto: false, registerKey: false };
    cloud.ssh = fakeSSH('first', 'default', 'cloud-main', true);
    const { user } = await openAccounts({ state });
    await user.click(within(card('cloud-main')).getByRole('button', { name: 'Edit' }));
    const dialog = screen.getByRole('dialog', { name: 'Edit cloud-main' });
    const box = within(dialog).getByRole('checkbox', { name: FIRST_HOST_KEY_LABEL });
    expect(box).toBeChecked();
    await user.click(box);
    await user.click(within(dialog).getByRole('button', { name: 'Save' }));
    await waitFor(() =>
      expect(mutations(state)[0]?.body).toEqual({
        inspection: { user: 'root', port: 22, auto: false, passwordToNewHostKey: false, registerKey: false },
      }),
    );
  });

  describe('opened at an account (?edit=)', () => {
    const AT_KEY = '/accounts?edit=default/cloud-main&setting=new-host-key';

    /** The mock's accounts, cloud-main with a key and no leave to trust a first host key. */
    function withCloudKey(passwordSet = false): MockState {
      const state = createMockState();
      const cloud = state.accounts.find((a) => a.name === 'cloud-main')!;
      cloud.inspection = { sshKeySecret: 'cloud-main-ssh', passwordSet, passwordToNewHostKey: false, user: 'root', port: 22, auto: false, registerKey: false };
      cloud.ssh = fakeSSH('first', 'default', 'cloud-main', true);
      return state;
    }

    it('opens the dialog at the checkbox for a new host key, and leaves it to the person', async () => {
      const state = withCloudKey();
      const { user, router } = await openAccounts({ path: AT_KEY, state });
      const dialog = await screen.findByRole('dialog', { name: 'Edit cloud-main' });
      expect(within(within(dialog).getByRole('region', { name: 'SSH inspection' })).getByRole('radio', { name: 'Keep' })).toBeChecked();
      expect(within(dialog).getByRole('checkbox', { name: /Rotate credentials/ })).not.toBeChecked();
      const box = within(within(dialog).getByRole('region', { name: 'Acquisition' })).getByRole('checkbox', { name: FIRST_HOST_KEY_LABEL });
      expect(box).toHaveFocus();
      expect(box).not.toBeChecked();
      expect(box).toHaveAccessibleDescription(/someone in between at that connection can pass for the server/);
      expect(router.state.location.search).toBe('?edit=default/cloud-main&setting=new-host-key');

      await user.keyboard(' ');
      expect(box).toBeChecked();
      await user.click(within(dialog).getByRole('button', { name: 'Save' }));
      await screen.findByText('Account saved');
      // Only the setting is sent: the key, the credentials and what Available means stay.
      expect(mutations(state).map((m) => m.body)).toEqual([{ acquisition: { enabled: false, rescue: { trustFirstHostKey: true } } }]);
      await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
      await waitFor(() => expect(router.state.location.search).toBe(''));
    });

    it('leads to the same checkbox on an account with a password, which goes nowhere because of it', async () => {
      const state = withCloudKey(true);
      const { user } = await openAccounts({ path: AT_KEY, state });
      const dialog = await screen.findByRole('dialog', { name: 'Edit cloud-main' });
      const box = within(dialog).getByRole('checkbox', { name: FIRST_HOST_KEY_LABEL });
      expect(box).toHaveFocus();
      await user.click(box);
      await user.click(within(dialog).getByRole('button', { name: 'Save' }));
      await screen.findByText('Account saved');
      expect(mutations(state).map((m) => m.body)).toEqual([{ acquisition: { enabled: false, rescue: { trustFirstHostKey: true } } }]);
      expect(state.accounts.find((a) => a.name === 'cloud-main')!.inspection!.passwordToNewHostKey).toBe(false);
    });

    it('takes both parameters out of the address when the dialog is cancelled, and keeps the others', async () => {
      const { user, router } = await openAccounts({ path: `${AT_KEY}&namespace=default`, state: withCloudKey() });
      const dialog = await screen.findByRole('dialog', { name: 'Edit cloud-main' });
      await user.click(within(dialog).getByRole('button', { name: 'Cancel' }));
      await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
      expect(router.state.location.search).toBe('?namespace=default');
      // The next dialog opens as Edit always does.
      await user.click(within(card('cloud-main')).getByRole('button', { name: 'Edit' }));
      expect(within(screen.getByRole('dialog', { name: 'Edit cloud-main' })).getByRole('radio', { name: 'Keep' })).toBeChecked();
    });

    it('opens the dialog as Edit does without a setting, or for an account without a key', async () => {
      const first = await openAccounts({ path: '/accounts?edit=default/cloud-main', state: withCloudKey() });
      expect(within(await screen.findByRole('dialog', { name: 'Edit cloud-main' })).getByRole('radio', { name: 'Keep' })).toBeChecked();
      first.unmount();

      await openAccounts({ path: AT_KEY });
      expect(within(await screen.findByRole('dialog', { name: 'Edit cloud-main' })).getByRole('radio', { name: 'Leave off' })).toBeChecked();
    });

    /** Opens the accounts, a host's page, and then the link, with the lists kept for 10 seconds as in the app. */
    async function followLink(state: MockState, meanwhile: () => void) {
      const r = await openAccounts({ state });
      r.queryClient.setDefaultOptions({ queries: { ...r.queryClient.getDefaultOptions().queries, staleTime: 10_000 } });
      await act(() => r.router.navigate('/hosts/default/cloud-main-41000001'));
      await screen.findByTestId('disks-panel');
      meanwhile();
      await act(() => r.router.navigate(AT_KEY));
      await screen.findByRole('heading', { level: 1, name: 'Accounts' });
      return r;
    }

    it('fills the form from the account as it is now, not from a list read before', async () => {
      const state = withCloudKey();
      const { user } = await followLink(state, () => {
        Object.assign(state.accounts.find((a) => a.name === 'cloud-main')!.inspection!, { user: 'debian', port: 2222 });
      });
      const dialog = await screen.findByRole('dialog', { name: 'Edit cloud-main' });
      expect(within(dialog).getByRole('checkbox', { name: FIRST_HOST_KEY_LABEL })).toHaveFocus();
      await user.click(within(dialog).getByRole('radio', { name: 'Change' }));
      expect(within(dialog).getByRole('textbox', { name: 'User' })).toHaveValue('debian');
      await user.click(within(dialog).getByRole('checkbox', { name: /^Inspect automatically/ }));
      await user.click(within(dialog).getByRole('button', { name: 'Save' }));
      await screen.findByText('Account saved');
      expect(mutations(state).map((m) => m.body)).toEqual([
        { inspection: { user: 'debian', port: 2222, auto: true, registerKey: false } },
      ]);
    });

    it('opens nothing when the accounts cannot be read anew, though a list read before still shows', async () => {
      await followLink(withCloudKey(), () => {
        server.use(http.get('*/api/v1/accounts', () => HttpResponse.json({ error: { code: 'internal', message: 'the store is away' } }, { status: 500 })));
      });
      expect(await screen.findByText('Could not load the accounts')).toBeInTheDocument();
      expect(card('cloud-main')).toBeInTheDocument();
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    });

    it('opens the account of its namespace where two have one name', async () => {
      const state = withCloudKey();
      const other = structuredClone(state.accounts.find((a) => a.name === 'cloud-main')!);
      state.accounts.push({ ...other, namespace: 'lab', inspection: { ...other.inspection!, user: 'meshi-lab' } });
      const { user } = await openAccounts({ path: '/accounts?edit=lab/cloud-main&setting=new-host-key', state });
      const dialog = await screen.findByRole('dialog', { name: 'Edit cloud-main' });
      expect(dialog).toHaveTextContent('Hetzner Cloud · lab');
      expect(within(dialog).getByTestId('inspection-now')).toHaveTextContent('meshi-lab@:22');
      await user.click(within(dialog).getByRole('checkbox', { name: FIRST_HOST_KEY_LABEL }));
      await user.click(within(dialog).getByRole('button', { name: 'Save' }));
      await screen.findByText('Account saved');
      expect(mutations(state).map((m) => m.path)).toEqual(['/api/v1/accounts/lab/cloud-main']);
    });

    it('opens nothing for an account that is not there, or that the person may not write', async () => {
      const first = await openAccounts({ path: '/accounts?edit=default/cloud-gone&setting=new-host-key' });
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
      first.unmount();

      await openAccounts({ path: AT_KEY, state: withCloudKey(), token: VIEWER_TOKEN });
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    });
  });

  it('shows the key in the edit dialog, makes a new one there, and warns before a save drops the key meshi made', async () => {
    const state = createMockState();
    const { user } = await openAccounts({ state });
    await user.click(within(card('robot-main')).getByRole('button', { name: 'Edit' }));
    const dialog = screen.getByRole('dialog', { name: 'Edit robot-main' });
    const key = within(dialog).getByRole('group', { name: 'SSH key' });
    expect(within(key).getByTestId('ssh-fingerprint-sha256')).toHaveTextContent(FAKE_KEYS.first.sha256);
    // Saved settings get no "meshi makes a key": that is New key….
    await user.click(within(dialog).getByRole('radio', { name: 'Change' }));
    expect(within(dialog).queryByRole('radio', { name: 'meshi makes a key' })).not.toBeInTheDocument();
    expect(within(dialog).queryByTestId('generated-key-warning')).not.toBeInTheDocument();
    for (const choice of ['Paste a private key', 'Use an existing Secret', 'No key (password only)']) {
      await user.click(within(dialog).getByRole('radio', { name: choice }));
      expect(within(dialog).getByTestId('generated-key-warning')).toHaveTextContent(
        'The key meshi made is deleted or replaced when you save. Servers that hold it no longer let meshi in by key.',
      );
    }
    await user.click(within(dialog).getByRole('radio', { name: 'Keep the current key' }));
    expect(within(dialog).queryByTestId('generated-key-warning')).not.toBeInTheDocument();
    await user.click(within(dialog).getByRole('radio', { name: 'Remove' }));
    expect(within(dialog).getByTestId('generated-key-warning')).toBeInTheDocument();
    await user.click(within(dialog).getByRole('radio', { name: 'Keep' }));

    // A new key from the dialog: the dialog stays, its key follows, nothing else is saved.
    await user.click(within(key).getByRole('button', { name: 'New key…' }));
    await user.click(within(screen.getByRole('dialog', { name: 'New SSH key for robot-main?' })).getByRole('button', { name: 'Make a new key' }));
    await waitFor(() => expect(within(key).getByTestId('ssh-fingerprint-sha256')).toHaveTextContent(FAKE_KEYS.second.sha256));
    expect(screen.getByRole('dialog', { name: 'Edit robot-main' })).toBeInTheDocument();
    expect(mutations(state)).toEqual([{ method: 'POST', path: '/api/v1/accounts/default/robot-main/ssh-key', body: undefined }]);
  });

  it('sets up SSH on an account without it, with a key meshi makes by default', async () => {
    const state = createMockState();
    const { user } = await openAccounts({ state });
    await user.click(within(card('cloud-main')).getByRole('button', { name: 'Edit' }));
    const dialog = screen.getByRole('dialog', { name: 'Edit cloud-main' });
    expect(within(dialog).queryByRole('group', { name: 'SSH key' })).not.toBeInTheDocument();
    await user.click(within(dialog).getByRole('radio', { name: 'Set up' }));
    expect(within(dialog).getByRole('radio', { name: 'meshi makes a key' })).toBeChecked();
    expect(within(dialog).getByRole('radio', { name: 'No key (password only)' })).toBeInTheDocument();
    await user.click(within(dialog).getByRole('button', { name: 'Save' }));
    await screen.findByText('Account saved');
    expect(mutations(state)[0]?.body).toEqual({ inspection: { user: 'root', port: 22, auto: false, registerKey: true } });
    await waitFor(() =>
      expect(within(card('cloud-main')).getByTestId('ssh-public-key')).toHaveTextContent(`${FAKE_KEYS.first.key} meshi:default/cloud-main`),
    );
  });

  it('syncs now and pauses an account', async () => {
    const state = createMockState();
    const { user } = await openAccounts({ state });
    await user.click(within(card('robot-main')).getByRole('button', { name: 'Sync now' }));
    expect(await screen.findByText('Sync requested')).toBeInTheDocument();
    await user.click(within(card('robot-main')).getByRole('button', { name: 'Pause' }));
    await waitFor(() => expect(within(card('robot-main')).getByTestId('account-state')).toHaveTextContent('Paused'));
    expect(within(card('robot-main')).getByRole('button', { name: 'Sync now' })).toBeDisabled();
    expect(within(card('robot-main')).getByRole('button', { name: 'Resume' })).toBeInTheDocument();
    expect(mutations(state)).toEqual([
      { method: 'POST', path: '/api/v1/accounts/default/robot-main/sync', body: undefined },
      { method: 'PATCH', path: '/api/v1/accounts/default/robot-main', body: { paused: true } },
    ]);
  });

  it('edits an account and sends only what changed', async () => {
    const state = createMockState();
    const { user } = await openAccounts({ state });
    await user.click(within(card('robot-main')).getByRole('button', { name: 'Edit' }));
    const dialog = screen.getByRole('dialog', { name: 'Edit robot-main' });
    // The provider as the card names it, not the account type.
    expect(dialog).toHaveAccessibleDescription('Hetzner Robot · default');
    expect(within(dialog).getByLabelText(/Sync interval/)).toHaveValue('15m');
    await user.clear(within(dialog).getByLabelText('Description'));
    await user.type(within(dialog).getByLabelText('Description'), 'Main project');
    await user.clear(within(dialog).getByLabelText(/Sync interval/));
    await user.type(within(dialog).getByLabelText(/Sync interval/), '1h');
    await user.click(within(dialog).getByRole('radio', { name: 'Remove' }));
    await user.click(within(dialog).getByRole('button', { name: 'Save' }));
    await screen.findByText('Account saved');
    expect(mutations(state)).toEqual([
      {
        method: 'PATCH',
        path: '/api/v1/accounts/default/robot-main',
        body: { description: 'Main project', syncInterval: '1h', inspection: null },
      },
    ]);
  });

  it('rotates credentials and changes inspection settings keeping the key', async () => {
    const state = createMockState();
    const { user } = await openAccounts({ state });
    await user.click(within(card('robot-main')).getByRole('button', { name: 'Edit' }));
    const dialog = screen.getByRole('dialog', { name: 'Edit robot-main' });
    await user.click(within(dialog).getByRole('checkbox', { name: /Rotate credentials/ }));
    await user.type(within(dialog).getByLabelText(/Web service login/), 'example-login');
    await user.type(within(dialog).getByLabelText(/Web service password/), 'example-password');
    await user.click(within(dialog).getByRole('radio', { name: 'Change' }));
    expect(within(dialog).getByRole('radio', { name: 'Keep the current key' })).toBeChecked();
    await user.click(within(dialog).getByRole('checkbox', { name: /Inspect automatically/ }));
    await user.click(within(dialog).getByRole('button', { name: 'Save' }));
    await screen.findByText('Account saved');
    expect(mutations(state)[0]?.body).toEqual({
      credentials: { login: 'example-login', password: 'example-password' },
      inspection: { user: 'root', port: 22, auto: true, registerKey: true },
    });
  });

  it('deletes an account after its name is typed, warning about its hosts', async () => {
    const state = createMockState();
    const { user } = await openAccounts({ state });
    await user.click(within(card('cloud-main')).getByRole('button', { name: 'Delete' }));
    const dialog = screen.getByRole('dialog', { name: 'Delete account cloud-main?' });
    expect(within(dialog).getByText(/Its 2 hosts are removed from the inventory/)).toBeInTheDocument();
    const confirm = within(dialog).getByRole('button', { name: 'Delete account' });
    expect(confirm).toBeDisabled();
    await user.type(within(dialog).getByRole('textbox', { name: /to confirm/ }), 'cloud-main');
    await user.click(confirm);
    await screen.findByText('Account deleted');
    await waitFor(() => expect(screen.queryByRole('region', { name: 'Account cloud-main' })).not.toBeInTheDocument());
    expect(mutations(state)).toEqual([{ method: 'DELETE', path: '/api/v1/accounts/default/cloud-main', body: undefined }]);
  });

  it('says the archived hosts of an account stay when it is deleted', async () => {
    const { user } = await openAccounts();
    await user.click(within(card('robot-main')).getByRole('button', { name: 'Delete' }));
    const dialog = screen.getByRole('dialog', { name: 'Delete account robot-main?' });
    expect(await within(dialog).findByTestId('archived-stay')).toHaveTextContent('Its 1 archived host stays in the archive, without an account.');
    expect(within(dialog).getByText(/Its 2 hosts are removed from the inventory/)).toBeInTheDocument();
    await user.click(within(dialog).getByRole('button', { name: 'Cancel' }));
    await user.click(within(card('cloud-main')).getByRole('button', { name: 'Delete' }));
    expect(within(screen.getByRole('dialog', { name: 'Delete account cloud-main?' })).getByTestId('archived-stay')).toHaveTextContent(
      'Archived hosts would stay in the archive.',
    );
  });

  it('names the servers that stay in the rescue system, also those of archived hosts', async () => {
    const state = createMockState();
    const host = (name: string) => state.hosts.find((h) => h.name === name)!;
    host('robot-main-2345678').rescue = rescue();
    const { user, queryClient } = await openAccounts({ state });
    await user.click(within(card('robot-main')).getByRole('button', { name: 'Delete' }));
    const waits = within(screen.getByRole('dialog', { name: 'Delete account robot-main?' })).findByTestId('servers-wait');
    expect(await waits).toHaveTextContent(
      "worker-07 stays in the rescue system, where the account's key lets in as root. Start it from its disks first if its old system is to run.",
    );
    // Archived in the rescue system, and one that left it.
    host('robot-main-2345601').rescue = rescue({ state: 'NoAnswer' });
    host('robot-main-2345679').rescue = rescue({ state: 'NotThere' });
    await queryClient.invalidateQueries();
    await waitFor(() =>
      expect(screen.getByTestId('servers-wait')).toHaveTextContent(
        /^2 servers stay in the rescue system, where the account's key lets in as root: worker-07, legacy-01\. Start them from their disks first/,
      ),
    );
    // One that is not ready there is in it all the same, and may let in a key that the account does not have any more.
    host('robot-main-2345679').rescue = rescue({ state: 'NotThere', runs: 'Rescue' });
    await queryClient.invalidateQueries();
    await waitFor(() =>
      expect(screen.getByTestId('servers-wait')).toHaveTextContent(
        /^3 servers stay in the rescue system, where the account's key, or the one it had before, lets in as root: /,
      ),
    );
    expect(screen.queryByTestId('servers-may-wait')).not.toBeInTheDocument();
    // One of which nobody knows which system it runs, and one that somebody asked to start from its disks.
    host('robot-main-2345679').rescue = rescue({ state: 'NotThere', runs: 'Unknown' });
    host('robot-main-2345601').rescue = rescue({ state: 'NotThere', runs: 'Leaving' });
    await queryClient.invalidateQueries();
    await waitFor(() =>
      expect(screen.getByTestId('servers-may-wait')).toHaveTextContent(
        /^\S+ may be in the rescue system, where the account's key, or the one it had before, lets in as root\. Start it from its disks first if its old system is to run\.$/,
      ),
    );
    expect(screen.getByTestId('servers-wait')).toHaveTextContent(/^worker-07 stays in the rescue system, where the account's key lets in as root\./);
    await user.click(screen.getByRole('button', { name: 'Cancel' }));
    await user.click(within(card('cloud-main')).getByRole('button', { name: 'Delete' }));
    expect(screen.queryByTestId('servers-wait')).not.toBeInTheDocument();
  });

  it('keeps the archived hosts of a deleted account', async () => {
    const state = createMockState();
    const { user, queryClient } = await openAccounts({ state });
    // A detail read before, as the archived host's page leaves it.
    const legacy = qk.host('default', 'robot-main-2345601');
    queryClient.setQueryData(legacy, state.hosts.find((h) => h.name === 'robot-main-2345601'));
    await user.click(within(card('robot-main')).getByRole('button', { name: 'Delete' }));
    const dialog = screen.getByRole('dialog', { name: 'Delete account robot-main?' });
    await user.type(within(dialog).getByRole('textbox', { name: /to confirm/ }), 'robot-main');
    await user.click(within(dialog).getByRole('button', { name: 'Delete account' }));
    await screen.findByText('Account deleted');
    expect(state.hosts.filter((h) => h.account === 'robot-main').map((h) => h.name)).toEqual(['robot-main-2345601']);
    // Its detail is read again: it says its account is gone.
    expect(queryClient.getQueryState(legacy)?.isInvalidated).toBe(true);
  });

  it('shows a refused deletion in its dialog', async () => {
    const { user } = await openAccounts({
      overrides: [
        http.delete('*/api/v1/accounts/:ns/:name', () =>
          HttpResponse.json(
            {
              error: {
                code: 'conflict',
                message:
                  'meshihost default/cloud-main-41000001 is claimed by MeshiMachine default/example-md-0-abcde; meshiaccount default/cloud-main cannot be deleted while one of its hosts is claimed',
              },
            },
            { status: 409 },
          ),
        ),
      ],
    });
    await user.click(within(card('cloud-main')).getByRole('button', { name: 'Delete' }));
    const dialog = screen.getByRole('dialog', { name: 'Delete account cloud-main?' });
    await user.type(within(dialog).getByRole('textbox', { name: /to confirm/ }), 'cloud-main');
    await user.click(within(dialog).getByRole('button', { name: 'Delete account' }));
    expect(await within(dialog).findByRole('alert')).toHaveTextContent(/cannot be deleted while one of its hosts is claimed/);
  });

  it('shows the refusal to delete an account whose host has an operation of several steps under way', async () => {
    const state = createMockState();
    // Archived: its cleanup needs the account's credentials all the same.
    const h = state.hosts.find((x) => x.name === 'robot-main-2345601');
    if (!h) throw new Error('no archived host in the fixtures');
    h.lastOperation = {
      id: '5555555555555555',
      action: 'refresh',
      state: 'Running',
      message: '',
      requestedBy: 'user:alice',
      requestedAt: '2026-12-12T09:59:00Z',
      startedAt: '2026-12-12T10:00:00Z',
      finishedAt: null,
      step: 'disarm',
      stepIndex: 1,
      stepCount: 1,
      progress: '',
      cleanup: true,
    };
    const { user } = await openAccounts({ state });
    await user.click(within(card('robot-main')).getByRole('button', { name: 'Delete' }));
    const dialog = screen.getByRole('dialog', { name: 'Delete account robot-main?' });
    await user.type(within(dialog).getByRole('textbox', { name: /to confirm/ }), 'robot-main');
    await user.click(within(dialog).getByRole('button', { name: 'Delete account' }));
    expect(await within(dialog).findByRole('alert')).toHaveTextContent(
      'Could not delete the account: meshihost default/robot-main-2345601 has refresh under way; cancel it (Cancel on the host page, or remove the meshi.zhurko.de/operation annotation) and wait for its cleanup, or wait for it to end',
    );
    expect(state.accounts.some((a) => a.name === 'robot-main')).toBe(true);
  });

  it('leaves a description alone that the user did not change, also one ending in a line break', async () => {
    const state = createMockState();
    const robot = state.accounts.find((a) => a.name === 'robot-main');
    if (robot) robot.description = 'GPU nodes\n';
    const { user } = await openAccounts({ state });
    await user.click(within(card('robot-main')).getByRole('button', { name: 'Edit' }));
    const dialog = screen.getByRole('dialog', { name: 'Edit robot-main' });
    await user.click(within(dialog).getByRole('button', { name: 'Add label' }));
    await user.type(within(dialog).getByRole('textbox', { name: 'Host label 1 key' }), 'gpu');
    await user.type(within(dialog).getByRole('textbox', { name: 'Host label 1 value' }), 'true');
    await user.click(within(dialog).getByRole('button', { name: 'Save' }));
    await screen.findByText('Account saved');
    expect(mutations(state)).toEqual([
      { method: 'PATCH', path: '/api/v1/accounts/default/robot-main', body: { hostLabels: { gpu: 'true' } } },
    ]);
  });

  it('offers the namespace of an account added in a new namespace', async () => {
    const state = createMockState();
    const { user } = await openAccounts({ state });
    const namespaces = () => within(screen.getByRole('combobox', { name: 'Namespace' }));
    expect(namespaces().queryByRole('option', { name: 'team-b' })).not.toBeInTheDocument();
    const dialog = await startAdd(user, /Hetzner Cloud/);
    await user.type(within(dialog).getByLabelText(/^Name\*?$/), 'cloud-b');
    await user.clear(within(dialog).getByLabelText(/^Namespace\*?$/));
    await user.type(within(dialog).getByLabelText(/^Namespace\*?$/), 'team-b');
    await user.type(within(dialog).getByLabelText(/API token/), 'example-cloud-token');
    await user.click(within(dialog).getByRole('button', { name: 'Add account' }));
    await screen.findByText('Account added');
    await waitFor(() => expect(namespaces().getByRole('option', { name: 'team-b' })).toBeInTheDocument());
  });

  it('lists the accounts of the chosen namespace', async () => {
    const { user } = await openAccounts();
    await user.selectOptions(screen.getByRole('combobox', { name: 'Namespace' }), 'lab');
    await waitFor(() => expect(screen.getAllByTestId('account-card')).toHaveLength(1));
    expect(card('robot-lab')).toBeInTheDocument();
  });

  it('gives a viewer no controls', async () => {
    await openAccounts({ token: VIEWER_TOKEN });
    expect(screen.queryByRole('button', { name: 'Add account' })).not.toBeInTheDocument();
    expect(controls(card('robot-main'))).toEqual([]);
  });
});

/** A local user who is admin in lab and a viewer in default. */
function addLabAdmin(state: MockState) {
  state.auth.users.push({
    name: 'lena',
    displayName: 'Lena Example',
    method: 'local',
    password: 'lena-password-1',
    totp: TOTP_CODE,
    recoveryCodes: [],
    mustChangePassword: false,
    disabled: false,
    roles: [
      { role: 'admin', namespaces: ['lab'], bindings: ['lab-admins'] },
      { role: 'viewer', namespaces: ['default'], bindings: ['everyone-reads'] },
    ],
  });
}

describe('accounts page with permissions per namespace', () => {
  it("gives an operator in lab Sync now on lab's account only, and no editing", async () => {
    const state = createMockState();
    const { user } = await openAccounts({ state, signedInAs: 'otto' });
    expect(screen.queryByRole('button', { name: 'Add account' })).not.toBeInTheDocument();
    const lab = card('robot-lab');
    expect(within(lab).getAllByRole('button').map((b) => b.textContent)).toEqual(['Sync now']);
    expect(within(lab).getByText(/^Created/)).toBeInTheDocument();
    for (const name of ['robot-main', 'cloud-main']) {
      expect(controls(card(name))).toEqual([]);
    }
    await user.click(within(lab).getByRole('button', { name: 'Sync now' }));
    expect(await screen.findByText('Sync requested')).toBeInTheDocument();
    expect(mutations(state)).toEqual([{ method: 'POST', path: '/api/v1/accounts/lab/robot-lab/sync', body: undefined }]);
  });

  it('says why an operator cannot sync a paused account', async () => {
    const state = createMockState();
    const lab = state.accounts.find((a) => a.name === 'robot-lab');
    if (lab) lab.paused = true;
    await openAccounts({ state, signedInAs: 'otto' });
    const sync = within(card('robot-lab')).getByRole('button', { name: 'Sync now' });
    expect(sync).toBeDisabled();
    expect(sync).toHaveAttribute('title', 'The account is paused');
  });

  it('gives an admin of lab the controls of lab only, and adds accounts only there', async () => {
    const state = createMockState();
    addLabAdmin(state);
    const { user } = await openAccounts({ state, signedInAs: 'lena' });
    for (const label of ['Sync now', 'Pause', 'Edit', 'Delete']) {
      expect(within(card('robot-lab')).getByRole('button', { name: label })).toBeInTheDocument();
    }
    expect(controls(card('robot-main'))).toEqual([]);

    const dialog = await startAdd(user, /Hetzner Cloud/);
    const ns = within(dialog).getByLabelText(/^Namespace\*?$/);
    expect(ns).toHaveValue('lab');
    const offered = document.getElementById(ns.getAttribute('list') ?? '');
    expect([...(offered?.querySelectorAll('option') ?? [])].map((o) => o.value)).toEqual(['lab']);

    await user.type(within(dialog).getByLabelText(/^Name\*?$/), 'cloud-lab');
    await user.type(within(dialog).getByLabelText(/API token/), 'example-cloud-token');
    await user.clear(ns);
    await user.type(ns, 'default');
    await user.click(within(dialog).getByRole('button', { name: 'Add account' }));
    expect(await within(dialog).findByText('you may add accounts only in lab')).toBeInTheDocument();
    expect(mutations(state)).toHaveLength(0);

    await user.clear(ns);
    await user.type(ns, 'lab');
    await user.click(within(dialog).getByRole('button', { name: 'Add account' }));
    expect(await screen.findByText('Account added')).toBeInTheDocument();
    expect(mutations(state)).toEqual([
      { method: 'POST', path: '/api/v1/accounts', body: expect.objectContaining({ namespace: 'lab', name: 'cloud-lab' }) as unknown },
    ]);
  });

  it('offers an admin of lab no Add account in a namespace where they only read, and says it is read-only', async () => {
    const state = createMockState();
    addLabAdmin(state);
    await openAccounts({ state, signedInAs: 'lena', path: '/accounts?namespace=default' });
    expect(screen.queryByRole('button', { name: 'Add account' })).not.toBeInTheDocument();
    expect(screen.queryAllByRole('button', { name: 'Sync now' })).toHaveLength(0);
    const title = screen.getByRole('heading', { level: 1, name: 'Accounts' }).parentElement as HTMLElement;
    expect(within(title).getByText('read-only')).toHaveAttribute('title', 'You may not change accounts in namespace default');
  });

  it('shows an operator of lab its accounts without the read-only badge: they may sync', async () => {
    await openAccounts({ signedInAs: 'otto', path: '/accounts?namespace=lab' });
    const title = screen.getByRole('heading', { level: 1, name: 'Accounts' }).parentElement as HTMLElement;
    expect(within(title).queryByText('read-only')).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Add account' })).not.toBeInTheDocument();
  });

  it('gives a person who is a viewer everywhere no controls', async () => {
    await openAccounts({ signedInAs: 'bob', path: '/accounts' });
    expect(screen.queryByRole('button', { name: 'Add account' })).not.toBeInTheDocument();
    for (const name of ['robot-main', 'cloud-main', 'robot-lab']) {
      expect(controls(card(name))).toEqual([]);
      expect(within(card(name)).getByText(/^Created/)).toBeInTheDocument();
    }
  });
});

describe('accounts page with one namespace in use', () => {
  it('names no namespace, and adds accounts to the default one without asking', async () => {
    const state = oneNamespaceState();
    const { user } = await openAccounts({ state });
    expect(screen.queryByRole('combobox', { name: 'Namespace' })).not.toBeInTheDocument();
    expect(screen.getByText('ISP accounts meshi lists servers of')).toBeInTheDocument();
    expect(within(card('robot-main')).getByText('Hetzner Robot')).toBeInTheDocument();
    expect(within(card('robot-main')).queryByText('default')).not.toBeInTheDocument();
    expect(within(card('robot-main')).getByRole('link', { name: /hosts? of robot-main/ })).toHaveAttribute('href', '/?account=robot-main');

    const dialog = await startAdd(user, /Hetzner Cloud/);
    expect(within(dialog).queryByLabelText(/^Namespace\*?$/)).not.toBeInTheDocument();
    await user.type(within(dialog).getByLabelText(/^Name\*?$/), 'cloud-two');
    await user.type(within(dialog).getByLabelText(/API token/), 'example-cloud-token');
    await user.click(within(dialog).getByRole('button', { name: 'Add account' }));
    expect(await screen.findByText('Account added')).toBeInTheDocument();
    expect(screen.getByText('cloud-two: the first sync starts now.')).toBeInTheDocument();
    expect(mutations(state)).toEqual([
      { method: 'POST', path: '/api/v1/accounts', body: expect.objectContaining({ namespace: 'default', name: 'cloud-two' }) as unknown },
    ]);
  });

  it('ignores a namespace in the address', async () => {
    await openAccounts({ state: oneNamespaceState(), path: '/accounts?namespace=lab' });
    expect(screen.getAllByTestId('account-card')).toHaveLength(2);
  });

  it('shows the namespace field again once an account is in a second namespace', async () => {
    const state = oneNamespaceState();
    state.multiNamespace = true;
    const { user } = await openAccounts({ state });
    expect(screen.getByRole('combobox', { name: 'Namespace' })).toBeInTheDocument();
    expect(within(card('robot-main')).getByText('default')).toBeInTheDocument();
    const dialog = await startAdd(user, /Hetzner Cloud/);
    expect(within(dialog).getByLabelText(/^Namespace\*?$/)).toHaveValue('default');
  });

  it('says a refused namespace above the form, as it has no field', async () => {
    const state = oneNamespaceState();
    const { user } = await openAccounts({
      state,
      overrides: [
        http.post('*/api/v1/accounts', () =>
          HttpResponse.json(
            { error: { code: 'invalid', message: 'namespace: meshi-system holds the sign-in data' } },
            { status: 422 },
          ),
        ),
      ],
    });
    const dialog = await startAdd(user, /Hetzner Cloud/);
    await user.type(within(dialog).getByLabelText(/^Name\*?$/), 'cloud-two');
    await user.type(within(dialog).getByLabelText(/API token/), 'example-cloud-token');
    await user.click(within(dialog).getByRole('button', { name: 'Add account' }));
    expect(await within(dialog).findByRole('alert')).toHaveTextContent('namespace: meshi-system holds the sign-in data');
  });
});
