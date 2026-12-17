// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { Check } from 'lucide-react';
import {
  useCallback,
  useContext,
  useEffect,
  useId,
  useRef,
  useState,
  type KeyboardEvent,
  type ReactNode,
} from 'react';
import { cn } from '../../lib/util';
import { Button, type ButtonSize, type ButtonVariant } from './Button';
import { MenuContext } from './menu-context';

export interface MenuProps {
  /** The trigger's accessible name. */
  label: string;
  /** The trigger's content; the label when absent. */
  trigger?: ReactNode;
  icon?: ReactNode;
  variant?: ButtonVariant;
  size?: ButtonSize;
  align?: 'start' | 'end';
  disabled?: boolean;
  /** The trigger's tooltip: why the menu is disabled. */
  title?: string;
  children: ReactNode;
  className?: string;
  'data-testid'?: string;
}

const ITEM_SELECTOR = '[role^="menuitem"]:not([disabled])';

/** A dropdown menu: a button that opens a list of actions or options. */
export function Menu({
  label,
  trigger,
  icon,
  variant = 'secondary',
  size = 'md',
  align = 'start',
  disabled,
  title,
  children,
  className,
  'data-testid': testId,
}: MenuProps) {
  const [open, setOpen] = useState(false);
  const rootRef = useRef<HTMLDivElement>(null);
  const triggerRef = useRef<HTMLButtonElement>(null);
  const menuRef = useRef<HTMLDivElement>(null);
  const menuId = useId();

  const close = useCallback((refocus = true) => {
    setOpen(false);
    if (refocus) triggerRef.current?.focus();
  }, []);

  useEffect(() => {
    if (!open) return;
    menuRef.current?.querySelector<HTMLElement>(ITEM_SELECTOR)?.focus();
    const onDown = (e: MouseEvent) => {
      if (!rootRef.current?.contains(e.target as Node)) close(false);
    };
    document.addEventListener('mousedown', onDown);
    return () => document.removeEventListener('mousedown', onDown);
  }, [open, close]);

  const onKeyDown = (e: KeyboardEvent<HTMLDivElement>) => {
    const items = [...(menuRef.current?.querySelectorAll<HTMLElement>(ITEM_SELECTOR) ?? [])];
    const i = items.indexOf(document.activeElement as HTMLElement);
    switch (e.key) {
      case 'Escape':
        e.preventDefault();
        e.stopPropagation();
        close();
        break;
      case 'ArrowDown':
        e.preventDefault();
        items[(i + 1) % items.length]?.focus();
        break;
      case 'ArrowUp':
        e.preventDefault();
        items[(i - 1 + items.length) % items.length]?.focus();
        break;
      case 'Home':
        e.preventDefault();
        items[0]?.focus();
        break;
      case 'End':
        e.preventDefault();
        items[items.length - 1]?.focus();
        break;
      case 'Tab':
        close(false);
        break;
    }
  };

  return (
    <div ref={rootRef} className={cn('relative inline-block', className)}>
      <Button
        ref={triggerRef}
        variant={variant}
        size={size}
        icon={icon}
        disabled={disabled}
        title={title}
        aria-haspopup="menu"
        aria-expanded={open}
        aria-controls={open ? menuId : undefined}
        aria-label={trigger ? label : undefined}
        data-testid={testId}
        onClick={() => setOpen((o) => !o)}
        onKeyDown={(e) => {
          if (e.key === 'ArrowDown' && !open) {
            e.preventDefault();
            setOpen(true);
          }
        }}
      >
        {trigger ?? (icon && size.startsWith('icon') ? null : label)}
      </Button>
      {open && (
        <MenuContext.Provider value={{ close: () => close() }}>
          <div
            ref={menuRef}
            id={menuId}
            role="menu"
            aria-label={label}
            onKeyDown={onKeyDown}
            className={cn(
              'absolute z-40 mt-1 max-h-[70vh] min-w-48 animate-fade-in overflow-y-auto rounded-lg border border-border bg-surface p-1 shadow-xl',
              align === 'end' ? 'right-0' : 'left-0',
            )}
          >
            {children}
          </div>
        </MenuContext.Provider>
      )}
    </div>
  );
}

const ITEM =
  'flex w-full cursor-pointer items-center gap-2 rounded-md px-2 py-1.5 text-left text-sm outline-none ' +
  'focus:bg-surface-2 hover:bg-surface-2 disabled:cursor-not-allowed disabled:opacity-50';

export interface MenuItemProps {
  onSelect: () => void;
  icon?: ReactNode;
  danger?: boolean;
  disabled?: boolean;
  hint?: ReactNode;
  /** Why the item cannot be chosen: disables it, and stands below its name. */
  reason?: string;
  /** Why it is disabled, where the hint is too short to say it. */
  title?: string;
  children: ReactNode;
}

export function MenuItem({ onSelect, icon, danger, disabled, hint, reason, title, children }: MenuItemProps) {
  const { close } = useContext(MenuContext);
  return (
    <button
      type="button"
      role="menuitem"
      tabIndex={-1}
      disabled={disabled || Boolean(reason)}
      title={title}
      className={cn(ITEM, danger ? 'text-rose-600 dark:text-rose-400' : 'text-fg')}
      onClick={() => {
        close();
        onSelect();
      }}
    >
      <span className="flex size-4 items-center justify-center">{icon}</span>
      <span className="flex-1">
        {children}
        {reason && <span className="block w-60 text-xs text-muted">{reason}</span>}
      </span>
      {hint && <span className="text-xs text-muted">{hint}</span>}
    </button>
  );
}

export interface MenuCheckboxItemProps {
  checked: boolean;
  onCheckedChange: (checked: boolean) => void;
  disabled?: boolean;
  children: ReactNode;
}

/** A toggle that keeps the menu open. */
export function MenuCheckboxItem({ checked, onCheckedChange, disabled, children }: MenuCheckboxItemProps) {
  return (
    <button
      type="button"
      role="menuitemcheckbox"
      aria-checked={checked}
      tabIndex={-1}
      disabled={disabled}
      className={cn(ITEM, 'text-fg')}
      onClick={() => onCheckedChange(!checked)}
    >
      <span className="flex size-4 items-center justify-center">
        {checked && <Check className="size-3.5 text-accent" aria-hidden />}
      </span>
      <span className="flex-1">{children}</span>
    </button>
  );
}

export function MenuSeparator() {
  return <div role="separator" className="my-1 h-px bg-border" />;
}

export function MenuLabel({ children }: { children: ReactNode }) {
  return <div className="px-2 pt-1.5 pb-1 text-[11px] font-semibold tracking-wide text-muted uppercase">{children}</div>;
}
