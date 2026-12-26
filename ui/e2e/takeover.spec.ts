// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { expect, test, type APIRequestContext } from '@playwright/test';
import { ADMIN_TOKEN, SHOP_DB, SHOP_WEB, TAKEOVER_ACCOUNT } from './env';
import { filterHosts, signIn } from './helpers';

// Operations run against the dev server's SSH servers in the background.
const OPERATION_TIMEOUT = 45_000;

const headers = { Authorization: `Bearer ${ADMIN_TOKEN}` };
const ACCOUNT_API = `/api/v1/accounts/default/${TAKEOVER_ACCOUNT}`;
const hostAPI = (h: { namespace: string; name: string }) => `/api/v1/hosts/${h.namespace}/${h.name}`;

/** What this test reads of a host in the API. */
interface HostAnswer {
  phase: string;
  acquisition: { state: string; message: string; arrival: string };
  hardware: { source: string } | null;
  hold: object | null;
  lastOperation: { action: string; state: string; requestedBy: string } | null;
  detailsUpdated: string | null;
}

async function read<T>(request: APIRequestContext, path: string): Promise<T> {
  const r = await request.get(path, { headers });
  expect(r.ok()).toBe(true);
  return (await r.json()) as T;
}

/**
 * Has the account meet its servers again as on the first day: acquisition is
 * turned on while meshi knows no host of it. A try that failed may have
 * left them looked at, or left alone.
 */
async function firstDay(request: APIRequestContext) {
  const set = async (data: object) => expect((await request.patch(ACCOUNT_API, { headers, data })).ok()).toBe(true);
  const enabledSince = async () => (await read<{ acquisition: { enabledSince: string | null } | null }>(request, ACCOUNT_API)).acquisition?.enabledSince ?? null;
  await set({ acquisition: { enabled: false } });
  await expect.poll(enabledSince, { timeout: OPERATION_TIMEOUT }).toBeNull();
  // The API says so at once. The sync that turns it off comes after that, and
  // would make a host anew that is gone by then: as one that waits for nobody.
  for (const h of [SHOP_WEB, SHOP_DB]) {
    await expect.poll(async () => (await read<HostAnswer>(request, hostAPI(h))).acquisition.state, { timeout: OPERATION_TIMEOUT }).toBe('notRequired');
  }
  await set({ paused: true });
  for (const h of [SHOP_WEB, SHOP_DB]) {
    if ((await read<HostAnswer>(request, hostAPI(h))).hold) {
      expect((await request.post(`${hostAPI(h)}/actions`, { headers, data: { action: 'release' } })).status()).toBe(202);
      await expect.poll(async () => (await read<HostAnswer>(request, hostAPI(h))).hold, { timeout: OPERATION_TIMEOUT }).toBeNull();
    }
    // meshi refuses it while an operation runs.
    await expect.poll(async () => (await request.delete(hostAPI(h), { headers })).status(), { timeout: OPERATION_TIMEOUT }).toBe(204);
  }
  await set({ paused: false, acquisition: { enabled: true } });
  await expect.poll(enabledSince, { timeout: OPERATION_TIMEOUT }).not.toBeNull();
}

test('servers that were there before wait for a person, who looks at each and takes it or leaves it alone', async ({ page, context, request }) => {
  test.setTimeout(150_000);
  await firstDay(request);
  await context.grantPermissions(['clipboard-read', 'clipboard-write']);
  const asked: string[] = [];
  page.on('request', (r) => {
    if (r.method() === 'POST' && r.url().endsWith('/actions')) asked.push((r.postDataJSON() as { action: string }).action);
  });
  await signIn(page);
  await filterHosts(page, 'Account', TAKEOVER_ACCOUNT);
  const words = page.getByTestId('phase-words');
  await expect(words).toHaveText(['look at it first', 'look at it first'], { timeout: OPERATION_TIMEOUT });
  // meshi read what the ISP says of them, and logged in to neither.
  for (const h of [SHOP_WEB, SHOP_DB]) {
    const host = await read<HostAnswer>(request, hostAPI(h));
    expect(host).toMatchObject({ phase: 'Pending', acquisition: { state: 'waiting', arrival: 'Before' }, lastOperation: { action: 'refresh' } });
    expect(host.hardware?.source).not.toBe('ssh');
  }

  // One does not have the account's key: the page says how to get in all the same.
  const row = (title: string) => page.getByTestId('host-row').filter({ hasText: title });
  await row(SHOP_DB.title).getByRole('link', { name: 'look at it first' }).click();
  await expect(page.getByRole('heading', { level: 1, name: SHOP_DB.title })).toBeVisible();
  const step = page.getByTestId('next-step');
  await expect(step).toBeFocused();
  await expect(step.getByRole('button')).toHaveText(['Inspect', 'Leave alone…']);
  await step.getByRole('button', { name: 'Inspect' }).click();
  const refused = page.getByTestId('refused-inspect');
  await expect(refused.getByText("The server does not take the account's key.")).toBeVisible({ timeout: OPERATION_TIMEOUT });
  await expect(refused).toContainText('/root/.ssh/authorized_keys');
  await expect(refused.getByRole('button', { name: 'Look through the rescue system…' })).toBeEnabled();
  const { publicKey } = (await read<{ ssh: { publicKey: string } }>(request, ACCOUNT_API)).ssh;
  await expect(refused.getByTestId('refused-key')).toHaveText(publicKey);
  await refused.getByRole('button', { name: 'Copy the public key' }).click();
  expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(publicKey);

  // With a login of its own meshi looks at it, and does not take it.
  await refused.getByRole('button', { name: 'Enter login…' }).click();
  const login = page.getByRole('dialog', { name: `Login for ${SHOP_DB.title}` });
  await expect(login.getByTestId('server-key')).toHaveAttribute('data-state', 'new');
  await login.getByRole('textbox', { name: 'Password', exact: true }).fill(SHOP_DB.password);
  await login.getByRole('button', { name: 'Trust this key and log in' }).click();
  await expect(words).toHaveText('looked at: take it or leave it alone', { timeout: OPERATION_TIMEOUT });
  await expect(refused).toHaveCount(0);
  expect(asked).toEqual(['inspect', 'inspect']);
  await expect(step.getByRole('button')).toHaveText(['Acquire', 'Leave alone…']);
  await step.getByRole('button', { name: 'Leave alone…' }).click();
  await page.getByRole('dialog', { name: `Leave ${SHOP_DB.title} alone?` }).getByRole('button', { name: 'Leave it alone' }).click();
  await expect(page.getByTestId('phase-badge')).toHaveText('Held', { timeout: OPERATION_TIMEOUT });
  await expect(step).toHaveCount(0);
  await expect(words).toHaveCount(0);

  // The other lets the key in, and is taken. It has data: somebody decides about that next.
  await page.goBack();
  await row(SHOP_WEB.title).getByRole('link', { name: 'look at it first' }).click();
  await step.getByRole('button', { name: 'Inspect' }).click();
  await expect(words).toHaveText('looked at: take it or leave it alone', { timeout: OPERATION_TIMEOUT });
  await step.getByRole('button', { name: 'Acquire' }).click();
  await expect(words).toHaveText('decide about its disks', { timeout: OPERATION_TIMEOUT });
  await words.click();
  await expect(page.getByTestId('disks-decision')).toBeInViewport();
  expect(asked).toEqual(['inspect', 'inspect', 'hold', 'inspect', 'acquire']);
});
