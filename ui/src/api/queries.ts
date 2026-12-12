// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { keepPreviousData, useMutation, useQuery, useQueryClient, type QueryClient } from '@tanstack/react-query';
import { useApi } from '../auth/auth-context';
import { isOperationActive } from '../lib/status';
import { ApiError } from './client';
import { qk } from './keys';
import { useLive } from './live-context';
import type {
  Account,
  AccountCreate,
  AccountList,
  AccountPatch,
  Host,
  HostAction,
  HostDetail,
  HostFilters,
  HostList,
  HostPatch,
  Operation,
} from './types';

/** Retries only what may go through on a second try. */
export function shouldRetry(count: number, err: unknown): boolean {
  if (err instanceof ApiError && err.status >= 400 && err.status < 500) return false;
  return count < 2;
}

export function useProviderTypes() {
  const api = useApi();
  return useQuery({
    queryKey: qk.providerTypes,
    queryFn: ({ signal }) => api.providerTypes(signal),
    staleTime: Infinity,
  });
}

export function useSummary(namespace: string) {
  const api = useApi();
  const { pollInterval } = useLive();
  return useQuery({
    queryKey: qk.summary(namespace),
    queryFn: ({ signal }) => api.summary(namespace || undefined, signal),
    refetchInterval: pollInterval,
    placeholderData: keepPreviousData,
  });
}

export function useHosts(filters: HostFilters) {
  const api = useApi();
  const { pollInterval } = useLive();
  return useQuery({
    queryKey: qk.hosts(filters),
    queryFn: ({ signal }) => api.listHosts(filters, signal),
    refetchInterval: pollInterval,
    placeholderData: keepPreviousData,
  });
}

export function useHost(namespace: string, name: string) {
  const api = useApi();
  const { mode, pollInterval } = useLive();
  return useQuery({
    queryKey: qk.host(namespace, name),
    queryFn: ({ signal }) => api.getHost(namespace, name, signal),
    // Follow a running operation closely unless the stream tells us.
    refetchInterval: (q) =>
      mode !== 'live' && isOperationActive(q.state.data?.lastOperation?.state) ? 2000 : pollInterval,
  });
}

export function useAccounts(namespace: string) {
  const api = useApi();
  const { pollInterval } = useLive();
  return useQuery({
    queryKey: qk.accounts(namespace),
    queryFn: ({ signal }) => api.listAccounts(namespace || undefined, signal),
    refetchInterval: pollInterval,
    placeholderData: keepPreviousData,
  });
}

/** The Host of a HostDetail: lists hold Hosts. */
export function toHost(d: HostDetail): Host {
  const { details: _details, inspection: _inspection, accountCapabilities: _caps, inspectionConfigured: _ic, ...host } = d;
  return host;
}

/** Puts a host's new state into its detail and every list that has it. */
export function storeHost(qc: QueryClient, detail: HostDetail): void {
  qc.setQueryData(qk.host(detail.namespace, detail.name), detail);
  const host = toHost(detail);
  qc.setQueriesData<HostList>({ queryKey: qk.hostsAll }, (old) => {
    if (!old) return old;
    const i = old.items.findIndex((h) => h.namespace === host.namespace && h.name === host.name);
    if (i < 0) return old;
    const items = old.items.slice();
    items[i] = host;
    return { ...old, items };
  });
}

/** Records a new operation on a host in the caches. */
function storeOperation(qc: QueryClient, namespace: string, name: string, op: Operation) {
  qc.setQueryData<HostDetail>(qk.host(namespace, name), (old) => (old ? { ...old, lastOperation: op } : old));
  qc.setQueriesData<HostList>({ queryKey: qk.hostsAll }, (old) => {
    if (!old) return old;
    const i = old.items.findIndex((h) => h.namespace === namespace && h.name === name);
    if (i < 0) return old;
    const items = old.items.slice();
    items[i] = { ...(items[i] as Host), lastOperation: op };
    return { ...old, items };
  });
}

export function invalidateHosts(qc: QueryClient): Promise<unknown> {
  return Promise.all([
    qc.invalidateQueries({ queryKey: qk.hostsAll }),
    qc.invalidateQueries({ queryKey: qk.summaryAll }),
  ]);
}

export function invalidateAccounts(qc: QueryClient): Promise<unknown> {
  return Promise.all([
    qc.invalidateQueries({ queryKey: qk.accountsAll }),
    qc.invalidateQueries({ queryKey: qk.summaryAll }),
  ]);
}

export interface HostRef {
  namespace: string;
  name: string;
}

export function usePatchHost() {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: ({ host, patch }: { host: HostRef; patch: HostPatch }) => api.patchHost(host.namespace, host.name, patch),
    onSuccess: (detail) => {
      storeHost(qc, detail);
      void invalidateHosts(qc);
    },
  });
}

export function useHostAction() {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: ({ host, action, force }: { host: HostRef; action: HostAction; force?: boolean }) =>
      api.hostAction(host.namespace, host.name, force ? { action, force } : { action }),
    onSuccess: (answer, { host }) => {
      storeOperation(qc, host.namespace, host.name, answer.operation);
      void qc.invalidateQueries({ queryKey: qk.host(host.namespace, host.name) });
    },
  });
}

export function useDeleteHost() {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (host: HostRef) => api.deleteHost(host.namespace, host.name),
    onSuccess: (_v, host) => {
      qc.removeQueries({ queryKey: qk.host(host.namespace, host.name) });
      void invalidateHosts(qc);
      void qc.invalidateQueries({ queryKey: qk.accountsAll });
    },
  });
}

/** Puts an account's new state into every cached list that has it. */
function storeAccount(qc: QueryClient, acct: Account) {
  qc.setQueriesData<AccountList>({ queryKey: qk.accountsAll }, (old) => {
    if (!old) return old;
    const i = old.items.findIndex((a) => a.namespace === acct.namespace && a.name === acct.name);
    if (i < 0) return old;
    const items = old.items.slice();
    items[i] = acct;
    return { items };
  });
}

export function useCreateAccount() {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (body: AccountCreate) => api.createAccount(body),
    onSuccess: () => {
      void invalidateAccounts(qc);
    },
  });
}

export function usePatchAccount() {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: ({ account, patch }: { account: HostRef; patch: AccountPatch }) =>
      api.patchAccount(account.namespace, account.name, patch),
    onSuccess: (acct) => {
      storeAccount(qc, acct);
      void invalidateAccounts(qc);
    },
  });
}

export function useSyncAccount() {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (account: HostRef) => api.syncAccount(account.namespace, account.name),
    onSuccess: (acct) => storeAccount(qc, acct),
  });
}

export function useDeleteAccount() {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (account: HostRef) => api.deleteAccount(account.namespace, account.name),
    onSuccess: () => {
      void invalidateAccounts(qc);
      void invalidateHosts(qc);
    },
  });
}
