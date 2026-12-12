// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// The fake API answers as the real one for permissions per namespace:
// page tests rely on it.

import { describe, expect, it } from 'vitest';
import { ApiClient } from '../api/client';
import { createMockState, handlers } from './mockApi';
import { ADMIN_TOKEN, permissionsOf, sessionMethods, signInAs } from './mockAuth';
import { server } from './server';

const BASE = 'http://localhost/api/v1';

function asUser(name: string) {
  const state = createMockState();
  state.auth.methods = sessionMethods();
  signInAs(state.auth, name);
  server.use(...handlers(state));
  return { state, api: new ApiClient({ token: null, baseUrl: BASE }) };
}

describe('the mock API', () => {
  it('computes permissions as the API: "*" for all namespaces, user-admin only there', () => {
    expect(
      permissionsOf([
        { role: 'operator', namespaces: ['lab'] },
        { role: 'viewer', namespaces: ['default', 'lab'] },
        { role: 'user-admin', namespaces: ['*'] },
      ]),
    ).toEqual({
      '*': ['access.read', 'access.manage'],
      lab: ['inventory.read', 'hosts.operate', 'hosts.update', 'accounts.sync'],
      default: ['inventory.read'],
    });
  });

  it('lets an operator of lab act in lab only, and shows nothing of other namespaces', async () => {
    const { api } = asUser('otto');
    const lab = (await api.listHosts({ namespace: 'lab' })).items[0]!;
    const def = (await api.listHosts({ namespace: 'default' })).items[0]!;
    await expect(api.hostAction(lab.namespace, lab.name, { action: 'refresh' })).resolves.toMatchObject({
      operation: { requestedBy: 'user:otto' },
    });
    await expect(api.hostAction(lab.namespace, lab.name, { action: 'reboot', force: true })).rejects.toMatchObject({
      status: 403,
      permission: 'hosts.force',
      namespace: 'lab',
    });
    await expect(api.patchHost(def.namespace, def.name, { maintenance: true })).rejects.toMatchObject({
      status: 403,
      permission: 'hosts.update',
      namespace: 'default',
    });
    const info = await api.info();
    expect(info).toMatchObject({ role: 'operator', readOnly: false, principal: { name: 'user:otto' }, auth: { sessions: true } });
  });

  it('answers 404 for namespaces the caller may not read', async () => {
    const { state, api } = asUser('carol');
    const h = state.hosts[0]!;
    await expect(api.getHost(h.namespace, h.name)).rejects.toMatchObject({ status: 404 });
    expect((await api.listHosts({})).items).toEqual([]);
    expect((await api.info()).namespaces).toEqual([]);
  });

  it('refuses writes without X-Meshi-CSRF unless they carry a bearer token', async () => {
    const { state } = asUser('alice');
    const h = state.hosts[0]!;
    const url = `${BASE}/hosts/${h.namespace}/${h.name}`;
    const init = { method: 'PATCH', body: '{"description":"x"}', headers: { 'Content-Type': 'application/json' } };
    const cookie = await fetch(url, init);
    expect(cookie.status).toBe(403);
    expect(await cookie.json()).toMatchObject({ error: { code: 'csrf_header_missing' } });
    const bearer = await fetch(url, { ...init, headers: { ...init.headers, Authorization: `Bearer ${ADMIN_TOKEN}` } });
    expect(bearer.status).toBe(200);
    expect(state.auth.withoutCsrf.map((r) => r.method)).toEqual(['PATCH', 'PATCH']);
  });
});
