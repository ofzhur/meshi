// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { Plug, PlugZap, Power, Server } from 'lucide-react';
import type { DisksFree, HardwareSource, Host, HostPhase, Operation, PowerState } from '../api/types';
import { ACQUISITION_LABEL, ACQUISITION_TONE, isNotAcquired } from '../lib/acquisition';
import { holdLine } from '../lib/hold';
import { priceHelp, sinceHelp } from '../lib/price';
import { providerInfo } from '../lib/providers';
import { ACTION_LABEL, OPERATION_TONE, PHASE_HELP, PHASE_TONE, POWER_TONE, isOperationActive } from '../lib/status';
import { cn } from '../lib/util';
import { Badge } from './ui/Badge';
import { Spinner } from './ui/Spinner';
import { TONE_DOT } from './ui/tones';

/**
 * A host's phase. Next to Pending it says where the host's acquisition
 * is when that is what keeps it from being Available, with why in its
 * title; a host that its disks keep Pending (the gate, or data that a
 * person decided to keep) has the sentence of DisksFree as its title. A
 * held host's title says who holds it and why; one that is Missing as
 * well is held still, and the badge says so.
 */
export function PhaseBadge({
  phase,
  acquisition,
  hold,
  disks,
}: {
  phase: HostPhase;
  acquisition?: Host['acquisition'];
  hold?: Host['hold'];
  disks?: Host['disks'];
}) {
  const state = phase === 'Pending' && acquisition && isNotAcquired(acquisition.state) ? acquisition.state : null;
  const kept = disks?.way === 'keep' || disks?.free?.reason === 'KeepsData';
  const gated = phase === 'Pending' && !state && (disks?.gate || kept) && disks.free && disks.free.status !== 'True' ? disks.free.message : '';
  const held = hold ? holdLine(hold) + (hold.note && `\n${hold.note}`) : '';
  const title = (phase !== 'Held' && held ? `${PHASE_HELP[phase]}\nHeld: ${held}` : held) || (gated && `Pending: ${gated}`);
  return (
    <Badge
      tone={state ? ACQUISITION_TONE[state] : (PHASE_TONE[phase] ?? 'neutral')}
      dot
      title={(state && acquisition?.message) || title || PHASE_HELP[phase]}
      data-testid="phase-badge"
    >
      {phase}
      {state && (
        <>
          {' '}
          <span className="font-normal">{ACQUISITION_LABEL[state]}</span>
        </>
      )}
      {held && phase !== 'Held' && (
        <>
          {' '}
          <span className="font-normal">held</span>
        </>
      )}
    </Badge>
  );
}

/** The mark of a host that waits for a decision about its disks, with the sentence of DisksFree as its title. */
export function DecideMark({ free }: { free: DisksFree | null }) {
  return (
    <Badge tone="warning" title={free?.message ? `Disks: ${free.message}` : 'Somebody is to decide what happens to its disks'} data-testid="disks-decide">
      Disks: decide
    </Badge>
  );
}

export function PhaseDot({ phase, className }: { phase: HostPhase; className?: string }) {
  return (
    <span
      role="img"
      aria-label={`Phase ${phase}`}
      title={`${phase}: ${PHASE_HELP[phase]}`}
      className={cn('inline-block size-2 shrink-0 rounded-full', TONE_DOT[PHASE_TONE[phase] ?? 'neutral'], className)}
    />
  );
}

const POWER_ICON: Record<PowerState, typeof Power> = { on: PlugZap, off: Plug, unknown: Power };

export function PowerBadge({ power }: { power: PowerState }) {
  const Icon = POWER_ICON[power] ?? Power;
  return (
    <Badge tone={POWER_TONE[power] ?? 'neutral'} icon={<Icon className="size-3" aria-hidden />} data-testid="power-badge">
      {power === 'unknown' ? 'power unknown' : `power ${power}`}
    </Badge>
  );
}

const MARK_SIZE = {
  sm: 'size-4 rounded-[4px] text-[10px]',
  md: 'size-5 rounded-[5px] text-[11px]',
  lg: 'size-9 rounded-lg text-base',
} as const;

const MARK_ICON_SIZE: Record<keyof typeof MARK_SIZE, string> = { sm: 'size-2.5', md: 'size-3', lg: 'size-4.5' };

/**
 * The ISP's mark: its monogram in a neutral badge, drawn with meshi's own
 * colors in both themes, never the ISP's. A server icon stands in for a
 * provider the UI does not know. Decoration only: the text next to it
 * names the provider.
 */
export function ProviderMark({ type, size = 'sm', className }: { type: string; size?: keyof typeof MARK_SIZE; className?: string }) {
  const { isp } = providerInfo(type);
  return (
    <span
      aria-hidden
      data-testid="provider-mark"
      className={cn(
        'inline-flex shrink-0 items-center justify-center overflow-hidden bg-surface-3 leading-none font-semibold text-fg ring-1 ring-border-strong select-none ring-inset',
        MARK_SIZE[size],
        className,
      )}
    >
      {isp?.logo ? (
        <img src={isp.logo} alt="" className="size-full object-contain" />
      ) : isp ? (
        isp.monogram
      ) : (
        <Server className={cn(MARK_ICON_SIZE[size], 'text-muted')} />
      )}
    </span>
  );
}

/**
 * The provider: the ISP's mark and the ISP and product, "Hetzner Robot".
 * A host's kind picks the product of account types that list several.
 */
export function ProviderLabel({ type, kind, className }: { type: string; kind?: string; className?: string }) {
  const { label } = providerInfo(type, kind);
  return (
    <span
      className={cn('inline-flex items-center gap-1.5 whitespace-nowrap', className)}
      title={type ? `Account type ${type}` : undefined}
      data-testid="provider-label"
    >
      <ProviderMark type={type} />
      <span>{label}</span>
    </span>
  );
}

export function OperationBadge({ op }: { op: Operation }) {
  const active = isOperationActive(op.state);
  return (
    <Badge
      tone={OPERATION_TONE[op.state] ?? 'neutral'}
      icon={active ? <Spinner className="size-3" /> : undefined}
      data-testid="operation-state"
    >
      {ACTION_LABEL[op.action] ?? op.action}: {op.state}
    </Badge>
  );
}

const SOURCE: Record<HardwareSource, { label: string; help: string; tone: 'neutral' | 'info' | 'success' }> = {
  catalog: { label: 'catalog', help: "From the provider's product catalog", tone: 'neutral' },
  api: { label: 'provider API', help: "From the provider's API (the server type)", tone: 'info' },
  ssh: { label: 'SSH inspection', help: 'Read on the server itself over SSH', tone: 'success' },
};

export function HardwareSourceBadge({ source }: { source: HardwareSource }) {
  const s = SOURCE[source] ?? { label: source, help: '', tone: 'neutral' as const };
  return (
    <Badge tone={s.tone} title={s.help} data-testid="hardware-source">
      source: {s.label}
    </Badge>
  );
}

/**
 * Where a host's price comes from: "yours" for one set by hand, which
 * wins over the ISP's, "from the ISP" otherwise. Its title says what
 * the ISP states.
 */
export function PriceSourceBadge({ host }: { host: Pick<Host, 'price' | 'providerPrice' | 'provider' | 'kind'> }) {
  if (!host.price) return null;
  const yours = host.price.source === 'manual';
  return (
    <Badge tone={yours ? 'accent' : 'neutral'} data-testid="price-source" title={priceHelp(host)}>
      {yours ? 'yours' : 'from the ISP'}
    </Badge>
  );
}

/**
 * Where a host's since comes from: "yours" for a date set by hand, which
 * wins over first seen, "first seen" for the day a listing first had
 * the server (UTC).
 */
export function SinceSourceBadge({ host }: { host: Pick<Host, 'since' | 'sinceSource' | 'firstSeen'> }) {
  if (!host.since) return null;
  const yours = host.sinceSource === 'manual';
  return (
    <Badge tone={yours ? 'accent' : 'neutral'} data-testid="since-source" title={sinceHelp(host)}>
      {yours ? 'yours' : 'first seen'}
    </Badge>
  );
}

export function ConditionStatus({ status }: { status: string }) {
  const tone = status === 'True' ? 'success' : status === 'False' ? 'danger' : 'neutral';
  return (
    <Badge tone={tone} dot>
      {status}
    </Badge>
  );
}
