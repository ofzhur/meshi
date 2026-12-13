// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { Eye, EyeOff } from 'lucide-react';
import { useId, useState, type ReactNode } from 'react';
import type { ProviderField } from '../../api/types';
import { fieldAria } from '../../components/ui/field';
import { Checkbox, Field, Input, Select, Textarea } from '../../components/ui/form';
import { cn } from '../../lib/util';
import type { InspectionForm } from './accountForm';

/** A password input with a show/hide toggle. */
/** ump writes help texts in lower case for its CLI; the form shows them as sentences. */
function sentence(text: string): string | undefined {
  return text ? text.charAt(0).toUpperCase() + text.slice(1) : undefined;
}

export function SecretInput({
  id,
  value,
  onChange,
  error,
  help,
  placeholder,
}: {
  id: string;
  value: string;
  onChange: (v: string) => void;
  error?: string | undefined;
  help?: ReactNode;
  placeholder?: string;
}) {
  const [show, setShow] = useState(false);
  return (
    <div className="relative">
      <Input
        {...fieldAria(id, error, help)}
        type={show ? 'text' : 'password'}
        autoComplete="new-password"
        spellCheck={false}
        mono
        className="pr-9"
        placeholder={placeholder}
        value={value}
        onChange={(e) => onChange(e.target.value)}
      />
      <button
        type="button"
        onClick={() => setShow((s) => !s)}
        aria-label={show ? 'Hide value' : 'Show value'}
        className="absolute top-1/2 right-1.5 flex size-6 -translate-y-1/2 cursor-pointer items-center justify-center rounded text-muted hover:text-fg"
      >
        {show ? <EyeOff className="size-3.5" /> : <Eye className="size-3.5" />}
      </button>
    </div>
  );
}

/** The provider type's settings, rendered from its field list. */
export function CredentialFields({
  fields,
  values,
  onChange,
  errors,
  idPrefix,
  rotate = false,
}: {
  fields: ProviderField[];
  values: Record<string, string>;
  onChange: (values: Record<string, string>) => void;
  errors: Record<string, string>;
  idPrefix: string;
  /** For rotation: nothing is prefilled, required stays required. */
  rotate?: boolean;
}) {
  return (
    <div className="grid gap-3">
      {fields.map((f) => {
        const id = `${idPrefix}-cred-${f.key}`;
        const error = errors[`credentials.${f.key}`];
        const value = values[f.key] ?? '';
        const set = (v: string) => onChange({ ...values, [f.key]: v });
        return (
          <Field key={f.key} id={id} label={f.label || f.key} required={f.required} error={error} help={sentence(f.help)}>
            {f.choices.length > 0 ? (
              <Select {...fieldAria(id, error, f.help)} value={value} onChange={(e) => set(e.target.value)}>
                {!f.required && <option value="">—</option>}
                {f.choices.map((c) => (
                  <option key={c} value={c}>
                    {c}
                  </option>
                ))}
              </Select>
            ) : f.secret ? (
              <SecretInput id={id} value={value} onChange={set} error={error} help={f.help} placeholder={rotate ? 'new value' : undefined} />
            ) : (
              <Input
                {...fieldAria(id, error, f.help)}
                mono
                autoComplete="off"
                spellCheck={false}
                placeholder={f.default || undefined}
                value={value}
                onChange={(e) => set(e.target.value)}
              />
            )}
          </Field>
        );
      })}
    </div>
  );
}

/** A choice of options as radio buttons in a row. */
export function RadioRow<T extends string>({
  name,
  label,
  value,
  onChange,
  options,
}: {
  name: string;
  label: string;
  value: T;
  onChange: (v: T) => void;
  options: { value: T; label: string }[];
}) {
  return (
    <fieldset className="flex flex-wrap gap-x-4 gap-y-1">
      <legend className="sr-only">{label}</legend>
      {options.map((o) => (
        <label key={o.value} className="flex cursor-pointer items-center gap-1.5 text-sm">
          <input
            type="radio"
            name={name}
            value={o.value}
            checked={value === o.value}
            onChange={() => onChange(o.value)}
            className="accent-[var(--c-accent)]"
          />
          {o.label}
        </label>
      ))}
    </fieldset>
  );
}

/** SSH inspection settings: a key (pasted, an existing Secret, or kept), user, port, auto. */
export function InspectionFields({
  value,
  onChange,
  errors,
  canKeep = false,
  showToggle = true,
}: {
  value: InspectionForm;
  onChange: (v: InspectionForm) => void;
  errors: Record<string, string>;
  /** The account has a key already (edit). */
  canKeep?: boolean;
  showToggle?: boolean;
}) {
  const id = useId();
  const set = (patch: Partial<InspectionForm>) => onChange({ ...value, ...patch });
  const keyOptions: { value: InspectionForm['keyMode']; label: string }[] = [
    ...(canKeep ? [{ value: 'keep' as const, label: 'Keep the current key' }] : []),
    { value: 'paste', label: 'Paste a private key' },
    { value: 'existing', label: 'Use an existing Secret' },
  ];
  return (
    <div className="space-y-3">
      {showToggle && (
        <label className="flex cursor-pointer items-start gap-2 text-sm">
          <Checkbox checked={value.enabled} onChange={(e) => set({ enabled: e.target.checked })} className="mt-0.5" />
          <span>
            <span className="font-medium">Inspect hardware over SSH</span>
            <span className="block text-xs text-muted">
              meshi logs in with this key and runs read-only commands to learn the exact CPU, memory, disks and NICs.
            </span>
          </span>
        </label>
      )}
      {value.enabled && (
        <div className={cn('grid gap-3', showToggle && 'border-l-2 border-border pl-4')}>
          {errors.inspection && (
            <p role="alert" className="text-xs text-rose-600 dark:text-rose-400">
              {errors.inspection}
            </p>
          )}
          <RadioRow
            name={`${id}-keymode`}
            label="SSH key"
            value={value.keyMode}
            onChange={(keyMode) => set({ keyMode })}
            options={keyOptions}
          />
          {value.keyMode === 'paste' && (
            <Field
              id={`${id}-key`}
              label="SSH private key"
              error={errors['inspection.sshPrivateKey']}
              help="Without a passphrase. Stored in a Secret owned by the account."
            >
              <Textarea
                {...fieldAria(`${id}-key`, errors['inspection.sshPrivateKey'], true)}
                mono
                rows={4}
                spellCheck={false}
                placeholder="-----BEGIN OPENSSH PRIVATE KEY-----"
                value={value.sshPrivateKey}
                onChange={(e) => set({ sshPrivateKey: e.target.value })}
              />
            </Field>
          )}
          {value.keyMode === 'existing' && (
            <Field
              id={`${id}-secret`}
              label="Secret with the key"
              error={errors['inspection.existingSecret']}
              help="A Secret in the account's namespace holding the key under ssh-privatekey."
            >
              <Input
                {...fieldAria(`${id}-secret`, errors['inspection.existingSecret'], true)}
                mono
                value={value.existingSecret}
                onChange={(e) => set({ existingSecret: e.target.value })}
              />
            </Field>
          )}
          <div className="grid grid-cols-[1fr_6rem] gap-3">
            <Field id={`${id}-user`} label="User" error={errors['inspection.user']}>
              <Input
                {...fieldAria(`${id}-user`, errors['inspection.user'])}
                mono
                value={value.user}
                onChange={(e) => set({ user: e.target.value })}
              />
            </Field>
            <Field id={`${id}-port`} label="Port" error={errors['inspection.port']}>
              <Input
                {...fieldAria(`${id}-port`, errors['inspection.port'])}
                mono
                inputMode="numeric"
                value={value.port}
                onChange={(e) => set({ port: e.target.value })}
              />
            </Field>
          </div>
          <label className="flex cursor-pointer items-start gap-2 text-sm">
            <Checkbox checked={value.auto} onChange={(e) => set({ auto: e.target.checked })} className="mt-0.5" />
            <span>
              Inspect automatically
              <span className="block text-xs text-muted">Hosts that are on and have an IPv4 address are inspected once by themselves.</span>
            </span>
          </label>
        </div>
      )}
    </div>
  );
}
