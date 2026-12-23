// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { expect, test } from '@playwright/test';
import { ADMIN_TOKEN } from './env';
import { filterHosts, hostLinks, monthlyEuros, openFirstHost, openHost, settled, signIn, unpriced } from './helpers';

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

test('a reverse DNS entry is set, shown and removed', async ({ page }) => {
  // fsn-worker-02: the fake Robot has fsn-worker-02.example.net for its
  // IPv4, and nothing in its IPv6 prefix 2001:db8:10:2::/64.
  await openHost(page, { namespace: 'default', name: 'robot-demo-2345602' });
  const panel = page.getByTestId('overview-panel');
  const ipv4 = panel.locator('[data-testid="ptr"][data-address="192.0.2.12"]');
  const original = 'fsn-worker-02.example.net';
  await expect(ipv4).toContainText(original, { timeout: OPERATION_TIMEOUT });
  const op = page.getByTestId('last-operation');

  const setName = async (address: string, name: string) => {
    await panel.getByRole('button', { name: `Edit the reverse DNS of ${address}` }).click();
    const dialog = page.getByRole('dialog', { name: `Reverse DNS of ${address}` });
    await dialog.getByLabel('Name').fill(name);
    await dialog.getByRole('button', { name: 'Save' }).click();
    await expect(dialog).toBeHidden();
    await expect(op).toHaveAttribute('data-state', 'Succeeded', { timeout: OPERATION_TIMEOUT });
  };

  // The IPv4's name changes, and goes back to what it was.
  await setName('192.0.2.12', 'mail.example.com');
  await expect(page.getByTestId('operation-state')).toContainText('Set reverse DNS');
  await expect(ipv4).toContainText('mail.example.com');
  await page.reload();
  await expect(page.getByTestId('overview-panel').locator('[data-testid="ptr"][data-address="192.0.2.12"]')).toContainText('mail.example.com');
  await setName('192.0.2.12', original);
  await expect(ipv4).toContainText(original);

  // An address of the IPv6 prefix gets an entry, which is removed again.
  const ipv6 = panel.locator('[data-testid="ptr"][data-address="2001:db8:10:2::25"]');
  await expect(ipv6).toHaveCount(0);
  await panel.getByRole('button', { name: 'Add a reverse DNS entry' }).click();
  const add = page.getByRole('dialog', { name: 'A reverse DNS entry in 2001:db8:10:2::/64' });
  await add.getByLabel('Address').fill('2001:db8:10:2::25');
  await add.getByLabel('Name').fill('v6.example.com');
  await add.getByRole('button', { name: 'Save' }).click();
  await expect(add).toBeHidden();
  await expect(op).toHaveAttribute('data-state', 'Succeeded', { timeout: OPERATION_TIMEOUT });
  await expect(ipv6).toContainText('v6.example.com');

  await panel.getByRole('button', { name: 'Edit the reverse DNS of 2001:db8:10:2::25' }).click();
  await page.getByRole('dialog', { name: 'Reverse DNS of 2001:db8:10:2::25' }).getByRole('button', { name: 'Remove the entry' }).click();
  await expect(page.getByText('Reverse DNS removal requested')).toBeVisible();
  await expect(op).toHaveAttribute('data-state', 'Succeeded', { timeout: OPERATION_TIMEOUT });
  await expect(ipv6).toHaveCount(0);
  await expect(ipv4).toContainText(original);
});

test('an acquisition through the rescue system asks for the typed name', async ({ page, request }) => {
  // It is not asked for: nothing answers SSH at the hosts of robot-demo.
  const host = { namespace: 'default', name: 'robot-demo-2345603' };
  const account = '/api/v1/accounts/default/robot-demo';
  const headers = { Authorization: `Bearer ${ADMIN_TOKEN}` };
  const item = page.getByRole('menuitem', { name: /^Acquire through rescue…/ });

  // The account has no SSH key: the item says so.
  await openHost(page, host);
  await page.getByTestId('danger-menu').click();
  await expect(item).toBeDisabled();
  await expect(item).toContainText('The account has no SSH key');

  expect((await request.patch(account, { headers, data: { inspection: {} } })).ok()).toBe(true);
  try {
    await page.reload();
    await page.getByTestId('danger-menu').click();
    await expect(item).toBeEnabled();
    await item.click();
    const dialog = page.getByRole('dialog', { name: /^Acquire .* through the rescue system\?$/ });
    await expect(dialog).toContainText('Whatever runs on the server stops');
    const confirm = dialog.getByRole('button', { name: 'Acquire through rescue' });
    await expect(confirm).toBeDisabled();
    await dialog.getByRole('textbox').fill(host.name.slice(0, -1));
    await expect(confirm).toBeDisabled();
    await dialog.getByRole('textbox').fill(host.name);
    await expect(confirm).toBeEnabled();
    await dialog.getByRole('button', { name: 'Cancel' }).click();
    await expect(dialog).toBeHidden();
  } finally {
    expect((await request.patch(account, { headers, data: { inspection: null } })).ok()).toBe(true);
  }
});

test('an install asks about the disks, then the system, and the typed name on its last page', async ({ page, request }) => {
  // It is not confirmed: nothing answers SSH at the hosts of robot-demo.
  // hel-ci-01 has an old system only, and nobody decided about it.
  const host = { namespace: 'default', name: 'robot-demo-2345605' };
  const account = '/api/v1/accounts/default/robot-demo';
  const disks = `/api/v1/hosts/${host.namespace}/${host.name}/disks`;
  const headers = { Authorization: `Bearer ${ADMIN_TOKEN}` };

  // The account has no SSH key, which the rescue system needs: it gets one.
  expect((await request.patch(account, { headers, data: { inspection: {} } })).ok()).toBe(true);
  try {
    await openHost(page, host);
    await page.getByTestId('danger-menu').click();
    const item = page.getByRole('menuitem', { name: /^Install OS…/ });
    await expect(item).toBeEnabled();
    await item.click();

    // The disks first: the choice of the panel What happens to its disks inside the dialog, Next saves it.
    const dialog = page.getByRole('dialog', { name: 'Install an operating system on hel-ci-01' });
    await expect(dialog.getByRole('radio', { name: /Erase everything and start over/ })).toBeChecked();
    await expect(dialog.getByRole('radio', { name: /Leave this server alone/ })).toHaveCount(0);
    const next = dialog.getByRole('button', { name: 'Next' });
    await expect(next).toBeEnabled();
    await next.click();

    // The system and the host name.
    await dialog.getByRole('radio', { name: 'ubuntu-24.04' }).check();
    await expect(dialog.getByLabel('Host name of the new system')).toHaveValue('hel-ci-01');
    await dialog.getByRole('button', { name: 'Next' }).click();

    // What is gone and stays, what happens, and the name typed.
    const last = page.getByRole('dialog', { name: 'Install Ubuntu 24.04 on hel-ci-01' });
    // the system by its name, not ump's sentence about its root; its boot partition goes with it
    await expect(last.getByTestId('install-gone')).toHaveText('Gone“Debian 12”');
    await expect(last.getByTestId('install-stays')).toHaveText('Staysnothing');
    await expect(last.getByTestId('install-steps')).toContainText('There it is checked once more.');
    const install = last.getByRole('button', { name: 'Erase 1 disk and install' });
    await expect(install).toBeDisabled();
    const typed = last.getByLabel(`Type ${host.name} to confirm`);
    await typed.fill(host.name.slice(0, -1));
    await expect(install).toBeDisabled();
    await typed.fill(host.name);
    await expect(install).toBeEnabled();
    await last.getByRole('button', { name: 'Close' }).click();
    await expect(last).toBeHidden();

    // The decision stays, and shows on the page.
    await expect(page.getByTestId('disks-decision').getByTestId('decision-line')).toHaveText(/^Decided: erase everything\./);
  } finally {
    // The other tests find the server as it was: nobody decided.
    const kept = await request.get(disks, { headers });
    const { resourceVersion, decision } = (await kept.json()) as { resourceVersion: string; decision: unknown };
    if (decision) expect((await request.delete(`${disks}/decision?resourceVersion=${resourceVersion}`, { headers })).ok()).toBe(true);
    expect((await request.patch(account, { headers, data: { inspection: null } })).ok()).toBe(true);
  }
});

test('a host shows what is on its disks', async ({ page }) => {
  // The dev server has had a look at fsn-worker-02, which has data.
  await openHost(page, { namespace: 'default', name: 'robot-demo-2345602' });
  const panel = page.getByTestId('disks-panel');
  await expect(panel.getByRole('heading', { name: 'Disks of fsn-worker-02' })).toBeVisible();
  await expect(panel.getByTestId('disks-word')).toHaveText('has data');
  await expect(panel.getByTestId('disks-sentence')).toContainText('Debian 13, and a volume group "data" with 5 volumes');
  await expect(panel.getByTestId('disks-sentence')).toContainText('Up 214 days.');
  await expect(panel.getByTestId('disks-looked')).toContainText('while running');

  const disks = panel.getByTestId('disk-row');
  await expect(disks).toHaveCount(3);
  await expect(disks.nth(2)).toContainText('HDD 4 TB');
  await expect(disks.nth(2)).toContainText('V1G0AAAA');
  await expect(disks.nth(2).getByTestId('disk-piece').first()).toHaveText('data: pg: 280 GB used');
  await expect(disks.nth(1).getByTestId('disk-piece').nth(1)).toHaveText('(its mirror)');
  await expect(panel.getByTestId('disks-note')).toHaveText('Cannot tell: "data/vault" is encrypted and locked');

  const table = panel.getByRole('table', { name: 'Everything that was found on the disks' });
  await panel.getByRole('button', { name: 'Show everything that was found' }).click();
  await expect(table).toBeInViewport();
  const pg = table.getByTestId('disks-thing').filter({ hasText: 'data/pg' });
  await expect(pg).toContainText('/var/lib/postgresql');
  await expect(pg).toContainText('280 GB');
  // The demo accounts have no SSH settings: nobody can look again.
  await expect(panel.getByRole('button', { name: /^Look/ })).toHaveCount(0);
});

test('a host on whose disks nobody looked says so', async ({ page }) => {
  await openHost(page, { namespace: 'default', name: 'robot-demo-2345601' });
  const panel = page.getByTestId('disks-panel');
  await expect(panel.getByTestId('disks-word')).toHaveText('not looked at');
  await expect(panel.getByTestId('disks-reason')).toContainText('the account has no inspection settings');
  // A rescue system lets meshi in with a key only, and the account has none.
  const rescue = panel.getByRole('button', { name: 'Look through the rescue system…' });
  await expect(rescue).toBeDisabled();
  await expect(rescue).toHaveAttribute('title', /no SSH key/);
});

test('a server left alone is Held: neither archived nor deleted, and only Release… ends it', async ({ page }) => {
  // The dev server leaves nbg-backup-01 alone, and holds fsn-arm-01 after
  // an install it records.
  const held = { namespace: 'default', name: 'robot-demo-2345608' };
  await page.goto('/');
  await settled(page);
  await filterHosts(page, 'Phase', 'Held');
  await expect(hostLinks(page)).toHaveText(['fsn-arm-01', 'nbg-backup-01']);
  await expect(page.getByTestId('phase-badge')).toHaveText(['Held', 'Held']);

  await openHost(page, held);
  await expect(page.getByTestId('phase-badge')).toHaveText('Held');
  const banner = page.getByTestId('held-banner');
  await expect(banner.getByTestId('hold-line')).toHaveText(/^dev-server, \d{1,2} [A-Z][a-z]{2}: it is in use$/);
  await expect(banner.getByTestId('hold-note')).toHaveText('the backups of the old shop');
  await expect(page.getByRole('button', { name: 'Archive…' })).toBeDisabled();
  await expect(page.getByRole('button', { name: 'Delete from inventory' })).toBeDisabled();

  // A look at the release, without one.
  await banner.getByRole('button', { name: 'Release…' }).click();
  const dialog = page.getByRole('dialog', { name: 'Release nbg-backup-01?' });
  await expect(dialog.getByTestId('release-hold')).toHaveText(/^dev-server left this server alone on .*: "the backups of the old shop"$/);
  await expect(dialog.getByTestId('release-phase')).toContainText('Afterwards the host is Available');
  await dialog.getByRole('button', { name: 'Cancel' }).click();
  await expect(dialog).toBeHidden();
  await page.reload();
  await expect(page.getByTestId('phase-badge')).toHaveText('Held');

  // Whoever restarts it reads first that somebody left it alone.
  await page.getByRole('group', { name: 'Host actions' }).getByRole('button', { name: 'Reboot' }).click();
  const reboot = page.getByRole('dialog', { name: 'Reboot nbg-backup-01?' });
  await expect(reboot.getByTestId('held-sentence')).toContainText('dev-server left nbg-backup-01 alone');
  await reboot.getByRole('button', { name: 'Cancel' }).click();
  await expect(reboot).toBeHidden();
});

test('a server with an installed system is Held: its installs, the reverse DNS offer, and Release…', async ({ page }) => {
  // The dev server records an install on fsn-arm-01 that went through:
  // no server of its starts a rescue system, so none of its own gets that far.
  await openHost(page, { namespace: 'default', name: 'robot-demo-2345607' });
  await expect(page.getByTestId('phase-badge')).toHaveText('Held');
  const banner = page.getByTestId('held-banner');
  await expect(banner.getByTestId('hold-line')).toHaveText(/^dev-server, \d{1,2} [A-Z][a-z]{2}: held after an install$/);
  await expect(banner.getByTestId('hold-means')).toContainText('It can be installed again.');
  await expect(page.getByRole('button', { name: 'Archive…' })).toBeDisabled();
  await expect(page.getByRole('button', { name: 'Delete from inventory' })).toBeDisabled();

  const panel = page.getByTestId('installs-panel');
  const entry = panel.getByTestId('install-entry');
  await expect(entry).toHaveCount(1);
  await expect(entry).toHaveAttribute('data-state', 'Succeeded');
  await expect(entry).toContainText('Ubuntu 24.04 LTS');
  await expect(entry).toContainText('published/ubuntu-24.04');
  await expect(entry).toContainText('shop-01.example.com');
  await expect(entry).toContainText('rescue system 2026.12.16, image 2026.12.01');
  await expect(entry).toContainText('Ubuntu 24.04 LTS is installed as shop-01.example.com. Held until someone releases it');

  // The new system's name is not the server's reverse DNS: the panel
  // offers to point it there, in the reverse DNS dialog, filled in.
  await expect(panel.getByTestId('installs-rdns')).toContainText('The new system is called shop-01.example.com.');
  await panel.getByRole('button', { name: "Point 192.0.2.13's reverse DNS to shop-01.example.com…" }).click();
  const rdns = page.getByRole('dialog', { name: 'Reverse DNS of 192.0.2.13' });
  await expect(rdns.getByLabel('Name')).toHaveValue('shop-01.example.com');
  await rdns.getByRole('button', { name: 'Cancel' }).click();
  await expect(rdns).toBeHidden();

  // A look at the release, without one: nobody looked at its disks, so
  // they cannot be freed for erasing.
  await banner.getByRole('button', { name: 'Release…' }).click();
  const release = page.getByRole('dialog', { name: 'Release fsn-arm-01?' });
  await expect(release.getByTestId('release-hold')).toHaveText('This server is held after an install by dev-server');
  await expect(release.getByTestId('release-phase')).toContainText('Afterwards the host is Available');
  await expect(release.getByRole('radio', { name: 'Whoever uses it next decides what happens to them' })).toBeChecked();
  await expect(release.getByRole('radio', { name: /They may be erased, by others too/ })).toBeDisabled();
  await release.getByRole('button', { name: 'Cancel' }).click();
  await expect(release).toBeHidden();
  await page.reload();
  await expect(page.getByTestId('phase-badge')).toHaveText('Held');
  await expect(page.getByTestId('installs-panel').getByTestId('install-entry')).toHaveCount(1);
});

test('a server is left alone with a reason, and released', async ({ page }) => {
  // nbg-db-01 is not used by the other tests of this file.
  await openHost(page, { namespace: 'default', name: 'robot-demo-2345603' });
  await expect(page.getByTestId('phase-badge')).toHaveText('Available', { timeout: OPERATION_TIMEOUT });
  await page.getByRole('button', { name: 'More actions' }).click();
  await page.getByRole('menuitem', { name: 'Leave this server alone…' }).click();
  const dialog = page.getByRole('dialog', { name: 'Leave nbg-db-01 alone?' });
  await dialog.getByLabel('Why (optional)').fill('runs the old shop');
  await dialog.getByRole('button', { name: 'Leave it alone' }).click();
  await expect(dialog).toBeHidden();

  const op = page.getByTestId('last-operation');
  await expect(op).toHaveAttribute('data-state', 'Succeeded', { timeout: OPERATION_TIMEOUT });
  await expect(page.getByTestId('operation-state')).toContainText('Leave alone');
  await expect(page.getByTestId('phase-badge')).toHaveText('Held');
  const banner = page.getByTestId('held-banner');
  await expect(banner.getByTestId('hold-note')).toHaveText('runs the old shop');
  await expect(page.getByRole('button', { name: 'Archive…' })).toBeDisabled();

  await banner.getByRole('button', { name: 'Release…' }).click();
  await page.getByRole('dialog', { name: 'Release nbg-db-01?' }).getByRole('button', { name: 'Release' }).click();
  await expect(banner).toBeHidden({ timeout: OPERATION_TIMEOUT });
  await expect(page.getByTestId('phase-badge')).toHaveText('Available');
  await expect(page.getByRole('button', { name: 'Archive…' })).toBeEnabled();
});
