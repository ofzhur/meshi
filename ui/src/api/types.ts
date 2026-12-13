// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// The inventory API's objects, as docs/api.md describes them. Unknown
// objects and times are null; strings are "", lists [] and maps {}.

export const HOST_PHASES = ['Pending', 'Available', 'Maintenance', 'Claimed', 'Missing'] as const;
export type HostPhase = (typeof HOST_PHASES)[number];

export const POWER_STATES = ['on', 'off', 'unknown'] as const;
export type PowerState = (typeof POWER_STATES)[number];

export type HardwareSource = 'catalog' | 'api' | 'ssh';

export const OPERATION_STATES = ['Pending', 'Running', 'Succeeded', 'Failed'] as const;
export type OperationState = (typeof OPERATION_STATES)[number];

export const HOST_ACTIONS = ['refresh', 'inspect', 'power-on', 'power-off', 'power-off-hard', 'reboot', 'reset'] as const;
export type HostAction = (typeof HOST_ACTIONS)[number];

/** Actions that change a host's power; refused on a claimed host without force. */
export const POWER_ACTIONS: readonly HostAction[] = ['power-on', 'power-off', 'power-off-hard', 'reboot', 'reset'];

export type Role = 'admin' | 'viewer';
export type AuthMode = 'token' | 'none';

export interface CPU {
  model: string;
  cores: number;
  threads: number;
  /** shared or dedicated for a cloud server's vCPUs; "" for a dedicated server. */
  type: string;
}

export interface Disk {
  name: string;
  /** Capacity in bytes, 1000-based as drives are sold. */
  sizeBytes: number;
  /** nvme, ssd, hdd or "". */
  type: string;
  model: string;
  serial: string;
}

export interface NIC {
  name: string;
  mac: string;
  speedMbps: number;
}

export interface Hardware {
  source: HardwareSource;
  arch: string;
  cpu: CPU;
  /** RAM in bytes, 1024-based. */
  memoryBytes: number;
  disks: Disk[];
  nics: NIC[];
  description: string[];
  collectedAt: string | null;
}

export interface Price {
  amount: number;
  currency: string;
  /** month or hour. */
  period: string;
}

export interface Consumer {
  apiVersion: string;
  kind: string;
  namespace: string;
  name: string;
}

export interface Operation {
  id: string;
  action: HostAction;
  state: OperationState;
  message: string;
  requestedBy: string;
  requestedAt: string | null;
  startedAt: string | null;
  finishedAt: string | null;
}

export interface Condition {
  type: string;
  status: 'True' | 'False' | 'Unknown';
  reason: string;
  message: string;
  lastTransitionTime: string | null;
}

export interface Host {
  namespace: string;
  name: string;
  account: string;
  provider: string;
  serverID: string;
  serverName: string;
  kind: string;
  product: string;
  location: string;
  providerStatus: string;
  arch: string;
  ipv4: string;
  ipv6: string;
  power: PowerState;
  phase: HostPhase;
  maintenance: boolean;
  description: string;
  labels: Record<string, string>;
  hardware: Hardware | null;
  price: Price | null;
  consumer: Consumer | null;
  firstSeen: string | null;
  lastSeen: string | null;
  detailsUpdated: string | null;
  lastOperation: Operation | null;
  conditions: Condition[];
  createdAt: string;
}

export interface DetailField {
  key: string;
  label: string;
  value: string;
}

export interface DetailSection {
  name: string;
  fields: DetailField[];
}

export interface Inspection {
  hostKey: string;
  lastInspected: string | null;
  lastError: string;
}

export interface HostDetail extends Host {
  details: DetailSection[];
  inspection: Inspection | null;
  accountCapabilities: string[];
  inspectionConfigured: boolean;
}

export interface AccountInspection {
  sshKeySecret: string;
  user: string;
  port: number;
  auto: boolean;
}

export interface Account {
  namespace: string;
  name: string;
  type: string;
  description: string;
  paused: boolean;
  /** The effective interval, in Go's duration form ("15m0s"). */
  syncInterval: string;
  credentialsSecret: string;
  hostLabels: Record<string, string>;
  inspection: AccountInspection | null;
  ready: boolean;
  synced: boolean;
  message: string;
  lastSyncTime: string | null;
  lastSyncAttempt: string | null;
  lastSyncError: string;
  hosts: number;
  capabilities: string[];
  conditions: Condition[];
  createdAt: string;
}

export interface Info {
  version: string;
  role: Role;
  authMode: AuthMode;
  defaultNamespace: string;
  namespaces: string[];
  readOnly: boolean;
}

export interface ProviderField {
  key: string;
  label: string;
  help: string;
  secret: boolean;
  required: boolean;
  default: string;
  choices: string[];
}

export interface ProviderType {
  name: string;
  description: string;
  /** bare-metal or cloud. */
  kind: string;
  fields: ProviderField[];
}

export interface Summary {
  hosts: {
    total: number;
    byPhase: Record<HostPhase, number>;
    byProvider: Record<string, number>;
    byLocation: Record<string, number>;
    byPower: Record<PowerState, number>;
  };
  capacity: { cores: number; threads: number; memoryBytes: number; diskBytes: number };
  monthlyCost: { currency: string; amount: number }[];
  accounts: { total: number; ready: number; failing: number };
}

export interface HostList {
  items: Host[];
  total: number;
}

export interface AccountList {
  items: Account[];
}

export interface InspectionInput {
  sshPrivateKey?: string;
  existingSecret?: string;
  user?: string;
  port?: number;
  auto?: boolean;
}

export interface AccountCreate {
  namespace?: string;
  name: string;
  type: string;
  description?: string;
  syncInterval?: string;
  paused?: boolean;
  hostLabels?: Record<string, string>;
  credentials?: Record<string, string>;
  existingSecret?: string;
  inspection?: InspectionInput;
}

export interface AccountPatch {
  description?: string;
  paused?: boolean;
  /** "" clears it (the manager's default applies). */
  syncInterval?: string;
  /** Replaces the map. */
  hostLabels?: Record<string, string>;
  /** Rotates the managed Secret's data. */
  credentials?: Record<string, string>;
  /** null removes inspection. */
  inspection?: InspectionInput | null;
}

export interface HostPatch {
  maintenance?: boolean;
  description?: string;
  /** Merges: a value sets, null removes. */
  labels?: Record<string, string | null>;
}

export interface ActionRequest {
  action: HostAction;
  force?: boolean;
}

export interface OperationAnswer {
  operation: Operation;
}

export type ErrorCode =
  | 'bad_request'
  | 'unauthorized'
  | 'forbidden'
  | 'not_found'
  | 'conflict'
  | 'invalid'
  | 'internal'
  | 'unavailable';

export interface ErrorBody {
  /** code is one of ErrorCode (others may come). */
  error: { code: string; message: string };
}

export type WatchEventType = 'ADDED' | 'MODIFIED' | 'DELETED';

export interface WatchEvent<T> {
  type: WatchEventType;
  object: T;
}

/** The hosts list's filters; list filters take several values (OR). */
export interface HostFilters {
  namespace?: string;
  account?: string;
  phase?: string[];
  provider?: string[];
  location?: string[];
  power?: string[];
  q?: string;
  selector?: string;
}
