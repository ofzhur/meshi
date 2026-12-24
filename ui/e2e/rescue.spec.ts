// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { expect, test, type APIRequestContext } from '@playwright/test';
import { ADMIN_TOKEN, SPARE, VIEWER_TOKEN } from './env';
import { filterHosts, signIn } from './helpers';

// The server restarts twice, and meshi looks for it every few seconds.
const RESCUE_TIMEOUT = 150_000;

const headers = { Authorization: `Bearer ${ADMIN_TOKEN}` };
const HOST_API = `/api/v1/hosts/${SPARE.namespace}/${SPARE.name}`;
const HOST_PAGE = `/hosts/${SPARE.namespace}/${SPARE.name}`;

/** What this test reads of the host in the API. */
interface HostAnswer {
  phase: string;
  rescue: { state: string; message: string; by: string } | null;
  disks: { word: string; from: string } | null;
  lastOperation: { id: string; action: string; state: string; requestedBy: string } | null;
}

async function read(request: APIRequestContext): Promise<HostAnswer> {
  const r = await request.get(HOST_API, { headers });
  expect(r.ok()).toBe(true);
  return (await r.json()) as HostAnswer;
}

/** Waits until no operation runs, and says how the last one went. */
async function ended(request: APIRequestContext) {
  await expect
    .poll(async () => (await read(request)).lastOperation?.state ?? 'none', { timeout: RESCUE_TIMEOUT })
    .toMatch(/^(none|Succeeded|Failed|Cancelled)$/);
  const { lastOperation } = await read(request);
  return lastOperation && `${lastOperation.action} ${lastOperation.state}`;
}

test('a server is left in the rescue system, is looked at there, and starts from its disks again', async ({ page, browser, request }) => {
  test.setTimeout(8 * 60_000);
  // A try that failed may have left it there.
  await ended(request);
  if (['Ready', 'NoAnswer'].includes((await read(request)).rescue?.state ?? '')) {
    expect((await request.post(`${HOST_API}/actions`, { headers, data: { action: 'reset' } })).status()).toBe(202);
    await expect.poll(async () => (await read(request)).rescue?.state, { timeout: RESCUE_TIMEOUT }).toBe('NotThere');
  }
  const asked: object[] = [];
  page.on('request', (r) => {
    if (r.method() === 'POST' && r.url().endsWith('/actions')) asked.push(r.postDataJSON() as object);
  });
  await signIn(page, ADMIN_TOKEN, HOST_PAGE);
  await expect(page.getByRole('heading', { level: 1, name: SPARE.title })).toBeVisible();

  // The dialog says what each choice means, and starts from the disks again unless somebody chooses.
  await page.getByRole('button', { name: 'More actions' }).click();
  await page.getByRole('menuitem', { name: 'Acquire through rescue…' }).click();
  const acquire = page.getByRole('dialog', { name: `Acquire ${SPARE.title} through the rescue system?` });
  await expect(acquire.getByRole('radio', { name: 'Start it from its disks again' })).toBeChecked();
  await expect(acquire.getByTestId('rescue-steps')).toContainText('and resets it back to its disks');
  await acquire.getByText('Leave it in the rescue system, ready for an install').click();
  await expect(acquire.getByTestId('rescue-steps')).toContainText('and leaves it there');
  await acquire.getByRole('textbox').fill(SPARE.name);
  await acquire.getByRole('button', { name: 'Acquire through rescue' }).click();
  await expect(acquire).toHaveCount(0);

  const panel = page.getByTestId('rescue-panel');
  await expect(panel.getByTestId('rescue-state')).toHaveText('ready', { timeout: RESCUE_TIMEOUT });
  await expect(panel.getByTestId('rescue-said')).toContainText(/^Ready for an install since .*, asked for by token:admin\.$/);
  await expect(panel.getByTestId('rescue-checked')).toContainText('meshi checks every 10 minutes.');
  await expect(panel.getByRole('button')).toHaveText(['Install OS…', 'Check again', 'Start from its disks…']);
  await expect(page.getByTestId('history-entry').filter({ hasText: 'In the rescue system, asked by token:admin' }).first()).toBeVisible();
  expect(await ended(request)).toBe('acquire-rescue Succeeded');
  // It was looked at on the way, and the host is what it was before.
  expect(await read(request)).toMatchObject({ phase: 'Available', disks: { word: 'old-system', from: 'rescue' }, rescue: { state: 'Ready', by: 'token:admin' } });

  // The table says it too, and leads to the next step: nobody decided about its old system yet.
  await page.goto('/');
  await filterHosts(page, 'Account', 'rescue-demo');
  const words = page.getByTestId('phase-words');
  await expect(words).toHaveText('in the rescue system: decide about its disks');
  await words.click();
  await expect(page.getByTestId('disks-decision')).toBeInViewport();

  // A viewer sees how it stands, and changes nothing.
  const viewer = await browser.newPage();
  try {
    await signIn(viewer, VIEWER_TOKEN, HOST_PAGE);
    await expect(viewer.getByTestId('rescue-state')).toHaveText('ready');
    await expect(viewer.getByTestId('rescue-panel').getByRole('button')).toHaveCount(0);
  } finally {
    await viewer.close();
  }

  await panel.getByRole('button', { name: 'Check again' }).click();
  await expect(page.getByText('Check requested')).toBeVisible();
  await expect.poll(() => ended(request), { timeout: RESCUE_TIMEOUT }).toBe('inspect Succeeded');
  await expect(panel.getByRole('button', { name: 'Check again' })).toBeEnabled();
  await expect(panel.getByTestId('rescue-state')).toHaveText('ready');

  // A reboot would take it out: the dialog says so.
  await page.getByRole('group', { name: 'Host actions' }).getByRole('button', { name: 'Reboot' }).click();
  const reboot = page.getByRole('dialog', { name: `Reboot ${SPARE.title}?` });
  await expect(reboot.getByTestId('leaves-rescue')).toContainText('The server waits in the rescue system, and leaves it');
  await reboot.getByRole('button', { name: 'Cancel' }).click();

  await panel.getByRole('button', { name: 'Start from its disks…' }).click();
  const disks = page.getByRole('dialog', { name: `Start ${SPARE.title} from its disks?` });
  await expect(disks).toContainText('The old system starts again. The server is not ready for an install then.');
  await disks.getByRole('textbox').fill(SPARE.name);
  await disks.getByRole('button', { name: 'Start from its disks' }).click();
  await expect(panel.getByTestId('rescue-state')).toHaveText('not there', { timeout: RESCUE_TIMEOUT });
  await expect(panel.getByTestId('rescue-said')).toContainText('it starts from its disks', { timeout: RESCUE_TIMEOUT });
  await expect(panel.getByRole('button')).toHaveText(['Check again']);
  await expect(words).toHaveText('decide about its disks');
  await expect(page.getByTestId('history-entry').filter({ hasText: 'Left the rescue system, asked by token:admin' }).first()).toBeVisible();
  expect(await ended(request)).toBe('reset Succeeded');
  expect(asked).toEqual([
    { action: 'acquire-rescue', confirm: SPARE.name, params: { then: 'wait' } },
    { action: 'inspect' },
    { action: 'reset' },
  ]);
});

test('an install starts in the rescue system where the server waits', async ({ page, request }) => {
  test.setTimeout(8 * 60_000);
  const act = async (data: object) => {
    expect((await request.post(`${HOST_API}/actions`, { headers, data })).status()).toBe(202);
    return ended(request);
  };
  await ended(request);
  // A try that failed may have installed it, or have left it held.
  if ((await read(request)).phase === 'Held') expect(await act({ action: 'release' })).toBe('release Succeeded');
  expect(await act({ action: 'acquire-rescue', confirm: SPARE.name, params: { then: 'wait' } })).toBe('acquire-rescue Succeeded');
  await signIn(page, ADMIN_TOKEN, HOST_PAGE);
  const panel = page.getByTestId('rescue-panel');
  await expect(panel.getByTestId('rescue-state')).toHaveText('ready');
  await expect(panel).toContainText('An install starts from there, without a restart before it.');

  await panel.getByRole('button', { name: 'Install OS…' }).click();
  const dialog = page.getByRole('dialog', { name: `Install an operating system on ${SPARE.title}` });
  await expect(dialog.getByRole('radio', { name: /Erase everything and start over/ })).toBeChecked();
  await dialog.getByRole('button', { name: 'Next' }).click();
  await dialog.getByRole('radio', { name: 'ubuntu-24.04' }).check();
  await dialog.getByRole('button', { name: 'Next' }).click();

  const last = page.getByRole('dialog', { name: `Install Ubuntu 24.04 on ${SPARE.title}` });
  const steps = last.getByTestId('install-steps');
  await expect(steps).toContainText('meshi looks at the disks again, in the rescue system where the server waits.');
  await expect(steps).toContainText('the server is not restarted before ump\'s rescue system runs.');
  await expect(last.getByTestId('install-from-there')).toContainText('If nothing answers there for 2 minutes');
  await last.getByLabel(`Type ${SPARE.name} to confirm`).fill(SPARE.name);
  await last.getByRole('button', { name: 'Erase 1 disk and install' }).click();
  await expect(last).toBeHidden();

  await expect.poll(() => ended(request), { timeout: RESCUE_TIMEOUT }).toBe('install Succeeded');
  await expect(panel.getByTestId('rescue-state')).toHaveText('not there');
  await expect(panel.getByTestId('rescue-said')).toContainText('token:admin installed ubuntu-24.04 on it');
  expect(await read(request)).toMatchObject({ phase: 'Held', rescue: { state: 'NotThere', by: 'token:admin' } });
});
