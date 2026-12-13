// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { ChevronDown } from 'lucide-react';
import {
  useEffect,
  useRef,
  type InputHTMLAttributes,
  type ReactNode,
  type Ref,
  type SelectHTMLAttributes,
  type TextareaHTMLAttributes,
} from 'react';
import { cn } from '../../lib/util';

const CONTROL =
  'w-full rounded-md border border-border-strong bg-surface text-fg placeholder:text-subtle shadow-xs transition-colors ' +
  'focus:border-accent focus:outline-none focus:ring-2 focus:ring-ring/30 focus-visible:outline-none ' +
  'disabled:cursor-not-allowed disabled:opacity-60 aria-[invalid=true]:border-rose-500 aria-[invalid=true]:focus:ring-rose-500/30 dark:shadow-none';

export interface InputProps extends Omit<InputHTMLAttributes<HTMLInputElement>, 'size'> {
  size?: 'sm' | 'md';
  mono?: boolean;
  ref?: Ref<HTMLInputElement>;
}

export function Input({ className, size = 'md', mono, ref, ...rest }: InputProps) {
  return (
    <input
      ref={ref}
      className={cn(CONTROL, size === 'sm' ? 'h-7 px-2 text-xs' : 'h-8 px-2.5 text-sm', mono && 'font-mono', className)}
      {...rest}
    />
  );
}

export interface TextareaProps extends TextareaHTMLAttributes<HTMLTextAreaElement> {
  mono?: boolean;
  ref?: Ref<HTMLTextAreaElement>;
}

export function Textarea({ className, mono, ref, ...rest }: TextareaProps) {
  return (
    <textarea
      ref={ref}
      className={cn(CONTROL, 'min-h-16 px-2.5 py-1.5 text-sm', mono && 'font-mono text-xs', className)}
      {...rest}
    />
  );
}

export interface SelectProps extends Omit<SelectHTMLAttributes<HTMLSelectElement>, 'size'> {
  size?: 'sm' | 'md';
  ref?: Ref<HTMLSelectElement>;
}

export function Select({ className, size = 'md', children, ref, ...rest }: SelectProps) {
  return (
    <span className={cn('relative inline-flex', className)}>
      <select
        ref={ref}
        className={cn(
          CONTROL,
          'cursor-pointer appearance-none pr-7',
          size === 'sm' ? 'h-7 pl-2 text-xs' : 'h-8 pl-2.5 text-sm',
        )}
        {...rest}
      >
        {children}
      </select>
      <ChevronDown aria-hidden className="pointer-events-none absolute top-1/2 right-2 size-3.5 -translate-y-1/2 text-muted" />
    </span>
  );
}

export interface CheckboxProps extends Omit<InputHTMLAttributes<HTMLInputElement>, 'type'> {
  indeterminate?: boolean;
}

export function Checkbox({ indeterminate = false, className, ...rest }: CheckboxProps) {
  const ref = useRef<HTMLInputElement>(null);
  useEffect(() => {
    if (ref.current) ref.current.indeterminate = indeterminate;
  }, [indeterminate]);
  return (
    <input
      ref={ref}
      type="checkbox"
      className={cn('size-4 cursor-pointer rounded border-border-strong accent-[var(--c-accent)]', className)}
      {...rest}
    />
  );
}

export interface SwitchProps {
  checked: boolean;
  onChange: (checked: boolean) => void;
  disabled?: boolean;
  id?: string;
  'aria-label'?: string;
  'aria-describedby'?: string;
}

export function Switch({ checked, onChange, disabled, id, ...aria }: SwitchProps) {
  return (
    <button
      id={id}
      type="button"
      role="switch"
      aria-checked={checked}
      disabled={disabled}
      onClick={() => onChange(!checked)}
      className={cn(
        'relative inline-flex h-5 w-9 shrink-0 cursor-pointer items-center rounded-full transition-colors',
        'disabled:cursor-not-allowed disabled:opacity-50',
        checked ? 'bg-accent' : 'bg-surface-3',
      )}
      {...aria}
    >
      <span
        aria-hidden
        className={cn(
          'inline-block size-4 rounded-full bg-white shadow transition-transform',
          checked ? 'translate-x-[18px]' : 'translate-x-0.5',
        )}
      />
    </button>
  );
}

export interface FieldProps {
  /** The id of the control the label is for. */
  id: string;
  label: ReactNode;
  help?: ReactNode;
  error?: string | null | undefined;
  required?: boolean;
  className?: string;
  children: ReactNode;
}

/** A label, the control, its help and its error. Give the control aria props with fieldAria(). */
export function Field({ id, label, help, error, required, className, children }: FieldProps) {
  return (
    <div className={cn('flex flex-col gap-1', className)}>
      <label htmlFor={id} className="text-xs font-medium text-fg">
        {label}
        {required && (
          <span className="ml-0.5 text-rose-600" aria-hidden>
            *
          </span>
        )}
      </label>
      {children}
      {help && !error && (
        <p id={`${id}-help`} className="text-xs text-muted">
          {help}
        </p>
      )}
      {error && (
        <p id={`${id}-error`} className="text-xs text-rose-600 dark:text-rose-400" role="alert">
          {error}
        </p>
      )}
    </div>
  );
}
