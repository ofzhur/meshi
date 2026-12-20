// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { createColumnHelper, type ColumnDef, type Row, type SortingFn } from '@tanstack/react-table';
import { Wrench } from 'lucide-react';
import { Link } from 'react-router';
import { HOST_PHASES, type Host } from '../../api/types';
import { CopyValue } from '../../components/CopyButton';
import { RelativeTime } from '../../components/RelativeTime';
import { DecideMark, PhaseBadge, PhaseDot, ProviderLabel } from '../../components/status';
import { Checkbox } from '../../components/ui/form';
import { Spinner } from '../../components/ui/Spinner';
import { TONE_DOT } from '../../components/ui/tones';
import {
  cpuWeight,
  formatCores,
  formatMemory,
  monthlyAmount,
  summarizeDisks,
  totalDiskBytes,
} from '../../lib/format';
import { disksWordLabel } from '../../lib/disks';
import { compareHostTitles, hostLabel, hostTitle, showsObjectName } from '../../lib/host';
import { hostPath } from '../../lib/namespace';
import { providerLabel } from '../../lib/providers';
import { isOperationActive, POWER_TONE } from '../../lib/status';
import { cn } from '../../lib/util';
import { PriceCell } from './PriceCell';

/** The columns a user can show or hide, in order, with their names. */
export const COLUMN_LABELS: Record<string, string> = {
  phase: 'Phase',
  power: 'Power',
  account: 'Account',
  provider: 'Provider',
  product: 'Product',
  location: 'Location',
  ipv4: 'IPv4',
  ipv6: 'IPv6',
  cpu: 'CPU',
  memory: 'Memory',
  disks: 'Disks',
  price: 'Price',
  lastSeen: 'Last seen',
};

/** Columns hidden until the user shows them (TanStack visibility state). */
export const DEFAULT_VISIBILITY: Record<string, boolean> = { ipv6: false };

const col = createColumnHelper<Host>();

/** Sorts IPv4 addresses numerically; empty ones last. */
const ipv4Sort: SortingFn<Host> = (a: Row<Host>, b: Row<Host>) => ipv4Number(a.original.ipv4) - ipv4Number(b.original.ipv4);

function ipv4Number(ip: string): number {
  const parts = ip.split('.').map(Number);
  if (parts.length !== 4 || parts.some((p) => Number.isNaN(p))) return Number.MAX_SAFE_INTEGER;
  return parts.reduce((n, p) => n * 256 + p, 0);
}

/** Unknown values (-1) sort last in either direction. */
const known = (n: number): number | undefined => (n < 0 ? undefined : n);

const phaseOrder = (p: string) => HOST_PHASES.indexOf(p as (typeof HOST_PHASES)[number]);

/**
 * The hosts table's columns: a checkbox column when selectable; multi
 * (namespaces shown) puts the namespace into the host link's title.
 */
export function buildHostColumns({ selectable, multi = true }: { selectable: boolean; multi?: boolean }): ColumnDef<Host, unknown>[] {
  const cols: ColumnDef<Host, unknown>[] = [];
  if (selectable) {
    cols.push(
      col.display({
        id: 'select',
        enableHiding: false,
        enableSorting: false,
        header: ({ table }) => {
          const none = !table.getRowModel().rows.some((r) => r.getCanSelect());
          return (
            <Checkbox
              aria-label="Select all hosts on this page"
              checked={table.getIsAllPageRowsSelected()}
              indeterminate={table.getIsSomePageRowsSelected()}
              disabled={none}
              title={none ? 'You may not change the hosts on this page' : undefined}
              onChange={table.getToggleAllPageRowsSelectedHandler()}
            />
          );
        },
        // A host in a namespace where the bulk actions may not change it
        // has no checkbox.
        cell: ({ row }) =>
          row.getCanSelect() ? (
            <Checkbox
              aria-label={`Select ${hostLabel(row.original)}`}
              checked={row.getIsSelected()}
              onChange={row.getToggleSelectedHandler()}
            />
          ) : null,
        meta: { className: 'w-8 pr-0' },
      }),
    );
  }
  cols.push(
    // The server's name first, the object's name under it where it
    // differs. Sorted by what it shows, ignoring case, then by the
    // object's name, as the API lists hosts; the id stays "name"
    // (?sort=name).
    col.accessor((h) => hostTitle(h), {
      id: 'name',
      header: 'Host',
      enableHiding: false,
      sortingFn: (a, b) => compareHostTitles(a.original, b.original),
      cell: ({ row }) => {
        const h = row.original;
        return (
          <div className="flex min-w-0 items-center gap-2">
            <PhaseDot phase={h.phase} />
            <div className="min-w-0">
              {/* Titles may repeat: the data attributes say which host this is. */}
              <Link
                to={hostPath(h)}
                className="block truncate font-medium text-fg hover:text-accent-text hover:underline"
                title={multi ? `${h.namespace}/${h.name}` : h.name}
                data-host-namespace={h.namespace}
                data-host-name={h.name}
              >
                {hostTitle(h)}
              </Link>
              <div className="flex items-center gap-1 truncate text-xs text-muted">
                {showsObjectName(h) && (
                  <span className="truncate font-mono" data-testid="host-object-name">
                    {h.name}
                  </span>
                )}
                {showsObjectName(h) && <span aria-hidden>·</span>}
                <span className="font-mono">#{h.serverID}</span>
              </div>
            </div>
            {h.maintenance && <Wrench className="size-3.5 shrink-0 text-amber-500" aria-label="In maintenance" />}
            {isOperationActive(h.lastOperation?.state) && (
              <span title={`${h.lastOperation?.action ?? ''}: ${h.lastOperation?.state ?? ''}`}>
                <Spinner
                  className="size-3.5 text-accent"
                  label={`Operation ${h.lastOperation?.action ?? ''} ${h.lastOperation?.state === 'Pending' ? 'pending' : 'running'}`}
                />
              </span>
            )}
          </div>
        );
      },
      meta: { className: 'min-w-56' },
    }) as ColumnDef<Host, unknown>,
    col.accessor('phase', {
      header: 'Phase',
      sortingFn: (a, b) => phaseOrder(a.original.phase) - phaseOrder(b.original.phase),
      cell: ({ row }) => (
        <div className="flex flex-wrap items-center gap-1">
          <PhaseBadge phase={row.original.phase} acquisition={row.original.acquisition} hold={row.original.hold} disks={row.original.disks} />
          {row.original.disks?.waits && <DecideMark free={row.original.disks.free} />}
        </div>
      ),
    }) as ColumnDef<Host, unknown>,
    col.accessor('power', {
      header: 'Power',
      cell: ({ getValue }) => {
        const p = getValue();
        return (
          <span className="inline-flex items-center gap-1.5 whitespace-nowrap" data-testid="power-cell">
            <span aria-hidden className={cn('size-2 rounded-full', TONE_DOT[POWER_TONE[p] ?? 'neutral'])} />
            {p}
          </span>
        );
      },
    }) as ColumnDef<Host, unknown>,
    col.accessor('account', {
      header: 'Account',
      cell: ({ getValue }) => <span className="whitespace-nowrap">{getValue()}</span>,
    }) as ColumnDef<Host, unknown>,
    // Sorted by what it shows ("Hetzner Cloud" before "Hetzner Robot"),
    // ignoring case; the id stays the account type's field, as in
    // ?sort=provider.
    col.accessor((h) => providerLabel(h.provider, h.kind), {
      id: 'provider',
      header: 'Provider',
      sortingFn: 'text',
      cell: ({ row }) => <ProviderLabel type={row.original.provider} kind={row.original.kind} />,
    }) as ColumnDef<Host, unknown>,
    col.accessor('product', {
      header: 'Product',
      cell: ({ getValue }) => <span className="whitespace-nowrap">{getValue() || '—'}</span>,
    }) as ColumnDef<Host, unknown>,
    col.accessor('location', {
      header: 'Location',
      cell: ({ getValue }) => <span className="font-mono text-xs whitespace-nowrap">{getValue() || '—'}</span>,
    }) as ColumnDef<Host, unknown>,
    col.accessor('ipv4', {
      header: 'IPv4',
      sortingFn: ipv4Sort,
      cell: ({ row }) => <CopyValue value={row.original.ipv4} what={`IPv4 address of ${hostLabel(row.original)}`} />,
      meta: { className: 'min-w-32' },
    }) as ColumnDef<Host, unknown>,
    col.accessor('ipv6', {
      header: 'IPv6',
      cell: ({ row }) => <CopyValue value={row.original.ipv6} what={`IPv6 address of ${hostLabel(row.original)}`} className="max-w-52" />,
    }) as ColumnDef<Host, unknown>,
    col.accessor((h) => known(cpuWeight(h.hardware)), {
      id: 'cpu',
      header: 'CPU',
      sortUndefined: 'last',
      cell: ({ row }) => {
        const hw = row.original.hardware;
        if (!hw) return <span className="text-subtle">—</span>;
        return (
          <div className="min-w-0 max-w-56">
            <div className="truncate" title={hw.cpu.model}>
              {hw.cpu.model || '—'}
            </div>
            <div className="text-xs text-muted tabular">{formatCores(hw.cpu, row.original.kind)}</div>
          </div>
        );
      },
    }) as ColumnDef<Host, unknown>,
    col.accessor((h) => h.hardware?.memoryBytes, {
      id: 'memory',
      header: 'Memory',
      sortUndefined: 'last',
      cell: ({ row }) => <span className="whitespace-nowrap tabular">{formatMemory(row.original.hardware?.memoryBytes)}</span>,
      meta: { align: 'right' },
    }) as ColumnDef<Host, unknown>,
    col.accessor((h) => (h.hardware ? totalDiskBytes(h.hardware.disks) : undefined), {
      id: 'disks',
      header: 'Disks',
      sortUndefined: 'last',
      cell: ({ row }) => {
        const { hardware, disks } = row.original;
        // What is on them by the last look; the sentence names things as the server does.
        const on = disks?.sentence || (disks && disksWordLabel(disks.word));
        return (
          <div className="min-w-0 max-w-64">
            <span className="whitespace-nowrap">{summarizeDisks(hardware?.disks)}</span>
            {on && (
              <bdi className="line-clamp-3 text-xs text-muted" data-testid="disks-sentence">
                {on}
              </bdi>
            )}
          </div>
        );
      },
    }) as ColumnDef<Host, unknown>,
    col.accessor((h) => known(monthlyAmount(h.price)), {
      id: 'price',
      header: 'Price',
      sortUndefined: 'last',
      cell: ({ row }) => <PriceCell host={row.original} />,
      meta: { align: 'right' },
    }) as ColumnDef<Host, unknown>,
    col.accessor((h) => (h.lastSeen ? Date.parse(h.lastSeen) : undefined), {
      id: 'lastSeen',
      header: 'Last seen',
      sortUndefined: 'last',
      cell: ({ row }) => <RelativeTime time={row.original.lastSeen} className="text-muted" />,
    }) as ColumnDef<Host, unknown>,
  );
  return cols;
}
