// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Held hosts: nothing is installed on them and no cluster claims them
// until someone releases them (docs/hosts.md, "Held hosts and release").
// The sentences are the API's (api/v1alpha1/hold.go).

import type { Host, HostHold, LivePhase } from '../api/types';
import { byteLength } from './acquisition';
import { hostTitle } from './host';
import { phaseWords } from './phaseWords';
import { rescueRequired } from './waiting';

const MONTHS = ['Jan', 'Feb', 'Mar', 'Apr', 'May', 'Jun', 'Jul', 'Aug', 'Sep', 'Oct', 'Nov', 'Dec'];

/** Who holds a host, in a sentence: a user without the "user:" of the principal's name, "someone" for nobody. */
export function holderText(by: string): string {
  return by.replace(/^user:/, '') || 'someone';
}

/** The UTC day of a hold: "17 Dec", with the year when it is not the year of now; "" when the hold names none. */
export function holdDay(at: string | null, now: number = Date.now()): string {
  const d = new Date(at ?? '');
  if (Number.isNaN(d.getTime())) return '';
  const day = `${d.getUTCDate()} ${MONTHS[d.getUTCMonth()] ?? ''}`;
  return d.getUTCFullYear() === new Date(now).getUTCFullYear() ? day : `${day} ${d.getUTCFullYear()}`;
}

/** A hold next to its badge: "bob, 17 Dec: it is in use". */
export function holdLine(hold: HostHold, now?: number): string {
  const who = [holderText(hold.by), holdDay(hold.at, now)].filter(Boolean).join(', ');
  const why = hold.reason === 'InUse' ? 'it is in use' : hold.reason === 'Install' ? 'held after an install' : hold.reason === 'GivenBack' ? 'given back by a cluster' : hold.reason;
  return `${who}: ${why}`;
}

/**
 * Who holds a host, since when and why, as the API says it: "bob left
 * ax41-05 alone on 17 Dec: it is in use"; "" for a host that is not held.
 */
export function heldText(host: Pick<Host, 'name' | 'serverName' | 'hold'>, now?: number): string {
  const { hold } = host;
  if (!hold) return '';
  const who = holderText(hold.by);
  const day = holdDay(hold.at, now);
  switch (hold.reason) {
    case 'InUse':
      return `${who} left ${hostTitle(host)} alone${day && ` on ${day}`}: it is in use`;
    case 'Install':
      return `${hostTitle(host)} is held after an install by ${who}`;
    case 'GivenBack':
      return `${hostTitle(host)} was given back${day && ` on ${day}`}, and is held: ${hold.note}`;
  }
  return `${hostTitle(host)} is held by ${who}${day && ` since ${day}`} (${hold.reason})`;
}

/** Why a held host is not archived or deleted, as the API refuses it; undefined for one that is not held. */
export function heldRefusal(host: Pick<Host, 'name' | 'serverName' | 'hold'>, now?: number): string | undefined {
  if (!host.hold) return undefined;
  return heldText(host, now) + (host.hold.reason === 'InUse' ? '. Release it first' : '; release it first');
}

/** The hold a release ends: 'bob left this server alone on 17 Dec: "runs the old shop"'. */
export function releasedHold(hold: HostHold, now?: number): string {
  const who = holderText(hold.by);
  const day = holdDay(hold.at, now);
  const note = hold.note && `: "${hold.note}"`;
  switch (hold.reason) {
    case 'InUse':
      return `${who} left this server alone${day && ` on ${day}`}${note || ': it is in use'}`;
    case 'Install':
      return `This server is held after an install by ${who}${note}`;
    case 'GivenBack':
      return `A cluster gave this server back${day && ` on ${day}`}${note}`;
  }
  return `This server is held by ${who}${day && ` since ${day}`} (${hold.reason})${note}`;
}

/** What a server does where its host is not Available because of it, by where it is seen from the rescue system. */
const NOT_READY: Record<string, string> = {
  Moving: 'its server is on its way to the rescue system',
  NoAnswer: 'its server does not answer in the rescue system',
  NotThere: 'its server does not wait in the rescue system',
};

/**
 * The phase a held host has once it is released, as ComputePhase, and
 * what keeps it from being Available. A release takes the decision about
 * the disks back, unless it frees them (freeDisks): a host that its disks
 * keep Pending (the gate) stays so where they do not look empty, and so does
 * every host of an account that requires the rescue system, which its server
 * has to wait in too.
 */
export function afterRelease(
  host: Pick<Host, 'phase' | 'removedAt' | 'maintenance' | 'detailsUpdated' | 'acquisition'> &
    Partial<Pick<Host, 'disks' | 'hardware' | 'conditions' | 'rescue'>>,
  freeDisks = false,
): { phase: LivePhase; why: string } {
  if (host.phase === 'Missing' || host.removedAt !== null) return { phase: 'Missing', why: "its account's last listing did not have it" };
  if (host.maintenance) return { phase: 'Maintenance', why: 'it is in maintenance as well' };
  if (!host.detailsUpdated) return { phase: 'Pending', why: 'its details were not read yet' };
  const conditions = host.conditions ?? [];
  const waits = phaseWords({
    ...host,
    phase: 'Pending',
    hold: null,
    hardware: host.hardware ?? null,
    disks: null,
    rescue: null,
    conditions,
    power: 'unknown',
    ipv4: '',
    lastOperation: null,
  });
  if (waits) return { phase: 'Pending', why: waits.text };
  const required = rescueRequired({ conditions });
  const state = host.rescue?.state ?? 'NotThere';
  if (required && state !== 'Ready') return { phase: 'Pending', why: NOT_READY[state] ?? NOT_READY.NotThere ?? '' };
  if ((required || host.disks?.gate) && !freeDisks && host.disks?.word !== 'blank') return { phase: 'Pending', why: 'somebody is to decide what happens to its disks' };
  return { phase: 'Available', why: '' };
}

/** The longest note of a hold, in bytes (UTF-8). */
export const MAX_HOLD_NOTE = 256;

/** Problems of the note of a hold, as the API words them; null for none. The note may be empty. */
export function checkHoldNote(note: string): string | null {
  const v = note.trim();
  // eslint-disable-next-line no-control-regex
  if (/[\u0000-\u001f\u007f-\u009f]/.test(v)) return 'must be text without control characters';
  if (byteLength(v) > MAX_HOLD_NOTE) return `is longer than ${MAX_HOLD_NOTE} bytes`;
  return null;
}
