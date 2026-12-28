// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import type { RouteObject } from 'react-router';
import { SIGNED_IN_AGAIN } from './auth/factor';
import { AppShell } from './components/layout/AppShell';
import { AccountsPage } from './pages/accounts/AccountsPage';
import { ArchivePage } from './pages/archive/ArchivePage';
import { AdminIndex, AdminLayout } from './pages/admin/AdminLayout';
import { IdentityProviderPage } from './pages/admin/IdentityProviderPage';
import { IdentityProvidersPage } from './pages/admin/IdentityProvidersPage';
import { RoleBindingsPage } from './pages/admin/RoleBindingsPage';
import { RolesPage } from './pages/admin/RolesPage';
import { SessionsPage } from './pages/admin/SessionsPage';
import { SettingsPage } from './pages/admin/SettingsPage';
import { UsersPage } from './pages/admin/UsersPage';
import { HostPage } from './pages/host/HostPage';
import { HostsPage } from './pages/hosts/HostsPage';
import { HostsRedirect } from './pages/HostsRedirect';
import { NotFoundPage } from './pages/NotFoundPage';
import { ProfilesPage } from './pages/profiles/ProfilesPage';
import { SignedInAgainPage } from './pages/SignedInAgainPage';
import { TerminalRoute, TerminalRouteError } from './pages/terminal/TerminalRoute';

export const routes: RouteObject[] = [
  // Where another sign-in at a provider ends that a change was waiting for.
  { path: SIGNED_IN_AGAIN, element: <SignedInAgainPage /> },
  // A tab of its own, which the terminal fills.
  { path: 'hosts/:namespace/:name/terminal', element: <TerminalRoute />, errorElement: <TerminalRouteError /> },
  {
    element: <AppShell />,
    children: [
      { index: true, element: <HostsPage /> },
      { path: 'hosts', element: <HostsRedirect /> },
      { path: 'hosts/:namespace/:name', element: <HostPage /> },
      { path: 'accounts', element: <AccountsPage /> },
      { path: 'profiles', element: <ProfilesPage /> },
      { path: 'archive', element: <ArchivePage /> },
      {
        // Users, role bindings, sessions, identity providers, roles and
        // settings; shown to principals with access.read. A test sign-in
        // comes back to identity-providers/<id>.
        path: 'admin',
        element: <AdminLayout />,
        children: [
          { index: true, element: <AdminIndex /> },
          { path: 'users', element: <UsersPage /> },
          { path: 'role-bindings', element: <RoleBindingsPage /> },
          { path: 'sessions', element: <SessionsPage /> },
          { path: 'identity-providers', element: <IdentityProvidersPage /> },
          { path: 'identity-providers/:id', element: <IdentityProviderPage /> },
          { path: 'roles', element: <RolesPage /> },
          { path: 'settings', element: <SettingsPage /> },
          { path: '*', element: <NotFoundPage /> },
        ],
      },
      { path: '*', element: <NotFoundPage /> },
    ],
  },
];
