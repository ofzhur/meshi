// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it } from 'vitest';
import { ApiClient, ApiError } from '../api/client';
import type { HostLoginInput } from '../api/types';
import { ADMIN_TOKEN, createMockState, handlers, mutations, VIEWER_TOKEN } from './mockApi';
import { OTHER_KEY, SERVER_KEY } from './mockLogin';
import { server } from './server';

// worker-07, whose account has a key; edge-1, whose account has no SSH
// settings; old-box in lab, which its account lost; and an archived one.
const ROBOT = 'robot-main-2345678';
const CLOUD = 'cloud-main-41000002';
const MISSING = 'robot-lab-777001';
const ARCHIVED = 'robot-main-2345601';

const password = (over: Partial<HostLoginInput> = {}): HostLoginInput => ({
  auth: 'Password',
  user: 'root',
  port: 22,
  password: 'example-password-1',
  hostKey: SERVER_KEY,
  ...over,
});

function setup(token = ADMIN_TOKEN) {
  const state = createMockState();
  server.use(...handlers(state));
  return { state, client: new ApiClient({ token, baseUrl: 'http://localhost/api/v1' }) };
}

const refusal = (p: Promise<unknown>) =>
  p.then(
    () => 'not refused',
    (err: unknown) => (err instanceof ApiError ? `${err.status}: ${err.message}` : String(err)),
  );

describe("the mock API's logins", () => {
  it('answers the host key of a port, and what meshi knows of it', async () => {
    const { state, client } = setup();
    expect(await client.readHostKey('default', CLOUD, 22)).toEqual({
      address: '203.0.113.5',
      port: 22,
      hostKey: SERVER_KEY,
      keyType: 'ecdsa-sha2-nistp256',
      known: '',
      problem: '',
    });
    state.logins.ports[`default/${CLOUD}:2222`] = { problem: 'the server refuses connections on port 2222' };
    expect(await client.readHostKey('default', CLOUD, 2222)).toMatchObject({ hostKey: '', problem: 'the server refuses connections on port 2222' });
    await client.setHostLogin('default', CLOUD, password({ hostKey: OTHER_KEY }));
    expect(await client.readHostKey('default', CLOUD, 22)).toMatchObject({ hostKey: SERVER_KEY, known: OTHER_KEY });
    expect(await client.readHostKey('default', CLOUD, 0)).toMatchObject({ port: 22, hostKey: SERVER_KEY });
    expect(await refusal(client.readHostKey('default', CLOUD, -1))).toContain('422: port: must be between 1 and 65535, not -1');
    // It changed nothing.
    expect(mutations(state)).toHaveLength(1);
  });

  it('stores a login without its secret, and lets meshi log in with it until it is removed', async () => {
    const { client } = setup();
    expect(await refusal(client.hostAction('default', CLOUD, { action: 'acquire' }))).toContain(
      '422: action: acquire needs something to log in with: the account has no inspection settings',
    );
    const set = await client.setHostLogin('default', CLOUD, password());
    expect(set.login).toEqual({ auth: 'Password', user: 'root', port: 22, hostKey: SERVER_KEY });
    expect(set.inspectionConfigured).toBe(true);
    expect(JSON.stringify(await client.getHost('default', CLOUD))).not.toContain('example-password-1');
    expect(JSON.stringify(await client.listHosts({}))).not.toContain('hostKey');

    const removed = await client.removeHostLogin('default', CLOUD);
    expect([removed.login, removed.inspectionConfigured]).toEqual([null, false]);
    // No login is no error.
    expect((await client.removeHostLogin('default', CLOUD)).login).toBeNull();
  });

  it('refuses what the API refuses, and leaves the login as it is', async () => {
    const { state, client } = setup();
    const put = (name: string, login: HostLoginInput, ns = 'default') => refusal(client.setHostLogin(ns, name, login));
    expect(await put(CLOUD, { auth: 'Password', user: 'ro ot', port: 70000 })).toMatch(
      /^422: user: .*; port: must be between 1 and 65535.*; password: is required for auth Password; hostKey: is required for auth Password/,
    );
    expect(await put(CLOUD, password({ auth: 'Key' }))).toMatch(/password: does not belong to auth Key; sshPrivateKey: is required for auth Key/);
    expect(await put(CLOUD, password({ hostKey: 'SHA256:short' }))).toContain('422: hostKey: must be a SHA256 fingerprint');
    expect(await put(CLOUD, { auth: 'AccountKey', user: 'root', port: 22 })).toBe(
      "422: auth: the host's login uses the account's key, and the account has none",
    );
    expect(await put(MISSING, password(), 'lab')).toContain("409: old-box is not listed by its account any more, and its address may be another server's by now");
    expect(await put(ARCHIVED, password())).toBe('409: legacy-01 is archived: restore it first');

    await client.setHostLogin('default', ROBOT, { auth: 'AccountKey', user: 'admin', port: 22 });
    await client.hostAction('default', ROBOT, { action: 'inspect' });
    expect(await put(ROBOT, password())).toContain('409: worker-07 has inspect, asked for by');
    expect(await refusal(client.removeHostLogin('default', ROBOT))).toContain('409: worker-07 has inspect');
    expect(state.hosts.filter((h) => h.login).map((h) => [h.name, h.login?.user])).toEqual([[ROBOT, 'admin']]);
  });

  it('is for those who may change the host', async () => {
    const { client } = setup(VIEWER_TOKEN);
    expect(await refusal(client.readHostKey('default', CLOUD, 22))).toMatch(/^403/);
    expect(await refusal(client.setHostLogin('default', CLOUD, password()))).toMatch(/^403/);
    expect(await refusal(client.removeHostLogin('default', CLOUD))).toMatch(/^403/);
  });

  it('archives a host without its login', async () => {
    const { client } = setup();
    await client.setHostLogin('default', ROBOT, password());
    const archived = await client.archiveHost('default', ROBOT, '');
    expect(archived.login).toBeNull();
  });
});
