// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { FileCode, Lock, Pencil, Plus, Trash2, TriangleAlert } from 'lucide-react';
import { useState } from 'react';
import { useDeleteBinding, useRoleBinding, useRoleBindings, type RoleBinding, type Subject } from '../../api/admin';
import { ALL_NAMESPACES } from '../../api/types';
import { useAuth } from '../../auth/auth-context';
import { ConfirmDialog } from '../../components/ConfirmDialog';
import { CopyButton } from '../../components/CopyButton';
import { RelativeTime } from '../../components/RelativeTime';
import { Badge } from '../../components/ui/Badge';
import { Button } from '../../components/ui/Button';
import { Dialog } from '../../components/ui/Dialog';
import { Skeleton, Tooltip } from '../../components/ui/misc';
import { useToast } from '../../components/ui/toast-context';
import { useMultiNamespace } from '../../lib/namespace';
import { BindingDialog } from './BindingDialog';
import { AdminTable, LoadError, RefusalAlert, RoleBadge, SectionHeader, SkeletonRows, Td, Th } from './parts';
import { bindingSource, grantText, isConfigurationBinding, namespacesText, refusalText, subjectText } from './text';

const CONFIGURATION = 'Defined in the Helm values or auth.yaml';

export function RoleBindingsPage() {
  const { can, session } = useAuth();
  const manage = can('access.manage', ALL_NAMESPACES);
  const bindings = useRoleBindings();
  const del = useDeleteBinding();
  const toast = useToast();
  const [editing, setEditing] = useState<RoleBinding | 'new' | null>(null);
  const [deleting, setDeleting] = useState<RoleBinding | null>(null);
  const [yaml, setYaml] = useState<string | null>(null);
  const me = session?.principal.user;

  const items = [...(bindings.data?.items ?? [])].sort(
    (a, b) => Number(isConfigurationBinding(b)) - Number(isConfigurationBinding(a)) || a.name.localeCompare(b.name),
  );
  // A binding that names the caller is changed by another user-admin.
  const namesMe = (b: RoleBinding) => me !== undefined && b.subjects.some((s) => s.kind === 'User' && s.name === me);
  // With one namespace in use, bindings for all namespaces need no
  // Namespaces column; a binding that names namespaces still shows it.
  const multi = useMultiNamespace();
  const showNamespaces = multi || items.some((b) => !b.namespaces.includes(ALL_NAMESPACES));
  const columns = showNamespaces ? 7 : 6;

  return (
    <>
      <SectionHeader
        title="Role bindings"
        description={`A binding gives one role${multi ? ' in some namespaces, or all,' : ''} to users, groups, emails or subjects of identity providers. Nobody can give a permission they do not hold, or change a binding that names them.`}
        action={
          manage && (
            <Button variant="primary" icon={<Plus className="size-4" />} onClick={() => setEditing('new')}>
              New binding
            </Button>
          )
        }
      />

      {bindings.error && <LoadError what="role bindings" error={bindings.error} />}

      <AdminTable label="Role bindings" busy={bindings.isPending}>
        <thead>
          <tr>
            <Th>Name</Th>
            <Th>Role</Th>
            {showNamespaces && <Th>Namespaces</Th>}
            <Th>Subjects</Th>
            <Th>Source</Th>
            <Th>Expires</Th>
            <Th>
              <span className="sr-only">Actions</span>
            </Th>
          </tr>
        </thead>
        <tbody>
          {bindings.isPending ? (
            <SkeletonRows columns={columns} />
          ) : items.length === 0 ? (
            <tr>
              <Td colSpan={columns} className="py-8 text-center text-muted">
                No role bindings yet.
              </Td>
            </tr>
          ) : (
            items.map((b) => {
              const src = bindingSource(b);
              const config = isConfigurationBinding(b);
              const mine = namesMe(b);
              return (
                <tr key={`${b.source}/${b.name}/${b.role}`} className="group/row hover:bg-surface-2/40" data-testid="binding-row" aria-label={`Binding ${b.name}`}>
                  <Td>
                    <div className="font-mono text-[0.8125rem] font-medium">{b.name}</div>
                    {b.description && <div className="max-w-80 text-xs text-muted">{b.description}</div>}
                    {b.warnings.length > 0 && (
                      <ul className="mt-1 space-y-0.5" aria-label="Warnings">
                        {b.warnings.map((w) => (
                          <li key={w} className="flex items-start gap-1 text-xs text-amber-700 dark:text-amber-300">
                            <TriangleAlert className="mt-0.5 size-3 shrink-0" aria-hidden />
                            {w}
                          </li>
                        ))}
                      </ul>
                    )}
                  </Td>
                  <Td>
                    <RoleBadge role={b.role} />
                  </Td>
                  {showNamespaces && <Td className="text-xs">{namespacesText(b.namespaces)}</Td>}
                  <Td>
                    <SubjectList subjects={b.subjects} />
                  </Td>
                  <Td>
                    <Badge tone={config ? 'violet' : 'neutral'} title={src.help} icon={config ? <Lock className="size-3" aria-hidden /> : undefined}>
                      {src.label}
                    </Badge>
                  </Td>
                  <Td className="text-xs whitespace-nowrap">
                    {b.expired ? (
                      <Badge tone="danger" title="It gives nothing; meshi does not delete it">
                        expired
                      </Badge>
                    ) : b.expiresAt ? (
                      <RelativeTime time={b.expiresAt} />
                    ) : (
                      <span className="text-subtle">never</span>
                    )}
                  </Td>
                  <Td className="text-right whitespace-nowrap">
                    <div className="flex items-center justify-end gap-1">
                      <Button size="sm" variant="ghost" icon={<FileCode className="size-3.5" />} aria-label={`View YAML of ${b.name}`} onClick={() => setYaml(b.name)}>
                        YAML
                      </Button>
                      {manage &&
                        (config ? (
                          <Tooltip content={CONFIGURATION}>
                            <span className="px-2 text-xs text-muted" tabIndex={0}>
                              read-only
                            </span>
                          </Tooltip>
                        ) : (
                          <>
                            <Button
                              size="sm"
                              variant="ghost"
                              icon={<Pencil className="size-3.5" />}
                              aria-label={`Edit ${b.name}`}
                              disabled={mine}
                              title={mine ? 'Names you: another user-admin must change it' : undefined}
                              onClick={() => setEditing(b)}
                            >
                              Edit
                            </Button>
                            <Button
                              size="sm"
                              variant="danger-ghost"
                              icon={<Trash2 className="size-3.5" />}
                              aria-label={`Delete ${b.name}`}
                              disabled={mine}
                              title={mine ? 'Names you: another user-admin must delete it' : undefined}
                              onClick={() => {
                                del.reset();
                                setDeleting(b);
                              }}
                            />
                          </>
                        ))}
                    </div>
                  </Td>
                </tr>
              );
            })
          )}
        </tbody>
      </AdminTable>

      {editing && <BindingDialog binding={editing === 'new' ? null : editing} onClose={() => setEditing(null)} />}
      {yaml && <YamlDialog name={yaml} onClose={() => setYaml(null)} />}
      {deleting && (
        <ConfirmDialog
          open
          danger
          busy={del.isPending}
          error={del.error ? refusalText(del.error) : undefined}
          title={`Delete binding ${deleting.name}?`}
          confirmLabel="Delete binding"
          onClose={() => setDeleting(null)}
          onConfirm={() =>
            del.mutate(deleting.name, {
              onSuccess: () => {
                toast.success('Binding deleted', deleting.name);
                setDeleting(null);
              },
            })
          }
        >
          <p>
            Its subjects lose {grantText(deleting, multi)} at their next request, unless another
            binding gives it to them.
          </p>
        </ConfirmDialog>
      )}
    </>
  );
}

function SubjectList({ subjects }: { subjects: Subject[] }) {
  return (
    <ul className="flex flex-col gap-0.5 text-xs" aria-label="Subjects">
      {subjects.map((s, i) => (
        <li key={i} className="flex min-w-0 items-baseline gap-1.5" title={subjectText(s)}>
          <span className="shrink-0 text-muted">{s.kind}</span>
          <span className="max-w-72 truncate font-mono">{s.name}</span>
          {s.provider && <span className="shrink-0 text-muted">at {s.provider}</span>}
        </li>
      ))}
    </ul>
  );
}

/** A binding as a MeshiRoleBinding manifest, for git. */
function YamlDialog({ name, onClose }: { name: string; onClose: () => void }) {
  const q = useRoleBinding(name);
  const yaml = q.data?.yaml ?? '';
  return (
    <Dialog
      open
      onClose={onClose}
      size="lg"
      title={`YAML of ${name}`}
      description="A MeshiRoleBinding manifest, to keep in git. Bindings applied with kubectl skip the checks meshi's API makes: whoever may write them in meshi's namespace controls access to meshi."
      footer={
        <Button variant="primary" onClick={onClose}>
          Close
        </Button>
      }
    >
      {q.isPending ? (
        <div className="space-y-2">
          <Skeleton className="h-3.5 w-64" />
          <Skeleton className="h-3.5 w-80" />
          <Skeleton className="h-3.5 w-48" />
        </div>
      ) : q.error ? (
        <RefusalAlert error={q.error} />
      ) : yaml ? (
        <div className="relative">
          <pre className="max-h-[55vh] overflow-auto rounded-md border border-border bg-surface-2 p-3 font-mono text-xs leading-relaxed" data-testid="binding-yaml">
            {yaml}
          </pre>
          <div className="absolute top-2 right-2 flex items-center gap-1 rounded bg-surface px-1.5 py-0.5 text-xs text-muted shadow-xs">
            Copy
            <CopyButton value={yaml} what={`the YAML of ${name}`} />
          </div>
        </div>
      ) : (
        <p className="text-sm text-muted">The API sent no manifest for this binding.</p>
      )}
    </Dialog>
  );
}
