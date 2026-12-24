// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { CircleAlert, FilePlus2 } from 'lucide-react';
import type { ReactNode } from 'react';
import { errorMessage } from '../../api/client';
import { usePublishedProfile } from '../../api/profiles';
import type { OSProfile } from '../../api/types';
import { CopyButton } from '../../components/CopyButton';
import { Button } from '../../components/ui/Button';
import { Dialog } from '../../components/ui/Dialog';
import { Skeleton } from '../../components/ui/misc';
import { useMultiNamespace } from '../../lib/namespace';
import { ValidBadge } from './ValidBadge';

/** A published profile's file as the storage has it, its comments included. */
export function ViewPublishedDialog({ name, onClose, onNewFrom }: { name: string; onClose: () => void; onNewFrom?: () => void }) {
  const file = usePublishedProfile(name);
  return (
    <Dialog
      open
      size="lg"
      onClose={onClose}
      title={`Published profile ${name}`}
      footer={
        <>
          <Button onClick={onClose}>Close</Button>
          {onNewFrom && file.data?.yaml && (
            <Button variant="primary" icon={<FilePlus2 className="size-4" />} onClick={onNewFrom}>
              New from this
            </Button>
          )}
        </>
      }
    >
      {file.isPending ? (
        <div className="space-y-2" aria-busy="true" aria-label={`Reading ${name}`}>
          <Skeleton className="h-4 w-64" />
          <Skeleton className="h-4 w-80" />
          <Skeleton className="h-4 w-52" />
        </div>
      ) : file.error ? (
        <Problem>{errorMessage(file.error)}</Problem>
      ) : (
        <div className="space-y-3">
          {file.data.problem && <Problem>{file.data.problem}</Problem>}
          {file.data.yaml && <YAML name={name} yaml={file.data.yaml} />}
        </div>
      )}
    </Dialog>
  );
}

/** A profile of your own, with what ump says of it. */
export function ViewOwnDialog({ profile: p, onClose }: { profile: OSProfile; onClose: () => void }) {
  const multi = useMultiNamespace();
  return (
    <Dialog
      open
      size="lg"
      onClose={onClose}
      title={`OS profile ${multi ? `${p.namespace}/` : ''}${p.name}`}
      description={<ValidBadge profile={p} />}
      footer={<Button onClick={onClose}>Close</Button>}
    >
      <div className="space-y-3">
        {p.checked && p.valid.status !== 'True' && <Problem>{p.valid.message}</Problem>}
        <YAML name={p.name} yaml={p.yaml} />
      </div>
    </Dialog>
  );
}

function YAML({ name, yaml }: { name: string; yaml: string }) {
  return (
    <div className="relative">
      <pre
        tabIndex={0}
        aria-label={`The YAML of ${name}`}
        className="overflow-x-auto rounded-md border border-border bg-surface-2/60 p-3 pr-9 font-mono text-xs leading-5"
      >
        {yaml}
      </pre>
      {/* After the box, which is positioned too (index.css) and would cover it. */}
      <CopyButton value={yaml} what={`the YAML of ${name}`} className="absolute top-2 right-2" />
    </div>
  );
}

function Problem({ children }: { children: ReactNode }) {
  return (
    <p
      role="alert"
      className="flex items-start gap-2 rounded-md bg-amber-50 px-3 py-2 text-xs break-words whitespace-pre-line text-amber-900 dark:bg-amber-500/10 dark:text-amber-200"
    >
      <CircleAlert className="mt-0.5 size-3.5 shrink-0" aria-hidden />
      <span className="min-w-0">{children}</span>
    </p>
  );
}
