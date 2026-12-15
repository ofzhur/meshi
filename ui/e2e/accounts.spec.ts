// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { expect, test } from '@playwright/test';
import { CLOUD_TOKEN } from './env';
import { hostLink, settled, signIn } from './helpers';

test('a Hetzner Cloud account is added with a token, synced, and deleted', async ({ page }) => {
  await signIn(page, undefined, '/accounts');
  await expect(page.getByRole('heading', { level: 1, name: 'Accounts' })).toBeVisible();
  const name = `e2e-cloud-${Date.now().toString(36)}`;

  await page.getByRole('button', { name: 'Add account' }).click();
  const dialog = page.getByRole('dialog');
  await expect(dialog).toBeVisible();
  await dialog.getByRole('radio', { name: /Hetzner Cloud/ }).check();
  await dialog.getByRole('button', { name: 'Next' }).click();

  await expect(dialog.getByRole('heading', { name: 'Add a Hetzner Cloud account' })).toBeVisible();
  // The type's own fields: a token, kept out of sight.
  const token = dialog.getByLabel('API token');
  await expect(token).toHaveAttribute('type', 'password');
  await expect(dialog.getByLabel('Web service login')).toHaveCount(0);

  await dialog.getByRole('textbox', { name: 'Name', exact: true }).fill(name);
  // The dev server's fake Cloud API takes this token, so the account syncs.
  await token.fill(CLOUD_TOKEN);
  await dialog.getByRole('button', { name: 'Add account' }).click();

  await expect(page.getByText('Account added')).toBeVisible();
  await expect(dialog).toBeHidden();
  const card = page.getByRole('region', { name: `Account ${name}` });
  await expect(card).toBeVisible();
  await expect(card).toContainText('Hetzner Cloud');
  await expect(card).toContainText(`${name}-credentials`);
  // Its first sync lists the fake project's servers.
  await expect(card.getByTestId('account-state')).toHaveText('Synced', { timeout: 30_000 });
  await expect(card.getByRole('link', { name: `8 hosts of ${name}` })).toBeVisible();

  // Its servers have the names of cloud-demo's (one fake project, one
  // namespace): the table shows both hosts as web-fsn-1, and their
  // object names, account and server ID, tell them apart.
  await page.goto('/?namespace=default&q=web-fsn-1');
  await settled(page);
  for (const account of ['cloud-demo', name]) {
    await expect(hostLink(page, { namespace: 'default', name: `${account}-51000001` })).toHaveText('web-fsn-1');
  }
  await page.goto('/accounts');
  await expect(card).toBeVisible();

  await card.getByRole('button', { name: 'Delete' }).click();
  const confirm = page.getByRole('dialog', { name: `Delete account ${name}?` });
  await confirm.getByRole('textbox', { name: /to confirm/ }).fill(name);
  await confirm.getByRole('button', { name: 'Delete account' }).click();
  await expect(page.getByText('Account deleted')).toBeVisible();
  await expect(card).toHaveCount(0, { timeout: 30_000 });
});
