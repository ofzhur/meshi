// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { CircleAlert, TriangleAlert } from 'lucide-react';
import { useId, useState } from 'react';
import { ApiError, errorMessage } from '../../api/client';
import { useArchiveHost } from '../../api/queries';
import type { HostDetail } from '../../api/types';
import { Button } from '../../components/ui/Button';
import { Dialog } from '../../components/ui/Dialog';
import { fieldAria } from '../../components/ui/field';
import { Field, Textarea } from '../../components/ui/form';
import { useToast } from '../../components/ui/toast-context';
import { cancelledAtISP, MAX_ARCHIVE_REASON, stillListed } from '../../lib/archive';
import { formatPrice } from '../../lib/format';
import { hostTitle } from '../../lib/host';
import { endsNewServer } from '../../lib/newServers';
import { keysThatLetIn, mayBeInRescue, rescueUnknown } from '../../lib/waiting';

/** Asks for an optional reason and archives a host; onArchived runs once it is archived. */
export function ArchiveDialog({ host, onClose, onArchived }: { host: HostDetail; onClose: () => void; onArchived?: () => void }) {
  const id = useId();
  const toast = useToast();
  const archive = useArchiveHost();
  const [reason, setReason] = useState('');
  const [error, setError] = useState<string | null>(null);
  const [general, setGeneral] = useState<string | null>(null);
  const length = [...reason].length;
  const billed = stillListed(host) && !cancelledAtISP(host);

  const submit = () => {
    if (length > MAX_ARCHIVE_REASON) {
      setError(`At most ${MAX_ARCHIVE_REASON} characters`);
      return;
    }
    setError(null);
    setGeneral(null);
    // The answer unmounts the dialog (the page of an archived host has
    // no Archive panel): the callbacks of mutate would not run then.
    archive.mutateAsync({ host, reason: reason.trim() }).then(
      () => {
        toast.success('Host archived', hostTitle(host));
        onClose();
        onArchived?.();
      },
      (err: unknown) => {
        if (err instanceof ApiError && err.status === 422 && err.fieldErrors.reason) setError(err.fieldErrors.reason);
        else setGeneral(errorMessage(err));
      },
    );
  };

  return (
    <Dialog
      open
      size="sm"
      onClose={onClose}
      busy={archive.isPending}
      title={`Archive ${hostTitle(host)}?`}
      description={`An archived host keeps its record and history, counts in neither the hosts, the capacity nor the monthly cost, and meshi runs no operations on it. You can restore it.${
        host.login ? ' Its own login (user, password or key) is deleted, but not a Secret that somebody made by hand; a restored host needs it again.' : ''
      } ${endsNewServer(host, 'archive')}`.trim()}
      onSubmit={submit}
      footer={
        <>
          <Button onClick={onClose} disabled={archive.isPending}>
            Cancel
          </Button>
          <Button type="submit" variant="primary" loading={archive.isPending}>
            Archive
          </Button>
        </>
      }
    >
      <div className="grid gap-4">
        {general && (
          <p role="alert" className="flex items-start gap-2 rounded-md bg-rose-50 px-3 py-2 text-xs text-rose-800 dark:bg-rose-500/10 dark:text-rose-300">
            <CircleAlert className="mt-0.5 size-3.5 shrink-0" aria-hidden />
            {general}
          </p>
        )}
        {billed && (
          <p
            data-testid="archive-still-billed"
            className="flex items-start gap-2 rounded-md bg-amber-50 px-3 py-2 text-xs text-amber-900 dark:bg-amber-500/10 dark:text-amber-200"
          >
            <TriangleAlert className="mt-0.5 size-3.5 shrink-0" aria-hidden />
            <span>
              The ISP still lists this server and does not say it is cancelled: it may still bill it
              {host.price ? ` (${formatPrice(host.price)})` : ''}. Archiving only takes it out of meshi&apos;s
              counts and cost; cancel the server at the ISP as well.
            </span>
          </p>
        )}
        {mayBeInRescue(host) && (
          <p
            data-testid="archive-waits"
            className="flex items-start gap-2 rounded-md bg-amber-50 px-3 py-2 text-xs text-amber-900 dark:bg-amber-500/10 dark:text-amber-200"
          >
            <TriangleAlert className="mt-0.5 size-3.5 shrink-0" aria-hidden />
            <span>
              {rescueUnknown(host) ? 'It may be' : 'It stays'} in the rescue system, where {keysThatLetIn([host])} lets in as root, and meshi
              does not look at it any more. Start it from its disks first if its old system is to run.
            </span>
          </p>
        )}
        <Field
          id={`${id}-reason`}
          label="Reason (optional)"
          error={error}
          help={`Why, for whoever reads the archive later; ${length} of ${MAX_ARCHIVE_REASON} characters.`}
        >
          <Textarea
            {...fieldAria(`${id}-reason`, error, true)}
            rows={3}
            placeholder="Cancelled at the ISP, returned, replaced by…"
            value={reason}
            onChange={(e) => setReason(e.target.value)}
          />
        </Field>
      </div>
    </Dialog>
  );
}
