// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Ordinary requests that somebody waits for in front of a terminal. Where no
// answer comes at all, a browser waits for one for minutes, and says nothing.

import { ApiError, errorMessage, isAuthUnavailable } from '../../api/client';
import { endOf, OFFLINE } from '../../terminal/protocol';
import { said } from '../../terminal/said';

/** How long a person waits for one, and how long the page does that only wants to know whether meshi is there. */
export const READ_MS = 10_000;
export const REACH_MS = 5_000;

/** Asks, and takes no answer after ms: then the request is given up, and fails as one that did not reach meshi. */
export async function within<T>(ms: number, ask: (signal: AbortSignal) => Promise<T>): Promise<T> {
  const stop = new AbortController();
  let timer: ReturnType<typeof setTimeout> | undefined;
  const late = new Promise<never>((_, reject) => {
    timer = setTimeout(() => {
      reject(new ApiError(0, 'network', `no answer in ${ms / 1000} seconds`));
      stop.abort();
    }, ms);
  });
  try {
    return await Promise.race([ask(stop.signal), late]);
  } finally {
    clearTimeout(timer);
  }
}

/** Whether a request failed since meshi is not there: a proxy in front of it answers in its place then. */
export function isAway(err: unknown): boolean {
  return err instanceof ApiError && (err.status === 0 || err.status >= 500) && !isAuthUnavailable(err);
}

const offline = said(endOf(OFFLINE));

/** Why a request failed, in a sentence for a person; own is what to say where it reached meshi. */
export function why(err: unknown, own: (err: unknown) => string = errorMessage): string {
  return err instanceof ApiError && err.status === 0 ? `${offline.what} ${offline.more}` : own(err);
}
