// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { screen, waitFor, within } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { describe, expect, it } from 'vitest';
import type { DiskPlanRequest, DiskSurvey, DiskThing, HostDetail } from '../../api/types';
import { looked } from '../../test/fixtures';
import { createMockState, mutations, VIEWER_TOKEN, type MockState } from '../../test/mockApi';
import { mockDecision, mockPlan, noteDisks } from '../../test/mockDisks';
import { renderApp } from '../../test/render';

const ROBOT = 'robot-main-2345678';
const KEY = `default/${ROBOT}`;
const KEEP = /^Keep the data, replace the system/;
const PLAN = `/api/v1/hosts/${KEY}/disks/plan`;
/** The volumes of the recorded server, by their keys in the look. */
const [ROOT, PG, VAULT] = ['t14', 't8', 't11'];

const hostOf = (state: MockState): HostDetail => state.hosts.find((h) => h.name === ROBOT) as HostDetail;

/** A state in which meshi looked at the robot host's disks, and nobody decided; change changes what the look found. */
function lookedState(server: Parameters<typeof looked>[0] = 'keep', change?: (survey: DiskSurvey) => void): MockState {
  const state = createMockState();
  const { summary, answer } = looked(server);
  if (change && answer.survey) change(answer.survey);
  hostOf(state).disks = summary;
  state.disks[KEY] = { ...answer, host: ROBOT, resourceVersion: '1' };
  noteDisks(hostOf(state), state.disks[KEY]);
  return state;
}

/** As if anna had decided on the API: the decision of a wish, stored. */
function decided(state: MockState, wish: DiskPlanRequest) {
  const kept = state.disks[KEY]!;
  kept.decision = { ...mockDecision(mockPlan(hostOf(state), kept, wish), wish, 'user:anna', false, ''), survey: kept.survey?.hash ?? '' };
  kept.resourceVersion = String(Number(kept.resourceVersion) + 1);
  noteDisks(hostOf(state), kept);
}

const thing = (survey: DiskSurvey, key: string): DiskThing => survey.things.find((t) => t.key === key)!;

/** A second old system on a volume of the group. */
function twoSystems(survey: DiskSurvey) {
  Object.assign(thing(survey, 't9'), { role: 'system', at: [], mounted: false });
  survey.systems.push({ name: 'Debian 11', id: 'debian', version: '11', hostName: 'ax41-01-old', root: 't9', running: false });
}

async function openPanel(state: MockState, opts: Parameters<typeof renderApp>[0] = {}) {
  const r = renderApp({ path: `/hosts/default/${ROBOT}`, state, ...opts });
  const element = await screen.findByTestId('disks-decision');
  return { ...r, panel: within(element), element };
}

const plans = (state: MockState) => state.requests.filter((r) => r.method === 'POST' && r.path === PLAN).map((r) => r.body as DiskPlanRequest);
const lines = (list: HTMLElement) => [...list.children].map((li) => li.textContent);

describe('keep the data, replace the system', () => {
  it('is the first choice, and chosen where there is data that can stay: one click saves', async () => {
    const { panel, user, state } = await openPanel(lookedState());
    const gone = await panel.findByTestId('decision-gone');
    const radios = panel.getAllByRole('radio');
    expect(radios[0]).toBe(panel.getByRole('radio', { name: KEEP }));
    expect(radios[0]).toBeChecked();
    expect(radios[0]!.closest('label')).toHaveTextContent('The old root is formatted. Partitions, “data” and its volumes stay and are mounted where they were.');

    expect(lines(gone)).toEqual(['md0 a boot partition at /boot', 'Debian 13 on md1, 12 GB used, with data in /srv! /srv 96.5 MB, lost with it']);
    const stays = lines(panel.getByTestId('decision-stays'));
    // not the partitions that carry the arrays and the group, nor the place of the boot loader
    expect(stays).toHaveLength(5);
    expect(stays[0]).toBe('data/pg xfs at /var/lib/postgresql, 280 GB used Erasein use');
    expect(stays[2]).toMatch(/^data\/media ext4, 9\.61 GB usedwritten /);
    expect(stays[3]).toBe('data/vault encrypted, locked: cannot tell what is in it (1)at /srv/vault once somebody opens it');
    expect(panel.getByTestId('decision-new')).toHaveTextContent("the system you choose when installing, in the old root's place");
    expect(panel.getByTestId('keep-note')).toHaveTextContent(/^\(1\) data\/vault is encrypted, .* is mounted at \/srv\/vault once somebody opens it$/);
    expect(panel.getByTestId('decision-warning')).toHaveTextContent('Keeping data is no backup');

    // a server whose data is kept is not for others
    expect(panel.queryByRole('checkbox', { name: /Others may use this server/ })).not.toBeInTheDocument();
    const save = panel.getByRole('button', { name: 'Save the decision' });
    expect(save).toBeEnabled();
    await user.click(save);
    expect(await panel.findByTestId('decision-line')).toHaveTextContent(/^Decided: keep the data, replace the system\. token:admin, .* Until /);
    expect(panel.getByTestId('decision-keeps')).toHaveTextContent('It can be installed, and no cluster claims it: its data is to be kept.');
    expect(state.disks[KEY]?.decision).toMatchObject({ way: 'keep', free: false, kept: 5, keepRoot: false });
    // one plan: that it is possible, and what it does, are one answer
    expect(plans(state).slice(0, 1)).toEqual([{ way: 'keep', allow: 'listed', keep: { root: '', keepRoot: false, format: [] } }]);
    expect(mutations(state).map((r) => [r.method, (r.body as { free: boolean }).free])).toEqual([['PUT', false]]);
  });

  it('shows what was saved, with where it stays, and takes it back', async () => {
    const state = lookedState();
    decided(state, { way: 'keep', keep: { root: '', keepRoot: false, format: [PG] } });
    const { panel, user } = await openPanel(state);
    expect(await panel.findByTestId('decision-gone')).toHaveTextContent('data/pg');
    expect(panel.queryByRole('button', { name: /^(Erase|Keep it)/ })).not.toBeInTheDocument();
    expect(panel.getByTestId('decision-stays')).toHaveTextContent('at /srv/vault once somebody opens it');
    expect(hostOf(state).disks?.free?.reason).toBe('KeepsData');
    await user.click(panel.getByRole('button', { name: 'Take back' }));
    await waitFor(() => expect(panel.getByRole('radio', { name: KEEP })).toBeChecked());
    expect(state.disks[KEY]?.decision).toBeNull();
  });

  it('switches a volume to Erase and back, and the plan is made again', async () => {
    const { panel, user, state } = await openPanel(lookedState());
    await user.click(await panel.findByRole('button', { name: 'Erase: data/pg' }));
    await waitFor(() => expect(within(panel.getByTestId('decision-gone')).getByText('data/pg')).toBeInTheDocument());
    expect(within(panel.getByTestId('decision-stays')).queryByText('data/pg')).not.toBeInTheDocument();
    expect(plans(state).at(-1)?.keep?.format).toEqual([PG]);
    const help = () => panel.getByRole('radio', { name: KEEP }).closest('label');
    expect(help()).toHaveTextContent('The old root is formatted. What you chose to erase is formatted. Everything else stays and is mounted where it was.');
    expect(help()).not.toHaveTextContent('“data”');
    // what the old system does not mount, and what nobody can look into, cannot be erased here
    expect(panel.queryByRole('button', { name: 'Erase: data/media' })).not.toBeInTheDocument();
    expect(panel.queryByRole('button', { name: 'Erase: data/vault' })).not.toBeInTheDocument();
    await waitFor(() => expect(panel.getByRole('button', { name: 'Save the decision' })).toBeEnabled());
    await user.click(panel.getByRole('button', { name: 'Keep it: data/pg' }));
    await waitFor(() => expect(within(panel.getByTestId('decision-stays')).getByText('data/pg')).toBeInTheDocument());
    expect(help()).toHaveTextContent('Partitions, “data” and its volumes stay and are mounted where they were.');

    await user.click(panel.getByRole('button', { name: 'Erase: data/backup' }));
    const save = panel.getByRole('button', { name: 'Save the decision' });
    await waitFor(() => expect(within(panel.getByTestId('decision-gone')).getByText('data/backup')).toBeInTheDocument());
    await waitFor(() => expect(save).toBeEnabled());
    await user.click(save);
    expect(await panel.findByTestId('decision-line')).toBeInTheDocument();
    expect(state.disks[KEY]?.decision?.gone.map((i) => i.name)).toEqual(['data/backup', 'md0', 'md1']);
  });

  it('names no group of which the plan lists a volume as gone', async () => {
    const { panel } = await openPanel(lookedState(), {
      overrides: [
        http.post(`*${PLAN}`, async ({ request }) => {
          const wish = (await request.clone().json()) as DiskPlanRequest;
          const state = lookedState();
          const plan = mockPlan(hostOf(state), state.disks[KEY], wish);
          const pg = plan.stays.find((i) => i.key === PG)!;
          return HttpResponse.json({ ...plan, gone: [...plan.gone, pg], stays: plan.stays.filter((i) => i !== pg) });
        }),
      ],
    });
    await waitFor(() => expect(panel.getByRole('radio', { name: KEEP })).toBeChecked());
    expect(panel.getByRole('radio', { name: KEEP }).closest('label')).toHaveTextContent('The old root is formatted. The other partitions stay and are mounted where they were.');
  });

  it("keeps the old system's files too, with the room there is", async () => {
    const { panel, user, state } = await openPanel(lookedState());
    const box = await panel.findByRole('checkbox', { name: /^Keep the old system's files too, in \/old-root-DATE/ });
    expect(box).toHaveAccessibleDescription('The new system has to fit beside them, in the 499 GB that the old root has free.');
    await user.click(box);
    await waitFor(() => expect(within(panel.getByTestId('decision-stays')).getByText(/its files go to \/old-root-DATE$/)).toBeInTheDocument());
    expect(lines(panel.getByTestId('decision-gone'))).toEqual(['md0 a boot partition at /boot']);
    expect(panel.getByTestId('decision-new')).toHaveTextContent('the system you choose when installing, beside the old one, whose files go to a folder of it');
    expect(box).toHaveAccessibleDescription(/needs its own size and 1\.1 GB of its room; 499 GB are free$/);
    const save = panel.getByRole('button', { name: 'Save the decision' });
    await waitFor(() => expect(save).toBeEnabled());
    await user.click(save);
    // nothing with data is lost: it does not run out
    expect(await panel.findByTestId('decision-line')).toHaveTextContent(/\d\d:\d\d\.$/);
    expect(state.disks[KEY]?.decision?.keepRoot).toBe(true);
  });

  it('finds a /var of its own beside the new one', async () => {
    const { panel } = await openPanel(lookedState('keep', (s) => Object.assign(thing(s, 't9'), { at: ['/var'] })));
    const stays = await panel.findByTestId('decision-stays');
    expect(within(stays).getAllByTestId('keep-mount').map((m) => m.textContent)).toEqual(['was at /var, found at /var.old', 'at /srv/vault once somebody opens it']);
  });

  it('shows with what goes what nobody can place, with its reason', async () => {
    const { panel } = await openPanel(
      lookedState('keep', (s) => {
        s.things.push({ ...thing(s, 't12'), key: 't99', name: 'data.img', kind: 'whole-disk', on: [], at: ['/srv/img'], id: null });
      }),
    );
    const gone = await panel.findByTestId('decision-gone');
    expect(gone).toHaveTextContent('data.img ext4 at /srv/img, 19.8 GB used; where it lies is not known: it is lost if that is replaced or formatted (1)');
    expect(panel.getAllByTestId('keep-note')[0]).toHaveTextContent('(1) Nobody can tell where data.img lies: it is lost if that is replaced or formatted');
  });

  it('asks which of two old systems is replaced', async () => {
    const { panel, user, state } = await openPanel(lookedState('keep', twoSystems));
    const keep = await panel.findByRole('radio', { name: /^Keep the data, replace the system.*The old root is formatted/ });
    // nobody chose yet: neither which way, nor which system
    expect(keep).toBeEnabled();
    expect(keep).not.toBeChecked();
    await user.click(keep);
    expect(panel.getByTestId('decision-problem')).toHaveTextContent('two old systems: pick the one to replace');
    expect(panel.getByRole('button', { name: 'Save the decision' })).toBeDisabled();
    const systems = within(panel.getByTestId('keep-systems'));
    expect(systems.getAllByRole('radio').map((r) => r.closest('label')?.textContent)).toEqual([
      'Debian 13 on md1, host name ax41-01, 12 GB used, the one that ran when it was looked at',
      'Debian 11 on data/backup, host name ax41-01-old, 450 GB used',
    ]);
    await user.click(systems.getByRole('radio', { name: /^Debian 13/ }));
    await waitFor(() => expect(within(panel.getByTestId('decision-gone')).getByText(/^Debian 13 on md1/)).toBeInTheDocument());
    expect(within(panel.getByTestId('decision-stays')).getByText(/^Debian 11 on data\/backup/)).toBeInTheDocument();
    await waitFor(() => expect(panel.getByRole('button', { name: 'Save the decision' })).toBeEnabled());
    expect(plans(state).at(-1)?.keep?.root).toBe(ROOT);
    // the other one can still be picked
    expect(systems.getByRole('radio', { name: /^Debian 11/ })).toBeEnabled();
  });

  it("is grey with ump's reason where it is not possible", async () => {
    for (const [server, reason] of [
      ['data', 'the server starts with UEFI, and no EFI system partition was found: the new system could not start without other partitions'],
      ['mixed', 'the survey could not read the old system (it looked from a system that lacks a program for that: sdi holds bcache, and this system cannot look into it)'],
    ] as const) {
      const { panel, unmount } = await openPanel(lookedState(server));
      const reasonText = await panel.findByText(reason);
      expect(reasonText.tagName).toBe('BDI');
      const keep = panel.getByRole('radio', { name: KEEP });
      expect(keep).toBeDisabled();
      expect(keep).not.toBeChecked();
      expect(keep.closest('label')).toHaveTextContent(`Not possible here: ${reason}`);
      unmount();
    }
  });

  it('is not chosen by itself for an old system alone', async () => {
    const { panel } = await openPanel(lookedState('old-system'));
    await waitFor(() => expect(panel.getByRole('radio', { name: KEEP })).toBeEnabled());
    expect(panel.getByRole('radio', { name: /Erase everything/ })).toBeChecked();
  });

  it('says why it could not be asked, and leaves the other choices', async () => {
    const { panel } = await openPanel(lookedState(), {
      overrides: [http.post(`*${PLAN}`, () => HttpResponse.json({ error: { code: 'conflict', message: 'the plan takes too long' } }, { status: 409 }))],
    });
    expect(await panel.findByText(/^Could not ask whether its data can be kept: the plan takes too long/)).toBeInTheDocument();
    expect(panel.getByRole('radio', { name: KEEP })).toBeDisabled();
    expect(panel.getByRole('radio', { name: 'Choose disk by disk' })).toBeEnabled();
  });

  it('leaves a volume as it is that cannot be formatted after all, with one click', async () => {
    const refused = 'data/pg is mounted at several places or lies on several disks: it cannot be formatted alone';
    const { panel, user, state } = await openPanel(lookedState(), {
      overrides: [
        http.post(`*${PLAN}`, async ({ request }) => {
          const wish = (await request.clone().json()) as DiskPlanRequest;
          if (!wish.keep?.format.length) return undefined;
          return HttpResponse.json({ ...mockPlan(hostOf(state), state.disks[KEY], wish), gone: [], stays: [], hash: '', problems: [{ field: 'keep.format[0]', key: PG, text: refused }] });
        }),
      ],
    });
    await user.click(await panel.findByRole('button', { name: 'Erase: data/pg' }));
    expect(await panel.findByText(refused)).toBeInTheDocument();
    expect(panel.getByRole('button', { name: 'Save the decision' })).toBeDisabled();
    await user.click(panel.getByRole('button', { name: 'Leave data/pg as it is' }));
    expect(await panel.findByRole('button', { name: 'Erase: data/pg' })).toBeInTheDocument();
    expect(panel.getByRole('button', { name: 'Save the decision' })).toBeEnabled();
  });

  it('lets a reader see what would stay, and switch nothing', async () => {
    const { panel } = await openPanel(lookedState(), { token: VIEWER_TOKEN });
    expect(await panel.findByTestId('decision-stays')).toHaveTextContent('data/pg');
    expect(panel.queryByRole('button')).not.toBeInTheDocument();
    expect(panel.getByRole('checkbox', { name: /^Keep the old system's files too/ })).toBeDisabled();
  });

  it('shows what the server named as text', async () => {
    const { panel, element } = await openPanel(
      lookedState('keep', (s) => {
        thing(s, PG).name = '<img src=x>';
        thing(s, VAULT).name = '<b>vault</b>';
        s.groups[2]!.name = '<i>data</i>';
      }),
    );
    expect((await panel.findByText('<img src=x>')).tagName).toBe('BDI');
    expect(panel.getByText('<i>data</i>').tagName).toBe('BDI');
    expect(element.querySelector('img, b, i')).toBeNull();
  });
});

describe('a server whose data is kept', () => {
  it('is Pending, and says why, also without the gate of an acquisition', async () => {
    const state = lookedState();
    decided(state, { way: 'keep' });
    hostOf(state).phase = 'Pending';
    renderApp({ state });
    await waitFor(() =>
      expect(screen.getByRole('link', { name: 'its data is to be kept' })).toHaveAttribute('title', 'its data is to be kept: it can be installed, not claimed'),
    );
  });

  it('is not released for others', async () => {
    const state = lookedState();
    decided(state, { way: 'keep' });
    hostOf(state).hold = { reason: 'Install', operationID: 'op-1', by: 'user:bob', at: new Date().toISOString(), note: '' };
    hostOf(state).phase = 'Held';
    const { user } = await openPanel(state);
    await user.click(screen.getByRole('button', { name: 'Release…' }));
    const dialog = within(await screen.findByRole('dialog'));
    const free = dialog.getByRole('radio', { name: /They may be erased, by others too/ });
    expect(free).toBeDisabled();
    expect(free.closest('label')).toHaveTextContent('Somebody decided to keep its data: take that decision back first.');
    expect(dialog.getByRole('button', { name: 'Release' })).toBeEnabled();
  });
});
