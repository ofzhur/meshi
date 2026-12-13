// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { ApiError } from '../api/client';
import { useAuthMethods, useChangePassword } from '../api/queries';
import { Dialog } from '../components/ui/Dialog';
import { useToast } from '../components/ui/toast-context';
import { useAuth } from './auth-context';
import { signInFailure } from './errors';
import { NewPasswordForm, type NewPasswordInput, type NewPasswordProblem } from './PasswordChange';

/** "Change password" of a local user: the current password, a new one, and the code with two-factor authentication. */
export function ChangePasswordDialog({ open, onClose }: { open: boolean; onClose: () => void }) {
  if (!open) return null;
  return (
    <Dialog
      open
      onClose={onClose}
      title="Change password"
      description="Your other sessions end when the password changes."
      size="sm"
    >
      <ChangePassword onClose={onClose} />
    </Dialog>
  );
}

function ChangePassword({ onClose }: { onClose: () => void }) {
  const { session } = useAuth();
  const methods = useAuthMethods();
  const change = useChangePassword();
  const toast = useToast();
  // A local user who signed in with a second factor has one enrolled.
  const askCode = session?.principal.mfa === true;

  const submit = async (v: NewPasswordInput): Promise<NewPasswordProblem | null> => {
    try {
      await change.mutateAsync({
        currentPassword: v.currentPassword,
        newPassword: v.newPassword,
        ...(askCode ? { code: v.code } : {}),
      });
    } catch (err) {
      if (err instanceof ApiError && err.code === 'password_policy' && err.rules.length) return err.rules;
      if (err instanceof ApiError && err.status === 401 && err.code === 'invalid_credentials') {
        return askCode ? 'The current password or the code is not right.' : 'The current password is not right.';
      }
      return signInFailure(err, 'password');
    }
    toast.success('Password changed', 'Your other sessions were signed out.');
    onClose();
    return null;
  };

  return (
    <NewPasswordForm
      local={methods.data?.local}
      label="Change password"
      submitLabel="Change password"
      askCurrent
      askCode={askCode}
      onSubmit={submit}
      onCancel={onClose}
    />
  );
}
