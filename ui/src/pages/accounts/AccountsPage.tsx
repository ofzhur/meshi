// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { CircleAlert, Plus } from 'lucide-react';
import { useState } from 'react';
import { useSearchParams } from 'react-router';
import { errorMessage } from '../../api/client';
import { useAccounts, useDeleteAccount, useHosts } from '../../api/queries';
import type { Account, Host } from '../../api/types';
import { useAuth } from '../../auth/auth-context';
import { ConfirmDialog } from '../../components/ConfirmDialog';
import { Mascot } from '../../components/Mascot';
import { Button } from '../../components/ui/Button';
import { Card, EmptyState, Skeleton } from '../../components/ui/misc';
import { useToast } from '../../components/ui/toast-context';
import { plural } from '../../lib/format';
import { hostTitle } from '../../lib/host';
import { ispKeyName } from '../../lib/ispKey';
import { useMultiNamespace, useNamespace } from '../../lib/namespace';
import { providerLabel } from '../../lib/providers';
import { NEW_HOST_KEY_SETTING } from '../../lib/rescue';
import { RESCUE_SETTING } from '../../lib/rescueSetting';
import { keysThatLetIn, rescueUnknown, stillInRescue } from '../../lib/waiting';
import { ACCOUNT_WRITE_PERMISSIONS, canInList, readOnlyHere } from '../hosts/permissions';
import { ReadOnlyBadge } from '../hosts/ReadOnlyBadge';
import { AccountCard } from './AccountCard';
import { AddAccountDialog } from './AddAccountDialog';
import { EditAccountDialog } from './EditAccountDialog';

/**
 * The accounts, a card each. ?edit=<namespace>/<name> opens the edit dialog
 * of an account for those who may write it, and &setting= opens it at a
 * checkbox: rescue at the one that has servers wait in the rescue system
 * (rescueSettingPath), new-host-key at the one that trusts a rescue system's
 * first host key (newHostKeyPath). Both stay in the address while the dialog
 * is open.
 */
export function AccountsPage() {
  const auth = useAuth();
  const [ns] = useNamespace();
  const multi = useMultiNamespace();
  // Adding needs accounts.write in the namespace shown, or in some
  // namespace when all are shown; each card asks for its own.
  const canAdd = canInList(auth, 'accounts.write', ns);
  const [params, setParams] = useSearchParams();
  const edit = params.get('edit');
  const accounts = useAccounts(ns, edit !== null);
  const [openedAt] = useState(Date.now);
  const [adding, setAdding] = useState(false);
  const [editing, setEditing] = useState<Account | null>(null);
  const [deleting, setDeleting] = useState<Account | null>(null);
  const [deleteError, setDeleteError] = useState<string | null>(null);
  const del = useDeleteAccount();
  const toast = useToast();

  const items = accounts.data?.items ?? [];

  // The dialog fills its form once, as it opens, and saving writes the SSH
  // settings as a whole. From a list read before this page opened it would
  // put back what somebody changed since.
  const linked =
    accounts.dataUpdatedAt < openedAt
      ? undefined
      : items.find((a) => `${a.namespace}/${a.name}` === edit && auth.can('accounts.write', a.namespace));
  const closeEdit = () => {
    setEditing(null);
    if (edit === null && !params.has('setting')) return;
    setParams(
      (p) => {
        const n = new URLSearchParams(p);
        n.delete('edit');
        n.delete('setting');
        return n;
      },
      // Going back leads to where the link was, not to the dialog again.
      { replace: true },
    );
  };

  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-end justify-between gap-3">
        <div>
          <div className="flex items-center gap-2">
            <h1 className="text-lg font-semibold tracking-tight">Accounts</h1>
            {readOnlyHere(auth, ACCOUNT_WRITE_PERMISSIONS, ns) && <ReadOnlyBadge what="accounts" namespace={ns} />}
          </div>
          <p className="text-xs text-muted">
            ISP accounts meshi lists servers of{ns ? ` in namespace ${ns}` : multi ? ' in all namespaces' : ''}
          </p>
        </div>
        {canAdd && (
          <Button variant="primary" icon={<Plus className="size-4" />} onClick={() => setAdding(true)}>
            Add account
          </Button>
        )}
      </div>

      {accounts.error && (
        <div role="alert" className="flex items-start gap-2 rounded-lg bg-rose-50 px-4 py-3 text-sm text-rose-800 dark:bg-rose-500/10 dark:text-rose-300">
          <CircleAlert className="mt-0.5 size-4 shrink-0" aria-hidden />
          <div>
            <p className="font-medium">Could not load the accounts</p>
            <p className="text-xs">{errorMessage(accounts.error)}</p>
          </div>
        </div>
      )}

      {accounts.isPending ? (
        <div className="grid gap-4 xl:grid-cols-2">
          {[0, 1].map((i) => (
            <Card key={i} className="space-y-3 p-4">
              <Skeleton className="h-5 w-40" />
              <Skeleton className="h-3 w-64" />
              <Skeleton className="h-10 w-full" />
            </Card>
          ))}
        </div>
      ) : items.length === 0 && !accounts.error ? (
        <Card>
          <EmptyState
            illustration={
              <div className="flex items-end gap-2">
                <Mascot mood="inspecting" />
                <Mascot mood="cloud" />
              </div>
            }
            title="No accounts yet"
            description="Add a Hetzner Robot or Hetzner Cloud account: meshi lists its servers, reads their hardware and keeps them in the inventory."
            action={
              canAdd && (
                <Button variant="primary" icon={<Plus className="size-4" />} onClick={() => setAdding(true)}>
                  Add account
                </Button>
              )
            }
          />
        </Card>
      ) : (
        <div className="grid grid-cols-1 gap-4 xl:grid-cols-2" data-testid="accounts-list">
          {items.map((a) => (
            <AccountCard
              key={`${a.namespace}/${a.name}`}
              account={a}
              canSync={auth.can('accounts.sync', a.namespace)}
              canWrite={auth.can('accounts.write', a.namespace)}
              onEdit={() => setEditing(a)}
              onDelete={() => {
                setDeleteError(null);
                setDeleting(a);
              }}
            />
          ))}
        </div>
      )}

      <AddAccountDialog open={adding} onClose={() => setAdding(false)} namespace={ns} />
      <EditAccountDialog
        account={
          editing ? (items.find((a) => a.namespace === editing.namespace && a.name === editing.name) ?? editing) : (linked ?? null)
        }
        at={editing ? undefined : openAt(params.get('setting'))}
        onClose={closeEdit}
      />
      {deleting && (
        <ConfirmDialog
          open
          danger
          busy={del.isPending}
          error={deleteError}
          onClose={() => setDeleting(null)}
          title={`Delete account ${deleting.name}?`}
          confirmLabel="Delete account"
          typeToConfirm={deleting.name}
          onConfirm={() => {
            setDeleteError(null);
            del.mutate(deleting, {
              onSuccess: () => {
                toast.success('Account deleted', multi ? `${deleting.namespace}/${deleting.name}` : deleting.name);
                setDeleting(null);
              },
              onError: (err) => setDeleteError(`Could not delete the account: ${errorMessage(err)}`),
            });
          }}
        >
          <DeleteAccountText account={deleting} />
        </ConfirmDialog>
      )}
    </div>
  );
}

/** The checkbox that ?setting= names. */
function openAt(setting: string | null): 'rescue' | 'trust' | undefined {
  if (setting === RESCUE_SETTING) return 'rescue';
  return setting === NEW_HOST_KEY_SETTING ? 'trust' : undefined;
}

/**
 * What deleting an account takes with it: its hosts go, its archived
 * hosts stay (they have no owner), and so do the keys meshi registered at
 * the ISP and the servers that are in the rescue system, or may be. Until the
 * counts are read, the account's last listing says how many hosts it has.
 */
function DeleteAccountText({ account }: { account: Account }) {
  const of = { namespace: account.namespace, account: account.name };
  const hosts = useHosts(of).data;
  const archive = useHosts({ ...of, phase: ['Archived'] }).data;
  const live = hosts?.total;
  const archived = archive?.total ?? 0;
  const all = [...(hosts?.items ?? []), ...(archive?.items ?? [])];
  const waiting = all.filter(stillInRescue);
  const maybe = all.filter(rescueUnknown);
  return (
    <>
      <p>
        Its {plural(live ?? account.hosts, 'host')} {(live ?? account.hosts) === 1 ? 'is' : 'are'} removed from the inventory
        with it, and so are the Secrets meshi made for it. The servers at the provider are not touched.
      </p>
      <p className="mt-2" data-testid="archived-stay">
        {archived > 0
          ? `Its ${plural(archived, 'archived host')} ${archived === 1 ? 'stays' : 'stay'} in the archive, without an account.`
          : 'Archived hosts would stay in the archive.'}
      </p>
      {waiting.length > 0 && (
        <p className="mt-2 font-medium break-words" data-testid="servers-wait">
          {waiting.length === 1
            ? `${namesOf(waiting)} stays in the rescue system, where ${keysThatLetIn(waiting)} lets in as root. Start it from its disks first if its old system is to run.`
            : `${plural(waiting.length, 'server')} stay in the rescue system, where ${keysThatLetIn(waiting)} lets in as root: ${namesOf(waiting)}. Start them from their disks first if their old systems are to run.`}
        </p>
      )}
      {maybe.length > 0 && (
        <p className="mt-2 font-medium break-words" data-testid="servers-may-wait">
          {maybe.length === 1
            ? `${namesOf(maybe)} may be in the rescue system, where ${keysThatLetIn(maybe)} lets in as root. Start it from its disks first if its old system is to run.`
            : `${plural(maybe.length, 'server')} may be in the rescue system, where ${keysThatLetIn(maybe)} lets in as root: ${namesOf(maybe)}. Start them from their disks first if their old systems are to run.`}
        </p>
      )}
      {account.keysAtISP.length > 0 && (
        <p className="mt-2 wrap-anywhere" data-testid="keys-stay">
          Keys that meshi registered at {providerLabel(account.type)} stay there:{' '}
          <span className="font-mono">{account.keysAtISP.map((k) => ispKeyName(k.name, k.fingerprintMD5)).join(', ')}</span>. Remove
          them there when you no longer need them.
        </p>
      )}
    </>
  );
}

/** The names of a few hosts, and how many more there are. */
function namesOf(hosts: Host[]): string {
  const shown = hosts.slice(0, 8).map(hostTitle).join(', ');
  return hosts.length > 8 ? `${shown} and ${hosts.length - 8} more` : shown;
}
