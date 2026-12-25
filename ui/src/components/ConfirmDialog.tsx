// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { CircleAlert, TriangleAlert } from 'lucide-react';
import { useId, useState, type ReactNode } from 'react';
import { Button } from './ui/Button';
import { Dialog, type DialogProps } from './ui/Dialog';
import { Input } from './ui/form';

export interface ConfirmDialogProps {
  open: boolean;
  onClose: () => void;
  onConfirm: () => void;
  title: ReactNode;
  children?: ReactNode;
  confirmLabel: string;
  /** The label of the button that closes the dialog without acting; "Cancel" by default. */
  cancelLabel?: string;
  /** Red button and a warning icon. */
  danger?: boolean;
  /** The text the user must type to confirm (a host or account name). */
  typeToConfirm?: string;
  /**
   * What typeToConfirm is, where the title names the object otherwise
   * ("the host's object name"): the label then says which name to type.
   */
  typeToConfirmWhat?: string;
  /**
   * What the typed text agrees to, where the dialog follows what it shows: with
   * another value it has to be typed again. It says so of what is still read, too:
   * '' is for a dialog that does not change while it is open.
   */
  agreesTo?: string;
  /** Wider than a question of a few lines, and what scrolls then, as of Dialog. */
  size?: DialogProps['size'];
  scrolls?: DialogProps['scrolls'];
  /** Whether everything that has to be chosen is; the children say what is not. */
  ready?: boolean;
  busy?: boolean;
  /**
   * Why the action failed, shown in the dialog: a modal dialog makes the
   * rest of the page inert, toasts included.
   */
  error?: ReactNode;
}

/**
 * Asks before an action; hard ones need the object's name typed. A
 * dangerous one opens with the focus on Cancel, so a second Enter does
 * not confirm it.
 */
export function ConfirmDialog({
  open,
  onClose,
  onConfirm,
  title,
  children,
  confirmLabel,
  cancelLabel,
  danger = false,
  typeToConfirm,
  typeToConfirmWhat,
  agreesTo = '',
  size = 'sm',
  scrolls,
  ready = true,
  busy = false,
  error,
}: ConfirmDialogProps) {
  return (
    <Dialog
      open={open}
      onClose={onClose}
      title={title}
      size={size}
      scrolls={scrolls}
      busy={busy}
      onSubmit={undefined}
    >
      <ConfirmBody
        onClose={onClose}
        onConfirm={onConfirm}
        confirmLabel={confirmLabel}
        cancelLabel={cancelLabel}
        danger={danger}
        typeToConfirm={typeToConfirm}
        typeToConfirmWhat={typeToConfirmWhat}
        agreesTo={agreesTo}
        ready={ready}
        busy={busy}
        error={error}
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
  cancelLabel = 'Cancel',
  danger,
  typeToConfirm,
  typeToConfirmWhat,
  agreesTo = '',
  ready,
  busy,
  error,
  children,
}: Omit<ConfirmDialogProps, 'open' | 'title' | 'size' | 'scrolls'>) {
  const id = useId();
  const [input, setInput] = useState({ text: '', to: '' });
  const changed = input.text !== '' && input.to !== '' && input.to !== agreesTo;
  const typed = changed ? '' : input.text;
  const ok = ready && (!typeToConfirm || typed === typeToConfirm);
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
            Type {typeToConfirmWhat && <>{typeToConfirmWhat} </>}
            <span className="font-mono font-semibold text-fg select-all">{typeToConfirm}</span> to confirm
          </label>
          <Input
            id={id}
            mono
            autoComplete="off"
            spellCheck={false}
            value={typed}
            onChange={(e) => setInput({ text: e.target.value, to: agreesTo })}
            aria-label={`Type ${typeToConfirmWhat ? `${typeToConfirmWhat} ` : ''}${typeToConfirm} to confirm`}
          />
          {/* A live region has to be there before its text. */}
          <p role="status" className="text-xs text-amber-800 empty:hidden dark:text-amber-300" data-testid="confirm-changed">
            {changed && 'What it says above has changed since you typed that. Read it again, and type it once more.'}
          </p>
        </div>
      )}
      {error && (
        <p
          role="alert"
          className="mt-4 flex items-start gap-2 rounded-md bg-rose-50 px-3 py-2 text-xs break-words whitespace-pre-line text-rose-800 dark:bg-rose-500/10 dark:text-rose-300"
        >
          <CircleAlert className="mt-0.5 size-3.5 shrink-0" aria-hidden />
          <span className="min-w-0">{error}</span>
        </p>
      )}
      <div className="-mx-5 mt-5 -mb-4 flex justify-end gap-2 rounded-b-xl border-t border-border bg-surface-2/60 px-5 py-3">
        <Button onClick={onClose} disabled={busy} data-autofocus={danger && !typeToConfirm ? true : undefined}>
          {cancelLabel}
        </Button>
        <Button
          type="submit"
          variant={danger ? 'danger' : 'primary'}
          disabled={!ok}
          loading={busy}
          data-autofocus={danger || typeToConfirm ? undefined : true}
        >
          {confirmLabel}
        </Button>
      </div>
    </form>
  );
}
