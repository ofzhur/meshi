// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import '@tanstack/react-table';

declare module '@tanstack/react-table' {
  // The column options the hosts table reads from `meta`.
  // eslint-disable-next-line @typescript-eslint/no-unused-vars
  interface ColumnMeta<TData extends RowData, TValue> {
    /** Classes of the column's cells. */
    className?: string;
    align?: 'left' | 'right';
  }
}
