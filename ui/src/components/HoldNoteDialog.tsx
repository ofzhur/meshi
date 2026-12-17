// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { CircleAlert } from 'lucide-react';
import { useId, useState, type ReactNode } from 'react';
import { byteLength } from '../lib/acquisition';
import { checkHoldNote, MAX_HOLD_NOTE } from '../lib/hold';
import { Button } from './ui/Button';
import { Dialog } from './ui/Dialog';
import { fieldAria } from './ui/field';
import { Field, Input } from './ui/form';

/**
 * Asks why servers are left alone, for one host and for a selection.
 * Nobody has to say why, and nobody types a name: nothing is lost by it.
 */
export function HoldNoteDialog({
  title,
  description,
  confirmLabel,
  busy,
  error,
  noteError,
  onClose,
  onHold,
  children,
}: {
  title: string;
  description: string;
  confirmLabel: string;
  busy: boolean;
  /** Why the last try failed. */
  error: string | null;
  /** What the API found wrong with the note. */
  noteError?: string | null;
  onClose: () => void;
  onHold: (note: string) => void;
  children?: ReactNode;
}) {
  const id = useId();
  const [note, setNote] = useState('');
  const [problem, setProblem] = useState<string | null>(null);
  const shown = problem ?? noteError ?? null;
  return (
    <Dialog
      open
      size="sm"
      onClose={onClose}
      busy={busy}
      title={title}
      description={description}
      onSubmit={() => {
        const found = checkHoldNote(note);
        setProblem(found);
        if (!found) onHold(note.trim());
      }}
      footer={
        <>
          <Button onClick={onClose} disabled={busy}>
            Cancel
          </Button>
          <Button type="submit" variant="primary" loading={busy}>
            {confirmLabel}
          </Button>
        </>
      }
    >
      <div className="grid gap-4">
        {error && (
          <p
            role="alert"
            className="flex items-start gap-2 rounded-md bg-rose-50 px-3 py-2 text-xs break-words whitespace-pre-line text-rose-800 dark:bg-rose-500/10 dark:text-rose-300"
          >
            <CircleAlert className="mt-0.5 size-3.5 shrink-0" aria-hidden />
            <span className="min-w-0">{error}</span>
          </p>
        )}
        {children}
        <Field
          id={`${id}-note`}
          label="Why (optional)"
          error={shown}
          help={`Everybody who sees the host reads it; ${byteLength(note.trim())} of ${MAX_HOLD_NOTE} bytes.`}
        >
          <Input
            {...fieldAria(`${id}-note`, shown, true)}
            autoComplete="off"
            placeholder="runs the old shop"
            value={note}
            onChange={(e) => setNote(e.target.value)}
          />
        </Field>
      </div>
    </Dialog>
  );
}
