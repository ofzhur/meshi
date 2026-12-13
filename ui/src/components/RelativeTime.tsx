// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { formatDateTime, formatRelative } from '../lib/format';
import { useNow } from '../lib/hooks';
import { cn } from '../lib/util';

/** "3 minutes ago", with the exact time as its title; kept current. */
export function RelativeTime({ time, className }: { time: string | null | undefined; className?: string }) {
  const now = useNow();
  if (!time) return <span className={cn('text-subtle', className)}>—</span>;
  return (
    <time dateTime={time} title={formatDateTime(time)} className={cn('whitespace-nowrap', className)}>
      {formatRelative(time, now)}
    </time>
  );
}
