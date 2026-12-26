// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { expect, test, type APIRequestContext, type Page } from '@playwright/test';
import { ADMIN_TOKEN, RESCUE_ACCOUNT, SPARE, STUBBORN, VIEWER_TOKEN } from './env';
import { filterHosts, signIn } from './helpers';
import { apiOf, ended, fromItsDisks, headers, nobodyAnswered, pageOf, read, RESCUE_TIMEOUT } from './rescue';

// How long meshi waits for a server that may be reset to shut down.
const SHUTDOWN_TIMEOUT = 5 * 60_000;

/** Has the hosts page list the two servers of the account, and returns the row of the first. */
async function rowOfSpare(page: Page) {
  await filterHosts(page, 'Account', RESCUE_ACCOUNT);
  await expect(page.getByTestId('host-row')).toHaveCount(2);
  return page.getByTestId('host-row').filter({ hasText: SPARE.title });
}

const MAY_RESET = 'Reset it if it does not shut down within 5 minutes. What it has not written yet is lost.';

test('the dialog of a move opens at its beginning, although the name is typed at its end', async ({ page, request }) => {
  await ended(request);
  await page.setViewportSize({ width: 1280, height: 600 });
  await signIn(page, ADMIN_TOKEN, pageOf(SPARE));
  await page.getByRole('button', { name: 'More actions' }).click();
  await page.getByRole('menuitem', { name: 'Acquire through rescue…' }).click();
  const acquire = page.getByRole('dialog', { name: `Acquire ${SPARE.title} through the rescue system?` });
  const name = acquire.getByRole('textbox');
  await expect(name).toBeFocused();
  await expect(name).not.toBeInViewport();
  await expect(acquire.getByRole('group', { name: 'Afterwards' })).toBeInViewport({ ratio: 1 });
  await page.keyboard.type('x');
  await expect(name).toBeInViewport();
  await expect(name).toHaveValue('x');
  await acquire.getByRole('button', { name: 'Cancel' }).click();
  await expect(acquire).toHaveCount(0);
});

test('a server is shut down and left in the rescue system, is looked at there, and starts from its disks again', async ({ page, browser, request }) => {
  test.setTimeout(8 * 60_000);
  await fromItsDisks(request);
  const asked: object[] = [];
  page.on('request', (r) => {
    if (r.method() === 'POST' && r.url().endsWith('/actions')) asked.push(r.postDataJSON() as object);
  });
  await signIn(page, ADMIN_TOKEN, pageOf(SPARE));
  await expect(page.getByRole('heading', { level: 1, name: SPARE.title })).toBeVisible();

  // The dialog says what each choice means, and starts from the disks again unless somebody chooses.
  await page.getByRole('button', { name: 'More actions' }).click();
  await page.getByRole('menuitem', { name: 'Acquire through rescue…' }).click();
  const acquire = page.getByRole('dialog', { name: `Acquire ${SPARE.title} through the rescue system?` });
  await expect(acquire.getByRole('radio', { name: 'Start it from its disks again' })).toBeChecked();
  await expect(acquire.getByTestId('rescue-steps')).toContainText('meshi asks its system to shut down');
  await expect(acquire.getByTestId('rescue-steps')).toContainText('and resets it back to its disks');
  await expect(acquire.getByRole('checkbox', { name: MAY_RESET })).not.toBeChecked();
  await acquire.getByText('Leave it in the rescue system, ready for an install').click();
  await expect(acquire.getByTestId('rescue-steps')).toContainText('and leaves it there');
  await acquire.getByRole('textbox').fill(SPARE.name);
  await acquire.getByRole('button', { name: 'Acquire through rescue' }).click();
  await expect(acquire).toHaveCount(0);

  const panel = page.getByTestId('rescue-panel');
  await expect(panel.getByTestId('rescue-state')).toHaveText('ready', { timeout: RESCUE_TIMEOUT });
  await expect(panel.getByTestId('rescue-said')).toContainText(/^Ready for an install since .*, asked for by token:admin\.$/);
  await expect(panel.getByTestId('rescue-clean')).toHaveText('Its old system was shut down cleanly: the server was off before meshi started it there.');
  await expect(panel.getByTestId('rescue-checked')).toContainText('meshi checks every 10 minutes.');
  await expect(panel.getByRole('button')).toHaveText(['Install OS…', 'Check again', 'Start from its disks…']);
  await expect(page.getByTestId('history-entry').filter({ hasText: 'In the rescue system, asked by token:admin' }).first()).toBeVisible();
  expect(await ended(request)).toBe('acquire-rescue Succeeded');
  // It was looked at on the way, and the host is what it was before.
  expect(await read(request)).toMatchObject({ phase: 'Available', disks: { word: 'old-system', from: 'rescue' }, rescue: { state: 'Ready', by: 'token:admin', clean: true } });

  // The table says it too, and leads to the next step: nobody decided about its old system yet.
  await page.goto('/');
  const words = page.getByTestId('phase-words');
  const row = (await rowOfSpare(page)).getByTestId('phase-words');
  await expect(row).toHaveText('in the rescue system: decide about its disks');
  await row.click();
  await expect(page.getByTestId('disks-decision')).toBeInViewport();

  // A viewer sees how it stands, and changes nothing.
  const viewer = await browser.newPage();
  try {
    await signIn(viewer, VIEWER_TOKEN, pageOf(SPARE));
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
  await expect(panel.getByRole('button')).toHaveText(['Check again', 'Make ready for an install…']);
  await expect(words).toHaveText('decide about its disks');
  await expect(page.getByTestId('history-entry').filter({ hasText: 'Left the rescue system, asked by token:admin' }).first()).toBeVisible();
  expect(await ended(request)).toBe('reset Succeeded');
  expect(asked).toEqual([
    { action: 'acquire-rescue', confirm: SPARE.name, params: { then: 'wait' } },
    { action: 'inspect' },
    { action: 'reset' },
  ]);
});

test('an account answers what Available is to mean: its servers are that only once somebody made them ready', async ({ page, request }) => {
  test.setTimeout(8 * 60_000);
  await fromItsDisks(request);
  await fromItsDisks(request, STUBBORN);
  await nobodyAnswered(request);
  const asked: object[] = [];
  page.on('request', (r) => {
    if (r.method() === 'POST' && r.url().endsWith('/actions')) asked.push(r.postDataJSON() as object);
  });
  const badge = page.getByTestId('phase-badge');
  const words = page.getByTestId('phase-words');
  try {
    // Available says today that the servers are not ready, and the question asks about this account alone.
    await signIn(page);
    const question = page.getByRole('region', { name: 'What Available means' });
    await expect(question.getByRole('listitem')).toHaveCount(1);
    await expect(question.getByRole('listitem')).toContainText(RESCUE_ACCOUNT);
    await question.getByRole('link', { name: 'Have them wait in the rescue system…' }).click();

    // It leads to the box, which says what follows, and changes nothing before the save.
    const edit = page.getByRole('dialog', { name: `Edit ${RESCUE_ACCOUNT}` });
    const box = edit.getByRole('checkbox', { name: 'Available means: waits in the rescue system, ready for an install' });
    await expect(box).toBeFocused();
    await expect(box).toBeInViewport();
    await expect(box).not.toBeChecked();
    await box.check();
    await expect(edit.getByTestId('rescue-turned-on')).toHaveText(
      'Nothing restarts now. A server that waits there already is moved back from now on when it restarts. 2 hosts that are Available become Pending until someone makes them ready, and decides about their disks unless they are empty.',
    );
    await edit.getByRole('button', { name: 'Save' }).click();
    await expect(edit).toHaveCount(0);
    const card = page.getByRole('region', { name: `Account ${RESCUE_ACCOUNT}` });
    await expect(card.getByTestId('account-rescue-required')).toBeVisible();
    await expect(card.getByTestId('rescue-count-NotThere')).toHaveText('2 not there');
    await expect(card.getByTestId('rescue-moves')).toContainText(/^At most \d+ moves? an hour: /);

    await page.getByRole('link', { name: 'Hosts', exact: true }).click();
    await expect(question).toHaveCount(0);
    const row = await rowOfSpare(page);
    await expect(row.getByTestId('phase-badge')).toHaveText('Pending', { timeout: RESCUE_TIMEOUT });
    await expect(row.getByTestId('phase-words')).toHaveText('not in the rescue system');
    expect(asked).toEqual([]);

    // The words lead to the way there.
    await row.getByTestId('phase-words').click();
    const panel = page.getByTestId('rescue-panel');
    await expect(panel.getByTestId('rescue-required')).toBeVisible();
    await panel.getByRole('button', { name: 'Make ready for an install…' }).click();
    const ready = page.getByRole('dialog', { name: `Make ${SPARE.title} ready for an install?` });
    await expect(ready.getByRole('radio', { name: 'Leave it in the rescue system, ready for an install' })).toBeChecked();
    await expect(ready.getByTestId('rescue-steps')).toContainText('meshi asks its system to shut down');
    await expect(ready.getByRole('checkbox', { name: MAY_RESET })).not.toBeChecked();
    await ready.getByRole('textbox').fill(SPARE.name);
    await ready.getByRole('button', { name: 'Make ready', exact: true }).click();
    await expect(ready).toHaveCount(0);
    await expect(panel.getByTestId('rescue-state')).toHaveText('moving');
    await expect(panel.getByTestId('rescue-state')).toHaveText('ready', { timeout: RESCUE_TIMEOUT });

    // It waits there, and somebody decides about its old system.
    await expect(words).toHaveText('in the rescue system: decide about its disks', { timeout: RESCUE_TIMEOUT });
    await expect(badge).toHaveText('Pending');
    const decision = page.getByTestId('disks-decision');
    await expect(decision.getByRole('radio', { name: /Erase everything and start over/ })).toBeChecked();
    await decision.getByRole('checkbox', { name: 'Others may use this server without asking again' }).check();
    await decision.getByRole('button', { name: 'Save the decision' }).click();
    await expect(badge).toHaveText('Available', { timeout: RESCUE_TIMEOUT });
    await expect(badge).toHaveAttribute('title', 'Ready for an install: it waits in the rescue system');
    await expect(words).toHaveText('ready in the rescue system');
    const moved = (await read(request)).lastOperation;
    expect(moved).toMatchObject({ action: 'acquire-rescue', state: 'Succeeded' });

    // The numbers lead to it (new servers of another account may be ready too).
    await page.goto('/');
    await page.getByTestId('rescue-counts').getByRole('link', { name: /^[1-9]\d* ready$/ }).click();
    await expect(page.getByRole('combobox', { name: 'Rescue system', exact: true })).toHaveValue('Ready');
    await filterHosts(page, 'Account', RESCUE_ACCOUNT);
    await expect(page.getByTestId('host-row')).toHaveCount(1);
    await expect(page.getByRole('link', { name: SPARE.title })).toBeVisible();

    // Turned off, nothing restarts: the server goes on waiting, and its host is Available.
    await page.goto(`/accounts?edit=${SPARE.namespace}/${RESCUE_ACCOUNT}&setting=rescue`);
    await expect(box).toBeChecked();
    await box.uncheck();
    await expect(edit.getByTestId('rescue-turned-off')).toContainText('nothing restarts');
    await edit.getByRole('button', { name: 'Save' }).click();
    await expect(edit).toHaveCount(0);
    await expect(card.getByTestId('account-rescue-required')).toHaveCount(0);
    await expect(card.getByTestId('rescue-count-Ready')).toHaveText('1 ready');
    await expect(card.getByTestId('rescue-question')).toHaveCount(0);
    expect(await read(request)).toMatchObject({ phase: 'Available', rescue: { state: 'Ready' }, lastOperation: moved });
    expect(asked).toEqual([{ action: 'acquire-rescue', confirm: SPARE.name, params: { then: 'wait' } }]);
  } finally {
    // (the install below starts from there)
    await nobodyAnswered(request);
  }
});

/**
 * Has a server wait in the rescue system for an install, also after a try that failed: that may
 * have installed it, or have left it held.
 */
async function waitsForInstall(request: APIRequestContext, host = SPARE) {
  const act = async (data: object) => {
    const asked = await request.post(`${apiOf(host)}/actions`, { headers, data });
    expect(asked.status()).toBe(202);
    return ended(request, host, ((await asked.json()) as { operation: { id: string } }).operation.id);
  };
  await ended(request, host);
  if ((await read(request, host)).phase === 'Held') expect(await act({ action: 'release' })).toBe('release Succeeded');
  // The test before left it waiting: that saves one of the few moves that Robot allows in an hour.
  if ((await read(request, host)).rescue?.state !== 'Ready') {
    const params = { then: 'wait', ...(host === STUBBORN ? { hard: 'true' } : {}) };
    expect(await act({ action: 'acquire-rescue', confirm: host.name, params })).toBe('acquire-rescue Succeeded');
  }
}

test('an install that keeps the data starts there too, as the old system shut down before the move', async ({ page, request }) => {
  test.setTimeout(8 * 60_000);
  await waitsForInstall(request);
  expect(await read(request)).toMatchObject({ rescue: { state: 'Ready', clean: true } });
  await signIn(page, ADMIN_TOKEN, pageOf(SPARE));
  const panel = page.getByTestId('rescue-panel');
  await panel.getByRole('button', { name: 'Install OS…' }).click();
  const dialog = page.getByRole('dialog', { name: `Install an operating system on ${SPARE.title}` });
  // The look that the server was moved with is enough to decide there.
  await dialog.getByRole('radio', { name: /^Keep the data, replace the system/ }).check();
  await dialog.getByRole('button', { name: 'Next' }).click();
  await dialog.getByRole('radio', { name: 'ubuntu-24.04' }).check();
  await dialog.getByRole('button', { name: 'Next' }).click();

  const last = page.getByRole('dialog', { name: `Install Ubuntu 24.04 on ${SPARE.title}` });
  const steps = last.getByTestId('install-steps');
  await expect(steps).toContainText('in the rescue system where the server waits, and whether something there uses them.');
  await expect(steps).toContainText('Its old system was shut down before the server was moved there.');
  await expect(last.getByTestId('install-from-there')).toContainText('the install ends, and restarts nothing.');
  await last.getByLabel(`Type ${SPARE.name} to confirm`).fill(SPARE.name);
  await last.getByRole('button', { name: 'Replace the system, keep the data' }).click();
  await expect(last).toBeHidden();

  await expect.poll(() => ended(request), { timeout: RESCUE_TIMEOUT }).toBe('install Succeeded');
  await expect(panel.getByTestId('rescue-state')).toHaveText('not there');
  await expect(page.getByTestId('install-kept').first()).toBeVisible();
  expect(await read(request)).toMatchObject({ phase: 'Held', rescue: { state: 'NotThere', by: 'token:admin', clean: null } });
});

test('a server that does not shut down is reset after 5 minutes, once somebody allowed that', async ({ page, request }) => {
  test.setTimeout(SHUTDOWN_TIMEOUT + 8 * 60_000);
  await fromItsDisks(request, STUBBORN);
  const asked: object[] = [];
  page.on('request', (r) => {
    if (r.method() === 'POST' && r.url().endsWith('/actions')) asked.push(r.postDataJSON() as object);
  });
  await signIn(page, ADMIN_TOKEN, pageOf(STUBBORN));
  await expect(page.getByRole('heading', { level: 1, name: STUBBORN.title })).toBeVisible();
  await page.getByRole('button', { name: 'More actions' }).click();
  await page.getByRole('menuitem', { name: 'Acquire through rescue…' }).click();
  const acquire = page.getByRole('dialog', { name: `Acquire ${STUBBORN.title} through the rescue system?` });
  await acquire.getByText('Leave it in the rescue system, ready for an install').click();
  await acquire.getByText(MAY_RESET).click();
  await expect(acquire.getByRole('checkbox', { name: MAY_RESET })).toBeChecked();
  await acquire.getByRole('textbox').fill(STUBBORN.name);
  await acquire.getByRole('button', { name: 'Acquire through rescue' }).click();
  await expect(acquire).toHaveCount(0);

  // It is asked to shut down, and runs on.
  await expect(page.getByTestId('operation-step')).toHaveText('step 3 of 7: shutting the server down', { timeout: RESCUE_TIMEOUT });
  await expect(page.getByTestId('operation-progress')).toContainText('the server still answers; waiting for its system to shut down', { timeout: RESCUE_TIMEOUT });
  // Whoever cancels it now reads that the request does not come back.
  await page.getByRole('button', { name: 'Cancel…' }).click();
  const cancel = page.getByRole('dialog', { name: 'Cancel Acquire through rescue?' });
  await expect(cancel).toContainText('The server may have been asked to shut down already, and that cannot be taken back.');
  await cancel.getByRole('button', { name: 'Keep it running' }).click();

  const panel = page.getByTestId('rescue-panel');
  await expect(panel.getByTestId('rescue-state')).toHaveText('ready', { timeout: SHUTDOWN_TIMEOUT + RESCUE_TIMEOUT });
  await expect(panel.getByTestId('rescue-clean')).toHaveText('Its old system was cut off while it ran. What it had not written yet is lost.');
  expect(await ended(request, STUBBORN)).toBe('acquire-rescue Succeeded');
  expect(await read(request, STUBBORN)).toMatchObject({ rescue: { state: 'Ready', clean: false } });
  expect(asked).toEqual([{ action: 'acquire-rescue', confirm: STUBBORN.name, params: { then: 'wait', hard: 'true' } }]);
});

// Without a shutdown before the move: only an install that keeps the data needs that.
test('an install starts in the rescue system where the server waits', async ({ page, request }) => {
  test.setTimeout(SHUTDOWN_TIMEOUT + 8 * 60_000);
  await waitsForInstall(request, STUBBORN);
  expect(await read(request, STUBBORN)).toMatchObject({ rescue: { state: 'Ready', clean: false } });
  await signIn(page, ADMIN_TOKEN, pageOf(STUBBORN));
  const panel = page.getByTestId('rescue-panel');
  await expect(panel.getByTestId('rescue-state')).toHaveText('ready');
  await expect(panel).toContainText('An install starts from there, without a restart before it.');

  await panel.getByRole('button', { name: 'Install OS…' }).click();
  const dialog = page.getByRole('dialog', { name: `Install an operating system on ${STUBBORN.title}` });
  await expect(dialog.getByRole('radio', { name: /Erase everything and start over/ })).toBeChecked();
  await dialog.getByRole('button', { name: 'Next' }).click();
  await dialog.getByRole('radio', { name: 'ubuntu-24.04' }).check();
  await dialog.getByRole('button', { name: 'Next' }).click();

  const last = page.getByRole('dialog', { name: `Install Ubuntu 24.04 on ${STUBBORN.title}` });
  const steps = last.getByTestId('install-steps');
  await expect(steps).toContainText('meshi looks at the disks again, in the rescue system where the server waits.');
  await expect(steps).toContainText('the server is not restarted before ump\'s rescue system runs.');
  await expect(last.getByTestId('install-from-there')).toContainText('If nothing answers there for 2 minutes');
  await last.getByLabel(`Type ${STUBBORN.name} to confirm`).fill(STUBBORN.name);
  await last.getByRole('button', { name: 'Erase 1 disk and install' }).click();
  await expect(last).toBeHidden();

  await expect.poll(() => ended(request, STUBBORN), { timeout: RESCUE_TIMEOUT }).toBe('install Succeeded');
  await expect(panel.getByTestId('rescue-state')).toHaveText('not there');
  await expect(panel.getByTestId('rescue-said')).toContainText('token:admin installed ubuntu-24.04 on it');
  expect(await read(request, STUBBORN)).toMatchObject({ phase: 'Held', rescue: { state: 'NotThere', by: 'token:admin', clean: null } });
});
