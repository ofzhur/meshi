// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { useId, useState } from 'react';
import { useCreateUser, type UserCreate, type UserCreated } from '../../api/admin';
import { ApiError } from '../../api/client';
import { Button } from '../../components/ui/Button';
import { Dialog } from '../../components/ui/Dialog';
import { fieldAria } from '../../components/ui/field';
import { Field, Input } from '../../components/ui/form';
import { RefusalAlert } from './parts';
import { userNameProblem } from './text';

/**
 * Creates a local user. meshi answers a temporary password, which the
 * page shows once (onCreated); the user changes it at the first sign-in.
 */
export function NewUserDialog({ onCreated, onClose }: { onCreated: (answer: UserCreated) => void; onClose: () => void }) {
  const id = useId();
  const create = useCreateUser();
  const [name, setName] = useState('');
  const [displayName, setDisplayName] = useState('');
  const [email, setEmail] = useState('');
  const [tried, setTried] = useState(false);

  const nameProblem = userNameProblem(name);
  const emailProblem = email && !/^[^\s@]+@[^\s@]+$/.test(email) ? 'is not an email address' : null;
  // A name in use is the API's 409; it goes to the field.
  const taken = create.error instanceof ApiError && create.error.status === 409 && create.error.code === 'conflict';
  const nameError = tried ? (nameProblem ?? (taken ? (create.error?.message ?? null) : null)) : null;

  const submit = () => {
    setTried(true);
    if (nameProblem || emailProblem) return;
    const body: UserCreate = { name };
    if (displayName.trim()) body.displayName = displayName.trim();
    if (email.trim()) body.email = email.trim();
    create.mutate(body, { onSuccess: onCreated });
  };

  const nameHelp = 'Lower-case letters, digits and "-", at most 63 characters. It is the name to sign in with and cannot change.';
  return (
    <Dialog
      open
      onClose={onClose}
      busy={create.isPending}
      size="sm"
      title="New local user"
      description="The user signs in with a password and, when required, two-factor authentication. meshi makes a temporary password for the first sign-in."
      onSubmit={submit}
      footer={
        <>
          <Button onClick={onClose} disabled={create.isPending}>
            Cancel
          </Button>
          <Button type="submit" variant="primary" loading={create.isPending}>
            Create user
          </Button>
        </>
      }
    >
      <div className="grid gap-4">
        <Field id={`${id}-name`} label="User name" required help={nameHelp} error={nameError}>
          <Input
            {...fieldAria(`${id}-name`, nameError, nameHelp)}
            mono
            autoComplete="off"
            spellCheck={false}
            placeholder="alice"
            value={name}
            onChange={(e) => setName(e.target.value)}
          />
        </Field>
        <Field id={`${id}-display`} label="Display name">
          <Input {...fieldAria(`${id}-display`, null)} maxLength={128} placeholder="Alice Example" value={displayName} onChange={(e) => setDisplayName(e.target.value)} />
        </Field>
        <Field id={`${id}-email`} label="Email" help="A contact address; not used to sign in." error={tried ? emailProblem : null}>
          <Input
            {...fieldAria(`${id}-email`, tried ? emailProblem : null, true)}
            type="email"
            maxLength={254}
            autoComplete="off"
            placeholder="alice@example.com"
            value={email}
            onChange={(e) => setEmail(e.target.value)}
          />
        </Field>
        {create.error && !taken && <RefusalAlert error={create.error} />}
      </div>
    </Dialog>
  );
}
