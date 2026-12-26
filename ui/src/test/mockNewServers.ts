// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

/**
 * New servers that meshi moves to the ISP's rescue system by itself, for the mock
 * API (mockApi.ts): what a host says of one, the move that meshi asks for, and
 * what ends all that.
 */
import type { Account, AccountRescue, Host, HostDetail, HostDisks, Operation } from '../api/types';
import { decidedByRule } from '../lib/decision';
import { isNewServer } from '../lib/newServers';
import { looked, ONE_STEP } from './fixtures';
import { mockDecision, mockPlan, noteDisks } from './mockDisks';
import { rescueThen } from './mockRescue';

interface Fleet {
  hosts: HostDetail[];
  accounts: Account[];
  disks: Record<string, HostDisks>;
  operationRequests: Record<string, Operation>;
}

const keyOf = (h: Pick<Host, 'namespace' | 'name'>) => `${h.namespace}/${h.name}`;

/** As v1alpha1.RescueState of a new server: before the move is asked for, while it waits, and while it runs. */
const SAYS = {
  comes: 'a new server: meshi moves it there by itself',
  waits: 'a new server: meshi moves it there by itself, and the move waits for its turn',
  runs: 'a new server: meshi restarts it into the rescue system',
  left: 'a new server that meshi left to a person: ',
};

/** What the host says of the move of a new server by its request, or by its operation once that runs. */
export const newMoveSays = (op: Operation) => SAYS[op.state === 'Pending' ? 'waits' : 'runs'];

function notes(h: HostDetail, message: string, at: string) {
  h.history = [...h.history, { time: at, type: 'NewServer', phase: '', action: '', state: '', operationID: '', by: '', message }];
}

/** As a sync that finds a new server in an account that has meshi take those: nobody has logged in to it yet. */
export function cameNew(h: HostDetail, at = '2026-12-12T09:50:00Z') {
  h.phase = 'Pending';
  h.acquisition = { state: 'waiting', message: 'meshi has not logged in to the server yet', arrival: 'New', arrivalMessage: '' };
  h.rescue = { state: 'NotThere', message: SAYS.comes, runs: '', since: null, readyAt: null, by: '', clean: null };
  h.conditions = [
    ...h.conditions.filter((c) => c.type !== 'InRescue'),
    { type: 'InRescue', status: 'False', reason: 'NotThere', message: SAYS.comes, lastTransitionTime: at },
  ];
  notes(h, 'a new server: meshi moves it to the rescue system by itself, once its system proves that it is new', at);
}

/**
 * As the acquisition that proves it, and what follows: the account's rule decides
 * that its fresh system may be erased, and meshi asks for the move. The request
 * waits in the host's annotation, as any other.
 */
export function provedNew(state: Fleet, h: HostDetail, at = '2026-12-12T09:52:00Z'): Operation {
  if (!isNewServer(h)) cameNew(h, at);
  const { summary, answer } = looked('old-system');
  h.disks = { ...summary, gate: true };
  const wish = { way: 'erase' as const, allow: 'listed' as const };
  const decision = mockDecision(mockPlan(h, answer, wish), wish, 'meshi', true, '', 'Policy', Date.parse(at));
  const kept: HostDisks = { ...answer, resourceVersion: '7', decision: { ...decision, policy: 'newServers' } };
  state.disks[keyOf(h)] = kept;
  noteDisks(h, kept);
  h.acquisition = { state: 'acquired', message: '', arrival: 'New', arrivalMessage: '' };
  const op: Operation = {
    ...ONE_STEP, id: 'newserver00001', action: 'acquire-rescue', state: 'Pending', message: '', requestedBy: 'meshi', reason: 'new server',
    requestedAt: at, startedAt: null, finishedAt: null,
  };
  rescueThen.set(op, 'wait');
  state.operationRequests[keyOf(h)] = op;
  return op;
}

/** As the host controller once something says that a new server is somebody's, or none: the decision of the account's rule goes with it. */
export function leftToPerson(state: Fleet, h: HostDetail, why: string, at = new Date().toISOString()) {
  if (!isNewServer(h)) return;
  h.acquisition = { ...h.acquisition, arrival: 'Before', arrivalMessage: why };
  if (h.acquisition.state === 'waiting') {
    h.acquisition.message = `a new server that meshi leaves to a person: ${why}; look at it, then take it or leave it alone`;
  }
  if (h.rescue?.state === 'NotThere') h.rescue = { ...h.rescue, message: SAYS.left + why };
  notes(h, `a new server that meshi leaves to a person: ${why}`, at);
  const kept = state.disks[keyOf(h)];
  if (kept?.decision && decidedByRule(kept.decision)) kept.decision = null;
  if (kept) noteDisks(h, kept);
}

/** The setting for new servers of an account, as the API shows it: it knows its servers since at. */
export const takesNewSince = (at: string | null): Partial<AccountRescue> => ({ required: true, newServers: true, newSince: at });
