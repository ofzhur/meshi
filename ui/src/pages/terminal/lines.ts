// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import type { ReactNode } from 'react';
import type { Account, HostDetail, HostSSH } from '../../api/types';
import { heldText } from '../../lib/hold';
import { changedLoginText } from '../../lib/ssh';

/** A host that has a login for terminals. */
export type SSHHost = HostDetail & { ssh: HostSSH };

/** The time of a day as the person's clock says it, with the day where that is another one. */
export function clockText(at: number, now: number = Date.now()): string {
  const d = new Date(at);
  if (Number.isNaN(d.getTime())) return '';
  const time = d.toLocaleTimeString(undefined, { hour: '2-digit', minute: '2-digit' });
  if (d.toDateString() === new Date(now).toDateString()) return time;
  return `${time} on ${d.toLocaleDateString(undefined, { day: 'numeric', month: 'short' })}`;
}

/** What meshi logs in with, after "Logs in as root …, ". */
export function loginWith(host: SSHHost, account: Account | undefined): string {
  if (host.ssh.whose === 'host') {
    switch (host.login?.auth) {
      case 'Password':
        return 'with the password of this login';
      case 'Key':
        return 'with the key of this login';
    }
    return "with the account's key";
  }
  if (host.ssh.whose === 'account' && account?.inspection && !account.inspection.sshKeySecret) return "with the account's password";
  return "with the account's key";
}

export interface Line {
  key: string;
  text: ReactNode;
  /** Something to think about before one goes on. */
  weighs: boolean;
}

/** What the page says of a server beside where it logs in: the design's table. */
export function linesOf(host: SSHHost, now: number = Date.now()): Line[] {
  const { ssh } = host;
  const lines: Line[] = [];
  const add = (key: string, text: ReactNode, weighs = false) => void lines.push({ key, text, weighs });
  if (ssh.whose === 'rescue') {
    add('rescue', 'This is the rescue system. It is gone at the next restart; the disks are the real ones. Unmount what you mounted.', true);
  }
  if (ssh.whose === 'host') add('own-login', 'This host has a login of its own, set by whoever may change hosts.');
  if (ssh.whose === 'installed') {
    add('installed', `meshi logs in as ${ssh.user}, the administrator of this install. Where the install gave this user sudo, it asks for no password.`);
  }
  const changed = changedLoginText(ssh);
  if (changed) add('changed', changed, true);
  if (host.hold) add('held', `${heldText(host)}.${host.hold.note ? ` “${host.hold.note}”` : ''}`, true);
  if (host.power === 'off') {
    // The power comes with each sync, as lastSeen does. The other details have a time of their own.
    const at = clockText(Date.parse(host.lastSeen ?? ''), now);
    // In some languages a time ends with a full stop: 2:02 p.m.
    add('off', `meshi last saw this server off${at && ` at ${at}`}${at.endsWith('.') ? '' : '.'}`);
  }
  return lines;
}

/** Where a terminal is: what was opened, and stays on the screen as long as it does. */
export interface Target {
  title: string;
  user: string;
  address: string;
  port: number;
}

/** What asks for more time: the terminal then lasts so long from that moment. */
export function moreLabel(lasts: number): string {
  // This computer's clock and meshi's may differ by some minutes.
  const minutes = lasts < 15 * 60_000 ? Math.round(lasts / 60_000) : 5 * Math.round(lasts / 300_000);
  if (minutes === 60) return 'Extend to 1 hour';
  if (minutes >= 60 && minutes % 60 === 0) return `Extend to ${minutes / 60} hours`;
  return minutes > 0 ? `Extend to ${minutes} minutes` : 'More time';
}
