// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { ExternalLink } from 'lucide-react';
import type { ReactNode } from 'react';
import { AUTHOR, PROJECT_URL, releaseURL } from '../lib/project';
import { cn } from '../lib/util';

/**
 * Where meshi comes from: its version (with a link to its release where
 * it is one), its author and its source on GitHub. The page footer shows
 * the version; the sign-in page leaves it out: nobody is signed in there,
 * and the API tells the version only to those who are.
 */
export function ProjectCredit({ version, className }: { version?: string; className?: string }) {
  const release = version ? releaseURL(version) : null;
  return (
    <p className={cn('flex flex-wrap items-center gap-x-1.5 gap-y-1 text-xs text-muted', className)} data-testid="project-credit">
      <span>
        meshi
        {version && (
          <>
            {' '}
            {release ? (
              <OutLink href={release} className="font-mono">
                {version}
              </OutLink>
            ) : (
              <span className="font-mono">{version}</span>
            )}
          </>
        )}{' '}
        by {AUTHOR}
      </span>
      <span aria-hidden>·</span>
      <OutLink href={PROJECT_URL}>Source on GitHub</OutLink>
    </p>
  );
}

/** A link out of meshi: in a new tab, without opener or referrer. */
function OutLink({ href, className, children }: { href: string; className?: string; children: ReactNode }) {
  return (
    <a
      href={href}
      target="_blank"
      rel="noopener noreferrer"
      className="inline-flex items-center gap-1 rounded-sm underline-offset-2 hover:text-fg hover:underline"
    >
      <span className={className}>{children}</span>
      <ExternalLink className="size-3" aria-hidden />
      <span className="sr-only">{' (opens in a new tab)'}</span>
    </a>
  );
}
