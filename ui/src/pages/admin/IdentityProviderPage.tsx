// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { ChevronLeft, CircleCheck, CircleX, ExternalLink, RefreshCw, TriangleAlert, UserPlus } from 'lucide-react';
import { useState, type ReactNode } from 'react';
import { Link, useParams } from 'react-router';
import {
  testSignInPath,
  useIdentityProviders,
  useProviderTest,
  type ProviderStatus,
  type ProviderTestResult,
  type Subject,
} from '../../api/admin';
import { useAuthMethods } from '../../api/queries';
import { ALL_NAMESPACES } from '../../api/types';
import { useAuth } from '../../auth/auth-context';
import { providersURL } from '../../auth/signin';
import { CopyValue } from '../../components/CopyButton';
import { Mascot } from '../../components/Mascot';
import { RelativeTime } from '../../components/RelativeTime';
import { Badge } from '../../components/ui/Badge';
import { Button } from '../../components/ui/Button';
import { DefinitionList, EmptyState, Panel, Skeleton } from '../../components/ui/misc';
import { useMultiNamespace } from '../../lib/namespace';
import { cn } from '../../lib/util';
import { BindingDialog } from './BindingDialog';
import { ProviderFacts, ProviderReadiness } from './IdentityProvidersPage';
import { LoadError } from './parts';
import { inNamespaces, namespacesText, presetLabel } from './text';

/** Why a test sign-in did not pass, by its code (design section 11.2). */
const TEST_CODE: Record<string, string> = {
  restricted: 'The person is not in an organization, domain or group allowed for this provider.',
  mfa_required: 'The provider did not report multi-factor authentication, which this provider requires.',
  auth_too_old: 'The sign-in at the provider is older than maxAuthAge allows.',
  email_unverified: 'The provider did not verify the email.',
  too_many_groups: 'The provider sent too many groups (overage); emit fewer groups, or use app roles.',
  identity_conflict: 'Another user of this provider holds the same email with a different subject.',
  provider_error: 'The provider answered with an error.',
  invalid_token: "The provider's ID token did not pass the checks.",
  state_mismatch: 'The answer did not belong to this sign-in.',
};

export function IdentityProviderPage() {
  const { id = '' } = useParams();
  const { can } = useAuth();
  const manage = can('access.manage', ALL_NAMESPACES);
  const providers = useIdentityProviders();
  const provider = providers.data?.items.find((p) => p.id === id);

  const back = (
    <Link to="/admin/identity-providers" className="inline-flex items-center gap-1 text-sm text-muted hover:text-fg">
      <ChevronLeft className="size-4" aria-hidden />
      Identity providers
    </Link>
  );

  if (providers.isPending) {
    return (
      <div className="space-y-3">
        {back}
        <Skeleton className="h-6 w-48" />
        <Skeleton className="h-40 w-full" />
      </div>
    );
  }
  if (providers.error) {
    return (
      <div className="space-y-3">
        {back}
        <LoadError what="identity providers" error={providers.error} />
      </div>
    );
  }
  if (!provider) {
    return (
      <div className="space-y-3">
        {back}
        <EmptyState
          illustration={<Mascot mood="not-found" />}
          title="Identity provider not found"
          description={`auth.yaml has no identity provider ${id}.`}
        />
      </div>
    );
  }

  return (
    <div className="space-y-4">
      {back}
      <div className="flex flex-wrap items-center gap-2">
        <h2 className="text-base font-semibold">{provider.displayName}</h2>
        <ProviderReadiness provider={provider} />
        <span className="text-xs text-muted">{presetLabel(provider.type)}</span>
      </div>
      <div className="grid grid-cols-1 gap-4 xl:grid-cols-[minmax(0,2fr)_minmax(0,3fr)]">
        <Panel title="Provider">
          <ProviderFacts provider={provider} />
          <p className="mt-3 text-xs text-muted">Defined in the Helm values or auth.yaml; change it there.</p>
        </Panel>
        <TestPanel provider={provider} manage={manage} />
      </div>
    </div>
  );
}

function TestPanel({ provider, manage }: { provider: ProviderStatus; manage: boolean }) {
  const test = useProviderTest(provider.id, manage);
  const at = providersURL(useAuthMethods().data);
  const [grant, setGrant] = useState<{ subject: Subject; context: ReactNode } | null>(null);
  const result = test.data ?? null;

  return (
    <Panel
      title="Test sign-in"
      actions={
        manage && (
          <>
            <Button size="sm" variant="ghost" icon={<RefreshCw className="size-3.5" />} loading={test.isFetching} onClick={() => void test.refetch()} aria-label="Read the test result again">
              Refresh
            </Button>
            {provider.ready && !at ? (
              <a
                href={testSignInPath(provider.id)}
                target="_blank"
                rel="noopener"
                className="inline-flex h-7 items-center gap-1.5 rounded-md bg-accent px-2.5 text-xs font-medium text-accent-fg shadow-sm hover:bg-accent-hover"
              >
                <ExternalLink className="size-3.5" aria-hidden />
                Test sign-in
              </a>
            ) : (
              <Button size="sm" variant="primary" disabled title={at ? 'Not at this address' : 'The provider is not ready'} icon={<ExternalLink className="size-3.5" />}>
                Test sign-in
              </Button>
            )}
          </>
        )
      }
    >
      {!manage ? (
        <p className="text-sm text-muted">A test sign-in needs access.manage (role user-admin).</p>
      ) : (
        <div className="space-y-4 text-sm">
          <p className="text-muted">
            Sign in at {provider.displayName} as the person to check, in a new tab. meshi runs every check of a sign-in but
            makes no user and no session, and grants nothing. The result shows here for 15 minutes.
          </p>
          {at && (
            <p className="text-muted">
              {provider.displayName} sends the browser back to one address only. Sign in at{' '}
              <a href={at.href} className="font-medium text-accent-text hover:underline">
                {at.href.replace(/\/$/, '')}
              </a>{' '}
              for a test sign-in.
            </p>
          )}
          {test.isPending ? (
            <Skeleton className="h-24 w-full" />
          ) : test.error ? (
            <LoadError what="test result" error={test.error} />
          ) : result ? (
            <TestResult
              result={result}
              onGrant={(subject, context) => setGrant({ subject, context })}
            />
          ) : (
            <p className="rounded-md border border-dashed border-border px-3 py-4 text-center text-muted">No test result yet.</p>
          )}
        </div>
      )}
      {grant && (
        <BindingDialog
          binding={null}
          initial={{ role: 'viewer', namespaces: [ALL_NAMESPACES], subjects: [grant.subject] }}
          context={grant.context}
          onClose={() => setGrant(null)}
        />
      )}
    </Panel>
  );
}

function TestResult({ result: r, onGrant }: { result: ProviderTestResult; onGrant: (s: Subject, context: ReactNode) => void }) {
  const multi = useMultiNamespace();
  const groups = r.groups ?? [];
  const total = r.groupsTotal ?? groups.length;
  const checks = r.checks ?? [];
  const matches = r.matches ?? [];
  const perms = Object.entries(r.permissions ?? {});
  const acr = r.acr ?? '';
  const who = (
    <>
      <span className="font-medium">{r.displayName || r.username || 'the person'}</span>
      {r.username && r.displayName && <span className="text-muted"> ({r.username})</span>}
    </>
  );

  return (
    <div className="space-y-4" data-testid="test-result">
      <div
        className={cn(
          'flex items-start gap-2 rounded-md px-3 py-2',
          r.passed ? 'bg-emerald-50 text-emerald-900 dark:bg-emerald-500/10 dark:text-emerald-200' : 'bg-rose-50 text-rose-900 dark:bg-rose-500/10 dark:text-rose-200',
        )}
      >
        {r.passed ? <CircleCheck className="mt-0.5 size-4 shrink-0" aria-hidden /> : <CircleX className="mt-0.5 size-4 shrink-0" aria-hidden />}
        <div>
          <p className="font-medium">
            {r.passed
              ? matches.length
                ? 'Every check passed: this person can sign in.'
                : 'Every check passed, but no binding matches: the sign-in would end with no access.'
              : 'The sign-in would be refused.'}
          </p>
          {!r.passed && <p className="text-xs">{TEST_CODE[r.code ?? ''] ?? 'A check failed; see below.'}</p>}
          <p className="text-xs opacity-80">
            Tested <RelativeTime time={r.at} />
          </p>
        </div>
      </div>

      <DefinitionList
        items={[
          {
            label: 'Subject',
            value: r.subject ? (
              <span className="flex flex-wrap items-center gap-2">
                <CopyValue value={r.subject} what="the subject" />
                {r.subject && (
                  <Button
                    size="sm"
                    icon={<UserPlus className="size-3.5" />}
                    onClick={() =>
                      onGrant(
                        { kind: 'Subject', provider: r.provider, name: r.subject ?? '' },
                        <p>
                          For {who} at <span className="font-mono">{r.provider}</span>, subject{' '}
                          <span className="font-mono break-all">{r.subject}</span>
                        </p>,
                      )
                    }
                  >
                    Grant a role…
                  </Button>
                )}
              </span>
            ) : (
              '—'
            ),
          },
          { label: 'Display name', value: r.displayName || '—' },
          { label: 'User name', value: r.username ? <span className="font-mono">{r.username}</span> : '—' },
          {
            label: 'Email',
            value: r.email ? (
              <span className="inline-flex flex-wrap items-center gap-1.5">
                <span className="font-mono">{r.email}</span>
                <Badge tone={r.emailVerified ? 'success' : 'warning'}>{r.emailVerified ? 'verified' : 'not verified'}</Badge>
              </span>
            ) : (
              '—'
            ),
          },
          {
            label: 'Multi-factor',
            value: (
              <span className="inline-flex flex-wrap items-center gap-1.5">
                <Badge tone={r.mfa ? 'success' : 'neutral'}>{r.mfa ? 'yes' : 'no'}</Badge>
                {(r.amr?.length ?? 0) > 0 && <span className="font-mono text-xs text-muted">amr {r.amr?.join(', ')}</span>}
                {acr && <span className="font-mono text-xs text-muted">acr {acr}</span>}
              </span>
            ),
          },
          {
            label: 'Groups',
            value: groups.length ? (
              <div className="space-y-1">
                <ul className="flex flex-wrap gap-1" aria-label="Groups">
                  {groups.map((g) => (
                    <li key={g}>
                      <button
                        type="button"
                        className="cursor-pointer rounded bg-surface-2 px-1.5 py-0.5 font-mono text-[11px] text-fg hover:bg-accent-soft hover:text-accent-text"
                        title={`Grant a role to the group ${g}`}
                        aria-label={`Grant a role to the group ${g}`}
                        onClick={() =>
                          onGrant(
                            { kind: 'Group', provider: r.provider, name: g },
                            <p>
                              For everyone in the group <span className="font-mono">{g}</span> at{' '}
                              <span className="font-mono">{r.provider}</span>
                            </p>,
                          )
                        }
                      >
                        {g}
                      </button>
                    </li>
                  ))}
                </ul>
                {total > groups.length && <p className="text-xs text-muted">and {total - groups.length} more</p>}
                <p className="text-xs text-muted">Choose a group to grant it a role.</p>
              </div>
            ) : (
              <span className="text-subtle">none</span>
            ),
          },
        ]}
      />

      {checks.length > 0 && (
        <section aria-label="Checks">
          <h3 className="mb-1.5 text-xs font-semibold text-muted">Checks</h3>
          <ul className="space-y-1">
            {checks.map((c, i) => (
              <li key={`${c.name}-${i}`} className="flex items-start gap-2 text-xs">
                {c.passed ? (
                  <CircleCheck className="mt-0.5 size-3.5 shrink-0 text-emerald-600 dark:text-emerald-400" aria-label="passed" />
                ) : (
                  <CircleX className="mt-0.5 size-3.5 shrink-0 text-rose-600 dark:text-rose-400" aria-label="failed" />
                )}
                <span className="font-mono">{c.name}</span>
                {c.detail && <span className="text-muted">{c.detail}</span>}
              </li>
            ))}
          </ul>
        </section>
      )}

      <section aria-label="Access">
        <h3 className="mb-1.5 text-xs font-semibold text-muted">What the bindings would give</h3>
        {matches.length ? (
          <div className="space-y-1.5 text-xs">
            <p>
              Matching bindings:{' '}
              {matches.map((m, i) => (
                <span key={m}>
                  {i > 0 && ', '}
                  <span className="font-mono">{m}</span>
                </span>
              ))}
            </p>
            <ul className="space-y-0.5">
              {perms.map(([ns, list]) => (
                <li key={ns}>
                  {inNamespaces([ns], multi) && <span className="text-muted">In {namespacesText([ns])}: </span>}
                  <span className="font-mono">{list.join(', ')}</span>
                </li>
              ))}
            </ul>
          </div>
        ) : (
          <p className="text-xs text-muted">No binding matches. Grant a role to the subject or to one of the groups.</p>
        )}
      </section>

      {(r.warnings?.length ?? 0) > 0 && (
        <ul className="space-y-1 rounded-md bg-amber-50 px-3 py-2 text-xs text-amber-900 dark:bg-amber-500/10 dark:text-amber-200" aria-label="Warnings">
          {r.warnings?.map((w) => (
            <li key={w} className="flex items-start gap-1.5">
              <TriangleAlert className="mt-0.5 size-3.5 shrink-0" aria-hidden />
              {w}
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}
