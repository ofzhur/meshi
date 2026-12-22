// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { expect, test } from '@playwright/test';
import { ADMIN_TOKEN } from './env';
import { filterHosts, hostLink, hostLinks, hostRows, settled, shownHost, signIn } from './helpers';

test.beforeEach(async ({ page }) => {
  await signIn(page);
});

test('lists the hosts of Hetzner Robot and Hetzner Cloud accounts', async ({ page }) => {
  await hostRows(page);
  await expect(page.getByTestId('hosts-total')).not.toHaveText('0');

  // The filter names the ISP and product; the URL keeps the account type.
  const provider = page.getByRole('combobox', { name: 'Provider', exact: true });
  await expect(provider.getByRole('option', { name: 'Hetzner Robot' })).toHaveCount(1);
  await expect(provider.getByRole('option', { name: 'Hetzner Cloud' })).toHaveCount(1);

  // A host is shown by its server's name, the object's name under it.
  const worker = hostLink(page, { namespace: 'default', name: 'robot-demo-2345601' });
  await expect(worker).toHaveText('fsn-worker-01');
  const workerRow = page.getByTestId('host-row').filter({ has: worker });
  await expect(workerRow.getByTestId('host-object-name')).toHaveText('robot-demo-2345601');
  await worker.click();
  await expect(page).toHaveURL((u) => u.pathname === '/hosts/default/robot-demo-2345601');
  await expect(page.getByRole('heading', { level: 1 })).toHaveText('fsn-worker-01');
  await expect(page.getByTestId('host-object-name')).toHaveText('robot-demo-2345601');
  await page.goBack();
  await settled(page);

  await filterHosts(page, 'Provider', 'hetzner-robot');
  const robot = await hostRows(page);
  const robotLabel = robot.first().getByTestId('provider-label');
  await expect(robotLabel).toContainText('Hetzner Robot');
  await expect(robotLabel.getByTestId('provider-mark')).toHaveText('H');
  await expect(robot.filter({ hasText: 'Hetzner Cloud' })).toHaveCount(0);

  await filterHosts(page, 'Provider', 'hetzner-cloud');
  const cloud = await hostRows(page);
  await expect(cloud.first().getByTestId('provider-label')).toContainText('Hetzner Cloud');
  await expect(cloud.filter({ hasText: 'Hetzner Robot' })).toHaveCount(0);

  // Both kinds of account are there too.
  await page.getByRole('link', { name: 'Accounts', exact: true }).click();
  const cards = page.getByTestId('account-card');
  await expect(cards.filter({ hasText: 'Hetzner Robot' }).first()).toBeVisible();
  await expect(cards.filter({ hasText: 'Hetzner Cloud' }).first()).toBeVisible();
});

test('filters the hosts by what is on their disks', async ({ page }) => {
  // The dev server has had a look at four hosts.
  for (const [option, word, titles, sentence] of [
    ['has data', 'has-data', ['fsn-worker-02', 'nbg-app-01'], 'Debian 13, and a volume group "data" with 5 volumes'],
    ['old system only', 'old-system', ['hel-ci-01'], 'Debian 12 only, 3.1 GB used'],
    ['looks empty', 'blank', ['auction-01'], '2 disks, all look empty'],
  ] as const) {
    await page.goto('/');
    await settled(page);
    await filterHosts(page, 'Disks', word);
    await expect(page).toHaveURL((u) => u.searchParams.get('disks') === word);
    await expect(page.getByRole('button', { name: `Remove filter Disks ${option}` })).toBeVisible();
    await expect(hostLinks(page)).toHaveText([...titles]);
    await expect(page.getByTestId('disks-sentence').first()).toContainText(sentence);
  }
  await filterHosts(page, 'Disks', 'not-looked');
  await expect(hostLinks(page).filter({ hasText: 'fsn-worker-01' })).toHaveCount(1);
  await expect(page.getByTestId('disks-sentence')).toHaveCount(0);
});

test('the footer links to the project and names its author', async ({ page }) => {
  await hostRows(page);
  const footer = page.getByRole('contentinfo');
  await expect(footer).toContainText('by Oleg Zhurko');
  // The version is in the footer, not in the header.
  const info = await page.request.get('/api/v1/info', { headers: { Authorization: `Bearer ${ADMIN_TOKEN}` } });
  const { version } = (await info.json()) as { version: string };
  expect(version).not.toBe('');
  await expect(footer).toContainText(`meshi ${version}`);
  await expect(page.getByRole('banner')).not.toContainText(version);
  // Not followed: CI has no network outside.
  const source = footer.getByRole('link', { name: /^Source on GitHub/ });
  await expect(source).toHaveAttribute('href', 'https://github.com/ofzhur/meshi');
  await expect(source).toHaveAttribute('target', '_blank');
  await expect(source).toHaveAttribute('rel', 'noopener noreferrer');
});

test('with every account in one namespace the UI leaves namespaces out', async ({ page }) => {
  // The dev server of this suite keeps its accounts in default only.
  const info = await page.request.get('/api/v1/info', { headers: { Authorization: `Bearer ${ADMIN_TOKEN}` } });
  expect(((await info.json()) as { multiNamespace: boolean }).multiNamespace).toBe(false);

  await hostRows(page);
  await expect(page.getByRole('combobox', { name: 'Namespace' })).toHaveCount(0);

  // A namespace in the address changes nothing.
  await page.goto('/?namespace=elsewhere');
  await hostRows(page);
  await expect(page.getByTestId('hosts-total')).not.toHaveText('0');

  // A host keeps its address, but its page names no namespace.
  const worker = hostLink(page, { namespace: 'default', name: 'robot-demo-2345601' });
  await worker.click();
  await expect(page).toHaveURL((u) => u.pathname === '/hosts/default/robot-demo-2345601');
  const breadcrumb = page.getByRole('navigation', { name: 'Breadcrumb' });
  await expect(breadcrumb).toContainText('fsn-worker-01');
  await expect(breadcrumb).not.toContainText('default');
  await expect(page.getByText('Namespace', { exact: true })).toHaveCount(0);

  // Nor do the account cards, and adding an account asks for none.
  await page.getByRole('link', { name: 'Accounts', exact: true }).click();
  const card = page.getByTestId('account-card').first();
  await expect(card).toBeVisible();
  await expect(card).not.toContainText('· default');
  await page.getByRole('button', { name: 'Add account' }).click();
  const dialog = page.getByRole('dialog');
  await dialog.getByRole('radio', { name: /Hetzner Cloud/ }).check();
  await dialog.getByRole('button', { name: 'Next' }).click();
  await expect(dialog.getByRole('textbox', { name: 'Name', exact: true })).toBeVisible();
  await expect(dialog.getByLabel('Namespace')).toHaveCount(0);
  await dialog.getByRole('button', { name: 'Cancel' }).click();
  await expect(dialog).toBeHidden();
});

test('search narrows the table and clearing it brings the hosts back', async ({ page }) => {
  const rows = await hostRows(page);
  await settled(page);
  const all = await rows.count();
  expect(all).toBeGreaterThan(1);
  // Titles may repeat (two accounts of one Cloud project): the host is
  // found by its object name.
  const host = await shownHost(hostLinks(rows.first()));

  const search = page.getByRole('searchbox', { name: 'Search hosts' });
  await search.fill(host.title);
  await expect(page).toHaveURL(/[?&]q=/);
  await settled(page);
  await expect(rows.filter({ hasNot: page.getByRole('link', { name: host.title, exact: true }) })).toHaveCount(0);
  await expect(hostLink(page, host)).toBeVisible();
  // The search lives in the URL: a reload keeps it.
  await page.reload();
  await expect(page.getByRole('searchbox', { name: 'Search hosts' })).toHaveValue(host.title);
  await expect(hostLink(page, host)).toBeVisible();

  // The object's name finds the host too.
  await page.getByRole('searchbox', { name: 'Search hosts' }).fill(host.name);
  await expect(page).toHaveURL(new RegExp(`[?&]q=${encodeURIComponent(host.name)}(&|$)`));
  await settled(page);
  await expect(hostLink(page, host)).toBeVisible();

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

test('sorts by the provider as it reads', async ({ page }) => {
  const rows = await hostRows(page);
  await settled(page);
  const header = page.getByRole('columnheader', { name: /^Provider\b/ });
  await header.getByRole('button').click();
  await expect(header).toHaveAttribute('aria-sort', 'ascending');
  await expect(page).toHaveURL(/[?&]sort=provider(&|$)/);
  // "Hetzner Cloud" before "Hetzner Robot".
  await expect(rows.first().getByTestId('provider-label')).toContainText('Hetzner Cloud');
  await expect(rows.last().getByTestId('provider-label')).toContainText('Hetzner Robot');
});
