// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Many servers made ready for an install at once (docs/hosts.md, "Many servers
// at once"): which of a selection can be moved to the rescue system, and why
// the others are not; what each request carries; and how long the queue of an
// account's moves is. Each move is a request of its own, with its host's name.

import type { ApiClient } from '../api/client';
import { ApiError, errorMessage } from '../api/client';
import type { Account, AcquireRescueParams, DiskDecisionRequest, Host, Operation } from '../api/types';
import { knownDisks, pastKeep } from './diskAnswers';
import { plural } from './format';
import { heldText } from './hold';
import { beforeStep } from './phaseWords';
import { busyProblem } from './power';
import { rescueProblem } from './rescue';
import { movesText, movesWithOneSync, neverMoves, noMovesText, readyForOldKey, rescueOf } from './rescueSetting';
import { newServerComes, newServerOff } from './newServers';
import { ownMoveWaits, returnWaits } from './returns';
import { resetAsk } from './shutdown';
import { isOperationActive } from './status';
import { settleAll } from './util';
import { cannotKeepThere, decidesThen, keepsDataText, movesToRescue, placeInLine, rescueRequired, shutsDownFor, stillInRescue, whyNotKept, whyNotThere } from './waiting';

/** What the person may do in a host's namespace. */
export interface MayMove {
  operate: boolean;
  update: boolean;
  /** accounts.write: a setting of the account may be in the way. */
  writeAccount: boolean;
}

/**
 * Whether somebody decided that data on the host's disks is to be kept. No request
 * for many servers allows the hard reset of such a one, nor changes that decision.
 */
export function keptHere({ disks }: Pick<Host, 'disks'>): boolean {
  return knownDisks(disks) === 'keeps';
}

/** Why a host of a selection is not moved to the rescue system, in a sentence without its full stop; '' for one that can be. */
export function notMoved(host: Host, account: Account | undefined, may: MayMove, now?: number): string {
  if (!may.operate || !may.update) return `You may not move it: that needs ${may.operate ? 'hosts.update' : may.update ? 'hosts.operate' : 'hosts.operate and hosts.update'}`;
  if (host.phase === 'Archived') return 'It is archived';
  // One host at a time, as somebody has to know what runs there.
  if (host.hold?.reason === 'Install') return `${heldText(host, now)}. Release it, or make it ready on its own page`;
  const problem = rescueProblem(host, account, may.writeAccount);
  if (problem) return problem;
  // Nobody has to ask for that, unless it is off. Whoever wants it there sooner does so on its own page, where its disks are.
  if (newServerComes(host) && !newServerOff(host)) return 'It is a new server, and meshi moves it there by itself';
  // One that meshi asked for by itself is no person's: this one takes its place.
  if (movesToRescue(host) && !ownMoveWaits(host)) {
    const place = placeInLine(host);
    return place ? `It waits for its turn to move there already: ${place}` : 'It is on its way there already';
  }
  // Somebody wanted its data: no answer for many servers replaces that.
  const kept = pastKeep(host.disks);
  if (kept) return `${kept}: decide about its disks on its own page`;
  if (keptHere(host) && resetAsk(host, false) === 'must') {
    return 'Its data is to be kept, and the ISP does not say whether it is on: only a reset would move it, and none is allowed for it here. Make it ready on its own page';
  }
  const busy = busyProblem(host, true);
  if (busy) return busy;
  if (account?.paused) return 'Its account is paused: no move starts there';
  if (host.rescue?.state === 'Ready' && !readyForOldKey(host, account)) {
    const then =
      rescueRequired(host) && decidesThen(host) === 'yes'
        ? '. Somebody is to decide about its disks, on its own page'
        : cannotKeepThere(host)
          ? '. No install there keeps its data: its own page says what to do'
          : '';
    return `It waits there already${then}`;
  }
  return account && neverMoves(account) ? noMovesText(account) : '';
}

/** What a person should know of a host before its server restarts, beside its disks: each a sentence without its full stop. */
export function hostNotes(host: Host): string[] {
  return [
    returnWaits(host) ? 'It restarted while it waited there. This takes the place of the move back that meshi asked for by itself' : '',
    beforeStep(host) === 'look' ? 'It was there before meshi, and nobody has looked at it' : '',
    host.moveFailed ? `Its last move there failed: ${host.moveFailed.replace(/\.$/, '')}` : '',
    host.maintenance ? 'It is in maintenance' : '',
    ...keepsNotes(host),
  ].filter(Boolean);
}

/**
 * Whether a server whose data is to be kept has to run from its disks once more
 * before an install that keeps it, also after a move there: it is off, or in a
 * rescue system already, and its old system is not known to have shut down before.
 */
function runsFirst(host: Host): boolean {
  if (host.power === 'off') return true;
  // (after an install that failed while it wrote the condition says something else)
  return stillInRescue(host) && (host.rescue?.clean !== true || whyNotKept(host.disks?.free?.message) !== whyNotThere(host));
}

/**
 * Of a server whose data is to be kept: whether an install that keeps it can start
 * there after the move, and that this one is never reset for it.
 */
function keepsNotes(host: Host): string[] {
  if (!keptHere(host)) return [];
  const mayRun = resetAsk(host, false) !== 'none';
  if (host.disks?.way !== 'keep') {
    return ['Some of its data is to be kept', mayRun ? 'It is not reset, whatever is allowed for the others: what it has not written yet would be lost' : ''];
  }
  const cannot = runsFirst(host);
  return [
    cannot || host.rescue?.state === 'NoAnswer'
      ? keepsDataText(host).replace(/\.$/, '')
      : `Its data is to be kept: an install can start there after the move${mayRun ? `, if ${shutsDownFor(host)}` : ''}`,
    cannot && rescueRequired(host) ? 'Its host stays Pending until then' : '',
    mayRun ? 'It is not reset, whatever is allowed for the others: after a reset no install that keeps its data could start there' : '',
  ];
}

/**
 * That servers wait there and their hosts are still Pending, as their account
 * wants somebody to decide about their disks too, and nobody has: n of them for
 * certain, and unseen more unless meshi finds their disks empty. '' for none.
 */
export function pendingThenText(n: number, unseen: number): string {
  const until = (one: boolean) => `Pending in the rescue system until somebody decides about ${one ? 'its disks, on its own page' : 'the disks of each, on its own page'}`;
  const stay = (k: number) => plural(k, 'host stays', 'hosts stay');
  if (n === 0) return unseen === 0 ? '' : `${stay(unseen)} ${until(unseen === 1)}, unless ${unseen === 1 ? 'its' : 'the'} disks are empty.`;
  return `${stay(n)} ${until(n === 1)}.${unseen > 0 ? ` So ${unseen === 1 ? 'does 1' : `do ${unseen}`} that nobody has looked at, unless the disks are empty.` : ''}`;
}

/** Whether a move of the host waits for its turn: it can be withdrawn, and the server stays as it is. */
export function moveWaits({ lastOperation: op }: Pick<Host, 'lastOperation'>): boolean {
  return op?.action === 'acquire-rescue' && op.state === 'Pending';
}

/** How many servers of an account meshi moves at a time (MaxMovesAtOnce in internal/controller/move_queue.go). */
export const MOVES_AT_ONCE = 3;

/**
 * How many moves of an account wait or run now that come before those that
 * somebody asks for next. Those that meshi asked for by itself, and that have not
 * started, come after them.
 */
export function movesNow(hosts: Host[], account: Pick<Account, 'namespace' | 'name'>): number {
  return hosts.filter(
    (h) =>
      h.namespace === account.namespace &&
      h.account === account.name &&
      h.lastOperation?.action === 'acquire-rescue' &&
      isOperationActive(h.lastOperation.state) &&
      !ownMoveWaits(h),
  ).length;
}

/**
 * How fast n servers of an account are moved, with so many moves of it before
 * them. What it says of the time is about when the last of them starts: how long
 * a server takes to shut down nobody knows.
 */
export function queueText(account: Account, n: number, before: number): string {
  const first = before > 0 ? ` ${plural(before, 'move')} of the account ${before === 1 ? 'is' : 'are'} before ${n === 1 ? 'it' : 'them'}.` : '';
  const { movesAnHour } = rescueOf(account);
  const limit = movesText(account);
  if (movesAnHour === 0 && limit) return neverMoves(account) ? limit : `${limit} Until then ${n === 1 ? 'its move waits' : 'the moves wait'}.${first}`;
  const all = n + before;
  const three = `meshi moves at most ${MOVES_AT_ONCE} servers of an account at a time, and each takes some minutes.`;
  if (movesAnHour === null || !limit) {
    const rounds = Math.ceil(all / MOVES_AT_ONCE);
    return `${three}${first}${rounds > 1 ? ` All of them take about ${rounds} times as long as one.` : ''}`;
  }
  const hours = hoursToLast(all, movesAnHour);
  const last = hours > 0 ? ` The last of them starts in about ${plural(hours, 'hour')}, if no other move began in the last hour.` : '';
  return `${three} ${limit}${first}${last}`;
}

/** In about how many hours the last of so many moves starts. */
function hoursToLast(moves: number, anHour: number): number {
  return Math.floor((moves - 1) / anHour);
}

/**
 * How many moves an hour the account would allow if it synced once an hour, where
 * its syncs are what makes n servers wait for hours, or for good; 0 where a longer
 * interval helps nothing.
 */
export function fasterWithOneSync(account: Account, n: number, before: number): number {
  const { movesAnHour } = rescueOf(account);
  if (movesAnHour === null || (movesAnHour > 0 && hoursToLast(n + before, movesAnHour) < 2)) return 0;
  const best = movesWithOneSync(account);
  return best > movesAnHour ? best : 0;
}

/** What is asked for one server: the decision that the person saw, where one is made, and then the move. */
export interface Move {
  host: Host;
  decision: Omit<DiskDecisionRequest, 'confirm'> | null;
  params: AcquireRescueParams;
}

/** How that went, or where it is. */
export type MoveOutcome =
  | { state: 'waits' | 'asking' | 'notAsked' | 'withdrawn' }
  /** note is why it could not be withdrawn, where somebody tried. */
  | { state: 'asked'; operation: Operation; note?: string }
  | {
      state: 'refused';
      why: string;
      /** The decision about its disks was saved, and holds. */
      decided: boolean;
      /** No good answer came to the one or the other request: nobody knows whether the API took it. '' where it refused. */
      unsure: '' | 'decision' | 'move';
    };

/** Whether an error says that nothing was done: an answer that never came, or an error of the API's own, does not. */
export function refusedFor(err: unknown): boolean {
  return err instanceof ApiError && err.status >= 400 && err.status < 500;
}

/** Whether the next request fails as well: the API is out of reach, or the person is signed out. */
function endsAll(err: unknown): boolean {
  return err instanceof ApiError && (err.status === 0 || err.status === 401);
}

/** What to say of an error of one request, the decision or the move, for one server: what holds then. decided says that the decision was saved. */
export function refusalText(err: unknown, request: 'decision' | 'move', decided = false): string {
  const held = decided ? ' What you decided about its disks is saved, and holds.' : '';
  if (refusedFor(err)) return `It was refused: ${errorMessage(err)}.${held || ' Nothing was changed.'}`;
  const may = request === 'decision' ? ' It may be saved all the same. The server was not asked to move.' : ' The server may move all the same.';
  return `No good answer came: ${errorMessage(err)}.${held}${may} Look at the host before you ask again.`;
}

/**
 * Asks for the moves, a few hosts at once: for each the decision about its disks
 * where there is one, and once that is saved its move. Each request has its own
 * host's name as its confirmation. A host whose decision is refused is not moved.
 * Nothing is asked again by itself. stopped is asked before each host.
 */
export async function askForMoves(
  api: Pick<ApiClient, 'saveDiskDecision' | 'hostAction'>,
  moves: Move[],
  { onOutcome, stopped }: { onOutcome: (host: Host, outcome: MoveOutcome) => void; stopped: () => boolean },
): Promise<void> {
  let ended = false;
  await settleAll(
    moves,
    async ({ host, decision, params }) => {
      if (ended || stopped()) {
        onOutcome(host, { state: 'notAsked' });
        return;
      }
      onOutcome(host, { state: 'asking' });
      let decided = false;
      try {
        if (decision) {
          await api.saveDiskDecision(host.namespace, host.name, { ...decision, confirm: host.name });
          decided = true;
        }
        const { operation } = await api.hostAction(host.namespace, host.name, { action: 'acquire-rescue', confirm: host.name, params: { ...params } });
        onOutcome(host, { state: 'asked', operation });
      } catch (err) {
        ended ||= endsAll(err);
        const request = decision && !decided ? 'decision' : 'move';
        onOutcome(host, { state: 'refused', why: refusalText(err, request, decided), decided, unsure: refusedFor(err) ? '' : request });
      }
    },
    MOVES_AT_ONCE,
  );
}

/**
 * How it went with one server, by what its host says now: a move whose request
 * got no answer may be there all the same, asked for by the same person since.
 */
export function outcomeNow(outcome: MoveOutcome, before: Host, now: Host, me: string): MoveOutcome {
  const op = now.lastOperation;
  if (outcome.state !== 'refused' || outcome.unsure !== 'move' || !op) return outcome;
  const taken = op.action === 'acquire-rescue' && op.id !== before.lastOperation?.id && op.requestedBy === me;
  return taken ? { state: 'asked', operation: op } : outcome;
}

/** What ?dialog= of the hosts page says to select the hosts of the filters and open the dialog for them. */
export const MAKE_READY_DIALOG = 'make-ready';

/** The filters of the Pending hosts whose servers neither wait in the rescue system nor move there. */
export const NOT_THERE = { phase: ['Pending'], rescue: ['NotThere', 'NoAnswer'] };

/** The hosts page with such hosts of an account selected, and the dialog open. */
export function makeReadyPath({ namespace, account }: { namespace?: string; account: string }): string {
  const query = [
    ...(namespace ? [`namespace=${encodeURIComponent(namespace)}`] : []),
    `account=${encodeURIComponent(account)}`,
    `phase=${NOT_THERE.phase.join(',')}`,
    `rescue=${NOT_THERE.rescue.join(',')}`,
    `dialog=${MAKE_READY_DIALOG}`,
  ];
  return `/?${query.join('&')}`;
}
