// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { ShieldOff } from 'lucide-react';
import type { ReactNode } from 'react';
import { useSignInSettings, type SignInSettings, type SignInWay, type TerminalSettings, type User } from '../../api/admin';
import { useAuth } from '../../auth/auth-context';
import { DefinitionList, Skeleton } from '../../components/ui/misc';
import { plural } from '../../lib/format';
import { PROJECT_URL } from '../../lib/project';
import { cn } from '../../lib/util';
import { AdminTable, LoadError, Td, Th } from './parts';
import { wayText } from './signInWays';

const ASKING_AGAIN = `${PROJECT_URL}/blob/main/docs/authentication.md#asking-again-for-the-second-factor`;
const TURNING_OFF = `${PROJECT_URL}/blob/main/docs/install.md#turning-the-second-factor-off`;

/** whole: it is short enough to go to a new line as one word on a phone. */
function Code({ children, whole }: { children: string; whole?: boolean }) {
  return <code className={cn('font-mono text-[0.9em]', whole ? 'whitespace-nowrap' : 'break-words')}>{children}</code>;
}

function DocLink({ href, children }: { href: string; children: ReactNode }) {
  return (
    <a href={href} target="_blank" rel="noreferrer" className="font-medium text-accent-text hover:underline">
      {children}
    </a>
  );
}

const AT_SIGN_IN = 'At the sign-in';
const BEFORE_CHANGE = 'Before a change of who may do what';

const localWay = (s: SignInSettings | undefined): SignInWay | undefined => s?.ways.find((w) => w.kind === 'local');

/** Where the second factor of local users is off, as far as meshi knows it. */
function OffWhere({ where }: { where: NonNullable<SignInWay['turnedOff']> }) {
  if (where === 'flag') {
    return (
      <>
        with <Code whole>--sign-in=password</Code>
      </>
    );
  }
  return (
    <>
      in auth.yaml (<Code>local.mfa.required: false</Code>)
    </>
  );
}

/** Whether meshi gives terminals, for how long, and what that changes for the rest of this section. */
function Terminals({ terminal: t }: { terminal: TerminalSettings }) {
  return (
    <span data-testid="terminal-settings">
      {t.enabled ? 'on' : 'off'} <Code whole>(terminal.enabled)</Code>
      {t.enabled && (
        <>
          : the role admin opens a shell on a server, with a second factor. One ends after {t.maxDuration}{' '}
          <Code whole>(terminal.maxDuration)</Code>, unless the second factor is given again, and after {t.idleTimeout} without a key{' '}
          <Code whole>(terminal.idleTimeout)</Code>. This UI has no page for them yet.
        </>
      )}
    </span>
  );
}

/**
 * What stands against a password or a session that is stolen: the second factor
 * of local users, how long a proof of one holds, and the same question for each
 * way to sign in. It only says how things are: whoever has taken over an
 * administrator's session must find no button that turns this off.
 */
export function SecondFactorSection() {
  const { info } = useAuth();
  const settings = useSignInSettings();
  const s = settings.data;
  const local = localWay(s);

  return (
    <section aria-labelledby="second-factor-heading" className="space-y-2" data-testid="second-factor">
      <h3 id="second-factor-heading" className="text-sm font-semibold">
        When a password or a session is stolen
      </h3>
      <p className="max-w-3xl text-xs text-muted">
        A second factor stops whoever has only a stolen password. Before somebody is let in or gets a right, meshi asks for it
        again where it can, so that an open session is not enough for that. The table says where it cannot.{' '}
        <DocLink href={ASKING_AGAIN}>Which changes these are</DocLink>
      </p>
      {settings.error ? (
        <LoadError what="ways to sign in" error={settings.error} />
      ) : !s ? (
        <Skeleton className="h-24 w-full" />
      ) : (
        <>
          <DefinitionList
            className="max-w-3xl max-sm:grid-cols-1 max-sm:[&_dd]:-mt-1.5"
            items={[
              ...(local
                ? [
                    {
                      key: 'local',
                      label: 'Two-factor for local users',
                      value: local.turnedOff ? (
                        <span data-testid="two-factor-local">
                          off, <OffWhere where={local.turnedOff} />.{' '}
                          {local.turnedOff === 'file' && info.storage === 'kubernetes' && (
                            <>
                              Where the Helm chart writes this file, that comes from <Code>api.auth.signIn: password</Code> or{' '}
                              <Code>api.auth.local.mfa.required: false</Code>.{' '}
                            </>
                          )}
                          {local.turnedOff === 'flag' && <DocLink href={TURNING_OFF}>What that means</DocLink>}
                        </span>
                      ) : (
                        <span data-testid="two-factor-local">required</span>
                      ),
                    },
                  ]
                : []),
              {
                key: 'valid',
                label: 'A second factor counts for',
                value: (
                  <span data-testid="code-valid-for">
                    {plural(s.codeValidForMinutes, 'minute')} <Code whole>(sessions.codeValidFor)</Code>
                  </span>
                ),
              },
              ...(s.terminal ? [{ key: 'terminal', label: 'Terminals on hosts', value: <Terminals terminal={s.terminal} /> }] : []),
            ]}
          />
          <AdminTable label="Ways to sign in">
            {/* On a phone the last column would be out of sight, and it is the one that matters: each way is a block there. */}
            <thead className="max-sm:hidden">
              <tr>
                <Th>Who</Th>
                <Th>{AT_SIGN_IN}</Th>
                <Th>{BEFORE_CHANGE}</Th>
              </tr>
            </thead>
            <tbody className="max-sm:block">
              {s.ways.map((w) => {
                const t = wayText(w, s);
                return (
                  <tr
                    key={`${w.kind}/${w.provider ?? ''}`}
                    className="group/row max-sm:block max-sm:border-b max-sm:border-border max-sm:py-1 max-sm:last:border-0"
                    data-testid="sign-in-way"
                    aria-label={t.who}
                  >
                    <Td className="align-top font-medium max-sm:block max-sm:border-0 max-sm:pb-0">{t.who}</Td>
                    <Td className="align-top text-xs max-sm:block max-sm:border-0 max-sm:py-1 sm:min-w-56">
                      <span className="block text-muted sm:hidden">{AT_SIGN_IN}</span>
                      {t.signIn}
                    </Td>
                    <Td className="align-top text-xs max-sm:block max-sm:border-0 max-sm:pt-1 sm:min-w-56">
                      <span className="block text-muted sm:hidden">{BEFORE_CHANGE}</span>
                      {t.again}
                    </Td>
                  </tr>
                );
              })}
            </tbody>
          </AdminTable>
          {info.storage === 'postgres' && (
            <p className="max-w-3xl text-xs text-muted" data-testid="own-settings">
              Every meshi on this database has these settings from its own flags or its own auth.yaml. These are those of the
              one that has answered.
            </p>
          )}
        </>
      )}
    </section>
  );
}

/** On the users page, and only while it is off: that local users need no second factor. */
export function TwoFactorOffLine() {
  const off = localWay(useSignInSettings().data)?.turnedOff;
  if (!off) return null;
  return (
    <p className="flex max-w-3xl items-start gap-2 text-sm text-muted" data-testid="two-factor-off">
      <ShieldOff className="mt-0.5 size-4 shrink-0" aria-hidden />
      <span>
        Two-factor for local users: off, <OffWhere where={off} />. Who has no app signs in with the password alone.
      </span>
    </p>
  );
}

/**
 * That nobody else can manage access. The API says so, to that person only.
 * me is their entry in the list. The role is named: admin does not manage access.
 */
export function OnlyManagerLine({ me }: { me: User | undefined }) {
  let codes = '';
  if (me?.type === 'Local' && me.mfa) {
    codes = me.recoveryCodesLeft > 0 ? ', or keep your recovery codes outside this computer' : ', or make new recovery codes and keep them outside this computer';
  }
  return (
    <p className="max-w-3xl text-sm text-muted" data-testid="only-manager">
      Only you can manage access. Add a second administrator (the role user-admin){codes}.
    </p>
  );
}
