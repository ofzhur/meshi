// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { CircleCheck, TriangleAlert } from 'lucide-react';
import { useAuthMethods } from '../../api/queries';
import { idleMinutes, useAuth } from '../../auth/auth-context';
import { RelativeTime } from '../../components/RelativeTime';
import { DefinitionList, Panel, Skeleton } from '../../components/ui/misc';
import { plural } from '../../lib/format';
import { AdminTable, SectionHeader, Td, Th } from './parts';
import { SecondFactorSection } from './SecondFactor';

const COMPOSITION: Record<string, string> = {
  'letters-and-digits': 'at least one letter and one digit',
  none: 'no rule on the kinds of characters',
};

/**
 * The settings of sign-in, read-only: they are defined in the Helm values
 * or auth.yaml. Values weaker than their floor are listed, as meshi's
 * log does at start.
 */
export function SettingsPage() {
  const { info, session } = useAuth();
  const methods = useAuthMethods();
  const below = info.auth?.belowFloor ?? [];
  const local = methods.data?.local;
  const idle = idleMinutes(session);

  return (
    <>
      <SectionHeader
        title="Settings"
        description="Sign-in settings are defined in the Helm values (api.auth) or auth.yaml, or come with meshi (--sign-in); the UI only shows them. meshi reads auth.yaml again within a minute or two of a change."
      />

      <SecondFactorSection />

      <section aria-labelledby="below-floor-heading" className="space-y-2">
        <h3 id="below-floor-heading" className="text-sm font-semibold">
          Below their floor
        </h3>
        <p className="max-w-3xl text-xs text-muted">
          meshi accepts a value weaker than its floor and logs a warning that names the source of the floor: PCI DSS, or NIST SP
          800-63B-4 where it asks for more. A value at its floor is not a claim that an installation meets either.
        </p>
        {below.length === 0 ? (
          <p className="flex items-center gap-2 text-sm" data-testid="no-below-floor">
            <CircleCheck className="size-4 text-emerald-600 dark:text-emerald-400" aria-hidden />
            Every setting is at or above its floor.
          </p>
        ) : (
          <AdminTable label="Settings below their floor">
            <thead>
              <tr>
                <Th>Setting</Th>
                <Th>Value</Th>
                <Th>Floor</Th>
                <Th>Source</Th>
              </tr>
            </thead>
            <tbody>
              {below.map((b) => (
                <tr key={b.setting} className="group/row" data-testid="below-floor-row">
                  <Td className="font-mono text-xs">
                    <span className="inline-flex items-center gap-1.5">
                      <TriangleAlert className="size-3.5 text-amber-600 dark:text-amber-400" aria-hidden />
                      {b.setting}
                    </span>
                  </Td>
                  <Td className="font-mono text-xs">{b.value}</Td>
                  <Td className="font-mono text-xs">{b.floor}</Td>
                  <Td className="text-xs">{b.source}</Td>
                </tr>
              ))}
            </tbody>
          </AdminTable>
        )}
      </section>

      <div className="grid gap-4 xl:grid-cols-2">
        <Panel title="Local users">
          {methods.isPending ? (
            <Skeleton className="h-16 w-full" />
          ) : local ? (
            <DefinitionList
              items={[
                { label: 'Password length', value: `${local.minLength} to ${local.maxLength} characters` },
                { label: 'Password rule', value: COMPOSITION[local.composition] ?? local.composition },
              ]}
            />
          ) : (
            <p className="text-sm text-muted">Local users are off.</p>
          )}
        </Panel>
        <Panel title="Your session">
          {session?.session ? (
            <DefinitionList
              items={[
                { label: 'Idle limit', value: idle === null ? '—' : plural(Math.round(idle), 'minute') + ' without activity' },
                { label: 'Ends at the latest', value: <RelativeTime time={session.session.expiresAt} /> },
              ]}
            />
          ) : (
            <p className="text-sm text-muted">This tab uses no sign-in session.</p>
          )}
        </Panel>
      </div>
    </>
  );
}
