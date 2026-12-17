// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { CircleAlert, Eye, FilePlus2 } from 'lucide-react';
import type { OSProfileCatalogue, PublishedProfile } from '../../api/types';
import { RelativeTime } from '../../components/RelativeTime';
import { Button } from '../../components/ui/Button';
import { Panel } from '../../components/ui/misc';
import { archsText } from '../../lib/profiles';
import { LoadError, SkeletonRows, Td, Th } from '../admin/parts';

/**
 * The profiles ump's storage publishes: the ones meshi offers, in its
 * order, then the others, folded away. Where the list comes from and how
 * old it is stands above it.
 */
export function PublishedProfiles({
  catalogue,
  loading,
  error,
  ...actions
}: {
  catalogue: OSProfileCatalogue | undefined;
  loading: boolean;
  error: Error | null;
} & RowActions) {
  const offered = catalogue?.profiles.filter((p) => p.offered) ?? [];
  const others = catalogue?.profiles.filter((p) => !p.offered) ?? [];
  return (
    <Panel title="Published" data-testid="published-profiles" bodyClassName="space-y-3">
      {error && <LoadError what="published profiles" error={error} />}
      {catalogue && <Source catalogue={catalogue} />}
      {(loading || offered.length > 0) && (
        <ProfileTable label="Published profiles" profiles={offered} loading={loading} {...actions} />
      )}
      {catalogue && offered.length === 0 && others.length > 0 && (
        <p className="text-sm text-muted">The storage publishes none of the profiles meshi offers.</p>
      )}
      {others.length > 0 && (
        <details data-testid="other-published" className="rounded-lg border border-border">
          <summary className="cursor-pointer px-3 py-2 text-sm font-medium">
            Other published profiles <span className="font-normal text-muted">({others.length})</span>
          </summary>
          <p className="px-3 pb-2 text-xs text-muted">
            They are ump&apos;s; meshi does not offer them itself. You may start a profile of your own from them all the same.
          </p>
          <ProfileTable label="Other published profiles" profiles={others} {...actions} />
        </details>
      )}
    </Panel>
  );
}

/** Where the list comes from, when it was read, and what went wrong. */
function Source({ catalogue: c }: { catalogue: OSProfileCatalogue }) {
  return (
    <div className="space-y-2 text-xs text-muted" data-testid="profiles-source">
      <p>
        From <span className="font-mono break-all text-fg">{c.storage}</span>
        {c.fetchedAt && (
          <>
            , read <RelativeTime time={c.fetchedAt} />
          </>
        )}
      </p>
      {c.builtin && <p>The storage has no index: this is the built-in list of this meshi&apos;s ump.</p>}
      {c.error && (
        <div role="alert" className="flex items-start gap-2 rounded-lg bg-amber-50 px-3 py-2 text-amber-900 dark:bg-amber-500/10 dark:text-amber-200">
          <CircleAlert className="mt-0.5 size-3.5 shrink-0" aria-hidden />
          <div className="min-w-0 break-words">
            <p className="font-medium">
              {c.profiles.length > 0 ? 'Could not read the storage again; this is the list read before' : 'Could not read the storage'}
            </p>
            <p>{c.error}</p>
          </div>
        </div>
      )}
    </div>
  );
}

interface RowActions {
  canCreate: boolean;
  onView: (name: string) => void;
  onNewFrom: (name: string) => void;
}

function ProfileTable({
  label,
  profiles,
  loading = false,
  canCreate,
  onView,
  onNewFrom,
}: { label: string; profiles: PublishedProfile[]; loading?: boolean } & RowActions) {
  return (
    <div className="overflow-x-auto">
      <table className="w-full border-collapse text-sm" aria-label={label} aria-busy={loading}>
        <thead>
          <tr>
            <Th>Name</Th>
            <Th>OS</Th>
            <Th>Family</Th>
            <Th>Architectures</Th>
            <Th>Description</Th>
            <Th>
              <span className="sr-only">Actions</span>
            </Th>
          </tr>
        </thead>
        <tbody>
          {loading && <SkeletonRows columns={6} rows={3} />}
          {profiles.map((p) => (
            <tr key={p.name} className="group/row" data-testid="published-row" aria-label={`Profile ${p.name}`}>
              <Td className="font-mono font-medium whitespace-nowrap">{p.name}</Td>
              <Td className="font-mono text-xs whitespace-nowrap">{p.os}</Td>
              <Td className="whitespace-nowrap">{p.family}</Td>
              <Td className="whitespace-nowrap">{archsText(p.archs)}</Td>
              <Td className="min-w-64 text-xs text-muted">
                {p.description}
                {p.problem && <p className="mt-1 text-amber-700 dark:text-amber-300">{p.problem}</p>}
              </Td>
              <Td>
                <div className="flex justify-end gap-1.5">
                  <Button size="sm" icon={<Eye className="size-3.5" />} aria-label={`View ${p.name}`} onClick={() => onView(p.name)}>
                    View
                  </Button>
                  {canCreate && (
                    <Button
                      size="sm"
                      icon={<FilePlus2 className="size-3.5" />}
                      aria-label={`New from ${p.name}`}
                      onClick={() => onNewFrom(p.name)}
                    >
                      New from this
                    </Button>
                  )}
                </div>
              </Td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}
