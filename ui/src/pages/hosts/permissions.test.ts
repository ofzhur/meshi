// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it } from 'vitest';
import type { PermissionMap } from '../../api/types';
import { canIn, namespacesIn } from '../../auth/auth-context';
import { ACCOUNT_WRITE_PERMISSIONS, canInList, HOST_WRITE_PERMISSIONS, readOnlyHere, skippedNote, splitByNamespace } from './permissions';

/** The parts of useAuth() the helpers use, for a principal holding perms. */
function authOf(perms: PermissionMap) {
  return {
    can: (p: Parameters<typeof canIn>[1], ns: string) => canIn(perms, p, ns),
    namespacesWith: (p: Parameters<typeof namespacesIn>[1]) => namespacesIn(perms, p),
  };
}

// An operator in lab who is a viewer in default.
const OPERATOR_IN_LAB: PermissionMap = {
  lab: ['inventory.read', 'hosts.operate', 'hosts.update', 'accounts.sync', 'hosts.install'],
  default: ['inventory.read'],
};

describe('canInList', () => {
  it('asks the namespace shown', () => {
    const auth = authOf(OPERATOR_IN_LAB);
    expect(canInList(auth, 'hosts.update', 'lab')).toBe(true);
    expect(canInList(auth, 'hosts.update', 'default')).toBe(false);
    expect(canInList(auth, 'hosts.update', 'team-x')).toBe(false);
  });

  it('asks for any namespace when all are shown', () => {
    const auth = authOf(OPERATOR_IN_LAB);
    expect(canInList(auth, 'hosts.update', '')).toBe(true);
    expect(canInList(auth, 'accounts.write', '')).toBe(false);
    expect(canInList(authOf({ '*': ['inventory.read', 'accounts.write'] }), 'accounts.write', '')).toBe(true);
    expect(canInList(authOf({ '*': ['inventory.read'] }), 'hosts.operate', '')).toBe(false);
  });
});

describe('splitByNamespace', () => {
  it('keeps the order and lists the namespaces left out once, sorted', () => {
    const items = [
      { namespace: 'lab', name: 'a' },
      { namespace: 'team-b', name: 'b' },
      { namespace: 'default', name: 'c' },
      { namespace: 'team-b', name: 'd' },
      { namespace: 'lab', name: 'e' },
    ];
    const split = splitByNamespace(items, (ns) => ns === 'lab');
    expect(split.allowed.map((x) => x.name)).toEqual(['a', 'e']);
    expect(split.skipped.map((x) => x.name)).toEqual(['b', 'c', 'd']);
    expect(split.namespaces).toEqual(['default', 'team-b']);
  });

  it('skips nothing when the permission is held everywhere', () => {
    const split = splitByNamespace([{ namespace: 'lab' }, { namespace: 'default' }], () => true);
    expect(split.skipped).toEqual([]);
    expect(split.namespaces).toEqual([]);
  });
});

describe('skippedNote', () => {
  it('names the permission and where it is missing', () => {
    expect(skippedNote(0, 'hosts.update', [])).toBeNull();
    expect(skippedNote(1, 'hosts.update', ['default'])).toBe('1 host skipped: no permission hosts.update in namespace default');
    expect(skippedNote(3, 'hosts.operate', ['default', 'team-b'])).toBe(
      '3 hosts skipped: no permission hosts.operate in namespaces default, team-b',
    );
    expect(skippedNote(2, 'hosts.force', ['lab'], 'claimed host')).toBe(
      '2 claimed hosts skipped: no permission hosts.force in namespace lab',
    );
  });

  it('names no namespace without namespaces (one in use)', () => {
    expect(skippedNote(1, 'hosts.update', [])).toBe('1 host skipped: no permission hosts.update');
  });
});

describe('readOnlyHere', () => {
  const auth = { ...authOf(OPERATOR_IN_LAB), readOnly: false };

  it('marks one namespace without a permission that changes its objects', () => {
    expect(readOnlyHere(auth, HOST_WRITE_PERMISSIONS, 'default')).toBe(true);
    expect(readOnlyHere(auth, HOST_WRITE_PERMISSIONS, 'lab')).toBe(false);
    // Sync now is enough on the accounts page.
    expect(readOnlyHere(auth, ACCOUNT_WRITE_PERMISSIONS, 'lab')).toBe(false);
    expect(readOnlyHere(auth, ACCOUNT_WRITE_PERMISSIONS, 'default')).toBe(true);
  });

  it('leaves all namespaces, and principals who may change nothing anywhere, to the top bar', () => {
    expect(readOnlyHere(auth, HOST_WRITE_PERMISSIONS, '')).toBe(false);
    expect(readOnlyHere({ ...authOf({ '*': ['inventory.read'] }), readOnly: true }, HOST_WRITE_PERMISSIONS, 'default')).toBe(false);
  });
});
