// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { CircleAlert, Lock } from 'lucide-react';
import type { ReactNode, TdHTMLAttributes, ThHTMLAttributes } from 'react';
import { errorMessage } from '../../api/client';
import type { Role, RoleGrant } from '../../api/types';
import { useAuth } from '../../auth/auth-context';
import { HowPeopleSignIn } from '../../auth/SharedToken';
import { Badge } from '../../components/ui/Badge';
import { fieldAria } from '../../components/ui/field';
import { Field, Textarea } from '../../components/ui/form';
import { Card, EmptyState, Skeleton } from '../../components/ui/misc';
import { useMultiNamespace } from '../../lib/namespace';
import { cn } from '../../lib/util';
import { grantText, inNamespaces, REASON_MAX, refusal, ROLE_HELP, ROLE_TONE } from './text';

/** The heading of an administration page, its explanation and its main action. */
export function SectionHeader({ title, description, action }: { title: string; description: ReactNode; action?: ReactNode }) {
  return (
    <div className="flex flex-wrap items-end justify-between gap-3">
      <div className="min-w-0">
        <h2 className="text-base font-semibold">{title}</h2>
        <p className="max-w-3xl text-xs text-muted">{description}</p>
      </div>
      {action}
    </div>
  );
}

/** A table of an administration page, in a card. */
export function AdminTable({ label, busy, children }: { label: string; busy?: boolean; children: ReactNode }) {
  return (
    <Card className="overflow-x-auto">
      <table className="w-full border-collapse text-sm" aria-label={label} aria-busy={busy}>
        {children}
      </table>
    </Card>
  );
}

export function Th({ className, children, ...rest }: ThHTMLAttributes<HTMLTableCellElement>) {
  return (
    <th
      scope="col"
      className={cn('h-9 border-b border-border bg-surface-2/50 px-3 text-left text-xs font-medium whitespace-nowrap text-muted', className)}
      {...rest}
    >
      {children}
    </th>
  );
}

export function Td({ className, children, ...rest }: TdHTMLAttributes<HTMLTableCellElement>) {
  return (
    <td className={cn('border-b border-border px-3 py-2 align-middle group-last/row:border-0', className)} {...rest}>
      {children}
    </td>
  );
}

/** Placeholder rows while a list loads. */
export function SkeletonRows({ columns, rows = 4 }: { columns: number; rows?: number }) {
  return (
    <>
      {Array.from({ length: rows }, (_, i) => (
        <tr key={i}>
          {Array.from({ length: columns }, (_, j) => (
            <td key={j} className="h-11 border-b border-border px-3">
              <Skeleton className={cn('h-3.5', j === 0 ? 'w-32' : 'w-16')} />
            </td>
          ))}
        </tr>
      ))}
    </>
  );
}

/** A list that could not be read. */
export function LoadError({ what, error }: { what: string; error: unknown }) {
  return (
    <div role="alert" className="flex items-start gap-2 rounded-lg bg-rose-50 px-4 py-3 text-sm text-rose-800 dark:bg-rose-500/10 dark:text-rose-300">
      <CircleAlert className="mt-0.5 size-4 shrink-0" aria-hidden />
      <div>
        <p className="font-medium">Could not load the {what}</p>
        <p className="text-xs">{errorMessage(error)}</p>
      </div>
    </div>
  );
}

/** The API's refusal, in a dialog: what it means, then the API's reason. */
export function RefusalAlert({ error, className }: { error: unknown; className?: string }) {
  if (!error) return null;
  const { title, reason } = refusal(error);
  return (
    <div
      role="alert"
      className={cn(
        'flex items-start gap-2 rounded-md bg-rose-50 px-3 py-2 text-xs break-words text-rose-800 dark:bg-rose-500/10 dark:text-rose-300',
        className,
      )}
    >
      <CircleAlert className="mt-0.5 size-3.5 shrink-0" aria-hidden />
      <div className="min-w-0">
        {title && <p className="font-medium">{title}</p>}
        <p>{reason}</p>
      </div>
    </div>
  );
}

/** The reason of a change, for the audit log: required, 3 to 500 characters. */
export function ReasonField({
  id,
  value,
  onChange,
  error,
  disabled,
}: {
  id: string;
  value: string;
  onChange: (v: string) => void;
  error: string | null;
  disabled?: boolean;
}) {
  const help = 'Recorded in the audit log with your name, such as a ticket number.';
  return (
    <Field id={id} label="Reason" required help={help} error={error}>
      <Textarea
        {...fieldAria(id, error, help)}
        rows={2}
        maxLength={REASON_MAX}
        value={value}
        disabled={disabled}
        onChange={(e) => onChange(e.target.value)}
      />
    </Field>
  );
}

export function RoleBadge({ role }: { role: Role }) {
  return (
    <Badge tone={ROLE_TONE[role] ?? 'neutral'} title={ROLE_HELP[role]}>
      {role}
    </Badge>
  );
}

/** What someone holds: "admin in all namespaces", one per line ("admin" with one namespace in use). */
export function GrantList({ roles, empty = 'No role' }: { roles: RoleGrant[]; empty?: string }) {
  const multi = useMultiNamespace();
  if (roles.length === 0) return <span className="text-xs text-subtle">{empty}</span>;
  return (
    <ul className="flex flex-col gap-0.5" aria-label="Roles">
      {roles.map((g) => {
        const where = inNamespaces(g.namespaces, multi);
        return (
          <li key={`${g.role}/${g.namespaces.join(',')}`} className="flex flex-wrap items-center gap-1.5 text-xs" title={g.bindings?.length ? `From ${g.bindings.join(', ')}` : undefined}>
            <RoleBadge role={g.role} />
            {where && <span className="text-muted">{where.trim()}</span>}
            <span className="sr-only">{grantText(g, multi)}</span>
          </li>
        );
      })}
    </ul>
  );
}

/** What a page shows to someone without access.read. */
export function NoAccess({ token }: { token: boolean }) {
  const people = useAuth().info.auth?.people;
  return (
    <Card>
      <EmptyState
        icon={<Lock className="size-5" aria-hidden />}
        title="No access to administration"
        description={
          token
            ? people
              ? (
                  <div className="space-y-2">
                    <p>API tokens never manage access: that takes a person with the role user-admin.</p>
                    <HowPeopleSignIn people={people} />
                  </div>
                )
              : 'API tokens never manage access. Sign in as a person with the role user-admin.'
            : 'Users, role bindings and sessions are managed by people with the role user-admin. Ask one of them if you need it.'
        }
      />
    </Card>
  );
}
