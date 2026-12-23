// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { useState } from 'react';
import { errorMessage } from '../../api/client';
import { useRemoveHostLogin } from '../../api/queries';
import type { HostDetail } from '../../api/types';
import { ConfirmDialog } from '../../components/ConfirmDialog';
import { useToast } from '../../components/ui/toast-context';
import { hostTitle } from '../../lib/host';

/**
 * Asks before the login of a host that its account lost is removed. It is
 * all that can be done with one there (LoginDialog.tsx sets, changes and
 * removes those of the others), and what is stored for a server that is
 * gone should not stay for want of a button.
 */
export function RemoveLoginDialog({ host, onClose }: { host: HostDetail; onClose: () => void }) {
  const remove = useRemoveHostLogin();
  const toast = useToast();
  const [error, setError] = useState<string | null>(null);
  // As it was asked about: once removed, the host has none.
  const [auth] = useState(host.login?.auth);
  const title = hostTitle(host);
  return (
    <ConfirmDialog
      open
      danger
      busy={remove.isPending}
      error={error}
      onClose={onClose}
      title={`Remove the login of ${title}?`}
      confirmLabel="Remove"
      cancelLabel="Keep it"
      onConfirm={() => {
        setError(null);
        remove.mutateAsync(host).then(
          () => {
            toast.success('Login removed', title);
            onClose();
          },
          (err: unknown) => setError(errorMessage(err)),
        );
      }}
    >
      <p>
        {auth === 'AccountKey'
          ? 'This server then has no login of its own any more.'
          : `The ${auth === 'Key' ? 'private key' : 'password'} that is stored for this server goes with it, but not a Secret that somebody made by hand.`}{' '}
        A new one can be set once the account lists the server again.
      </p>
    </ConfirmDialog>
  );
}
