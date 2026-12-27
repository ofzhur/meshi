// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// TOTP enrolment: the QR code and the secret, the code that confirms
// them, then the recovery codes. Used by the sign-in steps and by the
// account menu's two-factor authentication.

import { Check, Copy, Download, ShieldCheck } from 'lucide-react';
import { useEffect, useId, useRef, useState, type RefObject } from 'react';
import { errorMessage } from '../api/client';
import type { TotpEnrollment } from '../api/types';
import { CopyButton } from '../components/CopyButton';
import { Button } from '../components/ui/Button';
import { fieldAria } from '../components/ui/field';
import { Checkbox, Field, Input } from '../components/ui/form';
import { copyText } from '../lib/util';
import { cleanCode, downloadText, groupSecret, isTotpCode, recoveryCodesFile } from './codes';
import { TotpQr } from './TotpQr';

/** The secret in groups of four, with a copy button. */
export function SecretGroups({ secret }: { secret: string }) {
  return (
    <span className="inline-flex max-w-full items-center gap-1.5">
      <code data-testid="totp-secret" className="font-mono text-sm tracking-wide break-all text-fg select-all">
        {groupSecret(secret)}
      </code>
      <CopyButton value={secret.replace(/\s+/g, '')} what="the secret" />
    </span>
  );
}

/**
 * Puts the focus on a step that takes the place of the one before it, whose
 * button or field is gone: a screen reader then reads its name, and Tab goes
 * through it from the top.
 */
function useFocusOnStep<T extends HTMLElement>(): RefObject<T | null> {
  const ref = useRef<T>(null);
  useEffect(() => ref.current?.focus({ preventScroll: true }), []);
  return ref;
}

export interface TotpSetupProps {
  enrollment: TotpEnrollment;
  /** Confirms the code: resolves to null when it was right, else to the sentence to show. */
  onConfirm: (code: string) => Promise<string | null>;
  onCancel?: () => void;
  /** The form's accessible name. */
  label?: string;
  /** How long the set-up holds, to say so. */
  minutes?: number;
}

/** The QR code, the secret, and the field for the first code. */
export function TotpSetup({ enrollment, onConfirm, onCancel, label = 'Set up two-factor authentication', minutes }: TotpSetupProps) {
  const id = useId();
  const [code, setCode] = useState('');
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const codeId = `${id}-code`;
  const form = useFocusOnStep<HTMLFormElement>();
  // On a phone it can be longer than what is left below the field: what helps
  // stands at its end.
  useEffect(() => {
    if (error) form.current?.querySelector('[role=alert]')?.scrollIntoView?.({ block: 'nearest' });
  }, [error, form]);

  const submit = async () => {
    const c = cleanCode(code);
    if (!isTotpCode(c)) {
      setError('Enter the 6 digits your app shows.');
      return;
    }
    setBusy(true);
    setError(null);
    const problem = await onConfirm(c).catch((err: unknown) => errorMessage(err));
    // On success the step changes and this form goes away.
    if (problem !== null) {
      setError(problem);
      setCode('');
      setBusy(false);
    }
  };

  return (
    <form
      ref={form}
      tabIndex={-1}
      noValidate
      aria-label={label}
      onSubmit={(e) => {
        e.preventDefault();
        void submit();
      }}
      className="space-y-4 outline-none"
    >
      <ol className="list-decimal space-y-1 pl-5 text-sm text-muted">
        <li>
          Scan the QR code with an authenticator app on your phone, Google Authenticator or any other, or type the secret
          into it.
        </li>
        <li>Enter the 6-digit code the app shows{minutes ? `, within ${minutes} minutes` : ''}.</li>
      </ol>
      <div className="flex justify-center">
        <TotpQr uri={enrollment.otpauthURI} />
      </div>
      <div className="flex flex-col items-center gap-1 text-center">
        <span className="text-xs text-muted">Secret</span>
        <SecretGroups secret={enrollment.secret} />
      </div>
      <p className="text-xs text-muted">
        Google Authenticator can keep its codes in your Google Account: handy when the phone is lost, but whoever has that
        account has the codes. <span className="font-medium text-fg">Use Authenticator without an account</span> keeps them
        on the phone.
      </p>
      <Field id={codeId} label="Code" error={error}>
        <Input
          {...fieldAria(codeId, error)}
          autoComplete="one-time-code"
          inputMode="numeric"
          spellCheck={false}
          mono
          value={code}
          onChange={(e) => setCode(e.target.value)}
        />
      </Field>
      <div className="flex justify-end gap-2">
        {onCancel && (
          <Button onClick={onCancel} disabled={busy}>
            Cancel
          </Button>
        )}
        <Button type="submit" variant="primary" loading={busy} icon={<ShieldCheck className="size-4" />}>
          Confirm
        </Button>
      </div>
    </form>
  );
}

export interface RecoveryCodesViewProps {
  codes: readonly string[];
  /** The user name, for the file. */
  account?: string | null;
  onContinue: () => void;
}

/**
 * The new recovery codes, shown this once: copy, download, and a
 * checkbox before Continue.
 */
export function RecoveryCodesView({ codes, account = null, onContinue }: RecoveryCodesViewProps) {
  const id = useId();
  const [saved, setSaved] = useState(false);
  const [copied, setCopied] = useState(false);
  const [copyError, setCopyError] = useState<string | null>(null);
  const step = useFocusOnStep<HTMLDivElement>();
  useEffect(() => {
    if (!copied) return;
    const t = setTimeout(() => setCopied(false), 1500);
    return () => clearTimeout(t);
  }, [copied]);

  return (
    <div ref={step} tabIndex={-1} role="group" aria-label="Save your recovery codes" className="space-y-4 outline-none">
      <p className="text-sm text-muted">
        Each code signs you in once, in place of a code from your app, when you do not have your phone. With your password,
        one of them is worth as much as the phone: it can set up a new app. Keep them apart from the password, on paper for
        example, where you find them without the phone and without this computer. meshi shows them only now.
      </p>
      <ol
        aria-label="Recovery codes"
        data-testid="recovery-codes"
        className="grid grid-cols-[repeat(auto-fill,minmax(19ch,1fr))] gap-x-3 gap-y-1 rounded-md border border-border bg-surface-2 px-3 py-3 font-mono text-xs"
      >
        {codes.map((c) => (
          <li key={c} className="whitespace-nowrap select-all">
            {c}
          </li>
        ))}
      </ol>
      <div className="flex flex-wrap gap-2">
        <Button
          size="sm"
          icon={copied ? <Check className="size-3.5 text-emerald-500" aria-hidden /> : <Copy className="size-3.5" aria-hidden />}
          onClick={() => {
            setCopyError(null);
            copyText(codes.join('\n')).then(
              () => setCopied(true),
              (err: unknown) => setCopyError(`Could not copy: ${errorMessage(err)}`),
            );
          }}
        >
          {copied ? 'Copied' : 'Copy'}
        </Button>
        <Button
          size="sm"
          icon={<Download className="size-3.5" aria-hidden />}
          onClick={() => downloadText('meshi-recovery-codes.txt', recoveryCodesFile(codes, account, window.location.host))}
        >
          Download
        </Button>
      </div>
      {copyError && (
        <p role="alert" className="text-xs text-rose-600 dark:text-rose-400">
          {copyError}
        </p>
      )}
      <label htmlFor={`${id}-saved`} className="flex cursor-pointer items-center gap-2 text-sm text-fg">
        <Checkbox id={`${id}-saved`} checked={saved} onChange={(e) => setSaved(e.target.checked)} />
        I have saved these codes
      </label>
      <div className="flex justify-end">
        <Button variant="primary" disabled={!saved} onClick={onContinue}>
          Continue
        </Button>
      </div>
    </div>
  );
}
