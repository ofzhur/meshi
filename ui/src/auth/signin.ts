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
  return methods && !methods.sessions ? httpURL(methods.publicURL) : null;
}

/**
 * Where a sign-in with an identity provider starts, when this page is on
 * another name of the same machine (localhost for 127.0.0.1): the provider
 * sends the browser back to publicURL only. null when it starts here.
 */
export function providersURL(methods: AuthMethods | null | undefined): URL | null {
  return methods?.sessions && methods.identityProviders.length > 0 ? httpURL(methods.identityProvidersAt) : null;
}

/**
 * Whether a shared token typed into the page becomes a session here. Else the
 * tab keeps it and sends it as a bearer token: without sessions, and at
 * another name of the same machine than publicURL's.
 */
export function tokenBecomesSession(methods: AuthMethods | null | undefined): boolean {
  return methods?.sessions === true && methods.tokenSessions !== false;
}

/**
 * Whether a host name is of the computer it is opened on: localhost, 127.0.0.1
 * or [::1]. An address with one leads whoever opens it to their own machine.
 */
export function ownMachine(hostname: string): boolean {
  return ['localhost', '127.0.0.1', '[::1]'].includes(hostname.toLowerCase());
}

/** The address of a page, as window.location has it. */
export type PageAddress = Pick<Location, 'protocol' | 'hostname' | 'origin'>;

/**
 * Whether what is typed into a page at that address goes through a network in
 * the clear. Nobody signs in with an account there. The page knows it, and
 * meshi does not: a proxy in front may tell it neither the name nor the scheme.
 */
export function inTheClear(at: PageAddress): boolean {
  return at.protocol !== 'https:' && !ownMachine(at.hostname);
}

function httpURL(s: string | undefined): URL | null {
  if (!s) return null;
  try {
    const u = new URL(s);
    return u.protocol === 'https:' || u.protocol === 'http:' ? u : null;
  } catch {
    return null;
  }
}
