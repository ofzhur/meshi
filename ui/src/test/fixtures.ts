// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Made-up test data: documentation address ranges, invented names and IDs.

import type {
  Account,
  AccountAcquisition,
  AccountRescue,
  AccountSSH,
  AcquisitionRecord,
  DisksFree,
  DisksSummary,
  HistoryEntry,
  HostDetail,
  HostDisks,
  HostHold,
  HostInstall,
  HostRescue,
  Info,
  KeyAtISP,
  ProviderType,
} from '../api/types';
import disksData from './recordings/disks-data.json';
import disksKeep from './recordings/disks-keep.json';
import disksEmpty from './recordings/disks-empty.json';
import disksMixed from './recordings/disks-mixed.json';
import disksOldSystem from './recordings/disks-old-system.json';

export const NOW = '2026-12-12T10:00:00Z';

/** The step fields of an operation of one step, as the API sends them: every action but acquire-rescue. */
export const ONE_STEP = { step: '', stepIndex: 0, stepCount: 0, progress: '', cleanup: false } as const;
const GiB = 1024 ** 3;

/** The facts of a disk that only an inspection reads, for a disk the provider describes. */
const notInspected = { wwn: '', firmwareRevision: '', health: '', healthMessage: '' } as const;

export const providerTypes: ProviderType[] = [
  {
    name: 'hetzner-robot',
    description: 'Hetzner dedicated servers (Robot web service)',
    kind: 'bare-metal',
    fields: [
      { key: 'login', label: 'Web service login', help: 'The Robot web service user, not the account login', secret: false, required: true, default: '', choices: [] },
      { key: 'password', label: 'Web service password', help: '', secret: true, required: true, default: '', choices: [] },
    ],
  },
  {
    name: 'hetzner-cloud',
    description: 'Hetzner Cloud servers',
    kind: 'cloud',
    fields: [{ key: 'token', label: 'API token', help: 'A read and write token of the Cloud project', secret: true, required: true, default: '', choices: [] }],
  },
];

export function info(role: 'admin' | 'viewer' = 'admin'): Info {
  return {
    version: 'v0.1.0-test',
    role,
    authMode: 'token',
    defaultNamespace: 'default',
    namespaces: ['default', 'lab'],
    multiNamespace: true,
    storage: 'kubernetes',
    acquisitionDefault: true,
    terminal: false,
    readOnly: role === 'viewer',
  };
}

function systemLabels(account: string, provider: string, serverID: string, kind: string, location: string, product: string) {
  return {
    'meshi.zhurko.de/account': account,
    'meshi.zhurko.de/provider': provider,
    'meshi.zhurko.de/server-id': serverID,
    'meshi.zhurko.de/kind': kind,
    'meshi.zhurko.de/location': location,
    'meshi.zhurko.de/product': product,
    'meshi.zhurko.de/arch': 'amd64',
  };
}

const listed = (status: 'True' | 'False' = 'True') => ({
  type: 'Listed',
  status,
  reason: status === 'True' ? 'Listed' : 'NotListed',
  message: status === 'True' ? '' : 'the last listing did not have the server',
  lastTransitionTime: '2026-12-01T09:00:00Z',
});

const base = {
  description: '',
  consumer: null,
  // Robot states no prices: a Robot host has one only where it was set by hand.
  providerPrice: null,
  since: '2026-12-01',
  sinceSource: 'firstSeen' as const,
  firstSeen: '2026-12-01T09:00:00Z',
  lastSeen: '2026-12-12T09:58:00Z',
  detailsUpdated: '2026-12-12T09:00:00Z',
  removedAt: null,
  lastOperation: null,
  acquisition: { state: '' as const, message: '', arrival: '' as const },
  acquisitionRecord: null,
  disks: null,
  rescue: null,
  hold: null,
  archive: null,
  historyAt: null,
  createdAt: '2026-12-01T09:00:00Z',
  details: [],
  inspection: null,
  login: null,
  maintenance: false,
  accountExists: true,
  history: [],
  installs: [],
  giveBack: null,
  reverseDNS: [],
};

/** A history entry with the fields it does not use empty. */
export function historyEntry(e: Partial<HistoryEntry> & Pick<HistoryEntry, 'time' | 'type'>): HistoryEntry {
  return { phase: '', action: '', state: '', operationID: '', by: '', message: '', ...e };
}

/** The record of a host's acquisitions with the fields it does not use empty. */
export function acquisitionRecord(r: Partial<AcquisitionRecord> = {}): AcquisitionRecord {
  return {
    expected: null,
    result: '',
    message: '',
    operationID: '',
    via: '',
    by: '',
    at: null,
    checks: [],
    acquiredAt: null,
    failedAt: null,
    grandfatheredAt: null,
    override: null,
    ...r,
  };
}

/** A hold as bob takes it on 17 December 2026 for a server in use. */
export function hold(h: Partial<HostHold> = {}): HostHold {
  return { reason: 'InUse', operationID: '3k9x1m5q7a2t9', by: 'user:bob', at: '2026-12-17T10:00:00Z', note: 'runs the old shop', ...h };
}

/** What a host says of its server that somebody left in the rescue system: ready there, unless r says otherwise. */
export function rescue(r: Partial<HostRescue> = {}): HostRescue {
  return { state: 'Ready', message: 'ready in the rescue system', runs: '', since: '2026-12-12T09:15:00Z', readyAt: '2026-12-12T09:45:00Z', by: 'user:anna', clean: true, ...r };
}

/** An installation as the host controller records it: anna's of Debian 13 on 17 December 2026, ended well. */
export function installEntry(i: Partial<HostInstall> = {}): HostInstall {
  return {
    operationID: '7q2t9k3x1m5a8',
    profile: 'debian-13',
    profileSource: 'published',
    hostname: 'web-01.example.com',
    system: 'Debian GNU/Linux 13 (trixie)',
    admin: 'ump',
    rescueVersion: '2026.12.16',
    imageVersion: '2026.12.16',
    by: 'user:anna',
    startedAt: '2026-12-17T20:41:00Z',
    finishedAt: '2026-12-17T20:52:00Z',
    state: 'Succeeded',
    message: 'Debian 13 is installed as web-01.example.com. Held until someone releases it',
    way: 'erase',
    decision: 'a'.repeat(64),
    kept: 0,
    keptRoot: '',
    ...i,
  };
}

/** What meshi saw on a server's disks: the host's summary, and the answer to GET …/disks. */
export interface Looked {
  summary: DisksSummary;
  answer: HostDisks;
}

/**
 * What the API answers for recorded servers (the recordings of the same
 * names in internal/inspect/inspecttest): one with data that only a
 * decision disk by disk keeps, one with data that stays when its system is
 * replaced (keep), one with an old system only, one whose disks look empty
 * and one with a bit of everything. The look was at 2026-12-12T09:48:00Z.
 */
export function looked(server: 'data' | 'keep' | 'old-system' | 'empty' | 'mixed'): Looked {
  const answers = { data: disksData, keep: disksKeep, 'old-system': disksOldSystem, empty: disksEmpty, mixed: disksMixed };
  const recorded = structuredClone(answers[server]) as unknown as {
    summary: Omit<DisksSummary, keyof typeof NO_DECISION>;
    answer: Omit<HostDisks, 'decision' | 'lastCheck' | 'condition' | 'nothingToLose'>;
  };
  // As the host controller writes it after an inspection: nobody decided.
  const free = disksFreeOf(recorded.summary.word);
  return {
    summary: { ...recorded.summary, ...NO_DECISION, free, waits: free.status === 'False' },
    answer: { ...recorded.answer, decision: null, lastCheck: null, condition: free, nothingToLose: false },
  };
}

/** The fields of a host's summary of its disks while nobody decided, and without the gate of an acquisition. */
export const NO_DECISION = { decision: 'None', way: '', by: '', decidedAt: null, gate: false, free: null, waits: false } as const satisfies Partial<DisksSummary>;

/** The condition DisksFree of a host that nobody decided about, by what the last look found. */
export function disksFreeOf(word: string): DisksFree {
  if (word === 'blank') return { status: 'True', reason: 'Blank', message: 'its disks look empty' };
  if (word === 'not-looked') return { status: 'Unknown', reason: 'NotLooked', message: 'meshi has not read its disks' };
  return { status: 'False', reason: 'Undecided', message: 'there is something on its disks: decide what happens to it' };
}

export function hosts(): HostDetail[] {
  return [
    {
      ...base,
      namespace: 'default',
      name: 'robot-main-2345678',
      account: 'robot-main',
      provider: 'hetzner-robot',
      serverID: '2345678',
      serverName: 'worker-07',
      kind: 'bare-metal',
      product: 'AX41-NVMe',
      location: 'fsn1-dc14',
      providerStatus: 'ready',
      arch: 'amd64',
      ipv4: '192.0.2.17',
      ipv6: '2001:db8:10:7::/64',
      power: 'on',
      phase: 'Available',
      labels: { ...systemLabels('robot-main', 'hetzner-robot', '2345678', 'bare-metal', 'fsn1-dc14', 'AX41-NVMe'), role: 'worker', env: 'prod' },
      hardware: {
        source: 'catalog',
        arch: 'amd64',
        cpu: { model: 'AMD Ryzen 5 3600', cores: 6, threads: 0, type: '' },
        memoryBytes: 64 * GiB,
        disks: [
          { name: '', sizeBytes: 512e9, type: 'nvme', model: '', serial: '', ...notInspected },
          { name: '', sizeBytes: 512e9, type: 'nvme', model: '', serial: '', ...notInspected },
        ],
        nics: [],
        description: ['AMD Ryzen 5 3600 Hexa-Core', '64 GB DDR4 RAM', '2 x 512 GB NVMe SSD'],
        dmi: null,
        firmware: '',
        bmc: null,
        collectedAt: '2026-12-12T09:00:00Z',
      },
      price: { amount: 39, currency: 'EUR', period: 'month', source: 'manual' },
      conditions: [listed(), { type: 'Described', status: 'True', reason: 'Described', message: '', lastTransitionTime: '2026-12-12T09:00:00Z' }],
      details: [
        {
          name: 'Contract',
          fields: [
            { key: 'paid_until', label: 'Paid until', value: '2027-01-01' },
            { key: 'cancelled', label: 'Cancelled', value: 'no' },
          ],
        },
      ],
      reverseDNS: [{ address: '192.0.2.17', name: 'worker-07.example.com' }],
      accountCapabilities: ['inventory', 'describe', 'rdns', 'power', 'rescue', 'hardware'],
      inspectionConfigured: true,
    },
    {
      ...base,
      namespace: 'default',
      name: 'robot-main-2345679',
      account: 'robot-main',
      provider: 'hetzner-robot',
      serverID: '2345679',
      serverName: 'db-01',
      kind: 'bare-metal',
      product: 'EX101',
      location: 'nbg1-dc3',
      providerStatus: 'ready',
      arch: 'amd64',
      ipv4: '192.0.2.18',
      ipv6: '2001:db8:10:8::/64',
      power: 'off',
      phase: 'Maintenance',
      maintenance: true,
      description: 'disk 2 replaced',
      labels: { ...systemLabels('robot-main', 'hetzner-robot', '2345679', 'bare-metal', 'nbg1-dc3', 'EX101'), storage: 'fast' },
      hardware: {
        source: 'ssh',
        arch: 'amd64',
        cpu: { model: 'Intel Core i9-13900', cores: 24, threads: 32, type: '' },
        memoryBytes: 128 * GiB,
        disks: [
          {
            name: 'nvme0n1',
            sizeBytes: 1.92e12,
            type: 'nvme',
            model: 'Example NVMe 1920',
            serial: 'EXAMPLE0001',
            wwn: 'eui.0000000000000001',
            firmwareRevision: 'EX1A',
            health: 'ok',
            healthMessage: 'smartctl: PASSED',
          },
          {
            name: 'nvme1n1',
            sizeBytes: 1.92e12,
            type: 'nvme',
            model: 'Example NVMe 1920',
            serial: 'EXAMPLE0002',
            wwn: 'eui.0000000000000002',
            firmwareRevision: 'EX1A',
            health: 'failed',
            healthMessage: 'NVMe critical warning 0x04: reliability',
          },
        ],
        nics: [{ name: 'eth0', mac: '02:00:00:00:00:01', speedMbps: 1000 }],
        description: [],
        dmi: {
          systemVendor: 'Example Systems',
          systemProduct: 'EX-1U-W680',
          systemSerial: 'EXAMPLE-SYS-01',
          systemUUID: 'f1e2d3c4-0000-1000-8000-000000000001',
          boardVendor: 'Example Boards',
          boardProduct: 'W680M',
          boardSerial: 'EXAMPLE-BRD-01',
          biosVendor: 'American Megatrends Inc.',
          biosVersion: '3601',
          biosDate: '05/21/2024',
        },
        firmware: 'uefi',
        bmc: { present: 'yes', mac: '02:00:00:00:00:a1', ipv4: '192.0.2.118' },
        collectedAt: '2026-12-12T08:00:00Z',
      },
      price: { amount: 104.3, currency: 'EUR', period: 'month', source: 'manual' },
      since: '2023-06-15',
      sinceSource: 'manual',
      conditions: [listed()],
      inspection: { hostKey: 'SHA256:examplehostkeyfingerprint', lastInspected: '2026-12-12T08:00:00Z', lastError: '' },
      accountCapabilities: ['inventory', 'describe', 'power', 'rescue', 'hardware'],
      inspectionConfigured: true,
    },
    {
      ...base,
      namespace: 'default',
      name: 'cloud-main-41000001',
      account: 'cloud-main',
      provider: 'hetzner-cloud',
      serverID: '41000001',
      serverName: 'api-1',
      kind: 'cloud',
      product: 'cpx31',
      location: 'hel1-dc2',
      providerStatus: 'running',
      arch: 'amd64',
      ipv4: '198.51.100.10',
      ipv6: '2001:db8:20::/64',
      power: 'on',
      phase: 'Available',
      labels: { ...systemLabels('cloud-main', 'hetzner-cloud', '41000001', 'cloud', 'hel1-dc2', 'cpx31'), role: 'control-plane' },
      hardware: {
        source: 'api',
        arch: 'amd64',
        cpu: { model: 'AMD EPYC', cores: 4, threads: 0, type: 'shared' },
        memoryBytes: 8 * GiB,
        disks: [{ name: '', sizeBytes: 160e9, type: 'ssd', model: '', serial: '', ...notInspected }],
        nics: [],
        description: ['CPX 31'],
        dmi: null,
        firmware: '',
        bmc: null,
        collectedAt: '2026-12-12T09:00:00Z',
      },
      price: { amount: 0.0238, currency: 'EUR', period: 'hour', source: 'provider' },
      providerPrice: { amount: 0.0238, currency: 'EUR', period: 'hour', source: 'provider' },
      conditions: [listed()],
      // Hetzner Cloud always has an entry for the IPv4: its default name where none was set.
      reverseDNS: [
        { address: '198.51.100.10', name: 'api-1.example.com' },
        { address: '2001:db8:20::1', name: 'api-1.example.com' },
      ],
      accountCapabilities: ['inventory', 'describe', 'rdns', 'power', 'rescue', 'hardware'],
      inspectionConfigured: false,
    },
    {
      ...base,
      namespace: 'default',
      name: 'cloud-main-41000002',
      account: 'cloud-main',
      provider: 'hetzner-cloud',
      serverID: '41000002',
      serverName: 'edge-1',
      kind: 'cloud',
      product: 'cax11',
      location: 'fsn1-dc14',
      providerStatus: 'running',
      arch: 'arm64',
      ipv4: '203.0.113.5',
      ipv6: '',
      power: 'on',
      phase: 'Pending',
      detailsUpdated: null,
      labels: { ...systemLabels('cloud-main', 'hetzner-cloud', '41000002', 'cloud', 'fsn1-dc14', 'cax11') },
      hardware: null,
      // A price set by hand over the ISP's.
      price: { amount: 4.6, currency: 'EUR', period: 'month', source: 'manual' },
      providerPrice: { amount: 0.0063, currency: 'EUR', period: 'hour', source: 'provider' },
      conditions: [listed()],
      accountCapabilities: ['inventory', 'describe', 'power', 'rescue', 'hardware'],
      inspectionConfigured: false,
    },
    {
      ...base,
      namespace: 'lab',
      name: 'robot-lab-777001',
      account: 'robot-lab',
      provider: 'hetzner-robot',
      serverID: '777001',
      serverName: 'old-box',
      kind: 'bare-metal',
      product: 'EX42',
      location: 'fsn1-dc1',
      providerStatus: '',
      arch: 'amd64',
      ipv4: '192.0.2.99',
      ipv6: '',
      power: 'unknown',
      phase: 'Missing',
      labels: { ...systemLabels('robot-lab', 'hetzner-robot', '777001', 'bare-metal', 'fsn1-dc1', 'EX42') },
      hardware: null,
      price: null,
      conditions: [listed('False')],
      removedAt: '2026-12-01T09:00:00Z',
      accountCapabilities: ['inventory', 'describe', 'power'],
      inspectionConfigured: false,
    },
    // Archived: a cancelled server the ISP still lists until its term ends.
    {
      ...base,
      namespace: 'default',
      name: 'robot-main-2345601',
      account: 'robot-main',
      provider: 'hetzner-robot',
      serverID: '2345601',
      serverName: 'legacy-01',
      kind: 'bare-metal',
      product: 'EX41',
      location: 'fsn1-dc8',
      providerStatus: 'cancelled',
      arch: 'amd64',
      ipv4: '192.0.2.40',
      ipv6: '',
      power: 'on',
      phase: 'Archived',
      labels: { ...systemLabels('robot-main', 'hetzner-robot', '2345601', 'bare-metal', 'fsn1-dc8', 'EX41') },
      hardware: null,
      price: { amount: 49, currency: 'EUR', period: 'month', source: 'manual' },
      since: '2024-03-01',
      sinceSource: 'manual',
      conditions: [listed()],
      archive: {
        reason: 'Cancelled at the ISP; the term ends this month',
        archivedBy: 'token:admin',
        archivedAt: '2026-12-10T08:00:00Z',
        price: { amount: 49, currency: 'EUR', period: 'month', source: 'manual' },
        since: '2024-03-01',
        sinceSource: 'manual',
      },
      history: [
        historyEntry({ time: '2026-12-01T09:00:00Z', type: 'Discovered' }),
        historyEntry({ time: '2026-12-01T09:01:00Z', type: 'Phase', phase: 'Available' }),
        historyEntry({
          time: '2026-12-05T14:00:00Z',
          type: 'Operation',
          action: 'power-off',
          state: 'Failed',
          operationID: '0123456789abcdef',
          by: 'user:alice',
          message: 'the provider refused the request',
        }),
        historyEntry({ time: '2026-12-10T08:00:00Z', type: 'Archived', by: 'token:admin', message: 'Cancelled at the ISP; the term ends this month' }),
      ],
      historyAt: '2026-12-10T08:00:00Z',
      accountCapabilities: ['inventory', 'describe', 'power', 'rescue', 'hardware'],
      inspectionConfigured: false,
    },
  ];
}

/**
 * Public halves of SSH keys the fake API makes or reads, with their
 * fingerprints: "first" for a new account's key, "second" for a new key,
 * "given" for a pasted key or an existing Secret. Their private halves
 * are nowhere.
 */
export const FAKE_KEYS = {
  first: {
    key: 'ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIJPphGimEHK50dSB7Wo+UdlHuO2EB3In5JIRsQvbKO25',
    sha256: 'SHA256:Go0Lc+ji1AhDLyaxkv1CW6wioG6Sn60JT7bz69XSoCE',
    md5: '0f:d0:d5:3a:30:3c:ac:6a:46:03:3e:bd:d6:3d:ed:16',
  },
  second: {
    key: 'ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOsv7M403cYc6iC6vuprgLtwJT1QTLynUY/hfPJcYr90',
    sha256: 'SHA256:tsslfkSVcbufurL6XPOVdRmXxBJ3cs0EC/9w6hGFFjo',
    md5: '58:f0:0d:cf:be:2c:92:b7:3d:81:a8:b1:b8:4d:88:b7',
  },
  given: {
    key: 'ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIKpvZkSEuvXlMHdCMPI6jGNrU6fb47HmiYAkHgkhNvx7',
    sha256: 'SHA256:hpAIjhmytRvlMkJWLWEVXBJdnB/b0dc8du3+wunK3dw',
    md5: '28:e3:af:b9:3a:c7:01:6f:9a:d0:63:8b:ba:47:b2:1e',
  },
} as const;

/** An account's ssh as the API shows it: the line ends in meshi:<namespace>/<account>. */
export function fakeSSH(which: keyof typeof FAKE_KEYS, namespace: string, name: string, generated: boolean): AccountSSH {
  const k = FAKE_KEYS[which];
  return { publicKey: `${k.key} meshi:${namespace}/${name}`, fingerprintSHA256: k.sha256, fingerprintMD5: k.md5, generated, message: '', atISP: null };
}

/** The name meshi gives an account's key at the ISP. */
export function fakeKeyName(which: keyof typeof FAKE_KEYS, namespace: string, name: string): string {
  return `meshi-${namespace}-${name}-${FAKE_KEYS[which].md5.replaceAll(':', '').slice(0, 8)}`;
}

/** An entry of an account's keysAtISP: the key under the name meshi gives it, or keyName. */
export function fakeKeyAtISP(
  which: keyof typeof FAKE_KEYS,
  namespace: string,
  name: string,
  keyName = fakeKeyName(which, namespace, name),
): KeyAtISP {
  const k = FAKE_KEYS[which];
  return { fingerprintMD5: k.md5, fingerprintSHA256: k.sha256, name: keyName, registeredAt: '2026-12-01T09:00:05Z' };
}

/** The setting of an account that says nothing of it, and nothing of its hosts. */
export function accountRescue(r: Partial<AccountRescue> = {}): AccountRescue {
  return {
    required: null,
    answered: typeof r.required === 'boolean',
    newServers: false,
    newSince: null,
    newProblem: '',
    trustFirstHostKey: false,
    problem: '',
    counts: { Ready: 0, Moving: 0, NoAnswer: 0, NotThere: 0 },
    openToOldKey: [],
    movesAnHour: null,
    syncRequestsAnHour: null,
    ...r,
  };
}

/** An account's acquisition as the API answers it: never null, also where the account says nothing of it. */
export function acquisitionSetting(a: Partial<Omit<AccountAcquisition, 'rescue'>> = {}, rescue: Partial<AccountRescue> = {}): AccountAcquisition {
  return { enabled: false, enabledSince: null, notAcquired: 0, ...a, rescue: accountRescue(rescue) };
}

export function accounts(): Account[] {
  const acct = (a: Partial<Account> & Pick<Account, 'namespace' | 'name' | 'type'>): Account => ({
    description: '',
    paused: false,
    syncInterval: '15m0s',
    credentialsSecret: `${a.name}-credentials`,
    hostLabels: {},
    inspection: null,
    // Somebody answered what Available is to mean: as it is. The tests of that question take the answer away.
    acquisition: acquisitionSetting({}, { required: false }),
    ssh: null,
    keysAtISP: [],
    ready: true,
    synced: true,
    message: '',
    lastSyncTime: '2026-12-12T09:58:00Z',
    lastSyncAttempt: '2026-12-12T09:58:00Z',
    lastSyncError: '',
    hosts: 0,
    capabilities: ['inventory', 'describe', 'power', 'rescue', 'hardware'],
    conditions: [],
    createdAt: '2026-12-01T09:00:00Z',
    ...a,
  });
  return [
    acct({
      namespace: 'default',
      name: 'cloud-main',
      type: 'hetzner-cloud',
      hosts: 2,
      hostLabels: { env: 'prod' },
    }),
    acct({
      namespace: 'default',
      name: 'robot-main',
      type: 'hetzner-robot',
      hosts: 2,
      description: 'Dedicated servers of the main project',
      inspection: { sshKeySecret: 'robot-main-ssh', passwordSet: false, passwordToNewHostKey: false, user: 'root', port: 22, auto: false, registerKey: true },
      ssh: { ...fakeSSH('first', 'default', 'robot-main', true), atISP: { name: fakeKeyName('first', 'default', 'robot-main'), message: '' } },
      keysAtISP: [fakeKeyAtISP('first', 'default', 'robot-main')],
    }),
    acct({
      namespace: 'lab',
      name: 'robot-lab',
      type: 'hetzner-robot',
      hosts: 1,
      ready: true,
      synced: false,
      message: 'listing servers: 401 Unauthorized',
      lastSyncError: 'listing servers: 401 Unauthorized',
    }),
  ];
}
