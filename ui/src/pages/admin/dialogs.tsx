// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { KeyRound, UserPlus } from 'lucide-react';
import { useId, useState, type ReactNode } from 'react';
import { CopyButton } from '../../components/CopyButton';
import { RelativeTime } from '../../components/RelativeTime';
import { Button } from '../../components/ui/Button';
import { Dialog } from '../../components/ui/Dialog';
import { fieldAria } from '../../components/ui/field';
import { Checkbox, Field, Input } from '../../components/ui/form';
import { formatDateTime } from '../../lib/format';
import { ReasonField, RefusalAlert } from './parts';
import { reasonProblem } from './text';

export interface ReasonDialogProps {
  title: string;
  /** What the change does. */
  children?: ReactNode;
  confirmLabel: string;
  danger?: boolean;
  busy: boolean;
  /** The API's refusal, shown in the dialog with its reason. */
  error: unknown;
  /** A choice beside the reason, such as "Also reset two-factor authentication". */
  option?: { label: string; help: string };
  /** The name to type before the change is made (delete). */
  typeToConfirm?: string;
  onConfirm: (reason: string, option: boolean) => void;
  onClose: () => void;
}

/** Asks for the reason of a change to someone's access, which the audit log records. */
export function ReasonDialog({
  title,
  children,
  confirmLabel,
  danger = false,
  busy,
  error,
  option,
  typeToConfirm,
  onConfirm,
  onClose,
}: ReasonDialogProps) {
  const id = useId();
  const [reason, setReason] = useState('');
  const [typed, setTyped] = useState('');
  const [checked, setChecked] = useState(false);
  const [tried, setTried] = useState(false);
  const problem = reasonProblem(reason);
  const typedOk = !typeToConfirm || typed === typeToConfirm;

  return (
    <Dialog
      open
      onClose={onClose}
      busy={busy}
      size="sm"
      title={title}
      onSubmit={() => {
        setTried(true);
        if (problem || !typedOk || busy) return;
        onConfirm(reason.trim(), checked);
      }}
      footer={
        <>
          <Button onClick={onClose} disabled={busy}>
            Cancel
          </Button>
          <Button type="submit" variant={danger ? 'danger' : 'primary'} loading={busy} disabled={!typedOk}>
            {confirmLabel}
          </Button>
        </>
      }
    >
      <div className="space-y-4 text-sm">
        {children && <div className="space-y-2">{children}</div>}
        <ReasonField id={`${id}-reason`} value={reason} onChange={setReason} error={tried ? problem : null} disabled={busy} />
        {option && (
          <div className="flex items-start gap-2">
            <Checkbox id={`${id}-option`} className="mt-0.5" checked={checked} disabled={busy} onChange={(e) => setChecked(e.target.checked)} aria-describedby={`${id}-option-help`} />
            <div>
              <label htmlFor={`${id}-option`} className="text-sm font-medium">
                {option.label}
              </label>
              <p id={`${id}-option-help`} className="text-xs text-muted">
                {option.help}
              </p>
            </div>
          </div>
        )}
        {typeToConfirm && (
          <Field id={`${id}-typed`} label={<>Type <span className="font-mono font-semibold select-all">{typeToConfirm}</span> to confirm</>}>
            <Input
              {...fieldAria(`${id}-typed`, null)}
              mono
              autoComplete="off"
              spellCheck={false}
              value={typed}
              disabled={busy}
              aria-label={`Type ${typeToConfirm} to confirm`}
              onChange={(e) => setTyped(e.target.value)}
            />
          </Field>
        )}
        <RefusalAlert error={error} />
      </div>
    </Dialog>
  );
}

/**
 * A temporary password, shown once: meshi does not keep it readable. The
 * user chooses a new one at the next sign-in.
 */
export function TemporaryPasswordDialog({
  user,
  password,
  expiresAt,
  created,
  resetMFA,
  onGrant,
  onClose,
}: {
  user: string;
  password: string;
  expiresAt: string;
  /** A new user: the dialog says so and offers to grant a role. */
  created: boolean;
  /** The authenticator and the recovery codes went with the old password. */
  resetMFA: boolean;
  onGrant?: () => void;
  onClose: () => void;
}) {
  return (
    <Dialog
      open
      onClose={onClose}
      size="sm"
      title={
        created
          ? `User ${user} created`
          : resetMFA
            ? `Password and two-factor authentication of ${user} reset`
            : `Password of ${user} reset`
      }
      description="The temporary password is shown only now. Copy it before you close this dialog."
      footer={
        <>
          {onGrant && (
            <Button className="mr-auto" icon={<UserPlus className="size-4" />} onClick={onGrant}>
              Grant a role…
            </Button>
          )}
          <Button variant="primary" onClick={onClose} data-autofocus>
            Done
          </Button>
        </>
      }
    >
      <div className="space-y-3 text-sm">
        <div className="flex items-center gap-2 rounded-md border border-border bg-surface-2 px-3 py-2">
          <KeyRound className="size-4 shrink-0 text-muted" aria-hidden />
          <code className="min-w-0 flex-1 font-mono text-sm break-all select-all" aria-label="Temporary password" data-testid="temporary-password">
            {password}
          </code>
          <CopyButton value={password} what="the temporary password" />
        </div>
        <p>
          Give it to {user} through a channel you trust. At the next sign-in they choose their own password
          {created || resetMFA ? ' and set up two-factor authentication when it is required' : ''}.
          {resetMFA && ' Their old password, authenticator app and recovery codes no longer work.'}
        </p>
        <p className="text-muted">
          It stops working <RelativeTime time={expiresAt} /> ({formatDateTime(expiresAt)}). meshi does not show it again: if
          it is lost, reset the password.
        </p>
      </div>
    </Dialog>
  );
}
