// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

/**
 * The account's setting for the ISP's rescue system in the mock API
 * (mockApi.ts): what a request makes of it and why one is refused, where the
 * account's servers are, the queue of its moves, and what a sync writes of it on
 * the account's hosts.
 */
import {
  RESCUE_STATES,
  type Account,
  type AccountAcquisition,
  type AccountRescue,
  type AcquisitionInput,
  type HostDetail,
  type HostRescue,
  type Operation,
  type RescueState,
} from '../api/types';
import { stepsActive } from '../lib/status';
import { neverThere } from '../lib/waiting';
import { accountRescue, acquisitionSetting } from './fixtures';
import { apiError } from './mockAuth';
import { newHostKeyRefusal } from './mockInstall';
import { rescueThen, stillInRescue } from './mockRescue';
import { moveSays } from './mockReturns';

interface Fleet {
  hosts: HostDetail[];
  accounts: Account[];
  operationRequests: Record<string, Operation>;
}

const key = (h: Pick<HostDetail, 'namespace' | 'name'>) => `${h.namespace}/${h.name}`;
const hostsOf = (fleet: Fleet, a: Pick<Account, 'namespace' | 'name'>) =>
  fleet.hosts.filter((h) => h.namespace === a.namespace && h.account === a.name);

/** What a request makes of the setting; undefined leaves it as it is, null takes it away. */
export function nextAcquisition(old: AccountAcquisition | null, input: AcquisitionInput | null | undefined): AccountAcquisition | null {
  if (input === undefined) return old;
  if (input === null) return acquisitionSetting();
  const was = old?.rescue ?? accountRescue();
  const { rescue } = input;
  const required = rescue === null ? null : rescue?.required === undefined ? was.required : rescue.required;
  const trust = rescue === null ? false : (rescue?.trustFirstHostKey ?? was.trustFirstHostKey);
  // As the API: it goes off with required, where the request does not name it.
  const newServers = rescue?.newServers ?? (required === true && was.newServers);
  return {
    enabled: input.enabled,
    enabledSince: input.enabled && old?.enabled ? old.enabledSince : null,
    notAcquired: 0,
    rescue: { ...was, required, answered: required !== null, trustFirstHostKey: trust, newServers, newSince: newServers && was.newServers ? was.newSince : null, newProblem: newServers ? was.newProblem : '' },
  };
}

type Settings = Pick<Account, 'type' | 'capabilities' | 'inspection' | 'acquisition'>;

/** As v1alpha1.TrustsFirstHostKey. */
export function trustsFirst(a: Pick<Account, 'inspection' | 'acquisition'>): boolean {
  return (a.inspection?.passwordToNewHostKey ?? false) || (a.acquisition?.rescue?.trustFirstHostKey ?? false);
}

/** As v1alpha1.RescueSettingProblem: what keeps the servers of an account from waiting; '' for nothing. */
export function settingProblem(a: Settings): string {
  const cannot = 'servers cannot wait in the rescue system: ';
  if (a.capabilities.length > 0 && !a.capabilities.includes('rescue')) return `${cannot}${a.type} has no rescue system that meshi can start`;
  if (a.capabilities.length > 0 && !a.capabilities.includes('power')) return `${cannot}${a.type} has no power control`;
  if (!a.inspection?.sshKeySecret) return `${cannot}the account has no SSH key, and the rescue system lets nobody in without one`;
  return a.type === 'hetzner-cloud' && !trustsFirst(a) ? newHostKeyRefusal() : '';
}

/** As the API's requiredLacks. */
function lacks(a: Settings): string {
  if (a.acquisition?.rescue?.required !== true) return '';
  if (!a.acquisition.enabled) return 'needs acquisition.enabled: a host is acquired before it is Available; send required: false to turn both off';
  return settingProblem(a);
}

/** As the API's checkRequired: refuses what an account then requires and its servers cannot do. */
export function requiredRefusal(before: Settings | null, after: Settings, asks: boolean): Response | null {
  const missing = lacks(after);
  if (!missing || (!asks && before && lacks(before) === missing)) return null;
  return apiError(422, 'invalid', `acquisition.rescue.required: ${missing}`);
}

/** As the API's checkNewServers: refuses an account whose new servers meshi would move by itself, and that has them wait nowhere, or by one who may not install. */
export function newServersRefusal(before: Settings | null, after: Settings, mayInstall: () => Response | null): Response | null {
  const takes = (a: Settings | null) => a?.acquisition?.rescue?.newServers === true;
  if (!takes(after)) return null;
  const denied = takes(before) ? null : mayInstall();
  if (denied) return denied;
  if (after.acquisition?.rescue?.required === true) return null;
  return apiError(422, 'invalid', 'acquisition.rescue.newServers: needs acquisition.rescue.required: a new server is moved to wait in the rescue system');
}

/** As the API's checkOldKeyOpens: another key while servers wait in the rescue system needs force. */
export function oldKeyRefusal(fleet: Fleet, a: Account, force: boolean): Response | null {
  const names = hostsOf(fleet, a).filter(stillInRescue).map((h) => h.name).sort();
  if (force || names.length === 0) return null;
  const who = names.slice(0, 5).join(', ') + (names.length > 5 ? ` and ${names.length - 5} more` : '');
  const [wait, they] =
    names.length === 1
      ? [`1 server of meshiaccount ${a.namespace}/${a.name} waits`, 'it goes on letting the old key in as root until it restarts']
      : [`${names.length} servers of meshiaccount ${a.namespace}/${a.name} wait`, 'they go on letting the old key in as root until they restart'];
  return apiError(409, 'conflict', `${wait} in the rescue system (${who}), and ${they}: send force: true to change the key all the same`);
}

/** The moves of a host's account that wait, in their order: as asked for. */
function movesInLine(fleet: Fleet, h: HostDetail): HostDetail[] {
  const at = (x: HostDetail) => fleet.operationRequests[key(x)]?.requestedAt ?? '';
  return fleet.hosts
    .filter((x) => x.namespace === h.namespace && x.account === h.account && fleet.operationRequests[key(x)]?.action === 'acquire-rescue')
    .filter((x) => x.lastOperation?.id !== fleet.operationRequests[key(x)]?.id)
    .sort((a, b) => at(a).localeCompare(at(b)) || a.name.localeCompare(b.name));
}

/** As v1alpha1.RescueState, with the host's place in the queue: where its server is now; null where there is nothing to tell. */
export function rescueNow(fleet: Fleet, h: HostDetail): HostRescue | null {
  const line = movesInLine(fleet, h).indexOf(h);
  const before = line < 0 ? {} : { before: line };
  const last = h.lastOperation;
  if (last && stepsActive(last) && !last.cleanup && rescueThen.get(last) === 'wait') {
    return { ...moving(h, moveSays(last, 'it is on its way to the rescue system'), last.startedAt, last.requestedBy), readyAt: h.rescue?.readyAt ?? null };
  }
  const asked = line < 0 ? undefined : fleet.operationRequests[key(h)];
  if (h.rescue?.state !== 'Ready' && asked && rescueThen.get(asked) === 'wait') {
    return { ...moving(h, moveSays(asked, 'a move to the rescue system is asked for, and waits for its turn'), asked.requestedAt, asked.requestedBy), ...before };
  }
  if (h.rescue) return { ...h.rescue, ...before };
  return line < 0 ? null : { ...neverMoved(h), ...before };
}

/**
 * As v1alpha1.MoveFailed: why the last acquire-rescue of a host did not go
 * through, while its server waits in no rescue system and nobody asked again.
 */
export function moveFailed(fleet: Fleet, h: HostDetail): string {
  if (h.phase === 'Archived' || h.phase === 'Missing' || (rescueNow(fleet, h)?.state ?? 'NotThere') !== 'NotThere') return '';
  if (fleet.operationRequests[key(h)]?.action === 'acquire-rescue') return '';
  const { lastOperation: last } = h;
  const ended = [...h.history].reverse().filter((e) => e.type === 'Operation');
  for (const e of last?.finishedAt && last.startedAt ? [last, ...ended] : ended) {
    if (e.action === 'install' && e.state === 'Succeeded') return '';
    if (e.action === 'acquire-rescue') return e.state === 'Failed' && !e.message.startsWith('cancelled: ') ? e.message : '';
  }
  return '';
}

function moving(h: HostDetail, message: string, since: string | null, by: string): HostRescue {
  const runs = stillInRescue(h) ? 'Rescue' : (h.rescue?.runs ?? '');
  return { state: 'Moving', message, runs, since, readyAt: null, by, clean: h.rescue?.clean ?? null, returns: h.rescue?.returns ?? [] };
}

const NEVER_MOVED = 'nobody moved it to the rescue system yet';
const NO_ADDRESS =
  "it has no IPv4 address, so it cannot wait in the rescue system: leave it alone, or do not require the rescue system of the account's servers (acquisition.rescue.required)";

/** What there is to say of a server that nobody moved. */
function neverMoved(h: HostDetail): HostRescue {
  return { state: 'NotThere', message: h.ipv4 ? NEVER_MOVED : NO_ADDRESS, runs: '', since: null, readyAt: null, by: '', clean: null };
}

/**
 * Does what the host controller does with the condition InRescue: every host of
 * an account that requires the rescue system has it, and no other. Says whether
 * the host's phase is to be computed anew.
 */
export function syncInRescue(fleet: Fleet, h: HostDetail): boolean {
  const a = fleet.accounts.find((x) => x.namespace === h.namespace && x.name === h.account);
  const had = h.conditions.some((c) => c.type === 'InRescue');
  if (!a?.acquisition?.enabled || a.acquisition.rescue?.required !== true) {
    if (!had) return false;
    h.conditions = h.conditions.filter((c) => c.type !== 'InRescue');
    if (neverThere(h)) h.rescue = null;
    return true;
  }
  h.rescue ??= neverMoved(h);
  const { state, message } = rescueNow(fleet, h) ?? h.rescue;
  h.conditions = [
    ...h.conditions.filter((c) => c.type !== 'InRescue'),
    { type: 'InRescue', status: state === 'Ready' ? 'True' : 'False', reason: state, message, lastTransitionTime: new Date().toISOString() },
  ];
  return true;
}

/** Hosts by where their servers are, neither archived nor Missing ones. */
export function rescueCounts(fleet: Fleet, hosts: HostDetail[]): Record<RescueState, number> {
  const counts = accountRescue().counts;
  for (const h of hosts) {
    if (h.phase === 'Archived' || h.phase === 'Missing') continue;
    const state = RESCUE_STATES.find((s) => s === rescueNow(fleet, h)?.state);
    if (state) counts[state]++;
  }
  return counts;
}

/** An account's setting as the API shows it, with what its hosts say. */
export function shownRescue(fleet: Fleet, a: Account): AccountRescue {
  return { ...(a.acquisition?.rescue ?? accountRescue()), problem: settingProblem(a), counts: rescueCounts(fleet, hostsOf(fleet, a)) };
}
