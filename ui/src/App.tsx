// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { QueryClientProvider, type QueryClient } from '@tanstack/react-query';
import { useCallback, useSyncExternalStore } from 'react';
import { matchPath, RouterProvider, type createBrowserRouter } from 'react-router';
import { LiveProvider } from './api/LiveProvider';
import { AuthProvider } from './auth/AuthProvider';
import { ToastProvider } from './components/ui/Toast';

export type AppRouter = ReturnType<typeof createBrowserRouter>;

/**
 * The app: queries, toasts, the login gate, live updates and the routes. The page
 * of a terminal has no event stream: without HTTP/2 a browser has six connections
 * to meshi for all its tabs together, a stream holds one for as long as its tab is
 * open, and people have many terminals open.
 */
export function App({ queryClient, router, live = true }: { queryClient: QueryClient; router: AppRouter; live?: boolean }) {
  const subscribe = useCallback((moved: () => void) => router.subscribe(moved), [router]);
  const path = useSyncExternalStore(subscribe, () => router.state.location.pathname);
  const terminal = matchPath('/hosts/:namespace/:name/terminal', path) !== null;
  return (
    <QueryClientProvider client={queryClient}>
      <ToastProvider>
        <AuthProvider>
          <LiveProvider enabled={live} stream={!terminal}>
            <RouterProvider router={router} />
          </LiveProvider>
        </AuthProvider>
      </ToastProvider>
    </QueryClientProvider>
  );
}
