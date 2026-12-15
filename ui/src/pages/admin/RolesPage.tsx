// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { useRoles } from '../../api/admin';
import { PERMISSIONS } from '../../api/types';
import { useMultiNamespace } from '../../lib/namespace';
import { AdminTable, LoadError, RoleBadge, SectionHeader, SkeletonRows, Td, Th } from './parts';
import { PERMISSION_HELP, ROLE_HELP } from './text';

/** The built-in roles and what each permission allows. */
export function RolesPage() {
  const roles = useRoles();
  const items = roles.data?.items ?? [];
  // With one namespace in use, where a role applies goes without saying.
  const multi = useMultiNamespace();
  return (
    <>
      <SectionHeader
        title="Roles"
        description={
          multi
            ? 'meshi has four roles. viewer, operator and admin apply in the namespaces a binding names, or all; user-admin applies to all namespaces and holds no inventory permission. Someone who manages access and runs hosts holds two bindings.'
            : 'meshi has four roles. user-admin holds no inventory permission. Someone who manages access and runs hosts holds two bindings.'
        }
      />
      {roles.error && <LoadError what="roles" error={roles.error} />}
      <AdminTable label="Roles" busy={roles.isPending}>
        <thead>
          <tr>
            <Th>Role</Th>
            <Th>What it allows</Th>
            <Th>Permissions</Th>
            {multi && <Th>Namespaces</Th>}
          </tr>
        </thead>
        <tbody>
          {roles.isPending ? (
            <SkeletonRows columns={multi ? 4 : 3} />
          ) : (
            items.map((r) => (
              <tr key={r.name} className="group/row" data-testid="role-row" aria-label={`Role ${r.name}`}>
                <Td>
                  <RoleBadge role={r.name} />
                </Td>
                <Td className="max-w-96 text-xs">{ROLE_HELP[r.name] ?? ''}</Td>
                <Td>
                  <ul className="flex flex-wrap gap-1" aria-label={`Permissions of ${r.name}`}>
                    {r.permissions.map((p) => (
                      <li key={p} className="rounded bg-surface-2 px-1.5 py-0.5 font-mono text-[11px] text-muted" title={PERMISSION_HELP[p]}>
                        {p}
                      </li>
                    ))}
                  </ul>
                </Td>
                {multi && <Td className="text-xs whitespace-nowrap">{r.allNamespacesOnly ? 'all only' : 'listed or all'}</Td>}
              </tr>
            ))
          )}
        </tbody>
      </AdminTable>

      <AdminTable label="Permissions">
        <thead>
          <tr>
            <Th>Permission</Th>
            <Th>Allows</Th>
          </tr>
        </thead>
        <tbody>
          {PERMISSIONS.map((p) => (
            <tr key={p} className="group/row">
              <Td className="font-mono text-xs whitespace-nowrap">{p}</Td>
              <Td className="text-xs">{PERMISSION_HELP[p]}</Td>
            </tr>
          ))}
        </tbody>
      </AdminTable>
    </>
  );
}
