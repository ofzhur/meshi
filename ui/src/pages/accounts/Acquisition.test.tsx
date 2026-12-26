// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { screen, waitFor, within } from '@testing-library/react';
import type { UserEvent } from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';
import { describe, expect, it } from 'vitest';
import type { Account } from '../../api/types';
import { info } from '../../test/fixtures';
import { createMockState, mutations, syncAcquisition, type MockState } from '../../test/mockApi';
import { renderApp } from '../../test/render';
import { RESCUE_BOX } from './RescueFields';

const BOX = 'Acquire hosts before they are Available';

async function openAccounts(opts: Parameters<typeof renderApp>[0] = {}) {
  const r = renderApp({ path: '/accounts', ...opts });
  await waitFor(() => expect(screen.getAllByTestId('account-card').length).toBeGreaterThan(0));
  return r;
}

const card = (name: string) => screen.getByRole('region', { name: `Account ${name}` });

/** Opens the add dialog at a Cloud account's settings, its name and token filled in. */
async function startAdd(user: UserEvent, name: string) {
  await user.click(screen.getByRole('button', { name: 'Add account' }));
  const dialog = await screen.findByRole('dialog', { name: 'Add an ISP account' });
  await user.click(await within(dialog).findByRole('radio', { name: /Hetzner Cloud/ }));
  await user.click(within(dialog).getByRole('button', { name: 'Next' }));
  await user.type(within(dialog).getByLabelText(/^Name\*?$/), name);
  await user.type(within(dialog).getByLabelText(/API token/), 'example-token');
  return dialog;
}

async function edit(user: UserEvent, name: string) {
  await user.click(within(card(name)).getByRole('button', { name: 'Edit' }));
  return screen.getByRole('dialog', { name: `Edit ${name}` });
}

const accountIn = (state: MockState, name: string): Account => state.accounts.find((a) => a.name === name)!;

/** A state whose cloud-main has acquisition on, with one host that waits and one Available before. */
function withAcquisition(): MockState {
  const state = createMockState();
  const a = accountIn(state, 'cloud-main');
  a.acquisition = { enabled: true, enabledSince: null, notAcquired: 0 };
  syncAcquisition(state, 'default', 'cloud-main');
  return state;
}

describe('the acquisition setting of a new account', () => {
  it("starts as the server's default says, and is sent as the form shows it", async () => {
    const state = createMockState();
    const { user } = await openAccounts({ state });
    const dialog = await startAdd(user, 'cloud-new');
    // It has a box of its own only where the servers are not to wait in the rescue system, which takes it along.
    expect(within(dialog).getByRole('checkbox', { name: RESCUE_BOX })).toBeChecked();
    expect(within(dialog).queryByRole('checkbox', { name: BOX })).not.toBeInTheDocument();
    await user.click(within(dialog).getByRole('checkbox', { name: RESCUE_BOX }));
    const box = within(dialog).getByRole('checkbox', { name: BOX });
    expect(box).toBeChecked();
    expect(box).toHaveAccessibleDescription(
      /^Servers that are there now stay as they are, and meshi does not log in to them by itself: look at each one, then take it or leave it alone\. meshi logs in to each server that comes later by itself, whatever Inspect automatically says/,
    );
    // A new account has no hosts yet.
    expect(box).not.toHaveAccessibleDescription(/stay Available/);
    expect(box).not.toHaveAccessibleDescription(/until someone accepts them/);

    // Without SSH settings nobody logs in.
    await user.click(within(dialog).getByRole('checkbox', { name: /Inspect hardware over SSH/ }));
    expect(box).toHaveAccessibleDescription(/Hosts wait until someone accepts them/);

    await user.click(box);
    expect(box).not.toHaveAccessibleDescription(/Hosts wait until someone accepts them/);
    await user.click(within(dialog).getByRole('button', { name: 'Add account' }));
    await screen.findByText('Account added');
    expect(mutations(state)[0]?.body).toMatchObject({ name: 'cloud-new', acquisition: { enabled: false } });
    await waitFor(() => expect(within(card('cloud-new')).getByTestId('account-acquisition')).toHaveTextContent('Acquisition: off'));
  });

  it('starts off where the server leaves it off', async () => {
    const state = createMockState();
    const { user } = await openAccounts({
      state,
      overrides: [http.get('*/api/v1/info', () => HttpResponse.json({ ...info(), acquisitionDefault: false }))],
    });
    const dialog = await startAdd(user, 'cloud-new');
    expect(within(dialog).getByRole('checkbox', { name: RESCUE_BOX })).not.toBeChecked();
    const box = within(dialog).getByRole('checkbox', { name: BOX });
    expect(box).not.toBeChecked();
    await user.click(box);
    await user.click(within(dialog).getByRole('button', { name: 'Add account' }));
    await screen.findByText('Account added');
    expect(mutations(state)[0]?.body).toMatchObject({ acquisition: { enabled: true } });
    await waitFor(() => expect(within(card('cloud-new')).getByTestId('account-acquisition')).toHaveTextContent('Acquisition: on'));
  });
});

describe('the acquisition setting of an account', () => {
  it('turns on, and leaves the rest of the account alone', async () => {
    const state = createMockState();
    const { user } = await openAccounts({ state });
    const dialog = await edit(user, 'robot-main');
    const box = within(dialog).getByRole('checkbox', { name: BOX });
    expect(box).not.toBeChecked();
    expect(box).not.toHaveAccessibleDescription(/Turned off/);
    expect(box).toHaveAccessibleDescription(/meshi does not log in to them by itself.*stay Available; the others wait.*each server that comes later/);
    await user.click(box);
    expect(box).not.toHaveAccessibleDescription(/until someone accepts them/);
    // Inspection taken away by the same save: nobody logs in.
    await user.click(within(dialog).getByRole('radio', { name: 'Remove' }));
    expect(box).toHaveAccessibleDescription(/Hosts wait until someone accepts them/);
    await user.click(within(dialog).getByRole('radio', { name: 'Keep' }));
    await user.click(within(dialog).getByRole('button', { name: 'Save' }));
    await screen.findByText('Account saved');
    expect(mutations(state)).toEqual([
      { method: 'PATCH', path: '/api/v1/accounts/default/robot-main', body: { acquisition: { enabled: true } } },
    ]);
  });

  it('turns off, saying what becomes of the hosts that wait', async () => {
    const state = withAcquisition();
    const { user } = await openAccounts({ state });
    const dialog = await edit(user, 'cloud-main');
    const box = within(dialog).getByRole('checkbox', { name: BOX });
    expect(box).toBeChecked();
    expect(box).toHaveAccessibleDescription(/Hosts wait until someone accepts them/);
    // What happens as it is turned on is over, and an account of long ago has no servers that were left to people.
    expect(box).not.toHaveAccessibleDescription(/that are there now/);
    await user.click(box);
    expect(box).toHaveAccessibleDescription(/the hosts that wait become Available.*The records stay/);
    await user.click(within(dialog).getByRole('button', { name: 'Save' }));
    await screen.findByText('Account saved');
    expect(mutations(state)[0]?.body).toEqual({ acquisition: { enabled: false } });
  });

  it('is not sent when it did not change', async () => {
    const state = withAcquisition();
    const { user } = await openAccounts({ state });
    const dialog = await edit(user, 'cloud-main');
    await user.type(within(dialog).getByLabelText('Description'), 'staging');
    await user.click(within(dialog).getByRole('button', { name: 'Save' }));
    await screen.findByText('Account saved');
    expect(mutations(state)[0]?.body).toEqual({ description: 'staging' });
  });
});

describe('what an account says of the servers it lists already', () => {
  const BY_ITSELF = /Inspect automatically/;
  const OLD_ONES = /Not the servers that were there when acquisition was turned on: somebody looks at them first/;

  it('says in the add form, and before acquisition is turned on, that those are not inspected automatically', async () => {
    const { user } = await openAccounts();
    const add = await startAdd(user, 'cloud-new');
    expect(within(add).getByRole('checkbox', { name: BY_ITSELF })).toHaveAccessibleName(OLD_ONES);
    await user.click(within(add).getByRole('button', { name: 'Cancel' }));
    const dialog = await edit(user, 'robot-main');
    await user.click(within(dialog).getByRole('radio', { name: 'Change' }));
    expect(within(dialog).getByRole('checkbox', { name: BY_ITSELF })).toHaveAccessibleName(OLD_ONES);
  });

  it('does not say it of an account whose acquisition is on already: it may be from before meshi left them to people', async () => {
    const { user } = await openAccounts({ state: withAcquisition() });
    const dialog = await edit(user, 'cloud-main');
    await user.click(within(dialog).getByRole('radio', { name: 'Set up' }));
    const box = within(dialog).getByRole('checkbox', { name: BY_ITSELF });
    expect(box).not.toHaveAccessibleName(OLD_ONES);
    expect(box).toHaveAccessibleName(/Not those that wait for somebody to look at them first/);
  });

  it('says that the servers of other credentials count as new, where meshi logs in to those', async () => {
    const said = /Servers that only the new credentials list count as new: meshi logs in to them by itself/;
    const { user } = await openAccounts({ state: withAcquisition() });
    const on = await edit(user, 'cloud-main');
    expect(on).toHaveTextContent(said);
    await user.click(within(on).getByRole('button', { name: 'Cancel' }));
    const off = await edit(user, 'robot-main');
    expect(off).not.toHaveTextContent(said);
  });
});

describe("the account card's count of hosts not acquired", () => {
  it('links to them', async () => {
    await openAccounts({ state: withAcquisition() });
    const link = within(card('cloud-main')).getByTestId('not-acquired');
    expect(link).toHaveTextContent('1 not acquired');
    expect(link).toHaveAttribute('href', '/?namespace=default&account=cloud-main&acquisition=waiting,inProgress,failed,ruledOut');
    expect(within(card('cloud-main')).getByTestId('account-acquisition')).toHaveTextContent('Acquisition: on');
    expect(within(card('robot-main')).queryByTestId('not-acquired')).not.toBeInTheDocument();
    expect(within(card('robot-main')).getByTestId('account-acquisition')).toHaveTextContent('Acquisition: off');
  });
});
