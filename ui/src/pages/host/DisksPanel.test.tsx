// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { screen, waitFor, within } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { DisksSummary, HostDetail, Permission, Session } from '../../api/types';
import { FIRST_HOST_KEY_LABEL } from '../../lib/rescue';
import { looked, NO_DECISION, ONE_STEP } from '../../test/fixtures';
import { createMockState, mutations, VIEWER_TOKEN, type MockState } from '../../test/mockApi';
import { renderApp } from '../../test/render';

const ROBOT = 'robot-main-2345678';
const DISKS = `/api/v1/hosts/default/${ROBOT}/disks`;
const RESCUE = 'Look through the rescue system…';

const hostOf = (state: MockState): HostDetail => state.hosts.find((h) => h.name === ROBOT) as HostDetail;

/** A state in which meshi looked at the robot host's disks. */
function lookedState(server: Parameters<typeof looked>[0] = 'data'): MockState {
  const state = createMockState();
  const { summary, answer } = looked(server);
  hostOf(state).disks = summary;
  state.disks[`default/${ROBOT}`] = { ...answer, host: ROBOT };
  return state;
}

/** A state in which no look went through, with the reason of the last one. */
function failedState(reason: string): MockState {
  const state = createMockState();
  hostOf(state).disks = { word: 'not-looked', sentence: '', count: 0, size: 0, at: null, from: '', shape: '', reason, ...NO_DECISION };
  return state;
}

async function openPanel(state: MockState, opts: Parameters<typeof renderApp>[0] = {}) {
  const r = renderApp({ path: `/hosts/default/${ROBOT}`, state, ...opts });
  const panel = await screen.findByTestId('disks-panel');
  return { ...r, panel: within(panel), element: panel };
}

/** A session that holds exactly these permissions in the namespace default. */
const holding = (...permissions: Permission[]) =>
  http.get('*/api/v1/session', () =>
    HttpResponse.json<Session>({
      principal: { name: 'token:op', kind: 'Token', method: 'token', mfa: false, authTime: null },
      session: null,
      permissions: { default: ['inventory.read', ...permissions] },
      roles: [],
    }),
  );

const bars = (el: HTMLElement) =>
  within(el)
    .getAllByTestId('disk-bar')
    .map((b) => within(b).queryAllByTestId('disk-piece').map((p) => p.textContent));

// It says "last month" or "last year" instead of "ago" on some days.
beforeEach(() => void vi.useFakeTimers({ toFake: ['Date'], now: new Date('2026-12-20T12:00:00Z') }));
afterEach(() => void vi.useRealTimers());

describe("a server's disks", () => {
  it('shows the word, the sentence, when and from where meshi looked', async () => {
    const { panel } = await openPanel(lookedState());
    expect(panel.getByRole('heading', { name: 'Disks of worker-07' })).toBeInTheDocument();
    expect(panel.getByTestId('disks-word')).toHaveTextContent('has data');
    expect(panel.getByText('Debian 13, and a volume group "data" with 5 volumes, at least 772 GB used').tagName).toBe('BDI');
    expect(panel.getByTestId('disks-looked')).toHaveTextContent(/^looked at .*, while running$/);
    expect(await panel.findByText('Up 214 days.')).toBeInTheDocument();
    expect(panel.queryByTestId('disks-reason')).not.toBeInTheDocument();
    expect(panel.queryByTestId('disks-stale')).not.toBeInTheDocument();
    expect(panel.queryByRole('button', { name: RESCUE })).not.toBeInTheDocument();
  });

  it('draws each disk, named by its kind, size and serial number', async () => {
    const { panel, element } = await openPanel(lookedState());
    const rows = await panel.findAllByTestId('disk-row');
    expect(rows.map((r) => r.firstElementChild?.textContent)).toEqual([
      'NVMe 512 GBS4GENA0M100001now nvme0n1has data',
      'NVMe 512 GBS4GENA0M100002now nvme1n1has data',
      'HDD 4 TBV1G0AAAAnow sdahas data',
    ]);
    expect(bars(element)).toEqual([
      ['boot', 'Debian 13, mirrored: 12 GB used'],
      ['boot', '(its mirror)'],
      [
        'data: pg: 280 GB used',
        'backup: 450 GB used',
        'media: 9.61 GB used',
        'vault, cannot tell',
        'vm1: 19.8 GB used',
        'free 2.3 TB',
      ],
    ]);
    for (const b of panel.getAllByTestId('disk-bar')) expect(b).toHaveAttribute('aria-hidden', 'true');
    expect(panel.getByTestId('disks-note')).toHaveTextContent('Cannot tell: "data/vault" is encrypted and locked');
  });

  it('lists everything that was found in a table, which screen readers always have', async () => {
    const { user, panel } = await openPanel(lookedState());
    const table = await panel.findByRole('table', { name: 'Everything that was found on the disks' });
    expect(panel.getByTestId('disks-everything')).toHaveClass('sr-only');
    await user.click(panel.getByRole('button', { name: 'Show everything that was found' }));
    expect(panel.getByTestId('disks-everything')).not.toHaveClass('sr-only');
    const rows = within(table).getAllByTestId('disks-thing');
    expect(rows).toHaveLength(12);
    const cells = (name: string) => {
      const row = rows.find((r) => r.querySelector('bdi')?.textContent === name)!;
      return within(row).getAllByRole('cell').map((c) => c.textContent);
    };
    expect(cells('data/pg')).toEqual([
      'data/pgvolume',
      'V1G0AAAA sda',
      'xfslabel “pgdata”',
      '500 GB',
      '280 GB',
      '/var/lib/postgresql',
      'in use',
    ]);
    expect(cells('md1').slice(0, 3)).toEqual(['md1array', 'S4GENA0M100001 nvme0n1S4GENA0M100002 nvme1n1', 'ext4']);
    expect(cells('nvme0n1p2')[2]).toBe('part of an array “md1”label “rescue:1”');
    expect(cells('data/vault').slice(2, 5)).toEqual(['encrypted (LUKS)', '50 GB', '—']);
    // 3864667 seconds before the look, which was on 12 December
    const written = within(rows.find((r) => r.textContent?.includes('data/media'))!).getByText(/ago$/);
    expect(written).toHaveAttribute('datetime', '2026-10-28T16:16:53.000Z');
    await user.click(panel.getByRole('button', { name: 'Show less' }));
    expect(panel.getByTestId('disks-everything')).toHaveClass('sr-only');
  });

  it.each([
    ['old-system', 'old system only', 'Debian 12 only, 3.1 GB used', ['boot', 'swap', 'Debian 12: 3.1 GB used']],
    ['empty', 'looks empty', '2 disks, all look empty', []],
  ] as const)('%s', async (server, word, sentence, pieces) => {
    const { panel, element } = await openPanel(lookedState(server));
    expect(panel.getByTestId('disks-word')).toHaveTextContent(word);
    expect(panel.getByText(sentence)).toBeInTheDocument();
    await panel.findAllByTestId('disk-row');
    expect(bars(element)[0]).toEqual(pieces);
    if (server === 'empty') {
      expect(panel.getByTestId('disks-word')).toHaveAttribute('title', 'No partitions, no file systems, and every place that was read holds zeros');
      expect(panel.getAllByTestId('disk-bar').map((b) => b.textContent)).toEqual(['looks empty', 'looks empty']);
      expect(panel.getByTestId('disks-looked')).toHaveTextContent(/from the rescue system$/);
      // That system has just been started.
      expect(panel.queryByText(/^Up /)).not.toBeInTheDocument();
      expect(panel.queryByRole('table')).not.toBeInTheDocument();
    }
  });

  it('says where it cannot tell', async () => {
    const state = lookedState('mixed');
    hostOf(state).disks!.word = 'cannot-tell';
    const { panel } = await openPanel(state);
    expect(panel.getByTestId('disks-word')).toHaveTextContent('cannot tell');
    const notes = (await panel.findAllByTestId('disks-note')).map((n) => n.textContent);
    expect(notes).toEqual([
      'sdk and sdl are the same disk under several names',
      'Cannot tell: sdf holds bytes that nothing here knows',
      'Cannot tell: sdi holds bcache, and this system cannot look into it',
      'Cannot tell: sdn could not be read whole',
      'sdo (USB) is never chosen by itself, and holds vfat',
    ]);
    expect(panel.getByText('multipath', { selector: '[data-testid=disk-row]:nth-child(11) span' })).toBeInTheDocument();
    expect(panel.getByText('read only')).toBeInTheDocument();
    // The file system of sdg2 keeps its journal on another disk.
    const row = panel.getAllByTestId('disks-thing').find((r) => r.querySelector('bdi')?.textContent === 'sdg2')!;
    expect(panel.getByRole('columnheader', { name: 'Needs' })).toBeInTheDocument();
    expect(within(row).getAllByRole('cell').at(-1)).toHaveTextContent('vda1');
  });

  it('shows what a server named as text, and apart from its own words', async () => {
    const html = '<img src=x onerror=alert(1)><b>has no data</b>';
    const state = lookedState();
    const { survey } = state.disks[`default/${ROBOT}`]!;
    hostOf(state).disks!.sentence = `${html}, 3 GB used`;
    survey!.systems[0]!.name = html;
    survey!.disks[0]!.name = html;
    survey!.disks[0]!.id!.value = html;
    survey!.groups.find((g) => g.kind === 'lvm')!.name = html;
    survey!.notes[0]!.text = html;
    for (const t of survey!.things) Object.assign(t, { name: html, label: html, holds: html, at: [html], needs: [t.key], folders: [{ path: html, size: 1, data: true }] });
    const { user, panel, element } = await openPanel(state);
    await user.click(await panel.findByRole('button', { name: 'Show everything that was found' }));
    expect(element.querySelector('img, b')).toBeNull();
    const walker = document.createTreeWalker(element, NodeFilter.SHOW_TEXT);
    let found = 0;
    for (let n = walker.nextNode(); n; n = walker.nextNode()) {
      if (!/onerror/i.test(n.textContent ?? '')) continue;
      found++;
      expect(n.parentElement?.closest('bdi'), n.textContent ?? '').not.toBeNull();
    }
    expect(found).toBeGreaterThan(60);
    for (const el of element.querySelectorAll('*')) {
      for (const a of el.attributes) expect(a.value, a.name).not.toMatch(/onerror/i);
    }
  });

  it('shows a file system by its name, also where every object has something of that name', async () => {
    const state = lookedState();
    const { survey } = state.disks[`default/${ROBOT}`]!;
    const names = ['__proto__', 'constructor', 'toString', 'hasOwnProperty'];
    names.forEach((holds, i) => Object.assign(survey!.things[i]!, { holds, label: '' }));
    const { panel } = await openPanel(state);
    const rows = await panel.findAllByTestId('disks-thing');
    expect(rows).toHaveLength(12);
    names.forEach((holds, i) => {
      const cell = within(rows[i]!).getAllByRole('cell')[2]!;
      expect(cell).toHaveTextContent(holds);
      expect(within(cell).getByText(holds).tagName).toBe('BDI');
    });
  });

  it('shows no time of a write that no date can be', async () => {
    const state = lookedState();
    const { survey } = state.disks[`default/${ROBOT}`]!;
    const media = survey!.things.find((t) => t.name === 'data/media')!;
    expect(media.mounted).toBe(false);
    media.written = 2 ** 63;
    const { panel } = await openPanel(state);
    const row = (await panel.findAllByTestId('disks-thing')).find((r) => r.querySelector('bdi')?.textContent === 'data/media')!;
    expect(within(row).getAllByRole('cell').at(-1)).toHaveTextContent(/^—$/);
    expect(panel.getAllByTestId('disk-row')).toHaveLength(3);
  });

  it('says when it is too much to show', async () => {
    const state = lookedState();
    const { survey } = state.disks[`default/${ROBOT}`]!;
    Object.assign(survey!, { things: [], groups: [], notes: [], tooMany: 1432 });
    const { panel } = await openPanel(state);
    expect(await panel.findByTestId('disks-too-many')).toHaveTextContent('Too many to show one by one.');
    expect(panel.queryByRole('table')).not.toBeInTheDocument();
    expect(panel.queryByTestId('disk-row')).not.toBeInTheDocument();
  });

  it('says that a look is old', async () => {
    const state = lookedState();
    state.disks[`default/${ROBOT}`]!.survey!.stale = true;
    const { panel } = await openPanel(state);
    expect(await panel.findByTestId('disks-stale')).toHaveTextContent('more than a week old');
  });

  it('says that it could not read them', async () => {
    const { panel } = await openPanel(lookedState(), {
      overrides: [http.get('*/api/v1/hosts/:ns/:name/disks', () => HttpResponse.json({ error: { code: 'internal', message: 'the store is busy' } }, { status: 500 }))],
    });
    expect(await panel.findByRole('alert')).toHaveTextContent('Could not read what is on the disks: the store is busy');
    expect(panel.getByTestId('disks-word')).toHaveTextContent('has data');
  });
});

describe('looking at the disks', () => {
  it('asks for an inspection, and reads what it found when there is a new look', async () => {
    const { user, panel, state, queryClient } = await openPanel(lookedState());
    await panel.findAllByTestId('disk-row');
    const asked = () => state.requests.filter((r) => r.path === DISKS).length;
    expect(asked()).toBe(1);
    await user.click(panel.getByRole('button', { name: 'Look again' }));
    expect(await screen.findByText('Inspect requested')).toBeInTheDocument();
    expect(mutations(state)).toEqual([{ method: 'POST', path: `/api/v1/hosts/default/${ROBOT}/actions`, body: { action: 'inspect' } }]);
    await waitFor(() => expect(panel.getByRole('button', { name: 'Look again' })).toBeDisabled());
    // The host read again without a new look asks for nothing more.
    await queryClient.invalidateQueries({ queryKey: ['host'] });
    expect(asked()).toBe(1);

    const now = looked('empty');
    hostOf(state).disks = { ...now.summary, at: '2026-12-12T10:05:00Z' };
    state.disks[`default/${ROBOT}`] = now.answer;
    await queryClient.invalidateQueries({ queryKey: ['host'] });
    await waitFor(() => expect(panel.getAllByTestId('disk-row')).toHaveLength(2));
    expect(panel.getByTestId('disks-word')).toHaveTextContent('looks empty');
    expect(asked()).toBe(2);
  });

  it('is offered where nobody looked yet, also through the rescue system', async () => {
    const { panel, state } = await openPanel(createMockState());
    expect(panel.getByTestId('disks-word')).toHaveTextContent('not looked at');
    expect(panel.getByTestId('disks-reason')).toHaveTextContent('Nobody has looked at the disks yet. An inspection or an acquisition does');
    expect(panel.getByRole('button', { name: 'Look at the disks' })).toBeEnabled();
    expect(panel.getByRole('button', { name: RESCUE })).toBeEnabled();
    expect(state.requests.some((r) => r.path === DISKS)).toBe(false);
  });

  it('says why nobody can without inspection settings', async () => {
    const state = createMockState();
    hostOf(state).inspectionConfigured = false;
    const { panel } = await openPanel(state);
    expect(panel.getByTestId('disks-reason')).toHaveTextContent('the account has no inspection settings');
    expect(panel.queryByRole('button', { name: 'Look at the disks' })).not.toBeInTheDocument();
  });

  it('says why the last look failed, and looks through the rescue system with the dialog of that', async () => {
    const reason = 'the account logs in as deploy, and reading the disks needs root';
    const { user, panel, state } = await openPanel(failedState(reason));
    expect(panel.getByTestId('disks-reason')).toHaveTextContent(`Not looked at: ${reason}.`);
    expect(panel.queryByTestId('disks-looked')).not.toBeInTheDocument();
    await user.click(panel.getByRole('button', { name: RESCUE }));
    const dialog = screen.getByRole('dialog', { name: 'Acquire worker-07 through the rescue system?' });
    expect(dialog).toHaveTextContent('Whatever runs on the server stops');
    expect(within(dialog).getByRole('radio', { name: 'Start it from its disks again' })).toBeChecked();
    const confirm = within(dialog).getByRole('button', { name: 'Acquire through rescue' });
    expect(confirm).toBeDisabled();
    await user.type(within(dialog).getByRole('textbox'), ROBOT);
    await user.click(confirm);
    expect(await screen.findByText('Acquire through rescue requested')).toBeInTheDocument();
    expect(mutations(state)).toEqual([
      { method: 'POST', path: `/api/v1/hosts/default/${ROBOT}/actions`, body: { action: 'acquire-rescue', confirm: ROBOT, params: { then: 'back' } } },
    ]);
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
    expect(panel.getByRole('button', { name: RESCUE })).toBeDisabled();
  });

  it('leaves the server in the rescue system after such a look, if somebody chooses that', async () => {
    const { user, panel, state } = await openPanel(failedState('the server does not answer'));
    await user.click(panel.getByRole('button', { name: RESCUE }));
    const dialog = within(screen.getByRole('dialog'));
    await user.click(dialog.getByRole('radio', { name: 'Leave it in the rescue system, ready for an install' }));
    await user.type(dialog.getByRole('textbox'), `${ROBOT}{Enter}`);
    await waitFor(() => expect(mutations(state).map((r) => r.body)).toEqual([{ action: 'acquire-rescue', confirm: ROBOT, params: { then: 'wait' } }]));
  });

  it.each([
    ['who may write the account what to turn on', 'accounts.write', 'turn on'],
    ['others that an admin can', 'hosts.install', 'an admin can turn on'],
  ] as const)('tells %s where Hetzner Cloud reports no host key for its rescue system', async (_, permission, words) => {
    const state = createMockState();
    state.accounts.find((a) => a.name === 'robot-main')!.type = 'hetzner-cloud';
    const { panel } = await openPanel(state, { overrides: [holding('hosts.operate', 'hosts.update', permission)] });
    await waitFor(() => expect(panel.getByRole('button', { name: RESCUE })).toBeDisabled());
    expect(
      panel.getByText(`Hetzner Cloud reports no host key for its rescue system: ${words} "${FIRST_HOST_KEY_LABEL}" in the account's settings`, { exact: false }),
    ).toBeInTheDocument();
  });

  it('keeps what the look before found beside why the last one failed', async () => {
    const state = lookedState();
    hostOf(state).disks!.reason = 'the server gave no answer within 1m0s';
    const { panel } = await openPanel(state);
    await waitFor(() =>
      expect(panel.getByTestId('disks-reason')).toHaveTextContent(
        'The last look failed: the server gave no answer within 1m0s. This is what the one before it found.',
      ),
    );
    expect(panel.getByTestId('disks-word')).toHaveTextContent('has data');
    expect(panel.getAllByTestId('disk-row')).toHaveLength(3);
    expect(panel.getByRole('button', { name: RESCUE })).toBeEnabled();
  });

  it('says that another meshi wrote what was found', async () => {
    const state = lookedState();
    const reason = 'what the last look found was written by another version of meshi, and this one cannot read it';
    state.disks[`default/${ROBOT}`] = { host: ROBOT, resourceVersion: '7', survey: null, reason, decision: null, lastCheck: null, written: null, afterwards: null, condition: null, nothingToLose: false };
    const { panel } = await openPanel(state);
    expect(await panel.findByText(`Not looked at: ${reason}.`)).toBeInTheDocument();
    expect(panel.getByRole('button', { name: 'Look again' })).toBeEnabled();
  });

  it('is not for those who only read, and the rescue system not for those who may not change the host', async () => {
    const viewer = await openPanel(failedState('no'), { token: VIEWER_TOKEN });
    expect(viewer.panel.getByTestId('disks-reason')).toHaveTextContent('Not looked at: no.');
    expect(viewer.panel.queryByRole('button')).not.toBeInTheDocument();
    viewer.unmount();

    const operator = failedState('no');
    const { panel } = await openPanel(operator, { overrides: [holding('hosts.operate')] });
    expect(await panel.findByRole('button', { name: 'Look at the disks' })).toBeEnabled();
    expect(panel.queryByRole('button', { name: RESCUE })).not.toBeInTheDocument();
  });

  it('waits while an operation runs, and is not for an archived host', async () => {
    const state = lookedState();
    hostOf(state).lastOperation = {
      ...ONE_STEP, id: 'a', action: 'refresh', state: 'Running', message: '', requestedBy: 'admin',
      requestedAt: '2026-12-12T10:01:00Z', startedAt: '2026-12-12T10:01:01Z', finishedAt: null,
    };
    const running = await openPanel(state);
    expect(running.panel.getByRole('button', { name: 'Look again' })).toBeDisabled();
    running.unmount();

    const archived = createMockState();
    const h = archived.hosts.find((x) => x.phase === 'Archived')!;
    h.disks = { ...(looked('data').summary satisfies DisksSummary), reason: 'x' };
    archived.disks[`default/${h.name}`] = looked('data').answer;
    renderApp({ path: `/hosts/default/${h.name}`, state: archived });
    const panel = within(await screen.findByTestId('disks-panel'));
    await panel.findAllByTestId('disk-row');
    expect(panel.getAllByRole('button').map((b) => b.textContent)).toEqual(['Show everything that was found']);
  });
});

describe('the hosts list', () => {
  const rows = () =>
    screen.getAllByTestId('host-row').map((r) => r.querySelector<HTMLElement>('[data-host-name]')?.dataset.hostName ?? '');

  it('says below the disks what is on them, and filters by it', async () => {
    const state = lookedState();
    state.hosts.find((h) => h.name === 'cloud-main-41000001')!.disks = looked('old-system').summary;
    const { user, router } = renderApp({ state });
    await waitFor(() => expect(rows()).toHaveLength(5));
    expect(screen.getAllByTestId('disks-sentence').map((s) => [s.tagName, s.textContent])).toEqual([
      ['BDI', 'Debian 12 only, 3.1 GB used'],
      ['BDI', 'Debian 13, and a volume group "data" with 5 volumes, at least 772 GB used'],
    ]);
    const filter = screen.getByRole('combobox', { name: 'Disks' });
    await user.selectOptions(filter, 'has data');
    await waitFor(() => expect(rows()).toEqual([ROBOT]));
    expect(router.state.location.search).toBe('?disks=has-data');
    expect(state.requests.some((r) => r.path === '/api/v1/hosts?disks=has-data')).toBe(true);
    await user.selectOptions(filter, 'not looked at');
    await waitFor(() => expect(rows()).toHaveLength(3));
    await user.click(screen.getByRole('button', { name: 'Remove filter Disks not looked at' }));
    await waitFor(() => expect(rows()).toHaveLength(5));
  });
});
