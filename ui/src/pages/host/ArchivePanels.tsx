// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { Archive, ArchiveRestore } from 'lucide-react';
import { useState, type Ref } from 'react';
import { Link } from 'react-router';
import { errorMessage } from '../../api/client';
import { useRestoreHost } from '../../api/queries';
import type { HostDetail } from '../../api/types';
import { RelativeTime } from '../../components/RelativeTime';
import { Button } from '../../components/ui/Button';
import { Card, Panel } from '../../components/ui/misc';
import { useToast } from '../../components/ui/toast-context';
import { cancelledAtISP, dateOf, restoreBlocked, stillListed } from '../../lib/archive';
import { formatDate, formatPrice } from '../../lib/format';
import { heldRefusal } from '../../lib/hold';
import { hostLabel, hostTitle } from '../../lib/host';
import { withNamespace } from '../../lib/namespace';
import { isOperationActive } from '../../lib/status';
import { ArchiveDialog } from './ArchiveDialog';

/**
 * Restores an archived host; for the host page and the archive. A host
 * whose account was deleted cannot be restored (nothing would sync it).
 * onRestored runs once the host is restored: the button is gone then,
 * and the page moves the focus.
 */
export function RestoreButton({
  host,
  accountExists,
  onRestored,
  size = 'sm',
}: {
  host: Pick<HostDetail, 'namespace' | 'name' | 'serverName'>;
  accountExists: boolean;
  onRestored?: () => void;
  size?: 'sm' | 'md';
}) {
  const restore = useRestoreHost();
  const toast = useToast();
  const blocked = restoreBlocked(accountExists);
  return (
    <Button
      size={size}
      icon={<ArchiveRestore className="size-3.5" />}
      loading={restore.isPending}
      disabled={blocked !== undefined}
      title={blocked}
      aria-label={`Restore ${hostLabel(host)}`}
      data-restore={`${host.namespace}/${host.name}`}
      // The answer unmounts the button (the host leaves the archive): the
      // callbacks of mutate would not run then.
      onClick={() =>
        restore.mutateAsync(host).then(
          (d) => {
            toast.success('Host restored', `${hostTitle(host)} counts again; its phase is ${d.phase}.`);
            onRestored?.();
          },
          (err: unknown) => toast.error('Could not restore the host', errorMessage(err)),
        )
      }
    >
      Restore
    </Button>
  );
}

/** What the archive says of an archived host, on its page. */
export function ArchivedBanner({
  host,
  canUpdate,
  namespace,
  onRestored,
  ref,
}: {
  host: HostDetail;
  canUpdate: boolean;
  namespace: string;
  onRestored?: () => void;
  /** Takes the focus after an archive: the control that was used is gone. */
  ref?: Ref<HTMLElement>;
}) {
  const a = host.archive;
  if (!a) return null;
  return (
    <Card
      ref={ref}
      tabIndex={-1}
      aria-label="Archived"
      className="border-border-strong bg-surface-2/60 px-5 py-4 focus:outline-none focus-visible:ring-2 focus-visible:ring-accent"
      data-testid="archived-banner"
    >
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div className="min-w-0 space-y-1 text-sm">
          <p className="flex flex-wrap items-center gap-1.5 font-medium">
            <Archive className="size-4 text-muted" aria-hidden />
            Archived <RelativeTime time={a.archivedAt} /> by {a.archivedBy || 'someone'}
          </p>
          {a.reason && (
            <p className="break-words" data-testid="archive-reason">
              {a.reason}
            </p>
          )}
          <p className="text-xs text-muted">
            It counts in neither the hosts, the capacity nor the monthly cost, and meshi runs no operations on it.{' '}
            {!stillListed(host)
              ? 'The ISP no longer lists the server.'
              : host.accountExists
                ? `The ISP still lists the server${cancelledAtISP(host) ? ' (cancelled)' : ''}.`
                : `Its account was deleted: the server was last listed ${dateOf(host.lastSeen)}, and the host cannot be restored.`}{' '}
            <Link to={withNamespace('/archive', namespace)} className="text-accent-text hover:underline">
              All archived hosts
            </Link>
          </p>
          <p className="text-xs text-muted">
            When archived: {formatPrice(a.price)}
            {a.since ? `, came ${formatDate(a.since)}` : ''}
          </p>
        </div>
        {canUpdate && <RestoreButton host={host} accountExists={host.accountExists} onRestored={onRestored} />}
      </div>
    </Card>
  );
}

/**
 * Archives a host that is not archived: for decommissioned servers.
 * onArchived runs once it is archived: this panel is gone then, and the
 * page moves the focus.
 */
export function ArchivePanel({ host, onArchived }: { host: HostDetail; onArchived?: () => void }) {
  const [open, setOpen] = useState(false);
  const busy = isOperationActive(host.lastOperation?.state);
  const held = heldRefusal(host);
  const why =
    host.phase === 'Claimed'
      ? 'A claimed host cannot be archived'
      : (held ?? (busy ? 'Wait for the operation to finish' : undefined));
  return (
    <Panel title="Archive" data-testid="archive-panel">
      <p className="text-sm text-muted">
        For a server you gave up: meshi keeps its record and history but counts it nowhere and runs no operations on it.
        It stays when its account is deleted, and you can restore it.
      </p>
      <Button
        className="mt-3"
        size="sm"
        icon={<Archive className="size-3.5" />}
        onClick={() => setOpen(true)}
        disabled={why !== undefined}
        title={why}
      >
        Archive…
      </Button>
      {held && <p className="mt-2 text-xs break-words text-muted">{held}.</p>}
      {open && <ArchiveDialog host={host} onClose={() => setOpen(false)} onArchived={onArchived} />}
    </Panel>
  );
}
