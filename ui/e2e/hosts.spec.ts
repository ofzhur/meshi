// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { expect, test } from '@playwright/test';
import { filterHosts, hostRows, settled, signIn } from './helpers';

test.beforeEach(async ({ page }) => {
  await signIn(page);
});

test('lists the hosts of Hetzner Robot and Hetzner Cloud accounts', async ({ page }) => {
  await hostRows(page);
  await expect(page.getByTestId('hosts-total')).not.toHaveText('0');

  await filterHosts(page, 'Provider', 'hetzner-robot');
  const robot = await hostRows(page);
  await expect(robot.first()).toContainText('Robot');
  await expect(robot.filter({ hasText: 'Cloud' })).toHaveCount(0);

  await filterHosts(page, 'Provider', 'hetzner-cloud');
  const cloud = await hostRows(page);
  await expect(cloud.first()).toContainText('Cloud');
  await expect(cloud.filter({ hasText: 'Robot' })).toHaveCount(0);

  // Both kinds of account are there too.
  await page.getByRole('link', { name: 'Accounts', exact: true }).click();
  const cards = page.getByTestId('account-card');
  await expect(cards.filter({ hasText: 'Hetzner Robot' }).first()).toBeVisible();
  await expect(cards.filter({ hasText: 'Hetzner Cloud' }).first()).toBeVisible();
});

test('search narrows the table and clearing it brings the hosts back', async ({ page }) => {
  const rows = await hostRows(page);
  await settled(page);
  const all = await rows.count();
  expect(all).toBeGreaterThan(1);
  const name = (await rows.first().getByRole('link').first().textContent())?.trim() ?? '';
  expect(name).not.toBe('');

  const search = page.getByRole('searchbox', { name: 'Search hosts' });
  await search.fill(name);
  await expect(page).toHaveURL(/[?&]q=/);
  await settled(page);
  await expect(rows.filter({ hasNot: page.getByRole('link', { name, exact: true }) })).toHaveCount(0);
  await expect(page.getByRole('link', { name, exact: true })).toBeVisible();
  // The search lives in the URL: a reload keeps it.
  await page.reload();
  await expect(page.getByRole('searchbox', { name: 'Search hosts' })).toHaveValue(name);
  await expect(page.getByRole('link', { name, exact: true })).toBeVisible();

  await page.getByRole('searchbox', { name: 'Search hosts' }).fill('e2e-no-such-host');
  await expect(page.getByText('No hosts match these filters')).toBeVisible();

  await page.getByRole('button', { name: 'Clear filters' }).first().click();
  await expect(page).not.toHaveURL(/[?&]q=/);
  await settled(page);
  await expect(rows).toHaveCount(all);
});

test('sorts by a column', async ({ page }) => {
  await hostRows(page);
  await settled(page);
  const header = page.getByRole('columnheader', { name: /^Host\b/ });
  await header.getByRole('button').click();
  await expect(header).toHaveAttribute('aria-sort', /ascending|descending/);
  await expect(page).toHaveURL(/[?&]sort=/);
});
