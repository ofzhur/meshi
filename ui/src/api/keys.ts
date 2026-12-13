// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import type { HostFilters } from './types';

/** Query keys; the *All keys are prefixes matching every query of a kind. */
export const qk = {
  /** The API's info, by token (auth/AuthProvider): its namespaces come from the accounts and hosts. */
  infoAll: ['info'] as const,
  providerTypes: ['provider-types'] as const,
  summaryAll: ['summary'] as const,
  summary: (namespace: string) => ['summary', namespace] as const,
  hostsAll: ['hosts'] as const,
  hosts: (filters: HostFilters) => ['hosts', filters] as const,
  hostAll: ['host'] as const,
  host: (namespace: string, name: string) => ['host', namespace, name] as const,
  accountsAll: ['accounts'] as const,
  accounts: (namespace: string) => ['accounts', namespace] as const,
};
