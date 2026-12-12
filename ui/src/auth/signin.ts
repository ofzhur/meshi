// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Helpers of the sign-in page: where a provider sign-in returns to, the
// provider this tab started a sign-in with, and the link to publicURL.

import type { AuthMethods, ProviderButton } from '../api/types';
import { withoutSignInError } from './auth-context';

/** sessionStorage: the ID of the provider whose button this tab chose last. */
export const PROVIDER_KEY = 'meshi.signin.provider';

/** The longest return path meshi takes (design 8.9). */
const MAX_RETURN = 512;

/**
 * The path a provider sign-in comes back to: this page, without
 * signin_error. meshi checks it again; anything odd becomes "/".
 */
export function returnPath(loc: Pick<Location, 'pathname' | 'search'> = window.location): string {
  const path = loc.pathname + withoutSignInError(loc.search);
  if (!path.startsWith('/') || path.startsWith('//') || path.includes('\\') || path.length > MAX_RETURN) return '/';
  return path;
}

/**
 * The link of a provider's button with the return path, or null for a
 * loginURL that is not a path on meshi: the page never sends anyone
 * elsewhere.
 */
export function providerHref(loginURL: string, ret: string): string | null {
  if (!loginURL.startsWith('/') || loginURL.startsWith('//') || loginURL.includes('\\')) return null;
  return `${loginURL}${loginURL.includes('?') ? '&' : '?'}return=${encodeURIComponent(ret)}`;
}

/** Remembers the provider of a sign-in this tab starts, to name it if the sign-in fails. */
export function rememberProvider(id: string): void {
  try {
    window.sessionStorage.setItem(PROVIDER_KEY, id);
  } catch {
    // Storage is off: a failure then names no provider.
  }
}

/** The provider this tab started a sign-in with; null when unknown or no longer offered. */
export function rememberedProvider(providers: readonly ProviderButton[] | undefined): ProviderButton | null {
  let id: string | null = null;
  try {
    id = window.sessionStorage.getItem(PROVIDER_KEY);
  } catch {
    return null;
  }
  return (id && providers?.find((p) => p.id === id)) || null;
}

/** Forgets the provider of the last sign-in: the page named it, or had no error to name it in. */
export function forgetRememberedProvider(): void {
  try {
    window.sessionStorage.removeItem(PROVIDER_KEY);
  } catch {
    // Storage is off: there is nothing to forget.
  }
}

/**
 * meshi's address for sign-in with an account, when this page is on
 * another host (a port-forward, say): publicURL as an http(s) URL, else
 * null.
 */
export function otherHostURL(methods: AuthMethods | null): URL | null {
  if (!methods || methods.sessions || !methods.publicURL) return null;
  try {
    const u = new URL(methods.publicURL);
    return u.protocol === 'https:' || u.protocol === 'http:' ? u : null;
  } catch {
    return null;
  }
}
