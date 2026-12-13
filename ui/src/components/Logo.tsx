// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import logo32 from '../assets/brand/logo-32.png';
import logo64 from '../assets/brand/logo.png';
import { cn } from '../lib/util';

/**
 * meshi's mark: Benihime's head in pixel art (docs/brand.md). `size` is the
 * shown size in CSS pixels, 32 or 64, so that the picture scales by whole
 * numbers: at 32 the 32 px drawing is used on ordinary screens and the 64 px
 * one on high-density screens.
 */
export function Logo({ size = 32, className }: { size?: 32 | 64; className?: string }) {
  return (
    <img
      src={size === 32 ? logo32 : logo64}
      srcSet={size === 32 ? `${logo32} 1x, ${logo64} 2x` : undefined}
      width={size}
      height={size}
      alt=""
      aria-hidden
      draggable={false}
      className={cn('pixelated shrink-0 select-none', className)}
    />
  );
}
