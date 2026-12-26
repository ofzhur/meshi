// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Many servers made ready for an install at once: the servers of rescue-demo,
// of which one really restarts, and is moved back by meshi itself once it does so
// while it waits, and forty that no dev server has, which the test plays at the
// API's place.

import { expect, test, type APIRequestContext, type Page } from '@playwright/test';
import type { Account, Host, HostDisks, Operation } from '../src/api/types';
import { ADMIN_TOKEN, RESCUE_ACCOUNT, rescueISP, ROBOT_LOGIN, ROBOT_PASSWORD, SPARE, STUBBORN } from './env';
import { PHONE, signIn } from './helpers';
import { ACCOUNT_API, apiOf, ended, fromItsDisks, headers, nobodyAnswered, pageOf, read, RESCUE_TIMEOUT } from './rescue';

/** The changes that the page asks for: the method and the path. */
function changes(page: Page): { what: string; body: Record<string, unknown> }[] {
  const asked: { what: string; body: Record<string, unknown> }[] = [];
  page.on('request', (r) => {
    const { pathname } = new URL(r.url());
    if (!pathname.startsWith('/api/v1/hosts/') || !['PUT', 'POST', 'DELETE'].includes(r.method()) || pathname.endsWith('/disks/plan')) return;
    asked.push({ what: `${r.method()} ${pathname.replace('/api/v1/hosts/', '')}`, body: (r.postDataJSON() ?? {}) as Record<string, unknown> });
  });
  return asked;
}

async function act(request: APIRequestContext, host: typeof SPARE, data: object) {
  const asked = await request.post(`${apiOf(host)}/actions`, { headers, data });
  expect(asked.status()).toBe(202);
  return ended(request, host, ((await asked.json()) as { operation: { id: string } }).operation.id);
}

/** As before these tests: nobody holds the hosts, their servers run their own systems, and nobody answered for the account. */
async function asAtFirst(request: APIRequestContext) {
  for (const host of [SPARE, STUBBORN]) {
    if ((await read(request, host)).phase === 'Held') expect(await act(request, host, { action: 'release' })).toBe('release Succeeded');
    await fromItsDisks(request, host);
  }
  await nobodyAnswered(request);
}

/** Has the account's servers wait in the rescue system. */
async function haveThemWait(request: APIRequestContext) {
  expect((await request.patch(ACCOUNT_API, { headers, data: { acquisition: { enabled: true, rescue: { required: true } } } })).ok()).toBe(true);
}

const OLD_SYSTEM = 'An old system may be erased. Ask me about anything else';

// The loop lists the hosts once a minute.
const LOOP_TIMEOUT = 90_000;

// Two moves of the seven that meshi allows itself in an hour on this account's
// Robot: the second test goes on with the server that the first one left waiting. A
// try that failed costs two more at most. rescue.spec.ts takes three.
test.describe('servers that really restart', () => {
  test.afterAll(async ({ request }) => {
    test.setTimeout(8 * 60_000);
    await asAtFirst(request);
  });

  test('hosts that became Pending are selected for one dialog, which moves those that it applies to', async ({ page, request }) => {
    test.setTimeout(8 * 60_000);
    await asAtFirst(request);
    const asked = changes(page);
    // Somebody turned the setting on.
    await haveThemWait(request);
    for (const host of [SPARE, STUBBORN]) await expect.poll(async () => (await read(request, host)).phase, { timeout: RESCUE_TIMEOUT }).toBe('Pending');
    await signIn(page);
    const notice = page.getByTestId('not-ready');
    await expect(notice).toContainText(`2 hosts of ${RESCUE_ACCOUNT} are Pending: their servers do not wait in the rescue system.`);
    // (other accounts have such hosts too)
    await notice.getByRole('link', { name: `the hosts of ${RESCUE_ACCOUNT}` }).click();
    const both = page.getByRole('dialog', { name: 'Make 2 servers ready for an install?' });
    await expect(both.getByTestId('make-ready-server')).toHaveCount(2);
    await expect(both.getByTestId('make-ready-queue')).toContainText(/At most \d+ moves? an hour: /);
    await expect(page).toHaveURL((u) => u.searchParams.get('account') === RESCUE_ACCOUNT && !u.searchParams.has('dialog'));
    await both.getByRole('button', { name: 'Cancel' }).click();
    await expect(both).toHaveCount(0);
    expect(asked).toEqual([]);

    // One is left alone: the dialog says why it stays as it is, and does not count it.
    expect(await act(request, STUBBORN, { action: 'hold', params: { note: 'does not shut down' } })).toBe('hold Succeeded');
    await page.goto(`/?account=${RESCUE_ACCOUNT}`);
    await expect(page.getByTestId('host-row')).toHaveCount(2);
    await page.getByRole('checkbox', { name: 'Select all hosts on this page' }).check();
    await page.getByRole('toolbar', { name: 'Bulk actions' }).getByRole('button', { name: 'Make ready for an install…' }).click();
    const one = page.getByRole('dialog', { name: 'Make 1 server ready for an install?' });
    await expect(one.getByTestId('make-ready-server')).toContainText(SPARE.title);
    await expect(one.getByTestId('make-ready-others')).toContainText(new RegExp(`left ${STUBBORN.title} alone on .+ Release it first\\.`));
    await one.getByRole('radio', { name: OLD_SYSTEM }).check();
    // What is typed before that counts for nothing.
    await expect(one.getByText('Reading what is known of them…')).toHaveCount(0);
    await one.getByRole('textbox', { name: 'Type the number of servers 1 to confirm' }).fill('1');
    await one.getByRole('button', { name: 'Make ready', exact: true }).click();

    // It says how that goes while it is open, and the decision holds once the server was looked at.
    const list = page.getByRole('dialog', { name: 'What was asked for' });
    await expect(list.getByTestId('moves-asked')).toHaveText('1 of 1 server asked for.');
    await expect(list.getByTestId('moves-server')).toContainText('On its way, step', { timeout: RESCUE_TIMEOUT });
    await expect(list.getByTestId('moves-server')).toContainText('It went through: ', { timeout: RESCUE_TIMEOUT });
    await list.getByRole('button', { name: 'Close' }).last().click();
    const row = page.getByTestId('host-row').filter({ hasText: SPARE.title });
    await expect(row.getByTestId('phase-badge')).toHaveText('Available', { timeout: RESCUE_TIMEOUT });
    await expect(row.getByTestId('phase-words')).toHaveText('ready in the rescue system, not free for others');
    expect(asked.map((a) => a.what)).toEqual([`PUT ${SPARE.namespace}/${SPARE.name}/disks/decision`, `POST ${SPARE.namespace}/${SPARE.name}/actions`]);
    expect(asked[0]?.body).toMatchObject({ way: 'erase', free: false, confirm: SPARE.name });
    expect(asked[1]?.body).toMatchObject({ action: 'acquire-rescue', confirm: SPARE.name, params: { then: 'wait' } });
  });

  test('a server that restarts while it waits is moved back without anybody asking for it', async ({ page, request }) => {
    test.setTimeout(8 * 60_000);
    const asked: object[] = [];
    page.on('request', (r) => {
      if (r.method() === 'POST' && r.url().endsWith('/actions')) asked.push(r.postDataJSON() as object);
    });
    await haveThemWait(request);
    await ended(request);
    if ((await read(request)).rescue?.state !== 'Ready') {
      expect(await act(request, SPARE, { action: 'acquire-rescue', confirm: SPARE.name, params: { then: 'wait' } })).toBe('acquire-rescue Succeeded');
    }
    await signIn(page, ADMIN_TOKEN, pageOf(SPARE));
    const panel = page.getByTestId('rescue-panel');
    await expect(panel.getByTestId('rescue-state')).toHaveText('ready');
    await expect(panel).toContainText('After a restart it starts from its disks. Where nobody asked meshi for that restart, meshi moves it back, at most 3 times a day.');

    // Somebody resets it at the ISP. meshi finds that by itself within 10 minutes; Check again is sooner,
    // once the server answers again.
    const reset = await request.post(`${rescueISP()}/reset/2345721`, {
      headers: { Authorization: `Basic ${Buffer.from(`${ROBOT_LOGIN}:${ROBOT_PASSWORD}`).toString('base64')}` },
      form: { type: 'hw' },
    });
    expect(reset.ok()).toBe(true);
    const said = panel.getByTestId('rescue-said');
    await expect(async () => {
      await panel.getByRole('button', { name: 'Check again' }).click({ timeout: 5_000 });
      await expect(said).toContainText(/its (own|old) system r[ua]n/, { timeout: 10_000 });
    }).toPass({ timeout: LOOP_TIMEOUT });

    // It ran its old system again, and nobody had to ask for the way back.
    await expect(said).toContainText(/^It restarted around .*, and its old system ran again\. meshi moves it back now \(1 of 3 today\)\.$/, {
      timeout: LOOP_TIMEOUT,
    });
    await expect(page.getByTestId('phase-words')).toHaveText('restarted, moving back to the rescue system');
    await expect(page.getByTestId('last-operation')).toContainText('requested by meshi, as the server restarted while it waited');
    await expect(panel.getByTestId('rescue-state')).toHaveText('ready', { timeout: RESCUE_TIMEOUT });
    await expect(said).toContainText(/^Ready for an install since .*, asked for by meshi\.$/);
    await expect(panel.getByTestId('rescue-clean')).toContainText('shut down cleanly');
    await expect(page.getByTestId('history-entry').filter({ hasText: 'In the rescue system, asked by meshi' }).first()).toBeVisible();

    const { rescue, lastOperation } = await read(request);
    expect(rescue).toMatchObject({ state: 'Ready', by: 'meshi', clean: true });
    expect(rescue?.returns).toHaveLength(1);
    expect(lastOperation).toMatchObject({ action: 'acquire-rescue', state: 'Succeeded', requestedBy: 'meshi', reason: 'restarted' });
    expect(new Set(asked.map((data) => JSON.stringify(data)))).toEqual(new Set(['{"action":"inspect"}']));
  });
});

const FORTY = 40;
/** The server whose decision the API refuses. */
const REFUSED = 'web-04';
/** The one whose data is to be kept. */
const KEPT = 13;

/** An operation of a host that waits for its turn. */
const queued = (h: Host, action: Operation['action']): Operation => ({
  id: `op-${h.serverID}`, action, state: 'Pending', message: '', requestedBy: 'token:admin', requestedAt: '2026-12-20T12:00:00Z', startedAt: null,
  finishedAt: null, step: '', stepIndex: 0, stepCount: 0, progress: '', cleanup: false,
});

/**
 * Plays the API of an account with forty servers that can be moved and three
 * that cannot, all of them Pending: one of each five was never looked at, one looks empty, one has an
 * old system, one has data, and somebody decided about one. Of two the ISP does
 * not say whether they are on, one was there before meshi, one did not go off
 * at its last move, and the data of one is to be kept. Everything that this answers is what the dev
 * server says of rack-spare-01, with other names and disks.
 */
async function playFleet(page: Page, request: APIRequestContext) {
  const list = (await (await request.get('/api/v1/hosts', { headers })).json()) as { items: Host[] };
  const { items: accounts } = (await (await request.get('/api/v1/accounts', { headers })).json()) as { items: Account[] };
  const model = list.items.find((h) => h.name === SPARE.name)!;
  const at = '2026-12-20T09:48:00Z';
  const DECIDED: Record<string, { state: string; way: string }> = { Freed: { state: 'Free', way: 'erase' }, KeepsData: { state: 'Decided', way: 'keep' } };
  const disks = (word: string, sentence: string, free: { status: string; reason: string; message: string }): Host['disks'] =>
    ({
      word, sentence, count: 2, size: 1.024e12, at, from: 'running', shape: '', reason: '', decision: DECIDED[free.reason]?.state ?? 'None', way: DECIDED[free.reason]?.way ?? '',
      by: free.reason in DECIDED ? 'user:anna' : '', decidedAt: free.reason in DECIDED ? at : null, gate: false, free, waits: free.status === 'False',
    }) as Host['disks'];
  const keeps = disks('has-data', 'Debian 13, 12 GB used', { status: 'False', reason: 'KeepsData', message: 'its data is to be kept: it can be installed, not claimed' });
  const undecided = { status: 'False', reason: 'Undecided', message: 'there is something on its disks: decide what happens to it' };
  const found = [
    null,
    disks('blank', 'the disks look empty', { status: 'True', reason: 'Blank', message: 'its disks look empty' }),
    disks('old-system', 'Ubuntu 22.04, 41 GB used', undecided),
    disks('has-data', 'Debian 13, and a volume group "data" with 5 volumes, at least 772 GB used', undecided),
    disks('has-data', 'Debian 12, and a volume group "shop" with 2 volumes, 96 GB used', { status: 'True', reason: 'Freed', message: 'anna said that its disks may be erased' }),
  ];
  const fleet = Array.from({ length: FORTY + 3 }, (_, i): Host => {
    const no = String(i + 1).padStart(2, '0');
    const h: Host = {
      ...model, name: `${RESCUE_ACCOUNT}-24000${no}`, serverID: `24000${no}`, serverName: `web-${no}`, ipv4: `198.51.100.${i + 1}`, phase: 'Pending', hold: null,
      disks: i === KEPT ? keeps : (found[i % found.length] ?? null), power: i === 7 || i === 20 ? 'unknown' : i % 9 === 8 ? 'off' : 'on', lastOperation: null,
      rescue: { state: 'NotThere', message: 'its account wants it there', runs: '', since: null, readyAt: null, by: '', clean: null },
      conditions: [{ type: 'InRescue', status: 'False', reason: 'NotThere', message: 'its account wants it there', lastTransitionTime: at }],
      ...(i === 2 ? { moveFailed: 'the server was asked to shut down, and still ran 15 minutes later; the server did not go off, and runs on' } : {}),
      ...(i === 5 ? { acquisition: { state: 'waiting' as const, message: 'nobody has looked at it', arrival: 'Before' as const }, hardware: null } : {}),
    };
    if (i === FORTY) return { ...h, ipv4: '' };
    // Only a reset would move this one, and what is to be kept is not reset from here.
    if (i === FORTY + 1) return { ...h, disks: keeps, power: 'unknown' };
    if (i === FORTY + 2) return { ...h, lastOperation: { ...queued(h, 'refresh'), state: 'Running', startedAt: at } };
    return h;
  });
  const account = accounts.find((a) => a.name === RESCUE_ACCOUNT)!;
  Object.assign(account, { hosts: fleet.length });
  Object.assign(account.acquisition!.rescue!, { required: true, answered: true, counts: { Ready: 0, Moving: 0, NoAnswer: 0, NotThere: FORTY + 3 }, movesAnHour: 3, syncRequestsAnHour: 88 });

  const of = (url: string) => fleet.find((h) => url.includes(`/${h.name}/`));
  let before = 0;
  await page.route('**/api/v1/events', (route) => route.abort());
  await page.route(/\/api\/v1\/accounts(\?|$)/, (route) => route.fulfill({ json: { items: [account] } }));
  await page.route(/\/api\/v1\/hosts(\?|$)/, (route) => {
    const q = new URL(route.request().url()).searchParams;
    const items = fleet.filter((h) => (!q.has('phase') || h.phase === q.get('phase')) && (!q.has('rescue') || q.get('rescue')!.split(',').includes(h.rescue!.state)));
    return route.fulfill({ json: { items, total: items.length } });
  });
  await page.route('**/api/v1/hosts/*/*/disks', (route) => {
    const { name, disks: d } = of(`${route.request().url()}/`)!;
    const reason = d?.free?.reason ?? '';
    // What the page reads of a look and a decision.
    const survey = d && { word: d.word, sentence: d.sentence, at, from: d.from, hash: name };
    const decision = reason in DECIDED ? { way: DECIDED[reason]?.way, by: 'user:anna', at, problem: '' } : null;
    const answer = { host: name, resourceVersion: '1', reason: '', lastCheck: null, written: null, afterwards: null, survey, decision, condition: d?.free ?? null, nothingToLose: reason === 'Freed' };
    return route.fulfill({ json: answer satisfies Record<keyof HostDisks, unknown> });
  });
  await page.route('**/api/v1/hosts/*/*/disks/plan', (route) => {
    const h = of(route.request().url())!;
    const item = (name: string, text: string, holds: string, used: number) => ({
      key: name, kind: 'partition', role: 'data', system: false, name, disks: [], at: '', mounts: [], canErase: false, text, holds, closed: false, size: used, used,
      mounted: false, folders: [], count: 0,
    });
    const gone = h.disks?.word === 'has-data' ? [item('nvme0n1p3', 'Debian 13 on nvme0n1p3', 'ext4', 3.1e9), item('data/www', 'data/www: ext4 at /srv/www', 'ext4', 7.69e11)] : [item('sda1', 'Ubuntu 22.04 on sda1', 'ext4', 4.1e10)];
    return route.fulfill({
      json: {
        resourceVersion: '1', disks: [], gone, stays: [], problems: [], warnings: [], hash: h.serverID.padEnd(64, '0'), loses: true,
        lost: { count: gone.length, used: gone.reduce((n, i) => n + i.used, 0) }, kept: 0, expires: null, needsName: true, nothingToLose: true,
      },
    });
  });
  await page.route('**/api/v1/hosts/*/*/disks/decision', (route) =>
    of(route.request().url())!.serverName === REFUSED
      ? route.fulfill({ status: 409, json: { error: { code: 'conflict', message: 'the disks were looked at again meanwhile: read what is on them, and decide again' } } })
      : route.fulfill({ json: {} }),
  );
  await page.route('**/api/v1/hosts/*/*/actions', (route) => {
    const h = of(route.request().url())!;
    const operation = queued(h, 'acquire-rescue');
    h.lastOperation = operation;
    h.rescue = { ...h.rescue!, state: 'Moving', before: before++ };
    return route.fulfill({ status: 202, json: { operation, warnings: [] } });
  });
}

/** Fails where the dialog, or something in it, does not fit its place, or scrolls sideways. */
async function expectDialogFits(page: Page) {
  const wide = await page.getByRole('dialog').evaluate((dialog) => {
    const room = document.documentElement.clientWidth;
    const { left, right } = dialog.getBoundingClientRect();
    const out = left < 0 || right > room ? [`the dialog, from ${left} to ${right} in ${room}`] : [];
    for (const e of [dialog, ...Array.from(dialog.querySelectorAll<HTMLElement>('*'))]) {
      const box = e.getBoundingClientRect();
      const beside = box.width > 1 && (box.left < left - 1 || box.right > right + 1);
      const scrolls = e.scrollWidth > e.clientWidth + 1 && ['auto', 'scroll'].includes(getComputedStyle(e).overflowX);
      if (beside || scrolls) out.push(`${e.tagName} ${e.dataset.testid ?? e.className}`);
    }
    return out;
  });
  expect(wide).toEqual([]);
}

for (const [name, viewport] of Object.entries({ 'a wide window': { width: 1280, height: 720 }, 'a phone': PHONE })) {
  test(`forty servers can be read and asked for with the keyboard alone, in ${name}`, async ({ page, request }) => {
    await page.setViewportSize(viewport);
    await playFleet(page, request);
    const asked = changes(page);
    const picture = (what: string) => page.screenshot({ path: `test-results/make-ready-${what}-${viewport.width}.png` });
    const focused = page.locator('*:focus');
    await signIn(page);
    await page.getByTestId('not-ready').getByRole('link').focus();
    await page.keyboard.press('Enter');

    // It opens at its beginning, and scrolls with the keys.
    const dialog = page.getByRole('dialog');
    await expect(dialog).toHaveAccessibleName(`Make ${FORTY - 2} servers ready for an install?`);
    await expect(dialog.getByRole('heading', { name: '3 hosts stay as they are' })).toBeAttached();
    await expect(dialog.getByTestId('make-ready-server')).toHaveCount(FORTY);
    await expect(focused).toContainText('Whatever runs on these servers stops.');
    await expect(focused).toBeInViewport();
    await picture('begin');
    const first = dialog.getByTestId('make-ready-server').first();
    const top = async () => (await first.boundingBox())!.y;
    const before = await top();
    await page.keyboard.press('PageDown');
    await expect.poll(top).toBeLessThan(before - 200);
    await expectDialogFits(page);
    await picture('list');

    // Tab leads from one question to the next, and to the number at the end.
    await page.keyboard.press('Tab');
    await expect(focused).toHaveAccessibleName('Ask me after the look in the rescue system');
    await expect(dialog.getByText('Reading what is known of them…')).toHaveCount(0);
    await expect(dialog.getByTestId('make-ready-pending')).toHaveText(
      /^\d+ hosts stay Pending in the rescue system until somebody decides about the disks of each, on its own page\. So do \d+ that nobody has looked at, unless the disks are empty\.$/,
    );
    await expect(dialog.getByTestId('make-ready-note')).toHaveCount(4);
    const kept = dialog.getByTestId('make-ready-server').nth(KEPT);
    await expect(kept).toContainText('Its data is to be kept: an install can start there after the move, if the server shuts down for it');
    await expect(kept).toContainText('It is not reset, whatever is allowed for the others: after a reset no install that keeps its data could start there');
    await page.keyboard.press('ArrowDown');
    await expect(focused).toHaveAccessibleName('What the last look found may be erased');
    await expect(dialog.getByText(/^May be erased: /)).toHaveCount(15);
    await page.keyboard.press('Tab');
    await expect(focused).toHaveAccessibleName('Others may use these servers without asking again');
    await page.keyboard.press('Tab');
    await expect(focused).toHaveAccessibleName('Show what is on each');
    await page.keyboard.press('Enter');
    await expect(dialog.getByTestId('decision-gone').filter({ hasText: 'data/www: ext4 at /srv/www' }).first()).toBeVisible();
    await expectDialogFits(page);
    await picture('found');
    await page.keyboard.press('Enter');
    await expect(dialog.getByTestId('decision-gone')).toHaveCount(0);
    await page.keyboard.press('Tab');
    await expect(focused).toHaveAccessibleName(/^Reset those of \d+ that do not shut down within 5 minutes\./);
    await expect(focused).toBeInViewport();
    const mayReset = Number(/\d+/.exec((await dialog.getByText(/^Reset those of \d+ /).textContent())!)![0]);
    await page.keyboard.press('Space');
    await page.keyboard.press('Tab');
    // Of the other one everything on the disks may go now.
    await expect(focused).toHaveAccessibleName('Reset 1 server without a shutdown. What it has not written yet is lost.');
    await page.keyboard.press('Space');
    await expect(dialog).toHaveAccessibleName(`Make ${FORTY} servers ready for an install?`);
    await expect(dialog.getByTestId('make-ready-others').getByRole('listitem')).toHaveCount(3);
    // Its moves wait for hours, as the account syncs every half an hour.
    await expect(dialog.getByTestId('make-ready-queue')).toContainText('With a sync interval of 1h it would be 5 moves an hour.');
    await page.keyboard.press('Tab');
    await expect(focused).toHaveAccessibleName("Open the account's settings");
    await page.keyboard.press('Tab');
    await expect(focused).toHaveAccessibleName(`Type the number of servers ${FORTY} to confirm`);
    await picture('end');
    expect(asked).toEqual([]);
    await page.keyboard.type(String(FORTY));
    await page.keyboard.press('Enter');

    // What happened to each, and the way back to what is left.
    await expect(dialog.getByTestId('moves-asked')).toHaveText(`${FORTY - 1} of ${FORTY} servers asked for, 1 refused.`);
    await expect(focused).toHaveAttribute('data-testid', 'moves-asked');
    const refused = dialog.getByTestId('moves-server').filter({ hasText: REFUSED });
    await expect(refused).toContainText('It was refused: the disks were looked at again meanwhile: read what is on them, and decide again. Nothing was changed.');
    await expectDialogFits(page);
    await picture('asked');
    expect(asked.filter((a) => a.what.startsWith('PUT'))).toHaveLength(15);
    expect(asked.filter((a) => a.what.startsWith('POST'))).toHaveLength(FORTY - 1);
    for (const { what, body } of asked) expect(what).toContain(`/${String(body.confirm)}/`);
    // Both boxes are ticked, and neither is about the server whose data is to be kept: nothing is decided about it either.
    expect(asked.filter((a) => a.what.includes(`-24000${KEPT + 1}/`)).map((a) => a.body.params)).toEqual([{ then: 'wait' }]);
    expect(asked.filter((a) => (a.body.params as { hard?: string } | undefined)?.hard)).toHaveLength(mayReset + 1);
    await page.keyboard.press('Tab');
    await expect(focused).toHaveAccessibleName('What happened to each server');
    await page.keyboard.press('Tab');
    await expect(focused).toHaveAccessibleName(`Withdraw the ${FORTY - 1} that wait`);
    await page.keyboard.press('Tab');
    await expect(focused).toHaveAccessibleName('Ask again for the one that is left…');
    await page.keyboard.press('Enter');
    await expect(dialog).toHaveAccessibleName('Make 1 server ready for an install?');
    await page.keyboard.press('Escape');
    await expect(dialog).toHaveCount(0);
  });
}
