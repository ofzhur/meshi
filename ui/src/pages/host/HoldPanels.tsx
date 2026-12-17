// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { Hand, LockOpen } from 'lucide-react';
import { useState } from 'react';
import { ApiError, errorMessage } from '../../api/client';
import { useHostAction } from '../../api/queries';
import type { HostDetail } from '../../api/types';
import { ConfirmDialog } from '../../components/ConfirmDialog';
import { HoldNoteDialog } from '../../components/HoldNoteDialog';
import { Button } from '../../components/ui/Button';
import { Card } from '../../components/ui/misc';
import { useToast } from '../../components/ui/toast-context';
import { afterRelease, holdLine, releasedHold } from '../../lib/hold';
import { hostTitle } from '../../lib/host';
import { ACTION_HELP, isOperationActive } from '../../lib/status';

/** Leaves a server alone: nothing is installed on it until someone releases it. */
export function HoldDialog({ host, onClose }: { host: HostDetail; onClose: () => void }) {
  const toast = useToast();
  const hold = useHostAction();
  const err = hold.error;
  const noteError = err instanceof ApiError && err.status === 422 ? (err.fieldErrors['params.note'] ?? null) : null;
  return (
    <HoldNoteDialog
      title={`Leave ${hostTitle(host)} alone?`}
      description={ACTION_HELP.hold}
      confirmLabel="Leave it alone"
      busy={hold.isPending}
      error={err && !noteError ? errorMessage(err) : null}
      noteError={noteError}
      onClose={onClose}
      onHold={(note) =>
        hold.mutate(
          { host, action: 'hold', ...(note ? { params: { note } } : {}) },
          {
            onSuccess: () => {
              toast.success('Asked to leave the server alone', `${hostTitle(host)} is Held in a moment.`);
              onClose();
            },
          },
        )
      }
    />
  );
}

/**
 * Who holds a host, since when and why, and for those who may
 * (hosts.install in its namespace) Release….
 */
export function HeldBanner({ host, canRelease }: { host: HostDetail; canRelease: boolean }) {
  const [open, setOpen] = useState(false);
  const { hold } = host;
  if (!hold) return null;
  const busy = isOperationActive(host.lastOperation?.state);
  return (
    <Card aria-label="Held" className="border-border-strong bg-surface-2/60 px-5 py-4" data-testid="held-banner">
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div className="min-w-0 space-y-1 text-sm">
          <p className="flex flex-wrap items-center gap-1.5 font-medium">
            <Hand className="size-4 text-muted" aria-hidden />
            <span data-testid="hold-line">{holdLine(hold)}</span>
          </p>
          {hold.note && (
            <p className="break-words" data-testid="hold-note">
              {hold.note}
            </p>
          )}
          <p className="text-xs text-muted">
            No cluster claims the host, nothing is installed on it, and meshi starts nothing on the server by itself until
            someone releases it.{!canRelease && ' Releasing it needs the permission hosts.install.'}
          </p>
        </div>
        {canRelease && (
          <Button
            size="sm"
            icon={<LockOpen className="size-3.5" />}
            onClick={() => setOpen(true)}
            disabled={busy}
            title={busy ? 'An operation is running on this host' : undefined}
          >
            Release…
          </Button>
        )}
      </div>
      {open && <ReleaseDialog host={host} onClose={() => setOpen(false)} />}
    </Card>
  );
}

/** Says which hold a release ends and what the host is then, and releases it. */
function ReleaseDialog({ host, onClose }: { host: HostDetail; onClose: () => void }) {
  const toast = useToast();
  const release = useHostAction();
  const { phase, why } = afterRelease(host);
  return (
    <ConfirmDialog
      open
      onClose={onClose}
      busy={release.isPending}
      error={release.error ? errorMessage(release.error) : null}
      title={`Release ${hostTitle(host)}?`}
      confirmLabel="Release"
      onConfirm={() =>
        release.mutate(
          { host, action: 'release' },
          {
            onSuccess: () => {
              toast.success('Release requested', `${hostTitle(host)} is ${phase} in a moment.`);
              onClose();
            },
          },
        )
      }
    >
      {host.hold && (
        <p className="break-words" data-testid="release-hold">
          {releasedHold(host.hold)}
        </p>
      )}
      <p data-testid="release-phase">
        Afterwards the host is <span className="font-medium">{phase}</span>
        {why ? `: ${why}.` : ': a cluster may claim it.'}
      </p>
      <p className="text-xs text-muted">The server is not touched, and its disks are kept as they are.</p>
    </ConfirmDialog>
  );
}
