// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// A stateful fake of the inventory API (docs/api.md) for MSW: enough of
// its behaviour (auth, filters, merge patches, operations, validation)
// for the UI's tests.

import { http, HttpResponse } from 'msw';
import type {
  Account,
  AccountCreate,
  AccountPatch,
  HostDetail,
  HostPatch,
  Operation,
  ProviderType,
  Summary,
} from '../api/types';
import { accounts, hosts, info, providerTypes } from './fixtures';

export const ADMIN_TOKEN = 'admin-token';
export const VIEWER_TOKEN = 'viewer-token';

export interface RecordedRequest {
  method: string;
  path: string;
  body: unknown;
}

export interface MockState {
  hosts: HostDetail[];
  accounts: Account[];
  providerTypes: ProviderType[];
  requests: RecordedRequest[];
  /**
   * Operation requests by "namespace/name", as the real API keeps them in
   * an annotation until the host controller is done with them. Until the
   * controller takes one up, the host shows it as its lastOperation,
   * Pending.
   */
  operationRequests: Record<string, Operation>;
}

export function createMockState(): MockState {
  return { hosts: hosts(), accounts: accounts(), providerTypes, requests: [], operationRequests: {} };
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
  h.lastOperation = op;
  if (opState === 'Succeeded' || opState === 'Failed') delete state.operationRequests[key];
  return op;
}

/** A host as the API shows it: with a request the host controller has not taken up as its lastOperation. */
function shown(state: MockState, h: HostDetail): HostDetail {
  const req = state.operationRequests[`${h.namespace}/${h.name}`];
  if (!req || h.lastOperation?.id === req.id) return h;
  return { ...h, lastOperation: req };
}

/** The requests that changed something, for assertions. */
export function mutations(state: MockState): RecordedRequest[] {
  return state.requests.filter((r) => r.method !== 'GET');
}

const API = '*/api/v1';

function apiError(status: number, code: string, message: string) {
  return HttpResponse.json({ error: { code, message } }, { status });
}

function roleOf(request: Request): 'admin' | 'viewer' | null {
  const auth = request.headers.get('Authorization');
  if (auth === `Bearer ${ADMIN_TOKEN}`) return 'admin';
  if (auth === `Bearer ${VIEWER_TOKEN}`) return 'viewer';
  return null;
}

/** Checks the token; an error answer, or null to go on. */
function guard(request: Request) {
  const role = roleOf(request);
  if (!role) {
    return HttpResponse.json(
      { error: { code: 'unauthorized', message: 'missing or unknown bearer token' } },
      { status: 401, headers: { 'WWW-Authenticate': 'Bearer' } },
    );
  }
  if (role === 'viewer' && request.method !== 'GET') return apiError(403, 'forbidden', 'the viewer role may only read');
  return null;
}

function toHost(h: HostDetail) {
  const { details: _d, inspection: _i, accountCapabilities: _c, inspectionConfigured: _ic, ...rest } = h;
  return rest;
}

function phaseOf(h: HostDetail): HostDetail['phase'] {
  if (h.conditions.some((c) => c.type === 'Listed' && c.status === 'False')) return 'Missing';
  if (h.consumer) return 'Claimed';
  if (h.maintenance) return 'Maintenance';
  if (!h.detailsUpdated) return 'Pending';
  return 'Available';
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

function summary(state: MockState, ns: string | null): Summary {
  const hs = state.hosts.filter((h) => !ns || h.namespace === ns);
  const s: Summary = {
    hosts: {
      total: hs.length,
      byPhase: { Pending: 0, Available: 0, Maintenance: 0, Claimed: 0, Missing: 0 },
      byProvider: {},
      byLocation: {},
      byPower: { on: 0, off: 0, unknown: 0 },
    },
    capacity: { cores: 0, threads: 0, memoryBytes: 0, diskBytes: 0 },
    monthlyCost: [],
    accounts: { total: 0, ready: 0, failing: 0 },
  };
  const cost = new Map<string, number>();
  for (const h of hs) {
    s.hosts.byPhase[h.phase]++;
    s.hosts.byProvider[h.provider] = (s.hosts.byProvider[h.provider] ?? 0) + 1;
    s.hosts.byLocation[h.location] = (s.hosts.byLocation[h.location] ?? 0) + 1;
    s.hosts.byPower[h.power]++;
    if (h.phase !== 'Missing' && h.hardware) {
      s.capacity.cores += h.hardware.cpu.cores;
      s.capacity.threads += h.hardware.cpu.threads || h.hardware.cpu.cores;
      s.capacity.memoryBytes += h.hardware.memoryBytes;
      s.capacity.diskBytes += h.hardware.disks.reduce((n, d) => n + d.sizeBytes, 0);
    }
    if (h.price) {
      const monthly = h.price.period === 'hour' ? h.price.amount * 730 : h.price.amount;
      cost.set(h.price.currency, (cost.get(h.price.currency) ?? 0) + monthly);
    }
  }
  s.monthlyCost = [...cost.entries()].map(([currency, amount]) => ({ currency, amount: Math.round(amount * 100) / 100 }));
  const as = state.accounts.filter((a) => !ns || a.namespace === ns);
  s.accounts = { total: as.length, ready: as.filter((a) => a.ready).length, failing: as.filter((a) => !a.ready || !a.synced).length };
  return s;
}

let opCounter = 0;

function newOperation(action: Operation['action'], role: string): Operation {
  opCounter++;
  return {
    id: `op${String(opCounter).padStart(14, '0')}`,
    action,
    state: 'Pending',
    message: '',
    requestedBy: role,
    requestedAt: new Date().toISOString(),
    startedAt: null,
    finishedAt: null,
  };
}

const NAME_RE = /^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$/;

export function handlers(state: MockState) {
  const record = async (request: Request) => {
    const url = new URL(request.url);
    let body: unknown = undefined;
    if (request.method !== 'GET' && request.method !== 'DELETE') {
      const text = await request.clone().text();
      body = text ? (JSON.parse(text) as unknown) : undefined;
    }
    state.requests.push({ method: request.method, path: url.pathname + url.search, body });
    return body;
  };

  const findHost = (ns: string, name: string) => state.hosts.find((h) => h.namespace === ns && h.name === name);
  const findAccount = (ns: string, name: string) => state.accounts.find((a) => a.namespace === ns && a.name === name);

  return [
    http.get(`${API}/info`, async ({ request }) => {
      await record(request);
      const denied = guard(request);
      if (denied) return denied;
      // As the API: the default namespace and those of the accounts and hosts.
      const base = info(roleOf(request) ?? 'admin');
      const namespaces = [
        ...new Set([base.defaultNamespace, ...state.accounts.map((a) => a.namespace), ...state.hosts.map((h) => h.namespace)]),
      ].sort();
      return HttpResponse.json({ ...base, namespaces });
    }),

    http.get(`${API}/provider-types`, async ({ request }) => {
      await record(request);
      return guard(request) ?? HttpResponse.json(state.providerTypes);
    }),

    http.get(`${API}/summary`, async ({ request }) => {
      await record(request);
      const denied = guard(request);
      if (denied) return denied;
      return HttpResponse.json(summary(state, new URL(request.url).searchParams.get('namespace')));
    }),

    http.get(`${API}/hosts`, async ({ request }) => {
      await record(request);
      const denied = guard(request);
      if (denied) return denied;
      const p = new URL(request.url).searchParams;
      const list = (k: string) => (p.get(k) ? (p.get(k) ?? '').split(',') : null);
      const ns = p.get('namespace');
      const account = p.get('account');
      const phase = list('phase');
      const provider = list('provider');
      const location = list('location');
      const power = list('power');
      const q = (p.get('q') ?? '').toLowerCase();
      const selector = p.get('selector') ?? '';
      const items = [];
      for (const h of state.hosts) {
        if (ns && h.namespace !== ns) continue;
        if (account && h.account !== account) continue;
        if (phase && !phase.includes(h.phase)) continue;
        if (provider && !provider.includes(h.provider)) continue;
        if (location && !location.includes(h.location)) continue;
        if (power && !power.includes(h.power)) continue;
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
      items.sort((a, b) => (a.namespace + '/' + a.name).localeCompare(b.namespace + '/' + b.name));
      return HttpResponse.json({ items, total: items.length });
    }),

    http.get(`${API}/hosts/:ns/:name`, async ({ request, params }) => {
      await record(request);
      const denied = guard(request);
      if (denied) return denied;
      const h = findHost(String(params.ns), String(params.name));
      if (!h) return apiError(404, 'not_found', `meshihost ${String(params.ns)}/${String(params.name)} not found`);
      return HttpResponse.json(shown(state, h));
    }),

    http.patch(`${API}/hosts/:ns/:name`, async ({ request, params }) => {
      const body = (await record(request)) as HostPatch;
      const denied = guard(request);
      if (denied) return denied;
      const h = findHost(String(params.ns), String(params.name));
      if (!h) return apiError(404, 'not_found', `meshihost ${String(params.ns)}/${String(params.name)} not found`);
      for (const k of Object.keys(body.labels ?? {})) {
        if (k.startsWith('meshi.zhurko.de/')) {
          return apiError(422, 'invalid', `labels: key "${k}" is meshi's own (meshi.zhurko.de/...); it cannot be set or removed`);
        }
      }
      if (body.maintenance !== undefined) h.maintenance = body.maintenance;
      if (body.description !== undefined) h.description = body.description;
      for (const [k, v] of Object.entries(body.labels ?? {})) {
        if (v === null) delete h.labels[k];
        else h.labels[k] = v;
      }
      h.labels = { ...h.labels };
      h.phase = phaseOf(h);
      return HttpResponse.json(structuredClone(shown(state, h)));
    }),

    http.delete(`${API}/hosts/:ns/:name`, async ({ request, params }) => {
      await record(request);
      const denied = guard(request);
      if (denied) return denied;
      const h = findHost(String(params.ns), String(params.name));
      if (!h) return apiError(404, 'not_found', 'not found');
      if (h.consumer || h.name.includes('claimed')) {
        return apiError(409, 'conflict', `meshihost ${h.namespace}/${h.name} is claimed by a machine`);
      }
      state.hosts = state.hosts.filter((x) => x !== h);
      delete state.operationRequests[`${h.namespace}/${h.name}`];
      return new HttpResponse(null, { status: 204 });
    }),

    http.post(`${API}/hosts/:ns/:name/actions`, async ({ request, params }) => {
      const body = (await record(request)) as { action: Operation['action']; force?: boolean };
      const denied = guard(request);
      if (denied) return denied;
      const h = findHost(String(params.ns), String(params.name));
      if (!h) return apiError(404, 'not_found', 'not found');
      const key = `${h.namespace}/${h.name}`;
      const waiting = state.operationRequests[key];
      if (waiting) {
        return apiError(
          409,
          'conflict',
          `meshihost ${key} has a ${waiting.action} request (id ${waiting.id}) that is not done yet; wait for it`,
        );
      }
      if (h.consumer && !body.force && body.action !== 'refresh' && body.action !== 'inspect') {
        return apiError(409, 'conflict', `meshihost ${key} is claimed by ${h.consumer.kind} ${h.consumer.namespace}/${h.consumer.name}; ${body.action} needs force`);
      }
      if (body.action === 'inspect' && !h.inspectionConfigured) {
        return apiError(422, 'invalid', `action: inspect needs inspection settings (an SSH key) on ${h.account}`);
      }
      // As the API: the request waits in an annotation, and the host
      // shows it as Pending until the host controller takes it up.
      const op = newOperation(body.action, roleOf(request) ?? 'admin');
      state.operationRequests[key] = op;
      return HttpResponse.json({ operation: op }, { status: 202 });
    }),

    http.get(`${API}/accounts`, async ({ request }) => {
      await record(request);
      const denied = guard(request);
      if (denied) return denied;
      const ns = new URL(request.url).searchParams.get('namespace');
      const items = state.accounts.filter((a) => !ns || a.namespace === ns);
      return HttpResponse.json({ items });
    }),

    http.post(`${API}/accounts`, async ({ request }) => {
      const body = (await record(request)) as AccountCreate;
      const denied = guard(request);
      if (denied) return denied;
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
      if (problems.length) return apiError(422, 'invalid', problems.join('; '));
      const ns = body.namespace ?? 'default';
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
        inspection: body.inspection
          ? {
              sshKeySecret: body.inspection.existingSecret || `${body.name}-ssh`,
              user: body.inspection.user ?? 'root',
              port: body.inspection.port ?? 22,
              auto: body.inspection.auto ?? false,
            }
          : null,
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
      state.accounts.push(acct);
      state.accounts.sort((a, b) => (a.namespace + '/' + a.name).localeCompare(b.namespace + '/' + b.name));
      return HttpResponse.json(acct, { status: 201 });
    }),

    http.patch(`${API}/accounts/:ns/:name`, async ({ request, params }) => {
      const body = (await record(request)) as AccountPatch;
      const denied = guard(request);
      if (denied) return denied;
      const a = findAccount(String(params.ns), String(params.name));
      if (!a) return apiError(404, 'not_found', 'not found');
      if (body.syncInterval === '10s') return apiError(422, 'invalid', 'syncInterval: must be at least 1m0s, not 10s');
      if (body.description !== undefined) a.description = body.description;
      if (body.paused !== undefined) a.paused = body.paused;
      if (body.syncInterval !== undefined) a.syncInterval = body.syncInterval || '15m0s';
      if (body.hostLabels !== undefined) a.hostLabels = body.hostLabels;
      if (body.inspection === null) a.inspection = null;
      else if (body.inspection) {
        a.inspection = {
          sshKeySecret: body.inspection.existingSecret || a.inspection?.sshKeySecret || `${a.name}-ssh`,
          user: body.inspection.user ?? 'root',
          port: body.inspection.port ?? 22,
          auto: body.inspection.auto ?? false,
        };
      }
      return HttpResponse.json(structuredClone(a));
    }),

    http.delete(`${API}/accounts/:ns/:name`, async ({ request, params }) => {
      await record(request);
      const denied = guard(request);
      if (denied) return denied;
      const a = findAccount(String(params.ns), String(params.name));
      if (!a) return apiError(404, 'not_found', 'not found');
      state.accounts = state.accounts.filter((x) => x !== a);
      for (const h of state.hosts) {
        if (h.namespace === a.namespace && h.account === a.name) delete state.operationRequests[`${h.namespace}/${h.name}`];
      }
      state.hosts = state.hosts.filter((h) => !(h.namespace === a.namespace && h.account === a.name));
      return new HttpResponse(null, { status: 204 });
    }),

    http.post(`${API}/accounts/:ns/:name/sync`, async ({ request, params }) => {
      await record(request);
      const denied = guard(request);
      if (denied) return denied;
      const a = findAccount(String(params.ns), String(params.name));
      if (!a) return apiError(404, 'not_found', 'not found');
      return HttpResponse.json(a, { status: 202 });
    }),
  ];
}
