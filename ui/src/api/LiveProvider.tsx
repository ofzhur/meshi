// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { useQueryClient } from '@tanstack/react-query';
import { useEffect, useMemo, useState, type ReactNode } from 'react';
import { useAuth } from '../auth/auth-context';
import { LiveConnection } from './live';
import { LiveContext, POLL_INTERVAL_MS, type LiveMode, type LiveValue } from './live-context';

/**
 * Keeps the caches current through the event stream; `enabled` false is
 * for tests, and without `stream` they are read anew now and then. A 401 of
 * the stream ends the session as any request's does; a 503 auth_unavailable
 * keeps it and shows the banner.
 */
export function LiveProvider({ children, enabled = true, stream = true }: { children: ReactNode; enabled?: boolean; stream?: boolean }) {
  const { client } = useAuth();
  const queryClient = useQueryClient();
  const [mode, setMode] = useState<LiveMode>(enabled ? 'connecting' : 'off');

  useEffect(() => {
    if (!enabled) return;
    if (!stream) {
      setMode('polling');
      return;
    }
    setMode('connecting');
    const conn = new LiveConnection({
      client,
      queryClient,
      onMode: setMode,
      // The client's callbacks belong to the sign-in it was made for.
      onUnauthorized: (err) => client.report(err),
      onUnavailable: (err) => client.report(err),
    });
    conn.start();
    return () => conn.stop();
  }, [enabled, stream, client, queryClient]);

  const value = useMemo<LiveValue>(() => ({ mode, pollInterval: mode === 'polling' ? POLL_INTERVAL_MS : false }), [mode]);
  return <LiveContext.Provider value={value}>{children}</LiveContext.Provider>;
}
