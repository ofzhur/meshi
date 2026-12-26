// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// What may happen to a server's disks at a later install, asked before the
// server moves to the rescue system (docs/hosts.md, "Saying it before the
// move"). The answers are ways of the decision about the disks (decision.ts):
// what the last look found, or what may be lost without a look. The API takes
// the latter only for a server that nobody looked at.

import type { DisksSummary, DiskWish, Host, HostDisks } from '../api/types';
import { blindWish, decisionWay } from './decision';
import { holdDay, holderText } from './hold';

export type DiskAnswer = 'ask' | 'seen' | 'oldSystem' | 'anything';

export const DISK_ANSWERS: { answer: DiskAnswer; label: string }[] = [
  { answer: 'ask', label: 'Ask me after the look in the rescue system' },
  { answer: 'seen', label: 'What the last look found may be erased' },
  { answer: 'oldSystem', label: 'An old system may be erased. Ask me about anything else' },
  { answer: 'anything', label: 'Whatever is on them may be erased' },
];

/** What is erased of a server that was looked at: everything that the look lists. A volume of the provider stays. */
export const SEEN: DiskWish = { way: 'erase', allow: 'listed', volumes: [] };

/**
 * What is known of a server's disks before the question: somebody decided
 * already, and that holds (decided), or its data is to be kept (keeps); they
 * look empty (blank), have an old system only, data, or something that nobody
 * can tell (unsure); or nobody looked (unseen).
 */
export type KnownDisks = 'decided' | 'keeps' | 'blank' | 'oldSystem' | 'data' | 'unsure' | 'unseen';

/** The reasons of the condition DisksFree while a decision holds. */
const HOLDS = ['Decided', 'Freed', 'KeepsData'];

/** The same from what a host says of its disks. */
export function knownDisks(disks: Pick<DisksSummary, 'word' | 'free'> | null): KnownDisks {
  const reason = disks?.free?.reason ?? '';
  if (HOLDS.includes(reason)) return reason === 'KeepsData' ? 'keeps' : 'decided';
  switch (disks?.word) {
    case 'blank':
      return 'blank';
    case 'old-system':
      return 'oldSystem';
    case 'has-data':
      return 'data';
    case 'cannot-tell':
      return 'unsure';
  }
  return 'unseen';
}

/** What a host says of its disks before anything was found or decided. */
const NOTHING: DisksSummary = {
  word: 'not-looked', sentence: '', count: 0, size: 0, at: null, from: '', shape: '', reason: '', decision: 'None', way: '', by: '', decidedAt: null, gate: false, free: null, waits: false,
};

/**
 * A host with what GET …/disks says of its disks, undefined until that is read.
 * That has a look and a decision at once. The host has them only when the host
 * controller wrote them, and this page heard of it: whoever goes by the host
 * alone may replace a decision that somebody made a moment ago. A look that the
 * host tells of and the API cannot read stays: without its list nothing can be
 * decided from it, and nobody is to think that no one looked.
 */
export function withDisks<H extends Host>(host: H, answer: HostDisks | undefined): H {
  if (!answer || !(host.disks || answer.survey || answer.decision)) return host;
  const { survey, decision, condition } = answer;
  return {
    ...host,
    disks: {
      ...(host.disks ?? NOTHING),
      ...(survey ? { word: survey.word, sentence: survey.sentence, at: survey.at, from: survey.from } : {}),
      way: decision?.way ?? '',
      by: decision?.by ?? '',
      decidedAt: decision?.at ?? null,
      free: condition,
    },
  };
}

/** Whose decision does not hold any more, when it was made, what it was, and why it does not hold. */
function noLonger(by: string, at: string | null, way: string, why: string): string {
  const day = holdDay(at);
  return `${holderText(by)} decided${day && ` on ${day}`}: ${way}. That does not hold any more${why && ` (${why})`}`;
}

/**
 * What to say of a decision that is there and does not hold any more, as the
 * disks changed since for one: an answer replaces it, so whoever gives one reads
 * it first. '' where there is none, or one that holds. holdsOn says whether the
 * decision of the account's rule outlasts a move there (ruleHoldsOn).
 */
export function pastDecision({ decision: d, condition }: Pick<HostDisks, 'decision' | 'condition'>, holdsOn = false): string {
  if (d?.problem) return `There is a decision about its disks that cannot be read (${d.problem})`;
  if (!d || HOLDS.includes(condition?.reason ?? '')) return '';
  if (condition?.reason === 'Policy') {
    return `The account's rule for new servers says that they may be erased. That ${holdsOn ? 'holds as long as the server waits in the rescue system' : 'ends as soon as somebody moves the server'}`;
  }
  return noLonger(d.by, d.at, decisionWay(d), condition?.message ?? '');
}

/**
 * The same from what a host says of its disks, of a decision to keep the data
 * alone: an answer for many servers is not to replace that one.
 */
export function pastKeep(disks: DisksSummary | null): string {
  if (disks?.way !== 'keep' || HOLDS.includes(disks.free?.reason ?? '')) return '';
  return noLonger(disks.by, disks.decidedAt, decisionWay({ way: 'keep', allow: 'listed' }), disks.free?.message ?? '');
}

/** Whether there is something to ask about the disks: a decision that holds stays, and empty ones need none. */
export function asksAboutDisks(disks: KnownDisks): boolean {
  return !['decided', 'keeps', 'blank'].includes(disks);
}

/** What an answer comes to for one server. */
export interface AnswerHere {
  /** What is decided; null where nothing is, and somebody is asked after the look in the rescue system. */
  wish: DiskWish | null;
  /** Why the answer does not hold for this server as it stands; '' where it does. */
  but: string;
}

/** What an answer comes to for a server of which that is known. */
export function answerHere(disks: KnownDisks, answer: DiskAnswer): AnswerHere {
  const unseen = disks === 'unseen';
  switch (asksAboutDisks(disks) ? answer : 'ask') {
    case 'seen':
      return unseen ? { wish: null, but: 'Nobody has looked at its disks yet' } : { wish: SEEN, but: '' };
    case 'oldSystem':
      if (unseen) return { wish: blindWish('ifOldSystem'), but: '' };
      if (disks === 'oldSystem') return { wish: SEEN, but: '' };
      return { wish: null, but: disks === 'data' ? 'The last look found more than an old system' : 'The last look could not tell what is on them' };
    case 'anything':
      return unseen ? { wish: blindWish('anything'), but: '' } : { wish: SEEN, but: 'Its disks were looked at: what that look found may be erased, and no more' };
  }
  return { wish: null, but: '' };
}

/** What a wish decides, as the page about the disks says it of a decision: "Without a look, whatever is on it may be lost". */
export function wishText({ way, allow }: DiskWish): string {
  const text = decisionWay({ way, allow: allow || 'listed' });
  return text.charAt(0).toUpperCase() + text.slice(1);
}
