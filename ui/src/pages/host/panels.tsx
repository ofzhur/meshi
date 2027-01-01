// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { CircleStop, Cpu, FileText, HardDrive, KeyRound, Network, Pencil, Server, Trash2 } from 'lucide-react';
import { useState, type ReactNode } from 'react';
import { errorMessage } from '../../api/client';
import { useCancelOperation, useHostDisks, type HostRef } from '../../api/queries';
import type { Disk, Hardware, HostDetail, HostSSH, Operation } from '../../api/types';
import { AccountLink } from '../../components/AccountLink';
import { ConfirmDialog } from '../../components/ConfirmDialog';
import { CopyValue } from '../../components/CopyButton';
import { Mascot } from '../../components/Mascot';
import { RelativeTime } from '../../components/RelativeTime';
import {
  ConditionStatus,
  HardwareSourceBadge,
  OperationBadge,
  PriceSourceBadge,
  ProviderLabel,
  SinceSourceBadge,
} from '../../components/status';
import { Badge } from '../../components/ui/Badge';
import { Button } from '../../components/ui/Button';
import { DefinitionList, EmptyState, Panel } from '../../components/ui/misc';
import { useToast } from '../../components/ui/toast-context';
import {
  diskTypeLabel,
  formatCores,
  formatDiskSize,
  formatDate,
  formatDuration,
  formatMemory,
  formatPrice,
  summarizeDisks,
  totalDiskBytes,
} from '../../lib/format';
import { disksVersion } from '../../lib/disks';
import { claimWithoutMachine } from '../../lib/consumer';
import { giveBackLine } from '../../lib/giveBack';
import { clusterCancelSentence, installCancelLabel, installCancelSentence, installKeeps, installStaysThere, writtenBefore } from '../../lib/install';
import { LOGIN_HELP, LOGIN_MISSING, loginProblem, loginText, noLoginText, removeLoginProblem } from '../../lib/login';
import { useMultiNamespace } from '../../lib/namespace';
import { ispPriceText } from '../../lib/price';
import { busyProblem, isClaimed } from '../../lib/power';
import { groupPTRs } from '../../lib/rdns';
import { CANCELLED_NEW_SERVER, isNewServerMove } from '../../lib/newServers';
import { CANCELLED_RETURN, isReturn } from '../../lib/returns';
import { shutdownCancelSentence } from '../../lib/shutdown';
import { sshCommand } from '../../lib/ssh';
import { ACTION_LABEL, isCancellable, isOperationActive, stepLabel, stepsActive, stepText } from '../../lib/status';
import { cn } from '../../lib/util';
import { InstallEnd, InstallProgress } from './InstallProgress';
import { LoginDialog } from './LoginDialog';
import { PriceDialog } from './PriceDialog';
import { RefusedInspect } from './RefusedInspect';
import { RemoveLoginDialog } from './RemoveLoginDialog';
import { ReverseDNSDialog } from './ReverseDNSDialog';
import { ShutdownEnd } from './ShutdownEnd';
import { SinceDialog } from './SinceDialog';

function Sub({ icon, children }: { icon: ReactNode; children: ReactNode }) {
  return (
    <h3 className="mb-2 flex items-center gap-1.5 text-xs font-semibold tracking-wide text-muted uppercase">
      <span aria-hidden className="text-subtle">
        {icon}
      </span>
      {children}
    </h3>
  );
}

const muted = <span className="text-subtle">—</span>;

/** The small pencil next to a value its editors may change; with a reason, off and saying why. */
function EditButton({ label, onClick, disabledReason }: { label: string; onClick: () => void; disabledReason?: string }) {
  return (
    <Button
      size="icon-sm"
      variant="ghost"
      aria-label={label}
      title={disabledReason ?? label}
      disabled={disabledReason !== undefined}
      onClick={onClick}
    >
      <Pencil className="size-3.5" aria-hidden />
    </Button>
  );
}

export function HardwarePanel({ host }: { host: HostDetail }) {
  const hw = host.hardware;
  return (
    <Panel
      title="Hardware"
      data-testid="hardware-panel"
      actions={
        hw && (
          <>
            <HardwareSourceBadge source={hw.source} />
            {hw.collectedAt && <RelativeTime time={hw.collectedAt} className="text-xs text-muted" />}
          </>
        )
      }
    >
      {hw ? (
        <HardwareBody hw={hw} kind={host.kind} />
      ) : (
        <EmptyState
          className="py-6"
          icon={<Cpu className="size-5" />}
          title="No hardware facts yet"
          description={
            host.inspectionConfigured
              ? 'Refresh reads them from the provider; Inspect reads them on the server over SSH.'
              : 'Refresh reads them from the provider.'
          }
        />
      )}
    </Panel>
  );
}

/** Words joined by a space, the empty ones left out. */
function joined(...words: string[]): string {
  return words.filter(Boolean).join(' ');
}

/**
 * What the firmware says of the machine (DMI), how it booted and its
 * BMC, as rows: only the facts that are known.
 */
function machineFacts(hw: Hardware): { label: string; value: ReactNode }[] {
  const items: { label: string; value: ReactNode }[] = [];
  const d = hw.dmi;
  if (d) {
    const system = joined(d.systemVendor, d.systemProduct);
    if (system) items.push({ label: 'System', value: system });
    if (d.systemSerial) items.push({ label: 'Serial', value: <CopyValue value={d.systemSerial} what="serial number of the system" /> });
    if (d.systemUUID) items.push({ label: 'UUID', value: <CopyValue value={d.systemUUID} what="UUID of the system" /> });
    const board = joined(d.boardVendor, d.boardProduct);
    if (board) items.push({ label: 'Board', value: board });
    if (d.boardSerial) items.push({ label: 'Board serial', value: <CopyValue value={d.boardSerial} what="serial number of the board" /> });
    const bios = joined(d.biosVendor, d.biosVersion, d.biosDate && `(${d.biosDate})`);
    if (bios) items.push({ label: 'BIOS', value: bios });
  }
  if (hw.firmware) items.push({ label: 'Boot', value: hw.firmware === 'uefi' ? 'UEFI' : 'BIOS' });
  if (hw.bmc) {
    const b = hw.bmc;
    items.push({
      label: 'BMC',
      value:
        b.present === 'yes' ? (
          <span className="flex flex-wrap items-center gap-x-3 gap-y-1" data-testid="hardware-bmc">
            <span>IPMI</span>
            {b.ipv4 && <CopyValue value={b.ipv4} what="IPv4 address of the BMC" />}
            {b.mac && <CopyValue value={b.mac} what="MAC address of the BMC" />}
          </span>
        ) : (
          <span data-testid="hardware-bmc">{b.present === 'no' ? 'none' : 'unknown'}</span>
        ),
    });
  }
  return items;
}

const HEALTH_TONE = { ok: 'success', failed: 'danger', unknown: 'neutral' } as const;

/** A disk's health at an acquisition: a badge and what the check said. */
function DiskHealthBadge({ disk }: { disk: Disk }) {
  if (!disk.health) return <>—</>;
  return (
    <span className="inline-flex flex-wrap items-center gap-x-2 gap-y-0.5" data-testid="disk-health">
      <Badge tone={HEALTH_TONE[disk.health]} dot title={disk.healthMessage || undefined}>
        {disk.health}
      </Badge>
      {disk.healthMessage && <span className="text-xs text-muted">{disk.healthMessage}</span>}
    </span>
  );
}

function HardwareBody({ hw, kind }: { hw: Hardware; kind: string }) {
  const showDiskName = hw.disks.some((d) => d.name);
  const showDiskModel = hw.disks.some((d) => d.model);
  const showDiskSerial = hw.disks.some((d) => d.serial);
  const showDiskWWN = hw.disks.some((d) => d.wwn);
  const showDiskFirmware = hw.disks.some((d) => d.firmwareRevision);
  const showDiskHealth = hw.disks.some((d) => d.health);
  const machine = machineFacts(hw);
  return (
    <div className="space-y-5">
      <div className="grid grid-cols-1 gap-5 md:grid-cols-2">
        <div>
          <Sub icon={<Cpu className="size-3.5" />}>Processor and memory</Sub>
          <DefinitionList
            items={[
              { label: 'CPU', value: hw.cpu.model || muted },
              { label: 'Cores', value: <span className="tabular">{formatCores(hw.cpu, kind)}</span> },
              ...(hw.cpu.type ? [{ label: 'vCPU type', value: hw.cpu.type }] : []),
              { label: 'Architecture', value: hw.arch || muted },
              { label: 'Memory', value: <span className="tabular">{formatMemory(hw.memoryBytes)}</span> },
            ]}
          />
        </div>
        <div>
          <Sub icon={<HardDrive className="size-3.5" />}>Storage</Sub>
          <DefinitionList
            items={[
              { label: 'Disks', value: summarizeDisks(hw.disks) },
              { label: 'Total', value: <span className="tabular">{formatDiskSize(totalDiskBytes(hw.disks))}</span> },
            ]}
          />
        </div>
        {machine.length > 0 && (
          <div data-testid="hardware-machine">
            <Sub icon={<Server className="size-3.5" />}>Machine</Sub>
            <DefinitionList items={machine} />
          </div>
        )}
      </div>

      {hw.disks.length > 0 && (
        <div className="overflow-x-auto rounded-lg border border-border">
          <table className="w-full text-sm" aria-label="Disks">
            <thead className="bg-surface-2/50 text-left text-xs text-muted">
              <tr>
                <th scope="col" className="px-3 py-1.5 font-medium">
                  #
                </th>
                {showDiskName && (
                  <th scope="col" className="px-3 py-1.5 font-medium">
                    Device
                  </th>
                )}
                <th scope="col" className="px-3 py-1.5 font-medium">
                  Type
                </th>
                <th scope="col" className="px-3 py-1.5 text-right font-medium">
                  Size
                </th>
                {showDiskModel && (
                  <th scope="col" className="px-3 py-1.5 font-medium">
                    Model
                  </th>
                )}
                {showDiskSerial && (
                  <th scope="col" className="px-3 py-1.5 font-medium">
                    Serial
                  </th>
                )}
                {showDiskWWN && (
                  <th scope="col" className="px-3 py-1.5 font-medium">
                    WWN
                  </th>
                )}
                {showDiskFirmware && (
                  <th scope="col" className="px-3 py-1.5 font-medium">
                    Firmware
                  </th>
                )}
                {showDiskHealth && (
                  <th scope="col" className="px-3 py-1.5 font-medium">
                    Health
                  </th>
                )}
              </tr>
            </thead>
            <tbody>
              {hw.disks.map((d, i) => (
                <tr key={i} className="border-t border-border">
                  <td className="px-3 py-1.5 text-muted tabular">{i + 1}</td>
                  {showDiskName && <td className="px-3 py-1.5 font-mono text-xs">{d.name || '—'}</td>}
                  <td className="px-3 py-1.5">{d.type ? diskTypeLabel(d.type) : '—'}</td>
                  <td className="px-3 py-1.5 text-right tabular">{formatDiskSize(d.sizeBytes)}</td>
                  {showDiskModel && <td className="px-3 py-1.5">{d.model || '—'}</td>}
                  {showDiskSerial && <td className="px-3 py-1.5 font-mono text-xs">{d.serial || '—'}</td>}
                  {showDiskWWN && <td className="px-3 py-1.5 font-mono text-xs">{d.wwn || '—'}</td>}
                  {showDiskFirmware && <td className="px-3 py-1.5 font-mono text-xs">{d.firmwareRevision || '—'}</td>}
                  {showDiskHealth && (
                    <td className="px-3 py-1.5">
                      <DiskHealthBadge disk={d} />
                    </td>
                  )}
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}

      {hw.nics.length > 0 && (
        <div>
          <Sub icon={<Network className="size-3.5" />}>Network interfaces</Sub>
          <div className="overflow-x-auto rounded-lg border border-border">
            <table className="w-full text-sm" aria-label="Network interfaces">
              <thead className="bg-surface-2/50 text-left text-xs text-muted">
                <tr>
                  <th scope="col" className="px-3 py-1.5 font-medium">
                    Name
                  </th>
                  <th scope="col" className="px-3 py-1.5 font-medium">
                    MAC
                  </th>
                  <th scope="col" className="px-3 py-1.5 text-right font-medium">
                    Speed
                  </th>
                </tr>
              </thead>
              <tbody>
                {hw.nics.map((n) => (
                  <tr key={n.name} className="border-t border-border">
                    <td className="px-3 py-1.5 font-mono text-xs">{n.name}</td>
                    <td className="px-3 py-1.5">
                      <CopyValue value={n.mac} what={`MAC address of ${n.name}`} />
                    </td>
                    <td className="px-3 py-1.5 text-right tabular">
                      {n.speedMbps > 0 ? (n.speedMbps >= 1000 ? `${n.speedMbps / 1000} Gbit/s` : `${n.speedMbps} Mbit/s`) : '—'}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </div>
      )}

      {hw.description.length > 0 && (
        <div>
          <Sub icon={<FileText className="size-3.5" />}>As the provider describes it</Sub>
          <ul className="space-y-0.5 text-sm text-muted" data-testid="hardware-description">
            {hw.description.map((line, i) => (
              <li key={i}>{line}</li>
            ))}
          </ul>
        </div>
      )}
    </div>
  );
}

/**
 * The reverse DNS name of an address under it, and for those who may set
 * it a pencil that opens the dialog. notRead: meshi has not read the
 * host's entries yet, so there is no name to show, not even none.
 */
function PTRLine({
  address,
  name,
  notRead = false,
  onEdit,
  busy,
}: {
  address: string;
  name: string | undefined;
  notRead?: boolean;
  onEdit?: () => void;
  /** Why the buttons are off while another operation waits or runs. */
  busy?: string | undefined;
}) {
  return (
    <span className="flex flex-wrap items-center gap-1 text-xs text-muted" data-testid="ptr" data-address={address}>
      <span title="The reverse DNS (PTR) entry at the ISP">PTR</span>{' '}
      {name ? (
        <span className="font-mono break-all text-fg">{name}</span>
      ) : notRead ? (
        <span className="text-subtle">not read yet: refresh the host</span>
      ) : (
        <span className="text-subtle">none</span>
      )}
      {onEdit && (
        <EditButton label={`Edit the reverse DNS of ${address}`} onClick={onEdit} disabledReason={busy} />
      )}
    </span>
  );
}

/** An address of the host and, where its ISP keeps them, the reverse DNS name of each of its addresses. */
function AddressValue({
  value,
  what,
  entries,
  notRead = false,
  onEdit,
  onAdd,
  busy,
}: {
  value: string;
  what: string;
  entries: { address: string; name: string | undefined; own?: boolean }[];
  notRead?: boolean;
  onEdit?: (address: string) => void;
  onAdd?: () => void;
  /** Why the buttons are off while another operation waits or runs. */
  busy?: string | undefined;
}) {
  return (
    <div className="grid gap-0.5">
      <CopyValue value={value} what={what} />
      {entries.map((e) =>
        e.own ? (
          <PTRLine
            key={e.address}
            address={e.address}
            name={e.name}
            notRead={notRead}
            onEdit={onEdit && (() => onEdit(e.address))}
            busy={busy}
          />
        ) : (
          <span key={e.address} className="grid gap-0.5">
            <span className="font-mono text-xs break-all">{e.address}</span>
            <PTRLine address={e.address} name={e.name} onEdit={onEdit && (() => onEdit(e.address))} busy={busy} />
          </span>
        ),
      )}
      {onAdd && (
        <span>
          <Button
            size="sm"
            variant="ghost"
            className="-ml-2"
            disabled={busy !== undefined}
            title={busy}
            onClick={onAdd}
          >
            Add a reverse DNS entry
          </Button>
        </span>
      )}
    </div>
  );
}

export function OverviewPanel({
  host,
  canUpdate,
  canSetRDNS = false,
}: {
  host: HostDetail;
  canUpdate: boolean;
  /** Whether the principal may set reverse DNS entries: hosts.operate and hosts.update, an account with the rdns capability. */
  canSetRDNS?: boolean;
}) {
  // With one namespace in use, the host's goes without saying.
  const multi = useMultiNamespace();
  const givenBack = giveBackLine(host);
  const noMachine = claimWithoutMachine(host);
  const [editing, setEditing] = useState(false);
  // The address whose reverse DNS entry is edited; '' for a new one of the IPv6 prefix.
  const [rdns, setRDNS] = useState<string | null>(null);
  const ptrs = groupPTRs(host);
  // An archived host cannot be refreshed: it shows the entries read
  // before it was archived, and no "not read yet" line asking for a refresh.
  const archived = host.phase === 'Archived';
  const showPTRs = host.reverseDNS.length > 0 || (host.accountCapabilities.includes('rdns') && !archived);
  // Once read, the entries always have the primary IPv4's (with an empty
  // name where it has none): no entries at all means not read yet.
  const notRead = host.reverseDNS.length === 0;
  // As the host's action buttons: off while an operation runs (the API
  // would refuse the request).
  const busy = busyProblem(host);
  const onEdit = canSetRDNS ? (address: string) => setRDNS(address) : undefined;
  return (
    <Panel title="Server" data-testid="overview-panel">
      <DefinitionList
        items={[
          {
            label: 'IPv4',
            value:
              showPTRs && host.ipv4 ? (
                <AddressValue
                  value={host.ipv4}
                  what="IPv4 address"
                  entries={[{ address: host.ipv4, name: ptrs.ipv4?.name, own: true }]}
                  notRead={notRead}
                  onEdit={onEdit}
                  busy={busy}
                />
              ) : (
                <CopyValue value={host.ipv4} what="IPv4 address" />
              ),
          },
          {
            label: 'IPv6',
            value:
              showPTRs && host.ipv6 ? (
                <AddressValue
                  value={host.ipv6}
                  what="IPv6 address"
                  entries={ptrs.ipv6.map((e) => ({ address: e.address, name: e.name, own: e.address === host.ipv6 }))}
                  onEdit={onEdit}
                  onAdd={canSetRDNS && host.ipv6.includes('/') ? () => setRDNS('') : undefined}
                  busy={busy}
                />
              ) : (
                <CopyValue value={host.ipv6} what="IPv6 address" />
              ),
          },
          ...(showPTRs && ptrs.other.length > 0
            ? [
                {
                  label: 'Other addresses',
                  value: (
                    <div className="grid gap-1.5">
                      {ptrs.other.map((e) => (
                        <AddressValue
                          key={e.address}
                          value={e.address}
                          what="address"
                          entries={[{ address: e.address, name: e.name, own: true }]}
                          onEdit={onEdit}
                          busy={busy}
                        />
                      ))}
                    </div>
                  ),
                },
              ]
            : []),
          { label: 'Server ID', value: <CopyValue value={host.serverID} what="server ID" /> },
          { label: 'Server name', value: host.serverName || muted },
          {
            label: 'Account',
            value: <AccountLink namespace={host.namespace} account={host.account} exists={host.accountExists} />,
          },
          { label: 'Provider', value: <ProviderLabel type={host.provider} kind={host.kind} /> },
          { label: 'Kind', value: host.kind || muted },
          { label: 'Product', value: host.product || muted },
          { label: 'Location', value: host.location ? <span className="font-mono text-xs">{host.location}</span> : muted },
          { label: 'Architecture', value: host.arch || muted },
          {
            label: 'Price',
            value: (
              <div data-testid="host-price">
                <span className="flex flex-wrap items-center gap-1.5">
                  <span className="tabular">{formatPrice(host.price)}</span>
                  <PriceSourceBadge host={host} />
                  {canUpdate && <EditButton label="Edit the price" onClick={() => setEditing(true)} />}
                </span>
                {host.price?.source === 'manual' && host.providerPrice && (
                  <span className="block text-xs text-muted">{ispPriceText(host)}</span>
                )}
              </div>
            ),
          },
          ...(multi ? [{ label: 'Namespace', value: host.namespace }] : []),
          ...(host.consumer
            ? [
                {
                  label: 'Claimed by',
                  value: (
                    <>
                      <span className="font-mono text-xs">
                        {host.consumer.kind} {host.consumer.namespace}/{host.consumer.name}
                      </span>
                      {givenBack && (
                        <span className="block text-xs break-words text-muted" data-testid="give-back">
                          {givenBack}
                        </span>
                      )}
                      {noMachine && (
                        <span className="block text-xs break-words" data-testid="consumer-gone">
                          {noMachine}
                        </span>
                      )}
                    </>
                  ),
                },
              ]
            : []),
        ]}
      />
      {editing && <PriceDialog host={host} onClose={() => setEditing(false)} />}
      {rdns !== null && <ReverseDNSDialog host={host} address={rdns || null} onClose={() => setRDNS(null)} />}
    </Panel>
  );
}

export function ProviderDetailsPanel({ host }: { host: HostDetail }) {
  return (
    <Panel
      title="Provider details"
      data-testid="details-panel"
      actions={host.detailsUpdated && <RelativeTime time={host.detailsUpdated} className="text-xs text-muted" />}
    >
      {host.details.length === 0 ? (
        <p className="text-sm text-muted">Not read yet. Refresh reads the provider&apos;s details.</p>
      ) : (
        <div className="grid grid-cols-1 gap-5 md:grid-cols-2">
          {host.details.map((section) => (
            <section key={section.name} aria-label={section.name}>
              <h3 className="mb-2 text-xs font-semibold tracking-wide text-muted uppercase">{section.name}</h3>
              <DefinitionList
                items={section.fields.map((f) => ({
                  key: f.key,
                  label: f.label || f.key,
                  value: f.value || muted,
                }))}
              />
            </section>
          ))}
        </div>
      )}
    </Panel>
  );
}

export function ConditionsPanel({ host }: { host: HostDetail }) {
  return (
    <Panel title="Conditions" bodyClassName="p-0">
      {host.conditions.length === 0 ? (
        <p className="p-4 text-sm text-muted">No conditions yet.</p>
      ) : (
        <div className="overflow-x-auto">
          <table className="w-full text-sm" aria-label="Conditions">
            <thead className="bg-surface-2/50 text-left text-xs text-muted">
              <tr>
                {['Type', 'Status', 'Reason', 'Message', 'Since'].map((h) => (
                  <th key={h} scope="col" className="px-4 py-1.5 font-medium">
                    {h}
                  </th>
                ))}
              </tr>
            </thead>
            <tbody>
              {host.conditions.map((c) => (
                <tr key={c.type} className="border-t border-border align-top">
                  <td className="px-4 py-2 font-medium">{c.type}</td>
                  <td className="px-4 py-2">
                    <ConditionStatus status={c.status} />
                  </td>
                  <td className="px-4 py-2 text-muted">{c.reason || '—'}</td>
                  <td className="px-4 py-2 break-words text-muted">{c.message || '—'}</td>
                  <td className="px-4 py-2 text-muted">
                    <RelativeTime time={c.lastTransitionTime} />
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </Panel>
  );
}

export function TimesPanel({ host, canUpdate }: { host: HostDetail; canUpdate: boolean }) {
  const [editing, setEditing] = useState(false);
  return (
    <Panel title="Timeline">
      <DefinitionList
        items={[
          {
            label: 'Since',
            value: (
              <span className="flex flex-wrap items-center gap-1.5" data-testid="host-since">
                <span>{formatDate(host.since)}</span>
                <SinceSourceBadge host={host} />
                {canUpdate && <EditButton label="Edit the date" onClick={() => setEditing(true)} />}
              </span>
            ),
          },
          { label: 'First seen', value: <RelativeTime time={host.firstSeen} /> },
          { label: 'Last seen', value: <RelativeTime time={host.lastSeen} /> },
          ...(host.removedAt ? [{ label: 'Not listed since', value: <RelativeTime time={host.removedAt} /> }] : []),
          { label: 'Details read', value: <RelativeTime time={host.detailsUpdated} /> },
        ]}
      />
      {editing && <SinceDialog host={host} onClose={() => setEditing(false)} />}
    </Panel>
  );
}

/**
 * The command that logs in where meshi does, for a person with a key of their
 * own on the server. It needs no right and no setting: it says what the page
 * shows anyway. A user name that a shell would read as something else gets none.
 */
function SSHCommand({ ssh }: { ssh: HostSSH }) {
  const command = sshCommand(ssh);
  return (
    <span data-testid="ssh-command">
      {command ? (
        <CopyValue value={command} what="ssh command" />
      ) : (
        <span className="break-all" title="A shell would read characters of this user name as something else, so there is no command to copy">
          <bdi>{ssh.user}</bdi> on {ssh.address}, port {ssh.port}
        </span>
      )}
    </span>
  );
}

/**
 * What meshi's logins to the server found last, and the login of the
 * host's own where it has one. Whoever may change the host (canUpdate:
 * hosts.update) sets it here, whether or not anybody logged in yet;
 * canOperate is hosts.operate, which logging in at once needs.
 */
export function InspectionPanel({ host, canOperate, canUpdate }: { host: HostDetail; canOperate: boolean; canUpdate: boolean }) {
  // The one that was opened stays, also where the host goes Missing meanwhile.
  const [dialog, setDialog] = useState<'login' | 'remove' | null>(null);
  const ins = host.inspection;
  const op = host.lastOperation;
  const inspecting = op?.action === 'inspect' && isOperationActive(op.state);
  const canLogin = canUpdate && host.phase !== 'Archived';
  const missing = host.phase === 'Missing';
  // A login of a host that its account lost can only be removed.
  const canOnlyRemove = missing && host.login !== null;
  const problem = canOnlyRemove ? removeLoginProblem(host) : loginProblem(host);
  const noLogin = noLoginText(host, canUpdate);
  // Talos, which meshi installed: what a login saw before is of the system that was there before
  const noSSH = host.ssh?.terminalProblem === 'no-ssh';
  const items = [
    ...(host.login ? [{ label: 'Login', value: <bdi data-testid="host-login">{loginText(host.login)}</bdi> }] : []),
    ...(ins && !inspecting
      ? [
          { label: 'Last inspected', value: <RelativeTime time={ins.lastInspected} /> },
          ...(noSSH ? [] : [{ label: 'Host key', value: <CopyValue value={ins.hostKey} what="host key fingerprint" /> }]),
          ...(ins.lastError
            ? [{ label: 'Last error', value: <span className="text-rose-600 dark:text-rose-400">{ins.lastError}</span> }]
            : []),
        ]
      : []),
    ...(host.ssh?.address && !noSSH ? [{ label: 'ssh command', value: <SSHCommand ssh={host.ssh} /> }] : []),
  ];
  return (
    <Panel
      title="SSH inspection"
      data-testid="inspection-panel"
      actions={
        canLogin && (
          <Button
            size="sm"
            icon={canOnlyRemove ? <Trash2 className="size-3.5" /> : <KeyRound className="size-3.5" />}
            disabled={problem !== null}
            title={problem ?? (canOnlyRemove ? undefined : LOGIN_HELP)}
            onClick={() => setDialog(canOnlyRemove ? 'remove' : 'login')}
          >
            {canOnlyRemove ? 'Remove login…' : host.login ? 'Change login…' : 'Set login…'}
          </Button>
        )
      }
    >
      <div className="space-y-3">
        {inspecting ? (
          <div className="flex items-center gap-4" role="status">
            <Mascot mood="inspecting" />
            <p className="text-sm text-muted">
              Benihime is logged in over SSH, reads the hardware and looks at the disks. This takes up to two minutes.
            </p>
          </div>
        ) : noSSH ? (
          <p className="text-sm text-muted">Talos has no SSH. Acquire through rescue… restarts the server and looks at it there.</p>
        ) : (
          !ins && (
            <p className="text-sm text-muted">
              {host.inspectionConfigured
                ? 'Not inspected yet. Inspect logs in over SSH, reads the hardware and looks at what is on the disks.'
                : noLogin.charAt(0).toUpperCase() + noLogin.slice(1)}
            </p>
          )
        )}
        {items.length > 0 && <DefinitionList items={items} />}
        {canLogin && missing && (
          <p className="text-xs text-muted">
            {LOGIN_MISSING}.{canOnlyRemove && ' So its login can only be removed.'}
          </p>
        )}
      </div>
      {dialog === 'login' && <LoginDialog host={host} canOperate={canOperate} onClose={() => setDialog(null)} />}
      {dialog === 'remove' && <RemoveLoginDialog host={host} onClose={() => setDialog(null)} />}
    </Panel>
  );
}

/**
 * The host's last operation, live while it runs. Screen readers hear its
 * state and message when they change, not the relative times that tick.
 */
/**
 * The host's last operation: its state, who asked and when, where an
 * operation of several steps is and its progress, and Cancel… for one
 * that may be cancelled (canCancel: hosts.operate and the action's own
 * permission in the host's namespace). An install shows where it is
 * and how it ended with the host's detail (detail), and offers the next
 * step to a principal with hosts.operate and hosts.install (canInstall).
 * Where an earlier install wrote to the disks, or the server was in the
 * rescue system before, or may have been, cancelling one before its line
 * brings no old system back either, and it says so.
 */
export function OperationStrip({
  host,
  op,
  canCancel,
  detail,
  canInstall = false,
}: {
  host: HostRef;
  op: Operation;
  canCancel: boolean;
  detail?: HostDetail;
  canInstall?: boolean;
}) {
  const active = isOperationActive(op.state);
  const install = op.action === 'install' && detail ? detail : null;
  const disks = useHostDisks(host.namespace, host.name, install ? disksVersion(install) : null);
  const before = install ? writtenBefore(install, op.id, disks.data?.written) : false;
  const keeps = install ? installKeeps(install, op, disks.data?.decision) : false;
  const waited = install ? installStaysThere(install, op, keeps) : false;
  const took = formatDuration(op.startedAt, op.finishedAt);
  const step = stepText(op);
  const announced = `Last operation ${ACTION_LABEL[op.action] ?? op.action}: ${op.state}${step ? `, ${step}` : ''}${op.message ? `. ${op.message}` : ''}`;
  // The operation the user chose to cancel, as it was then: the strip
  // follows the host, the dialog stays with that operation.
  const [cancelling, setCancelling] = useState<Operation | null>(null);
  let cancelExtra = '';
  if (cancelling && cancelling.state !== 'Pending') {
    if (install && cancelling.action === 'install') {
      cancelExtra = installCancelSentence(op, before, keeps, waited, install.rescue?.state === 'Ready');
      if (isClaimed(install)) cancelExtra = clusterCancelSentence(cancelExtra);
    } else if (detail && cancelling.id === op.id) cancelExtra = shutdownCancelSentence(op, detail);
  }
  return (
    <div
      data-testid="last-operation"
      data-state={op.state}
      className={cn(
        'flex flex-wrap items-center gap-x-3 gap-y-1 rounded-lg border px-3 py-2 text-xs',
        op.state === 'Failed'
          ? 'border-rose-200 bg-rose-50/60 dark:border-rose-900 dark:bg-rose-500/5'
          : active
            ? 'border-accent/30 bg-accent-soft/50'
            : 'border-border bg-surface',
      )}
    >
      <span className="sr-only" aria-live="polite">
        {announced}
      </span>
      <span className="font-medium text-muted">Last operation</span>
      <OperationBadge op={op} />
      <span className="text-muted">
        requested by {op.requestedBy || 'unknown'}
        {op.reason === 'restarted' && ', as the server restarted while it waited,'}
        {isNewServerMove(op) && ', as the server is a new one,'} <RelativeTime time={op.requestedAt} />
      </span>
      {took && <span className="text-muted">took {took}</span>}
      {step && (
        <span data-testid="operation-step" className="font-medium text-fg" title={op.step}>
          {step}
        </span>
      )}
      {canCancel && isCancellable(op) && (
        <Button size="sm" variant="ghost" className="ml-auto" icon={<CircleStop className="size-3.5" />} onClick={() => setCancelling(op)}>
          {install && op.state !== 'Pending' ? installCancelLabel(op, before, waited) : 'Cancel…'}
        </Button>
      )}
      {install && stepsActive(op) && <InstallProgress host={install} op={op} before={before} keeps={keeps} />}
      {op.progress && (
        <span data-testid="operation-progress" className="basis-full break-words text-muted">
          {op.progress}
        </span>
      )}
      {op.message && (
        <span className={cn('min-w-0 basis-full break-words', op.state === 'Failed' ? 'text-rose-700 dark:text-rose-300' : 'text-muted')}>
          {op.message}
        </span>
      )}
      {install && <InstallEnd host={install} op={op} canInstall={canInstall} />}
      {detail && op.action === 'inspect' && <RefusedInspect host={detail} op={op} />}
      {detail && op.action === 'acquire-rescue' && <ShutdownEnd host={detail} op={op} />}
      {cancelling && (
        <CancelOperationDialog
          host={host}
          op={cancelling}
          live={op}
          extra={cancelExtra}
          onClose={() => setCancelling(null)}
        />
      )}
    </div>
  );
}

/**
 * Asks before cancelling an operation, and says what happens: a waiting
 * request is withdrawn; an operation of several steps stops after its
 * current step and runs its cleanup. op is the operation as the user
 * chose it, which the request names; live is the host's operation now,
 * and the dialog says when it changed meanwhile. extra is what the
 * action adds: for an install, whether the disks are written already. A
 * refusal shows in the dialog.
 */
function CancelOperationDialog({
  host,
  op,
  live,
  extra,
  onClose,
}: {
  host: HostRef;
  op: Operation;
  live: Operation;
  extra: string;
  onClose: () => void;
}) {
  const cancel = useCancelOperation();
  const toast = useToast();
  const [error, setError] = useState<string | null>(null);
  const label = ACTION_LABEL[op.action] ?? op.action;
  const waiting = op.state === 'Pending';
  const changed = changedSince(op, live, label);
  return (
    <ConfirmDialog
      open
      danger={!waiting}
      busy={cancel.isPending}
      error={error}
      onClose={onClose}
      title={waiting ? `Withdraw the ${label} request?` : `Cancel ${label}?`}
      confirmLabel={waiting ? 'Withdraw request' : 'Cancel operation'}
      cancelLabel={waiting ? 'Keep the request' : 'Keep it running'}
      onConfirm={() => {
        setError(null);
        cancel.mutate(
          { host, id: op.id },
          {
            onSuccess: (answer) => {
              // The API's answer, not the operation as the dialog opened:
              // a request that started meanwhile was cancelled, not withdrawn.
              const withdrawn = answer.operation.state === 'Pending';
              toast.success(
                withdrawn ? `${label} request withdrawn` : `${label} cancelled`,
                withdrawn ? 'meshi does not run it.' : 'It stops after its current step and cleans up.',
              );
              onClose();
            },
            onError: (err) => setError(`Could not cancel ${label}: ${errorMessage(err)}`),
          },
        );
      }}
    >
      {waiting ? (
        <p>The request is withdrawn before meshi runs it. Nothing happens at the provider.</p>
      ) : (
        <>
          <p>
            {label} stops after its current step{op.step ? ` (${stepLabel(op)})` : ''} and runs its cleanup: meshi undoes what the steps
            that started left behind. The operation then ends as failed, with what the cleanup did in its message.
          </p>
          <p>The step under way is not interrupted, and the cleanup cannot be cancelled.</p>
          {extra && (
            <p className="font-medium" data-testid={`cancel-${op.action}`}>
              {extra}
            </p>
          )}
        </>
      )}
      {isReturn(op) && <p data-testid="cancel-return">{CANCELLED_RETURN}</p>}
      {isNewServerMove(op) && <p data-testid="cancel-new-server">{CANCELLED_NEW_SERVER}</p>}
      {changed && (
        <p data-testid="cancel-changed" className="text-amber-700 dark:text-amber-300">
          {changed}
        </p>
      )}
    </ConfirmDialog>
  );
}

/** What changed about the operation the user chose to cancel since the dialog opened; '' for nothing. */
function changedSince(chosen: Operation, live: Operation, label: string): string {
  if (live.id !== chosen.id) {
    return `This ${label} is no longer the host's operation: cancelling names it alone, and meshi refuses if it has ended.`;
  }
  if (live.state === chosen.state && live.cleanup === chosen.cleanup) return '';
  if (isCancellable(live)) {
    return `${label} has started meanwhile: cancelling it now stops it after its current step and runs its cleanup.`;
  }
  return `${label} can no longer be cancelled: it ${live.cleanup ? 'is cleaning up' : live.state === 'Running' ? 'runs to its end' : 'has ended'}.`;
}

export function StatusBadges({ host }: { host: HostDetail }) {
  return (
    <>
      {host.maintenance && host.phase !== 'Maintenance' && <Badge tone="warning">maintenance</Badge>}
      {host.providerStatus && (
        <Badge tone="neutral" title="The status the provider reports">
          provider: {host.providerStatus}
        </Badge>
      )}
    </>
  );
}
