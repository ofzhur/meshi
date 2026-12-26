// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// The offer to set up a new authenticator app right after a sign-in with a
// recovery code (NewAppDialog). It stays with the tab until it is taken or
// declined, so that a reload does not lose it: with the last code used there
// is no other way to a new app.

/** sessionStorage: the offer, as JSON. */
export const NEW_APP_KEY = 'meshi.new-app';

/** How long meshi takes the ticket, and then the first code of the app that was begun with it. */
export const STEP_MINUTES = 10;
export const NEW_APP_MS = STEP_MINUTES * 60_000;

/** A moment as the clock beside the page shows it: "14:05" or "2:05 PM". */
export function clockTime(ms: number): string {
  return new Date(ms).toLocaleTimeString(undefined, { hour: 'numeric', minute: '2-digit' });
}

export interface NewAppOffer {
  /** What sets up the app in place of the password and a code. */
  ticket: string;
  /** How many recovery codes are left; null when the server did not say. */
  codesLeft: number | null;
  /** When meshi stops taking the ticket (ms since the epoch). */
  until: number;
}

/** Keeps the offer for this tab; null forgets it. */
export function storeNewApp(offer: NewAppOffer | null): void {
  try {
    if (offer) window.sessionStorage.setItem(NEW_APP_KEY, JSON.stringify(offer));
    else window.sessionStorage.removeItem(NEW_APP_KEY);
  } catch {
    // Storage is off: the account menu has the way with another code.
  }
}

/** The offer this tab keeps; null when there is none, or its time is over. */
export function storedNewApp(now: number = Date.now()): NewAppOffer | null {
  try {
    const o = JSON.parse(window.sessionStorage.getItem(NEW_APP_KEY) ?? 'null') as Partial<NewAppOffer> | null;
    if (!o || typeof o.ticket !== 'string' || typeof o.until !== 'number' || o.until <= now) return null;
    return { ticket: o.ticket, codesLeft: typeof o.codesLeft === 'number' ? o.codesLeft : null, until: o.until };
  } catch {
    return null;
  }
}
