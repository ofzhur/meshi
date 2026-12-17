// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import type { Permission } from '../../api/types';
import type { AuthValue } from '../../auth/auth-context';
import { plural } from '../../lib/format';

/** What the hosts list's selection is for: bulk actions change hosts or run operations on them. */
export const BULK_PERMISSIONS: readonly Permission[] = ['hosts.update', 'hosts.operate'];

/** Anything a host's page or the hosts list lets one do to a host. */
export const HOST_WRITE_PERMISSIONS: readonly Permission[] = ['hosts.operate', 'hosts.update', 'hosts.install', 'hosts.delete'];

/** Anything the accounts page lets one do to an account. */
export const ACCOUNT_WRITE_PERMISSIONS: readonly Permission[] = ['accounts.sync', 'accounts.write'];

/**
 * Says whether a list of one namespace is read-only for a principal who
 * may change things elsewhere: those who may change nothing anywhere see
 * the top bar's badge instead.
 */
export function readOnlyHere(
  auth: Pick<AuthValue, 'can' | 'readOnly'>,
  permissions: readonly Permission[],
  ns: string,
): boolean {
  return ns !== '' && !auth.readOnly && !permissions.some((p) => auth.can(p, ns));
}

/**
 * Says whether the principal holds permission where a list shows
 * objects: in namespace ns, or in at least one namespace when ns is ""
 * (all namespaces).
 */
export function canInList(auth: Pick<AuthValue, 'can' | 'namespacesWith'>, permission: Permission, ns: string): boolean {
  if (ns) return auth.can(permission, ns);
  const grant = auth.namespacesWith(permission);
  return grant.all || grant.names.length > 0;
}

/** Objects split by whether a permission is held in their namespace. */
export interface Split<T> {
  allowed: T[];
  skipped: T[];
  /** The namespaces of the skipped objects, sorted. */
  namespaces: string[];
}

/** Splits items by whether allowed(namespace) holds for each. */
export function splitByNamespace<T extends { namespace: string }>(items: T[], allowed: (ns: string) => boolean): Split<T> {
  const out: Split<T> = { allowed: [], skipped: [], namespaces: [] };
  for (const item of items) {
    if (allowed(item.namespace)) out.allowed.push(item);
    else out.skipped.push(item);
  }
  out.namespaces = [...new Set(out.skipped.map((x) => x.namespace))].sort();
  return out;
}

/**
 * Says which hosts a bulk action leaves out and why, as
 * "1 host skipped: no permission hosts.update in namespace default";
 * without namespaces (one in use) "1 host skipped: no permission
 * hosts.update". null when none.
 */
export function skippedNote(count: number, permission: Permission, namespaces: string[], noun = 'host'): string | null {
  if (count === 0) return null;
  const note = `${plural(count, noun)} skipped: no permission ${permission}`;
  if (namespaces.length === 0) return note;
  const where = namespaces.length === 1 ? `namespace ${namespaces[0] ?? ''}` : `namespaces ${namespaces.join(', ')}`;
  return `${note} in ${where}`;
}
