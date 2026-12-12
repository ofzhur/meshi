// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { CircleAlert, KeyRound } from 'lucide-react';
import { useId, useState } from 'react';
import { errorMessage } from '../api/client';
import type { LocalMethod, PolicyViolation } from '../api/types';
import { Button } from '../components/ui/Button';
import { fieldAria } from '../components/ui/field';
import { Field, Input } from '../components/ui/form';
import { cleanCode, isTotpCode } from './codes';
import { passwordRules, violationText } from './errors';
import { PasswordInput } from './PasswordInput';

/** What the form sends. */
export interface NewPasswordInput {
  newPassword: string;
  /** With askCurrent. */
  currentPassword: string;
  /** With askCode: the code from the authenticator app. */
  code: string;
}

/** Why the API refused: a sentence, or the rules the new password breaks (422 password_policy). */
export type NewPasswordProblem = string | PolicyViolation[];

export interface NewPasswordFormProps {
  /** The password policy, for the rules under the field; null when unknown. */
  local: LocalMethod | null | undefined;
  /** The form's accessible name. */
  label: string;
  submitLabel: string;
  /** Also asks for the current password (a change while signed in). */
  askCurrent?: boolean;
  /** Also asks for a code from the authenticator app. */
  askCode?: boolean;
  /** Resolves to null when the password was changed, else to what to show. */
  onSubmit: (v: NewPasswordInput) => Promise<NewPasswordProblem | null>;
  onCancel?: () => void;
}

/** Characters as the API counts them: Unicode code points after NFKC. */
const length = (s: string) => Array.from(s.normalize('NFKC')).length;

/**
 * A new password, typed twice, with the policy's rules; the rules a
 * refused password broke are listed.
 */
export function NewPasswordForm({ local, label, submitLabel, askCurrent = false, askCode = false, onSubmit, onCancel }: NewPasswordFormProps) {
  const id = useId();
  const [current, setCurrent] = useState('');
  const [next, setNext] = useState('');
  const [repeat, setRepeat] = useState('');
  const [code, setCode] = useState('');
  const [errors, setErrors] = useState<{ current?: string; next?: string; repeat?: string; code?: string }>({});
  const [problem, setProblem] = useState<NewPasswordProblem | null>(null);
  const [busy, setBusy] = useState(false);

  const ids = { current: `${id}-current`, next: `${id}-new`, repeat: `${id}-repeat`, code: `${id}-code`, rules: `${id}-rules` };
  const rules = passwordRules(local);

  const submit = async () => {
    const e: typeof errors = {};
    if (askCurrent && !current) e.current = 'Enter your current password.';
    if (!next) e.next = 'Choose a new password.';
    else if (local && length(next) < local.minLength) e.next = `Use at least ${local.minLength} characters.`;
    if (next && repeat !== next) e.repeat = 'The passwords do not match.';
    if (askCode && !isTotpCode(cleanCode(code))) e.code = 'Enter the 6 digits your app shows.';
    setErrors(e);
    setProblem(null);
    if (Object.keys(e).length) return;
    setBusy(true);
    const p = await onSubmit({ newPassword: next, currentPassword: current, code: cleanCode(code) }).catch((err: unknown) =>
      errorMessage(err),
    );
    if (p !== null) {
      setProblem(p);
      setCode('');
      setBusy(false);
    }
  };

  return (
    <form
      noValidate
      aria-label={label}
      onSubmit={(ev) => {
        ev.preventDefault();
        void submit();
      }}
      className="space-y-4"
    >
      {askCurrent && (
        <Field id={ids.current} label="Current password" error={errors.current}>
          <PasswordInput
            {...fieldAria(ids.current, errors.current)}
            what="current password"
            autoComplete="current-password"
            value={current}
            onChange={(ev) => setCurrent(ev.target.value)}
            data-autofocus
          />
        </Field>
      )}
      <Field id={ids.next} label="New password" error={errors.next}>
        <PasswordInput
          {...fieldAria(ids.next, errors.next)}
          aria-describedby={errors.next ? `${ids.next}-error` : ids.rules}
          what="new password"
          autoComplete="new-password"
          value={next}
          onChange={(ev) => setNext(ev.target.value)}
          autoFocus={!askCurrent}
        />
      </Field>
      <ul id={ids.rules} aria-label="Password rules" className="-mt-2 list-disc space-y-0.5 pl-5 text-xs text-muted">
        {rules.map((r) => (
          <li key={r}>{r}</li>
        ))}
      </ul>
      <Field id={ids.repeat} label="Repeat the password" error={errors.repeat}>
        <PasswordInput
          {...fieldAria(ids.repeat, errors.repeat)}
          what="repeated password"
          autoComplete="new-password"
          value={repeat}
          onChange={(ev) => setRepeat(ev.target.value)}
        />
      </Field>
      {askCode && (
        <Field id={ids.code} label="Code" error={errors.code} help="The 6-digit code from your authenticator app.">
          <Input
            {...fieldAria(ids.code, errors.code, true)}
            autoComplete="one-time-code"
            inputMode="numeric"
            spellCheck={false}
            mono
            value={code}
            onChange={(ev) => setCode(ev.target.value)}
          />
        </Field>
      )}
      {problem !== null && <ProblemBox problem={problem} />}
      <div className="flex justify-end gap-2">
        {onCancel && (
          <Button onClick={onCancel} disabled={busy}>
            Cancel
          </Button>
        )}
        <Button type="submit" variant="primary" loading={busy} icon={<KeyRound className="size-4" />}>
          {submitLabel}
        </Button>
      </div>
    </form>
  );
}

function ProblemBox({ problem }: { problem: NewPasswordProblem }) {
  return (
    <div
      role="alert"
      className="flex items-start gap-2 rounded-md bg-rose-50 px-3 py-2 text-xs text-rose-800 dark:bg-rose-500/10 dark:text-rose-300"
    >
      <CircleAlert className="mt-0.5 size-3.5 shrink-0" aria-hidden />
      {typeof problem === 'string' ? (
        <span className="min-w-0">{problem}</span>
      ) : (
        <div className="min-w-0">
          <p>The new password does not meet the rules:</p>
          <ul className="mt-1 list-disc pl-4">
            {problem.map((v, i) => (
              <li key={`${v.rule}-${i}`}>{violationText(v)}</li>
            ))}
          </ul>
        </div>
      )}
    </div>
  );
}
