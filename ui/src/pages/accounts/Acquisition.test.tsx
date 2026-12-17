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
    const box = within(dialog).getByRole('checkbox', { name: BOX });
    expect(box).toBeChecked();
    expect(box).toHaveAccessibleDescription(/logs in to each new host by itself, whatever Inspect automatically says/);
    expect(box).toHaveAccessibleDescription(/stay Available; the others wait/);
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
