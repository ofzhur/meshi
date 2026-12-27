// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { createContext, useContext } from 'react';
import { ApiError, type ApiClient } from '../api/client';
import {
  ALL_NAMESPACES,
  ALL_NAMESPACES_ONLY,
  INVENTORY_WRITE_PERMISSIONS,
  PERMISSIONS,
  type AuthMethods,
  type FactorTicket,
  type Info,
  type Permission,
  type PermissionMap,
  type Session,
} from '../api/types';
import type { Factors } from './factor';
import type { NewAppOffer } from './newApp';

export const TOKEN_KEY = 'meshi.token';

/**
 * What this tab sends to prove who it is: a shared token as a bearer token
 * ('token'), the session cookie ('session'), or nothing in auth mode none
 * ('none').
 */
export type CredentialKind = 'token' | 'session' | 'none';

/** Where a principal holds a permission: all namespaces, or the names. */
export interface NamespaceGrant {
  all: boolean;
  /** Sorted; empty when all is true. */
  names: string[];
}

export interface AuthValue {
  client: ApiClient;
  info: Info;
  /** The token in use; null with a session cookie and in auth mode none. */
  token: string | null;
  credential: CredentialKind;
  /**
   * GET /api/v1/session: the principal, the session (null for a token
   * without a session) and the permissions; null when the server has no
   * such route or did not answer, and can() then follows info.role.
   */
  session: Session | null;
  /**
   * Says whether the principal holds permission in namespace. Namespace
   * "" or "*" asks for all namespaces, as access.read and access.manage
   * always do. The API decides anyway: this only hides what would be
   * refused.
   */
  can: (permission: Permission, namespace: string) => boolean;
  /** Where the principal holds permission. */
  namespacesWith: (permission: Permission) => NamespaceGrant;
  /**
   * No permission that changes the inventory, in any namespace. Pages
   * that ask can() for the object at hand do not need it.
   */
  readOnly: boolean;
  /**
   * meshi cannot check sign-ins right now (503 auth_unavailable). The
   * session stays; a banner says so and requests are tried again after
   * Retry-After.
   */
  unavailable: boolean;
  /** Signs out: ends the session at the API too, or forgets the token. */
  signOut: () => void;
  /**
   * The credentials this tab uses no longer hold (a 401 from a request
   * that is not a sign-in, the event stream's included): shows the
   * sign-in page with why, unless this tab signed in again since. A
   * string is shown as it is; an ApiError gives its reason's sentence.
   * In auth mode none it does nothing.
   */
  sessionEnded: (why?: unknown) => void;
  /** The ticket of the person's second factor, and the question for one (factor.ts). */
  factors: Factors;
  /** Reads GET /api/v1/session again (idleExpiresAt before the idle warning); a read, not activity. */
  refreshSession: () => Promise<Session | null>;
}

export const AuthContext = createContext<AuthValue | null>(null);

export function useAuth(): AuthValue {
  const v = useContext(AuthContext);
  if (!v) throw new Error('useAuth outside of AuthProvider');
  return v;
}

export function useApi(): ApiClient {
  return useAuth().client;
}

/** The signin_error a provider sign-in came back with (/?signin_error=<code>&ref=<ref>). */
export interface SignInError {
  /** A code of the API (no_access, restricted, …); the page shows a generic sentence for any it does not know. */
  code: string;
  /** The reference to give an administrator; null unless it is up to 40 letters, digits and "-". */
  ref: string | null;
}

/** What the sign-in page needs: AuthProvider gives it while nobody is signed in. */
export interface SignInValue {
  /**
   * GET /api/v1/auth/methods; null from a server without sign-in sessions,
   * or one that did not answer: the page then asks for a token, as before.
   */
  methods: AuthMethods | null;
  /** Why the last session ended, or null. */
  notice: string | null;
  /** From the address the page was opened with (which loses it); null when none. */
  signInError: SignInError | null;
  /** A client for the sign-in routes: no token, the CSRF header, meshi's cookies. */
  client: ApiClient;
  /**
   * Signs in with a shared token: exchanged for a session when sessions
   * are on (the token is then forgotten), else kept for this tab as
   * before. Rejects with the API's error (401 for a token it does not
   * know).
   */
  signInWithToken: (token: string) => Promise<void>;
  /**
   * A local sign-in step answered next "done": reads the new session and
   * shows the app, with the offer to set up a new authenticator app when the
   * sign-in was with a recovery code, or with the ticket of the code that was
   * part of it.
   */
  signedIn: (newApp?: NewAppOffer | null, factor?: FactorTicket | null) => void;
}

export const SignInContext = createContext<SignInValue | null>(null);

export function useSignIn(): SignInValue {
  const v = useContext(SignInContext);
  if (!v) throw new Error('useSignIn outside of the sign-in page of AuthProvider');
  return v;
}

/** The stored token, if any. */
export function storedToken(): string | null {
  try {
    return window.sessionStorage.getItem(TOKEN_KEY);
  } catch {
    return null;
  }
}

export function storeToken(token: string | null): void {
  try {
    if (token) window.sessionStorage.setItem(TOKEN_KEY, token);
    else window.sessionStorage.removeItem(TOKEN_KEY);
  } catch {
    // Storage is off: the token lasts until the page reloads.
  }
}

const isAllNamespaces = (ns: string) => ns === '' || ns === ALL_NAMESPACES;

/**
 * Says whether perms hold permission in namespace, as the API's
 * Grants.Can: "" or "*" asks for all namespaces, and access.read and
 * access.manage count only where held for all.
 */
export function canIn(perms: PermissionMap, permission: Permission, namespace: string): boolean {
  if (perms[ALL_NAMESPACES]?.includes(permission)) return true;
  if (isAllNamespaces(namespace) || ALL_NAMESPACES_ONLY.includes(permission)) return false;
  return perms[namespace]?.includes(permission) ?? false;
}

/** Where perms hold permission: all namespaces, or the names. */
export function namespacesIn(perms: PermissionMap, permission: Permission): NamespaceGrant {
  if (perms[ALL_NAMESPACES]?.includes(permission)) return { all: true, names: [] };
  if (ALL_NAMESPACES_ONLY.includes(permission)) return { all: false, names: [] };
  const names = Object.keys(perms)
    .filter((ns) => !isAllNamespaces(ns) && perms[ns]?.includes(permission))
    .sort();
  return { all: false, names };
}

/** Says whether perms hold a permission that changes the inventory anywhere. */
export function writesAnywhere(perms: PermissionMap): boolean {
  return INVENTORY_WRITE_PERMISSIONS.some((p) => Object.values(perms).some((list) => list.includes(p)));
}

const ADMIN_PERMISSIONS: Permission[] = ['inventory.read', ...INVENTORY_WRITE_PERMISSIONS];

/**
 * The permissions info implies, for a server without GET /api/v1/session:
 * admin in all namespaces for the admin token and in auth mode none,
 * reading only otherwise.
 */
export function permissionsFromInfo(info: Info): PermissionMap {
  const admin = info.authMode === 'none' || (info.role === 'admin' && !info.readOnly);
  return { [ALL_NAMESPACES]: admin ? ADMIN_PERMISSIONS : ['inventory.read'] };
}

/** Says whether s names a permission. */
export function isPermission(s: string): s is Permission {
  return (PERMISSIONS as readonly string[]).includes(s);
}

/** Why the shared token no longer works. */
export const TOKEN_REFUSED = 'The API did not accept the token any more. Sign in again.';

const SESSION_GONE = 'Your session ended. Sign in again.';

/** The sentences of session_ended's reasons; idle comes with its minutes (idleSentence). */
const ENDED: Record<string, string> = {
  absolute: 'Your session reached its time limit. Sign in again.',
  signed_out: 'You were signed out.',
  revoked: 'Your session was ended. Sign in again.',
  evicted: 'Your session was ended because you signed in more often than meshi keeps sessions for. Sign in again.',
  replaced: 'You signed in again in this browser.',
  user_disabled: 'Your account was disabled.',
  user_deleted: 'Your account was deleted.',
  credentials_changed: 'Your password or two-factor authentication was changed. Sign in again.',
  token_rotated: 'The API token was replaced. Sign in with the new one.',
  key_retired: 'You were signed out: the key of your session was retired. Sign in again.',
  mfa_required: 'Signing in now needs a second factor. Sign in again to set it up.',
};

/** For a tab of an http address without the page value of the session (page.ts). */
const OTHER_PAGE = 'On an http address a sign-in belongs to the tab it was made in. Sign in again in this one.';

/** The sentence for a session that ended after minutes without activity. */
export function idleSentence(minutes: number | null): string {
  if (minutes === null || !Number.isFinite(minutes) || minutes < 1) return 'You were signed out after a time without activity.';
  const m = Math.round(minutes);
  return `You were signed out after ${m} ${m === 1 ? 'minute' : 'minutes'} without activity.`;
}

/** The idle limit of a session, in minutes, from its last answer; null when unknown. */
export function idleMinutes(session: Session | null): number | null {
  const s = session?.session;
  if (!s) return null;
  const ms = Date.parse(s.idleExpiresAt) - Date.parse(s.lastActivityAt);
  return Number.isFinite(ms) && ms > 0 ? ms / 60_000 : null;
}

/**
 * The sentence the sign-in page shows after a session cookie stopped
 * working, from the 401 that said so. idleLimit is the session's idle
 * limit in minutes, when known.
 */
export function sessionEndedNotice(err: unknown, idleLimit: number | null = null): string {
  if (!(err instanceof ApiError)) return SESSION_GONE;
  if (err.code === 'session_ended') {
    if (err.reason === 'idle') return idleLimit === null && err.message ? err.message : idleSentence(idleLimit);
    return ENDED[err.reason] ?? SESSION_GONE;
  }
  if (err.code === 'page_value_required') return OTHER_PAGE;
  if (err.code === 'invalid_session') return 'Your session is not valid any more. Sign in again.';
  return SESSION_GONE;
}

const REF_RE = /^[A-Za-z0-9-]{1,40}$/;

/**
 * Reads signin_error and ref from a query string. The code is kept as
 * sent (up to 64 characters of a code's alphabet, else "unknown"); the
 * page shows a fixed sentence per code and never the code itself.
 */
export function readSignInError(search: string): SignInError | null {
  const p = new URLSearchParams(search);
  const raw = p.get('signin_error');
  if (raw === null) return null;
  const code = /^[a-z0-9_]{1,64}$/.test(raw) ? raw : 'unknown';
  const ref = p.get('ref');
  return { code, ref: ref !== null && REF_RE.test(ref) ? ref : null };
}

/** The query string without signin_error and ref; "" when nothing is left. */
export function withoutSignInError(search: string): string {
  const p = new URLSearchParams(search);
  p.delete('signin_error');
  p.delete('ref');
  const s = p.toString();
  return s ? `?${s}` : '';
}
