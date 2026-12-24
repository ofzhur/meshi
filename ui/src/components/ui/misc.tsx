// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { useId, type HTMLAttributes, type ReactNode, type Ref } from 'react';
import { cn } from '../../lib/util';

/** A hint shown on hover and keyboard focus of its child. */
export function Tooltip({
  content,
  children,
  side = 'top',
  align = 'center',
  className,
}: {
  content: ReactNode;
  children: ReactNode;
  side?: 'top' | 'bottom';
  /** 'end' beside the window's right edge: a centred one would reach past it, and widen the page, hidden too. */
  align?: 'center' | 'end';
  className?: string;
}) {
  const id = useId();
  if (!content) return <>{children}</>;
  return (
    <span className={cn('group/tt relative inline-flex', className)} aria-describedby={id}>
      {children}
      <span
        id={id}
        role="tooltip"
        className={cn(
          'pointer-events-none absolute z-50 w-max max-w-72 rounded-md bg-stone-900 px-2 py-1 text-xs font-normal text-white opacity-0 shadow-lg transition-opacity delay-300 dark:bg-slate-700',
          'group-focus-within/tt:opacity-100 group-hover/tt:opacity-100',
          side === 'top' ? 'bottom-full mb-1.5' : 'top-full mt-1.5',
          align === 'center' ? 'left-1/2 -translate-x-1/2' : 'right-0',
        )}
      >
        {content}
      </span>
    </span>
  );
}

export function Skeleton({ className }: { className?: string }) {
  return <div aria-hidden className={cn('animate-pulse rounded bg-surface-3/70', className)} />;
}

/**
 * EmptyState fills a place that has nothing to show. `illustration` (a
 * Mascot: Benihime asleep, puzzled, sniffing…) takes the place of the small
 * `icon` where there is room for it.
 */
export function EmptyState({
  icon,
  illustration,
  title,
  description,
  action,
  className,
}: {
  icon?: ReactNode;
  illustration?: ReactNode;
  title: ReactNode;
  description?: ReactNode;
  action?: ReactNode;
  className?: string;
}) {
  return (
    <div className={cn('flex flex-col items-center justify-center gap-2 px-6 py-14 text-center', className)}>
      {illustration ? (
        <div className="mb-1">{illustration}</div>
      ) : (
        icon && <div className="mb-1 flex size-11 items-center justify-center rounded-full bg-surface-2 text-muted">{icon}</div>
      )}
      <p className="text-sm font-semibold text-fg">{title}</p>
      {description && <div className="max-w-md text-sm text-muted">{description}</div>}
      {action && <div className="mt-3">{action}</div>}
    </div>
  );
}

export function Kbd({ children }: { children: ReactNode }) {
  return (
    <kbd className="rounded border border-border-strong bg-surface-2 px-1.5 font-mono text-[10px] leading-4 text-muted">
      {children}
    </kbd>
  );
}

export function Card({ className, children, ...rest }: HTMLAttributes<HTMLElement> & { ref?: Ref<HTMLElement> }) {
  return (
    <section className={cn('rounded-xl border border-border bg-surface shadow-xs dark:shadow-none', className)} {...rest}>
      {children}
    </section>
  );
}

/** A card with a heading row. */
export function Panel({
  title,
  actions,
  children,
  className,
  bodyClassName,
  id,
  'data-testid': testId,
}: {
  title: ReactNode;
  actions?: ReactNode;
  children: ReactNode;
  className?: string;
  bodyClassName?: string;
  id?: string;
  'data-testid'?: string;
}) {
  const headingId = useId();
  return (
    <Card className={className} aria-labelledby={headingId} id={id} data-testid={testId}>
      <div className="flex min-h-11 items-center justify-between gap-3 border-b border-border px-4 py-2">
        <h2 id={headingId} className="text-sm font-semibold text-fg">
          {title}
        </h2>
        {actions && <div className="flex items-center gap-2">{actions}</div>}
      </div>
      <div className={cn('p-4', bodyClassName)}>{children}</div>
    </Card>
  );
}

/** A definition list of label/value rows. */
export function DefinitionList({
  items,
  className,
}: {
  items: { label: ReactNode; value: ReactNode; key?: string }[];
  className?: string;
}) {
  return (
    <dl className={cn('grid grid-cols-[minmax(7rem,auto)_1fr] gap-x-4 gap-y-2 text-sm', className)}>
      {items.map((it, i) => (
        <div key={it.key ?? i} className="contents">
          <dt className="text-muted">{it.label}</dt>
          <dd className="min-w-0 break-words text-fg">{it.value}</dd>
        </div>
      ))}
    </dl>
  );
}
