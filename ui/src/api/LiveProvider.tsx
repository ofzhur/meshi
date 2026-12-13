// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { useQueryClient } from '@tanstack/react-query';
import { useEffect, useMemo, useRef, useState, type ReactNode } from 'react';
import { useAuth } from '../auth/auth-context';
import { LiveConnection } from './live';
import { LiveContext, POLL_INTERVAL_MS, type LiveMode, type LiveValue } from './live-context';

/** Keeps the caches current through the event stream; `enabled` false is for tests. */
export function LiveProvider({ children, enabled = true }: { children: ReactNode; enabled?: boolean }) {
  const { client, sessionEnded } = useAuth();
  const queryClient = useQueryClient();
  const [mode, setMode] = useState<LiveMode>(enabled ? 'connecting' : 'off');
  const sessionEndedRef = useRef(sessionEnded);
  useEffect(() => {
    sessionEndedRef.current = sessionEnded;
  });

  useEffect(() => {
    if (!enabled) return;
    setMode('connecting');
    const conn = new LiveConnection({
      client,
      queryClient,
      onMode: setMode,
      onUnauthorized: () => sessionEndedRef.current(),
    });
    conn.start();
    return () => conn.stop();
  }, [enabled, client, queryClient]);

  const value = useMemo<LiveValue>(() => ({ mode, pollInterval: mode === 'polling' ? POLL_INTERVAL_MS : false }), [mode]);
  return <LiveContext.Provider value={value}>{children}</LiveContext.Provider>;
}
