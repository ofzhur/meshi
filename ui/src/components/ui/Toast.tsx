// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { CircleAlert, CircleCheck, Info, X } from 'lucide-react';
import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from 'react';
import { cn } from '../../lib/util';
import { ToastContext, type ToastApi, type ToastInput, type ToastKind } from './toast-context';

interface ToastItem extends Required<Pick<ToastInput, 'title'>> {
  id: number;
  kind: ToastKind;
  description?: string;
}

const ICONS: Record<ToastKind, ReactNode> = {
  success: <CircleCheck className="size-4 text-emerald-500" aria-hidden />,
  error: <CircleAlert className="size-4 text-rose-500" aria-hidden />,
  info: <Info className="size-4 text-accent" aria-hidden />,
};

/** How long a toast stays, in ms; errors stay longer. */
const DURATION: Record<ToastKind, number> = { success: 4000, info: 5000, error: 9000 };
const MAX_TOASTS = 4;

export function ToastProvider({ children }: { children: ReactNode }) {
  const [items, setItems] = useState<ToastItem[]>([]);
  const nextId = useRef(1);

  const dismiss = useCallback((id: number) => setItems((cur) => cur.filter((t) => t.id !== id)), []);

  const show = useCallback((t: ToastInput) => {
    const item: ToastItem = { id: nextId.current++, kind: t.kind ?? 'info', title: t.title };
    if (t.description) item.description = t.description;
    setItems((cur) => [...cur.slice(-(MAX_TOASTS - 1)), item]);
  }, []);

  const api = useMemo<ToastApi>(
    () => ({
      show,
      success: (title, description) => show({ kind: 'success', title, ...(description ? { description } : {}) }),
      error: (title, description) => show({ kind: 'error', title, ...(description ? { description } : {}) }),
      info: (title, description) => show({ kind: 'info', title, ...(description ? { description } : {}) }),
    }),
    [show],
  );

  return (
    <ToastContext.Provider value={api}>
      {children}
      <div
        aria-live="polite"
        aria-label="Notifications"
        role="region"
        className="pointer-events-none fixed right-4 bottom-4 z-50 flex w-[22rem] max-w-[calc(100vw-2rem)] flex-col gap-2"
      >
        {items.map((t) => (
          <ToastView key={t.id} item={t} onDismiss={() => dismiss(t.id)} />
        ))}
      </div>
    </ToastContext.Provider>
  );
}

function ToastView({ item, onDismiss }: { item: ToastItem; onDismiss: () => void }) {
  const [hover, setHover] = useState(false);
  useEffect(() => {
    if (hover) return;
    const t = setTimeout(onDismiss, DURATION[item.kind]);
    return () => clearTimeout(t);
  }, [hover, item.kind, onDismiss]);
  return (
    <div
      role={item.kind === 'error' ? 'alert' : 'status'}
      onMouseEnter={() => setHover(true)}
      onMouseLeave={() => setHover(false)}
      className={cn(
        'pointer-events-auto flex animate-slide-up items-start gap-2.5 rounded-lg border bg-surface px-3.5 py-3 shadow-lg',
        item.kind === 'error' ? 'border-rose-300 dark:border-rose-900' : 'border-border',
      )}
    >
      <span className="mt-0.5">{ICONS[item.kind]}</span>
      <div className="min-w-0 flex-1">
        <p className="text-sm font-medium text-fg">{item.title}</p>
        {item.description && <p className="mt-0.5 text-xs break-words whitespace-pre-line text-muted">{item.description}</p>}
      </div>
      <button
        type="button"
        onClick={onDismiss}
        aria-label="Dismiss notification"
        className="-mr-1 cursor-pointer rounded p-0.5 text-muted hover:bg-surface-2 hover:text-fg"
      >
        <X className="size-3.5" />
      </button>
    </div>
  );
}
