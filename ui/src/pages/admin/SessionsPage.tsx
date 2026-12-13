// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { X } from 'lucide-react';
import { useId, useState } from 'react';
import { useSearchParams } from 'react-router';
import { useEndAnySession, useIdentityProviders, useSessions, useUsers } from '../../api/admin';
import { ALL_NAMESPACES, type SessionInfo } from '../../api/types';
import { useAuth } from '../../auth/auth-context';
import { ConfirmDialog } from '../../components/ConfirmDialog';
import { RelativeTime } from '../../components/RelativeTime';
import { Badge } from '../../components/ui/Badge';
import { Button } from '../../components/ui/Button';
import { Select } from '../../components/ui/form';
import { useToast } from '../../components/ui/toast-context';
import { plural } from '../../lib/format';
import { AdminTable, LoadError, SectionHeader, SkeletonRows, Td, Th } from './parts';
import { methodText, refusalText, sessionOwner } from './text';

/** When a session ends without activity: the idle limit, or the absolute one when that comes first. */
function endsAt(s: SessionInfo): string {
  return Date.parse(s.expiresAt) < Date.parse(s.idleExpiresAt) ? s.expiresAt : s.idleExpiresAt;
}

export function SessionsPage() {
  const id = useId();
  const { can } = useAuth();
  const manage = can('access.manage', ALL_NAMESPACES);
  const [params, setParams] = useSearchParams();
  const user = params.get('user') ?? '';
  const sessions = useSessions(user);
  const users = useUsers();
  const providers = useIdentityProviders();
  const end = useEndAnySession();
  const toast = useToast();
  const [ending, setEnding] = useState<SessionInfo | null>(null);

  const items = [...(sessions.data?.items ?? [])].sort((a, b) => Date.parse(b.lastActivityAt) - Date.parse(a.lastActivityAt));
  const names = [...new Set([...(users.data?.items ?? []).map((u) => u.name), ...(user ? [user] : [])])].sort();

  const setUser = (v: string) =>
    setParams((p) => {
      const n = new URLSearchParams(p);
      if (v) n.set('user', v);
      else n.delete('user');
      return n;
    });

  return (
    <>
      <SectionHeader
        title="Sessions"
        description="Who is signed in, since when and from where. A session ends after its idle limit without activity, at its time limit, or when it is ended here."
        action={
          <div className="flex items-center gap-1.5">
            <label htmlFor={`${id}-user`} className="text-xs text-muted">
              User
            </label>
            <Select id={`${id}-user`} size="sm" value={user} onChange={(e) => setUser(e.target.value)} className="max-w-48">
              <option value="">All users</option>
              {names.map((n) => (
                <option key={n} value={n}>
                  {n}
                </option>
              ))}
            </Select>
          </div>
        }
      />

      {sessions.error && <LoadError what="sessions" error={sessions.error} />}

      <AdminTable label="Sessions" busy={sessions.isPending}>
        <thead>
          <tr>
            <Th>User</Th>
            <Th>Signed in with</Th>
            <Th>Signed in</Th>
            <Th>Last activity</Th>
            <Th>Ends without activity</Th>
            <Th>Ends at the latest</Th>
            <Th>Address</Th>
            {manage && (
              <Th>
                <span className="sr-only">Actions</span>
              </Th>
            )}
          </tr>
        </thead>
        <tbody>
          {sessions.isPending ? (
            <SkeletonRows columns={manage ? 8 : 7} />
          ) : items.length === 0 ? (
            <tr>
              <Td colSpan={8} className="py-8 text-center text-muted">
                {user ? `${user} has no session.` : 'Nobody is signed in with a session.'}
              </Td>
            </tr>
          ) : (
            items.map((s) => (
              <tr key={s.name} className="group/row hover:bg-surface-2/40" data-testid="session-row" aria-label={`Session of ${sessionOwner(s)}`}>
                <Td>
                  <div className="flex flex-wrap items-center gap-1.5">
                    <span className={s.user ? 'font-mono text-[0.8125rem] font-medium' : 'text-muted'}>{sessionOwner(s)}</span>
                    {s.current && <Badge tone="accent">this session</Badge>}
                  </div>
                </Td>
                <Td className="whitespace-nowrap">{methodText(s.method, s.provider, providers.data?.items)}</Td>
                <Td className="text-xs">
                  <RelativeTime time={s.createdAt} />
                </Td>
                <Td className="text-xs">
                  <RelativeTime time={s.lastActivityAt} />
                </Td>
                <Td className="text-xs">
                  <RelativeTime time={endsAt(s)} />
                </Td>
                <Td className="text-xs">
                  <RelativeTime time={s.expiresAt} />
                </Td>
                <Td className="font-mono text-xs">{s.address || '—'}</Td>
                {manage && (
                  <Td className="text-right">
                    {s.current ? (
                      <span className="text-xs text-muted" title="Sign out to end the session of this tab">
                        —
                      </span>
                    ) : (
                      <Button
                        size="sm"
                        variant="danger-ghost"
                        icon={<X className="size-3.5" />}
                        aria-label={`End session of ${sessionOwner(s)} from ${s.address || 'an unknown address'}`}
                        onClick={() => {
                          end.reset();
                          setEnding(s);
                        }}
                      >
                        End
                      </Button>
                    )}
                  </Td>
                )}
              </tr>
            ))
          )}
        </tbody>
      </AdminTable>
      {!sessions.isPending && items.length > 0 && (
        <p className="text-xs text-muted" aria-live="polite">
          {plural(items.length, 'session')}
        </p>
      )}

      {ending && (
        <ConfirmDialog
          open
          danger
          busy={end.isPending}
          error={end.error ? refusalText(end.error) : undefined}
          title={`End the session of ${sessionOwner(ending)}?`}
          confirmLabel="End session"
          onClose={() => setEnding(null)}
          onConfirm={() =>
            end.mutate(ending.name, {
              onSuccess: () => {
                toast.success('Session ended', sessionOwner(ending));
                setEnding(null);
              },
            })
          }
        >
          <p>
            The browser that holds it ({ending.address || 'unknown address'}, signed in <RelativeTime time={ending.createdAt} />) is
            signed out at its next request. Its user can sign in again; to keep them out, disable the user.
          </p>
        </ConfirmDialog>
      )}
    </>
  );
}
