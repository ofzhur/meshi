// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { Navigate, NavLink, Outlet, useLocation } from 'react-router';
import { ALL_NAMESPACES } from '../../api/types';
import { useAuth } from '../../auth/auth-context';
import { useNamespace, withNamespace } from '../../lib/namespace';
import { cn } from '../../lib/util';
import { NoAccess } from './parts';

/** The pages under /admin, in the order of the tabs. */
const ADMIN_TABS = [
  { path: 'users', label: 'Users' },
  { path: 'role-bindings', label: 'Role bindings' },
  { path: 'sessions', label: 'Sessions' },
  { path: 'identity-providers', label: 'Identity providers' },
  { path: 'roles', label: 'Roles' },
  { path: 'settings', label: 'Settings' },
] as const;

/**
 * The administration pages: who may sign in to meshi and what they may
 * do. Shown to principals with access.read; the actions need
 * access.manage.
 */
export function AdminLayout() {
  const { can, credential, session } = useAuth();
  // The namespace the lists showed stays in the URL, so the shell's
  // links lead back to the same lists.
  const [ns] = useNamespace();
  const allowed = can('access.read', ALL_NAMESPACES);
  const token = credential === 'token' || session?.principal.kind === 'Token';

  return (
    <div className="space-y-4">
      <div>
        <h1 className="text-lg font-semibold tracking-tight">Administration</h1>
        <p className="text-xs text-muted">Who may sign in to meshi, and what they may do</p>
      </div>
      {allowed ? (
        <>
          <nav aria-label="Administration" className="-mb-px flex flex-wrap gap-1 border-b border-border">
            {ADMIN_TABS.map((t) => (
              <NavLink
                key={t.path}
                to={withNamespace(`/admin/${t.path}`, ns)}
                className={({ isActive }) =>
                  cn(
                    '-mb-px border-b-2 px-3 py-2 text-sm font-medium transition-colors',
                    isActive ? 'border-accent text-accent-text' : 'border-transparent text-muted hover:text-fg',
                  )
                }
              >
                {t.label}
              </NavLink>
            ))}
          </nav>
          <div className="space-y-4">
            <Outlet />
          </div>
        </>
      ) : (
        <NoAccess token={token} />
      )}
    </div>
  );
}

/** /admin is the users page: go there keeping the query (?namespace=). */
export function AdminIndex() {
  const { search } = useLocation();
  return <Navigate to={`/admin/users${search}`} replace />;
}
