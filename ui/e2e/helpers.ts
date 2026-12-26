// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { expect, type Locator, type Page } from '@playwright/test';
import { submitCode, submitPassword, type LocalUser } from './auth';
import { ADMIN_TOKEN } from './env';

/** Signs in with a token through the login page and waits for the shell. */
export async function signIn(page: Page, token: string = ADMIN_TOKEN, path = '/'): Promise<void> {
  await page.goto(path);
  await page.getByLabel('API token').fill(token);
  await page.getByRole('button', { name: 'Sign in' }).click();
  await expect(page.getByTestId('role-badge')).toBeVisible();
}

/**
 * Signs a local user in through the sign-in page of a server with
 * sessions (the sign-in suites): the password, then a fresh code of the
 * user's TOTP secret. Waits for the user menu.
 */
export async function signInAs(page: Page, user: LocalUser, path = '/'): Promise<void> {
  await page.goto(path);
  await submitPassword(page, user.name, user.password);
  if (user.secret) await submitCode(page, user.secret);
  await expect(page.getByTestId('user-menu')).toBeVisible();
}

/** The rows of the hosts table, once it has some. */
export async function hostRows(page: Page): Promise<Locator> {
  const rows = page.getByTestId('host-row');
  await expect(rows.first()).toBeVisible();
  return rows;
}

/** Narrows the hosts table with one of the toolbar's filters. */
export async function filterHosts(page: Page, filter: 'Account' | 'Provider' | 'Location' | 'Phase' | 'Power' | 'Disks' | 'Rescue system', value: string) {
  const param = filter === 'Rescue system' ? 'rescue' : filter.toLowerCase();
  await page.getByRole('combobox', { name: filter, exact: true }).selectOption(value);
  await expect(page).toHaveURL(new RegExp(`[?&]${param}=${encodeURIComponent(value)}`));
  // The URL changes a moment before the page asks with it: the box shows what the page asks with.
  await expect(page.getByRole('combobox', { name: filter, exact: true })).toHaveValue(value);
  await settled(page);
}

/** Waits until the hosts table shows the answer to its current query. */
export async function settled(page: Page): Promise<void> {
  await expect(page.getByTestId('hosts-count')).toBeVisible();
  await expect(page.getByTestId('hosts-updating')).toHaveCount(0);
}

/** A host as the hosts table shows it: which object it is, and its title. */
export interface ShownHost {
  namespace: string;
  /** The object's name: unique in the namespace. */
  name: string;
  /** What the link says: the server's name, else the object's. Titles may repeat. */
  title: string;
}

/** The host links of the hosts table (or of a row): they carry the object's namespace and name. */
export function hostLinks(scope: Page | Locator): Locator {
  return scope.locator('a[data-host-name]');
}

/** The table's link to a host, found by its object name, never by its title. */
export function hostLink(page: Page, host: Pick<ShownHost, 'namespace' | 'name'>): Locator {
  return page.locator(`a[data-host-namespace="${host.namespace}"][data-host-name="${host.name}"]`);
}

/** Which host a host link is for, and its title. */
export async function shownHost(link: Locator): Promise<ShownHost> {
  const host = {
    namespace: (await link.getAttribute('data-host-namespace')) ?? '',
    name: (await link.getAttribute('data-host-name')) ?? '',
    title: (await link.textContent())?.trim() ?? '',
  };
  expect(host.name).not.toBe('');
  expect(host.title).not.toBe('');
  return host;
}

/**
 * Opens the first host the table shows (after the filters given) and
 * returns it. Its page is at its object's name and has its title.
 */
export async function openFirstHost(
  page: Page,
  filters: Partial<Record<'Provider' | 'Power' | 'Phase', string>> = {},
): Promise<ShownHost> {
  await page.goto('/');
  await settled(page);
  for (const [filter, value] of Object.entries(filters)) {
    await filterHosts(page, filter as 'Provider' | 'Power' | 'Phase', value);
  }
  const rows = await hostRows(page);
  return openShownHost(page, await shownHost(hostLinks(rows.first())));
}

/** Opens a host from the hosts table, found by its object name, and returns it. */
export async function openHost(page: Page, host: Pick<ShownHost, 'namespace' | 'name'>): Promise<ShownHost> {
  await page.goto('/');
  await settled(page);
  return openShownHost(page, await shownHost(hostLink(page, host)));
}

/** Follows a host's link in the table to its page, at its object's name and with its title. */
async function openShownHost(page: Page, host: ShownHost): Promise<ShownHost> {
  await hostLink(page, host).click();
  const path = `/hosts/${encodeURIComponent(host.namespace)}/${encodeURIComponent(host.name)}`;
  await expect(page).toHaveURL((u) => u.pathname === path);
  await expect(page.getByRole('heading', { level: 1, name: host.title, exact: true })).toBeVisible();
  return host;
}

/** A window as narrow as a phone's. */
export const PHONE = { width: 390, height: 844 };

/**
 * Opens the page at path, waits until it shows its heading and has loaded,
 * and fails when it is wider than the window: only a box in it, such as a
 * table's, may scroll sideways.
 */
export async function expectFits(page: Page, path: string, heading: string): Promise<void> {
  await page.goto(path);
  await expect(page.getByRole('heading', { level: 1, name: heading, exact: true })).toBeVisible();
  // The grey bars that stand for what is on its way.
  await expect(page.locator('main .animate-pulse')).toHaveCount(0);
  const { width, room } = await page.evaluate(() => {
    const { scrollWidth, clientWidth } = document.documentElement;
    return { width: scrollWidth, room: clientWidth };
  });
  expect.soft(width, `the width of ${path} in a window with room for ${room}`).toBeLessThanOrEqual(room);
}

/** The monthly cost in euros, as the hosts page's cost card shows it. */
export async function monthlyEuros(page: Page): Promise<number> {
  await page.goto('/');
  const cost = page.getByTestId('monthly-cost');
  await expect(cost).toBeVisible();
  const m = /€([\d,]+\.\d{2})/.exec(await cost.innerText());
  if (!m?.[1]) throw new Error(`no euros in the cost card: ${await cost.innerText()}`);
  return Number(m[1].replace(/,/g, ''));
}

/** The hosts the cost card counts without a price. */
export async function unpriced(page: Page): Promise<number> {
  const line = page.getByTestId('unpriced');
  if ((await line.count()) === 0) return 0;
  return Number(/^(\d+)/.exec(await line.innerText())?.[1]);
}
