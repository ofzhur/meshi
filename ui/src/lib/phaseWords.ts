// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// The words beside a host's phase: what the host waits for, and where the
// next step is (docs/ui.md, "The words beside the phase").

import type { Host } from '../api/types';
import type { Tone } from '../components/ui/tones';
import { ACQUISITION_LABEL, ACQUISITION_TONE, isNotAcquired } from './acquisition';

/** The parts of a host's page that a next step leads to: the ids of their elements. */
export const ACQUISITION_PLACE = 'acquisition';
export const DECISION_PLACE = 'disks-decision';
/** The next steps at the top of the page, for a server that was there before. */
export const NEXT_STEP_PLACE = 'next-step';
export const RESCUE_PLACE = 'rescue-system';

export interface PhaseWords {
  text: string;
  tone: Tone;
  /** Why, in a sentence. */
  why: string;
  /** The part of the host's page with the next step; '' where nobody has to do anything. */
  place: string;
}

type Waiting = Pick<Host, 'phase' | 'detailsUpdated' | 'acquisition' | 'disks' | 'hardware' | 'rescue'>;

/**
 * Whose turn it is with a server that was there when its account's
 * acquisition was turned on: look says that nobody has looked at it yet,
 * decide that somebody has, and takes it now or leaves it alone. null for
 * every other host, and for one that somebody asked an acquisition for:
 * how that went says more.
 */
export function beforeStep(host: Waiting): 'look' | 'decide' | null {
  if (host.phase !== 'Pending' || !host.detailsUpdated) return null;
  if (host.acquisition.arrival !== 'Before' || host.acquisition.state !== 'waiting') return null;
  return host.hardware?.source === 'ssh' ? 'decide' : 'look';
}

const BEFORE_TEXT = {
  look: 'look at it first',
  decide: 'looked at: take it or leave it alone',
} as const;

/**
 * The one text beside a host's phase, the first that applies: what keeps
 * it Pending, that nothing answers in the rescue system where its server
 * waits, that somebody is to decide about its disks, or that the server is
 * ready there; the last three on hosts of other phases too. What the disks
 * of a server that is ready there wait for says both, as nothing else in the
 * hosts table tells such a server from the others. null for a host that waits
 * for nothing.
 */
export function phaseWords(host: Waiting): PhaseWords | null {
  if (host.phase === 'Pending') {
    if (!host.detailsUpdated) return { text: 'reading its details', tone: 'info', why: "meshi has not read the server's details at the provider yet", place: '' };
    const { state, message } = host.acquisition;
    const step = beforeStep(host);
    if (step) return { text: BEFORE_TEXT[step], tone: 'info', why: message, place: NEXT_STEP_PLACE };
    if (isNotAcquired(state)) return { text: ACQUISITION_LABEL[state], tone: ACQUISITION_TONE[state], why: message, place: ACQUISITION_PLACE };
  }
  const rescue = rescueWords(host);
  if (rescue?.tone === 'warning') return rescue;
  const disks = diskWords(host);
  return rescue && disks ? { ...disks, text: `in the rescue system: ${disks.text}` } : (disks ?? rescue);
}

/**
 * What meshi says of a server that waits in the rescue system; nothing of an
 * archived or missing one, which it does not look at.
 */
function rescueWords({ phase, rescue }: Waiting): PhaseWords | null {
  if (phase === 'Archived' || phase === 'Missing') return null;
  const words = (text: string, tone: Tone): PhaseWords => ({ text, tone, why: rescue?.message ?? '', place: RESCUE_PLACE });
  if (rescue?.state === 'NoAnswer') return words('does not answer in the rescue system', 'warning');
  return rescue?.state === 'Ready' ? words('ready in the rescue system', 'info') : null;
}

/** What a host's disks have it wait for. */
function diskWords({ phase, disks }: Waiting): PhaseWords | null {
  if (!disks) return null;
  const words = (text: string, tone: Tone): PhaseWords => ({ text, tone, why: disks.free?.message ?? '', place: DECISION_PLACE });
  if (disks.waits) return words('decide about its disks', 'warning');
  if (phase !== 'Pending' || disks.free?.status === 'True') return null;
  // Decided, and still for nobody else.
  if (disks.free?.reason === 'KeepsData') return words('its data is to be kept', 'neutral');
  if (disks.free?.reason === 'Decided') return words('decided, not free for others', 'neutral');
  return disks.gate || disks.way === 'keep' ? words('decide about its disks', 'warning') : null;
}
