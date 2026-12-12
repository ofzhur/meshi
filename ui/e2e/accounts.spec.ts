// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { expect, test } from '@playwright/test';
import { signIn } from './helpers';

test('a Hetzner Cloud account is added with a token, listed, and deleted', async ({ page }) => {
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
  await token.fill('e2e-example-cloud-token');
  await dialog.getByRole('button', { name: 'Add account' }).click();

  await expect(page.getByText('Account added')).toBeVisible();
  await expect(dialog).toBeHidden();
  const card = page.getByRole('region', { name: `Account ${name}` });
  await expect(card).toBeVisible();
  await expect(card).toContainText('Hetzner Cloud');
  await expect(card).toContainText(`${name}-credentials`);

  await card.getByRole('button', { name: 'Delete' }).click();
  const confirm = page.getByRole('dialog', { name: `Delete account ${name}?` });
  await confirm.getByRole('textbox', { name: /to confirm/ }).fill(name);
  await confirm.getByRole('button', { name: 'Delete account' }).click();
  await expect(page.getByText('Account deleted')).toBeVisible();
  await expect(card).toHaveCount(0, { timeout: 30_000 });
});
