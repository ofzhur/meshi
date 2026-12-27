// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// The login that a terminal on a host takes, as the host's page and the
// terminal's own page show it, and the command for whoever has a key of their
// own on the server.

import type { HostDetail, HostSSH } from '../api/types';
import { noLoginText } from './login';
import { hostPath } from './namespace';

/** Where the terminal of a host is: a page of its own. */
export function terminalPath(host: Pick<HostDetail, 'namespace' | 'name'>): string {
  return `${hostPath(host)}/terminal`;
}

/** Whether a host has a terminal to offer: not in the archive, and not in the answer of an older meshi. */
export function hasTerminal(host: Pick<HostDetail, 'ssh' | 'phase'>): host is typeof host & { ssh: HostSSH } {
  return host.phase !== 'Archived' && Boolean(host.ssh);
}

/**
 * What helps where meshi has nothing to log in with and the system there lets in
 * the account's key alone: a password, or the settings of the account without a
 * key, is not what is missing. "" elsewhere.
 */
export function addAccountKey({ terminalProblem, whose }: Pick<HostSSH, 'terminalProblem' | 'whose'>): string {
  return terminalProblem === 'no-login' && (whose === 'rescue' || whose === 'installed') ? "Add an SSH key in the account's settings." : '';
}

/**
 * Why no terminal can open on a host now, for the button that leads to one; null
 * when it leads somewhere: also where the server has no SSH, since the page says
 * what to do then.
 */
export function terminalReason(host: Pick<HostDetail, 'ssh' | 'login' | 'phase'>, canUpdate: boolean): string | null {
  const { terminalProblem: problem = '', terminalMessage: message = '' } = host.ssh ?? {};
  if (problem === '' || problem === 'no-ssh') return null;
  const add = host.ssh ? addAccountKey(host.ssh) : '';
  if (add && message) return `${message} ${add}`;
  if (problem === 'no-login') {
    const why = noLoginText(host, canUpdate);
    return why.charAt(0).toUpperCase() + why.slice(1);
  }
  return message || 'No terminal can open on this server now.';
}

/** A user name that no shell reads as anything else. */
const PLAIN_USER = /^[A-Za-z0-9_][A-Za-z0-9._-]*$/;
/** An IPv4 address: meshi logs in to no other. */
const IPV4 = /^\d{1,3}(\.\d{1,3}){3}$/;

/**
 * The command that logs in where meshi does, for a person with a key of their
 * own there; null where the user's name or the address holds what a shell would
 * read: then there is none to copy.
 */
export function sshCommand(ssh: Pick<HostSSH, 'user' | 'address' | 'port'>): string | null {
  if (!PLAIN_USER.test(ssh.user) || !IPV4.test(ssh.address)) return null;
  return `ssh ${ssh.port === 22 ? '' : `-p ${ssh.port} `}${ssh.user}@${ssh.address}`;
}

/** Prints the fingerprints of a server's host keys, where somebody is on it another way. */
export const HOST_KEY_COMMAND = 'for k in /etc/ssh/ssh_host_*_key.pub; do ssh-keygen -lf "$k"; done';

/** The user, the port and the host key of a login's text ("root 22 SHA256:…"); null for "". */
export function readLogin(login: string): { user: string; port: string; hostKey: string } | null {
  const [user, port, hostKey] = login.split(' ');
  return user && port && hostKey ? { user, port, hostKey } : null;
}

/**
 * What changed of a host's login since somebody confirmed one for a terminal, in
 * a sentence; "" when nobody did, or nothing did. The rescue system has a key of
 * its own at each start: there it says nothing.
 */
export function changedLoginText(ssh: HostSSH): string {
  const was = readLogin(ssh.confirmedLogin ?? '');
  if (!was || ssh.lookedAt || ssh.whose === 'rescue' || ssh.confirmedLogin === ssh.login) return '';
  const now = readLogin(ssh.login);
  if (was.user !== ssh.user || was.port !== String(ssh.port)) {
    return `The login of this host has changed since the last terminal: it was ${was.user}, port ${was.port}.`;
  }
  if (!now) return '';
  return `The host key of this server is another one than at the last terminal: it was ${was.hostKey}. That is right after a reinstall. If nobody reinstalled it, somebody may be in between.`;
}
