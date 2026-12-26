// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// install in the mock API (mockApi.ts): its parameters, the refusals the
// API makes before anything is written, and what the host controller
// records when an installation ends well. The steps between are set by
// the tests, on the host's lastOperation.

import type { Account, HostDetail, HostDisks, InstallParams, Operation } from '../api/types';
import { isNotAcquired } from '../lib/acquisition';
import { ruleElsewhere } from '../lib/decision';
import { heldRefusal, holdDay, holderText } from '../lib/hold';
import { hostTitle } from '../lib/host';
import { checkHostname, systemTitle } from '../lib/install';
import { FIRST_HOST_KEY_LABEL } from '../lib/rescue';
import { apiError } from './mockAuth';
import { mockFree, mockKeepWhy, noteDisks } from './mockDisks';
import type { MockProfiles } from './mockProfiles';
import { waitsInRescue } from './mockRescue';

/** The parameters of the install requests waiting, by request. */
export const installParams = new WeakMap<Operation, InstallParams>();

const TAKES = ['decision', 'hostname', 'profile', 'profileSource'];

/** As v1alpha1.CheckParams for install: "field: problem". */
export function installParamProblems(params: Record<string, string>): string[] {
  const out = Object.keys(params)
    .sort()
    .filter((k) => !TAKES.includes(k))
    .map((k) => `params.${k}: install takes no parameter ${k} (it takes profile, profileSource, hostname and decision)`);
  if (!params.profile) out.push('params.profile: is required');
  if (params.profileSource !== 'published' && params.profileSource !== 'own') {
    out.push(`params.profileSource: "${params.profileSource ?? ''}" is neither published nor own`);
  }
  const hostname = checkHostname(params.hostname ?? '');
  if (hostname) out.push(`params.hostname: ${hostname}`);
  if ('decision' in params && !/^[0-9a-f]{64}$/.test(params.decision ?? '')) out.push('params.decision: is not the hash of a decision (64 hex digits)');
  return out;
}

/** How long ago a time was, as the API says it in a refusal: "2 minutes ago"; a day ago or longer by its day. */
function ago(at: string | null, now: number): string {
  const s = Math.floor((now - Date.parse(at ?? '')) / 1000);
  if (!Number.isFinite(s) || s < 60) return 'just now';
  if (s < 120) return 'a minute ago';
  if (s < 3600) return `${Math.floor(s / 60)} minutes ago`;
  if (s < 7200) return 'an hour ago';
  if (s < 86400) return `${Math.floor(s / 3600)} hours ago`;
  return `on ${holdDay(at, now)}`;
}

/** As v1alpha1's newHostKeyProblem: the refusal of an account that does not trust a rescue system's first host key. */
export function newHostKeyRefusal(): string {
  return `Hetzner Cloud reports no host key for its rescue system: turn on "${FIRST_HOST_KEY_LABEL}" in the account's settings (spec.acquisition.rescue.trustFirstHostKey)`;
}

/**
 * As the API: why a host takes no install now, before anything is
 * written; null when it does. kept is what GET …/disks answers from.
 */
export function installRefusal(
  h: HostDetail,
  account: Account | undefined,
  profiles: MockProfiles,
  kept: HostDisks | undefined,
  params: Record<string, string>,
  confirm: string | undefined,
  now: number = Date.now(),
): Response | null {
  const title = hostTitle(h);
  const key = `${h.namespace}/${h.name}`;
  if (confirm !== h.name) return apiError(422, 'invalid', `confirm: type the host's name to confirm (${h.name})`);
  if (h.consumer) {
    return apiError(409, 'conflict', `meshihost ${key} is claimed by ${h.consumer.kind.toLowerCase()} ${h.consumer.namespace}/${h.consumer.name}; install never runs on a claimed host`);
  }
  if (h.hold && h.hold.reason !== 'Install') return apiError(409, 'conflict', heldRefusal(h) ?? '');
  const lacks = ['rescue', 'power'].find((c) => !h.accountCapabilities.includes(c));
  if (lacks) {
    return apiError(
      422,
      'invalid',
      `action: install needs the ${lacks} capability, which the ${h.provider} provider of meshiaccount ${h.namespace}/${h.account} lacks (it has: ${h.accountCapabilities.join(', ')})`,
    );
  }
  if (account?.paused) return apiError(409, 'conflict', `meshiaccount ${h.namespace}/${h.account} is paused; its hosts take no operations until it is resumed`);
  if (h.phase === 'Missing') return apiError(409, 'conflict', `meshiaccount ${h.namespace}/${h.account} does not list the server of ${title}; install needs it listed`);
  // Pending only because of its disks is no refusal: the decision decides.
  if (isNotAcquired(h.acquisition.state)) return apiError(409, 'conflict', `${title} is Pending: acquire or accept it first`);
  if (!h.detailsUpdated) return apiError(409, 'conflict', `${title} is Pending: its details are not read yet: refresh it first`);
  if (!account?.inspection?.sshKeySecret) {
    return apiError(422, 'invalid', "action: install needs the account's SSH key: meshi arms the rescue system with it, and the new system's administrator gets its public half");
  }
  if (account.type === 'hetzner-cloud' && !account.inspection.passwordToNewHostKey && !account.acquisition?.rescue?.trustFirstHostKey) {
    return apiError(422, 'invalid', `action: ${newHostKeyRefusal()}`);
  }
  if (!h.ipv4) return apiError(422, 'invalid', 'action: install needs an IPv4 address to reach the server at, and the server has none');
  const profile =
    params.profileSource === 'own'
      ? profiles.own.find((p) => p.namespace === h.namespace && p.name === params.profile)
      : profiles.catalogue.profiles.find((p) => p.name === params.profile);
  if (!profile) {
    return apiError(
      422,
      'invalid',
      params.profileSource === 'own'
        ? `params.profile: namespace ${h.namespace} has no MeshiOSProfile ${params.profile ?? ''}`
        : `params.profile: ump's storage publishes no profile ${params.profile ?? ''}`,
    );
  }
  if (!profile.installable) return apiError(422, 'invalid', `params.profile: ${profile.reason || 'meshi cannot install it'}`);
  // In the API's order: without params.decision only blank disks nobody
  // decided about are installed on.
  const d = kept?.decision ?? null;
  if (d && ruleElsewhere(d, h) && (!params.decision || params.decision === d.hash)) {
    return apiError(
      409,
      'conflict',
      `only the account's rule for new servers decided about ${title}, and that holds for an install only while the server waits in the rescue system: decide about its disks`,
    );
  }
  if (!params.decision) {
    if (d) return apiError(409, 'conflict', `${holderText(d.by)} decided about ${title} ${ago(d.at, now)}: install with that decision`);
    if (kept?.survey?.word !== 'blank') return apiError(409, 'conflict', `${title} has data, and nobody decided what happens to it`);
    return null;
  }
  if (!d) return apiError(409, 'conflict', `the decision about the disks of ${title} was taken back: decide again`);
  if (params.decision !== d.hash) return apiError(409, 'conflict', `${holderText(d.by)} decided something else about ${title} ${ago(d.at, now)}`);
  const free = mockFree(kept, now, h);
  if (free.reason === 'Changed' || free.reason === 'RunOut') return apiError(409, 'conflict', free.message);
  const why = d.way === 'keep' ? mockKeepWhy(h) : '';
  if (why) {
    return apiError(409, 'conflict', `${title} ${waitsInRescue(h) ? 'waits' : 'is still'} in the rescue system, and an install that keeps its data cannot start there: ${why}`);
  }
  if (d.way === 'keep' && profile.keepReason) return apiError(422, 'invalid', `params.profile: ${profile.keepReason}`);
  return null;
}

/**
 * Does what the host controller does when an installation ends well: the
 * host is held, the installation is recorded, the decision it used is
 * gone, and the look afterwards found everything that was to stay.
 */
export function installed(h: HostDetail, disks: Record<string, HostDisks>, req: Operation, op: Operation, profiles: MockProfiles, now: string): void {
  const p = installParams.get(req);
  if (!p) return;
  const key = `${h.namespace}/${h.name}`;
  const profile =
    p.profileSource === 'own'
      ? profiles.own.find((x) => x.namespace === h.namespace && x.name === p.profile)
      : profiles.catalogue.profiles.find((x) => x.name === p.profile);
  const system = systemTitle(profile?.os ?? p.profile);
  const kept = disks[key];
  const message = `${system} is installed as ${p.hostname}. Held until someone releases it`;
  h.hold = { reason: 'Install', operationID: req.id, by: req.requestedBy, at: now, note: '' };
  h.installs = [
    ...h.installs,
    {
      operationID: req.id,
      profile: p.profile,
      profileSource: p.profileSource,
      hostname: p.hostname,
      system,
      admin: 'ump',
      rescueVersion: '2026.12.16',
      imageVersion: '2026.12.16',
      by: req.requestedBy,
      startedAt: now,
      finishedAt: now,
      state: 'Succeeded' as const,
      message,
      way: kept?.decision?.way || 'erase',
      decision: kept?.decision?.hash ?? '',
      kept: kept?.decision?.way === 'keep' ? kept.decision.kept : 0,
      keptRoot: kept?.decision?.keepRoot ? `/old-root-${now.slice(0, 10).replaceAll('-', '')}` : '',
    },
  ].slice(-10);
  if (kept) {
    disks[key] = {
      ...kept,
      decision: null,
      written: null,
      afterwards: { operationID: req.id, at: now, result: 'Passed', missing: [] },
      resourceVersion: String(Number(kept.resourceVersion || '0') + 1),
    };
    noteDisks(h, disks[key]);
  }
  op.message = message;
  const { id, action, requestedBy: by } = op;
  h.history = [
    ...h.history,
    { time: now, type: 'Installed', phase: '', action: '', state: '', operationID: id, by, message: `${system} as ${p.hostname}, profile ${p.profileSource}/${p.profile}` },
    { time: now, type: 'Operation', phase: '', action, state: 'Succeeded', operationID: id, by, message },
  ];
  h.historyAt = now;
}
