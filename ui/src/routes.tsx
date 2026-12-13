// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import type { RouteObject } from 'react-router';
import { AppShell } from './components/layout/AppShell';
import { AccountsPage } from './pages/accounts/AccountsPage';
import { HostPage } from './pages/host/HostPage';
import { HostsPage } from './pages/hosts/HostsPage';
import { HostsRedirect } from './pages/HostsRedirect';
import { NotFoundPage } from './pages/NotFoundPage';

export const routes: RouteObject[] = [
  {
    element: <AppShell />,
    children: [
      { index: true, element: <HostsPage /> },
      { path: 'hosts', element: <HostsRedirect /> },
      { path: 'hosts/:namespace/:name', element: <HostPage /> },
      { path: 'accounts', element: <AccountsPage /> },
      { path: '*', element: <NotFoundPage /> },
    ],
  },
];
