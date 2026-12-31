// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { KeyRound } from 'lucide-react';
import { useState } from 'react';
import { useAccounts } from '../../api/queries';
import type { Account, HostDetail, Operation } from '../../api/types';
import { useAuth } from '../../auth/auth-context';
import { CopyButton } from '../../components/CopyButton';
import { Button } from '../../components/ui/Button';
import { LOGIN_HELP, loginProblem } from '../../lib/login';
import { isClaimed } from '../../lib/power';
import { RescueLook } from './DisksPanel';
import { LoginDialog } from './LoginDialog';

/** Why the account's login did not get in: the server refused it, or meshi kept its password back; null for an inspection that ended otherwise. */
function whyNotIn(host: HostDetail, op: Operation): 'LoginRefused' | 'HostKeyUnknown' | null {
  if (op.action !== 'inspect' || op.state !== 'Failed') return null;
  // A login of the server's own has its button on the page, and a system
  // meshi installed takes the account's key for its administrator only.
  if (host.login || host.installs.length > 0) return null;
  if (host.phase === 'Archived' || host.phase === 'Missing') return null;
  const reason = host.conditions.find((c) => c.type === 'Inspected' && c.status === 'False')?.reason;
  return reason === 'LoginRefused' || reason === 'HostKeyUnknown' ? reason : null;
}

/**
 * What did not get meshi in, in a sentence; '' for an account without a
 * login. Whether the password went out is the operation's to say: the
 * account's settings may have changed since.
 */
function refusal({ inspection }: Account, reason: 'LoginRefused' | 'HostKeyUnknown', message: string): string {
  if (!inspection) return '';
  const unconfirmed = "nobody has confirmed the server's host key.";
  if (reason === 'HostKeyUnknown') return `meshi did not send the account's password: ${unconfirmed}`;
  if (!inspection.sshKeySecret) return "The server does not take the account's password.";
  if (!inspection.passwordSet) return "The server does not take the account's key.";
  return message.includes('the password was not sent')
    ? `The server does not take the account's key, and meshi did not send its password: ${unconfirmed}`
    : "The server takes neither the account's key nor its password.";
}

/** Where a user's public keys are on a server. */
function authorizedKeys(user: string): string {
  return `${user === 'root' ? '/root' : `~${user}`}/.ssh/authorized_keys`;
}

/**
 * Below a failed inspection that the account's login did not get in: the ways to
 * look at the server all the same. The public key is for everybody who
 * sees the account; the others are for those who may.
 */
export function RefusedInspect({ host, op }: { host: HostDetail; op: Operation }) {
  const { can } = useAuth();
  const accounts = useAccounts(host.namespace);
  const [entering, setEntering] = useState(false);
  const account = accounts.data?.items.find((a) => a.namespace === host.namespace && a.name === host.account);
  const reason = whyNotIn(host, op);
  const what = account && reason ? refusal(account, reason, op.message) : '';
  const canOperate = can('hosts.operate', host.namespace);
  const canUpdate = can('hosts.update', host.namespace);
  const problem = loginProblem(host);
  const publicKey = account?.ssh?.publicKey;
  return (
    <>
      {what && (
        <div className="basis-full space-y-2 border-t border-border pt-2 text-xs" data-testid="refused-inspect">
          <p className="text-sm font-semibold text-fg">{what}</p>
          <ul className="space-y-2.5">
            {account && publicKey && (
              <li className="space-y-1">
                <p>
                  Put this line into <code className="font-mono text-fg">{authorizedKeys(account.inspection?.user || 'root')}</code> on the server, then
                  press Inspect again:
                </p>
                <p className="flex items-start gap-1.5 rounded-md border border-border bg-surface px-2 py-1.5">
                  <code className="min-w-0 flex-1 font-mono text-[11px] break-all text-fg" data-testid="refused-key">
                    {publicKey}
                  </code>
                  <CopyButton value={publicKey} what="the public key" className="-my-0.5" />
                </p>
              </li>
            )}
            {canUpdate && (
              <li className="flex flex-wrap items-center gap-x-2 gap-y-1">
                <Button
                  size="sm"
                  icon={<KeyRound className="size-3.5" />}
                  disabled={problem !== null}
                  title={problem ?? LOGIN_HELP}
                  onClick={() => setEntering(true)}
                >
                  Enter login…
                </Button>
                <span className="text-muted">A user and a password or key that this server takes.</span>
              </li>
            )}
            {canOperate && canUpdate && !isClaimed(host) && (
              <li>
                <RescueLook host={host} help="It restarts, and whatever runs on it stops. A server that is in order is acquired by it." inline />
              </li>
            )}
          </ul>
        </div>
      )}
      {/* Somebody types in it: it stays, also when another operation takes this one's place. */}
      {entering && <LoginDialog host={host} canOperate={canOperate} onClose={() => setEntering(false)} />}
    </>
  );
}
