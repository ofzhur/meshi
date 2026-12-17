// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { Eye, Pencil, Plus, Trash2 } from 'lucide-react';
import type { OSProfile } from '../../api/types';
import { Mascot } from '../../components/Mascot';
import { Button } from '../../components/ui/Button';
import { EmptyState, Panel } from '../../components/ui/misc';
import { useMultiNamespace } from '../../lib/namespace';
import { archsText } from '../../lib/profiles';
import { LoadError, SkeletonRows, Td, Th } from '../admin/parts';
import { ValidBadge } from './ValidBadge';

/** The profiles of your own in the namespace shown, with what ump says of each. */
export function OwnProfiles({
  items,
  loading,
  error,
  namespace,
  canCreate,
  canWrite,
  onNew,
  onView,
  onEdit,
  onDelete,
}: {
  items: OSProfile[] | undefined;
  loading: boolean;
  error: Error | null;
  /** The namespace shown; "" for all. */
  namespace: string;
  canCreate: boolean;
  canWrite: (p: OSProfile) => boolean;
  onNew: () => void;
  onView: (p: OSProfile) => void;
  onEdit: (p: OSProfile) => void;
  onDelete: (p: OSProfile) => void;
}) {
  const multi = useMultiNamespace();
  const columns = ['Name', ...(multi ? ['Namespace'] : []), 'OS', 'Architectures', 'Valid', 'Description'];
  return (
    <Panel title="Yours" data-testid="own-profiles" bodyClassName="space-y-3">
      <p className="text-xs text-muted">
        Profiles you write{namespace ? `, in namespace ${namespace}` : ''}. Each is for the hosts of its namespace, and meshi
        checks it with ump.
      </p>
      {error && <LoadError what="profiles" error={error} />}
      {items?.length === 0 ? (
        <EmptyState
          className="py-8"
          illustration={<Mascot mood="empty" />}
          title="No profiles of your own yet"
          description="Start from a published one and change what is different on your servers: the users, the packages, the disks."
          action={
            canCreate && (
              <Button variant="primary" icon={<Plus className="size-4" />} onClick={onNew}>
                New profile
              </Button>
            )
          }
        />
      ) : (
        (loading || items) && (
          <div className="overflow-x-auto">
            <table className="w-full border-collapse text-sm" aria-label="Your profiles" aria-busy={loading}>
              <thead>
                <tr>
                  {columns.map((c) => (
                    <Th key={c}>{c}</Th>
                  ))}
                  <Th>
                    <span className="sr-only">Actions</span>
                  </Th>
                </tr>
              </thead>
              <tbody>
                {loading && <SkeletonRows columns={columns.length + 1} rows={2} />}
                {items?.map((p) => (
                  <tr key={`${p.namespace}/${p.name}`} className="group/row" data-testid="own-row" aria-label={`Profile ${p.name}`}>
                    <Td className="font-mono font-medium whitespace-nowrap">{p.name}</Td>
                    {multi && <Td className="whitespace-nowrap">{p.namespace}</Td>}
                    <Td className="font-mono text-xs whitespace-nowrap">{p.os || '—'}</Td>
                    <Td className="whitespace-nowrap">{p.os ? archsText(p.archs) : '—'}</Td>
                    <Td className="max-w-md min-w-48">
                      <ValidBadge profile={p} />
                      {p.checked && p.valid.status !== 'True' && (
                        <p className="mt-1 text-xs break-words whitespace-pre-line text-muted">{p.valid.message}</p>
                      )}
                    </Td>
                    <Td className="min-w-48 text-xs text-muted">{p.description}</Td>
                    <Td>
                      <div className="flex justify-end gap-1.5">
                        <Button size="sm" icon={<Eye className="size-3.5" />} aria-label={`View ${p.name}`} onClick={() => onView(p)}>
                          View
                        </Button>
                        {canWrite(p) && (
                          <>
                            <Button size="sm" icon={<Pencil className="size-3.5" />} aria-label={`Edit ${p.name}`} onClick={() => onEdit(p)}>
                              Edit
                            </Button>
                            <Button
                              size="sm"
                              variant="danger-ghost"
                              icon={<Trash2 className="size-3.5" />}
                              aria-label={`Delete ${p.name}`}
                              onClick={() => onDelete(p)}
                            >
                              Delete
                            </Button>
                          </>
                        )}
                      </div>
                    </Td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )
      )}
    </Panel>
  );
}
