// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// The words beside a host's phase: what the host waits for, and where the
// next step is (docs/ui.md, "The words beside the phase").

import type { Host } from '../api/types';
import type { Tone } from '../components/ui/tones';
import { ACQUISITION_LABEL, ACQUISITION_TONE, isNotAcquired } from './acquisition';
import { movesNewServer, newServerComes, newServerOff } from './newServers';
import { movesBack, returnUndecided } from './returns';
import { stepsActive } from './status';
import { cannotKeepThere, movesToRescue, placeInLine, rescueRequired, rescueUnknown, showsRescuePanel, stillInRescue } from './waiting';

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

type Waiting = Pick<
  Host,
  'phase' | 'detailsUpdated' | 'acquisition' | 'disks' | 'hardware' | 'rescue' | 'conditions' | 'power' | 'ipv4' | 'lastOperation' | 'hold' | 'moveFailed'
>;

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
  // where being taken is not enough
  decideRequired: 'looked at: make it ready or leave it alone',
} as const;

/** What is said of a new server that meshi moves to the rescue system by itself, before it asks for that: nobody has to do anything, unless it is off. */
const newcomer = (host: Waiting, why: string): PhaseWords =>
  newServerOff(host)
    ? { text: 'a new server, but off: switch it on at the ISP', tone: 'info', why, place: RESCUE_PLACE }
    : { text: 'a new server: meshi makes it ready by itself', tone: 'info', why, place: '' };

/**
 * The one text beside a host's phase, the first that applies: that its details
 * are not read, that its server moves to the rescue system or waits for its
 * turn, that it is a new one that meshi moves there by itself, what else keeps
 * it Pending, that nothing answers in the rescue system
 * where its server waits, or that its account wants the server there and it is
 * not, or the move there failed, that somebody
 * is to decide about its disks, or that the server is ready there; of an
 * Available host whose server does not wait there, what it runs.
 * What the disks of a server that is ready there wait for says both. null for a
 * host of which there is nothing to say.
 */
export function phaseWords(host: Waiting): PhaseWords | null {
  const pending = host.phase === 'Pending';
  if (pending && !host.detailsUpdated) {
    return { text: 'reading its details', tone: 'info', why: "meshi has not read the server's details at the provider yet", place: '' };
  }
  const rescue = rescueWords(host);
  if (rescue && movesToRescue(host)) return rescue;
  if (pending) {
    const { state, message } = host.acquisition;
    const step = beforeStep(host);
    const required = rescueRequired(host);
    // Without an address meshi neither looks at it nor moves it: that comes first.
    const stuck = required && !host.ipv4 && rescue;
    if (step && stuck) return { ...stuck, place: NEXT_STEP_PLACE };
    const toBeReady = required && step === 'decide';
    if (step) return { text: BEFORE_TEXT[toBeReady ? 'decideRequired' : step], tone: 'info', why: message, place: NEXT_STEP_PLACE };
    if (state === 'waiting' && required && host.ipv4 && newServerComes(host)) return newcomer(host, message);
    if (isNotAcquired(state)) return { text: ACQUISITION_LABEL[state], tone: ACQUISITION_TONE[state], why: message, place: ACQUISITION_PLACE };
  }
  const ready = host.rescue?.state === 'Ready';
  if (rescue && !ready) return rescue;
  const disks = diskWords(host);
  return rescue && disks ? { ...disks, text: `in the rescue system: ${disks.text}` } : (disks ?? rescue ?? ownSystemWords(host));
}

/**
 * What meshi says of a server that waits in the rescue system, or is to;
 * nothing of an archived or missing one, which it does not look at.
 */
function rescueWords(host: Waiting): PhaseWords | null {
  const { phase, rescue, disks } = host;
  if (!rescue || phase === 'Archived' || phase === 'Missing') return null;
  const words = (text: string, tone: Tone, why = rescue.message): PhaseWords => ({ text, tone, why, place: RESCUE_PLACE });
  switch (rescue.state) {
    case 'Moving': {
      const place = placeInLine(host);
      if (movesBack(host)) return words(place ? `restarted, waits to be moved back: ${place}` : 'restarted, moving back to the rescue system', 'accent');
      if (movesNewServer(host)) return words(place ? `a new server, waits to move to the rescue system: ${place}` : 'a new server, moving to the rescue system', 'accent');
      return words(place ? `waits to move to the rescue system: ${place}` : 'moving to the rescue system', 'accent');
    }
    case 'NoAnswer':
      return words('does not answer in the rescue system', 'warning');
    case 'Ready':
      // What one person decided for an install of their own frees it for nobody else.
      return phase === 'Available' && ['Decided', 'KeepsData'].includes(disks?.free?.reason ?? '')
        ? words('ready in the rescue system, not free for others', 'info', disks?.free?.message)
        : words('ready in the rescue system', 'info');
  }
  if (phase !== 'Pending' || !rescueRequired(host)) return null;
  // The move needs an address: nothing that a person does there helps.
  if (!host.ipv4) return words('cannot wait in the rescue system', 'warning');
  if (returnUndecided(host)) return words('restarted, not moved back yet', 'info');
  if (newServerComes(host)) return newcomer(host, rescue.message);
  const failed = host.moveFailed ?? '';
  return failed ? words('the move to the rescue system failed', 'warning', failed) : words('not in the rescue system', 'info');
}

/** Whether an acquisition through the rescue system is under way: the server's own system does not run then. */
function beingAcquired({ lastOperation: op }: Waiting): boolean {
  return op?.action === 'acquire-rescue' && stepsActive(op);
}

/** Whether the server has a system of its own to run, as far as meshi knows. */
function hasOwnSystem({ disks }: Waiting): boolean {
  return disks?.word !== 'blank';
}

/** What the server of an Available host does that does not wait in the rescue system: nobody is to take it for ready. */
function ownSystemWords(host: Waiting): PhaseWords | null {
  if (host.phase !== 'Available') return null;
  const place = showsRescuePanel(host) ? RESCUE_PLACE : '';
  const words = (text: string, why = host.rescue?.message ?? ''): PhaseWords => ({ text, tone: 'neutral', why, place });
  if (beingAcquired(host)) return words('being acquired through the rescue system', '');
  if (stillInRescue(host)) return words('in the rescue system, not ready');
  if (rescueUnknown(host)) return words('may be in the rescue system');
  if (host.power === 'off') return words('is off');
  const why = host.rescue?.message || 'Nobody moved it to the rescue system';
  // Nobody was there, and its provider does not say whether it is on.
  if (host.power === 'unknown' && !host.rescue) return words('not in the rescue system', why);
  return words(hasOwnSystem(host) ? 'runs its own system' : 'not in the rescue system', why);
}

/** What Available means on this host: two hosts of that phase differ in it. */
export function availableHelp(host: Waiting): string {
  if (host.rescue?.state === 'Ready') return 'Ready for an install: it waits in the rescue system';
  if (beingAcquired(host)) return 'It is being acquired through the rescue system now';
  if (rescueUnknown(host) || stillInRescue(host)) return 'Free for an install. It does not wait in the rescue system, ready for one';
  if (host.power === 'off') return 'Free for an install. It is off';
  if ((host.power === 'unknown' && !host.rescue) || !hasOwnSystem(host)) return 'Free for an install. It does not wait in the rescue system';
  return 'Free for an install. It runs its own system until then';
}

/** The tone of an Available host whose server does not wait in the rescue system: not that of one that is ready; undefined for every other. */
export function availableTone({ phase, rescue }: Pick<Host, 'phase' | 'rescue'>): Tone | undefined {
  return phase === 'Available' && rescue?.state !== 'Ready' ? 'neutral' : undefined;
}

/** What a host's disks have it wait for. */
function diskWords(host: Waiting): PhaseWords | null {
  const { phase, disks } = host;
  if (!disks) return null;
  const words = (text: string, tone: Tone): PhaseWords => ({ text, tone, why: disks.free?.message ?? '', place: DECISION_PLACE });
  if (disks.waits) return words('decide about its disks', 'warning');
  if (phase !== 'Pending' || disks.free?.status === 'True') return null;
  // Decided, and still for nobody else.
  if (disks.free?.reason === 'KeepsData') {
    if (!cannotKeepThere(host)) return words('its data is to be kept', 'neutral');
    // What a person does then is on the server's way out of there. Of one that is
    // ready there the words before these say where it is.
    const there = host.rescue?.state === 'Ready' ? 'there' : 'in the rescue system';
    return { ...words(`no install ${there} keeps its data`, 'warning'), place: RESCUE_PLACE };
  }
  if (disks.free?.reason === 'Decided') return words('decided, not free for others', 'neutral');
  return disks.gate || disks.way === 'keep' ? words('decide about its disks', 'warning') : null;
}
