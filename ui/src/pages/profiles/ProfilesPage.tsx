// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { Plus, RefreshCw } from 'lucide-react';
import { useState } from 'react';
import { errorMessage } from '../../api/client';
import { useDeleteOSProfile, useOSProfileCatalogue, useOSProfiles } from '../../api/profiles';
import type { OSProfile } from '../../api/types';
import { useAuth } from '../../auth/auth-context';
import { ConfirmDialog } from '../../components/ConfirmDialog';
import { Button } from '../../components/ui/Button';
import { useToast } from '../../components/ui/toast-context';
import { useMultiNamespace, useNamespace } from '../../lib/namespace';
import { canInList, readOnlyHere } from '../hosts/permissions';
import { ReadOnlyBadge } from '../hosts/ReadOnlyBadge';
import { EditProfileDialog, NewProfileDialog } from './ProfileDialog';
import { OwnProfiles } from './OwnProfiles';
import { PublishedProfiles } from './PublishedProfiles';
import { ViewOwnDialog, ViewPublishedDialog } from './ViewDialog';

/** What the page has open; "from" is the published profile a new one starts from, null for the first offered. */
type Open =
  | { kind: 'new'; from: string | null }
  | { kind: 'published'; name: string }
  | { kind: 'own' | 'edit' | 'delete'; profile: OSProfile }
  | null;

/**
 * The OS profiles: those ump's storage publishes, and those of your own,
 * which meshi checks with ump. ⋮ → Install OS… on a host's page installs one.
 */
export function ProfilesPage() {
  const auth = useAuth();
  const [ns] = useNamespace();
  const multi = useMultiNamespace();
  const canAdd = canInList(auth, 'accounts.write', ns);
  const catalogue = useOSProfileCatalogue();
  const own = useOSProfiles(ns);
  const del = useDeleteOSProfile();
  const toast = useToast();
  const [open, setOpen] = useState<Open>(null);
  const [deleteError, setDeleteError] = useState<string | null>(null);
  const close = () => setOpen(null);
  /** The profile as the list has it now: a check may have ended since it was opened. */
  const current = (p: OSProfile) => own.data?.items.find((x) => x.namespace === p.namespace && x.name === p.name) ?? p;
  const start = (from: string | null) => setOpen({ kind: 'new', from });

  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-end justify-between gap-3">
        <div>
          <div className="flex items-center gap-2">
            <h1 className="text-lg font-semibold tracking-tight">OS profiles</h1>
            {readOnlyHere(auth, ['accounts.write'], ns) && <ReadOnlyBadge what="OS profiles" namespace={ns} />}
          </div>
          <p className="max-w-3xl text-xs text-muted">
            What a server becomes when its system is installed: the operating system, the disks, the users and their keys,
            what runs before the first boot, the firewall. meshi lists and checks profiles; ⋮ → Install OS… on a host&apos;s page
            installs one.
          </p>
        </div>
        <div className="flex items-center gap-2">
          <Button
            icon={<RefreshCw className="size-4" />}
            loading={catalogue.isFetching || own.isFetching}
            onClick={() => {
              void catalogue.refetch();
              void own.refetch();
            }}
          >
            Reload
          </Button>
          {canAdd && (
            <Button variant="primary" icon={<Plus className="size-4" />} onClick={() => start(null)}>
              New profile
            </Button>
          )}
        </div>
      </div>

      <PublishedProfiles
        catalogue={catalogue.data}
        loading={catalogue.isPending}
        error={catalogue.error}
        canCreate={canAdd}
        onView={(name) => setOpen({ kind: 'published', name })}
        onNewFrom={start}
      />

      <OwnProfiles
        items={own.data?.items}
        loading={own.isPending}
        error={own.error}
        namespace={ns}
        canCreate={canAdd}
        canWrite={(p) => auth.can('accounts.write', p.namespace)}
        onNew={() => start(null)}
        onView={(profile) => setOpen({ kind: 'own', profile })}
        onEdit={(profile) => setOpen({ kind: 'edit', profile })}
        onDelete={(profile) => {
          setDeleteError(null);
          setOpen({ kind: 'delete', profile });
        }}
      />

      {open?.kind === 'new' && <NewProfileDialog namespace={ns} from={open.from} onClose={close} />}
      {open?.kind === 'edit' && <EditProfileDialog profile={open.profile} onClose={close} />}
      {open?.kind === 'own' && <ViewOwnDialog profile={current(open.profile)} onClose={close} />}
      {open?.kind === 'published' && (
        <ViewPublishedDialog name={open.name} onClose={close} onNewFrom={canAdd ? () => start(open.name) : undefined} />
      )}
      {open?.kind === 'delete' && (
        <ConfirmDialog
          open
          danger
          busy={del.isPending}
          error={deleteError}
          onClose={close}
          title={`Delete OS profile ${open.profile.name}?`}
          confirmLabel="Delete profile"
          onConfirm={() => {
            const p = open.profile;
            setDeleteError(null);
            del.mutate(p, {
              onSuccess: () => {
                toast.success('OS profile deleted', multi ? `${p.namespace}/${p.name}` : p.name);
                close();
              },
              onError: (err) => setDeleteError(`Could not delete the profile: ${errorMessage(err)}`),
            });
          }}
        >
          <p>
            The profile and its YAML are gone then{multi ? ` from the namespace ${open.profile.namespace}` : ''}. No server
            is touched.
          </p>
        </ConfirmDialog>
      )}
    </div>
  );
}
