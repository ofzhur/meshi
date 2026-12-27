// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { lazy, Suspense } from 'react';
import { useRouteError } from 'react-router';
import { Mascot } from '../../components/Mascot';
import { Button } from '../../components/ui/Button';
import { EmptyState } from '../../components/ui/misc';
import { Spinner } from '../../components/ui/Spinner';

// The terminal's library is larger than all that a list of hosts needs: only
// whoever opens a terminal loads it.
const TerminalPage = lazy(() => import('./TerminalPage'));

export function TerminalRoute() {
  return (
    <Suspense
      fallback={
        <p role="status" className="flex min-h-screen items-center justify-center gap-2 text-sm text-muted">
          <Spinner /> One moment…
        </p>
      }
    >
      <TerminalPage />
    </Suspense>
  );
}

/** The page's own part of the UI did not load: after an update of meshi an old tab asks for a file that is gone. */
export function TerminalRouteError() {
  const err = useRouteError();
  return (
    <main className="flex min-h-screen flex-col items-center justify-center">
      <EmptyState
        illustration={<Mascot mood="error" />}
        title="The terminal's page did not load"
        description={`meshi may have been updated since you opened this tab, or cannot be reached now. Reload it. (${err instanceof Error ? err.message : 'no reason given'})`}
        action={
          <Button variant="primary" onClick={() => window.location.reload()}>
            Reload the page
          </Button>
        }
      />
    </main>
  );
}
