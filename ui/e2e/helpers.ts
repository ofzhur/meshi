// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { expect, type Locator, type Page } from '@playwright/test';
import { ADMIN_TOKEN } from './env';

/** Signs in with a token through the login page and waits for the shell. */
export async function signIn(page: Page, token: string = ADMIN_TOKEN, path = '/'): Promise<void> {
  await page.goto(path);
  await page.getByLabel('API token').fill(token);
  await page.getByRole('button', { name: 'Sign in' }).click();
  await expect(page.getByTestId('role-badge')).toBeVisible();
}

/** The rows of the hosts table, once it has some. */
export async function hostRows(page: Page): Promise<Locator> {
  const rows = page.getByTestId('host-row');
  await expect(rows.first()).toBeVisible();
  return rows;
}

/** Narrows the hosts table with one of the toolbar's filters. */
export async function filterHosts(page: Page, filter: 'Account' | 'Provider' | 'Location' | 'Phase' | 'Power', value: string) {
  await page.getByRole('combobox', { name: filter, exact: true }).selectOption(value);
  await expect(page).toHaveURL(new RegExp(`[?&]${filter.toLowerCase()}=${encodeURIComponent(value)}`));
  await settled(page);
}

/** Waits until the hosts table shows the answer to its current query. */
export async function settled(page: Page): Promise<void> {
  await expect(page.getByTestId('hosts-count')).toBeVisible();
  await expect(page.getByTestId('hosts-count')).not.toContainText('updating');
}

/**
 * Opens the first host the table shows (after the filters given) and
 * returns its name.
 */
export async function openFirstHost(page: Page, filters: Partial<Record<'Provider' | 'Power' | 'Phase', string>> = {}): Promise<string> {
  await page.goto('/');
  await settled(page);
  for (const [filter, value] of Object.entries(filters)) {
    await filterHosts(page, filter as 'Provider' | 'Power' | 'Phase', value);
  }
  const rows = await hostRows(page);
  const link = rows.first().getByRole('link').first();
  const name = (await link.textContent())?.trim() ?? '';
  expect(name).not.toBe('');
  await link.click();
  await expect(page.getByRole('heading', { level: 1, name })).toBeVisible();
  return name;
}
