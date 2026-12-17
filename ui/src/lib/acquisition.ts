// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Acquisition: meshi examines a server before its host is Available
// (docs/hosts.md, "Acquisition").

import type { Tone } from '../components/ui/tones';
import { NOT_ACQUIRED, type AcquisitionCheck, type AcquisitionState, type Host, type NotAcquired } from '../api/types';

/** The states as the UI names them; those that keep a host Pending stand next to its phase. */
export const ACQUISITION_LABEL: Record<AcquisitionState, string> = {
  waiting: 'waiting for acquisition',
  inProgress: 'acquiring',
  failed: 'acquisition failed',
  ruledOut: 'ruled out',
  acquired: 'acquired',
  overridden: 'accepted',
  grandfathered: 'Available before',
  notRequired: 'not required',
};

export const ACQUISITION_TONE: Record<AcquisitionState, Tone> = {
  waiting: 'info',
  inProgress: 'accent',
  failed: 'warning',
  ruledOut: 'danger',
  acquired: 'success',
  overridden: 'violet',
  grandfathered: 'neutral',
  notRequired: 'neutral',
};

/** The name of a state, also of one a later meshi adds; '' for a host without one. */
export function acquisitionLabel(state: string): string {
  return ACQUISITION_LABEL[state as AcquisitionState] ?? state;
}

/** Whether a state keeps a host from being Available. */
export function isNotAcquired(state: string): state is NotAcquired {
  return (NOT_ACQUIRED as readonly string[]).includes(state);
}

/**
 * Whether a host counts as not acquired, in the summary and on its
 * account: archived and Missing hosts are kept by something else.
 */
export function countsNotAcquired(host: Pick<Host, 'acquisition' | 'phase'>): boolean {
  return isNotAcquired(host.acquisition.state) && host.phase !== 'Archived' && host.phase !== 'Missing';
}

/** Whether a person may accept the host as it is: it waits for its acquisition, failed it or is ruled out. */
export function isAcceptable(state: string): boolean {
  return isNotAcquired(state) && state !== 'inProgress';
}

/** Whether an acquisition that finds something wrong takes a host out that counts as in order now. */
export function mayBeRuledOut(state: string): boolean {
  // With the account's acquisition off an acquisition only records what it finds.
  return state !== '' && state !== 'notRequired' && !isNotAcquired(state);
}

/** The query that lists the hosts not acquired: of one account, or all. */
export function notAcquiredQuery(filter: { namespace?: string; account?: string }): string {
  const parts = [
    filter.namespace ? `namespace=${encodeURIComponent(filter.namespace)}` : '',
    filter.account ? `account=${encodeURIComponent(filter.account)}` : '',
    `acquisition=${NOT_ACQUIRED.join(',')}`,
  ];
  return `/?${parts.filter(Boolean).join('&')}`;
}

/** What each check looks at. */
const CHECK_LABEL: Record<string, string> = {
  diskHealth: "The disks' health",
  diskCount: 'The number of disks',
  memory: 'The memory',
};

/** A check's name, also of one a later meshi adds. */
export function checkLabel(name: string): string {
  return CHECK_LABEL[name] ?? name;
}

export const CHECK_RESULT: Record<AcquisitionCheck['result'], { label: string; tone: Tone }> = {
  passed: { label: 'passed', tone: 'success' },
  failed: { label: 'failed', tone: 'danger' },
  notChecked: { label: 'not checked', tone: 'neutral' },
};

/** The longest note of an accept, in bytes (UTF-8). */
export const MAX_ACCEPT_NOTE = 256;

/** How many bytes of UTF-8 a text is. */
export function byteLength(text: string): number {
  return new TextEncoder().encode(text).length;
}

/** Problems of the note of an accept, as the API words them; null for none. */
export function checkAcceptNote(note: string): string | null {
  const v = note.trim();
  if (!v) return 'say why the host is accepted';
  if (byteLength(v) > MAX_ACCEPT_NOTE) return `is longer than ${MAX_ACCEPT_NOTE} bytes`;
  // eslint-disable-next-line no-control-regex
  if (/[\u0000-\u001f\u007f-\u009f]/.test(v)) return 'must be one line of text';
  return null;
}
