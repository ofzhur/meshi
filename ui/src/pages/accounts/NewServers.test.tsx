// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { screen, waitFor, within } from '@testing-library/react';
import type { UserEvent } from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { Account, AccountRescue, Session } from '../../api/types';
import { acquisitionSetting } from '../../test/fixtures';
import { createMockState, mutations, syncAcquisition, VIEWER_TOKEN, type MockState } from '../../test/mockApi';
import { renderApp } from '../../test/render';
import { NEW_SERVERS_BOX, RESCUE_BOX } from './RescueFields';

const accountIn = (state: MockState, name: string): Account => state.accounts.find((a) => a.name === name)!;

/** robot-main as an account whose servers wait in the rescue system, with its setting as given. */
function required(setting: Partial<AccountRescue> = {}): MockState {
  const state = createMockState();
  accountIn(state, 'robot-main').acquisition = acquisitionSetting({ enabled: true, enabledSince: '2026-12-10T10:00:00Z' }, { required: true, ...setting });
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

async function add(user: UserEvent) {
  await user.click(screen.getByRole('button', { name: 'Add account' }));
  const el = await screen.findByRole('dialog', { name: 'Add an ISP account' });
  await user.click(await within(el).findByRole('radio', { name: /Hetzner Robot/ }));
  await user.click(within(el).getByRole('button', { name: 'Next' }));
  const dialog = within(screen.getByRole('dialog'));
  await user.type(dialog.getByLabelText(/^Name\*?$/), 'new-one');
  await user.type(dialog.getByLabelText(/Web service login/), 'example-login');
  await user.type(dialog.getByLabelText(/Web service password/), 'example-password');
  return dialog;
}

type Dialog = Awaited<ReturnType<typeof edit>>;

const first = (dialog: Dialog) => dialog.getByRole('checkbox', { name: RESCUE_BOX });
const box = (dialog: Dialog) => dialog.getByRole('checkbox', { name: NEW_SERVERS_BOX });
const save = (user: UserEvent, dialog: Dialog) => user.click(dialog.getByRole('button', { name: 'Save' }));
const sent = (state: MockState) => mutations(state).map((m) => (m.body as { acquisition?: unknown }).acquisition);

/** The session of someone who writes accounts, and may not install. */
const mayNotInstall = http.get('*/api/v1/session', () =>
  HttpResponse.json<Session>({
    principal: { name: 'token:admin', kind: 'Token', method: 'token', mfa: false, authTime: null },
    session: null,
    permissions: { '*': ['inventory.read', 'accounts.sync', 'accounts.write'] },
    roles: [],
  }),
);

// A day names its year once another year began.
beforeEach(() => void vi.useFakeTimers({ toFake: ['Date'], now: new Date('2026-12-17T12:00:00Z') }));
afterEach(() => void vi.useRealTimers());

describe('new servers by themselves, in the dialog of an account', () => {
  it('is off in one that is there, says what it does, and holds what it asks for', async () => {
    const state = required();
    const { user } = await open(state);
    const dialog = await edit(user);
    expect(box(dialog)).not.toBeChecked();
    expect(box(dialog)).toHaveAccessibleDescription(
      /meshi restarts a new server into the rescue system when it has the account's key and nothing but a fresh system on its disks\. That system may be erased then\. Servers with data wait for you\. Do not order servers with this key that meshi is not to have\./,
    );
    expect(dialog.getByTestId('new-servers-begin')).toHaveTextContent('Servers that are there now are not new ones, and none of them restarts.');
    expect(dialog.queryByTestId('new-servers-others')).not.toBeInTheDocument();
    await user.click(box(dialog));
    expect(dialog.getByTestId('new-servers-others')).toHaveTextContent(
      'meshi logs in by itself only to servers that may be new. Every other one that is not acquired yet waits for you, also one that it tries again now.',
    );
    await save(user, dialog);
    await screen.findByText('Account saved');
    expect(sent(state)).toEqual([{ enabled: true, rescue: { newServers: true } }]);
    expect(card().getByTestId('account-new-servers')).toHaveTextContent('New servers: made ready by meshi');
    expect(card().getByTestId('new-servers-since')).toHaveTextContent('meshi moves no new server there by itself yet: first it has to list the same servers twice, at least 10 minutes apart.');
  });

  it('is turned off by itself, and with the box above it', async () => {
    const state = required({ newServers: true, newSince: '2026-12-10T10:20:00Z' });
    const { user } = await open(state);
    expect(card().getByTestId('new-servers-since')).toHaveTextContent(/^meshi moves a new server there by itself: one that comes after 10 Dec \d\d:20\.$/);
    let dialog = await edit(user);
    expect(box(dialog)).toBeChecked();
    expect(dialog.queryByTestId('new-servers-begin')).not.toBeInTheDocument();
    await user.click(box(dialog));
    expect(dialog.getByTestId('new-servers-turned-off')).toHaveTextContent('Turned off, servers that wait in the rescue system stay there. Every other new one is left to you, also one that meshi was about to restart.');
    await user.click(box(dialog));
    await user.click(first(dialog));
    // It is nothing without the other one, and goes with it.
    expect(dialog.queryByRole('checkbox', { name: NEW_SERVERS_BOX })).not.toBeInTheDocument();
    expect(dialog.getByTestId('rescue-turned-off')).toHaveTextContent('meshi moves none back after a restart and takes no new server by itself,');
    await user.click(dialog.getByRole('button', { name: 'Cancel' }));

    dialog = await edit(user);
    await user.click(box(dialog));
    await save(user, dialog);
    await screen.findByText('Account saved');
    expect(sent(state)).toEqual([{ enabled: true, rescue: { newServers: false } }]);
    expect(card().queryByTestId('account-new-servers')).not.toBeInTheDocument();
    expect(card().queryByTestId('new-servers-since')).not.toBeInTheDocument();
  });

  it('is turned on by nobody who may not install, and off by them', async () => {
    const state = required();
    const session = { overrides: [mayNotInstall] };
    const { user, unmount } = await open(state, session);
    const dialog = await edit(user);
    expect(box(dialog)).toBeDisabled();
    expect(dialog.getByTestId('new-servers-off')).toHaveTextContent('You need the right to install (hosts.install) for this.');
    unmount();

    const on = await open(required({ newServers: true }), session);
    const other = await edit(on.user);
    expect(box(other)).toBeEnabled();
    await on.user.click(box(other));
    // (and taken back: it is on still)
    expect(box(other)).toBeEnabled();
  });

  it('is told to whoever may only read, with what is in its way', async () => {
    const newProblem = 'the account had more than 2000 servers, which is as many as meshi keeps in its list: it cannot tell a new one any more';
    await open(required({ newServers: true, newProblem }), { token: VIEWER_TOKEN });
    expect(card().getByTestId('new-servers-since')).toHaveTextContent(`meshi moves no new server there by itself: ${newProblem}.`);
    expect(card().queryByRole('button', { name: 'Edit' })).not.toBeInTheDocument();
  });
});

describe('new servers by themselves, on the card of an account', () => {
  it('waits for a person while the account is paused, and promises nothing with a problem', async () => {
    const state = required({ newServers: true, newSince: '2026-12-10T10:20:00Z' });
    accountIn(state, 'robot-main').paused = true;
    const { unmount } = await open(state);
    expect(card().getByTestId('new-servers-since')).toHaveTextContent(/^The account is paused: a server that comes meanwhile waits for you\.$/);
    unmount();
    accountIn(state, 'robot-main').capabilities = ['inventory', 'describe', 'rescue'];
    await open(state);
    expect(card().getByTestId('rescue-problem')).toHaveTextContent('hetzner-robot has no power control.');
    expect(card().queryByTestId('new-servers-since')).not.toBeInTheDocument();
  });
});

describe('both boxes at once', () => {
  it('say which servers meshi logs in to from then on', async () => {
    const state = createMockState();
    accountIn(state, 'robot-main').acquisition = acquisitionSetting({ enabled: true, enabledSince: '2026-12-10T10:00:00Z' });
    const { user } = await open(state);
    const dialog = await edit(user);
    await user.click(first(dialog));
    if (!(box(dialog) as HTMLInputElement).checked) await user.click(box(dialog));
    expect(dialog.queryByText(/goes on examining the servers that are there/)).not.toBeInTheDocument();
    expect(dialog.getByText('The box below says which servers meshi logs in to by itself then.')).toBeInTheDocument();
    expect(dialog.getByTestId('new-servers-others')).toHaveTextContent(/^meshi logs in by itself only to servers that may be new\./);
  });
});

describe('new servers by themselves, of an account that somebody adds', () => {
  it('is ticked, and sent', async () => {
    const state = createMockState();
    const { user } = await open(state);
    const dialog = await add(user);
    expect(box(dialog)).toBeChecked();
    // The box is below what the dialog shows: the button beside it says so, and leads there.
    expect(dialog.getByTestId('add-takes-new')).toHaveTextContent(/^meshi will restart new servers with this key into the rescue system by itself\. Show the setting$/);
    await user.click(dialog.getByRole('button', { name: 'Show the setting' }));
    expect(box(dialog)).toHaveFocus();
    await user.click(box(dialog));
    expect(dialog.queryByTestId('add-takes-new')).not.toBeInTheDocument();
    await user.click(box(dialog));
    await user.click(dialog.getByRole('button', { name: 'Add account' }));
    await waitFor(() => expect(mutations(state)).toHaveLength(1));
    expect(sent(state)).toEqual([{ enabled: true, rescue: { required: true, newServers: true } }]);
    // It has no server yet, and says what that means.
    await waitFor(() => expect(card('new-one').getByTestId('new-servers-since')).toHaveTextContent('The account has no server yet: the first ones wait for you.'));
  });

  it('goes with the box above it, and is off where somebody unticks it', async () => {
    const state = createMockState();
    const { user } = await open(state);
    const dialog = await add(user);
    expect(box(dialog)).toBeChecked();
    expect(dialog.getByTestId('new-servers-begin')).toHaveTextContent('The first servers of an empty account wait for you.');
    await user.click(first(dialog));
    expect(dialog.queryByRole('checkbox', { name: NEW_SERVERS_BOX })).not.toBeInTheDocument();
    await user.click(first(dialog));
    expect(box(dialog)).toBeChecked();
    await user.click(box(dialog));
    await user.click(dialog.getByRole('button', { name: 'Add account' }));
    await waitFor(() => expect(mutations(state)).toHaveLength(1));
    expect(sent(state)).toEqual([{ enabled: true, rescue: { required: true } }]);
  });

  it('is not sent without the key that the rescue system lets in', async () => {
    const state = createMockState();
    const { user } = await open(state);
    const dialog = await add(user);
    await user.click(dialog.getByRole('checkbox', { name: /^Inspect hardware over SSH/ }));
    expect(dialog.queryByRole('checkbox', { name: NEW_SERVERS_BOX })).not.toBeInTheDocument();
    await user.click(dialog.getByRole('button', { name: 'Add account' }));
    await waitFor(() => expect(mutations(state)).toHaveLength(1));
    expect(sent(state)[0]).not.toHaveProperty('rescue');
  });

  it('is off for whoever may not install, and the account is added without it', async () => {
    const state = createMockState();
    const { user } = await open(state, { overrides: [mayNotInstall] });
    const dialog = await add(user);
    expect(box(dialog)).toBeDisabled();
    expect(box(dialog)).not.toBeChecked();
    await user.click(dialog.getByRole('button', { name: 'Add account' }));
    await waitFor(() => expect(mutations(state)).toHaveLength(1));
    expect(sent(state)).toEqual([{ enabled: true, rescue: { required: true } }]);
  });
});
