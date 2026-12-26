// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { screen, waitFor, within } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { describe, expect, it } from 'vitest';
import type { HostDetail, PermissionMap, Session } from '../../api/types';
import { acquisitionSetting, looked, rescue } from '../../test/fixtures';
import { createMockState, mutations, oneNamespaceState, syncAcquisition, VIEWER_TOKEN, type MockState } from '../../test/mockApi';
import { renderApp } from '../../test/render';

const WORKER = 'robot-main-2345678';
const EDGE = 'cloud-main-41000001';

const hostIn = (state: MockState, name: string): HostDetail => state.hosts.find((h) => h.name === name)!;

const rows = () =>
  screen.getAllByTestId('host-row').map((r) => r.querySelector<HTMLElement>('[data-host-name]')?.dataset.hostName ?? '');

function row(name: string) {
  const r = screen.getAllByTestId('host-row').find((x) => x.querySelector<HTMLElement>('[data-host-name]')?.dataset.hostName === name);
  if (!r) throw new Error(`no row for ${name}`);
  return within(r);
}

/** worker-07 waits in the rescue system and is ready there; the Available edge-1 runs its own system. */
function twoForms(): MockState {
  const state = createMockState();
  Object.assign(hostIn(state, WORKER), { rescue: rescue(), disks: looked('empty').summary });
  return state;
}

describe('the two forms of Available', () => {
  it('is green only where the server is ready for an install, and says what the other runs', async () => {
    renderApp({ state: twoForms() });
    await waitFor(() => expect(rows()).toHaveLength(5));
    const ready = row(WORKER);
    expect(ready.getByTestId('phase-badge')).toHaveTextContent('Available');
    expect(ready.getByTestId('phase-badge')).toHaveClass('text-emerald-700');
    expect(ready.getByTestId('phase-badge')).toHaveAttribute('title', 'Ready for an install: it waits in the rescue system');
    expect(ready.getByRole('img', { name: 'Phase Available' })).toHaveClass('bg-emerald-500');
    expect(ready.getByRole('img', { name: 'Phase Available' })).toHaveAttribute('title', 'Available: Ready for an install: it waits in the rescue system');
    expect(ready.getByTestId('phase-words')).toHaveTextContent('ready in the rescue system');

    const own = row(EDGE);
    expect(own.getByTestId('phase-badge')).toHaveTextContent('Available');
    expect(own.getByTestId('phase-badge')).not.toHaveClass('text-emerald-700');
    expect(own.getByTestId('phase-badge')).toHaveAttribute('title', 'Free for an install. It runs its own system until then');
    expect(own.getByRole('img', { name: 'Phase Available' })).not.toHaveClass('bg-emerald-500');
    expect(own.getByRole('img', { name: 'Phase Available' })).toHaveAttribute('title', 'Available: Free for an install. It runs its own system until then');
    expect(own.getByTestId('phase-words')).toHaveTextContent('runs its own system');
  });

  it('is green in the summary only for those that are ready', async () => {
    /** The colours of the bar, and of the count and its dot. */
    const colours = async (state: MockState) => {
      const { unmount } = renderApp({ state });
      const count = await screen.findByRole('button', { name: /^Available/ });
      const card = screen.getByTestId('hosts-total').parentElement!.parentElement!;
      const green = (e: Element) => /emerald/.test(e.className);
      const bar = Array.from(card.querySelectorAll<HTMLElement>('[aria-hidden] > span[style]'), (e) => `${green(e) ? 'green' : 'other'} ${e.style.width}`);
      const out = { bar, count: Array.from(count.children).map(green), title: count.title };
      unmount();
      return out;
    };
    // worker-07 and edge-1 are the Available ones of five.
    const mixed = await colours(twoForms());
    expect(mixed.bar.filter((s) => s.startsWith('green'))).toEqual(['green 20%']);
    expect(mixed.count).toEqual([false, false, false]);
    expect(mixed.title).toContain(' 1 of 2 wait there. ');

    const none = twoForms();
    hostIn(none, WORKER).rescue = null;
    expect((await colours(none)).bar.filter((s) => s.startsWith('green'))).toEqual([]);

    const all = twoForms();
    hostIn(all, EDGE).rescue = rescue();
    const both = await colours(all);
    expect(both.bar.filter((s) => s.startsWith('green'))).toEqual(['green 40%']);
    expect(both.count).toEqual([true, false, true]);
  });

  it('is not green in the summary of an older meshi, which does not count those', async () => {
    renderApp({
      state: twoForms(),
      overrides: [
        http.get('*/api/v1/summary', () =>
          HttpResponse.json({
            hosts: {
              total: 2, byPhase: { Pending: 0, Available: 2, Maintenance: 0, Held: 0, Claimed: 0, Missing: 0 }, byProvider: {}, byLocation: {},
              byPower: { on: 2, off: 0, unknown: 0 }, unpriced: 0, archived: 0, archivedListed: 0,
              byAcquisition: { waiting: 0, inProgress: 0, failed: 0, ruledOut: 0 }, waitDecision: 0,
            },
            capacity: { cores: 0, threads: 0, memoryBytes: 0, diskBytes: 0 }, monthlyCost: [], accounts: { total: 1, ready: 1, failing: 0 },
          }),
        ),
      ],
    });
    const count = await screen.findByRole('button', { name: /^Available/ });
    expect(count).toHaveTextContent('2');
    expect(count.title).not.toContain('wait there');
    for (const e of [count, ...count.children]) expect(e.className).not.toMatch(/emerald/);
  });

  it('says of one that is off that it is', async () => {
    const state = twoForms();
    hostIn(state, EDGE).power = 'off';
    renderApp({ state });
    await waitFor(() => expect(rows()).toHaveLength(5));
    expect(row(EDGE).getByTestId('phase-words')).toHaveTextContent('is off');
    expect(row(EDGE).getByTestId('phase-badge')).toHaveAttribute('title', 'Free for an install. It is off');
  });

  it('is Pending in an account that requires the rescue system, with what it waits for', async () => {
    const state = createMockState();
    state.accounts.find((a) => a.name === 'robot-main')!.acquisition = acquisitionSetting({ enabled: true, enabledSince: '2026-12-10T10:00:00Z' }, { required: true });
    Object.assign(hostIn(state, WORKER), { acquisition: { state: 'acquired', message: '', arrival: '' }, disks: looked('empty').summary });
    syncAcquisition(state, 'default', 'robot-main');
    renderApp({ state });
    await waitFor(() => expect(rows()).toHaveLength(5));
    expect(row(WORKER).getByTestId('phase-badge')).toHaveTextContent('Pending');
    expect(row(WORKER).getByRole('link', { name: 'not in the rescue system' })).toHaveAttribute('href', `/hosts/default/${WORKER}#rescue-system`);
  });
});

describe('where the servers are, seen from the rescue system', () => {
  it('is counted in the summary, and each number leads to its hosts', async () => {
    const state = twoForms();
    hostIn(state, EDGE).rescue = rescue({ state: 'NoAnswer', message: 'nothing answers there' });
    const { user, router } = renderApp({ state });
    const counts = within(await screen.findByTestId('rescue-counts'));
    expect(counts.getAllByRole('link').map((l) => l.textContent)).toEqual(['1 ready', '1 does not answer']);
    await user.click(counts.getByRole('link', { name: '1 does not answer' }));
    await waitFor(() => expect(rows()).toEqual([EDGE]));
    expect(router.state.location.search).toBe('?rescue=NoAnswer');
    expect(state.requests.some((r) => r.path === '/api/v1/hosts?rescue=NoAnswer')).toBe(true);
    await user.click(screen.getByRole('button', { name: 'Remove filter Rescue system does not answer' }));
    await waitFor(() => expect(rows()).toHaveLength(5));
  });

  it('is a filter with the words that the hosts show', async () => {
    const { user, router } = renderApp({ state: twoForms() });
    await waitFor(() => expect(rows()).toHaveLength(5));
    const select = screen.getByRole('combobox', { name: 'Rescue system' });
    expect(within(select).getAllByRole('option').map((o) => o.textContent).slice(1)).toEqual([
      'ready',
      'moving',
      'does not answer',
      'not there, though it was or should be',
      'the move there failed',
    ]);
    await user.selectOptions(select, 'ready');
    await waitFor(() => expect(rows()).toEqual([WORKER]));
    expect(router.state.location.search).toBe('?rescue=Ready');
  });

  it('is left out where no server was ever there', async () => {
    renderApp();
    await screen.findByTestId('hosts-total');
    expect(screen.queryByTestId('rescue-counts')).not.toBeInTheDocument();
  });
});

describe('the question what Available is to mean', () => {
  /** The mock's accounts, nobody having answered for these. */
  function asking(state: MockState, ...names: string[]): MockState {
    for (const a of state.accounts) if (names.includes(a.name)) a.acquisition = acquisitionSetting({ enabled: true });
    return state;
  }
  const questions = () => within(screen.getByRole('region', { name: 'What Available means' }));

  it('is asked above the hosts once for each account, with both answers', async () => {
    const state = asking(createMockState(), 'robot-main', 'robot-lab');
    const { user } = renderApp({ state });
    const region = await screen.findByRole('region', { name: 'What Available means' });
    expect(region).toHaveTextContent('In these accounts Available does not mean that a server is ready for an install: it may run its own system, or be off.');
    expect(questions().getAllByRole('listitem').map((li) => li.textContent)).toEqual([
      expect.stringMatching(/^default\/robot-main/),
      expect.stringMatching(/^lab\/robot-lab/),
    ]);
    expect(questions().getAllByRole('link', { name: 'Have them wait in the rescue system…' }).map((l) => l.getAttribute('href'))).toEqual([
      '/accounts?edit=default/robot-main&setting=rescue',
      '/accounts?edit=lab/robot-lab&setting=rescue',
    ]);

    const leave = questions().getAllByRole('button', { name: 'Leave it as it is' });
    expect(leave[0]).toHaveAttribute('title', "Changes nothing, and is not asked again. The account's settings have it later, too.");
    // The last one first: the focus goes on to the question that is left, and then to the page.
    await user.click(leave[1]!);
    await waitFor(() => expect(questions().getAllByRole('listitem')).toHaveLength(1));
    expect(questions().getByRole('button', { name: 'Leave it as it is' })).toHaveFocus();
    expect(region).toHaveTextContent('In this account Available');
    await user.click(questions().getByRole('button', { name: 'Leave it as it is' }));
    await waitFor(() => expect(screen.queryByRole('region', { name: 'What Available means' })).not.toBeInTheDocument());
    expect(screen.getByRole('heading', { level: 1, name: 'Hosts' })).toHaveFocus();
    // Nothing but the answer: no host was touched.
    expect(mutations(state)).toEqual(
      ['lab/robot-lab', 'default/robot-main'].map((a) => ({
        method: 'PATCH',
        path: `/api/v1/accounts/${a}`,
        body: { acquisition: { enabled: true, rescue: { required: false } } },
      })),
    );
  });

  it('names three accounts at most, and leads to the others', async () => {
    const state = oneNamespaceState();
    const proto = state.accounts.find((a) => a.name === 'robot-main')!;
    for (const n of [1, 2, 3]) state.accounts.push({ ...structuredClone(proto), name: `robot-${n}` });
    asking(state, ...state.accounts.map((a) => a.name));
    renderApp({ state });
    const region = await screen.findByRole('region', { name: 'What Available means' });
    // One namespace is in use: it is not named.
    expect(questions().getAllByRole('listitem').map((li) => li.textContent)).toEqual([
      expect.stringMatching(/^cloud-main/),
      expect.stringMatching(/^robot-main/),
      expect.stringMatching(/^robot-1/),
    ]);
    expect(region).toHaveTextContent('And 2 accounts more, on the accounts page.');
    expect(questions().getByRole('link', { name: 'the accounts page' })).toHaveAttribute('href', '/accounts');
  });

  it('is asked only of those who may answer it', async () => {
    const state = asking(createMockState(), 'robot-main', 'robot-lab');
    const viewer = renderApp({ state, token: VIEWER_TOKEN });
    await waitFor(() => expect(rows()).toHaveLength(5));
    await waitFor(() => expect(state.requests.some((r) => r.path.startsWith('/api/v1/accounts'))).toBe(true));
    expect(screen.queryByRole('region', { name: 'What Available means' })).not.toBeInTheDocument();
    viewer.unmount();

    const permissions: PermissionMap = { default: ['inventory.read', 'hosts.operate', 'hosts.update'], lab: ['inventory.read', 'accounts.write'] };
    renderApp({
      state,
      overrides: [
        http.get('*/api/v1/session', () =>
          HttpResponse.json<Session>({
            principal: { name: 'token:admin', kind: 'Token', method: 'token', mfa: false, authTime: null },
            session: null,
            permissions,
            roles: [],
          }),
        ),
      ],
    });
    await screen.findByRole('region', { name: 'What Available means' });
    expect(questions().getAllByRole('listitem').map((li) => li.textContent)).toEqual([expect.stringMatching(/^lab\/robot-lab/)]);
  });
});
