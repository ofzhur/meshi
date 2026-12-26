// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// What a decision would do to the disks of one server, or of each of many
// (POST …/disks/plan), and what is known of them: for the dialogs that ask
// before a server moves to the rescue system.

import { useQueries, useQueryClient, type UseQueryResult } from '@tanstack/react-query';
import { useEffect } from 'react';
import { useApi } from '../auth/auth-context';
import { limiter } from '../lib/util';
import { qk } from './keys';
import type { HostRef } from './queries';
import type { DiskPlan, DiskWish, HostDisks } from './types';

/** The API makes four plans at once (planSlots in internal/apiserver), for everybody. */
const lane = limiter(4);

export interface PlanAsked {
  host: HostRef;
  wish: DiskWish;
  /** The copy of what is known of the disks that the person sees (resourceVersion): another look or decision asks again. */
  version: string;
}

/** The plans of wishes, in their order. Each is asked for once for what is known of the disks. */
export function useDiskPlans(asked: PlanAsked[]): UseQueryResult<DiskPlan>[] {
  const api = useApi();
  return useQueries({
    queries: asked.map(({ host, wish, version }) => ({
      queryKey: qk.diskPlan(host.namespace, host.name, version, wish),
      queryFn: ({ signal }: { signal: AbortSignal }) => lane(() => api.planDisks(host.namespace, host.name, wish, signal)),
      staleTime: Infinity,
    })),
  });
}

/**
 * What is known of the disks of each of many hosts, in their order; the versions
 * as for useHostDisks. Each is read anew when a view opens, also where a copy of a
 * moment ago is there: somebody may have decided about the disks since.
 */
export function useDisksOfHosts(asked: { host: HostRef; version: string }[]): UseQueryResult<HostDisks>[] {
  const api = useApi();
  return useQueries({
    queries: asked.map(({ host, version }) => ({
      queryKey: qk.hostDisks(host.namespace, host.name, version),
      queryFn: ({ signal }: { signal: AbortSignal }) => lane(() => api.getHostDisks(host.namespace, host.name, signal)),
      refetchOnMount: 'always' as const,
    })),
  });
}

/** What is known of a host's disks, as the person sees it, and the plan of a wish for them. */
export interface PlanSeen {
  host: HostRef;
  disks: Pick<HostDisks, 'resourceVersion'> | undefined;
  plan: UseQueryResult<DiskPlan> | undefined;
}

/** Whether a plan is of the copy that the person sees: no other is saved. */
export function ofOneCopy({ disks, plan }: PlanSeen): boolean {
  return disks !== undefined && plan?.data?.resourceVersion === disks.resourceVersion;
}

/**
 * Reads both again, a moment later, for each host whose plan is of another copy
 * than the one that the person sees, until they are of one: the disks changed in
 * between, or one of the API's replicas is behind.
 */
export function useOneCopy(seen: PlanSeen[]): void {
  const qc = useQueryClient();
  const apart = seen.flatMap((s) =>
    s.disks && s.plan?.data && !ofOneCopy(s)
      ? [[s.host.namespace, s.host.name, s.disks.resourceVersion, s.plan.data.resourceVersion, String(s.plan.dataUpdatedAt)] as const]
      : [],
  );
  const key = JSON.stringify(apart);
  useEffect(() => {
    if (key === '[]') return;
    const again = setTimeout(() => {
      for (const [namespace = '', name = ''] of JSON.parse(key) as string[][]) {
        void qc.invalidateQueries({ queryKey: ['host-disks', namespace, name] });
        void qc.invalidateQueries({ queryKey: qk.diskPlansOf(namespace, name) });
      }
    }, 400);
    return () => clearTimeout(again);
  }, [key, qc]);
}
