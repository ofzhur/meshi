// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { TriangleAlert } from 'lucide-react';
import { useId, useState, type ReactNode } from 'react';
import { Button } from './ui/Button';
import { Dialog } from './ui/Dialog';
import { Input } from './ui/form';

export interface ConfirmDialogProps {
  open: boolean;
  onClose: () => void;
  onConfirm: () => void;
  title: ReactNode;
  children?: ReactNode;
  confirmLabel: string;
  /** Red button and a warning icon. */
  danger?: boolean;
  /** The text the user must type to confirm (a host or account name). */
  typeToConfirm?: string;
  busy?: boolean;
}

/** Asks before an action; hard ones need the object's name typed. */
export function ConfirmDialog({
  open,
  onClose,
  onConfirm,
  title,
  children,
  confirmLabel,
  danger = false,
  typeToConfirm,
  busy = false,
}: ConfirmDialogProps) {
  return (
    <Dialog
      open={open}
      onClose={onClose}
      title={title}
      size="sm"
      busy={busy}
      onSubmit={undefined}
    >
      <ConfirmBody
        onClose={onClose}
        onConfirm={onConfirm}
        confirmLabel={confirmLabel}
        danger={danger}
        typeToConfirm={typeToConfirm}
        busy={busy}
      >
        {children}
      </ConfirmBody>
    </Dialog>
  );
}

function ConfirmBody({
  onClose,
  onConfirm,
  confirmLabel,
  danger,
  typeToConfirm,
  busy,
  children,
}: Omit<ConfirmDialogProps, 'open' | 'title'>) {
  const id = useId();
  const [typed, setTyped] = useState('');
  const ok = !typeToConfirm || typed === typeToConfirm;
  return (
    <form
      noValidate
      onSubmit={(e) => {
        e.preventDefault();
        if (ok && !busy) onConfirm();
      }}
    >
      <div className="flex gap-3">
        {danger && (
          <div className="flex size-8 shrink-0 items-center justify-center rounded-full bg-rose-100 text-rose-600 dark:bg-rose-500/15 dark:text-rose-400">
            <TriangleAlert className="size-4" aria-hidden />
          </div>
        )}
        <div className="min-w-0 flex-1 space-y-3 text-sm text-fg">{children}</div>
      </div>
      {typeToConfirm && (
        <div className="mt-4 space-y-1.5">
          <label htmlFor={id} className="block text-xs text-muted">
            Type <span className="font-mono font-semibold text-fg select-all">{typeToConfirm}</span> to confirm
          </label>
          <Input
            id={id}
            mono
            autoComplete="off"
            spellCheck={false}
            value={typed}
            onChange={(e) => setTyped(e.target.value)}
            aria-label={`Type ${typeToConfirm} to confirm`}
          />
        </div>
      )}
      <div className="-mx-5 mt-5 -mb-4 flex justify-end gap-2 rounded-b-xl border-t border-border bg-surface-2/60 px-5 py-3">
        <Button onClick={onClose} disabled={busy}>
          Cancel
        </Button>
        <Button type="submit" variant={danger ? 'danger' : 'primary'} disabled={!ok} loading={busy} data-autofocus={typeToConfirm ? undefined : true}>
          {confirmLabel}
        </Button>
      </div>
    </form>
  );
}
