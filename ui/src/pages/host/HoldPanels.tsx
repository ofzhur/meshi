// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { Hand, LockOpen } from 'lucide-react';
import { useId, useState } from 'react';
import { ApiError, errorMessage } from '../../api/client';
import { useHostAction } from '../../api/queries';
import type { HostDetail, HostHold } from '../../api/types';
import { ConfirmDialog } from '../../components/ConfirmDialog';
import { HoldNoteDialog } from '../../components/HoldNoteDialog';
import { Button } from '../../components/ui/Button';
import { Card } from '../../components/ui/misc';
import { useToast } from '../../components/ui/toast-context';
import { isGivenBack } from '../../lib/giveBack';
import { afterRelease, holdLine, releasedHold } from '../../lib/hold';
import { hostTitle } from '../../lib/host';
import { endsOwnMove } from '../../lib/newServers';
import { busyProblem, isClaimed } from '../../lib/power';
import { ACTION_HELP } from '../../lib/status';

/** Leaves a server alone: nothing is installed on it until someone releases it. */
export function HoldDialog({ host, onClose }: { host: HostDetail; onClose: () => void }) {
  const toast = useToast();
  const hold = useHostAction();
  const err = hold.error;
  const noteError = err instanceof ApiError && err.status === 422 ? (err.fieldErrors['params.note'] ?? null) : null;
  return (
    <HoldNoteDialog
      title={`Leave ${hostTitle(host)} alone?`}
      description={[ACTION_HELP.hold, endsOwnMove(host, 'hold')].filter(Boolean).join(' ')}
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

/** What a hold keeps from a host. An install's keeps out clusters, not the next install; one of a cluster's own install stands beside its claim. */
function holdMeans(host: HostDetail, hold: HostHold): string {
  if (isGivenBack(host)) return 'The host is being given back. The hold goes with the claim, and stays only where the server is not free then.';
  if (isClaimed(host)) return 'The cluster that claimed the host installs it. The hold goes once that went through; until then nobody else installs or releases the host.';
  if (hold.reason === 'Install') return 'No cluster claims the host, and meshi starts nothing on the server by itself until someone releases it. It can be installed again.';
  return 'No cluster claims the host, nothing is installed on it, and meshi starts nothing on the server by itself until someone releases it.';
}

/**
 * Who holds a host, since when and why, and for those who may
 * (hosts.install in its namespace) Release….
 */
export function HeldBanner({ host, canRelease }: { host: HostDetail; canRelease: boolean }) {
  const [open, setOpen] = useState(false);
  const { hold } = host;
  if (!hold) return null;
  const busy = busyProblem(host);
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
          <p className="text-xs text-muted" data-testid="hold-means">
            {holdMeans(host, hold)}
            {!canRelease && !isClaimed(host) && ' Releasing it needs the permission hosts.install.'}
          </p>
        </div>
        {canRelease && !isClaimed(host) && (
          <Button
            size="sm"
            icon={<LockOpen className="size-3.5" />}
            onClick={() => setOpen(true)}
            disabled={busy !== undefined}
            title={busy}
          >
            Release…
          </Button>
        )}
      </div>
      {open && <ReleaseDialog host={host} onClose={() => setOpen(false)} />}
    </Card>
  );
}

/**
 * Says which hold a release ends and what the host is then, and releases
 * it: whoever uses the server next decides about its disks (ask), or they
 * may be erased, by others too (free), which needs a look and, where data
 * is lost, the host's name typed. A server whose data a person decided to
 * keep is not for others.
 */
export function ReleaseDialog({ host, onClose }: { host: HostDetail; onClose: () => void }) {
  const toast = useToast();
  const release = useHostAction();
  const id = useId();
  const [disks, setDisks] = useState<'ask' | 'free'>('ask');
  const free = disks === 'free';
  const { phase, why } = afterRelease(host, free);
  const looked = !!host.disks?.at;
  const kept = host.disks?.way === 'keep' || host.disks?.free?.reason === 'KeepsData';
  const notFree = kept
    ? 'Somebody decided to keep its data: take that decision back first.'
    : looked
      ? ''
      : 'Nobody has looked at them: that needs a look first.';
  const needsName = free && (host.disks?.word === 'has-data' || host.disks?.word === 'cannot-tell');
  return (
    <ConfirmDialog
      open
      onClose={onClose}
      busy={release.isPending}
      error={release.error ? errorMessage(release.error) : null}
      title={`Release ${hostTitle(host)}?`}
      confirmLabel={free ? 'Release, and they may be erased' : 'Release'}
      danger={free}
      typeToConfirm={needsName ? host.name : undefined}
      typeToConfirmWhat="the host's object name"
      onConfirm={() =>
        release.mutate(
          { host, action: 'release', ...(free ? { params: { disks }, ...(needsName ? { confirm: host.name } : {}) } : {}) },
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
      <fieldset className="space-y-1 text-sm" data-testid="release-disks">
        <legend className="mb-1 font-medium">Its disks</legend>
        <label className="flex items-start gap-2">
          <input type="radio" name={`${id}-disks`} checked={!free} onChange={() => setDisks('ask')} className="mt-1 size-3.5" />
          Whoever uses it next decides what happens to them
        </label>
        <label className={notFree ? 'flex items-start gap-2 opacity-60' : 'flex items-start gap-2'}>
          <input type="radio" name={`${id}-disks`} checked={free} disabled={notFree !== ''} onChange={() => setDisks('free')} className="mt-1 size-3.5" />
          <span>
            They may be erased, by others too, without asking again
            {notFree && <span className="block text-xs text-muted">{notFree}</span>}
          </span>
        </label>
      </fieldset>
      {needsName && <p className="text-xs">There is data on them: whoever uses the server next may erase it without asking.</p>}
      <p className="text-xs text-muted">The server is not touched, and its disks are kept as they are.</p>
    </ConfirmDialog>
  );
}
