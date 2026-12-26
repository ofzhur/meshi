// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// The add and edit account forms' state, checks and request bodies.

import type { KeyValueRow } from '../../components/KeyValueEditor';
import type {
  Account,
  AccountCreate,
  AccountInspection,
  AccountPatch,
  Info,
  InspectionInput,
  ProviderType,
  RescueInput,
} from '../../api/types';
import type { NamespaceGrant } from '../../auth/auth-context';
import { validateLabelKey, validateLabelValue } from '../../lib/labels';
import { rescueKeyUnreported } from '../../lib/rescue';
import { NO_KEY, RESCUE_FOR_NEW_ACCOUNTS, rescueOf } from '../../lib/rescueSetting';

/** The longest account name: host names append the server ID. */
export const MAX_ACCOUNT_NAME = 40;

const DNS_SUBDOMAIN = /^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$/;
const GO_DURATION = /^(\d+(\.\d+)?(ns|us|µs|ms|s|m|h))+$/;

export function checkName(name: string): string | null {
  if (!name) return 'is required';
  if (name.length > MAX_ACCOUNT_NAME) return `must be at most ${MAX_ACCOUNT_NAME} characters`;
  if (!DNS_SUBDOMAIN.test(name)) return 'use lower-case letters, digits, "-" and "."; start and end with a letter or digit';
  return null;
}

export function checkSecretName(name: string): string | null {
  if (!name) return 'is required';
  if (name.length > 253 || !DNS_SUBDOMAIN.test(name)) return 'is not a Secret name';
  return null;
}

/** Checks a Go duration of at least a minute; "" is fine (the default applies). */
export function checkInterval(v: string): string | null {
  if (!v) return null;
  if (!GO_DURATION.test(v)) return 'is not a duration (e.g. 15m, 1h)';
  if (durationSeconds(v) < 60) return 'must be at least 1m';
  return null;
}

const UNIT_SECONDS: Record<string, number> = { ns: 1e-9, us: 1e-6, µs: 1e-6, ms: 1e-3, s: 1, m: 60, h: 3600 };

export function durationSeconds(v: string): number {
  let total = 0;
  for (const m of v.matchAll(/(\d+(?:\.\d+)?)(ns|us|µs|ms|s|m|h)/g)) {
    total += Number(m[1]) * (UNIT_SECONDS[m[2] ?? 's'] ?? 0);
  }
  return total;
}

export function rowsFromMap(m: Record<string, string>): KeyValueRow[] {
  return Object.entries(m)
    .sort(([a], [b]) => a.localeCompare(b))
    .map(([key, value]) => ({ key, value }));
}

/** The label map of the rows (empty keys skipped) and the problems by row. */
export function labelsFromRows(rows: KeyValueRow[]): { labels: Record<string, string>; errors: (string | null)[] } {
  const labels: Record<string, string> = {};
  const errors = rows.map((r) => {
    const key = r.key.trim();
    const value = r.value.trim();
    if (!key && !value) return null;
    const problem = validateLabelKey(key) ?? validateLabelValue(value) ?? (key in labels ? `${key} appears twice` : null);
    if (!problem) labels[key] = value;
    return problem;
  });
  return { labels, errors };
}

/** The longest password the API takes, in bytes (UTF-8). */
export const MAX_PASSWORD_BYTES = 1024;

export interface InspectionForm {
  enabled: boolean;
  /**
   * let meshi make a key (new settings), paste a key, name an existing
   * Secret, keep the account's key (edit), or none (password only).
   */
  keyMode: 'generate' | 'paste' | 'existing' | 'keep' | 'none';
  sshPrivateKey: string;
  existingSecret: string;
  /**
   * set a password (none while the field is empty, when the account has
   * none), keep the account's (edit), or remove it (edit).
   */
  passwordMode: 'set' | 'keep' | 'remove';
  /** Write-only: never filled from the account. */
  password: string;
  /** It counts only with a password. */
  passwordToNewHostKey: boolean;
  /** The account has inspection settings (edit): a key left out of the request is kept. */
  saved: boolean;
  /** The account has a key, a password (edit): what "none" and "remove" take away. */
  keySaved: boolean;
  passwordSaved: boolean;
  user: string;
  port: string;
  auto: boolean;
  /** Keep the key at the ISP; it counts only with a key. */
  registerKey: boolean;
}

/** New settings: on, with a key meshi makes and keeps at the ISP, not automatic. */
export const emptyInspection = (): InspectionForm => ({
  enabled: true,
  keyMode: 'generate',
  sshPrivateKey: '',
  existingSecret: '',
  passwordMode: 'set',
  password: '',
  passwordToNewHostKey: false,
  saved: false,
  keySaved: false,
  passwordSaved: false,
  user: 'root',
  port: '22',
  auto: false,
  registerKey: true,
});

/** The form of an account's saved inspection settings (edit): the key and password kept, never shown. */
export function inspectionFormOf(saved: AccountInspection | null): InspectionForm {
  if (!saved) return emptyInspection();
  return {
    ...emptyInspection(),
    keyMode: saved.sshKeySecret ? 'keep' : 'none',
    saved: true,
    keySaved: Boolean(saved.sshKeySecret),
    passwordMode: saved.passwordSet ? 'keep' : 'set',
    passwordSaved: saved.passwordSet,
    // On without a password it lets no password go anywhere (AcquisitionForm
    // has what it allows all the same): one that this form sets asks anew.
    passwordToNewHostKey: saved.passwordToNewHostKey && saved.passwordSet,
    user: saved.user,
    port: String(saved.port),
    auto: saved.auto,
    // A key that this form gives the account is its first: as with new settings.
    registerKey: saved.sshKeySecret ? saved.registerKey : true,
  };
}

/** Whether the settings end with a key: one meshi makes counts. */
export function hasKey(f: InspectionForm): boolean {
  return f.keyMode !== 'none';
}

/** Whether the settings end with a password: a new one, or the account's kept. */
export function hasPassword(f: InspectionForm): boolean {
  return f.passwordMode === 'keep' || (f.passwordMode === 'set' && f.password !== '');
}

/** Whether the settings let the password go to a new host key. */
export function passwordGoesOut(f: InspectionForm): boolean {
  return hasPassword(f) && f.passwordToNewHostKey;
}

/** Problems of a password, as the API words them; never the password. */
export function checkPassword(password: string): string | null {
  const bytes = new TextEncoder().encode(password).length;
  if (bytes > MAX_PASSWORD_BYTES) return `must be at most ${MAX_PASSWORD_BYTES} bytes, not ${bytes}`;
  // eslint-disable-next-line no-control-regex
  if (/[\u0000-\u001f\u007f-\u009f]/.test(password)) return 'must not hold control characters (line breaks, tabs)';
  return null;
}

/** Problems of a pasted private key; only the API can read it. */
export function checkPrivateKey(key: string): string | null {
  if (!key.trim()) return 'paste a private key';
  return key.includes('PRIVATE KEY') ? null : 'is not a private key in OpenSSH or PEM form';
}

/** Problems of the inspection settings by API field name. */
export function checkInspection(f: InspectionForm): Record<string, string> {
  const e: Record<string, string> = {};
  if (!f.enabled) return e;
  if (f.keyMode === 'paste') {
    const p = checkPrivateKey(f.sshPrivateKey);
    if (p) e['inspection.sshPrivateKey'] = p;
  }
  if (f.keyMode === 'existing') {
    const p = checkSecretName(f.existingSecret.trim());
    if (p) e['inspection.existingSecret'] = p;
  }
  if (f.passwordMode === 'set') {
    const p = f.password === '' ? (f.passwordSaved ? 'enter the new password' : null) : checkPassword(f.password);
    if (p) e['inspection.password'] = p;
  }
  if (!hasKey(f) && !hasPassword(f) && !e['inspection.password']) {
    e.inspection = 'give a key, a password or both: meshi logs in with one of them';
  }
  if (/\s/.test(f.user)) e['inspection.user'] = 'is not a login name';
  const port = Number(f.port || '22');
  if (!Number.isInteger(port) || port < 1 || port > 65535) e['inspection.port'] = 'must be between 1 and 65535';
  return e;
}

/**
 * The request of checked settings. A key or password kept is left out,
 * one taken away is null (the API keeps what a patch leaves out). New
 * settings leave the key out for a key meshi makes and send null for
 * none. registerKey goes with a key only, as the form shows it, and the
 * opt-in for new host keys with a password only.
 */
export function inspectionInput(f: InspectionForm): InspectionInput {
  const out: InspectionInput = { user: f.user.trim() || 'root', port: Number(f.port || '22'), auto: f.auto };
  if (f.keyMode === 'paste') out.sshPrivateKey = f.sshPrivateKey.trim() + '\n';
  if (f.keyMode === 'existing') out.existingSecret = f.existingSecret.trim();
  if (f.keyMode === 'none' && (f.keySaved || !f.saved)) out.sshPrivateKey = null;
  // The password as typed: spaces at its ends are part of it.
  if (f.passwordMode === 'set' && f.password !== '') out.password = f.password;
  if (f.passwordMode === 'remove') out.password = null;
  if (passwordGoesOut(f)) out.passwordToNewHostKey = true;
  if (hasKey(f)) out.registerKey = f.registerKey;
  return out;
}

/**
 * The settings as they are, but for one. All five go along: a patch that
 * leaves one out puts it back to its default.
 */
function inspectionBut({ user, port, auto, passwordToNewHostKey, registerKey }: AccountInspection, other: InspectionInput): InspectionInput {
  return { user, port, auto, passwordToNewHostKey, registerKey, ...other };
}

/** The request that has meshi keep the account's key at the ISP. */
export function registerKeyPatch(saved: AccountInspection): AccountPatch {
  return { inspection: inspectionBut(saved, { registerKey: true }) };
}

/** What Available means in an account, and which host key of a rescue system meshi trusts. */
export interface AcquisitionForm {
  /** Hosts are Available only while their servers wait in the rescue system. It takes the account's acquisition along. */
  required: boolean;
  /** Examine the account's hosts before they are Available; it counts while required is off. */
  acquire: boolean;
  /** meshi moves new servers there by itself; it counts with required only, and turning it on needs hosts.install. */
  newServers: boolean;
  /** Trust the first host key of a rescue system; it counts where the ISP reports none, and goes with required there. */
  trust: boolean;
  /** Nobody touched the box for required: it is on where the account has a key, and the question stays open where not (asPreset). */
  preset?: boolean;
}

/** Whether the account's servers get in by a first host key: what the box for that shows. */
export function trustsFirst(f: AcquisitionForm): boolean {
  return f.required || f.trust;
}

/**
 * Whether an account trusts a rescue system's first host key by the older
 * setting for its password, and has none: the box for the newer one stands for
 * it then.
 */
export function trustsByOldSetting(saved: AccountInspection | null): boolean {
  return saved !== null && saved.passwordToNewHostKey && !saved.passwordSet;
}

/** Whether meshi moves the account's new servers to the rescue system by itself once the form is saved: what the box for that shows. */
export function takesNew(f: AcquisitionForm): boolean {
  return f.required && f.newServers;
}

/** What the servers of an account lack to wait in the rescue system: isp is what its ISP cannot do (ispLacks). */
export function rescueLacks(isp: string, withKey: boolean): string {
  return isp || (withKey ? '' : NO_KEY);
}

/** What the add dialog shows and sends: its own answer for required follows the key, as long as nobody gave another. */
export function asPreset(f: AcquisitionForm, withKey: boolean): AcquisitionForm {
  return f.preset ? { ...f, required: withKey } : f;
}

/** The same for whoever may not have meshi take new servers: that says of disks that nobody saw yet that they may be erased. */
export function asAllowed(f: AcquisitionForm, mayInstall: boolean): AcquisitionForm {
  return mayInstall ? f : { ...f, newServers: false };
}

/** The same after somebody changed something in what the dialog showed. */
export function changedPreset(shown: AcquisitionForm, next: AcquisitionForm): AcquisitionForm {
  return shown.preset && next.required === shown.required ? next : { ...next, preset: false };
}

/** The setting of a new account; undefined where the form could not ask. */
function newRescue(f: AcquisitionForm, provider: string, withKey: boolean): RescueInput | undefined {
  if (!withKey) return undefined;
  return {
    required: f.required,
    ...(takesNew(f) ? { newServers: true } : {}),
    ...(rescueKeyUnreported(provider) && trustsFirst(f) ? { trustFirstHostKey: true } : {}),
  };
}

export interface AddForm {
  type: string;
  name: string;
  namespace: string;
  description: string;
  credMode: 'enter' | 'existing';
  credentials: Record<string, string>;
  existingSecret: string;
  syncInterval: string;
  paused: boolean;
  hostLabels: KeyValueRow[];
  inspection: InspectionForm;
  acquisition: AcquisitionForm;
}

/**
 * An empty form; acquisition is how examining the hosts starts (info's
 * acquisitionDefault). Where that is off, so is having their servers wait in
 * the rescue system, which takes it along. Where they wait, new servers go there
 * by themselves, unless somebody unticks that: only an account added here starts
 * so.
 */
export function newAddForm(type: ProviderType | undefined, namespace: string, acquisition = false): AddForm {
  return {
    type: type?.name ?? '',
    name: '',
    namespace,
    description: '',
    credMode: 'enter',
    credentials: defaultCredentials(type),
    existingSecret: '',
    syncInterval: '',
    paused: false,
    hostLabels: [],
    inspection: emptyInspection(),
    acquisition: {
      required: RESCUE_FOR_NEW_ACCOUNTS && acquisition,
      acquire: acquisition,
      newServers: true,
      trust: false,
      preset: RESCUE_FOR_NEW_ACCOUNTS && acquisition,
    },
  };
}

export function defaultCredentials(type: ProviderType | undefined): Record<string, string> {
  return Object.fromEntries((type?.fields ?? []).map((f) => [f.key, f.default]));
}

/**
 * The namespaces to offer for a new account: those where accounts.write
 * is held, or every namespace meshi knows when it is held in all.
 */
export function writableNamespaces(grant: NamespaceGrant, info: Pick<Info, 'defaultNamespace' | 'namespaces'>): string[] {
  if (!grant.all) return grant.names;
  return [...new Set([info.defaultNamespace, ...info.namespaces])].sort();
}

/** The namespace a new account starts in: the one shown, else the default, else the first one allowed. */
export function startNamespace(shown: string, grant: NamespaceGrant, info: Pick<Info, 'defaultNamespace'>): string {
  const ok = (ns: string) => grant.all || grant.names.includes(ns);
  if (shown && ok(shown)) return shown;
  if (ok(info.defaultNamespace)) return info.defaultNamespace;
  return grant.names[0] ?? shown;
}

/** Checks the form; problems by API field name ("name", "credentials.token"). */
export function checkAddForm(f: AddForm, type: ProviderType | undefined): Record<string, string> {
  const e: Record<string, string> = {};
  const name = checkName(f.name.trim());
  if (name) e.name = name;
  if (!f.namespace.trim()) e.namespace = 'is required';
  if (f.credMode === 'enter') {
    for (const field of type?.fields ?? []) {
      if (field.required && !(f.credentials[field.key] ?? '').trim()) e[`credentials.${field.key}`] = 'is required';
    }
  } else {
    const p = checkSecretName(f.existingSecret.trim());
    if (p) e.existingSecret = p;
  }
  const interval = checkInterval(f.syncInterval.trim());
  if (interval) e.syncInterval = interval;
  const { errors } = labelsFromRows(f.hostLabels);
  const labelProblem = errors.find(Boolean);
  if (labelProblem) e.hostLabels = labelProblem;
  const key = withKey(f.inspection);
  return { ...e, ...checkInspection(f.inspection), ...checkRescue(asPreset(f.acquisition, key), rescueLacks('', key)) };
}

/** Whether the account logs in with a key after the form is saved. */
export function withKey(f: InspectionForm): boolean {
  return f.enabled && hasKey(f);
}

/** The problem of an account that wants its servers in the rescue system and lacks something for it (rescueLacks). */
export function checkRescue(f: AcquisitionForm, lacks: string): Record<string, string> {
  return f.required && lacks ? { [REQUIRED_FIELD]: lacks } : {};
}

/** The API's name of the setting, in its refusals. */
export const REQUIRED_FIELD = 'acquisition.rescue.required';

/** The create request of a checked form; mayInstall says that whoever adds the account holds hosts.install there. */
export function addFormBody(f: AddForm, type: ProviderType | undefined, mayInstall = true): AccountCreate {
  const body: AccountCreate = { namespace: f.namespace.trim(), name: f.name.trim(), type: f.type };
  if (f.description.trim()) body.description = f.description.trim();
  if (f.syncInterval.trim()) body.syncInterval = f.syncInterval.trim();
  if (f.paused) body.paused = true;
  const { labels } = labelsFromRows(f.hostLabels);
  if (Object.keys(labels).length) body.hostLabels = labels;
  if (f.credMode === 'enter') {
    const creds: Record<string, string> = {};
    for (const field of type?.fields ?? []) {
      const v = (f.credentials[field.key] ?? '').trim();
      if (v) creds[field.key] = v;
    }
    body.credentials = creds;
  } else {
    body.existingSecret = f.existingSecret.trim();
  }
  if (f.inspection.enabled) body.inspection = inspectionInput(f.inspection);
  // Always as the form shows it: the server's defaults may change meanwhile,
  // and the question is not asked again.
  const key = withKey(f.inspection);
  const acquisition = asAllowed(asPreset(f.acquisition, key), mayInstall);
  const rescue = newRescue(acquisition, f.type, key);
  body.acquisition = { enabled: acquisition.required || acquisition.acquire, ...(rescue ? { rescue } : {}) };
  return body;
}

type SavedAccount = Pick<Account, 'type' | 'inspection' | 'acquisition'>;

/**
 * The form of an account's saved settings (edit). An account that trusts a
 * first host key by the older setting for its password, and has none, shows
 * the box for it on.
 */
export function acquisitionFormOf(account: SavedAccount): AcquisitionForm {
  const { required, newServers, trustFirstHostKey } = rescueOf(account);
  return {
    required: required === true,
    acquire: account.acquisition?.enabled ?? false,
    newServers,
    trust: trustFirstHostKey || trustsByOldSetting(account.inspection),
  };
}

/**
 * What of the settings changed, as a patch: nothing where nothing did. next is
 * the patch's inspection (undefined: it stays), and withKey says whether the
 * account has a key then. Where the older setting is what trusts a first host
 * key, taking that away turns it off, and a save that writes the SSH settings,
 * which leaves it out, puts the newer one in its place.
 */
export function acquisitionPatch(
  f: AcquisitionForm,
  account: SavedAccount,
  next: InspectionInput | null | undefined,
  withKey: boolean,
): Pick<AccountPatch, 'acquisition' | 'inspection'> {
  const { inspection } = account;
  const saved = rescueOf(account);
  const out: Pick<AccountPatch, 'acquisition' | 'inspection'> = {};
  const rescue: RescueInput = {};
  if (f.required !== (saved.required === true)) rescue.required = f.required;
  if (takesNew(f) !== saved.newServers) rescue.newServers = takesNew(f);
  if (rescueKeyUnreported(account.type)) {
    const trust = trustsFirst(f);
    const older = (next === undefined ? inspection : next)?.passwordToNewHostKey ?? false;
    if (trust && withKey && !saved.trustFirstHostKey && !older) rescue.trustFirstHostKey = true;
    if (!trust && saved.trustFirstHostKey) rescue.trustFirstHostKey = false;
    if (!trust && next === undefined && inspection && trustsByOldSetting(inspection)) {
      out.inspection = inspectionBut(inspection, { passwordToNewHostKey: false });
    }
  }
  const enabled = f.required || f.acquire;
  const changed = Object.keys(rescue).length > 0;
  if (changed || enabled !== (account.acquisition?.enabled ?? false)) out.acquisition = { enabled, ...(changed ? { rescue } : {}) };
  return out;
}
