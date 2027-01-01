// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// A stateful fake of the inventory API (docs/api.md) for MSW: enough of
// its behaviour (authentication and permissions per namespace, filters,
// merge patches, operations, validation) for the UI's tests. The sign-in
// routes and the caller's session are in mockAuth.ts.

import { http, HttpResponse } from 'msw';
import type {
  Account,
  AccountCreate,
  AccountInspection,
  AccountPatch,
  AccountSSH,
  DiskDecisionRequest,
  DiskPlanRequest,
  HostDetail,
  HostDisks,
  InspectionInput,
  HostPatch,
  Operation,
  Permission,
  PriceInput,
  ProviderType,
  Summary,
} from '../api/types';
import { NOT_ACQUIRED, POWER_ACTIONS } from '../api/types';
import { checkAcceptNote, countsNotAcquired, isAcceptable, isNotAcquired } from '../lib/acquisition';
import { decisionWay } from '../lib/decision';
import { checkHoldNote, heldRefusal, heldText, holdDay, holderText } from '../lib/hold';
import { compareHosts, hostTitle } from '../lib/host';
import { checkPTRName } from '../lib/rdns';
import { isNewServerMove, newServerComes } from '../lib/newServers';
import { ruleHoldsOn } from '../lib/waiting';
import { isOwnMove } from '../lib/returns';
import { ACTION_PERMISSION, isOperationActive, stepsActive } from '../lib/status';
import { accounts, acquisitionRecord, FAKE_KEYS, fakeSSH, hosts, info, ONE_STEP, providerTypes } from './fixtures';
import {
  moveFailed,
  newServersRefusal,
  nextAcquisition,
  oldKeyRefusal,
  requiredRefusal,
  rescueCounts,
  rescueNow,
  shownRescue,
  syncInRescue,
  trustsFirst,
} from './mockAccountRescue';
import {
  apiError,
  authenticate,
  authHandlers,
  callerCan,
  createMockAuth,
  csrfGuard,
  forbidden,
  highestRole,
  readableNamespaces,
  type Caller,
  type MockAuth,
  type RecordedRequest,
} from './mockAuth';
import { mockDecision, mockFree, mockNothingToLose, mockPlan, noteDisks } from './mockDisks';
import { giveBackRefusal } from './mockGiveBack';
import { installCheck, installed, installParamProblems, installParams, installRefusal, newHostKeyRefusal } from './mockInstall';
import { createMockLogins, dropLogin, knownKey, loginHandlers, noLogin, type MockLogins } from './mockLogin';
import { createMockProfiles, profileHandlers, type MockProfiles } from './mockProfiles';
import { noteRescue, rescueParamProblems, rescueThen } from './mockRescue';
import { leftToPerson } from './mockNewServers';
import { standsInTheWay, withDefault } from './mockReturns';

export { ADMIN_TOKEN, VIEWER_TOKEN, type RecordedRequest } from './mockAuth';

export interface MockState {
  hosts: HostDetail[];
  accounts: Account[];
  providerTypes: ProviderType[];
  requests: RecordedRequest[];
  /** Sign-in: the methods, the users, the browser's session cookie (mockAuth.ts). */
  auth: MockAuth;
  /**
   * Operation requests by "namespace/name", as the real API keeps them in
   * an annotation until the host controller is done with them. Until the
   * controller takes one up, the host shows it as its lastOperation,
   * Pending.
   */
  operationRequests: Record<string, Operation>;
  /** What the last looks at the hosts' disks found, by "namespace/name". */
  disks: Record<string, HostDisks>;
  /** The host keys the servers show (mockLogin.ts). */
  logins: MockLogins;
  /** The OS profiles: the storage's and those of your own (mockProfiles.ts). */
  profiles: MockProfiles;
  /** meshi's --multi-namespace: info says multiNamespace whatever the namespaces in use. */
  multiNamespace?: boolean;
  /**
   * As before the host controller takes up a saved or removed decision:
   * the host keeps the disks summary it had.
   */
  decisionUnnoted?: boolean;
  /** Terminals on hosts are on (terminal.enabled). */
  terminal?: boolean;
}

export function createMockState(): MockState {
  return {
    hosts: hosts(),
    accounts: accounts(),
    providerTypes,
    requests: [],
    auth: createMockAuth(),
    operationRequests: {},
    disks: {},
    logins: createMockLogins(),
    profiles: createMockProfiles(),
  };
}

/**
 * A mock state with the accounts, hosts and profiles of the namespace
 * default only, as most installations have: info says multiNamespace false, and
 * the UI leaves namespaces out.
 */
export function oneNamespaceState(): MockState {
  const state = createMockState();
  state.hosts = state.hosts.filter((h) => h.namespace === 'default');
  state.accounts = state.accounts.filter((a) => a.namespace === 'default');
  state.profiles.own = state.profiles.own.filter((p) => p.namespace === 'default');
  return state;
}

/**
 * Does what the host controller does with a host's operation request:
 * takes it up (Running) or records how it ended, in the host's status.
 * Returns the operation, or null without a request.
 */
export function takeUpOperation(
  state: MockState,
  namespace: string,
  name: string,
  opState: Operation['state'] = 'Running',
): Operation | null {
  const key = `${namespace}/${name}`;
  const req = state.operationRequests[key];
  const h = state.hosts.find((x) => x.namespace === namespace && x.name === name);
  if (!req || !h) return null;
  const now = new Date().toISOString();
  const op: Operation = {
    ...req,
    state: opState,
    startedAt: now,
    finishedAt: opState === 'Succeeded' || opState === 'Failed' ? now : null,
  };
  if (opState === 'Succeeded' && req.action === 'accept') {
    const by = req.requestedBy;
    const note = opNotes.get(req) ?? '';
    op.message = `accepted: ${note}`;
    h.acquisitionRecord = { ...(h.acquisitionRecord ?? acquisitionRecord()), override: { by, at: now, note } };
    h.acquisition = { ...h.acquisition, state: 'overridden', message: `accepted by ${by}: ${note}` };
    h.phase = phaseOf(h);
  }
  if (opState === 'Succeeded' && req.action === 'hold') {
    const note = opNotes.get(req) ?? '';
    h.hold = { reason: 'InUse', operationID: req.id, by: req.requestedBy, at: now, note };
    op.message = `left alone: ${note || 'it is in use'}`;
    h.phase = phaseOf(h);
  }
  if (opState === 'Succeeded' && req.action === 'release') {
    h.hold = null;
    // As decideOnRelease: ask takes the decision back, free erases what the last look found, for others too.
    const free = opDisks.get(req) === 'free';
    const kept = state.disks[key];
    if (kept && (free || kept.decision)) {
      const plan = mockPlan(h, kept, { way: 'erase', free: true });
      const decision = free ? { ...mockDecision(plan, { way: 'erase' }, req.requestedBy, true, '', 'Release'), survey: kept.survey?.hash ?? '' } : null;
      state.disks[key] = { ...kept, decision, resourceVersion: String(Number(kept.resourceVersion || '0') + 1) };
    }
    noteDisks(h, state.disks[key]);
    h.phase = phaseOf(h);
    op.message = `released: ${free ? 'the disks are kept, and may be erased, by others too' : 'the disks are kept'}; ${hostTitle(h)} is ${h.phase}`;
    const { id, action, requestedBy: by, message } = op;
    h.history = [...h.history, { time: now, type: 'Operation', phase: '', action, state: opState, operationID: id, by, message }];
    h.historyAt = now;
  }
  if (req.action === 'install') {
    // As the host controller: install runs in steps; the tests set them.
    if (opState === 'Running') Object.assign(op, { step: 'hold', stepIndex: 1, stepCount: 13 });
    if (opState === 'Succeeded') {
      installed(h, state.disks, req, op, state.profiles, now);
      h.phase = phaseOf(h);
    }
  }
  const set = opState === 'Succeeded' ? opParams.get(req) : undefined;
  if (set) {
    // As set-rdns: the entry changes, and the entries are read again.
    const rest = h.reverseDNS.filter((e) => e.address !== set.ip);
    const removed = set.name === '';
    // Hetzner Cloud gives an IPv4 address its default name back.
    const fallback = removed && h.provider === 'hetzner-cloud' && !set.ip.includes(':') ? `static.${set.ip.split('.').reverse().join('.')}.clients.your-server.de` : '';
    const name = removed ? fallback : set.name;
    h.reverseDNS = name || set.ip === h.ipv4 ? [...rest, { address: set.ip, name }] : rest;
    h.reverseDNS.sort((a, b) => (a.address === h.ipv4 ? -1 : b.address === h.ipv4 ? 1 : a.address.localeCompare(b.address)));
    op.message = removed ? `removed the reverse DNS entry of ${set.ip}` : `set the reverse DNS of ${set.ip} to ${set.name}`;
  }
  noteRescue(h, req, op, now, installParams.get(req)?.profile ?? '');
  // Whether an install that keeps the data can start changes with where the server is.
  if (h.disks?.free?.reason === 'KeepsData') noteDisks(h, state.disks[key]);
  h.lastOperation = op;
  const then = rescueThen.get(req);
  if (then) rescueThen.set(op, then);
  if (opState === 'Succeeded' || opState === 'Failed') delete state.operationRequests[key];
  if (syncInRescue(state, h)) h.phase = phaseOf(h);
  return op;
}

/** The parameters of the set-rdns requests waiting, by request. */
const opParams = new WeakMap<Operation, { ip: string; name: string }>();

/** The notes of the accept and hold requests waiting, by request. */
const opNotes = new WeakMap<Operation, string>();

/** What the release requests waiting ask of the disks (ask or free), by request. */
const opDisks = new WeakMap<Operation, string>();

/** As v1alpha1.CheckParams: the problems of an action's parameters, "field: problem". */
function paramProblems(action: Operation['action'], params: Record<string, string>): string[] {
  const keys = Object.keys(params).sort();
  if (action === 'accept') {
    const problem = 'note' in params ? checkAcceptNote(params.note ?? '') : 'is required';
    return [
      ...keys.filter((k) => k !== 'note').map((k) => `params.${k}: accept takes no parameter ${k} (it takes note)`),
      ...(problem ? [`params.note: ${problem}`] : []),
    ];
  }
  if (action === 'release') {
    const disks = params.disks ?? 'ask';
    return [
      ...keys.filter((k) => k !== 'disks').map((k) => `params.${k}: release takes no parameter ${k} (it takes disks)`),
      ...(disks !== 'ask' && disks !== 'free' ? [`params.disks: "${disks}" is neither ask nor free`] : []),
    ];
  }
  if (action === 'inspect') {
    const folders = params.folders ?? 'false';
    return [
      ...keys.filter((k) => k !== 'folders').map((k) => `params.${k}: inspect takes no parameter ${k} (it takes folders)`),
      ...(folders !== 'true' && folders !== 'false' ? [`params.folders: "${folders}" is neither true nor false`] : []),
    ];
  }
  if (action === 'hold') {
    const problem = checkHoldNote(params.note ?? '');
    return [
      ...keys.filter((k) => k !== 'note').map((k) => `params.${k}: hold takes no parameter ${k} (it takes note)`),
      ...(problem ? [`params.note: ${problem}`] : []),
    ];
  }
  if (action === 'install') return installParamProblems(params);
  if (action === 'acquire-rescue') return rescueParamProblems(params);
  if (action !== 'set-rdns') return keys.length ? [`params: ${action} takes no parameters`] : [];
  const out: string[] = [];
  for (const k of keys) if (k !== 'ip' && k !== 'name') out.push(`params.${k}: set-rdns takes no parameter ${k} (it takes ip and name)`);
  if (out.length) return out;
  if (!('ip' in params)) out.push('params.ip: is required');
  else if (!/^[0-9a-fA-F:.]+$/.test(params.ip ?? '') || !(params.ip ?? '').match(/[.:]/)) out.push(`params.ip: "${params.ip}" is no IP address`);
  if (!('name' in params)) out.push('params.name: is required');
  else if (params.name) {
    const checked = checkPTRName(params.name);
    if ('problem' in checked) out.push(`params.name: "${params.name}": ${checked.problem}`);
  }
  return out;
}

/** As v1alpha1.HasAddress, roughly: the primary IPv4, an address of the IPv6 prefix, or one with an entry. */
function ownsAddress(h: HostDetail, ip: string): boolean {
  if (!ip) return false;
  if (ip === h.ipv4 || h.reverseDNS.some((e) => e.address === ip)) return true;
  const base = h.ipv6.split('/')[0] ?? '';
  if (!base || !ip.includes(':')) return false;
  return ip.toLowerCase().startsWith(base.replace(/::$/, ':').toLowerCase());
}

/**
 * A host as the API shows it: with a request the host controller has not
 * taken up as its lastOperation, unless an operation of several steps is
 * under way (the request waits for it).
 */
function shown(state: MockState, h: HostDetail): HostDetail {
  return { ...shownOperation(state, h), rescue: rescueNow(state, h), moveFailed: moveFailed(state, h) };
}

function shownOperation(state: MockState, h: HostDetail): HostDetail {
  const req = state.operationRequests[`${h.namespace}/${h.name}`];
  if (!req || h.lastOperation?.id === req.id || stepsActive(h.lastOperation)) return h;
  return { ...h, lastOperation: req };
}

/** As the API: a host whose operation of several steps is under way is not deleted, nor its account. */
function stepsRefusal(h: HostDetail): Response | null {
  const op = h.lastOperation;
  if (!op || !stepsActive(op)) return null;
  return apiError(
    409,
    'conflict',
    `meshihost ${h.namespace}/${h.name} has ${op.action} under way; cancel it (Cancel on the host page, or remove the meshi.zhurko.de/operation annotation) and wait for its cleanup, or wait for it to end`,
  );
}

/** As the API: a host cleaning up after an operation of several steps takes no new request and is not archived. */
function cleaningUp(h: HostDetail): Response | null {
  const op = h.lastOperation;
  if (!op || !stepsActive(op)) return null;
  return apiError(409, 'conflict', `meshihost ${h.namespace}/${h.name} is cleaning up after ${op.action}; wait for it`);
}

/** GET …/disks: the survey without the names of folders for those who may not install, the decision, the condition. */
function disksAnswer(h: HostDetail, kept: HostDisks | undefined, mayInstall: boolean): HostDisks {
  const out: HostDisks = { host: h.name, resourceVersion: '', survey: null, decision: null, lastCheck: null, written: null, afterwards: null, ...structuredClone(kept), reason: h.disks?.reason || (kept?.reason ?? ''), condition: mockFree(kept, Date.now(), h), nothingToLose: mockNothingToLose(kept, Date.now(), h) };
  if (out.survey && !mayInstall) for (const t of out.survey.things) t.folders = t.folders.filter((f) => f.data);
  if (out.lastCheck && !mayInstall) out.lastCheck.plan = '';
  return out;
}

/** As the API: a claimed host takes no decision about its disks, no hold and no release. */
function claimedRefusal(h: HostDetail): Response {
  const by = h.consumer ? `${h.consumer.kind.toLowerCase()} ${h.consumer.namespace}/${h.consumer.name}` : '';
  return apiError(409, 'conflict', `${hostTitle(h)} is claimed by ${by}: what is on it is the cluster's`);
}

/** As the API: a decision, or taking one back, on a host whose disks are not the person's to decide about now. */
function decisionRefusal(h: HostDetail): Response | null {
  const title = hostTitle(h);
  if (h.archive) return apiError(409, 'conflict', `${title} is archived: restore it first`);
  if (h.consumer) return claimedRefusal(h);
  const op = h.lastOperation;
  if (op && (op.state === 'Running' || (op.state === 'Pending' && !isOwnMove(op)))) return apiError(409, 'conflict', `an operation is under way on ${title}: cancel it first`);
  return null;
}

/** As the API: the 409 of a person who saw another copy of what is kept than there is now. */
function seenOther(h: HostDetail, kept: HostDisks | undefined, looked: boolean): string {
  const title = hostTitle(h);
  if (looked && kept?.survey) {
    const diff = kept.lastCheck?.survey === kept.survey.hash ? kept.lastCheck.differences[0] : undefined;
    return `${title} was looked at again since you opened this: ${diff ? (diff.split('. ')[0] ?? '') : 'what it found is not what you saw'}`;
  }
  const d = kept?.decision;
  if (d) return `${d.by.replace(/^user:/, '') || 'someone'} decided about ${title} just now: ${d.problem ? 'a decision that cannot be read' : decisionWay(d)}. Look at it again`;
  return `what is known of the disks of ${title} changed since you opened this. Look at it again`;
}

/** As v1alpha1.RescueProblem: what a host or its account lacks for an acquire-rescue; '' for nothing. */
function rescueRefusal(h: HostDetail, a: Account | undefined): string {
  if (!a?.inspection?.sshKeySecret) {
    return "acquire-rescue needs the account's SSH key: meshi arms the rescue system with it; a password does not open one";
  }
  if (a.type === 'hetzner-cloud' && !trustsFirst(a)) return newHostKeyRefusal();
  return h.ipv4 ? '' : 'acquire-rescue needs an IPv4 address to reach the rescue system at, and the server has none';
}

/** As the API: the account's key does not change while a host is in a rescue system armed with it, or on its way there; a move that waits for its turn does not count. */
function keyInUse(state: MockState, a: Account): Response | null {
  const busy = state.hosts.find((h) => {
    if (h.namespace !== a.namespace || h.account !== a.name) return false;
    const op = h.lastOperation;
    return op?.action === 'acquire-rescue' && stepsActive(op);
  });
  if (!busy) return null;
  return apiError(409, 'conflict', `meshiaccount ${a.namespace}/${a.name} has acquire-rescue under way on ${busy.name}; wait for it or cancel it`);
}

/** As the API: why a host that is held already, claimed or not held at all takes no hold or release. */
function holdRefusal(h: HostDetail, action: Operation['action'], waiting: Operation | undefined): Response | null {
  const busy = stepsActive(h.lastOperation) ? h.lastOperation : waiting;
  const title = hostTitle(h);
  if (busy) {
    return apiError(
      409,
      'conflict',
      `an operation is under way on ${title}: cancel it or wait for it (${busy.action}, asked for by ${holderText(busy.requestedBy)})`,
    );
  }
  if (h.consumer) return claimedRefusal(h);
  if (action === 'release') {
    if (h.hold) return null;
    const last = h.history.filter((e) => e.action === 'release' && e.state === 'Succeeded').at(-1);
    return apiError(409, 'conflict', `${title} is not held${last ? `: ${holderText(last.by)} released it on ${holdDay(last.time)}` : ''}`);
  }
  return h.hold ? apiError(409, 'conflict', heldText(h)) : null;
}

/** The requests that changed something, for assertions; a plan about the disks and reading a host key change nothing. */
export function mutations(state: MockState): RecordedRequest[] {
  return state.requests.filter((r) => r.method !== 'GET' && !/\/(disks\/plan|login\/host-key)$/.test(r.path));
}

const API = '*/api/v1';

function toHost(h: HostDetail) {
  const {
    details: _d,
    inspection: _i,
    acquisitionRecord: _ar,
    accountCapabilities: _c,
    inspectionConfigured: _ic,
    login: _l,
    accountExists: _ae,
    history: _h,
    installs: _in,
    giveBack: _gb,
    ...rest
  } = h;
  return rest;
}

/** As installableFrom: with a decision that keeps the data and replaces the system alone, where its old system shut down before. */
function installableThere({ disks, rescue }: HostDetail): boolean {
  const reason = disks?.free?.reason ?? '';
  return ['Blank', 'Freed', 'Policy', 'Decided'].includes(reason) || (reason === 'KeepsData' && (disks?.way !== 'keep' || rescue?.clean === true));
}

/** As ComputePhase: the first that applies, Archived first. */
function phaseOf(h: HostDetail): HostDetail['phase'] {
  if (h.archive) return 'Archived';
  if (h.conditions.some((c) => c.type === 'Listed' && c.status === 'False')) return 'Missing';
  if (h.consumer) return 'Claimed';
  if (h.hold) return 'Held';
  if (h.maintenance) return 'Maintenance';
  if (!h.detailsUpdated || isNotAcquired(h.acquisition.state)) return 'Pending';
  const inRescue = h.conditions.find((c) => c.type === 'InRescue');
  if (inRescue) return inRescue.status === 'True' && installableThere(h) ? 'Available' : 'Pending';
  // As the gate: an acquisition set it, and the disks are not free. A
  // server whose data is to be kept is for nobody else, gate or not.
  if ((h.disks?.gate || h.disks?.way === 'keep') && h.disks.free?.status !== 'True') return 'Pending';
  return 'Available';
}

/** An account as the API shows it: with its hosts that their acquisition keeps from being Available. */
function shownAccount(state: MockState, a: Account): Account {
  if (!a.acquisition) return structuredClone(a);
  const own = state.hosts.filter((h) => h.namespace === a.namespace && h.account === a.name);
  const rescue = a.acquisition.rescue && { rescue: shownRescue(state, a) };
  return structuredClone({ ...a, acquisition: { ...a.acquisition, notAcquired: own.filter(countsNotAcquired).length, ...rescue } });
}

const NO_SETTINGS = "the account has no SSH settings: give it a key or a password, enter this server's own login, or accept the host";

/** What a host that waits is told whose server was there before (beforeWaits in internal/controller/arrival.go). */
function beforeWaits(h: HostDetail): string {
  if (!h.detailsUpdated) return "the server's details are not read yet";
  const looked = h.hardware?.source === 'ssh';
  const next = looked
    ? 'this server was there before, and has been looked at: take it or leave it alone'
    : 'this server was there before: look at it, then take it or leave it alone';
  return h.inspectionConfigured ? next : `${next}; ${NO_SETTINGS}`;
}

/**
 * Does what the account controller's sync does with the hosts of an
 * account whose acquisition was turned on or off: those Available stay
 * so, the others wait; off, no host waits for one, and the records stay.
 * The servers that are there as it is turned on are marked for good. Where the
 * account requires the rescue system, no host is Available but the ones whose
 * servers wait there.
 */
export function syncAcquisition(state: MockState, namespace: string, name: string): void {
  const a = state.accounts.find((x) => x.namespace === namespace && x.name === name);
  if (!a) return;
  const on = a.acquisition?.enabled === true;
  for (const h of state.hosts) {
    if (h.namespace !== namespace || h.account !== name) continue;
    const { state: was } = h.acquisition;
    const arrival = on && !a.acquisition?.enabledSince ? 'Before' : h.acquisition.arrival;
    if (!on) h.acquisition = { state: 'notRequired', message: "the account's acquisition is off", arrival };
    else if (was === '' || was === 'notRequired') {
      h.acquisition =
        phaseOf(h) === 'Available' && !a.acquisition?.enabledSince
          ? { state: 'grandfathered', message: "the host was Available when the account's acquisition was turned on", arrival }
          : { state: 'waiting', message: arrival ? beforeWaits(h) : NO_SETTINGS, arrival };
    } else h.acquisition = { ...h.acquisition, arrival };
    syncInRescue(state, h);
    h.phase = phaseOf(h);
  }
  if (a.acquisition) a.acquisition.enabledSince = on ? (a.acquisition.enabledSince ?? new Date().toISOString()) : null;
}

/**
 * Does what the account controller's sync does with the account's key at
 * the ISP: with registerKey on it finds the key there or registers it.
 */
export function syncKeyAtISP(state: MockState, namespace: string, name: string): void {
  const a = state.accounts.find((x) => x.namespace === namespace && x.name === name);
  if (!a?.inspection?.registerKey || !a.ssh?.publicKey || a.paused) return;
  const { fingerprintMD5, fingerprintSHA256 } = a.ssh;
  const there = a.keysAtISP.find((k) => k.fingerprintMD5 === fingerprintMD5);
  const keyName = there?.name ?? `meshi-${namespace}-${name}-${fingerprintMD5.replaceAll(':', '').slice(0, 8)}`;
  if (!there) a.keysAtISP.push({ fingerprintMD5, fingerprintSHA256, name: keyName, registeredAt: new Date().toISOString() });
  a.ssh.atISP = { name: keyName, message: '' };
}

/** A small label selector: key=value, key!=value, key, !key; comma means AND. */
function matchSelector(labels: Record<string, string>, selector: string): boolean | 'bad' {
  for (const raw of selector.split(',')) {
    const term = raw.trim();
    if (!term) continue;
    let m: RegExpExecArray | null;
    if ((m = /^([\w./-]+)\s*!=\s*([\w.-]*)$/.exec(term))) {
      if (labels[m[1] ?? ''] === m[2]) return false;
    } else if ((m = /^([\w./-]+)\s*==?\s*([\w.-]*)$/.exec(term))) {
      if (labels[m[1] ?? ''] !== m[2]) return false;
    } else if ((m = /^!([\w./-]+)$/.exec(term))) {
      if ((m[1] ?? '') in labels) return false;
    } else if ((m = /^([\w./-]+)$/.exec(term))) {
      if (!((m[1] ?? '') in labels)) return false;
    } else {
      return 'bad';
    }
  }
  return true;
}

/**
 * As the API's summary, checking each host in this order: archived hosts
 * first, counted in hosts.archived only (and in archivedListed while an
 * account that is still there lists them), in no other number; then every host in the
 * counts, Missing hosts skipped next, in neither the capacity, nor the
 * cost, nor unpriced, even with a price set by hand; then each host's
 * price (the effective one: set by hand, else the ISP's) in the cost, or
 * the host in unpriced.
 */
function summary(state: MockState, ns: string | null, readable: (ns: string) => boolean): Summary {
  const hs = state.hosts.filter((h) => (!ns || h.namespace === ns) && readable(h.namespace));
  const s: Summary = {
    hosts: {
      total: 0,
      byPhase: { Pending: 0, Available: 0, Maintenance: 0, Held: 0, Claimed: 0, Missing: 0 },
      byProvider: {},
      byLocation: {},
      byPower: { on: 0, off: 0, unknown: 0 },
      unpriced: 0,
      archived: 0,
      archivedListed: 0,
      byAcquisition: { waiting: 0, inProgress: 0, failed: 0, ruledOut: 0 },
      waitDecision: 0,
      byRescue: rescueCounts(state, hs),
      availableReady: 0,
    },
    capacity: { cores: 0, threads: 0, memoryBytes: 0, diskBytes: 0 },
    monthlyCost: [],
    accounts: { total: 0, ready: 0, failing: 0 },
  };
  const cost = new Map<string, number>();
  for (const h of hs) {
    if (h.phase === 'Archived') {
      s.hosts.archived++;
      // A deleted account lists nothing any more.
      const listed = h.conditions.some((c) => c.type === 'Listed' && c.status === 'True');
      if (listed && state.accounts.some((a) => a.namespace === h.namespace && a.name === h.account)) s.hosts.archivedListed++;
      continue;
    }
    s.hosts.total++;
    s.hosts.byPhase[h.phase]++;
    s.hosts.byProvider[h.provider] = (s.hosts.byProvider[h.provider] ?? 0) + 1;
    s.hosts.byLocation[h.location] = (s.hosts.byLocation[h.location] ?? 0) + 1;
    s.hosts.byPower[h.power]++;
    if (h.phase === 'Missing') continue;
    for (const st of NOT_ACQUIRED) if (h.acquisition.state === st) s.hosts.byAcquisition[st]++;
    if (h.disks?.waits) s.hosts.waitDecision++;
    if (h.phase === 'Available' && h.rescue?.state === 'Ready') s.hosts.availableReady = (s.hosts.availableReady ?? 0) + 1;
    if (h.hardware) {
      s.capacity.cores += h.hardware.cpu.cores;
      s.capacity.threads += h.hardware.cpu.threads || h.hardware.cpu.cores;
      s.capacity.memoryBytes += h.hardware.memoryBytes;
      s.capacity.diskBytes += h.hardware.disks.reduce((n, d) => n + d.sizeBytes, 0);
    }
    if (!h.price || !h.price.currency) {
      s.hosts.unpriced++;
      continue;
    }
    const monthly = h.price.period === 'hour' ? h.price.amount * 730 : h.price.amount;
    cost.set(h.price.currency, (cost.get(h.price.currency) ?? 0) + monthly);
  }
  s.monthlyCost = [...cost.entries()].map(([currency, amount]) => ({ currency, amount: Math.round(amount * 100) / 100 }));
  const as = state.accounts.filter((a) => (!ns || a.namespace === ns) && readable(a.namespace));
  s.accounts = { total: as.length, ready: as.filter((a) => a.ready).length, failing: as.filter((a) => !a.ready || !a.synced).length };
  return s;
}

let opCounter = 0;

function newOperation(action: Operation['action'], requestedBy: string): Operation {
  opCounter++;
  return {
    ...ONE_STEP,
    id: `op${String(opCounter).padStart(14, '0')}`,
    action,
    state: 'Pending',
    message: '',
    requestedBy,
    requestedAt: new Date().toISOString(),
    startedAt: null,
    finishedAt: null,
  };
}

const NAME_RE = /^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$/;

/**
 * The inspection settings a request leaves an account with, and the key
 * the answer shows, as the API makes them: a key or password left out is
 * kept, null removes it, a new password only sets passwordSet (the
 * password is never kept). New settings without a key or existingSecret
 * get a key meshi makes (FAKE_KEYS.first); a pasted key or an existing
 * Secret shows as FAKE_KEYS.given. registerKey left out stays as it is,
 * is on for new settings and off for settings that end without a key. A
 * problem when the settings would have neither a key nor a password.
 */
function nextInspection(
  acct: { namespace: string; name: string; inspection: AccountInspection | null; ssh: AccountSSH | null },
  input: InspectionInput,
): { inspection: AccountInspection; ssh: AccountSSH | null } | string {
  // eslint-disable-next-line no-control-regex
  if (input.password && /[\u0000-\u001f\u007f-\u009f]/.test(input.password)) {
    return 'inspection.password: must not hold control characters (line breaks, tabs)';
  }
  const old = acct.inspection;
  let sshKeySecret = old?.sshKeySecret ?? '';
  let ssh = old ? acct.ssh : null;
  if (!old && input.sshPrivateKey !== null && !input.sshPrivateKey && !input.existingSecret) {
    sshKeySecret = `${acct.name}-ssh`;
    ssh = fakeSSH('first', acct.namespace, acct.name, true);
  } else if (input.sshPrivateKey) {
    sshKeySecret = `${acct.name}-ssh`;
    ssh = fakeSSH('given', acct.namespace, acct.name, false);
  } else if (input.existingSecret) {
    sshKeySecret = input.existingSecret;
    ssh = fakeSSH('given', acct.namespace, acct.name, false);
  } else if (input.sshPrivateKey === null) {
    sshKeySecret = '';
    ssh = null;
  }
  let passwordSet = old?.passwordSet ?? false;
  if (input.password) passwordSet = true;
  else if (input.password === null) passwordSet = false;
  if (!sshKeySecret && !passwordSet) {
    return old
      ? 'inspection: the account would have neither a key nor a password to log in with; keep one, or turn inspection off (inspection: null)'
      : 'inspection: the account would have neither a key nor a password to log in with; give a password, or leave sshPrivateKey out for a key meshi makes';
  }
  const inspection = {
    sshKeySecret,
    passwordSet,
    passwordToNewHostKey: input.passwordToNewHostKey ?? false,
    user: input.user ?? 'root',
    port: input.port ?? 22,
    auto: input.auto ?? false,
    registerKey: input.registerKey ?? (Boolean(sshKeySecret) && (old?.registerKey ?? true)),
  };
  // What a sync found stays only with its key, and while the setting is on.
  const stays = inspection.registerKey && ssh?.fingerprintSHA256 === acct.ssh?.fingerprintSHA256;
  return { inspection, ssh: ssh && { ...ssh, atISP: stays ? (acct.ssh?.atISP ?? null) : null } };
}

/** As the API: the problems of a price set by hand, "field: problem". */
function priceProblems(p: Partial<PriceInput>): string[] {
  const out: string[] = [];
  const a = p.amount;
  if (a === undefined || a === null) out.push('price.amount: is required');
  else if (a < 0) out.push(`price.amount: must not be negative, not ${a}`);
  else if (a >= 1e9) out.push(`price.amount: must be less than 1000000000, not ${a}`);
  else if ((String(a).split('.')[1] ?? '').length > 6) out.push(`price.amount: must have at most 6 decimals, not ${a}`);
  if (!p.currency) out.push('price.currency: is required');
  else if (!/^[A-Z]{3}$/.test(p.currency)) out.push(`price.currency: must be three capital letters (EUR, USD), not "${p.currency}"`);
  if (p.period !== 'month' && p.period !== 'hour') out.push(`price.period: must be month or hour, not "${p.period ?? ''}"`);
  return out;
}

/** As the API: the problems of a since set by hand; today is the date in UTC+14. */
function sinceProblems(v: string): string[] {
  const d = new Date(`${v}T00:00:00Z`);
  if (!/^\d{4}-\d{2}-\d{2}$/.test(v) || Number.isNaN(d.getTime()) || d.toISOString().slice(0, 10) !== v) {
    return [`since: must be a date, YYYY-MM-DD, not "${v}"`];
  }
  const today = new Date(Date.now() + 14 * 3600_000).toISOString().slice(0, 10);
  return v > today ? [`since: must not be after today, not ${v}`] : [];
}

export function handlers(state: MockState) {
  const recordRequest = async (request: Request) => {
    const url = new URL(request.url);
    let body: unknown = undefined;
    if (request.method !== 'GET' && request.method !== 'DELETE') {
      const text = await request.clone().text();
      body = text ? (JSON.parse(text) as unknown) : undefined;
    }
    const recorded: RecordedRequest = { method: request.method, path: url.pathname + url.search, body };
    state.requests.push(recorded);
    return { body, recorded };
  };
  /** Records a request and checks its CSRF header and credentials: an error answer, or the body and the caller. */
  const accept = async (request: Request): Promise<{ denied: Response; body: unknown; caller: null } | { denied: null; body: unknown; caller: Caller }> => {
    const { body, recorded } = await recordRequest(request);
    const refused = csrfGuard(state.auth, request, recorded);
    if (refused) return { denied: refused, body, caller: null };
    const c = authenticate(state.auth, request);
    if (c instanceof Response) return { denied: c, body, caller: null };
    return { denied: null, body, caller: c };
  };
  // As the API: an object in a namespace the caller may not read does not exist.
  const reads = (c: Caller) => {
    const names = readableNamespaces(c);
    return (ns: string) => names === null || names.includes(ns);
  };
  const need = (c: Caller, perm: Permission, ns: string) => (callerCan(c, perm, ns) ? null : forbidden(c, perm, ns));

  const findHost = (ns: string, name: string) => state.hosts.find((h) => h.namespace === ns && h.name === name);
  const findAccount = (ns: string, name: string) => state.accounts.find((a) => a.namespace === ns && a.name === name);
  /** A host's detail as the API answers it: whether its account is there is read now. */
  const detail = (h: HostDetail): HostDetail =>
    structuredClone({
      ...shown(state, h),
      // The key a login must see: with one confirmed for the host's own login, that.
      inspection: h.inspection && { ...h.inspection, hostKey: knownKey(h) },
      accountExists: findAccount(h.namespace, h.account) !== undefined,
    });
  /** The operation that is requested of a host, waits, runs or cleans up. */
  const busyWith = (h: HostDetail): Operation | null =>
    [state.operationRequests[`${h.namespace}/${h.name}`], h.lastOperation].find((op) => op && isOperationActive(op.state) && !(isOwnMove(op) && op.state === 'Pending')) ?? null;

  return [
    ...authHandlers(state.auth, recordRequest),
    ...profileHandlers(API, state.profiles, { accept, reads, need }),
    ...loginHandlers(API, state.logins, { accept, reads, need, findHost, findAccount, busyWith, detail }),

    http.get(`${API}/info`, async ({ request }) => {
      const { denied, caller } = await accept(request);
      if (denied) return denied;
      // As the API: for a caller who reads all namespaces, the default
      // namespace and those of the accounts, hosts and OS profiles; for
      // others, the namespaces they were granted.
      const base = info();
      const granted = readableNamespaces(caller);
      const inUse = new Set([...state.accounts, ...state.hosts, ...state.profiles.own].map((x) => x.namespace));
      const namespaces = (granted ?? [...new Set([base.defaultNamespace, ...inUse])]).sort();
      const writes = (['hosts.operate', 'hosts.update', 'accounts.sync', 'hosts.install', 'hosts.force', 'hosts.delete', 'accounts.write', 'access.manage'] as const).some(
        (p) => namespaces.some((ns) => callerCan(caller, p, ns)) || callerCan(caller, p, '*'),
      );
      // As the API: namespaces are shown with the flag, or when the
      // accounts, hosts and OS profiles the caller reads are in more than
      // one namespace; those it may not read do not count.
      const counted = granted === null ? [...inUse] : [...inUse].filter((ns) => granted.includes(ns));
      const methods = state.auth.methods;
      return HttpResponse.json({
        ...base,
        role: highestRole(caller),
        readOnly: !writes,
        namespaces,
        multiNamespace: state.multiNamespace === true || counted.length > 1,
        // Nobody has one behind a shared token.
        terminal: state.terminal === true && caller.session !== null && caller.principal.kind === 'User',
        principal: caller.principal,
        auth: {
          sessions: methods?.sessions ?? false,
          methods: [
            ...(methods?.tokens !== false ? ['token'] : []),
            ...(methods?.local ? ['local'] : []),
            ...(methods?.identityProviders.length ? ['oidc'] : []),
          ],
          ...(state.auth.people && caller.principal.name === 'token:admin' ? { people: state.auth.people } : {}),
        },
      });
    }),

    http.get(`${API}/provider-types`, async ({ request }) => {
      const { denied } = await accept(request);
      return denied ?? HttpResponse.json(state.providerTypes);
    }),

    http.get(`${API}/summary`, async ({ request }) => {
      const { denied, caller } = await accept(request);
      if (denied) return denied;
      return HttpResponse.json(summary(state, new URL(request.url).searchParams.get('namespace'), reads(caller)));
    }),

    http.get(`${API}/hosts`, async ({ request }) => {
      const { denied, caller } = await accept(request);
      if (denied) return denied;
      const readable = reads(caller);
      const p = new URL(request.url).searchParams;
      const list = (k: string) => (p.get(k) ? (p.get(k) ?? '').split(',') : null);
      const ns = p.get('namespace');
      const account = p.get('account');
      const phase = list('phase');
      const provider = list('provider');
      const location = list('location');
      const power = list('power');
      const acquisition = list('acquisition');
      const disks = list('disks');
      const rescue = list('rescue');
      const q = (p.get('q') ?? '').toLowerCase();
      const selector = p.get('selector') ?? '';
      const items = [];
      for (const h of state.hosts) {
        if (!readable(h.namespace)) continue;
        if (ns && h.namespace !== ns) continue;
        if (account && h.account !== account) continue;
        // As the API: archived hosts only for a phase filter that names Archived.
        if (phase ? !phase.includes(h.phase) : h.phase === 'Archived') continue;
        if (provider && !provider.includes(h.provider)) continue;
        if (location && !location.includes(h.location)) continue;
        if (power && !power.includes(h.power)) continue;
        if (acquisition && !acquisition.includes(h.acquisition.state)) continue;
        if (disks && !disks.includes(h.disks?.word ?? 'not-looked') && !(disks.includes('decide') && h.disks?.waits)) continue;
        if (rescue && !rescue.includes(rescueNow(state, h)?.state ?? '') && !(rescue.includes('MoveFailed') && moveFailed(state, h))) continue;
        if (q) {
          const hay = [h.name, h.serverName, h.serverID, h.ipv4, h.ipv6, h.product, h.location, h.hardware?.cpu.model ?? '', h.description]
            .join('\n')
            .toLowerCase();
          if (!hay.includes(q)) continue;
        }
        if (selector) {
          const m = matchSelector(h.labels, selector);
          if (m === 'bad') return apiError(400, 'bad_request', `selector: unable to parse requirement: "${selector}"`);
          if (!m) continue;
        }
        items.push(toHost(shown(state, h)));
      }
      // As the API: by namespace, then by title, then by object name.
      items.sort(compareHosts);
      return HttpResponse.json({ items, total: items.length });
    }),

    http.get(`${API}/hosts/:ns/:name`, async ({ request, params }) => {
      const { denied, caller } = await accept(request);
      if (denied) return denied;
      const h = findHost(String(params.ns), String(params.name));
      if (!h || !reads(caller)(h.namespace)) return apiError(404, 'not_found', `meshihost ${String(params.ns)}/${String(params.name)} not found`);
      return HttpResponse.json(detail(h));
    }),

    http.get(`${API}/hosts/:ns/:name/disks`, async ({ request, params }) => {
      const { denied, caller } = await accept(request);
      if (denied) return denied;
      const h = findHost(String(params.ns), String(params.name));
      if (!h || !reads(caller)(h.namespace)) return apiError(404, 'not_found', `meshihost ${String(params.ns)}/${String(params.name)} not found`);
      const kept = state.disks[`${h.namespace}/${h.name}`];
      return HttpResponse.json(disksAnswer(h, kept, callerCan(caller, 'hosts.install', h.namespace)));
    }),

    http.post(`${API}/hosts/:ns/:name/disks/plan`, async ({ request, params }) => {
      const { denied, body, caller } = await accept(request);
      if (denied) return denied;
      const h = findHost(String(params.ns), String(params.name));
      if (!h || !reads(caller)(h.namespace)) return apiError(404, 'not_found', `meshihost ${String(params.ns)}/${String(params.name)} not found`);
      return HttpResponse.json(mockPlan(h, state.disks[`${h.namespace}/${h.name}`], body as DiskPlanRequest));
    }),

    http.put(`${API}/hosts/:ns/:name/disks/decision`, async ({ request, params }) => {
      const { denied, body: raw, caller } = await accept(request);
      if (denied) return denied;
      const body = raw as DiskDecisionRequest & Record<string, unknown>;
      const h = findHost(String(params.ns), String(params.name));
      if (!h || !reads(caller)(h.namespace)) return apiError(404, 'not_found', `meshihost ${String(params.ns)}/${String(params.name)} not found`);
      const no = need(caller, 'hosts.install', h.namespace);
      if (no) return no;
      // As the API: what is lost is the server's to say, never the body's.
      for (const k of ['gone', 'stays', 'write', 'text']) if (k in body) return apiError(400, 'bad_request', `json: unknown field "${k}"`);
      const key = `${h.namespace}/${h.name}`;
      const refused = decisionRefusal(h);
      if (refused) return refused;
      if (h.hold && h.hold.reason !== 'Install') return apiError(409, 'conflict', heldRefusal(h) ?? '');
      const kept = state.disks[key];
      const plan = mockPlan(h, kept, body);
      if ((kept?.resourceVersion ?? '') !== body.resourceVersion) return apiError(409, 'conflict', seenOther(h, kept, plan.hash !== body.hash));
      const first = plan.problems[0];
      if (first) return apiError(first.field === 'allow' && !kept?.survey ? 409 : 422, first.field === 'allow' && !kept?.survey ? 'conflict' : 'invalid', first.field && !(first.field === 'allow' && !kept?.survey) ? `${first.field}: ${first.text}` : first.text);
      if (plan.hash !== body.hash) return apiError(422, 'invalid', 'hash: this is not the decision that the plan showed: ask for the plan again');
      if (body.free && plan.kept > 0 && body.way === 'keep') return apiError(422, 'invalid', 'free: a server whose data is kept is not for others');
      const needsName = mockPlan(h, kept, { ...body, free: body.free }).needsName;
      if (needsName && body.confirm !== h.name) return apiError(422, 'invalid', `confirm: type the host's name to confirm (${h.name})`);
      const next: HostDisks = kept ? structuredClone(kept) : { host: h.name, resourceVersion: '', survey: null, reason: '', decision: null, lastCheck: null, written: null, afterwards: null, condition: null, nothingToLose: false };
      next.decision = mockDecision(plan, body, caller.principal.name, body.free, (body.note ?? '').trim());
      next.decision.survey = next.survey?.hash ?? '';
      next.resourceVersion = String(Number(next.resourceVersion || '0') + 1);
      state.disks[key] = next;
      if (!state.decisionUnnoted) {
        noteDisks(h, next);
        leftToPerson(state, h, `${holderText(caller.principal.name)} decided about its disks`);
      }
      h.phase = phaseOf(h);
      return HttpResponse.json(disksAnswer(h, next, true));
    }),

    http.delete(`${API}/hosts/:ns/:name/disks/decision`, async ({ request, params }) => {
      const { denied, caller } = await accept(request);
      if (denied) return denied;
      const h = findHost(String(params.ns), String(params.name));
      if (!h || !reads(caller)(h.namespace)) return apiError(404, 'not_found', `meshihost ${String(params.ns)}/${String(params.name)} not found`);
      const no = need(caller, 'hosts.update', h.namespace);
      if (no) return no;
      const rv = new URL(request.url).searchParams.get('resourceVersion') ?? '';
      if (!rv) return apiError(422, 'invalid', 'resourceVersion: is required: the one of the decision you saw');
      const refused = decisionRefusal(h);
      if (refused) return refused;
      const key = `${h.namespace}/${h.name}`;
      const kept = state.disks[key];
      if (!kept?.decision) return apiError(404, 'not_found', `nobody decided what happens to the disks of ${hostTitle(h)}`);
      if (kept.resourceVersion !== rv) return apiError(409, 'conflict', seenOther(h, kept, false));
      const next = { ...structuredClone(kept), decision: null, resourceVersion: String(Number(kept.resourceVersion || '0') + 1) };
      state.disks[key] = next;
      if (!state.decisionUnnoted) {
        noteDisks(h, next);
        leftToPerson(state, h, 'somebody took the decision about its disks back');
      }
      h.phase = phaseOf(h);
      return HttpResponse.json(disksAnswer(h, next, callerCan(caller, 'hosts.install', h.namespace)));
    }),

    http.patch(`${API}/hosts/:ns/:name`, async ({ request, params }) => {
      const { denied, body: raw, caller } = await accept(request);
      if (denied) return denied;
      const body = raw as HostPatch;
      const h = findHost(String(params.ns), String(params.name));
      if (!h || !reads(caller)(h.namespace)) return apiError(404, 'not_found', `meshihost ${String(params.ns)}/${String(params.name)} not found`);
      const no = need(caller, 'hosts.update', h.namespace);
      if (no) return no;
      for (const k of Object.keys(body.labels ?? {})) {
        if (k.startsWith('meshi.zhurko.de/')) {
          return apiError(422, 'invalid', `labels: key "${k}" is meshi's own (meshi.zhurko.de/...); it cannot be set or removed`);
        }
      }
      const problems = [
        ...(body.price ? priceProblems(body.price) : []),
        ...(typeof body.since === 'string' ? sinceProblems(body.since) : []),
      ];
      if (problems.length > 0) return apiError(422, 'invalid', problems.join('; '));
      // As the API: an archived host's record may be corrected, but
      // maintenance does not apply to it.
      if (h.archive && body.maintenance !== undefined) {
        return apiError(409, 'conflict', `meshihost ${h.namespace}/${h.name} is archived: maintenance does not apply to it; restore it first`);
      }
      if (body.maintenance !== undefined) h.maintenance = body.maintenance;
      if (body.maintenance && newServerComes(h)) leftToPerson(state, h, 'its host was in maintenance');
      if (body.description !== undefined) h.description = body.description;
      // As the API: the price set by hand wins over the ISP's; without
      // one, the ISP's counts. The same for since and firstSeen's date.
      if (body.price !== undefined) {
        h.price = body.price ? { ...body.price, source: 'manual' } : h.providerPrice ? { ...h.providerPrice } : null;
      }
      if (body.since !== undefined) {
        const firstSeen = h.firstSeen ? new Date(h.firstSeen).toISOString().slice(0, 10) : null;
        h.since = body.since ?? firstSeen;
        h.sinceSource = body.since ? 'manual' : firstSeen ? 'firstSeen' : '';
      }
      for (const [k, v] of Object.entries(body.labels ?? {})) {
        if (v === null) delete h.labels[k];
        else h.labels[k] = v;
      }
      h.labels = { ...h.labels };
      // As the API: the archive's price and date are the host's as it
      // left; a change to them corrects that record.
      if (h.archive && body.price !== undefined) h.archive = { ...h.archive, price: h.price ? { ...h.price } : null };
      if (h.archive && body.since !== undefined) h.archive = { ...h.archive, since: h.since, sinceSource: h.sinceSource };
      h.phase = phaseOf(h);
      return HttpResponse.json(detail(h));
    }),

    http.post(`${API}/hosts/:ns/:name/archive`, async ({ request, params }) => {
      const { denied, body: raw, caller } = await accept(request);
      if (denied) return denied;
      const body = (raw ?? {}) as { reason?: string };
      const h = findHost(String(params.ns), String(params.name));
      if (!h || !reads(caller)(h.namespace)) return apiError(404, 'not_found', `meshihost ${String(params.ns)}/${String(params.name)} not found`);
      const no = need(caller, 'hosts.update', h.namespace);
      if (no) return no;
      const reason = body.reason ?? '';
      const length = [...reason].length;
      if (length > 1024) return apiError(422, 'invalid', `reason: must be at most 1024 characters, not ${length}`);
      const key = `${h.namespace}/${h.name}`;
      if (h.archive) return apiError(409, 'conflict', `meshihost ${key} is archived already`);
      if (h.consumer) {
        return apiError(409, 'conflict', `meshihost ${key} is claimed by ${h.consumer.kind} ${h.consumer.namespace}/${h.consumer.name}; a claimed host cannot be archived`);
      }
      const held = heldRefusal(h);
      if (held) return apiError(409, 'conflict', held);
      const waiting = state.operationRequests[key];
      if (waiting && !isOwnMove(waiting)) return apiError(409, 'conflict', `meshihost ${key} has a ${waiting.action} request (id ${waiting.id}) that is not done yet; wait for it`);
      const busy = cleaningUp(h);
      if (busy) return busy;
      const at = new Date(Math.floor(Date.now() / 1000) * 1000).toISOString().replace('.000Z', 'Z');
      // As the API: the server is given up, and its login with it.
      dropLogin(h, findAccount(h.namespace, h.account));
      // As the API: the host's effective price and date now; and as the
      // host controller then, an Archived history entry.
      h.archive = { reason, archivedBy: caller.principal.name, archivedAt: at, price: h.price ? { ...h.price } : null, since: h.since, sinceSource: h.sinceSource };
      h.history = [...h.history, { time: at, type: 'Archived', phase: '', action: '', state: '', operationID: '', by: caller.principal.name, message: reason }].slice(-100);
      h.historyAt = at;
      h.phase = phaseOf(h);
      return HttpResponse.json(detail(h));
    }),

    http.delete(`${API}/hosts/:ns/:name/archive`, async ({ request, params }) => {
      const { denied, caller } = await accept(request);
      if (denied) return denied;
      const h = findHost(String(params.ns), String(params.name));
      if (!h || !reads(caller)(h.namespace)) return apiError(404, 'not_found', `meshihost ${String(params.ns)}/${String(params.name)} not found`);
      const no = need(caller, 'hosts.update', h.namespace);
      if (no) return no;
      if (!h.archive) return apiError(409, 'conflict', `meshihost ${h.namespace}/${h.name} is not archived`);
      // As the API: nothing would sync a host whose account is gone.
      if (!findAccount(h.namespace, h.account)) {
        return apiError(
          409,
          'conflict',
          `meshihost ${h.namespace}/${h.name}: its account ${h.account} is gone; add the account again before restoring the host, or delete the host`,
        );
      }
      h.archive = null;
      h.phase = phaseOf(h);
      const at = new Date().toISOString();
      h.history = [...h.history, { time: at, type: 'Restored', phase: h.phase, action: '', state: '', operationID: '', by: '', message: '' }].slice(-100);
      h.historyAt = at;
      return HttpResponse.json(detail(h));
    }),

    http.delete(`${API}/hosts/:ns/:name`, async ({ request, params }) => {
      const { denied, caller } = await accept(request);
      if (denied) return denied;
      const h = findHost(String(params.ns), String(params.name));
      if (!h || !reads(caller)(h.namespace)) return apiError(404, 'not_found', 'not found');
      const no = need(caller, 'hosts.delete', h.namespace);
      if (no) return no;
      if (h.consumer || h.name.includes('claimed')) {
        return apiError(409, 'conflict', `meshihost ${h.namespace}/${h.name} is claimed by a machine`);
      }
      const held = heldRefusal(h);
      if (held) return apiError(409, 'conflict', held);
      const busy = stepsRefusal(h);
      if (busy) return busy;
      state.hosts = state.hosts.filter((x) => x !== h);
      delete state.operationRequests[`${h.namespace}/${h.name}`];
      return new HttpResponse(null, { status: 204 });
    }),

    http.post(`${API}/hosts/:ns/:name/actions`, async ({ request, params }) => {
      const { denied, body: raw, caller } = await accept(request);
      if (denied) return denied;
      const body = raw as { action: Operation['action']; force?: boolean; confirm?: string; params?: Record<string, string> | null; machineConfig?: string };
      const dryRun = new URL(request.url).searchParams.get('dryRun') === 'true';
      if (dryRun && body.action !== 'install') return apiError(400, 'bad_request', 'dryRun: only install can be checked without starting it');
      const h = findHost(String(params.ns), String(params.name));
      if (!h || !reads(caller)(h.namespace)) return apiError(404, 'not_found', 'not found');
      // As the API: the route needs hosts.operate, some actions a
      // permission of their own too, and force hosts.force.
      const own = ACTION_PERMISSION[body.action];
      const no =
        need(caller, 'hosts.operate', h.namespace) ??
        (own ? need(caller, own, h.namespace) : null) ??
        (body.force ? need(caller, 'hosts.force', h.namespace) : null);
      if (no) return no;
      const problems = paramProblems(body.action, body.params ?? {});
      if (body.machineConfig && body.action !== 'install') problems.push('machineConfig: only install takes one');
      if (problems.length) return apiError(422, 'invalid', problems.join('; '));
      if (body.action === 'release' && body.params?.disks === 'free') {
        // As the API: freeing the disks is no person's on a claimed host, needs a look, and the name typed where something known is lost.
        if (h.consumer) return claimedRefusal(h);
        const kept = state.disks[`${h.namespace}/${h.name}`];
        if (!kept?.survey) return apiError(409, 'conflict', `nobody has looked at the disks of ${hostTitle(h)}: look at it first, or release it with disks=ask`);
        if (kept.decision?.way === 'keep') {
          return apiError(
            422,
            'invalid',
            `params.disks: a server whose data is kept is not for others: take the decision about the disks of ${hostTitle(h)} back first, or release it with disks=ask`,
          );
        }
        const plan = mockPlan(h, kept, { way: 'erase', free: true });
        if (plan.needsName && body.confirm !== h.name) {
          return apiError(422, 'invalid', `confirm: type the host's name to confirm (${h.name}): ${mockDecision(plan, { way: 'erase' }, '', true, '').words}`);
        }
      }
      if (body.action === 'acquire-rescue' && body.confirm !== h.name) {
        return apiError(422, 'invalid', `confirm: type the host's name to confirm (${h.name})`);
      }
      const key = `${h.namespace}/${h.name}`;
      if (h.archive) return apiError(409, 'conflict', `meshihost ${key} is archived: meshi runs no operations on archived hosts; restore it first`);
      const back = giveBackRefusal(h, body.action);
      if (back) return back;
      const waiting = state.operationRequests[key];
      const hostOnly = body.action === 'hold' || body.action === 'release';
      const inTheWay = standsInTheWay(waiting, body.action);
      const refused = hostOnly ? holdRefusal(h, body.action, inTheWay ? waiting : undefined) : null;
      if (refused) return refused;
      if (inTheWay) {
        const what = `${/^[aeiou]/.test(waiting.action) ? 'an' : 'a'} ${waiting.action} request (id ${waiting.id})`;
        return apiError(
          409,
          'conflict',
          isOwnMove(waiting)
            ? isNewServerMove(waiting)
              ? `meshihost ${key} is a new server, and meshi moves it to the rescue system by itself: cancel that, or wait for it (${what})`
              : `meshihost ${key} restarted while it waited in the rescue system, and meshi moves it back there: cancel that, or wait for it (${what})`
            : waiting.action === 'acquire-rescue' && h.lastOperation?.id !== waiting.id
              ? `meshihost ${key} has ${what} that waits for its turn and has not started: withdraw it, then ask again`
              : `meshihost ${key} has ${what} that is not done yet; wait for it`,
        );
      }
      const busy = cleaningUp(h);
      if (busy) return busy;
      if (body.action === 'install') {
        // the check does not ask for the name
        const confirm = dryRun ? h.name : body.confirm;
        const refusal = installRefusal(h, findAccount(h.namespace, h.account), state.profiles, state.disks[key], body.params ?? {}, confirm, body.machineConfig);
        if (refusal) return refusal;
        if (dryRun) return HttpResponse.json(installCheck(body.machineConfig));
      }
      if (h.consumer && body.action === 'acquire-rescue') {
        return apiError(
          409,
          'conflict',
          `meshihost ${key} is claimed by ${h.consumer.kind} ${h.consumer.namespace}/${h.consumer.name}; acquire-rescue never runs on a claimed host`,
        );
      }
      if (body.action === 'acquire-rescue' && h.hold && h.hold.reason !== 'Install') return apiError(409, 'conflict', heldRefusal(h) ?? '');
      if (h.consumer && !body.force && POWER_ACTIONS.includes(body.action)) {
        return apiError(409, 'conflict', `meshihost ${key} is claimed by ${h.consumer.kind} ${h.consumer.namespace}/${h.consumer.name}; ${body.action} needs force`);
      }
      if ((body.action === 'inspect' || body.action === 'acquire') && !h.inspectionConfigured) {
        return apiError(422, 'invalid', `action: ${body.action} needs something to log in with: ${noLogin(h, findAccount(h.namespace, h.account))}`);
      }
      if (body.action === 'acquire-rescue') {
        if (h.phase === 'Missing') {
          return apiError(409, 'conflict', `meshiaccount ${h.namespace}/${h.account} does not list the server of meshihost ${key}; acquire-rescue needs it listed`);
        }
        const problem = rescueRefusal(h, findAccount(h.namespace, h.account));
        if (problem) return apiError(422, 'invalid', `action: ${problem}`);
        const lacks = ['rescue', 'power'].find((c) => !h.accountCapabilities.includes(c));
        if (lacks) {
          return apiError(422, 'invalid', `action: acquire-rescue needs the ${lacks} capability, which the ${h.provider} provider of meshiaccount ${h.namespace}/${h.account} lacks`);
        }
      }
      if (body.action === 'accept' && !isAcceptable(h.acquisition.state)) {
        return apiError(409, 'conflict', `meshihost ${key} needs no accept: its acquisition is ${h.acquisition.state || 'off'}`);
      }
      if (body.action === 'set-rdns') {
        const ip = body.params?.ip ?? '';
        if (!ownsAddress(h, ip)) {
          return apiError(
            422,
            'invalid',
            `params.ip: ${ip} is not one of the public addresses of meshihost ${key} (${[h.ipv4, h.ipv6].filter(Boolean).join(', ') || 'none known'})`,
          );
        }
        if (!h.accountCapabilities.includes('rdns')) {
          return apiError(422, 'invalid', `action: set-rdns needs the rdns capability, which the ${h.provider} provider of meshiaccount ${h.namespace}/${h.account} lacks`);
        }
      }
      // As the API: the request waits in an annotation, and the host
      // shows it as Pending until the host controller takes it up.
      const op = newOperation(body.action, caller.principal.name);
      if (body.action === 'set-rdns' && body.params) {
        const checked = checkPTRName(body.params.name ?? '');
        opParams.set(op, { ip: body.params.ip ?? '', name: 'name' in checked ? checked.name : '' });
      }
      if (body.action === 'accept' || body.action === 'hold') opNotes.set(op, (body.params?.note ?? '').trim());
      if (body.action === 'release') opDisks.set(op, body.params?.disks ?? 'ask');
      if (body.action === 'acquire-rescue') rescueThen.set(op, body.params?.then === 'wait' ? 'wait' : 'back');
      if (body.action === 'install' && body.params) {
        const { profile = '', profileSource, hostname = '', decision } = body.params;
        installParams.set(op, { profile, profileSource: profileSource === 'own' ? 'own' : 'published', hostname, ...(decision ? { decision } : {}) });
      }
      state.operationRequests[key] = op;
      // As the host controller: a new server is somebody's as soon as somebody uses it, but
      // not one that is moved from the rescue system into a fresh one, unless it is off.
      const stays = ruleHoldsOn(h) && rescueThen.get(op) === 'wait';
      if (!stays && !['refresh', 'inspect', 'acquire'].includes(op.action)) leftToPerson(state, h, `${holderText(op.requestedBy)} asked for ${op.action}`);
      return HttpResponse.json({ operation: op }, { status: 202 });
    }),

    http.delete(`${API}/hosts/:ns/:name/actions/:id`, async ({ request, params }) => {
      const { denied, caller } = await accept(request);
      if (denied) return denied;
      const h = findHost(String(params.ns), String(params.name));
      if (!h || !reads(caller)(h.namespace)) return apiError(404, 'not_found', `meshihost ${String(params.ns)}/${String(params.name)} not found`);
      const id = String(params.id);
      const key = `${h.namespace}/${h.name}`;
      const waiting = state.operationRequests[key];
      const req = waiting?.id === id ? waiting : undefined;
      const last = h.lastOperation?.id === id ? h.lastOperation : null;
      // As the API: hosts.operate, what the action needs besides, and hosts.force on a claimed host.
      const action = req?.action ?? last?.action;
      const own = action ? ACTION_PERMISSION[action] : null;
      const no =
        need(caller, 'hosts.operate', h.namespace) ??
        (own ? need(caller, own, h.namespace) : null) ??
        (action && h.consumer ? need(caller, 'hosts.force', h.namespace) : null);
      if (no) return no;
      if (last && stepsActive(last) && last.cleanup) {
        return apiError(409, 'conflict', `meshihost ${key}: ${last.action} (id ${id}) is cleaning up; its cleanup cannot be cancelled`);
      }
      if (!req) return apiError(404, 'not_found', `meshihost ${key} has no operation request ${id}`);
      if (new URL(request.url).searchParams.has('waiting') && last) {
        return apiError(409, 'conflict', `meshihost ${key}: ${req.action} has begun, and goes on`);
      }
      if (last && last.state === 'Running' && !last.step) {
        return apiError(409, 'conflict', `meshihost ${key}: ${req.action} is running and runs to its end`);
      }
      const answer = structuredClone(last ?? req);
      delete state.operationRequests[key];
      if (isNewServerMove(req)) leftToPerson(state, h, `somebody ${last ? 'cancelled' : 'withdrew'} the move that meshi had asked for`);
      // As the host controller then: an operation of several steps stops
      // after its step and cleans up (here in one step).
      if (last && stepsActive(last)) {
        h.lastOperation = { ...last, step: 'cleanup', stepIndex: 1, stepCount: 1, progress: '', cleanup: true };
      }
      return HttpResponse.json({ operation: answer }, { status: 202 });
    }),

    http.get(`${API}/accounts`, async ({ request }) => {
      const { denied, caller } = await accept(request);
      if (denied) return denied;
      const readable = reads(caller);
      const ns = new URL(request.url).searchParams.get('namespace');
      const items = state.accounts.filter((a) => readable(a.namespace) && (!ns || a.namespace === ns)).map((a) => shownAccount(state, a));
      return HttpResponse.json({ items });
    }),

    http.get(`${API}/accounts/:ns/:name`, async ({ request, params }) => {
      const { denied, caller } = await accept(request);
      if (denied) return denied;
      const a = findAccount(String(params.ns), String(params.name));
      if (!a || !reads(caller)(a.namespace)) return apiError(404, 'not_found', 'not found');
      return HttpResponse.json(shownAccount(state, a));
    }),

    http.post(`${API}/accounts`, async ({ request }) => {
      const { denied, body: raw, caller } = await accept(request);
      if (denied) return denied;
      const body = raw as AccountCreate;
      const no = need(caller, 'accounts.write', body.namespace ?? 'default');
      if (no) return no;
      const problems: string[] = [];
      const type = state.providerTypes.find((t) => t.name === body.type);
      if (!body.name) problems.push('name: is required');
      else if (!NAME_RE.test(body.name)) problems.push(`name: "${body.name}" is not a DNS-1123 subdomain`);
      if (!type) problems.push(`type: must be one of hetzner-robot, hetzner-cloud, not "${body.type}"`);
      if (type && body.credentials) {
        for (const f of type.fields) {
          if (f.required && !body.credentials[f.key]) problems.push(`credentials.${f.key}: is required for provider type ${type.name}`);
        }
        for (const k of Object.keys(body.credentials)) {
          if (!type.fields.some((f) => f.key === k)) problems.push(`credentials.${k}: is not a setting of provider type ${type.name}`);
        }
        if (body.credentials.token === 'bad-token') problems.push('credentials.token: is not a token the provider accepts');
      }
      if (body.syncInterval === '10s') problems.push('syncInterval: must be at least 1m0s, not 10s');
      const ns = body.namespace ?? 'default';
      const inspection = body.inspection
        ? nextInspection({ namespace: ns, name: body.name, inspection: null, ssh: null }, body.inspection)
        : null;
      if (typeof inspection === 'string') problems.push(inspection);
      if (problems.length) return apiError(422, 'invalid', problems.join('; '));
      if (findAccount(ns, body.name)) return apiError(409, 'conflict', `meshiaccount ${ns}/${body.name} already exists`);
      const acct: Account = {
        namespace: ns,
        name: body.name,
        type: body.type,
        description: body.description ?? '',
        paused: body.paused ?? false,
        syncInterval: body.syncInterval ?? '15m0s',
        credentialsSecret: body.existingSecret || `${body.name}-credentials`,
        hostLabels: body.hostLabels ?? {},
        inspection: inspection && typeof inspection !== 'string' ? inspection.inspection : null,
        // As the API: left out, the server's default; null writes no setting.
        acquisition: withDefault(
          nextAcquisition(null, body.acquisition === undefined ? { enabled: info().acquisitionDefault } : body.acquisition),
          body.acquisition,
          Boolean(inspection && typeof inspection !== 'string' && inspection.inspection?.sshKeySecret),
        ),
        ssh: inspection && typeof inspection !== 'string' ? inspection.ssh : null,
        keysAtISP: [],
        ready: false,
        synced: false,
        message: '',
        lastSyncTime: null,
        lastSyncAttempt: null,
        lastSyncError: '',
        hosts: 0,
        capabilities: [],
        conditions: [],
        createdAt: new Date().toISOString(),
      };
      const refused = newServersRefusal(null, acct, () => need(caller, 'hosts.install', ns)) ?? requiredRefusal(null, acct, true);
      if (refused) return refused;
      state.accounts.push(acct);
      state.accounts.sort((a, b) => (a.namespace + '/' + a.name).localeCompare(b.namespace + '/' + b.name));
      return HttpResponse.json(acct, { status: 201 });
    }),

    http.patch(`${API}/accounts/:ns/:name`, async ({ request, params }) => {
      const { denied, body: raw, caller } = await accept(request);
      if (denied) return denied;
      const body = raw as AccountPatch;
      const a = findAccount(String(params.ns), String(params.name));
      if (!a || !reads(caller)(a.namespace)) return apiError(404, 'not_found', 'not found');
      const no = need(caller, 'accounts.write', a.namespace);
      if (no) return no;
      if (body.syncInterval === '10s') return apiError(422, 'invalid', 'syncInterval: must be at least 1m0s, not 10s');
      const inspection = body.inspection ? nextInspection(a, body.inspection) : null;
      if (typeof inspection === 'string') return apiError(422, 'invalid', inspection);
      const newKey =
        body.inspection !== undefined &&
        (Boolean(body.inspection?.sshPrivateKey) || (inspection?.inspection.sshKeySecret ?? '') !== (a.inspection?.sshKeySecret ?? ''));
      const acquisition = nextAcquisition(a.acquisition, body.acquisition);
      const after = { ...a, acquisition, inspection: body.inspection === undefined ? a.inspection : (inspection?.inspection ?? null) };
      const refused =
        (newKey ? keyInUse(state, a) : null) ??
        newServersRefusal(a, after, () => need(caller, 'hosts.install', a.namespace)) ??
        requiredRefusal(a, after, body.acquisition?.rescue?.required === true) ??
        (newKey ? oldKeyRefusal(state, a, body.force === true) : null);
      if (refused) return refused;
      if (body.description !== undefined) a.description = body.description;
      if (body.paused !== undefined) a.paused = body.paused;
      if (body.syncInterval !== undefined) a.syncInterval = body.syncInterval || '15m0s';
      if (body.hostLabels !== undefined) a.hostLabels = body.hostLabels;
      if (body.inspection !== undefined) {
        a.inspection = inspection?.inspection ?? null;
        a.ssh = inspection?.ssh ?? null;
      }
      a.acquisition = acquisition;
      return HttpResponse.json(shownAccount(state, a));
    }),

    http.delete(`${API}/accounts/:ns/:name`, async ({ request, params }) => {
      const { denied, caller } = await accept(request);
      if (denied) return denied;
      const a = findAccount(String(params.ns), String(params.name));
      if (!a || !reads(caller)(a.namespace)) return apiError(404, 'not_found', 'not found');
      const no = need(caller, 'accounts.write', a.namespace);
      if (no) return no;
      // As the API: no account whose host, archived ones included, has an
      // operation of several steps under way.
      for (const h of state.hosts) {
        if (h.namespace !== a.namespace || h.account !== a.name) continue;
        const held = heldRefusal(h);
        if (held) return apiError(409, 'conflict', `meshiaccount ${a.namespace}/${a.name} cannot be deleted while one of its hosts is held: ${held}`);
        const busy = stepsRefusal(h);
        if (busy) return busy;
      }
      state.accounts = state.accounts.filter((x) => x !== a);
      // As the API: the account's hosts go with it, its archived hosts
      // stay (they have no owner).
      const goes = (h: HostDetail) => h.namespace === a.namespace && h.account === a.name && !h.archive;
      for (const h of state.hosts) {
        if (goes(h)) delete state.operationRequests[`${h.namespace}/${h.name}`];
      }
      state.hosts = state.hosts.filter((h) => !goes(h));
      return new HttpResponse(null, { status: 204 });
    }),

    // A new key: FAKE_KEYS.second, or .first when the account has that.
    http.post(`${API}/accounts/:ns/:name/ssh-key`, async ({ request, params }) => {
      const { denied, body, caller } = await accept(request);
      if (denied) return denied;
      const a = findAccount(String(params.ns), String(params.name));
      if (!a || !reads(caller)(a.namespace)) return apiError(404, 'not_found', 'not found');
      const no = need(caller, 'accounts.write', a.namespace);
      if (no) return no;
      if (!a.inspection) {
        return apiError(
          422,
          'invalid',
          `inspection: meshiaccount ${a.namespace}/${a.name} has no SSH settings (spec.inspection); turn SSH on first`,
        );
      }
      const busy = keyInUse(state, a) ?? oldKeyRefusal(state, a, (body as { force?: boolean } | undefined)?.force === true);
      if (busy) return busy;
      const second = a.ssh?.publicKey.startsWith(FAKE_KEYS.second.key) ?? false;
      a.inspection = { ...a.inspection, sshKeySecret: `${a.name}-ssh` };
      a.ssh = fakeSSH(second ? 'first' : 'second', a.namespace, a.name, true);
      return HttpResponse.json(shownAccount(state, a));
    }),

    http.post(`${API}/accounts/:ns/:name/sync`, async ({ request, params }) => {
      const { denied, caller } = await accept(request);
      if (denied) return denied;
      const a = findAccount(String(params.ns), String(params.name));
      if (!a || !reads(caller)(a.namespace)) return apiError(404, 'not_found', 'not found');
      const no = need(caller, 'accounts.sync', a.namespace);
      if (no) return no;
      return HttpResponse.json(shownAccount(state, a), { status: 202 });
    }),
  ];
}
