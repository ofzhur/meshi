// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import type { DiskWish, HostFilters } from './types';

/** Query keys; the *All keys are prefixes matching every query of a kind. */
export const qk = {
  /** The API's info, by credential (auth/AuthProvider): its namespaces come from the accounts, hosts and OS profiles. */
  infoAll: ['info'] as const,
  /**
   * The info of one sign-in: the token (null with a session cookie or in
   * auth mode none) and the sign-in's number, which changes with every
   * sign-in and sign-out in this tab.
   */
  info: (token: string | null, signIn: number) => ['info', token, signIn] as const,
  /** GET /api/v1/session: the principal, the session and the permissions. */
  sessionAll: ['session'] as const,
  session: (token: string | null, signIn: number) => ['session', token, signIn] as const,
  /** GET /api/v1/auth/methods: what the sign-in page offers. */
  authMethods: ['auth-methods'] as const,
  /** The caller's own sessions. */
  ownSessions: ['own-sessions'] as const,
  providerTypes: ['provider-types'] as const,
  summaryAll: ['summary'] as const,
  summary: (namespace: string) => ['summary', namespace] as const,
  hostsAll: ['hosts'] as const,
  hosts: (filters: HostFilters) => ['hosts', filters] as const,
  hostAll: ['host'] as const,
  host: (namespace: string, name: string) => ['host', namespace, name] as const,
  /**
   * What a look at a host's disks found and what was decided about them;
   * version is the host's word for both (disksVersion), so that another
   * look or decision is read again.
   */
  hostDisks: (namespace: string, name: string, version: string | null) => ['host-disks', namespace, name, version] as const,
  /** Whether a host's data can be kept while its system is replaced, by the copy of what is known of its disks (resourceVersion). */
  keepPlan: (namespace: string, name: string, resourceVersion: string) => ['keep-plan', namespace, name, resourceVersion] as const,
  /** What a wish would do to a host's disks, by what is known of them (version); diskPlansOf is the prefix of all of a host. */
  diskPlansOf: (namespace: string, name: string) => ['disk-plan', namespace, name] as const,
  diskPlan: (namespace: string, name: string, version: string, wish: DiskWish) => ['disk-plan', namespace, name, version, wish] as const,
  /** The host key a host's server shows on a port. */
  serverKey: (namespace: string, name: string, port: number) => ['server-key', namespace, name, port] as const,
  accountsAll: ['accounts'] as const,
  accounts: (namespace: string) => ['accounts', namespace] as const,
  /** The OS profiles of your own. */
  osProfilesAll: ['osprofiles'] as const,
  osProfiles: (namespace: string) => ['osprofiles', namespace] as const,
  /** The list of the published OS profiles, and the file of each. */
  osProfileCatalogue: ['osprofile-catalogue'] as const,
  publishedProfile: (name: string) => ['osprofile-file', name] as const,
};
