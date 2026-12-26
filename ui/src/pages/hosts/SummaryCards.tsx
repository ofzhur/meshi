// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { Archive, Cpu, HardDrive, LifeBuoy, MemoryStick, ShieldQuestionMark, Wallet } from 'lucide-react';
import type { ReactNode } from 'react';
import { Link } from 'react-router';
import { useSummary } from '../../api/queries';
import { HOST_PHASES, NOT_ACQUIRED, RESCUE_STATES, type HostPhase, type LivePhase, type Summary } from '../../api/types';
import { Card, Skeleton } from '../../components/ui/misc';
import { TONE_DOT, TONE_TEXT, type Tone } from '../../components/ui/tones';
import { ACQUISITION_LABEL, notAcquiredQuery } from '../../lib/acquisition';
import { decideQuery } from '../../lib/disks';
import { formatDiskSize, formatMemory, formatMoney, formatNumber, plural } from '../../lib/format';
import { withNamespace } from '../../lib/namespace';
import { countText, rescueQuery } from '../../lib/rescueSetting';
import { PHASE_HELP, PHASE_TONE } from '../../lib/status';
import { cn } from '../../lib/util';

export function SummaryCards({
  namespace,
  phases,
  onTogglePhase,
}: {
  namespace: string;
  phases: string[];
  onTogglePhase: (phase: HostPhase) => void;
}) {
  const { data, isPending, error } = useSummary(namespace);
  if (error) return null; // the table shows the API's trouble
  return (
    <div className="grid grid-cols-2 gap-3 xl:grid-cols-[1.6fr_1.2fr_0.9fr_0.9fr]" aria-label="Summary" role="region">
      <SummaryCard title="Hosts" className="col-span-2 xl:col-span-1">
        {isPending || !data ? (
          <CardSkeleton />
        ) : (
          <HostsByPhase summary={data} namespace={namespace} phases={phases} onTogglePhase={onTogglePhase} />
        )}
      </SummaryCard>
      <SummaryCard title="Capacity" hint="Hosts that are neither archived nor missing" className="col-span-2 sm:col-span-1">
        {isPending || !data ? (
          <CardSkeleton />
        ) : (
          <div className="grid grid-cols-3 gap-3">
            <Stat icon={<Cpu className="size-3.5" />} label="Cores" value={formatNumber(data.capacity.cores)} sub={`${formatNumber(data.capacity.threads)} threads`} />
            <Stat icon={<MemoryStick className="size-3.5" />} label="Memory" value={formatMemory(data.capacity.memoryBytes)} />
            <Stat icon={<HardDrive className="size-3.5" />} label="Disk" value={formatDiskSize(data.capacity.diskBytes)} />
          </div>
        )}
      </SummaryCard>
      <SummaryCard
        title="Monthly cost"
        hint="Hosts that are neither archived nor missing. Your prices win over the ISP's; hourly prices count 730 hours."
      >
        {isPending || !data ? (
          <CardSkeleton />
        ) : (
          <>
            {data.monthlyCost.length === 0 ? (
              <p className="text-sm text-muted">No prices known</p>
            ) : (
              <ul className="space-y-0.5" data-testid="monthly-cost">
                {data.monthlyCost.map((c) => (
                  <li key={c.currency} className="flex items-center gap-2">
                    <Wallet className="size-3.5 text-subtle" aria-hidden />
                    <span className="text-lg font-semibold tabular">{formatMoney(c.amount, c.currency)}</span>
                  </li>
                ))}
              </ul>
            )}
            {data.hosts.unpriced > 0 && (
              <p className="mt-0.5 text-xs text-muted" data-testid="unpriced" title="Set a price on a host's page">
                {plural(data.hosts.unpriced, 'host')} without a price
              </p>
            )}
            {data.hosts.archivedListed > 0 && (
              <p
                className="mt-0.5 text-xs text-amber-700 dark:text-amber-400"
                data-testid="archived-listed"
                title="Archived hosts count nowhere, but the ISP still lists these servers and may still bill them"
              >
                Not counted: {plural(data.hosts.archivedListed, 'archived host')} the ISP still lists
              </p>
            )}
          </>
        )}
      </SummaryCard>
      <SummaryCard title="Accounts">
        {isPending || !data ? (
          <CardSkeleton />
        ) : (
          <Link to={withNamespace('/accounts', namespace)} className="group block rounded-md" aria-label={`Accounts: ${data.accounts.ready} of ${data.accounts.total} ready, ${data.accounts.failing} failing`}>
            <p className="text-lg font-semibold tabular">
              {data.accounts.ready}
              <span className="text-sm font-normal text-muted"> / {data.accounts.total} ready</span>
            </p>
            <p className={cn('text-xs', data.accounts.failing > 0 ? 'font-medium text-rose-600 dark:text-rose-400' : 'text-muted')}>
              {data.accounts.failing > 0 ? `${data.accounts.failing} failing` : 'none failing'}
            </p>
          </Link>
        )}
      </SummaryCard>
    </div>
  );
}

function SummaryCard({ title, hint, children, className }: { title: string; hint?: string; children: ReactNode; className?: string }) {
  return (
    <Card className={cn('px-4 py-3', className)}>
      <h2 className="mb-2 text-[11px] font-semibold tracking-wide text-muted uppercase" title={hint}>
        {title}
      </h2>
      {children}
    </Card>
  );
}

function CardSkeleton() {
  return (
    <div className="space-y-2">
      <Skeleton className="h-6 w-24" />
      <Skeleton className="h-3 w-40" />
    </div>
  );
}

function Stat({ icon, label, value, sub }: { icon: ReactNode; label: string; value: string; sub?: string }) {
  return (
    <div className="min-w-0">
      <p className="flex items-center gap-1 text-xs text-muted">
        <span aria-hidden className="text-subtle">
          {icon}
        </span>
        {label}
      </p>
      <p className="truncate text-lg font-semibold tabular">{value}</p>
      {sub && <p className="text-xs text-muted tabular">{sub}</p>}
    </div>
  );
}

/**
 * The hosts of a phase by their colour: of the Available ones only those are
 * green whose servers wait in the rescue system, as in the list
 * (availableTone). An older meshi does not count them.
 */
function segments({ hosts }: Summary, phase: LivePhase): { n: number; tone: Tone }[] {
  const n = hosts.byPhase[phase] ?? 0;
  const ready = phase === 'Available' ? Math.min(hosts.availableReady ?? 0, n) : n;
  return [
    { n: ready, tone: PHASE_TONE[phase] },
    { n: n - ready, tone: 'neutral' as const },
  ].filter((s) => s.n > 0);
}

/** The colour of a phase's count: that of its hosts where they have one, neutral for a mixture. */
function countTone(summary: Summary, phase: LivePhase): Tone {
  const [first, ...more] = segments(summary, phase);
  if (more.length > 0) return 'neutral';
  return first?.tone ?? (phase === 'Available' ? 'neutral' : PHASE_TONE[phase]);
}

/** How many of the Available hosts are ready, for the title of their count. */
function readyOf({ hosts }: Summary, phase: LivePhase): string {
  const { availableReady: ready } = hosts;
  return phase === 'Available' && ready !== undefined && hosts.byPhase.Available > 0 ? ` ${ready} of ${hosts.byPhase.Available} wait there.` : '';
}

function HostsByPhase({
  summary,
  namespace,
  phases,
  onTogglePhase,
}: {
  summary: Summary;
  namespace: string;
  phases: string[];
  onTogglePhase: (phase: HostPhase) => void;
}) {
  const total = summary.hosts.total;
  const { byAcquisition, byRescue } = summary.hosts;
  const notAcquired = NOT_ACQUIRED.reduce((n, s) => n + byAcquisition[s], 0);
  return (
    <div>
      <div className="flex items-baseline gap-2">
        <span className="text-2xl font-semibold tabular" data-testid="hosts-total">
          {formatNumber(total)}
        </span>
        <span className="text-xs text-muted">
          {summary.hosts.byPower.on} on · {summary.hosts.byPower.off} off
          {summary.hosts.byPower.unknown > 0 && ` · ${summary.hosts.byPower.unknown} unknown`}
        </span>
      </div>
      {total > 0 && (
        <div className="mt-2 flex h-1.5 overflow-hidden rounded-full bg-surface-2" aria-hidden>
          {HOST_PHASES.flatMap((p) =>
            segments(summary, p).map(({ n, tone }) => <span key={`${p} ${tone}`} className={TONE_DOT[tone]} style={{ width: `${(n / total) * 100}%` }} />),
          )}
        </div>
      )}
      <div className="mt-2 flex flex-wrap gap-1" role="group" aria-label="Filter by phase">
        {HOST_PHASES.map((p) => {
          const n = summary.hosts.byPhase[p] ?? 0;
          const active = phases.includes(p);
          const tone = countTone(summary, p);
          return (
            <button
              key={p}
              type="button"
              aria-pressed={active}
              title={`${PHASE_HELP[p]}.${readyOf(summary, p)} Click to ${active ? 'stop filtering' : 'filter'} by ${p}.`}
              onClick={() => onTogglePhase(p)}
              className={cn(
                'inline-flex cursor-pointer items-center gap-1.5 rounded-md px-1.5 py-0.5 text-xs transition-colors',
                active ? 'bg-accent-soft ring-1 ring-accent/40' : 'hover:bg-surface-2',
                n === 0 && !active && 'opacity-55',
              )}
            >
              <span aria-hidden className={cn('size-2 rounded-full', TONE_DOT[tone])} />
              <span className="text-muted">{p}</span>
              <span className={cn('font-semibold tabular', n > 0 ? TONE_TEXT[tone] : 'text-subtle')}>{n}</span>
            </button>
          );
        })}
        {notAcquired > 0 && (
          <Link
            to={notAcquiredQuery({ namespace })}
            className="inline-flex items-center gap-1 rounded-md px-1.5 py-0.5 text-xs text-muted hover:bg-surface-2 hover:text-fg"
            title={`Not Available before their acquisition: ${NOT_ACQUIRED.filter((s) => byAcquisition[s] > 0)
              .map((s) => `${byAcquisition[s]} ${ACQUISITION_LABEL[s]}`)
              .join(', ')}`}
            data-testid="not-acquired-link"
          >
            <ShieldQuestionMark className="size-3" aria-hidden />
            <span className="tabular">{formatNumber(notAcquired)}</span> not acquired
          </Link>
        )}
        {byRescue && RESCUE_STATES.some((s) => byRescue[s] > 0) && (
          <span className="inline-flex flex-wrap items-center gap-x-2 px-1.5 py-0.5 text-xs text-muted" data-testid="rescue-counts">
            <span className="inline-flex items-center gap-1">
              <LifeBuoy className="size-3" aria-hidden />
              Rescue system:
            </span>
            {RESCUE_STATES.filter((s) => byRescue[s] > 0).map((s) => (
              <Link
                key={s}
                to={rescueQuery(s, { namespace })}
                className="whitespace-nowrap tabular hover:text-fg hover:underline"
                title="Hosts by where their servers are, seen from the ISP's rescue system: show these"
              >
                {countText(s, byRescue[s])}
              </Link>
            ))}
          </span>
        )}
        {summary.hosts.waitDecision > 0 && (
          <Link
            to={decideQuery(namespace)}
            className="inline-flex items-center gap-1 rounded-md px-1.5 py-0.5 text-xs text-amber-700 hover:bg-surface-2 hover:text-fg dark:text-amber-400"
            title="Somebody is to decide what happens to their disks: show them"
            data-testid="decide-link"
          >
            <HardDrive className="size-3" aria-hidden />
            <span>
              <span className="tabular">{formatNumber(summary.hosts.waitDecision)}</span>{' '}
              {summary.hosts.waitDecision === 1 ? 'server waits for a decision about its disks' : 'servers wait for a decision about their disks'}
            </span>
          </Link>
        )}
        {summary.hosts.archived > 0 && (
          <Link
            to={withNamespace('/archive', namespace)}
            className="inline-flex items-center gap-1 rounded-md px-1.5 py-0.5 text-xs text-muted hover:bg-surface-2 hover:text-fg"
            title="Archived hosts count nowhere; see them in the archive"
            data-testid="archived-link"
          >
            <Archive className="size-3" aria-hidden />
            <span className="tabular">{formatNumber(summary.hosts.archived)}</span> archived
          </Link>
        )}
      </div>
    </div>
  );
}
