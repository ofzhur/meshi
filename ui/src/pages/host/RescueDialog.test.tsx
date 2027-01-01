// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { screen, waitFor, within } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { HostDetail, HostDisks, Permission, Session } from '../../api/types';
import { acquisitionSetting, looked, rescue } from '../../test/fixtures';
import { createMockState, mutations, syncAcquisition, type MockState } from '../../test/mockApi';
import { decideToKeep, mockDecision, mockPlan, noteDisks } from '../../test/mockDisks';
import { renderApp } from '../../test/render';

const ROBOT = 'robot-main-2345678';
const KEY = `default/${ROBOT}`;
const ANSWERS = [
  'Ask me after the look in the rescue system',
  'What the last look found may be erased',
  'An old system may be erased. Ask me about anything else',
  'Whatever is on them may be erased',
];

const hostOf = (state: MockState): HostDetail => state.hosts.find((h) => h.name === ROBOT)!;

/** worker-07, whose account requires the rescue system, with what a look found on its disks; null for one that nobody looked at. */
function pending(disks: Parameters<typeof looked>[0] | null): MockState {
  const state = createMockState();
  state.accounts.find((a) => a.name === 'robot-main')!.acquisition = acquisitionSetting({ enabled: true, enabledSince: '2026-12-10T10:00:00Z' }, { required: true });
  hostOf(state).acquisition = { state: 'acquired', message: '', arrival: '' };
  if (disks) {
    const { summary, answer } = looked(disks);
    hostOf(state).disks = summary;
    state.disks[KEY] = answer;
  }
  syncAcquisition(state, 'default', 'robot-main');
  return state;
}

/** Decides about its disks as somebody did before: to erase what the last look found. */
function decided(state: MockState, by = 'user:bob') {
  const kept = state.disks[KEY]!;
  const wish = { way: 'erase' as const };
  state.disks[KEY] = { ...kept, decision: { ...mockDecision(mockPlan(hostOf(state), kept, wish), wish, by, false, ''), survey: kept.survey!.hash }, resourceVersion: '9' };
  noteDisks(hostOf(state), state.disks[KEY]);
}

const holding = (...permissions: Permission[]) =>
  http.get('*/api/v1/session', () =>
    HttpResponse.json<Session>({
      principal: { name: 'token:admin', kind: 'Token', method: 'token', mfa: false, authTime: null },
      session: null,
      permissions: { '*': ['inventory.read', ...permissions] },
      roles: [],
    }),
  );

/** Opens the host's page, and there the dialog from the panel "Rescue system". */
async function open(state: MockState, opts: Parameters<typeof renderApp>[0] = {}) {
  const r = renderApp({ path: `/hosts/default/${ROBOT}`, state, ...opts });
  const panel = await screen.findByTestId('rescue-panel');
  await r.user.click(await within(panel).findByRole('button', { name: /^Make ready (for an install|again)…$/ }));
  const dialog = within(await screen.findByRole('dialog', { name: 'Make worker-07 ready for an install?' }));
  // What is known of the disks is there.
  if (hostOf(state).disks) await waitFor(() => expect(state.requests.some((q) => q.path === `/api/v1/hosts/${KEY}/disks`)).toBe(true));
  return {
    ...r,
    dialog,
    name: dialog.getByRole('textbox', { name: `Type the host's object name ${ROBOT} to confirm` }),
    confirm: dialog.getByRole('button', { name: 'Make ready' }),
  };
}

/** The changes that were asked for, in their order: the method, the path below the host, and the body. */
const asked = (state: MockState) => mutations(state).map((r) => [r.method, r.path.replace(`/api/v1/hosts/${KEY}`, ''), r.body]);
const MOVE = ['POST', '/actions', { action: 'acquire-rescue', confirm: ROBOT, params: { then: 'wait' } }];

// A day names its year once another year began.
beforeEach(() => void vi.useFakeTimers({ toFake: ['Date'], now: new Date('2026-12-17T12:00:00Z') }));
afterEach(() => void vi.useRealTimers());

describe('what may happen to the disks later', () => {
  it('says what the last look found, and decides nothing unless somebody says so', async () => {
    const state = pending('data');
    const { user, dialog, name, confirm } = await open(state);
    expect(dialog.getByTestId('disks-found')).toHaveTextContent(/^On its disks at the last look \(12 Dec 09:48, while running\): Debian 13, and a volume group "data" with 5 volumes, .+ used\.What is on them/);
    expect(dialog.getAllByRole('radio').map((r) => (r as HTMLInputElement).labels?.[0]?.textContent)).toEqual([
      'Start it from its disks again', 'Leave it in the rescue system, ready for an install', ...ANSWERS,
    ]);
    expect(dialog.getByRole('radio', { name: ANSWERS[0]! })).toBeChecked();
    expect(dialog.queryByTestId('disks-planned')).not.toBeInTheDocument();
    await user.click(dialog.getByText('What is on them'));
    expect(await dialog.findByTestId('disks-items')).toBeInTheDocument();
    await user.type(name, ROBOT);
    await user.click(confirm);
    expect(await screen.findByText('Move requested')).toBeInTheDocument();
    expect(asked(state)).toEqual([MOVE]);
  });

  it('saves the decision for exactly the look that it shows, and then asks for the move, under one name', async () => {
    const state = pending('data');
    const { user, dialog, name, confirm } = await open(state);
    await user.click(dialog.getByRole('radio', { name: ANSWERS[1]! }));
    const planned = await dialog.findByTestId('disks-planned');
    const want = mockPlan(hostOf(state), state.disks[KEY], { way: 'erase', allow: 'listed', volumes: [] });
    expect(want.gone.length).toBeGreaterThan(0);
    for (const item of want.gone.filter((i) => i.role === 'data')) expect(planned).toHaveTextContent(item.name);
    expect(planned).toHaveTextContent('The decision is saved first, and erases nothing by itself.');
    // Everything on the disks may go: nothing is lost by a reset, and nobody is asked for one.
    expect(dialog.queryByTestId('rescue-hard')).not.toBeInTheDocument();
    expect(asked(state)).toEqual([]);
    await user.type(name, ROBOT);
    await user.click(confirm);
    expect(await screen.findByText('Move requested')).toBeInTheDocument();
    expect(asked(state)).toEqual([
      ['PUT', '/disks/decision', { way: 'erase', allow: 'listed', volumes: [], hash: want.hash, resourceVersion: want.resourceVersion, free: false, confirm: ROBOT }],
      MOVE,
    ]);
  });

  it('frees the disks for others only where somebody ticks that', async () => {
    const state = pending('data');
    const { user, dialog, name, confirm } = await open(state);
    expect(dialog.queryByRole('checkbox', { name: /^Others may use/ })).not.toBeInTheDocument();
    await user.click(dialog.getByRole('radio', { name: ANSWERS[1]! }));
    await user.click(await dialog.findByRole('checkbox', { name: /^Others may use/ }));
    await dialog.findByTestId('disks-planned');
    await user.type(name, ROBOT);
    await user.click(confirm);
    await waitFor(() => expect(asked(state)).toHaveLength(2));
    expect(asked(state)[0]![2]).toMatchObject({ free: true });
  });

  it('offers for a server that nobody looked at what can be said without a look', async () => {
    const state = pending(null);
    const { user, dialog, name, confirm } = await open(state);
    expect(dialog.getByTestId('disks-found')).toHaveTextContent('Nobody has looked at its disks');
    const seen = dialog.getByRole('radio', { name: ANSWERS[1]! });
    expect(seen).toBeDisabled();
    expect(seen).toHaveAccessibleDescription('Nobody has looked at its disks yet.');
    await user.click(dialog.getByRole('radio', { name: ANSWERS[2]! }));
    await dialog.findByTestId('disks-planned');
    // What is there is not known: a reset may lose something.
    expect(dialog.getByTestId('rescue-hard')).toHaveAttribute('data-ask', 'may');
    await user.click(dialog.getByRole('radio', { name: ANSWERS[3]! }));
    await waitFor(() => expect(dialog.queryByTestId('rescue-hard')).not.toBeInTheDocument());
    await user.type(name, ROBOT);
    await user.click(confirm);
    await waitFor(() => expect(asked(state)).toHaveLength(2));
    expect(asked(state)[0]).toMatchObject(['PUT', '/disks/decision', { way: 'erase', allow: 'anything', confirm: ROBOT }]);
    expect(asked(state)[1]).toEqual(MOVE);
  });

  it('takes "an old system" for what the last look found where that is all there is, and not where there is more', async () => {
    const old = await open(pending('old-system'));
    const first = old.dialog.getByRole('radio', { name: ANSWERS[2]! });
    expect(first).toBeEnabled();
    expect(first).toHaveAccessibleDescription(/^The last look found an old system and nothing else\./);
    old.unmount();
    const { dialog } = await open(pending('data'));
    const radio = dialog.getByRole('radio', { name: ANSWERS[2]! });
    expect(radio).toBeDisabled();
    expect(radio).toHaveAccessibleDescription('The last look found more than an old system.');
    expect(dialog.getByRole('radio', { name: ANSWERS[3]! })).toHaveAccessibleDescription('Its disks were looked at: what that look found may be erased, and no more.');
  });

  it('says to whoever may not decide what is left, and lets them move the server', async () => {
    const state = pending('data');
    const { user, dialog, name, confirm } = await open(state, { overrides: [holding('hosts.operate', 'hosts.update')] });
    expect(dialog.getByRole('radio', { name: ANSWERS[0]! })).toBeEnabled();
    for (const label of ANSWERS.slice(1)) expect(dialog.getByRole('radio', { name: label })).toBeDisabled();
    expect(dialog.getByTestId('disk-answers-needs')).toHaveTextContent('Deciding needs the right to install. You may move the server; somebody with that right decides about its disks then.');
    await user.type(name, ROBOT);
    await user.click(confirm);
    await waitFor(() => expect(asked(state)).toEqual([MOVE]));
  });

  it('asks nothing where the disks look empty, or somebody decided already', async () => {
    const empty = await open(pending('empty'));
    expect(empty.dialog.getByTestId('disks-found')).toHaveTextContent('they look empty. There is nothing to decide.');
    expect(empty.dialog.queryByTestId('disk-answers')).not.toBeInTheDocument();
    empty.unmount();
    const state = pending('data');
    decided(state);
    const { user, dialog, name, confirm } = await open(state);
    expect(await dialog.findByTestId('disks-decided')).toHaveTextContent(/^Decided: erase everything\. bob, .+ It stays as it is: change it in the panel What happens to its disks\.$/);
    expect(dialog.queryByTestId('disk-answers')).not.toBeInTheDocument();
    expect(dialog.queryByTestId('rescue-hard')).not.toBeInTheDocument();
    await user.type(name, ROBOT);
    await user.click(confirm);
    await waitFor(() => expect(asked(state)).toEqual([MOVE]));
  });

  it('says of a decision that does not hold any more what it was, and that this one replaces it', async () => {
    const state = pending('data');
    decided(state);
    const kept = state.disks[KEY]!;
    kept.decision!.way = 'keep';
    kept.lastCheck = { at: '2026-12-13T08:00:00Z', result: 'Different', decision: kept.decision!.hash, differences: ['data/mail (40 GB) is new'], operationID: '', survey: '', plan: '' };
    noteDisks(hostOf(state), kept);
    const { user, dialog } = await open(state);
    const past = await dialog.findByTestId('disks-past');
    expect(past).toHaveTextContent(/^bob decided on .+: keep the data, replace the system\. That does not hold any more \(.+data\/mail \(40 GB\) is new\)\. Nothing replaces it here\.$/);
    await user.click(dialog.getByRole('radio', { name: ANSWERS[1]! }));
    expect(past).toHaveTextContent(/What is decided here replaces it\.$/);
  });

  it('knows a decision that the host does not say yet', async () => {
    const state = pending(null);
    state.disks[KEY] = { ...looked('data').answer };
    decided(state);
    hostOf(state).disks = null;
    hostOf(state).conditions = hostOf(state).conditions.filter((c) => c.type !== 'DisksFree');
    const { dialog } = await open(state);
    expect(await dialog.findByTestId('disks-decided')).toHaveTextContent(/^Decided: erase everything\. bob, /);
    expect(dialog.queryByTestId('disk-answers')).not.toBeInTheDocument();
  });

  it('does not ask about the disks of a server that starts from them again', async () => {
    const { user, dialog } = await open(pending('data'));
    await user.click(dialog.getByRole('radio', { name: 'Start it from its disks again' }));
    expect(dialog.queryByTestId('disk-answers')).not.toBeInTheDocument();
    expect(dialog.queryByTestId('disks-found')).not.toBeInTheDocument();
  });
});

describe('when something is refused', () => {
  it('moves no server whose decision was refused, and says why', async () => {
    const state = pending('data');
    const { user, dialog, name, confirm } = await open(state);
    await user.click(dialog.getByRole('radio', { name: ANSWERS[1]! }));
    await dialog.findByTestId('disks-planned');
    await user.type(name, ROBOT);
    // Somebody looked at the disks meanwhile, and this page does not know it yet.
    state.disks[KEY] = { ...state.disks[KEY]!, resourceVersion: '99' };
    await user.click(confirm);
    const alert = await dialog.findByText(/^The decision about its disks: It was refused: /);
    expect(alert).toHaveTextContent(/Nothing was changed\. The server was not moved\.$/);
    expect(asked(state).map((r) => r[0])).toEqual(['PUT']);
    expect(state.disks[KEY].decision).toBeNull();
  });

  it('says that the decision holds where only the move was refused, and asks for that alone the next time', async () => {
    const state = pending('data');
    let refuse = true;
    const { user, dialog, name, confirm } = await open(state, {
      overrides: [
        http.post(`*/api/v1/hosts/${KEY}/actions`, () =>
          refuse ? HttpResponse.json({ error: { code: 'conflict', message: 'another operation came first' } }, { status: 409 }) : undefined,
        ),
      ],
    });
    await user.click(dialog.getByRole('radio', { name: ANSWERS[1]! }));
    await dialog.findByTestId('disks-planned');
    await user.type(name, ROBOT);
    await user.click(confirm);
    const alert = await dialog.findByText(/^Acquire through rescue was refused: /);
    expect(alert).toHaveTextContent('another operation came first. What you decided about its disks is saved, and holds. It starts nothing.');
    // The decision is said as one that is there, and the name is asked for once more.
    expect(await dialog.findByTestId('disks-decided')).toBeInTheDocument();
    expect(dialog.queryByTestId('disk-answers')).not.toBeInTheDocument();
    refuse = false;
    await user.clear(name);
    await user.type(name, ROBOT);
    await user.click(confirm);
    expect(await screen.findByText('Move requested')).toBeInTheDocument();
    expect(asked(state).map((r) => r[1])).toEqual(['/disks/decision', '/actions']);
  });

  it('does not say that a move was refused whose answer was lost', async () => {
    const state = pending('data');
    const { user, dialog, name, confirm } = await open(state, {
      overrides: [http.post(`*/api/v1/hosts/${KEY}/actions`, () => new HttpResponse('Bad gateway', { status: 502 }))],
    });
    await user.click(dialog.getByRole('radio', { name: ANSWERS[1]! }));
    await dialog.findByTestId('disks-planned');
    await user.type(name, ROBOT);
    const reads = () => state.requests.filter((r) => r.path === `/api/v1/hosts/${KEY}`).length;
    const before = reads();
    await user.click(confirm);
    const alert = await dialog.findByText(/^Acquire through rescue: No good answer came: /);
    expect(alert).toHaveTextContent('What you decided about its disks is saved, and holds. The server may move all the same. Look at the host before you ask again.');
    expect(alert).not.toHaveTextContent('refused');
    // The host says whether it moves.
    await waitFor(() => expect(reads()).toBeGreaterThan(before));
  });

  it('stays open where its decision takes away the button that opened it, and says that the move was refused', async () => {
    const state = pending(null);
    const { user } = renderApp({
      path: `/hosts/default/${ROBOT}`,
      state,
      overrides: [http.post(`*/api/v1/hosts/${KEY}/actions`, () => HttpResponse.json({ error: { code: 'conflict', message: 'another operation came first' } }, { status: 409 }))],
    });
    const panel = await screen.findByTestId('disks-panel');
    await user.click(await within(panel).findByRole('button', { name: 'Look through the rescue system…' }));
    const dialog = within(await screen.findByRole('dialog', { name: 'Acquire worker-07 through the rescue system?' }));
    await user.click(dialog.getByRole('radio', { name: 'Leave it in the rescue system, ready for an install' }));
    await waitFor(() => expect(dialog.getByRole('radio', { name: ANSWERS[3]! })).toBeEnabled());
    await user.click(dialog.getByRole('radio', { name: ANSWERS[3]! }));
    await dialog.findByTestId('disks-planned');
    await user.type(dialog.getByRole('textbox', { name: /^Type the host's object name/ }), ROBOT);
    await user.click(dialog.getByRole('button', { name: 'Acquire through rescue' }));
    // The host has something to say of its disks now, and the panel no such button.
    await waitFor(() => expect(within(panel).queryByText('Look through the rescue system…')).not.toBeInTheDocument());
    expect(screen.getByText(/^Acquire through rescue was refused: another operation came first\. What you decided about its disks is saved, and holds\./)).toBeInTheDocument();
    expect(state.disks[KEY]?.decision?.allow).toBe('anything');
  });

  it('gives no answer that does not hold any more, and asks for the name again', async () => {
    const state = pending(null);
    const { user, dialog, name, confirm, queryClient } = await open(state);
    await user.click(dialog.getByRole('radio', { name: ANSWERS[2]! }));
    await dialog.findByTestId('disks-planned');
    await user.type(name, ROBOT);
    expect(confirm).toBeEnabled();
    const { summary, answer } = looked('data');
    hostOf(state).disks = summary;
    state.disks[KEY] = answer;
    await queryClient.invalidateQueries();
    await waitFor(() => expect(dialog.getByTestId('disks-found')).toHaveTextContent(/^On its disks at the last look/));
    // An old system is not all that is there: that is asked about after the look, as the dialog says.
    expect(dialog.getByRole('radio', { name: ANSWERS[2]! })).toBeDisabled();
    expect(dialog.getByRole('radio', { name: ANSWERS[0]! })).toBeChecked();
    expect(name).toHaveValue('');
    await user.type(name, ROBOT);
    await user.click(confirm);
    await waitFor(() => expect(asked(state)).toEqual([MOVE]));
  });

  it('asks for the name again where the server comes to its restart in another way', async () => {
    const state = pending('data');
    const { user, dialog, name, confirm, queryClient } = await open(state);
    await user.click(dialog.getByRole('radio', { name: ANSWERS[1]! }));
    await dialog.findByTestId('disks-planned');
    await user.type(name, ROBOT);
    expect(confirm).toBeEnabled();
    hostOf(state).power = 'unknown';
    await queryClient.invalidateQueries();
    await waitFor(() => expect(dialog.getByTestId('rescue-steps')).toHaveTextContent(/resets it into the rescue system without a shutdown/));
    expect(name).toHaveValue('');
    expect(confirm).toBeDisabled();
  });

  it('asks for the name again where an install that keeps the data cannot start there any more', async () => {
    const state = pending('keep');
    const h = hostOf(state);
    const silent = (clean: boolean | null) => {
      h.rescue = rescue({ state: 'NoAnswer', message: "nothing answers there: it may be off, or out of meshi's reach", clean });
      decideToKeep(state, h);
    };
    silent(true);
    const { user, dialog, name, confirm, queryClient } = await open(state);
    // Nobody sees what runs there: that it shuts down for the move is not enough.
    expect(await dialog.findByTestId('then-decide')).toHaveTextContent(
      'After a move one can start there if that system is found again, or if meshi finds its old system by the host key, and that shuts down for it.',
    );
    expect(dialog.getByTestId('then-decide')).not.toHaveTextContent('the server shuts down for it');
    // A reset can be allowed here, and what that means for the data stands above it.
    expect(dialog.getByTestId('then-decide')).toHaveTextContent('Otherwise, or where the old system is reset, it has to start from its disks once more before the install.');
    expect(dialog.getByRole('checkbox', { name: /^Reset it if it does not shut down/ })).not.toBeChecked();
    await user.type(name, ROBOT);
    expect(confirm).toBeEnabled();
    silent(null);
    await queryClient.invalidateQueries();
    await waitFor(() => expect(dialog.getByTestId('then-decide')).toHaveTextContent('an install cannot start in the rescue system: nobody knows whether its old system was shut down cleanly'));
    expect(name).toHaveValue('');
    expect(confirm).toBeDisabled();
  });

  it('asks for the name again where the look changes while it is open', async () => {
    const state = pending('data');
    const { user, dialog, name, confirm, queryClient } = await open(state);
    await user.click(dialog.getByRole('radio', { name: ANSWERS[1]! }));
    await dialog.findByTestId('disks-planned');
    await user.type(name, ROBOT);
    expect(confirm).toBeEnabled();
    const { summary, answer } = looked('mixed');
    const next: HostDisks = { ...answer, resourceVersion: '99', survey: { ...answer.survey!, hash: 'e'.repeat(64) } };
    state.disks[KEY] = next;
    hostOf(state).disks = { ...summary, at: '2026-12-12T11:00:00Z' };
    await queryClient.invalidateQueries();
    expect(await dialog.findByText('What it says above has changed since you typed that. Read it again, and type it once more.')).toBeInTheDocument();
    expect(name).toHaveValue('');
    expect(confirm).toBeDisabled();
    expect(asked(state)).toEqual([]);
  });
});
