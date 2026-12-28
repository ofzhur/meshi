// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Whether the button Terminal of a host's page led here. Only then a terminal
// opens without another click: the page of a terminal has an address, and any
// other site can lead a browser there while somebody types. What they type is not
// meant for a server then. So the button leaves a mark in the browser's storage,
// which no other site can write. It holds the name of the host and the time, is
// good for one page, and only for some seconds.

import { loadLocal, saveLocal } from '../lib/util';

const KEY = 'meshi.terminal';
/** A new tab is there sooner, with the slowest network that anybody waits for. */
const GOOD_FOR_MS = 30_000;

/** The button was pressed for host (namespace/name). */
export function press(host: string): void {
  saveLocal(KEY, { host, at: Date.now() });
}

/** The host for which it was pressed just now; "" for none. */
export function pressedFor(): string {
  const mark = loadLocal<{ host?: unknown; at?: unknown } | null>(KEY, null);
  if (typeof mark?.host !== 'string' || typeof mark.at !== 'number') return '';
  const ago = Date.now() - mark.at;
  return ago >= 0 && ago <= GOOD_FOR_MS ? mark.host : '';
}

/** The next page is another one's. */
export function forgetPress(): void {
  try {
    window.localStorage.removeItem(KEY);
  } catch {
    // Without a storage there was no mark either.
  }
}
