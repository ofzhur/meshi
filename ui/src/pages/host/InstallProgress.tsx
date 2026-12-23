// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { Check, ExternalLink, LockOpen } from 'lucide-react';
import { useState } from 'react';
import { useProfile } from '../../api/profiles';
import { useAccounts, useHostDisks } from '../../api/queries';
import type { HostDetail, HostInstall, OSProfile, Operation, PublishedProfile } from '../../api/types';
import { useAuth } from '../../auth/auth-context';
import { Button } from '../../components/ui/Button';
import { disksVersion } from '../../lib/disks';
import {
  afterwardsText,
  clockTime,
  INSTALL_GROUPS,
  installAgainFrom,
  installEnd,
  installGroup,
  installOf,
  installProblem,
  mayHaveWritten,
  mustDecideAgain,
  START_ORDER_HELP,
  systemTitle,
  WRITTEN_GROUP,
  type InstallEndKind,
} from '../../lib/install';
import { cn } from '../../lib/util';
import { ReleaseDialog } from './HoldPanels';
import { InstallDialog } from './InstallDialog';

/**
 * Where an installation is, in the steps as people follow them, and the
 * line from which the disks are written: before it nothing has been
 * written yet, unless an earlier install wrote (before); past it, since
 * when it writes. One that keeps the data (keeps) writes the new system
 * alone.
 */
export function InstallProgress({ host, op, before, keeps }: { host: HostDetail; op: Operation; before: boolean; keeps: boolean }) {
  const current = op.cleanup ? -1 : installGroup(op.step);
  const written = mayHaveWritten(op);
  const entry = installOf(host, op.id);
  const since = clockTime(entry?.startedAt ?? null);
  return (
    <div className="basis-full space-y-1" data-testid="install-progress">
      <ol className="flex flex-wrap items-center gap-x-1.5 gap-y-1" aria-label="Where the installation is">
        {INSTALL_GROUPS.map((g, i) => {
          const done = current > i || (current === -1 && written && i < WRITTEN_GROUP);
          return (
            <li
              key={g.label}
              className="flex items-center gap-1.5"
              aria-current={i === current ? 'step' : undefined}
              data-state={i === current ? 'current' : done ? 'done' : 'todo'}
            >
              {i === WRITTEN_GROUP ? (
                <span className="flex items-center gap-1.5">
                  <span aria-hidden className="h-4 border-l-2 border-rose-400 dark:border-rose-500" />
                  <span className="sr-only">from here on the disks are written:</span>
                </span>
              ) : (
                i > 0 && (
                  <span aria-hidden className="text-subtle">
                    ›
                  </span>
                )
              )}
              <span className={cn(i === current ? 'font-semibold text-fg' : done ? 'text-fg' : 'text-muted', 'inline-flex items-center gap-1')}>
                {done && <Check className="size-3 text-emerald-600 dark:text-emerald-400" aria-hidden />}
                {g.label}
              </span>
            </li>
          );
        })}
      </ol>
      <p aria-hidden className="text-[11px] text-subtle">
        <span className="text-rose-500">|</span> from here on the disks are written
      </p>
      <p data-testid="install-written" className={cn('font-medium', written || before ? 'text-rose-700 dark:text-rose-300' : 'text-fg')}>
        {written
          ? op.cleanup
            ? keeps
              ? 'The new system may be half-written. What was to stay is not touched.'
              : 'The disks are half-written.'
            : since
              ? `Writing since ${since}.`
              : 'Writing has begun.'
          : before
            ? 'This install has written nothing yet, but an earlier one wrote to the disks.'
            : 'Nothing has been written yet.'}
      </p>
    </div>
  );
}

const HEADINGS: Record<Exclude<InstallEndKind, 'installed'>, string> = {
  'not-installed': 'Not installed.',
  'half-written': 'Failed while writing.',
  'not-seen': 'Written, but meshi did not see the new system run.',
  'old-system': 'Installed, but the old system started.',
  missing: 'Installed, but not everything that was to stay is there.',
};

/**
 * How an installation ended, and the next step: look at the disks and
 * decide again where they changed or where no install with the decision
 * gets further, install again (with the same profile and decision where
 * writing had begun, by this install or an earlier one), how to change
 * the start order,
 * or release the host. The operation's message stands in the strip.
 * canInstall says whether the principal holds hosts.operate and
 * hosts.install in the host's namespace.
 */
export function InstallEnd({ host, op, canInstall }: { host: HostDetail; op: Operation; canInstall: boolean }) {
  const { can } = useAuth();
  const disks = useHostDisks(host.namespace, host.name, disksVersion(host));
  const accounts = useAccounts(host.namespace);
  const account = accounts.data?.items.find((a) => a.namespace === host.namespace && a.name === host.account);
  const [dialog, setDialog] = useState<'install' | 'release' | null>(null);
  const afterwards = disks.data?.afterwards ?? null;
  const kind = installEnd(op, host, afterwards);
  const entry = installOf(host, op.id);
  const profile = useProfile(host.namespace, entry ? { profile: entry.profile, profileSource: entry.profileSource } : null);
  const reason = disks.data?.condition?.reason ?? '';
  const again = mustDecideAgain(op);
  const changed = again || reason === 'Changed' || reason === 'RunOut';
  if (!kind) return null;
  const after = afterwardsText(afterwards, entry);
  const heldByIt = host.hold?.reason === 'Install';
  // what keeps the menu item off keeps this one off: the API would refuse at the end
  const problem = installProblem(host, account, can('accounts.write', host.namespace));
  return (
    <div className="basis-full space-y-1.5" data-testid="install-end" data-kind={kind}>
      <p className="font-semibold text-fg" data-testid="install-end-heading">
        {kind === 'installed' ? <Installed profile={profile} entry={entry} /> : HEADINGS[kind]}
      </p>
      {after.text && (
        <p data-testid="install-afterwards">
          {after.text}
          {/* ump's sentences, such as 'data/vm1 was to stay, and it is not there' */}
          {after.missing.map((m, i) => (
            <span key={i}>
              {i > 0 ? '; ' : ' '}
              <bdi>{m}</bdi>
            </span>
          ))}
          {after.missing.length > 0 && '.'}
        </p>
      )}
      <div className="flex flex-wrap items-center gap-2">
        {canInstall && (kind === 'not-installed' || kind === 'half-written' || kind === 'not-seen') && (
          <>
            <Button size="sm" onClick={() => setDialog('install')} disabled={problem !== null} title={problem ?? undefined}>
              {changed ? 'Look at it and decide again' : 'Install again…'}
            </Button>
            {problem && (
              <span className="text-xs text-muted" data-testid="install-end-problem">
                {problem}
              </span>
            )}
          </>
        )}
        {kind === 'old-system' && (
          <a
            href={START_ORDER_HELP}
            target="_blank"
            rel="noreferrer"
            className="inline-flex items-center gap-1 text-xs font-medium text-accent-text hover:underline"
          >
            How to change the start order <ExternalLink className="size-3" aria-hidden />
          </a>
        )}
        {canInstall && heldByIt && (kind === 'installed' || kind === 'missing' || kind === 'old-system' || kind === 'not-seen') && (
          <Button size="sm" icon={<LockOpen className="size-3.5" />} onClick={() => setDialog('release')}>
            Release…
          </Button>
        )}
      </div>
      {dialog === 'install' && <InstallDialog host={host} again={installAgainFrom(op, host, kind)} decideAgain={again} onClose={() => setDialog(null)} />}
      {dialog === 'release' && <ReleaseDialog host={host} onClose={() => setDialog(null)} />}
    </div>
  );
}

/**
 * The system an installation put on the server: as its profile names it,
 * else as the installer named it, in quotes; each the server's words, in
 * a <bdi> of their own.
 */
function Installed({ profile, entry }: { profile: OSProfile | PublishedProfile | undefined; entry: HostInstall | undefined }) {
  if (profile) {
    return (
      <>
        <bdi>{systemTitle(profile.os)}</bdi> is installed.
      </>
    );
  }
  if (entry?.system) {
    return (
      <>
        “<bdi>{entry.system}</bdi>” is installed.
      </>
    );
  }
  if (entry?.profile) {
    return (
      <>
        <bdi className="font-mono">{entry.profile}</bdi> is installed.
      </>
    );
  }
  return <>The system is installed.</>;
}
