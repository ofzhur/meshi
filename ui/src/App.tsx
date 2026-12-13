// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { QueryClientProvider, type QueryClient } from '@tanstack/react-query';
import { RouterProvider, type createBrowserRouter } from 'react-router';
import { LiveProvider } from './api/LiveProvider';
import { AuthProvider } from './auth/AuthProvider';
import { ToastProvider } from './components/ui/Toast';

export type AppRouter = ReturnType<typeof createBrowserRouter>;

/** The app: queries, toasts, the login gate, live updates and the routes. */
export function App({ queryClient, router, live = true }: { queryClient: QueryClient; router: AppRouter; live?: boolean }) {
  return (
    <QueryClientProvider client={queryClient}>
      <ToastProvider>
        <AuthProvider>
          <LiveProvider enabled={live}>
            <RouterProvider router={router} />
          </LiveProvider>
        </AuthProvider>
      </ToastProvider>
    </QueryClientProvider>
  );
}
