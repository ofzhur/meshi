// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// The inventory API's objects, as docs/api.md describes them. Unknown
// objects and times are null; strings are "", lists [] and maps {}.

/** The phases of the hosts the inventory counts (filters, summary); archived hosts have a page of their own. */
export const HOST_PHASES = ['Pending', 'Available', 'Maintenance', 'Held', 'Claimed', 'Missing'] as const;
export type LivePhase = (typeof HOST_PHASES)[number];
/** A host's phase: a live one, or Archived (decommissioned by a person, counted nowhere). */
export type HostPhase = LivePhase | 'Archived';

export const POWER_STATES = ['on', 'off', 'unknown'] as const;
export type PowerState = (typeof POWER_STATES)[number];

export type HardwareSource = 'catalog' | 'api' | 'ssh';

export const OPERATION_STATES = ['Pending', 'Running', 'Succeeded', 'Failed'] as const;
export type OperationState = (typeof OPERATION_STATES)[number];

export const HOST_ACTIONS = [
  'refresh',
  'inspect',
  'acquire',
  'acquire-rescue',
  'accept',
  'power-on',
  'power-off',
  'power-off-hard',
  'reboot',
  'reset',
  'set-rdns',
  'install',
  'hold',
  'release',
  // Nobody asks for it but meshi itself, once a claimed host is to be given back.
  'give-back',
] as const;
export type HostAction = (typeof HOST_ACTIONS)[number];

/** Actions that change a host's power; refused on a claimed host without force. */
export const POWER_ACTIONS: readonly HostAction[] = ['power-on', 'power-off', 'power-off-hard', 'reboot', 'reset'];

/**
 * A role: viewer, operator and admin apply per namespace, user-admin to
 * all namespaces only. Shared tokens are admin or viewer.
 */
export const ROLES = ['viewer', 'operator', 'admin', 'user-admin'] as const;
export type Role = (typeof ROLES)[number];
export type AuthMode = 'token' | 'none';

/** What a request needs, in the order of the role table (docs/authentication.md). */
export const PERMISSIONS = [
  'inventory.read',
  'hosts.operate',
  'hosts.update',
  'accounts.sync',
  'hosts.install',
  'hosts.force',
  'hosts.shell',
  'hosts.delete',
  'accounts.write',
  'access.read',
  'access.manage',
] as const;
export type Permission = (typeof PERMISSIONS)[number];

/** The permissions that change the inventory; a principal without any of them anywhere is read-only. */
export const INVENTORY_WRITE_PERMISSIONS: readonly Permission[] = [
  'hosts.operate',
  'hosts.update',
  'accounts.sync',
  'hosts.install',
  'hosts.force',
  'hosts.delete',
  'accounts.write',
];

/** Permissions that apply to all namespaces or none (role user-admin). */
export const ALL_NAMESPACES_ONLY: readonly Permission[] = ['access.read', 'access.manage'];

/** All namespaces, in permissions, grants and bindings. */
export const ALL_NAMESPACES = '*';

export interface CPU {
  model: string;
  cores: number;
  threads: number;
  /** shared or dedicated for a cloud server's vCPUs; "" for a dedicated server. */
  type: string;
}

/** What a disk's own health check said at an acquisition; "" when not checked (an inspection checks none). */
export type DiskHealth = 'ok' | 'failed' | 'unknown' | '';

export interface Disk {
  name: string;
  /** Capacity in bytes, 1000-based as drives are sold. */
  sizeBytes: number;
  /** nvme, ssd, hdd or "". */
  type: string;
  model: string;
  serial: string;
  /** World Wide Name, from an inspection; "" when unknown. */
  wwn: string;
  /** Firmware revision, from an inspection; "" when unknown. */
  firmwareRevision: string;
  health: DiskHealth;
  /** What the check answered, or why there is no answer. */
  healthMessage: string;
}

/** What the firmware's SMBIOS tables say of the machine; "" for what was not read or a maker's placeholder. */
export interface HostDMI {
  systemVendor: string;
  systemProduct: string;
  /** Readable by root only. */
  systemSerial: string;
  /** Lower case; readable by root only. */
  systemUUID: string;
  boardVendor: string;
  boardProduct: string;
  /** Readable by root only. */
  boardSerial: string;
  biosVendor: string;
  biosVersion: string;
  biosDate: string;
}

/** The machine's baseboard management controller (IPMI), as an acquisition found it. */
export interface HostBMC {
  present: 'yes' | 'no' | 'unknown';
  /** Its own MAC address, lower case; "" when unknown. */
  mac: string;
  /** Its own IPv4 address; "" when unknown or not set. */
  ipv4: string;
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
  /** From an inspection; null when none was read. */
  dmi: HostDMI | null;
  /** How the machine booted, from an inspection; "" when unknown. */
  firmware: 'uefi' | 'bios' | '';
  /** From an acquisition; null after an inspection, which runs no ipmitool. */
  bmc: HostBMC | null;
  collectedAt: string | null;
}

/** Where a host's price comes from: set by hand (spec.price), or the ISP's (status.price). */
export type PriceSource = 'manual' | 'provider';

export interface Price {
  amount: number;
  currency: string;
  /** month or hour. */
  period: string;
  source: PriceSource;
}

/** Where a host's since comes from: set by hand (spec.since), the date of firstSeen, or nowhere. */
export type SinceSource = 'manual' | 'firstSeen' | '';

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
  /** Why meshi asked for it by itself: "restarted" or "new server"; '' for what somebody asked for, absent in an older meshi's answer. */
  reason?: string;
  requestedAt: string | null;
  startedAt: string | null;
  finishedAt: string | null;
  /**
   * The step of an operation of several steps, forward or of its cleanup:
   * the one under way while it runs, the one it ended at afterwards; ''
   * for an operation of one step.
   */
  step: string;
  /** While it runs in steps: the step's place (from 1), 0 otherwise. */
  stepIndex: number;
  /** While it runs in steps: how many steps the action (or its cleanup) has. */
  stepCount: number;
  /** The last progress line of an operation of several steps while it runs; '' for none and once it ended. */
  progress: string;
  /** True while an operation of several steps runs its cleanup. */
  cleanup: boolean;
}

/**
 * Why a host is held, so that nothing is installed on it and no cluster
 * claims it: InUse (a person left the server alone), Install (it runs a
 * system that was installed on it outside a cluster), GivenBack (a cluster
 * gave it back; the note says what is known of its disks), or a reason of a
 * later meshi.
 */
export interface HostHold {
  reason: string;
  /** The operation that took it; "" for a hold set with kubectl. */
  operationID: string;
  /** Who holds it, a principal's name ("user:alice"); "" when the hold names nobody. */
  by: string;
  at: string | null;
  /** Why, in the words of whoever holds it; "" without one. */
  note: string;
}

/** A host's archive: who archived it, when and why, and what it cost and since when then. */
export interface HostArchive {
  reason: string;
  archivedBy: string;
  archivedAt: string | null;
  /** The host's price when it was archived (its effective price then). */
  price: Price | null;
  /** When the server came, YYYY-MM-DD, as of the archive. */
  since: string | null;
  sinceSource: SinceSource;
}

/**
 * Where a server is, seen from the ISP's rescue system: Ready (it waits there,
 * and let meshi in when it was last asked), Moving (a move that leaves it there
 * runs, or waits for its turn), NoAnswer (it was there, and nothing answers
 * now), NotThere (anything else). They are the filter rescue, the counts and
 * the reasons of the condition InRescue too. Only Ready and NoAnswer wait there;
 * a later meshi may write another word.
 */
export const RESCUE_STATES = ['Ready', 'Moving', 'NoAnswer', 'NotThere'] as const;
export type RescueState = (typeof RESCUE_STATES)[number];

/**
 * Whether a server that is NotThere may run a rescue system all the same:
 * Rescue (one runs there, as far as meshi knows, and is not ready), Unknown
 * (nobody knows which system runs, and nobody asked for the server's own one),
 * Leaving (nobody has seen which system runs, but the server is in use: somebody
 * asked that it start from its disks, or an operation on it failed); "" for any
 * other. A later meshi may write another word.
 */
export type RescueRuns = 'Rescue' | 'Unknown' | 'Leaving' | '';

/**
 * Where a host's server is, seen from the ISP's rescue system: of a host that
 * somebody moved there once, or asked to move, and of every host of an account
 * that requires it. The host keys of the rescue system and of the server's own
 * system are in no answer.
 */
export interface HostRescue {
  state: RescueState | (string & {});
  /** What holds, in words: "ready in the rescue system", "it restarted: its own system runs again". */
  message: string;
  runs: RescueRuns | (string & {});
  /** Since when the state holds; of Moving since when the move runs, or was asked for. */
  since: string | null;
  /** When the rescue system last let meshi in, to about half an hour; null for one that nobody made ready. */
  readyAt: string | null;
  /** Who moved the server there, or took it out; "" where nobody asked for it. */
  by: string;
  /**
   * How its own system went as the server was moved there. true: the ISP said that the server was off after that system was asked to
   * shut down; false: it was reset, or its power cut, while it ran; null: nobody knows, or that system may have run since.
   */
  clean: boolean | null;
  /**
   * How many moves of the account that wait start before this host's; null while
   * none of this host waits for its turn, absent in an older meshi's answer.
   */
  before?: number | null;
  /**
   * When meshi began to move the server back by itself after a restart, the
   * oldest first: the last three. Absent in an older meshi's answer.
   */
  returns?: string[];
  /** Whether it restarted while it waited, and meshi has yet to say if it moves it back. Absent in an older meshi's answer. */
  undecided?: boolean;
  /** Whether meshi knows a host key of the server's own system: it moves back no other. Absent in an older meshi's answer. */
  ownSystemKnown?: boolean;
}

/** One event in a host's life; later releases add types. */
export interface HistoryEntry {
  time: string | null;
  /** Discovered, Phase, Missing, Listed, Operation, Archived, Restored, Installed, InRescue, LeftRescue, NewServer, Terminal, or a later type. */
  type: string;
  /** The phase after it (Phase, Listed and Restored entries). */
  phase: string;
  action: string;
  state: string;
  operationID: string;
  by: string;
  message: string;
}

/** Where a host's acquisition is. Those in NOT_ACQUIRED keep it Pending, the others do not. */
export const ACQUISITION_STATES = [
  'waiting',
  'inProgress',
  'failed',
  'ruledOut',
  'acquired',
  'overridden',
  'grandfathered',
  'notRequired',
] as const;
export type AcquisitionState = (typeof ACQUISITION_STATES)[number];

/** The states that keep a host from being Available. */
export const NOT_ACQUIRED = ['waiting', 'inProgress', 'failed', 'ruledOut'] as const satisfies readonly AcquisitionState[];
export type NotAcquired = (typeof NOT_ACQUIRED)[number];

export interface HostAcquisition {
  /** "" for a host no sync has seen since meshi has acquisitions. */
  state: AcquisitionState | '';
  /** Why. */
  message: string;
  /**
   * Before: the server was there when the account's acquisition was turned
   * on, or is somebody's, and meshi logs in to it only when somebody asks.
   * New: it came since to an account whose new servers meshi moves into the
   * rescue system by itself, and nobody used it. "" for every other.
   */
  arrival: 'Before' | 'New' | '';
  /** Why meshi left a server to a person that came to such an account; "" for every other, absent in an older meshi's answer. */
  arrivalMessage?: string;
}

/** One check of an acquisition; a host is ruled out only by one that failed. */
export interface AcquisitionCheck {
  /** diskHealth, diskCount or memory; later releases may add checks. */
  name: string;
  result: 'passed' | 'failed' | 'notChecked';
  message: string;
}

/** The record of a host's acquisitions; it stays when the account's acquisition is turned off. */
export interface AcquisitionRecord {
  /** The hardware the provider names (memory and disks); null before it was read. */
  expected: Hardware | null;
  /** How the last acquisition that ended went; "" without one. */
  result: 'Acquired' | 'RuledOut' | 'Failed' | '';
  message: string;
  operationID: string;
  /** Where it read the hardware: in the system the server runs, or in the ISP's rescue system; "" for a record that does not say. */
  via: 'running' | 'rescue' | '';
  by: string;
  at: string | null;
  /** The checks of the last acquisition that logged in. */
  checks: AcquisitionCheck[];
  acquiredAt: string | null;
  failedAt: string | null;
  /** When the host stayed Available as the account's acquisition was turned on. */
  grandfatheredAt: string | null;
  /** Who last accepted the host as it is; null when nobody did. */
  override: { by: string; at: string | null; note: string } | null;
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
  /** What the host costs: the price set by hand where there is one, else the ISP's. */
  price: Price | null;
  /** The ISP's price, also where a price set by hand wins over it. */
  providerPrice: Price | null;
  consumer: Consumer | null;
  /** When the server came, YYYY-MM-DD: the date set by hand, else firstSeen's UTC date. */
  since: string | null;
  sinceSource: SinceSource;
  firstSeen: string | null;
  lastSeen: string | null;
  /** When the account's listing lost the server; null while it lists it. */
  removedAt: string | null;
  detailsUpdated: string | null;
  lastOperation: Operation | null;
  acquisition: HostAcquisition;
  /** What meshi saw last on the server's disks, in a line; null when nobody looked. */
  disks: DisksSummary | null;
  /** Whether the server waits in the ISP's rescue system, or how it left that; null while nobody ever left it there. */
  rescue: HostRescue | null;
  /**
   * Why the host's last move to the rescue system did not go through, while its
   * server waits in none and nobody asked again; "" for any other, and where
   * somebody cancelled it. An older meshi does not say.
   */
  moveFailed?: string;
  /** Why the host is held; null when it is not. */
  hold: HostHold | null;
  /** The archive; null when the host is not archived. */
  archive: HostArchive | null;
  /**
   * The time of the last history entry; null without one. Events carry
   * no history: a change of this says the detail's history grew.
   */
  historyAt: string | null;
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

/** A reverse DNS (PTR) entry of one of a host's addresses at the ISP. */
export interface PTRRecord {
  address: string;
  /** The name the address points to; "" for an address without one. */
  name: string;
}

/** What is on a server's disks, in a word. */
export const DISKS_WORDS = ['has-data', 'cannot-tell', 'old-system', 'blank', 'not-looked'] as const;
export type DisksWord = (typeof DISKS_WORDS)[number];

/** The system that looked at the disks: the one on them, or the ISP's rescue system; "" when no look went through. */
export type DisksFrom = 'running' | 'rescue' | '';

export interface DisksSummary {
  word: DisksWord;
  /** "Debian 13, and a volume group "data" with 5 volumes, at least 772 GB used". */
  sentence: string;
  count: number;
  /** All disks together, in bytes. */
  size: number;
  /** When the last look that went through ended; null without one. */
  at: string | null;
  from: DisksFrom;
  /** The same for servers whose disks look alike. */
  shape: string;
  /** Why the last look failed; "" when it did not. */
  reason: string;
  /** Where the decision about the disks is, as the host controller wrote it. */
  decision: DecisionState;
  /** The decision's way, who made it and when; "" and null without one. */
  way: string;
  by: string;
  decidedAt: string | null;
  /** The host is Pending until its disks are free: an acquisition set it. */
  gate: boolean;
  /** The host's condition DisksFree; null where meshi wrote none yet. */
  free: DisksFree | null;
  /** Somebody is to decide what happens to the disks: the host says so beside its phase. */
  waits: boolean;
}

/** Where a decision about a server's disks is. */
export type DecisionState = 'None' | 'Decided' | 'Free' | 'Changed' | 'RunOut';

/** The host's condition DisksFree: whether its disks may be written, and given to somebody else. */
export interface DisksFree {
  status: 'True' | 'False' | 'Unknown';
  /** Blank, Freed, Policy (the account's rule for new servers), Undecided, Decided, KeepsData, Changed, RunOut or NotLooked. */
  reason: string;
  message: string;
}

/** A name by which a disk, or what is on it, is known again: the kind ("serial-nvme", "fs") and the value. */
export interface DiskIdentity {
  kind: string;
  value: string;
}

export interface SurveyDisk {
  key: string;
  /** The kernel's name at the look; it may be another one after a restart. */
  name: string;
  model: string;
  /** The serial number where the disk says one. */
  id: DiskIdentity | null;
  size: number;
  /** nvme, ssd, hdd, volume, usb, virtual or raid-controller. */
  kind: string;
  readOnly: boolean;
  seenAs: string[];
  unusable: string;
  word: DisksWord;
}

export interface DiskFolder {
  path: string;
  /** -1 when it is not known. */
  size: number;
  data: boolean;
}

/** Something on the disks: a partition, an array, a volume … Keys name disks and other things of the same survey. */
export interface DiskThing {
  key: string;
  /** What it lies on. */
  on: string[];
  /** partition, array, volume, container, snapshot or whole-disk. */
  kind: string;
  name: string;
  id: DiskIdentity | null;
  /** ext4, LVM2_member …; "bytes" when nobody knows, "" for nothing. */
  holds: string;
  label: string;
  start: number;
  size: number;
  /** -1 when it is not known, as written. */
  used: number;
  at: string[];
  mounted: boolean;
  /** How many seconds before the look it was last written to. */
  written: number;
  /** system, boot, swap, data, closed, carrier or empty. */
  role: string;
  /** What it needs besides what it lies on. */
  needs: string[];
  folders: DiskFolder[];
}

/** Things that stay whole together or go whole: a volume group, an array, a pool. */
export interface DiskGroup {
  kind: string;
  name: string;
  uuid: string;
  level: string;
  size: number;
  free: number;
  disks: string[];
  members: string[];
  missing: number;
}

export interface SurveyNote {
  code: string;
  text: string;
  /** The thing or the disk; "" for the whole look. */
  key: string;
}

export interface DiskSystem {
  name: string;
  id: string;
  version: string;
  hostName: string;
  /** The thing with its root file system. */
  root: string;
  running: boolean;
}

export interface DiskSurvey {
  at: string | null;
  from: DisksFrom;
  hash: string;
  /** Whether the look is older than seven days. */
  stale: boolean;
  word: DisksWord;
  sentence: string;
  /** How long the system that looked had been running, in seconds. */
  up: number;
  machine: { vendor: string; product: string; serial: string; uuid: string };
  systems: DiskSystem[];
  disks: SurveyDisk[];
  things: DiskThing[];
  groups: DiskGroup[];
  notes: SurveyNote[];
  /** How many things there are, or disks when there are more of them, when they are too many to list; 0 otherwise. */
  tooMany: number;
}

/** GET /hosts/{namespace}/{name}/disks. */
export interface HostDisks {
  host: string;
  resourceVersion: string;
  /** What the last look found that went through; null without one. */
  survey: DiskSurvey | null;
  /** Why the last look failed, or why meshi cannot read what it found; "" otherwise. */
  reason: string;
  /** The decision about the disks; null when nobody decided. */
  decision: DiskDecision | null;
  /** The last look compared with the decision, or with the look before; null without one. */
  lastCheck: DiskCheck | null;
  /** The condition DisksFree as it is now. */
  condition: DisksFree | null;
  /**
   * The decision lets everything on the disks go: acquire-rescue then resets
   * a server that does not shut down, without its parameter hard.
   */
  nothingToLose: boolean;
  /**
   * What an installation may write to with the decision: from the step
   * take-decision until it looked at the new system, or ended with
   * nothing written; null otherwise.
   */
  written: DisksWritten | null;
  /** The last look after an installation: whether what was to stay is there; null before one. */
  afterwards: DisksAfterwards | null;
}

/** The disks an installation may have written to with the decision. */
export interface DisksWritten {
  operationID: string;
  at: string | null;
  disks: WrittenDisk[];
}

/** A disk an installation writes to, by its key in the look the decision was made from. */
export interface WrittenDisk {
  key: string;
  model: string;
  size: number;
  use: 'system' | 'erase';
}

/** The look after an installation: whether what was to stay is there. */
export interface DisksAfterwards {
  operationID: string;
  at: string | null;
  /** Passed, Failed (missing says what is not there), or NotLooked (nobody could look). */
  result: 'Passed' | 'Failed' | 'NotLooked';
  /** ump's sentences of what was to stay and is not there: "data/vm1 was to stay, and it is not there". */
  missing: string[];
}

/** How the disks are written: everything erased, each disk by its use, or the old system replaced and the data kept. */
export type DecisionWay = 'erase' | 'disks' | 'keep';
/** What may be lost: what the look listed, or for a server nobody looked at, what the check before the first write may find. */
export type DecisionAllow = 'listed' | 'ifBlank' | 'ifOldSystem' | 'anything';
/** The use of a disk: the new system, erased and not used, or left as it is. */
export type DiskUse = 'system' | 'erase' | 'leave';

/** What a person asks for; everything else of a decision comes from the survey. */
export interface DiskWish {
  way: DecisionWay;
  /** "" or listed for a server that was looked at. */
  allow?: DecisionAllow | '';
  /** For the way disks: each disk of the survey once. */
  disks?: { key: string; use: DiskUse }[];
  /** For the way erase: the provider's volumes that are erased as well. */
  volumes?: string[];
  /** For the way keep; left out for the one old system there is, with nothing more formatted. */
  keep?: DiskWishKeep;
}

/** What a person asks for with the way keep. Keys are those of the survey's things. */
export interface DiskWishKeep {
  /** The thing with the old root; "" for the one old system that the survey shows. */
  root: string;
  /** Keep the old system's files too, in a folder of the new one. */
  keepRoot: boolean;
  /** Further volumes and partitions of the old system to format. */
  format: string[];
}

/** POST …/disks/plan. */
export interface DiskPlanRequest extends DiskWish {
  /** Whether the decision would free the server for others: needsName says then whether the name is typed. */
  free?: boolean;
  /** The OS profile to install, where it is known: the plan then says when its system cannot be installed so. */
  profile?: string;
  profileSource?: ProfileSource;
}

/** PUT …/disks/decision. */
export interface DiskDecisionRequest extends DiskWish {
  /** The plan's hash: the decision that the person saw. */
  hash: string;
  /** The plan's resourceVersion. */
  resourceVersion: string;
  free: boolean;
  note?: string;
  /** The host's object name, where the plan says needsName. */
  confirm?: string;
}

/** A disk and what happens to it. */
export interface PlanDisk {
  key: string;
  use: DiskUse | '';
  text: string;
}

/** Why a wish cannot be fulfilled: the field of the wish and the disk, where it is about one. */
export interface PlanProblem {
  field: string;
  key: string;
  text: string;
}

/** Where the new system mounts something that stays. */
export interface DiskMount {
  at: string;
  /** Where the old system had it, where that was another place; "" otherwise. */
  was: string;
  /** unlock when somebody has to give the passphrase first; "" otherwise. */
  needs: string;
}

/** Something that a decision lists as gone or as staying. */
export interface DiskItem {
  /** The thing's key in the survey, in a plan; "" in a decision, whose survey may be another by now. */
  key: string;
  kind: string;
  role: string;
  system: boolean;
  name: string;
  /** None where nobody can tell them: such a thing is listed as gone. */
  disks: string[];
  /** With the way keep, where the old system has what goes: "/" for its root. */
  at: string;
  /** With the way keep, where the new system mounts what stays. */
  mounts: DiskMount[];
  /** In a plan of the way keep: the wish may name what stays as to be formatted (keep.format). */
  canErase: boolean;
  text: string;
  holds: string;
  closed: boolean;
  size: number;
  /** -1 when it is not known. */
  used: number;
  mounted: boolean;
  /** The known data folders on a system's root: the loss that people forget. */
  folders: string[];
  /** How many things it stands for, when there were too many to list. */
  count: number;
}

export interface DiskLoss {
  count: number;
  used: number;
}

/** POST …/disks/plan: what a wish would do. */
export interface DiskPlan {
  resourceVersion: string;
  disks: PlanDisk[];
  gone: DiskItem[];
  stays: DiskItem[];
  problems: PlanProblem[];
  warnings: SurveyNote[];
  /** The decision's hash; "" where there are problems. */
  hash: string;
  loses: boolean;
  lost: DiskLoss;
  /** How many volumes and partitions with data stay. */
  kept: number;
  /** When the decision would run out if it were saved now; null when it would not. */
  expires: string | null;
  /** Saving it needs the host's name typed. */
  needsName: boolean;
  /** Everything on the disks may go once it is saved, as nothingToLose of HostDisks says it of the decision that is kept. */
  nothingToLose: boolean;
}

/** The decision about a server's disks. */
export interface DiskDecision {
  way: DecisionWay | '';
  allow: DecisionAllow | '';
  free: boolean;
  /** Person, Same, Policy or Release. */
  source: string;
  like: string;
  /** The rule that made it, with the source Policy: newServers. */
  policy: string;
  by: string;
  at: string | null;
  expires: string | null;
  note: string;
  disks: PlanDisk[];
  gone: DiskItem[];
  stays: DiskItem[];
  usedBy: string;
  hash: string;
  survey: string;
  /** What it does, in a line. */
  words: string;
  loses: boolean;
  lost: DiskLoss;
  /** How many volumes and partitions with data stay. */
  kept: number;
  /** With the way keep: the old system's files stay too. */
  keepRoot: boolean;
  /** Why it cannot be read; "" when it can. */
  problem: string;
}

/** The last look compared with the decision, or with the look before. */
export interface DiskCheck {
  operationID: string;
  at: string | null;
  result: 'Same' | 'Different' | 'Refused';
  decision: string;
  survey: string;
  differences: string[];
  /** What ump's installer said it would write, as its JSON, where the decision keeps the data; "" otherwise, and without hosts.install. */
  plan: string;
}

export interface HostDetail extends Host {
  details: DetailSection[];
  inspection: Inspection | null;
  /** The record of its acquisitions; null without one. */
  acquisitionRecord: AcquisitionRecord | null;
  /**
   * The reverse DNS entries the ISP has for the server's addresses, read at
   * every refresh where the account's provider has the rdns capability;
   * the primary IPv4 first.
   */
  reverseDNS: PTRRecord[];
  accountCapabilities: string[];
  /** Whether meshi has something to log in to the server with: the host's own login, or the account's SSH settings. */
  inspectionConfigured: boolean;
  /** The login of the host's own, which goes before the account's SSH settings; null without one. */
  login: HostLogin | null;
  /** Where a terminal on the host logs in; null for an archived host, absent in an older meshi's answer. */
  ssh?: HostSSH | null;
  /** Whether the host's account is there: an archived host outlives it. */
  accountExists: boolean;
  /** The host's life, oldest first, at most 100 entries. */
  history: HistoryEntry[];
  /**
   * The operating systems meshi installed on it, oldest first, at most
   * 10: an entry from the moment the installer was started.
   */
  installs: HostInstall[];
  /** How the claimed host is given back, or how that ended the last time; null without one, absent in an older meshi's answer. */
  giveBack?: HostGiveBack | null;
}

/** How a claimed host is given back (status.giveBack). */
export interface HostGiveBack {
  /** The object whose claim it is about. */
  consumer: { namespace: string; name: string };
  /**
   * Stopping (the cluster's system may still run), Erasing (it cannot start any
   * more), Waiting (for the next try at nextAt, or for what message says), Ended,
   * or a state of a later meshi.
   */
  state: string;
  /** Since when nothing of the cluster runs on the server. */
  stoppedAt: string | null;
  /** How many tries failed. */
  tries: number;
  nextAt: string | null;
  /** The bytes that were erased, and all of them; 0 before an erase began. */
  done: number;
  total: number;
  message: string;
}

/** What a host's own login logs in with: the account's key, a password of the host's own, or a private key of its own. */
export type LoginAuth = 'AccountKey' | 'Password' | 'Key';

/** How meshi logs in to one server, instead of with its account's SSH settings. The password or the key is in no answer. */
export interface HostLogin {
  auth: LoginAuth;
  user: string;
  port: number;
  /** The fingerprint of the host key somebody confirmed for this login; "" when nobody did. */
  hostKey: string;
}

/** The login that a terminal on a host takes, and what stands in the way of one now. */
export interface HostSSH {
  user: string;
  /** Its IPv4 address; "" when it has none. */
  address: string;
  port: number;
  /** Whose login it is: the rescue system the server waits in, the host's own, the installed system's, or the account's. */
  whose: 'rescue' | 'host' | 'installed' | 'account';
  /** The host key that has to answer, "SHA256:…"; "" while meshi knows none. */
  hostKey: string;
  /** User, port and host key in one text, which opening a terminal sends back; "" without a host key. */
  login: string;
  /** An administrator confirmed this very login for a terminal before. */
  lookedAt: boolean;
  /** The login they confirmed last, this one or another, as login; "" for none. Absent in an older meshi's answer. */
  confirmedLogin?: string;
  /** Why no terminal can open now; "" when nothing is known to stand in the way. */
  terminalProblem: 'operation' | 'half-written' | 'no-ipv4' | 'no-ssh' | 'no-login' | '';
  /** The problem in a sentence or two. */
  terminalMessage: string;
}

/** PUT …/login: the whole login, the password or the key with it each time: what is left out is not kept. */
export interface HostLoginInput {
  auth: LoginAuth;
  user: string;
  port: number;
  /** For Password only, which needs hostKey too. */
  password?: string;
  /** For Key only. */
  sshPrivateKey?: string;
  hostKey?: string;
}

/** POST …/login/host-key: the host key the server shows now, read without logging in. */
export interface HostKeyAnswer {
  address: string;
  port: number;
  /** "SHA256:…"; "" when it could not be read, and problem says why. */
  hostKey: string;
  /** As SSH names it, ecdsa-sha2-nistp256. */
  keyType: string;
  /** The key a person confirmed or a login of meshi's saw last; "" when meshi knows none. */
  known: string;
  problem: string;
}

/** An operating system meshi installed on a host (status.installs). */
export interface HostInstall {
  operationID: string;
  profile: string;
  profileSource: ProfileSource;
  hostname: string;
  /** The system, as the installer named it; "" until it ended well. */
  system: string;
  /** The user meshi logs in as afterwards, with the account's key. */
  admin: string;
  /** The version of ump's rescue system, and of the image it installed. */
  rescueVersion: string;
  imageVersion: string;
  by: string;
  startedAt: string | null;
  finishedAt: string | null;
  state: 'Running' | 'Succeeded' | 'Failed';
  message: string;
  /** The decision's way; for a server whose disks looked empty and that nobody decided about, the one the install made itself (erase). */
  way: DecisionWay;
  /** The decision's hash. */
  decision: string;
  /** With the way keep: how many volumes and partitions with data were to stay; 0 otherwise. */
  kept: number;
  /** The folder with the old system's files, where they were kept; "" otherwise. */
  keptRoot: string;
}

export interface AccountInspection {
  /** The Secret with the private key; "" when the account logs in with a password only. */
  sshKeySecret: string;
  /** Whether the account has a password to log in with; the password itself is never in an answer. */
  passwordSet: boolean;
  /**
   * Whether the password may go to a server whose host key no inspection
   * has recorded yet; and whether the first host key of a Hetzner Cloud
   * rescue system is trusted.
   */
  passwordToNewHostKey: boolean;
  user: string;
  port: number;
  auto: boolean;
  /**
   * Whether each sync registers the public half of the account's key at
   * the ISP when it is not there. Without a key it does nothing.
   */
  registerKey: boolean;
}

export interface AccountSSH {
  /** The public half as a line of authorized_keys: "ssh-ed25519 AAAA... meshi:default/robot-main". */
  publicKey: string;
  /** "SHA256:..." as ssh-keygen -l shows it. */
  fingerprintSHA256: string;
  /** The legacy MD5 form, "0f:d0:...", as Robot's key management shows it. */
  fingerprintMD5: string;
  /** Whether meshi made the key. */
  generated: boolean;
  /** Why meshi cannot use the key; "" when it can. */
  message: string;
  /** What the last sync found out about this key at the ISP; null while none has looked, and with registerKey off. */
  atISP: SSHKeyAtISP | null;
}

/**
 * An account's key at its ISP. A name alone: the key is there. A message
 * alone: the ISP refused it, or never answered. Both: it was there, and
 * the last look got no answer.
 */
export interface SSHKeyAtISP {
  /** The name the ISP has for the key; "" when it does not have the key, as far as meshi knows. */
  name: string;
  /** Why the last look or the registration failed; "" when it went through. */
  message: string;
}

/** A public key meshi registered at the ISP: its fingerprints, never the key. */
export interface KeyAtISP {
  /** The legacy MD5 form, "0f:d0:...", by which Hetzner knows the key. */
  fingerprintMD5: string;
  /** "SHA256:..."; "" when unknown. */
  fingerprintSHA256: string;
  /**
   * The key's name there: meshi-<namespace>-<account>- and the first 8
   * digits of its MD5 fingerprint. One that meshi registered before its
   * names had the digits is without them.
   */
  name: string;
  registeredAt: string | null;
}

/**
 * What the ISP's rescue system is to an account's hosts: the setting
 * spec.acquisition.rescue, and where the servers are.
 */
export interface AccountRescue {
  /** A host is Available only while its server waits in the rescue system; null while nobody answered that, which is as false. */
  required: boolean | null;
  answered: boolean;
  /** meshi moves a new server into the rescue system by itself, once that proves that it is new and has only a fresh system. */
  newServers: boolean;
  /** Since when a server that comes is a new one; null while that is off, and until meshi has listed the same servers twice. */
  newSince: string | null;
  /** Why none is, although newSince is there; "" when nothing keeps one from it. */
  newProblem: string;
  /** Trust the first host key of a rescue system that meshi started; inspection.passwordToNewHostKey allows the same without it. */
  trustFirstHostKey: boolean;
  /** What keeps the account's servers from waiting there, whether that is required or not; "" for nothing known. */
  problem: string;
  /** Hosts neither archived nor Missing by where their servers are: every one where it is required, else those somebody moved or asked to move. */
  counts: Record<RescueState, number>;
  /** The names of the hosts, archived ones too, whose servers may still let another key in than the account has now. */
  openToOldKey: string[];
  /** How many moves of the account start in an hour at most, 0 where the syncs leave too little for one, and how many requests they take in that time; null without a limit (Hetzner Cloud). */
  movesAnHour: number | null;
  syncRequestsAnHour: number | null;
}

export interface AccountAcquisition {
  enabled: boolean;
  /** When a sync first found it on and went through; null before that, and while it is off. */
  enabledSince: string | null;
  /** The account's hosts, neither archived nor Missing, that their acquisition keeps from being Available. */
  notAcquired: number;
  /** Absent in an older meshi's answer (rescueOf in lib/rescueSetting.ts). */
  rescue?: AccountRescue;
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
  /** Whether meshi examines the account's hosts before they are Available; null when the account does not say (off). */
  acquisition: AccountAcquisition | null;
  /**
   * The public half of the account's SSH key and its fingerprints, or why
   * meshi cannot read the key; null while it has not read it yet, and
   * without a key. Never the private half.
   */
  ssh: AccountSSH | null;
  /** The keys meshi registered at the ISP, oldest first; they stay there after the account has another. */
  keysAtISP: KeyAtISP[];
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
  /** The token's role, or the highest role of a signed-in person; "" for none. */
  role: Role | '';
  authMode: AuthMode;
  defaultNamespace: string;
  /** The namespaces the principal may read. */
  namespaces: string[];
  /**
   * The UI shows namespaces: meshi runs with --multi-namespace, watches
   * several namespaces, or the accounts, hosts and OS profiles the
   * principal reads are in several. False: all it sees is in one namespace.
   */
  multiNamespace: boolean;
  /** Where meshi keeps its objects: in Kubernetes, or in a database of its own (--database). */
  storage: 'kubernetes' | 'sqlite' | 'postgres';
  /** Whether a new account has acquisition on when its request does not say. */
  acquisitionDefault: boolean;
  /**
   * meshi gives terminals on hosts, and this is a signed-in person, who alone
   * may have one; where, the permission hosts.shell says. Absent in an older
   * meshi's answer.
   */
  terminal?: boolean;
  /** No permission that changes anything, in any namespace. */
  readOnly: boolean;
  /** Who asked; absent from servers without sign-in sessions. */
  principal?: PrincipalInfo;
  auth?: InfoAuth;
}

export interface InfoAuth {
  /**
   * Sign-in sessions are on for this host: publicURL is set, and this is its
   * host, or another name of this machine for an http publicURL.
   */
  sessions: boolean;
  /** The sign-in methods that are on: token, local, oidc, github, none. */
  methods: string[];
  /** Settings weaker than their floor; only for principals with access.read. */
  belowFloor?: BelowFloor[];
  /** How people get accounts of their own here; only for the shared admin token. */
  people?: PeopleSetup;
}

/**
 * How people get accounts of their own on this meshi, for whoever is here with
 * the shared admin token.
 */
export interface PeopleSetup {
  /**
   * accounts: people have them here; flag: --sign-in=two-factor; https: HTTPS
   * and an auth.yaml, since people do not sign in over http where meshi is;
   * file: the auth.yaml it reads; chart: the Helm chart's api.auth.signIn
   * (others may come). What the address of this page takes besides, only the
   * page knows.
   */
  how: string;
  /** With flag: meshi runs in a container of its image. */
  container?: boolean;
  /** With flag: the flag whose place it takes. */
  replaces?: string;
  /** With chart: new ISP accounts go to meshi's own namespace, where the chart refuses people. */
  ownNamespace?: boolean;
}

/** A setting weaker than its floor: accepted, logged and listed. */
export interface BelowFloor {
  /** The setting's path: "lockout.attempts". */
  setting: string;
  value: string;
  floor: string;
  /** Where the floor comes from: "PCI DSS 8.3.4". */
  source: string;
}

/** What kind of principal sent a request. */
export type PrincipalKind = 'User' | 'Token' | 'Proxy' | 'Anonymous';

/** How a principal proved who it is. */
export type SignInMethod = 'token' | 'local' | 'oidc' | 'github' | 'proxy' | 'none';

/** Who sent a request, as GET /api/v1/session and /api/v1/info show it. */
export interface PrincipalInfo {
  /** "user:alice", "token:admin", "proxy:alice@example.com" or "anonymous". */
  name: string;
  kind: PrincipalKind;
  /** The MeshiUser's name (kind User). */
  user?: string;
  displayName?: string;
  method: SignInMethod;
  /** The identity provider's ID (methods oidc and github). */
  provider?: string;
  /** The provider's groups at sign-in. */
  groups?: string[];
  /** A second factor was used at sign-in. */
  mfa: boolean;
  /** When the person signed in; null for bearer tokens. */
  authTime?: string | null;
}

/** A sign-in session (MeshiSession). */
export interface SessionInfo {
  name: string;
  user?: string;
  method: SignInMethod;
  provider?: string;
  createdAt: string;
  lastActivityAt: string;
  /** When the session ends without activity before. */
  idleExpiresAt: string;
  /** When the session ends whatever happens (the absolute limit). */
  expiresAt: string;
  address: string;
  /** The session of the request that asked. */
  current: boolean;
}

/** A role a principal holds in some namespaces, and the bindings that give it. */
export interface RoleGrant {
  role: Role;
  /** Namespace names, or ["*"] for all. */
  namespaces: string[];
  /** The bindings that give the role; absent for shared tokens and auth mode none. */
  bindings?: string[];
}

/** Permissions by namespace; "*" holds those of all namespaces. */
export type PermissionMap = Record<string, readonly string[]>;

/** GET /api/v1/session: who is signed in, and what they may do. */
export interface Session {
  principal: PrincipalInfo;
  /** null for bearer tokens and auth mode none. */
  session: SessionInfo | null;
  permissions: PermissionMap;
  roles: RoleGrant[];
}

export interface SessionList {
  items: SessionInfo[];
}

/** GET /api/v1/auth/methods: what the sign-in page offers. */
export interface AuthMethods {
  /** Sign-in sessions are on for this host: publicURL is set, and this is its host. */
  sessions: boolean;
  /** Where sessions are served, when publicURL is set (also on another host). */
  publicURL?: string;
  /** The token field is shown: a shared token is set, and the page takes it. */
  tokens: boolean;
  /**
   * A token typed in becomes a session here; else this tab keeps it. Absent in an older meshi's
   * answer: there sessions says it.
   */
  tokenSessions?: boolean;
  /** A local user's session needs the value of its page here (http); absent in an older meshi's answer. */
  pageValue?: boolean;
  /** Local users are on, with their password policy. */
  local?: LocalMethod;
  identityProviders: ProviderButton[];
  /** Where a sign-in with these providers starts, when that is not this page's host (http, another name of this machine). */
  identityProvidersAt?: string;
}

export interface LocalMethod {
  minLength: number;
  maxLength: number;
  /** letters-and-digits or none. */
  composition: string;
}

/** The bundled icons of provider buttons. */
export type ProviderIcon = 'google' | 'github' | 'microsoft' | 'gitlab' | 'okta' | 'keycloak' | 'key';

export interface ProviderButton {
  id: string;
  displayName: string;
  /** One of ProviderIcon (others may come). */
  icon: string;
  /** false: discovery failed or the client secret is missing; shown disabled. */
  available: boolean;
  /** /auth/login/<id>; the page adds ?return=<path>. */
  loginURL: string;
}

/** What a local sign-in needs next. */
export type SignInNext = 'done' | 'mfa' | 'mfa-enrollment' | 'password-change';

export interface SignInStep {
  next: SignInNext;
  /**
   * After a sign-in with a recovery code: how many unused codes are left.
   * Absent otherwise, and from servers that do not say.
   */
  recoveryCodesLeft?: number;
  /**
   * With done after a sign-in with a recovery code: sets up a new
   * authenticator app in this session, for ten minutes. Absent otherwise,
   * and from an older meshi.
   */
  newAppTicket?: string;
  /**
   * With done after a sign-in in which a code of the app was part: the ticket
   * of that code. Absent otherwise, and from an older meshi.
   */
  factor?: FactorTicket;
}

/** That the person proved their second factor a moment ago (auth/factor.ts). */
export interface FactorTicket {
  /** Goes with later requests in X-Meshi-Factor. */
  ticket: string;
  /** When it ends at the latest. */
  validUntil: string;
}

/** POST /api/v1/session/factor: a code of the app; none right after a sign-in at a provider. */
export interface FactorProof {
  code?: string;
  /** What for, for the audit log: a word, and a host as namespace/name. */
  for?: string;
  host?: string;
}

/** A code from the authenticator app, or a recovery code. */
export type MfaAnswer = { code: string } | { recoveryCode: string };

/** A new TOTP secret, to be confirmed with a code. */
export interface TotpEnrollment {
  /** The secret in base32, for typing in. */
  secret: string;
  /** otpauth://totp/... for the QR code. */
  otpauthURI: string;
}

export interface RecoveryCodes {
  /** Shown once. */
  recoveryCodes: string[];
  /** With a new app: the ticket of its first code, as in SignInStep. */
  factor?: FactorTicket;
}

export interface EnrollmentConfirmed extends SignInStep, RecoveryCodes {}

export interface PasswordChange {
  currentPassword: string;
  newPassword: string;
  /** The TOTP code, when the user has two-factor authentication. */
  code?: string;
}

export interface LogoutAnswer {
  /** Where to go next to sign out at the identity provider too. */
  providerLogoutURL?: string;
}

/** A rule a new password breaks (422 password_policy). */
export interface PolicyViolation {
  /** too_short, too_long, invalid, letters_and_digits, common, context or reused. */
  rule: string;
  message: string;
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
  /** bare-metal, cloud, or mixed for types that list both. */
  kind: string;
  fields: ProviderField[];
}

export interface Summary {
  hosts: {
    total: number;
    byPhase: Record<LivePhase, number>;
    byProvider: Record<string, number>;
    byLocation: Record<string, number>;
    byPower: Record<PowerState, number>;
    /** Hosts that are neither archived nor Missing and have no price, neither set by hand nor the ISP's. */
    unpriced: number;
    /** Archived hosts, which no other number counts. */
    archived: number;
    /** Archived hosts whose server the account still lists: the ISP may still bill them. */
    archivedListed: number;
    /** Hosts neither archived nor Missing that their acquisition keeps from being Available, by its state. */
    byAcquisition: Record<NotAcquired, number>;
    /** Hosts neither archived nor Missing that wait for a decision about their disks (the filter disks=decide). */
    waitDecision: number;
    /** Hosts neither archived nor Missing by where their servers are, seen from the ISP's rescue system (the filter rescue); absent in an older meshi's answer. */
    byRescue?: Record<RescueState, number>;
    /** Available hosts whose servers wait in the rescue system, ready for an install; absent in an older meshi's answer. */
    availableReady?: number;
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

/** Where an OS profile comes from: ump's storage, or a MeshiOSProfile of your own. */
export type ProfileSource = 'published' | 'own';

/** What names an OS profile: its source and its name (an own one in the namespace of the host). */
export interface ProfileRef {
  profileSource: ProfileSource;
  profile: string;
}

/** What meshi's last check said of a profile: the condition Valid. */
export interface OSProfileValid {
  status: 'True' | 'False' | 'Unknown';
  /** Valid, Invalid or StorageUnavailable; "" before the first check. */
  reason: string;
  message: string;
}

/** An OS profile of your own (a MeshiOSProfile). */
export interface OSProfile {
  source: 'own';
  namespace: string;
  name: string;
  yaml: string;
  os: string;
  family: string;
  /** The architectures ump's storage has the OS for; [] when not known. */
  archs: string[];
  description: string;
  valid: OSProfileValid;
  /** The check was of this YAML. */
  checked: boolean;
  /** Whether meshi can install it on a server, as far as is known without one. */
  installable: boolean;
  /** Why it cannot; "" when it can. */
  reason: string;
  /** Why it cannot take an old system's place and keep the data; "" when it can. */
  keepReason: string;
}

export interface OSProfileList {
  items: OSProfile[];
}

export interface OSProfileCreate {
  namespace?: string;
  name: string;
  yaml: string;
}

/** A profile ump's storage publishes, as its index lists it. */
export interface PublishedProfile {
  source: 'published';
  name: string;
  os: string;
  family: string;
  archs: string[];
  description: string;
  /** meshi offers it itself. */
  offered: boolean;
  /** Why this meshi's ump cannot install it, as far as the index tells; "" when nothing is known. */
  problem: string;
  /** Whether meshi can install it on a server, as far as is known without one. */
  installable: boolean;
  /** Why it cannot: problem where there is one; "" when it can. */
  reason: string;
  /** Why it cannot take an old system's place and keep the data; "" when it can. */
  keepReason: string;
}

/** GET /api/v1/osprofile-catalogue: the published profiles, the offered ones first. */
export interface OSProfileCatalogue {
  storage: string;
  /** The storage has no index: this is the list meshi's ump was built with. */
  builtin: boolean;
  /** When the list was read; null when it never was. */
  fetchedAt: string | null;
  /** Why the last reading failed; profiles is then the list read before, or []. */
  error: string;
  profiles: PublishedProfile[];
}

/** GET /api/v1/osprofile-catalogue/{name}: a published profile's file as the storage has it. */
export interface PublishedProfileFile {
  source: 'published';
  name: string;
  /** "" when this meshi's ump cannot read it. */
  yaml: string;
  /** Why this meshi's ump cannot read or install it; "" when it can. */
  problem: string;
}

export interface InspectionInput {
  /**
   * null: no key (removes the key on a patch). Left out, a patch of
   * settings that are there keeps the key; new settings without a key
   * and without existingSecret get a key meshi makes.
   */
  sshPrivateKey?: string | null;
  existingSecret?: string;
  /** Write-only. null removes it (patch); left out, a patch keeps it. */
  password?: string | null;
  /** Send the password to a server whose host key no inspection has recorded yet. */
  passwordToNewHostKey?: boolean;
  user?: string;
  port?: number;
  auto?: boolean;
  /**
   * Have each sync keep the public half of the key at the ISP. Left out, a
   * patch of settings that are there keeps what they say, new settings
   * with a key turn it on, and settings that end without a key turn it off.
   */
  registerKey?: boolean;
}

/** The acquisition setting of a request. */
export interface AcquisitionInput {
  enabled: boolean;
  /** Left out, it stays; null takes all of its settings away. */
  rescue?: RescueInput | null;
}

/** spec.acquisition.rescue of a request; what is left out stays. */
export interface RescueInput {
  /** null takes the answer back. */
  required?: boolean | null;
  /** It needs required, and hosts.install to turn it on. Left out, it goes off with required. */
  newServers?: boolean;
  trustFirstHostKey?: boolean;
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
  /** Left out, info's acquisitionDefault applies; null writes no setting (off). */
  acquisition?: AcquisitionInput | null;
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
  /** null removes the setting (off). */
  acquisition?: AcquisitionInput | null;
  /** Change the account's key although servers wait in the rescue system, which go on letting the old one in. */
  force?: boolean;
}

/** A price set by hand: all three fields; the amount at most 6 decimals. */
export interface PriceInput {
  amount: number;
  currency: string;
  period: 'month' | 'hour';
}

export interface HostPatch {
  maintenance?: boolean;
  description?: string;
  /** Merges: a value sets, null removes. */
  labels?: Record<string, string | null>;
  /** Sets the price by hand; null removes it, and the ISP's counts again. */
  price?: PriceInput | null;
  /** Sets when the server came, YYYY-MM-DD; null removes it, and firstSeen's date counts again. */
  since?: string | null;
}

export interface ActionRequest {
  action: HostAction;
  force?: boolean;
  /** The host's object name, typed by whoever asks: acquire-rescue and install need it. */
  confirm?: string;
  /**
   * The action's parameters: set-rdns takes ip and name (empty removes the
   * entry), accept a note, hold one that may be left out, release disks
   * (ask or free), inspect folders, install those of InstallParams,
   * acquire-rescue those of AcquireRescueParams; the others none.
   */
  params?: Record<string, string>;
  /**
   * For install of Talos only: the text of the machine configuration, which holds
   * the secrets of its cluster. It is in no answer, and no parameter names it.
   */
  machineConfig?: string;
}

/** The parameters of acquire-rescue. */
export interface AcquireRescueParams {
  /** What becomes of the server then: it stays in the rescue system, or starts from its disks. Left out: back. */
  then?: 'wait' | 'back';
  /**
   * Allows the reset of a server that does not shut down within 5 minutes,
   * and of one of which the ISP does not say whether it is on (power
   * 'unknown'): what it has not written yet is lost. Left out, such a server
   * runs on and the operation fails, unless HostDisks.nothingToLose. A server
   * that is off, or that waits in the rescue system, needs none of it.
   */
  hard?: 'true';
}

/** The parameters of install. */
export interface InstallParams {
  profile: string;
  profileSource: ProfileSource;
  /** The new system's host name: labels of a-z, 0-9 and "-" joined by dots. */
  hostname: string;
  /** The hash of the decision about the disks the person saw; left out for a server whose disks look empty and that nobody decided about. */
  decision?: string;
  /** For Talos: a person says that the network in the machine configuration is right as it is. */
  networkFromConfig?: 'true';
}

/** What a machine configuration says of its machine: nothing in it is secret. */
export interface MachineConfigFacts {
  type: 'controlplane' | 'worker';
  /** The cluster's name; "" when the file has none. */
  cluster: string;
  /** Where the cluster's API answers, https://203.0.113.10:6443; "" when the file has none. */
  endpoint: string;
  /** The file gives Talos volumes of its own, which may lie on other disks. */
  volumes: boolean;
}

/** POST …/actions?dryRun=true for install: what the install would do, and nothing started. */
export interface InstallCheck {
  /** null without a machine configuration in the request. */
  machineConfig: MachineConfigFacts | null;
}

/** The parameters of set-rdns. */
export interface SetRDNSParams {
  ip: string;
  /** A fully qualified host name; "" removes the entry. */
  name: string;
}

export interface OperationAnswer {
  operation: Operation;
}

export type ErrorCode =
  | 'bad_request'
  | 'unauthorized'
  | 'invalid_token'
  | 'invalid_session'
  | 'session_ended'
  | 'page_value_required'
  | 'invalid_credentials'
  | 'user_disabled'
  | 'user_inactive'
  | 'forbidden'
  | 'escalation'
  | 'self_grant'
  | 'csrf_header_missing'
  | 'not_found'
  | 'conflict'
  | 'last_user_admin'
  | 'misdirected_host'
  | 'invalid'
  | 'unknown_user'
  | 'password_policy'
  | 'too_many_failures'
  | 'too_many_streams'
  | 'internal'
  | 'unavailable'
  | 'auth_unavailable';

/** Why a session ended (401 session_ended). */
export type SessionEndedReason =
  | 'idle'
  | 'absolute'
  | 'signed_out'
  | 'revoked'
  | 'evicted'
  | 'replaced'
  | 'user_disabled'
  | 'user_deleted'
  | 'credentials_changed'
  | 'token_rotated'
  | 'key_retired'
  | 'mfa_required';

export interface ErrorBody {
  /** code is one of ErrorCode (others may come). */
  error: {
    code: string;
    message: string;
    /** 401 session_ended: one of SessionEndedReason. */
    reason?: string;
    /** 403 forbidden: the permission and the namespace the request lacked. */
    permission?: string;
    namespace?: string;
    /** 422 password_policy: the rules the new password breaks. */
    rules?: PolicyViolation[];
  };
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
  acquisition?: string[];
  disks?: string[];
  rescue?: string[];
  q?: string;
  selector?: string;
}
