// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Administration with sessions: a user-admin makes a local user and binds
// a role in one namespace, the user sees only that namespace, bindings
// that name nobody or the caller are refused, a user-admin without admin
// cannot give or reset more than it holds, a session ends, and a test
// sign-in at a provider shows its result without signing anyone in.

import { type APIRequestContext, type Browser, type Page } from '@playwright/test';
import { CSRF, apiSignIn, currentSession, errorCode, expect, firstSignIn, pageHeader, signOutFromMenu, test, uniqueName, type LocalUser } from './auth';
import { AUTH_URL, TEAM_HOST, TEAM_NAMESPACE } from './env';

test.describe.configure({ mode: 'serial' });

const ESCALATION = 'Refused: this would give access you do not hold yourself.';
const UNKNOWN_USER = 'Refused: there is no such user.';

/** The users page, with the row of name. */
async function userRow(page: Page, name: string) {
  await page.goto('/admin/users');
  const row = page.getByTestId('user-row').and(page.getByRole('row', { name: `User ${name}`, exact: true }));
  await expect(row).toBeVisible();
  return row;
}

/** Fills the role and namespaces of a binding dialog. */
async function chooseRole(dialog: ReturnType<Page['getByRole']>, role: string, namespaces: string | null) {
  await dialog.getByRole('combobox', { name: 'Role' }).selectOption(role);
  if (namespaces === null) {
    await dialog.getByRole('radio', { name: 'All namespaces' }).check();
  } else {
    await dialog.getByRole('radio', { name: 'These namespaces' }).check();
    await dialog.getByLabel('Namespace names').fill(namespaces);
  }
}

/** Makes a local user through the API; returns it with its temporary password. */
async function createUser(admin: APIRequestContext, name: string): Promise<LocalUser> {
  const r = await admin.post('/api/v1/users', { headers: CSRF, data: { name, displayName: `E2E ${name}` } });
  expect(r.status(), `create ${name}`).toBe(201);
  const created = (await r.json()) as { temporaryPassword: string };
  return { name, password: created.temporaryPassword, secret: null };
}

/** A context and page of their own, for a second person in the same browser. */
async function personPage(browser: Browser): Promise<Page> {
  const context = await browser.newContext({ baseURL: AUTH_URL });
  return context.newPage();
}

// The operator made in the first test, for the session test.
let operator: LocalUser | null = null;

test('a user-admin makes a user and binds a role in one namespace; the user sees only that namespace', async ({ adminPage, browser, browserName }) => {
  const name = uniqueName('e2e-op', browserName);
  await adminPage.goto('/admin/users');
  await adminPage.getByRole('button', { name: 'New local user' }).click();
  const create = adminPage.getByRole('dialog', { name: 'New local user' });
  await create.getByLabel('User name').fill(name);
  await create.getByLabel('Display name').fill('E2E operator');
  await create.getByRole('button', { name: 'Create user' }).click();

  const shown = adminPage.getByRole('dialog', { name: `User ${name} created` });
  const temporary = ((await shown.getByTestId('temporary-password').textContent()) ?? '').trim();
  expect(temporary).not.toBe('');
  await shown.getByRole('button', { name: 'Grant a role…' }).click();

  const grant = adminPage.getByRole('dialog', { name: 'Grant a role' });
  await expect(grant.getByLabel('Subject 1 name')).toHaveValue(name);
  await chooseRole(grant, 'operator', 'default');
  await grant.getByRole('button', { name: 'Create binding' }).click();
  await expect(grant).toBeHidden();

  await adminPage.goto('/admin/role-bindings');
  await expect(adminPage.getByTestId('binding-row').filter({ hasText: name })).toContainText('operator');

  // The user signs in for the first time in a browser of their own.
  const page = await personPage(browser);
  const { user } = await firstSignIn(page, { name, password: temporary, secret: null });
  operator = user;
  await expect(page.getByTestId('role-badge')).toHaveText('operator');
  await expect(page.getByRole('link', { name: 'Administration' })).toHaveCount(0);
  // Bound in default alone, the user reads one namespace: the UI shows none.
  await expect(page.getByRole('combobox', { name: 'Namespace' })).toHaveCount(0);

  const hosts = await page.request.get('/api/v1/hosts', { headers: await pageHeader(page) });
  expect(hosts.status()).toBe(200);
  const items = ((await hosts.json()) as { items: { namespace: string }[] }).items;
  expect(items.length).toBeGreaterThan(0);
  expect(items.filter((h) => h.namespace !== 'default')).toEqual([]);

  // A host of team-b, by its name the admin reads, is not there for the operator.
  const teamHosts = await adminPage.request.get(`/api/v1/hosts?namespace=${TEAM_NAMESPACE}`);
  const teamHost = ((await teamHosts.json()) as { items: { name: string; serverName?: string }[] }).items.find((h) => h.serverName === TEAM_HOST);
  expect(teamHost, `${TEAM_HOST} in ${TEAM_NAMESPACE}`).toBeDefined();
  const denied = await page.request.get(`/api/v1/hosts/${TEAM_NAMESPACE}/${teamHost!.name}`, { headers: await pageHeader(page) });
  expect([403, 404]).toContain(denied.status());
  await page.goto('/hosts');
  await expect(page.getByText(TEAM_HOST)).toHaveCount(0);

  // Access administration is refused too.
  const users = await page.request.get('/api/v1/users', { headers: await pageHeader(page) });
  expect(users.status()).toBe(403);
  await signOutFromMenu(page);
  await page.context().close();
});

test('a binding that names no user, or the caller, is refused', async ({ adminPage, browserName }) => {
  await adminPage.goto('/admin/role-bindings');
  await adminPage.getByRole('button', { name: 'New binding' }).click();
  const dialog = adminPage.getByRole('dialog', { name: 'New role binding' });
  await chooseRole(dialog, 'viewer', 'default');
  await dialog.getByLabel('Subject 1 name').fill(`nobody-${browserName}-x`);
  await dialog.getByRole('button', { name: 'Create binding' }).click();
  await expect(dialog.getByRole('alert').filter({ hasText: UNKNOWN_USER })).toBeVisible();
  await dialog.getByRole('button', { name: 'Cancel' }).click();

  // dev-admins names alice-<browser>: she cannot change it.
  const row = adminPage.getByRole('row', { name: 'Binding dev-admins', exact: true });
  await expect(row.getByRole('button', { name: 'Edit dev-admins' })).toBeDisabled();
  await expect(row.getByRole('button', { name: 'Edit dev-admins' })).toHaveAttribute('title', 'Names you: another user-admin must change it');
  const current = (await (await adminPage.request.get('/api/v1/rolebindings/dev-admins')).json()) as Record<string, unknown>;
  const put = await adminPage.request.put('/api/v1/rolebindings/dev-admins', {
    headers: CSRF,
    data: { role: current.role, namespaces: current.namespaces, subjects: current.subjects, resourceVersion: current.resourceVersion },
  });
  expect(put.status()).toBe(403);
  expect(await errorCode(put)).toBe('self_grant');

  // Its YAML is there to read.
  await row.getByRole('button', { name: 'View YAML of dev-admins' }).click();
  await expect(adminPage.getByRole('dialog', { name: 'YAML of dev-admins' }).getByTestId('binding-yaml')).toContainText('kind: MeshiRoleBinding');
});

test('a user-admin without admin cannot give admin or reset an admin', async ({ adminPage, browser, browserName }) => {
  const name = uniqueName('e2e-ua', browserName);
  const temporary = await createUser(adminPage.request, name);
  const bind = await adminPage.request.post('/api/v1/rolebindings', {
    headers: CSRF,
    data: { name: `${name}-user-admin`, role: 'user-admin', namespaces: ['*'], subjects: [{ kind: 'User', name }] },
  });
  expect(bind.status(), 'user-admin binding').toBe(201);

  const page = await personPage(browser);
  await firstSignIn(page, temporary);
  await expect(page.getByTestId('role-badge')).toHaveText('user-admin');

  await page.goto('/admin/role-bindings');
  await page.getByRole('button', { name: 'New binding' }).click();
  const dialog = page.getByRole('dialog', { name: 'New role binding' });
  await dialog.getByRole('textbox', { name: 'Name', exact: true }).fill(`${name}-admin`);
  await chooseRole(dialog, 'admin', null);
  await dialog.getByLabel('Subject 1 name').fill(`alice-${browserName}`);
  await expect(dialog.getByTestId('binding-warning')).toBeVisible();
  await dialog.getByRole('button', { name: 'Create binding' }).click();
  await expect(dialog.getByRole('alert').filter({ hasText: ESCALATION })).toBeVisible();
  await dialog.getByRole('button', { name: 'Cancel' }).click();

  const alice = await userRow(page, `alice-${browserName}`);
  await alice.getByRole('button', { name: `Actions for alice-${browserName}` }).click();
  await page.getByRole('menuitem', { name: 'Reset password…' }).click();
  const reset = page.getByRole('dialog', { name: `Reset the password of alice-${browserName}?` });
  await reset.getByLabel('Reason').fill('e2e: escalation check');
  await reset.getByRole('button', { name: 'Reset password' }).click();
  await expect(reset.getByRole('alert').filter({ hasText: ESCALATION })).toBeVisible();
  await page.context().close();

  // alice's password still works.
  expect((await currentSession(adminPage, AUTH_URL))?.principal).toBe(`user:alice-${browserName}`);
});

test('a user-admin ends the session of another user', async ({ adminPage, browser }) => {
  test.skip(operator === null, 'needs the user of the first test');
  const page = await personPage(browser);
  await apiSignIn(page.context(), AUTH_URL, operator!);
  expect((await currentSession(page, AUTH_URL))?.principal).toBe(`user:${operator!.name}`);

  await adminPage.goto(`/admin/sessions?user=${encodeURIComponent(operator!.name)}`);
  const row = adminPage.getByTestId('session-row').filter({ hasText: operator!.name });
  await expect(row).toHaveCount(1);
  await row.getByRole('button', { name: new RegExp(`^End session of ${operator!.name} from `) }).click();
  const confirm = adminPage.getByRole('dialog', { name: `End the session of ${operator!.name}?` });
  await confirm.getByRole('button', { name: 'End session' }).click();
  await expect(adminPage.getByText('Session ended')).toBeVisible();
  await expect(row).toHaveCount(0);

  expect(await currentSession(page, AUTH_URL)).toBeNull();
  await page.context().close();
});

test('a test sign-in at a provider shows the result and signs nobody in', async ({ adminPage }) => {
  const before = await currentSession(adminPage, AUTH_URL);
  await adminPage.goto('/admin/identity-providers');
  const card = adminPage.getByTestId('provider-card').and(adminPage.getByLabel('Identity provider Google (fake)', { exact: true }));
  await card.getByRole('link', { name: 'Details and test sign-in of Google (fake)' }).click();
  await expect(adminPage).toHaveURL(/\/admin\/identity-providers\/google$/);

  const popupPromise = adminPage.waitForEvent('popup');
  // The list has such a link for each provider ("Details and test sign-in of
  // …") and may still show when the address has changed.
  await adminPage.getByRole('link', { name: 'Test sign-in', exact: true }).click();
  const popup = await popupPromise;
  await popup.getByRole('button', { name: 'carol', exact: true }).click();
  await popup.waitForURL((u) => u.origin === AUTH_URL && u.pathname === '/admin/identity-providers/google');
  await popup.close();

  await adminPage.getByRole('button', { name: 'Read the test result again' }).click();
  const result = adminPage.getByTestId('test-result');
  await expect(result).toContainText('carol');
  await expect(result).toContainText('No binding matches');

  // The admin's own session is the one it was.
  expect((await currentSession(adminPage, AUTH_URL))?.name).toBe(before?.name);
  const users = (await (await adminPage.request.get('/api/v1/users')).json()) as { items: { name: string }[] };
  expect(users.items.filter((u) => u.name.startsWith('google-carol'))).toEqual([]);
});
