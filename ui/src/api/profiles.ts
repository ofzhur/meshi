// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// The queries and changes of the OS profiles: those ump's storage
// publishes, and those of your own. The event stream does not carry them.

import { keepPreviousData, useMutation, useQuery, useQueryClient, type QueryClient } from '@tanstack/react-query';
import { useApi } from '../auth/auth-context';
import { qk } from './keys';
import { invalidateNamespaces } from './queries';
import type { OSProfile, OSProfileCreate, OSProfileList, ProfileRef, PublishedProfile } from './types';

/** How often the profiles of your own are read again while meshi checks one. */
export const CHECK_POLL_MS = 5000;

/**
 * When the profiles of your own are read again after a change, and then
 * once more. The API lists them from a cache that may not have the change
 * yet, and no event tells when it does: read at once, the list could be
 * the one of before, and stay it.
 */
const REREAD_MS = [1000, CHECK_POLL_MS];

/** The profiles of your own in a namespace, or in all (""). */
export function useOSProfiles(namespace: string) {
  const api = useApi();
  return useQuery({
    queryKey: qk.osProfiles(namespace),
    queryFn: ({ signal }) => api.listOSProfiles(namespace || undefined, signal),
    refetchInterval: (q) => (q.state.data?.items.some((p) => !p.checked) ? CHECK_POLL_MS : false),
    placeholderData: keepPreviousData,
  });
}

/**
 * The published profiles. meshi keeps the storage's list for an hour and
 * a failure for a minute, so asking again at once brings nothing.
 */
export function useOSProfileCatalogue() {
  const api = useApi();
  return useQuery({
    queryKey: qk.osProfileCatalogue,
    queryFn: ({ signal }) => api.osProfileCatalogue(signal),
    retry: false,
  });
}

/**
 * The profile a pair names, from the lists above (a host's namespace for
 * those of your own); undefined while they are read, and for one that is
 * in neither.
 */
export function useProfile(namespace: string, ref: ProfileRef | null): OSProfile | PublishedProfile | undefined {
  const own = useOSProfiles(namespace);
  const catalogue = useOSProfileCatalogue();
  if (!ref) return undefined;
  if (ref.profileSource === 'own') return own.data?.items.find((p) => p.name === ref.profile);
  return catalogue.data?.profiles.find((p) => p.name === ref.profile);
}

/** A published profile's file; null reads none. */
export function usePublishedProfile(name: string | null) {
  const api = useApi();
  return useQuery({
    queryKey: qk.publishedProfile(name ?? ''),
    queryFn: ({ signal }) => api.publishedProfile(name ?? '', signal),
    enabled: name !== null,
    retry: false,
  });
}

/**
 * Puts what the API answered to a change into the lists of your own
 * profiles (p as it is now, null once it is deleted), and reads them
 * again later.
 */
async function storeOSProfile(qc: QueryClient, at: { namespace: string; name: string }, p: OSProfile | null) {
  // A list on its way may be older than the change.
  await qc.cancelQueries({ queryKey: qk.osProfilesAll });
  for (const [key, list] of qc.getQueriesData<OSProfileList>({ queryKey: qk.osProfilesAll })) {
    const of = key[1];
    if (!list || (of !== '' && of !== at.namespace)) continue;
    const items = list.items.filter((x) => x.namespace !== at.namespace || x.name !== at.name);
    if (p) items.push(p);
    // As the API sorts them.
    items.sort((a, b) => compare(a.namespace, b.namespace) || compare(a.name, b.name));
    qc.setQueryData<OSProfileList>(key, { ...list, items });
  }
  for (const ms of REREAD_MS) {
    setTimeout(() => {
      void qc.invalidateQueries({ queryKey: qk.osProfilesAll });
      void invalidateNamespaces(qc);
    }, ms);
  }
}

const compare = (a: string, b: string) => (a < b ? -1 : a > b ? 1 : 0);

/** A profile to store or to check: a new one, or the new YAML of one that exists. */
export interface ProfileWrite extends OSProfileCreate {
  namespace: string;
  exists: boolean;
}

/** Creates a profile, or replaces the YAML of one. */
export function useSaveOSProfile() {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: ({ exists, ...p }: ProfileWrite) =>
      exists ? api.patchOSProfile(p.namespace, p.name, p.yaml) : api.createOSProfile(p),
    onSuccess: (p) => storeOSProfile(qc, p, p),
  });
}

/** Asks what ump says of a profile before it is stored. */
export function useCheckOSProfile() {
  const api = useApi();
  return useMutation({
    mutationFn: ({ exists, ...p }: ProfileWrite) =>
      exists ? api.checkOSProfile(p.namespace, p.name, p.yaml) : api.checkNewOSProfile(p),
  });
}

export function useDeleteOSProfile() {
  const api = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (p: { namespace: string; name: string }) => api.deleteOSProfile(p.namespace, p.name),
    onSuccess: (_v, p) => storeOSProfile(qc, p, null),
  });
}
