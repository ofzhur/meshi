// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { act, screen, waitFor, within } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { HostDetail, HostDisks, Permission, Session } from '../../api/types';
import { acquisitionSetting, fakeSSH, hold, looked, rescue } from '../../test/fixtures';
import { fleetHost as id, requiredFleet as fleet } from '../../test/fleet';
import { createMockState, mutations, takeUpOperation, type MockState } from '../../test/mockApi';
import { mockDecision, mockPlan, noteDisks } from '../../test/mockDisks';
import { renderApp } from '../../test/render';

const ASK = 'Ask me after the look in the rescue system';
const SEEN = 'What the last look found may be erased';
const OLD = 'An old system may be erased. Ask me about anything else';
const ANY = 'Whatever is on them may be erased';

const hostIn = (state: MockState, name: string): HostDetail => state.hosts.find((h) => h.name === name)!;
const holding = (...permissions: Permission[]) =>
  http.get('*/api/v1/session', () =>
    HttpResponse.json<Session>({
      principal: { name: 'token:admin', kind: 'Token', method: 'token', mfa: false, authTime: null },
      session: null,
      permissions: { '*': ['inventory.read', ...permissions] },
      roles: [],
    }),
  );

/** Selects every host of the list, and opens the dialog for them. */
async function open(state: MockState, opts: Parameters<typeof renderApp>[0] = {}) {
  const r = renderApp({ state, path: '/?namespace=default', ...opts });
  await waitFor(() => expect(screen.getAllByTestId('host-row')).toHaveLength(state.hosts.length));
  await r.user.click(screen.getByRole('checkbox', { name: 'Select all hosts on this page' }));
  await r.user.click(within(screen.getByRole('toolbar', { name: 'Bulk actions' })).getByRole('button', { name: 'Make ready for an install…' }));
  const dialog = within(await screen.findByRole('dialog'));
  await waitFor(() => expect(dialog.queryByText('Reading what is known of them…')).not.toBeInTheDocument());
  return { ...r, dialog, confirm: () => dialog.getByRole('button', { name: 'Make ready' }) };
}

const servers = () => screen.getAllByTestId('make-ready-server').map((li) => li.textContent ?? '');
const server = (name: string) => servers().find((t) => t.startsWith(name)) ?? '';
const number = (n: number) => screen.getByRole('textbox', { name: `Type the number of servers ${n} to confirm` });
const happened = () =>
  Object.fromEntries(screen.getAllByTestId('moves-server').map((li) => [li.querySelector('span')?.textContent ?? '', li.querySelector('p')?.textContent ?? '']));
const asked = (state: MockState) => mutations(state).map((r) => [r.method, r.path.replace('/api/v1/hosts/default/', ''), r.body]);

/**
 * Somebody decides about the disks of a host: to erase or to keep what its look
 * found. change says what became of that since; noted, that the host says so too.
 */
function decide(state: MockState, name: string, way: 'erase' | 'keep', { noted = true, ...change }: { noted?: boolean; changed?: boolean; problem?: string } = {}) {
  const h = hostIn(state, name);
  const kept = state.disks[`default/${name}`]!;
  const wish = { way: 'erase' as const };
  const decision = { ...mockDecision(mockPlan(h, kept, wish), wish, 'user:anna', false, ''), way, problem: change.problem ?? '' };
  const next: HostDisks = { ...kept, resourceVersion: '9', decision };
  if (change.changed) {
    next.lastCheck = { at: '2026-12-13T08:00:00Z', result: 'Different', decision: decision.hash, differences: ['data/mail (40 GB) is new'], operationID: '', survey: '', plan: '' };
  }
  state.disks[`default/${name}`] = next;
  if (noted) noteDisks(h, next);
}

const refusal = (message: string) => HttpResponse.json({ error: { code: 'conflict', message } }, { status: 409 });

// A day names its year once another year began. The time goes on here: the dialog reads
// again what is a few seconds old.
beforeEach(() => void vi.useFakeTimers({ toFake: ['Date'], now: new Date('2026-12-17T12:00:00Z'), shouldAdvanceTime: true }));
afterEach(() => void vi.useRealTimers());

describe('the dialog for a selection', () => {
  it('lists each server with what the last look found, and what its answer comes to', async () => {
    const state = fleet(['data', 'old-system', 'empty', null]);
    const { user, dialog } = await open(state);
    expect(screen.getByRole('dialog', { name: 'Make 4 servers ready for an install?' })).toBeInTheDocument();
    const after = 'Its disks: asked about after the look in the rescue system.';
    expect(server('web-01')).toMatch(/has data.*volume group "data" with 5 volumes.*12 Dec 09:48/);
    for (const name of ['web-01', 'web-02', 'web-04']) expect(server(name)).toContain(after);
    expect(server('web-03')).toContain('Nothing to decide about its disks. It is shut down, or reset at once if it answers nothing.');
    // One that nobody looked at has no findings, and no day of a look.
    expect(server('web-04')).toMatch(/^web-04 robot-main-2400004not looked at/);

    await user.click(dialog.getByRole('radio', { name: SEEN }));
    await waitFor(() => expect(server('web-01')).toMatch(/May be erased: \d+ things, about [\d.]+ [GT]B/));
    expect(server('web-02')).toMatch(/May be erased: /);
    expect(server('web-04')).toContain('Nobody has looked at its disks yet: asked about after the look in the rescue system.');
    expect(dialog.getByRole('radio', { name: SEEN })).toHaveAccessibleDescription(/Nobody has looked at 1 of the 3: these are asked about after the look\.$/);

    await user.click(dialog.getByRole('radio', { name: OLD }));
    await waitFor(() => expect(server('web-02')).toMatch(/May be erased: /));
    expect(server('web-01')).toContain('The last look found more than an old system: asked about after the look in the rescue system.');
    expect(server('web-04')).toContain('without a look, only if it is blank or has an old system and nothing else');

    await user.click(dialog.getByRole('radio', { name: ANY }));
    await waitFor(() => expect(server('web-01')).toMatch(/May be erased: /));
    expect(server('web-04')).toContain('without a look, whatever is on it may be lost');
    expect(asked(state)).toEqual([]);
  });

  it('shows on demand what is on each', async () => {
    const { user, dialog } = await open(fleet(['data', null]));
    expect(screen.queryByTestId('disks-items')).not.toBeInTheDocument();
    await user.click(dialog.getByRole('button', { name: 'Show what is on each' }));
    expect(await screen.findAllByTestId('disks-items')).toHaveLength(1);
    await user.click(dialog.getByRole('button', { name: 'Hide what is on each' }));
    expect(screen.queryByTestId('disks-items')).not.toBeInTheDocument();
  });

  it('lists the hosts that it does not apply to, each with the reason, and does not count them', async () => {
    const no: Partial<HostDetail>[] = [
      {},
      { ipv4: '' },
      { hold: hold(), phase: 'Held' },
      { consumer: { apiVersion: 'infrastructure.cluster.x-k8s.io/v1beta2', kind: 'MeshiMachine', namespace: 'default', name: 'md-0-abc' }, phase: 'Claimed' },
      { rescue: rescue() },
    ];
    await open(fleet(no.map(() => null), (_, i) => no[i] ?? {}));
    expect(screen.getByRole('dialog', { name: 'Make 1 server ready for an install?' })).toBeInTheDocument();
    expect(servers()).toHaveLength(1);
    const others = within(screen.getByTestId('make-ready-others')).getAllByRole('listitem').map((li) => li.textContent);
    expect(others).toEqual([
      expect.stringMatching(/^web-02 .+no IPv4 address/),
      expect.stringMatching(/^web-03 .+: bob left web-03 alone on 17 Dec.*: it is in use\. Release it first\.$/),
      expect.stringMatching(/^web-04 .+: Never on a claimed host/),
      expect.stringMatching(/^web-05 .+: It waits there already\.$/),
    ]);
  });

  it('leaves out a server whose data was to be kept until that decision did not hold any more', async () => {
    const state = fleet(['data', 'data', 'data', 'data']);
    decide(state, id(2), 'keep', { changed: true });
    // The list does not have these decisions yet.
    decide(state, id(3), 'keep', { changed: true, noted: false });
    decide(state, id(4), 'erase', { noted: false, problem: 'it is of a later meshi' });
    const { user, dialog, confirm } = await open(state);
    expect(screen.getByRole('dialog', { name: 'Make 1 server ready for an install?' })).toBeInTheDocument();
    const others = within(screen.getByTestId('make-ready-others')).getAllByRole('listitem').map((li) => li.textContent);
    expect(others).toEqual([
      expect.stringMatching(/^web-02 .+: anna decided on .+: keep the data, replace the system\. That does not hold any more \(.+data\/mail \(40 GB\) is new\): decide about its disks on its own page\.$/),
      expect.stringMatching(/^web-03 .+: anna decided on .+: keep the data, replace the system\. That does not hold any more /),
      expect.stringMatching(/^web-04 .+: There is a decision about its disks that cannot be read \(it is of a later meshi\): decide about them on its own page\.$/),
    ]);
    await user.click(dialog.getByRole('radio', { name: SEEN }));
    await waitFor(() => expect(server('web-01')).toMatch(/May be erased: /));
    await user.type(number(1), '1');
    await user.click(confirm());
    await screen.findByText('1 of 1 server asked for.');
    expect(asked(state).map((r) => r[1])).toEqual([`${id(1)}/disks/decision`, `${id(1)}/actions`]);
  });

  it('moves a server whose data is to be kept: it decides nothing about that one, and never allows its reset', async () => {
    const state = fleet(['data', 'data', 'data', null], (_, i) => (i === 2 ? { power: 'off' } : {}));
    decide(state, id(2), 'keep');
    // The list does not have this decision yet.
    decide(state, id(3), 'keep', { noted: false });
    const { user, dialog, confirm } = await open(state);
    expect(screen.getByRole('dialog', { name: 'Make 4 servers ready for an install?' })).toBeInTheDocument();
    // The box for a reset is about the two others alone, and so is the question about the disks.
    expect(dialog.getByRole('checkbox', { name: /^Reset those of 2 that do not shut down within 5 minutes\./ })).toBeInTheDocument();
    await user.click(dialog.getByRole('radio', { name: SEEN }));
    await waitFor(() => expect(server('web-01')).toMatch(/May be erased: /));
    expect(dialog.getByRole('radio', { name: SEEN })).toHaveAccessibleDescription(/Nobody has looked at 1 of the 2: these are asked about after the look\.$/);
    const kept = /Its data is to be kept: an install can start there after the move, if the server shuts down for it\.It is not reset, whatever is allowed for the others: after a reset no install that keeps its data could start there\.anna decided about its disks on .+, and that holds\. It is shut down, and runs on if it does not go off\.$/;
    expect(server('web-02')).toMatch(kept);
    await user.click(dialog.getByRole('checkbox', { name: /^Reset the one that does not shut down/ }));
    expect(server('web-04')).toContain('It is reset if it does not shut down within 5 minutes.');
    expect(server('web-02')).toMatch(kept);
    expect(server('web-03')).toMatch(/after the move no install that keeps the data can start, until the server has run from its disks once more\.Its host stays Pending until then\.anna decided about its disks/);
    await user.type(number(4), '4');
    await user.click(confirm());
    await screen.findByText('4 of 4 servers asked for.');
    expect(asked(state).filter((r) => r[0] === 'PUT').map((r) => r[1])).toEqual([`${id(1)}/disks/decision`]);
    expect(asked(state).filter((r) => r[0] === 'POST').map((r) => [r[1], (r[2] as { params: unknown }).params]).sort()).toEqual([
      [`${id(1)}/actions`, { then: 'wait' }],
      [`${id(2)}/actions`, { then: 'wait' }],
      [`${id(3)}/actions`, { then: 'wait' }],
      [`${id(4)}/actions`, { then: 'wait', hard: 'true' }],
    ]);
    expect(state.disks[`default/${id(2)}`]?.decision?.way).toBe('keep');
  });

  it('says of a decision that does not hold any more what it was, and that this one replaces it', async () => {
    const state = fleet(['data']);
    decide(state, id(1), 'erase', { changed: true });
    const { user, dialog } = await open(state);
    const past = /anna decided on .+: erase everything\. That does not hold any more \(.+data\/mail \(40 GB\) is new\)/;
    expect(server('web-01')).toMatch(past);
    expect(server('web-01')).not.toContain('replaces it');
    await user.click(dialog.getByRole('radio', { name: SEEN }));
    await waitFor(() => expect(server('web-01')).toContain('is new). What is decided now replaces it.'));
  });

  it('goes by the look that the API has, not by an older one of the list', async () => {
    const state = fleet(['old-system', null]);
    for (const n of [1, 2]) state.disks[`default/${id(n)}`] = { ...looked('data').answer, resourceVersion: '9' };
    const { user, dialog, confirm } = await open(state);
    for (const name of ['web-01', 'web-02']) expect(server(name)).toMatch(/has data.*volume group "data"/);
    await user.click(dialog.getByRole('radio', { name: OLD }));
    for (const name of ['web-01', 'web-02']) expect(server(name)).toContain('The last look found more than an old system: asked about after the look in the rescue system.');
    await user.type(number(2), '2');
    await user.click(confirm());
    await screen.findByText('2 of 2 servers asked for.');
    expect(asked(state).filter((r) => r[0] === 'PUT')).toEqual([]);
  });

  it('decides nothing about disks of which the API does not say what is known', async () => {
    const state = fleet(['data', 'data']);
    const { user, dialog, confirm } = await open(state, {
      overrides: [
        http.get(`*/api/v1/hosts/default/${id(1)}/disks`, () => HttpResponse.json({ error: { code: 'internal', message: 'the store is away' } }, { status: 500 })),
      ],
    });
    await user.click(dialog.getByRole('radio', { name: SEEN }));
    await waitFor(() => expect(server('web-02')).toMatch(/May be erased: /));
    expect(server('web-01')).toContain('Nothing is decided about its disks, as that cannot be done (could not read what is known of them: the store is away): asked about after the look');
    await user.type(number(2), '2');
    await user.click(confirm());
    await screen.findByText('2 of 2 servers asked for.');
    expect(asked(state).filter((r) => r[0] === 'PUT').map((r) => r[1])).toEqual([`${id(2)}/disks/decision`]);
  });

  it('waits for a plan of the look that it shows, and reads both again until they are of one', async () => {
    const state = fleet(['data']);
    // A replica of the API that is behind answers the first plans.
    let behind = 2;
    const { user, dialog, confirm } = await open(state, {
      overrides: [
        http.post('*/api/v1/hosts/default/:name/disks/plan', async ({ request }) => {
          if (behind-- <= 0) return undefined;
          return HttpResponse.json({ ...mockPlan(hostIn(state, id(1)), state.disks[`default/${id(1)}`], (await request.clone().json()) as { way: 'erase' }), resourceVersion: 'older' });
        }),
      ],
    });
    await user.click(dialog.getByRole('radio', { name: SEEN }));
    await waitFor(() => expect(behind).toBeLessThan(2));
    expect(server('web-01')).toContain('Its disks: asking what that comes to…');
    expect(confirm()).toBeDisabled();
    await waitFor(() => expect(server('web-01')).toMatch(/May be erased: /), { timeout: 4000 });
    expect(behind).toBeLessThan(0);
    expect(asked(state)).toEqual([]);
  });

  it('says of a server what the hosts page says of it: nobody looked at it, its last move failed, it is in maintenance', async () => {
    const failed = { action: 'acquire-rescue' as const, state: 'Failed' as const, message: 'the server did not go off, and runs on' };
    const state = fleet([null, null, null], (h, i) => [
      { acquisition: { state: 'waiting' as const, message: '', arrival: 'Before' as const }, hardware: null },
      { lastOperation: { ...h.lastOperation!, id: 'failed', startedAt: '2026-12-12T08:00:00Z', finishedAt: '2026-12-12T08:20:00Z', ...failed } },
      { maintenance: true },
    ][i]!);
    await open(state);
    expect(screen.getByTestId('make-ready-unknown')).toHaveTextContent('1 of them was there before meshi, and nobody has looked at it: find out what runs there first.');
    expect(server('web-01')).toContain('It was there before meshi, and nobody has looked at it.');
    expect(server('web-02')).toContain('Its last move there failed: the server did not go off, and runs on.');
    expect(server('web-03')).toContain('It is in maintenance.');
  });

  it('says how many stay Pending until somebody decides about their disks', async () => {
    const { user, dialog } = await open(fleet(['data', 'old-system', 'empty', null]));
    const pending = () => screen.getByTestId('make-ready-pending');
    expect(pending()).toHaveTextContent(
      '2 hosts stay Pending in the rescue system until somebody decides about the disks of each, on its own page. So does 1 that nobody has looked at, unless the disks are empty.',
    );
    await user.click(dialog.getByRole('radio', { name: SEEN }));
    await waitFor(() => expect(pending()).toHaveTextContent('1 host stays Pending in the rescue system until somebody decides about its disks, on its own page, unless its disks are empty.'));
    await user.click(dialog.getByRole('radio', { name: ANY }));
    await waitFor(() => expect(screen.queryByTestId('make-ready-pending')).not.toBeInTheDocument());
  });

  it('shows what goes and what stays where that is decided, and what the plan warns of', async () => {
    const state = fleet(['data', null]);
    const { user, dialog } = await open(state, {
      overrides: [
        http.post('*/api/v1/hosts/default/:name/disks/plan', async ({ request, params }) => {
          const plan = mockPlan(hostIn(state, String(params.name)), state.disks[`default/${String(params.name)}`], (await request.clone().json()) as { way: 'erase' });
          return HttpResponse.json({ ...plan, warnings: [{ code: 'old-system', key: 'k', text: 'An old system stays on sdb' }] });
        }),
      ],
    });
    expect(server('web-01')).not.toContain('An old system stays');
    await user.click(dialog.getByRole('radio', { name: SEEN }));
    // With the list closed as well: it is what somebody agrees to.
    await waitFor(() => expect(server('web-01')).toContain('An old system stays on sdb'));
    await user.click(dialog.getByRole('button', { name: 'Show what is on each' }));
    expect(screen.getAllByTestId('decision-gone')).toHaveLength(1);
    expect(screen.getByTestId('decision-gone')).toHaveTextContent(/Debian/);
    expect(screen.queryByTestId('disks-items')).not.toBeInTheDocument();
  });

  it('says so where it applies to none of them', async () => {
    const { user } = await open(fleet([null, null], () => ({ rescue: rescue() })));
    const dialog = within(screen.getByRole('dialog', { name: 'None of these servers can be made ready now' }));
    expect(dialog.getByRole('heading', { name: '2 hosts stay as they are' })).toBeInTheDocument();
    expect(dialog.queryByRole('textbox')).not.toBeInTheDocument();
    await user.click(dialog.getAllByRole('button', { name: 'Close' }).at(-1)!);
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
  });

  it('says how many moves an hour there are, what is before them, and that they can be withdrawn', async () => {
    const state = fleet(Array.from({ length: 16 }, () => null));
    await open(state);
    const queue = screen.getByTestId('make-ready-queue');
    expect(queue).toHaveTextContent('At most 13 moves an hour: Robot allows 200 requests an hour, and listing 16 servers takes 41 of them.');
    expect(queue).toHaveTextContent('The last of them starts in about 1 hour, if no other move began in the last hour.');
    expect(queue).toHaveTextContent(/Until its turn comes a server stays as it is, and its move can be withdrawn: here once they are asked for/);
  });

  it('leads to the account where a longer sync interval gives more moves', async () => {
    const state = fleet(Array.from({ length: 40 }, () => null));
    Object.assign(state.accounts.find((a) => a.name === 'robot-main')!.acquisition!.rescue!, { movesAnHour: 1, syncRequestsAnHour: 164 });
    const first = await open(state);
    const queue = () => screen.getByTestId('make-ready-queue');
    expect(queue()).toHaveTextContent('The last of them starts in about 39 hours, if no other move began in the last hour. With a sync interval of 1h it would be 5 moves an hour.');
    expect(within(queue()).getByRole('link', { name: "Open the account's settings" })).toHaveAttribute('href', '/accounts?edit=default/robot-main');
    first.unmount();
    await open(state, { overrides: [holding('hosts.operate', 'hosts.update')] });
    expect(queue()).toHaveTextContent('With a sync interval of 1h it would be 5 moves an hour.');
    expect(within(queue()).queryByRole('link')).not.toBeInTheDocument();
  });

  it('lets whoever may not decide move the servers, and says who decides', async () => {
    const state = fleet(['data', null]);
    const { user, dialog, confirm } = await open(state, { overrides: [holding('hosts.operate', 'hosts.update')] });
    for (const name of [SEEN, OLD, ANY]) expect(dialog.getByRole('radio', { name })).toBeDisabled();
    expect(dialog.getByRole('radio', { name: ASK })).toBeChecked();
    expect(dialog.getByTestId('disk-answers-needs')).toHaveTextContent('You may move the servers; somebody with that right decides about their disks then.');
    await user.type(number(2), '2');
    await user.click(confirm());
    await screen.findByText('2 of 2 servers asked for.');
    expect(asked(state).map((r) => r[1])).toEqual([`${id(1)}/actions`, `${id(2)}/actions`]);
  });

  it('is not offered to whoever may not move a server', async () => {
    const state = fleet([null, null]);
    const { user } = renderApp({ state, path: '/?namespace=default', overrides: [holding('hosts.operate')] });
    await waitFor(() => expect(screen.getAllByTestId('host-row')).toHaveLength(2));
    await user.click(screen.getByRole('checkbox', { name: 'Select all hosts on this page' }));
    const bar = within(screen.getByRole('toolbar', { name: 'Bulk actions' }));
    expect(bar.getByRole('button', { name: 'Refresh' })).toBeInTheDocument();
    expect(bar.queryByRole('button', { name: 'Make ready for an install…' })).not.toBeInTheDocument();
  });
});

describe('the reset of servers that do not shut down', () => {
  it('is asked for once for all that run, and goes with the requests of those alone', async () => {
    const state = fleet(['data', 'data', null], (_, i) => (i === 1 ? { power: 'off' } : {}));
    const { user, dialog, confirm } = await open(state);
    const box = dialog.getByRole('checkbox', { name: 'Reset those of 2 that do not shut down within 5 minutes. What they have not written yet is lost.' });
    expect(server('web-02')).toContain('It is off: nothing to shut down.');
    await user.click(box);
    expect(server('web-01')).toContain('It is reset if it does not shut down within 5 minutes.');
    await user.type(number(3), '3');
    await user.click(confirm());
    await screen.findByText('3 of 3 servers asked for.');
    const params = asked(state).map((r) => [r[1], (r[2] as { params: unknown }).params]);
    expect(params.sort()).toEqual([
      [`${id(1)}/actions`, { then: 'wait', hard: 'true' }],
      [`${id(2)}/actions`, { then: 'wait' }],
      [`${id(3)}/actions`, { then: 'wait', hard: 'true' }],
    ]);
  });

  it('is needed where the ISP does not say whether a server is on: without it these are left out', async () => {
    const state = fleet([null, null, null], (_, i) => (i < 2 ? {} : { power: 'unknown' }));
    const { user, dialog, confirm } = await open(state);
    expect(screen.getByRole('dialog', { name: 'Make 2 servers ready for an install?' })).toBeInTheDocument();
    expect(server('web-03')).toContain('It is left out: the ISP does not say whether it is on.');
    const box = dialog.getByRole('checkbox', { name: 'Reset 1 server without a shutdown. What it has not written yet is lost.' });
    expect(box).toHaveAccessibleDescription(/^The ISP does not say whether web-03 is on/);
    await user.type(number(2), '2');
    expect(confirm()).toBeEnabled();
    await user.click(box);
    // Three are something else than the two that somebody agreed to.
    expect(screen.getByRole('dialog', { name: 'Make 3 servers ready for an install?' })).toBeInTheDocument();
    expect(number(3)).toHaveValue('');
    expect(confirm()).toBeDisabled();
    await user.type(number(3), '3');
    await user.click(confirm());
    await screen.findByText('3 of 3 servers asked for.');
    expect(asked(state).find((r) => r[1] === `${id(3)}/actions`)?.[2]).toMatchObject({ params: { then: 'wait', hard: 'true' } });
  });
});

describe('asking for them', () => {
  it("saves each decision for exactly its own look, and gives each request its own host's name", async () => {
    const state = fleet(['data', 'old-system', 'empty', null]);
    const { user, dialog, confirm } = await open(state);
    await user.click(dialog.getByRole('radio', { name: SEEN }));
    await waitFor(() => expect(screen.getAllByText(/^May be erased: /)).toHaveLength(2));
    const plans = [1, 2].map((n) => mockPlan(hostIn(state, id(n)), state.disks[`default/${id(n)}`], { way: 'erase', allow: 'listed', volumes: [] }));
    await user.type(number(4), '4');
    await user.click(confirm());
    expect(await screen.findByText('4 of 4 servers asked for.')).toBeInTheDocument();
    const sent = asked(state);
    expect(sent.filter((r) => r[0] === 'PUT').sort()).toEqual(
      [1, 2].map((n, i) => [
        'PUT', `${id(n)}/disks/decision`,
        { way: 'erase', allow: 'listed', volumes: [], hash: plans[i]!.hash, resourceVersion: plans[i]!.resourceVersion, free: false, confirm: id(n) },
      ]),
    );
    expect(sent.filter((r) => r[0] === 'POST').map((r) => [r[1], (r[2] as { confirm: string }).confirm]).sort()).toEqual([1, 2, 3, 4].map((n) => [`${id(n)}/actions`, id(n)]));
    // The decision about a server's disks is there before anything restarts it.
    for (const n of [1, 2]) {
      const of = sent.filter((r) => String(r[1]).startsWith(id(n))).map((r) => r[0]);
      expect(of).toEqual(['PUT', 'POST']);
    }
    expect(Object.keys(happened())).toHaveLength(4);
    for (const said of Object.values(happened())) expect(said).toMatch(/^Asked for: it waits for its turn/);
  });

  it('asks for the number again once a look changes, and decides nothing from the old one', async () => {
    const state = fleet(['data', 'data']);
    const { user, dialog, confirm, queryClient } = await open(state);
    await user.click(dialog.getByRole('radio', { name: SEEN }));
    await waitFor(() => expect(screen.getAllByText(/^May be erased: /)).toHaveLength(2));
    await user.type(number(2), '2');
    expect(confirm()).toBeEnabled();
    const { summary, answer } = looked('mixed');
    state.disks[`default/${id(2)}`] = { ...answer, resourceVersion: '99', survey: { ...answer.survey!, hash: 'e'.repeat(64) } };
    hostIn(state, id(2)).disks = { ...summary, at: '2026-12-12T11:00:00Z' };
    await queryClient.invalidateQueries();
    await waitFor(() => expect(server('web-02')).toContain('12 Dec 11:00'));
    await waitFor(() => expect(number(2)).toHaveValue(''));
    expect(confirm()).toBeDisabled();
    expect(asked(state)).toEqual([]);
  });

  it('asks for the number again once a server comes to its restart in another way', async () => {
    const state = fleet(['data']);
    const { user, dialog, confirm, queryClient } = await open(state);
    await user.click(dialog.getByRole('radio', { name: SEEN }));
    // Everything on its disks may go: nobody is asked for a reset, before and after.
    await waitFor(() => expect(server('web-01')).toContain('It is reset if it does not shut down within 5 minutes.'));
    await user.type(number(1), '1');
    expect(confirm()).toBeEnabled();
    hostIn(state, id(1)).power = 'unknown';
    await queryClient.invalidateQueries();
    await waitFor(() => expect(server('web-01')).toContain('It is reset without a shutdown.'));
    expect(number(1)).toHaveValue('');
    expect(confirm()).toBeDisabled();
  });

  it('counts a request without an answer apart, and finds its move in what the host says', async () => {
    const state = fleet([null, null]);
    const { user, confirm } = await open(state, {
      overrides: [
        http.post('*/api/v1/hosts/default/:name/actions', async ({ request, params }) => {
          if (request.headers.has('x-passed-on')) return undefined;
          const headers = new Headers(request.headers);
          headers.set('x-passed-on', '1');
          // A proxy passes the one on and loses its answer; the other never reaches the API.
          if (params.name === id(1)) await fetch(request.url, { method: 'POST', headers, body: await request.clone().text() });
          return new HttpResponse('Bad gateway', { status: 502 });
        }),
      ],
    });
    await user.type(number(2), '2');
    await user.click(confirm());
    expect(await screen.findByText('1 of 2 servers asked for, 1 without a good answer.')).toBeInTheDocument();
    expect(happened()['web-01']).toMatch(/^Asked for: it waits for its turn/);
    expect(happened()['web-02']).toMatch(/^No good answer came: .+\. The server may move all the same\. Look at the host before you ask again\.$/);
    // The one that waits can be withdrawn like any other.
    await user.click(screen.getByRole('button', { name: 'Withdraw the one that waits' }));
    await waitFor(() => expect(happened()['web-01']).toBe('Asked for and withdrawn: it stays as it is.'));
    expect(state.operationRequests).toEqual({});
  });

  it('says for each what happened, and asks again for the rest with the number typed anew', async () => {
    const state = fleet(['data', 'data', 'data', null]);
    const late: Record<string, boolean> = { [id(2)]: true, [id(3)]: true };
    const { user, dialog, confirm } = await open(state, {
      overrides: [
        // Somebody decided about web-02 meanwhile, and web-03 takes the decision but not the move.
        http.put('*/api/v1/hosts/default/:name/disks/decision', ({ params }) =>
          late[id(2)] && params.name === id(2) ? refusal('somebody changed the decision about its disks meanwhile') : undefined,
        ),
        http.post('*/api/v1/hosts/default/:name/actions', ({ params }) =>
          late[id(3)] && params.name === id(3) ? refusal('another operation came first') : undefined,
        ),
      ],
    });
    await user.click(dialog.getByRole('radio', { name: SEEN }));
    await waitFor(() => expect(screen.getAllByText(/^May be erased: /)).toHaveLength(3));
    await user.type(number(4), '4');
    await user.click(confirm());
    expect(await screen.findByText('2 of 4 servers asked for, 2 refused.')).toBeInTheDocument();
    expect(happened()['web-01']).toMatch(/^Asked for/);
    expect(happened()['web-04']).toMatch(/^Asked for/);
    expect(happened()).toMatchObject({
      'web-02': 'It was refused: somebody changed the decision about its disks meanwhile. Nothing was changed.',
      'web-03': 'It was refused: another operation came first. What you decided about its disks is saved, and holds.',
    });
    expect(asked(state).filter((r) => String(r[1]).startsWith(id(2))).map((r) => r[1])).not.toContain(`${id(2)}/actions`);

    late[id(2)] = late[id(3)] = false;
    state.requests.length = 0;
    await user.click(screen.getByRole('button', { name: 'Ask again for the 2 that are left…' }));
    expect(await screen.findByRole('dialog', { name: 'Make 2 servers ready for an install?' })).toBeInTheDocument();
    await waitFor(() => expect(server('web-03')).toMatch(/decided about its disks.*, and that holds/));
    expect(server('web-02')).toContain('Its disks: asked about after the look in the rescue system.');
    expect(asked(state)).toEqual([]);
    await waitFor(() => expect(screen.queryByText('Reading what is known of them…')).not.toBeInTheDocument());
    await user.type(number(2), '2');
    await user.click(screen.getByRole('button', { name: 'Make ready' }));
    expect(await screen.findByText('2 of 2 servers asked for.')).toBeInTheDocument();
    expect(asked(state).map((r) => r[1])).toEqual([`${id(2)}/actions`, `${id(3)}/actions`]);
  });

  it('stops where somebody says so: the others are not asked for, and can be asked for again', async () => {
    const state = fleet(Array.from({ length: 8 }, () => null));
    let release = () => {};
    const held = new Promise<void>((resolve) => (release = resolve));
    const { user, confirm } = await open(state, {
      overrides: [
        http.post('*/api/v1/hosts/default/:name/actions', async () => {
          await held;
          return undefined;
        }),
      ],
    });
    await user.type(number(8), '8');
    await user.click(confirm());
    const dialog = within(await screen.findByRole('dialog', { name: 'Asking for 8 servers…' }));
    expect(dialog.getByRole('button', { name: 'Close' })).toBeDisabled();
    const leaving = new Event('beforeunload', { cancelable: true });
    window.dispatchEvent(leaving);
    expect(leaving.defaultPrevented).toBe(true);
    await user.click(dialog.getByRole('button', { name: 'Stop here' }));
    release();
    expect(await screen.findByText('3 of 8 servers asked for, 5 not asked for.')).toBeInTheDocument();
    expect(happened()['web-08']).toBe('Not asked for: it stays as it is.');
    expect(asked(state)).toHaveLength(3);
    expect(screen.getByRole('button', { name: 'Ask again for the 5 that are left…' })).toBeInTheDocument();
    const later = new Event('beforeunload', { cancelable: true });
    window.dispatchEvent(later);
    expect(later.defaultPrevented).toBe(false);
  });

  it('stops where the page goes away', async () => {
    const state = fleet(Array.from({ length: 8 }, () => null));
    let release = () => {};
    const held = new Promise<void>((resolve) => (release = resolve));
    const { user, confirm, router } = await open(state, {
      overrides: [
        http.post('*/api/v1/hosts/default/:name/actions', async () => {
          await held;
          return undefined;
        }),
      ],
    });
    await user.type(number(8), '8');
    await user.click(confirm());
    await screen.findByRole('dialog', { name: 'Asking for 8 servers…' });
    await act(() => router.navigate('/accounts'));
    await screen.findByRole('heading', { name: 'Accounts' });
    release();
    await waitFor(() => expect(Object.keys(state.operationRequests)).toHaveLength(3));
    // Time enough for a fourth.
    await new Promise((resolve) => setTimeout(resolve, 100));
    expect(asked(state)).toHaveLength(3);
  });

  it('does not turn Stop here, and an Enter that comes late, into a withdrawal', async () => {
    let release = () => {};
    const held = new Promise<void>((resolve) => (release = resolve));
    const { user, confirm } = await open(fleet([null, null]), {
      overrides: [
        http.post(`*/api/v1/hosts/default/${id(2)}/actions`, async () => {
          await held;
          return undefined;
        }),
      ],
    });
    await user.type(number(2), '2');
    await user.click(confirm());
    await waitFor(() => expect(happened()['web-01']).toMatch(/^Asked for: it waits for its turn/));
    expect(screen.getByRole('button', { name: 'Stop here' })).toHaveFocus();
    release();
    await screen.findByRole('button', { name: 'Withdraw the 2 that wait' });
    expect(screen.getByTestId('moves-asked')).toHaveFocus();
  });

  it('follows the servers, and withdraws the moves that still wait, not one that has begun', async () => {
    const state = fleet([null, null, null]);
    const { user, confirm, queryClient } = await open(state);
    await user.type(number(3), '3');
    await user.click(confirm());
    await screen.findByText('3 of 3 servers asked for.');
    takeUpOperation(state, 'default', id(1));
    await queryClient.invalidateQueries();
    await waitFor(() => expect(happened()['web-01']).toBe('On its way, step 1 of 7: checking that it can begin.'));
    // web-02 begins too, and this page has not heard of it.
    takeUpOperation(state, 'default', id(2));
    state.requests.length = 0;
    await user.click(screen.getByRole('button', { name: 'Withdraw the 2 that wait' }));
    expect(await screen.findByText('3 of 3 servers asked for, 1 withdrawn.')).toBeInTheDocument();
    await waitFor(() => expect(happened()['web-02']).toMatch(/^On its way, .+ It could not be withdrawn: /));
    expect(happened()['web-03']).toBe('Asked for and withdrawn: it stays as it is.');
    expect(asked(state).map((r) => [r[0], String(r[1]).replace(/\/[^/]+\?/, '/…?')]).sort()).toEqual([
      ['DELETE', `${id(2)}/actions/…?waiting=true`],
      ['DELETE', `${id(3)}/actions/…?waiting=true`],
    ]);
    expect(hostIn(state, id(2)).lastOperation?.state).toBe('Running');
    // Whoever withdrew it does not mean to ask for it again.
    expect(screen.queryByRole('button', { name: /^Ask again/ })).not.toBeInTheDocument();
  });
});

describe('Hetzner Cloud', () => {
  it('says that waiting costs the same, and names no hours', async () => {
    const state = createMockState();
    const cloud = state.accounts.find((a) => a.name === 'cloud-main')!;
    cloud.inspection = { sshKeySecret: 'cloud-main-ssh', passwordSet: false, passwordToNewHostKey: false, user: 'root', port: 22, auto: false, registerKey: false };
    cloud.ssh = fakeSSH('first', 'default', 'cloud-main', true);
    cloud.acquisition = acquisitionSetting({}, { required: false, trustFirstHostKey: true });
    state.hosts = state.hosts.filter((h) => h.account === 'cloud-main');
    const { dialog } = await open(state);
    expect(dialog.getByText(/It costs the same as a running server\./)).toBeInTheDocument();
    expect(screen.getByTestId('make-ready-queue')).not.toHaveTextContent(/an hour|hours/);
  });
});
