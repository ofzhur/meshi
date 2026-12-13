// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import operator from '../assets/brand/operator.png';
import sceneCables from '../assets/brand/scene-cables.png';
import sceneCloud from '../assets/brand/scene-cloud.png';
import sceneMission from '../assets/brand/scene-mission.png';
import sceneTerminal from '../assets/brand/scene-terminal.png';
import cloud from '../assets/brand/state-cloud.png';
import empty from '../assets/brand/state-empty.png';
import error from '../assets/brand/state-error.png';
import inspecting from '../assets/brand/state-inspecting.png';
import loading from '../assets/brand/state-loading.png';
import notFound from '../assets/brand/state-not-found.png';
import operating from '../assets/brand/state-operating.png';
import provisioning from '../assets/brand/state-provisioning.png';
import { cn } from '../lib/util';

/** The moods Benihime, meshi's Shiba, has for the UI's states (docs/brand.md). */
export type Mood =
  | 'empty'
  | 'error'
  | 'loading'
  | 'not-found'
  | 'operating'
  | 'provisioning'
  | 'inspecting'
  | 'cloud';

const MOODS: Record<Mood, { src: string; alt: string }> = {
  empty: { src: empty, alt: 'Benihime the Shiba asleep on her cushion next to a server' },
  error: { src: error, alt: 'Benihime the Shiba, puzzled, next to a monitor with a warning sign' },
  loading: { src: loading, alt: 'Benihime the Shiba typing on a laptop' },
  'not-found': { src: notFound, alt: 'Benihime the Shiba sniffing with a magnifying glass' },
  operating: { src: operating, alt: 'Benihime the Shiba with a headset at a console with monitors' },
  provisioning: { src: provisioning, alt: 'Benihime the Shiba carrying network cables to a rack' },
  inspecting: { src: inspecting, alt: "Benihime the Shiba typing at a rack's console" },
  cloud: { src: cloud, alt: 'Benihime the Shiba on a cloud, typing on a laptop' },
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

/** The wide scenes, 336x192 pixel art each. */
export type SceneName = 'mission' | 'operator' | 'cables' | 'terminal' | 'cloud';

const SCENES: Record<SceneName, { src: string; alt: string }> = {
  mission: {
    src: sceneMission,
    alt: "Benihime the Shiba with a headset at the central console of a datacenter's mission control, in front of a wall of screens",
  },
  operator: { src: operator, alt: 'Benihime the Shiba with a headset at a control console, watching the servers' },
  cables: { src: sceneCables, alt: 'Benihime the Shiba carrying a coil of network cables down a datacenter aisle to an open rack' },
  terminal: { src: sceneTerminal, alt: "Benihime the Shiba standing at a rack's pull-out console in a datacenter aisle, typing" },
  cloud: { src: sceneCloud, alt: 'Benihime the Shiba on a cloud in the sky, typing on a laptop, with small servers floating on clouds' },
};

/**
 * Scene shows one of the wide pictures; give it a width of 336 or 672 CSS
 * pixels so that it scales by a whole number.
 */
export function Scene({ name, decorative = false, className }: { name: SceneName; decorative?: boolean; className?: string }) {
  const s = SCENES[name];
  return (
    <img
      src={s.src}
      alt={decorative ? '' : s.alt}
      width={672}
      height={384}
      draggable={false}
      data-scene={name}
      className={cn('pixelated h-auto max-w-full select-none', className)}
    />
  );
}
