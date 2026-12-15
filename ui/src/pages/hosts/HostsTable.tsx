// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import {
  flexRender,
  getCoreRowModel,
  getPaginationRowModel,
  getSortedRowModel,
  useReactTable,
  type OnChangeFn,
  type RowSelectionState,
  type SortingState,
  type VisibilityState,
} from '@tanstack/react-table';
import { ArrowDown, ArrowUp, ChevronLeft, ChevronRight, ChevronsUpDown } from 'lucide-react';
import { useMemo, useState, type MouseEvent } from 'react';
import { useNavigate } from 'react-router';
import type { Host } from '../../api/types';
import { Button } from '../../components/ui/Button';
import { Select } from '../../components/ui/form';
import { Skeleton } from '../../components/ui/misc';
import { formatNumber } from '../../lib/format';
import { hostPath, useMultiNamespace } from '../../lib/namespace';
import { cn, loadLocal, objectKey, saveLocal } from '../../lib/util';
import { buildHostColumns } from './columns';

const PAGE_SIZES = [25, 50, 100, 250];
const PAGE_SIZE_KEY = 'meshi.hosts.pageSize';

export interface HostsTableProps {
  hosts: Host[];
  loading: boolean;
  /** Shows the selection column. */
  selectable: boolean;
  /** Which rows have a checkbox: hosts the bulk actions may change. All when absent. */
  canSelect?: (host: Host) => boolean;
  sorting: SortingState;
  onSortingChange: OnChangeFn<SortingState>;
  rowSelection: RowSelectionState;
  onRowSelectionChange: OnChangeFn<RowSelectionState>;
  columnVisibility: VisibilityState;
  onColumnVisibilityChange: OnChangeFn<VisibilityState>;
  /** The page shown (0-based); a page past the last shows the last. */
  pageIndex: number;
  onPageIndexChange: (pageIndex: number) => void;
}

export function HostsTable({
  hosts,
  loading,
  selectable,
  canSelect,
  sorting,
  onSortingChange,
  rowSelection,
  onRowSelectionChange,
  columnVisibility,
  onColumnVisibilityChange,
  pageIndex: requestedPage,
  onPageIndexChange,
}: HostsTableProps) {
  const navigate = useNavigate();
  const multi = useMultiNamespace();
  const columns = useMemo(() => buildHostColumns({ selectable, multi }), [selectable, multi]);
  const [pageSize, setPageSize] = useState(() => {
    const size = loadLocal<number>(PAGE_SIZE_KEY, 50);
    return PAGE_SIZES.includes(size) ? size : 50;
  });
  // The page stays when the hosts change (events, refetches); the page
  // owner starts again at the first one when the filters or the order
  // change. A list that shrank shows its last page.
  const pagination = {
    pageIndex: Math.max(0, Math.min(requestedPage, Math.ceil(hosts.length / pageSize) - 1)),
    pageSize,
  };

  const table = useReactTable({
    data: hosts,
    columns,
    getRowId: objectKey,
    state: { sorting, rowSelection, columnVisibility, pagination },
    onSortingChange,
    onRowSelectionChange,
    onColumnVisibilityChange,
    onPaginationChange: (updater) => {
      const next = typeof updater === 'function' ? updater(pagination) : updater;
      if (next.pageSize !== pageSize) {
        saveLocal(PAGE_SIZE_KEY, next.pageSize);
        setPageSize(next.pageSize);
      }
      if (next.pageIndex !== pagination.pageIndex) onPageIndexChange(next.pageIndex);
    },
    enableRowSelection: selectable && canSelect ? (row) => canSelect(row.original) : selectable,
    enableSortingRemoval: true,
    autoResetPageIndex: false,
    getCoreRowModel: getCoreRowModel(),
    getSortedRowModel: getSortedRowModel(),
    getPaginationRowModel: getPaginationRowModel(),
  });

  const onRowClick = (e: MouseEvent<HTMLTableRowElement>, host: Host) => {
    // Links, buttons and checkboxes in the row do their own thing.
    if ((e.target as HTMLElement).closest('a,button,input,label,select')) return;
    if (window.getSelection()?.toString()) return; // the user is selecting text
    void navigate(hostPath(host));
  };

  const rows = table.getRowModel().rows;
  const { pageIndex } = pagination;
  const total = hosts.length;
  const first = total === 0 ? 0 : pageIndex * pageSize + 1;
  const last = Math.min(total, (pageIndex + 1) * pageSize);

  return (
    <div>
      <div className="overflow-x-auto">
        <table className="w-full border-collapse text-sm" aria-label="Hosts" aria-busy={loading} data-testid="hosts-table">
          <thead>
            {table.getHeaderGroups().map((hg) => (
              <tr key={hg.id} className="border-b border-border">
                {hg.headers.map((header) => {
                  const sorted = header.column.getIsSorted();
                  const meta = header.column.columnDef.meta;
                  return (
                    <th
                      key={header.id}
                      scope="col"
                      aria-sort={sorted === 'asc' ? 'ascending' : sorted === 'desc' ? 'descending' : undefined}
                      className={cn(
                        'h-9 bg-surface-2/50 px-3 text-left text-xs font-medium whitespace-nowrap text-muted',
                        meta?.align === 'right' && 'text-right',
                        meta?.className,
                      )}
                    >
                      {header.isPlaceholder ? null : header.column.getCanSort() ? (
                        <button
                          type="button"
                          onClick={header.column.getToggleSortingHandler()}
                          className={cn(
                            'inline-flex cursor-pointer items-center gap-1 rounded hover:text-fg',
                            sorted && 'text-fg',
                          )}
                        >
                          {flexRender(header.column.columnDef.header, header.getContext())}
                          {sorted === 'asc' ? (
                            <ArrowUp className="size-3" aria-hidden />
                          ) : sorted === 'desc' ? (
                            <ArrowDown className="size-3" aria-hidden />
                          ) : (
                            <ChevronsUpDown className="size-3 opacity-40" aria-hidden />
                          )}
                        </button>
                      ) : (
                        flexRender(header.column.columnDef.header, header.getContext())
                      )}
                    </th>
                  );
                })}
              </tr>
            ))}
          </thead>
          <tbody>
            {loading && rows.length === 0
              ? Array.from({ length: 8 }, (_, i) => (
                  <tr key={i} className="border-b border-border last:border-0">
                    {table.getVisibleLeafColumns().map((c) => (
                      <td key={c.id} className="h-12 px-3">
                        <Skeleton className={cn('h-3.5', c.id === 'name' ? 'w-40' : c.id === 'select' ? 'w-4' : 'w-16')} />
                      </td>
                    ))}
                  </tr>
                ))
              : rows.map((row) => (
                  <tr
                    key={row.id}
                    data-state={row.getIsSelected() ? 'selected' : undefined}
                    data-testid="host-row"
                    onClick={(e) => onRowClick(e, row.original)}
                    className={cn(
                      'cursor-pointer border-b border-border transition-colors last:border-0 hover:bg-surface-2/60',
                      row.getIsSelected() && 'bg-accent-soft/60 hover:bg-accent-soft',
                    )}
                  >
                    {row.getVisibleCells().map((cell) => {
                      const meta = cell.column.columnDef.meta;
                      return (
                        <td
                          key={cell.id}
                          className={cn('h-12 px-3 py-1.5 align-middle', meta?.align === 'right' && 'text-right', meta?.className)}
                        >
                          {flexRender(cell.column.columnDef.cell, cell.getContext())}
                        </td>
                      );
                    })}
                  </tr>
                ))}
          </tbody>
        </table>
      </div>
      {total > 0 && (
        <div className="flex flex-wrap items-center justify-between gap-3 border-t border-border px-3 py-2 text-xs text-muted">
          <span aria-live="polite" data-testid="pagination-range">
            {formatNumber(first)}–{formatNumber(last)} of {formatNumber(total)}
          </span>
          <div className="flex items-center gap-2">
            <label className="flex items-center gap-1.5">
              Rows per page
              <Select
                size="sm"
                value={String(pageSize)}
                onChange={(e) => table.setPageSize(Number(e.target.value))}
              >
                {PAGE_SIZES.map((s) => (
                  <option key={s} value={s}>
                    {s}
                  </option>
                ))}
              </Select>
            </label>
            <Button
              size="icon-sm"
              variant="ghost"
              aria-label="Previous page"
              disabled={!table.getCanPreviousPage()}
              onClick={() => table.previousPage()}
              icon={<ChevronLeft className="size-4" />}
            />
            <span className="tabular">
              {pageIndex + 1} / {Math.max(1, table.getPageCount())}
            </span>
            <Button
              size="icon-sm"
              variant="ghost"
              aria-label="Next page"
              disabled={!table.getCanNextPage()}
              onClick={() => table.nextPage()}
              icon={<ChevronRight className="size-4" />}
            />
          </div>
        </div>
      )}
    </div>
  );
}
