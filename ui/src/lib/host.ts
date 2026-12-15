// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// How the UI names a host. The object's name, <account>-<server ID>,
// never changes and is unique in its namespace; the server's name at the
// ISP is what people know, but it may be empty, repeat across accounts or
// change at the ISP. So the server's name is the title, and the object's
// name (with the namespace) identifies the host: in links, keys, paths
// and type-to-confirm.

import type { Host } from '../api/types';

/** The fields a host's title comes from. */
export type HostNames = Pick<Host, 'namespace' | 'name' | 'serverName'>;

/**
 * The name a host is shown by: its server's name, or the object's name
 * where the server's name is empty.
 */
export function hostTitle(h: Pick<HostNames, 'name' | 'serverName'>): string {
  return h.serverName || h.name;
}

/** Whether the object's name differs from the title, and is shown beside it. */
export function showsObjectName(h: Pick<HostNames, 'name' | 'serverName'>): boolean {
  return hostTitle(h) !== h.name;
}

/**
 * The title and, where it differs, the object's name: "worker-07
 * (robot-main-2345678)". For labels that must tell hosts apart.
 */
export function hostLabel(h: Pick<HostNames, 'name' | 'serverName'>): string {
  return showsObjectName(h) ? `${hostTitle(h)} (${h.name})` : h.name;
}

const compare = (a: string, b: string): number => (a < b ? -1 : a > b ? 1 : 0);

/** Orders hosts by title, ignoring case, then by object name. */
export function compareHostTitles(a: HostNames, b: HostNames): number {
  return compare(hostTitle(a).toLowerCase(), hostTitle(b).toLowerCase()) || compare(a.name, b.name);
}

/**
 * The API's order of the hosts list: by namespace, then by title,
 * ignoring case, then by object name.
 */
export function compareHosts(a: HostNames, b: HostNames): number {
  return compare(a.namespace, b.namespace) || compareHostTitles(a, b);
}
