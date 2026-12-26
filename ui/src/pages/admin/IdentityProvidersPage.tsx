// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { ChevronRight, KeyRound } from 'lucide-react';
import { Link } from 'react-router';
import { useIdentityProviders, type ProviderStatus } from '../../api/admin';
import { CopyValue } from '../../components/CopyButton';
import { RelativeTime } from '../../components/RelativeTime';
import { Badge } from '../../components/ui/Badge';
import { Card, EmptyState, Skeleton } from '../../components/ui/misc';
import { formatDateTime } from '../../lib/format';
import { useNow } from '../../lib/hooks';
import { LoadError, SectionHeader } from './parts';
import { presetLabel, secretExpiry } from './text';

/** Ready, or not with why. */
export function ProviderReadiness({ provider }: { provider: ProviderStatus }) {
  return provider.ready ? (
    <Badge tone="success" dot data-testid="provider-state">
      Ready
    </Badge>
  ) : (
    <Badge tone="danger" dot data-testid="provider-state" title={provider.reason}>
      Not ready
    </Badge>
  );
}

/** The client secret's expiry date, with a warning from 30 days before and an error after. */
export function SecretExpiry({ provider }: { provider: ProviderStatus }) {
  const now = useNow();
  const e = secretExpiry(provider, now);
  if (!provider.clientSecretExpires || !e) return <span className="text-subtle">not set</span>;
  return (
    <span className="inline-flex flex-wrap items-center gap-1.5">
      <time dateTime={provider.clientSecretExpires} title={formatDateTime(provider.clientSecretExpires)}>
        {provider.clientSecretExpires.slice(0, 10)}
      </time>
      {e.text &&
        (e.tone === 'neutral' ? (
          <span className="text-xs text-muted">{e.text}</span>
        ) : (
          <Badge tone={e.tone} data-testid="secret-expiry">
            {e.text}
          </Badge>
        ))}
    </span>
  );
}

/** What meshi knows of a provider; compact leaves out the ID and preset, which a card's heading shows. */
export function ProviderFacts({ provider: p, compact = false }: { provider: ProviderStatus; compact?: boolean }) {
  const rows = [
    { label: 'ID', value: <span className="font-mono">{p.id}</span> },
    { label: 'Preset', value: presetLabel(p.type) },
    {
      label: 'State',
      value: (
        <span className="flex flex-col gap-1">
          <span>
            <ProviderReadiness provider={p} />
          </span>
          {!p.ready && p.reason && <span className="text-xs text-rose-700 dark:text-rose-300">{p.reason}</span>}
        </span>
      ),
    },
    { label: 'Callback URL', value: <CopyValue value={p.callbackURL} what={`the callback URL of ${p.displayName}`} /> },
    {
      label: 'Restrictions',
      value: p.restrictions.length ? (
        <ul className="flex flex-wrap gap-1" aria-label="Restrictions">
          {p.restrictions.map((r) => (
            <li key={r} className="rounded bg-surface-2 px-1.5 py-0.5 font-mono text-[11px] wrap-anywhere text-muted">
              {r}
            </li>
          ))}
        </ul>
      ) : (
        <span className="text-subtle">none</span>
      ),
    },
    {
      label: 'Client secret expires',
      value: <SecretExpiry provider={p} />,
    },
    { label: 'Last sign-in', value: <RelativeTime time={p.lastSignIn} /> },
  ].filter((r) => !compact || (r.label !== 'ID' && r.label !== 'Preset'));
  return (
    <dl className="grid grid-cols-[minmax(8rem,auto)_1fr] gap-x-4 gap-y-2 text-sm">
      {rows.map((r) => (
        <div key={r.label} className="contents">
          <dt className="text-muted">{r.label}</dt>
          <dd className="min-w-0 break-words">{r.value}</dd>
        </div>
      ))}
    </dl>
  );
}

export function IdentityProvidersPage() {
  const providers = useIdentityProviders();
  const items = providers.data?.items ?? [];
  return (
    <>
      <SectionHeader
        title="Identity providers"
        description="The providers people sign in with. They are defined in the Helm values or auth.yaml, never here: a stolen session cannot add one. Register each callback URL at its provider."
      />
      {providers.error && <LoadError what="identity providers" error={providers.error} />}
      {providers.isPending ? (
        <div className="grid gap-4 xl:grid-cols-2">
          {[0, 1].map((i) => (
            <Card key={i} className="space-y-3 p-4">
              <Skeleton className="h-5 w-40" />
              <Skeleton className="h-3 w-64" />
            </Card>
          ))}
        </div>
      ) : items.length === 0 && !providers.error ? (
        <Card>
          <EmptyState
            icon={<KeyRound className="size-5" aria-hidden />}
            title="No identity providers"
            description="People sign in with local users or API tokens. Add providers under identityProviders in auth.yaml (api.auth.identityProviders in the Helm values)."
          />
        </Card>
      ) : (
        <div className="grid grid-cols-1 gap-4 xl:grid-cols-2" data-testid="providers-list">
          {items.map((p) => (
            <ProviderCard key={p.id} provider={p} />
          ))}
        </div>
      )}
    </>
  );
}

function ProviderCard({ provider: p }: { provider: ProviderStatus }) {
  return (
    <Card className="flex flex-col" aria-label={`Identity provider ${p.displayName}`} data-testid="provider-card">
      <div className="flex items-start justify-between gap-3 px-4 pt-4">
        <div className="min-w-0">
          <h3 className="truncate text-base font-semibold">{p.displayName}</h3>
          <p className="text-xs text-muted">
            {presetLabel(p.type)} · <span className="font-mono">{p.id}</span>
          </p>
        </div>
      </div>
      <div className="mx-4 mt-3 mb-3">
        <ProviderFacts provider={p} compact />
      </div>
      <div className="mt-auto border-t border-border px-4 py-2.5">
        <Link
          to={`/admin/identity-providers/${encodeURIComponent(p.id)}`}
          className="inline-flex items-center gap-1 text-sm font-medium text-accent-text hover:underline"
          aria-label={`Details and test sign-in of ${p.displayName}`}
        >
          Details and test sign-in
          <ChevronRight className="size-3.5" aria-hidden />
        </Link>
      </div>
    </Card>
  );
}
