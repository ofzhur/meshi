// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { Link, useLocation } from 'react-router';
import type { Host } from '../api/types';
import { hostPath } from '../lib/namespace';
import { availableHelp, availableTone, NEXT_STEP_PLACE, phaseWords, type PhaseWords } from '../lib/phaseWords';
import { cn } from '../lib/util';
import { PhaseBadge } from './status';

/**
 * A host's phase, and beside it what the host waits for, or what an Available
 * one runs, as a link to the next step: from a list to the host's page, on that
 * page (here) to its part. Words that nobody can do anything about are no
 * link, nor are those whose buttons stand right below them. Available is green
 * only where the server is ready for an install.
 */
export function HostPhase({ host, here = false }: { host: Host; here?: boolean }) {
  const words = phaseWords(host);
  return (
    <>
      <PhaseBadge
        phase={host.phase}
        hold={host.hold}
        tone={host.phase === 'Pending' ? words?.tone : availableTone(host)}
        help={host.phase === 'Available' ? availableHelp(host) : undefined}
      />
      {words && <Words host={host} words={words} here={here} />}
    </>
  );
}

function Words({ host, words, here }: { host: Host; words: PhaseWords; here: boolean }) {
  const { search } = useLocation();
  const { text, why, place } = words;
  const shown = { title: why || undefined, 'data-testid': 'phase-words' };
  if (!place || (here && place === NEXT_STEP_PLACE)) {
    return (
      <span className="text-xs text-muted" {...shown}>
        {text}
      </span>
    );
  }
  return (
    <Link
      to={here ? { search, hash: place } : { pathname: hostPath(host), hash: place }}
      replace={here}
      className={cn('text-xs text-fg underline decoration-border-strong underline-offset-2 hover:text-accent-text hover:decoration-current')}
      {...shown}
    >
      {text}
    </Link>
  );
}
