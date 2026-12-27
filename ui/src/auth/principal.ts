// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// How the shell names the signed-in principal: the name, the initials,
// how they signed in, and the roles per namespace.

import {
  ALL_NAMESPACES,
  ROLES,
  type PrincipalInfo,
  type ProviderButton,
  type RoleGrant,
  type SessionInfo,
  type SignInMethod,
} from '../api/types';

/** The name to show: the display name, else the user name, else the principal's name without its kind. */
export function principalName(p: PrincipalInfo): string {
  const shown = p.displayName?.trim() || p.user?.trim();
  if (shown) return shown;
  const i = p.name.indexOf(':');
  return i >= 0 ? p.name.slice(i + 1) : p.name;
}

/** Up to two letters for the avatar: "Alice Example" -> "AE", "bob" -> "B". */
export function initials(name: string): string {
  const words = name
    .split(/[\s._@-]+/u)
    .map((w) => w.trim())
    .filter(Boolean);
  const letters = words.slice(0, 2).map((w) => Array.from(w)[0] ?? '');
  return letters.join('').toUpperCase() || '?';
}

/** The role of a shared token's principal ("token:admin" -> "admin"); null for others. */
export function tokenRole(p: Pick<PrincipalInfo, 'name' | 'kind'>): string | null {
  if (p.kind !== 'Token') return null;
  const i = p.name.indexOf(':');
  return i >= 0 ? p.name.slice(i + 1) : null;
}

/** What a shared token is; role is admin or viewer. */
export function sharedTokenText(role: string | null): string {
  return `This is the shared ${role ? `${role} ` : ''}token: no name, no second factor.`;
}

/** A provider's display name from the sign-in methods; the ID when it is not listed. */
export function providerName(id: string | undefined, providers: readonly ProviderButton[] | undefined): string | null {
  if (!id) return null;
  return providers?.find((p) => p.id === id)?.displayName ?? id;
}

/**
 * How someone signed in, as the user menu and the sessions list say it:
 * "Signed in with Google", "Local user", "API token (admin)".
 */
export function methodLabel(
  s: { method: SignInMethod; provider?: string },
  providers: readonly ProviderButton[] | undefined,
  role?: string | null,
): string {
  switch (s.method) {
    case 'local':
      return 'Local user';
    case 'oidc':
    case 'github':
      return `Signed in with ${providerName(s.provider, providers) ?? (s.method === 'github' ? 'GitHub' : 'an identity provider')}`;
    case 'token':
      return role ? `API token (${role})` : 'API token';
    case 'proxy':
      return 'Signed in through a proxy';
    default:
      return 'No sign-in';
  }
}

const roleRank = (r: string) => ROLES.indexOf(r as (typeof ROLES)[number]);

/**
 * The roles per namespace in one line, highest role first:
 * "admin in all namespaces; operator in lab, test". With one namespace
 * in use (multi false), a role in all namespaces is the role alone.
 */
export function rolesSummary(roles: readonly RoleGrant[], multi = true): string {
  if (!roles.length) return 'No role';
  return [...roles]
    .sort((a, b) => roleRank(b.role) - roleRank(a.role))
    .map((g) => {
      const all = g.namespaces.includes(ALL_NAMESPACES) || g.namespaces.length === 0;
      if (all && !multi) return g.role;
      return `${g.role} in ${all ? 'all namespaces' : [...g.namespaces].sort().join(', ')}`;
    })
    .join('; ');
}

/**
 * Says whether s is one of the person's own sessions: the current one,
 * or another of the same user. GET /api/v1/sessions answers everyone's
 * sessions to principals with access.read; a shared token's own session
 * is the current one only.
 */
export function isOwnSession(s: SessionInfo, principal: PrincipalInfo | undefined): boolean {
  if (s.current) return true;
  return principal?.kind === 'User' && !!principal.user && s.user === principal.user;
}
