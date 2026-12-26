// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { CircleAlert, KeySquare } from 'lucide-react';
import { useState, type SyntheticEvent } from 'react';
import { createPortal } from 'react-dom';
import { useNewSSHKey } from '../../api/queries';
import type { Account } from '../../api/types';
import { ConfirmDialog } from '../../components/ConfirmDialog';
import { CopyButton } from '../../components/CopyButton';
import { Badge } from '../../components/ui/Badge';
import { Button } from '../../components/ui/Button';
import { useToast } from '../../components/ui/toast-context';
import { presentKeyAtISP } from '../../lib/ispKey';
import { providerLabel } from '../../lib/providers';
import { cn } from '../../lib/util';
import { KeyAtISP } from './KeyAtISP';
import { keyChangeFailed, useOldKeyServers } from './oldKeyServers';
import { OldKeyWarning } from './OldKeyWarning';

/** The Secret meshi writes an account's key into. */
function sshKeySecretOf(account: Pick<Account, 'name'>): string {
  return `${account.name}-ssh`;
}

/**
 * The account's SSH key: its public half on one line with a copy button,
 * both fingerprints, whether meshi made it, where it is at the ISP, why
 * meshi cannot use it, and (with accounts.write) a new key after a
 * confirmation. Nothing for an account without inspection settings.
 */
export function SSHKeyBlock({
  account,
  canWrite,
  inDialog = false,
  onEdit,
  onNewKey,
  onKept,
  className,
}: {
  account: Account;
  /** accounts.write in the account's namespace: New key…, and the registration at the ISP. */
  canWrite: boolean;
  /** It is in the edit dialog, not on the card. */
  inDialog?: boolean;
  /** Opens the edit dialog. */
  onEdit?: () => void;
  /** Called with the account as the answer has it, after a new key. */
  onNewKey?: (account: Account) => void;
  /** Called after meshi was told to keep the key at the ISP. */
  onKept?: () => void;
  className?: string;
}) {
  const [asking, setAsking] = useState(false);
  const toast = useToast();
  const newKey = useNewSSHKey();
  const [failed, setFailed] = useState('');
  const oldKeyServers = useOldKeyServers(account, asking);
  const inspection = account.inspection;
  if (!inspection) return null;
  const ssh = account.ssh;
  const own = sshKeySecretOf(account);
  const named = inspection.sshKeySecret;
  // "New key…" replaces the key in <name>-ssh; an account without a
  // key, or one naming a Secret of its own, gets a key meshi makes.
  const replaces = named === own;
  const label = replaces ? 'New key…' : 'Let meshi make a key…';
  const isp = providerLabel(account.type);
  const oldAtISP = presentKeyAtISP(account);

  return (
    <div className={cn('space-y-1 text-xs', className)} aria-label="SSH key" role="group" data-testid="ssh-key">
      {ssh?.publicKey && (
        <>
          <div className="flex items-center gap-1.5">
            <span className="text-muted">Public key</span>
            {ssh.generated && (
              <Badge tone="accent" data-testid="ssh-key-generated">
                made by meshi
              </Badge>
            )}
          </div>
          <div className="flex min-w-0 items-center gap-1">
            <code className="min-w-0 truncate rounded bg-surface-2 px-1.5 py-0.5 font-mono text-[11px]" title={ssh.publicKey} data-testid="ssh-public-key">
              {ssh.publicKey}
            </code>
            <CopyButton value={ssh.publicKey} what="the public key" />
          </div>
          <dl className="grid grid-cols-[auto_1fr] gap-x-2 text-muted">
            <dt>Fingerprint</dt>
            <dd className="truncate font-mono" data-testid="ssh-fingerprint-sha256">
              {ssh.fingerprintSHA256}
            </dd>
            <dt title="As Hetzner Robot's key management shows it">MD5</dt>
            <dd className="truncate font-mono" data-testid="ssh-fingerprint-md5">
              {ssh.fingerprintMD5}
            </dd>
          </dl>
          <KeyAtISP
            account={account}
            inspection={inspection}
            canWrite={canWrite}
            inDialog={inDialog}
            onEdit={onEdit}
            onKept={onKept}
          />
        </>
      )}
      {ssh?.message && (
        <p role="alert" className="flex items-start gap-1.5 rounded-md bg-amber-50 px-2 py-1.5 text-amber-900 dark:bg-amber-500/10 dark:text-amber-200">
          <CircleAlert className="mt-0.5 size-3.5 shrink-0" aria-hidden />
          <span className="min-w-0 break-words">{ssh.message}</span>
        </p>
      )}
      {!ssh && named && <p className="text-muted">reading the key…</p>}
      {canWrite && (
        <Button
          size="sm"
          variant="ghost"
          className="-ml-2.5"
          icon={<KeySquare className="size-3.5" />}
          onClick={() => {
            setFailed('');
            setAsking(true);
          }}
        >
          {label}
        </Button>
      )}
      {asking &&
        createPortal(
          // A portal leaves the edit dialog's form; its submit must not
          // reach that form's handler through React's tree.
          <div onSubmit={(e: SyntheticEvent) => e.stopPropagation()}>
            <ConfirmDialog
              open
              danger={Boolean(named)}
              busy={newKey.isPending}
              error={failed || undefined}
              title={replaces ? `New SSH key for ${account.name}?` : `Let meshi make a key for ${account.name}?`}
              confirmLabel={replaces ? 'Make a new key' : 'Make a key'}
              onClose={() => setAsking(false)}
              onConfirm={() => {
                setFailed('');
                newKey.mutate(
                  // Only for servers that the dialog shows: whoever confirms read of them.
                  { account, force: oldKeyServers.there.length > 0 },
                  {
                    onSuccess: (acct) => {
                      toast.success(replaces ? 'New SSH key made' : 'SSH key made', account.name);
                      setAsking(false);
                      onNewKey?.(acct);
                    },
                    onError: (err) => setFailed(keyChangeFailed(err, oldKeyServers)),
                  },
                );
              }}
            >
              <p>
                {replaces ? (
                  <>
                    meshi makes a new key and writes it into the Secret <span className="font-mono">{own}</span> in place of
                    the old one.
                  </>
                ) : named ? (
                  <>
                    meshi makes a key in the Secret <span className="font-mono">{own}</span> and logs in with it instead of
                    the key in <span className="font-mono">{named}</span>, which stays as it is.
                  </>
                ) : (
                  <>
                    meshi makes a key in the Secret <span className="font-mono">{own}</span>. The account keeps its password.
                  </>
                )}
              </p>
              {named ? (
                <p>
                  Servers that hold the old public key no longer let meshi in by key, and meshi removes nothing from them. Put
                  the new public key in their authorized_keys.
                </p>
              ) : (
                <p>Put its public key in the servers' authorized_keys.</p>
              )}
              {oldAtISP && (
                <p data-testid="old-key-stays">
                  The old key stays at {isp} as <span className="font-mono wrap-anywhere">{oldAtISP.text}</span>. Remove it there
                  once nothing uses it. A server that was ordered with it and is not there yet will not let meshi in: wait for it
                  first, or acquire it through the rescue system later.
                </p>
              )}
              <OldKeyWarning servers={oldKeyServers} />
            </ConfirmDialog>
          </div>,
          document.body,
        )}
    </div>
  );
}
