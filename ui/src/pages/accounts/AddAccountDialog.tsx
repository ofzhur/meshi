// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { ArrowLeft, ArrowRight, CircleAlert } from 'lucide-react';
import { useId, useState } from 'react';
import { ApiError, errorMessage } from '../../api/client';
import { useCreateAccount, useProviderTypes } from '../../api/queries';
import type { ProviderType } from '../../api/types';
import { useAuth } from '../../auth/auth-context';
import { KeyValueEditor } from '../../components/KeyValueEditor';
import { Mascot } from '../../components/Mascot';
import { ProviderMark } from '../../components/status';
import { Button } from '../../components/ui/Button';
import { Dialog } from '../../components/ui/Dialog';
import { fieldAria } from '../../components/ui/field';
import { Checkbox, Field, Input, Textarea } from '../../components/ui/form';
import { Skeleton } from '../../components/ui/misc';
import { useToast } from '../../components/ui/toast-context';
import { useMultiNamespace } from '../../lib/namespace';
import { providerLabel } from '../../lib/providers';
import { cn } from '../../lib/util';
import {
  addFormBody,
  asAllowed,
  asPreset,
  changedPreset,
  checkAddForm,
  defaultCredentials,
  labelsFromRows,
  MAX_ACCOUNT_NAME,
  newAddForm,
  passwordGoesOut,
  startNamespace,
  takesNew,
  withKey,
  writableNamespaces,
  type AddForm,
} from './accountForm';
import { CredentialFields, InspectionFields, RadioRow } from './fields';
import { RescueFields } from './RescueFields';

/** The API's field names this form shows errors on. */
const FORM_FIELDS = /^(name|namespace|description|credentials(\..+)?|existingSecret|syncInterval|hostLabels|inspection(\..+)?|acquisition(\..+)?)$/;

export function AddAccountDialog({ open, onClose, namespace }: { open: boolean; onClose: () => void; namespace: string }) {
  if (!open) return null;
  return <AddAccountWizard onClose={onClose} namespace={namespace} />;
}

function AddAccountWizard({ onClose, namespace }: { onClose: () => void; namespace: string }) {
  const id = useId();
  const { can, info, namespacesWith } = useAuth();
  // With one namespace in use, new accounts go to it (the default one, or
  // the one the principal may write in) without asking.
  const multi = useMultiNamespace();
  const grant = namespacesWith('accounts.write');
  const toast = useToast();
  const types = useProviderTypes();
  const create = useCreateAccount();
  const [step, setStep] = useState<'type' | 'details'>('type');
  const [form, setForm] = useState<AddForm>(() => newAddForm(undefined, startNamespace(namespace, grant, info), info.acquisitionDefault));
  const [errors, setErrors] = useState<Record<string, string>>({});
  const [general, setGeneral] = useState<string | null>(null);

  const type = types.data?.find((t) => t.name === form.type);
  const mayInstall = can('hosts.install', form.namespace.trim());
  const set = (patch: Partial<AddForm>) => setForm((f) => ({ ...f, ...patch }));

  const chooseType = (t: ProviderType) => set({ type: t.name, credentials: defaultCredentials(t) });

  const submit = () => {
    if (step === 'type') {
      if (type) setStep('details');
      return;
    }
    const problems = checkAddForm(form, type);
    const ns = form.namespace.trim();
    if (ns && !problems.namespace && !grant.all && !grant.names.includes(ns)) {
      problems.namespace = `you may add accounts only in ${grant.names.join(', ')}`;
    }
    setErrors(problems);
    // Without the namespace field, its problem is said above the form.
    setGeneral(!multi && problems.namespace ? `namespace ${ns}: ${problems.namespace}` : null);
    if (Object.keys(problems).length > 0) return;
    create.mutate(addFormBody(form, type, mayInstall), {
      onSuccess: (acct) => {
        toast.success('Account added', `${multi ? `${acct.namespace}/` : ''}${acct.name}: the first sync starts now.`);
        onClose();
      },
      onError: (err) => {
        if (err instanceof ApiError && err.status === 422) {
          const byField = err.fieldErrors;
          const onForm = (k: string) => FORM_FIELDS.test(k) && (multi || k !== 'namespace');
          const shown = Object.fromEntries(Object.entries(byField).filter(([k]) => onForm(k)));
          setErrors(shown);
          const rest = Object.entries(byField).filter(([k]) => !onForm(k));
          setGeneral(
            Object.keys(byField).length === 0
              ? err.message
              : rest.length > 0
                ? rest.map(([k, v]) => `${k}: ${v}`).join('; ')
                : 'Some settings were not accepted; see the fields below.',
          );
        } else if (err instanceof ApiError && err.status === 409) {
          setErrors({ name: errorMessage(err) });
          setGeneral(null);
        } else {
          setGeneral(errorMessage(err));
        }
      },
    });
  };

  const title = step === 'type' ? 'Add an ISP account' : `Add a ${type ? providerLabel(type.name) : ''} account`;
  const namespaces = writableNamespaces(grant, info);
  const acquisition = asAllowed(asPreset(form.acquisition, withKey(form.inspection)), mayInstall);

  return (
    <Dialog
      open
      onClose={onClose}
      busy={create.isPending}
      size="md"
      title={title}
      description={
        step === 'type'
          ? 'meshi lists the servers of the account, reads their hardware and keeps them in the inventory.'
          : type?.description
      }
      onSubmit={submit}
      footer={
        step === 'type' ? (
          <>
            <Button onClick={onClose}>Cancel</Button>
            <Button type="submit" variant="primary" disabled={!type} icon={<ArrowRight className="size-4" />}>
              Next
            </Button>
          </>
        ) : (
          <>
            {withKey(form.inspection) && takesNew(acquisition) && (
              <p className="w-full text-xs text-muted" data-testid="add-takes-new">
                meshi will restart new servers with this key into the rescue system by itself.{' '}
                <button type="button" className="cursor-pointer text-accent-text hover:underline" onClick={() => document.getElementById(`${id}-new-servers`)?.focus()}>
                  Show the setting
                </button>
              </p>
            )}
            <Button className="mr-auto" variant="ghost" onClick={() => setStep('type')} disabled={create.isPending} icon={<ArrowLeft className="size-4" />}>
              Back
            </Button>
            <Button onClick={onClose} disabled={create.isPending}>
              Cancel
            </Button>
            <Button type="submit" variant="primary" loading={create.isPending}>
              Add account
            </Button>
          </>
        )
      }
    >
      {step === 'type' ? (
        <TypeStep types={types.data} loading={types.isPending} error={types.error} selected={form.type} onSelect={chooseType} />
      ) : (
        <div className="grid gap-4">
          {general && (
            <p role="alert" className="flex items-start gap-2 rounded-md bg-rose-50 px-3 py-2 text-xs text-rose-800 dark:bg-rose-500/10 dark:text-rose-300">
              <CircleAlert className="mt-0.5 size-3.5 shrink-0" aria-hidden />
              {general}
            </p>
          )}
          <div className={cn('grid gap-3', multi && 'grid-cols-[1fr_11rem]')}>
            <Field id={`${id}-name`} label="Name" required error={errors.name} help={`Lower-case, at most ${MAX_ACCOUNT_NAME} characters; host names start with it.`}>
              <Input
                {...fieldAria(`${id}-name`, errors.name, true)}
                mono
                autoComplete="off"
                spellCheck={false}
                placeholder={type?.kind === 'cloud' ? 'cloud-main' : 'robot-main'}
                value={form.name}
                onChange={(e) => set({ name: e.target.value })}
              />
            </Field>
            {multi && (
              <Field id={`${id}-ns`} label="Namespace" required error={errors.namespace}>
                <Input
                  {...fieldAria(`${id}-ns`, errors.namespace)}
                  mono
                  list={`${id}-ns-list`}
                  autoComplete="off"
                  value={form.namespace}
                  onChange={(e) => set({ namespace: e.target.value })}
                />
                <datalist id={`${id}-ns-list`}>
                  {namespaces.map((n) => (
                    <option key={n} value={n} />
                  ))}
                </datalist>
              </Field>
            )}
          </div>
          <Field id={`${id}-desc`} label="Description" error={errors.description}>
            <Textarea {...fieldAria(`${id}-desc`, errors.description)} rows={2} value={form.description} onChange={(e) => set({ description: e.target.value })} />
          </Field>

          <section aria-labelledby={`${id}-cred-h`} className="grid gap-3 rounded-lg border border-border p-3">
            <h3 id={`${id}-cred-h`} className="text-sm font-semibold">
              Credentials
            </h3>
            <RadioRow
              name={`${id}-credmode`}
              label="Credentials"
              value={form.credMode}
              onChange={(credMode) => set({ credMode })}
              options={[
                { value: 'enter', label: 'Enter them' },
                { value: 'existing', label: 'Use an existing Secret' },
              ]}
            />
            {errors.credentials && (
              <p role="alert" className="text-xs text-rose-600 dark:text-rose-400">
                {errors.credentials}
              </p>
            )}
            {form.credMode === 'enter' ? (
              type && (
                <CredentialFields
                  fields={type.fields}
                  values={form.credentials}
                  onChange={(credentials) => set({ credentials })}
                  errors={errors}
                  idPrefix={id}
                />
              )
            ) : (
              <Field
                id={`${id}-existing`}
                label="Secret name"
                required
                error={errors.existingSecret}
                help={`A Secret in ${form.namespace || 'the namespace'} whose keys are the settings: ${type?.fields.map((f) => f.key).join(', ') ?? ''}.`}
              >
                <Input
                  {...fieldAria(`${id}-existing`, errors.existingSecret, true)}
                  mono
                  value={form.existingSecret}
                  onChange={(e) => set({ existingSecret: e.target.value })}
                />
              </Field>
            )}
            {form.credMode === 'enter' && (
              <p className="text-xs text-muted">
                meshi keeps them in the Secret <span className="font-mono">{(form.name || '<name>') + '-credentials'}</span>, owned
                by the account.
              </p>
            )}
          </section>

          <section aria-labelledby={`${id}-sync-h`} className="grid gap-3 rounded-lg border border-border p-3">
            <h3 id={`${id}-sync-h`} className="text-sm font-semibold">
              Sync
            </h3>
            <div className="grid grid-cols-[11rem_1fr] items-start gap-3">
              <Field id={`${id}-interval`} label="Sync interval" error={errors.syncInterval} help="e.g. 15m or 1h; at least 1m. Empty: the default.">
                <Input
                  {...fieldAria(`${id}-interval`, errors.syncInterval, true)}
                  mono
                  placeholder="15m"
                  value={form.syncInterval}
                  onChange={(e) => set({ syncInterval: e.target.value })}
                />
              </Field>
              <label className="mt-6 flex cursor-pointer items-start gap-2 text-sm">
                <Checkbox checked={form.paused} onChange={(e) => set({ paused: e.target.checked })} className="mt-0.5" />
                <span>
                  Start paused
                  <span className="block text-xs text-muted">No sync until you resume it.</span>
                </span>
              </label>
            </div>
            <div>
              <p className="mb-1 text-xs font-medium">Host labels</p>
              <p className="mb-2 text-xs text-muted">Put on every host of the account, for cluster host selectors.</p>
              <KeyValueEditor
                label="Host label"
                rows={form.hostLabels}
                onChange={(hostLabels) => set({ hostLabels })}
                errors={errors.hostLabels ? labelsFromRows(form.hostLabels).errors : undefined}
              />
              {errors.hostLabels && <p className="mt-1 text-xs text-rose-600 dark:text-rose-400">{errors.hostLabels}</p>}
            </div>
          </section>

          <section aria-label="SSH inspection" className="rounded-lg border border-border p-3">
            <InspectionFields
              provider={form.type}
              value={form.inspection}
              onChange={(inspection) => set({ inspection })}
              errors={errors}
            />
          </section>

          <section aria-label="Acquisition" className="rounded-lg border border-border p-3">
            <RescueFields
              provider={form.type}
              value={acquisition}
              onChange={(next) => set({ acquisition: changedPreset(acquisition, next) })}
              withKey={withKey(form.inspection)}
              hasSSH={form.inspection.enabled}
              passwordGoesOut={form.inspection.enabled && passwordGoesOut(form.inspection)}
              mayInstall={mayInstall}
              newServersId={`${id}-new-servers`}
              errors={errors}
            />
          </section>
        </div>
      )}
    </Dialog>
  );
}

function TypeStep({
  types,
  loading,
  error,
  selected,
  onSelect,
}: {
  types: ProviderType[] | undefined;
  loading: boolean;
  error: Error | null;
  selected: string;
  onSelect: (t: ProviderType) => void;
}) {
  if (loading) {
    return (
      <div className="grid gap-2">
        <Skeleton className="h-16" />
        <Skeleton className="h-16" />
      </div>
    );
  }
  if (error) return <p role="alert" className="text-sm text-rose-600">{errorMessage(error)}</p>;
  return (
    <div role="radiogroup" aria-label="Provider type" className="grid gap-2 sm:grid-cols-2">
      {(types ?? []).map((t) => {
        const checked = selected === t.name;
        return (
          <label
            key={t.name}
            className={cn(
              'flex cursor-pointer flex-col gap-2 rounded-lg border p-3 transition-colors',
              checked ? 'border-accent bg-accent-soft/60 ring-1 ring-accent' : 'border-border hover:bg-surface-2',
            )}
          >
            {/* Benihime at a rack for dedicated servers, on a cloud for cloud servers. */}
            <Mascot mood={t.kind === 'cloud' ? 'cloud' : 'inspecting'} className="mx-auto hidden sm:block" />
            <span className="flex items-start gap-3">
              <input
                type="radio"
                name="provider-type"
                value={t.name}
                checked={checked}
                onChange={() => onSelect(t)}
                className="mt-1 accent-[var(--c-accent)]"
                aria-describedby={`type-${t.name}-desc`}
              />
              <ProviderMark type={t.name} size="md" className="mt-0.5" />
              <span className="min-w-0">
                <span className="block text-sm font-medium">{providerLabel(t.name)}</span>
                <span id={`type-${t.name}-desc`} className="block text-xs text-muted">
                  {t.description} <span className="font-mono">({t.name}, {t.kind})</span>
                </span>
              </span>
            </span>
          </label>
        );
      })}
    </div>
  );
}
