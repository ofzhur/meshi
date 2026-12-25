// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { BadgeCheck, Hand, KeyRound, ScanSearch, ShieldCheck } from 'lucide-react';
import { useState } from 'react';
import { errorMessage } from '../../api/client';
import { useAccounts, useHostAction } from '../../api/queries';
import type { Account, HostDetail } from '../../api/types';
import { useAuth } from '../../auth/auth-context';
import { Button } from '../../components/ui/Button';
import { useToast } from '../../components/ui/toast-context';
import { hostTitle } from '../../lib/host';
import { LOGIN_HELP, loginProblem, onlyPasswordKeptBack } from '../../lib/login';
import { beforeStep, NEXT_STEP_PLACE } from '../../lib/phaseWords';
import { busyProblem } from '../../lib/power';
import { ACTION_HELP, ACTION_LABEL } from '../../lib/status';
import { keepsData, rescueRequired } from '../../lib/waiting';
import { AcceptDialog } from './AcceptDialog';
import { LoginDialog } from './LoginDialog';
import { HoldDialog } from './HoldPanels';
import { MakeReady } from './MakeReady';

const STEP = {
  look: {
    action: 'inspect',
    icon: ScanSearch,
    help: 'meshi does not log in to it by itself. Inspect logs in once, with commands that only read.',
  },
  decide: {
    action: 'acquire',
    icon: ShieldCheck,
    help: 'Acquire takes it: meshi logs in once more and checks the hardware. A server that is left alone stays as it is: nothing is installed on it, and no cluster claims it.',
  },
} as const;

/** The same where neither can work: what helps instead. */
const INSTEAD_HELP = {
  login: 'meshi does not log in to it by itself. With a login it looks at the server, with commands that only read.',
  accept: 'meshi logs in over IPv4 only, so it cannot look at this server. Accept takes the server as it is.',
} as const;

/** The same in an account that requires the rescue system, where being taken is not enough. */
const REQUIRED_HELP = {
  decide:
    "Made ready, it waits in the ISP's rescue system: meshi has it shut down and starts it there. Whatever runs on it stops, and its disks stay as they are. A server that is left alone stays as it is: nothing is installed on it, and no cluster claims it.",
  accept:
    'meshi needs an IPv4 address to look at a server, and to have it wait in the rescue system. So this one is never Available while its account requires that: leave it alone.',
} as const;

/** What helps where the message says that the step's own action cannot work; null where it can. */
function instead(host: HostDetail, account: Account | undefined): keyof typeof INSTEAD_HELP | null {
  // Without an address no login helps.
  if (!host.ipv4) return 'accept';
  if (!host.inspectionConfigured) return 'login';
  return onlyPasswordKeptBack(host, account) ? 'login' : null;
}

/**
 * What a person does next with a server that was there when its account's
 * acquisition was turned on, below the host's title: look at it, then
 * take it or leave it alone. Without a login that can work, the server's
 * own comes first; a server that meshi cannot reach is accepted as it is. In an
 * account that requires the rescue system, taking it is making it ready there,
 * unless its data is to be kept, and one that meshi cannot reach can only be
 * left alone. Nothing for every other host.
 */
export function NextStep({ host }: { host: HostDetail }) {
  const { can } = useAuth();
  const accounts = useAccounts(host.namespace);
  const [dialog, setDialog] = useState<'login' | 'accept' | 'hold' | null>(null);
  const step = beforeStep(host);
  const way = instead(host, accounts.data?.items.find((a) => a.namespace === host.namespace && a.name === host.account));
  const canOperate = can('hosts.operate', host.namespace);
  const canUpdate = can('hosts.update', host.namespace);
  const busyReason = busyProblem(host);
  const holdReason = busyProblem(host, true);
  const loginReason = loginProblem(host);
  const { message } = host.acquisition;
  const required = rescueRequired(host);
  const makeReady = required && step === 'decide' && way !== 'accept' && !keepsData(host);
  const help = way === 'accept' && required ? REQUIRED_HELP.accept : makeReady ? REQUIRED_HELP.decide : way ? INSTEAD_HELP[way] : step && STEP[step].help;
  // A dialog stays, whatever becomes of the host meanwhile: somebody types in it.
  if (!step && !dialog) return null;
  return (
    <>
      {step && (
        <div
          id={NEXT_STEP_PLACE}
          tabIndex={-1}
          role="group"
          aria-label="Next step"
          data-testid="next-step"
          className="mt-3 scroll-mt-52 rounded-lg border border-accent/30 bg-accent-soft/50 px-3 py-2 text-sm md:scroll-mt-28 xl:scroll-mt-20"
        >
          <p className="break-words" data-testid="next-step-message">
            {message.charAt(0).toUpperCase() + message.slice(1)}.
          </p>
          {canOperate && <p className="mt-0.5 text-xs text-muted">{help}</p>}
          <div className="mt-2 flex flex-wrap items-center gap-2 empty:hidden">
            {canOperate && canUpdate && makeReady && (
              <MakeReady host={host} variant="primary" canWriteAccount={can('accounts.write', host.namespace)} />
            )}
            {canOperate && !way && !makeReady && <Ask host={host} step={step} busyReason={busyReason} />}
            {canUpdate && way === 'login' && !makeReady && (
              <Button
                size="sm"
                variant="primary"
                icon={<KeyRound className="size-3.5" />}
                disabled={loginReason !== null}
                title={loginReason ?? LOGIN_HELP}
                onClick={() => setDialog('login')}
              >
                Enter login…
              </Button>
            )}
            {canOperate && canUpdate && way === 'accept' && !required && (
              <Button
                size="sm"
                variant="primary"
                icon={<BadgeCheck className="size-3.5" />}
                disabled={busyReason !== undefined}
                title={busyReason ?? ACTION_HELP.accept}
                onClick={() => setDialog('accept')}
              >
                Accept…
              </Button>
            )}
            {canOperate && canUpdate && (
              <Button
                size="sm"
                icon={<Hand className="size-3.5" />}
                disabled={holdReason !== undefined}
                title={holdReason ?? ACTION_HELP.hold}
                onClick={() => setDialog('hold')}
              >
                Leave alone…
              </Button>
            )}
          </div>
        </div>
      )}
      {dialog === 'login' && <LoginDialog host={host} canOperate={canOperate} onClose={() => setDialog(null)} />}
      {dialog === 'accept' && <AcceptDialog host={host} onClose={() => setDialog(null)} />}
      {dialog === 'hold' && <HoldDialog host={host} onClose={() => setDialog(null)} />}
    </>
  );
}

/** The step's own action: Inspect, or Acquire after a look. */
function Ask({ host, step, busyReason }: { host: HostDetail; step: keyof typeof STEP; busyReason: string | undefined }) {
  const toast = useToast();
  const mutation = useHostAction();
  const { action, icon: Icon } = STEP[step];
  const reason = busyReason ?? (host.power === 'off' ? 'The server is off: switch it on first' : undefined);
  return (
    <Button
      size="sm"
      variant="primary"
      icon={<Icon className="size-3.5" />}
      disabled={reason !== undefined || mutation.isPending}
      loading={mutation.isPending}
      title={reason ?? ACTION_HELP[action]}
      onClick={() =>
        mutation.mutate(
          { host, action },
          {
            onSuccess: () => toast.success(`${ACTION_LABEL[action]} requested`, `${hostTitle(host)}: the operation runs in the background.`),
            onError: (err) => toast.error(`${ACTION_LABEL[action]} was refused`, errorMessage(err)),
          },
        )
      }
    >
      {ACTION_LABEL[action]}
    </Button>
  );
}
