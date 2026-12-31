// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// The servers of rescue-demo (env.ts), which really restart: how the specs that
// move them read them, and put them back as they were.

import { expect, type APIRequestContext } from '@playwright/test';
import { ADMIN_TOKEN, RESCUE_ACCOUNT, SPARE, STUBBORN } from './env';

// The server restarts twice, and meshi looks for it every few seconds.
export const RESCUE_TIMEOUT = 150_000;

export const headers = { Authorization: `Bearer ${ADMIN_TOKEN}` };
export const apiOf = (host: typeof SPARE) => `/api/v1/hosts/${host.namespace}/${host.name}`;
export const pageOf = (host: typeof SPARE) => `/hosts/${host.namespace}/${host.name}`;
export const ACCOUNT_API = `/api/v1/accounts/${SPARE.namespace}/${RESCUE_ACCOUNT}`;

/** What these tests read of the host in the API. */
interface HostAnswer {
  phase: string;
  rescue: { state: string; message: string; by: string; clean: boolean | null; returns: string[] } | null;
  disks: { word: string; from: string } | null;
  lastOperation: { id: string; action: string; state: string; requestedBy: string; reason: string } | null;
}

export async function read(request: APIRequestContext, host = SPARE): Promise<HostAnswer> {
  const r = await request.get(apiOf(host), { headers });
  expect(r.ok()).toBe(true);
  return (await r.json()) as HostAnswer;
}

/**
 * Waits until no operation of the host runs, and says how the last one went. With an id it
 * waits for that one: right after the request the API may still show the one before.
 */
export async function ended(request: APIRequestContext, host = SPARE, id?: string) {
  let { lastOperation } = await read(request, host);
  await expect
    .poll(
      async () => {
        ({ lastOperation } = await read(request, host));
        return id === undefined || lastOperation?.id === id ? (lastOperation?.state ?? 'none') : 'not there yet';
      },
      { timeout: RESCUE_TIMEOUT },
    )
    .toMatch(/^(none|Succeeded|Failed|Cancelled)$/);
  return lastOperation && `${lastOperation.action} ${lastOperation.state}`;
}

/** Starts a server from its disks that a try before may have left in the rescue system. */
export async function fromItsDisks(request: APIRequestContext, host = SPARE) {
  await ended(request, host);
  if (!['Ready', 'NoAnswer'].includes((await read(request, host)).rescue?.state ?? '')) return;
  expect((await request.post(`${apiOf(host)}/actions`, { headers, data: { action: 'reset' } })).status()).toBe(202);
  await expect.poll(async () => (await read(request, host)).rescue?.state, { timeout: RESCUE_TIMEOUT }).toBe('NotThere');
  await ended(request, host);
}

/** As nobody ever answered for the account, and nobody decided about the disks of its first server. */
export async function nobodyAnswered(request: APIRequestContext) {
  expect((await request.patch(ACCOUNT_API, { headers, data: { acquisition: { enabled: false, rescue: null } } })).ok()).toBe(true);
  const { decision, resourceVersion } = (await (await request.get(`${apiOf(SPARE)}/disks`, { headers })).json()) as { decision: object | null; resourceVersion: string };
  if (decision) {
    const taken = await request.delete(`${apiOf(SPARE)}/disks/decision?resourceVersion=${encodeURIComponent(resourceVersion)}`, { headers });
    expect(taken.ok()).toBe(true);
  }
  for (const host of [SPARE, STUBBORN]) {
    await expect.poll(async () => (await read(request, host)).phase, { timeout: RESCUE_TIMEOUT }).toBe('Available');
  }
}

/** Has everything on a server's disks erased by the next install, whatever a test before left there; answers the decision's hash. */
export async function eraseDecided(request: APIRequestContext, host = SPARE): Promise<string> {
  // After a look a decision is about what that found; without one, about anything.
  for (const wish of [{ way: 'erase' }, { way: 'erase', allow: 'anything' }]) {
    const planned = await request.post(`${apiOf(host)}/disks/plan`, { headers, data: wish });
    expect(planned.ok()).toBe(true);
    const { hash, resourceVersion } = (await planned.json()) as { hash: string; resourceVersion: string };
    if (!hash) continue;
    const decided = await request.put(`${apiOf(host)}/disks/decision`, { headers, data: { ...wish, hash, resourceVersion, confirm: host.name } });
    expect(decided.status(), await decided.text()).toBe(200);
    return hash;
  }
  throw new Error(`nothing can be decided about the disks of ${host.title}`);
}
