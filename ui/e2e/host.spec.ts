// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { expect, test, type Page } from '@playwright/test';
import { openFirstHost, openHost, signIn } from './helpers';

// Operations run against the fake Hetzner APIs in the background.
const OPERATION_TIMEOUT = 45_000;

test.beforeEach(async ({ page }) => {
  await signIn(page);
});

test('a host shows its hardware, addresses and provider details', async ({ page }) => {
  // fsn-worker-01: its product is in Robot's catalog, so its hardware is
  // known without an inspection (the first Robot host by name,
  // auction-01, has a product the catalog does not list).
  await openHost(page, { namespace: 'default', name: 'robot-demo-2345601' });
  const hardware = page.getByTestId('hardware-panel');
  await expect(hardware).toBeVisible();
  await expect(hardware.getByTestId('hardware-source')).toBeVisible({ timeout: OPERATION_TIMEOUT });
  await expect(hardware.getByText('Memory', { exact: true })).toBeVisible();
  await expect(hardware.getByText('CPU', { exact: true })).toBeVisible();
  await expect(page.getByTestId('overview-panel')).toBeVisible();
  await expect(page.getByTestId('details-panel')).toBeVisible();
  await expect(page.getByRole('table', { name: 'Conditions' })).toBeVisible();
});

test('maintenance goes on and off', async ({ page }) => {
  await openFirstHost(page, { Provider: 'hetzner-robot' });
  const toggle = page.getByRole('switch', { name: 'Maintenance' });
  const was = (await toggle.getAttribute('aria-checked')) === 'true';

  await toggle.click();
  await expect(page.getByText(was ? 'Maintenance off' : 'Maintenance on', { exact: true })).toBeVisible();
  await expect(toggle).toHaveAttribute('aria-checked', String(!was));
  await page.reload();
  await expect(page.getByRole('switch', { name: 'Maintenance' })).toHaveAttribute('aria-checked', String(!was));

  await page.getByRole('switch', { name: 'Maintenance' }).click();
  await expect(page.getByRole('switch', { name: 'Maintenance' })).toHaveAttribute('aria-checked', String(was));
});

test('Refresh runs and succeeds', async ({ page }) => {
  await openFirstHost(page, { Provider: 'hetzner-robot' });
  await page.getByRole('group', { name: 'Host actions' }).getByRole('button', { name: 'Refresh' }).click();
  await expect(page.getByText('Refresh requested')).toBeVisible();
  const op = page.getByTestId('last-operation');
  await expect(op).toBeVisible();
  await expect(op).toHaveAttribute('data-state', 'Succeeded', { timeout: OPERATION_TIMEOUT });
  await expect(page.getByTestId('operation-state')).toContainText('Refresh');
});

test('power off turns a running server off', async ({ page }) => {
  const host = await openFirstHost(page, { Provider: 'hetzner-cloud', Power: 'on' });
  await expect(page.getByTestId('power-badge')).toHaveText('power on');

  await page.getByRole('group', { name: 'Host actions' }).getByRole('button', { name: 'Power off' }).click();
  const dialog = page.getByRole('dialog', { name: `Power off ${host.title}?` });
  await expect(dialog).toBeVisible();
  await dialog.getByRole('button', { name: 'Power off', exact: true }).click();
  await expect(dialog).toBeHidden();

  await expect(page.getByTestId('last-operation')).toHaveAttribute('data-state', 'Succeeded', { timeout: OPERATION_TIMEOUT });
  await expect(page.getByTestId('power-badge')).toHaveText('power off', { timeout: OPERATION_TIMEOUT });

  // Back on, for the tests after this one.
  await page.getByRole('group', { name: 'Host actions' }).getByRole('button', { name: 'Power on' }).click();
  await expect(page.getByTestId('power-badge')).toHaveText('power on', { timeout: OPERATION_TIMEOUT });
});

test('a label is added, kept, and removed', async ({ page }) => {
  await openFirstHost(page, { Provider: 'hetzner-cloud' });
  const labels = page.getByTestId('labels-panel');
  await labels.getByLabel('New label key').fill('e2e-check');
  await labels.getByLabel('New label value').fill('yes');
  await labels.getByRole('button', { name: 'Add label' }).click();
  await labels.getByRole('button', { name: 'Save labels' }).click();
  await expect(labels.getByRole('button', { name: 'Save labels' })).toBeHidden();

  await page.reload();
  const value = page.getByTestId('labels-panel').getByLabel('Value of label e2e-check');
  await expect(value).toHaveValue('yes');

  await page.getByTestId('labels-panel').getByRole('button', { name: 'Remove label e2e-check' }).click();
  await page.getByTestId('labels-panel').getByRole('button', { name: 'Save labels' }).click();
  await expect(page.getByTestId('labels-panel').getByLabel('Value of label e2e-check')).toHaveCount(0);
});

/** The monthly cost in euros, as the hosts page's cost card shows it. */
async function monthlyEuros(page: Page): Promise<number> {
  await page.goto('/');
  const cost = page.getByTestId('monthly-cost');
  await expect(cost).toBeVisible();
  const m = /€([\d,]+\.\d{2})/.exec(await cost.innerText());
  if (!m?.[1]) throw new Error(`no euros in the cost card: ${await cost.innerText()}`);
  return Number(m[1].replace(/,/g, ''));
}

/** The hosts the cost card counts without a price. */
async function unpriced(page: Page): Promise<number> {
  const line = page.getByTestId('unpriced');
  if ((await line.count()) === 0) return 0;
  return Number(/^(\d+)/.exec(await line.innerText())?.[1]);
}

test('a price set by hand counts in the monthly cost, and goes again', async ({ page }) => {
  // Robot states no prices: fsn-worker-01 has none until one is set.
  const host = { namespace: 'default', name: 'robot-demo-2345601' };
  const before = await monthlyEuros(page);
  const without = await unpriced(page);
  expect(without).toBeGreaterThan(0);

  await openHost(page, host);
  const price = page.getByTestId('host-price');
  await expect(price).toHaveText('—');
  await price.getByRole('button', { name: 'Edit the price' }).click();
  const dialog = page.getByRole('dialog');
  await expect(dialog.getByTestId('isp-price')).toHaveText('Hetzner Robot states no price.');
  await dialog.getByLabel('Amount').fill('49');
  await dialog.getByRole('button', { name: 'Save' }).click();
  await expect(page.getByText('Price saved', { exact: true })).toBeVisible();
  await expect(price).toContainText('€49.00/mo');
  await expect(price.getByTestId('price-source')).toHaveText('yours');
  // Kept in the MeshiHost's spec, not only in the page.
  await page.reload();
  await expect(page.getByTestId('host-price')).toContainText('€49.00/mo');

  await expect.poll(() => monthlyEuros(page)).toBeCloseTo(before + 49, 2);
  expect(await unpriced(page)).toBe(without - 1);

  await openHost(page, host);
  await page.getByTestId('host-price').getByRole('button', { name: 'Edit the price' }).click();
  await page.getByRole('dialog').getByRole('button', { name: 'Remove your price' }).click();
  await expect(page.getByText('Price removed', { exact: true })).toBeVisible();
  await expect(page.getByTestId('host-price')).toHaveText('—');

  await expect.poll(() => monthlyEuros(page)).toBeCloseTo(before, 2);
  expect(await unpriced(page)).toBe(without);
});

test('a date set by hand wins over first seen, and goes again', async ({ page }) => {
  await openHost(page, { namespace: 'default', name: 'robot-demo-2345601' });
  const since = page.getByTestId('host-since');
  await expect(since.getByTestId('since-source')).toHaveText('first seen');
  const firstSeen = await since.locator('span').first().innerText();

  await since.getByRole('button', { name: 'Edit the date' }).click();
  await page.getByRole('dialog').getByLabel('Date').fill('2024-02-29');
  await page.getByRole('dialog').getByRole('button', { name: 'Save' }).click();
  await expect(page.getByText('Date saved', { exact: true })).toBeVisible();
  await expect(since).toContainText('Feb 29, 2024');
  await expect(since.getByTestId('since-source')).toHaveText('yours');
  await page.reload();
  await expect(page.getByTestId('host-since')).toContainText('Feb 29, 2024');

  await page.getByTestId('host-since').getByRole('button', { name: 'Edit the date' }).click();
  await page.getByRole('dialog').getByRole('button', { name: 'Use first seen' }).click();
  await expect(page.getByText('Back to first seen', { exact: true })).toBeVisible();
  await expect(page.getByTestId('host-since')).toContainText(firstSeen);
  await expect(page.getByTestId('host-since').getByTestId('since-source')).toHaveText('first seen');
});
