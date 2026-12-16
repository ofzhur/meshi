// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Reverse DNS (PTR) entries of a host's addresses, as the API shows them
// in reverseDNS and set-rdns sets them.

import type { HostDetail, PTRRecord } from '../api/types';

/** The longest name, without the trailing dot. */
export const MAX_PTR_NAME = 253;

/**
 * Checks a name for a reverse DNS entry as the API does: a fully
 * qualified host name, with one trailing dot allowed. Returns the name as
 * it is sent (trimmed, without the trailing dot), or the problem.
 */
export function checkPTRName(input: string): { name: string } | { problem: string } {
  const name = input.trim().replace(/\.$/, '');
  if (!name) return { problem: 'Enter a host name, or remove the entry' };
  if (name.length > MAX_PTR_NAME) return { problem: `At most ${MAX_PTR_NAME} characters` };
  const labels = name.split('.');
  if (labels.length < 2) return { problem: 'A fully qualified host name, such as host.example.com' };
  for (const l of labels) {
    if (!l) return { problem: 'No empty part between two dots' };
    if (l.length > 63) return { problem: 'At most 63 characters between two dots' };
    if (!/^[A-Za-z0-9-]+$/.test(l)) return { problem: 'Letters, digits, hyphens and dots only' };
    if (l.startsWith('-') || l.endsWith('-')) return { problem: 'No part starts or ends with a hyphen' };
  }
  if (/^[0-9]+$/.test(labels[labels.length - 1] ?? '')) return { problem: 'Ends in a number: a host name, not an address' };
  return { name };
}

/** Whether two names are the same: DNS names ignore case and a trailing dot. */
export function sameName(a: string, b: string): boolean {
  return a.replace(/\.$/, '').toLowerCase() === b.replace(/\.$/, '').toLowerCase();
}

/**
 * Whether name is the name Hetzner Cloud gives an IPv4 address that has
 * no entry of its own: static.<the address's bytes in reverse>.clients.your-server.de.
 * Removing the entry of such an address changes nothing.
 */
export function isCloudDefaultPTR(address: string, name: string): boolean {
  const bytes = address.split('.');
  if (bytes.length !== 4 || !bytes.every((b) => /^[0-9]{1,3}$/.test(b))) return false;
  return sameName(name, `static.${bytes.map(Number).reverse().join('.')}.clients.your-server.de`);
}

/** The entry of an address; undefined without one. */
export function ptrOf(host: Pick<HostDetail, 'reverseDNS'>, address: string): PTRRecord | undefined {
  return host.reverseDNS.find((e) => e.address === address);
}

/**
 * The entries of a host by where the Server panel shows them: the
 * primary IPv4's, the IPv6 addresses', and the other addresses' (an
 * additional IPv4 address of a Robot server).
 */
export function groupPTRs(host: Pick<HostDetail, 'reverseDNS' | 'ipv4'>): {
  ipv4: PTRRecord | undefined;
  ipv6: PTRRecord[];
  other: PTRRecord[];
} {
  const ipv6: PTRRecord[] = [];
  const other: PTRRecord[] = [];
  for (const e of host.reverseDNS) {
    if (e.address === host.ipv4) continue;
    if (e.address.includes(':')) ipv6.push(e);
    else other.push(e);
  }
  return { ipv4: ptrOf(host, host.ipv4), ipv6, other };
}

/** An address of a host's IPv6 prefix to start a new entry from: "2001:db8:10:7::/64" gives "2001:db8:10:7::1". */
export function firstAddress(prefix: string): string {
  const base = prefix.split('/')[0] ?? '';
  if (!base) return '';
  return base.endsWith('::') ? `${base}1` : base;
}
