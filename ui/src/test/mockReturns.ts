// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

/**
 * A server that restarted while it waited in the ISP's rescue system, and that
 * meshi moves back by itself, for the mock API (mockApi.ts).
 */
import type { AccountAcquisition, AcquisitionInput, HostDetail, HostRescue, Operation } from '../api/types';
import { isNewServerMove } from '../lib/newServers';
import { isOwnMove } from '../lib/returns';
import { ONE_STEP } from './fixtures';
import { newMoveSays } from './mockNewServers';
import { rescueThen } from './mockRescue';

const RUNS = 'it restarted: its own system runs again';

/** As v1alpha1.RescueState of a server that meshi moves back: while that waits, and while it runs. */
const MOVES = {
  waits: 'it restarted, and its own system runs again: meshi moves it back, and the move waits for its turn',
  runs: 'it restarted, and its own system ran again: meshi moves it back to the rescue system',
};

/** What the host says of a move by its request, or by its operation once that runs. */
export function moveSays(op: Operation, words: string): string {
  if (isNewServerMove(op)) return newMoveSays(op);
  return isOwnMove(op) ? MOVES[op.state === 'Pending' ? 'waits' : 'runs'] : words;
}

/**
 * As the loop that looks at the servers that wait: this one runs its old system
 * again since at, and meshi asks for the move back. The request waits in the host's
 * annotation, as any other.
 */
export function restartedAt(state: { operationRequests: Record<string, Operation> }, h: HostDetail, at: string, r: Partial<HostRescue> = {}): Operation {
  h.rescue = { state: 'NotThere', message: RUNS, runs: '', since: at, readyAt: at, by: '', clean: null, returns: [], ...r };
  const op: Operation = {
    ...ONE_STEP, id: 'return00000001', action: 'acquire-rescue', state: 'Pending', message: '', requestedBy: 'meshi', reason: 'restarted',
    requestedAt: at, startedAt: null, finishedAt: null,
  };
  rescueThen.set(op, 'wait');
  state.operationRequests[`${h.namespace}/${h.name}`] = op;
  return op;
}

const TAKES_PLACE: Operation['action'][] = ['acquire-rescue', 'install', 'power-on', 'power-off', 'power-off-hard', 'reboot', 'reset'];

/** As the API's takesOwnsPlace and underWay: whether what waits on a host stands in the way of an action. */
export function standsInTheWay(waiting: Operation | undefined, action: Operation['action']): waiting is Operation {
  if (!waiting) return false;
  const own = isOwnMove(waiting) && waiting.state === 'Pending';
  return !own || !(TAKES_PLACE.includes(action) || action === 'hold' || action === 'release');
}

/** As the API's requiredByDefault: a new account that does not say whether its servers are to wait has them wait, where it has a key. */
export function withDefault(acquisition: AccountAcquisition | null, input: AcquisitionInput | null | undefined, hasKey: boolean): AccountAcquisition | null {
  const answered = input?.rescue === null || input?.rescue?.required !== undefined;
  if (!acquisition?.enabled || !acquisition.rescue || answered || !hasKey) return acquisition;
  return { ...acquisition, rescue: { ...acquisition.rescue, required: true, answered: true } };
}
