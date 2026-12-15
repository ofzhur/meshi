// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { Cpu, FileText, HardDrive, Network, Pencil } from 'lucide-react';
import { useState, type ReactNode } from 'react';
import { Link } from 'react-router';
import type { Hardware, HostDetail, Operation } from '../../api/types';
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
import { useMultiNamespace, withNamespace } from '../../lib/namespace';
import { ispPriceText } from '../../lib/price';
import { ACTION_LABEL, isOperationActive } from '../../lib/status';
import { cn } from '../../lib/util';
import { PriceDialog } from './PriceDialog';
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

/** The small pencil next to a value its editors may change. */
function EditButton({ label, onClick }: { label: string; onClick: () => void }) {
  return (
    <Button size="icon-sm" variant="ghost" aria-label={label} title={label} onClick={onClick}>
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

function HardwareBody({ hw, kind }: { hw: Hardware; kind: string }) {
  const showDiskName = hw.disks.some((d) => d.name);
  const showDiskModel = hw.disks.some((d) => d.model);
  const showDiskSerial = hw.disks.some((d) => d.serial);
  return (
    <div className="space-y-5">
      <div className="grid gap-5 md:grid-cols-2">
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

export function OverviewPanel({ host, canUpdate }: { host: HostDetail; canUpdate: boolean }) {
  // With one namespace in use, the host's goes without saying.
  const multi = useMultiNamespace();
  const [editing, setEditing] = useState(false);
  const accountParam = `account=${encodeURIComponent(host.account)}`;
  return (
    <Panel title="Server" data-testid="overview-panel">
      <DefinitionList
        items={[
          { label: 'IPv4', value: <CopyValue value={host.ipv4} what="IPv4 address" /> },
          { label: 'IPv6', value: <CopyValue value={host.ipv6} what="IPv6 address" /> },
          { label: 'Server ID', value: <CopyValue value={host.serverID} what="server ID" /> },
          { label: 'Server name', value: host.serverName || muted },
          {
            label: 'Account',
            value: (
              <Link to={multi ? `${withNamespace('/', host.namespace)}&${accountParam}` : `/?${accountParam}`} className="text-accent-text hover:underline">
                {host.account}
              </Link>
            ),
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
                    <span className="font-mono text-xs">
                      {host.consumer.kind} {host.consumer.namespace}/{host.consumer.name}
                    </span>
                  ),
                },
              ]
            : []),
        ]}
      />
      {editing && <PriceDialog host={host} onClose={() => setEditing(false)} />}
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
        <div className="grid gap-5 md:grid-cols-2">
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
          { label: 'Details read', value: <RelativeTime time={host.detailsUpdated} /> },
        ]}
      />
      {editing && <SinceDialog host={host} onClose={() => setEditing(false)} />}
    </Panel>
  );
}

export function InspectionPanel({ host }: { host: HostDetail }) {
  const ins = host.inspection;
  const op = host.lastOperation;
  const inspecting = op?.action === 'inspect' && isOperationActive(op.state);
  return (
    <Panel title="SSH inspection">
      {inspecting ? (
        <div className="flex items-center gap-4" role="status">
          <Mascot mood="inspecting" />
          <p className="text-sm text-muted">
            Benihime is logged in over SSH and reads the hardware. This takes up to a minute.
          </p>
        </div>
      ) : !ins ? (
        <p className="text-sm text-muted">
          {host.inspectionConfigured
            ? 'Not inspected yet. Inspect logs in over SSH and reads the hardware.'
            : "The account has no inspection settings (an SSH key); add them in the account's settings."}
        </p>
      ) : (
        <DefinitionList
          items={[
            { label: 'Last inspected', value: <RelativeTime time={ins.lastInspected} /> },
            { label: 'Host key', value: <CopyValue value={ins.hostKey} what="host key fingerprint" /> },
            ...(ins.lastError
              ? [{ label: 'Last error', value: <span className="text-rose-600 dark:text-rose-400">{ins.lastError}</span> }]
              : []),
          ]}
        />
      )}
    </Panel>
  );
}

/**
 * The host's last operation, live while it runs. Screen readers hear its
 * state and message when they change, not the relative times that tick.
 */
export function OperationStrip({ op }: { op: Operation }) {
  const active = isOperationActive(op.state);
  const took = formatDuration(op.startedAt, op.finishedAt);
  const announced = `Last operation ${ACTION_LABEL[op.action] ?? op.action}: ${op.state}${op.message ? `. ${op.message}` : ''}`;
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
        requested by {op.requestedBy || 'unknown'} <RelativeTime time={op.requestedAt} />
      </span>
      {took && <span className="text-muted">took {took}</span>}
      {op.message && (
        <span className={cn('basis-full break-words', op.state === 'Failed' ? 'text-rose-700 dark:text-rose-300' : 'text-muted')}>
          {op.message}
        </span>
      )}
    </div>
  );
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
