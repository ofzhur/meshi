// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { Eye, EyeOff } from 'lucide-react';
import { useState } from 'react';
import { Input, type InputProps } from '../components/ui/form';
import { cn } from '../lib/util';

export interface PasswordInputProps extends Omit<InputProps, 'type'> {
  /** Names the field in the Show and Hide buttons: "password", "new password". */
  what?: string;
}

/**
 * A password field with a Show toggle. Pasting and password managers
 * work (autoComplete from the caller), and there is no maxLength: the
 * policy's maximum is the API's to check.
 */
export function PasswordInput({ what = 'password', className, ...rest }: PasswordInputProps) {
  const [show, setShow] = useState(false);
  return (
    <div className="relative">
      <Input
        {...rest}
        type={show ? 'text' : 'password'}
        spellCheck={false}
        autoCapitalize="off"
        autoCorrect="off"
        className={cn('pr-9', className)}
      />
      <button
        type="button"
        onClick={() => setShow((s) => !s)}
        aria-label={show ? `Hide ${what}` : `Show ${what}`}
        title={show ? 'Hide' : 'Show'}
        className="absolute top-1/2 right-1.5 flex size-6 -translate-y-1/2 cursor-pointer items-center justify-center rounded text-muted hover:text-fg"
      >
        {show ? <EyeOff className="size-3.5" aria-hidden /> : <Eye className="size-3.5" aria-hidden />}
      </button>
    </div>
  );
}
