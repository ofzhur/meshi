// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// install in the mock API (mockApi.ts): its parameters, the refusals the
// API makes before anything is written, and what the host controller
// records when an installation ends well. The steps between are set by
// the tests, on the host's lastOperation.

import type { Account, HostDetail, HostDisks, InstallCheck, InstallParams, MachineConfigFacts, Operation, OSProfile, PublishedProfile } from '../api/types';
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

const TAKES = ['decision', 'hostname', 'networkFromConfig', 'profile', 'profileSource'];

/** As v1alpha1.CheckParams for install: "field: problem". */
export function installParamProblems(params: Record<string, string>): string[] {
  const out = Object.keys(params)
    .sort()
    .filter((k) => !TAKES.includes(k))
    .map((k) => `params.${k}: install takes no parameter ${k} (it takes profile, profileSource, hostname, decision and networkFromConfig)`);
  if (!params.profile) out.push('params.profile: is required');
  if (params.profileSource !== 'published' && params.profileSource !== 'own') {
    out.push(`params.profileSource: "${params.profileSource ?? ''}" is neither published nor own`);
  }
  const hostname = checkHostname(params.hostname ?? '');
  if (hostname) out.push(`params.hostname: ${hostname}`);
  if ('decision' in params && !/^[0-9a-f]{64}$/.test(params.decision ?? '')) out.push('params.decision: is not the hash of a decision (64 hex digits)');
  if ('networkFromConfig' in params && params.networkFromConfig !== 'true') {
    out.push(`params.networkFromConfig: "${params.networkFromConfig ?? ''}" is not true: leave it out to have the network in the machine configuration checked`);
  }
  return out;
}

const line = (text: string, key: string) => new RegExp(`^ *${key}: *(\\S+) *$`, 'm').exec(text)?.[1] ?? '';

/** What ump reads from a machine configuration, by a few of its lines. */
function machineFacts(text: string): MachineConfigFacts {
  return {
    type: line(text, 'type') === 'controlplane' ? 'controlplane' : 'worker',
    cluster: line(text, 'clusterName'),
    endpoint: line(text, 'endpoint'),
    volumes: /^kind: (?:UserVolumeConfig|RawVolumeConfig)$/m.test(text),
  };
}

/** Why meshi does not take a machine configuration, or the want of one, for an install, as "field: problem"; null when it does. */
function configProblem(h: HostDetail, params: Record<string, string>, os: string, config: string): string | null {
  if (!os.startsWith('talos')) {
    if (config) return `machineConfig: only Talos takes a machine configuration, and the profile ${params.profileSource}/${params.profile} is for ${os}`;
    return params.networkFromConfig ? 'params.networkFromConfig: only Talos takes it' : null;
  }
  if (!config) return 'machineConfig: is required: Talos needs a machine configuration, as talosctl gen config writes one for each kind of machine';
  if (!/^version: v1alpha1$/m.test(config) || !/^machine:$/m.test(config)) {
    return 'machineConfig: the machine configuration is not complete: no document has version: v1alpha1 and machine, and Talos would wait in its maintenance mode for one that has';
  }
  const name = line(config, 'hostname');
  if (name && name.toLowerCase() !== params.hostname?.toLowerCase()) {
    return `params.hostname: the machine configuration names the host "${name}", and the request "${params.hostname}": change one of them; each machine of a cluster needs a name of its own`;
  }
  if (/^ *interfaces:$/m.test(config) && !config.includes(h.ipv4) && !params.networkFromConfig) {
    return `params.networkFromConfig: the machine configuration sets up the network itself and does not name ${h.ipv4}: the server may not come back. Give the address to one of its links, or say that its network is right as it is (networkFromConfig)`;
  }
  return null;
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
 * written; null when it does. kept is what GET …/disks answers from, and
 * config the machine configuration of the request.
 */
export function installRefusal(
  h: HostDetail,
  account: Account | undefined,
  profiles: MockProfiles,
  kept: HostDisks | undefined,
  params: Record<string, string>,
  confirm: string | undefined,
  config = '',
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
  const os = profileOS(profile);
  const file = configProblem(h, params, os, config);
  if (file) return apiError(422, 'invalid', file);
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
  const systems = d.disks.filter((x) => x.use === 'system').length;
  if (os.startsWith('talos') && d.way === 'disks' && systems > 1) {
    return apiError(409, 'conflict', `Talos takes one disk, and the decision about the disks of ${title} gives it ${systems}: decide again`);
  }
  return null;
}

/** The system of a profile: of one of your own that nobody checked yet, what its YAML says, as the API reads it. */
function profileOS(p: OSProfile | PublishedProfile): string {
  return p.os || (p.source === 'own' ? (/^os:[ \t]*(.*)$/m.exec(p.yaml)?.[1]?.trim() ?? '') : '');
}

/** What the check of an install answers, where nothing stands in its way. */
export function installCheck(config = ''): InstallCheck {
  return { machineConfig: config ? machineFacts(config) : null };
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
  const talos = !!profile && profileOS(profile).startsWith('talos');
  const system = talos ? 'Talos (v1.15.0)' : systemTitle(profile?.os ?? p.profile);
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
      admin: talos ? '' : 'ump',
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
      afterwards: { operationID: req.id, at: now, result: talos ? 'NotLooked' : 'Passed', missing: [] },
      ...(talos ? { survey: null, lastCheck: null } : {}),
      resourceVersion: String(Number(kept.resourceVersion || '0') + 1),
    };
    noteDisks(h, disks[key]);
  }
  if (talos) {
    if (h.disks) h.disks = { ...h.disks, word: 'not-looked', sentence: '', reason: 'Talos has no SSH, so nobody can look at its disks while it runs' };
    if (h.ssh) h.ssh = { ...h.ssh, terminalProblem: 'no-ssh', terminalMessage: 'This server does not accept SSH, so there is no terminal for it. Some systems have no SSH at all, Talos for example: use talosctl there.' };
  }
  op.message = message;
  const { id, action, requestedBy: by } = op;
  h.history = [
    ...h.history,
    { time: now, type: 'Installed', phase: '', action: '', state: '', operationID: id, by, message: `${system} as ${p.hostname}, profile ${p.profileSource}/${p.profile}${talos ? '; no SSH' : ''}` },
    { time: now, type: 'Operation', phase: '', action, state: 'Succeeded', operationID: id, by, message },
  ];
  h.historyAt = now;
}
