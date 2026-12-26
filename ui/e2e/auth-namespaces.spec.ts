// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Roles per namespace: olivia is operator in default and viewer in team-b.
// She acts on hosts in default only, sees team-b without changing it, and
// has no administration.

import { CSRF, expect, olivia, pageHeader, signOutFromMenu, test } from './auth';
import { TEAM_HOST, TEAM_NAMESPACE } from './env';
import { signInAs } from './helpers';

interface Host {
  namespace: string;
  name: string;
  serverName?: string;
}

test('an operator in one namespace and viewer in another acts only where the operator role holds', async ({ page }) => {
  await signInAs(page, olivia());
  await expect(page.getByTestId('role-badge')).toHaveText('operator');
  await expect(page.getByRole('link', { name: 'Administration' })).toHaveCount(0);

  // She reads accounts and hosts in two namespaces: the UI shows them.
  const headers = await pageHeader(page);
  const info = (await (await page.request.get('/api/v1/info', { headers })).json()) as { namespaces: string[]; multiNamespace: boolean };
  expect(info.namespaces).toEqual(expect.arrayContaining(['default', TEAM_NAMESPACE]));
  expect(info.multiNamespace).toBe(true);
  await expect(page.getByRole('combobox', { name: 'Namespace' })).toBeVisible();

  const hosts = ((await (await page.request.get('/api/v1/hosts', { headers })).json()) as { items: Host[] }).items;
  const own = hosts.find((h) => h.namespace === 'default');
  const team = hosts.find((h) => h.namespace === TEAM_NAMESPACE && h.serverName === TEAM_HOST);
  expect(own, 'a host in default').toBeDefined();
  expect(team, `${TEAM_HOST} in ${TEAM_NAMESPACE}`).toBeDefined();

  const refresh = { headers: { ...CSRF, ...headers }, data: { action: 'refresh' } };
  const allowed = await page.request.post(`/api/v1/hosts/default/${own!.name}/actions`, refresh);
  expect(allowed.status(), 'refresh in default').toBe(202);
  const refused = await page.request.post(`/api/v1/hosts/${TEAM_NAMESPACE}/${team!.name}/actions`, refresh);
  expect(refused.status(), `refresh in ${TEAM_NAMESPACE}`).toBe(403);
  expect(((await refused.json()) as { error: { namespace?: string } }).error.namespace).toBe(TEAM_NAMESPACE);

  // The UI shows team-b's hosts to look at.
  await page.goto(`/?namespace=${TEAM_NAMESPACE}`);
  await expect(page.getByText(TEAM_HOST).first()).toBeVisible();
  await signOutFromMenu(page);
});
