// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import type { OnChangeFn, RowSelectionState, SortingState, VisibilityState } from '@tanstack/react-table';
import { CircleAlert } from 'lucide-react';
import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { Link, useLocation, useSearchParams } from 'react-router';
import { ApiError, errorMessage } from '../../api/client';
import { useHosts, useSummary } from '../../api/queries';
import type { Host, HostFilters, HostPhase } from '../../api/types';
import { useAuth } from '../../auth/auth-context';
import { Mascot } from '../../components/Mascot';
import { Button } from '../../components/ui/Button';
import { Card, EmptyState } from '../../components/ui/misc';
import { formatNumber } from '../../lib/format';
import {
  activeFilterCount,
  filtersFromParams,
  filtersToParams,
  sortFromParam,
  sortToParam,
  toggleValue,
  type PageFilters,
} from '../../lib/hostFilters';
import { MAKE_READY_DIALOG } from '../../lib/makeReady';
import { rememberHostsSearch, useMultiNamespace, useNamespace, withNamespace } from '../../lib/namespace';
import { loadLocal, objectKey, saveLocal } from '../../lib/util';
import { BulkActions } from './BulkActions';
import { DEFAULT_VISIBILITY } from './columns';
import { HostsTable } from './HostsTable';
import { HostsToolbar } from './HostsToolbar';
import { MakeReadyMany } from './MakeReadyMany';
import { NotReadyNotice } from './NotReadyNotice';
import { BULK_PERMISSIONS, canInList, HOST_WRITE_PERMISSIONS, readOnlyHere } from './permissions';
import { ReadOnlyBadge } from './ReadOnlyBadge';
import { RescueQuestions } from './RescueQuestions';
import { SharedTokenNote } from './SharedTokenNote';
import { SummaryCards } from './SummaryCards';

const COLUMNS_KEY = 'meshi.hosts.columns';

/** The 0-based page of the URL's 1-based "page". */
function pageFromParam(v: string | null): number {
  const n = Number(v);
  return Number.isInteger(n) && n > 1 ? n - 1 : 0;
}

export function HostsPage() {
  const auth = useAuth();
  const headingRef = useRef<HTMLHeadingElement>(null);
  const [ns] = useNamespace();
  const multi = useMultiNamespace();
  // The selection is for the bulk actions: a host has a checkbox where
  // they may change it or run operations on it.
  const selectable = BULK_PERMISSIONS.some((p) => canInList(auth, p, ns));
  const canSelect = useCallback(
    (h: Host) => BULK_PERMISSIONS.some((p) => auth.can(p, h.namespace)),
    [auth],
  );
  const canAddAccounts = canInList(auth, 'accounts.write', ns);
  const [params, setParams] = useSearchParams();
  const { search } = useLocation();
  useEffect(() => rememberHostsSearch(search), [search]);

  const filters = useMemo(() => filtersFromParams(params), [params]);
  const apiFilters = useMemo<HostFilters>(() => (ns ? { ...filters, namespace: ns } : filters), [filters, ns]);
  const hosts = useHosts(apiFilters);
  // With accounts but no hosts, the first syncs are still bringing them in.
  const hasAccounts = (useSummary(ns).data?.accounts.total ?? 0) > 0;

  // Other filters or another order start again at the first page.
  const setFilters = useCallback(
    (f: PageFilters) =>
      setParams(
        (p) => {
          const n = filtersToParams(f, p);
          n.delete('page');
          return n;
        },
        { replace: true },
      ),
    [setParams],
  );

  const sorting = useMemo<SortingState>(() => sortFromParam(params.get('sort')), [params]);
  const onSortingChange: OnChangeFn<SortingState> = (updater) => {
    const next = typeof updater === 'function' ? updater(sorting) : updater;
    setParams(
      (p) => {
        const n = new URLSearchParams(p);
        const v = sortToParam(next);
        if (v) n.set('sort', v);
        else n.delete('sort');
        n.delete('page');
        return n;
      },
      { replace: true },
    );
  };

  // The page is in the URL too (1-based, none for the first), so the way
  // back from a host and a shared link show the same rows.
  const pageIndex = pageFromParam(params.get('page'));
  const onPageIndexChange = (index: number) =>
    setParams(
      (p) => {
        const n = new URLSearchParams(p);
        if (index > 0) n.set('page', String(index + 1));
        else n.delete('page');
        return n;
      },
      { replace: true },
    );

  // A selection belongs to one view: a new filter starts afresh.
  const [rowSelection, setRowSelection] = useState<RowSelectionState>({});
  const viewKey = JSON.stringify(apiFilters);
  const [selectionView, setSelectionView] = useState(viewKey);
  if (selectionView !== viewKey) {
    setSelectionView(viewKey);
    setRowSelection({});
  }

  const [columnVisibility, setColumnVisibility] = useState<VisibilityState>(() =>
    loadLocal<VisibilityState>(COLUMNS_KEY, DEFAULT_VISIBILITY),
  );
  const changeVisibility = (v: VisibilityState) => {
    setColumnVisibility(v);
    saveLocal(COLUMNS_KEY, v);
  };
  const onColumnVisibilityChange: OnChangeFn<VisibilityState> = (updater) =>
    changeVisibility(typeof updater === 'function' ? updater(columnVisibility) : updater);

  const items = useMemo(() => hosts.data?.items ?? [], [hosts.data]);
  const selectableItems = useMemo(() => (selectable ? items.filter(canSelect) : []), [items, selectable, canSelect]);
  const selected = useMemo(() => selectableItems.filter((h) => rowSelection[objectKey(h)]), [selectableItems, rowSelection]);
  const filtered = activeFilterCount(filters) > 0;

  // The hosts that the dialog is open for, as they were selected: they leave the
  // list, and the selection, as soon as a filter no longer holds for them.
  const [makeReady, setMakeReady] = useState<Host[] | null>(null);
  const selectAll = () => setRowSelection(Object.fromEntries(selectableItems.map((h) => [objectKey(h), true])));

  // A link says to select the hosts of its filters and open the dialog for them,
  // once: not again after a reload or on the way back.
  const asksDialog = params.get('dialog') === MAKE_READY_DIALOG;
  const read = !hosts.isPlaceholderData && !hosts.isFetching && (hosts.isSuccess || hosts.isError);
  useEffect(() => {
    if (!asksDialog || !read) return;
    if (selectableItems.length > 0) {
      setRowSelection(Object.fromEntries(selectableItems.map((h) => [objectKey(h), true])));
      setMakeReady(selectableItems);
    }
    setParams(
      (p) => {
        const n = new URLSearchParams(p);
        n.delete('dialog');
        return n;
      },
      { replace: true },
    );
  }, [asksDialog, read, selectableItems, setParams]);

  // The button that opened it may be gone by the end, with the selection.
  const wasOpen = useRef(false);
  useEffect(() => {
    if (wasOpen.current && !makeReady && document.activeElement === document.body) headingRef.current?.focus();
    wasOpen.current = makeReady !== null;
  }, [makeReady]);
  const error = hosts.error;

  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-end justify-between gap-2">
        <div>
          <div className="flex items-center gap-2">
            <h1 ref={headingRef} tabIndex={-1} className="text-lg font-semibold tracking-tight focus:outline-none">
              Hosts
            </h1>
            {readOnlyHere(auth, HOST_WRITE_PERMISSIONS, ns) && <ReadOnlyBadge what="hosts" namespace={ns} />}
          </div>
          <p className="text-xs text-muted">
            Servers of the ISP accounts{ns ? ` in namespace ${ns}` : multi ? ' in all namespaces' : ''}
          </p>
        </div>
        {hosts.data && (
          <p className="text-xs text-muted">
            {/* Announced when the count changes; the background refreshes are not. */}
            <span aria-live="polite" data-testid="hosts-count">
              {filtered ? 'Matching: ' : ''}
              <span className="font-semibold text-fg tabular">{formatNumber(hosts.data.total)}</span>{' '}
              {hosts.data.total === 1 ? 'host' : 'hosts'}
            </span>
            {hosts.isFetching && !hosts.isPending && (
              <span className="ml-1 text-subtle" data-testid="hosts-updating">
                · updating
              </span>
            )}
          </p>
        )}
      </div>

      <SummaryCards
        namespace={ns}
        phases={filters.phase ?? []}
        onTogglePhase={(p: HostPhase) => setFilters({ ...filters, phase: toggleValue(filters.phase, p) })}
      />

      <SharedTokenNote onClosed={() => headingRef.current?.focus()} />
      <RescueQuestions namespace={ns} onAnswered={() => headingRef.current?.focus()} />
      <NotReadyNotice namespace={ns} />

      <Card className="overflow-hidden">
        <HostsToolbar
          namespace={ns}
          filters={filters}
          onFiltersChange={setFilters}
          columnVisibility={columnVisibility}
          onColumnVisibilityChange={changeVisibility}
        />
        {selected.length > 0 && (
          <BulkActions
            selected={selected}
            matching={selectableItems.length}
            onSelectAllMatching={selectAll}
            onMakeReady={setMakeReady}
            onClear={() => setRowSelection({})}
          />
        )}
        {error && <HostsError error={error} onClearSelector={() => setFilters({ ...filters, selector: '' })} />}
        {!error && hosts.data && items.length === 0 ? (
          filtered ? (
            <EmptyState
              illustration={<Mascot mood="not-found" />}
              title="No hosts match these filters"
              description="Change the search or the filters, or clear them."
              action={<Button onClick={() => setFilters({})}>Clear filters</Button>}
            />
          ) : (
            <EmptyState
              illustration={<Mascot mood={hasAccounts ? 'provisioning' : 'empty'} />}
              title="No hosts yet"
              description={
                hasAccounts
                  ? "Benihime is bringing the servers in: hosts appear here after the accounts' first sync."
                  : 'Hosts appear here once an ISP account was added and synced: meshi fetches its servers.'
              }
              action={
                <Link
                  to={withNamespace('/accounts', ns)}
                  className="text-sm font-medium text-accent-text hover:underline"
                >
                  {!canAddAccounts || hasAccounts ? 'See the accounts' : 'Add an account'}
                </Link>
              }
            />
          )
        ) : (
          (!error || items.length > 0) && (
            <HostsTable
              hosts={items}
              loading={hosts.isPending}
              selectable={selectable}
              canSelect={canSelect}
              sorting={sorting}
              onSortingChange={onSortingChange}
              rowSelection={rowSelection}
              onRowSelectionChange={setRowSelection}
              columnVisibility={columnVisibility}
              onColumnVisibilityChange={onColumnVisibilityChange}
              pageIndex={pageIndex}
              onPageIndexChange={onPageIndexChange}
            />
          )
        )}
      </Card>

      {makeReady && <MakeReadyMany chosen={makeReady} namespace={ns} onClose={() => setMakeReady(null)} />}
    </div>
  );
}

function HostsError({ error, onClearSelector }: { error: Error; onClearSelector: () => void }) {
  const badSelector = error instanceof ApiError && error.status === 400 && /selector/i.test(error.message);
  return (
    <div role="alert" className="flex items-start gap-2 border-b border-border bg-rose-50 px-4 py-3 text-sm text-rose-800 dark:bg-rose-500/10 dark:text-rose-300">
      <CircleAlert className="mt-0.5 size-4 shrink-0" aria-hidden />
      <div className="flex-1">
        <p className="font-medium">{badSelector ? 'The label selector is not valid' : 'Could not load the hosts'}</p>
        <p className="text-xs">{errorMessage(error)}</p>
      </div>
      {badSelector && (
        <Button size="sm" onClick={onClearSelector}>
          Clear label selector
        </Button>
      )}
    </div>
  );
}
