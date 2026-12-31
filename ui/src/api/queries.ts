// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { keepPreviousData, useMutation, useQuery, useQueryClient, type QueryClient } from '@tanstack/react-query';
import { useEffect, useRef } from 'react';
import { useApi } from '../auth/auth-context';
import { historyBehind } from '../lib/archive';
import { KEEP_ALL, keepWish } from '../lib/keep';
import { leaveAsItIs, rescueOf } from '../lib/rescueSetting';
import { isOperationActive } from '../lib/status';
import { ApiError, isAuthUnavailable } from './client';
import { qk } from './keys';
import { useLive } from './live-context';
import type {
  Account,
  AccountCreate,
  AccountList,
  AccountPatch,
  ActionRequest,
  DiskDecisionRequest,
  Host,
  HostAction,
  HostDetail,
  HostDisks,
  HostFilters,
  HostList,
  HostLoginInput,
  HostPatch,
  HostPhase,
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

/** useStartTotp with the ticket of a sign-in with a recovery code, in place of the password and a code. */
export function useStartRecoveredTotp() {
  const api = useApi();
  return useMutation({ mutationFn: (ticket: string) => api.startRecoveredTotp(ticket) });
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

/** The hosts that match the filters; nothing is read while enabled is false. */
export function useHosts(filters: HostFilters, { enabled = true }: { enabled?: boolean } = {}) {
  const api = useApi();
  const qc = useQueryClient();
  const { pollInterval } = useLive();
  return useQuery({
    queryKey: qk.hosts(filters),
    enabled,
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
    // Follow a running operation closely unless the stream tells us, and
    // a host this page archived or restored until its history tells of it
    // (events carry no history).
    refetchInterval: (q) => {
      if (awaitsHistory(qc, q.state.data)) return 1000;
      return mode !== 'live' && isOperationActive(q.state.data?.lastOperation?.state) ? 2000 : pollInterval;
    },
  });
}

/**
 * What meshi saw last on a host's disks, and what was decided about them.
 * version changes with either (disksVersion); null asks nothing, as for a
 * host of which nothing is known.
 */
export function useHostDisks(namespace: string, name: string, version: string | null) {
  const api = useApi();
  return useQuery({
    queryKey: qk.hostDisks(namespace, name, version),
    queryFn: ({ signal }) => api.getHostDisks(namespace, name, signal),
    enabled: version !== null,
    // The look before stays until the new one is read; another host's never shows.
    placeholderData: (before, query) => (query?.queryKey[1] === namespace && query.queryKey[2] === name ? before : undefined),
  });
}

/**
 * What replacing the one old system of a host would keep and lose, or why
 * that is not possible: a plan of the way keep with nothing more
 * formatted. It belongs to the copy it was made from (resourceVersion), so
 * it is asked once for each.
 */
export function useKeepPlan(namespace: string, name: string, resourceVersion: string) {
  const api = useApi();
  return useQuery({
    queryKey: qk.keepPlan(namespace, name, resourceVersion),
    queryFn: ({ signal }) => api.planDisks(namespace, name, keepWish(KEEP_ALL), signal),
    staleTime: Infinity,
    placeholderData: (before, query) => (query?.queryKey[1] === namespace && query.queryKey[2] === name ? before : undefined),
  });
}

/**
 * Saves the decision about a host's disks, or takes it back (decision
 * null, with the resourceVersion read). The answer is what GET …/disks
 * says afterwards; the host is read again, as the host controller writes
 * the condition.
 */
export function useDiskDecision() {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: ({ host, decision, resourceVersion }: { host: HostRef; decision: DiskDecisionRequest | null; resourceVersion?: string }) =>
      decision ? api.saveDiskDecision(host.namespace, host.name, decision) : api.removeDiskDecision(host.namespace, host.name, resourceVersion ?? ''),
    // The answer shows at once, also on a host whose summary the host
    // controller has not written yet, whose query asks nothing.
    onSuccess: (answer, { host }) => {
      qc.setQueriesData<HostDisks>({ queryKey: ['host-disks', host.namespace, host.name] }, answer);
    },
    onSettled: (_answer, _err, { host }) => {
      void qc.invalidateQueries({ queryKey: ['host-disks', host.namespace, host.name] });
      void qc.invalidateQueries({ queryKey: qk.diskPlansOf(host.namespace, host.name) });
      void qc.invalidateQueries({ queryKey: qk.host(host.namespace, host.name) });
      void qc.invalidateQueries({ queryKey: qk.hostsAll });
      void qc.invalidateQueries({ queryKey: qk.summaryAll });
    },
  });
}

/**
 * The accounts of a namespace, or of all (""). With readAnew a view that
 * opens reads them again, also where a copy of a moment ago is there.
 */
export function useAccounts(namespace: string, readAnew = false) {
  const api = useApi();
  const { pollInterval } = useLive();
  return useQuery({
    queryKey: qk.accounts(namespace),
    queryFn: ({ signal }) => api.listAccounts(namespace || undefined, signal),
    refetchInterval: pollInterval,
    refetchOnMount: readAnew ? 'always' : true,
    placeholderData: keepPreviousData,
  });
}

/** The archived hosts, of a namespace or all (""). */
export function useArchivedHosts(namespace: string) {
  return useHosts(namespace ? { namespace, phase: ['Archived'] } : { phase: ['Archived'] });
}

/**
 * The host key a host's server shows on a port, for a person who is to
 * confirm it. It is read when a dialog opens or asks for another port, and
 * by refetch: nothing else reads it again, and nothing keeps it, so that
 * the key does not change under the eyes of whoever compares it, nor an
 * old one shows as read now.
 */
export function useServerKey(namespace: string, name: string, port: number) {
  const api = useApi();
  return useQuery({
    queryKey: qk.serverKey(namespace, name, port),
    queryFn: ({ signal }) => api.readHostKey(namespace, name, port, signal),
    staleTime: 'static',
    gcTime: 0,
  });
}

/** The Host of a HostDetail: lists hold Hosts. */
export function toHost(d: HostDetail): Host {
  const {
    details: _details,
    inspection: _inspection,
    acquisitionRecord: _acquisition,
    accountCapabilities: _caps,
    inspectionConfigured: _ic,
    login: _login,
    accountExists: _ae,
    history: _history,
    ...host
  } = d;
  return host;
}

/**
 * Whether a list of these filters shows a host in this phase: a list
 * without a phase filter leaves archived hosts out, as the API does.
 */
export function listShowsPhase(filters: HostFilters | undefined, phase: HostPhase): boolean {
  const phases = filters?.phase ?? [];
  return phases.length > 0 ? phases.includes(phase) : phase !== 'Archived';
}

/**
 * Puts a host's new state into every cached list that has it; a list
 * that no longer shows it in its new phase (archived, restored) loses it.
 */
export function placeHost(qc: QueryClient, host: Host): void {
  for (const [key, old] of qc.getQueriesData<HostList>({ queryKey: qk.hostsAll })) {
    if (!old) continue;
    const i = old.items.findIndex((h) => h.namespace === host.namespace && h.name === host.name);
    if (i < 0) continue;
    const filters = key[1] as HostFilters | undefined;
    if (listShowsPhase(filters, host.phase)) {
      const items = old.items.slice();
      items[i] = host;
      qc.setQueryData<HostList>(key, { ...old, items });
    } else {
      qc.setQueryData<HostList>(key, { items: old.items.filter((_, j) => j !== i), total: Math.max(0, old.total - 1) });
    }
  }
}

/** Puts a host's new state into its detail and every list that has it. */
export function storeHost(qc: QueryClient, fresh: HostDetail): void {
  const detail = withRequestedOperation(qc, fresh);
  qc.setQueryData(qk.host(detail.namespace, detail.name), detail);
  placeHost(qc, toHost(detail));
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

/**
 * How long a host's detail is read again every second after this page
 * archived or restored it, while its history does not tell of it yet.
 */
const HISTORY_GRACE_MS = 30_000;

/** Until when each host's history is awaited, for each query client. */
const awaitedHistory = new WeakMap<QueryClient, Map<string, number>>();

function awaitHistory(qc: QueryClient, host: HostRef): void {
  let m = awaitedHistory.get(qc);
  if (!m) awaitedHistory.set(qc, (m = new Map<string, number>()));
  m.set(hostKey(host), Date.now() + HISTORY_GRACE_MS);
}

/** Whether this page waits for a host's history to tell of its archiving or restoring. */
export function awaitsHistory(qc: QueryClient, d: HostDetail | undefined): boolean {
  if (!d) return false;
  const m = awaitedHistory.get(qc);
  const until = m?.get(hostKey(d));
  if (until === undefined) return false;
  if (Date.now() > until || !historyBehind(d)) {
    m?.delete(hostKey(d));
    return false;
  }
  return true;
}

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

/**
 * Reads the hosts' details again when an account is added or deleted: a
 * detail says whether its account exists, and an archived host gets no
 * event when its account goes or comes back.
 */
export function invalidateAccountOfHosts(qc: QueryClient): Promise<unknown> {
  return qc.invalidateQueries({ queryKey: qk.hostAll });
}

/** Reads the API's info again: an account or an OS profile added or deleted may add or take away a namespace. */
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

/**
 * Sets a host's own login. The request holds a password or a private key:
 * the mutation is dropped from the cache as soon as the dialog that sent
 * it closes. After a refusal the host is read again, as the login may be
 * stored and its password not.
 */
export function useSetHostLogin() {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: ({ host, login }: { host: HostRef; login: HostLoginInput }) => api.setHostLogin(host.namespace, host.name, login),
    onSuccess: (detail) => storeHost(qc, detail),
    onError: (_err, { host }) => void qc.invalidateQueries({ queryKey: qk.host(host.namespace, host.name) }),
    gcTime: 0,
  });
}

/** Removes a host's own login: the account's SSH settings count again. */
export function useRemoveHostLogin() {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (host: HostRef) => api.removeHostLogin(host.namespace, host.name),
    onSuccess: (detail) => storeHost(qc, detail),
    onError: (_err, host) => void qc.invalidateQueries({ queryKey: qk.host(host.namespace, host.name) }),
  });
}

export function useHostAction() {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: ({
      host,
      action,
      force,
      confirm,
      params,
    }: {
      host: HostRef;
      action: HostAction;
      force?: boolean;
      confirm?: string;
      params?: Record<string, string>;
    }) =>
      api.hostAction(host.namespace, host.name, {
        action,
        ...(force ? { force } : {}),
        ...(confirm ? { confirm } : {}),
        ...(params ? { params } : {}),
      }),
    onSuccess: (answer, { host }) => {
      recordOperation(qc, host, answer.operation);
      void qc.invalidateQueries({ queryKey: qk.host(host.namespace, host.name) });
    },
  });
}

/**
 * Checks an install, and starts one. Both may carry a machine configuration
 * with a cluster's secrets: they keep nothing once nobody shows them, and
 * whoever uses them resets them as soon as they are done with it. A request
 * that runs keeps it, so dropCheck, and leaving the page, end the check. An
 * install is never ended so: meshi may have started it.
 */
export function useInstall(host: HostRef) {
  const api = useApi();
  const qc = useQueryClient();
  const running = useRef<AbortController>(null);
  const check = useMutation({
    mutationFn: (request: Omit<ActionRequest, 'action' | 'confirm'>) => {
      running.current = new AbortController();
      return api.checkInstall(host.namespace, host.name, { action: 'install', ...request }, running.current.signal);
    },
    gcTime: 0,
    // without a network it fails at once, instead of keeping the request until there is one
    networkMode: 'always',
  });
  useEffect(() => () => running.current?.abort(), []);
  const send = useMutation({
    mutationFn: (request: Omit<ActionRequest, 'action'>) => api.hostAction(host.namespace, host.name, { action: 'install', ...request }),
    onSuccess: (answer) => {
      recordOperation(qc, host, answer.operation);
      void qc.invalidateQueries({ queryKey: qk.host(host.namespace, host.name) });
    },
    gcTime: 0,
  });
  const dropCheck = () => {
    running.current?.abort();
    check.reset();
  };
  return { check, dropCheck, send };
}

/**
 * Cancels a host's operation: a waiting request is withdrawn; an
 * operation of several steps stops after its current step and runs its
 * cleanup. The host is read again, as the host controller records it.
 */
export function useCancelOperation() {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: ({ host, id }: { host: HostRef; id: string }) => api.cancelOperation(host.namespace, host.name, id),
    onSettled: (_answer, _err, { host }) => {
      forgetRequestedOperation(qc, host);
      void qc.invalidateQueries({ queryKey: qk.host(host.namespace, host.name) });
      void invalidateHosts(qc);
    },
  });
}

/** Archives a host, with an optional reason. */
export function useArchiveHost() {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: ({ host, reason }: { host: HostRef; reason: string }) => api.archiveHost(host.namespace, host.name, reason),
    onSuccess: (detail) => {
      awaitHistory(qc, detail);
      storeHost(qc, detail);
      void invalidateHosts(qc);
    },
  });
}

/** Restores an archived host. */
export function useRestoreHost() {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (host: HostRef) => api.restoreHost(host.namespace, host.name),
    onSuccess: (detail) => {
      awaitHistory(qc, detail);
      storeHost(qc, detail);
      void invalidateHosts(qc);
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
      void invalidateAccountOfHosts(qc);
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

/**
 * Answers "leave it as it is" to what Available is to mean in an account. It
 * reads the account first: a page that is behind takes back nothing that
 * somebody has set meanwhile. Its answer is the account as it is then.
 */
export function useLeaveAsItIs() {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async ({ namespace, name }: HostRef) => {
      const now = await api.getAccount(namespace, name);
      return rescueOf(now).answered ? now : api.patchAccount(namespace, name, { acquisition: leaveAsItIs(now) });
    },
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

/**
 * Makes a new SSH key for an account; force also while servers wait in the
 * rescue system. The answer carries the new key's public half; the list is not
 * fetched again, as it would show the old key until the account controller
 * reads the new one.
 */
export function useNewSSHKey() {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: ({ account, force }: { account: HostRef; force: boolean }) => api.newSSHKey(account.namespace, account.name, force),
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
      void invalidateAccountOfHosts(qc);
      void invalidateNamespaces(qc);
    },
  });
}
