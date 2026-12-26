// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { X } from 'lucide-react';
import { useEffect, useId, useRef, type ReactNode } from 'react';
import { cn } from '../../lib/util';
import { Button } from './Button';

export interface DialogProps {
  open: boolean;
  onClose: () => void;
  title: ReactNode;
  description?: ReactNode;
  children?: ReactNode;
  /** Buttons at the bottom, right-aligned. */
  footer?: ReactNode;
  size?: 'sm' | 'md' | 'lg';
  /** Keeps the dialog open on Escape and backdrop clicks (while saving). */
  busy?: boolean;
  /** Wraps the body and footer in a form with this submit handler. */
  onSubmit?: () => void;
  /**
   * What scrolls on a screen too low for the dialog: the body, with the
   * buttons in sight all the time, or the whole of it. The latter is for
   * buttons that agree to what stands above them: the way to them leads
   * past it.
   */
  scrolls?: 'body' | 'whole';
  className?: string;
}

const SIZES = { sm: 'w-[26rem]', md: 'w-[34rem]', lg: 'w-[46rem]' };

/** A modal dialog on the native <dialog>: focus trap, Escape and backdrop come with it. */
export function Dialog({
  open,
  onClose,
  title,
  description,
  children,
  footer,
  size = 'md',
  busy = false,
  onSubmit,
  scrolls = 'body',
  className,
}: DialogProps) {
  if (!open) return null;
  return (
    <DialogInner
      onClose={onClose}
      title={title}
      description={description}
      footer={footer}
      size={size}
      busy={busy}
      onSubmit={onSubmit}
      scrolls={scrolls}
      className={className}
    >
      {children}
    </DialogInner>
  );
}

function DialogInner({
  onClose,
  title,
  description,
  children,
  footer,
  size = 'md',
  busy,
  onSubmit,
  scrolls,
  className,
}: Omit<DialogProps, 'open'>) {
  const whole = scrolls === 'whole';
  const ref = useRef<HTMLDialogElement>(null);
  const titleId = useId();
  const descId = useId();
  const busyRef = useRef(busy);
  const onCloseRef = useRef(onClose);
  useEffect(() => {
    busyRef.current = busy;
    onCloseRef.current = onClose;
  });

  useEffect(() => {
    const d = ref.current;
    if (!d) return;
    const previous = document.activeElement as HTMLElement | null;
    if (!d.open) d.showModal();
    // Focus what the dialog chose, else the first field, else the dialog itself
    // (not the close button). A long dialog may have that field at its end, below
    // what is to be read first: it scrolls once somebody types, or goes on with Tab.
    const chosen = d.querySelector<HTMLElement>('[data-autofocus]');
    const first = d.querySelector<HTMLElement>('input:not([type=hidden]):not([type=checkbox]):not([type=radio]), textarea, select');
    if (chosen) chosen.focus();
    else (first ?? d).focus({ preventScroll: true });
    const onCancel = (e: Event) => {
      e.preventDefault();
      if (!busyRef.current) onCloseRef.current();
    };
    d.addEventListener('cancel', onCancel);
    return () => {
      d.removeEventListener('cancel', onCancel);
      if (d.open) d.close();
      previous?.focus?.();
    };
  }, []);

  const body = (
    <>
      <div className="flex shrink-0 items-start justify-between gap-4 border-b border-border px-5 py-4">
        <div className="min-w-0">
          <h2 id={titleId} className="text-base font-semibold text-fg">
            {title}
          </h2>
          {description && (
            <div id={descId} className="mt-1 text-sm text-muted">
              {description}
            </div>
          )}
        </div>
        <Button
          variant="ghost"
          size="icon-sm"
          aria-label="Close"
          onClick={() => !busy && onClose()}
          disabled={busy}
          icon={<X className="size-4" />}
        />
      </div>
      {children && <div className={cn('px-5 py-4', !whole && 'max-h-[70vh] min-h-0 overflow-y-auto')}>{children}</div>}
      {footer && (
        <div className="flex shrink-0 flex-wrap items-center justify-end gap-2 rounded-b-xl border-t border-border bg-surface-2/60 px-5 py-3">
          {footer}
        </div>
      )}
    </>
  );

  return (
    <dialog
      ref={ref}
      aria-labelledby={titleId}
      aria-describedby={description ? descId : undefined}
      tabIndex={-1}
      onMouseDown={(e) => {
        // A click on the backdrop lands on the dialog element itself.
        if (e.target === ref.current && !busy) onClose();
      }}
      className={cn('animate-slide-up outline-none', SIZES[size])}
    >
      <div
        className={cn(
          'max-h-[calc(100dvh-2rem)] rounded-xl border border-border bg-surface text-fg shadow-2xl',
          whole ? 'overflow-y-auto' : 'flex flex-col',
          className,
        )}
      >
        {onSubmit ? (
          <form
            noValidate
            className={whole ? undefined : 'flex min-h-0 flex-col'}
            onSubmit={(e) => {
              e.preventDefault();
              onSubmit();
            }}
          >
            {body}
          </form>
        ) : (
          body
        )}
      </div>
    </dialog>
  );
}
