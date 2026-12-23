// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// The hosts' own logins in the mock API (mockApi.ts): the host key a
// server shows, and the login that is set, replaced and removed, with the
// API's refusals.

import { http, HttpResponse } from 'msw';
import type { Account, HostDetail, HostKeyAnswer, HostLoginInput, LoginAuth, Operation } from '../api/types';
import { holderText } from '../lib/hold';
import { hostTitle } from '../lib/host';
import { checkPassword, checkPrivateKey } from '../pages/accounts/accountForm';
import { apiError } from './mockAuth';
import type { MockRequests } from './mockProfiles';

/** What a server's SSH port shows: a host key, or why there is none (as the API says it). */
export type MockSSH = { hostKey: string; keyType: string } | { problem: string };

/** The host key of every server that the tests say nothing else about. */
export const SERVER_KEY = 'SHA256:Vx0cQ7mZr2N5tYb8KpLdWf3GhJs6RaEuT9iXoM1vCzA';
/** Another one, as after a reinstall. */
export const OTHER_KEY = 'SHA256:q8TnB4wXe7RkZy2LmVu5HsDg9CfPj3AoQi6WtNx0EbM';

export interface MockLogins {
  /** What the servers' SSH ports show, by "namespace/name:port"; SERVER_KEY (ECDSA) on every other port. */
  ports: Record<string, MockSSH>;
}

export const createMockLogins = (): MockLogins => ({ ports: {} });

/** What the logins' handlers need of the mock API's. */
interface LoginRequests extends MockRequests {
  findHost: (ns: string, name: string) => HostDetail | undefined;
  findAccount: (ns: string, name: string) => Account | undefined;
  /** The operation that is requested of a host or under way on it. */
  busyWith: (h: HostDetail) => Operation | null;
  detail: (h: HostDetail) => HostDetail;
}

/** As v1alpha1.NoLogin: why meshi has nothing to log in to a host's server with; "" when it has something. */
export function noLogin(h: Pick<HostDetail, 'login'>, account: Account | undefined): string {
  const settings = account?.inspection;
  if (h.login) return h.login.auth !== 'AccountKey' || settings?.sshKeySecret ? '' : "the host's login uses the account's key, and the account has none";
  return settings?.sshKeySecret || settings?.passwordSet ? '' : 'the account has no inspection settings (a key or a password for SSH), and the host has no login of its own';
}

/** The key a login must see (v1alpha1.KnownHostKey): the one confirmed for the host's login, else the one recorded. */
export function knownKey(h: HostDetail): string {
  return h.login?.hostKey || h.inspection?.hostKey || '';
}

/** Takes a host's login away, as its removal and an archive do. */
export function dropLogin(h: HostDetail, account: Account | undefined): void {
  if (!h.login) return;
  h.login = null;
  h.inspectionConfigured = noLogin(h, account) === '';
}

const AUTHS: LoginAuth[] = ['AccountKey', 'Password', 'Key'];

/** As the API's checkLogin: all problems at once, none with what was sent. */
function loginProblems(body: Partial<HostLoginInput>): string[] {
  const { auth = 'AccountKey', user = 'root', password = '', sshPrivateKey = '', hostKey = '' } = body;
  const port = body.port || 22;
  const out: string[] = [];
  const add = (field: string, problem: string | null) => void (problem && out.push(`${field}: ${problem}`));
  if (user.length > 64 || /\s/.test(user)) add('user', 'must be 1 to 64 characters without white space and control characters');
  if (port < 1 || port > 65535) add('port', `must be between 1 and 65535, not ${port}`);
  if (hostKey && !/^SHA256:[A-Za-z0-9+/]{43}$/.test(hostKey)) add('hostKey', 'must be a SHA256 fingerprint as ssh-keygen -l shows it (SHA256: and 43 characters)');
  if (!AUTHS.includes(auth)) return [...out, `auth: must be ${AUTHS[0]}, ${AUTHS[1]} or ${AUTHS[2]}`];
  if (auth === 'Password') add('password', password ? checkPassword(password) : 'is required for auth Password');
  else if (password) add('password', `does not belong to auth ${auth}`);
  if (auth === 'Password' && !hostKey) add('hostKey', 'is required for auth Password: a password goes only to a host key that somebody confirmed');
  if (auth === 'Key') add('sshPrivateKey', sshPrivateKey ? checkPrivateKey(sshPrivateKey) : 'is required for auth Key');
  else if (sshPrivateKey) add('sshPrivateKey', `does not belong to auth ${auth}`);
  return out;
}

/** As the API: no login for a server that is not the person's to log in to. */
function strangerRefusal(h: HostDetail): Response | null {
  if (h.archive) return apiError(409, 'conflict', `${hostTitle(h)} is archived: restore it first`);
  if (h.phase === 'Missing') return apiError(409, 'conflict', `${hostTitle(h)} is not listed by its account any more, and its address may be another server's by now`);
  return null;
}

export function loginHandlers(api: string, state: MockLogins, { accept, reads, need, findHost, findAccount, busyWith, detail }: LoginRequests) {
  const busyRefusal = (h: HostDetail) => {
    const op = busyWith(h);
    return op ? apiError(409, 'conflict', `${hostTitle(h)} has ${op.action}, asked for by ${holderText(op.requestedBy)}; wait for it`) : null;
  };
  /** The host of a request whose caller may change it, or the refusal. */
  const hostOf = async (request: Request, params: Record<string, unknown>) => {
    const { denied, body, caller } = await accept(request);
    if (denied) return { refused: denied };
    const h = findHost(String(params.ns), String(params.name));
    if (!h || !reads(caller)(h.namespace)) return { refused: apiError(404, 'not_found', `meshihost ${String(params.ns)}/${String(params.name)} not found`) };
    const refused = need(caller, 'hosts.update', h.namespace);
    return refused ? { refused } : { refused: null, h, body };
  };

  return [
    http.post(`${api}/hosts/:ns/:name/login/host-key`, async ({ request, params }) => {
      const { refused, h, body } = await hostOf(request, params);
      if (refused) return refused;
      const stranger = strangerRefusal(h);
      if (stranger) return stranger;
      const port = (body as { port?: number } | undefined)?.port || 22;
      if (port < 1 || port > 65535) return apiError(422, 'invalid', `port: must be between 1 and 65535, not ${port}`);
      const none = { address: h.ipv4, port, hostKey: '', keyType: '', known: knownKey(h), problem: '' };
      const shows = h.ipv4 ? (state.ports[`${h.namespace}/${h.name}:${port}`] ?? { hostKey: SERVER_KEY, keyType: 'ecdsa-sha2-nistp256' }) : { problem: 'the host has no IPv4 address' };
      return HttpResponse.json({ ...none, ...shows } satisfies HostKeyAnswer);
    }),

    http.put(`${api}/hosts/:ns/:name/login`, async ({ request, params }) => {
      const { refused, h, body: raw } = await hostOf(request, params);
      if (refused) return refused;
      const body = raw as Partial<HostLoginInput>;
      const { auth = 'AccountKey', user = 'root', hostKey = '' } = body;
      const login = { auth, user, port: body.port || 22, hostKey };
      const problems = loginProblems(body);
      const account = findAccount(h.namespace, h.account);
      const no = auth === 'AccountKey' ? noLogin({ login }, account) : '';
      if (no) problems.push(`auth: ${no}`);
      if (problems.length) return apiError(422, 'invalid', problems.join('; '));
      const conflict = strangerRefusal(h) ?? busyRefusal(h);
      if (conflict) return conflict;
      // The whole login: what the one before had is not kept.
      h.login = login;
      h.inspectionConfigured = true;
      return HttpResponse.json(detail(h));
    }),

    http.delete(`${api}/hosts/:ns/:name/login`, async ({ request, params }) => {
      const { refused, h } = await hostOf(request, params);
      if (refused) return refused;
      const busy = h.login ? busyRefusal(h) : null;
      if (busy) return busy;
      dropLogin(h, findAccount(h.namespace, h.account));
      return HttpResponse.json(detail(h));
    }),
  ];
}
