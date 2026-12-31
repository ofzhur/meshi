// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { expect, test, type APIRequestContext, type Page } from '@playwright/test';
import { ADMIN_TOKEN, VIEWER_TOKEN } from './env';
import { signIn } from './helpers';

// The dev server's storage (internal/osprofile/osprofiletest) publishes
// ubuntu-24.04, archlinux for amd64 alone, freebsd-15.1 and talos-1.15.

const headers = { Authorization: `Bearer ${ADMIN_TOKEN}` };
const api = (name: string) => `/api/v1/osprofiles/default/${name}`;

const yamlField = (page: Page) => page.getByRole('dialog').getByRole('textbox', { name: 'Profile (YAML)' });

/** The shared dev server goes back to what it had. */
async function remove(request: APIRequestContext, name: string) {
  const gone = await request.delete(api(name), { headers });
  expect([204, 404]).toContain(gone.status());
}

test('the published profiles come from the storage: the offered ones first, the others closed', async ({ page, context }) => {
  await context.grantPermissions(['clipboard-read', 'clipboard-write']);
  await signIn(page, undefined, '/accounts');
  await page.getByRole('navigation', { name: 'Main' }).getByRole('link', { name: 'OS profiles' }).click();
  await expect(page).toHaveURL(/\/profiles$/);
  await expect(page.getByTestId('profiles-source')).toContainText(/From http:\/\/127\.0\.0\.1:\d+, read/);
  const offered = page.getByRole('table', { name: 'Published profiles', exact: true });
  await expect(offered.getByTestId('published-row')).toHaveCount(3);
  await expect(offered.getByTestId('published-row').first()).toContainText('ubuntu-24.04');
  await expect(offered.getByRole('row', { name: 'Profile archlinux' })).toContainText('amd64');

  const others = page.getByRole('table', { name: 'Other published profiles' });
  await expect(others).toBeHidden();
  await page.getByText('Other published profiles').click();
  await expect(others.getByRole('row', { name: 'Profile freebsd-15.1' })).toContainText('freebsd');

  // The file as the storage has it, comments included.
  await page.getByRole('button', { name: 'View ubuntu-24.04' }).click();
  const yaml = page.getByRole('dialog').getByLabel('The YAML of ubuntu-24.04', { exact: true });
  await expect(yaml).toContainText('name: ubuntu-24.04');
  await expect(yaml).toContainText('# a layout from layouts.yaml');
  await page.getByRole('dialog').getByRole('button', { name: 'Copy the YAML of ubuntu-24.04' }).click();
  await expect.poll(() => page.evaluate(() => navigator.clipboard.readText())).toBe(await yaml.textContent());
});

test('a profile starts from a published one, is checked, changed and deleted', async ({ page, request }) => {
  const name = `e2e-${Date.now().toString(36)}`;
  await signIn(page, undefined, '/profiles');
  try {
    await page.getByRole('button', { name: 'New from ubuntu-24.04' }).click();
    const dialog = page.getByRole('dialog', { name: 'New OS profile' });
    await expect(dialog.getByRole('combobox', { name: 'Start from' })).toHaveValue('ubuntu-24.04');
    await expect(yamlField(page)).toHaveValue(/# a layout from layouts\.yaml/);
    await expect(yamlField(page)).not.toHaveValue(/^name:/m);
    await dialog.getByRole('textbox', { name: 'Name', exact: true }).fill(name);

    // Check stores nothing.
    await dialog.getByRole('button', { name: 'Check' }).click();
    await expect(dialog.getByTestId('profile-note')).toContainText('ump takes the profile: ubuntu-24.04 (image), architectures amd64, arm64.');
    expect((await request.get(api(name), { headers })).status()).toBe(404);

    await dialog.getByRole('button', { name: 'Create profile' }).click();
    await expect(page.getByText('OS profile created')).toBeVisible();
    await expect(dialog).toBeHidden();
    const row = page.getByRole('row', { name: `Profile ${name}` });
    await expect(row).toContainText('ubuntu-24.04');
    await expect(row.getByText('valid', { exact: true })).toBeVisible({ timeout: 30_000 });

    // An edit that breaks the YAML is refused at the text, and not stored.
    await row.getByRole('button', { name: `Edit ${name}` }).click();
    const before = await yamlField(page).inputValue();
    await yamlField(page).fill(`${before}\ncolour: red\n`);
    await page.getByRole('button', { name: 'Save' }).click();
    await expect(page.getByRole('dialog').getByRole('alert')).toContainText("this meshi's ump does not know the field colour");
    const stored = (await (await request.get(api(name), { headers })).json()) as { yaml: string };
    expect(stored.yaml).toBe(before);

    // A user the storage does not have: stored, and shown as not valid.
    await yamlField(page).fill(before.replace(/^users: \[ump\]/m, 'users: [nobody]'));
    await page.getByRole('button', { name: 'Save' }).click();
    await expect(page.getByText('OS profile saved')).toBeVisible();
    await expect(row.getByText('not valid', { exact: true })).toBeVisible({ timeout: 30_000 });
    await expect(row).toContainText('nobody');

    await row.getByRole('button', { name: `Delete ${name}` }).click();
    await page.getByRole('dialog', { name: `Delete OS profile ${name}?` }).getByRole('button', { name: 'Delete profile' }).click();
    await expect(page.getByText('OS profile deleted')).toBeVisible();
    await expect(row).toHaveCount(0);
  } finally {
    await remove(request, name);
  }
});

test('a viewer looks at profiles and cannot write them', async ({ page }) => {
  await signIn(page, VIEWER_TOKEN, '/profiles');
  await expect(page.getByRole('button', { name: 'View ubuntu-24.04' })).toBeVisible();
  await expect(page.getByRole('button', { name: /^New/ })).toHaveCount(0);
});
