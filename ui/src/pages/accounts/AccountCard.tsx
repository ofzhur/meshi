// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { CircleAlert, KeyRound, Pause, Pencil, Play, RefreshCw, Trash2 } from 'lucide-react';
import { useRef } from 'react';
import { Link } from 'react-router';
import { errorMessage } from '../../api/client';
import { usePatchAccount, useSyncAccount } from '../../api/queries';
import type { Account, AccountInspection } from '../../api/types';
import { RelativeTime } from '../../components/RelativeTime';
import { ProviderMark } from '../../components/status';
import { Badge } from '../../components/ui/Badge';
import { Button } from '../../components/ui/Button';
import { Card } from '../../components/ui/misc';
import { useToast } from '../../components/ui/toast-context';
import { notAcquiredQuery } from '../../lib/acquisition';
import { formatGoDuration, plural } from '../../lib/format';
import { useMultiNamespace, withNamespace } from '../../lib/namespace';
import { providerLabel } from '../../lib/providers';
import { requiresRescue, takesNewServers } from '../../lib/rescueSetting';
import { ACCOUNT_STATE, accountState } from '../../lib/status';
import { cn } from '../../lib/util';
import { AccountRescueInfo } from './AccountRescueInfo';
import { SSHKeyBlock } from './SSHKey';

/** How the account logs in: "key", "password" or "key and password". */
function loginWays(i: AccountInspection): string {
  return [i.sshKeySecret ? 'key' : '', i.passwordSet ? 'password' : ''].filter(Boolean).join(' and ') || 'no key or password';
}

export function AccountCard({
  account,
  canSync,
  canWrite,
  onEdit,
  onDelete,
}: {
  account: Account;
  /** accounts.sync in the account's namespace: Sync now. */
  canSync: boolean;
  /** accounts.write in the account's namespace: pause, edit, delete, a new SSH key, the key at the ISP. */
  canWrite: boolean;
  onEdit: () => void;
  onDelete: () => void;
}) {
  const toast = useToast();
  const headingRef = useRef<HTMLHeadingElement>(null);
  const sync = useSyncAccount();
  const pause = usePatchAccount();
  const state = accountState(account);
  const st = ACCOUNT_STATE[state];
  const problem = account.lastSyncError || account.message;
  // With one namespace in use, the account's namespace goes without saying.
  const multi = useMultiNamespace();
  const accountParam = `account=${encodeURIComponent(account.name)}`;
  const notAcquired = account.acquisition?.notAcquired ?? 0;
  const hostsLink = multi ? `${withNamespace('/', account.namespace)}&${accountParam}` : `/?${accountParam}`;

  return (
    <Card className="flex flex-col wrap-anywhere" aria-label={`Account ${account.name}`} data-testid="account-card">
      <div className="flex items-start gap-3 px-4 pt-4">
        <ProviderMark type={account.type} size="lg" />
        <div className="min-w-0 flex-1">
          <div className="flex flex-wrap items-center gap-2">
            <h2 ref={headingRef} tabIndex={-1} className="truncate text-base font-semibold focus:outline-none">
              {account.name}
            </h2>
            <Badge tone={st.tone} dot data-testid="account-state">
              {st.label}
            </Badge>
          </div>
          <p className="text-xs text-muted">
            {providerLabel(account.type)}
            {multi && (
              <>
                {' · '}
                <span className="font-mono">{account.namespace}</span>
              </>
            )}
          </p>
          {account.description && <p className="mt-1 text-sm text-fg">{account.description}</p>}
        </div>
      </div>

      {problem && state !== 'synced' && (
        <div
          role={state === 'error' || state === 'failing' ? 'alert' : undefined}
          className={cn(
            'mx-4 mt-3 flex items-start gap-2 rounded-md px-3 py-2 text-xs break-words',
            state === 'error' || state === 'failing'
              ? 'bg-rose-50 text-rose-800 dark:bg-rose-500/10 dark:text-rose-300'
              : 'bg-surface-2 text-muted',
          )}
        >
          <CircleAlert className="mt-0.5 size-3.5 shrink-0" aria-hidden />
          <span>{problem}</span>
        </div>
      )}

      <dl className="mx-4 mt-3 grid grid-cols-2 gap-x-4 gap-y-2 text-sm sm:grid-cols-4">
        <div>
          <dt className="text-xs text-muted">Hosts</dt>
          <dd>
            <Link to={hostsLink} className="font-semibold text-accent-text tabular hover:underline" aria-label={`${plural(account.hosts, 'host')} of ${account.name}`}>
              {account.hosts}
            </Link>
            {notAcquired > 0 && (
              <Link
                to={notAcquiredQuery({ namespace: multi ? account.namespace : '', account: account.name })}
                className="ml-2 text-xs text-accent-text whitespace-nowrap hover:underline"
                title="Their acquisition keeps them from being Available"
                aria-label={`${plural(notAcquired, 'host')} of ${account.name} not acquired`}
                data-testid="not-acquired"
              >
                {notAcquired} not acquired
              </Link>
            )}
          </dd>
        </div>
        <div>
          <dt className="text-xs text-muted">Last sync</dt>
          <dd>
            <RelativeTime time={account.lastSyncTime} />
          </dd>
        </div>
        <div>
          <dt className="text-xs text-muted">Interval</dt>
          <dd className="tabular">{formatGoDuration(account.syncInterval)}</dd>
        </div>
        <div>
          <dt className="text-xs text-muted">Last attempt</dt>
          <dd>
            <RelativeTime time={account.lastSyncAttempt} />
          </dd>
        </div>
      </dl>

      <AccountRescueInfo account={account} canWrite={canWrite} onAnswered={() => headingRef.current?.focus()} />

      <div className="mx-4 mb-3 mt-3 space-y-1.5 text-xs">
        {account.capabilities.length > 0 && (
          <div className="flex flex-wrap items-center gap-1" aria-label="Capabilities">
            <span className="mr-1 text-muted">Can</span>
            {account.capabilities.map((c) => (
              <span key={c} className="rounded bg-surface-2 px-1.5 py-0.5 font-mono text-[11px] text-muted">
                {c}
              </span>
            ))}
          </div>
        )}
        {Object.keys(account.hostLabels).length > 0 && (
          <div className="flex flex-wrap items-center gap-1" aria-label="Host labels">
            <span className="mr-1 text-muted">Labels</span>
            {Object.entries(account.hostLabels).map(([k, v]) => (
              <span key={k} className="rounded bg-accent-soft px-1.5 py-0.5 font-mono text-[11px] text-accent-text">
                {k}={v}
              </span>
            ))}
          </div>
        )}
        <p className="flex flex-wrap items-center gap-x-3 gap-y-1 text-muted">
          <span className="inline-flex items-center gap-1" title="The Secret with the credentials">
            <KeyRound className="size-3" aria-hidden />
            <span className="font-mono">{account.credentialsSecret || '—'}</span>
          </span>
          <span>
            SSH inspection:{' '}
            {account.inspection
              ? `${account.inspection.user}, port ${account.inspection.port}, ${loginWays(account.inspection)}${account.inspection.auto ? ', automatic' : ''}`
              : 'off'}
          </span>
          <span data-testid="account-acquisition">Acquisition: {account.acquisition?.enabled ? 'on' : 'off'}</span>
          {requiresRescue(account) && (
            <span data-testid="account-rescue-required" title="A host is Available only while its server waits in the ISP's rescue system">
              Rescue system: required
            </span>
          )}
          {takesNewServers(account) && (
            <span data-testid="account-new-servers" title="meshi moves a new server into the rescue system by itself when it has the account's key and nothing but a fresh system on its disks">
              New servers: made ready by meshi
            </span>
          )}
        </p>
        <SSHKeyBlock account={account} canWrite={canWrite} onEdit={onEdit} className="pt-1" />
      </div>

      <div className="mt-auto flex flex-wrap items-center gap-2 border-t border-border px-4 py-2.5">
        {canSync && (
          <Button
            size="sm"
            icon={<RefreshCw className="size-3.5" />}
            loading={sync.isPending}
            disabled={account.paused}
            title={account.paused ? (canWrite ? 'Resume the account to sync it' : 'The account is paused') : 'List the servers now'}
            onClick={() =>
              sync.mutate(account, {
                onSuccess: () => toast.success('Sync requested', account.name),
                onError: (err) => toast.error('Could not request a sync', errorMessage(err)),
              })
            }
          >
            Sync now
          </Button>
        )}
        {canWrite ? (
          <>
            <Button
              size="sm"
              icon={account.paused ? <Play className="size-3.5" /> : <Pause className="size-3.5" />}
              loading={pause.isPending}
              onClick={() =>
                pause.mutate(
                  { account, patch: { paused: !account.paused } },
                  {
                    onSuccess: () => toast.success(account.paused ? 'Account resumed' : 'Account paused', account.name),
                    onError: (err) => toast.error('Could not change the account', errorMessage(err)),
                  },
                )
              }
            >
              {account.paused ? 'Resume' : 'Pause'}
            </Button>
            <Button size="sm" variant="ghost" icon={<Pencil className="size-3.5" />} onClick={onEdit}>
              Edit
            </Button>
            <Button size="sm" variant="danger-ghost" className="ml-auto" icon={<Trash2 className="size-3.5" />} onClick={onDelete}>
              Delete
            </Button>
          </>
        ) : (
          <span className={cn('text-xs text-muted', canSync && 'ml-auto')}>
            Created <RelativeTime time={account.createdAt} />
          </span>
        )}
      </div>
    </Card>
  );
}
