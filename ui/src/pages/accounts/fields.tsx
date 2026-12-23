// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { Eye, EyeOff, TriangleAlert } from 'lucide-react';
import { useId, useState, type ReactNode } from 'react';
import type { ProviderField } from '../../api/types';
import { Badge } from '../../components/ui/Badge';
import { fieldAria } from '../../components/ui/field';
import { Checkbox, Field, Input, Select, Textarea } from '../../components/ui/form';
import { keyNeedsWriteToken } from '../../lib/ispKey';
import { providerLabel } from '../../lib/providers';
import { newHostKeyLabel, rescueKeyUnreported } from '../../lib/rescue';
import { cn } from '../../lib/util';
import { hasKey, hasPassword, mayTrustNewHostKey, type InspectionForm } from './accountForm';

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
  focusFirst = false,
}: {
  id: string;
  value: string;
  onChange: (v: string) => void;
  error?: string | undefined;
  help?: ReactNode;
  placeholder?: string;
  /** The dialog it is in opens with the focus here. */
  focusFirst?: boolean;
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
        data-autofocus={focusFirst || undefined}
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
  /** disabled: nobody can choose it now; the caller says why beside the row. */
  options: { value: T; label: string; disabled?: boolean }[];
}) {
  return (
    <fieldset className="flex flex-wrap gap-x-4 gap-y-1">
      <legend className="sr-only">{label}</legend>
      {options.map((o) => (
        <label key={o.value} className={cn('flex items-center gap-1.5 text-sm', o.disabled ? 'cursor-not-allowed opacity-60' : 'cursor-pointer')}>
          <input
            type="radio"
            name={name}
            value={o.value}
            checked={value === o.value}
            disabled={o.disabled}
            onChange={() => onChange(o.value)}
            className="accent-[var(--c-accent)]"
          />
          {o.label}
        </label>
      ))}
    </fieldset>
  );
}

/**
 * SSH inspection settings: a key (one meshi makes for new settings,
 * pasted, an existing Secret, kept, or none), whether meshi keeps it at the
 * ISP, a password (write-only: set, kept, replaced or removed), the
 * opt-in to send it to a new host key, which also trusts the first host
 * key of a Hetzner Cloud rescue system, user, port, auto. provider is the
 * account's type. With focusNewHostKey the dialog opens at that opt-in.
 */
export function InspectionFields({
  provider,
  value,
  onChange,
  errors,
  showToggle = true,
  focusNewHostKey = false,
  acquires = false,
}: {
  provider: string;
  value: InspectionForm;
  onChange: (v: InspectionForm) => void;
  errors: Record<string, string>;
  showToggle?: boolean;
  focusNewHostKey?: boolean;
  /** The account's acquisition is on already: it may be from before meshi left the servers that were there to people. */
  acquires?: boolean;
}) {
  const id = useId();
  const set = (patch: Partial<InspectionForm>) => onChange({ ...value, ...patch });
  const keyOptions: { value: InspectionForm['keyMode']; label: string }[] = [
    // A key of meshi's own for settings that are new; for saved ones it
    // is the account's "New key…".
    ...(value.saved ? [] : [{ value: 'generate' as const, label: 'meshi makes a key' }]),
    ...(value.keySaved ? [{ value: 'keep' as const, label: 'Keep the current key' }] : []),
    { value: 'paste', label: 'Paste a private key' },
    { value: 'existing', label: 'Use an existing Secret' },
    { value: 'none', label: 'No key (password only)' },
  ];
  const passwordError = errors['inspection.password'];
  return (
    <div className="space-y-3">
      {showToggle && (
        <label className="flex cursor-pointer items-start gap-2 text-sm">
          <Checkbox checked={value.enabled} onChange={(e) => set({ enabled: e.target.checked })} className="mt-0.5" />
          <span>
            <span className="font-medium">Inspect hardware over SSH</span>
            <span className="block text-xs text-muted">
              meshi logs in with a key, a password or both and runs read-only commands to learn the exact CPU, memory, disks and
              NICs, and what is on the disks.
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
          {value.keyMode === 'generate' && (
            <p className="text-xs text-muted" data-testid="generate-key-help">
              meshi makes a key for the account and shows its public half on the account's card. Put it in the authorized_keys of
              the servers you have. With Inspect automatically off, meshi inspects a host only when someone asks.
            </p>
          )}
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
          {hasKey(value) && (
            <div className="flex items-start gap-2 text-sm">
              <Checkbox
                id={`${id}-registerkey`}
                checked={value.registerKey}
                onChange={(e) => set({ registerKey: e.target.checked })}
                className="mt-0.5"
                aria-describedby={`${id}-registerkey-help`}
              />
              <div>
                <label htmlFor={`${id}-registerkey`} className="cursor-pointer">
                  Register the key at {providerLabel(provider)}
                </label>
                <p id={`${id}-registerkey-help`} className="text-xs text-muted">
                  You can then choose it when you order a server. meshi puts it back when it is missing there.
                  {keyNeedsWriteToken(provider) && ' Needs a Read & Write token.'}
                </p>
              </div>
            </div>
          )}

          <div className="grid gap-2" data-testid="ssh-password">
            {value.passwordSaved && (
              <p className="flex items-center gap-2 text-xs font-medium">
                SSH password
                <Badge tone="success" data-testid="password-set">
                  set
                </Badge>
              </p>
            )}
            {value.passwordSaved && (
              <RadioRow
                name={`${id}-passwordmode`}
                label="SSH password"
                value={value.passwordMode}
                onChange={(passwordMode) => set({ passwordMode, password: '' })}
                options={[
                  { value: 'keep', label: 'Keep the password' },
                  { value: 'set', label: 'Replace it' },
                  { value: 'remove', label: 'Remove it' },
                ]}
              />
            )}
            {value.passwordMode === 'set' && (
              <Field
                id={`${id}-password`}
                label={value.passwordSaved ? 'New SSH password' : 'SSH password'}
                error={passwordError}
                help={
                  value.passwordSaved
                    ? 'Replaces the password in the Secret meshi keeps for the account.'
                    : 'Optional. Write-only: kept in a Secret owned by the account, never shown again. With a key as well, meshi tries the key first.'
                }
              >
                <SecretInput
                  id={`${id}-password`}
                  value={value.password}
                  onChange={(password) => set({ password })}
                  error={passwordError}
                  help
                />
              </Field>
            )}
            {value.passwordMode === 'remove' && (
              <p className="text-xs text-muted">
                meshi logs in without a password from then on; a password Secret meshi made for the account is deleted.
              </p>
            )}
            {mayTrustNewHostKey(value, provider) && (
              <div className="flex items-start gap-2 text-sm">
                <Checkbox
                  id={`${id}-newhostkey`}
                  checked={value.passwordToNewHostKey}
                  onChange={(e) => set({ passwordToNewHostKey: e.target.checked })}
                  // Whoever came with the mouse sees where the link led, too:
                  // browsers mark a focus that a script set for the keyboard only.
                  className={cn('mt-0.5', focusNewHostKey && 'focus:outline-2 focus:outline-offset-2 focus:outline-ring')}
                  aria-describedby={`${id}-newhostkey-warning`}
                  data-autofocus={focusNewHostKey || undefined}
                />
                <div>
                  <label htmlFor={`${id}-newhostkey`} className="cursor-pointer">
                    {newHostKeyLabel(hasPassword(value))}
                  </label>
                  <p
                    id={`${id}-newhostkey-warning`}
                    className="mt-1 flex items-start gap-1.5 rounded-md bg-amber-50 px-2 py-1.5 text-xs text-amber-900 dark:bg-amber-500/10 dark:text-amber-200"
                  >
                    <TriangleAlert className="mt-0.5 size-3.5 shrink-0" aria-hidden />
                    <span>
                      {hasPassword(value) && (
                        <>
                          Off, meshi sends the password only to a server whose SSH host key an inspection or acquisition has
                          recorded. On, it also trusts the first host key a new server presents: someone between meshi and the
                          server at that first connection gets the password.
                        </>
                      )}
                      {rescueKeyUnreported(provider) && (
                        <span className={cn(hasPassword(value) && 'mt-1 block')}>
                          Hetzner Cloud reports no host key for its rescue system. On, meshi trusts the first one it shows, so
                          that a host can be acquired through it: someone in between at that connection can pass for the
                          server. meshi logs in there with the key only and sends no password.
                        </span>
                      )}
                    </span>
                  </p>
                </div>
              </div>
            )}
          </div>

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
              <span className="block text-xs text-muted">
                Hosts that are on and have an IPv4 address are inspected once by themselves.{' '}
                {acquires
                  ? 'Not those that wait for somebody to look at them first.'
                  : 'Not the servers that were there when acquisition was turned on: somebody looks at them first.'}
              </span>
            </span>
          </label>
        </div>
      )}
    </div>
  );
}
