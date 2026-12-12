// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { ShieldCheck } from 'lucide-react';
import { useId, useState } from 'react';
import { errorMessage } from '../api/client';
import type { MfaAnswer } from '../api/types';
import { Button } from '../components/ui/Button';
import { fieldAria } from '../components/ui/field';
import { Field, Input } from '../components/ui/form';
import { cleanCode, isTotpCode } from './codes';

export interface MfaStepProps {
  /** Sends the code: resolves to null when the sign-in moved on, else to the sentence to show here. */
  onSubmit: (answer: MfaAnswer) => Promise<string | null>;
  onCancel: () => void;
}

/** The second factor: a code from the authenticator app, or a recovery code. */
export function MfaStep({ onSubmit, onCancel }: MfaStepProps) {
  const id = useId();
  const [recovery, setRecovery] = useState(false);
  const [value, setValue] = useState('');
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const fieldId = `${id}-${recovery ? 'recovery' : 'code'}`;

  const submit = async () => {
    let answer: MfaAnswer;
    if (recovery) {
      const c = value.trim();
      if (!c) {
        setError('Enter one of your recovery codes.');
        return;
      }
      answer = { recoveryCode: c };
    } else {
      const c = cleanCode(value);
      if (!isTotpCode(c)) {
        setError('Enter the 6 digits your app shows.');
        return;
      }
      answer = { code: c };
    }
    setBusy(true);
    setError(null);
    const problem = await onSubmit(answer).catch((err: unknown) => errorMessage(err));
    if (problem !== null) {
      setError(problem);
      setBusy(false);
    }
  };

  const switchKind = () => {
    setRecovery((r) => !r);
    setValue('');
    setError(null);
  };

  return (
    <form
      noValidate
      aria-label="Two-factor authentication"
      onSubmit={(e) => {
        e.preventDefault();
        void submit();
      }}
      className="space-y-4"
    >
      <p className="text-sm text-muted">
        {recovery
          ? 'Enter one of your recovery codes. Each code works once.'
          : 'Enter the 6-digit code from your authenticator app.'}
      </p>
      <Field id={fieldId} label={recovery ? 'Recovery code' : 'Code'} error={error}>
        <Input
          key={fieldId}
          {...fieldAria(fieldId, error)}
          autoComplete={recovery ? 'off' : 'one-time-code'}
          inputMode={recovery ? 'text' : 'numeric'}
          autoCapitalize="off"
          spellCheck={false}
          mono
          value={value}
          onChange={(e) => setValue(e.target.value)}
          autoFocus
        />
      </Field>
      <button
        type="button"
        onClick={switchKind}
        className="cursor-pointer text-xs font-medium text-accent-text underline-offset-2 hover:underline"
      >
        {recovery ? 'Use a code from your app' : 'Use a recovery code'}
      </button>
      <div className="flex justify-end gap-2">
        <Button variant="ghost" onClick={onCancel} disabled={busy}>
          Cancel
        </Button>
        <Button type="submit" variant="primary" loading={busy} icon={<ShieldCheck className="size-4" />}>
          Verify
        </Button>
      </div>
    </form>
  );
}
