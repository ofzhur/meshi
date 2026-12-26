// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { Plug, PlugZap, Power, Server } from 'lucide-react';
import type { HardwareSource, Host, HostPhase, Operation, PowerState } from '../api/types';
import { holdLine } from '../lib/hold';
import { availableHelp, availableTone } from '../lib/phaseWords';
import { priceHelp, sinceHelp } from '../lib/price';
import { providerInfo } from '../lib/providers';
import { ACTION_LABEL, OPERATION_TONE, PHASE_HELP, PHASE_TONE, POWER_TONE, isOperationActive } from '../lib/status';
import { cn } from '../lib/util';
import { Badge } from './ui/Badge';
import { Spinner } from './ui/Spinner';
import { TONE_DOT, type Tone } from './ui/tones';

/**
 * A host's phase; tone and help are what this host makes of it (HostPhase).
 * A held host's title says who holds it and why; one that is Missing as well
 * is held still, and the badge says so.
 */
export function PhaseBadge({
  phase,
  hold,
  tone,
  help = PHASE_HELP[phase],
}: {
  phase: HostPhase;
  hold?: Host['hold'];
  tone?: Tone | undefined;
  help?: string | undefined;
}) {
  const held = hold ? holdLine(hold) + (hold.note && `\n${hold.note}`) : '';
  return (
    <Badge
      tone={tone ?? PHASE_TONE[phase] ?? 'neutral'}
      dot
      title={(phase !== 'Held' && held ? `${help}\nHeld: ${held}` : held) || help}
      data-testid="phase-badge"
    >
      {phase}
      {held && phase !== 'Held' && (
        <>
          {' '}
          <span className="font-normal">held</span>
        </>
      )}
    </Badge>
  );
}

/** The dot of a host's phase, in the tone that its badge has where the host is Available. */
export function PhaseDot({ host, className }: { host: Host; className?: string }) {
  const { phase } = host;
  return (
    <span
      role="img"
      aria-label={`Phase ${phase}`}
      title={`${phase}: ${phase === 'Available' ? availableHelp(host) : PHASE_HELP[phase]}`}
      className={cn('inline-block size-2 shrink-0 rounded-full', TONE_DOT[availableTone(host) ?? PHASE_TONE[phase] ?? 'neutral'], className)}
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
