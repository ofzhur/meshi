// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { CircleAlert, LogOut } from 'lucide-react';
import { useState } from 'react';
import { errorMessage } from '../api/client';
import { useAuthMethods, useEndSession, useOwnSessions } from '../api/queries';
import type { SessionInfo } from '../api/types';
import { RelativeTime } from '../components/RelativeTime';
import { Badge } from '../components/ui/Badge';
import { Button } from '../components/ui/Button';
import { Dialog } from '../components/ui/Dialog';
import { Spinner } from '../components/ui/Spinner';
import { formatDateTime } from '../lib/format';
import { useAuth } from './auth-context';
import { isOwnSession, methodLabel, tokenRole } from './principal';

/** "Your sessions": the sessions of the signed-in person, and ending the others. */
export function OwnSessionsDialog({ open, onClose }: { open: boolean; onClose: () => void }) {
  if (!open) return null;
  return (
    <Dialog
      open
      onClose={onClose}
      title="Your sessions"
      description="Where you are signed in to meshi. End a session you do not use any more, or do not know."
      size="lg"
    >
      <SessionList />
    </Dialog>
  );
}

const byNewest = (a: SessionInfo, b: SessionInfo) =>
  Number(b.current) - Number(a.current) || Date.parse(b.createdAt) - Date.parse(a.createdAt);

function SessionList() {
  const { session } = useAuth();
  const sessions = useOwnSessions();
  const methods = useAuthMethods();
  const end = useEndSession();
  const [ending, setEnding] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const providers = methods.data?.identityProviders;
  const role = session ? tokenRole(session.principal) : null;

  if (sessions.isPending) {
    return (
      <p className="flex items-center gap-2 text-sm text-muted" role="status">
        <Spinner /> Loading your sessions…
      </p>
    );
  }
  if (sessions.isError) {
    return (
      <div className="space-y-3 text-sm">
        <p role="alert" className="text-rose-700 dark:text-rose-300">
          The sessions cannot be shown: {errorMessage(sessions.error)}
        </p>
        <Button size="sm" onClick={() => void sessions.refetch()}>
          Try again
        </Button>
      </div>
    );
  }

  const items = sessions.data.items.filter((s) => isOwnSession(s, session?.principal)).sort(byNewest);
  return (
    <div className="space-y-3">
      {error && (
        <p
          role="alert"
          className="flex items-start gap-2 rounded-md bg-rose-50 px-3 py-2 text-xs text-rose-800 dark:bg-rose-500/10 dark:text-rose-300"
        >
          <CircleAlert className="mt-0.5 size-3.5 shrink-0" aria-hidden />
          <span className="min-w-0">{error}</span>
        </p>
      )}
      <ul aria-label="Sessions" className="divide-y divide-border rounded-md border border-border">
        {items.map((s) => (
          <li key={s.name} data-testid="own-session" className="flex flex-wrap items-start gap-x-4 gap-y-2 px-4 py-3">
            <div className="min-w-0 flex-1 space-y-1.5">
              <div className="flex flex-wrap items-center gap-2 text-sm font-medium text-fg">
                {methodLabel(s, providers, s.current ? role : null)}
                {s.current && <Badge tone="accent">This session</Badge>}
              </div>
              <dl className="grid grid-cols-[auto_1fr] gap-x-3 gap-y-0.5 text-xs text-muted sm:grid-cols-[auto_1fr_auto_1fr]">
                <dt>Address</dt>
                <dd className="font-mono text-fg">{s.address || '—'}</dd>
                <dt>Signed in</dt>
                <dd className="text-fg">
                  <RelativeTime time={s.createdAt} />
                </dd>
                <dt>Last activity</dt>
                <dd className="text-fg">
                  <RelativeTime time={s.lastActivityAt} />
                </dd>
                <dt>Ends at the latest</dt>
                <dd className="text-fg">
                  <RelativeTime time={s.expiresAt} />
                </dd>
              </dl>
            </div>
            {!s.current && (
              <Button
                size="sm"
                variant="danger-ghost"
                icon={<LogOut className="size-3.5" aria-hidden />}
                loading={ending === s.name}
                aria-label={`End the session from ${s.address || 'an unknown address'}, signed in ${formatDateTime(s.createdAt)}`}
                onClick={() => {
                  setEnding(s.name);
                  setError(null);
                  end.mutate(s.name, {
                    onError: (err) => setError(`The session was not ended: ${errorMessage(err)}`),
                    onSettled: () => setEnding(null),
                  });
                }}
              >
                End
              </Button>
            )}
          </li>
        ))}
      </ul>
      {items.length === 1 && <p className="text-xs text-muted">You have no other sessions.</p>}
    </div>
  );
}
