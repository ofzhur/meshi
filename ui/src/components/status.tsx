// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { Cloud, Plug, PlugZap, Power, Server, ServerCog } from 'lucide-react';
import type { HardwareSource, HostPhase, Operation, PowerState } from '../api/types';
import { ACTION_LABEL, OPERATION_TONE, PHASE_HELP, PHASE_TONE, POWER_TONE, isOperationActive, providerMeta } from '../lib/status';
import { cn } from '../lib/util';
import { Badge } from './ui/Badge';
import { Spinner } from './ui/Spinner';
import { TONE_DOT } from './ui/tones';

export function PhaseBadge({ phase }: { phase: HostPhase }) {
  return (
    <Badge tone={PHASE_TONE[phase] ?? 'neutral'} dot title={PHASE_HELP[phase]} data-testid="phase-badge">
      {phase}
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

/** The provider's icon and name. */
export function ProviderLabel({ type, short = false }: { type: string; short?: boolean }) {
  const meta = providerMeta(type);
  const Icon = meta.kind === 'cloud' ? Cloud : meta.kind === 'bare-metal' ? Server : ServerCog;
  return (
    <span className="inline-flex items-center gap-1.5 whitespace-nowrap" title={meta.label}>
      <Icon className={cn('size-3.5 shrink-0', meta.kind === 'cloud' ? 'text-sky-500' : 'text-muted')} aria-hidden />
      <span>{short ? meta.short : meta.label}</span>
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

export function ConditionStatus({ status }: { status: string }) {
  const tone = status === 'True' ? 'success' : status === 'False' ? 'danger' : 'neutral';
  return (
    <Badge tone={tone} dot>
      {status}
    </Badge>
  );
}
