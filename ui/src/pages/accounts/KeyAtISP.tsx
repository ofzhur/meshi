// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { CircleAlert, Upload } from 'lucide-react';
import type { ReactNode } from 'react';
import { errorMessage } from '../../api/client';
import { usePatchAccount } from '../../api/queries';
import type { Account, AccountInspection } from '../../api/types';
import { CopyButton } from '../../components/CopyButton';
import { Button } from '../../components/ui/Button';
import { useToast } from '../../components/ui/toast-context';
import { ispKeyName, presentKeyAtISP } from '../../lib/ispKey';
import { providerLabel } from '../../lib/providers';
import { requiresRescue, rescueOf, takesNewServers } from '../../lib/rescueSetting';
import { accountState } from '../../lib/status';
import { registerKeyPatch } from './accountForm';

/**
 * Where the account's key is at its ISP: the name to choose when a server
 * is ordered and what happens to that server then, why the ISP does not
 * have the key, or (with accounts.write) the button that has meshi keep it
 * there.
 */
export function KeyAtISP({
  account,
  inspection,
  canWrite,
  inDialog,
  onEdit,
  onKept,
}: {
  account: Account;
  inspection: AccountInspection;
  /** accounts.write in the account's namespace. */
  canWrite: boolean;
  /** Toasts are behind an open dialog: there an error stands under the button. */
  inDialog: boolean;
  /** Opens the edit dialog. */
  onEdit?: (() => void) | undefined;
  /** Called after the button turned the registration on. */
  onKept?: (() => void) | undefined;
}) {
  const toast = useToast();
  const patch = usePatchAccount();
  const isp = providerLabel(account.type);
  const at = account.ssh?.atISP;

  let state: ReactNode;
  if (!inspection.registerKey) {
    const known = presentKeyAtISP(account);
    state = (
      <>
        <p className="text-muted">
          {known ? (
            <>
              Registered at {isp} as <KeyName>{known.text}</KeyName>
              {known.on && ` on ${known.on}`}.
            </>
          ) : (
            `meshi does not register the key at ${isp} by itself.`
          )}
        </p>
        {canWrite && (
          <Button
            size="sm"
            icon={<Upload className="size-3.5" />}
            loading={patch.isPending}
            onClick={() =>
              patch.mutate(
                { account, patch: registerKeyPatch(inspection) },
                {
                  onSuccess: () => {
                    // What a sync makes of it, the card says.
                    toast.success('Registration turned on', account.name);
                    onKept?.();
                  },
                  onError: (err) => {
                    if (!inDialog) toast.error('Could not change the account', errorMessage(err));
                  },
                },
              )
            }
          >
            {known ? 'Keep it there' : `Register it at ${isp}`}
          </Button>
        )}
        {inDialog && patch.error && (
          <p role="alert" className="break-words text-rose-600 dark:text-rose-400">
            {errorMessage(patch.error)}
          </p>
        )}
      </>
    );
  } else if (at?.name) {
    state = (
      <>
        <p>
          At {isp} as <KeyName>{ispKeyName(at.name, account.ssh?.fingerprintMD5 ?? '')}</KeyName>{' '}
          <CopyButton value={at.name} what="the key's name" className="align-middle" />
        </p>
        <p className="text-muted">
          <WhatItIsFor account={account} inspection={inspection} isp={isp} onEdit={canWrite ? onEdit : undefined} />
        </p>
        {at.message && <p className="text-[11px] break-words text-muted">{at.message}</p>}
      </>
    );
  } else if (at?.message) {
    state = (
      <p role="alert" className="flex items-start gap-1.5 rounded-md bg-amber-50 px-2 py-1.5 text-amber-900 dark:bg-amber-500/10 dark:text-amber-200">
        <CircleAlert className="mt-0.5 size-3.5 shrink-0" aria-hidden />
        <span className="min-w-0 break-words">
          The key is not registered at {isp}: {at.message}
        </span>
      </p>
    );
  } else {
    state = <p className="text-muted">{notYet(account, isp)}</p>;
  }
  return (
    <div className="space-y-1 pt-1" data-testid="ssh-key-at-isp">
      {state}
    </div>
  );
}

/** A key's name at the ISP: names meshi gives have no spaces to break at. */
function KeyName({ children }: { children: string }) {
  return <span className="font-mono text-[11px] wrap-anywhere text-fg">{children}</span>;
}

/** What a server ordered with the key becomes, by what the account does with a new host. */
function WhatItIsFor({
  account,
  inspection: { user, port },
  isp,
  onEdit,
}: {
  account: Account;
  inspection: AccountInspection;
  isp: string;
  onEdit?: (() => void) | undefined;
}) {
  if (account.paused) return 'Choose it when you order a server.';
  if (user !== 'root' || port !== 22) {
    return `${isp} puts it on root, port 22. This account logs in as ${user}, port ${port}: set the login of such a server on its host's page.`;
  }
  if (!account.acquisition?.enabled) {
    return (
      <>
        Choose it when you order a server, and meshi can log in to it. Acquisition is off for this account: a new server is
        Available without a check.
        {onEdit && (
          <>
            {' '}
            <button type="button" className="cursor-pointer text-accent-text hover:underline" onClick={onEdit}>
              Edit account
            </button>
          </>
        )}
      </>
    );
  }
  if (takesNewServers(account)) return <ForNewServers account={account} />;
  return `Choose it when you order a server: meshi then logs in and acquires it by itself.${
    requiresRescue(account) ? ' The host is Pending after that until someone makes the server ready in the rescue system.' : ''
  }`;
}

/** The same where meshi restarts new servers with the key by itself, and what it does until it can tell a new one. */
function ForNewServers({ account }: { account: Account }) {
  const { newSince, newProblem, problem } = rescueOf(account);
  const restarts = 'a new one with a fresh system is restarted into the rescue system by itself, and that system may be erased then';
  return (
    <>
      {newSince && !newProblem && !problem
        ? `Choose it when you order a server for meshi: ${restarts}.`
        : `Choose it when you order a server for meshi. For now a server that comes waits for you; once meshi takes new servers, ${restarts}.`}{' '}
      Do not order servers with this key that meshi is not to have.
    </>
  );
}

/** While no sync has looked for the key: when one does. */
function notYet(account: Account, isp: string): string {
  switch (accountState(account)) {
    case 'paused':
      return `meshi registers the key at ${isp} once the account is resumed.`;
    case 'error':
    case 'failing':
      return `meshi registers the key at ${isp} once a sync goes through.`;
    default:
      return `Registering the key at ${isp}…`;
  }
}
