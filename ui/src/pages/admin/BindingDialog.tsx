// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { Plus, TriangleAlert, X } from 'lucide-react';
import { useId, useState, type ReactNode } from 'react';
import {
  SUBJECT_KINDS,
  useCreateBinding,
  useIdentityProviders,
  useUpdateBinding,
  useUsers,
  type ProviderStatus,
  type RoleBinding,
  type RoleBindingCreate,
  type RoleBindingSpec,
  type Subject,
  type SubjectKind,
} from '../../api/admin';
import { ALL_NAMESPACES, ROLES, type Role } from '../../api/types';
import { useAuth } from '../../auth/auth-context';
import { Button } from '../../components/ui/Button';
import { Dialog } from '../../components/ui/Dialog';
import { fieldAria } from '../../components/ui/field';
import { Field, Input, Select, Textarea } from '../../components/ui/form';
import { useToast } from '../../components/ui/toast-context';
import { useMultiNamespace } from '../../lib/namespace';
import { cn } from '../../lib/util';
import { RefusalAlert } from './parts';
import {
  bindingNameProblem,
  grantText,
  inNamespaces,
  namespaceProblem,
  ROLE_HELP,
  ROLE_PERMISSIONS,
  SUBJECT_HELP,
  suggestBindingName,
} from './text';

interface SubjectRow {
  key: number;
  kind: SubjectKind;
  provider: string;
  name: string;
}

interface BindingForm {
  name: string;
  /** The name was typed: it no longer follows the role and subject. */
  nameTyped: boolean;
  role: Role;
  allNamespaces: boolean;
  /** Namespace names, separated by commas or spaces. */
  namespaces: string;
  subjects: SubjectRow[];
  description: string;
  /** yyyy-mm-dd, or "" for never. */
  expires: string;
}

let rowKey = 0;
const row = (s?: Partial<Subject>): SubjectRow => ({
  key: ++rowKey,
  kind: s?.kind ?? 'User',
  provider: s?.provider ?? '',
  name: s?.name ?? '',
});

function formOf(binding: RoleBinding | null, initial: Partial<RoleBindingCreate> | undefined): BindingForm {
  const src: Partial<RoleBindingSpec> = binding ?? initial ?? {};
  const namespaces = src.namespaces ?? [ALL_NAMESPACES];
  const subjects = (src.subjects ?? []).map(row);
  const role = src.role ?? 'viewer';
  return {
    name: binding?.name ?? initial?.name ?? suggestBindingName(subjects[0], role),
    nameTyped: binding !== null || initial?.name !== undefined,
    role,
    allNamespaces: namespaces.includes(ALL_NAMESPACES),
    namespaces: namespaces.filter((n) => n !== ALL_NAMESPACES).join(', '),
    subjects: subjects.length ? subjects : [row()],
    description: src.description ?? '',
    expires: src.expiresAt ? src.expiresAt.slice(0, 10) : '',
  };
}

const splitNames = (s: string) => s.split(/[\s,]+/).filter(Boolean);

/** The form's problems by field: "name", "namespaces", "subject-1", "expires". */
function check(f: BindingForm, creating: boolean, providers: ProviderStatus[] | undefined): Record<string, string> {
  const out: Record<string, string> = {};
  if (creating) {
    const p = bindingNameProblem(f.name);
    if (p) out.name = p;
  }
  if (!f.allNamespaces && f.role !== 'user-admin') {
    const names = splitNames(f.namespaces);
    if (names.length === 0) out.namespaces = 'name at least one namespace, or choose all namespaces';
    else {
      const bad = names.map(namespaceProblem).find(Boolean);
      if (bad) out.namespaces = bad;
    }
  }
  f.subjects.forEach((s, i) => {
    const key = `subject-${i + 1}`;
    const type = providers?.find((p) => p.id === s.provider)?.type;
    if (!s.name.trim()) out[key] = 'the name is required';
    else if (s.name.length > 512) out[key] = 'the name is at most 512 characters';
    else if (s.kind !== 'User' && !s.provider.trim()) out[key] = 'choose the identity provider';
    else if (s.kind === 'Email' && (type === 'entra' || type === 'github')) {
      out[key] = 'Microsoft Entra ID and GitHub emails are not verified for meshi: bind a Group or a Subject';
    } else if (s.kind === 'Group' && type === 'google') out[key] = 'Google sends no groups: bind an Email or a Subject';
  });
  if (f.expires) {
    const at = Date.parse(`${f.expires}T00:00:00Z`);
    if (Number.isNaN(at)) out.expires = 'is not a date';
    else if (at <= Date.now()) out.expires = 'is in the past: the binding would give nothing';
  }
  return out;
}

function specOf(f: BindingForm): RoleBindingSpec {
  const all = f.allNamespaces || f.role === 'user-admin';
  return {
    role: f.role,
    namespaces: all ? [ALL_NAMESPACES] : [...new Set(splitNames(f.namespaces))],
    subjects: f.subjects.map((s) =>
      s.kind === 'User' ? { kind: s.kind, name: s.name.trim() } : { kind: s.kind, provider: s.provider.trim(), name: s.name.trim() },
    ),
    description: f.description.trim(),
    expiresAt: f.expires ? `${f.expires}T00:00:00Z` : null,
  };
}

export interface BindingDialogProps {
  /** The binding to change; null makes a new one. */
  binding: RoleBinding | null;
  /** A new binding's first values (Grant a role…). Nothing is saved until Create binding. */
  initial?: Partial<RoleBindingCreate>;
  /** Who a grant is for, shown above the form: a provider user's display name, provider and subject. */
  context?: ReactNode;
  onClose: () => void;
}

/** Creates or changes a role binding. */
export function BindingDialog({ binding, initial, context, onClose }: BindingDialogProps) {
  const id = useId();
  const { can, namespacesWith, session } = useAuth();
  const toast = useToast();
  const providers = useIdentityProviders();
  const users = useUsers();
  const create = useCreateBinding();
  const update = useUpdateBinding();
  const mutation = binding ? update : create;
  const creating = binding === null;
  // With one namespace in use, a binding is for all namespaces (["*"]),
  // which then covers namespaces added later too. The dialog still
  // offers the namespaces for a binding that names some, and for a role
  // the caller holds only in some namespaces, as meshi refuses to give
  // it in all; a new one then starts with those namespaces.
  const multi = useMultiNamespace();
  const holdsEverywhere = (role: Role) => ROLE_PERMISSIONS[role].every((perm) => can(perm, ALL_NAMESPACES));
  const heldIn = (role: Role) => {
    const grants = ROLE_PERMISSIONS[role].map((perm) => namespacesWith(perm));
    const names = grants.find((g) => !g.all)?.names ?? [];
    return names.filter((ns) => grants.every((g) => g.all || g.names.includes(ns)));
  };
  /** In one namespace, a new binding for a role held only in some namespaces names those. */
  const narrowed = (f: BindingForm): BindingForm => {
    if (multi || !creating || !f.allNamespaces || f.namespaces || holdsEverywhere(f.role)) return f;
    const names = heldIn(f.role);
    return names.length > 0 ? { ...f, allNamespaces: false, namespaces: names.join(', ') } : f;
  };
  const [start] = useState(() => formOf(binding, initial));
  const named = !start.allNamespaces;
  const [form, setForm] = useState<BindingForm>(() => narrowed(start));
  const [tried, setTried] = useState(false);
  const showNamespaces = multi || named || !holdsEverywhere(form.role);
  // Hidden, the choice is all namespaces whatever the form held.
  const shownForm = showNamespaces ? form : { ...form, allNamespaces: true };

  const problems = check(shownForm, creating, providers.data?.items);
  const shown = tried ? problems : {};
  const busy = mutation.isPending;

  const set = (patch: Partial<BindingForm>) =>
    setForm((f) => {
      const next = { ...f, ...patch };
      if (creating && !next.nameTyped) next.name = suggestBindingName(next.subjects[0], next.role);
      return next;
    });
  const setSubject = (i: number, patch: Partial<SubjectRow>) =>
    set({ subjects: form.subjects.map((s, j) => (j === i ? { ...s, ...patch } : s)) });

  // What meshi will refuse: a permission the caller lacks, a binding naming the caller.
  const spec = specOf(shownForm);
  const missing = ROLE_PERMISSIONS[form.role]
    .flatMap((perm) => spec.namespaces.map((ns) => ({ perm, ns })))
    .find(({ perm, ns }) => !can(perm, ns));
  const me = session?.principal.user;
  const namesMe = me !== undefined && spec.subjects.some((s) => s.kind === 'User' && s.name === me);

  const submit = () => {
    setTried(true);
    if (Object.keys(problems).length > 0 || busy) return;
    const done = (b: RoleBinding) => {
      toast.success(creating ? 'Binding created' : 'Binding saved', `${b.name}: ${grantText(b, multi)}`);
      onClose();
    };
    if (binding) update.mutate({ name: binding.name, body: { ...spec, resourceVersion: binding.resourceVersion } }, { onSuccess: done });
    else create.mutate({ name: form.name, ...spec }, { onSuccess: done });
  };

  const providerList = providers.data?.items ?? [];
  const userAdmin = form.role === 'user-admin';
  // Why one namespace shows the choice: the namespaces where the caller holds the role.
  const heldOnly = !multi && !named && !holdsEverywhere(form.role) ? heldIn(form.role) : [];

  return (
    <Dialog
      open
      onClose={onClose}
      busy={busy}
      size="lg"
      title={binding ? `Edit binding ${binding.name}` : initial ? 'Grant a role' : 'New role binding'}
      description={
        showNamespaces
          ? 'A binding gives one role in some namespaces, or all, to the subjects it names. Nothing changes until you save it.'
          : 'A binding gives one role to the subjects it names, in every namespace, also those added later. Nothing changes until you save it.'
      }
      onSubmit={submit}
      footer={
        <>
          <Button onClick={onClose} disabled={busy}>
            Cancel
          </Button>
          <Button type="submit" variant="primary" loading={busy}>
            {creating ? 'Create binding' : 'Save binding'}
          </Button>
        </>
      }
    >
      <div className="grid gap-4">
        {context && <div className="rounded-md border border-border bg-surface-2/60 px-3 py-2 text-sm">{context}</div>}

        {creating && (
          <Field id={`${id}-name`} label="Name" required error={shown.name} help="The MeshiRoleBinding's name; it cannot change.">
            <Input
              {...fieldAria(`${id}-name`, shown.name, true)}
              mono
              autoComplete="off"
              spellCheck={false}
              placeholder="team-a-operators"
              value={form.name}
              onChange={(e) => set({ name: e.target.value, nameTyped: true })}
            />
          </Field>
        )}

        <Field id={`${id}-role`} label="Role" required help={ROLE_HELP[form.role]}>
          <Select
            {...fieldAria(`${id}-role`, null, true)}
            className="w-56"
            value={form.role}
            onChange={(e) => set(narrowed({ ...form, role: e.target.value as Role }))}
          >
            {ROLES.map((r) => (
              <option key={r} value={r}>
                {r}
              </option>
            ))}
          </Select>
        </Field>

        {showNamespaces && (
          <fieldset className="grid gap-2" aria-describedby={shown.namespaces ? `${id}-ns-error` : undefined}>
            <legend className="mb-1 text-xs font-medium">Namespaces</legend>
            <div className="flex flex-wrap gap-4 text-sm">
              <label className="inline-flex items-center gap-2">
                <input
                  type="radio"
                  name={`${id}-ns-mode`}
                  checked={form.allNamespaces || userAdmin}
                  disabled={userAdmin}
                  onChange={() => set({ allNamespaces: true })}
                  className="accent-[var(--c-accent)]"
                />
                All namespaces
              </label>
              <label className="inline-flex items-center gap-2">
                <input
                  type="radio"
                  name={`${id}-ns-mode`}
                  checked={!form.allNamespaces && !userAdmin}
                  disabled={userAdmin}
                  onChange={() => set({ allNamespaces: false })}
                  className="accent-[var(--c-accent)]"
                />
                These namespaces
              </label>
            </div>
            {heldOnly.length > 0 && (
              <p className="text-xs text-muted">
                You hold {form.role} only in {heldOnly.join(', ')}, so a binding can give it only there.
              </p>
            )}
            {userAdmin ? (
              <p className="text-xs text-muted">user-admin applies to all namespaces.</p>
            ) : (
              !form.allNamespaces && (
                <Input
                  mono
                  aria-label="Namespace names"
                  aria-invalid={shown.namespaces ? true : undefined}
                  autoComplete="off"
                  spellCheck={false}
                  placeholder="team-a, team-b"
                  value={form.namespaces}
                  onChange={(e) => set({ namespaces: e.target.value })}
                />
              )
            )}
            {shown.namespaces && (
              <p id={`${id}-ns-error`} role="alert" className="text-xs text-rose-600 dark:text-rose-400">
                {shown.namespaces}
              </p>
            )}
          </fieldset>
        )}

        <fieldset className="grid gap-2">
          <legend className="mb-1 text-xs font-medium">Subjects</legend>
          {form.subjects.map((s, i) => {
            const n = i + 1;
            const error = shown[`subject-${n}`];
            return (
              <div key={s.key} className="grid gap-1">
                <div className="flex flex-wrap items-center gap-2">
                  <Select
                    size="sm"
                    aria-label={`Subject ${n} kind`}
                    value={s.kind}
                    onChange={(e) => setSubject(i, { kind: e.target.value as SubjectKind })}
                  >
                    {SUBJECT_KINDS.map((k) => (
                      <option key={k} value={k}>
                        {k}
                      </option>
                    ))}
                  </Select>
                  {s.kind !== 'User' &&
                    (providerList.length > 0 ? (
                      <Select
                        size="sm"
                        aria-label={`Subject ${n} identity provider`}
                        value={s.provider}
                        onChange={(e) => setSubject(i, { provider: e.target.value })}
                      >
                        <option value="">Identity provider…</option>
                        {providerList.map((p) => (
                          <option key={p.id} value={p.id}>
                            {p.displayName} ({p.id})
                          </option>
                        ))}
                        {s.provider && !providerList.some((p) => p.id === s.provider) && <option value={s.provider}>{s.provider}</option>}
                      </Select>
                    ) : (
                      <Input
                        size="sm"
                        mono
                        className="w-36"
                        aria-label={`Subject ${n} identity provider`}
                        placeholder="provider ID"
                        value={s.provider}
                        onChange={(e) => setSubject(i, { provider: e.target.value })}
                      />
                    ))}
                  <Input
                    size="sm"
                    mono
                    className="min-w-48 flex-1"
                    aria-label={`Subject ${n} name`}
                    aria-invalid={error ? true : undefined}
                    aria-describedby={`${id}-subject-${n}-help`}
                    list={s.kind === 'User' ? `${id}-users` : undefined}
                    autoComplete="off"
                    spellCheck={false}
                    placeholder={PLACEHOLDER[s.kind]}
                    value={s.name}
                    onChange={(e) => setSubject(i, { name: e.target.value })}
                  />
                  <Button
                    size="icon-sm"
                    variant="ghost"
                    aria-label={`Remove subject ${n}`}
                    disabled={form.subjects.length === 1}
                    onClick={() => set({ subjects: form.subjects.filter((_, j) => j !== i) })}
                    icon={<X className="size-3.5" />}
                  />
                </div>
                <p id={`${id}-subject-${n}-help`} className={cn('text-xs', error ? 'text-rose-600 dark:text-rose-400' : 'text-muted')} role={error ? 'alert' : undefined}>
                  {error ?? SUBJECT_HELP[s.kind]}
                </p>
              </div>
            );
          })}
          <datalist id={`${id}-users`}>
            {(users.data?.items ?? []).map((u) => (
              <option key={u.name} value={u.name}>
                {u.displayName}
              </option>
            ))}
          </datalist>
          <div>
            <Button size="sm" variant="ghost" icon={<Plus className="size-3.5" />} onClick={() => set({ subjects: [...form.subjects, row()] })}>
              Add subject
            </Button>
          </div>
        </fieldset>

        <div className="grid gap-4 sm:grid-cols-[1fr_12rem]">
          <Field id={`${id}-desc`} label="Description" help="For the people who review access.">
            <Textarea {...fieldAria(`${id}-desc`, null, true)} rows={2} maxLength={1024} value={form.description} onChange={(e) => set({ description: e.target.value })} />
          </Field>
          <Field id={`${id}-expires`} label="Expires on" error={shown.expires} help="From 00:00 UTC of this day it gives nothing. Empty: never.">
            <Input {...fieldAria(`${id}-expires`, shown.expires, true)} type="date" value={form.expires} onChange={(e) => set({ expires: e.target.value })} />
          </Field>
        </div>

        {(missing || namesMe) && (
          <p className="flex items-start gap-2 rounded-md bg-amber-50 px-3 py-2 text-xs text-amber-900 dark:bg-amber-500/10 dark:text-amber-200" data-testid="binding-warning">
            <TriangleAlert className="mt-0.5 size-3.5 shrink-0" aria-hidden />
            <span>
              {namesMe
                ? 'This binding names you: meshi refuses it. Another user-admin must make it.'
                : `You do not hold ${missing?.perm}${inNamespaces([missing?.ns ?? ALL_NAMESPACES], showNamespaces)}: meshi refuses to give it.`}
            </span>
          </p>
        )}
        <RefusalAlert error={mutation.error} />
      </div>
    </Dialog>
  );
}

const PLACEHOLDER: Record<SubjectKind, string> = {
  User: 'alice',
  Group: 'platform-admins',
  Email: 'alice@example.com',
  Subject: "the provider's ID of the person",
};
