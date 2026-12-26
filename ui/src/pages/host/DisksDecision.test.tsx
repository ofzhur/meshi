// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import type { DiskPlanRequest, HostDetail } from '../../api/types';
import { installEntry, looked } from '../../test/fixtures';
import { mockDecision, mockPlan, noteDisks } from '../../test/mockDisks';
import { createMockState, VIEWER_TOKEN, type MockState } from '../../test/mockApi';
import { renderApp } from '../../test/render';

const ROBOT = 'robot-main-2345678';
const KEY = `default/${ROBOT}`;

const hostOf = (state: MockState): HostDetail => state.hosts.find((h) => h.name === ROBOT) as HostDetail;

/** A state in which meshi looked at the robot host's disks, and nobody decided. */
function lookedState(server: Parameters<typeof looked>[0] = 'data'): MockState {
  const state = createMockState();
  const { summary, answer } = looked(server);
  hostOf(state).disks = summary;
  state.disks[KEY] = { ...answer, host: ROBOT, resourceVersion: '1' };
  noteDisks(hostOf(state), state.disks[KEY]);
  return state;
}

/** As if anna had decided on the API: the decision of a wish, stored. */
function decided(state: MockState, wish: DiskPlanRequest, by = 'user:anna', free = false) {
  const kept = state.disks[KEY]!;
  const plan = mockPlan(hostOf(state), kept, wish);
  kept.decision = { ...mockDecision(plan, wish, by, free, ''), survey: kept.survey?.hash ?? '' };
  kept.resourceVersion = String(Number(kept.resourceVersion) + 1);
  noteDisks(hostOf(state), kept);
}

async function openPanel(state: MockState, opts: Parameters<typeof renderApp>[0] = {}) {
  const r = renderApp({ path: `/hosts/default/${ROBOT}`, state, ...opts });
  const panel = await screen.findByTestId('disks-decision');
  return { ...r, panel: within(panel), element: panel };
}

const SAVE = /^(Save the decision|They may be erased)$/;

describe('what happens to the disks', () => {
  it('preselects nothing where there is data', async () => {
    const { panel } = await openPanel(lookedState('data'));
    expect(await panel.findByText('What should happen to it?')).toBeInTheDocument();
    for (const r of panel.getAllByRole('radio')) expect(r).not.toBeChecked();
    expect(panel.getByText('All 3 disks. 7 things are lost, about 772 GB.')).toBeInTheDocument();
    expect(panel.queryByRole('button', { name: SAVE })).not.toBeInTheDocument();
  });

  it('preselects erasing everything for an old system only: one click saves', async () => {
    const { panel, user, state } = await openPanel(lookedState('old-system'));
    expect(await panel.findByRole('radio', { name: /Erase everything and start over/ })).toBeChecked();
    const save = await panel.findByRole('button', { name: 'Save the decision' });
    await waitFor(() => expect(save).toBeEnabled());
    expect(within(panel.getByTestId('decision-gone')).getByText('Debian 12 on nvme0n1p3 on S4GENA0M200001, 3.1 GB used')).toBeInTheDocument();
    await user.click(save);
    expect(await panel.findByTestId('decision-line')).toHaveTextContent(/^Decided: erase everything\. token:admin, \d+ \w+ \d\d:\d\d\.$/);
    expect(panel.getByText('It starts nothing.')).toBeInTheDocument();
    const kept = state.disks[KEY]!.decision!;
    expect(kept.way).toBe('erase');
    expect(kept.free).toBe(false);
    expect(state.requests.filter((r) => r.method === 'PUT').map((r) => Object.keys(r.body as object).sort())).toEqual([
      ['allow', 'free', 'hash', 'resourceVersion', 'volumes', 'way'],
    ]);
  });

  it('has nothing to decide for disks that look empty, unless asked', async () => {
    const { panel, user } = await openPanel(lookedState('empty'));
    expect(await panel.findByText('Nothing to decide: its disks look empty.')).toBeInTheDocument();
    expect(panel.queryByRole('radio')).not.toBeInTheDocument();
    await user.click(panel.getByRole('button', { name: 'Decide anyway' }));
    expect(panel.getByRole('radio', { name: /Erase everything/ })).not.toBeChecked();
  });

  it('decides without a look, the third choice with the name', async () => {
    const state = createMockState();
    const { panel, user } = await openPanel(state);
    await user.click(await panel.findByRole('button', { name: 'Decide without looking…' }));
    const blind = within(panel.getByTestId('decision-blind'));
    expect(blind.getByText(/The server is looked at when it is installed, before anything is written\. Install only if/)).toBeInTheDocument();
    expect(blind.getByText('If it is not so, nothing is written and the server starts its old system again.')).toBeInTheDocument();
    expect(blind.getByRole('radio', { name: 'it is blank' })).toBeChecked();
    await waitFor(() => expect(blind.getByRole('button', { name: 'Save the decision' })).toBeEnabled());
    expect(blind.queryByLabelText(/Type .* to confirm/)).not.toBeInTheDocument();
    await user.click(blind.getByRole('radio', { name: /whatever is on it/ }));
    const name = await blind.findByLabelText(`Type ${ROBOT} to confirm`);
    expect(blind.getByRole('button', { name: 'Save the decision' })).toBeDisabled();
    await user.type(name, ROBOT);
    await user.click(blind.getByRole('button', { name: 'Save the decision' }));
    expect(await panel.findByTestId('decision-line')).toHaveTextContent('Decided: without a look, whatever is on it may be lost.');
    expect(state.disks[KEY]?.decision?.allow).toBe('anything');
  });

  it('shows a decision without a look before the host says anything of its disks, and takes it back', async () => {
    // the host controller has not written the host's summary yet
    const state = createMockState();
    state.decisionUnnoted = true;
    const { panel, user } = await openPanel(state);
    await user.click(await panel.findByRole('button', { name: 'Decide without looking…' }));
    const blind = within(panel.getByTestId('decision-blind'));
    await waitFor(() => expect(blind.getByRole('button', { name: 'Save the decision' })).toBeEnabled());
    await user.click(blind.getByRole('button', { name: 'Save the decision' }));
    expect(await panel.findByTestId('decision-line')).toHaveTextContent(/^Decided: without a look, only if it is blank\./);
    expect(hostOf(state).disks).toBeNull();
    await user.click(panel.getByRole('button', { name: 'Take back' }));
    expect(await panel.findByRole('button', { name: 'Decide without looking…' })).toBeInTheDocument();
    expect(panel.queryByTestId('decision-line')).not.toBeInTheDocument();
    expect(state.disks[KEY]?.decision).toBeNull();
    expect(state.requests.find((r) => r.method === 'DELETE')?.path).toMatch(/\/disks\/decision\?resourceVersion=1$/);
  });

  it('asks for the plan again when what is kept changed, and saves that one', async () => {
    const { panel, user, state } = await openPanel(lookedState('old-system'));
    const save = await panel.findByRole('button', { name: 'Save the decision' });
    await waitFor(() => expect(save).toBeEnabled());
    // a look between the plan and the save: another copy of the same disks
    const kept = state.disks[KEY]!;
    kept.survey = { ...kept.survey!, at: new Date(Date.now() + 60_000).toISOString() };
    kept.resourceVersion = '7';
    await user.click(save);
    expect(await panel.findByTestId('decision-error')).toHaveTextContent(/since you opened this/);
    const again = await panel.findByRole('button', { name: 'Save the decision' });
    await waitFor(() => expect(again).toBeEnabled());
    await user.click(again);
    expect(await panel.findByTestId('decision-line')).toHaveTextContent(/^Decided: erase everything\./);
    expect(state.requests.filter((r) => r.method === 'PUT').map((r) => (r.body as { resourceVersion: string }).resourceVersion)).toEqual(['1', '7']);
  });
});

describe('disk by disk', () => {
  afterEach(() => void vi.useRealTimers());

  it('leaves the disks with data, says the problems at the disk, and solves a split group with one click', async () => {
    const { panel, user } = await openPanel(lookedState('data'));
    await user.click(await panel.findByRole('radio', { name: 'Choose disk by disk' }));
    const disks = panel.getAllByTestId('decision-disk');
    expect(disks).toHaveLength(3);
    for (const d of disks) expect(within(d).getByRole('radio', { name: 'Leave as it is' })).toBeChecked();
    expect(within(disks[0]!).getByText('It stays as it is, and the new system does not mount it.')).toBeInTheDocument();
    expect(await panel.findByText('choose at least one disk for the new system')).toBeInTheDocument();

    await user.click(within(disks[0]!).getByRole('radio', { name: 'New system' }));
    const problems = await within(disks[1]!).findAllByText(/lies on nvme0n1 and nvme1n1: choose the same for both/);
    expect(problems.map((p) => p.textContent)).toEqual([
      '"md0" lies on nvme0n1 and nvme1n1: choose the same for both',
      '"md1" lies on nvme0n1 and nvme1n1: choose the same for both',
    ]);
    expect(problems[0]!.tagName).toBe('BDI');
    await user.click(within(disks[1]!).getAllByRole('button', { name: 'Do that' })[0]!);
    expect(within(disks[1]!).getByRole('radio', { name: 'New system' })).toBeChecked();
    await waitFor(() => expect(panel.queryAllByTestId('decision-problem')).toHaveLength(0));
    await waitFor(() => expect(panel.getByRole('button', { name: 'Save the decision' })).toBeEnabled());
    expect(within(panel.getByTestId('decision-stays')).getByText('data/pg')).toBeInTheDocument();
    expect(within(panel.getByTestId('decision-gone')).getByText('md1')).toBeInTheDocument();
  });

  it('warns of an old system that stays, and erases it too', async () => {
    const { panel, user } = await openPanel(lookedState('old-system'));
    await user.click(await panel.findByRole('radio', { name: 'Choose disk by disk' }));
    // The old system's disk has no data: no choice is preselected.
    const disk = panel.getAllByTestId('decision-disk')[0]!;
    expect(within(disk).getByRole('radio', { name: 'Leave as it is' })).not.toBeChecked();
    expect(await panel.findByText(/^say what happens to/)).toBeInTheDocument();
  });

  it('asks the plan once the changes stop, one request at a time', async () => {
    const { panel, user, state } = await openPanel(lookedState('data'));
    await user.click(await panel.findByRole('radio', { name: 'Choose disk by disk' }));
    // the plan of this way, before the changes
    expect(await panel.findByText('choose at least one disk for the new system')).toBeInTheDocument();
    const disks = panel.getAllByTestId('decision-disk');
    const choose = (disk: number, name: string) => fireEvent.click(within(disks[disk]!).getByRole('radio', { name }));
    const plans = () => state.requests.filter((r) => r.method === 'POST' && r.path.endsWith('/disks/plan')).map((r) => (r.body as DiskPlanRequest).disks?.map((d) => d.use));
    const before = plans().length;

    // The test moves the clock, and no answer comes in until it is the real one again.
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] });
    choose(0, 'New system');
    vi.advanceTimersByTime(299);
    choose(1, 'New system');
    vi.advanceTimersByTime(300); // asks
    choose(2, 'New system');
    vi.advanceTimersByTime(300); // waits for that answer
    choose(2, 'Erase');
    vi.advanceTimersByTime(300); // takes its place
    vi.useRealTimers();

    await waitFor(() => expect(panel.getByRole('button', { name: 'Save the decision' })).toBeEnabled());
    expect(plans().slice(before)).toEqual([
      ['system', 'system', 'leave'],
      ['system', 'system', 'erase'],
    ]);
  });
});

describe('who may use it next', () => {
  it('needs the name typed to free the server where something is lost, and says so on the button', async () => {
    const { panel, user, state } = await openPanel(lookedState('data'));
    await user.click(await panel.findByRole('radio', { name: /Erase everything/ }));
    await waitFor(() => expect(panel.getByRole('button', { name: 'Save the decision' })).toBeEnabled());
    expect(panel.queryByLabelText(/Type .* to confirm/)).not.toBeInTheDocument();
    await user.click(panel.getByRole('checkbox', { name: 'Others may use this server without asking again' }));
    const name = await panel.findByLabelText(`Type ${ROBOT} to confirm`);
    const button = panel.getByRole('button', { name: 'They may be erased' });
    expect(button).toBeDisabled();
    await user.type(name, 'worker-07');
    expect(button).toBeDisabled();
    await user.clear(name);
    await user.type(name, ROBOT);
    await user.click(button);
    expect(await panel.findByTestId('decision-free')).toHaveTextContent('Others may use this server without asking again.');
    expect(state.disks[KEY]?.decision?.free).toBe(true);
    expect(hostOf(state).disks?.free?.reason).toBe('Freed');
  });

  it('needs no name to free a server that loses an old system only', async () => {
    const { panel, user } = await openPanel(lookedState('old-system'));
    await user.click(await panel.findByRole('checkbox', { name: 'Others may use this server without asking again' }));
    await waitFor(() => expect(panel.getByRole('button', { name: 'Save the decision' })).toBeEnabled());
    expect(panel.queryByLabelText(/Type .* to confirm/)).not.toBeInTheDocument();
  });
});

describe('a decision', () => {
  it('says who decided, until when, and that it starts nothing; it is changed or taken back', async () => {
    const state = lookedState('data');
    decided(state, { way: 'erase' });
    const { panel, user } = await openPanel(state);
    const line = await panel.findByTestId('decision-line');
    expect(line).toHaveTextContent(/^Decided: erase everything\. anna, \d+ \w+ \d\d:\d\d\. Until \d+ \w+( \d{4})?\.$/);
    expect(panel.getByText('It starts nothing.')).toBeInTheDocument();
    await user.click(panel.getByRole('button', { name: 'Change…' }));
    expect(panel.getByRole('radio', { name: /Erase everything/ })).toBeInTheDocument();
    expect(panel.queryByRole('radio', { name: /Leave this server alone/ })).not.toBeInTheDocument();
    await user.click(panel.getByRole('button', { name: 'Keep the decision as it is' }));
    expect(panel.getByTestId('decision-line')).toBeInTheDocument();
  });

  it('is taken back with the version that was read', async () => {
    const state = lookedState('data');
    decided(state, { way: 'erase' });
    const { panel, user } = await openPanel(state);
    await user.click(await panel.findByRole('button', { name: 'Take back' }));
    expect(await panel.findByText('What should happen to it?')).toBeInTheDocument();
    expect(state.disks[KEY]?.decision).toBeNull();
    expect(state.requests.find((r) => r.method === 'DELETE')?.path).toMatch(/\/disks\/decision\?resourceVersion=2$/);
  });

  it('says what changed since, in yellow, with a way to decide again', async () => {
    const state = lookedState('data');
    decided(state, { way: 'erase' });
    const kept = state.disks[KEY]!;
    kept.lastCheck = {
      operationID: 'op-1',
      at: new Date().toISOString(),
      result: 'Different',
      decision: kept.decision!.hash,
      survey: kept.survey!.hash,
      differences: ['data/mail (40 GB) is new. It would be lost'],
      plan: '',
    };
    noteDisks(hostOf(state), kept);
    const { panel, user } = await openPanel(state);
    const changed = await panel.findByTestId('decision-changed');
    expect(changed).toHaveTextContent('Something changed since anna decided: data/mail (40 GB) is new');
    expect(panel.queryByRole('button', { name: 'Change…' })).not.toBeInTheDocument();
    await user.click(within(changed).getByRole('button', { name: 'Look at it and decide again' }));
    expect(panel.getByText('What should happen to it?')).toBeInTheDocument();
  });

  it('that keeps the data is about a system from before once an installation went through with it', async () => {
    const state = lookedState('keep');
    decided(state, { way: 'keep' });
    const kept = state.disks[KEY]!;
    kept.decision!.usedBy = 'op-1';
    hostOf(state).installs = [installEntry({ operationID: 'op-1', way: 'keep' })];
    noteDisks(hostOf(state), kept);
    const { panel } = await openPanel(state);
    const changed = await panel.findByTestId('decision-changed');
    expect(changed).toHaveTextContent('The server was installed with this decision already: it is about the system from before.');
    expect(changed).not.toHaveTextContent('Something changed');
    expect(within(changed).getByRole('button', { name: 'Look at it and decide again' })).toBeInTheDocument();
  });

  it('is refused when someone decided since, and says who and what', async () => {
    const { panel, user, state } = await openPanel(lookedState('old-system'));
    const save = await panel.findByRole('button', { name: 'Save the decision' });
    await waitFor(() => expect(save).toBeEnabled());
    decided(state, { way: 'erase' }, 'user:bob');
    await user.click(save);
    expect(await panel.findByTestId('decision-error')).toHaveTextContent(
      'bob decided about worker-07 just now: erase everything. Look at it again',
    );
  });

  it('is refused when the server was looked at since, and says what is new', async () => {
    const { panel, user, state } = await openPanel(lookedState('data'));
    await user.click(await panel.findByRole('radio', { name: /Erase everything/ }));
    const save = panel.getByRole('button', { name: 'Save the decision' });
    await waitFor(() => expect(save).toBeEnabled());
    const kept = state.disks[KEY]!;
    kept.survey = { ...kept.survey!, hash: 'another-look' };
    kept.lastCheck = { operationID: 'op-2', at: null, result: 'Different', decision: '', survey: 'another-look', differences: ['data/mail (40 GB) is new. It would be lost'], plan: '' };
    kept.resourceVersion = '9';
    await user.click(save);
    expect(await panel.findByTestId('decision-error')).toHaveTextContent('worker-07 was looked at again since you opened this: data/mail (40 GB) is new');
  });

  it('shows everything, and no buttons, to those who may not install', async () => {
    const state = lookedState('data');
    decided(state, { way: 'erase' });
    const { panel } = await openPanel(state, { token: VIEWER_TOKEN });
    expect(await panel.findByTestId('decision-line')).toBeInTheDocument();
    expect(panel.getByTestId('decision-read-only')).toHaveTextContent('Deciding needs the right to install.');
    expect(panel.queryByRole('button')).not.toBeInTheDocument();
    expect(within(panel.getByTestId('decision-gone')).getByText('data/pg')).toBeInTheDocument();
  });

  it('lets a reader see what a choice does, and nothing more', async () => {
    const { panel } = await openPanel(lookedState('old-system'), { token: VIEWER_TOKEN });
    expect(await panel.findByRole('radio', { name: /Erase everything/ })).toBeDisabled();
    expect(await panel.findByTestId('decision-gone')).toBeInTheDocument();
    expect(panel.queryByRole('button')).not.toBeInTheDocument();
  });

  it('shows what a person or a server named as text', async () => {
    const state = lookedState('data');
    decided(state, { way: 'erase' });
    const kept = state.disks[KEY]!;
    kept.decision!.note = '<img src=x onerror=alert(1)>';
    kept.decision!.gone[0]!.name = '<b>pg</b>';
    const { panel, element } = await openPanel(state);
    expect((await panel.findByText('<img src=x onerror=alert(1)>')).tagName).toBe('BDI');
    expect(panel.getByText('<b>pg</b>').tagName).toBe('BDI');
    expect(element.querySelector('img, b')).toBeNull();
  });
});

describe('a server that is in use', () => {
  it('is left alone from here', async () => {
    const { panel, user } = await openPanel(lookedState('data'));
    await user.click(await panel.findByRole('radio', { name: /Leave this server alone: it is in use/ }));
    expect(panel.getByText('Nothing is installed on it, whatever else is asked, until someone releases it.')).toBeInTheDocument();
    await user.click(panel.getByRole('button', { name: 'Leave it alone…' }));
    expect(await screen.findByRole('dialog', { name: 'Leave worker-07 alone?' })).toBeInTheDocument();
  });

  it('is not decided about while it is left alone, and the release asks about the disks', async () => {
    const state = lookedState('data');
    hostOf(state).hold = { reason: 'InUse', operationID: '', by: 'user:bob', at: new Date().toISOString(), note: '' };
    hostOf(state).phase = 'Held';
    const { panel, user } = await openPanel(state);
    expect(await panel.findByTestId('decision-left-alone')).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Release…' }));
    const dialog = within(await screen.findByRole('dialog'));
    expect(dialog.getByRole('radio', { name: 'Whoever uses it next decides what happens to them' })).toBeChecked();
    await user.click(dialog.getByRole('radio', { name: /They may be erased, by others too/ }));
    expect(dialog.getByRole('button', { name: 'Release, and they may be erased' })).toBeDisabled();
    await user.type(dialog.getByRole('textbox'), ROBOT);
    await user.click(dialog.getByRole('button', { name: 'Release, and they may be erased' }));
    await waitFor(() => expect(state.operationRequests[KEY]?.action).toBe('release'));
    const req = state.requests.find((r) => r.method === 'POST' && r.path.endsWith('/actions'));
    expect(req?.body).toEqual({ action: 'release', params: { disks: 'free' }, confirm: ROBOT });
  });
});

describe('the hosts list', () => {
  const rows = () => screen.getAllByTestId('host-row').map((r) => r.querySelector<HTMLElement>('[data-host-name]')?.dataset.hostName ?? '');

  /** As after an acquisition that ended well: the gate is set, and nobody decided. */
  function gated(): MockState {
    const state = lookedState('data');
    hostOf(state).disks!.gate = true;
    hostOf(state).phase = 'Pending';
    return state;
  }

  it('says beside the phase of the hosts that wait for a decision, and leads to it', async () => {
    const { user } = renderApp({ state: gated() });
    const words = await screen.findByRole('link', { name: 'decide about its disks' });
    expect(words).toHaveAttribute('title', 'there is something on its disks: decide what happens to it');
    expect(within(words.closest('td')!).getByTestId('phase-badge')).toHaveTextContent(/^Pending$/);
    await user.click(words);
    const panel = await screen.findByTestId('disks-decision');
    await waitFor(() => expect(panel.parentElement).toHaveFocus());
  });

  it('counts them in the summary, and filters by them', async () => {
    const { user, router } = renderApp({ path: '/?namespace=default', state: gated() });
    const link = await screen.findByTestId('decide-link');
    expect(link).toHaveTextContent('1 server waits for a decision about its disks');
    expect(link).toHaveAttribute('href', '/?namespace=default&disks=decide');
    await user.click(link);
    await waitFor(() => expect(rows()).toEqual([ROBOT]));
    expect(router.state.location.search).toBe('?namespace=default&disks=decide');
    expect(screen.getByRole('button', { name: 'Remove filter Disks waits for a decision about its disks' })).toBeInTheDocument();
  });

  it('shows no words and no count once the disks may be erased', async () => {
    const state = gated();
    decided(state, { way: 'erase' }, 'user:anna', true);
    hostOf(state).phase = 'Available';
    renderApp({ state });
    await waitFor(() => expect(rows()).toContain(ROBOT));
    expect(screen.queryByRole('link', { name: 'decide about its disks' })).not.toBeInTheDocument();
    expect(screen.queryByTestId('decide-link')).not.toBeInTheDocument();
  });
});
