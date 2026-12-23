// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// A host's own login (docs/hosts.md, "A server with a login of its own"):
// what the host's page says about it, and when it can be set.

import type { Account, HostAcquisition, HostAction, HostDetail, HostLogin, LoginAuth } from '../api/types';
import { isOperationActive } from './status';

/** What a login logs in with, in a sentence. */
const LOGS_IN_WITH: Record<LoginAuth, string> = {
  Password: 'password',
  Key: 'private key',
  AccountKey: "the account's key",
};

/** A host's own login in a line: "this server's own: root, port 22, password". */
export function loginText(l: HostLogin): string {
  return `this server's own: ${l.user}, port ${l.port}, ${LOGS_IN_WITH[l.auth] ?? l.auth}`;
}

/** What the buttons that open the login dialog are for. */
export const LOGIN_HELP = 'The user and the password or key that meshi logs in to this server with';

/** Why the login of a host that its account lost is not set: a person would confirm a stranger's host key. */
export const LOGIN_MISSING = "The account does not list this server any more: its address may be another server's by now";

/** Why a host's login cannot be set now, as the API refuses it; null when it can. */
export function loginProblem(host: HostDetail): string | null {
  return host.phase === 'Missing' ? LOGIN_MISSING : removeLoginProblem(host);
}

/** Why a host's login cannot be removed now, as the API refuses it; null when it can, also of a host that its account lost. */
export function removeLoginProblem(host: HostDetail): string | null {
  return isOperationActive(host.lastOperation?.state) ? 'An operation is running on this host' : null;
}

/**
 * Why meshi has nothing to log in to a server with, and what helps: two
 * sentences, the first without its capital. A login of the server's own
 * helps only where one can be set: by whoever may change the host
 * (canUpdate), and not for an archived host or one that its account lost.
 */
export function noLoginText(host: Pick<HostDetail, 'login' | 'phase'>, canUpdate: boolean): string {
  const settable = canUpdate && host.phase !== 'Archived' && host.phase !== 'Missing';
  // A host's own login is not enough only where it uses a key that the account has not.
  return host.login
    ? `this server's login uses the account's SSH key, and the account has none. ${settable ? 'Change the login, or give' : 'Give'} the account a key.`
    : `the account has no inspection settings (an SSH key or password). ${settable ? 'Set a login for this server, or add' : 'Add'} them in the account's settings.`;
}

/**
 * Whether a password is all that the account has for a server, and meshi
 * keeps it back: it goes only to a server whose host key meshi has recorded,
 * unless the account sends it to a new one too. An inspection fails then
 * without asking the server; the host's own login helps, for which somebody
 * confirms the host key.
 */
export function onlyPasswordKeptBack(host: Pick<HostDetail, 'login' | 'inspection'>, account: Account | undefined): boolean {
  const settings = account?.inspection;
  if (!settings || settings.sshKeySecret || !settings.passwordSet || settings.passwordToNewHostKey) return false;
  return !host.login && !host.inspection?.hostKey;
}

/**
 * What to ask for once a login is saved: an acquisition where the host
 * still needs one, else an inspection. Whoever enters the login of a
 * server that was there before wants to look at it, and takes it or leaves
 * it alone after that.
 */
export function actionAfterLogin({ state, arrival }: Pick<HostAcquisition, 'state' | 'arrival'>): HostAction {
  if (arrival === 'Before') return 'inspect';
  return state === 'waiting' || state === 'failed' || state === 'ruledOut' ? 'acquire' : 'inspect';
}

const KEY_NAMES: [RegExp, string][] = [
  [/ed25519/, 'ED25519'],
  [/ecdsa/, 'ECDSA'],
  [/rsa/, 'RSA'],
];

/** The name of a host key's type as ssh-keygen -l prints it, for whoever compares the two: "ecdsa-sha2-nistp256" is ECDSA. */
export function keyTypeName(keyType: string): string {
  return KEY_NAMES.find(([re]) => re.test(keyType))?.[1] ?? keyType;
}
