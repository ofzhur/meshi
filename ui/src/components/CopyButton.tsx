// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { Check, Copy } from 'lucide-react';
import { useEffect, useState } from 'react';
import { cn, copyText } from '../lib/util';
import { useToast } from './ui/toast-context';

/** A small button that copies `value`; `what` names it for screen readers. */
export function CopyButton({ value, what, className }: { value: string; what?: string; className?: string }) {
  const [copied, setCopied] = useState(false);
  const toast = useToast();
  useEffect(() => {
    if (!copied) return;
    const t = setTimeout(() => setCopied(false), 1500);
    return () => clearTimeout(t);
  }, [copied]);
  if (!value) return null;
  return (
    <button
      type="button"
      aria-label={`Copy ${what ?? value}`}
      title={copied ? 'Copied' : 'Copy'}
      onClick={(e) => {
        e.stopPropagation();
        copyText(value).then(
          () => setCopied(true),
          (err: unknown) => toast.error('Could not copy', err instanceof Error ? err.message : String(err)),
        );
      }}
      className={cn(
        'inline-flex size-5 shrink-0 cursor-pointer items-center justify-center rounded text-subtle transition-colors hover:bg-surface-2 hover:text-fg',
        className,
      )}
    >
      {copied ? <Check className="size-3 text-emerald-500" /> : <Copy className="size-3" />}
    </button>
  );
}

/** A monospace value with a copy button: IPs, IDs, fingerprints. */
export function CopyValue({ value, what, className }: { value: string; what?: string; className?: string }) {
  if (!value) return <span className="text-subtle">—</span>;
  return (
    <span className={cn('group/copy inline-flex max-w-full min-w-0 items-center gap-1', className)}>
      <span className="truncate font-mono text-[0.8125rem]" title={value}>
        {value}
      </span>
      <CopyButton value={value} what={what ?? value} />
    </span>
  );
}
