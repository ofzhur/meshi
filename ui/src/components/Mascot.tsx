// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import empty from '../assets/brand/state-empty.png';
import error from '../assets/brand/state-error.png';
import loading from '../assets/brand/state-loading.png';
import notFound from '../assets/brand/state-not-found.png';
import operator from '../assets/brand/operator.png';
import { cn } from '../lib/util';

/** The moods Benihime, meshi's Shiba, has for the UI's states (docs/brand.md). */
export type Mood = 'empty' | 'error' | 'loading' | 'not-found';

const MOODS: Record<Mood, { src: string; alt: string }> = {
  empty: { src: empty, alt: 'Benihime the Shiba asleep on her cushion next to a server' },
  error: { src: error, alt: 'Benihime the Shiba, puzzled, next to a monitor with a warning sign' },
  loading: { src: loading, alt: 'Benihime the Shiba typing on a laptop' },
  'not-found': { src: notFound, alt: 'Benihime the Shiba sniffing with a magnifying glass' },
};

/**
 * Mascot shows Benihime for a state. The pictures are 128 px pixel art,
 * shown at 1x (or 2x with `large`) without smoothing. They are decorative
 * by default: the text next to them says what the state is.
 */
export function Mascot({
  mood,
  large = false,
  decorative = true,
  className,
}: {
  mood: Mood;
  large?: boolean;
  decorative?: boolean;
  className?: string;
}) {
  const m = MOODS[mood];
  const size = large ? 256 : 128;
  return (
    <img
      src={m.src}
      alt={decorative ? '' : m.alt}
      width={size}
      height={size}
      draggable={false}
      data-mood={mood}
      className={cn('pixelated shrink-0 select-none', className)}
    />
  );
}

/**
 * OperatorScene is the login page's picture: Benihime at the control console,
 * 336x192 pixel art; give it a width of 336 or 672 CSS pixels.
 */
export function OperatorScene({ decorative = false, className }: { decorative?: boolean; className?: string }) {
  return (
    <img
      src={operator}
      alt={decorative ? '' : 'Benihime the Shiba with a headset at a control console, watching the servers'}
      width={672}
      height={384}
      draggable={false}
      className={cn('pixelated h-auto max-w-full select-none', className)}
    />
  );
}
