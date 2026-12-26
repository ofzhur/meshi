// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { screen, waitFor, within } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { describe, expect, it } from 'vitest';
import type { DiskPlanRequest, HostDetail, HostDisks, Permission, Session } from '../../api/types';
import { installEntry, looked } from '../../test/fixtures';
import { createMockState, mutations, takeUpOperation, VIEWER_TOKEN, type MockState } from '../../test/mockApi';
import { mockDecision, mockPlan, noteDisks } from '../../test/mockDisks';
import { renderApp } from '../../test/render';

const ROBOT = 'robot-main-2345678';
const KEY = `default/${ROBOT}`;
const ITEM = 'Install OS…';
const [NVME0, NVME1, HDD] = ['d4405e864f0', 'd4187e1379f', 'dca709b3269'];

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

/** As if someone had decided on the API: the decision of a wish, stored. */
function decided(state: MockState, wish: DiskPlanRequest, by = 'user:anna') {
  const kept = state.disks[KEY]!;
  const plan = mockPlan(hostOf(state), kept, wish);
  kept.decision = { ...mockDecision(plan, wish, by, false, ''), survey: kept.survey?.hash ?? '' };
  kept.resourceVersion = String(Number(kept.resourceVersion) + 1);
  noteDisks(hostOf(state), kept);
  return kept.decision;
}

/** The NVMe disks for the new system, the HDD with the data left as it is: 2 disks erased. */
const SYSTEM_ON_NVME: DiskPlanRequest = {
  way: 'disks',
  allow: 'listed',
  disks: [
    { key: NVME0, use: 'system' },
    { key: NVME1, use: 'system' },
    { key: HDD, use: 'leave' },
  ],
};

/** A session that holds exactly these permissions in default. */
const holding = (...permissions: Permission[]) =>
  http.get('*/api/v1/session', () =>
    HttpResponse.json<Session>({
      principal: { name: 'token:admin', kind: 'Token', method: 'token', mfa: false, authTime: null },
      session: null,
      permissions: { default: ['inventory.read', ...permissions] },
      roles: [],
    }),
  );

/** Opens the host's page and its danger menu, once the account was read. */
async function openMenu(state: MockState, opts: Parameters<typeof renderApp>[0] = {}) {
  const r = renderApp({ path: `/hosts/default/${ROBOT}`, state, ...opts });
  const more = await screen.findByRole('button', { name: 'More actions' });
  await waitFor(() => expect(state.requests.some((q) => q.path === '/api/v1/accounts?namespace=default')).toBe(true));
  await r.user.click(more);
  return r;
}

/** Opens the install dialog from the menu. */
async function openDialog(state: MockState, opts: Parameters<typeof renderApp>[0] = {}) {
  const r = await openMenu(state, opts);
  await r.user.click(screen.getByRole('menuitem', { name: ITEM }));
  const dialog = await screen.findByRole('dialog', { name: 'Install an operating system on worker-07' });
  return { ...r, dialog: within(dialog), element: dialog };
}

type Opened = Awaited<ReturnType<typeof openDialog>>;

/** From the system page: picks a published profile, keeps the host name, and goes on to the last page. */
async function pickSystem({ user, dialog }: Opened, profile = 'debian-13') {
  expect(await dialog.findByRole('radio', { name: profile })).toBeEnabled();
  await user.click(dialog.getByRole('radio', { name: profile }));
  await user.click(dialog.getByRole('button', { name: 'Next' }));
  await screen.findByRole('dialog', { name: /^Install .* on worker-07$/ });
}

const installRequests = (state: MockState) => mutations(state).filter((r) => r.path === `/api/v1/hosts/${KEY}/actions`);

describe('the menu item', () => {
  it('offers Install OS… in the danger menu, also when nobody decided about the disks', async () => {
    const state = lookedState('data');
    await openMenu(state);
    expect(screen.getByRole('menuitem', { name: ITEM })).toBeEnabled();
  });

  it('is disabled with the reason the API would give', async () => {
    const state = createMockState();
    const h = hostOf(state);
    h.consumer = { apiVersion: 'infrastructure.cluster.x-k8s.io/v1beta2', kind: 'MeshiMachine', namespace: 'default', name: 'example-md-0-abcde' };
    h.phase = 'Claimed';
    await openMenu(state, { overrides: [] });
    const item = screen.getByRole('menuitem', { name: /Install OS…/ });
    expect(item).toBeDisabled();
    expect(item).toHaveTextContent('Never on a claimed host, also not with force');
  });

  it('says that the account has no key', async () => {
    const state = createMockState();
    const robot = state.accounts.find((a) => a.name === 'robot-main')!;
    robot.inspection = null;
    await openMenu(state);
    expect(screen.getByRole('menuitem', { name: /Install OS…/ })).toHaveTextContent(/no SSH key/);
  });

  it('needs hosts.install: an operator without it sees no item, a viewer no menu', async () => {
    const first = await openMenu(createMockState(), { overrides: [holding('hosts.operate', 'hosts.update')] });
    expect(screen.queryByRole('menuitem', { name: /Install OS/ })).not.toBeInTheDocument();
    expect(screen.getByRole('menuitem', { name: 'Leave this server alone…' })).toBeInTheDocument();
    first.unmount();
    renderApp({ path: `/hosts/default/${ROBOT}`, token: VIEWER_TOKEN });
    await screen.findByRole('heading', { level: 1, name: 'worker-07' });
    expect(screen.queryByRole('button', { name: 'More actions' })).not.toBeInTheDocument();
  });
});

describe('installing an operating system', () => {
  it('asks about the disks first where nobody decided: Next saves the decision, then the system, then the name typed', async () => {
    const state = lookedState('data');
    const opened = await openDialog(state);
    const { dialog, user } = opened;
    // the choice of the panel What happens to its disks, without leaving the server alone or the question who may use it
    expect(await dialog.findByText('What should happen to it?')).toBeInTheDocument();
    expect(dialog.queryByRole('radio', { name: /Leave this server alone/ })).not.toBeInTheDocument();
    expect(dialog.queryByText('Others may use this server without asking again')).not.toBeInTheDocument();
    expect(dialog.queryByRole('button', { name: 'Save the decision' })).not.toBeInTheDocument();
    expect(dialog.getByRole('button', { name: 'Next' })).toBeDisabled();

    await user.click(dialog.getByRole('radio', { name: 'Choose disk by disk' }));
    const disks = dialog.getAllByTestId('decision-disk');
    await user.click(within(disks[0]!).getByRole('radio', { name: 'New system' }));
    await user.click(within(disks[1]!).getByRole('radio', { name: 'New system' }));
    await waitFor(() => expect(dialog.getByRole('button', { name: 'Next' })).toBeEnabled());
    await user.click(dialog.getByRole('button', { name: 'Next' }));

    // saved: the decision is the one the installation names
    expect(await dialog.findByRole('radiogroup', { name: 'OS profile' })).toBeInTheDocument();
    const saved = state.disks[KEY]!.decision!;
    expect(saved.way).toBe('disks');
    expect(saved.by).toBe('token:admin');
    expect(dialog.getByLabelText('Host name of the new system')).toHaveValue('worker-07');
    await pickSystem(opened);

    const last = within(screen.getByRole('dialog', { name: 'Install Debian 13 on worker-07' }));
    expect(last.getByTestId('install-gone')).toHaveTextContent('Gone“Debian 13”');
    expect(last.getByTestId('install-stays')).toHaveTextContent(/^Stays“data\/pg”, “data\/backup”/);
    expect(last.getByTestId('install-steps')).toHaveTextContent(
      [
        'What happens now',
        'meshi looks at the disks again.',
        'The server restarts into a rescue system. What runs on it stops.',
        'There it is checked once more. If anything else would be lost, nothing is written and the old system starts again.',
        'Debian 13 is installed, and the server starts it.',
        'Afterwards the server is held until someone releases it.',
        "meshi registers the account's key at the ISP if it is not there, and replaces a rescue system someone else armed.",
        'Stop your databases first: the restart ends them, ready or not.',
      ].join(''),
    );
    const button = last.getByRole('button', { name: 'Erase 2 disks and install' });
    expect(button).toBeDisabled();
    await user.type(last.getByLabelText(`Type ${ROBOT} to confirm`), 'robot-main-234567');
    expect(button).toBeDisabled();
    await user.type(last.getByLabelText(`Type ${ROBOT} to confirm`), '8');
    expect(button).toBeEnabled();
    await user.click(button);

    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
    expect(installRequests(state).map((r) => r.body)).toEqual([
      {
        action: 'install',
        confirm: ROBOT,
        params: { profile: 'debian-13', profileSource: 'published', hostname: 'worker-07', decision: saved.hash },
      },
    ]);
    expect(await screen.findByText('Install requested')).toBeInTheDocument();
  });

  it('shows a decision with Change…, and goes on without saving one', async () => {
    const state = lookedState('data');
    const d = decided(state, { way: 'erase', allow: 'listed', volumes: [] });
    const opened = await openDialog(state);
    const { dialog, user } = opened;
    expect(await dialog.findByTestId('decision-line')).toHaveTextContent(/^Decided: erase everything\. anna, /);
    expect(within(dialog.getByTestId('decision-gone')).getByText('data/pg')).toBeInTheDocument();
    // Change… is the panel's choice, and back
    await user.click(dialog.getByRole('button', { name: 'Change…' }));
    expect(await dialog.findByText('What should happen to it?')).toBeInTheDocument();
    await user.click(dialog.getByRole('button', { name: 'Keep the decision as it is' }));
    await user.click(await dialog.findByRole('button', { name: 'Next' }));
    await pickSystem(opened, 'ubuntu-26.04');
    const last = within(screen.getByRole('dialog', { name: 'Install Ubuntu 26.04 on worker-07' }));
    expect(last.getByTestId('install-gone')).toHaveTextContent('Gone5 volumes, about 759 GB, and “Debian 13”');
    expect(last.getByTestId('install-stays')).toHaveTextContent('Staysnothing');
    await user.type(last.getByLabelText(`Type ${ROBOT} to confirm`), ROBOT);
    await user.click(last.getByRole('button', { name: `Erase ${d.disks.length} disks and install` }));
    await waitFor(() => expect(installRequests(state)).toHaveLength(1));
    expect(mutations(state).filter((r) => r.method === 'PUT')).toEqual([]);
    expect((installRequests(state)[0]?.body as { params: Record<string, string> }).params.decision).toBe(d.hash);
  });

  it('says that disks that look empty need no decision, and sends none', async () => {
    const state = lookedState('empty');
    const opened = await openDialog(state);
    const { dialog, user } = opened;
    expect(await dialog.findByTestId('install-blank')).toHaveTextContent(/^Its disks look empty\./);
    await user.click(dialog.getByRole('button', { name: 'Next' }));
    await pickSystem(opened);
    const last = within(screen.getByRole('dialog', { name: 'Install Debian 13 on worker-07' }));
    expect(last.getByTestId('install-gone')).toHaveTextContent('nothing anybody saw: its disks look empty');
    expect(last.queryByText(/Stop your databases first/)).not.toBeInTheDocument();
    await user.type(last.getByLabelText(`Type ${ROBOT} to confirm`), ROBOT);
    await user.click(last.getByRole('button', { name: 'Install' }));
    await waitFor(() => expect(installRequests(state)).toHaveLength(1));
    expect((installRequests(state)[0]?.body as { params: Record<string, string> }).params).toEqual({
      profile: 'debian-13',
      profileSource: 'published',
      hostname: 'worker-07',
    });
  });

  it('decides anyway on disks that look empty', async () => {
    const { dialog, user } = await openDialog(lookedState('empty'));
    await user.click(await dialog.findByRole('button', { name: 'Decide anyway' }));
    expect(await dialog.findByRole('radio', { name: /Erase everything/ })).toBeInTheDocument();
    await user.click(dialog.getByRole('button', { name: 'Back' }));
    expect(await dialog.findByTestId('install-blank')).toBeInTheDocument();
  });

  it('asks to look again at a decision that no longer holds', async () => {
    const state = lookedState('data');
    decided(state, { way: 'erase', allow: 'listed', volumes: [] });
    const kept = state.disks[KEY]!;
    kept.lastCheck = { operationID: '', at: null, result: 'Different', decision: kept.decision!.hash, survey: kept.survey!.hash, differences: ['"data/mail" (40 GB) is new'], plan: '' };
    noteDisks(hostOf(state), kept);
    const { dialog } = await openDialog(state);
    expect(await dialog.findByTestId('install-decide-again')).toHaveTextContent(
      'Something changed since anna decided: "data/mail" (40 GB) is new. Look at it and decide again.',
    );
    expect(dialog.getByText('What should happen to it?')).toBeInTheDocument();
    expect(dialog.getByRole('button', { name: 'Next' })).toBeDisabled();
  });

  it('takes a server nobody looked at without a look, the name typed for the decision too', async () => {
    const state = createMockState();
    const opened = await openDialog(state);
    const { dialog, user } = opened;
    await user.click(await dialog.findByRole('button', { name: 'Decide without looking…' }));
    await waitFor(() => expect(dialog.getByRole('button', { name: 'Next' })).toBeEnabled());
    await user.click(dialog.getByRole('button', { name: 'Next' }));
    await pickSystem(opened);
    expect(state.disks[KEY]?.decision?.allow).toBe('ifBlank');
    expect(screen.getByRole('button', { name: 'Install' })).toBeDisabled();
  });

  it('notices a decision that changed while it was open, and installs nothing until someone looks again', async () => {
    const state = lookedState('data');
    decided(state, SYSTEM_ON_NVME);
    const opened = await openDialog(state);
    const { user, queryClient } = opened;
    await user.click(await opened.dialog.findByRole('button', { name: 'Next' }));
    await pickSystem(opened);
    const last = within(screen.getByRole('dialog', { name: 'Install Debian 13 on worker-07' }));
    await user.type(last.getByLabelText(`Type ${ROBOT} to confirm`), ROBOT);
    expect(last.getByRole('button', { name: 'Erase 2 disks and install' })).toBeEnabled();

    // bob decides something else, and the page reads the host again
    decided(state, { way: 'erase', allow: 'listed', volumes: [] }, 'user:bob');
    await queryClient.invalidateQueries();
    expect(await last.findByTestId('install-changed')).toHaveTextContent('bob decided something else meanwhile.');
    expect(last.getByRole('button', { name: 'Erase 2 disks and install' })).toBeDisabled();
    await user.click(last.getByRole('button', { name: 'Look again' }));
    expect(await within(screen.getByRole('dialog')).findByTestId('decision-line')).toHaveTextContent(/^Decided: erase everything\. bob, /);
    expect(installRequests(state)).toEqual([]);
  });

  it("keeps the dialog open on the API's refusal, says it, and offers to look again", async () => {
    const state = lookedState('data');
    decided(state, SYSTEM_ON_NVME);
    const opened = await openDialog(state);
    const { user } = opened;
    await user.click(await opened.dialog.findByRole('button', { name: 'Next' }));
    await pickSystem(opened);
    // anna decides something else between the page and the click, unseen
    decided(state, { way: 'erase', allow: 'listed', volumes: [] });
    const last = within(screen.getByRole('dialog', { name: 'Install Debian 13 on worker-07' }));
    await user.type(last.getByLabelText(`Type ${ROBOT} to confirm`), ROBOT);
    await user.click(last.getByRole('button', { name: 'Erase 2 disks and install' }));
    expect(await last.findByTestId('install-refused')).toHaveTextContent('anna decided something else about worker-07 just now');
    expect(screen.getByRole('dialog', { name: 'Install Debian 13 on worker-07' })).toBeInTheDocument();
    await user.click(last.getByRole('button', { name: 'Look again' }));
    expect(await within(screen.getByRole('dialog')).findByTestId('decision-line')).toHaveTextContent(/^Decided: erase everything\. anna, /);
    expect(screen.queryByTestId('install-refused')).not.toBeInTheDocument();
  });

  it('says the refusal for blank disks a new look found data on', async () => {
    const state = lookedState('empty');
    const opened = await openDialog(state);
    const { user } = opened;
    expect(await opened.dialog.findByTestId('install-blank')).toBeInTheDocument();
    await user.click(opened.dialog.getByRole('button', { name: 'Next' }));
    await pickSystem(opened);
    // a look between the page and the click finds something on the disks
    state.disks[KEY]!.survey!.word = 'has-data';
    const last = within(screen.getByRole('dialog', { name: 'Install Debian 13 on worker-07' }));
    await user.type(last.getByLabelText(`Type ${ROBOT} to confirm`), ROBOT);
    await user.click(last.getByRole('button', { name: 'Install' }));
    expect(await last.findByTestId('install-refused')).toHaveTextContent('worker-07 has data, and nobody decided what happens to it');
    expect((installRequests(state).at(-1)?.body as { params: Record<string, string> }).params.decision).toBeUndefined();
  });

  it('says the refusal for a decision taken back, and for a left-alone server', async () => {
    const state = lookedState('data');
    decided(state, SYSTEM_ON_NVME);
    const opened = await openDialog(state);
    const { user } = opened;
    await user.click(await opened.dialog.findByRole('button', { name: 'Next' }));
    await pickSystem(opened);
    state.disks[KEY]!.decision = null;
    const last = within(screen.getByRole('dialog', { name: 'Install Debian 13 on worker-07' }));
    await user.type(last.getByLabelText(`Type ${ROBOT} to confirm`), ROBOT);
    await user.click(last.getByRole('button', { name: 'Erase 2 disks and install' }));
    expect(await last.findByTestId('install-refused')).toHaveTextContent('the decision about the disks of worker-07 was taken back: decide again');

    hostOf(state).hold = { reason: 'InUse', operationID: 'r1', by: 'user:bob', at: '2026-12-17T10:00:00Z', note: '' };
    await user.click(last.getByRole('button', { name: 'Back' }));
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.type(screen.getByLabelText(`Type ${ROBOT} to confirm`), ROBOT);
    await user.click(screen.getByRole('button', { name: 'Erase 2 disks and install' }));
    await waitFor(() =>
      expect(screen.getByTestId('install-refused')).toHaveTextContent(/^bob left worker-07 alone on 17 Dec(?: 2026)?: it is in use\. Release it first/),
    );
  });

  it('promises no old system where an earlier install wrote to the disks', async () => {
    const state = lookedState('data');
    decided(state, SYSTEM_ON_NVME);
    const message =
      'Writing had begun: the image could not be fetched to its end. The old system is gone. It waits in the rescue system; cleanup: done; the disks may be half-written: install again, or release';
    hostOf(state).installs = [installEntry({ operationID: 'op-1', state: 'Failed', system: '', message })];
    state.disks[KEY]!.written = { operationID: 'op-1', at: '2026-12-17T20:41:00Z', disks: [] };
    const opened = await openDialog(state);
    await opened.user.click(await opened.dialog.findByRole('button', { name: 'Next' }));
    await pickSystem(opened);
    const last = within(screen.getByRole('dialog', { name: 'Install Debian 13 on worker-07' }));
    expect(last.getByTestId('install-steps')).toHaveTextContent(
      'There it is checked once more. An earlier install wrote to the disks already: if anything else would be lost, nothing more is written, and the server stays in the rescue system.',
    );
    expect(last.queryByText(/the old system starts again/)).not.toBeInTheDocument();
  });

  describe('a decision taken without a look', () => {
    /** As if anna had decided on the API about worker-07, which nobody looked at. */
    function blindState(allow: 'ifBlank' | 'ifOldSystem' | 'anything'): MockState {
      const state = createMockState();
      const h = hostOf(state);
      const wish: DiskPlanRequest = { way: 'erase', allow };
      const kept: HostDisks = { host: ROBOT, resourceVersion: '1', survey: null, reason: '', decision: null, lastCheck: null, written: null, afterwards: null, condition: null, nothingToLose: false };
      kept.decision = mockDecision(mockPlan(h, kept, wish), wish, 'user:anna', false, '');
      state.disks[KEY] = kept;
      noteDisks(h, kept);
      return state;
    }

    const checked = 'There it is checked once more. If anything else would be lost, nothing is written and the old system starts again.';
    const cases = [
      {
        allow: 'anything',
        gone: 'whatever is on its disks: nobody looked at them',
        step: 'There nothing on the disks stops it: whatever is on them is lost, and nobody will have seen it.',
        button: 'Erase the disks and install',
      },
      { allow: 'ifOldSystem', gone: 'an old system, if that is all there is: nobody looked', step: checked, button: 'Erase the disks and install' },
      { allow: 'ifBlank', gone: 'nothing: the disks must be blank', step: checked, button: 'Install' },
    ] as const;
    for (const c of cases) {
      it(`says what ${c.allow} may lose, and whether the check can stop it`, async () => {
        const opened = await openDialog(blindState(c.allow));
        expect(await opened.dialog.findByTestId('decision-line')).toHaveTextContent(/^Decided: without a look/);
        await opened.user.click(opened.dialog.getByRole('button', { name: 'Next' }));
        await pickSystem(opened);
        const last = within(screen.getByRole('dialog', { name: 'Install Debian 13 on worker-07' }));
        expect(last.getByTestId('install-gone')).toHaveTextContent(`Gone${c.gone}`);
        expect(last.getByTestId('install-stays')).toHaveTextContent('Staysnothing');
        expect(last.getByTestId('install-steps')).toHaveTextContent(c.step);
        if (c.allow === 'anything') expect(last.getByTestId('install-steps')).not.toHaveTextContent(checked);
        expect(last.getByRole('button', { name: c.button })).toBeDisabled();
      });
    }
  });

  it('disables a profile that cannot be installed, and checks the host name', async () => {
    const opened = await openDialog(lookedState('empty'));
    const { dialog, user } = opened;
    await user.click(await dialog.findByRole('button', { name: 'Next' }));
    await user.click(await dialog.findByText('Other published profiles'));
    expect(dialog.getByRole('radio', { name: 'freebsd-15.1' })).toBeDisabled();
    expect(dialog.getByRole('radio', { name: 'freebsd-15.1' })).toHaveAccessibleDescription(expect.stringContaining('installs in two steps'));
    await user.click(dialog.getByRole('radio', { name: 'debian-13' }));
    const name = dialog.getByLabelText('Host name of the new system');
    await user.clear(name);
    await user.type(name, 'Web_01');
    expect(dialog.getByText('use a-z, 0-9 and "-" between the dots; no part starts or ends with "-"')).toBeInTheDocument();
    expect(dialog.getByRole('button', { name: 'Next' })).toBeDisabled();
    await user.clear(name);
    await user.type(name, 'web-01.example.com');
    await user.click(dialog.getByRole('button', { name: 'Next' }));
    await screen.findByRole('dialog', { name: 'Install Debian 13 on worker-07' });
  });

  it('ends Held with the installation recorded, and offers to release it', async () => {
    const state = lookedState('empty');
    const opened = await openDialog(state);
    const { dialog, user, queryClient } = opened;
    await user.click(await dialog.findByRole('button', { name: 'Next' }));
    await pickSystem(opened);
    await user.type(screen.getByLabelText(`Type ${ROBOT} to confirm`), ROBOT);
    await user.click(screen.getByRole('button', { name: 'Install' }));
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
    takeUpOperation(state, 'default', ROBOT, 'Succeeded');
    await queryClient.invalidateQueries();
    expect(await screen.findByTestId('install-end-heading')).toHaveTextContent('Debian 13 is installed.');
    expect(screen.getByTestId('last-operation')).toHaveTextContent('Debian 13 is installed as worker-07. Held until someone releases it');
    expect(hostOf(state).phase).toBe('Held');
    expect(within(screen.getByTestId('installs-panel')).getByTestId('install-entry')).toHaveTextContent('published/debian-13');
    await user.click(within(screen.getByTestId('install-end')).getByRole('button', { name: 'Release…' }));
    expect(screen.getByRole('dialog', { name: 'Release worker-07?' })).toBeInTheDocument();
  });
});
