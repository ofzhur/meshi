// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { CircleAlert } from 'lucide-react';
import { useEffect, useRef, useState } from 'react';
import { Link } from 'react-router';
import { errorMessage } from '../../api/client';
import { useAccounts, useArchivedHosts } from '../../api/queries';
import type { Host } from '../../api/types';
import { useAuth } from '../../auth/auth-context';
import { AccountLink } from '../../components/AccountLink';
import { Mascot } from '../../components/Mascot';
import { ProviderLabel } from '../../components/status';
import { Card, EmptyState, Skeleton } from '../../components/ui/misc';
import { dateOf, listingState } from '../../lib/archive';
import { formatDate, formatNumber, formatPrice } from '../../lib/format';
import { hostTitle, showsObjectName } from '../../lib/host';
import { hostPath, hostsListPath, useMultiNamespace, useNamespace } from '../../lib/namespace';
import { HOST_WRITE_PERMISSIONS, readOnlyHere } from '../hosts/permissions';
import { ReadOnlyBadge } from '../hosts/ReadOnlyBadge';
import { RestoreButton } from '../host/ArchivePanels';

/**
 * The archived hosts: decommissioned servers, kept with their record and
 * history and counted nowhere. Each row says when the server came, when
 * the listing lost it (or that the ISP still lists it), what it cost,
 * who archived it and why.
 */
export function ArchivePage() {
  const auth = useAuth();
  const [ns] = useNamespace();
  const multi = useMultiNamespace();
  const hosts = useArchivedHosts(ns);
  const accounts = useAccounts(ns);
  // Whether a host's account is still there; until the accounts are read, it is.
  const known = accounts.data ? new Set(accounts.data.items.map((a) => `${a.namespace}/${a.name}`)) : null;
  const accountExists = (h: Host) => known === null || known.has(`${h.namespace}/${h.account}`);
  const items = hosts.data?.items ?? [];
  const canRestore = (h: Host) => auth.can('hosts.update', h.namespace);
  const anyRestore = items.some(canRestore);

  // A restore removes the row and its button: the focus goes to the next
  // Restore button that can be used (the one before for the last row), or
  // to the heading when there is none.
  const tableRef = useRef<HTMLDivElement>(null);
  const headingRef = useRef<HTMLHeadingElement>(null);
  const [focusAfter, setFocusAfter] = useState<string | null>(null);
  useEffect(() => {
    if (focusAfter === null) return;
    const buttons = tableRef.current?.querySelectorAll<HTMLButtonElement>('button[data-restore]') ?? [];
    const next = Array.from(buttons).find((b) => b.dataset.restore === focusAfter);
    (next ?? headingRef.current)?.focus();
    setFocusAfter(null);
  }, [focusAfter]);
  const keyOf = (h: Host) => `${h.namespace}/${h.name}`;
  const restored = (h: Host) => {
    const usable = (x: Host) => x !== h && canRestore(x) && accountExists(x);
    const i = items.indexOf(h);
    const next = items.slice(i + 1).find(usable) ?? items.slice(0, Math.max(i, 0)).findLast(usable);
    setFocusAfter(next ? keyOf(next) : '');
  };

  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-end justify-between gap-2">
        <div>
          <div className="flex items-center gap-2">
            <h1 ref={headingRef} tabIndex={-1} className="text-lg font-semibold tracking-tight focus:outline-none">
              Archive
            </h1>
            {readOnlyHere(auth, HOST_WRITE_PERMISSIONS, ns) && <ReadOnlyBadge what="hosts" namespace={ns} />}
          </div>
          <p className="text-xs text-muted">
            Decommissioned servers{ns ? ` in namespace ${ns}` : multi ? ' in all namespaces' : ''}, kept with their record
            and history. They count in neither the hosts, the capacity nor the monthly cost.
          </p>
        </div>
        {hosts.data && (
          <p className="text-xs text-muted" aria-live="polite" data-testid="archive-count">
            <span className="font-semibold text-fg tabular">{formatNumber(hosts.data.total)}</span> archived
          </p>
        )}
      </div>

      {hosts.error && (
        <div role="alert" className="flex items-start gap-2 rounded-lg bg-rose-50 px-4 py-3 text-sm text-rose-800 dark:bg-rose-500/10 dark:text-rose-300">
          <CircleAlert className="mt-0.5 size-4 shrink-0" aria-hidden />
          <div>
            <p className="font-medium">Could not load the archive</p>
            <p className="text-xs">{errorMessage(hosts.error)}</p>
          </div>
        </div>
      )}

      <Card className="overflow-hidden">
        {hosts.isPending ? (
          <div className="space-y-2 p-4" aria-busy="true" aria-label="Loading the archive">
            <Skeleton className="h-5 w-64" />
            <Skeleton className="h-5 w-80" />
          </div>
        ) : items.length === 0 && !hosts.error ? (
          <EmptyState
            illustration={<Mascot mood="empty" />}
            title="Nothing archived"
            description="Archive a server you gave up from its host page: it leaves the hosts list, the capacity and the monthly cost, and keeps its record here."
            action={
              <Link to={hostsListPath()} className="text-sm font-medium text-accent-text hover:underline">
                See the hosts
              </Link>
            }
          />
        ) : (
          <div className="overflow-x-auto" ref={tableRef}>
            <table className="w-full text-sm" aria-label="Archived hosts">
              <thead className="bg-surface-2/50 text-left text-xs text-muted">
                <tr>
                  {[
                    'Host',
                    'ISP',
                    'Came',
                    'Removed',
                    'Price',
                    'Archived',
                    'Reason',
                    ...(multi ? ['Namespace'] : []),
                    ...(anyRestore ? [''] : []),
                  ].map((h, i) => (
                    <th key={h || i} scope="col" className="px-4 py-2 font-medium whitespace-nowrap">
                      {h || <span className="sr-only">Restore</span>}
                    </th>
                  ))}
                </tr>
              </thead>
              <tbody>
                {items.map((h) => {
                  const a = h.archive;
                  return (
                    <tr key={keyOf(h)} className="border-t border-border align-top" data-testid="archive-row">
                      <td className="px-4 py-2">
                        <Link to={hostPath(h)} className="font-medium text-accent-text hover:underline">
                          {hostTitle(h)}
                        </Link>
                        {showsObjectName(h) && <span className="block font-mono text-xs text-muted">{h.name}</span>}
                        <span className="mt-0.5 flex items-center gap-1 text-xs text-muted">
                          account <AccountLink namespace={h.namespace} account={h.account} exists={accountExists(h)} />
                        </span>
                      </td>
                      <td className="px-4 py-2">
                        <ProviderLabel type={h.provider} kind={h.kind} />
                      </td>
                      <td className="px-4 py-2 whitespace-nowrap">{formatDate(a?.since ?? h.since)}</td>
                      <td className="px-4 py-2 whitespace-nowrap" data-testid="archive-removed">
                        {h.removedAt ? dateOf(h.removedAt) : <span className="text-muted">{listingState(h, accountExists(h))}</span>}
                      </td>
                      <td className="px-4 py-2 whitespace-nowrap tabular" title="The price when it was archived">
                        {formatPrice(a?.price)}
                      </td>
                      <td className="px-4 py-2">
                        <span className="whitespace-nowrap">{dateOf(a?.archivedAt ?? null)}</span>
                        {a?.archivedBy && <span className="block text-xs text-muted">by {a.archivedBy}</span>}
                      </td>
                      <td className="max-w-md px-4 py-2 break-words" data-testid="archive-reason">
                        {a?.reason || <span className="text-subtle">—</span>}
                      </td>
                      {multi && <td className="px-4 py-2">{h.namespace}</td>}
                      {anyRestore && (
                        <td className="px-4 py-2 text-right">
                          {canRestore(h) && <RestoreButton host={h} accountExists={accountExists(h)} onRestored={() => restored(h)} />}
                        </td>
                      )}
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        )}
      </Card>
    </div>
  );
}
