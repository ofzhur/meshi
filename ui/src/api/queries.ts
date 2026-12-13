// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { keepPreviousData, useMutation, useQuery, useQueryClient, type QueryClient } from '@tanstack/react-query';
import { useApi } from '../auth/auth-context';
import { isOperationActive } from '../lib/status';
import { ApiError, isAuthUnavailable } from './client';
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
  PasswordChange,
} from './types';

/**
 * Retries only what may go through on a second try. A 503
 * auth_unavailable waits for its Retry-After: the AuthProvider tries
 * every query again then.
 */
export function shouldRetry(count: number, err: unknown): boolean {
  if (err instanceof ApiError && err.status >= 400 && err.status < 500) return false;
  if (isAuthUnavailable(err)) return false;
  return count < 2;
}

/** What the sign-in page offers: the local password policy, the providers, publicURL. */
export function useAuthMethods() {
  const api = useApi();
  return useQuery({
    queryKey: qk.authMethods,
    queryFn: ({ signal }) => api.authMethods(signal),
    staleTime: 5 * 60_000,
  });
}

/** The caller's own sessions (for a token session, only itself). */
export function useOwnSessions() {
  const api = useApi();
  return useQuery({
    queryKey: qk.ownSessions,
    queryFn: ({ signal }) => api.listSessions(undefined, signal),
  });
}

/** Ends one of the caller's sessions. */
export function useEndSession() {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (name: string) => api.endSession(name),
    onSuccess: () => qc.invalidateQueries({ queryKey: qk.ownSessions }),
  });
}

/** Changes a local user's password. */
export function useChangePassword() {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (body: PasswordChange) => api.changePassword(body),
    onSuccess: () => qc.invalidateQueries({ queryKey: qk.ownSessions }),
  });
}

/** Starts or replaces a local user's TOTP; confirm with useConfirmTotp. */
export function useStartTotp() {
  const api = useApi();
  return useMutation({
    mutationFn: ({ password, code }: { password: string; code?: string }) => api.startTotp(password, code),
  });
}

/** Confirms a new TOTP with a code; answers the recovery codes, shown once. */
export function useConfirmTotp() {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (code: string) => api.confirmTotp(code),
    onSuccess: () => qc.invalidateQueries({ queryKey: qk.sessionAll }),
  });
}

/** Replaces a local user's recovery codes; answers the new ones, shown once. */
export function useNewRecoveryCodes() {
  const api = useApi();
  return useMutation({
    mutationFn: ({ password, code }: { password: string; code: string }) => api.newRecoveryCodes(password, code),
  });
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
  const qc = useQueryClient();
  const { pollInterval } = useLive();
  return useQuery({
    queryKey: qk.hosts(filters),
    queryFn: async ({ signal }) => {
      const list = await api.listHosts(filters, signal);
      return { ...list, items: list.items.map((h) => withRequestedOperation(qc, h)) };
    },
    refetchInterval: pollInterval,
    placeholderData: keepPreviousData,
  });
}

export function useHost(namespace: string, name: string) {
  const api = useApi();
  const qc = useQueryClient();
  const { mode, pollInterval } = useLive();
  return useQuery({
    queryKey: qk.host(namespace, name),
    queryFn: async ({ signal }) => withRequestedOperation(qc, await api.getHost(namespace, name, signal)),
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
export function storeHost(qc: QueryClient, fresh: HostDetail): void {
  const detail = withRequestedOperation(qc, fresh);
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

/**
 * How long an operation requested in this page is kept while reads show
 * the host without it: long enough for a read that was under way when
 * the request was made, or answered from an API cache a moment behind.
 */
const REQUEST_GRACE_MS = 30_000;

/** The operations requested in this page, by host, for each query client. */
const requestedOps = new WeakMap<QueryClient, Map<string, { op: Operation; at: number }>>();

const hostKey = (h: HostRef) => `${h.namespace}/${h.name}`;

/** Forgets an operation requested on a host (the host is gone). */
export function forgetRequestedOperation(qc: QueryClient, host: HostRef): void {
  requestedOps.get(qc)?.delete(hostKey(host));
}

/**
 * The API shows an operation request as the host's lastOperation from
 * the moment it wrote it: Pending until the host controller takes it up,
 * in every tab and to every user. Only an answer that does not have the
 * request yet (a read that was under way when it was made, an event of
 * an earlier change, an API cache a moment behind) still carries the
 * operation before it; this puts the operation requested in this page in
 * its place then. The API's own operation counts once it is this one or
 * a newer one, and after half a minute (a request removed at once never
 * shows up).
 */
export function withRequestedOperation<T extends Host>(qc: QueryClient, host: T): T {
  const ops = requestedOps.get(qc);
  const key = hostKey(host);
  const req = ops?.get(key);
  if (!ops || !req) return host;
  const cur = host.lastOperation;
  const caughtUp =
    cur !== null && (cur.id === req.op.id || Date.parse(cur.requestedAt ?? '') > Date.parse(req.op.requestedAt ?? ''));
  if (caughtUp || Date.now() - req.at > REQUEST_GRACE_MS) {
    ops.delete(key);
    return host;
  }
  return { ...host, lastOperation: req.op };
}

/** Records an operation requested in this page on a host, in the caches. */
export function recordOperation(qc: QueryClient, host: HostRef, op: Operation): void {
  let ops = requestedOps.get(qc);
  if (!ops) {
    ops = new Map();
    requestedOps.set(qc, ops);
  }
  ops.set(hostKey(host), { op, at: Date.now() });
  storeOperation(qc, host.namespace, host.name, op);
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

/** Reads the API's info again: an account added or deleted may add or take away a namespace. */
export function invalidateNamespaces(qc: QueryClient): Promise<unknown> {
  return qc.invalidateQueries({ queryKey: qk.infoAll });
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
      recordOperation(qc, host, answer.operation);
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
      forgetRequestedOperation(qc, host);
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
      void invalidateNamespaces(qc);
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
      void invalidateNamespaces(qc);
    },
  });
}
