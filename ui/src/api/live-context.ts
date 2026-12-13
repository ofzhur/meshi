// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { createContext, useContext } from 'react';

/**
 * How the views stay current: the event stream ('live'), being opened
 * ('connecting'), polling because the stream failed ('polling'), or not at
 * all ('off', tests).
 */
export type LiveMode = 'connecting' | 'live' | 'polling' | 'off';

/** How often lists are fetched again while the event stream is down. */
export const POLL_INTERVAL_MS = 15_000;

export interface LiveValue {
  mode: LiveMode;
  /** refetchInterval for queries: a number while polling, else false. */
  pollInterval: number | false;
}

export const LiveContext = createContext<LiveValue>({ mode: 'off', pollInterval: false });

export function useLive(): LiveValue {
  return useContext(LiveContext);
}
